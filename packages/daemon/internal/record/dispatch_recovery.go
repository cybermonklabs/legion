package record

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func (s *Postgres) BeginDispatchRecovery(ctx context.Context, tx pgx.Tx, project, listing string) (int64, error) {
	if _, err := tx.Exec(ctx, `update dispatch_recovery_generations set state = 'discarded'
		where project = $1 and state = 'preparing' and listing <> $2`, project, listing); err != nil {
		return 0, err
	}
	var generation int64
	err := tx.QueryRow(ctx, `insert into dispatch_recovery_generations (project, listing, state) values ($1, $2, 'preparing')
		on conflict (project, state) where state in ('preparing', 'published') do update set listing = excluded.listing
		returning id`, project, listing).Scan(&generation)
	return generation, err
}

func (s *Postgres) StageDispatchRecovery(ctx context.Context, tx pgx.Tx, generation int64, readings []DispatchReading) error {
	keys := make([]string, len(readings))
	for i, reading := range readings {
		keys[i] = reading.Key
	}
	rows, err := tx.Query(ctx, `select key, seq, claim_seq from dispatch_recovery_rows where generation = $1 and key = any($2::text[])`, generation, keys)
	if err != nil {
		return err
	}
	type stagedVersion struct {
		key        string
		seq, claim int64
	}
	placed, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (stagedVersion, error) {
		var v stagedVersion
		err := row.Scan(&v.key, &v.seq, &v.claim)
		return v, err
	})
	if err != nil {
		return err
	}
	staged := make(map[string]stagedVersion, len(placed))
	for _, version := range placed {
		staged[version.key] = version
	}
	batch := &pgx.Batch{}
	for _, reading := range readings {
		prior := staged[reading.Key]
		if prior.seq > reading.Seq {
			return fmt.Errorf("recovery read %s at sequence %d after staging sequence %d", reading.Key, reading.Seq, prior.seq)
		}
		if reading.Seq == 0 || prior.seq >= reading.Seq && prior.claim >= reading.ClaimSeq {
			continue
		}
		batch.Queue(`insert into dispatch_recovery_rows as staged (generation, key, seq, status, cancelled_close_seq, parent, blockers, labels, rank, claimed_by, claim_seq)
			select id, $2, $3, $4, $11, $5, coalesce($6, '{}'::text[]), coalesce($7, '{}'::text[]), $8, $9, $10
			from dispatch_recovery_generations where id = $1 and state = 'preparing'
			on conflict (generation, key) do update set seq = greatest(staged.seq, excluded.seq),
				status = case when excluded.seq > staged.seq then excluded.status else staged.status end,
				cancelled_close_seq = case when excluded.seq > staged.seq then excluded.cancelled_close_seq else staged.cancelled_close_seq end,
				parent = case when excluded.seq > staged.seq then excluded.parent else staged.parent end,
				blockers = case when excluded.seq > staged.seq then excluded.blockers else staged.blockers end,
				labels = case when excluded.seq > staged.seq then excluded.labels else staged.labels end,
				rank = case when excluded.seq > staged.seq then excluded.rank else staged.rank end,
				claimed_by = case when excluded.claim_seq > staged.claim_seq then excluded.claimed_by else staged.claimed_by end,
				claim_seq = greatest(staged.claim_seq, excluded.claim_seq)`,
			generation, reading.Key, reading.Seq, reading.Status.Value, ParentOf(reading.Parent.Value),
			reading.Blockers.Value, reading.Labels.Value, reading.Rank.Value, reading.ClaimedBy, reading.ClaimSeq,
			reading.CancelledCloseSeq).Exec(func(tag pgconn.CommandTag) error {
			if tag.RowsAffected() != 1 {
				return fmt.Errorf("Dispatch recovery generation %d no longer takes staging writes", generation)
			}
			noteRowsWritten(ctx, tag)
			return nil
		})
		staged[reading.Key] = stagedVersion{seq: max(prior.seq, reading.Seq), claim: max(prior.claim, reading.ClaimSeq)}
	}
	if batch.Len() == 0 {
		return nil
	}
	return tx.SendBatch(ctx, batch).Close()
}

func (s *Postgres) PublishDispatchRecovery(ctx context.Context, tx pgx.Tx, generation int64) error {
	tag, err := tx.Exec(ctx, `update dispatch_recovery_generations set state = 'published' where id = $1 and state = 'preparing'`, generation)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("Dispatch recovery generation %d is no longer preparing", generation)
	}
	return nil
}

func (s *Postgres) AbandonDispatchRecovery(ctx context.Context, tx pgx.Tx, project string) error {
	_, err := tx.Exec(ctx, `update dispatch_recovery_generations set state = 'discarded' where project = $1 and state = 'preparing'`, project)
	return err
}

func (s *Postgres) ReclaimDispatchRecovery(ctx context.Context, tx pgx.Tx, project string, limit int) (bool, error) {
	var generation int64
	var state string
	err := tx.QueryRow(ctx, `select id, state from dispatch_recovery_generations
		where project = $1 and state in ('published', 'discarded') order by id limit 1`, project).Scan(&generation, &state)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var rows int64
	if state == "published" {
		err = tx.QueryRow(ctx, `select fold_dispatch_recovery($1, $2)`, generation, limit).Scan(&rows)
		if err != nil {
			return false, err
		}
	} else {
		tag, err := tx.Exec(ctx, `delete from dispatch_recovery_rows where generation = $1 and key in (
			select key from dispatch_recovery_rows where generation = $1 order by key limit $2)`, generation, limit)
		if err != nil {
			return false, err
		}
		rows = tag.RowsAffected()
	}
	if rows < int64(limit) {
		if _, err := tx.Exec(ctx, `delete from dispatch_recovery_generations where id = $1`, generation); err != nil {
			return false, err
		}
	}
	return true, nil
}
