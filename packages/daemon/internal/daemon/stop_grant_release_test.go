package daemon

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
)

func TestAStopWhoseGrantStillStandsIsReleasedAndResumed(t *testing.T) {
	t.Parallel()
	for _, row := range []string{"todo delivered", "todo missed, read by a reload", "todo missed, then its own delivery", "Backlog and todo both missed"} {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			r := newBacklogReopenRig(t)
			r.reconcile("to start the task")
			_, original, _ := r.attempts()
			if original == "" {
				t.Fatal("the task must start")
			}
			backlog := r.move("backlog")
			if row != "Backlog and todo both missed" {
				r.receive(backlog)
				if _, slot := r.read(); slot.ClosedAt != nil || r.stoppedBy() != r.issue {
					t.Fatalf("premise: the daemon ended after it recorded the stop and before it released the grant: closed %v, stopped by %q", slot.ClosedAt, r.stoppedBy())
				}
			}
			todo := r.move("todo")
			r.restart()
			r.queue.apply = func(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
				return r.w.applyTaskSnapshot(ctx, snapshot, r.client, nil)
			}
			reload := intake.IssueHint{Issue: r.issue, Reload: true}
			hints := []intake.IssueHint{reload, reload, reload, reload, reload, reload}
			switch row {
			case "todo delivered":
				hints = []intake.IssueHint{todo, reload, todo, reload, todo, reload, todo, reload}
			case "todo missed, then its own delivery":
				hints = []intake.IssueHint{reload, reload, todo, reload, todo, reload, todo, reload}
			}
			for i, hint := range hints {
				err := r.queue.reconcile(r.ctx, hint)
				if _, dbErr := r.w.pool.Exec(r.ctx, "update task_agent_launches set ended_at = coalesce(ended_at, now()), execution_ended_at = coalesce(execution_ended_at, date_trunc('milliseconds', now())) where attempt = $1::uuid", original); dbErr != nil {
					t.Fatal(dbErr)
				}
				_, slot := r.read()
				t.Logf("read %d (lifecycle %t): error %v; closed %t, release %q, attempt %q, stopped by %q", i+1, hint.Lifecycle, err, slot.ClosedAt != nil, slot.ReleaseID, slot.Attempt, r.stoppedBy())
			}
			if _, slot := r.read(); r.stoppedBy() != "" || slot.ClosedAt == nil && slot.Attempt == original {
				t.Errorf("after the person's todo: stopped by %q, grant of the old attempt still open %t", r.stoppedBy(), slot.ClosedAt == nil && slot.Attempt == original)
			}
		})
	}
}
