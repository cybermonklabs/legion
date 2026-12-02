package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The tester's red test of INFRA-4730 at 19287708: an in-flight close refusal from before a stop and
// return of a merged issue in merging.
// Ruling 1c8109ec: "Every return raises it, and every queued effect carries it beside the generation
// and the entry. record.LateAt refuses an effect whose count is below the issue's." / "An effect in
// flight is refused where it commits, not only where it is read, as decision 10 already does for the
// entry." R20: "so each one of the entry before the stop is refused: a stop, a close status and a
// cleanup among them".
//
// A merged issue in merging queues its close (Close Row #1, returns=0, PendingClose={gen:1, entry:E}).
// While Close Row #1 is in flight at Dispatch, a person stops (backlog: drops row, clears PendingClose)
// and returns (in_progress: raises returns to 1, entry stays E, closeAwaitingMerge queues Close Row #2
// with returns=1 and PendingClose={gen:1, entry:E}). Now Close Row #1's PARENT_STATUS_CONFLICT commits
// intake.CloseRefused{Issue, Generation: 1, Entry: E}. It belongs to the entry before the stop and
// MUST NOT mark Close Row #2's PendingClose as Refused or send the architect a stale message-refused notice.
func TestAnInFlightCloseRefusalOfTheEntryBeforeAStopRefusesNothingOfTheCloseAfterTheReturn(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := testEngine(config.DesignGateRootIssues, nil)
	cwSeedParent(t, pool, cwParent, phase.Merging, 42, func(issue *record.Issue) {
		issue.HandedOver, issue.HoldsGate = true, true
	})
	rwSeedRows(t, pool)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestMerged, Issue: cwParent, Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/" + cwParent, HeadSHA: "head", MergeSHA: "c0de", Failing: []string{}})

	// Queue Close Row #1 at returns=0.
	onStored(t, pool, engine, cwParent, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		return engine.closeAwaitingMerge(ctx, tx, issue)
	})
	before := rcFence(t, pool, cwParent)
	p1 := storedIssue(t, pool, cwParent).PendingClose
	if p1 == nil || p1.Refused {
		t.Fatalf("premise: want PendingClose non-nil and not refused before stop, got %+v", p1)
	}

	// Stop then return (merged issue in merging: raises returns to 1, entry stays before.Entry, queues Close Row #2).
	applyFacts(t, pool, engine)("red8-close-stop", rcReading(cwParent, 2, "backlog"))
	afterStop := rcLastID(t, pool)
	applyFacts(t, pool, engine)("red8-close-return", rcReading(cwParent, 3, "in_progress"))
	afterReturn := rcFence(t, pool, cwParent)
	p2 := storedIssue(t, pool, cwParent).PendingClose
	if afterReturn.Returns != before.Returns+1 || afterReturn.Entry != before.Entry || p2 == nil || p2.Refused {
		t.Fatalf("premise: after return fence=%+v (before=%+v), pendingClose=%+v", afterReturn, before, p2)
	}

	// Now Close Row #1 (queued before the stop, at before.Generation / before.Entry / returns=0)
	// gets PARENT_STATUS_CONFLICT from Dispatch and commits CloseRefused after the return.
	applyFacts(t, pool, engine)("red8-stale-close-refused", intake.CloseRefused{
		Issue:      cwParent,
		Generation: before.Generation,
		Entry:      before.Entry,
		Children:   []string{"LEGION-209 (in_progress)"},
	})

	got := storedIssue(t, pool, cwParent)
	if got.PendingClose == nil {
		t.Fatalf("PendingClose unexpectedly cleared")
	}
	if got.PendingClose.Refused {
		t.Errorf("in-flight CloseRefused from before the stop (gen=%d entry=%d returns=%d) marked post-return PendingClose (returns=%d) as Refused=true",
			before.Generation, before.Entry, before.Returns, afterReturn.Returns)
	}
	var notices int
	if err := pool.QueryRow(t.Context(), `select count(*) from outbox where id > $1 and issue = $2 and kind = 'notice' and payload->>'kind' = 'message-refused'`,
		afterStop, cwParent).Scan(&notices); err != nil {
		t.Fatalf("count message-refused notices: %v", err)
	}
	if notices != 0 {
		t.Errorf("in-flight CloseRefused from before the stop queued %d message-refused notice(s) after the return, want 0", notices)
	}
}
