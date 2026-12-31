package ciphertoken

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"
)

const (
	tokenHold         = 30 * time.Second
	tokenExpiryMargin = 10 * time.Second
)

type heldToken struct {
	mu      sync.Mutex
	token   string
	readAt  time.Time
	expires time.Time
}

// Forget drops the held token, so the next read asks the token's source again. A caller whose
// token a service refused calls it before it tries once more.
func (h *heldToken) Forget() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.token = ""
}

func (h *heldToken) current() (string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.currentLocked()
}

func (h *heldToken) currentLocked() (string, bool) {
	if h.token == "" || time.Since(h.readAt) >= tokenHold || expiryNear(h.expires) {
		return "", false
	}
	return h.token, true
}

func (h *heldToken) keepLocked(token string) error {
	expires, _ := tokenExpiry(token)
	if expiryNear(expires) {
		return tokenExpiryError{expires}
	}
	h.token, h.readAt, h.expires = token, time.Now(), expires
	return nil
}

type tokenExpiryError struct{ expires time.Time }

func (e tokenExpiryError) Error() string {
	return fmt.Sprintf("it expires at %s, and no token is presented within %s of its expiry",
		e.expires.UTC().Format(time.RFC3339), tokenExpiryMargin)
}

func expiryNear(expires time.Time) bool {
	return !expires.IsZero() && !time.Now().Add(tokenExpiryMargin).Before(expires)
}

func tokenExpiry(token string) (time.Time, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return time.Time{}, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return time.Time{}, false
	}
	var claims struct {
		Expiry *float64 `json:"exp"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil || claims.Expiry == nil {
		return time.Time{}, false
	}
	return time.Unix(int64(*claims.Expiry), 0), true
}
