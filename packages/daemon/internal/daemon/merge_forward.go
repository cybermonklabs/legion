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
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// mergeForwardMessage publishes one message of a merge forward (record.MergeForwardMessage,
// dispatch://INFRA-4374 R1) to the Envoy topic of the role it names on the row's issue, and to
// nothing else. A head-specific reviewer read uses kept delivery and the reviewer's
// clone gate (publishKeptToRole). Other steps use deliverHeld: a released role must
// be woken because no phase start carries an outstanding merge request.
//
// An ended kept read returns a typed refusal. Its settlement records the failure
// for the issue and architect and queues a durable independent read assignment,
// without changing the held head's decision (finishRefused, refuseForwardRead).
//
// Each attempt first reads the issue, its pull request and whether its tree lingers in one
// transaction, and finishes the row undelivered, with one log line naming why, once the message is
// no longer to be delivered by the workflow's rule for these rows (workflow.MergeForwardAt, whose
// leftMergeForwardAt lists each case). The rule reads the roles the deployment the daemon's engine
// holds defines (r.deployment, workflow.Engine.Deployment): a row to a role that deployment no
// longer defines is no longer delivered, since a wake would resume a claim whose launch then
// fails. Role-message rows run in no order of the issue's, so a hold still queued behind its
// landed would otherwise tell the worker to wait for a head that already came.
// A message stops no role it reaches.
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
	token, err := roleToken(r.project, row, payload.Role)
	if err != nil {
		return err
	}
	var issue *record.Issue
	var pr *record.PullRequest
	var left string
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, pr, left, err = workflow.MergeForwardAt(ctx, r.records, tx, r.deployment, row.Issue, payload.PullRequest, payload.Role, payload.Step, payload.Head)
		if err == nil && pr != nil && pr.MergeForward != nil && pr.MergeForward.Read != nil {
			token, err = record.ReadWorkerClaim(ctx, r.records, tx, r.project, row.Issue, payload.Role)
		}
		return err
	}); err != nil {
		return fmt.Errorf("read the issue and the pull request of %s: %w", row.Issue, err)
	}
	if issue == nil {
		left = "the issue is not recorded"
	}
	if left == "" && payload.Landed != "" && pr != nil && pr.HeadSHA != payload.Landed {
		left = "the message names an earlier landed head"
	}
	attributes := []any{"row", row.ID, "issue", row.Issue, "role", payload.Role, "step", payload.Step, "head", payload.Head}
	var end func(context.Context, bool, uint64) error
	ask := payload.Step == record.MergeForwardAsk
	if ask {
		end = func(ctx context.Context, delivered bool, told uint64) error {
			return r.endMergeForwardAsk(ctx, row, payload, token, delivered, told, attributes)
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
		ended, err := r.publishKeptToRole(ctx, row, token, keptRoleMessage{
			what: "the forward-merge read", subject: "the forward-merge read of " + row.Issue,
			who: "the reviewer", after: "the head changed", took: "the read", role: payload.Role,
			message: payload.Message(row.Issue, pr.Repo), kept: "outbox forward-merge read kept for the reviewer", fields: attributes,
			atReviewHead: true,
		})
		if ended != nil {
			return ended
		}
		return err
	}
	return r.deliverHeld(ctx, row, heldMessage{issue: *issue, token: token, role: payload.Role,
		what: fmt.Sprintf("the merge-forward %s of %s", payload.Step, row.Issue), message: payload.Message(row.Issue, pr.Repo),
		attributes: attributes,
		claimEnded: "outbox merge-forward message finished undelivered: the role's claim has failed or retired",
		delivered:  "outbox merge-forward message delivered", end: end, sentLaunch: payload.SentLaunch,
		creditUnnamedHolder: ask,
		toldAlready:         "outbox merge-forward ask finished undelivered: the launch that holds the role was told it already"})
}

