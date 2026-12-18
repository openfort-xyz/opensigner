package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"log"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

const (
	contentTypeHeader = "Content-Type"
	contentTypeJSON   = "application/json"

	actionRegister = "REGISTER"
	actionRecover  = "RECOVER"
	accountTypeEOA = "Externally Owned Account"
	signerPrefix   = "sig_"
	maxListLimit   = 100

	errNotFound = "resource not found"
	errConflict = "resource already exists"
)

// errAddressTaken reports that an account already holds the requested address.
var errAddressTaken = errors.New("address already has an account")

// authedHandler serves one route for an authenticated subject.
type authedHandler func(w http.ResponseWriter, r *http.Request, id identity)

// apiMux holds the authenticated route table, separate from the middleware
// chain so tests can drive the same routes with an injected identity.
func apiMux() *http.ServeMux {
	routes := map[string]map[string]authedHandler{
		"/v1/devices/init":           {http.MethodPost: handleInitDevice},
		"/v1/devices/register":       {http.MethodPost: handleRegisterDevice},
		"/v1/devices/primary":        {http.MethodGet: handleGetPrimaryDevice},
		"/v1/devices/{deviceId}":     {http.MethodGet: handleGetDevice},
		"/v1/devices":                {http.MethodGet: handleListDevices, http.MethodPost: handleCreateDevice},
		"/v2/devices/create":         {http.MethodPost: handleCreateDeviceV2},
		"/v2/devices/recover":        {http.MethodPost: handleRecoverDeviceV2},
		"/v2/devices/register":       {http.MethodPost: handleRegisterDeviceV2},
		"/v2/accounts":               {http.MethodGet: handleListAccountsV2},
		"/v2/accounts/signer":        {http.MethodGet: handleGetSignerV2},
		"/v2/accounts/import-share":  {http.MethodPost: handleImportShare},
		"/v2/accounts/migrated-data": {http.MethodGet: handleGetMigratedAccountData},
	}

	mux := http.NewServeMux()
	for path, byMethod := range routes {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			handle, ok := byMethod[r.Method]
			if !ok {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			id, ok := identityFrom(r)
			if !ok {
				unauthorized(w)
				return
			}
			handle(w, r, id)
		})
	}
	return mux
}

// buildHandler assembles the routes and middleware chain; split from
// listenAndServe so tests can exercise the exact composition that serves.
func buildHandler() http.Handler {
	// Order matters: the rate limiter keys on the authenticated user id, so it
	// sits inside authMiddleware.
	rl := newRateLimiter()
	go rl.sweep()
	handler := contentTypeMiddleware(authMiddleware(rateLimitMiddleware(rl, apiMux())))
	handler = corsMiddleware(handler)

	// Health endpoint outside auth middleware
	root := http.NewServeMux()
	root.HandleFunc("/health", handleHealth)
	root.Handle("/", handler)
	return root
}

func listenAndServe(addr string) {
	if err := http.ListenAndServe(addr, buildHandler()); err != nil {
		log.Fatalf("server failed: %v", err)
	}
}

func handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set(contentTypeHeader, contentTypeJSON)
	w.WriteHeader(http.StatusOK)
	w.Write([]byte(`{"status":"ok"}`))
}

// decodeJSON decodes a JSON body into dst. It rejects bodies over 1 MiB and
// bodies with a field dst does not declare, so the OpenAPI request schemas
// stay true.
func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set(contentTypeHeader, contentTypeJSON)
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(body)
}

// serverError logs the cause and answers 500 without exposing it. r.Pattern is
// the registered route, so no caller-controlled text reaches the log.
func serverError(w http.ResponseWriter, r *http.Request, err error) {
	slog.Error("request failed", "route", r.Pattern, "error", err)
	http.Error(w, "internal error", http.StatusInternalServerError)
}

// listLimit reads the limit query parameter. maxListLimit is both the cap and
// the default.
func listLimit(r *http.Request) int {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > maxListLimit {
		return maxListLimit
	}
	return limit
}

// owned restricts an accounts query to the authenticated subject. Every
// account lookup goes through it: a query that drops the username or the auth
// provider would let one subject read another's shares.
func owned(tx *gorm.DB, id identity) *gorm.DB {
	return tx.Model(&Account{}).Where("username = ? AND auth_provider = ?", id.userID, id.provider)
}

// ownedAccount loads the caller's account that matches conds, answering with
// notFound when there is none.
func ownedAccount(w http.ResponseWriter, r *http.Request, id identity, notFound int, conds ...any) (Account, bool) {
	var account Account
	err := owned(db, id).First(&account, conds...).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		http.Error(w, errNotFound, notFound)
		return account, false
	}
	if err != nil {
		serverError(w, r, err)
		return account, false
	}
	return account, true
}

