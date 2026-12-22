package api

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// inEngineFact runs fn under the project barrier and settles the workflow fact before commit.
// The API harness has no admission pass to reconcile the saved wait.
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

	// Seed a child wait saved by the old daemon. Let the core settle the run and its
	// owed start together; marking the run ended directly would leave the start owed.
	old := entryRunOf(t, h, parent, claim.RoleTester)
	if stopped != 1 || old.Entry.Entry != stopped || old.Mark != record.RunOpen {
		t.Fatalf("the tester took entry %d, stored run stands on entry %d (%s); want open entry 1", stopped, old.Entry.Entry, old.Mark)
	}
	records := record.NewStore()
	inEngineFact(t, h, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := records.Issue(ctx, tx, parent)
		if err != nil {
			return err
		}
		issue.SetChildrenWait(&record.ChildrenWait{Owner: old.Ref.Task(), Start: phase.Testing, Task: old.Entry.Given,
			TaskPull: old.Entry.GivenPull, Reason: child + " was open", Since: time.Now().UTC(), Children: []string{child}})
		return records.PutStanding(ctx, tx, *issue, record.PhaseCopy{Phase: phase.AwaitingChildren})
	})
	assertIssuePhase(t, h, phase.AwaitingChildren)
	if ended := entryRunOf(t, h, parent, claim.RoleTester); ended.Ref != old.Ref || ended.Mark != record.RunEnded {
		t.Fatalf("the stored wait left the tester on entry %d (%s); want the same run ended", ended.Entry.Entry, ended.Mark)
	}

	// No child remains open: reconcile the saved start as an admission pass would.
	inEngineFact(t, h, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := records.Issue(ctx, tx, parent)
		if err != nil {
			return err
		}
		if issue == nil || !issue.WaitsOnChildren() {
			return fmt.Errorf("%s has no saved child wait", parent)
		}
		moved, err := engine.ReconcileChildrenWait(ctx, tx, *issue, nil)
		if err == nil && !moved {
			return fmt.Errorf("reconciliation did not release %s's saved start", parent)
		}
		return err
	})

	// The new run is open, but the tester still serves entry 1. Its old report at the
	// same head cannot complete entry 2 or spend the old entry's key.
	before := recordedCompletions(t, h, claim.RoleTester)
	message := refused(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass",
		Commit: headSHA, Report: tester.report("test", 1)}), http.StatusConflict, "HANDOFF_STALE_ENTRY")
	const want = "LEGION-208 handed the tester phase testing again: this completion is of entry 1, which is 1 behind the entry 2 the phase is on, " +
		"and this completion is at commit " + headSHA + " while the pull request the record holds is at head " + headSHA +
		", and the move that handed the phase out again moved the issue back, which asks for this phase's work to be done again, so no verdict on either head answers for it; " +
		"nothing was recorded. " + coreworkflow.StaleEntryInstruction
	if message != want {
		t.Fatalf("the refusal = %q, want %q", message, want)
	}
	if got := recordedCompletions(t, h, claim.RoleTester); got != before {
		t.Fatalf("%d tester completions are recorded after the refusal, want the %d there were", got, before)
	}
	assertIssuePhase(t, h, phase.Testing)
	returned := entryRunOf(t, h, parent, claim.RoleTester)
	if entry := returned.Entry.Entry; entry != stopped+1 {
		t.Fatalf("the tester stands on entry %d, want the return's %d above the stopped %d", entry, stopped+1, stopped)
	}
	if returned.Mark != record.RunOpen || returned.Ref == old.Ref || returned.StartCommit != headSHA {
		t.Fatalf("the returned tester run is %v (%s) on %q; want a new open run on %q", returned.Ref, returned.Mark, returned.StartCommit, headSHA)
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
