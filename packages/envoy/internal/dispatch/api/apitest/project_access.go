//go:build testhooks

package apitest

import (
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
)

const (
	AccessOwner      = "owner@example.com"
	AccessAdmin      = "admin@example.com"
	AccessFull       = "full@example.com"
	AccessRestricted = "restricted@example.com"
)

func WantAccess(t *testing.T, what string, response *httptest.ResponseRecorder, status int, code apicode.Code) {
	t.Helper()
	if response.Code != status || !code.IsZero() && GateRefusalOf(response).Code != code.Name() {
		t.Errorf("%s: %d %.400s, want %d %s", what, response.Code, response.Body.String(), status, code.Name())
	}
}
