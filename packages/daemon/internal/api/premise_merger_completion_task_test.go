package api

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// A merger's completion is applied naming the task of the merger's own run, whatever else of the
// plan runs (completingTask: the task of record.Store.RunOfClaim), and no request names a task: the
// copy's premise that a report's task holds a run of the report's role and entry, which rules out a
// merger's report naming a task with no merge. LEGION-230's plan holds task a, at its implementer's
// step, its implementer's run open, and task m, which needs a and so merges, at its merge, the
// merger's run of no entry open there. The merger's completion is applied as m's, of the merger, on
// entry 0, and the merger's run the record holds is m's.
func TestPremiseAMergersCompletionIsOfTheTaskOfItsOwnRun(t *testing.T) {
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	const key = "LEGION-230"
	ctx, records := context.Background(), record.NewStore()
	v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
		GivenBy: "owner", GivenAt: time.Date(2026, 11, 17, 6, 0, 0, 0, time.UTC)}
	tasks := []record.PlanTask{
		{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Task a.", State: record.TaskWaiting},
		{Issue: key, Generation: 1, Task: "m", PlanVersion: 1, BlockText: "Task m.", Needs: []string{"a"}, State: record.TaskWaiting},
	}
	steps := []record.PlanStep{
		{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
		{Issue: key, Generation: 1, Task: "m", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-2"},
	}
	implementer, err := claim.NewToken(testProject, key, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	merger, err := claim.NewToken(testProject, key, claim.RoleMerger)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		for _, run := range []struct {
			task  string
			place record.TaskPlace
			token claim.Token
		}{
			{"a", record.TaskPlace{Kind: record.PlaceStep, Position: 1}, implementer},
			{"m", record.TaskPlace{Kind: record.PlaceMerge}, merger},
		} {
			id := storedTaskID(t, tx, records, key, 1, run.task)
			if err := records.MoveTask(ctx, tx, id, run.place, record.TaskRunning); err != nil {
				return err
			}
			if _, err := records.StartRun(ctx, tx, id, run.place, record.RunStart{Claim: run.token, StartedAt: at,
				Record: func(record.StepRef) record.StepRecord {
					return record.StepRecord{Task: run.task, Step: run.place.Position, Kind: run.place.Kind, Agent: string(run.token), Generation: 1, StartedAt: &at}
				}}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", key, err)
	}
	seedIssueAt(t, h, key, phase.Implementing)

	worker := newLiveClaim(t, h, key, claim.RoleMerger)
	if worker.token != merger {
		t.Fatalf("the merger's live claim is %s, want %s, the claim of the run at m's merge: this case proves nothing", worker.token, merger)
	}
	completion(t, h.complete(HandoffCompleteRequest{GrantID: worker.grant(t), Summary: "merged", Commit: "c-merge", Report: worker.report("merge", 1)}))
	fact := lastCompletion(t, facts)
	if fact.Task != "m" || fact.Role != claim.RoleMerger || fact.Claim != merger || fact.Entry != 0 {
		t.Fatalf("the merger's completion applied as task %q, role %s, claim %s, entry %d; want task m, the merger, %s, entry 0",
			fact.Task, fact.Role, fact.Claim, fact.Entry, merger)
	}
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		run, ran, err := records.RunOfClaim(ctx, tx, key, 1, merger)
		if err != nil {
			return err
		}
		if !ran || run.Ref.Task().String() != fact.Task || run.Role != claim.RoleMerger || run.Entry.Entry != fact.Entry {
			t.Fatalf("the merger's run the record holds is %+v (ran %t), want a run of task %s, of the merger, on entry %d", run, ran, fact.Task, fact.Entry)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
