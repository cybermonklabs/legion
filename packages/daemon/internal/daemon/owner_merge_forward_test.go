package daemon

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// waits fails the test unless err is a wait of the row on its backoff.
func waits(t *testing.T, err error, what string) {
	t.Helper()
	if !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("%s = %v, want a wait", what, err)
	}
}

// mergeForwardStep matches a merge-forward message of step, and keeps the last it matched in
// matched where matched is not nil.
func mergeForwardStep(step record.MergeForwardStep, matched *record.MergeForwardMessage) func(record.OutboxPayload) bool {
	return func(payload record.OutboxPayload) bool {
		message, ok := payload.(record.MergeForwardMessage)
		if !ok || message.Step != step {
			return false
		}
		if matched != nil {
			*matched = message
		}
		return true
	}
}

// ownersWriteBack matches the supervise slot_credential row of owner: the write of the owner's slot
// back to its own App.
func ownersWriteBack(owner claim.Token) func(record.OutboxPayload) bool {
	return func(payload record.OutboxPayload) bool {
		request, ok := payload.(record.SuperviseRequest)
		return ok && request.Op == "slot_credential" && request.Claim == owner
	}
}

// slotCredentialRows is the number of supervise slot_credential rows the outbox holds: the writes
// of an owner's slot back to its own App.
func slotCredentialRows(t *testing.T, pool *store.Pool) int {
	t.Helper()
	var written int
	if err := pool.QueryRow(context.Background(), "select count(*) from outbox where kind = $1 and payload->>'op' = 'slot_credential'",
		string(record.OutboxKindSupervise)).Scan(&written); err != nil {
		t.Fatalf("count the slot_credential rows: %v", err)
	}
	return written
}

// A merge forward is an act as the implementer, and the owner's slot holds the App of the role the
// act is done as. On `implementer:owner reviewer` the reviewer, another agent, reports at the
// conflicting head with no decision, and GitHub's read then asks the merge forward of the owner,
// the agent of the implementation step, in reviewing (reviewedAtTheConflict). The ask the workflow
// queued waits while the owner's slot does not hold the implement App: the executor has the runtime
// write the slot, which it judges through the daemon's ActsAs, and asks whether the slot's gh files
// hold the implement App; once they do, the ask is delivered, once. A write-back that runs while the
// ask is open writes nothing, so it does not undo the App the owner was told it acts as. Once the
// merge forward landed the owner acts as nothing again, and the write-back the landing queues writes
// the slot. The claim each message reaches runs at a launch that registered its session
// (relaunched, and the implementer's generation 1), since a merge-forward message waits for that
// before anything else (deliverHeld).
//
// The control: on `implementer reviewer` the ask goes to the implementer's own claim, and the
// owner's slot is never written or asked.
func TestAMergeForwardAskedOfTheOwnerWaitsForTheImplementApp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("implementer:owner reviewer", func(t *testing.T) {
		t.Parallel()
		r := newReviewRig(t, "implementer:owner", "reviewer")
		r.reviewedAtTheConflict(t)
		r.rt.ScriptSlotHolds(runtime.ErrSlotCredentialPending)
		ask := r.queuedRow(t, "the ask of the owner", mergeForwardStep(record.MergeForwardAsk, nil))
		waits(t, r.runner.execute(ctx, ask), "the ask while the owner's slot does not hold the implement App")
		if got := r.published(); len(got) != 0 {
			t.Fatalf("the ask published %v while the owner's slot does not hold the implement App, want nothing", got)
		}
		want := []string{"WriteSlotCredential", "SlotHoldsCredential implementer"}
		if got := slotCalls(r.rt, r.owner); !slices.Equal(got, want) {
			t.Fatalf("the ask asked the runtime %q of the owner's slot, want %q", got, want)
		}

		r.rt.ScriptSlotHolds(nil)
		ask.LeaseToken = leaseOutboxRow(t, r.pool, ask.ID)
		r.ran(t, ask, "the ask once the owner's slot holds the implement App")
		if got := r.published(); len(got) != 1 || got[0] != notify.RoleTopicPrefix+string(r.owner) {
			t.Fatalf("the ask published %v once the owner's slot holds the implement App, want one to the owner's topic", got)
		}
		want = append(want, "WriteSlotCredential", "SlotHoldsCredential implementer")
		if got := slotCalls(r.rt, r.owner); !slices.Equal(got, want) {
			t.Fatalf("the ask asked the runtime %q of the owner's slot, want %q", got, want)
		}

		r.writtenBack(t)
		if got := slotCalls(r.rt, r.owner); !slices.Equal(got, want) {
			t.Fatalf("a write-back while the ask is open asked the runtime %q of the owner's slot, want nothing more than %q", got, want)
		}
		r.mergeLands(t)
		r.ran(t, r.queuedRow(t, "the write-back the landing queued", ownersWriteBack(r.owner)), "the write-back the landing queued")
		want = append(want, "WriteSlotCredential")
		if got := slotCalls(r.rt, r.owner); !slices.Equal(got, want) {
			t.Fatalf("the landing's write-back asked the runtime %q of the owner's slot, want %q", got, want)
		}
	})

	t.Run("control: implementer reviewer", func(t *testing.T) {
		t.Parallel()
		r := newReviewRig(t, "implementer", "reviewer")
		implementer := mustClaimToken(t, "LEGION-1", claim.RoleImplementer)
		if _, _, err := r.runner.supervisor.Create(ctx, supervise.Claim{Token: implementer, Project: "legion", Tree: "LEGION-1",
			Issue: "LEGION-1", Role: claim.RoleImplementer, State: supervise.StateWorking, Generation: 1}, ""); err != nil {
			t.Fatalf("create the implementer's claim: %v", err)
		}
		r.reviewedAtTheConflict(t)
		r.rt.ScriptSlotHolds(runtime.ErrSlotCredentialPending)
		r.ran(t, r.queuedRow(t, "the ask of the implementer", mergeForwardStep(record.MergeForwardAsk, nil)), "the ask to the implementer")
		if got := r.published(); len(got) != 1 || got[0] != notify.RoleTopicPrefix+string(implementer) {
			t.Fatalf("the ask published %v, want one to the implementer's topic", got)
		}
		if got := slotCalls(r.rt, r.owner); len(got) != 0 {
			t.Fatalf("the ask to the implementer asked the runtime %q of the owner's slot, want nothing", got)
		}
	})
}

