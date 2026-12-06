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

// A start of a task names that task's branch where it is not the issue's own: the plan task the
// start names (record.SuperviseRequest.PlanTask), and for a start that names none, the task whose
// step the entry it raised runs (record.ClaimTaskOf over SuperviseRequest.Entry, on the issue's
// phases rows), never the task of the step its role's agent name runs.
func TestAStartOfATaskNamesItsBranch(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	issue := branchStartIssue()
	seedIssue(t, pool, issue)
	seedTasks(t, pool, issue.Key, 1,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskWaiting},
		planTask{id: "b", steps: []string{"reviewer"}, agents: []claim.Agent{"reviewer"}, state: record.TaskWaiting})
	seedPhase(t, pool, record.PhaseRow{Issue: issue.Key, Role: claim.RoleReviewer, Entry: 3, StepTask: "b", StepPlace: 1, EntryRaisedAt: stepClock})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		for _, id := range []string{"a", "b"} {
			if _, err := record.NewStore().AssignTaskBranch(t.Context(), tx, issue.Key, 1, id); err != nil {
				return err
			}
			if err := record.NewStore().MoveTask(t.Context(), tx, issue.Key, 1, id, stepPlace(1), record.TaskRunning); err != nil {
				return err
			}
		}
		for _, tc := range []struct {
			role     claim.Role
			phase    phase.Phase
			planTask string
			entry    int64
			want     string
		}{
			{claim.RoleImplementer, phase.Implementing, "a", 0, ""},
			{claim.RoleReviewer, phase.Reviewing, "b", 0, "legion/LEGION-209.b"},
			{claim.RoleReviewer, phase.Reviewing, "", 3, "legion/LEGION-209.b"},
		} {
			start := record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: tc.role, Task: "Continue.", Generation: 1, Phase: tc.phase,
				PlanTask: tc.planTask, Entry: tc.entry}
			if got := startRowOf(t, tx, issue.Key, start).Branch; got != tc.want {
				t.Errorf("start of %s naming task %q at entry %d names branch %q, want %q", tc.role, tc.planTask, tc.entry, got, tc.want)
			}
		}
		return nil
	})
}

