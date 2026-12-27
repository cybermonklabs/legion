//go:build bazel

package main

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (p *dispatchProcess) requireBM25BeforeListening(t *testing.T) {
	t.Helper()
	output := p.Output.String()
	ranks, listens := strings.Index(output, `msg="`+searchRanksBM25Line+`" pg_textsearch=`), strings.Index(output, p.listeningLine())
	if ranks < 0 || listens < 0 || ranks > listens {
		t.Errorf("the line %q stands at %d of the boot's output and its listening line at %d; want BM25 before it listens:\n%s", searchRanksBM25Line, ranks, listens, output)
	}
}

func (p *dispatchProcess) requireNoBuiltinRanking(t *testing.T) {
	t.Helper()
	if lines := p.logLines(searchRanksBuiltinLine); len(lines) != 0 {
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
