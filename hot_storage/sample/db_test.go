package main

import (
	"net/url"
	"testing"
)

// A password with URL metacharacters must reach the driver unchanged. Before
// the DSN was escaped, such a password changed how the URL parsed.
func TestPostgresDSNEscapesCredentials(t *testing.T) {
	const password = "p@ss/w:rd#1?x=y&z %+"
	dsn := postgresDSN("db.internal", "5432", "hotstorage", "hot@user", password, "require")

	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("DSN does not parse: %v", err)
	}
	if got, _ := parsed.User.Password(); got != password {
		t.Fatalf("password round-trips as %q, want %q", got, password)
	}
	if got := parsed.User.Username(); got != "hot@user" {
		t.Fatalf("user round-trips as %q", got)
	}
	if parsed.Host != "db.internal:5432" || parsed.Path != "/hotstorage" || parsed.Query().Get("sslmode") != "require" {
		t.Fatalf("host, database or sslmode changed: %s", dsn)
	}
}
