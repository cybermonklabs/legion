package loginclient_test

import (
	"context"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/loginclient"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/natslogin"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/envoylogin"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/testpool"
)

const (
	owner    = "person:example-owner"
	replaced = "example-replaced"
)

type tables struct {
	pool   *pgxpool.Pool
	schema string
}

func newTables(t *testing.T) tables {
	t.Helper()
	dsn := storetest.URL(t)
	address, err := url.Parse(dsn)
	require.NoError(t, err)
	pool, err := testpool.NewPool(t.Context(), dsn)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return tables{pool, address.Query().Get("search_path")}
}

func (s tables) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	_, err := s.pool.Exec(t.Context(), sql, args...)
	require.NoError(t, err)
}

func (s tables) paths(rules sessionpath.Rules) natslogin.Paths {
	return natslogin.NewPaths(s.pool, s.schema, config.NATSSessionPaths{Rules: rules}, false, natscallout.NewMetrics(metrics.New()))
}

type pathRow struct {
	Session, Path    string
	Holder           *string
	Programs         []string
	Actor, Set, Used bool
}

func (s tables) rows(t *testing.T) []pathRow {
	t.Helper()
	rows, err := s.pool.Query(t.Context(), `select session, path, holder, programs, actor,
		set_at > now() - interval '1 hour', used_at > now() - interval '1 hour' from session_paths order by session`)
	require.NoError(t, err)
	got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[pathRow])
	require.NoError(t, err)
	return got
}

func itself(paths natslogin.Paths) oauth.PathSettings {
	return oauth.PathSettings{
		Tell: paths.Tell, Stored: paths.Standing(paths.Store.Stored), Serves: paths.Standing(paths.Store.Serves), ListDiffers: paths.ListDiffers,
	}
}

func overHTTP(t *testing.T, paths natslogin.Paths) oauth.PathSettings {
	t.Helper()
	log := slog.New(slog.DiscardHandler)
	server := httptest.NewServer(envoylogin.PathRoutes(paths, log))
	t.Cleanup(server.Close)
	client := loginclient.New(server.URL, account("example-token"), nil, metrics.New(), log)
	return oauth.PathSettings{Tell: client.Tell, Stored: client.Stored, Serves: client.Serves, ListDiffers: client.ListDiffers}
}

type question struct {
	name string
	ask  func(ctx context.Context, program oauth.PathSettings, session string) (any, error)
}

func pathQuestions() []question {
	var asked []question
	tell := func(r sessionpath.TokenRequest) {
		asked = append(asked, question{fmt.Sprintf("Tell(%#v)", r), func(ctx context.Context, program oauth.PathSettings, session string) (any, error) {
			r := r
			r.Session = session
			return program.Tell(ctx, r)
		}})
	}
	both := []sessionpath.Path{sessionpath.Legacy, sessionpath.Native}
	programs := [][]sessionpath.Path{nil, {}, {sessionpath.Legacy}, both, {"example-later"}}
	for _, runs := range programs {
		for _, actor := range []bool{false, true} {
			tell(sessionpath.TokenRequest{Holder: owner, Programs: runs, Actor: actor})
		}
	}
	tell(sessionpath.TokenRequest{Holder: owner, Programs: both, AwayFromHub: true})
	tell(sessionpath.TokenRequest{Holder: owner, Programs: both, Replaces: []string{replaced}})

	stored := func(l sessionpath.Login) {
		for name, read := range map[string]func(oauth.PathSettings) func(context.Context, sessionpath.Login) (sessionpath.Standing, error){
			"Stored": func(program oauth.PathSettings) func(context.Context, sessionpath.Login) (sessionpath.Standing, error) {
				return program.Stored
			},
			"Serves": func(program oauth.PathSettings) func(context.Context, sessionpath.Login) (sessionpath.Standing, error) {
				return program.Serves
			},
		} {
			asked = append(asked, question{fmt.Sprintf("%s(%#v)", name, l), func(ctx context.Context, program oauth.PathSettings, session string) (any, error) {
				l := l
				l.Session = session
				return read(program)(ctx, l)
			}})
		}
	}
	for _, told := range []sessionpath.Told{{}, {Path: sessionpath.Legacy}, {Path: sessionpath.Native}, {Problem: sessionpath.TryAgain}} {
		for _, runs := range [][]sessionpath.Path{nil, {}, both} {
			for _, actor := range []bool{false, true} {
				stored(sessionpath.Login{Holder: owner, Told: told, Programs: runs, Actor: actor})
			}
		}
	}
	stored(sessionpath.Login{Holder: owner, Told: sessionpath.Told{Path: sessionpath.Legacy}, Programs: both, Refused: true})
	return asked
}