func TestAStartOfAnIssueWithNoPlanRowsNamesNoBranch(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	issue := branchStartIssue()
	seedIssue(t, pool, issue)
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
			if _, err := record.NewStore().AssignTaskBranch(t.Context(), tx, issue.Key, 1, id); err != nil {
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
	for _, kind := range []string{"first start", "transition", "move back", "restart", "retry", "resume", "relaunch", "silence repair", "claim ready", "news only"} {
		t.Run(kind, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			engine.cfg.WorkspaceDir = func(key string, _ ghrepo.Repository, _ claim.Role) string {
				return "/work/" + strings.ToLower(key)
			}
			at, position, role := phase.Reviewing, 2, claim.RoleReviewer
			if kind == "transition" {
				at, position = phase.Implementing, 1
			}
			if kind == "move back" {
				role = claim.RoleImplementer
			}
			issue := stepRootOf(t, pool, key, at)
			seedSlot(t, pool, record.Slot{Issue: key, Index: 0})
			steps, agents := []string{"implementer", "reviewer"}, []claim.Agent{"implementer", "reviewer"}
			if kind == "first start" {
				steps, agents = []string{"reviewer"}, []claim.Agent{"reviewer"}
			}
			seedTasks(t, pool, key, 1,
				planTask{id: "a", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, state: record.TaskWaiting},
				planTask{id: "b", steps: steps, agents: agents, state: record.TaskWaiting})
			records := record.NewStore()
			seedRecord(t, pool, func(tx pgx.Tx) error {
				for _, id := range []string{"a", "b"} {
					if _, err := records.AssignTaskBranch(t.Context(), tx, key, 1, id); err != nil {
						return err
					}
					if id == "b" && kind == "first start" {
						continue
					}
					place := stepPlace(position)
					if id == "a" {
						place = stepPlace(1)
					}
					if err := records.MoveTask(t.Context(), tx, key, 1, id, place, record.TaskRunning); err != nil {
						return err
					}
				}
				return nil
			})
			switch kind {
			case "transition":
				taskMoves(t, pool, engine, key, "b", TriggerImplementationReady, "")
			case "move back":
				taskMoves(t, pool, engine, key, "b", TriggerReviewRejected, "The review requests changes.")
			case "claim ready", "relaunch":
				token := seedPhaseWorker(t, pool, key, role, "")
				// The reviewer's claim was given the entry of the row of b's step, which names the
				// step its ready gives work (claimsOpenStep).
				seedPhase(t, pool, record.PhaseRow{Issue: key, Role: role, Claim: token, Entry: 1, StepTask: "b", StepPlace: position, EntryRaisedAt: stepClock})
				seedGivenEntry(t, pool, token, 1)
				if kind == "relaunch" {
					if _, err := pool.Exec(t.Context(), `insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at)
						values ($1, 'relaunch:WORD', 'The previous pod was replaced.', now())`, token); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := intake.ApplyFact(t.Context(), pool, "supervise", "ready-reviewer",
					intake.ClaimReady{Issue: key, Role: role, Launch: 2}, engine, admissionStub{}); err != nil {
					t.Fatal(err)
				}
			default:
				onTask(t, pool, engine, key, "b", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
					switch kind {
					case "first start":
						return engine.startReady(ctx, tx, issue, s.plan, TriggerImplementationReady, "")
					case "restart", "retry":
						return engine.restart(ctx, tx, s, role, func(at Standing) string {
							return resumeText(s.issue, at)
						}, kind == "retry")
					case "resume":
						_, err := engine.startSuspendedOwner(ctx, tx, suspendedOwner{scope: s, role: role, root: issue}, record.PhaseRow{})
						return err
					case "silence repair":
						return engine.repairSilence(ctx, tx, s, issue, record.RoleRun{Claim: &record.RoleClaim{}},
							record.PhaseRow{Issue: key, Role: role}, intake.WorkerSilent{Issue: key, Role: role, LastStep: stepClock}, stepClock)
					case "news only":
						start := record.SuperviseRequest{Op: "start", Tree: key, Role: role, Phase: phase.Reviewing, Generation: 1, News: true, PlanTask: "b"}
						row, err := StartRow(ctx, tx, records, key, start, stepClock)
						if err != nil {
							return err
						}
						return records.Enqueue(ctx, tx, row)
					}
					return nil
				})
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

// Retry, promotion and ready can compose a new task for the first step of a next change.
// The fault is composing that task without the failed check. The same ready at step two
// is the control: a later step takes its own task, not the reason that opened the change.
func TestRecomposedStartsOfANextChangesFirstStepNameItsReason(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"retry", "retry held for children", "promotion", "ready", "ready at step two"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			position, at, role := 1, phase.Implementing, claim.RoleImplementer
			if path == "ready at step two" {
				position, at, role = 2, phase.Testing, claim.RoleTester
			}
			key := "LEGION-208"
			issue := record.Issue{Key: key, Tree: key, Repo: "acme/widgets", DefaultBranch: "main",
				GitHubRepo: "acme/widgets", Project: "LEGION", Phase: at, Generation: 2,
				NextChange: 2, Status: "in_progress", Rank: "U"}
			seedIssue(t, pool, issue)
			seedSlot(t, pool, record.Slot{Issue: key, Index: 0})
			seedStepsPlan(t, pool, key, issue.Generation, "implementer", "tester")
			seedCarriedStartReason(t, pool, issue)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return record.NewStore().MoveTask(t.Context(), tx, key, issue.Generation, "a", stepPlace(position), record.TaskRunning)
			})
			switch path {
			case "retry", "retry held for children":
				if path == "retry held for children" {
					mirrorChild(t, pool, cwChild, key, "todo", 1)
				}
				onTask(t, pool, engine, key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
					_, err := engine.retryPhase(ctx, tx, s, "An operator requested a retry.", true)
					return err
				})
				if path == "retry held for children" {
					returnsFromChildren(t, pool, engine, key)
				}
			case "promotion":
				onTask(t, pool, engine, key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
					_, err := engine.StartPromotedWorker(ctx, tx, s, role, false)
					return err
				})
			default:
				seedPhaseWorker(t, pool, key, role, "")
				applyRefusingNothing(t, pool, engine, intake.ClaimReady{Issue: key, Role: role, Launch: 2})
			}
			starts := roleStartsOf(t, pool, key, role)
			if len(starts) != 1 {
				t.Fatalf("%s queued %d starts of %s, want one", path, len(starts), role)
			}
			want := 1
			if position == 2 {
				want = 0
			}
			if got := strings.Count(starts[0].Task, startReasonCheck); got != want {
				t.Errorf("%s task names %s %d times, want %d: %q", path, startReasonCheck, got, want, starts[0].Task)
			}
		})
	}
}
