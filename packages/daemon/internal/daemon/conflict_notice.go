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

func (r *outbox) conflictRoleMessage(ctx context.Context, row record.OutboxRow, payload record.RoleMessage) error {
	if r.supervisor == nil {
		return errors.New("conflict notice executor has no claim supervisor")
	}
	token := claim.Token(payload.Role)
	role, err := r.recipientRole(ctx, token)
	if err != nil {
		return err
	}
	notice := *payload.Conflict
	var issue *record.Issue
	var pr *record.PullRequest
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, pr, err = workflow.ConflictNoticeAt(ctx, r.records, tx, row.Issue, notice, token)
		return err
	}); err != nil {
		return err
	}
	raised, err := r.noticeRaised(ctx, row.ID)
	if err != nil {
		return err
	}
	attributes := []any{"row", row.ID, "issue", row.Issue, "role", role, "head", notice.Head}
	if issue == nil && !raised {
		r.log.Info("outbox conflict notice finished undelivered: the workflow no longer owes it", attributes...)
		r.releaseReviewHold(row.Issue, token, row.ID)
		return nil
	}
	end := func(ctx context.Context, result heldMessageResult) error {
		return store.TransactScoped(ctx, r.pool, "finish a conflict notice", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
			if err := r.recordOwedNotice(ctx, tx, row); err != nil {
				return err
			}
			if err := r.records.FinishLeasedOutbox(ctx, tx, row.ID, row.LeaseToken); err != nil {
				return err
			}
			var current uint64
			held, err := r.heldClaim(ctx, tx, token)
			if err != nil {
				return err
			}
			if !supervise.FailedOrRetired(held.State) && held.Generation > result.afterLaunch {
				current = held.Generation
			}
			return workflow.ConflictNoticeEnded(ctx, r.records, tx, row.Issue, notice, token, result.delivered, result.told, current, r.now().UTC())
		})
	}
	if issue == nil {
		return r.deliverHeld(ctx, row, heldMessage{token: token, role: role, what: "the conflict notice for " + row.Issue,
			message: payload.Body, attributes: attributes, end: end, stale: "the workflow no longer owes it"})
	}

	reviews, err := r.supervisor.deps.RoleCommits.ReviewsRecordedHead(ctx, row.Issue, role)
	if err != nil {
		return fmt.Errorf("the conflict notice for %s: read whether its %s reviews a recorded head: %w", row.Issue, role, err)
	}
	return r.deliverHeld(ctx, row, heldMessage{issue: *issue, token: token, role: role,
		what: "the conflict notice for " + row.Issue, message: record.ConflictNotice(pr), attributes: attributes,
		delivered: "outbox conflict notice delivered", reviews: reviews, end: end})
}

func (r *outbox) recipientRole(ctx context.Context, token claim.Token) (claim.Role, error) {
	held, err := r.heldClaim(ctx, nil, token)
	if err != nil {
		return "", err
	}
	if role := held.Role; role != "" {
		return role, nil
	}
	slot, _ := token.Slot()
	return claim.Role(slot), nil
}
