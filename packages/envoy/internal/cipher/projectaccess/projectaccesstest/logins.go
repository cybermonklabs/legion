package projectaccesstest

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// Logins stands in for the address at which Dispatch records the broker's logins.
type Logins struct {
	URL     string
	Account StaticAccount

	mu       sync.Mutex
	answer   func(oauthwire.IssuedLogin) int
	asked    int
	recorded []oauthwire.IssuedLogin
}

// NewLogins is a Dispatch that records every login.
func NewLogins(t testing.TB) *Logins {
	t.Helper()
	l := &Logins{Account: "dispatch-login-account"}
	server := httptest.NewServer(http.HandlerFunc(l.serve))
	t.Cleanup(server.Close)
	l.URL = server.URL
	return l
}

// Answers has answer give the status of each later request; nil, or http.StatusNoContent, records the login.
// The stand-in gives no answer at all for the status 0, until its caller has gone.
func (l *Logins) Answers(answer func(oauthwire.IssuedLogin) int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.answer = answer
}

func (l *Logins) Asked() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.asked
}

func (l *Logins) Recorded() []oauthwire.IssuedLogin {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.recorded)
}

func (l *Logins) serve(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	var login oauthwire.IssuedLogin
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err != nil || r.Method != http.MethodPost || r.URL.Path != oauthwire.IssuedLoginPath || r.Header.Get("Content-Type") != "application/json" ||
		r.Header.Get("Authorization") != "Bearer "+string(l.Account) || decoder.Decode(&login) != nil {
		writeJSON(w, http.StatusTeapot, map[string]any{"error": "the stand-in takes a login from its own account alone"})
		return
	}
	l.mu.Lock()
	l.asked++
	answer := l.answer
	l.mu.Unlock()
	status := http.StatusNoContent
	if answer != nil {
		status = answer(login)
	}
	switch status {
	case 0:
		<-r.Context().Done()
	case http.StatusNoContent:
		l.mu.Lock()
		l.recorded = append(l.recorded, login)
		l.mu.Unlock()
		w.WriteHeader(status)
	default:
		writeJSON(w, status, map[string]any{"code": "STAND_IN", "error": "the stand-in records no login"})
	}
}
