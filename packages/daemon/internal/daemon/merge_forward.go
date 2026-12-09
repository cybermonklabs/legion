package daemon

import (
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
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// mergeForwardMessage publishes one message of a merge forward (record.MergeForwardMessage,
// dispatch://INFRA-4374 R1) to the Envoy topic of the claim it names (record.MergeForwardMessage.
// Claim), which the workflow read as the worker on the step of the role it names, or, for a row
// that names none, of that role's own token on the row's issue (record.ClaimOrOwn), and to nothing
// else: the ask that the agent of the task's implementation step, or in merging the merger, merge the base forward and push,
// the hold that tells the worker of the phase the issue stays in to stop writing the workspace
// while it does, and, once the merge lands, the landed to that worker, and a queued review, which
// nothing writes, to the reviewer (payload.Message, with the repository of the pull request as
// this attempt reads it). It stops nothing it reaches.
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
// leftMergeForwardAt and withdrawalLeft list each case). The rule reads the issue's stored plan
// as well as the engine's deployment (r.deployment, workflow.Engine.Deployment).
// A role defined by neither is no longer delivered to: its launch would fail.
// Role-message rows run in no order of the issue's, so a hold still queued
// behind its landed would otherwise tell the worker to wait for a head that already came.
// What follows - the design gate, the wake and the publish - is deliverHeld's, as it is a
// merge-queue removal's. A claim that failed or retired is deliverHeld's too, with two rules of
// this message's own. A message to the issue's owner whose claim has failed or retired waits for the
// owner's next start, since the owner's own steps wait on the ask (heldMessage.ownerWaits): the
// daemon starts a failed owner again at its failure where its issue stands at a step or a retro
// only the owner ends, and an operator's retry and a re-admission start it too. A review to another
// agent's claim that failed or retired finishes undelivered, and the architect that owns the issue
// is told it will not reach that agent (endLostReview, mergeForwardLost). An ask to such a claim
// finishes undelivered too, and its end tells the architect only where it finds that no launch of
// the claim gets the ask (endMergeForwardAsk): a relaunch of the claim is sent the ask, by that end
// or by the new launch's ready. A hold or a landed to such a claim finishes undelivered with no
// more: its agent is the worker of the step the issue stands at, whose failed claim holds that
// step, and whose retry starts it again at the record's head.
//
// An ask tells no launch below the one the row was sent at (record.MergeForwardMessage.SentLaunch).
// The row ends undelivered at a launch below that number. The workflow knows no live launch of
// the claim, so it sends an ask at reopen at the launch after the last one told. This avoids
// telling a launch twice when the merge may still be running. A resend at launch ready uses that
// launch's number, and the claim cannot move to an earlier launch. The act's ask sets no minimum.
//
// A row of an ask ends in a transaction of its own that holds the fact lock (endMergeForwardAsk),
// whether it ends undelivered or delivered, because the ready of a launch of the asked role sends
// the ask only where no row of it is queued, and leaves the ask to such a row (the workflow's
// askAgainAtLaunch). Every read this attempt ends the row on is made before the end lands - the
// rule above, the claim deliverHeld reads failed, the launch the publish reached - and the role
// can be relaunched and its new launch come ready in between. So the end reads the claim again
// under that lock, and the workflow sends the ask to a launch the row did not reach
// (workflow.MergeForwardAskEnded). The row is the workflow's, and the executor writes no row of
// the ask and no launch of the record's ask: it deletes its own row and hands the workflow what
// it read. The other steps end as they always did: no ready leaves anything to them.
func (r *outbox) mergeForwardMessage(ctx context.Context, row record.OutboxRow, payload record.MergeForwardMessage) error {
	if r.notices == nil {
		return errors.New("merge-forward message executor has no Envoy publisher")
	}
	if r.supervisor == nil {
		return errors.New("merge-forward message executor has no claim supervisor")
	}
	token, err := record.ClaimOrOwn(r.project, row.Issue, payload.Role, payload.Claim)
	if err != nil {
		return fmt.Errorf("the %s of %s: %w", payload.Role, row.Issue, err)
	}
	var issue *record.Issue
	var pr *record.PullRequest
	var left string
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, pr, left, err = workflow.MergeForwardAt(ctx, r.records, tx, r.deployment, row.Issue, payload.PullRequest, payload.Role, payload.Step, payload.Head)
		return err
	}); err != nil {
		return fmt.Errorf("read the issue and the pull request of %s: %w", row.Issue, err)
	}
	if issue == nil {
		left = "the issue is not recorded"
	}
	attributes := []any{"row", row.ID, "issue", row.Issue, "role", payload.Role, "step", payload.Step, "head", payload.Head}
	var end func(context.Context, bool, uint64) error
	var lost func(context.Context, supervise.ClaimState) error
	ask := payload.Step == record.MergeForwardAsk
	if ask {
		end = func(ctx context.Context, delivered bool, told uint64) error {
			return r.endMergeForwardAsk(ctx, row, payload, token, delivered, told, "", attributes)
		}
		lost = func(ctx context.Context, ended supervise.ClaimState) error {
			return r.endMergeForwardAsk(ctx, row, payload, token, false, 0, ended, attributes)
		}
	}
	if left != "" {
		if err := r.endUndelivered(ctx, row, end); err != nil {
			return err
		}
		r.log.Info("outbox merge-forward message finished undelivered: the workflow no longer delivers it", append(attributes, "why", left)...)
		return nil
	}
	if payload.Step == record.MergeForwardReview {
		// No ready sends a review again, so the claim's end loses it, and the review's row ends with
		// the notice that tells it (endLostReview).
		lost = func(ctx context.Context, ended supervise.ClaimState) error {
			return r.endLostReview(ctx, row, issue.Phase, token, payload, ended)
		}
	}
	owner, err := record.OwnerClaim(*issue)
	if err != nil {
		return err
	}
	var credential func(context.Context) error
	var reached func(context.Context, supervise.Claim, string) error
	if token == owner {
		credential = func(ctx context.Context) error { return r.ownerSlotActs(ctx, row, token, payload) }
		if ask {
			reached = func(ctx context.Context, told supervise.Claim, recipient string) error {
				return r.mergeForwardTold(ctx, row.Issue, payload.Head, token, told, recipient)
			}
		}
	}
	return r.deliverHeld(ctx, row, heldMessage{issue: *issue, token: token, role: payload.Role,
		what: fmt.Sprintf("the merge-forward %s of %s", payload.Step, row.Issue), message: payload.Message(row.Issue, *pr),
		attributes: attributes, beforePublish: credential,
		claimEnded: mergeForwardEndedLine, ownerWaits: token == owner, claimLost: lost, reached: reached,
		delivered: "outbox merge-forward message delivered", end: end, sentLaunch: payload.SentLaunch,
		creditUnnamedHolder: ask,
		toldAlready:         "outbox merge-forward ask finished undelivered: the launch that holds the role was told it already"})
}

