package logindb_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

func TestASignInFindsItsRowsByTheirKeysAfterTheTablesFilled(t *testing.T) {
	t.Parallel()
	for _, few := range []int{0, 1, 20} {
		t.Run(fmt.Sprintf("plans kept from %d rows", few), func(t *testing.T) {
			t.Parallel()
			readItsOwnRowsAlone(t, few, true)
		})
	}
}

func TestACleanUpOfALoginsTablesKeepsNoPlan(t *testing.T) {
	t.Parallel()
	login := open(t, storetest.URL(t))
	pool := pathPool(t, login, 1)
	for range 7 {
		require.NoError(t, sessionpath.Store{Pool: pool, Schema: login.Schema}.Sweep(t.Context()))
		require.NoError(t, sessionlist.Store{Pool: pool, Schema: login.Schema}.Sweep(t.Context()))
		require.NoError(t, ends.Store{Pool: pool, Schema: login.Schema}.Sweep(t.Context()))
	}
	rows, err := pool.Query(t.Context(), `select statement from pg_prepared_statements where statement like '%delete from %'`, pgx.QueryExecModeSimpleProtocol)
	require.NoError(t, err)
	kept, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	require.Empty(t, kept, "the deletes whose plan a connection of the pool can keep")
}

func TestATokenOfACopyWithoutAHubFindsItsPathByItsKeyAfterTheTablesFilled(t *testing.T) {
	t.Parallel()
	for _, few := range []int{0, 1, 20} {
		t.Run(fmt.Sprintf("plans kept from %d rows", few), func(t *testing.T) {
			t.Parallel()
			readItsOwnRowsAlone(t, few, false)
		})
	}
}

