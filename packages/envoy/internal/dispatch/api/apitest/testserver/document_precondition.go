//go:build testhooks

package testserver

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func PreconditionTestHandler(t *testing.T) (http.Handler, *store.Store, docs.API) {
	t.Helper()
	handler, database, deps := NewTestServer(t, TestServerOptions{Settle: time.Hour})
	return handler, database, deps.Docs
}
