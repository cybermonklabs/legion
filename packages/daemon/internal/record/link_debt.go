package record

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// OwedLinks is the lowest Dispatch revision that can pay the recorded link debt.
type OwedLinks struct {
	Key     string
	Through int64
}

// NoteLinksOwed records a newer revision that the issue's links do not yet cover.
func (s *Postgres) NoteLinksOwed(ctx context.Context, tx pgx.Tx, key string, seq int64) (bool, error) {
	if seq <= 0 {
		return false, nil
	}
	tag, err := tx.Exec(ctx, `update issues set links_owed_seq = $2 where key = $1 and links_owed_seq < $2 and links_seq < $2`, key, seq)
	if err != nil {
		return false, fmt.Errorf("record link debt of %s at revision %d: %w", key, seq, err)
	}
	return tag.RowsAffected() == 1, nil
}

// NoteListedLinksOwed notes each candidate in a separate transaction. A listing never holds
// one issue's lock while it waits for another issue.
func (s *Postgres) NoteListedLinksOwed(ctx context.Context, pool pg.BeginPool, project string, revisions map[string]int64) (int, error) {
	if len(revisions) == 0 {
		return 0, nil
	}
	keys := slices.Sorted(maps.Keys(revisions))
	seqs := make([]int64, len(keys))
	for at, key := range keys {
		seqs[at] = revisions[key]
	}
	var candidates []OwedLinks
	err := pg.TransactRaw(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		candidates, err = selectLinkDebt(ctx, tx, `select i.key, listed.seq from issues i
			join unnest($2::text[], $3::bigint[]) as listed(key, seq) on listed.key = i.key
			where i.project = $1 and i.links_seq < listed.seq and i.links_owed_seq < listed.seq
			order by i.key`, project, keys, seqs)
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("select listed link debt of %s: %w", project, err)
	}
	var count int
	for _, candidate := range candidates {
		var raised bool
		err := pg.TransactRaw(ctx, pool, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			raised, err = s.NoteLinksOwed(ctx, tx, candidate.Key, candidate.Through)
			return err
		})
		if err != nil {
			return count, err
		}
		if raised {
			count++
		}
	}
	return count, nil
}

// LinksOwed lists a project's outstanding link reads in issue order.
func (s *Postgres) LinksOwed(ctx context.Context, tx pgx.Tx, project string) ([]OwedLinks, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	links, err := selectLinkDebt(ctx, tx, `select key, links_owed_seq from issues
		where project = $1 and links_owed_seq > links_seq order by key`, project)
	if err != nil {
		return nil, fmt.Errorf("select link debt of %s: %w", project, err)
	}
	return links, nil
}

func selectLinkDebt(ctx context.Context, tx pgx.Tx, sql string, args ...any) ([]OwedLinks, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[OwedLinks])
}

const nextLinkOrder = "nextval(pg_get_serial_sequence('outbox','id')::regclass)"

// LinkReadTicket reserves the order of a read before it calls Dispatch.
func (s *Postgres) LinkReadTicket(ctx context.Context, tx pgx.Tx) (int64, error) {
	var ticket int64
	if err := tx.QueryRow(ctx, "select "+nextLinkOrder).Scan(&ticket); err != nil {
		return 0, fmt.Errorf("reserve a pull request link read ticket: %w", err)
	}
	return ticket, nil
}

// ClaimOwnRowLinks claims the revision of a current Dispatch row if it covers the local links
// and all known debt. The locking update also checks debt recorded while the read was in flight.
func (s *Postgres) ClaimOwnRowLinks(ctx context.Context, tx pgx.Tx, key string, seq int64) (bool, error) {
	if seq <= 0 {
		return false, nil
	}
	tag, err := tx.Exec(ctx, `update issues set links_seq = $2 where key = $1 and links_seq <= $2 and links_owed_seq <= $2`, key, seq)
	if err != nil {
		return false, fmt.Errorf("claim current links of %s at revision %d: %w", key, seq, err)
	}
	return tag.RowsAffected() == 1, nil
}

// LeaveOwnRowLinksOwed restores the paid revision after a held link stops a claimed read.
// A read at the previously paid revision must also become eligible for retry.
func (s *Postgres) LeaveOwnRowLinksOwed(ctx context.Context, tx pgx.Tx, key string, paid, seq int64) error {
	if _, err := tx.Exec(ctx, `update issues
		set links_seq = least($2, $3::bigint - 1), links_owed_seq = greatest(links_owed_seq, $3)
		where key = $1`, key, paid, seq); err != nil {
		return fmt.Errorf("keep the links of %s owed at revision %d: %w", key, seq, err)
	}
	return nil
}