// newDevice mints a device id and encrypts the share bound to it, so a call
// site cannot store a share under a different id than the one it was bound to.
func newDevice(share, signerID string, isPrimary bool) (Device, error) {
	deviceID := uuid.NewString()
	encryptedShare, err := encryptShare(share, deviceID)
	if err != nil {
		return Device{}, err
	}
	return Device{
		ID:        deviceID,
		Share:     encryptedShare,
		IsPrimary: isPrimary,
		SignerId:  signerID,
	}, nil
}

func addDevice(tx *gorm.DB, share, signerID string, isPrimary bool) (Device, error) {
	device, err := newDevice(share, signerID, isPrimary)
	if err != nil {
		return Device{}, err
	}
	return device, tx.Create(&device).Error
}

// decryptDeviceShare decrypts a device's stored share, logging any failure: a
// decrypt error here is either key rotation gone wrong or a ciphertext moved
// between rows, and both need an audit trail.
func decryptDeviceShare(w http.ResponseWriter, device Device) (string, bool) {
	share, err := decryptShare(device.Share, device.ID)
	if err != nil {
		slog.Error("share decryption failed", "device_id", device.ID, "error", err)
		http.Error(w, "failed to decrypt share", http.StatusInternalServerError)
		return "", false
	}
	return share, true
}

// primaryDevice loads a signer's primary device and its decrypted share. Every
// account is created together with one, so a missing row means corrupt data
// and is answered with 500.
func primaryDevice(w http.ResponseWriter, r *http.Request, signerID string) (Device, string, bool) {
	var device Device
	if err := db.First(&device, "signer_id = ? AND is_primary = true", signerID).Error; err != nil {
		serverError(w, r, err)
		return device, "", false
	}
	share, ok := decryptDeviceShare(w, device)
	return device, share, ok
}

func deviceResponse(id string, createdAt time.Time, isPrimary bool, address, share string) DeviceResponse {
	return DeviceResponse{
		ID:        id,
		Object:    "device",
		CreatedAt: createdAt.Unix(),
		Address:   address,
		Share:     share,
		IsPrimary: isPrimary,
	}
}

// newAccount describes an account to create with its signer and primary device.
type newAccount struct {
	id       string // generated when empty
	signerID string // generated when empty
	address  string
	chainID  int64
	share    string
	// migrated, when set, is stored under the account's id in the same
	// transaction.
	migrated *MigratedAccountData
}

// createAccount stores a signer, its primary device and the account that owns
// them, or nothing at all. It returns errAddressTaken when any account already
// holds the address.
func createAccount(id identity, n newAccount) (account Account, device Device, err error) {
	err = db.Transaction(func(tx *gorm.DB) error {
		// Unscoped and global, to match the unique index on address: the index
		// ignores soft deletion and the auth provider, so a soft-deleted holder
		// or one under another provider is the same conflict.
		var holders int64
		if err := tx.Unscoped().Model(&Account{}).Where("address = ?", n.address).Count(&holders).Error; err != nil {
			return err
		}
		if holders > 0 {
			return errAddressTaken
		}

		signer := Signer{ID: cmp.Or(n.signerID, uuid.NewString())}
		if err := tx.Create(&signer).Error; err != nil {
			return err
		}
		if device, err = addDevice(tx, n.share, signer.ID, true); err != nil {
			return err
		}
		account = Account{
			ID:           cmp.Or(n.id, uuid.NewString()),
			Address:      n.address,
			Username:     id.userID,
			ChainId:      n.chainID,
			AuthProvider: id.provider,
			SignerId:     signer.ID,
		}
		if err := tx.Create(&account).Error; err != nil {
			return err
		}
		if n.migrated == nil {
			return nil
		}
		n.migrated.ID = account.ID
		return tx.Create(n.migrated).Error
	})
	return account, device, err
}

// failCreate answers a createAccount error: a taken address is the caller's
// conflict, anything else is a server error.
func failCreate(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, errAddressTaken) {
		http.Error(w, errConflict, http.StatusConflict)
		return
	}
	serverError(w, r, err)
}

func handleInitDevice(w http.ResponseWriter, r *http.Request, id identity) {
	var req InitEmbeddedRequest
	if !decodeJSON(w, r, &req) {
		return
	}

	next := NextAction{
		NextAction: actionRegister,
		Player:     id.userID,
		Embedded:   &Embedded{ChainID: req.ChainID},
	}

	var account Account
	err := owned(db, id).First(&account, "chain_id = ?", req.ChainID).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		serverError(w, r, err)
		return
	}
	if err == nil {
		_, share, ok := primaryDevice(w, r, account.SignerId)
		if !ok {
			return
		}
		next.NextAction = actionRecover
		next.Embedded.Address = &account.Address
		next.Embedded.Share = &share
	}

	writeJSON(w, http.StatusOK, next)
}