// The withdrawal of a merge forward asked of the owner asks the owner for no act: it tells the owner
// that the merge is no longer its work, and is queued once the ask is withdrawn, when the owner's
// slot no longer acts as the implementer for it (record.OwnerActsForMerge). On
// `implementer:owner reviewer tester` the merge forward is asked of the owner in reviewing
// (reviewedAtTheConflict), and the reviewer's approval moves the task into the tester's round,
// whose entry withdraws the ask (workflow's withdrawUnowed): the withdrawal the workflow queued to
// the owner is delivered at once, with no write or check of the owner's slot, although the slot's
// files answer that they do not hold the implement App.
//
// The control: the withdrawal judged as an act as the implementer waits on the slot, and nothing is
// published.
func TestAWithdrawalOfAMergeForwardAskedOfTheOwnerIsToldAtOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newReviewRig(t, "implementer:owner", "reviewer", "tester")
	r.reviewedAtTheConflict(t)
	r.approved(t, phase.Testing, claim.RoleTester)
	if pr := r.pullRequest(t); pr.MergeForward == nil || !pr.MergeForward.Withdrawn {
		t.Fatalf("the move into testing left the merge forward %+v, want the ask of the owner withdrawn: this case proves nothing", pr.MergeForward)
	}
	r.rt.ScriptSlotHolds(runtime.ErrSlotCredentialPending)
	var message record.MergeForwardMessage
	row := r.queuedRow(t, "the withdrawal to the owner", mergeForwardStep(record.MergeForwardWithdrawn, &message))
	if message.Claim != r.owner {
		t.Fatalf("the withdrawal %+v goes to %q, want the owner %s", message, message.Claim, r.owner)
	}
	if err := r.runner.execute(ctx, row); err != nil {
		t.Fatalf("the withdrawal to the owner = %v, want it delivered", err)
	}
	if got := r.published(); len(got) != 1 {
		t.Fatalf("the withdrawal to the owner published %v, want one message", got)
	}
	if calls := slotCalls(r.rt, r.owner); len(calls) != 0 {
		t.Fatalf("the withdrawal asked the owner's slot %v, want no write and no check", calls)
	}
}

// queuedRow is the one row of LEGION-1's outbox whose payload matches, leased as the runner leases
// a row before it executes it.
func (r *ownerHoldRig) queuedRow(t *testing.T, what string, matches func(record.OutboxPayload) bool) record.OutboxRow {
	t.Helper()
	rows, err := r.pool.Query(context.Background(), "select id, kind, payload from outbox where issue = 'LEGION-1' order by id")
	if err != nil {
		t.Fatalf("read LEGION-1's outbox: %v", err)
	}
	defer rows.Close()
	var found []record.OutboxRow
	for rows.Next() {
		row := record.OutboxRow{Issue: "LEGION-1"}
		var kind string
		if err := rows.Scan(&row.ID, &kind, &row.Payload); err != nil {
			t.Fatalf("read a row of LEGION-1's outbox: %v", err)
		}
		row.Kind = record.OutboxKind(kind)
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			t.Fatalf("decode row %d: %v", row.ID, err)
		}
		if matches(payload) {
			found = append(found, row)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read LEGION-1's outbox: %v", err)
	}
	if len(found) != 1 {
		t.Fatalf("LEGION-1's outbox holds %d rows of %s, want one", len(found), what)
	}
	row := found[0]
	row.LeaseToken = leaseOutboxRow(t, r.pool, row.ID)
	return row
}

