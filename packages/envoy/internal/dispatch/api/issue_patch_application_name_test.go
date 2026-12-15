package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A PATCH names its waits only under the test hooks, with its invocation's name - the writer's
// prefix, the server's boot id and the invocation's seq - while a waiter needs to distinguish it
// from other writers of the same owner. The name ends with the wait, not the connection.
func TestIssuePatchNamesItsTransactionOnlyUnderTestHooks(t *testing.T) {
	t.Parallel()
	for _, hooks := range []bool{false, true} {
		t.Run(strconv.FormatBool(hooks), func(t *testing.T) {
			handler, database, deps := newTestServer(t, testServerOptions{documentClock: clocktest.Held()})
			issue := createInteractionIssue(t, handler, "NAME", "Before the PATCH", "A spec.\n")
			callStore, pid := oneConnectionStore(t, deps)
			ctx := context.Background()
			const ownName = "issue-patch-connection"
			if _, err := callStore.Pool.Exec(ctx, `select set_config('application_name', $1, false)`, ownName); err != nil {
				t.Fatalf("set the connection's own application_name: %v", err)
			}
			callDeps := deps
			callDeps.Store, callDeps.TestHooksEnabled, callDeps.TestBootID = callStore, hooks, namedBoot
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
			want := regexp.MustCompile(`^` + regexp.QuoteMeta(ownName) + `$`)
			if hooks {
				want = invocationName(IssuePatchApplicationName, namedBoot)
			}
			if !want.MatchString(name) {
				t.Fatalf("with TestHooksEnabled=%t, the queued PATCH application_name = %q, want %s", hooks, name, want)
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("release the issue's owner lock: %v", err)
			}
			response := testwait.Receive(t, "the PATCH's answer once its owner lock is released", answered)
			if response.Code != http.StatusOK {
				t.Fatalf("the PATCH answered %d: %s", response.Code, response.Body.String())
			}
			var afterPID uint32
			if err := callStore.Pool.QueryRow(ctx, `select pg_backend_pid(), current_setting('application_name')`).Scan(&afterPID, &name); err != nil {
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
