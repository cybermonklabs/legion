package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func holdKeptDecisions(ctx context.Context, tx pgx.Tx, token claim.Token, delivery string, kept []byte) error {
	if len(kept) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `update readmitted_approvals set held_by_delivery = $2
		where held_by_claim = $1 and held_by_delivery is not null and held_by_delivery <> $2`,
		string(token), delivery); err != nil {
		return fmt.Errorf("move the approval the task of %s held to delivery %s: %w", token, delivery, err)
	}
	if _, err := tx.Exec(ctx, `update readmitted_approvals set claimed_by = null, held_by_claim = $1, held_by_delivery = $2
		from claims holder, (select ($3::jsonb ->> 'approved')::int as approved, ($3::jsonb ->> 'latest')::int as latest) as named
		where holder.token = $1 and readmitted_approvals.issue = holder.tree
		and readmitted_approvals.approved_version = named.approved and readmitted_approvals.latest_version = named.latest
		and (readmitted_approvals.held_by_claim = $1 or readmitted_approvals.claimed_by = any(holder.delivered_rows)
			or (readmitted_approvals.claimed_by is null and readmitted_approvals.held_by_claim is null))`,
		string(token), delivery, kept); err != nil {
		return fmt.Errorf("hold the approval the task queued on %s as delivery %s names: %w", token, delivery, err)
	}
	return nil
}

func tellKeptDecisions(ctx context.Context, tx pgx.Tx, token claim.Token, delivery string) error {
	if _, err := tx.Exec(ctx, `delete from readmitted_approvals using claims holder, issues owner
		where holder.token = $1 and owner.key = readmitted_approvals.issue and owner.tree = holder.tree
		and readmitted_approvals.held_by_claim = $1 and readmitted_approvals.held_by_delivery = $2`, string(token), delivery); err != nil {
		return fmt.Errorf("tell the approval the delivery %s on %s held: %w", delivery, token, err)
	}
	return releaseKeptDecisions(ctx, tx, token, delivery)
}

func releaseKeptDecisions(ctx context.Context, tx pgx.Tx, token claim.Token, delivery string) error {
	if _, err := tx.Exec(ctx, `update readmitted_approvals set held_by_claim = null, held_by_delivery = null
		where held_by_claim = $1 and held_by_delivery = $2`, string(token), delivery); err != nil {
		return fmt.Errorf("leave the approval the delivery %s on %s held kept: %w", delivery, token, err)
	}
	return nil
}
