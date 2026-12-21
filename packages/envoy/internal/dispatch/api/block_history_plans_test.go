package api

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/blocktexttest"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// blockHistoryPlanModel is the embedder identity the seeded window of
// TestEachBlockHistoryStatementReadsThroughItsKeys is stored under and its meaning search asks
// for.
const blockHistoryPlanModel = "block-history-plans"

// The two items of a seeded document (refstest.SeedBlockHistory) the seeded window covers, in
// its order, and the word the meaning search asks for, which is in the current text of the second
// alone: the item's own number. The test writes the word into the document's latest version too
// (TestEachBlockHistoryStatementReadsThroughItsKeys), so the document is a keyword hit for it.
var (
	blockHistoryCovered = []string{refstest.SeededItem(1), refstest.SeededItem(3)}
	blockHistoryWord    = "3"
)

// blockHistoryStatement is one statement of this package that reads document_block_history, with
// the arguments its caller binds, and answer, which runs it and writes out what it read of the
// block history, failing t where it read nothing of it.
type blockHistoryStatement struct {
	name      string
	statement explaintest.Statement
	answer    func(t *testing.T, database *store.Store, statement explaintest.Statement) string
}

// TestEachBlockHistoryStatementReadsThroughItsKeys is refs' test of the same name for this
// package's history reads, each a statement that reads document_block_history:
//
//   - blockIndexAtTheCutStatement, bound by asof.Bind, reads the blocks of a document at a cut;
//   - the keyword and meaning statements of a search of the present (searchKinds(0).statements(),
//     keyword and meaningEvery), bound to the bm25 read's answer as the search binds them
//     (presentKeywordArguments, presentMeaningArguments), read the covered block of a hit
//     (searchPageAndTailReading);
//   - decisionEntriesRead reads the latest text of a reading under a decision entry.
//
// Each is planned under each plan a prepared statement is held to and the planner's own settings,
// over refstest's seeded history, before the contract migrations, where its plan reads
// document_block_texts through its primary key, and after them (refstest.ApplyContract), where it
// reads document_block_spans through its own (refstest.RequireReadThroughItsKey).
//
// Each statement but the keyword statement of the present also runs over rows of that history and
// answers the same in both phases: the blocks of a seeded document at the cut; the covered block of
// a meaning hit, a window of that document whose second block alone holds the word asked for, so
// the block picked is the one its text decides; and the latest text of a seeded reading. The
// meaning hit is the present's: its meaning statement ranks a document its keyword arm keeps by
// that document's own windows (searchOwnWindowLegs), so the test writes the word into the seeded
// document's latest version, which makes the document a keyword hit and the window its meaning row.
// A search at a cut has no document meaning arm (searchAsOfMeaningBody), so no hit of it carries a
// document window. A keyword hit carries no window, so the lateral of the keyword statement reads no
// row of the history, and its plan alone is held.
//
// The control is refs' own, a read of the history by its text.
func TestEachBlockHistoryStatementReadsThroughItsKeys(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	documents := refstest.SeedBlockHistory(t, database.Pool)
	refstest.RequireSpansConsistent(t, database.Pool, blocktexttest.Hold)
	refstest.RequireEverySpanReadsAsTheOldTable(t, database.Pool)
	refstest.RequireEveryOldTextHasItsSpan(t, database.Pool)
	if t.Failed() {
		t.Fatalf("the seeded history is not one this release's copy leaves, so the contract migrations and the plans after them would say nothing")
	}
	document := documents[0]
	if _, err := database.Pool.Exec(ctx, `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers)
		values ('document_block', $1::text || '#seeded', 'A window of two seeded items', md5($1::text), md5($1::text), $2, $3::vector, now(), $4)
	`, document.ID, blockHistoryPlanModel, embed.Literal(queryVector()), blockHistoryCovered); err != nil {
		t.Fatalf("seed a window over two items of %s: %v", document.RefKey, err)
	}
	// The seeded markdown names no item, and the present's meaning statement reads a document's
	// windows only where its keyword arm keeps the document (searchOwnWindowLegs).
	written, err := database.Pool.Exec(ctx, `
		update artifact_versions set markdown = 'Version 6 of history-001, whose item 3 the seeded window covers.'
		where artifact_id = $1::uuid and number = $2
	`, document.ID, refstest.SeededVersions)
	if err != nil {
		t.Fatalf("write the word %q into the latest version of %s: %v", blockHistoryWord, document.RefKey, err)
	}
	if written.RowsAffected() != 1 {
		t.Fatalf("writing the word %q into the latest version of %s wrote %d rows, want 1", blockHistoryWord, document.RefKey, written.RowsAffected())
	}
	var now time.Time
	if err := database.Pool.QueryRow(ctx, `select now()`).Scan(&now); err != nil {
		t.Fatalf("read the database's time for the cut: %v", err)
	}
	cut := asof.CutAt(now)
	atTheCut, err := asof.Bind(blockIndexAtTheCutStatement, cut)
	if err != nil {
		t.Fatalf("bind blockIndexAtTheCutStatement under a cut: %v", err)
	}
	caller := model.BrowserActor("alice")
	viewer, err := access.Resolve(t.Context(), database.Pool, caller)
	if err != nil {
		t.Fatalf("resolve what alice may read: %v", err)
	}
	search := searchParameters{text: blockHistoryWord, limit: searchDefaultLimit, who: caller.Recorded(), viewer: viewer}
	seedBlockHistoryReading(t, database, document)
	present := searchKinds(0).statements()
	statements := []blockHistoryStatement{
		{"blockIndexAtTheCutStatement", explaintest.Statement{SQL: atTheCut, Args: []any{document.ID}}, blocksAtTheSeededCut},
		{"the keyword statement of the present's covered block", explaintest.Statement{
			SQL: present.keyword, Args: presentKeywordArguments(t, ctx, database, search),
		}, nil},
		{"the meaning statement of the present's covered block", explaintest.Statement{
			SQL: present.meaningEvery, Args: presentMeaningArguments(t, ctx, database, search, queryVector(), blockHistoryPlanModel),
		}, coveredBlockOfTheSeededHit},
		{"decisionEntriesRead", explaintest.Statement{
			SQL: decisionEntriesRead(), Args: []any{"BHP-1", refs.VisibilityArg(model.Actor{Kind: "user", ID: "alice"}), entryFactKinds, pmdoc.WaitingTypes()},
		}, readingOfTheSeededEntry},
	}
	keys := explaintest.NewIndexKeys(database.Pool)
	control := explaintest.Statement{SQL: `select count(*) from document_block_history where text like '%écrit%'`}
	answers := map[string]string{}
	for _, phase := range []struct{ name, table string }{
		{"before the contract migrations", refstest.BlockTextsTable},
		{"after the contract migrations", refstest.BlockSpansTable},
	} {
		t.Log(phase.name)
		if phase.table == refstest.BlockSpansTable {
			refstest.ApplyContract(t, database.Pool)
		}
		for _, read := range statements {
			if read.answer != nil {
				answer := read.answer(t, database, read.statement)
				if earlier, answered := answers[read.name]; answered && earlier != answer {
					t.Errorf("%s answers otherwise %s than before them:\n%s\nwhere it answered\n%s", read.name, phase.name, answer, earlier)
				}
				answers[read.name] = answer
			}
			for _, mode := range explaintest.PlanCacheModes {
				subject := fmt.Sprintf("%s %s, under %s,", read.name, phase.name, mode)
				plan := explaintest.ExplainBuffered(t, ctx, database.Pool, read.statement, mode, "json")
				refstest.RequireReadThroughItsKey(t, keys, plan, phase.table, subject)
			}
		}
		for _, mode := range explaintest.PlanCacheModes {
			subject := fmt.Sprintf("a read of the block history by its text %s, under %s,", phase.name, mode)
			plan := explaintest.ExplainBuffered(t, ctx, database.Pool, control, mode, "json")
			explaintest.RequireControlFails(t, subject, "the control", "a read through the key from a read of every document's texts", plan,
				func(tb testing.TB) { refstest.RequireReadThroughItsKey(tb, keys, plan, phase.table, subject) })
		}
	}
}

