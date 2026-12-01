package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// errMergeForwardWaits is a merge-forward message to an issue's owner that waits for the owner's
// slot to hold the App of the role it asks an act as (ownerSlotActs).
var errMergeForwardWaits = wait.New("the merge-forward message waits for its owner's slot")

// mergeForwardMessage publishes one message of a merge forward (record.MergeForwardMessage) to the
// Envoy topic of the claim it reaches on the row's issue, and to
// nothing else: the ask that the agent of the task's implementation step, or in merging the
// merger, merge the base forward and push, the hold that tells the worker of the step the issue
// stands at to stop writing the workspace while it does, and, once the merge lands, the landed to
// that worker and the review to the reviewer of the step that started last, on an issue where a
// reviewer step of its task already ran (payload.Message, composed from the pull request as this
// attempt reads it). The workflow gives each claim one message of each event (its
// addressMergeForward), the ask covering the hold and the review covering the landed
// (record.MergeForwardCovers, payload.Covers), and the landed is not sent to the claim the ask
// reached (record.MergeForward.Agent), which pushed the merge. It stops nothing it reaches.
//
// The row is held as a merge-queue removal's is (mergeQueueRemoval), not ended as a plain role
// message to a released claim is (roleMessage): the issue keeps its phase while the merge runs and
// no phase start carries the ask, so a released role that is not told - the agent of the
// implementation step, or the merger - never merges, and the conflicting head stands with no CI
// and nobody at work on it. So the row is delivered as deliverHeld delivers a held message: a
// released role is woken, and the row waits until a session holds the role.
//
// Each attempt first reads the issue, its pull request and whether its tree lingers in one
// transaction, and finishes the row undelivered, with one log line naming why, once the message is
// no longer to be delivered by the workflow's rule for these rows (workflow.MergeForwardAt, whose
// leftMergeForwardAt lists each case). The rule reads the roles the deployment this daemon booted
// with defines (r.deployment): a row to a role, or to a claim whose slot is a role, that a restart
// since it was queued dropped is no longer delivered, since a wake would resume a claim whose
// launch then fails or waits for a pod with that slot. Role-message rows run in no order of the
// issue's, so a hold still queued behind its landed would otherwise tell the worker to wait for a
// head that already came. What follows - the design gate, the wake and the publish - is
// deliverHeld's, as it is a merge-queue removal's. The message reaches the claim it names
// (record.MergeForwardMessage.Claim), the worker of its role's step when the workflow wrote it; a
// row the release before wrote names none and reaches the claim the record gives that step when it
// runs (workerToken). A message that reaches the issue's owner and asks an act as its role waits,
// once the owner's session runs, for the owner's slot to hold that role's App (ownerSlotActs).
//
// No row ends on its claim's end while the workflow still delivers it and nobody hears of it. A
// message to the issue's owner whose claim has failed or retired waits for the owner's next start,
// since the owner's own steps wait on the ask. The daemon starts a child's failed owner again at
// its failure where the child stands at a step or a retro only the owner ends (the workflow's
// restartFailedOwner), and else at the child's next phase start (reviveArchitect); a re-admission
// of a mid-phase child (admit's startMidPhaseMembers), an operator's retry and the controller's
// fresh_session start it too. A review to another agent's claim that failed or retired finishes
// undelivered, and the architect that owns the issue is told it will not reach that agent
// (mergeForwardLost). An ask to such a claim finishes undelivered too, and its end tells the
// architect only where it finds that no launch of the claim gets the ask (endMergeForwardAsk): a
// relaunch of the claim is sent the ask, by that end or by the new launch's ready. A hold or a
// landed to such a claim finishes undelivered with no more: its agent is the worker of the step the
// issue stands at, whose failed claim holds that step, and whose retry starts it again at the
// record's head.
//
// A row of an ask ends in a transaction of its own that holds the fact lock (endMergeForwardAsk),
// whether it ends undelivered or delivered, because the ready of a launch of the asked role sends
// the ask only where no row of it is queued, and leaves the ask to such a row (the workflow's
// askAgainAtLaunch). Every read this attempt ends the row on is made before the end lands - the
// rule above, the claim deliverHeld reads failed, the launch the publish reached - and the role
// can be relaunched and its new launch come ready in between. So the end reads the claim again
// under that lock, and the workflow sends the ask to a launch the row did not reach
// (workflow.MergeForwardAskEnded), naming the claim the row reached. The row is the workflow's,
// and the executor writes no row of the ask and no launch of the record's ask: it deletes its own
// row and hands the workflow what it read. The other steps end as they always did: no ready
// leaves anything to them.
func (r *outbox) mergeForwardMessage(ctx context.Context, row record.OutboxRow, payload record.MergeForwardMessage) error {
	if r.notices == nil {
		return errors.New("merge-forward message executor has no Envoy publisher")
	}
	if r.supervisor == nil {
		return errors.New("merge-forward message executor has no claim supervisor")
	}
	token, err := r.workerToken(ctx, row.Issue, payload.Role, payload.Claim)
	if err != nil {
		return err
	}
	var issue *record.Issue
	var pr *record.PullRequest
	var left string
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, pr, left, err = workflow.MergeForwardAt(ctx, r.records, tx, r.deployment, row.Issue, payload.Role, token, payload.Step, payload.Head)
		return err
	}); err != nil {
		return fmt.Errorf("read the issue and the pull request of %s: %w", row.Issue, err)
	}
	if issue == nil {
		left = "the issue is not recorded"
	}
	attributes := []any{"row", row.ID, "issue", row.Issue, "role", payload.Role, "step", payload.Step, "head", payload.Head}
	var end func(context.Context, bool, uint64, supervise.ClaimState) error
	if payload.Step == record.MergeForwardAsk {
		end = func(ctx context.Context, delivered bool, told uint64, ended supervise.ClaimState) error {
			return r.endMergeForwardAsk(ctx, row, payload, token, delivered, told, ended, attributes)
		}
	}
	if left != "" {
		if err := r.endUndelivered(ctx, row, end, ""); err != nil {
			return err
		}
		r.log.Info("outbox merge-forward message finished undelivered: the workflow no longer delivers it", append(attributes, "why", left)...)
		return nil
	}
	owners := record.IsOwnerClaim(*issue, token)
	held := heldMessage{issue: *issue, token: token, role: payload.Role,
		what: fmt.Sprintf("the merge-forward %s of %s", payload.Step, row.Issue), message: payload.Message(row.Issue, *pr),
		attributes: attributes, delivered: "outbox merge-forward message delivered"}
	if owners {
		held.holds = func(ctx context.Context) error { return r.ownerSlotActs(ctx, row, token, payload) }
	}
	delivered, err := r.deliverHeld(ctx, row, held)
	switch {
	case err != nil:
		return err
	case delivered.ended != "" && owners:
		// The owner's own steps wait on the message. The owner's claim is started again at its
		// failure at a step or a retro only it ends (the workflow's restartFailedOwner), at its
		// child's next phase start (reviveArchitect), at a re-admission, or by an operator's retry
		// or the controller's fresh_session: the row waits for that start.
		return wait.Errorf("the merge-forward %s of %s waits for its %s's claim, which has %s, to be started again", payload.Step, row.Issue, payload.Role, delivered.ended)
	case delivered.ended != "":
		// An ask's end tells the architect where it finds that no launch gets the ask
		// (endMergeForwardAsk). No ready sends a review again, so the claim's end loses it, and the
		// review's row ends with the notice that tells it (endLostReview).
		if payload.Step == record.MergeForwardReview {
			end = func(ctx context.Context, _ bool, _ uint64, ended supervise.ClaimState) error {
				return r.endLostReview(ctx, row, issue.Phase, token, payload, ended)
			}
		}
		if err := r.endUndelivered(ctx, row, end, delivered.ended); err != nil {
			return err
		}
		r.log.Info(mergeForwardEndedLine, append(attributes, "state", delivered.ended)...)
		return nil
	case owners && payload.Step == record.MergeForwardAsk:
		if err := r.mergeForwardTold(ctx, row.Issue, payload.Head, token, delivered); err != nil {
			return err
		}
	}
	if end != nil {
		return end(ctx, true, delivered.launch(), "")
	}
	return nil
}