func sessionOf(offer, question int) string { return fmt.Sprintf("example-%d-%d", offer, question) }

func TestAPathAskedOverHTTPIsTheStoresOwn(t *testing.T) {
	t.Parallel()
	const path = `insert into session_paths (session, path, link, set_at, used_at, programs) values ($1, %s, repeat('ab', 32), now() - interval '50 days', now() - interval '%d days', '{legacy}')`
	const change = `insert into session_path_changes (session, place, transfer, from_path, to_path, link, at, from_path_ends, changed_by)
		values ($1, 3, $1, 'legacy', %s, repeat('ab', 32), now(), now(), 'example-operator')`
	offers := []sessionpath.Rules{
		{},
		{Offer: sessionpath.Offered},
		{Offer: sessionpath.Offered, NewSessions: sessionpath.Native},
		{Offer: sessionpath.Offered, OfferedTo: []string{sessionOf(3, 7)}},
		{Offer: sessionpath.Restoring},
	}
	for state, row := range map[string]struct {
		rows   []string
		unread bool
	}{
		"no path":                     {},
		"legacy":                      {rows: []string{fmt.Sprintf(path, "'legacy'", 2)}},
		"legacy that has lapsed":      {rows: []string{fmt.Sprintf(path, "'legacy'", 40)}},
		"native":                      {rows: []string{fmt.Sprintf(path, "'native'", 2)}},
		"native after a move":         {rows: []string{fmt.Sprintf(path, "'native'", 2), fmt.Sprintf(change, "'native'")}},
		"a word of a later release":   {rows: []string{fmt.Sprintf(path, "'example-later'", 2)}, unread: true},
		"a move to one that is later": {rows: []string{fmt.Sprintf(change, "'example-later'")}, unread: true},
	} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			here, there := newTables(t), newTables(t)
			for _, side := range []tables{here, there} {
				side.exec(t, `insert into session_paths (session, path, link, set_at, used_at, holder) values ($1, 'native', repeat('cd', 32), now(), now(), $2)`, replaced, owner)
			}
			for offer, rules := range offers {
				store, program := itself(here.paths(rules)), overHTTP(t, there.paths(rules))
				for i, question := range pathQuestions() {
					session := sessionOf(offer, i)
					for _, insert := range row.rows {
						here.exec(t, insert, session)
						there.exec(t, insert, session)
					}
					want, unread := question.ask(t.Context(), store, session)
					got, err := question.ask(t.Context(), program, session)
					if unread != nil {
						require.True(t, row.unread, "%+v: the store cannot answer %s: %v", rules, question.name, unread)
						require.Error(t, err, "%+v: %s", rules, question.name)
						continue
					}
					require.NoError(t, err, "%+v: %s", rules, question.name)
					require.Equal(t, want, got, "%+v: %s", rules, question.name)
				}
			}
			require.Equal(t, here.rows(t), there.rows(t), "the paths that are stored after the questions")
		})
	}
}

func TestAListAskedOverHTTPIsTheStoresOwn(t *testing.T) {
	t.Parallel()
	here, there := newTables(t), newTables(t)
	store, program := itself(here.paths(sessionpath.Rules{})), overHTTP(t, there.paths(sessionpath.Rules{}))
	for _, side := range []tables{here, there} {
		side.exec(t, `insert into session_lists (session, id, access, projects, identity, ends_at) values
			('example-two', 'a', 'named', '{A,B}', $1, now() + interval '1 hour'), ('example-none', 'b', 'named', '{}', $1, now() + interval '1 hour')`, owner)
	}
	parts := map[string]bool{}
	for _, session := range []string{"example-two", "example-none", "example-other"} {
		for _, projects := range [][]string{nil, {}, {"B", "A"}, {"A"}} {
			for _, list := range []sessionlist.List{{Access: "named", Identity: owner}, {Access: "person", Identity: owner}, {Access: "named"}} {
				list.Projects = projects
				want, err := store.ListDiffers(t.Context(), session, list)
				require.NoError(t, err)
				got, err := program.ListDiffers(t.Context(), session, list)
				require.NoError(t, err)
				require.Equal(t, want, got, "%s with %+v", session, list)
				parts[fmt.Sprint(want)] = true
			}
		}
	}
	require.Len(t, parts, 6, "the answers of the store: %v", parts)
}
