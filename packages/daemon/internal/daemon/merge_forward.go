package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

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
		issue, pr, left, err = workflow.MergeForwardAt(ctx, r.records, tx, row.Issue, payload)
		return err
	}); err != nil {
		return fmt.Errorf("read the issue and the pull request of %s: %w", row.Issue, err)
	}
	if issue == nil {
		left = "the issue is not recorded"
	}
	attributes := []any{"row", row.ID, "issue", row.Issue, "role", payload.Role, "step", payload.Step, "head", payload.Head}
	var end func(context.Context, heldMessageResult) error
	ask := payload.Step == record.MergeForwardAsk
	if ask {
		end = func(ctx context.Context, result heldMessageResult) error {
			return r.endMergeForwardAsk(ctx, row, payload, token, result, attributes)
		}
	}
	raised, err := r.noticeRaised(ctx, row.ID)
	if err != nil {
		return err
	}
	if left != "" && !raised {
		if err := r.endUndelivered(ctx, row, end, 0); err != nil {
			return err
		}
		r.log.Info("outbox merge-forward message finished undelivered: the workflow no longer delivers it", append(attributes, "why", left)...)
		r.releaseReviewHold(row.Issue, token, row.ID)
		return nil
	}
	if issue == nil || pr == nil {
		var issueRepo string
		if issue != nil {
			issueRepo = issue.GitHubRepo
		}
		basis := record.PullRequest{Repo: payload.RepoOf(issueRepo)}
		if pr != nil {
			basis = *pr
		}
		return r.deliverHeld(ctx, row, heldMessage{token: token, role: payload.Role,
			what: fmt.Sprintf("the merge-forward %s of %s", payload.Step, row.Issue), message: payload.MessageOf(row.Issue, basis, false),
			attributes: attributes, end: end, stale: left})
	}

	reviews, err := r.supervisor.deps.RoleCommits.ReviewsRecordedHead(ctx, row.Issue, payload.Role)
	if err != nil {
		return fmt.Errorf("the merge-forward %s of %s: read whether its %s reviews a recorded head: %w", payload.Step, row.Issue, payload.Role, err)
	}
	message := payload.MessageOf(row.Issue, *pr, reviews)
	return r.deliverHeld(ctx, row, heldMessage{issue: *issue, token: token, role: payload.Role,
		what: fmt.Sprintf("the merge-forward %s of %s", payload.Step, row.Issue), message: message,
		attributes: attributes, delivered: "outbox merge-forward message delivered", end: end, sentLaunch: payload.SentLaunch,
		creditUnnamedHolder: ask, reviews: reviews, stale: left,
		mergeRules: supervise.MergerRulesApply(payload.Role, payload.Phase) &&
			(payload.Step == record.MergeForwardAsk || payload.Step == record.MergeForwardLanded)})
}

func (r *outbox) endMergeForwardAsk(ctx context.Context, row record.OutboxRow, payload record.MergeForwardMessage, token claim.Token, result heldMessageResult, attributes []any) error {
	var launch uint64
	var asked bool
	if err := store.TransactScoped(ctx, r.pool, "end a merge-forward ask", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		if err := r.recordOwedNotice(ctx, tx, row); err != nil {
			return err
		}
		if err := r.records.FinishLeasedOutbox(ctx, tx, row.ID, row.LeaseToken); err != nil {
			return err
		}
		launch = 0
		held, err := r.heldClaim(ctx, tx, token)
		if err != nil {
			return err
		}
		if !record.ClaimEnded(held.State) && held.Generation > result.afterLaunch {
			launch = held.Generation
		}
		asked, err = workflow.MergeForwardAskEnded(ctx, r.records, r.log, tx, row.Issue, payload, token, result.delivered, result.told, launch, r.now().UTC())
		return err
	}); err != nil {
		return fmt.Errorf("end the merge-forward ask of %s to its %s: %w", row.Issue, payload.Role, err)
	}
	if asked {
		r.log.Info("outbox merge-forward ask sent again, to a launch its row did not reach", append(attributes, "told", result.told, "launch", launch)...)
	}
	return nil
}
