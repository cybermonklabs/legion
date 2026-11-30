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
	"github.com/sjawhar/legion/daemon/internal/texts"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// conflictRoleMessage uses held delivery because the conflict can still require the owner's
// attention after that role resumes. A stale row finishes without waking the role.
func (r *outbox) conflictRoleMessage(ctx context.Context, row record.OutboxRow, payload record.RoleMessage) error {
	if r.supervisor == nil {
		return errors.New("conflict notice executor has no claim supervisor")
	}
	token := claim.Token(payload.Role)
	role, _ := token.Role() // DecodeOutboxPayload validates the token.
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
	attributes := []any{"row", row.ID, "issue", row.Issue, "role", role, "head", notice.Head}
	if issue == nil {
		r.log.Info("outbox conflict notice finished undelivered: the workflow no longer owes it", attributes...)
		return nil
	}
	// A row an earlier release queued has no kind and is published as its body, at the urgency
	// the list gives the kind for the role.
	var message any = record.ConflictNotice(row.Issue, pr)
	urgency := payload.Urgency
	if payload.Kind == "" {
		message, urgency = payload.Body, texts.UrgencyOf(texts.ConflictNotice, role, texts.Variant{})
	}
	return r.deliverHeld(ctx, row, heldMessage{issue: *issue, token: token, role: role,
		what: "the conflict notice for " + row.Issue, summary: noticeSummary(texts.ConflictNotice, row.Issue),
		payload: message, urgency: urgency, attributes: attributes,
		claimEnded: "outbox conflict notice finished undelivered: the role's claim has failed or retired",
		delivered:  "outbox conflict notice delivered",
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
				return workflow.ConflictNoticeEnded(ctx, r.records, tx, row.Issue, notice, token, delivered, told, current, r.now().UTC())
			})
		},
	})
}
