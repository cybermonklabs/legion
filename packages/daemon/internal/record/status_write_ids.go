package record

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

type StatusWriteID struct {
	WriteID      string
	Issue        string
	OutboxRow    int64
	ReadSeq      int64
	MatchedSeq   int64
	KeyRound     int
	ExactBasis   string
	ExactGuard   *dispatch.ExactCloseGuard
	ExactActor   string
	ExactGuarded bool
}

const statusWriteIDColumns = `write_id::text, issue, outbox_row, read_seq, coalesce(matched_seq, 0), key_round,
	coalesce(exact_basis, ''), exact_guard, coalesce(exact_actor, ''), exact_guarded`

func scanStatusWriteID(row pgx.Row) (*StatusWriteID, error) {
	var id StatusWriteID
	err := row.Scan(&id.WriteID, &id.Issue, &id.OutboxRow, &id.ReadSeq, &id.MatchedSeq, &id.KeyRound,
		&id.ExactBasis, &id.ExactGuard, &id.ExactActor, &id.ExactGuarded)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &id, nil
}

func leaseHolds(row, lease string) string {
	return "exists (select 1 from outbox where id = " + row + "::bigint and " + lease + "::text <> '' and " + heldUnder(lease) + ")"
}

func lockStatusWriteAttempt(ctx context.Context, tx pgx.Tx, id StatusWriteID, leaseToken string) (bool, error) {
	// Lock the leased row before the identity so cancellation can see the committed attempt.
	var leased int64
	err := tx.QueryRow(ctx, `select id from outbox where id = $1 and issue = $2 and $3::text <> ''
		and `+heldUnder("$3")+` and not coalesce((payload->>'superseded')::boolean, false)
		and not coalesce((payload->'exactClose'->>'superseded')::boolean, false)
		and not payload ? 'closeDisposition' for update`, id.OutboxRow, id.Issue, leaseToken).Scan(&leased)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("lock the leased status write row %d: %w", id.OutboxRow, err)
	}
	return true, nil
}

func (s *Postgres) PutStatusWriteAttempt(ctx context.Context, tx pgx.Tx, id StatusWriteID, leaseToken string) (bool, error) {
	locked, err := lockStatusWriteAttempt(ctx, tx, id, leaseToken)
	if err != nil || !locked {
		return false, err
	}
	var kept bool
	err = tx.QueryRow(ctx, `insert into status_write_ids as w
		(write_id, issue, outbox_row, read_seq, key_round, exact_basis, exact_guard, exact_actor, exact_guarded)
		values ($1::uuid, $2, $3, $4, $5, nullif($6, ''), $7, nullif($8, ''), $9)
		on conflict (outbox_row) do update set read_seq = excluded.read_seq,
			exact_basis = excluded.exact_basis, exact_guard = excluded.exact_guard, exact_guarded = excluded.exact_guarded
		where w.write_id = excluded.write_id and w.issue = excluded.issue and w.matched_seq is null
			and w.read_seq <= excluded.read_seq
			and w.exact_actor is not distinct from excluded.exact_actor
			and (w.exact_basis is null or w.key_round = excluded.key_round)
			and (
				(w.exact_basis is not distinct from excluded.exact_basis
					and w.exact_guard is not distinct from excluded.exact_guard
					and (w.read_seq < excluded.read_seq or w.exact_guarded = excluded.exact_guarded))
				or (w.exact_basis = 'none' and excluded.exact_basis = 'offer'
					and w.read_seq = excluded.read_seq and not excluded.exact_guarded)
			)
		returning true`, id.WriteID, id.Issue, id.OutboxRow, id.ReadSeq, id.KeyRound,
		id.ExactBasis, id.ExactGuard, id.ExactActor, id.ExactGuarded).Scan(&kept)
	if err == nil {
		return kept, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return false, fmt.Errorf("keep the attempt of %s's status write %s, outbox row %d, at sequence %d: %w",
			id.Issue, id.WriteID, id.OutboxRow, id.ReadSeq, err)
	}
	if err := treelock.ProjectRead(ctx); err != nil {
		return false, err
	}
	var other string
	err = tx.QueryRow(ctx, `select write_id::text from status_write_ids
		where outbox_row = $1::bigint and write_id <> $2::uuid and `+leaseHolds("$1", "$3"),
		id.OutboxRow, id.WriteID, leaseToken).Scan(&other)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the write outbox row %d keeps: %w", id.OutboxRow, err)
	}
	return false, fmt.Errorf("keep the attempt of %s's status write %s, outbox row %d: the row keeps the write %s, which each of its attempts sends",
		id.Issue, id.WriteID, id.OutboxRow, other)
}

