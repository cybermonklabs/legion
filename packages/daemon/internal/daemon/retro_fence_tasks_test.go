package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// TestADeliveryOfATasksRetroIsStaleWhileAnotherTasksRetroRuns holds that, while task b's retro
// runs beside b's merge on the implementer's claim, a start or a delivery that names task a's
// retro on that same claim no longer stands, and b's own retro keeps its delivery. a and b each
// merge by themselves, and the one implementer that worked both runs each task's retro. Each row
// leaves a's retro in one state: not started, a waiting at its merge; and ended, a merged and its
// retro reported. Each fence is asked on its own, for each kind of retro delivery: a turn of the
// retro kept on its phase entry (phase retro, entry 3), and the retro's start of no phase (its
// run, record.SuperviseRequest.RetroRun):
//   - the outbox's fence of a start row (outboxStartStands, and the retro start's retroHolds);
//   - the supervisor's fence of a held delivery (workflowRuntime.stepStands and
//     retroAfterCloseHolds).
//
// The faults it catches are retro reads that are not the named task's own: a fence that finds a's
// retro not open and takes any open retro run of the claim, which holds a's turn on b's run (its
// control: stepStandsIn without its check of the task of the claim's run, under which the outbox's
// turn of a's retro stands); and the one open retro of the run read in place of the named task's,
// each control failing its own fence alone: in stepStandsIn (the outbox's turn of a's retro
// stands; the supervisor's still drops it, by the task of the claim's run), in retroHolds (the
// outbox's start of a's retro stands) and in retroAfterCloseHolds (the supervisor's delivery of
// a's retro stands).
func TestADeliveryOfATasksRetroIsStaleWhileAnotherTasksRetroRuns(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		ended bool
	}{
		{name: "a's retro not started", ended: false},
		{name: "a's retro ended", ended: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			issue := seedRetroBesideMerge(t, pool, records, row.ended)
			implementer := mustClaimToken(t, issue.Key, claim.RoleImplementer)
			runtime := &workflowRuntime{pool: pool, records: records}
			runner := &outbox{log: quietLogger(), pool: pool, records: records}
			for _, task := range []struct {
				id    string
				wants bool
			}{{"a", false}, {"b", true}} {
				t.Run("the outbox's turn of task "+task.id+"'s retro", func(t *testing.T) {
					var stands bool
					if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
						var err error
						stands, err = outboxStartStands(ctx, tx, records, issue.Key, implementer, record.SuperviseRequest{Op: "start",
							Role: claim.RoleImplementer, Phase: phase.Retro, Generation: issue.Generation, PlanTask: task.id, Entry: 3,
							Task: "Carry the retro on."})
						return err
					}); err != nil {
						t.Fatal(err)
					}
					if stands != task.wants {
						t.Fatalf("the outbox's start of task %s's retro turn on %s stands = %t, want %t", task.id, implementer, stands, task.wants)
					}
				})
				t.Run("the outbox's start of task "+task.id+"'s retro", func(t *testing.T) {
					payload := record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer, Generation: issue.Generation,
						RetroRun: issue.Generation, PlanTask: task.id, Task: retroTaskLine(issue)}
					retro, err := runner.retroHolds(ctx, mustOutboxRow(t, issue.Key, payload, time.Now()), payload, issue, implementer)
					if err != nil {
						t.Fatal(err)
					}
					if (retro != nil) != task.wants || retro != nil && retro.Task != task.id {
						t.Fatalf("the outbox's start of task %s's retro on %s holds %+v, want held %t on that task's own retro",
							task.id, implementer, retro, task.wants)
					}
				})
				t.Run("the supervisor's turn of task "+task.id+"'s retro", func(t *testing.T) {
					stands, err := runtime.stepStands(ctx, supervise.Claim{Issue: issue.Key, Role: claim.RoleImplementer, Token: implementer},
						supervise.Delivery{ID: "outbox:1", Phase: phase.Retro, Generation: issue.Generation, PlanTask: task.id, Entry: 3})
					if err != nil {
						t.Fatal(err)
					}
					if stands != task.wants {
						t.Fatalf("the supervisor's delivery of task %s's retro turn to %s stands = %t, want %t", task.id, implementer, stands, task.wants)
					}
				})
				t.Run("the supervisor's delivery of task "+task.id+"'s retro", func(t *testing.T) {
					holds, err := runtime.retroAfterCloseHolds(ctx, issue.Key,
						supervise.RetroRef{Run: supervise.RetroRun(issue.Generation), Task: task.id})
					if err != nil {
						t.Fatal(err)
					}
					if holds != task.wants {
						t.Fatalf("the supervisor's delivery of task %s's retro to %s holds = %t, want %t", task.id, implementer, holds, task.wants)
					}
				})
			}
		})
	}
}

