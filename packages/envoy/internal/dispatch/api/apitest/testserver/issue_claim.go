//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func ClaimHandler(t *testing.T, live *apitest.LiveRegistry) (http.Handler, *store.Store, core.Deps) {
	t.Helper()
	return ClaimHandlerOn(t, live, TestServerOptions{ClaimWalkBound: apitest.PastTheRun})
}

func ClaimHandlerOn(t *testing.T, live *apitest.LiveRegistry, options TestServerOptions) (http.Handler, *store.Store, core.Deps) {
	t.Helper()
	options.EnvoyURL = apitest.ClaimListener(t, live, nil).URL
	return NewTestServer(t, options)
}

func ClaimIssueKey(t *testing.T, handler http.Handler, status string) string {
	t.Helper()
	project := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice")
	if project.Code != http.StatusCreated && project.Code != http.StatusConflict {
		t.Fatalf("create project: status=%d body=%s", project.Code, project.Body.String())
	}
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Claimable work",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	key := apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, created).Key
	moved := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]string{
		"status": status,
	}, "alice")
	if moved.Code != http.StatusOK {
		t.Fatalf("move issue to %s: status=%d body=%s", status, moved.Code, moved.Body.String())
	}
	return key
}

func LabelledIssueKey(t *testing.T, handler http.Handler, project, title string, labels []string, parent string) string {
	t.Helper()
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": project, "name": project + " project",
	}, "alice")
	if created.Code != http.StatusCreated && created.Code != http.StatusConflict {
		t.Fatalf("create project %s: status=%d body=%s", project, created.Code, created.Body.String())
	}
	body := map[string]any{"project": project, "title": title, "force": true}
	if labels != nil {
		body["labels"] = labels
	}
	if parent != "" {
		body["parent"] = parent
	}
	issue := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "alice")
	if issue.Code != http.StatusCreated {
		t.Fatalf("create issue %s: status=%d body=%s", title, issue.Code, issue.Body.String())
	}
	return apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, issue).Key
}
