package daemon

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

// The daemon's engine runs the task workflow from the moment openWorkflow builds it, not from
// the NATS connect. A person's todo that reaches the engine before connect, delayed behind a
// newer stop, must not clear that stop: the task workflow resumes a stopped issue only through
// the task receiver (task_reconcile.go applyTaskLifecycle), never through the issue fact.
func TestADelayedTodoAppliedBeforeConnectKeepsTheNewerStop(t *testing.T) {
	t.Parallel()
	const key = "CAPTURE-1"
	pool := isolatedOutboxPool(t)
	w := bootRuntimeOn(t, pool, func(rw http.ResponseWriter, r *http.Request) {
		if !servedBootCall(t, rw, r, "CAPTURE") {
			t.Errorf("unexpected Dispatch request %s %s", r.Method, r.URL)
			http.NotFound(rw, r)
		}
	})
	if w.consumers == nil || w.taskIssues == nil {
		t.Fatal("the rig did not open the daemon's task workflow")
	}
	seedTickIssue(t, pool, record.Issue{
		Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "CAPTURE",
		Title: key, Tree: key, Phase: phase.Admitted, Generation: 1, Status: "backlog", Rank: "A",
		HandedOver: true, LastDispatchSeq: 5,
	})
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := w.records.MarkStopped(ctx, tx, []string{key}, key)
		return err
	}); err != nil {
		t.Fatalf("stop %s: %v", key, err)
	}

	// The person's move to todo at seq 6 reaches the daemon at seq 7, after the stop was taken.
	todo := intake.DispatchIssue{Key: key, Seq: 7, Type: "issue.status_changed", Status: "todo", Title: key, Rank: "A",
		HandedOver: true, Labels: []string{"legion"}, PersonActor: "sami", StatusChanged: true, StatusMoveSeq: 6}
	if _, err := intake.ApplyFact(t.Context(), w.pool, "dispatch", "delayed-todo:"+key, todo, w.handlers...); err != nil {
		t.Fatalf("apply the delayed todo before connect: %v", err)
	}

	var stoppedBy string
	if err := pool.QueryRow(t.Context(), `select stopped_by from issues where key = $1`, key).Scan(&stoppedBy); err != nil {
		t.Fatalf("read the stop of %s: %v", key, err)
	}
	if stoppedBy != key {
		t.Fatalf("after a delayed todo applied before connect, %s is stopped by %q, want %q: the engine took the old-flow resume of the issue fact",
			key, stoppedBy, key)
	}
}
