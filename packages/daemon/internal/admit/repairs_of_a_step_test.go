package admit

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const twoStepsRoot, twoStepsKey = "LEGION-760", "LEGION-761"

func twoReviewerSteps(t *testing.T, pool *pgxpool.Pool, second supervise.ClaimState, uncounted bool) (claim.Token, claim.Token) {
	t.Helper()
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		t.Fatal(err)
	}
	architect, err := claim.NewToken(project, twoStepsKey, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	own, numbered := agentToken(t, twoStepsKey, "reviewer"), agentToken(t, twoStepsKey, "reviewer-2")
	at := record.TaskPlace{Kind: record.PlaceStep, Position: 2}
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := context.Background(), record.NewStore()
		v := record.PlanVersion{Issue: twoStepsKey, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: architect, GivenAt: fixedNow}
		tasks := []record.PlanTask{
			{Issue: twoStepsKey, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Do a.", State: record.TaskRunning, Place: at},
			{Issue: twoStepsKey, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Do b.", State: record.TaskRunning, Place: at},
			{Issue: twoStepsKey, Generation: 1, Task: "c", PlanVersion: 1, BlockText: "Do c.", State: record.TaskWaiting, Needs: []string{"a", "b"},
				Merges: true},
		}
		step := func(task string, position int, role string, agent claim.Agent) record.PlanStep {
			return record.PlanStep{Issue: twoStepsKey, Generation: 1, Task: task, Position: position, Role: role,
				Type: plan.BuiltinRoles()[role].Type, Agent: agent}
		}
		steps := []record.PlanStep{
			step("a", 1, "implementer", "implementer"), step("a", 2, "reviewer", "reviewer"),
			step("b", 1, "implementer", "implementer-2"), step("b", 2, "reviewer", "reviewer-2"),
			step("c", 1, "implementer", "implementer-3"),
		}
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			t.Fatalf("seed the plan of %s: %v", twoStepsKey, err)
		}
	})
	seedTreeAndMember(t, pool, twoStepsRoot, twoStepsKey, phase.Reviewing, 1, false)
	takeSlot(t, pool, twoStepsKey)
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := context.Background(), record.NewStore()
		for _, task := range []string{"a", "b"} {
			if _, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, twoStepsKey, 1, task)); err != nil {
				t.Fatalf("give task %s of %s its branch: %v", task, twoStepsKey, err)
			}
		}
		for _, run := range []struct {
			task    string
			token   claim.Token
			entry   record.RunEntry
			started time.Time
		}{
			{"a", own, record.RunEntry{Entry: 3, Task: "Review a."}, fixedNow.Add(-2 * time.Hour)},
			{"b", numbered, record.RunEntry{Entry: 5, Task: "Review b."}, fixedNow.Add(-time.Hour)},
		} {
			if run.task == "a" && uncounted {
				continue
			}
			startStepRun(t, tx, records, twoStepsKey, 1, run.task, at, run.token, run.entry, run.started)
		}
	})
	putWorkerClaimAs(t, pool, project, twoStepsRoot, twoStepsKey, own, claim.RoleReviewer, 1, supervise.StateIdle)
	markGivenEntry(t, pool, own, 3)
	putWorkerClaimAs(t, pool, project, twoStepsRoot, twoStepsKey, numbered, claim.RoleReviewer, 1, second)
	return own, numbered
}

func twoStepsEngine() *workflow.Engine {
	return workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
}

func reviewerStartsOf(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	var named []string
	for _, start := range roleStarts(t, pool, twoStepsKey, claim.RoleReviewer) {
		token, err := start.ClaimOf("legion", twoStepsKey)
		if err != nil {
			t.Fatalf("the claim a start of %s names: %v", twoStepsKey, err)
		}
		named = append(named, fmt.Sprintf("task %s, claim %s, entry %d, %q", start.PlanTask, token, start.Entry, start.Task))
	}
	return named
}

func wantsTheSecondStepsStart(t *testing.T, pool *pgxpool.Pool, numbered claim.Token, repair string) {
	t.Helper()
	starts := reviewerStartsOf(t, pool)
	if len(starts) != 1 || !strings.HasPrefix(starts[0], fmt.Sprintf("task b, claim %s, entry 5, ", numbered)) || !strings.Contains(starts[0], "Review b.") {
		t.Fatalf("%s queued the reviewer starts %q, want one: task b's, on %s, at entry 5 with b's run's work", repair, starts, numbered)
	}
}

