package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// beginOwnersStep starts a run of step 1 of key's plan `implementer:owner tester` at started,
// under the owner, its own architect, as the store keeps it (record.Store.StartRun), writing that
// plan at generation 1 first where none stands, and answers the run as the store reads it.
func beginOwnersStep(t *testing.T, pool *store.Pool, records record.Store, key string, started time.Time) record.Run {
	t.Helper()
	owner := mustClaimToken(t, key, claim.RoleArchitect)
	var run record.Run
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := records.Plan(ctx, tx, key, 1)
		if err != nil {
			return err
		}
		if stored == nil {
			steps := []record.PlanStep{
				{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: planwords.TypeImplementation, AgentKey: "owner"},
				{Issue: key, Generation: 1, Task: "a", Position: 2, Role: "tester", Type: planwords.TypeTesting},
			}
			if err := records.PutPlan(ctx, tx, record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key,
				Source: record.PlanSourceOwner, GivenBy: owner, GivenAt: started},
				[]record.PlanTask{{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: record.TaskWaiting}},
				record.NameAgents(nil, nil, nil, steps)); err != nil {
				return err
			}
			if stored, err = records.Plan(ctx, tx, key, 1); err != nil {
				return err
			}
		}
		task, found := stored.TaskOf("a")
		if !found {
			t.Fatalf("read task a of %s at generation 1: the plan holds no such task", key)
		}
		run, err = records.StartRun(ctx, tx, task.ID, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.RunStart{Claim: owner,
			StartedAt: started, Record: func(record.StepRef) record.StepRecord {
				return record.StepRecord{Task: "a", Step: 1, Kind: "step", Generation: 1}
			}})
		return err
	}); err != nil {
		t.Fatalf("start the run of %s's step 1: %v", key, err)
	}
	return run
}

// The sweep mints an owner's silence for an architect idle past the bound over a run of its issue
// that started and has not ended, past the bound too, keyed on that run: LEGION-1's architect,
// idle two hours over a run of its own step that started an hour ago, is one fact naming the
// architect; LEGION-2's, whose issue holds no open run, is none; LEGION-3's, over a run that
// started ten minutes ago, is none, since the run's own notice has had less than the bound;
// LEGION-4's, whose own session says it waits on background work, is none, and the sweep reads no
// run of its issue. A later run of LEGION-1's place, with the owner still silent, is a fact under
// another id. A phase worker's silence is minted by the same sweep, keyed on its own claim. The
// runs are the store's own (workflowRuntime.openRuns), so the fact's id names the run's actual
// place and count of starts.
//
// The control: the sweep before the owner's silence skipped every architect's claim and minted
// the tester's fact alone.
func TestTheSweepMintsAnOwnersSilenceOverAnOpenRunPastTheBound(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)
	bound := 30 * time.Minute
	idle := func(issue string, role claim.Role) supervise.Claim {
		return supervise.Claim{Token: mustClaimToken(t, issue, role), Issue: issue, Role: role, Generation: 4, State: supervise.StateIdle,
			Step: supervise.StepRecord{At: now.Add(-2 * time.Hour)}}
	}
	background := idle("LEGION-4", claim.RoleArchitect)
	background.ActivityBackground = true
	claims := []supervise.Claim{idle("LEGION-1", claim.RoleArchitect), idle("LEGION-2", claim.RoleArchitect),
		idle("LEGION-3", claim.RoleArchitect), background, idle("LEGION-5", claim.RoleTester)}
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	runs := map[string]record.Run{
		"LEGION-1": beginOwnersStep(t, pool, records, "LEGION-1", now.Add(-time.Hour)),
		"LEGION-3": beginOwnersStep(t, pool, records, "LEGION-3", now.Add(-10*time.Minute)),
		"LEGION-4": beginOwnersStep(t, pool, records, "LEGION-4", now.Add(-time.Hour)),
	}
	var minted []sweptFact
	var asked []string
	read := (&workflowRuntime{pool: pool, records: records}).openRuns
	// The supervisor's store answers the tester's read of the issues waiting on another issue
	// (issuesReleasedForWait), none here.
	s := &supervision{cfg: config.Config{WorkerSilence: bound, WorkerBackground: 4 * time.Hour}, log: quietLogger(),
		plan: plan{clock: &heldClock{at: now}}, supervisor: &supervisor{store: outboxTreeStore(t, pool)},
		applySweepFacts: func(_ context.Context, facts []sweptFact) error {
			minted = append(minted, facts...)
			return nil
		},
		openRuns: func(ctx context.Context, issues []string) (map[string]record.Run, error) {
			asked = append(asked, issues...)
			return read(ctx, issues)
		},
	}

	s.tellSilentPhaseWorkers(context.Background(), claims)
	if want := []string{"LEGION-1", "LEGION-2", "LEGION-3"}; !slices.Equal(asked, want) {
		t.Fatalf("the sweep read the open runs of %v, want %v: the idle architects whose quiet nothing explains", asked, want)
	}
	owner := claims[0]
	// The owner's silence runs from the run's start, an hour ago, later than its last step
	// (workflow.OwnerSilentSince), and the fact's id names that moment.
	wantOwner := sweptFact{ID: ownerSilentEventID(owner.Token, owner.Generation, workflow.OwnerSilentSince(owner.Step.At, runs["LEGION-1"]), runs["LEGION-1"]),
		Fact: intake.WorkerSilent{Issue: "LEGION-1", Role: claim.RoleArchitect, Generation: owner.ServingRun(), LastStep: owner.Step.At, Bound: bound}}
	tester := claims[4]
	// The tester's silence names the claim the sweep read it off, as every worker's silence does on
	// the base (intake.WorkerSilent.Claim); the owner's names none, since ownerSilent reads no claim.
	wantTester := sweptFact{ID: workerSilentEventID(tester.Token, tester.Generation, tester.Step.At),
		Fact: intake.WorkerSilent{Issue: "LEGION-5", Role: claim.RoleTester, Claim: tester.Token, Generation: tester.ServingRun(), LastStep: tester.Step.At, Bound: bound}}
	if len(minted) != 2 || minted[0] != wantTester || minted[1] != wantOwner {
		t.Fatalf("the sweep minted %+v, want the tester's silence %+v and LEGION-1's owner's %+v", minted, wantTester, wantOwner)
	}

	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		_, _, err := records.EndRun(ctx, tx, runs["LEGION-1"].Ref, "")
		return err
	}); err != nil {
		t.Fatalf("end LEGION-1's first run of its step: %v", err)
	}
	if later := beginOwnersStep(t, pool, records, "LEGION-1", now.Add(-45*time.Minute)); later.Ref.Starts() != 2 {
		t.Fatalf("the later run of LEGION-1's step = %+v, want its second", later.Ref)
	}
	minted = nil
	s.tellSilentPhaseWorkers(context.Background(), claims)
	if len(minted) != 2 || minted[1].ID == wantOwner.ID {
		t.Fatalf("the sweep over a later run of LEGION-1 minted %+v, want an owner's silence under another id than %s", minted, wantOwner.ID)
	}
}
