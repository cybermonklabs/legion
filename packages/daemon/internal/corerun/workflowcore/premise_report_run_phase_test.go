package workflowcore_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// A state the real loader builds for a merger's report holds three facts the copy's report premise
// rests on (E4): the report's claim is non-empty and a run of the issue holds it; every run records
// a phase that is not "" and is never "held"; and no place of any task's line has the phase "held".
// Task m, the plan's one task that merges, stands at its merge, the merger's run open there under the
// merger's claim; m needs default, the task the seed at merging writes, so m is the one task of the
// plan no task needs, and the plan records needs, so it is not held (record.SinksHold). The state is loaded
// as the completion route loads it, with that claim as the report's (corerun/workflowcore/load.go
// runs, RunOfClaim). Each assertion counts what it checks, so a load that surfaced no run, or a line
// of no place, fails rather than passing over nothing.
func TestPremiseAReportsRunRecordsAStepPhaseNeverHeld(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Merging, nil)
	merger := claim.Token("legion-legion-legion-208-merger")
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		return putContractPlan(ctx, tx, false, contractTask{id: "m", needs: []string{"default"}, roles: []string{"implementer", "reviewer"}})
	})
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if err := standTask(ctx, tx, "m", contractMerge, record.TaskRunning); err != nil {
			return err
		}
		id, err := recordtest.TaskOf(ctx, tx, record.NewStore(), issueKey, 7, "m")
		if err != nil {
			return err
		}
		_, err = record.NewStore().StartRun(ctx, tx, id, contractMerge, record.RunStart{Claim: merger, StartedAt: epoch,
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{Task: "m", Kind: record.PlaceMerge, Role: string(claim.RoleMerger), Agent: string(merger),
					Generation: 7, StartedAt: new(epoch)}
			}})
		return err
	})
	s := r.load(workflow.NewReport(ms(epoch), workflow.Report{Key: "handoff:LEGION-208:merger", Claim: string(merger), Role: string(claim.RoleMerger)}))

	heldBy := 0
	places := 0
	for _, task := range s.Tasks {
		for i, step := range task.Line {
			places++
			if step.Phase == workflow.Phase(phase.Held) {
				t.Errorf("task %q's place %d loads the phase held, which no step runs as", task.ID, i+1)
			}
		}
	}
	if places == 0 {
		t.Fatalf("the loaded tasks %+v hold no place: this case proves nothing", s.Tasks)
	}
	if len(s.Runs) == 0 {
		t.Fatalf("the load surfaced no run; want the merger's open run at m's merge: this case proves nothing")
	}
	for _, run := range s.Runs {
		if run.Claim == "" {
			t.Errorf("run %+v loads with no claim", run)
		}
		if run.Phase == "" || run.Phase == workflow.Phase(phase.Held) {
			t.Errorf("run %+v records the phase %q, want a step's phase that is never held", run, run.Phase)
		}
		if run.Claim == string(merger) {
			heldBy++
		}
	}
	if heldBy == 0 {
		t.Fatalf("no loaded run holds the report's claim %s; want the merger's open run at m's merge", merger)
	}
}
