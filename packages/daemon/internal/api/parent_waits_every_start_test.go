package api

import (
	"context"
	"fmt"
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

// inEngineFact takes the exclusive fact barrier, runs fn with the workflow engine's commit hooks,
// and settles the fact before commit. The API harness has no admission pass to call ReturnFromChildren.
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
	startRow, start := queuedStart(t, h, parent, claim.RoleTester)
	stopped := start.Entry
	if stopped == 0 {
		t.Fatal("the tester's start has no entry")
	}
	takeTask(t, h, tester.token, fmt.Sprintf("outbox:%d", startRow), start.Task, stopped, start.Generation)

	// Keep the confirmed start unacknowledged, as if the daemon failed between
	// handing it to the tester and acknowledging delivery. Settle the stored wait
	// through the workflow so it ends the run and withdraws the owed start together.
	owed := func() bool {
		var live bool
		if err := h.store.Pool().QueryRow(ctx, `select exists (select 1 from core_live_obligations
			where core = 'workflow' and project = $1 and issue = $2 and kind = 'step' and episode = $3)`,
			testProject, parent, start.OwedEffect).Scan(&live); err != nil {
			t.Fatal(err)
		}
		return live
	}
	old := entryRunOf(t, h, parent, claim.RoleTester)
	if old.Mark != record.RunOpen || !owed() {
		t.Fatal("the old tester must have an open run and a confirmed but still-owed start")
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
	if ended := entryRunOf(t, h, parent, claim.RoleTester); ended.Mark != record.RunEnded || ended.Ref != old.Ref || owed() {
		t.Fatal("settling the wait must end the old run and withdraw its unacknowledged start")
	}

	// The child is finished: the next pass takes the parent back.
	inEngineFact(t, h, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := record.NewStore().Issue(ctx, tx, parent)
		if err != nil {
			return err
		}
		return engine.ReturnFromChildren(ctx, tx, *issue)
	})
	if entry := entryRunOf(t, h, parent, claim.RoleTester).Entry; entry.Entry != stopped+1 || !entry.MovedBack {
		t.Fatalf("the returned tester entry = %d, moved back = %t; want entry %d marked moved back", entry.Entry, entry.MovedBack, stopped+1)
	}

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
