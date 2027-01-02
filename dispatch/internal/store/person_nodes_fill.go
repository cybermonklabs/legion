package store

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// PersonNodesFillBatch is the most rows that one transaction of the fill writes. A save that ties
// a node to the same person waits for that transaction at its own commit.
const PersonNodesFillBatch = 250

const personNodesFillReadTimeout = 10 * time.Minute

const (
	personNodesPeople = `
		with recursive tied(login) as (
			(select t.to_id from graph_tuples t where t.to_kind = 'person' order by t.to_id limit 1)
			union all
			select later.to_id from tied cross join lateral (
				select t.to_id from graph_tuples t where t.to_kind = 'person' and t.to_id > tied.login order by t.to_id limit 1
			) later
		)
		select login from tied
		order by login`
	personNodesMissing = `
		with recursive sessions(session_id, asserted) as (
			(select t.from_id, t.asserted from graph_tuples t
			 where t.to_kind = 'person' and t.to_id = $1 and t.kind = 'alias_of' and t.from_kind = 'session'
			 order by t.from_id, t.seq desc limit 1)
			union all
			select later.from_id, later.asserted from sessions cross join lateral (
				select t.from_id, t.asserted from graph_tuples t
				where t.to_kind = 'person' and t.to_id = $1 and t.kind = 'alias_of' and t.from_kind = 'session'
				  and t.from_id > sessions.session_id
				order by t.from_id, t.seq desc limit 1
			) later
		), tied as (
			select kind, id, max(session_id) as session_id
			from (
				select from_kind as kind, from_id as id, null as session_id from (
					select distinct on (t.from_kind, t.from_id) t.from_kind, t.from_id, t.asserted from graph_tuples t
					where t.to_kind = 'person' and t.to_id = $1 and t.kind = 'authored_by'
					order by t.from_kind, t.from_id, t.seq desc
				) written where asserted
				union all
				select from_kind, from_id, to_id from (
					select distinct on (t.to_id, t.from_kind, t.from_id) t.to_id, t.from_kind, t.from_id, t.asserted from graph_tuples t
					where t.to_kind = 'session' and t.kind = 'delivered_to'
					  and t.to_id = any(array(select session_id from sessions where asserted))
					order by t.to_id, t.from_kind, t.from_id, t.seq desc
				) reached where asserted
			) ties
			group by kind, id
		)
		select tied.kind, tied.id, tied.session_id
		from tied
		left join comments c on tied.kind = 'comment' and c.id::text = tied.id
		  and c.id = case when pg_input_is_valid(tied.id, 'uuid') then tied.id::uuid end
		where not exists (select from person_nodes kept where kept.login = $1 and kept.kind = tied.kind and kept.id = tied.id)
		order by c.created_at, tied.kind, tied.id`
)

// FillPersonNodes writes the rows of person_nodes and person_node_hours of the ties stored before
// those tables' triggers, and returns how many it wrote. Each batch commits by itself and a later
// run starts from what is missing, so a run that stops halfway loses at most one batch. The triggers
// keep every write beside it, and once a run has ended no release runs it again: they alone write
// the tables from then on. It ends with a vacuum, because the read of a page can take an hour's rows
// from the table's index alone only where the table's pages are marked visible.
func FillPersonNodes(ctx context.Context, pool *Pool) (int64, error) {
	people, err := readForPersonNodesFill(ctx, pool, "the people with a tie", pgx.RowTo[string], personNodesPeople)
	if err != nil {
		return 0, err
	}
	type entry struct {
		Kind, ID string
		Session  *string
	}
	var filled int64
	for _, login := range people {
		missing, err := readForPersonNodesFill(ctx, pool, "the nodes of a person with no row of person_nodes", pgx.RowToStructByPos[entry], personNodesMissing, login)
		if err != nil {
			return filled, err
		}
		for batch := range slices.Chunk(missing, PersonNodesFillBatch) {
			logins, kinds, ids, sessions := make([]string, len(batch)), make([]string, len(batch)), make([]string, len(batch)), make([]*string, len(batch))
			for n, entry := range batch {
				logins[n], kinds[n], ids[n], sessions[n] = login, entry.Kind, entry.ID, entry.Session
			}
			var written int64
			if err := pool.QueryRow(ctx, `select person_nodes_bring($1::text[], $2::text[], $3::text[], $4::text[])`, logins, kinds, ids, sessions).Scan(&written); err != nil {
				return filled, fmt.Errorf("fill a batch of person_nodes: %w", err)
			}
			filled += written
		}
	}
	for _, table := range [...]string{"person_nodes", "person_node_hours"} {
		if _, err := pool.Exec(ctx, `vacuum (analyze) `+table); err != nil {
			return filled, fmt.Errorf("vacuum %s: %w", table, err)
		}
	}
	return filled, nil
}

func readForPersonNodesFill[Row any](ctx context.Context, pool *Pool, what string, to pgx.RowToFunc[Row], query string, args ...any) ([]Row, error) {
	var read []Row
	err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, StatementTimeoutSetting(personNodesFillReadTimeout)); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, query, args...)
		if err != nil {
			return err
		}
		read, err = pgx.CollectRows(rows, to)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", what, err)
	}
	return read, nil
}