// handleRegisterDevice stores a share for the caller. With no account at this
// chain and address it creates one, and the share becomes its primary device.
// Otherwise the share becomes another device of the existing account.
func handleRegisterDevice(w http.ResponseWriter, r *http.Request, id identity) {
	var req RegisterEmbeddedRequest
	if !decodeJSON(w, r, &req) {
		return
	}

	resp := EmbeddedResponse{Address: req.Address, ChainID: req.ChainID}

	var account Account
	var device Device
	err := owned(db, id).First(&account, "chain_id = ? AND address = ?", req.ChainID, req.Address).Error
	switch {
	case err == nil:
		device, err = addDevice(db, req.Share, account.SignerId, false)
	case errors.Is(err, gorm.ErrRecordNotFound):
		account, device, err = createAccount(id, newAccount{
			signerID: deref(req.SignerUuid),
			address:  req.Address,
			chainID:  req.ChainID,
			share:    req.Share,
		})
		resp.Signer = signerPrefix + account.SignerId
	}
	if err != nil {
		serverError(w, r, err)
		return
	}

	resp.DeviceID, resp.Device, resp.Account = device.ID, device.ID, account.ID
	writeJSON(w, http.StatusOK, resp)
}

func handleGetDevice(w http.ResponseWriter, r *http.Request, id identity) {
	var device Device
	err := db.First(&device, "id = ? AND signer_id IN (?)", r.PathValue("deviceId"), owned(db, id).Select("signer_id")).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		http.Error(w, "device not found", http.StatusNotFound)
		return
	}
	if err != nil {
		serverError(w, r, err)
		return
	}

	share, ok := decryptDeviceShare(w, device)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, deviceResponse(device.ID, device.CreatedAt, device.IsPrimary, "", share))
}

func handleGetPrimaryDevice(w http.ResponseWriter, r *http.Request, id identity) {
	account, ok := ownedAccount(w, r, id, http.StatusBadRequest)
	if !ok {
		return
	}
	device, share, ok := primaryDevice(w, r, account.SignerId)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, deviceResponse(device.ID, device.CreatedAt, device.IsPrimary, account.Address, share))
}

func handleListDevices(w http.ResponseWriter, r *http.Request, id identity) {
	// One joined query, and only the columns the response shows: a listing
	// never needs to read the encrypted shares.
	var rows []struct {
		ID        string
		CreatedAt time.Time
		IsPrimary bool
		Address   string
	}
	err := owned(db, id).
		Select("devices.id, devices.created_at, devices.is_primary, accounts.address").
		Joins("JOIN devices ON devices.signer_id = accounts.signer_id AND devices.deleted_at IS NULL").
		Limit(listLimit(r)).
		Scan(&rows).Error
	if err != nil {
		serverError(w, r, err)
		return
	}

	devices := make([]DeviceResponse, len(rows))
	for i, row := range rows {
		devices[i] = deviceResponse(row.ID, row.CreatedAt, row.IsPrimary, row.Address, "")
	}
	writeJSON(w, http.StatusOK, newList("/v1/devices", devices))
}

func handleCreateDevice(w http.ResponseWriter, r *http.Request, id identity) {
	var req CreateDeviceRequest
	if !decodeJSON(w, r, &req) {
		return
	}

	account, ok := ownedAccount(w, r, id, http.StatusBadRequest, "id = ?", req.AccountId)
	if !ok {
		return
	}
	device, err := addDevice(db, req.Share, account.SignerId, false)
	if err != nil {
		serverError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, deviceResponse(device.ID, device.CreatedAt, device.IsPrimary, account.Address, ""))
}

func handleCreateDeviceV2(w http.ResponseWriter, r *http.Request, id identity) {
	var req CreateEmbeddedRequestV2
	if !decodeJSON(w, r, &req) {
		return
	}

	account, device, err := createAccount(id, newAccount{
		signerID: deref(req.SignerUuid),
		address:  req.Address,
		chainID:  req.ChainId,
		share:    req.Share,
	})
	if err != nil {
		failCreate(w, r, err)
		return
	}

	writeJSON(w, http.StatusOK, EmbeddedResponse{
		Address:      account.Address,
		ChainID:      account.ChainId,
		DeviceID:     device.ID,
		Device:       device.ID,
		Account:      account.ID,
		OwnerAddress: account.Address,
		AccountType:  accountTypeEOA,
		Signer:       signerPrefix + account.SignerId,
	})
}

