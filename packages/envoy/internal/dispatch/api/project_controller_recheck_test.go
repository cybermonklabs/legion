package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestControllerP0RecheckedInTheWritePhase holds the PATCH's controller checks (writeIssue) to a
// binding that changes after the PATCH arrived and before its write. The PATCH holds its project's
// owner shared from before its transaction begins through its commit (patchHold), and a change
// holds that owner across its own transaction (storeProjectController), so the change commits
// while the PATCH waits for its hold: here it is stopped inside its transaction on the binding's
// row, which the test holds, until the PATCH waits behind it. Each case has a twin that lands: the
// same PATCH with the binding left alone.
func TestControllerP0RecheckedInTheWritePhase(t *testing.T) {
	t.Parallel()
	rig := newControllerAPIRig(t, testServerOptions{})
	const project = brokerTestProject
	const second = "second-controller-session"
	rig.saySession("controller", project, brokerTestSession)
	rig.publishRevision(t, project, new(brokerTestSession), 1)
	revision := int64(1)
	parent := rig.issue(t, otherControllerProject, "P0 parent in another project", map[string]any{"priority": 0})

	for _, c := range []struct {
		name   string
		fields map[string]any
		body   map[string]any
		change func(t *testing.T) (*http.Request, *string)
	}{
		{
			name: "cleared", fields: map[string]any{"priority": 2}, body: map[string]any{"priority": 0},
			change: func(t *testing.T) (*http.Request, *string) {
				return withPerson(brokerRequest(t, http.MethodPut, controllerAPIPath(project), map[string]any{"session": nil}, "", ""), brokerTestPerson), nil
			},
		},
		{
			name: "replaced", body: map[string]any{"parent": parent.Key},
			change: func(t *testing.T) (*http.Request, *string) {
				revision++
				return rig.caller.presenting(t, http.MethodPut, controllerAPIPath(project), "daemon-"+project, map[string]any{
					"session": second, "revision": revision,
				}), new(second)
			},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := func(key string) string { return "/api/v1/issues/" + key }
			twin := rig.issue(t, project, "twin of "+c.name, c.fields)
			landed := rig.send(t, "controller", http.MethodPatch, path(twin.Key), c.body)
			requireTaken(t, "the same write with the binding left alone", landed, http.StatusOK)
			requireControllerP0Event(t, rig, decodeBody[model.Issue](t, landed), "issue.updated", brokerTestSession, controllerRoleName)

			issue := rig.issue(t, project, "target of "+c.name, c.fields)
			before := readP0Issue(t, rig.database, issue.Key)
			ctx := context.Background()
			holder, err := rig.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the binding row's holder: %v", err)
			}
			defer holder.Rollback(ctx)
			if _, err := holder.Exec(ctx, `select 1 from project_controllers where project_key = $1 for update`, project); err != nil {
				t.Fatalf("hold the binding's row: %v", err)
			}
			change, bound := c.change(t)
			changeHandler, changePID := oneConnectionHandler(t, rig.deps)
			changed := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				response := httptest.NewRecorder()
				changeHandler.ServeHTTP(response, change)
				changed <- response
			}()
			if early, replied := storetest.WaitForQueuedBehind(t, holder, changePID, changed); replied {
				t.Fatalf("the change answered %d before it queued behind the binding's row: %s", early.Code, early.Body.String())
			}
			writeHandler, writePID := oneConnectionHandler(t, rig.deps)
			write := rig.caller.presenting(t, http.MethodPatch, path(issue.Key), "controller", c.body)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				response := httptest.NewRecorder()
				writeHandler.ServeHTTP(response, write)
				answered <- response
			}()
			if waiting := storetest.WaitForStatementBehind(t, rig.database, holder, store.OwnerHoldSharedStatement); waiting != writePID {
				t.Fatalf("backend %d waits on the project's owner behind the change, want the PATCH's %d", waiting, writePID)
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("let the binding's row go: %v", err)
			}
			requireTaken(t, "the change during the write", testwait.Receive(t, "the change once the binding's row was let go", changed), http.StatusOK)
			refused := testwait.Receive(t, "the PATCH once the change committed", answered)
			if got := rig.readController(t, project).Session; !stringPointersEqual(got, bound) {
				t.Fatalf("the change did not commit during the write: GET names %q", deref(got))
			}
			requireP0Refusal(t, refused)
			requireP0IssueKept(t, rig.database, issue.Key, before)

			revision++
			rig.publishRevision(t, project, new(brokerTestSession), revision)
		})
	}
}