// While the owner's slot acts as the implementer for a merge forward asked of it, nothing asks the
// owner for an act as another role. On `implementer:owner reviewer acceptance:owner` the merge
// forward is asked of the owner in reviewing, and the reviewer's approval moves the task into the
// owner's acceptance with the ask still owed (path R): the owner-step the move queued waits as a
// notice held for its architect, with no stale line, since its run goes on, and the move's own
// phase-finished notice, written after it, waits behind it. The merge then lands through the
// workflow, which queues the write-back of the owner's slot and tells the acceptance again in place
// of the held owner-step (ownerMergeWritten). Once the write-back ran, the acceptance is told once.
// No landed is queued: the owner was asked the merge as the agent of the task's implementation
// step and pushed it itself.
func TestTheOwnersStepsWaitWhileItsSlotActsForAMergeForward(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newReviewRig(t, "implementer:owner", "reviewer", "acceptance:owner")
	r.reviewedAtTheConflict(t)
	r.approved(t, phase.Accepting, claim.RoleAcceptance)
	r.carried(t)
	held := r.queuedRow(t, "the owner-step of the acceptance", isOwnerStep)
	r.deliveredBefore(t, held)
	err := r.runner.execute(ctx, held)
	if !errors.Is(err, errNoticeWaits) {
		t.Fatalf("the owner-step of the acceptance while the merge forward is open = %v, want a notice held for its architect", err)
	}
	if got := r.ownerStepsOut(); len(got) != 0 {
		t.Fatalf("the owner-step of the acceptance published %+v while the merge forward is open, want nothing", got)
	}
	if lines := loggedMessages(t, r.logged.String(), ownerStepStaleLine); len(lines) != 0 {
		t.Fatalf("the owner-step of the acceptance logged %d stale lines while the merge forward is open, want none: its run goes on", len(lines))
	}
	r.movesNoticeWaitsBehind(t, held, claim.RoleReviewer, phase.Reviewing)
	r.runner.settle(ctx, held, err)

	r.mergeLands(t)
	r.ran(t, r.queuedRow(t, "the write-back of the owner's slot", ownersWriteBack(r.owner)), "the write-back the landing queued")
	if told := r.delivered(t); len(told) != 1 || !strings.Contains(told[0].Reason, landedHead) {
		t.Fatalf("the outbox told the owner the owner-steps %+v once the merge forward landed, want exactly one, naming head %s", told, landedHead)
	}
	var landed int
	if err := r.pool.QueryRow(ctx, "select count(*) from outbox where kind = $1 and payload->>'step' = $2",
		string(record.OutboxKindMergeForward), string(record.MergeForwardLanded)).Scan(&landed); err != nil || landed != 0 {
		t.Fatalf("the landing queued %d landed messages (%v), want none: the owner pushed the merge itself", landed, err)
	}
}

// The landed of a merge forward that another agent pushed reaches the owner at its own step, by the
// step's role and the owner's claim, as a fresh worker of that step is told. It asks the owner to go
// on with that step at the new head, so it waits for the owner's slot to hold the App of that
// step's role. On `implementer reviewer acceptance:owner` the merge forward is asked of the fresh
// implementer in reviewing, and the reviewer's approval moves the task into the owner's acceptance
// with the ask still owed (path R); the merge lands through the workflow, which queues the landed to
// the owner's claim as the acceptance and no write-back of the owner's slot. While the slot's gh
// files do not hold the acceptance's App the landed waits; once they do, it is told.
func TestTheLandedReachesTheOwnerAtItsOwnStepOnceItsSlotHoldsTheStepsApp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newReviewRig(t, "implementer", "reviewer", "acceptance:owner")
	r.reviewedAtTheConflict(t)
	r.approved(t, phase.Accepting, claim.RoleAcceptance)
	r.carried(t)
	r.mergeLands(t)
	if writeBacks := slotCredentialRows(t, r.pool); writeBacks != 0 {
		t.Fatalf("the landing queued %d write-backs, want none: the ask was the fresh implementer's", writeBacks)
	}
	var message record.MergeForwardMessage
	landed := r.queuedRow(t, "the landed to the owner's acceptance", mergeForwardStep(record.MergeForwardLanded, &message))
	if message.Claim != r.owner || message.Role != claim.RoleAcceptance {
		t.Fatalf("the landing queued the landed %+v, want it to the owner's claim %s as the acceptance", message, r.owner)
	}
	before := len(r.published())
	r.rt.ScriptSlotHolds(runtime.ErrSlotCredentialPending)
	waits(t, r.runner.execute(ctx, landed), "the landed to the owner's acceptance while its slot's files hold another App")
	if got := r.published(); len(got) != before {
		t.Fatalf("the landed published %v while the slot's files hold another App, want nothing more than %d", got, before)
	}
	r.rt.ScriptSlotHolds(nil)
	landed.LeaseToken = leaseOutboxRow(t, r.pool, landed.ID)
	r.ran(t, landed, "the landed to the owner's acceptance once its slot holds the acceptance's App")
	if got := r.published(); len(got) != before+1 {
		t.Fatalf("the landed published %v once the slot holds the acceptance's App, want one more than %d", got, before)
	}
}