func readItsOwnRowsAlone(t *testing.T, few int, hub bool) {
	t.Helper()
	ctx := t.Context()
	login := open(t, storetest.URL(t))
	tables := []string{"session_paths", "session_path_changes", "session_path_refusals", "session_lists", "nats_cuts"}
	execute := func(sql string, args ...any) {
		t.Helper()
		_, err := login.Pool.Exec(ctx, sql, args...)
		require.NoError(t, err, sql)
	}
	fill := func(prefix string, rows int) {
		t.Helper()
		execute(`insert into session_paths (session, path, link, set_at, used_at, programs)
			select $1::text||i, 'legacy', repeat('ab', 32), now(), now(), '{legacy}' from generate_series(1, $2::int) i`, prefix, rows)
		execute(`insert into session_path_changes (session, place, transfer, from_path, to_path, link, at, from_path_ends, changed_by)
			select $1::text||i, 1, md5($1::text||i), 'native', 'legacy', repeat('ab', 32), now() - interval '1 hour', now() - interval '1 hour', 'operator' from generate_series(1, $2::int) i`, prefix, rows)
		execute(`insert into session_path_refusals (session, transfer, to_path, error, at, asked_by)
			select $1::text||i, md5($1::text||i), 'native', 'no_path', now(), 'operator' from generate_series(1, $2::int) i`, prefix, rows)
		execute(`insert into session_lists (session, id, access, projects, identity, ends_at)
			select $1::text||i, repeat('ab', 32), 'all', '{a}', 'person:a', now() + interval '1 day' from generate_series(1, $2::int) i`, prefix, rows)
		execute(`insert into nats_cuts (kind, record, cause, session, found_at, finished_at)
			select 'path', repeat('ab', 32), 'path_changed', $1::text||i, now(), now() from generate_series(1, $2::int) i`, prefix, rows)
	}
	for _, table := range tables {
		execute(`alter table ` + table + ` set (autovacuum_enabled = false)`)
	}

	config := login.Pool.Config()
	config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
	pool, err := pgxpool.NewWithConfig(ctx, config)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	if hub {
		pool = pathPool(t, login, 1)
	}
	paths, lists := sessionpath.Store{Pool: pool, Schema: login.Schema, PoolReadsByKey: hub}, sessionlist.Store{Pool: pool, Schema: login.Schema}
	list := sessionlist.List{Access: "all", Projects: []string{"a"}, Identity: "person:a"}
	const ownRows, warmUps = 20, 8
	type statement struct {
		what string
		most int
		run  func(stored, unknown string) error
	}
	statements := []statement{
		{"an introspection that reads the path", ownRows, func(stored, _ string) error {
			_, err := paths.Stored(ctx, sessionpath.Rules{}, sessionpath.Login{Session: stored})
			return err
		}},
		{"a token of a session that replaces others", ownRows, func(stored, unknown string) error {
			_, err := paths.Tell(ctx, sessionpath.Rules{}, sessionpath.TokenRequest{
				Session: "token-" + unknown, Holder: "person:a", Programs: []sessionpath.Path{sessionpath.Legacy}, Replaces: []string{stored, "gone"},
			})
			return err
		}},
		{"a token that notes a program", ownRows, func(stored, _ string) error {
			_, err := paths.Tell(ctx, sessionpath.Rules{}, sessionpath.TokenRequest{
				Session: stored, Holder: "person:b", Programs: []sessionpath.Path{sessionpath.Native, sessionpath.Legacy},
			})
			return err
		}},
	}
	moves := 0
	pageOfMoves := func(size int) statement {
		return statement{fmt.Sprintf("a page of %d of the sessions that moved lately", size), warmUps + 1 + 3*(size+1), func(_, _ string) error {
			page, _, err := paths.ChangedSince(ctx, time.Now().Add(-30*time.Minute), "", size)
			if err == nil && len(page) != min(size, moves) {
				err = fmt.Errorf("the page of %d names %d of %d sessions", size, len(page), moves)
			}
			return err
		}}
	}
	atAHub := []statement{
		{"a sign-in with a stored path", ownRows, func(stored, _ string) error {
			_, _, err := paths.Admit(ctx, sessionpath.Rules{}, sessionpath.Login{Session: stored})
			return err
		}},
		{"a first sign-in", ownRows, func(_, unknown string) error {
			_, _, err := paths.Admit(ctx, sessionpath.Rules{}, sessionpath.Login{Session: unknown})
			return err
		}},
		{"a sign-in that notes a program", ownRows, func(stored, _ string) error {
			_, _, err := paths.Admit(ctx, sessionpath.Rules{}, sessionpath.Login{Session: stored, Holder: "person:a", Actor: true})
			return err
		}},
		{"a sign-in with the list that is held", ownRows, func(stored, _ string) error {
			_, _, err := lists.Hold(ctx, stored, list, time.Hour)
			return err
		}},
		{"a sign-in with a first list", ownRows, func(_, unknown string) error {
			_, _, err := lists.Hold(ctx, unknown, list, time.Hour)
			return err
		}},
		{"a read of the list that is held", ownRows, func(stored, _ string) error {
			_, err := lists.Differs(ctx, stored, list)
			return err
		}},
		{"a move of a path", ownRows, func(_, unknown string) error {
			offered, both := sessionpath.Rules{Offer: sessionpath.Offered}, []sessionpath.Path{sessionpath.Legacy, sessionpath.Native}
			began, _, err := paths.Admit(ctx, offered, sessionpath.Login{
				Session: "moved-" + unknown, Told: sessionpath.Told{Path: sessionpath.Legacy}, Programs: both,
			})
			if err != nil {
				return err
			}
			_, refused, err := paths.Change(ctx, offered, sessionpath.ChangeRequest{
				Session: "moved-" + unknown, Transfer: logindb.NewID()[:32], From: "legacy", To: "native", After: began.Link, By: "operator",
			})
			if refused != nil {
				return fmt.Errorf("the move is refused: %+v", refused)
			}
			moves++
			return err
		}},
		{"a read of a path with its changes", ownRows, func(stored, _ string) error {
			_, err := paths.Read(ctx, stored)
			return err
		}},
		pageOfMoves(1),
		pageOfMoves(8),
	}
	if hub {
		statements = append(statements, atAHub...)
	}
	read := func() (rows int) {
		t.Helper()
		_, err := pool.Exec(ctx, `select pg_stat_force_next_flush()`)
		require.NoError(t, err)
		require.NoError(t, login.Pool.QueryRow(ctx, `select sum(seq_tup_read + coalesce(idx_tup_fetch, 0)) from pg_stat_user_tables
			where schemaname = $1 and relname = any($2)`, login.Schema, tables).Scan(&rows))
		return rows
	}

	fill("few-", few)
	for _, table := range tables {
		execute(`analyze ` + table)
	}
	for i := range warmUps {
		for _, s := range statements {
			require.NoError(t, s.run(fmt.Sprintf("few-%d", i+1), fmt.Sprintf("early-%d", i)), s.what)
		}
	}
	fill("many-", 20000)
	for i, s := range statements {
		before := read()
		require.NoError(t, s.run(fmt.Sprintf("many-%d", 10000+i), "late"), s.what)
		if rows := read() - before; rows > s.most {
			t.Errorf("%s reads %d rows of the 20000 in each table; want at most %d, those of its own sessions alone", s.what, rows, s.most)
		}
	}
}
