package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A cancel of a release while the project is paused arms the backstop of the claim of each step
// that takes work by that step's own phases row (outbox.pausedCancel, record.StepRowOf), never the
// role's row now: with task a held or stopped at its reviewer's step beside task b's, a's reviewer
// row standing above b's at a later entry and naming another claim, the claim is b's row's; beside
// a held at its implementer's step it is b's reviewer row's too; and a plan of one task arms its
// step's row's claim, as before.
//
// The fault it catches is the claim of the role's row now (its control: pausedCancel at 7dbe43ec,
// workflow.OpenWorkers and record.WorkerClaim over every row of the issue, under which a's row's
// claim is armed for b's step).
func TestAPausedCancelArmsTheClaimOfEachOpenStepByItsOwnRow(t *testing.T) {
	t.Parallel()
	steps := []string{"implementer", "reviewer"}
	atStep := func(position int) record.TaskPlace {
		return record.TaskPlace{Kind: record.PlaceStep, Position: position}
	}
	for _, tc := range []struct {
		name  string
		tasks []planTaskSeed
		// aPlace is the place of task a's phases row.
		aPlace int
	}{
		{"a held at its reviewer's step beside b's", []planTaskSeed{
			{id: "a", state: record.TaskHeld, place: atStep(2), steps: steps},
			{id: "b", state: record.TaskRunning, place: atStep(2), steps: steps}}, 2},
		{"a stopped at its reviewer's step beside b's", []planTaskSeed{
			{id: "a", state: record.TaskStopped, place: atStep(2), steps: steps},
			{id: "b", state: record.TaskRunning, place: atStep(2), steps: steps}}, 2},
		{"a held at its implementer's step beside b's reviewer's", []planTaskSeed{
			{id: "a", state: record.TaskHeld, place: atStep(1), steps: steps},
			{id: "b", state: record.TaskRunning, place: atStep(2), steps: steps}}, 1},
		{"a plan of one task", []planTaskSeed{{id: "b", state: record.TaskRunning, place: atStep(2), steps: steps}}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Reviewing, Generation: 1, Status: "in_progress"}
			putOutboxIssue(t, pool, records, issue)
			seedPlanTasks(t, pool, records, issue, tc.tasks...)
			reviewer, other := mustClaimToken(t, issue.Key, claim.RoleReviewer), mustClaimToken(t, issue.Key, claim.RoleImplementer)
			rows := []record.PhaseRow{{Issue: issue.Key, Role: claim.RoleReviewer, Claim: reviewer, StepTask: "b", StepPlace: 2, Entry: 3,
				EntryRaisedAt: time.Now().UTC()}}
			if tc.aPlace > 0 {
				role := claim.Role(steps[tc.aPlace-1])
				rows = append(rows, record.PhaseRow{Issue: issue.Key, Role: role, Claim: other, StepTask: "a", StepPlace: tc.aPlace, Entry: 5,
					EntryRaisedAt: time.Now().UTC()})
			}
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				for _, row := range rows {
					if err := records.PutPhase(ctx, tx, row); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatalf("write the phases rows of %s: %v", issue.Key, err)
			}
			runner := &outbox{records: records, project: "legion", now: time.Now}
			var workers []claim.Token
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				workers, err = runner.pausedCancel().OpenWorkers(ctx, tx, issue.Key)
				return err
			}); err != nil {
				t.Fatalf("read the workers of %s's open steps: %v", issue.Key, err)
			}
			if want := []claim.Token{reviewer}; !slices.Equal(workers, want) {
				t.Fatalf("the paused cancel arms the claims %v, want %v: the claim b's own reviewer row names", workers, want)
			}
		})
	}
}

// A start the outbox runs is finished, beside another task's step of the issue's phase, where it
// starts a held or a stopped task's step, by the fences every start of a role meets (the daemon
// outbox's supervise): the promotion's start of a member's other role, which names no plan task
// (admit's startMidPhaseMembers), of the role of task a's step stopped at the implementer's beside
// task b at its tester's, LEGION-208 standing unheld in testing, finishes at the fence of a stopped
// step's role (stoppedStepsRoleStart) and resumes nothing, while the same start of the tester,
// whose step b's takes work, resumes it; and a start of a's tester's step that names a, stopped at
// it beside b at its own, which admission's repair of a fenced start keeps since it stands in the
// issue's phase (admit's finishFencedStarts), finishes at the start fence that judges its plan task
// (record.Issue.HoldsStart), while the same start of b's resumes the tester.
//
// It proves the two admission sites that name no task's own standing leave the outbox's fences to
// finish such a start; their faults are the fences' own (TestAStartOfAStoppedStepsRoleFinishesThoughAnotherTaskKeepsTheIssueUnheld,
// TestAStartRowOfAHeldOrStoppedTasksMergeIsJudgedByItsPlanTask).
func TestAStartOfAStoppedTasksStepBesideAnotherTasksStepFinishesAtTheOutbox(t *testing.T) {
	t.Parallel()
	steps := []string{"implementer", "tester"}
	atStep := func(position int) record.TaskPlace {
		return record.TaskPlace{Kind: record.PlaceStep, Position: position}
	}
	for _, tc := range []struct {
		name    string
		aPlace  int
		role    claim.Role
		task    string
		resumes bool
	}{
		{"the promotion's start of stopped a's implementer", 1, claim.RoleImplementer, "", false},
		{"the promotion's start of b's tester beside stopped a's implementer", 1, claim.RoleTester, "", true},
		{"a start of stopped a's tester's step beside b's", 2, claim.RoleTester, "a", false},
		{"a start of b's tester's step beside stopped a's", 2, claim.RoleTester, "b", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
				Tree: "LEGION-208", Title: "root", Phase: phase.Testing, Generation: 1, Status: "in_progress", Rank: "U"}
			putOutboxIssue(t, pool, records, issue)
			holdSlot(t, pool, issue.Key)
			seedPlanTasks(t, pool, records, issue,
				planTaskSeed{id: "a", state: record.TaskStopped, place: atStep(tc.aPlace), steps: steps},
				planTaskSeed{id: "b", state: record.TaskRunning, place: atStep(2), steps: steps})
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			token := mustClaimToken(t, issue.Key, tc.role)
			machine, _, err := sup.Create(ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: tc.role,
				Generation: 1, State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByReleased,
				Session: "ses-" + string(tc.role), SessionFile: "/sessions/" + string(tc.role) + ".jsonl"}, "")
			if err != nil {
				t.Fatal(err)
			}
			runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion",
				stateDir: t.TempDir(), log: quietLogger(), now: time.Now}
			start := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: tc.role, Generation: 1,
				Phase: phase.Testing, PlanTask: tc.task}, time.Now())
			start.ID = 57

			if err := runner.execute(ctx, start); err != nil {
				t.Fatalf("run the %s: %v", tc.name, err)
			}
			machine.Wait()
			got := machine.Claim()
			if tc.resumes {
				if got.LastStartRow != 57 || len(rt.CallsOf("Resume")) != 1 {
					t.Fatalf("the %s left the claim %s with last start %d after %d resumes, want it resumed by row 57",
						tc.name, got.State, got.LastStartRow, len(rt.CallsOf("Resume")))
				}
				return
			}
			if got.State != supervise.StateSuspended || got.LastStartRow != 0 || len(rt.CallsOf("Resume")) != 0 {
				t.Fatalf("the %s left the claim %s with last start %d after %d resumes, want it suspended, no start recorded, none",
					tc.name, got.State, got.LastStartRow, len(rt.CallsOf("Resume")))
			}
		})
	}
}
