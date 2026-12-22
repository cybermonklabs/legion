package api

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// inEngineFact runs fn under the project barrier with the workflow engine's commit hooks and
// settles the fact before commit. The API harness has no admission pass to call ReturnFromChildren.
func inEngineFact(t *testing.T, h *harness, engine *workflow.Engine, fn func(ctx context.Context, tx pgx.Tx) error) {
	t.Helper()
	if err := store.TransactScoped(engine.OpenFact(context.Background()), h.store.Pool(), "the test's fact", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		if err := fn(ctx, tx); err != nil {
			return err
		}
		return engine.SettleFact(ctx, tx)
	}); err != nil {
		t.Fatalf("the engine's move: %v", err)
	}
}

// The return from a stored child wait must reject the tester's earlier entry at the same head.
func TestParentWaitsHoldsEveryPhaseStart(t *testing.T) {
	t.Run(staleCompletionAfterTheReturn, staleTesterCompletionAfterTheReturn)
}

const staleCompletionAfterTheReturn = "a tester's old entry is refused after a stored child wait returns at the same head"

// The old tester still serves the entry that was current when the daemon saved the wait.
// On return it must take the new entry before it can report.
func staleTesterCompletionAfterTheReturn(t *testing.T) {
	const parent, child = "LEGION-208", "LEGION-301"
	h, engine, _ := newEntryHarness(t)
	ctx := context.Background()
	h.recordIssue(record.Issue{Key: parent, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: parent,
		Project: testProject, Title: parent, Phase: phase.Implementing, Generation: 1, Status: "in_progress"})
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: parent, Repo: "acme/widgets",
			Number: 42, Branch: "legion/" + parent, HeadSHA: headSHA, CheckedHead: headSHA, Failing: []string{}})
	}); err != nil {
		t.Fatalf("record the pull request: %v", err)
	}

	// The implementer's round ends at the head, and the tester takes the testing task.
	implementer := newLiveClaim(t, h, parent, claim.RoleImplementer)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: headSHA,
		Report: implementer.report("implement", 1)}))
	assertIssuePhase(t, h, phase.Testing)
	tester := newLiveClaim(t, h, parent, claim.RoleTester)
	stopped := takeStart(t, h, tester.token, parent, claim.RoleTester)

	// Seed a wait saved by the old daemon after it ended the tester's run.
	old := entryRunOf(t, h, parent, claim.RoleTester)
	records := record.NewStore()
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		issue, err := records.Issue(ctx, tx, parent)
		if err != nil {
			return err
		}
		if _, ended, err := records.EndRun(ctx, tx, old.Ref, ""); err != nil {
			return err
		} else if !ended {
			return fmt.Errorf("the tester's run of entry %d was not open", stopped)
		}
		issue.SetChildrenWait(&record.ChildrenWait{Owner: old.Ref.Task(), Start: phase.Testing, Task: old.Entry.Given,
			TaskPull: old.Entry.GivenPull, Reason: child + " was open", Since: time.Now().UTC(), Children: []string{child}})
		return records.PutStanding(ctx, tx, *issue, record.PhaseCopy{Phase: phase.AwaitingChildren})
	}); err != nil {
		t.Fatalf("seed the stored child wait: %v", err)
	}
	assertIssuePhase(t, h, phase.AwaitingChildren)

	// The child is finished: the next pass takes the parent back.
	inEngineFact(t, h, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := record.NewStore().Issue(ctx, tx, parent)
		if err != nil {
			return err
		}
		return engine.ReturnFromChildren(ctx, tx, *issue)
	})

	// The old turn reports at the same head and step before the tester takes the returned task.
	// Its run ended at the wait, so the report must not advance the returned run or spend its key.
	before := recordedCompletions(t, h, claim.RoleTester)
	message := refused(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass",
		Commit: headSHA, Report: tester.report("test", 1)}), http.StatusConflict, "HANDOFF_NOT_CURRENT_STEP")
	const want = "the tester's completion is not of the run of step 3 of task default of LEGION-208, where the task stands; " +
		"this completion changed nothing: end this turn without completing; the daemon sends you any next task itself"
	if message != want {
		t.Fatalf("the refusal = %q, want %q", message, want)
	}
	if got := recordedCompletions(t, h, claim.RoleTester); got != before {
		t.Fatalf("%d tester completions are recorded after the refusal, want the %d there were", got, before)
	}
	assertIssuePhase(t, h, phase.Testing)
	if entry := roleEntry(t, h, parent, claim.RoleTester); entry != stopped+1 {
		t.Fatalf("the tester stands on entry %d, want the return's %d above the stopped %d", entry, stopped+1, stopped)
	}

	// The return's task reaches the tester, and the completion of its own round is taken.
	if returned := takeStart(t, h, tester.token, parent, claim.RoleTester); returned != stopped+1 {
		t.Fatalf("the tester took entry %d, want the return's %d", returned, stopped+1)
	}
	completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass on the head merged with its base",
		Verdict: "pass", Commit: headSHA, Report: tester.report("test", 2)}))
	assertIssuePhase(t, h, phase.Reviewing)
	if got := recordedCompletions(t, h, claim.RoleTester); got != before+1 {
		t.Fatalf("%d tester completions are recorded after the current entry's completion, want %d", got, before+1)
	}
}
