//go:build testhooks

package apitest

import (
	"context"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"net/http"
	"net/http/httptest"
	"testing"
)

const (
	IdentityRole = "identity-reader"
)

type ProvedSessionHoldsTheRole struct{}

func (ProvedSessionHoldsTheRole) Holder(context.Context, string) (dispatchenvoy.RoleHolder, error) {
	return dispatchenvoy.RoleHolder{SessionID: BrokerTestSession}, nil
}

func (ProvedSessionHoldsTheRole) Session(_ context.Context, sessionID string) (dispatchenvoy.Session, error) {
	return liveSession(sessionID), nil
}

// Send answers that the proved session has the message.
func (ProvedSessionHoldsTheRole) Send(_ context.Context, request rolesend.Request) rolesend.Answer {
	return rolesend.Answer{Outcome: rolesend.Delivered, EventID: request.Envelope.EventID, Holder: BrokerTestSession}
}

func BearerTokenRequest(t *testing.T, handler http.Handler, method, target, credential string, body any) *httptest.ResponseRecorder {
	t.Helper()
	request := BrokerRequest(t, method, target, body, "Bearer "+credential, "")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}