// A person's clear of the binding that arrives while a controller's P0 PATCH holds its project's
// owner shared waits for that hold before its own transaction begins, and both finish: the PATCH
// lands under the binding it read, and the clear commits after it. The PATCH's hold takes the
// project's owner before its issue's (patchHold), so the test holds the issue's owner, and the PATCH
// waits there holding the project's while the clear arrives; the issue is let go once the clear
// waits on its hold statement behind the PATCH.
func TestAControllerChangeWaitsOutsideForAControllersP0Write(t *testing.T) {
	t.Parallel()
	rig := newControllerAPIRig(t, testServerOptions{})
	const project = brokerTestProject
	rig.saySession("controller", project, brokerTestSession)
	rig.publishRevision(t, project, new(brokerTestSession), 1)
	issue := rig.issue(t, project, "P0 while the binding is cleared", map[string]any{"priority": 2})
	ctx := context.Background()
	holder, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the issue's holder: %v", err)
	}
	defer holder.Rollback(ctx)
	if err := store.LockOwner(ctx, holder, store.IssueOwner(issue.Key)); err != nil {
		t.Fatalf("hold the issue's owner: %v", err)
	}
	writeHandler, writePID := oneConnectionHandler(t, rig.deps)
	write := rig.caller.presenting(t, http.MethodPatch, "/api/v1/issues/"+issue.Key, "controller", map[string]any{"priority": 0})
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		writeHandler.ServeHTTP(response, write)
		answered <- response
	}()
	if early, replied := storetest.WaitForQueuedBehind(t, holder, writePID, answered); replied {
		t.Fatalf("the PATCH answered %d before it queued behind its issue's owner: %s", early.Code, early.Body.String())
	}
	clearHandler, clearPID := oneConnectionHandler(t, rig.deps)
	clear := withPerson(brokerRequest(t, http.MethodPut, controllerAPIPath(project), map[string]any{"session": nil}, "", ""), brokerTestPerson)
	cleared := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		clearHandler.ServeHTTP(response, clear)
		cleared <- response
	}()
	testwait.Until(t, "the clear to wait on its hold of the project's owner behind the PATCH", func() (string, bool) {
		select {
		case early := <-cleared:
			t.Fatalf("the clear answered %d before it waited behind the PATCH: %s", early.Code, early.Body.String())
		default:
		}
		queued, err := storetest.QueuedBehind(ctx, holder, clearPID)
		if err != nil {
			t.Fatal(err)
		}
		var query string
		if err := rig.database.Pool.QueryRow(ctx, `select query from pg_stat_activity where pid = $1 and datname = current_database()`, int32(clearPID)).Scan(&query); err != nil {
			t.Fatalf("read backend %d's statement: %v", clearPID, err)
		}
		return query, queued && query == store.OwnerHoldStatement
	})
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let the issue's owner go: %v", err)
	}
	landed := testwait.Receive(t, "the PATCH once its issue's owner was let go", answered)
	requireTaken(t, "the controller's P0 under the binding it read", landed, http.StatusOK)
	requireControllerP0Event(t, rig, decodeBody[model.Issue](t, landed), "issue.updated", brokerTestSession, controllerRoleName)
	requireTaken(t, "the person's clear once the PATCH committed", testwait.Receive(t, "the clear once the PATCH let its hold go", cleared), http.StatusOK)
	if got := rig.readController(t, project).Session; got != nil {
		t.Fatalf("the clear did not commit: GET names %q", *got)
	}
}
