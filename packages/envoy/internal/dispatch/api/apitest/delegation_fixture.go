//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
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

// DelegationListener is the URL of roles, or of an Envoy on which every session is live, and the count of what
// was sent to sessions there.
func DelegationListener(t *testing.T, roles *RoleRouteListener) (*envoytest.Envoy, *atomic.Int64) {
	t.Helper()
	if roles == nil {
		roles = NewRoleRouteListener(t)
	}
	sends := new(atomic.Int64)
	roles.Landed(func(context.Context, envoytest.Send) error {
		sends.Add(1)
		return nil
	})
	return roles, sends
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
