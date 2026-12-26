package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestIdleOfAClaimThatOwesNothingGetsNoBackstopForATaskOfAnotherRunOrPhase(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name       string
		generation uint64
		at         phase.Phase
	}{
		{name: "it holds a task of another phase", generation: 1, at: phase.Retro},
		{name: "it holds a task of no run (generation 0)", generation: 0, at: phase.Implementing},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newPauseRig(t)
			r.standAt(phase.Implementing)
			worker := r.claim(claim.RoleImplementer, supervise.StateSuspended)
			task := undeliveredTask(c.at, 2)
			task.Generation = c.generation
			worker.ServedEntry, worker.GivenEntry, worker.Pending = 1, 2, task
			r.putClaim(worker)
			r.putPhaseRow(claim.RoleImplementer, 3, false)

			runner := &outbox{pool: r.pool, records: r.pauses.records, trees: r.st, project: "legion", backstop: time.Hour,
				now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			issue, err := runner.issue(r.ctx, pauseIssue)
			if err != nil {
				t.Fatalf("read %s as the teardown does: %v", pauseIssue, err)
			}
			if err := runner.armBackstops(r.ctx, issue); err != nil {
				t.Fatalf("arm the backstops of %s's release: %v", pauseIssue, err)
			}
			armed := r.count(`select count(*) from pod_wake_backstops where issue = $1 and role = $2 and not fired`,
				pauseIssue, string(claim.RoleImplementer))
			want := 0
			if armed != want {
				t.Errorf("the release of %s armed %d open backstops for its implementer, want %d", pauseIssue, armed, want)
			}
		})
	}
}
