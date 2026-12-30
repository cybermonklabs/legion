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
	Scopeless    bool
	OffRoute     bool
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

func LiveSessionListener(t *testing.T) *httptest.Server {
	t.Helper()
	live := true
	sent := []map[string]any{}
	listener := SessionListener(t, &live, &sent)
	testcleanup.Add(t, listener.Close)
	return listener
}