func handleRecoverDeviceV2(w http.ResponseWriter, r *http.Request, id identity) {
	var req RecoverEmbeddedRequestV2
	if !decodeJSON(w, r, &req) {
		return
	}

	account, ok := ownedAccount(w, r, id, http.StatusBadRequest, "id = ?", req.Account)
	if !ok {
		return
	}
	device, share, ok := primaryDevice(w, r, account.SignerId)
	if !ok {
		return
	}

	writeJSON(w, http.StatusOK, RecoverResponseV2{
		Id:            device.ID,
		Account:       account.ID,
		SignerAddress: account.Address,
		Signer:        signerPrefix + account.SignerId,
		Share:         share,
		IsPrimary:     device.IsPrimary,
		User:          id.userID,
	})
}

// handleRegisterDeviceV2 saves a secondary share on an existing account.
func handleRegisterDeviceV2(w http.ResponseWriter, r *http.Request, id identity) {
	var req RegisterRequestV2
	if !decodeJSON(w, r, &req) {
		return
	}

	account, ok := ownedAccount(w, r, id, http.StatusBadRequest, "id = ?", req.Account)
	if !ok {
		return
	}
	device, err := addDevice(db, req.Share, account.SignerId, false)
	if err != nil {
		serverError(w, r, err)
		return
	}

	writeJSON(w, http.StatusOK, EmbeddedResponse{
		Address:      account.Address,
		ChainID:      account.ChainId,
		DeviceID:     device.ID,
		Device:       device.ID,
		Account:      account.ID,
		OwnerAddress: account.Address,
		AccountType:  accountTypeEOA,
		Signer:       account.SignerId,
	})
}

func handleListAccountsV2(w http.ResponseWriter, r *http.Request, id identity) {
	accounts := []AccountResponse{}
	if err := owned(db, id).Limit(listLimit(r)).Find(&accounts).Error; err != nil {
		serverError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, newList("/v2/accounts", accounts))
}

func handleGetSignerV2(w http.ResponseWriter, r *http.Request, id identity) {
	address := r.URL.Query().Get("address")
	if address == "" {
		http.Error(w, "missed address parameter", http.StatusBadRequest)
		return
	}

	account, ok := ownedAccount(w, r, id, http.StatusBadRequest, "address = ?", address)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, GetSignerResponse{Id: account.SignerId})
}

func handleImportShare(w http.ResponseWriter, r *http.Request, id identity) {
	var req ImportShareRequest
	if !decodeJSON(w, r, &req) {
		return
	}

	// userId is the former Openfort user id, stored as the passkey PRF seed.
	// Accepting it empty commits a row that recovery cannot use, and the
	// address is then held so a corrected import gets 409.
	if req.Address == "" || req.Share == "" || req.UserId == "" {
		http.Error(w, "address, share and userId are required", http.StatusBadRequest)
		return
	}

	// A smart account is stored under ownerAddress, not the request's address.
	// The uniqueness check in createAccount runs on the stored value, so a
	// caller cannot claim an address another account already holds.
	address := req.Address
	if req.SmartAccount != nil {
		if req.OwnerAddress == nil {
			http.Error(w, "ownerAddress is required for smart accounts", http.StatusBadRequest)
			return
		}
		address = *req.OwnerAddress
	}

	account, _, err := createAccount(id, newAccount{
		id:       req.ID,
		signerID: strings.TrimPrefix(req.SignerId, signerPrefix),
		address:  address,
		chainID:  req.ChainId,
		share:    req.Share,
		migrated: &MigratedAccountData{Wallet: req.Wallet, FormerOwnerUser: req.UserId},
	})
	if err != nil {
		failCreate(w, r, err)
		return
	}

	writeJSON(w, http.StatusCreated, ImportShareResponse{
		ID:       account.ID,
		Wallet:   req.Wallet,
		Address:  account.Address,
		SignerId: account.SignerId,
	})
}

func handleGetMigratedAccountData(w http.ResponseWriter, r *http.Request, id identity) {
	accountID := r.URL.Query().Get("accountId")
	if accountID == "" {
		http.Error(w, "accountId query parameter is required", http.StatusBadRequest)
		return
	}

	if _, ok := ownedAccount(w, r, id, http.StatusNotFound, "id = ?", accountID); !ok {
		return
	}

	var data MigratedAccountDataResponse
	err := db.Model(&MigratedAccountData{}).First(&data, "id = ?", accountID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		http.Error(w, errNotFound, http.StatusNotFound)
		return
	}
	if err != nil {
		serverError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, data)
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
