package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A PATCH names its transaction only under the test hooks, while a waiter needs to distinguish
// it from other writers of the same owner. The name ends with the transaction, not the connection.
func TestIssuePatchNamesItsTransactionOnlyUnderTestHooks(t *testing.T) {
	t.Parallel()
	for _, hooks := range []bool{false, true} {
		t.Run(strconv.FormatBool(hooks), func(t *testing.T) {
			handler, database, deps := newTestServer(t, testServerOptions{documentClock: clocktest.Held()})
			issue := createInteractionIssue(t, handler, "NAME", "Before the PATCH", "A spec.\n")
			// The PATCH is served on the request store, over one connection of its own, as every
			// route is (api.Register refuses the system store as Deps.Store): its backend is the one
			// the PATCH queues on, and statements on it carry a viewer, as a request's do.
			oneConnection, _ := oneConnectionStore(t, deps)
			callStore := testDeps(t, oneConnection).Store
			pid := requestBackend(t, callStore)
			ctx := context.Background()
			viewed := store.WithViewer(ctx, model.Viewer{})
			const ownName = "issue-patch-connection"
			if _, err := callStore.Pool.Exec(viewed, `select set_config('application_name', $1, false)`, ownName); err != nil {
				t.Fatalf("set the connection's own application_name: %v", err)
			}
			callDeps := deps
			callDeps.Store, callDeps.TestHooksEnabled = callStore, hooks
			callHandler := http.NewServeMux()
			testcleanup.Add(t, Register(callHandler, t.Context(), callDeps).Wait)

			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the issue lock's holder: %v", err)
			}
			defer holder.Rollback(ctx)
			if err := store.LockOwner(ctx, holder, store.IssueOwner(issue.Key)); err != nil {
				t.Fatalf("hold the issue's owner lock: %v", err)
			}
			request := newDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"title": "After the PATCH"}, "alice")
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				response := httptest.NewRecorder()
				callHandler.ServeHTTP(response, request)
				answered <- response
			}()
			if response, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
				t.Fatalf("the PATCH answered %d before its backend queued behind the issue's owner lock: %s", response.Code, response.Body.String())
			}
			var name string
			if err := database.Pool.QueryRow(ctx, `
				select application_name from pg_stat_activity where datname = current_database() and pid = $1
			`, pid).Scan(&name); err != nil {
				t.Fatalf("read the queued PATCH's application_name: %v", err)
			}
			want := ownName
			if hooks {
				want = IssuePatchApplicationName
			}
			if name != want {
				t.Fatalf("with TestHooksEnabled=%t, the queued PATCH application_name = %q, want %q", hooks, name, want)
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("release the issue's owner lock: %v", err)
			}
			response := testwait.Receive(t, "the PATCH's answer once its owner lock is released", answered)
			if response.Code != http.StatusOK {
				t.Fatalf("the PATCH answered %d: %s", response.Code, response.Body.String())
			}
			var afterPID uint32
			if err := callStore.Pool.QueryRow(viewed, `select pg_backend_pid(), current_setting('application_name')`).Scan(&afterPID, &name); err != nil {
				t.Fatalf("read the connection after the PATCH committed: %v", err)
			}
			if afterPID != pid {
				t.Fatalf("the post-commit read used backend %d, want the PATCH's backend %d", afterPID, pid)
			}
			if name != ownName {
				t.Fatalf("after the PATCH committed, its connection application_name = %q, want its own %q", name, ownName)
			}
		})
	}
}
