package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// A pause's stop of the implementer that runs a fix beside the review arms the implementer's
// backstop, as the stop of the reviewer, the worker of the issue's phase, arms the reviewer's:
// both are workers of the issue's open steps or its running fix (workflow.OpenStepsOf and the
// fix's worker, workflow.FixWorkerRuns), and the record names the fix (record.Issue.RunningFix).
// The issue stands in reviewing on its rows (pauseRig.standAt), and a fix that runs works its own
// open run at the implementer's step, at the entry its start raised. The implementer's phases row
// records the completion of its implementing step, which the fix's start leaves in place: the
// implementer owes the fix whatever its row records (getsBackstop), where its phase alone would
// owe nothing (record.PhaseOwed). The control, kept: a fix that still reads its failed job runs at
// no entry, so the reviewer's backstop is armed alone.
func TestAPauseStopArmsTheFixsBackstop(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		state       string
		implementer int
	}{
		{name: "a fix runs beside the review", state: "running", implementer: 1},
		{name: "the control: a fix that reads its job runs at no entry", state: "reading", implementer: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newPauseRig(t, claim.RoleImplementer, claim.RoleReviewer)
			r.standAt(phase.Reviewing)
			if _, err := r.pool.Exec(r.ctx, `insert into task_fixes (issue, generation, task, fix, state, check_id, head, place, entry)
				values ($1, 1, $2, 1, $3, 'k-ci', 'c0de', 1, 3)`, pauseIssue, planwords.DefaultTask, tc.state); err != nil {
				t.Fatalf("seed fix 1 of %s %s: %v", pauseIssue, tc.state, err)
			}
			if tc.state == "running" {
				r.startFixRun(1, 3, "k-ci")
			}
			r.putPhaseRow(claim.RoleImplementer, 3, true)
			held := r.pauseLegion()

			r.mustStop(r.claim(claim.RoleImplementer, supervise.StateSuspended), supervise.PauseStop{Pause: held.ID})
			r.mustStop(r.claim(claim.RoleReviewer, supervise.StateSuspended), supervise.PauseStop{Pause: held.ID})

			if got := r.count(`select count(*) from pod_wake_backstops where issue = $1 and role = 'reviewer' and not fired`, pauseIssue); got != 1 {
				t.Fatalf("the reviewer's backstops = %d, want the one its stop armed", got)
			}
			if got := r.count(`select count(*) from pod_wake_backstops where issue = $1 and role = 'implementer' and not fired`, pauseIssue); got != tc.implementer {
				t.Fatalf("the implementer's backstops = %d, want %d", got, tc.implementer)
			}
		})
	}
}

// startFixRun opens the run a fix's start opens beside the step the rig's issue stands at: the
// implementer's run of place, the fix's place on the task default, under the implementer's own
// claim, raising entry, its record naming the check the fix is of (record.Run.FixCheck), as the
// workflow's startFix starts it (enter, startStep).
func (r *pauseRig) startFixRun(place int, entry int64, check string) {
	r.t.Helper()
	token := mustClaimToken(r.t, pauseIssue, claim.RoleImplementer)
	at := record.TaskPlace{Kind: record.PlaceStep, Position: place}
	started := time.Now().UTC().Truncate(time.Microsecond)
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := r.pauses.records.StartRun(ctx, tx, storedTaskID(r.t, tx, r.pauses.records, pauseIssue, 1, planwords.DefaultTask), at,
			record.RunStart{Claim: token, StartedAt: started, Entry: record.RunEntry{Entry: entry},
				Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{ID: workflow.StepID(pauseIssue, 1, ref.Place(), ref.Starts()), Task: planwords.DefaultTask,
						Step: place, Kind: record.PlaceStep, Role: string(claim.RoleImplementer), Agent: string(token), Generation: 1,
						StartedAt: &started, FixCheck: &check}
				}})
		return err
	}); err != nil {
		r.t.Fatalf("open the run of fix 1 of %s: %v", pauseIssue, err)
	}
}
