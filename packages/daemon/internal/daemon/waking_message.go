package daemon

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func (r *outbox) wakingRoleMessage(ctx context.Context, row record.OutboxRow, payload record.RoleMessage) error {
	if r.supervisor == nil {
		return errors.New("waking role message executor has no claim supervisor")
	}
	var issue *record.Issue
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, err = r.records.Issue(ctx, tx, row.Issue)
		return err
	}); err != nil {
		return err
	}
	if issue == nil || issue.Generation != payload.Wake.Generation || record.StandsAt(*issue) != payload.Wake.Phase {
		r.log.Info("outbox waking role message finished undelivered: issue moved", "row", row.ID, "issue", row.Issue)
		return nil
	}
	token := claim.Token(payload.Role)
	return r.deliverHeld(ctx, row, heldMessage{
		issue: *issue, token: token, role: phase.RoleFor(payload.Wake.Phase), what: "the message for " + row.Issue,
		message: payload.Body, attributes: []any{"row", row.ID, "issue", row.Issue, "role", token},
		claimEnded: "outbox waking role message finished undelivered: claim ended", delivered: "outbox waking role message delivered",
		end: func(ctx context.Context, _ bool, _ uint64) error {
			return store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
				return r.records.FinishLeasedOutbox(ctx, tx, row.ID, row.LeaseToken)
			})
		},
	})
}
