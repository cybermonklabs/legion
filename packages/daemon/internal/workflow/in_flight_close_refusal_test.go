package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// The tester's red test of INFRA-4730 at 19287708: an in-flight close refusal from before a stop
// and return. Its setup uses the verifying/count-close lifecycle under the architect's ruling
// dispatch://INFRA-4730/comment/7061f6e2-f530-4589-b990-c627cd5cb5e6; its assertions are unchanged.
// Ruling 1c8109ec: "Every return raises it, and every queued effect carries it beside the generation
// and the entry. record.LateAt refuses an effect whose count is below the issue's." / "An effect in
// flight is refused where it commits, not only where it is read, as decision 10 already does for the
// entry." R20: "so each one of the entry before the stop is refused: a stop, a close status and a
// cleanup among them".
//
// A passing check read queues close 1 in verifying. A stop drops that close; the return keeps
// the entry and raises Returns, and another passing read queues close 2. Close 1's refusal then
// changes nothing of close 2. Equal entries leave the count of returns as the only stale fence.
func TestAnInFlightCloseRefusalOfTheEntryBeforeAStopRefusesNothingOfTheCloseAfterTheReturn(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	pool, engine := rig.pool, rig.engine
	rig.seedRoot(phase.Merging, "retro")
	rig.mergeRoot()
	rig.read(cwParent, answerOf(cwParent, nil, passing("c-after", waitRootMerge)))
	before := rcFence(t, pool, cwParent)
	p1 := storedIssue(t, pool, cwParent).PendingClose
	if p1 == nil || p1.Refused {
		t.Fatalf("premise: want PendingClose non-nil and not refused before stop, got %+v", p1)
	}

	// Stop and return in verifying: the entry stays equal and Returns rises by one.
	rig.fact(rcReading(cwParent, 2, "backlog"))
	afterStop := rcLastID(t, pool)
	rig.fact(rcReading(cwParent, 3, "in_progress"))
	rig.read(cwParent, answerOf(cwParent, nil, passing("c-after", waitRootMerge)))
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
