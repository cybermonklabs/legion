package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAPauseStopOfAConfirmedOwnerStepTaskRecordsWhomTheStepReached(t *testing.T) {
	t.Parallel()
	r := newPauseRig(t, claim.RoleArchitect)
	r.standAt(phase.Accepting)
	var task, kind string
	var place int
	var starts int64
	if err := r.pool.QueryRow(r.ctx, `select task, kind, place, starts from step_starts
		where issue = $1 and run = 'open' and kind = 'step' order by place desc, starts desc limit 1`, pauseIssue).Scan(&task, &kind, &place, &starts); err != nil {
		t.Fatalf("UNKNOWN: read the open acceptance run of %s: %v", pauseIssue, err)
	}
	held := r.pauseLegion()
	c := r.claim(claim.RoleArchitect, supervise.StateSuspended)
	run := supervise.OwnerStepRun{Task: task, Kind: kind, Place: place, Starts: starts}
	c.Pending = &supervise.Delivery{ID: "outbox:9", Task: "Accept the widget.", Phase: phase.Accepting, Generation: 1, OwnerStep: &run,
		MinPluginContract: 1, QueuedAt: time.Now().Add(-time.Minute), ConfirmedAt: time.Now()}

	r.mustStop(c, supervise.PauseStop{Pause: held.ID})

	var session string
	if err := r.pool.QueryRow(r.ctx, `select owner_told_session from step_starts
		where issue = $1 and task = $2 and kind = $3 and place = $4 and starts = $5`, pauseIssue, task, kind, place, starts).Scan(&session); err != nil {
		t.Fatalf("read whom the owner step reached: %v", err)
	}
	if session != c.Session {
		t.Fatalf("after the pause's stop the owner step of run %+v reached %q, want the claim's session %q", run, session, c.Session)
	}
}
