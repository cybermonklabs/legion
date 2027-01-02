//go:build bazel

package main

import (
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchlog"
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

func notesForTest(t *testing.T, conn *pgx.Conn) (notes, held int) {
	t.Helper()
	if err := conn.QueryRow(testwait.Context(t), `select count(*), count(*) filter (where written >= pg_snapshot_xmin(pg_current_snapshot())) from search_items_unwritten`).Scan(&notes, &held); err != nil {
		t.Fatal(err)
	}
	return notes, held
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
	const noted = "saved-before-the-boot"
	execForTest(t, session, `insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
		values ('message', '`+noted+`', now(), 'message', '`+noted+`', 'a note', to_tsvector('english', 'a note'))`)
	items := []rankedItem{{Kind: "issue", ID: "RANK-1"}, {Kind: "message", ID: message}}

	process := startDispatchProcessWith(t, databaseURL, dispatchOptions{SigningKey: multiprocessSigningKey})
	process.waitHealthy(t)
	process.requireBM25BeforeListening(t)
	requireReadPath(t, session, process.awaitRankedItems(t, "/api/v1/search", rankedKeywords, "", items), "wide", "narrow")
	process.requireNoBuiltinRanking(t)
	process.stopped(t)
	var stands bool
	if err := session.QueryRow(testwait.Context(t), `select exists (select from search_items_unwritten where id = $1)`, noted).Scan(&stands); err != nil {
		t.Fatal(err)
	}
	if !stands {
		t.Error("the first pass of a worker with the lists of each kind cleared the note of a row saved before it, want it left")
	}
	testwait.Until(t, "no transaction as old as a saved row's to run, which would keep its note", func() (int, bool) {
		_, held := notesForTest(t, session)
		return held, held == 0
	})

	oneList := startDispatchProcessWith(t, databaseURL, dispatchOptions{SigningKey: multiprocessSigningKey, Env: map[string]string{searchKeywordListSetting: "one"}})
	oneList.waitHealthy(t)
	requireReadPath(t, session, oneList.awaitRankedItems(t, "/api/v1/search", rankedKeywords, "", items), "one-wide", "one-narrow")
	testwait.Until(t, "the worker with the one list to write the indexes out and clear the notes", func() (int, bool) {
		notes, _ := notesForTest(t, session)
		return notes, notes == 0
	})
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
