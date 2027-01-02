package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// TransactTask runs write, which writes a task of the claim token, in one transaction. Where the task names what a
// person decided (kept), or the claim holds some of it, the transaction is TransactKept's. The task that the store has for
// the claim counts too: a write whose commit was not answered can still give the claim back what that task names. Every
// other task write takes no shared lock.
func (s *Store) TransactTask(ctx context.Context, token claim.Token, kept []byte, write func(context.Context, pgx.Tx) error) error {
	if len(kept) == 0 {
		err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
			var holds bool
			if err := tx.QueryRow(ctx, `select exists (select 1 from parked_decisions where held_by_claim = $1)
				or exists (select 1 from kept_approvals where held_by_claim = $1)
				or exists (select 1 from pending_task_deliveries where claim_token = $1 and kept_decisions <> '{}'::jsonb)`, string(token)).Scan(&holds); err != nil {
				return fmt.Errorf("read whether %s holds what a person decided: %w", token, err)
			}
			if holds {
				return treelock.ErrNeedsExclusive
			}
			return write(ctx, tx)
		})
		if !errors.Is(err, treelock.ErrNeedsExclusive) {
			return err
		}
	}
	return TransactKept(ctx, s.pool, "write a task that holds what a person decided", write)
}

func putBackARetakenConfirmation(ctx context.Context, tx pgx.Tx, token claim.Token, delivery string, kept []byte) error {
	if len(kept) == 0 {
		return nil
	}
	var confirmed bool
	switch err := tx.QueryRow(ctx, `select confirmed_at is not null from pending_task_deliveries
		where claim_token = $1 for update`, string(token)).Scan(&confirmed); {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("read whether the delivery %s holds was confirmed: %w", token, err)
	}
	if !confirmed {
		return nil
	}
	if _, err := tx.Exec(ctx, `insert into parked_decisions (issue, ref, decision, actor, at, seq, artifact, version,
			held_by_claim, held_by_delivery)
		select named.issue, named.ref, named.decision, named.actor, named.at, nullif(named.seq, 0),
			coalesce(named.artifact, ''), nullif(named.version, 0), $1, $2
		from jsonb_to_recordset(coalesce($3::jsonb -> 'decisions', '[]'::jsonb))
			as named (ref text, at timestamptz, issue text, decision text, actor text, seq bigint, artifact text,
				version integer)
		join issues owner on owner.key = named.issue
		join claims holder on holder.token = $1 and holder.tree = owner.tree
		where named.decision is not null and named.actor is not null
		on conflict (issue, ref) do nothing`,
		string(token), delivery, kept); err != nil {
		return fmt.Errorf("put back what the task queued on %s as delivery %s named and its confirmation told: %w", token, delivery, err)
	}
	return nil
}

func putBackWhatAConfirmationTold(ctx context.Context, tx pgx.Tx, token claim.Token, delivery string) error {
	var told []byte
	err := tx.QueryRow(ctx, `select kept_decisions from pending_task_deliveries
		where claim_token = $1 and delivery_id = $2 and confirmed_at is not null for update`, string(token), delivery).Scan(&told)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read what the confirmation of delivery %s on %s told: %w", delivery, token, err)
	}
	return putBackARetakenConfirmation(ctx, tx, token, delivery, told)
}

