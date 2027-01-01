//go:build testhooks

package testserver

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
)

func DeletedReferenceTargets(t *testing.T, handler http.Handler, version string, trees bool, references ...string) []displaymodel.ReferenceTarget {
	t.Helper()
	query := url.Values{"ref": references}
	response := ListRead(t, handler, "/api/"+version+"/reference-targets?"+query.Encode(), apitest.ListReadOptions{Trees: trees})
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/%s/reference-targets (trees %t): status=%d body=%s", version, trees, response.Code, response.Body.String())
	}
	answer := apitest.DecodeBody[struct {
		Targets []displaymodel.ReferenceTarget `json:"targets"`
		Items   []displaymodel.ReferenceTarget `json:"items"`
	}](t, response)
	return append(answer.Targets, answer.Items...)
}
