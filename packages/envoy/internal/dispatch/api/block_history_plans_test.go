package api

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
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
// alone: the item's own number.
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

// TestEachBlockHistoryStatementReadsThroughItsKeys is refs' test of the same name for the two
// statements of this package that read document_block_history: blockIndexAtTheCutStatement, as
// versionAtTheCut sends it, bound under a cut (asof.Bind), and the lateral by which a search picks
// the covered block of a hit's window that matched (searchPageAndTailReading), in the keyword
// statement and the meaning statement a search of every kind and every project runs. Each is
// planned under each plan a prepared statement is held to and the planner's own settings, over
// refstest's seeded history, before the contract migrations, where its plan reads
// document_block_texts through its primary key, and after them (refstest.ApplyContract), where it
// reads document_block_spans through its own (refstest.RequireReadThroughItsKey).
//
// Each statement but the keyword one also runs over rows of that history and answers the same in
// both phases: the blocks of a seeded document at the cut, and the covered block of a meaning
// hit, a window of that document whose second block alone holds the word asked for, so the block
// picked is the one its text decides. A keyword hit carries no window, so the keyword statement's
// lateral reads no row, and its plan alone is held.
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
	var now time.Time
	if err := database.Pool.QueryRow(ctx, `select now()`).Scan(&now); err != nil {
		t.Fatalf("read the database's time for the cut: %v", err)
	}
	atTheCut, err := asof.Bind(blockIndexAtTheCutStatement, asof.CutAt(now))
	if err != nil {
		t.Fatalf("bind blockIndexAtTheCutStatement under a cut: %v", err)
	}
	search := searchParameters{text: blockHistoryWord, limit: searchDefaultLimit}
	statements := []blockHistoryStatement{
		{"blockIndexAtTheCutStatement", explaintest.Statement{SQL: atTheCut, Args: []any{document.ID}}, blocksAtTheSeededCut},
		{"searchQuery's covered block", explaintest.Statement{SQL: searchQuery, Args: searchQueryArguments(search)}, nil},
		{"searchQueryMeaning's covered block", explaintest.Statement{
			SQL: searchQueryMeaning, Args: searchMeaningQueryArguments(search, queryVector(), blockHistoryPlanModel),
		}, coveredBlockOfTheSeededHit},
	}
	keys := explaintest.NewIndexKeys(database.Pool)
	control := explaintest.Statement{SQL: `select count(*) from document_block_history where text like '%écrit%'`}
	answers := map[string]string{}
	for _, phase := range []struct{ name, table string }{
		{"before the contract migrations", refstest.BlockTextsTable},
		{"after the contract migrations", refstest.BlockSpansTable},
	} {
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

// coveredBlockOfTheSeededHit runs statement, a meaning search for blockHistoryWord, and answers
// the covered block of its one hit that carries a window: the second `block_id` of the page's
// columns, the lateral's own, after the block a hit's row itself names. It fails t unless that is
// the second block the seeded window covers, whose text alone holds the word.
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