// endMergeForwardAsk ends row, a row of payload's ask, in one transaction that holds the fact lock
// (intake.SerializeFacts): it deletes the row under the lease this attempt holds
// (record.Store.FinishLeasedOutbox), reads the asked role's claim there, and hands the workflow
// the row's payload, whether the row was delivered, told, the launch the delivery reached (0 for
// a row that ends undelivered), and the claim's launch as read under the lock, 0 where the claim
// has failed or retired or the daemon supervises none (workflow.MergeForwardAskEnded). A ready
// applied before the lock was taken is one the claim read shows the launch of, since a launch's
// ready comes after the decision that relaunched the claim published that launch
// (supervise.Machine.View); one applied after it finds the row gone. The settle that follows finds
// the row finished. A lease another attempt took since is record.ErrOutboxLeaseLost, and that
// attempt ends the row.
func (r *outbox) endMergeForwardAsk(ctx context.Context, row record.OutboxRow, payload record.MergeForwardMessage, token claim.Token, delivered bool, told uint64, attributes []any) error {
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
		asked, err = workflow.MergeForwardAskEnded(ctx, r.records, tx, row.Issue, payload, token, delivered, told, launch, r.now().UTC())
		return err
	}); err != nil {
		return fmt.Errorf("end the merge-forward ask of %s to its %s: %w", row.Issue, payload.Role, err)
	}
	if asked {
		r.log.Info("outbox merge-forward ask sent again, to a launch its row did not reach", append(attributes, "told", told, "launch", launch)...)
	}
	return nil
}

// refuseForwardRead runs under the fact lock in finishRefused. The decision may
// have changed since delivery failed, so only a still-current read gets recovery
// work and a refusal notice. Finishing the leased row commits all three together.
// The recovery start is queued as the workflow queues the reviewer's own start
// (workflow.StartRow), so its task already ends with the round's sentences.
func (r *outbox) refuseForwardRead(ctx context.Context, tx pgx.Tx, row record.OutboxRow, payload record.MergeForwardMessage, why string) error {
	issue, pr, left, err := workflow.MergeForwardAt(ctx, r.records, tx, r.deployment, row.Issue,
		payload.PullRequest, payload.Role, payload.Step, payload.Head)
	if err != nil || issue == nil || left != "" {
		return err
	}
	if payload.Step != record.MergeForwardReview || !record.StandsIn(*issue, phase.Merging) ||
		pr.MergeForward.Read == nil || pr.MergeForward.Read.State != record.ForwardNeedsReview ||
		pr.HeadSHA != payload.Landed {
		return nil
	}
	token, err := record.ReadWorkerClaim(ctx, r.records, tx, r.project, row.Issue, payload.Role)
	if err != nil {
		return err
	}
	reason := fmt.Sprintf("The independent forward-merge read of %s PR #%d was not delivered: %s. The old head is %s and the unread head is %s. The merger remains held. Legion queued the exact-head read as a durable assignment for reviewer claim %s. Recover that claim when the reviewer can run again. Only the registered reviewer's approval of %s releases the merger. No phase or review round changed.",
		row.Issue, pr.Number, why, payload.Head, payload.Landed, token, payload.Landed)
	at := r.now().UTC()
	start, err := workflow.StartRow(ctx, tx, r.records, row.Issue, record.SuperviseRequest{Op: "start", Tree: issue.Tree,
		Role: payload.Role, Claim: token, Generation: issue.Generation, Task: payload.Message(row.Issue, pr.Repo),
		ForwardRead: &record.ForwardMergeRead{Number: pr.Number, OldHead: payload.Head, Head: payload.Landed}}, at)
	if err != nil {
		return err
	}
	if err := r.records.Enqueue(ctx, tx, start); err != nil {
		return err
	}
	for _, payload := range []record.OutboxPayload{record.MessagePost{Body: reason},
		record.Notice{Kind: "message-refused", Role: claim.RoleArchitect, Reason: reason}} {
		next, err := record.NewOutboxRow(row.Issue, payload, at)
		if err != nil {
			return err
		}
		if err := r.records.Enqueue(ctx, tx, next); err != nil {
			return err
		}
	}
	return nil
}
