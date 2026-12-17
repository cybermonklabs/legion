package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// parent_status_deadlock_forced_test.go forces the one interleaving where two writes that take the
// owner lock of an issue X could each hold one lock and wait for the other's, by holding X's owner
// lock in a transaction of the test's own until both writes queue behind it. Each write must then
// answer a success or a refusal, never a 5xx: a deadlock that Postgres breaks answers 500.
//
// A create under X takes no owner lock of X or of any issue above it: it orders itself against a
// close of one of them on the deployment dependency lock, the first lock both take
// (TestACreateUnderAnIssueTakesNoOwnerLockOfIt). A reopen below X does take X's owner lock, in the
// PATCH's one sorted owner-lock call, after its dependency and rank locks, as every write keeps
// them; this file holds that it still meets a rank move of X and a mark of a thread on X read
// without a deadlock.

// queuedOn waits until the backend pid waits on a lock that hold owns, and fails t if the write
// answers before it does.
func queuedOn(t *testing.T, ctx context.Context, hold pgx.Tx, pid uint32, name string, answered <-chan *httptest.ResponseRecorder) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("%s to wait on the test's hold of X", name), func() bool {
		select {
		case response := <-answered:
			t.Fatalf("%s answered %d before it waited on the hold: %.300s", name, response.Code, response.Body.String())
		default:
		}
		queued, err := storetest.QueuedBehind(ctx, hold, pid)
		if err != nil {
			t.Fatal(err)
		}
		return queued
	})
}

// TestAReopenBelowAnIssueAndAWriteThatLocksThatIssueEndWithoutADeadlock: a reopen of C, a closed
// child of X, takes the owner lock of every issue above C, X included, in its one sorted lock
// call. Against a rank move of X, which takes the project's rank lock and then X's owner lock, and
// against a mark of a thread on X read, which takes X's owner lock and then the project's, the
// reopen queues on X first, so it is granted X first once the test's hold ends; both writes answer
// a success or a refusal, never a 5xx.
func TestAReopenBelowAnIssueAndAWriteThatLocksThatIssueEndWithoutADeadlock(t *testing.T) {
	t.Parallel()
	for _, peer := range []string{"rank move of X", "thread on X marked read"} {
		t.Run(peer, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig := newListedRuleRig(t)
			x := rig.fileIn(t, ruleProject, "X", "in_progress", "")
			c := rig.fileIn(t, ruleProject, "C", "done", x)
			var peerWrite func(handler http.Handler) *httptest.ResponseRecorder
			switch peer {
			case "rank move of X":
				y := rig.fileIn(t, ruleProject, "Y", "todo", "")
				peerWrite = func(handler http.Handler) *httptest.ResponseRecorder {
					return dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+x, map[string]any{
						"rank": map[string]string{"after": y},
					}, "alice")
				}
			default:
				root := createThreadComment(t, rig.handler, x, map[string]any{"body": "Ready?"}, "alice")
				reply := sessionComment(t, rig.handler, "/api/v1/issues/"+x+"/comments", map[string]any{"body": "Yes.", "reply_to": root.ID})
				peerWrite = func(handler http.Handler) *httptest.ResponseRecorder {
					return markThreadRead(t, handler, "alice", root.ID, reply.CreatedAt)
				}
			}
			reopen := func(handler http.Handler) *httptest.ResponseRecorder {
				return dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+c, map[string]any{"status": "todo"}, "alice")
			}
			hold, err := rig.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the hold: %v", err)
			}
			defer hold.Rollback(ctx)
			if err := store.LockOwners(ctx, hold, store.IssueOwner(x)); err != nil {
				t.Fatalf("hold X's owner lock: %v", err)
			}
			start := func(name string, write func(http.Handler) *httptest.ResponseRecorder) <-chan *httptest.ResponseRecorder {
				handler, pid := oneConnectionHandler(t, rig.deps)
				answered := make(chan *httptest.ResponseRecorder, 1)
				go func() { answered <- write(handler) }()
				queuedOn(t, ctx, hold, pid, name, answered)
				return answered
			}
			reopenAnswer := start("the reopen", reopen)
			peerAnswer := start(peer, peerWrite)
			if err := hold.Commit(ctx); err != nil {
				t.Fatalf("commit the hold: %v", err)
			}
			for name, answered := range map[string]<-chan *httptest.ResponseRecorder{"the reopen": reopenAnswer, peer: peerAnswer} {
				response := testwait.Receive(t, name+" to answer", answered)
				if response.Code >= 500 {
					t.Errorf("%s answered %d: %.400s", name, response.Code, response.Body.String())
				}
			}
		})
	}
}
