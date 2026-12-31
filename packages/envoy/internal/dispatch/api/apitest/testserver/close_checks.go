//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

func CloseCheckResult(t *testing.T, handler http.Handler, issue, check, verdict, commit string) {
	t.Helper()
	apitest.RequireTaken(t, "record "+verdict+" of "+check, RecordResult(t, handler, issue, apitest.ResultBody(check, verdict, commit, nil)), http.StatusCreated)
}
