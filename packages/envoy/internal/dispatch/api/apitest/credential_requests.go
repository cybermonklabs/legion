//go:build testhooks

package apitest

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

const CredentialTestAccountToken = "dispatch-account-token"

func AccountTokenFile(t testing.TB, token string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte(token), 0o600); err != nil {
		t.Fatalf("write the token file: %v", err)
	}
	return path
}

type FakeBrokerRig struct {
	Server        *httptest.Server
	LastAuth      string
	LastQuery     string
	LastBody      string
	Calls         int
	StatusByRoute map[string]int
	BodyByRoute   map[string]string
	HeaderByRoute map[string]http.Header
	mu            sync.Mutex
	relays        []credentialRelay
}

type credentialRelay struct {
	Route   string
	Headers http.Header
	Body    string
}

func (rig *FakeBrokerRig) RelaysSince(before int) []credentialRelay {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	return append([]credentialRelay(nil), rig.relays[before:]...)
}

func NewFakeBrokerRig(t *testing.T) *FakeBrokerRig {
	t.Helper()
	rig := &FakeBrokerRig{StatusByRoute: map[string]int{}, BodyByRoute: map[string]string{}, HeaderByRoute: map[string]http.Header{}}
	rig.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rig.Calls++
		rig.LastAuth = r.Header.Get("Authorization")
		rig.LastQuery = r.URL.RawQuery
		body, _ := io.ReadAll(r.Body)
		rig.LastBody = string(body)
		key := r.Method + " " + r.URL.Path
		rig.mu.Lock()
		rig.relays = append(rig.relays, credentialRelay{Route: key, Headers: r.Header.Clone(), Body: string(body)})
		rig.mu.Unlock()
		status, ok := rig.StatusByRoute[key]
		if !ok {
			status = http.StatusOK
		}
		responseBody, ok := rig.BodyByRoute[key]
		if !ok {
			responseBody = `{"ok":true}`
		}
		w.Header().Set("Content-Type", "application/json")
		for name, values := range rig.HeaderByRoute[key] {
			w.Header()[name] = values
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(responseBody))
	}))
	testcleanup.Add(t, rig.Server.Close)
	return rig
}

func MachineCredentialRelays(id, code, action string) []struct {
	Method, Path string
	Body         any
	Relays       []string
} {
	path := "/credential-requests/" + id
	brokerLookup := "POST /v1/machine-logins/lookup"
	brokerDecision := "POST /v1" + path + "/"
	state := "approved"
	if action == "deny" {
		state = "denied"
	}
	lookupBody := map[string]string{"code": code}
	return []struct {
		Method, Path string
		Body         any
		Relays       []string
	}{
		{http.MethodPost, "/api/v1/credential-requests/machine-lookup", lookupBody, []string{brokerLookup}},
		{http.MethodPost, "/api/v1" + path + "/approve", lookupBody, []string{brokerDecision + "approve"}},
		{http.MethodPost, "/api/v1" + path + "/deny", lookupBody, []string{brokerDecision + "deny"}},
		{http.MethodPost, "/api/v2/machine-login-lookups", lookupBody, []string{brokerLookup}},
		{http.MethodPut, "/api/v2" + path + "/state", map[string]string{"state": state, "code": code}, []string{brokerLookup, brokerDecision + action, brokerLookup}},
	}
}
