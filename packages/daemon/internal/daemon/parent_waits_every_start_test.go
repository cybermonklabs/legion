package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// droppedForward is the merge forward of main onto c0de, asked of the implementer, that a move of
// LEGION-208 into awaiting_children dropped before it landed (record.PhaseEnded.MergeForward).
var droppedForward = record.DroppedMergeForward{Head: "c0de", Base: "main", Role: claim.RoleImplementer}

// endedDroppingTheForward is the phase-ended message the admission pass queues when it stops the
// tester of LEGION-208 in the middle of testing and drops droppedForward: the form for a worker
// other than the implementer, which writes and pushes nothing more. internal/record's
// TestAPhaseEndedMessageIntoAwaitingChildrenGivesTheWaitsOwnWords reads that form word for word,
// so the text published here is the one its Message gives.
var endedDroppingTheForward = record.PhaseEnded{Role: claim.RoleTester, From: phase.Testing, To: phase.AwaitingChildren,
	Reason: endedByTheWait.Reason, MergeForward: &droppedForward}

// endedTheImplementersPhase is the phase-ended message the admission pass queues when it stops the
// implementer of LEGION-208 in the middle of implementing and drops no merge forward: the plain
// form, which tells it to commit and push what it has (record.PhaseEnded.Message).
var endedTheImplementersPhase = record.PhaseEnded{Role: claim.RoleImplementer, From: phase.Implementing, To: phase.AwaitingChildren,
	Reason: "the admission pass stopped the implementer's implementing phase, while these Dispatch children of LEGION-208 were open: LEGION-209 (todo)"}

// waitingParentsAsk is the ask an older daemon queued for the implementer of LEGION-208 when it
// confirmed a conflict in testing, before the admission pass stopped its tester into
// awaiting_children: the merge forward of main onto sha-1, asked because the base's rules were
// unread. The daemon asks no merge forward during a tester's round now, but a row that daemon
// queued is still delivered by this one.
var waitingParentsAsk = record.MergeForwardMessage{Role: claim.RoleImplementer, Step: record.MergeForwardAsk, Head: "sha-1",
	Base: "main", Phase: phase.Testing, PullRequest: 86, Why: record.ConflictRulesUnread}

// waitingParentRunner is an outbox runner over LEGION-208 as the admission pass leaves it once it
// stopped the tester into awaiting_children: the record in awaiting_children holding the start of
// testing, and its pull request #86 open at head sha-1 with no merge forward, since the move
// dropped the one the older daemon asked for (workflow's clearMergeForward). It drains on the
// caller's goroutine and logs to the buffer it answers, as mergeForwardRunner's does.
func waitingParentRunner(t *testing.T, publisher outboxNotices) (*outbox, *supervisor, *store.Pool, *syncBuffer) {
	t.Helper()
	runner, sup, pool, logs := mergeForwardRunner(t, publisher, nil)
	waited := time.Now().UTC().Add(-time.Minute)
	putOutboxIssue(t, pool, runner.records, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.AwaitingChildren,
		Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 5, ChildrenWaitedAt: &waited,
		ChildrenWait: &record.ChildrenWait{Start: phase.Testing, Task: "Continue Workflow. Issue: LEGION-208. Phase: testing.",
			Reason: endedByTheWait.Reason, Since: waited}})
	return runner, sup, pool, logs
}

// The daemon's side of a parent's move into awaiting_children that drops a merge forward before
// it landed (dispatch://INFRA-3320 R10, and its check
// dispatch://INFRA-3320/artifact/verification-md#b-k12, whose command runs this test beside
// internal/admit's of the same name): the outbox executor delivers the rows that move writes.
// The phase-ended message to a released tester takes its delivery wake as the plain one does
// (TestAPhaseEndedMessageForAReleasedPodIsKeptForItsWokenSession). The ask an older daemon queued
// for the implementer when it confirmed a conflict in testing, which the pass's move left in the
// outbox, finishes undelivered at its attempt, since the record holds no merge forward any more
// (workflow.MergeForwardAt), with no publish and no wake of the released implementer. Restated for
// the notice core (CHECK's planted row R1): before it, the role message to a released implementer
// ended with no publish and no wake, as a message not worth one.
func TestParentWaitsHoldsEveryPhaseStart(t *testing.T) {
	t.Parallel()
	t.Run("the phase-ended message naming the dropped merge forward wakes the released tester and tells it to write and push nothing more", func(t *testing.T) {
		keptAcrossTheWake(t, endedDroppingTheForward, claim.RoleTester, endedDroppingTheForward.Message("LEGION-208"))
	})

	t.Run("the implementer's merge-forward ask still queued once the pass dropped the merge forward finishes undelivered, waking no role", func(t *testing.T) {
		publisher := &holderPublisher{}
		runner, sup, pool, logs := waitingParentRunner(t, publisher)
		implementer := releasedClaim(t, sup, claim.RoleImplementer)
		enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", waitingParentsAsk, time.Now().Add(-time.Minute)))

		drainAt(t, runner, 0, "the ask's attempt")

		if attempts, _ := publisher.snapshot(); attempts != 0 || outboxRows(t, pool) != 0 {
			t.Fatalf("the ask made %d publishes and %d rows are left, want the row finished with nothing published", attempts, outboxRows(t, pool))
		}
		if lines := loggedLines(t, logs.String(), mergeForwardLeftLine); len(lines) != 1 || lines[0]["why"] != "the record holds no merge forward" {
			t.Fatalf("the ask logged %v, want one line naming why: the record holds no merge forward", lines)
		}
		if held := implementer.Claim(); !held.Released() {
			t.Fatalf("the implementer is %s by %s, want it still released: the ask woke no role", held.State, held.SuspendedBy)
		}
		if resumes := podResumes(t, pool, "LEGION-208"); resumes != 0 {
			t.Fatalf("recorded wakes = %d, want none: the ask woke no role", resumes)
		}
	})
}
