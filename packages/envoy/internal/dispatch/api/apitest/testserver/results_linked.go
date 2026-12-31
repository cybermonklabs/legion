//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
)

func RecordStored(t *testing.T, handler http.Handler, issue, check, commit string) displaymodel.CheckResult {
	t.Helper()
	recorded := RecordResult(t, handler, issue, apitest.ResultBody(check, "pass", commit, nil))
	if recorded.Code != http.StatusCreated {
		t.Fatalf("a result of %s at %s: status=%d body=%s", check, commit, recorded.Code, recorded.Body.String())
	}
	return apitest.DecodeBody[apitest.RecordedResult](t, recorded).Result
}
