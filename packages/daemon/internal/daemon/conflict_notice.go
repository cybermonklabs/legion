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
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// conflictRoleMessage runs a conflict notice through the notice core (deliverHeld), since the
// conflict can still require the owner's attention after that role resumes. A row whose conflict
// the workflow no longer owes finishes without a publish before the core raises it; once raised, it
// is held, never published, and is written on its issue with one alert at the core's bound. Its end
// records whether a session of the owner took it (workflow.ConflictNoticeEnded).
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
	end := func(ctx context.Context, delivered bool, told uint64) error {
		return store.Transact(pg.InClass(ctx, pg.ClassFacts), r.pool, func(ctx context.Context, tx pgx.Tx) error {
			if err := intake.SerializeFacts(ctx, tx); err != nil {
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
			if held.State != supervise.StateFailed {
				current = held.Generation
			}
			return workflow.ConflictNoticeEnded(ctx, r.records, tx, row.Issue, notice, token, delivered, told, current, r.now().UTC())
		})
	}
	if issue == nil {
		return r.deliverHeld(ctx, row, heldMessage{token: token, role: role, what: "the conflict notice for " + row.Issue,
			message: payload.Body, attributes: attributes, end: end, stale: "the workflow no longer owes it"})
	}
	// Whether the role is a review role on the issue is read once for the attempt, by the daemon's
	// reader (supervise.Deps.RoleCommits) of the claim's role, and the delivery takes that answer
	// (heldMessage.reviews).
	reviews, err := r.supervisor.deps.RoleCommits.ReviewsRecordedHead(ctx, row.Issue, role)
	if err != nil {
		return fmt.Errorf("the conflict notice for %s: read whether its %s reviews a recorded head: %w", row.Issue, role, err)
	}
	return r.deliverHeld(ctx, row, heldMessage{issue: *issue, token: token, role: role,
		what: "the conflict notice for " + row.Issue, message: record.ConflictNotice(pr), attributes: attributes,
		delivered: "outbox conflict notice delivered", reviews: reviews, end: end})
}

// recipientRole is the role of token's claim: the role of the step its agent runs, as the claim's
// machine holds it, or as its stored claim records it where the supervisor holds no machine of it
// (heldClaim), which its pod-update sweep and its delivery gate judge it by (podClaimRoles,
// supervise.Deps.DeliveryWaits), and, where the store holds no claim of token, its slot's name,
// which is the role of a claim named for its role. A numbered agent's slot (`critic-2`) names no
// role, and a row to it is delivered only to a claim this daemon supervises (deliverHeld).
func (r *outbox) recipientRole(ctx context.Context, token claim.Token) (claim.Role, error) {
	held, err := r.heldClaim(ctx, nil, token)
	if err != nil {
		return "", err
	}
	if role := held.Role; role != "" {
		return role, nil
	}
	slot, _ := token.Slot() // DecodeOutboxPayload validates the token.
	return claim.Role(slot), nil
}