func holdKeptDecisions(ctx context.Context, tx pgx.Tx, token claim.Token, delivery string, kept []byte) error {
	if len(kept) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `update parked_decisions set held_by_delivery = $2
		where held_by_claim = $1 and held_by_delivery is not null and held_by_delivery <> $2`,
		string(token), delivery); err != nil {
		return fmt.Errorf("move what the task of %s held to delivery %s: %w", token, delivery, err)
	}
	if _, err := tx.Exec(ctx, `update kept_approvals set held_by_claim = null, held_by_delivery = null
		where held_by_claim = $1 and held_by_delivery is not null and held_by_delivery <> $2`,
		string(token), delivery); err != nil {
		return fmt.Errorf("release the approval that the task before delivery %s held for %s: %w", delivery, token, err)
	}
	if _, err := tx.Exec(ctx, `update parked_decisions set claimed_by = null, held_by_claim = $1, held_by_delivery = $2
		from jsonb_to_recordset(coalesce($3::jsonb -> 'decisions', '[]'::jsonb)) as named (ref text, at timestamptz),
			claims holder, issues owner
		where holder.token = $1 and owner.key = parked_decisions.issue
		and parked_decisions.ref = named.ref and parked_decisions.at = named.at
		and (parked_decisions.held_by_claim = $1 or parked_decisions.claimed_by = any(holder.delivered_rows)
			or (parked_decisions.claimed_by is null and parked_decisions.held_by_claim is null and owner.tree = holder.tree))`,
		string(token), delivery, kept); err != nil {
		return fmt.Errorf("hold what the task queued on %s as delivery %s names: %w", token, delivery, err)
	}
	if _, err := tx.Exec(ctx, `update kept_approvals set claimed_by = null, held_by_claim = $1, held_by_delivery = $2
		from claims holder, (select coalesce(nullif($3::jsonb ->> 'step', ''), 'spec') as step, coalesce($3::jsonb ->> 'artifact', '') as artifact,
			($3::jsonb ->> 'approved')::int as approved, ($3::jsonb ->> 'latest')::int as latest) as named
		where holder.token = $1 and kept_approvals.issue = holder.tree
		and kept_approvals.step = named.step and kept_approvals.artifact = named.artifact
		and kept_approvals.approved_version = named.approved and kept_approvals.latest_version = named.latest
		and (kept_approvals.held_by_claim = $1 or kept_approvals.claimed_by = any(holder.delivered_rows)
			or (kept_approvals.claimed_by is null and kept_approvals.held_by_claim is null))`,
		string(token), delivery, kept); err != nil {
		return fmt.Errorf("hold the approval the task queued on %s as delivery %s names: %w", token, delivery, err)
	}
	return nil
}

func tellKeptDecisions(ctx context.Context, tx pgx.Tx, token claim.Token, delivery string) error {
	for _, statement := range []string{
		`delete from parked_decisions using claims holder, issues owner
			where holder.token = $1 and owner.key = parked_decisions.issue and parked_decisions.held_by_claim = $1
			and parked_decisions.held_by_delivery = $2 and owner.tree = holder.tree`,
		`delete from kept_approvals using claims holder, issues owner
			where holder.token = $1 and owner.key = kept_approvals.issue and kept_approvals.held_by_claim = $1
			and kept_approvals.held_by_delivery = $2 and owner.tree = holder.tree`,
	} {
		if _, err := tx.Exec(ctx, statement, string(token), delivery); err != nil {
			return fmt.Errorf("tell what the delivery %s on %s held: %w", delivery, token, err)
		}
	}
	_, err := releaseKeptDecisions(ctx, tx, token, delivery)
	return err
}

func releaseKeptDecisions(ctx context.Context, tx pgx.Tx, token claim.Token, delivery string) (released bool, err error) {
	for _, table := range []string{"parked_decisions", "kept_approvals"} {
		freed, err := tx.Exec(ctx, `update `+table+` set held_by_claim = null, held_by_delivery = null
			where held_by_claim = $1 and held_by_delivery = $2`, string(token), delivery)
		if err != nil {
			return false, fmt.Errorf("leave what the delivery %s on %s held kept: %w", delivery, token, err)
		}
		released = released || freed.RowsAffected() > 0
	}
	return released, nil
}

// ReleaseDelivery gives back what delivery holds for the claim token. With takenBack it first owes again the
// decisions that the stored confirmation of delivery told. It answers whether it gave anything back, and the
// claim's tree then.
func (s *Store) ReleaseDelivery(ctx context.Context, tx pgx.Tx, token claim.Token, delivery string, takenBack bool) (tree string, released bool, err error) {
	if takenBack {
		if err := putBackWhatAConfirmationTold(ctx, tx, token, delivery); err != nil {
			return "", false, err
		}
	}
	if released, err = releaseKeptDecisions(ctx, tx, token, delivery); err != nil || !released {
		return "", false, err
	}
	if err := tx.QueryRow(ctx, "select tree from claims where token = $1", string(token)).Scan(&tree); err != nil {
		return "", false, fmt.Errorf("read the tree of %s, whose delivery %s gave back what it held: %w", token, delivery, err)
	}
	return tree, true, nil
}

// TreeOfRetaken answers the tree of the claim token where the store has delivery as its task and has it
// confirmed. An unconfirmed write of that task then takes the confirmation back.
func (s *Store) TreeOfRetaken(ctx context.Context, tx pgx.Tx, token claim.Token, delivery string) (tree string, retaken bool, err error) {
	err = tx.QueryRow(ctx, `select holder.tree from pending_task_deliveries pending join claims holder on holder.token = pending.claim_token
		where pending.claim_token = $1 and pending.delivery_id = $2 and pending.confirmed_at is not null`, string(token), delivery).Scan(&tree)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read whether the delivery %s on %s was confirmed: %w", delivery, token, err)
	}
	return tree, true, nil
}
