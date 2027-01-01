//go:build bazel

package main

import (
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchlog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

var searchRanksBM25Want = logLine(searchRanksBM25Line).where("pg_textsearch", func(line dispatchlog.Line) bool {
	_, ok := line.Field("pg_textsearch")
	return ok
})

func (p *dispatchProcess) requireBM25BeforeListening(t *testing.T) {
	t.Helper()
	ranks, listens := p.logIndex(searchRanksBM25Want), p.logIndex(p.listeningWant())
	if ranks < 0 || listens < 0 || ranks > listens {
		t.Errorf("the line %q stands at %d of the boot's output and its listening line at %d; want BM25 before it listens:\n%s", searchRanksBM25Line, ranks, listens, p.Output)
	}
}

func (p *dispatchProcess) requireNoBuiltinRanking(t *testing.T) {
	t.Helper()
	p.awaitLinesQueuedSoFar(t)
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

func TestABootOnADatabaseWithBM25IndexesRanksWithBM25AtOnce(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 1)
	databaseURL := storetest.Open(t).Pool.Config().ConnString()
	session := connectEventStoreDatabase(t, databaseURL)
	const message = "00000000-0000-4000-8000-000000000001"
	execForTest(t, session,
		`insert into projects (key, name, default_assignee) values ('RANK', 'Ranking', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ('RANK-1', 'RANK', 1, 'Lantern on the harbor wall', '{"kind":"user","id":"alice"}', 'U')`,
		`insert into comments (issue_key, author, body) values ('RANK-1', '{"kind":"user","id":"alice"}', 'The lantern needs a new wick.')`,
		`insert into messages (id, issue_key, author, body) values ('`+message+`', 'RANK-1', '{"kind":"user","id":"alice"}', 'The lantern was lit at dusk.')`)
	items := []rankedItem{{Kind: "issue", ID: "RANK-1"}, {Kind: "message", ID: message}}

	process := startDispatchProcessWith(t, databaseURL, dispatchOptions{SigningKey: multiprocessSigningKey})
	process.waitHealthy(t)
	process.requireBM25BeforeListening(t)
	requireReadPath(t, session, process.awaitRankedItems(t, "/api/v1/search", rankedKeywords, "", items), "wide", "narrow")
	process.requireNoBuiltinRanking(t)
	process.stopped(t)

	oneList := startDispatchProcessWith(t, databaseURL, dispatchOptions{SigningKey: multiprocessSigningKey, Env: map[string]string{searchKeywordListSetting: "one"}})
	oneList.waitHealthy(t)
	requireReadPath(t, session, oneList.awaitRankedItems(t, "/api/v1/search", rankedKeywords, "", items), "one-wide", "one-narrow")
	oneList.stopped(t)

	execForTest(t, session, "drop index search_items_bm25_comment")
	holdKey(t, session, store.SearchIndexLockKey)
	building := startDispatchProcessWith(t, databaseURL, dispatchOptions{SigningKey: multiprocessSigningKey, Env: backgroundBuild})
	building.waitHealthy(t)
	building.requireBM25BeforeListening(t)
	requireReadPath(t, session, building.awaitRankedItems(t, "/api/v1/search", rankedKeywords, contracts.SearchDegradedIndexesBuilding, items), "wide", "narrow")

	execForTest(t, session, "drop index search_items_bm25")
	answer := building.rankedSearch(t, "/api/v1/search", rankedKeywords)
	found, want := answer.ids(), []string{message, "RANK-1"}
	slices.Sort(found)
	if answer.status != http.StatusOK || answer.Degraded != contracts.SearchDegradedIndexesBuilding || !slices.Equal(found, want) {
		t.Fatalf("with search_items_bm25 and the comments' index missing a search answers %+v, want 200 marked %q with %q alone", answer, contracts.SearchDegradedIndexesBuilding, want)
	}
	requireReadPath(t, session, answer, "narrow")
	building.requireNoBuiltinRanking(t)
}