func (s *Postgres) StatusWriteOfRow(ctx context.Context, tx pgx.Tx, row int64) (*StatusWriteID, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	id, err := scanStatusWriteID(tx.QueryRow(ctx, `select `+statusWriteIDColumns+` from status_write_ids where outbox_row = $1`, row))
	if err != nil {
		return nil, fmt.Errorf("read the status write of outbox row %d: %w", row, err)
	}
	return id, nil
}

func (s *Postgres) StatusWriteByID(ctx context.Context, tx pgx.Tx, writeID string) (*StatusWriteID, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	if _, err := uuid.Parse(writeID); err != nil {
		return nil, nil
	}
	id, err := scanStatusWriteID(tx.QueryRow(ctx, `select `+statusWriteIDColumns+` from status_write_ids where write_id = $1::uuid`, writeID))
	if err != nil {
		return nil, fmt.Errorf("read the status write %s: %w", writeID, err)
	}
	return id, nil
}

func (s *Postgres) MatchStatusWrite(ctx context.Context, tx pgx.Tx, writeID string, seq int64) error {
	if _, err := tx.Exec(ctx, `update status_write_ids set matched_seq = $2 where write_id = $1::uuid and matched_seq is null`,
		writeID, seq); err != nil {
		return fmt.Errorf("match the status write %s at sequence %d: %w", writeID, seq, err)
	}
	return nil
}

func (s *Postgres) BumpStatusWriteKey(ctx context.Context, tx pgx.Tx, row int64, leaseToken string) (bool, error) {
	tag, err := tx.Exec(ctx, `update status_write_ids set key_round = key_round + 1
		where outbox_row = $1::bigint and exact_basis is null and `+leaseHolds("$1", "$2"), row, leaseToken)
	if err != nil {
		return false, fmt.Errorf("move the key round of the status write of outbox row %d: %w", row, err)
	}
	return tag.RowsAffected() == 1, nil
}

func (s *Postgres) BumpExactCloseKey(ctx context.Context, tx pgx.Tx, id StatusWriteID, leaseToken string) (bool, error) {
	locked, err := lockStatusWriteAttempt(ctx, tx, id, leaseToken)
	if err != nil || !locked {
		return false, err
	}
	tag, err := tx.Exec(ctx, `update status_write_ids set key_round = key_round + 1
		where outbox_row = $1 and write_id = $2::uuid and read_seq = $3 and key_round = $4
		and exact_basis is not null and matched_seq is null`, id.OutboxRow, id.WriteID, id.ReadSeq, id.KeyRound)
	if err != nil {
		return false, fmt.Errorf("move the key round of the marked close of outbox row %d: %w", id.OutboxRow, err)
	}
	return tag.RowsAffected() == 1, nil
}

func (s *Postgres) OpenStatusWrites(ctx context.Context, tx pgx.Tx, issue string, seq int64) (bool, error) {
	var open bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from status_write_ids where issue = $1 and matched_seq is null and read_seq >= $2)`,
		issue, seq).Scan(&open); err != nil {
		return false, fmt.Errorf("read the open status writes of %s at sequence %d: %w", issue, seq, err)
	}
	return open, nil
}

func (s *Postgres) SweepStatusWrites(ctx context.Context, tx pgx.Tx, project string) (int64, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return 0, err
	}
	tag, err := tx.Exec(ctx, `delete from status_write_ids as w
		where not exists (select 1 from outbox where outbox.id = w.outbox_row)
		and exists (select 1 from issues where issues.key = w.issue and issues.project = $1 and w.read_seq < issues.last_dispatch_seq)`,
		project)
	if err != nil {
		return 0, fmt.Errorf("sweep the status writes of %s: %w", project, err)
	}
	return tag.RowsAffected(), nil
}
