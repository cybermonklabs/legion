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

// TestReviewForcedCreateAgainstItsLockPeers puts a create under X and one write that takes X's
// owner lock beside another advisory lock in the opposite order into the one interleaving where
// both hold one lock and wait for the other's, by holding X's owner lock in a transaction of the
// test's own until both writes queue behind it. Each write must answer a success or a refusal,
// never a 5xx: a deadlock that Postgres breaks answers 500.
//
//   - rank move of X: a PATCH with a rank takes the project's rank lock, then X's owner lock
//     exclusive; the create takes the project's owner lock, then X's shared, then the rank lock.
//     The create queues on X first, so it is granted X first once the hold ends.
//   - thread on X marked read: the mark takes X's owner lock exclusive, then the project's; the
//     create takes the project's, then X's shared. The mark queues on X first.
func TestReviewForcedCreateAgainstItsLockPeers(t *testing.T) {
	t.Parallel()
	for _, peer := range []string{"rank move of X", "thread on X marked read"} {
		t.Run(peer, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig := newListedRuleRig(t)
			x := rig.fileIn(t, ruleProject, "X", "in_progress", "")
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
			createWrite := func(handler http.Handler) *httptest.ResponseRecorder {
				return dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
					"project": ruleProject, "title": "Child of X", "parent": x, "force": true,
				}, "alice")
			}
			hold, err := rig.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the hold: %v", err)
			}
			defer hold.Rollback(ctx)
			if err := store.LockOwners(ctx, hold, store.IssueOwner(x)); err != nil {
				t.Fatalf("hold X's owner lock: %v", err)
			}
			first, second := createWrite, peerWrite
			firstName, secondName := "the create", peer
			if peer == "thread on X marked read" {
				first, second = peerWrite, createWrite
				firstName, secondName = peer, "the create"
			}
			start := func(name string, write func(http.Handler) *httptest.ResponseRecorder) <-chan *httptest.ResponseRecorder {
				handler, pid := oneConnectionHandler(t, rig.deps)
				answered := make(chan *httptest.ResponseRecorder, 1)
				go func() { answered <- write(handler) }()
				queuedOn(t, ctx, hold, pid, name, answered)
				return answered
			}
			firstAnswer := start(firstName, first)
			secondAnswer := start(secondName, second)
			if err := hold.Commit(ctx); err != nil {
				t.Fatalf("commit the hold: %v", err)
			}
			for name, answered := range map[string]<-chan *httptest.ResponseRecorder{firstName: firstAnswer, secondName: secondAnswer} {
				response := testwait.Receive(t, name+" to answer", answered)
				if response.Code >= 500 {
					t.Errorf("%s answered %d: %.400s", name, response.Code, response.Body.String())
				}
			}
		})
	}
}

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

// TestReviewForcedReopenAgainstItsLockPeers is the same forced interleaving for a reopen of C, a
// closed child of X, which takes the owner lock of every issue above C, X included, in its one
// sorted lock call: against a rank move of X, and against a mark of a thread on X read. The reopen
// queues on X first, so it is granted X first once the hold ends.
func TestReviewForcedReopenAgainstItsLockPeers(t *testing.T) {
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
