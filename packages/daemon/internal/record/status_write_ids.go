package record

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

type StatusWriteID struct {
	WriteID    string
	Issue      string
	OutboxRow  int64
	ReadSeq    int64
	MatchedSeq int64
	KeyRound   int
}

const statusWriteIDColumns = `write_id::text, issue, outbox_row, read_seq, coalesce(matched_seq, 0), key_round`

func scanStatusWriteID(row pgx.Row) (*StatusWriteID, error) {
	var id StatusWriteID
	err := row.Scan(&id.WriteID, &id.Issue, &id.OutboxRow, &id.ReadSeq, &id.MatchedSeq, &id.KeyRound)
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

func (s *Postgres) PutStatusWriteAttempt(ctx context.Context, tx pgx.Tx, id StatusWriteID, leaseToken string) (bool, error) {
	var kept bool
	err := tx.QueryRow(ctx, `insert into status_write_ids (write_id, issue, outbox_row, read_seq, a1_close_from_epoch)
		select $1::uuid, $2::text, $3::bigint, $4::bigint,
			case when o.payload->>'closedOnChecks' = 'true' and o.payload->>'kind' = 'close' and o.payload->>'status' = 'done'
				then daemon_legacy_run_epoch(o.issue, (o.payload->>'closeGeneration')::bigint) end
		from outbox o where o.id = $3 and `+leaseHolds("$3", "$5")+`
		on conflict (outbox_row) do update set read_seq = excluded.read_seq
		where status_write_ids.write_id = excluded.write_id
		returning true`,
		id.WriteID, id.Issue, id.OutboxRow, id.ReadSeq, leaseToken).Scan(&kept)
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
	tag, err := tx.Exec(ctx, `update status_write_ids set key_round = key_round + 1 where outbox_row = $1::bigint and `+leaseHolds("$1", "$2"),
		row, leaseToken)
	if err != nil {
		return false, fmt.Errorf("move the key round of the status write of outbox row %d: %w", row, err)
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
		and (w.a1_close_from_epoch is null or exists (select 1 from engine_issues e
			where e.issue_key = w.issue and e.run_epoch > w.a1_close_from_epoch))
		and exists (select 1 from issues where issues.key = w.issue and issues.project = $1 and w.read_seq < issues.last_dispatch_seq)`,
		project)
	if err != nil {
		return 0, fmt.Errorf("sweep the status writes of %s: %w", project, err)
	}
	return tag.RowsAffected(), nil
}