// If this test fails because it is brittle, delete it.
func TestEachRepairStartsTheStepOfItsOwnClaimAndRow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		second    supervise.ClaimState
		uncounted bool
		repair    func(t *testing.T, pool *pgxpool.Pool, own, numbered claim.Token)
	}{
		{name: "admission's owed-entry repair", second: supervise.StateQueued,
			repair: func(t *testing.T, pool *pgxpool.Pool, _, numbered claim.Token) {
				applyFactPass(t, pool, quiet(t, 2), "converge-two-steps")
				wantsTheSecondStepsStart(t, pool, numbered, "admission's owed-entry repair")
			}},
		{name: "the boot's start of a claim whose session the daemon ended", second: supervise.StateQueued,
			repair: func(t *testing.T, pool *pgxpool.Pool, _, numbered claim.Token) {
				if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, twoStepsEngine()); err != nil {
					t.Fatalf("apply the boot: %v", err)
				}
				wantsTheSecondStepsStart(t, pool, numbered, "the boot's resume")
			}},
		{name: "the open of a run no start counted", second: supervise.StateIdle, uncounted: true,
			repair: func(t *testing.T, pool *pgxpool.Pool, own, _ claim.Token) {
				var opened []claim.Token
				if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
					if _, err := twoStepsEngine().OpenUncountedRuns(ctx, tx); err != nil {
						return err
					}
					open, err := record.NewStore().OpenRuns(ctx, tx, []string{twoStepsKey})
					for _, run := range open {
						if run.Ref.Place() == (record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2}) {
							opened = append(opened, run.Claim)
						}
					}
					return err
				}); err != nil {
					t.Fatalf("open the uncounted runs: %v", err)
				}
				if len(opened) != 1 || opened[0] != own {
					t.Fatalf("the open runs of task a's reviewer step name %v, want one on %s, the claim of that step", opened, own)
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			own, numbered := twoReviewerSteps(t, pool, tc.second, tc.uncounted)
			tc.repair(t, pool, own, numbered)
		})
	}
}

func mixedPhaseSteps(t *testing.T, pool *pgxpool.Pool) claim.Token {
	t.Helper()
	_, reviewer := twoReviewerSteps(t, pool, supervise.StateQueued, false)
	implementer := putWorkerClaim(t, pool, twoStepsRoot, twoStepsKey, claim.RoleImplementer, 1, supervise.StateIdle)
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := context.Background(), record.NewStore()
		runs, err := records.OpenRuns(ctx, tx, []string{twoStepsKey})
		if err != nil {
			t.Fatal(err)
		}
		for _, run := range runs {
			if run.Ref.Place().Task == "a" {
				if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
					t.Fatal(err)
				}
			}
		}
		task := storedTaskID(t, tx, records, twoStepsKey, 1, "a")
		at := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
		if err := records.MoveTask(ctx, tx, task, at, record.TaskRunning); err != nil {
			t.Fatal(err)
		}
		started := fixedNow.Add(-2 * time.Hour)
		if _, err := records.StartRun(ctx, tx, task, at, record.RunStart{Claim: implementer, StartedAt: started,
			Entry: record.RunEntry{Entry: 3, Task: "Implement a."}, Record: func(record.StepRef) record.StepRecord {
				return record.StepRecord{Task: "a", Step: at.Position, Kind: at.Kind, Agent: string(implementer), Generation: 1, StartedAt: &started}
			}}); err != nil {
			t.Fatal(err)
		}
		issue, err := records.Issue(ctx, tx, twoStepsKey)
		if err != nil || issue == nil {
			t.Fatalf("read the mixed-phase member: %v, recorded %t", err, issue != nil)
		}
		if err := twoStepsEngine().WriteIssue(ctx, tx, *issue); err != nil {
			t.Fatal(err)
		}
	})
	markGivenEntry(t, pool, implementer, 3)
	putWorkerTask(t, pool, implementer, 1, phase.Implementing, false)
	steppedAt(t, pool, reviewer, fixedNow.Add(-6*time.Hour))
	return reviewer
}

