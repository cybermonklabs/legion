//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

func GraphTask(id string, needs ...string) map[string]any {
	return map[string]any{"id": id, "role": "implementer", "needs": needs, "merges": false}
}

func GraphTester(id string, work ...string) map[string]any {
	return map[string]any{"id": id, "role": "tester", "attests": work}
}

func AssertPlanDependencyRefusal(t *testing.T, response *httptest.ResponseRecorder, named string) {
	t.Helper()
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), named) {
		t.Fatalf("wanted plan refusal naming %q, got %d %s", named, response.Code, response.Body.String())
	}
}

func UseQualifiedPlanWriter(t *testing.T) {
	t.Helper()
	t.Cleanup(pmdoc.CreateStagedForTest())
}
