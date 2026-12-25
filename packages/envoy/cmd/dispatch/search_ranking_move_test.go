//go:build bazel

package main

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const migrationLockKeyForTest int64 = 8150001

const rankingMoveReason = "the BM25 indexes are being built, and this process ranks with BM25 once they are built"

var rankedKeywords = url.Values{"q": {"lantern"}, "keywords_only": {"true"}}

var backgroundBuild = map[string]string{
	"DISPATCH_TEST_SEARCH_INDEX_BACKGROUND": "1",
	"DISPATCH_TEST_SEARCH_INDEX_RETRY":      "200ms",
}

func connectForTest(t *testing.T, databaseURL string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(testwait.Context(t), databaseURL)
	if err != nil {
		t.Fatalf("connect a session of the test: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func holdKey(t *testing.T, conn *pgx.Conn, key int64) {
	t.Helper()
	if _, err := conn.Exec(testwait.Context(t), "select pg_advisory_lock($1)", key); err != nil {
		t.Fatalf("hold the advisory key %d: %v", key, err)
	}
}

func buildOneSearchIndex(t *testing.T, conn *pgx.Conn, name string) {
	t.Helper()
	ctx := testwait.Context(t)
	var config string
	if err := conn.QueryRow(ctx, `select quote_literal(format('%I.%I', n.nspname, c.cfgname))
		from pg_ts_config c join pg_namespace n on n.oid = c.cfgnamespace where c.oid = search_items_bm25_config()`).Scan(&config); err != nil {
		t.Fatalf("read the BM25 text configuration: %v", err)
	}
	indexes := store.SearchIndexes()
	at := slices.IndexFunc(indexes, func(index store.SearchIndex) bool { return index.Name == name })
	if _, err := conn.Exec(ctx, strings.ReplaceAll(indexes[at].Statement, "__dispatch_bm25_config__", config)); err != nil {
		t.Fatalf("build %s: %v", name, err)
	}
}

func requireBuiltinRecord(t *testing.T, conn *pgx.Conn, want bool, when string) {
	t.Helper()
	var recorded bool
	if err := conn.QueryRow(testwait.Context(t), `select exists (select from search_builtin_ranking)`).Scan(&recorded); err != nil || recorded != want {
		t.Errorf("%s, search_builtin_ranking holds a row: %t, %v; want %t", when, recorded, err, want)
	}
}

func requireReadPath(t *testing.T, conn *pgx.Conn, answer rankedAnswer, want ...string) {
	t.Helper()
	path := testwait.Until(t, "the search's record to name its candidate read's path", func() (string, bool) {
		var path string
		err := conn.QueryRow(testwait.Context(t), `select coalesce(step->>'path', '') from search_records r, jsonb_array_elements(r.steps::jsonb) step
			where r.id = $1::uuid and step->>'name' = 'bm25_read'`, answer.SearchID).Scan(&path)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("read the search's record: %v", err)
		}
		return path, err == nil
	})
	if !slices.Contains(want, path) {
		t.Errorf("the search's record names the path %q, want one of %q", path, want)
	}
}

func (a rankedAnswer) kindsAndTexts() []string {
	var hits []string
	for _, hit := range a.hits() {
		hits = append(hits, hit.Kind+": "+hit.Snippet)
	}
	return hits
}

func (a rankedAnswer) ids() []string {
	var ids []string
	for _, hit := range a.hits() {
		ids = append(ids, hit.ID)
	}
	return ids
}

func (p *dispatchProcess) seedMovingItems(t *testing.T, databaseURL string) []rankedItem {
	t.Helper()
	lanterns := func(count int, rest string) string { return strings.Repeat("lantern ", count) + rest }
	return p.seedRankedItems(t, databaseURL, lanterns(1, "on the harbor wall"), lanterns(9, "burns whale oil."),
		rankedText{"comment", lanterns(12, "needs a new wick.")}, rankedText{"ask", lanterns(6, "stays lit at noon?")},
		rankedText{"message", lanterns(4, "was lit at dusk.")}, rankedText{"comment", lanterns(2, strings.Repeat("A long entry of the harbor log. ", 160))})
}

func TestADatabaseMigratedWithoutPgTextsearchTakesBM25OnceItsServerLoadsIt(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 7)
	const login = "dispatch_owner"
	options := dispatchOptions{SigningKey: multiprocessSigningKey}
	server := initOwnedPostgres(t, "DISPATCH_TEST_POSTGRES")
	server.start(t, "")
	databaseURL := server.dispatchDatabase(t, login)
	first := startDispatchProcessWith(t, databaseURL, options)

	twinURL := storetest.Open(t).Pool.Config().ConnString()
	twin := startDispatchProcessWith(t, twinURL, options)
	twin.waitHealthy(t)
	twinAnswer := twin.awaitRankedItems(t, "/api/v1/search", rankedKeywords, "", twin.seedMovingItems(t, twinURL))
	twin.stopped(t)

	first.waitHealthy(t)
	items := first.seedMovingItems(t, databaseURL)
	builtin := first.awaitRankedItems(t, "/api/v1/search", rankedKeywords, "", items)
	requireBuiltinRecord(t, connectForTest(t, databaseURL), true, "after a built-in boot")
	server.stop(t)
	mayNotCreate, stepOn := server.copy(t), server.copy(t)

	for _, row := range []struct {
		name    string
		server  *ownedPostgres
		prepare func(t *testing.T, databaseURL string) map[string]string
		running *dispatchProcess
	}{
		{"a login that may create the extension", server, func(t *testing.T, _ string) map[string]string {
			server.start(t, "pg_textsearch")
			server.exec(t, "dispatch_of_"+login, "alter role "+login+" superuser")
			return nil
		}, first},
		{"a login that may not", mayNotCreate, func(t *testing.T, _ string) map[string]string {
			mayNotCreate.start(t, "pg_textsearch")
			mayNotCreate.exec(t, "dispatch_of_"+login, "CREATE EXTENSION pg_textsearch")
			return nil
		}, nil},
		{"the migrate step is on", stepOn, func(t *testing.T, databaseURL string) map[string]string {
			stepOn.start(t, "")
			stepOn.exec(t, "dispatch_of_"+login, "alter role "+login+" superuser", "delete from search_builtin_ranking")
			env := migrateEnv(t, databaseURL)
			releaseResult(t, env, 0, "", "migrate")
			env["DISPATCH_MIGRATE_STEP"] = "on"
			process := startDispatchProcessWith(t, databaseURL, dispatchOptions{SigningKey: multiprocessSigningKey, WebDist: env["DISPATCH_WEB_DIST"], Env: env})
			process.waitHealthy(t)
			process.stopped(t)
			stepOn.stop(t)
			stepOn.start(t, "pg_textsearch")
			holdKey(t, connectForTest(t, databaseURL), migrationLockKeyForTest)
			return env
		}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			databaseURL := row.server.url(t, login, "dispatch_of_"+login)
			moving := dispatchOptions{SigningKey: multiprocessSigningKey, Env: map[string]string{}}
			for name, value := range row.prepare(t, databaseURL) {
				moving.Env[name] = value
			}
			moving.WebDist = moving.Env["DISPATCH_WEB_DIST"]
			for name, value := range backgroundBuild {
				moving.Env[name] = value
			}
			requireRunningAnswersAsBefore := func() {
				t.Helper()
				if row.running == nil {
					return
				}
				answer := testwait.Until(t, "the process that was running before the restart to answer", func() (rankedAnswer, bool) {
					answer := row.running.rankedSearch(t, "/api/v1/search", rankedKeywords)
					return answer, answer.status == http.StatusOK
				})
				if !slices.Equal(answer.ids(), builtin.ids()) || answer.Degraded != "" {
					t.Errorf("the process that was running answers %+v, want what it answered before: %+v", answer, builtin)
				}
			}
			requireRunningAnswersAsBefore()

			session := connectForTest(t, row.server.url(t, ownedSuperuser, "dispatch_of_"+login))
			holdKey(t, session, store.SearchIndexLockKey)
			second := startDispatchProcessWith(t, databaseURL, moving)
			second.waitHealthy(t)
			second.requireBuiltinRanking(t, rankingMoveReason)
			var installed bool
			if err := session.QueryRow(testwait.Context(t), `select exists (select from pg_extension where extname = 'pg_textsearch')`).Scan(&installed); err != nil || !installed {
				t.Fatalf("the boot after the server loads the library left the extension in the database: %t, %v; want true", installed, err)
			}
			requireReadPath(t, session, second.awaitRankedItems(t, "/api/v1/search", rankedKeywords, contracts.SearchDegradedIndexesBuilding, items), "builtin")

			buildOneSearchIndex(t, session, "search_items_bm25_ask")
			third := startDispatchProcessWith(t, databaseURL, moving)
			third.waitHealthy(t)
			third.requireBuiltinRanking(t, rankingMoveReason)
			requireReadPath(t, session, third.awaitRankedItems(t, "/api/v1/search", rankedKeywords, contracts.SearchDegradedIndexesBuilding, items), "builtin")
			third.stopped(t)
			requireBuiltinRecord(t, session, true, "while the indexes are being built")

			if _, err := session.Exec(testwait.Context(t), "select pg_advisory_unlock($1)", store.SearchIndexLockKey); err != nil {
				t.Fatalf("let the build's key go: %v", err)
			}
			second.awaitLog(t, `msg="`+searchRanksBM25Line+`"`)
			for _, index := range store.SearchIndexes() {
				var valid bool
				if err := session.QueryRow(testwait.Context(t), `select coalesce((select indisvalid from pg_index where indexrelid = to_regclass($1)), false)`, index.Name).Scan(&valid); err != nil || !valid {
					t.Errorf("after the move, %s is a valid index: %t, %v; want true", index.Name, valid, err)
				}
			}
			requireBuiltinRecord(t, session, false, "after the move")
			if !second.logged("until search_items is repacked") {
				t.Errorf("the build over rows named no repack:\n%s", second.Output)
			}
			ranked := second.awaitRankedItems(t, "/api/v1/search", rankedKeywords, "", items)
			requireReadPath(t, session, ranked, "wide", "narrow")
			if got, want := ranked.kindsAndTexts(), twinAnswer.kindsAndTexts(); !slices.Equal(got, want) {
				t.Errorf("after the move a search orders %q, want the order of a database that held the extension from its first boot: %q", got, want)
			}
			requireRunningAnswersAsBefore()
			if row.running != nil {
				row.running.stopped(t)
			}
			second.stopped(t)
		})
	}
}
