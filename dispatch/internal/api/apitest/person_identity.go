//go:build testhooks

package apitest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/roleresolution"
)

const (
	IdentityRole = "identity-reader"
)

type ProvedSessionHoldsTheRole struct{}

func (ProvedSessionHoldsTheRole) RoleClaim(context.Context, string) (roleresolution.RoleClaim, error) {
	return roleresolution.RoleClaim{HolderSessionID: BrokerTestSession}, nil
}

func (ProvedSessionHoldsTheRole) Holder(context.Context, string) (roleresolution.SessionEntry, error) {
	return roleresolution.SessionEntry{SelfSubscribed: true, UpdatedAt: time.Now().UnixMilli()}, nil
}

func (ProvedSessionHoldsTheRole) EntryState(entry roleresolution.SessionEntry) listenerwire.SessionState {
	return roleresolution.Windows{}.EntryState(entry)
}

func (ProvedSessionHoldsTheRole) LastSeenEntry(context.Context, string) roleresolution.SessionEntry {
	return roleresolution.SessionEntry{UpdatedAt: time.Now().UnixMilli()}
}

func BearerTokenRequest(t *testing.T, handler http.Handler, method, target, credential string, body any) *httptest.ResponseRecorder {
	t.Helper()
	request := BrokerRequest(t, method, target, body, "Bearer "+credential, "")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}