func TestAFactsPassKeepsOnlyTheQueuedStartOfTheSelectedTaskAndOpenRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []string{"current", "another task", "an ended run", "an earlier generation", "a held task"} {
		t.Run(tc, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			original := mixedPhaseSteps(t, pool)
			worker, entry := original, int64(5)
			if tc == "an ended run" {
				worker, entry = agentToken(t, twoStepsKey, "reviewer-3"), 6
				project, err := claim.ProjectToken(testProject)
				if err != nil {
					t.Fatal(err)
				}
				putWorkerClaimAs(t, pool, project, twoStepsRoot, twoStepsKey, worker, claim.RoleReviewer, 1, supervise.StateQueued)
			}
			var queued record.OwedStart
			inTx(t, pool, func(tx pgx.Tx) {
				ctx, records := context.Background(), record.NewStore()
				task := storedTaskID(t, tx, records, twoStepsKey, 1, "b")
				if tc == "an ended run" {
					run, found, err := records.LatestRun(ctx, tx, twoStepsKey, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 2})
					if err != nil || !found {
						t.Fatalf("read b's old run: %v, found %t", err, found)
					}
					if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
						t.Fatal(err)
					}
					at := fixedNow.Add(-time.Hour)
					replacement, err := records.StartRun(ctx, tx, task, record.TaskPlace{Kind: record.PlaceStep, Position: 2},
						record.RunStart{Claim: worker, StartedAt: at, Entry: record.RunEntry{Entry: entry, Task: "Review b again."},
							Record: func(record.StepRef) record.StepRecord {
								return record.StepRecord{Task: "b", Step: 2, Kind: record.PlaceStep, Agent: string(worker), Generation: 1, StartedAt: &at}
							}})
					if err != nil || replacement.Ref.Starts() <= run.Ref.Starts() {
						t.Fatalf("replace b's ended run: %+v, %v; want a later attempt", replacement, err)
					}
				}
				if tc == "a held task" {
					if err := recordtest.SeedHeldTask(ctx, tx, task, record.HoldEscalated); err != nil {
						t.Fatal(err)
					}
				}
				start := record.SuperviseRequest{Op: "start", Tree: twoStepsRoot, Role: claim.RoleReviewer, Claim: original,
					Generation: 1, Phase: phase.Reviewing, PlanTask: "b", Task: "Review b.", Entry: 5, RoundNamed: true}
				if tc == "another task" {
					start.PlanTask = "a"
				}
				if tc == "an earlier generation" {
					start.Generation = 0
				}
				if err := workflow.StartOrOwe(ctx, tx, records, twoStepsKey, start, fixedNow); err != nil {
					t.Fatal(err)
				}
				owed, err := records.OwedStarts(ctx, tx, testProject)
				if err != nil || len(owed) != 1 {
					t.Fatalf("read the queued start: %+v, %v; want its one row", owed, err)
				}
				queued = owed[0]
				if queued.Stands != (tc == "current") || queued.Claim != original {
					t.Fatalf("the queued start projects %+v, want its actual claim %s and a standing run only for current", queued, original)
				}
			})
			applyFactPass(t, pool, quiet(t, 2), "pass-with-queued-task-start")
			var kept bool
			if err := pool.QueryRow(context.Background(), `select exists (select 1 from outbox where id = $1)`, queued.ID).Scan(&kept); err != nil {
				t.Fatal(err)
			}
			if kept != (tc == "current") {
				t.Fatalf("the pass kept original queued row %d = %t, want %t: task/run identity, not aggregate phase, decides", queued.ID, kept, tc == "current")
			}
			starts := roleStarts(t, pool, twoStepsKey, claim.RoleReviewer)
			if tc == "a held task" {
				if len(starts) != 0 {
					t.Fatalf("the pass restarted held task b: %+v", starts)
				}
				return
			}
			if len(starts) != 1 {
				t.Fatalf("the pass left starts %+v, want b's one current start", starts)
			}
			got, err := starts[0].ClaimOf("legion", twoStepsKey)
			if err != nil || got != worker || starts[0].PlanTask != "b" || starts[0].Phase != phase.Reviewing || starts[0].Entry != entry {
				t.Fatalf("the pass left %+v on %s (%v), want b's reviewing start on %s at entry %d", starts[0], got, err, worker, entry)
			}
		})
	}
}
