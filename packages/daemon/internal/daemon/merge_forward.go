package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// mergeForwardMessage publishes one message of a merge forward (record.MergeForwardMessage,
// dispatch://INFRA-4374 R1) to the Envoy topic of the claim it names (record.MergeForwardMessage.
// Claim), which the workflow read as the worker on the step of the role it names, or, for a row
// that names none, of that role's own token on the row's issue (record.ClaimOrOwn), and to nothing
// else: the ask that the agent of the task's implementation step, or in merging the merger, merge the base forward and push,
// the hold that tells the worker of the phase the issue stays in to stop writing the workspace
// while it does, and, once the merge lands, the landed to that worker, and a queued review, which
// nothing writes, to the reviewer (payload.MessageOf, with the repository of the pull request as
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
// leftMergeForwardAt and withdrawalLeft list each case). The rule reads the roles the deployment
// this daemon booted with defines (r.deployment) and the roles the issue's stored plan defines: a
// row to a role neither defines, one a restart since it was queued dropped among them, is no
// longer delivered, since a wake would resume a claim whose launch then fails. Role-message rows
// run in no order of the issue's, so a hold still queued behind its landed would otherwise tell
// the worker to wait for a head that already came.
// What follows - a claim that failed or retired, the design gate, the wake and the publish - is
// deliverHeld's, as it is a merge-queue removal's.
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
		issue, pr, left, err = workflow.MergeForwardAt(ctx, r.records, tx, r.deployment, row.Issue, payload)
		return err
	}); err != nil {
		return fmt.Errorf("read the issue and the pull request of %s: %w", row.Issue, err)
	}
	if issue == nil {
		left = "the issue is not recorded"
	}
	attributes := []any{"row", row.ID, "issue", row.Issue, "role", payload.Role, "step", payload.Step, "head", payload.Head}
	var end func(context.Context, bool, uint64) error
	ask := payload.Step == record.MergeForwardAsk
	if ask {
		end = func(ctx context.Context, delivered bool, told uint64) error {
			return r.endMergeForwardAsk(ctx, row, payload, token, delivered, told, attributes)
		}
	}
	raised, err := r.noticeRaised(ctx, row.ID)
	if err != nil {
		return err
	}
	if left != "" && !raised {
		if err := r.endUndelivered(ctx, row, end); err != nil {
			return err
		}
		r.log.Info("outbox merge-forward message finished undelivered: the workflow no longer delivers it", append(attributes, "why", left)...)
		r.releaseReviewHold(row.Issue, token, row.ID)
		return nil
	}
	if issue == nil || pr == nil {
		// Do not publish again. The row still names the original head and carries the words
		// that the core owes its issue if no take arrives.
		var issueRepo string
		if issue != nil {
			issueRepo = issue.GitHubRepo
		}
		basis := record.PullRequest{Repo: payload.RepoOf(issueRepo)}
		if pr != nil {
			basis = *pr
		}
		return r.deliverHeld(ctx, row, heldMessage{token: token, role: payload.Role, phase: payload.Phase,
			what: fmt.Sprintf("the merge-forward %s of %s", payload.Step, row.Issue), message: payload.MessageOf(row.Issue, basis, false),
			attributes: attributes, end: end, stale: left})
	}
	// A review role — the reviewer, or a role of type review the deployment or the issue's plan
	// defines — is told that its process starts again at the new head, as the machine relaunches it
	// (record.MergeForwardMessage.MessageOf). Whether it is one is read once for the attempt, for the
	// row's issue (supervise.Deps.RoleCommits), and the delivery takes that answer
	// (heldMessage.reviews); a read that fails leaves the row to its next attempt.
	reviews, err := r.supervisor.deps.RoleCommits.ReviewsRecordedHead(ctx, row.Issue, payload.Role)
	if err != nil {
		return fmt.Errorf("the merge-forward %s of %s: read whether its %s reviews a recorded head: %w", payload.Step, row.Issue, payload.Role, err)
	}
	message := payload.MessageOf(row.Issue, *pr, reviews)
	return r.deliverHeld(ctx, row, heldMessage{issue: *issue, phase: payload.Phase, token: token, role: payload.Role,
		what: fmt.Sprintf("the merge-forward %s of %s", payload.Step, row.Issue), message: message,
		attributes: attributes, delivered: "outbox merge-forward message delivered", end: end, sentLaunch: payload.SentLaunch,
		creditUnnamedHolder: ask, reviews: reviews, stale: left})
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
func (r *outbox) endMergeForwardAsk(ctx context.Context, row record.OutboxRow, payload record.MergeForwardMessage, token claim.Token, delivered bool, told uint64, attributes []any) error {
	var launch uint64
	var asked bool
	if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), r.pool, func(ctx context.Context, tx pgx.Tx) error {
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
		asked, err = workflow.MergeForwardAskEnded(ctx, r.records, r.log, tx, row.Issue, payload, token, delivered, told, launch, r.now().UTC())
		return err
	}); err != nil {
		return fmt.Errorf("end the merge-forward ask of %s to its %s: %w", row.Issue, payload.Role, err)
	}
	if asked {
		r.log.Info("outbox merge-forward ask sent again, to a launch its row did not reach", append(attributes, "told", told, "launch", launch)...)
	}
	return nil
}
