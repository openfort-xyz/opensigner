package main

import (
	"errors"
	"sync"

	"github.com/MicahParks/jwkset"
	"github.com/MicahParks/keyfunc/v3"
	"github.com/golang-jwt/jwt/v5"
)

var (
	jwkCache   = make(map[string]keyfunc.Keyfunc)
	jwkCacheMu sync.RWMutex
)

func getOrCreateKeyfunc(jwkURL string) (keyfunc.Keyfunc, error) {
	jwkCacheMu.RLock()
	k, ok := jwkCache[jwkURL]
	jwkCacheMu.RUnlock()
	if ok {
		return k, nil
	}

	jwkCacheMu.Lock()
	defer jwkCacheMu.Unlock()

	// Double-check after acquiring write lock
	if k, ok := jwkCache[jwkURL]; ok {
		return k, nil
	}

	storage, err := jwkset.NewDefaultHTTPClient([]string{jwkURL})
	if err != nil {
		return nil, err
	}
	// "use" is optional, and better-auth leaves it out of its keys.
	k, err = keyfunc.New(keyfunc.Options{
		Storage:      storage,
		UseWhitelist: []jwkset.USE{jwkset.UseSig, ""},
	})
	if err != nil {
		return nil, err
	}
	jwkCache[jwkURL] = k
	return k, nil
}

// verificationKey returns the signing key the token names. The kid is required
// because keyfunc otherwise tries every key in the set, whatever its use.
func verificationKey(k keyfunc.Keyfunc) jwt.Keyfunc {
	return func(token *jwt.Token) (any, error) {
		if kid, ok := token.Header["kid"].(string); !ok || kid == "" {
			return nil, errors.New("missing kid header")
		}
		return k.Keyfunc(token)
	}
}

// validate verifies the token's signature against the key set at jwkURL and
// enforces the registered claims. expectedIss and expectedAud must be non-empty:
// without them a token signed by the key set is accepted no matter who issued it
// or which client it was minted for.
func validate(token, jwkURL, expectedIss, expectedAud string) (string, error) {
	if expectedIss == "" || expectedAud == "" {
		return "", errors.New("issuer/audience not configured for this auth provider")
	}

	k, err := getOrCreateKeyfunc(jwkURL)
	if err != nil {
		return "", err
	}

	parsed, err := jwt.Parse(token, verificationKey(k),
		jwt.WithValidMethods([]string{"EdDSA", "RS256", "ES256"}),
		jwt.WithIssuer(expectedIss),
		jwt.WithAudience(expectedAud),
		jwt.WithExpirationRequired(),
	)
	if err != nil {
		return "", errors.New("invalid token")
	}

	claims := parsed.Claims.(jwt.MapClaims)
	sub, ok := claims["sub"].(string)
	if !ok || sub == "" {
		return "", errors.New("missing sub claim")
	}
	return sub, nil
}
