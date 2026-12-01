package daemon

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// historicalStallNotice names episodes a later head or claim cannot undo. Their queued Notice is
// the durable debt until an architect receives it; neither a terminal claim nor a resend cap is
// evidence of receipt.
func historicalStallNotice(notice record.Notice) bool {
	return notice.Kind == "pr-closed-unmerged" || notice.Kind == "pull-request-read-unavailable"
}

// stallRoleMessage delivers a stall notice (record.RoleMessage.Stall) as conflictRoleMessage
// delivers a conflict's: held, because the stall still asks the owner to act after that role
// resumes (dispatch://INFRA-6565 R4). Each attempt reads the record first and finishes the row
// undelivered once the workflow no longer owes it (workflow.StallNoticeAt: the stall resolved,
// the head or the phase moved, the pull request closed); otherwise deliverHeld waits for the
// owner's session, wakes a released role, and publishes. The end records the launch the delivery
// reached and sends the stall again to a launch that came up while the row was queued
// (workflow.StallNoticeEnded).
func (r *outbox) stallRoleMessage(ctx context.Context, row record.OutboxRow, payload record.RoleMessage) error {
	if r.supervisor == nil {
		return errors.New("stall notice executor has no claim supervisor")
	}
	token := claim.Token(payload.Role)
	role, _ := token.Role() // DecodeOutboxPayload validates the token.
	stall := *payload.Stall
	var issue *record.Issue
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, _, _, err = workflow.StallNoticeAt(ctx, r.records, tx, row.Issue, stall, token)
		return err
	}); err != nil {
		return err
	}
	attributes := []any{"row", row.ID, "issue", row.Issue, "role", role, "head", stall.Head, "cause", string(stall.Cause), "detail", stall.Detail}
	if issue == nil {
		r.log.Info("outbox stall notice finished undelivered: the workflow no longer owes it", attributes...)
		return nil
	}
	return r.deliverHeld(ctx, row, heldMessage{issue: *issue, token: token, role: role,
		what: "the stall notice " + string(stall.Cause) + " for " + row.Issue, message: payload.Body, attributes: attributes,
		claimEnded: "outbox stall notice finished undelivered: the role's claim has failed or retired",
		delivered:  "outbox stall notice delivered",
		end: func(ctx context.Context, delivered bool, told uint64) error {
			return store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
				if err := intake.SerializeFacts(ctx, tx); err != nil {
					return err
				}
				if err := r.records.FinishLeasedOutbox(ctx, tx, row.ID, row.LeaseToken); err != nil {
					return err
				}
				var current uint64
				if held := r.supervisedClaim(token); !supervise.FailedOrRetired(held.State) {
					current = held.Generation
				}
				return workflow.StallNoticeEnded(ctx, r.records, tx, row.Issue, stall, token, delivered, told, current, r.now().UTC())
			})
		},
	})
}
