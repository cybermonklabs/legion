package daemon

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// droppedForward is the merge forward of main onto c0de, asked of the implementer, that a move of
// LEGION-208 into awaiting_children dropped before it landed (record.PhaseEnded.MergeForward).
var droppedForward = record.DroppedMergeForward{Head: "c0de", Base: "main", Role: claim.RoleImplementer}

// droppedForwardMessage is the role message the implementer of LEGION-208 (token) is sent when a
// move into awaiting_children that stops no phase of its own drops droppedForward
// (dispatch://INFRA-3320 R10): the merge-forward-dropped record, which names the phase the issue
// is in, the head of the merge forward and the base it was to bring forward. internal/admit's
// TestParentWaitsHoldsEveryPhaseStart asserts the same record (pwDroppedMessage).
func droppedForwardMessage(t *testing.T, token claim.Token) record.RoleMessage {
	t.Helper()
	message, err := record.NewRoleMessage(string(token), droppedForward.Record("LEGION-208"),
		texts.UrgencyOf(texts.MergeForwardDropped, claim.RoleImplementer, texts.Variant{}))
	if err != nil {
		t.Fatalf("the merge-forward-dropped message: %v", err)
	}
	return message
}

// endedDroppingTheForward is the phase-ended message the admission pass queues when it stops the
// tester of LEGION-208 in the middle of testing and drops droppedForward: the record names that
// merge forward and the role it was asked of, the implementer, which a worker other than the
// implementer reads as its word to write and push nothing more. internal/record's
// TestAPhaseEndedMessageIntoAwaitingChildrenGivesTheWaitsOwnWords reads the record's fields, so
// the record published here is the one its Record gives.
var endedDroppingTheForward = record.PhaseEnded{Role: claim.RoleTester, From: phase.Testing, To: phase.AwaitingChildren,
	Reason: endedByTheWait.Reason, MergeForward: &droppedForward}

// endedTheImplementersPhase is the phase-ended message the admission pass queues when it stops the
// implementer of LEGION-208 in the middle of implementing and drops no merge forward: the plain
// form, whose record names no merge forward (record.PhaseEnded.Record).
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
// The implementer's role message is a role message as the outbox delivers every one
// (outbox.roleMessage): it is med, so to a released implementer it is published once to the
// implementer's role topic with its record whole, as TestAMedRoleMessageToAReleasedRoleIsPublished
// reads of any med one (the listener raises the role's wake for such a publish, and the daemon
// itself records none), and to a claim not released it is published the same way. The
// phase-ended message to a released role takes its delivery wake as the plain one does
// (TestAPhaseEndedMessageForAReleasedPodIsKeptForItsWokenSession): the implementer's plain form,
// and the tester's words for a worker other than the implementer. The ask an older daemon queued
// for the implementer when it confirmed a conflict in testing, which the pass's move left in the
// outbox, finishes undelivered at its attempt, since the record holds no merge forward any more
// (workflow.MergeForwardAt), with no publish and no wake of the released implementer.
func TestParentWaitsHoldsEveryPhaseStart(t *testing.T) {
	t.Parallel()
	t.Run("the implementer's role message naming the dropped merge forward is published once to a released implementer, which the daemon wakes nothing for", func(t *testing.T) {
		ctx := context.Background()
		publisher := &outboxPublisher{}
		runner, sup, pool := hookRunner(t, publisher)
		implementer := releasedClaim(t, sup, claim.RoleImplementer)
		token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
		enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", droppedForwardMessage(t, token), time.Now().Add(-time.Minute)))

		if err := runner.RunOnce(ctx); err != nil {
			t.Fatalf("drain the role message: %v", err)
		}

		topic := notify.RoleTopicPrefix + string(token)
		dropped := droppedForward.Record("LEGION-208")
		if published := publisher.publishes(); len(published) != 1 || published[0].topic != topic || published[0].message != noticeSummary(texts.MergeForwardDropped, "LEGION-208") ||
			published[0].urgency != texts.Med || !reflect.DeepEqual(published[0].payload, any(&dropped)) {
			t.Fatalf("publishes = %#v, want the one message to the released implementer's topic %s at med, its record whole:\n\t%#v", published, topic, dropped)
		}
		if left := outboxRows(t, pool); left != 0 {
			t.Fatalf("outbox rows left = %d, want the message finished", left)
		}
		if held := implementer.Claim(); !held.Released() {
			t.Fatalf("the implementer is %s by %s, want it still released: the listener's wake report, not the daemon, brings the pod back", held.State, held.SuspendedBy)
		}
		if resumes := podResumes(t, pool, "LEGION-208"); resumes != 0 {
			t.Fatalf("recorded wakes = %d, want none: the daemon records no wake for a med publish", resumes)
		}
	})

	t.Run("the implementer's role message naming the dropped merge forward reaches a claim not released whole", func(t *testing.T) {
		ctx := context.Background()
		publisher := &outboxPublisher{}
		runner, sup, pool := hookRunner(t, publisher)
		startedClaim(t, sup, claim.RoleImplementer)
		token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
		enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", droppedForwardMessage(t, token), time.Now().Add(-time.Minute)))

		if err := runner.RunOnce(ctx); err != nil {
			t.Fatalf("drain the role message: %v", err)
		}

		topic := notify.RoleTopicPrefix + string(token)
		dropped := droppedForward.Record("LEGION-208")
		if published := publisher.publishes(); len(published) != 1 || published[0].topic != topic || published[0].message != noticeSummary(texts.MergeForwardDropped, "LEGION-208") ||
			!reflect.DeepEqual(published[0].payload, any(&dropped)) {
			t.Fatalf("publishes = %#v, want the one message to %s, its record whole:\n\t%#v", published, topic, dropped)
		}
		if left := outboxRows(t, pool); left != 0 {
			t.Fatalf("outbox rows left = %d, want the message finished", left)
		}
	})

	t.Run("the phase-ended message naming the dropped merge forward wakes the released tester and tells it to write and push nothing more", func(t *testing.T) {
		keptAcrossTheWake(t, endedDroppingTheForward, claim.RoleTester, noticeSummary(texts.PhaseEnded, "LEGION-208"), endedDroppingTheForward.Record("LEGION-208"))
	})

	t.Run("the plain phase-ended message wakes the released implementer's pod and reaches its woken session", func(t *testing.T) {
		keptAcrossTheWake(t, endedTheImplementersPhase, claim.RoleImplementer, noticeSummary(texts.PhaseEnded, "LEGION-208"), endedTheImplementersPhase.Record("LEGION-208"))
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
