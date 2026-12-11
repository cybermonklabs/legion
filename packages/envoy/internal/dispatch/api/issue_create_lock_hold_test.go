package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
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
		name, text string
		code       apicode.Code
	}{
		{"invalid ask block", ":::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich?\n\n```\ncode\n```\n:::\n", apicode.InvalidAskBlock},
		{"oversize document", oversized, apicode.CapExceededTooLarge},
	}
	checkRefusal := func(t *testing.T, response *httptest.ResponseRecorder, expected apicode.Code, v2 bool) {
		t.Helper()
		status, code := expected.V1Status(), expected.V1Name()
		if v2 {
			status, code = expected.Status(), expected.Name()
		}
		if gotCode, _ := refusalOf(t, response); response.Code != status || gotCode != code {
			t.Fatalf("create returned status=%d body=%s; want status=%d code=%s", response.Code, response.Body, status, code)
		}
	}
	routes := []struct {
		name, path, parent string
		v2                 bool
	}{
		{"v1 root", "/api/v1/issues", "", false},
		{"v2 root", "/api/v2/issues", "", true},
		{"under a parent", "/api/v1/issues", parent, false},
	}
	for _, route := range routes {
		if route.parent != "" {
			continue
		}
		for _, spec := range specs {
			// Check that each route reaches the spec rules rather than another request check.
			response := dispatchRequest(t, handler, http.MethodPost, route.path, map[string]any{
				"project": project, "title": "Invalid spec without a lock holder", "spec": spec.text, "force": true,
			}, "alice")
			checkRefusal(t, response, spec.code, route.v2)
		}
	}

	ctx := t.Context()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the project's lock holder: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if err := lockProjectIssueDependencies(ctx, holder, project); err != nil {
		t.Fatalf("hold the project's dependency lock: %v", err)
	}
	if err := store.LockOwner(ctx, holder, store.ProjectOwner(project)); err != nil {
		t.Fatalf("hold the project's owner lock: %v", err)
	}

	// The holder keeps both locks until the test ends. A create that needs either lock
	// cannot answer while we wait. Use only the test binary's deadline less its margin
	// so slow spec preparation does not look like a lock wait.
	for _, route := range routes {
		for _, spec := range specs {
			t.Run(route.name+"/"+spec.name, func(t *testing.T) {
				body := map[string]any{"project": project, "title": "Invalid spec", "spec": spec.text, "force": true}
				if route.parent != "" {
					body["parent"] = route.parent
				}
				request := newDispatchRequest(t, http.MethodPost, route.path, body, "alice").WithContext(t.Context())
				answered := make(chan *httptest.ResponseRecorder, 1)
				go func() {
					response := httptest.NewRecorder()
					handler.ServeHTTP(response, request)
					answered <- response
				}()
				response := testwait.Receive(t, route.name+" create with "+spec.name+" to answer while the project's dependency and owner locks are held", answered)
				checkRefusal(t, response, spec.code, route.v2)
			})
		}
	}
}

// A create that waits behind its project's owner lock goes in once the lock is let go, and stores
// its spec's task count at the spec's first version.
func TestACreateThatWaitsForItsProjectsOwnerLockStoresItsSpecsTaskCount(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	const project = "TASKS"
	createAdviceProject(t, handler, project)
	ctx := t.Context()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if err := store.LockOwner(ctx, holder, store.ProjectOwner(project)); err != nil {
		t.Fatal(err)
	}
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": "Task count", "force": true,
		"spec": "- [x] First task\n- [ ] Second task\n- [ ] Third task\n",
	}, "alice").WithContext(ctx)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answered <- response
	}()
	storetest.WaitForStatementBehind(t, database, holder, storetest.OwnerLockStatement)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the project owner lock: %v", err)
	}
	response := testwait.Receive(t, "create to answer after the project lock is released", answered)
	if response.Code != http.StatusCreated {
		t.Fatalf("create: status=%d body=%s", response.Code, response.Body)
	}
	var done, total, version int
	if err := database.Pool.QueryRow(ctx, `
		select tasks_done, tasks_total, tasks_version from issues where key = $1
	`, project+"-1").Scan(&done, &total, &version); err != nil {
		t.Fatalf("read the created issue's task count: %v", err)
	}
	if done != 1 || total != 3 || version != 1 {
		t.Fatalf("tasks_done=%d tasks_total=%d tasks_version=%d, want 1, 3, 1", done, total, version)
	}
}
