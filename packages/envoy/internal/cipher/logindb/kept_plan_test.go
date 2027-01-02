package logindb_test

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"authelia.com/provider/oauth2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/logindb"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/natshold"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/sessionlist"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/sessionpath"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
)

func TestASignInFindsItsRowsByTheirKeysAfterTheTablesFilled(t *testing.T) {
	t.Parallel()
	for _, few := range []int{0, 1, 20} {
		t.Run(fmt.Sprintf("plans kept from %d rows", few), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			login := open(t, storetest.URL(t))
			tables := []string{"session_paths", "session_path_changes", "session_lists", "nats_hold", "oauth_access_tokens",
				"oauth_narrowed_access_tokens", "oauth_refresh_tokens", "person_standing", "person_member_kind", "oauth_session_bindings"}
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
					select $1::text||i, 1, md5($1::text||i), 'native', 'legacy', repeat('ab', 32), now(), now(), 'operator' from generate_series(1, $2::int) i`, prefix, rows)
				execute(`insert into session_lists (session, id, access, projects, identity, ends_at)
					select $1::text||i, repeat('ab', 32), 'all', '{a}', 'person:a', now() + interval '1 day' from generate_series(1, $2::int) i`, prefix, rows)
				request := `{"client_id":"` + oauthwire.ClientID + `"}`
				for _, table := range []string{"oauth_access_tokens", "oauth_refresh_tokens"} {
					execute(`insert into `+table+` (signature, request_id, request, expires_at)
						select $1::text||i, $1::text||i, $3::jsonb, now() + interval '1 day' from generate_series(1, $2::int) i`, prefix, rows, request)
				}
				execute(`insert into oauth_narrowed_access_tokens (signature, request_id, request, expires_at, jwk_thumbprint)
					select 'narrowed-'||$1::text||i, $1::text||i, $3::jsonb, now() + interval '1 day', 'k' from generate_series(1, $2::int) i`, prefix, rows, request)
				execute(`insert into person_standing (person, held, answered_at) select $1::text||i, false, now() from generate_series(1, $2::int) i`, prefix, rows)
				execute(`insert into person_member_kind (person, member_kind, as_of) select $1::text||i, 'full', now() from generate_series(1, $2::int) i`, prefix, rows)
				execute(`insert into oauth_session_bindings (session, principal, expires_at)
					select $1::text||i, 'person:a', now() + interval '1 day' from generate_series(1, $2::int) i`, prefix, rows)
			}
			for _, table := range tables {
				execute(`alter table ` + table + ` set (autovacuum_enabled = false)`)
			}

			pool := pathPool(t, login, 1)
			paths, lists := sessionpath.Store{Pool: pool, Schema: login.Schema, PoolReadsByKey: true}, sessionlist.Store{Pool: pool, Schema: login.Schema}
			config := login.Pool.Config()
			config.MinConns, config.MaxConns = 0, 1
			mainPool, err := pgxpool.NewWithConfig(ctx, config)
			require.NoError(t, err)
			t.Cleanup(mainPool.Close)
			withoutAHub := sessionpath.Store{Pool: mainPool, Schema: login.Schema, Writes: logindb.NewWrites(mainPool)}
			tokens, persons := oauthstore.New(mainPool), &store.Store{Pool: mainPool}
			newSession := func() oauth2.Session { return oauthstore.NewExchangeSession() }
			orNone := func(err error) error {
				if errors.Is(err, oauth2.ErrNotFound) {
					return nil
				}
				return err
			}
			list := sessionlist.List{Access: "all", Projects: []string{"a"}, Identity: "person:a"}
			statements := []struct {
				what string
				run  func(stored, unknown string) error
			}{
				{"a sign-in with a stored path", func(stored, _ string) error {
					_, _, err := paths.Admit(ctx, sessionpath.Rules{}, sessionpath.Login{Session: stored})
					return err
				}},
				{"a first sign-in", func(_, unknown string) error {
					_, _, err := paths.Admit(ctx, sessionpath.Rules{}, sessionpath.Login{Session: unknown})
					return err
				}},
				{"a sign-in that notes a program", func(stored, _ string) error {
					_, _, err := paths.Admit(ctx, sessionpath.Rules{}, sessionpath.Login{Session: stored, Holder: "person:a", Actor: true})
					return err
				}},
				{"an introspection that reads the path", func(stored, _ string) error {
					_, err := paths.Stored(ctx, sessionpath.Rules{}, sessionpath.Login{Session: stored})
					return err
				}},
				{"a token of a session that replaces others", func(stored, unknown string) error {
					_, err := paths.Tell(ctx, sessionpath.Rules{}, sessionpath.TokenRequest{
						Session: "token-" + unknown, Holder: "person:a", Programs: []sessionpath.Path{sessionpath.Legacy}, Replaces: []string{stored, "gone"},
					})
					return err
				}},
				{"a sign-in with the list that is held", func(stored, _ string) error {
					_, _, err := lists.Hold(ctx, stored, list, time.Hour)
					return err
				}},
				{"a sign-in with a first list", func(_, unknown string) error {
					_, _, err := lists.Hold(ctx, unknown, list, time.Hour)
					return err
				}},
				{"a read of the list that is held", func(stored, _ string) error {
					_, err := lists.Differs(ctx, stored, list)
					return err
				}},
				{"a read of the hub's hold", func(_, _ string) error {
					_, _, err := natshold.Read(ctx, pool, login.Schema)
					return err
				}},
				{"an introspection that reads the path, without a hub", func(stored, _ string) error {
					_, err := withoutAHub.Stored(ctx, sessionpath.Rules{}, sessionpath.Login{Session: stored})
					return err
				}},
				{"a token that notes its programs, without a hub", func(stored, _ string) error {
					_, err := withoutAHub.Tell(ctx, sessionpath.Rules{}, sessionpath.TokenRequest{
						Session: stored, Holder: "person:a", Programs: []sessionpath.Path{sessionpath.Legacy, sessionpath.Native},
					})
					return err
				}},
				{"a read of an access token", func(stored, _ string) error {
					_, err := tokens.GetAccessTokenSession(ctx, stored, newSession())
					return orNone(err)
				}},
				{"a read of many access tokens", func(stored, unknown string) error {
					read, err := tokens.GetAccessTokenSessions(ctx, append(slices.Repeat([]string{unknown}, 20), stored), newSession)
					if err != nil {
						return err
					}
					return orNone(read[20].Err)
				}},
				{"a read of a refresh token", func(stored, _ string) error {
					_, err := tokens.GetRefreshTokenSession(ctx, stored, newSession())
					return orNone(err)
				}},
				{"a read of a person's hold", func(stored, _ string) error {
					_, _, err := persons.PersonStanding(ctx, stored)
					return err
				}},
				{"a read of a person's kind", func(stored, _ string) error {
					_, _, err := persons.KeptMemberKind(ctx, stored)
					return err
				}},
				{"a read of who holds a session's name", func(stored, _ string) error {
					_, err := tokens.LiveSessionHolder(ctx, stored)
					return err
				}},
				{"a read of who holds many sessions' names", func(stored, unknown string) error {
					_, err := tokens.LiveSessionHolders(ctx, []string{stored, unknown})
					return err
				}},
			}
			read := func() (rows int) {
				t.Helper()
				for _, counted := range []*pgxpool.Pool{pool, mainPool} {
					_, err := counted.Exec(ctx, `select pg_stat_force_next_flush()`)
					require.NoError(t, err)
				}
				require.NoError(t, login.Pool.QueryRow(ctx, `select sum(seq_tup_read + coalesce(idx_tup_fetch, 0)) from pg_stat_user_tables
					where schemaname = $1 and relname = any($2)`, login.Schema, tables).Scan(&rows))
				return rows
			}

			fill("few-", few)
			for _, table := range tables {
				execute(`analyze ` + table)
			}
			for i := range 8 {
				for _, s := range statements {
					require.NoError(t, s.run(fmt.Sprintf("few-%d", i+1), fmt.Sprintf("early-%d", i)), s.what)
				}
			}
			fill("many-", 20000)
			for i, s := range statements {
				before := read()
				require.NoError(t, s.run(fmt.Sprintf("many-%d", 10000+i), "late"), s.what)
				if rows := read() - before; rows > 20 {
					t.Errorf("%s reads %d rows of the 20000 in each table; want those of its own sessions alone", s.what, rows)
				}
			}
			var fullReads string
			require.NoError(t, mainPool.QueryRow(ctx, `show enable_seqscan`).Scan(&fullReads))
			require.Equal(t, "on", fullReads, "enable_seqscan for the other statements of the main pool")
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
	}
	rows, err := pool.Query(t.Context(), `select statement from pg_prepared_statements where statement like '%delete from %'`, pgx.QueryExecModeSimpleProtocol)
	require.NoError(t, err)
	kept, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	require.Empty(t, kept, "the deletes whose plan a connection of the pool can keep")
}
