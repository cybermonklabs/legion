package workflow

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

const startBranchIssue = "LEGION-209"

func branchStartIssue() record.Issue {
	return record.Issue{Key: startBranchIssue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: startBranchIssue, Project: "LEGION", Title: "two copies", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "V"}
}

func startRowOf(t *testing.T, tx pgx.Tx, issue string, start record.SuperviseRequest) record.SuperviseRequest {
	t.Helper()
	row, err := queuedRow(t.Context(), tx, record.NewStore(), issue, start, stepClock)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		t.Fatal(err)
	}
	return payload.(record.SuperviseRequest)
}

func TestAStartOfATaskNamesItsBranch(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	issue := branchStartIssue()
	seedIssue(t, pool, issue)
	seedTasks(t, pool, issue.Key, 1,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskWaiting},
		planTask{id: "b", steps: []string{"reviewer"}, agents: []claim.Agent{"reviewer"}, state: record.TaskWaiting})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		for _, id := range []string{"a", "b"} {
			if _, err := record.NewStore().AssignTaskBranch(t.Context(), tx, storedTaskID(t, tx, record.NewStore(), issue.Key, 1, id)); err != nil {
				return err
			}
			records := record.NewStore()
			if err := records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, issue.Key, 1, id), stepPlace(1), record.TaskRunning); err != nil {
				return err
			}
		}
		return nil
	})
	standAsRows(t, pool, issue.Key)
	// Each task's step started, and its start wrote the run its worker runs (startStep).
	seedRun(t, pool, issue.Key, 1, "a", 1, agentClaim(t, issue.Key, "implementer"), true)
	seedRun(t, pool, issue.Key, 1, "b", 1, agentClaim(t, issue.Key, "reviewer"), true)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		for _, tc := range []struct {
			role  claim.Role
			phase phase.Phase
			want  string
		}{
			{claim.RoleImplementer, phase.Implementing, ""},
			{claim.RoleReviewer, phase.Reviewing, "legion/LEGION-209.b"},
		} {
			start := record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: tc.role, Task: "Continue.", Generation: 1, Phase: tc.phase}
			if got := startRowOf(t, tx, issue.Key, start).Branch; got != tc.want {
				t.Errorf("start of %s names branch %q, want %q", tc.role, got, tc.want)
			}
		}
		return nil
	})
}

// A start of an issue with no plan rows names no branch: the issue stands at admitted, as a
// generation with no plan rows and no task started does (seedAt).
func TestAStartOfAnIssueWithNoPlanRowsNamesNoBranch(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	issue := branchStartIssue()
	seedAt(t, pool, issue, phase.Admitted)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		start := record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer, Task: "Continue.", Generation: 1, Phase: phase.Implementing}
		if got := startRowOf(t, tx, issue.Key, start).Branch; got != "" {
			t.Errorf("start with no plan names %q, want no branch", got)
		}
		return nil
	})
}

func TestAStartOfAStepThePlanDoesNotRunIsRefused(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	issue := branchStartIssue()
	seedIssue(t, pool, issue)
	seedTasks(t, pool, issue.Key, 1,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"reviewer"}, agents: []claim.Agent{"reviewer"}, state: record.TaskRunning, place: stepPlace(1)})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		for _, id := range []string{"a", "b"} {
			if _, err := record.NewStore().AssignTaskBranch(t.Context(), tx, storedTaskID(t, tx, record.NewStore(), issue.Key, 1, id)); err != nil {
				return err
			}
		}
		start := record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleTester, Task: "Continue.", Generation: 1, Phase: phase.Testing}
		_, err := queuedRow(t.Context(), tx, record.NewStore(), issue.Key, start, stepClock)
		if err == nil || !strings.Contains(err.Error(), treeRoleToken(t, issue.Key, claim.RoleTester)) || !strings.Contains(err.Error(), string(phase.Testing)) {
			t.Errorf("start of a missing step = %v, want an error naming the tester's claim and phase", err)
		}
		return nil
	})
}

