//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/testcleanup"
)

const UnreadableRowSession = "session-fedcba9876543210"

const UnreadableRowRecipient = "s1"

const UnreadableRowRestricted = "restricted-member@example.com"

const UnreadableRowRestrictedSession = "session-restricted-member"

func MintListingToken(t *testing.T, handler http.Handler, login, name string, projects []string) string {
	t.Helper()
	minted := DispatchRequest(t, handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{"name": name, "projects": projects}, login)
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint %s's %q token listing %v: status=%d body=%s", login, name, projects, minted.Code, minted.Body.String())
	}
	return DecodeBody[AgentTokenResponse](t, minted).Token
}

type UnreadableRowPlace struct {
	Project, Threads, Child string
}

type UnreadableRowCaller struct {
	Name         string
	Names        string
	Delegated    bool
	ApproveOnly  bool
	PersonPod    bool
	NamesSession bool
	Session      string
	Scopeless    bool
	Public       bool
	Restricted   bool
	Request      func(t *testing.T, method, path string, body any) *http.Request
}

func UnreadableRowRefusal(response *httptest.ResponseRecorder) (code, message string) {
	var refusal struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	_ = json.Unmarshal(response.Body.Bytes(), &refusal)
	return refusal.Code, refusal.Error
}

func UnreadableStateBearer(token string) func(*testing.T, string, string, any) *http.Request {
	return func(t *testing.T, method, path string, body any) *http.Request {
		return BrokerRequest(t, method, path, body, "Bearer "+token, "")
	}
}

func UnreadableStateAtABrowser(login string) func(*testing.T, string, string, any) *http.Request {
	return func(t *testing.T, method, path string, body any) *http.Request {
		return WithPerson(BrokerRequest(t, method, path, body, "", ""), login)
	}
}

func LiveSessionListener(t *testing.T) *httptest.Server {
	t.Helper()
	live := true
	sent := []map[string]any{}
	listener := SessionListener(t, &live, &sent)
	testcleanup.Add(t, listener.Close)
	return listener
}
