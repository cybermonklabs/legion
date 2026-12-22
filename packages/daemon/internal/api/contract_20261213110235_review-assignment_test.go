package api

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

type historicalReviewRequest struct {
	GrantID     string `json:"grantId"`
	Issue       string `json:"issue"`
	Repo        string `json:"repo"`
	PullRequest int    `json:"pullRequest"`
	Head        string `json:"head"`
}

// The test rows of the review-assignment entry (contract_20261213110235_review-assignment.go): the
// one route it adds, which decodes a body the plugin sends. Its answer is the empty object, an
// answer older than the entry, so it adds no answer fixture.
func init() {
	registerEntryTestRows(entryTestRows{
		entry: reviewAssignmentContract,
		requests: map[string]reflect.Type{
			"POST /legion/v1/reviews/assign": reflect.TypeFor[historicalReviewRequest](),
		},
	})
}

func TestRemovedReviewRouteRefusesWithoutReadingTheRequest(t *testing.T) {
	handler := NewServer("127.0.0.1", 8437, Options{}).Handler
	for _, body := range []string{
		`{"grantId":"old","issue":"LEGION-208","repo":"acme/widgets","pullRequest":77,"head":"7777777777777777777777777777777777777777"}`,
		`{"grantId":`,
		"",
	} {
		req := httptest.NewRequest(http.MethodPost, "/legion/v1/reviews/assign", strings.NewReader(body))
		got := httptest.NewRecorder()
		handler.ServeHTTP(got, req)
		if got.Code != http.StatusGone || !strings.Contains(got.Body.String(), `"code":"ROUTE_REMOVED"`) {
			t.Errorf("POST the removed route with %q: got %d %s, want 410 ROUTE_REMOVED", body, got.Code, got.Body)
		}
	}
}