func TestEveryStartRowNamesItsStepsBranch(t *testing.T) {
	t.Parallel()
	const key, branch, dir = "LEGION-209", "legion/LEGION-209.b", "/work/legion-209.b"
	for _, kind := range []string{"first start", "transition", "move back", "retry", "fresh retry", "hand-on", "resume", "relaunch", "silence repair", "claim ready", "news only", "task joined"} {
		t.Run(kind, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			engine.cfg.WorkspaceDir = func(key string, _ ghrepo.Repository) string {
				return "/work/" + strings.ToLower(key)
			}
			at, position, role := phase.Reviewing, 2, claim.RoleReviewer
			if kind == "transition" {
				at, position = phase.Implementing, 1
			}
			if kind == "task joined" {
				position = 1
			}
			if kind == "move back" {
				role = claim.RoleImplementer
			}
			issue := stepRootOf(t, pool, key, at)
			seedSlot(t, pool, record.Slot{Issue: key, Index: 0})
			steps, agents := []string{"implementer", "reviewer"}, []claim.Agent{"implementer", "reviewer"}
			if kind == "first start" || kind == "task joined" {
				steps, agents = []string{"reviewer"}, []claim.Agent{"reviewer"}
			}
			tasks := []planTask{
				{id: "a", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, state: record.TaskWaiting},
				{id: "b", steps: steps, agents: agents, state: record.TaskWaiting},
			}
			if kind == "hand-on" {
				// h's step holds the reviewer while b's start is handed to the workflow core, which
				// holds b on its one wait for that agent (coreWait).
				tasks = append(tasks, planTask{id: "h", steps: []string{"reviewer"}, agents: []claim.Agent{"reviewer"}, state: record.TaskRunning,
					place: stepPlace(1)})
			}
			// z, needing every other task and never started, is the plan's one task that no task
			// needs, as intake requires (record.HoldPlanSinks).
			var sinks []string
			for _, task := range tasks {
				sinks = append(sinks, task.id)
			}
			tasks = append(tasks, planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-z"}, needs: sinks,
				state: record.TaskWaiting})
			seedTasks(t, pool, key, 1, tasks...)
			records := record.NewStore()
			seedRecord(t, pool, func(tx pgx.Tx) error {
				for _, id := range []string{"a", "b"} {
					if _, err := records.AssignTaskBranch(t.Context(), tx, storedTaskID(t, tx, records, key, 1, id)); err != nil {
						return err
					}
					if id == "b" && kind == "first start" {
						continue
					}
					place := stepPlace(position)
					if id == "a" {
						place = stepPlace(1)
					}
					if err := records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, key, 1, id), place, record.TaskRunning); err != nil {
						return err
					}
				}
				return nil
			})
			standAsRows(t, pool, key)
			if kind == "hand-on" {
				// b waits for the reviewer on the core's wait, and h's step leaves the reviewer with no
				// fact of the issue to settle it.
				coreWait(t, pool, engine, key, "b", stepPlace(position), role)
				seedRecord(t, pool, func(tx pgx.Tx) error {
					return records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, key, 1, "h"), stepPlace(1), record.TaskDone)
				})
			}
			if kind == "claim ready" || kind == "relaunch" || kind == "retry" || kind == "fresh retry" {
				seedRunAt(t, pool, key, 1, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: position},
					wakeTokenOf(t, key, role), record.RunEntry{Entry: 1}, stepClock, true)
			}
			switch kind {
			case "transition":
				seedTaskPRs(t, pool, key, "b")
				taskMoves(t, pool, engine, key, "b", TriggerImplementationReady, "")
			case "move back":
				taskMoves(t, pool, engine, key, "b", TriggerReviewRejected, "The review requests changes.")
			case "claim ready", "relaunch":
				token := seedPhaseWorker(t, pool, key, role, "")
				if kind == "relaunch" {
					if _, err := pool.Exec(t.Context(), `insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at)
						values ($1, 'relaunch:WORD', 'The previous pod was replaced.', now())`, token); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "supervise", "ready-reviewer",
					intake.ClaimReady{Issue: key, Role: role, Launch: 2}, engine, admissionStub{}); err != nil {
					t.Fatal(err)
				}
			case "retry", "fresh retry":
				// The operator's retry of the claim of b's open run (`legion claims retry`), which the
				// workflow core owes again to that claim (Engine.SendOwedEntryOfStep).
				result, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "api", "retry-reviewer",
					intake.RestartPhase{Issue: key, Role: role, Claim: wakeTokenOf(t, key, role), FreshSession: kind == "fresh retry"}, engine, admissionStub{})
				if err != nil || result.Refusal != nil {
					t.Fatalf("the operator's retry = %+v, %v; want it taken", result.Refusal, err)
				}
			case "task joined":
				// The join of b ended: b's step, at its first place, waited for it. The end names the
				// attempt, branch and needs that wait recorded, and is applied raw (joinEnds), so no
				// other end of the join starts the step.
				joinWaits(t, pool, key, 1, "b")
				joinEnds(t, pool, engine, key, "b")
			default:
				onTask(t, pool, engine, key, "b", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
					switch kind {
					case "first start":
						return engine.startReady(ctx, tx, issue, s.plan, TriggerImplementationReady, "")
					case "hand-on":
						// Name the issue for settlement to hand the free reviewer to b: the write names
						// the issue among the fact's writes and clears no stacked check wait, none being held.
						return engine.store.ClearStackedCheckWaits(ctx, tx, key)
					case "resume":
						_, err := engine.startSuspendedOwner(ctx, tx, suspendedOwner{scope: s, role: role, root: issue}, record.Run{})
						return err
					case "silence repair":
						return engine.repairSilence(ctx, tx, s, issue, record.RoleRun{Claim: &record.RoleClaim{}},
							record.Run{}, intake.WorkerSilent{Issue: key, Role: role, LastStep: stepClock}, stepClock)
					case "news only":
						start := record.SuperviseRequest{Op: "start", Tree: key, Role: role, Phase: phase.Reviewing, Generation: 1, News: true}
						row, err := StartRow(ctx, tx, records, key, start, stepClock)
						if err != nil {
							return err
						}
						return records.Enqueue(ctx, tx, row)
					}
					return nil
				})
			}
			if kind == "first start" {
				// The first start of b queued its join and started nothing: b's start is the one its join's end makes.
				joinEnds(t, pool, engine, key, "b")
			}
			for _, got := range superviseRowsOf(t, pool, key, "start") {
				if got.Role != role {
					continue
				}
				if got.Branch != branch {
					t.Errorf("branch = %q, want %q", got.Branch, branch)
				}
				if !got.News && (!strings.Contains(got.Task, "branch "+branch+",") || !strings.Contains(got.Task, dir)) {
					t.Errorf("task = %q, want working copy %s in %s", got.Task, branch, dir)
				}
				return
			}
			t.Fatalf("no start of %s was queued", role)
		})
	}
}
