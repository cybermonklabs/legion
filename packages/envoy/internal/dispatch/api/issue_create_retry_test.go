package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

// An issue whose spec its create's tries find unspelled under the owner lock twice, so that the
// request runs three times (docs.Service.SpellingTries), takes the key a create tried once takes:
// each try that lets go rolls back, the project's next number with it, so the issue, its key and
// the project's count are made once.
func TestCreateIssueRetriedTwiceTakesTheKeyOneTryTakes(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	forgotten := deps.Docs.(*docs.Service).ForgetSpellingsForTest(2)
	project := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice")
	if project.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", project.Code, project.Body.String())
	}

	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "TEST", "title": "Retried", "force": true,
		"spec": "see [x](https://u.test \"a&#10;b\")\n\nFirst.\n",
	}, "alice")

	if response.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", response.Code, response.Body.String())
	}
	if tries := forgotten(); tries != 2 {
		t.Fatalf("the create ran %d tries that found their spec unspelled, want 2: this test proves nothing", tries)
	}
	issue := decodeBody[struct {
		Key string `json:"key"`
	}](t, response)
	var issues, next int
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from issues where project_key = 'TEST'), (select next_number from projects where key = 'TEST')
	`).Scan(&issues, &next); err != nil {
		t.Fatalf("read the project's issues: %v", err)
	}
	if issue.Key != "TEST-1" || issues != 1 || next != 2 {
		t.Fatalf("the create answered %s, with %d issues of the project and its next number %d; want TEST-1, one issue and 2", issue.Key, issues, next)
	}
}
