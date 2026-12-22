package api

import (
	"context"
	"net/http"
	"strings"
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

// inEngineFact runs fn with the workflow engine's commit hooks and settles the fact before commit.
// The API harness has no admission pass to call ReturnFromChildren.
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
	_, delivered := queuedStart(t, h, parent, claim.RoleTester)
	stopped := takeStart(t, h, tester.token, parent, claim.RoleTester)
	// The outbox that hands a start to its claim tells the workflow core that the start it owed is
	// delivered, which closes that owe (the daemon's Delivered); takeStart hands the start as the
	// outbox does and tells the core nothing. So the owe is closed here, as that delivery closes it:
	// left open, it would answer the return's start of the tester "already owed" (the core's
	// awaitAgent), and the return would raise no entry.
	if delivered.OwedEffect == 0 {
		t.Fatalf("premise: the tester's start %+v carries no owed effect of the workflow core", delivered)
	}
	inEngineFact(t, h, engine, func(ctx context.Context, tx pgx.Tx) error {
		return engine.OwedStartFinished(ctx, tx, record.OwedStart{Issue: parent, OwedEffect: delivered.OwedEffect})
	})

	// Seed a wait saved by the old daemon after it ended the tester's run.
	old := entryRunOf(t, h, parent, claim.RoleTester)
	records := record.NewStore()
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		issue, err := records.Issue(ctx, tx, parent)
		if err != nil {
			return err
		}
		if _, _, err := records.EndRun(ctx, tx, old.Ref, ""); err != nil {
			return err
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

	// Before the return's task reaches the tester, the stopped round's turn reports its completion
	// at the head the record holds. Refused, with nothing moved and nothing recorded.
	before := recordedCompletions(t, h, claim.RoleTester)
	message := refused(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass",
		Commit: headSHA, Report: tester.report("test", 1)}), http.StatusConflict, "HANDOFF_STALE_ENTRY")
	for _, want := range []string{
		"the move that handed the phase out again moved the issue back",
		"nothing was recorded",
	} {
		if !strings.Contains(message, want) {
			t.Fatalf("the refusal = %q, want it to say %q", message, want)
		}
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
}