// seedRetroBesideMerge records LEGION-208 in merging, whose plan holds a and b, each an
// implementer's step of the one implementer that no task needs, so each merges by itself, and n, a
// done step a needs, so the plan records needs. b stands at its merge, its merge run open on the
// merger's claim and its retro open beside it on the implementer's claim, run and record, at entry
// 3. Where ended says so, a is done at its merge and its retro, at entry 2, ended by its report;
// otherwise a waits at its merge with no retro started.
func seedRetroBesideMerge(t *testing.T, pool *store.Pool, records record.Store, ended bool) record.Issue {
	t.Helper()
	const key = "LEGION-208"
	issue := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: key,
		Title: "two merges", Phase: phase.Merging, Generation: 1, Status: "in_progress", Rank: "00000"}
	now := time.Now().UTC().Truncate(time.Microsecond)
	aState := record.TaskRunning
	if ended {
		aState = record.TaskDone
	}
	version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
		GivenBy: mustClaimToken(t, key, claim.RoleArchitect), GivenAt: now}
	merge := record.TaskPlace{Kind: record.PlaceMerge}
	tasks := []record.PlanTask{
		{Issue: key, Generation: 1, PlanVersion: 1, Task: "a", BlockText: "Change a.", Needs: []string{"n"}, State: aState, Place: merge},
		{Issue: key, Generation: 1, PlanVersion: 1, Task: "b", BlockText: "Change b.", State: record.TaskRunning, Place: merge},
		{Issue: key, Generation: 1, PlanVersion: 1, Task: "n", BlockText: "Change n.", State: record.TaskDone,
			Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
	}
	implementer := claim.RoleAgentName(claim.RoleImplementer)
	steps := []record.PlanStep{
		{Issue: key, Generation: 1, Task: "a", Position: 1, Role: string(claim.RoleImplementer), Type: "implementation", Agent: implementer},
		{Issue: key, Generation: 1, Task: "b", Position: 1, Role: string(claim.RoleImplementer), Type: "implementation", Agent: implementer},
		{Issue: key, Generation: 1, Task: "n", Position: 1, Role: string(claim.RoleImplementer), Type: "implementation",
			Agent: claim.NumberedAgentName(claim.RoleImplementer, claim.FirstAgentNumber)},
	}
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPlan(ctx, tx, version, tasks, steps)
	}); err != nil {
		t.Fatalf("record the plan of %s: %v", key, err)
	}
	putOutboxIssue(t, pool, records, issue)
	retroAgent := mustClaimToken(t, key, claim.RoleImplementer)
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.MarkRunStarted(ctx, tx, key, 1, key, now.Add(-24*time.Hour), true); err != nil {
			return err
		}
		start := func(task string, place record.TaskPlace, token claim.Token, role claim.Role, entry int64) (record.Run, error) {
			return records.StartRun(ctx, tx, storedTaskID(t, tx, records, key, 1, task), place, record.RunStart{Claim: token, StartedAt: now,
				Entry: record.RunEntry{Entry: entry}, Record: func(record.StepRef) record.StepRecord {
					return record.StepRecord{Task: task, Kind: place.Kind, Role: string(role), Agent: string(token), Generation: 1, StartedAt: &now}
				}})
		}
		retro := func(task string, entry int64) (record.Run, error) {
			ref := record.TaskRetroKey{Issue: key, Generation: 1, Task: task}
			if err := records.MarkTaskRetroStarted(ctx, tx, ref, now); err != nil {
				return record.Run{}, err
			}
			if err := records.OpenTaskRetro(ctx, tx, ref, issue.Tree, now, now.Add(workflow.RetroAfterCloseBound), retroAgent, entry); err != nil {
				return record.Run{}, err
			}
			return start(task, record.TaskPlace{Kind: record.PlaceRetro}, retroAgent, claim.RoleImplementer, entry)
		}
		if ended {
			run, err := retro("a", 2)
			if err != nil {
				return err
			}
			if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			}
			if _, _, err := records.EndTaskRetro(ctx, tx, record.TaskRetroKey{Issue: key, Generation: 1, Task: "a"}, now,
				record.RetroOutcomePassed, record.RetroEndReport); err != nil {
				return err
			}
		}
		if _, err := start("b", merge, mustClaimToken(t, key, claim.RoleMerger), claim.RoleMerger, 1); err != nil {
			return err
		}
		_, err := retro("b", 3)
		return err
	}); err != nil {
		t.Fatalf("record b's retro beside its merge on %s: %v", key, err)
	}
	return issue
}
