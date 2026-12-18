package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
)

var updateGolden = flag.Bool("update", false, "rewrite testdata/api_contract.golden from the current responses")

var (
	uuidPattern      = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	createdAtPattern = regexp.MustCompile(`"createdAt":\d+`)
)

// contractRecorder replays requests against the route table and keeps a
// transcript of every status, content type and body.
type contractRecorder struct {
	t          *testing.T
	transcript strings.Builder
	uuids      map[string]string
}

// stable replaces generated values with tokens that do not change between
// runs. Each distinct UUID gets a number in order of first appearance, so the
// golden file still shows which responses refer to the same account, device or
// signer.
func (c *contractRecorder) stable(s string) string {
	s = uuidPattern.ReplaceAllStringFunc(s, func(id string) string {
		if _, ok := c.uuids[id]; !ok {
			c.uuids[id] = fmt.Sprintf("{uuid-%d}", len(c.uuids)+1)
		}
		return c.uuids[id]
	})
	return createdAtPattern.ReplaceAllString(s, `"createdAt":"{time}"`)
}

// canonical re-encodes a JSON object with sorted keys and sorted "data"
// entries: list endpoints promise no order, so the golden file must not depend
// on one. Anything that is not a JSON object is returned unchanged.
func canonical(body string) string {
	var object map[string]any
	if json.Unmarshal([]byte(body), &object) != nil {
		return body
	}
	if items, ok := object["data"].([]any); ok {
		sort.Slice(items, func(i, j int) bool {
			a, _ := json.Marshal(items[i])
			b, _ := json.Marshal(items[j])
			return string(a) < string(b)
		})
	}
	out, _ := json.Marshal(object)
	return string(out)
}

// do sends one request as user@provider (no identity when user is empty) and
// returns the decoded JSON object, or nil when the body is not one.
func (c *contractRecorder) do(user, provider, method, path, body string) map[string]any {
	c.t.Helper()
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(method, path, nil)
	} else {
		r = httptest.NewRequest(method, path, strings.NewReader(body))
	}
	if user != "" {
		r = asUser(r, user, provider)
	}
	w := httptest.NewRecorder()
	apiMux().ServeHTTP(w, r)

	fmt.Fprintf(&c.transcript, "%s\n=> %d %s\n%s\n\n",
		c.stable(fmt.Sprintf("%s %s as %q@%q %s", method, path, user, provider, body)),
		w.Code, w.Header().Get("Content-Type"),
		canonical(c.stable(strings.TrimSpace(w.Body.String()))))

	var decoded map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &decoded)
	return decoded
}

