//go:build testhooks

package apitest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const DelegationOnlyCode = "DELEGATION_ONLY_TOKEN"

func ServeDelegationForTest(options *ciphertoken.Options) {
	field := reflect.ValueOf(options).Elem().FieldByName("ServesDelegation")
	if field.IsValid() && field.CanSet() && field.Kind() == reflect.Bool {
		field.SetBool(true)
	}
}

func DelegationWireAnswer(t *testing.T, jkt, session string) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"active": true, "sub": session, "session": session,
		"act":    map[string]any{"sub": "legion-daemon:ACME"},
		"person": "alice", "project_scope": "delegated", "projects": []string{"ACME"},
		"scope": "", "exp": time.Now().Add(time.Hour).Unix(),
		"client_id": cipheroauth.ExchangeClientID, "jkt": jkt, "valid_for": 8,
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func DelegationListener(t *testing.T, roles *RoleRouteListener) (string, *atomic.Int64) {
	t.Helper()
	sends := new(atomic.Int64)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case roles != nil && r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/roles/"):
			roles.Serve(w, r)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			session := strings.TrimPrefix(r.URL.Path, "/v1/registry/")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"session_id": session, "title": "agent", "machine_id": "test-machine", "dir": "/workspace",
				"roles": []string{}, "capabilities": []string{"aside", "btw", "steer"}, "last_seen": time.Now().UnixMilli(),
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodPost && (r.URL.Path == "/v1/messages/send" || r.URL.Path == "/v1/messages/send/routine-v1"):
			if r.URL.Path == "/v1/messages/send/routine-v1" {
				w.Header().Set("Envoy-Routine-Delivery", "1")
			}
			var input map[string]any
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				t.Errorf("decode listener delivery: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			sequence := sends.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"event_id": fmt.Sprintf("delegation-delivery-%d", sequence), "recipient": input["target_session"]})
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		}
	}))
	testcleanup.Add(t, listener.Close)
	return listener.URL, sends
}

func RequireDelegationStatus(t *testing.T, what string, response *httptest.ResponseRecorder, status int) {
	t.Helper()
	if response.Code != status {
		t.Fatalf("%s = %d %s; want %d", what, response.Code, response.Body.String(), status)
	}
}

type DelegationScene struct {
	ProjectFixture
	DocumentComment string
	Mentioned       string
	Delivered       string
	Conversation    string
}
