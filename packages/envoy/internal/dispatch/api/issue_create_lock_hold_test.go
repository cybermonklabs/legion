package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestACreateRefusesAnInvalidSpecWhileItsProjectsLocksAreHeld(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	const project = "TEST"
	parent := createInteractionIssue(t, handler, project, "Parent", "A valid spec.").Key

	// A literal over the byte limit would be rejected by the JSON body limit before reaching
	// the create. This text fits in the request but grows past the document limit when rendered:
	// the ordered list's markers are renumbered from 1 through 4000.
	oversized := strings.Repeat("a", pmdoc.MaxDocumentBytes-40_000) + "\n\n" + strings.Repeat("1. Item\n", 4_000)
	specs := []struct {
		name, text, code string
		status           int
	}{
		{"invalid ask block", ":::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich?\n\n```\ncode\n```\n:::\n", "INVALID_ASK_BLOCK", http.StatusBadRequest},
		{"oversize document", oversized, "CAP_EXCEEDED", http.StatusRequestEntityTooLarge},
	}
	checkRefusal := func(t *testing.T, response *httptest.ResponseRecorder, status int, code string) {
		t.Helper()
		if gotCode, _ := refusalOf(t, response); response.Code != status || gotCode != code {
			t.Fatalf("create returned status=%d body=%s; want status=%d code=%s", response.Code, response.Body, status, code)
		}
	}
	for _, spec := range specs {
		// Check that the input reaches the spec rules rather than another request check.
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": project, "title": "Invalid spec without a lock holder", "spec": spec.text, "force": true,
		}, "alice")
		checkRefusal(t, response, spec.status, spec.code)
	}

	ctx := t.Context()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the project's lock holder: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if err := lockProjectIssueDependencies(ctx, holder, project); err != nil {
		t.Fatalf("hold the project's dependency lock: %v", err)
	}
	if err := store.LockOwner(ctx, holder, store.ProjectOwner(project)); err != nil {
		t.Fatalf("hold the project's owner lock: %v", err)
	}

	for _, route := range []struct {
		name, path, parent string
	}{
		{"v1 root", "/api/v1/issues", ""},
		{"v2 root", "/api/v2/issues", ""},
		{"under a parent", "/api/v1/issues", parent},
	} {
		for _, spec := range specs {
			t.Run(route.name+"/"+spec.name, func(t *testing.T) {
				body := map[string]any{"project": project, "title": "Invalid spec", "spec": spec.text, "force": true}
				if route.parent != "" {
					body["parent"] = route.parent
				}
				request := newDispatchRequest(t, http.MethodPost, route.path, body, "alice")
				const bound = 5 * time.Second
				ctx, cancel := context.WithTimeout(t.Context(), bound)
				defer cancel()
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request.WithContext(ctx))
				if ctx.Err() != nil {
					t.Fatalf("create waited on the held project locks for %s instead of refusing its invalid spec (status=%d)", bound, response.Code)
				}
				checkRefusal(t, response, spec.status, spec.code)
			})
		}
	}
}
