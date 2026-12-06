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
)

// The outbox's entry fence finishes a start whose entry is below the entry of the phases row of
// the step it starts (the daemon outbox's supervise, rowOfStart). For a start that names its plan
// task that row is the task's own (record.TaskRowOf), so admission's repair of a step whose entry
// its claim was never given (admit's owedOf, which sends a step's own row's entry) runs though
// another task's step of the same role started after it on the role's one claim. LEGION-208 runs
// tasks a and b, each at its tester's step, standing in testing: a's tester's row stands on entry
// 3, and b's, which started since, on entry 5. The repair's start of a's step at entry 3 resumes
// the tester's released claim and records its start; a start of b's step at entry 3, below b's own
// row, finishes unrun, which says the fence still reads the entry of the start's own task; and a
// start at entry 3 that names no plan task is fenced as before on the role's latest row
// (record.RowNamingNoTask), b's on entry 5, and finishes unrun.
//
// The fault it catches is the fence on the role's row now (its control: rowOfStart in
// internal/daemon/outbox.go returning `record.RowNamingNoTask(rows, payload.Role)` for every
// start, under which the repair's start of a's step finishes unrun at b's entry 5).
func TestTheEntryFenceOfAStartThatNamesItsTaskReadsThatTasksOwnRow(t *testing.T) {
	t.Parallel()
	steps := []string{"implementer", "tester"}
	atTester := record.TaskPlace{Kind: record.PlaceStep, Position: 2}
	for _, tc := range []struct {
		name    string
		task    string
		resumes bool
	}{
		{"the repair's start of a's step at a's entry, below b's", "a", true},
		{"a start of b's step below b's entry", "b", false},
		{"a start that names no plan task below the role's latest row", "", false},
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
				planTaskSeed{id: "a", state: record.TaskRunning, place: atTester, steps: steps},
				planTaskSeed{id: "b", state: record.TaskRunning, place: atTester, steps: steps})
			token := mustClaimToken(t, issue.Key, claim.RoleTester)
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				for _, row := range []record.PhaseRow{
					{Issue: issue.Key, Role: claim.RoleTester, Claim: token, StepTask: "a", StepPlace: 2, Entry: 3, EntryTask: "Test a.",
						EntryRaisedAt: time.Now().UTC()},
					{Issue: issue.Key, Role: claim.RoleTester, Claim: token, StepTask: "b", StepPlace: 2, Entry: 5, EntryTask: "Test b.",
						EntryRaisedAt: time.Now().UTC()},
				} {
					if err := records.PutPhase(ctx, tx, row); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatalf("write the tester's rows of %s: %v", issue.Key, err)
			}
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			machine, _, err := sup.Create(ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleTester,
				Generation: 1, State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByReleased,
				Session: "ses-tester", SessionFile: "/sessions/tester.jsonl"}, "")
			if err != nil {
				t.Fatal(err)
			}
			runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion",
				stateDir: t.TempDir(), log: quietLogger(), now: time.Now}
			start := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleTester, Generation: 1,
				Phase: phase.Testing, Entry: 3, Task: "Test a.", PlanTask: tc.task}, time.Now())
			start.ID = 57

			if err := runner.execute(ctx, start); err != nil {
				t.Fatalf("run the %s: %v", tc.name, err)
			}
			machine.Wait()
			got := machine.Claim()
			if tc.resumes {
				if got.LastStartRow != 57 || len(rt.CallsOf("Resume")) != 1 {
					t.Fatalf("the %s left the claim %s with last start %d after %d resumes, want it resumed by row 57: a's own row stands on entry 3",
						tc.name, got.State, got.LastStartRow, len(rt.CallsOf("Resume")))
				}
				return
			}
			if got.State != supervise.StateSuspended || got.LastStartRow != 0 || len(rt.CallsOf("Resume")) != 0 {
				t.Fatalf("the %s left the claim %s with last start %d after %d resumes, want it suspended, no start recorded, none: the row it is fenced on stands on entry 5",
					tc.name, got.State, got.LastStartRow, len(rt.CallsOf("Resume")))
			}
		})
	}
}