// TestAPIContract pins what a client of the API observes: for a fixed script
// of requests, every status, content type and body must match the golden file.
// Run `go test -run TestAPIContract -update` after a deliberate contract change
// and review the diff of testdata/api_contract.golden.
func TestAPIContract(t *testing.T) {
	setupHandlerTest(t)
	c := &contractRecorder{t: t, uuids: map[string]string{}}
	str := func(m map[string]any, key string) string {
		t.Helper()
		v, ok := m[key].(string)
		if !ok || v == "" {
			t.Fatalf("response has no %q: %v", key, m)
		}
		return v
	}

	// v1 device flow.
	c.do("alice", "default", "POST", "/v1/devices/init", `{"chainId":1}`)
	first := c.do("alice", "default", "POST", "/v1/devices/register", `{"chainId":1,"address":"0xa1","share":"alice-primary"}`)
	c.do("alice", "default", "POST", "/v1/devices/init", `{"chainId":1}`)
	c.do("alice", "default", "POST", "/v1/devices/register", `{"chainId":1,"address":"0xa1","share":"alice-secondary"}`)
	c.do("alice", "default", "POST", "/v1/devices/register",
		`{"chainId":2,"address":"0xa2","share":"alice-chain2","signerUuid":"11111111-1111-4111-8111-111111111111"}`)
	c.do("alice", "default", "POST", "/v1/devices/register",
		`{"chainId":3,"address":"0xa3","share":"s","signerUuid":"11111111-1111-4111-8111-111111111111"}`)
	c.do("bob", "default", "POST", "/v1/devices/register", `{"chainId":1,"address":"0xa1","share":"squat"}`)
	c.do("alice", "default", "GET", "/v1/devices", "")
	c.do("alice", "default", "GET", "/v1/devices?limit=-5", "")
	// Which account "primary" picks is arbitrary for a user who has several,
	// so it is recorded for a user with exactly one.
	c.do("frank", "default", "POST", "/v1/devices/register", `{"chainId":1,"address":"0xf1","share":"frank-primary"}`)
	c.do("frank", "default", "GET", "/v1/devices/primary", "")
	c.do("frank", "default", "GET", "/v1/devices?limit=1", "")
	c.do("alice", "default", "GET", "/v1/devices/"+str(first, "deviceId"), "")
	c.do("bob", "default", "GET", "/v1/devices/"+str(first, "deviceId"), "")
	c.do("alice", "google", "GET", "/v1/devices/"+str(first, "deviceId"), "")
	c.do("alice", "default", "GET", "/v1/devices/does-not-exist", "")
	c.do("nobody", "default", "GET", "/v1/devices/primary", "")
	c.do("nobody", "default", "GET", "/v1/devices", "")
	c.do("alice", "default", "POST", "/v1/devices",
		`{"accountId":"`+str(first, "account")+`","address":"0xa1","chainId":1,"share":"alice-third"}`)
	c.do("bob", "default", "POST", "/v1/devices",
		`{"accountId":"`+str(first, "account")+`","address":"0xa1","chainId":1,"share":"not-mine"}`)
	c.do("alice", "default", "PUT", "/v1/devices", `{}`)
	c.do("alice", "default", "DELETE", "/v1/devices/"+str(first, "deviceId"), "")

	// v2 account flow.
	created := c.do("bob", "default", "POST", "/v2/devices/create",
		`{"accountType":"Externally Owned Account","chainType":"EVM","chainId":80002,"address":"0xb1","share":"bob-primary"}`)
	c.do("carol", "default", "POST", "/v2/devices/create", `{"chainId":80002,"address":"0xb1","share":"squat"}`)
	c.do("bob", "default", "POST", "/v2/devices/create",
		`{"chainId":80002,"address":"0xb2","share":"bob-second","signerUuid":"22222222-2222-4222-8222-222222222222"}`)
	c.do("bob", "default", "POST", "/v2/devices/create",
		`{"chainId":80002,"address":"0xb3","share":"s","signerUuid":"22222222-2222-4222-8222-222222222222"}`)
	c.do("bob", "default", "GET", "/v2/accounts", "")
	c.do("bob", "default", "GET", "/v2/accounts?limit=1000", "")
	c.do("carol", "default", "GET", "/v2/accounts", "")
	c.do("bob", "default", "GET", "/v2/accounts/signer?address=0xb1", "")
	c.do("carol", "default", "GET", "/v2/accounts/signer?address=0xb1", "")
	c.do("bob", "default", "GET", "/v2/accounts/signer", "")
	c.do("bob", "default", "POST", "/v2/devices/recover", `{"account":"`+str(created, "account")+`"}`)
	c.do("carol", "default", "POST", "/v2/devices/recover", `{"account":"`+str(created, "account")+`"}`)
	c.do("bob", "default", "POST", "/v2/devices/register", `{"account":"`+str(created, "account")+`","share":"bob-device-2"}`)
	c.do("carol", "default", "POST", "/v2/devices/register", `{"account":"`+str(created, "account")+`","share":"not-mine"}`)

	// Share import and migration data.
	c.do("dave", "default", "POST", "/v2/accounts/import-share",
		`{"address":"0xd1","share":"dave-share","chainId":80002,"userId":"legacy-dave","wallet":"w1","custody":"User"}`)
	imported := c.do("dave", "default", "POST", "/v2/accounts/import-share",
		`{"id":"acc-dave-2","address":"0xd2","share":"s","userId":"legacy-dave","signerId":"sig_33333333-3333-4333-8333-333333333333"}`)
	c.do("dave", "default", "POST", "/v2/accounts/import-share",
		`{"address":"0xsmart","ownerAddress":"0xd3","share":"s","userId":"legacy-dave","smartAccount":{"implementationType":"x","active":true}}`)
	c.do("dave", "default", "POST", "/v2/accounts/import-share",
		`{"address":"0xsmart2","share":"s","userId":"legacy-dave","smartAccount":{"implementationType":"x"}}`)
	c.do("erin", "default", "POST", "/v2/accounts/import-share", `{"address":"0xd1","share":"s","userId":"legacy-erin"}`)
	c.do("erin", "default", "POST", "/v2/accounts/import-share", `{"address":"0xsmart3","ownerAddress":"0xd3","share":"s","userId":"u","smartAccount":{}}`)
	c.do("erin", "default", "POST", "/v2/accounts/import-share", `{"address":"0xe1","share":"s"}`)
	c.do("erin", "default", "POST", "/v2/accounts/import-share", `{"address":"","share":"s","userId":"u"}`)
	c.do("dave", "default", "GET", "/v2/accounts/migrated-data?accountId="+str(imported, "id"), "")
	c.do("erin", "default", "GET", "/v2/accounts/migrated-data?accountId="+str(imported, "id"), "")
	c.do("bob", "default", "GET", "/v2/accounts/migrated-data?accountId="+str(created, "account"), "")
	c.do("dave", "default", "GET", "/v2/accounts/migrated-data", "")
	c.do("dave", "default", "POST", "/v2/devices/recover", `{"account":"acc-dave-2"}`)

	// Malformed requests, wrong methods, missing identity, unknown routes.
	c.do("alice", "default", "POST", "/v1/devices/init", `{"chainId":`)
	c.do("alice", "default", "POST", "/v1/devices/init", `{"chainId":1,"extra":true}`)
	c.do("alice", "default", "POST", "/v1/devices/init", `{"chainId":"one"}`)
	for _, path := range []string{
		"/v1/devices/init", "/v1/devices/register", "/v2/devices/create",
		"/v2/devices/recover", "/v2/devices/register", "/v2/accounts/import-share",
	} {
		c.do("alice", "default", "GET", path, "")
	}
	for _, path := range []string{"/v2/accounts", "/v2/accounts/signer?address=0xb1", "/v2/accounts/migrated-data?accountId=x"} {
		c.do("alice", "default", "POST", path, `{}`)
	}
	c.do("", "", "GET", "/v2/accounts", "")
	c.do("", "", "POST", "/v1/devices/init", `{"chainId":1}`)
	c.do("alice", "default", "GET", "/v3/unknown", "")
	c.do("alice", "default", "GET", "/", "")

	got := c.transcript.String()
	const golden = "testdata/api_contract.golden"
	if *updateGolden {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("read golden file (run with -update to create it): %v", err)
	}
	if got != string(want) {
		gotLines, wantLines := strings.Split(got, "\n"), strings.Split(string(want), "\n")
		for i := range gotLines {
			if i >= len(wantLines) || gotLines[i] != wantLines[i] {
				wantLine := "<end of file>"
				if i < len(wantLines) {
					wantLine = wantLines[i]
				}
				t.Fatalf("API contract changed at %s:%d\n got: %s\nwant: %s", golden, i+1, gotLines[i], wantLine)
			}
		}
		t.Fatalf("API contract changed: responses end before %s does", golden)
	}
}

// A limit below the number of rows the user owns must shorten the list.
func TestListLimitIsApplied(t *testing.T) {
	setupHandlerTest(t)
	seedAccount(t, "alice", "default", "0xaaa6")
	seedAccount(t, "alice", "default", "0xaaa7")

	for _, path := range []string{"/v1/devices", "/v2/accounts"} {
		for limit, want := range map[string]int{"": 2, "?limit=1": 1} {
			w := httptest.NewRecorder()
			apiMux().ServeHTTP(w, asUser(httptest.NewRequest(http.MethodGet, path+limit, nil), "alice", "default"))
			var resp struct {
				Data  []any `json:"data"`
				Total int   `json:"total"`
			}
			if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
				t.Fatalf("decode %s%s: %v", path, limit, err)
			}
			if len(resp.Data) != want || resp.Total != want {
				t.Fatalf("%s%s returned %d item(s) with total %d, want %d", path, limit, len(resp.Data), resp.Total, want)
			}
		}
	}
}
