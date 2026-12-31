//go:build bazel

package main

import (
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchlog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const migrationLockKeyForTest int64 = 8150001

var rankedKeywords = url.Values{"q": {"lantern"}, "keywords_only": {"true"}}

var backgroundBuild = map[string]string{
	"DISPATCH_TEST_SEARCH_INDEX_BACKGROUND": "1",
	"DISPATCH_TEST_SEARCH_INDEX_RETRY":      "200ms",
}

func holdKey(t *testing.T, conn *pgx.Conn, key int64) {
	t.Helper()
	if _, err := conn.Exec(testwait.Context(t), "select pg_advisory_lock($1)", key); err != nil {
		t.Fatalf("hold the advisory key %d: %v", key, err)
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

func writePreviousReleasesRankingRecord(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	execForTest(t, conn, "insert into search_builtin_ranking default values")
}

func TestADatabaseMigratedWithoutPgTextsearchTakesBM25OnceItsServerLoadsIt(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 4)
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
	writePreviousReleasesRankingRecord(t, connectEventStoreDatabase(t, databaseURL))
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
			stepOn.exec(t, "dispatch_of_"+login, "alter role "+login+" superuser")
			env := migrateEnv(t, databaseURL)
			releaseResult(t, env, 0, "", "migrate")
			env["DISPATCH_MIGRATE_STEP"] = "on"
			process := startDispatchProcessWith(t, databaseURL, dispatchOptions{SigningKey: multiprocessSigningKey, WebDist: env["DISPATCH_WEB_DIST"], Env: env})
			process.waitHealthy(t)
			process.stopped(t)
			stepOn.stop(t)
			stepOn.start(t, "pg_textsearch")
			holdKey(t, connectEventStoreDatabase(t, databaseURL), migrationLockKeyForTest)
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

			session := connectEventStoreDatabase(t, row.server.url(t, ownedSuperuser, "dispatch_of_"+login))
			holdKey(t, session, store.SearchIndexLockKey)
			second := startDispatchProcessWith(t, databaseURL, moving)
			second.waitHealthy(t)
			second.awaitLoggedLine(t, searchRanksBM25Want)
			second.requireNoBuiltinRanking(t)
			var installed bool
			if err := session.QueryRow(testwait.Context(t), `select exists (select from pg_extension where extname = 'pg_textsearch')`).Scan(&installed); err != nil || !installed {
				t.Fatalf("the boot after the server loads the library left the extension in the database: %t, %v; want true", installed, err)
			}
			building := second.rankedSearch(t, "/api/v1/search", rankedKeywords)
			if building.status != http.StatusOK || building.Degraded != contracts.SearchDegradedIndexesBuilding {
				t.Errorf("a search while the build is held open answers %+v, want 200 marked %q", building, contracts.SearchDegradedIndexesBuilding)
			}
			requireReadPath(t, session, building, "wide", "narrow")
			requireRunningAnswersAsBefore()

			if _, err := session.Exec(testwait.Context(t), "select pg_advisory_unlock($1)", store.SearchIndexLockKey); err != nil {
				t.Fatalf("let the build's key go: %v", err)
			}
			second.awaitLoggedLine(t, logLineStarting("dispatch: built the search indexes in the background"))
			for _, index := range store.SearchIndexes() {
				var valid bool
				if err := session.QueryRow(testwait.Context(t), `select coalesce((select indisvalid from pg_index where indexrelid = to_regclass($1)), false)`, index.Name).Scan(&valid); err != nil || !valid {
					t.Errorf("after the move, %s is a valid index: %t, %v; want true", index.Name, valid, err)
				}
				if strings.Contains(index.Statement, "USING bm25") && !second.loggedLine(logLine("dispatch: building a search index", "index", index.Name)) {
					t.Errorf("the boot logged no build of %s:\n%s", index.Name, second.Output)
				}
			}
			if !second.loggedLine(logLineStarting("").where("until search_items is repacked", func(line dispatchlog.Line) bool {
				return strings.Contains(line.Message, "until search_items is repacked")
			})) {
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