// mergeForwardEndedLine is the line of a merge-forward message that finished undelivered because
// the claim it reaches has failed or retired (mergeForwardMessage).
const mergeForwardEndedLine = "outbox merge-forward message finished undelivered: the role's claim has failed or retired"

// mergeForwardTold records whom the merge-forward ask of head reached agent, the issue's owner
// (delivered, deliverHeld's report of the publish), on the merge forward the record holds
// (record.Store.MarkMergeForwardTold), in a transaction of its own before the row is finished. The
// mark is built by the one rule an owner-step's run is marked by too (ownerToldMark), and the
// owner's catch-up at a later launch reads it by the one rule of told (workflow's toldNow), so the
// ask is named only to a session that was not told it (workflow's untoldMergeForward). A delivered
// row is deleted, so this is the one record of whom it reached. A mark that names nobody records
// nothing, and the owner's next launch is told the ask in its catch-up: a repeat, never an ask left
// untold.
func (r *outbox) mergeForwardTold(ctx context.Context, issue, head string, agent claim.Token, delivered heldDelivery) error {
	mark, ok := ownerToldMark(delivered.told, delivered.recipient)
	if !ok {
		return nil
	}
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.MarkMergeForwardTold(ctx, tx, issue, head, agent, mark)
	}); err != nil {
		return fmt.Errorf("record whom the merge-forward ask of %s reached: %w", issue, err)
	}
	return nil
}