// mergeForwardTold records whom the merge-forward ask of head reached agent, the issue's owner
// (told, the owner's claim as deliverHeld read it before the publish, and recipient, the session
// the listener named), on the merge forward the record holds (record.Store.MarkMergeForwardTold),
// in a transaction of its own before the row is finished. The mark is built by the one rule an
// owner-step's run is marked by too (ownerToldMark), and the owner's catch-up at a later launch
// reads it by the one rule of told (workflow's toldNow), so the ask is named only to a session that
// was not told it (workflow's untoldMergeForward). A delivered row is deleted, so this is the one
// record of whom it reached. A mark that names nobody records nothing, and the owner's next launch
// is told the ask in its catch-up: a repeat, never an ask left untold.
func (r *outbox) mergeForwardTold(ctx context.Context, issue, head string, agent claim.Token, told supervise.Claim, recipient string) error {
	mark, ok := ownerToldMark(told, recipient)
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
// owner of the row's issue (record.OwnerClaim), the one message mergeForwardMessage sets it on:
// the message asks the owner for an act as the message's role, so the owner's slot holds the App
// of that role first (ownerSlotFor, the gate an owner-step passes too). The ask is an act as the
// agent of the task's implementation step, the merge forward the record holds asked of the owner,
// for which the slot acts as the implementer (record.OwnerActsForMerge), so the runtime writes the
// slot and the ask waits until its gh files hold the implement App; in a pod whose launcher of the
// owner's slot cannot answer a credential check, the ask waits until the pod's update round, which
// that wait opens, replaces the pod (slotHoldsApp, ownerCheckDrift). The review a landing asks of
// the reviewer is an act as the reviewer, an approval GitHub refuses from the pull request's
// author, the implement App, so it waits while the owner's slot acts as an App of another role,
// through the owner's retro of its own implementation step and through a merge forward asked of
// it, and then until the write-back of the owner's own App has reached its gh files: it reaches
// the owner once, after that write-back. The landed told to the owner at its own step says to go
// on with that step at the new head, so it waits the same way for that step's App. The hold asks
// no act, only that the worker stop writing the workspace, and goes at once; so does the
// withdrawal, which tells the owner that the merge is no longer its work and asks no act either,
// and which is queued once the ask is withdrawn, when the slot no longer acts as the implementer
// for it.
func (r *outbox) ownerSlotActs(ctx context.Context, row record.OutboxRow, token claim.Token, payload record.MergeForwardMessage) error {
	if payload.Step == record.MergeForwardHold || payload.Step == record.MergeForwardWithdrawn {
		return nil
	}
	return r.ownerSlotFor(ctx, row, token, payload.Role, errNoticeWaits, "merge-forward "+string(payload.Step)+" row")
}

// mergeForwardEndedLine is the line of a merge-forward message that finished undelivered because
// the claim it reaches has failed or retired (mergeForwardMessage, deliverHeld).
const mergeForwardEndedLine = "outbox merge-forward message finished undelivered: the role's claim has failed or retired"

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
// the delivery reached (0 for a row that ends undelivered), and the claim's launch as read under
// the lock, 0 where the claim has failed or retired or the daemon supervises none
// (workflow.MergeForwardAskEnded). A ready applied before the lock was taken is one the claim read
// shows the launch of, since a launch's ready comes after the decision that relaunched the claim
// published that launch (supervise.Machine.View); one applied after it finds the row gone. The
// settle that follows finds the row finished. A lease another attempt took since is
// record.ErrOutboxLeaseLost, and that attempt ends the row.
//
// Where the row ends undelivered because the claim of token had failed or retired when deliverHeld
// read it (ended, its state then; "" for a row that ends on any other read), and the workflow sends
// the ask to no launch, the end tells the architect that owns the issue so, in this transaction
// (mergeForwardLost, at the phase the issue stands in under the lock): only where the claim read
// under the lock has still failed or retired, or the daemon supervises none, does no launch get the
// ask. A claim relaunched since the reads that decided the sending holds a launch whose ready waits
// for the fact lock: applied after this end, it finds no row of the ask and sends the ask itself
// (the workflow's askAgainAtLaunch), so nobody is told the ask was lost.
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
		launch = 0
		if held := r.supervisedClaim(token); !record.ClaimEnded(held.State) {
			launch = held.Generation
		}
		var err error
		if asked, err = workflow.MergeForwardAskEnded(ctx, r.records, tx, row.Issue, payload, token, delivered, told, launch, r.now().UTC()); err != nil {
			return err
		}
		if ended == "" || asked || launch != 0 {
			return nil
		}
		issue, err := r.records.Issue(ctx, tx, row.Issue)
		if err != nil || issue == nil {
			return err
		}
		return r.mergeForwardLost(ctx, tx, row, issue.Phase, token, payload, ended)
	}); err != nil {
		return fmt.Errorf("end the merge-forward ask of %s to its %s: %w", row.Issue, payload.Role, err)
	}
	if asked {
		r.log.Info("outbox merge-forward ask sent again, to a launch its row did not reach", append(attributes, "told", told, "launch", launch)...)
	}
	return nil
}
