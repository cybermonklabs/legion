//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func AnsweredWhileHeld(t *testing.T, deps core.Deps, key string, request *http.Request, what string) *httptest.ResponseRecorder {
	t.Helper()
	handler, pid := OneConnectionHandler(t, deps)
	hold := apitest.HoldKeyOwner(t, deps.System, key)
	defer hold.Release()
	return apitest.AnsweredAtOnce(t, hold, handler, pid, request, what)
}