// ownerSlotActs is the hold of a merge-forward message that reaches token where token is the
// owner of the row's issue (record.IsOwnerClaim), the one message mergeForwardMessage sets it on:
// the message asks the owner for an act as the message's role, so the owner's slot holds the App
// of that role first (ownerSlotFor, the gate an owner-step passes too). The ask is an act as the
// agent of the task's implementation step, the merge forward the record holds asked of the owner,
// for which the slot acts as the implementer (record.OwnersMergeForward), so the runtime writes the
// slot and the ask waits until its gh files hold the implement App; in a pod whose launcher of the
// owner's slot cannot answer a credential check, the ask waits until the pod's update round, which
// that wait opens, replaces the pod (slotHoldsApp, ownerCheckDrift). The review a landing asks of the
// reviewer is an act as the reviewer, an
// approval GitHub refuses from the pull request's author, the implement App, so it waits while the
// owner's slot acts as an App of another role, through the owner's retro of its own implementation
// step and through a merge forward asked of it, and then until the write-back of the owner's own
// App has reached its gh files: it reaches the owner once, after that write-back. The landed told to
// the owner at its own step (record.Issue.StepWorker) says to go on with that step at the new
// head, so it waits the same way for that step's App. The hold asks no act, only that the worker
// stop writing the workspace, and goes at once; so does the withdrawal, which tells the owner that
// the merge is no longer its work and asks no act either, and which is queued once the ask is
// withdrawn, when the slot no longer acts as the implementer for it (record.OwnersMergeForward).
func (r *outbox) ownerSlotActs(ctx context.Context, row record.OutboxRow, token claim.Token, payload record.MergeForwardMessage) error {
	if payload.Step == record.MergeForwardHold || payload.Step == record.MergeForwardWithdrawn {
		return nil
	}
	return r.ownerSlotFor(ctx, row, token, payload.Role, errMergeForwardWaits, "merge-forward "+string(payload.Step)+" row")
}

// mergeForwardLost queues in tx one merge-forward-lost notice (record.MergeForwardLostNotice) to
// the architect that owns row's issue, routed as every notice of the issue but an owner-step is:
// an ask or a review of a merge forward did not reach token, its agent, another agent than the
// issue's owner, whose claim has failed or retired (state). Its phase is at, the phase the issue
// stands in. The issue keeps that phase, and nobody merges or reviews for that message until the
// claim starts again. The notice's role is the role not reached, and its reason names what starts
// that claim again: a move back into its step, or an operator's retry of it. A review's attempt
// queues it where it reads the claim's end, in the transaction that ends the review's row
// (endLostReview), and an ask's end where it finds that no launch gets the ask (endMergeForwardAsk);
// a hold or a landed tells nobody more.
func (r *outbox) mergeForwardLost(ctx context.Context, tx pgx.Tx, row record.OutboxRow, at phase.Phase, token claim.Token, payload record.MergeForwardMessage,
	state supervise.ClaimState) error {
	var lost string
	switch payload.Step {
	case record.MergeForwardAsk:
		lost = fmt.Sprintf("nobody merges %s forward onto head %s", payload.Base, payload.Head)
	case record.MergeForwardReview:
		lost = fmt.Sprintf("nobody reviews the merge that landed at head %s", payload.Landed)
	default:
		return nil
	}
	reason := fmt.Sprintf("the merge-forward %s of head %s did not reach the %s: its claim %s has %s, so %s. A move back into that role's step starts the claim again, and so does an operator's retry of it",
		payload.Step, payload.Head, payload.Role, token, state, lost)
	notice, err := record.NewOutboxRow(row.Issue, record.Notice{Kind: record.MergeForwardLostNotice, Role: payload.Role, Phase: at, Reason: reason}, r.now().UTC())
	if err != nil {
		return fmt.Errorf("queue the merge-forward-lost notice of %s: %w", row.Issue, err)
	}
	return r.records.Enqueue(ctx, tx, notice)
}

// endLostReview ends row, a row of payload's review whose claim token had failed or retired when
// deliverHeld read it (state), undelivered, and queues the merge-forward-lost notice of it
// (mergeForwardLost, at at, the phase the issue stood in at this attempt's read) in the same
// transaction, as an ask's end queues its own (endMergeForwardAsk): the row is deleted under the
// lease this attempt holds (record.Store.FinishLeasedOutbox), so a daemon that stops between the
// two never runs the row again to queue a second notice. A lease another attempt took since is
// record.ErrOutboxLeaseLost, which commits nothing, and that attempt ends the row.
func (r *outbox) endLostReview(ctx context.Context, row record.OutboxRow, at phase.Phase, token claim.Token, payload record.MergeForwardMessage,
	state supervise.ClaimState) error {
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.FinishLeasedOutbox(ctx, tx, row.ID, row.LeaseToken); err != nil {
			return err
		}
		return r.mergeForwardLost(ctx, tx, row, at, token, payload, state)
	}); err != nil {
		return fmt.Errorf("end the merge-forward review of %s to its %s: %w", row.Issue, payload.Role, err)
	}
	return nil
}

