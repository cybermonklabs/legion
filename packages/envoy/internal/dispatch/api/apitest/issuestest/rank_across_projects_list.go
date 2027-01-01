//go:build testhooks

package issuestest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
)

func CrossRankListed(t *testing.T, response *httptest.ResponseRecorder) ([]displaymodel.IssueSummary, int) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("list: %d %s", response.Code, response.Body)
	}
	var page struct {
		Items  []displaymodel.IssueSummary `json:"items"`
		Issues []displaymodel.IssueSummary `json:"issues"`
		Total  int                         `json:"total"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
		var rows []displaymodel.IssueSummary
		if err := json.Unmarshal(response.Body.Bytes(), &rows); err != nil {
			t.Fatalf("decode list: %v: %s", err, response.Body)
		}
		return rows, len(rows)
	}
	if page.Items != nil {
		return page.Items, page.Total
	}
	if page.Issues == nil {
		t.Fatalf("the answer holds no list of issues: %s", response.Body)
	}
	return page.Issues, page.Total
}