// blocksAtTheSeededCut runs statement, blockIndexAtTheCutStatement bound under a cut after the
// seed, and answers the blocks it read, each with its text, in block id order. It fails t unless
// they are the seeded document's list and every item its last version kept.
func blocksAtTheSeededCut(t *testing.T, database *store.Store, statement explaintest.Statement) string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), statement.SQL, statement.Args...)
	if err != nil {
		t.Fatalf("read the seeded document's blocks at the cut: %v", err)
	}
	defer rows.Close()
	var blocks []string
	for rows.Next() {
		var id, body string
		if err := rows.Scan(&id, &body); err != nil {
			t.Fatalf("read a block of the seeded document at the cut: %v", err)
		}
		blocks = append(blocks, fmt.Sprintf("%s: %q", id, body))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the seeded document's blocks at the cut: %v", err)
	}
	kept := 1
	for n := 1; n <= refstest.SeededItems; n++ {
		if !refstest.SeededDeleted(n) {
			kept++
		}
	}
	if len(blocks) != kept {
		t.Fatalf("the seeded document reads %d blocks at the cut, want its list and the %d items its last version kept", len(blocks), kept-1)
	}
	slices.Sort(blocks)
	return strings.Join(blocks, "\n")
}

// coveredBlockOfTheSeededHit runs statement, the meaning statement of a search of the present for
// blockHistoryWord, and answers the covered block of its one hit that carries a window: the second
// `block_id` of the page's columns, the lateral's own, after the block a hit's row itself names.
// The seeded document is a keyword hit for the word, so its own window is its meaning row
// (searchOwnWindowLegs). It fails t unless that block is the second block the seeded window
// covers, whose text alone holds the word.
func coveredBlockOfTheSeededHit(t *testing.T, database *store.Store, statement explaintest.Statement) string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), statement.SQL, statement.Args...)
	if err != nil {
		t.Fatalf("run the meaning search over the seeded window: %v", err)
	}
	defer rows.Close()
	column := -1
	for index, field := range rows.FieldDescriptions() {
		if field.Name == "block_id" {
			column = index
		}
	}
	if column < 0 {
		t.Fatalf("the meaning search answers no block_id column")
	}
	var covered []string
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			t.Fatalf("read a hit of the meaning search: %v", err)
		}
		if block, held := values[column].(string); held {
			covered = append(covered, block)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("run the meaning search over the seeded window: %v", err)
	}
	if len(covered) != 1 || covered[0] != blockHistoryCovered[1] {
		t.Fatalf("the meaning search for %q picked the covered blocks %q, want %q alone, the block of the seeded window whose text holds it",
			blockHistoryWord, covered, blockHistoryCovered[1])
	}
	return covered[0]
}