// endMergeForwardAsk ends row, a row of payload's ask, in one transaction that holds the fact lock
// (intake.SerializeFacts): it deletes the row under the lease this attempt holds
// (record.Store.FinishLeasedOutbox), reads there the claim of token, the claim the row reached,
// and hands the workflow the row's payload, token, whether the row was delivered, told, the launch
// the delivery reached (0 for a row that ends undelivered, and for a delivery the listener named no
// holder of), and the claim's launch as read under the lock, 0 where the claim has failed or
// retired or the daemon supervises none (workflow.MergeForwardAskEnded). A ready applied before the
// lock was taken is one the claim read shows the launch of, since a launch's ready comes after the
// decision that relaunched the claim published that launch (supervise.Machine.View); one applied
// after it finds the row gone. The settle that follows finds the row finished. A lease another
// attempt took since is record.ErrOutboxLeaseLost, and that attempt ends the row.
//
// Where the row ends undelivered because the claim of token had failed or retired when deliverHeld
// read it (ended, its state then; "" for a row that ends on any other read), and the workflow sends
// the ask to no launch, the end reads the claim once more, last before it commits. Only where the
// claim has still failed or retired, or the daemon supervises none, does no launch get the ask, and
// the end tells the architect that owns the issue so, in this transaction (mergeForwardLost, at the
// phase the issue stands in under the lock). A claim relaunched since the reads that decided the
// sending holds a launch whose ready waits for the fact lock: applied after this end, it finds no
// row of the ask and sends the ask itself (the workflow's askAgainAtLaunch), so nobody is told the
// ask was lost. A relaunch after that last read and before the commit is told as lost all the same,
// and the notice names the retry that starts the claim again.
//
// The claim's machine is found under the lock without the supervisor's lock, in the lock-free
// list of the machines the daemon supervises (claimNow), and its view is read there too, as a
// fact's step record reads its agent (workflowRuntime.stepAgent). A lookup through the
// supervisor's lock (supervisor.Machine) under the fact lock would wait on a supervisor.Create,
// which holds that lock while its admission waits on the fact lock (store.Store.AdmitClaim): a wait
// PostgreSQL cannot see, until the idle bound of this transaction ended it and lost the row's end.
func (r *outbox) endMergeForwardAsk(ctx context.Context, row record.OutboxRow, payload record.MergeForwardMessage, token claim.Token, delivered bool, told uint64,
	ended supervise.ClaimState, attributes []any) error {
	var launch uint64
	var asked bool
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := intake.SerializeFacts(ctx, tx); err != nil {
			return err
		}
		if err := r.records.FinishLeasedOutbox(ctx, tx, row.ID, row.LeaseToken); err != nil {
			return err
		}
		launch, _ = r.claimNow(token)
		var err error
		asked, err = workflow.MergeForwardAskEnded(ctx, r.records, tx, r.deployment, row.Issue, payload, token, delivered, told, launch, r.now().UTC())
		if err != nil || asked || ended == "" {
			return err
		}
		_, state := r.claimNow(token)
		if !claimEnded(state) {
			return nil
		}
		issue, err := r.records.Issue(ctx, tx, row.Issue)
		if err != nil || issue == nil {
			return err
		}
		return r.mergeForwardLost(ctx, tx, row, issue.Phase, token, payload, cmp.Or(state, ended))
	}); err != nil {
		return fmt.Errorf("end the merge-forward ask of %s to its %s: %w", row.Issue, payload.Role, err)
	}
	if asked {
		r.log.Info("outbox merge-forward ask sent again, to a launch its row did not reach", append(attributes, "told", told, "launch", launch)...)
	}
	return nil
}

// claimNow is token's claim as its machine's view shows it now, found in the lock-free list of the
// machines the daemon supervises (supervisor.supervisedMachine), so the end of an ask's row reads
// it under the fact lock (endMergeForwardAsk): its launch, 0 where the claim has failed or retired
// or the daemon supervises none, and the state of that view, "" for none.
func (r *outbox) claimNow(token claim.Token) (uint64, supervise.ClaimState) {
	machine, supervised := r.supervisor.supervisedMachine(token)
	if !supervised {
		return 0, ""
	}
	held := machine.View()
	if claimEnded(held.State) {
		return 0, held.State
	}
	return held.Generation, held.State
}
