//go:build bazel

package main

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (p *dispatchProcess) requireBM25BeforeListening(t *testing.T) {
	t.Helper()
	ranks, listens := p.logIndex(logLine(searchRanksBM25Line).where("pg_textsearch", func(line dispatchlog.Line) bool {
		_, ok := line.Field("pg_textsearch")
		return ok
	})), p.logIndex(p.listeningWant())
	if ranks < 0 || listens < 0 || ranks > listens {
		t.Errorf("the line %q stands at %d of the boot's output and its listening line at %d; want BM25 before it listens:\n%s", searchRanksBM25Line, ranks, listens, p.Output)
	}
}

func (p *dispatchProcess) requireNoBuiltinRanking(t *testing.T) {
	t.Helper()
	if lines := p.linesMatching(logLine(searchRanksBuiltinLine)); len(lines) != 0 {
		t.Errorf("the boot logged %q; want no line of the built-in ranking", lines)
	}
}

func execForTest(t *testing.T, conn *pgx.Conn, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if _, err := conn.Exec(testwait.Context(t), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

func dropBM25IndexesForTest(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	for _, index := range store.SearchIndexes() {
		if strings.Contains(index.Statement, "using bm25") {
			execForTest(t, conn, "drop index "+index.Name)
		}
	}
}

func TestABootOnADatabaseWithBM25IndexesRanksWithBM25AtOnce(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 1)
	databaseURL := storetest.Open(t).Pool.Config().ConnString()
	session := connectEventStoreDatabase(t, databaseURL)
	execForTest(t, session,
		`insert into projects (key, name, default_assignee) values ('RANK', 'Ranking', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ('RANK-1', 'RANK', 1, 'Lantern on the harbor wall', '{"kind":"user","id":"alice"}', 'U')`,
		`insert into comments (issue_key, author, body) values ('RANK-1', '{"kind":"user","id":"alice"}', 'The lantern needs a new wick.')`)
	items := []rankedItem{{Kind: "issue", ID: "RANK-1"}}

	process := startDispatchProcessWith(t, databaseURL, dispatchOptions{SigningKey: multiprocessSigningKey})
	process.waitHealthy(t)
	process.requireBM25BeforeListening(t)
	requireReadPath(t, session, process.awaitRankedItems(t, "/api/v1/search", rankedKeywords, "", items), "wide", "narrow")
	process.requireNoBuiltinRanking(t)
	process.stopped(t)

	execForTest(t, session, "drop index search_items_bm25_comment")
	holdKey(t, session, store.SearchIndexLockKey)
	building := startDispatchProcessWith(t, databaseURL, dispatchOptions{SigningKey: multiprocessSigningKey, Env: backgroundBuild})
	building.waitHealthy(t)
	building.requireBM25BeforeListening(t)
	requireReadPath(t, session, building.awaitRankedItems(t, "/api/v1/search", rankedKeywords, contracts.SearchDegradedIndexesBuilding, items), "wide", "narrow")
	building.requireNoBuiltinRanking(t)
}

func TestABootAfterTheRollbackRanksWithBM25(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 1)
	databaseURL := storetest.Open(t).Pool.Config().ConnString()
	session := connectEventStoreDatabase(t, databaseURL)
	rollBackBuiltinRanking(t, session)
	upgraded := startDispatchProcessWith(t, databaseURL, dispatchOptions{SigningKey: multiprocessSigningKey})
	upgraded.waitHealthy(t)
	upgraded.requireBM25BeforeListening(t)
	upgraded.requireNoBuiltinRanking(t)
	requireBuiltinRecord(t, session, false, "after the upgrade that follows a rollback")
}

func TestADatabaseOnBM25ThatLosesIndexesAnswersAsBefore(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 3)
	recorded := func(t *testing.T, session *pgx.Conn) {
		t.Helper()
		execForTest(t, session, `insert into search_builtin_ranking default values`)
		dropBM25IndexesForTest(t, session)
	}
	for _, row := range []struct {
		name    string
		prepare func(t *testing.T, session *pgx.Conn, databaseURL string)
	}{
		{"BM25 from its first boot", func(*testing.T, *pgx.Conn, string) {}},
		{"a finished move", func(t *testing.T, session *pgx.Conn, _ string) { recorded(t, session) }},
		{"indexes that a migrate run built", func(t *testing.T, session *pgx.Conn, databaseURL string) {
			recorded(t, session)
			releaseResult(t, migrateEnv(t, databaseURL), 0, searchIndexesMigrateBuiltLine, "migrate")
			requireBuiltinRecord(t, session, true, "after a migrate run built the indexes")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			databaseURL := storetest.Open(t).Pool.Config().ConnString()
			session := connectEventStoreDatabase(t, databaseURL)
			row.prepare(t, session, databaseURL)
			process := startDispatchProcessWith(t, databaseURL, dispatchOptions{SigningKey: multiprocessSigningKey})
			process.waitHealthy(t)
			process.requireBM25BeforeListening(t)
			requireBuiltinRecord(t, session, false, "once the first boot listens")
			items := process.seedOfEveryKind(t, databaseURL)
			process.awaitRankedItems(t, "/api/v1/search", rankedKeywords, "", items)
			process.stopped(t)

			execForTest(t, session, "drop index search_items_bm25", "drop index search_items_bm25_comment")
			holdKey(t, session, store.SearchIndexLockKey)
			building := startDispatchProcessWith(t, databaseURL, dispatchOptions{SigningKey: multiprocessSigningKey, Env: backgroundBuild})
			building.waitHealthy(t)
			answer := building.awaitRankedItems(t, "/api/v1/search", rankedKeywords, contracts.SearchDegradedIndexesBuilding,
				slicesWithoutKind(items, "comment"))
			for _, hit := range answer.hits() {
				if hit.Kind == "comment" {
					t.Errorf("a search with the comments' index missing answers the comment %s; want none", hit.ID)
				}
			}
			requireReadPath(t, session, answer, "wide", "narrow")
			building.requireNoBuiltinRanking(t)
		})
	}
}

func slicesWithoutKind(items []rankedItem, kind string) []rankedItem {
	var kept []rankedItem
	for _, item := range items {
		if item.Kind != kind {
			kept = append(kept, item)
		}
	}
	return kept
}