// seedBlockHistoryReading places one seeded item as a reading of an issue's ask, so the entries
// statement reaches its history subquery rather than comparing two empty answers.
func seedBlockHistoryReading(t *testing.T, database *store.Store, document refstest.SeededDocument) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin placing a reading of the seeded history: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `
		insert into issues (key, project_key, number, title, status, created_by, rank)
		values ('BHP-1', 'BHP', 1, 'Read the seeded history', 'todo', '{"kind":"user","id":"alice"}', 'U')
	`); err != nil {
		t.Fatalf("seed the reading's issue: %v", err)
	}
	var ask string
	var at time.Time
	if err := tx.QueryRow(ctx, `
		insert into asks (issue_key, author, question)
		values ('BHP-1', '{"kind":"user","id":"alice"}', 'Which item?')
		returning id::text, created_at
	`).Scan(&ask, &at); err != nil {
		t.Fatalf("seed the reading's ask: %v", err)
	}
	block := refstest.SeededItem(3)
	reading := document.RefKey + "#" + block
	who := model.Actor{Kind: "user", ID: "alice"}
	if err := graphstore.Write(ctx, tx, []graphstore.Node{
		{Kind: graphstore.KindAsk, ID: ask, Supertag: graphstore.KindAsk, Visibility: graphstore.VisibilityProject,
			State: graphstore.StateLive, Project: "BHP", MadeAt: at, MadeBy: who, SourceEvent: graphstore.NoEvent},
		{Kind: refs.BlockNodeKind, ID: reading, Supertag: refs.ReadingSupertag, Visibility: graphstore.VisibilityProject,
			State: graphstore.StateLive, Project: "BHP", MadeAt: at, MadeBy: who, SourceEvent: graphstore.NoEvent},
	}, []graphstore.Tuple{
		{FromKind: refs.BlockNodeKind, FromID: reading, Kind: graphstore.TuplePartOf,
			ToKind: graphstore.KindAsk, ToID: ask, At: at, Who: who, SourceEvent: graphstore.NoEvent, Asserted: true},
	}); err != nil {
		t.Fatalf("state the seeded reading's node and parent: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt,
		                            changed_version, changed_at, node_kind, node_address)
		values ($1::uuid, $2, $3, 'reading', 'sha', 'excerpt', $4, $5, $6, $3)
	`, document.ID, block, reading, refstest.SeededVersions, at, refs.BlockNodeKind); err != nil {
		t.Fatalf("seed the reading's indexed block: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the seeded reading: %v", err)
	}
}

// readingOfTheSeededEntry runs the entries statement and requires the one reading's latest text.
func readingOfTheSeededEntry(t *testing.T, database *store.Store, statement explaintest.Statement) string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), statement.SQL, statement.Args...)
	if err != nil {
		t.Fatalf("read the seeded entry's reading: %v", err)
	}
	defer rows.Close()
	var readings []struct {
		BlockID string  `json:"block_id"`
		Text    *string `json:"text"`
	}
	entries := 0
	for rows.Next() {
		entries++
		values, err := rows.Values()
		if err != nil {
			t.Fatalf("read the seeded entry: %v", err)
		}
		body, err := json.Marshal(values[len(values)-1])
		if err != nil {
			t.Fatalf("write the seeded entry's readings: %v", err)
		}
		if err := json.Unmarshal(body, &readings); err != nil {
			t.Fatalf("decode the seeded entry's readings: %v", err)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the seeded entry's reading: %v", err)
	}
	want := "Item 3 of history-001, as version 6 écrit it."
	if entries != 1 || len(readings) != 1 || readings[0].BlockID != refstest.SeededItem(3) ||
		readings[0].Text == nil || *readings[0].Text != want {
		t.Fatalf("%d seeded entries answer the readings %+v, want one reading of item 3 with text %q", entries, readings, want)
	}
	return *readings[0].Text
}
