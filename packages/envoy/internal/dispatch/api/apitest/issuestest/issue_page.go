//go:build testhooks

package issuestest

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
)

func SummaryKeys(issues []displaymodel.IssueSummary) []string {
	keys := make([]string, len(issues))
	for index, issue := range issues {
		keys[index] = issue.Key
	}
	return keys
}

func ListedKeys(t *testing.T, handler http.Handler, query string) []string {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?"+query, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list ?%s: status=%d body=%s", query, response.Code, response.Body.String())
	}
	return SummaryKeys(apitest.DecodeBody[[]displaymodel.IssueSummary](t, response))
}

func ReadPage(t *testing.T, handler http.Handler, query string) (displaymodel.IssueSummaryPage, bool) {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?"+query, nil, "alice")
	if response.Code != http.StatusOK {
		t.Errorf("?%s: status=%d body=%s, want 200 with a page", query, response.Code, response.Body.String())
		return displaymodel.IssueSummaryPage{}, false
	}
	var page displaymodel.IssueSummaryPage
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
		var every []displaymodel.IssueSummary
		if json.Unmarshal(response.Body.Bytes(), &every) == nil {
			t.Errorf("?%s: status=200 with all %d issues as a bare list, want a page", query, len(every))
		} else {
			t.Errorf("?%s: decode page: %v; body=%s", query, err, response.Body.String())
		}
		return displaymodel.IssueSummaryPage{}, false
	}
	return page, true
}
