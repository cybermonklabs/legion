package workflowcore_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	engine "github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestAnOpenRetroDoesNotKeepAnotherTaskRunAlive(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Admitted, nil)
	const generation = 7
	roles := []string{"implementer", "reviewer", "acceptance"}
	retro := record.TaskPlace{Kind: record.PlaceRetro}
	a := claim.Token("legion-legion-legion-208-implementer")
	b := claim.Token("legion-legion-legion-208-implementer-2")
	started := epoch.Add(-30 * time.Minute)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if err := putContractPlan(ctx, tx, true, contractTask{id: "a", roles: roles, merges: true}, contractTask{id: "b", roles: roles, merges: true}); err != nil {
			return err
		}
		if err := standTask(ctx, tx, "a", record.TaskPlace{Kind: record.PlaceMerge}, record.TaskRunning); err != nil {
			return err
		}
		if err := standTask(ctx, tx, "b", record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
			return err
		}
		records := record.NewStore()
		for _, tc := range []struct {
			task  string
			agent claim.Token
		}{{"a", a}, {"b", b}} {
			id, err := recordtest.TaskOf(ctx, tx, records, issueKey, generation, tc.task)
			if err != nil {
				return err
			}
			if _, err := records.StartRun(ctx, tx, id, retro, record.RunStart{Claim: tc.agent, StartedAt: started,
				Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{ID: engine.StepID(issueKey, generation, ref.Place(), ref.Starts()), Task: tc.task,
						Kind: record.PlaceRetro, Role: string(claim.RoleImplementer), Agent: string(tc.agent), Generation: generation, StartedAt: &started}
				}}); err != nil {
				return err
			}
		}

		// B's merger returned, but the settle has not yet ended B's step run.
		bound := started.Add(time.Hour)
		_, err := tx.Exec(ctx, `insert into task_retros
			(issue, generation, task, tree, retro_started_at, opened_at, bound_at, agent, ended_at, outcome, ended_by)
			values ($1, $2, 'a', $1, $3, $3, $4, $5, null, '', ''),
			       ($1, $2, 'b', $1, $3, $3, $4, $6, $7, 'stopped', 'return')`, issueKey, generation, started, bound, a, b, started.Add(time.Minute))
		return err
	})

	settle := workflow.NewSettle(ms(epoch))
	loaded := r.load(settle)
	if len(loaded.OpenRuns) != 2 {
		t.Fatalf("settle loaded %v, want both tasks' retro step runs open before settlement", loaded.OpenRuns)
	}
	for _, want := range []struct {
		task  string
		claim claim.Token
		open  bool
	}{{"a", a, true}, {"b", b, false}} {
		found := false
		for _, run := range loaded.OpenRuns {
			if run.Task == want.task && run.Generation == generation && run.Claim == string(want.claim) {
				found = true
				if run.RetroOpen != want.open {
					t.Errorf("task %s loaded RetroOpen = %t, want %t; only task a's retro is open in generation %d", want.task, run.RetroOpen, want.open, generation)
				}
			}
		}
		if !found {
			t.Fatalf("settle loaded %v, want task %s's run under %s in generation %d", loaded.OpenRuns, want.task, want.claim, generation)
		}
	}

	var ends []workflow.StepRecord
	for _, effect := range workflowEffects(r.apply("settle-task-retros", settle).Effects) {
		if effect.Kind == workflow.EffectEndStep {
			ends = append(ends, effect.Step)
		}
	}
	if len(ends) != 1 || ends[0].Task != "b" || ends[0].Generation != generation || ends[0].Claim != string(b) || ends[0].Result != workflow.ResultStopped {
		t.Errorf("settle ended %+v, want only task b's over retro step stopped", ends)
	}
	const runs = `select count(*) from step_starts where issue = $1 and generation = $2 and kind = 'retro'`
	if aOpen, bEnded := r.count(runs+` and task = 'a' and run = 'open'`, issueKey, generation),
		r.count(runs+` and task = 'b' and run = 'ended'`, issueKey, generation); aOpen != 1 || bEnded != 1 {
		t.Errorf("settle left %d open retro steps for a and %d ended retro steps for b, want one each", aOpen, bEnded)
	}
}
