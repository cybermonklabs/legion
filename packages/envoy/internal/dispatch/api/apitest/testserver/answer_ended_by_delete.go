//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

func AcceptSuggestion(t *testing.T, handler http.Handler, target, slug, body, quote, replacement string) string {
	t.Helper()
	created := apitest.DispatchRequest(t, handler, http.MethodPost, target, map[string]any{
		"body": body, "anchor": map[string]any{"artifact": slug, "quote": quote},
		"suggestion": map[string]string{"replace_with": replacement},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("suggest on %s: status=%d body=%s", slug, created.Code, created.Body.String())
	}
	id := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, created).ID
	if accepted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+id+"/accept", map[string]any{}, "alice"); accepted.Code != http.StatusOK {
		t.Fatalf("accept the suggestion on %s: status=%d body=%s", slug, accepted.Code, accepted.Body.String())
	}
	return id
}

func CreateProjectIssue(t *testing.T, handler http.Handler, project, title, spec string) string {
	t.Helper()
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues", map[string]string{
		"project": project, "title": title, "spec": spec,
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue %q: status=%d body=%s", title, created.Code, created.Body.String())
	}
	return apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, created).Key
}
