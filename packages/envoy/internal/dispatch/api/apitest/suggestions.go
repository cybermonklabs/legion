//go:build testhooks

package apitest

import (
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type testSuggestionOwner struct {
	Kind   string `json:"kind"`
	Key    string `json:"key"`
	Status string `json:"status"`
	Title  string `json:"title"`
}

type testSuggestionItem struct {
	Kind  string              `json:"kind"`
	ID    string              `json:"id"`
	Href  string              `json:"href"`
	Owner testSuggestionOwner `json:"owner"`
	Ask   *model.RelatedAsk   `json:"ask"`
}

type TestSuggestions struct {
	Outcome      string                     `json:"outcome"`
	Search       string                     `json:"search"`
	SearchNote   string                     `json:"search_note"`
	SearchQuery  string                     `json:"search_query"`
	Related      []testSuggestionItem       `json:"related"`
	Missing      string                     `json:"missing"`
	TitleMatches []model.DuplicateCandidate `json:"title_matches"`
}

type TestAdvisedSuggestions struct {
	Suggestions *TestSuggestions `json:"suggestions"`
}

type TestIssueWithSuggestions struct {
	Key    string                  `json:"key"`
	Advice *TestAdvisedSuggestions `json:"advice"`
}

type TestAskWithSuggestions struct {
	ID     string                  `json:"id"`
	Advice *TestAdvisedSuggestions `json:"advice"`
}

func CreateSuggestionProject(t *testing.T, handler http.Handler, key string) {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": key, "name": key + " project",
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create project %q: status=%d body=%s", key, response.Code, response.Body.String())
	}
}

const SpentRelatedAllowance = -time.Nanosecond

func CreateSuggestionIssue(t *testing.T, handler http.Handler, body map[string]any) string {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues", body, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create issue %v: status=%d body=%s", body["title"], response.Code, response.Body.String())
	}
	return DecodeBody[TestIssueWithSuggestions](t, response).Key
}

func RelatedIndex(related []testSuggestionItem, issueKey string) int {
	for i, item := range related {
		if (item.Kind == "issue" && item.ID == issueKey) || (item.Owner.Kind == "issue" && item.Owner.Key == issueKey) {
			return i
		}
	}
	return -1
}
