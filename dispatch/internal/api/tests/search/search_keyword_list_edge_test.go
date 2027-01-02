//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/search"
	"github.com/cybermonklabs/legion/dispatch/internal/api/search/searchkit"
	"github.com/cybermonklabs/legion/dispatch/internal/duty"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/testkit/testpg/testdb"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

const (
	edgeWords   = 71
	edgeWritten = 40
	edgeSaved   = 10
)

type edgeRows struct{ aurora, count int }

func edgeComments(project string, rows []edgeRows, from time.Time, draw *rand.Rand) []keywordRow {
	var comments []keywordRow
	for _, group := range rows {
		for range group.count {
			comments = append(comments, keywordRow{kind: "comment", project: project, text: keywordText(group.aurora, 1, edgeWords-group.aurora-1, draw),
				at: from.Add(time.Duration(draw.IntN(5)) * time.Hour)})
		}
	}
	return comments
}

func saveComments(t *testing.T, database *store.Store, rows []keywordRow) {
	t.Helper()
	var projects, texts []string
	var at []time.Time
	for _, row := range rows {
		projects, texts, at = append(projects, row.project), append(texts, row.text), append(at, row.at)
	}
	apitest.SeedExec(t, database, "comments saved last", `insert into comments (issue_key, author, body, created_at)
		select s.project || '-1', '{"kind":"user","id":"alice"}', s.text, s.at from unnest($1::text[], $2::text[], $3::timestamptz[]) s(project, text, at)`, projects, texts, at)
	apitest.DrainSearchItems(t, context.Background(), database)
}

// Ten comments are saved last whose exact score is that of the rows at the cut and which are newer,
// so they stand before those rows. In an index's memory pg_textsearch scores them by their exact
// length, too low for the scan to find them. Then the worker writes the indexes out, with rows that
// the reader may not read among the saved ones, and the answer stays.
//
// Negative control: a read that takes no candidate from search_items_unwritten loses the saved rows.
func TestARowSavedLastStandsInTheKeywordListBeforeTheIndexIsWrittenOut(t *testing.T) {
	t.Parallel()
	draw := rand.New(rand.NewPCG(71, 65))
	rows := edgeComments("HOME", []edgeRows{{7, contracts.SearchKindDepth - edgeSaved}, {6, edgeWritten}, {5, searchkit.SearchKeywordListRows - contracts.SearchKindDepth - edgeWritten - edgeSaved}, {4, edgeWritten}, {2, 60}}, keywordRowsEpoch, draw)
	database := newKeywordListWorld(t, rows, "HOME", "PRIV")
	saved := edgeComments("HOME", []edgeRows{{6, edgeSaved}, {4, edgeSaved}}, keywordRowsEpoch.Add(24*time.Hour), draw)
	saveComments(t, database, saved)
	reader := searchkit.SearchParametersFieldsForTest{Viewer: readerOf("HOME"), Project: "HOME"}
	wide := reader
	wide.WideRows = 1
	searches := []keywordListSearch{
		{name: "every kind, wide", fields: wide, path: pathOneWide},
		{name: "every kind, narrow", fields: reader, path: pathOneNarrow},
		{name: "comments, wide", fields: wide, kinds: []string{"comment"}, path: pathOneWide},
		{name: "comments, narrow", fields: reader, kinds: []string{"comment"}, path: pathOneNarrow},
	}
	texts := []string{"aurora", "aurora tidewater", "aurora tidewater sentinel"}
	lists := func(state string) map[string][]string {
		found := map[string][]string{}
		for _, search := range searches {
			for _, text := range texts {
				search.fields.Text = text
				inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
					engine, err := searchkit.ReadSearchEngine(ctx, tx, text)
					if err != nil {
						t.Fatal(err)
					}
					best := bestItems(scoredItems(t, ctx, tx, engine, []string{"HOME"}), search.kinds, search.path == pathOneNarrow)
					list := bm25BodyList(readKeywordList(t, ctx, tx, search.parameters(t, oneList)))
					requireSameList(t, search.name+", "+text+", "+state, list, itemNames(best))
					found[search.name+", "+text] = list
				})
			}
		}
		return found
	}
	before := lists("while the index holds the last rows in its memory")
	apitest.SeedExec(t, database, "rows of PRIV", `insert into comments (issue_key, author, body)
		select 'PRIV-1', '{"kind":"user","id":"alice"}', 'Concealed aurora entry ' || n from generate_series(1, 20) n`)
	apitest.DrainSearchItems(t, context.Background(), database)
	spillSearchIndexes(t, database)
	for name, list := range lists("after hidden rows and a write-out") {
		if !slices.Equal(list, before[name]) {
			t.Errorf("%s: hidden rows and a write-out change the list", name)
		}
	}
}

// TestARowSavedLastMeetsTheQuoteOfItsSearch saves comments behind the last write-out: some hold the
// quote of the search, and shorter ones hold its words in another order, so that their scores are
// better. The list holds the first and none of the others, both where the matches of the quote are
// few and listed by themselves and where they are more than that and a scan of the kind finds them.
func TestARowSavedLastMeetsTheQuoteOfItsSearch(t *testing.T) {
	t.Parallel()
	const saved = 3
	for name, written := range map[string]int{"few matches": 10, "more matches than are listed by themselves": searchkit.SearchKeywordListMatches + 10} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			draw := rand.New(rand.NewPCG(uint64(written), 3))
			comments := func(count int, words string, filler int) []keywordRow {
				rows := make([]keywordRow, count)
				for at := range rows {
					rows[at] = keywordRow{kind: "comment", project: "HOME", text: words + " " + keywordFiller(filler, draw), at: keywordRowsEpoch.Add(time.Duration(at) * time.Minute)}
				}
				return rows
			}
			database := newKeywordListWorld(t, slices.Concat(comments(written, "aurora tidewater", 40), comments(written, "tidewater aurora", 10)), "HOME")
			apitest.DrainSearchItems(t, t.Context(), database)
			spillSearchIndexes(t, database)
			saveComments(t, database, slices.Concat(comments(saved, "aurora tidewater", 20), comments(saved, "tidewater aurora", 5)))
			const quoted = `"aurora tidewater"`
			parameters := keywordListSearch{fields: searchkit.SearchParametersFieldsForTest{Viewer: readerOf("HOME"), Project: "HOME", Text: quoted}}.parameters(t, oneList)
			inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
				engine, err := searchkit.ReadSearchEngine(ctx, tx, quoted)
				if err != nil {
					t.Fatal(err)
				}
				matching := scoredItems(t, ctx, tx, engine, []string{"HOME"})
				want := itemNames(bestItems(matching, nil, true))
				var noted, listed int
				if err := tx.QueryRow(ctx, `select count(*), count(*) filter (where kind || ' ' || id = any($1)) from search_items_unwritten`, want).Scan(&noted, &listed); err != nil ||
					noted != 2*saved || listed != saved || len(matching) != written+saved {
					t.Fatalf("%d rows hold the quote, and %d of %d noted rows stand in the list (%v), want %d, and %d of %d", len(matching), listed, noted, err, written+saved, saved, 2*saved)
				}
				requireSameList(t, name, bm25BodyList(readKeywordList(t, ctx, tx, parameters)), want)
			})
		})
	}
}

// TestAKindsScanListsNoRowThatMissesTheConditionOfItsSearch writes more comments and documents that
// meet the condition of a search than are listed by themselves, so a scan of the kind finds them. The
// rows that hold the words of the search and miss its condition have the better scores, and are more
// than a kind may list. With the index of the words missing no row is looked up beforehand, and the
// test of the scan is the only one.
func TestAKindsScanListsNoRowThatMissesTheConditionOfItsSearch(t *testing.T) {
	t.Parallel()
	const meeting, missing = searchkit.SearchKeywordListMatches + 10, contracts.SearchKindDepth + 10
	kinds, draw := []string{"comment", "document"}, rand.New(rand.NewPCG(130, 110))
	var rows []keywordRow
	for _, kind := range kinds {
		for at := range meeting + missing {
			text := "aurora tidewater " + keywordFiller(40, draw)
			if at >= meeting {
				text = "tidewater aurora ferry " + keywordFiller(5, draw)
			}
			rows = append(rows, keywordRow{kind: kind, project: "HOME", text: text, at: keywordRowsEpoch.Add(time.Duration(at) * time.Minute)})
		}
	}
	database := newKeywordListWorld(t, rows, "HOME")
	best := func(ctx context.Context, tx pgx.Tx, text string) (all, best []string) {
		engine, err := searchkit.ReadSearchEngine(ctx, tx, text)
		if err != nil {
			t.Fatal(err)
		}
		items := scoredItems(t, ctx, tx, engine, []string{"HOME"})
		return itemNames(items), itemNames(bestItems(items, nil, true))
	}
	for _, text := range []string{`"aurora tidewater"`, "aurora tidewater -ferry"} {
		for name, without := range map[string]store.SearchIndexSet{"with every index": 0, "without the index of the words": missingSearchIndex(t, searchkit.SearchBM25CountIndexForTest)} {
			inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
				matches, want := best(ctx, tx, text)
				_, first := best(ctx, tx, keywordListQuery)
				if len(matches) != len(kinds)*meeting || slices.ContainsFunc(first, func(item string) bool { return slices.Contains(matches, item) }) {
					t.Fatalf("%d rows meet %s, want %d, and none of them among the best rows for its words alone", len(matches), text, len(kinds)*meeting)
				}
				search := keywordListSearch{fields: searchkit.SearchParametersFieldsForTest{Viewer: readerOf("HOME"), Project: "HOME", Text: text, MissingIndexes: without}}
				requireSameList(t, text+", "+name, bm25BodyList(readKeywordList(t, ctx, tx, search.parameters(t, oneList))), want)
			})
		}
	}
}

// TestABareRunIDLeadsWithEveryHolderOnTheOneList writes the number into more messages than the one
// keyword list takes. Each message of the list stands above a row that only its meaning finds, and the
// total counts the messages past the list too.
func TestABareRunIDLeadsWithEveryHolderOnTheOneList(t *testing.T) {
	t.Parallel()
	const past = 7
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{searchedRunID: apitest.QueryVector()}}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder, SearchOneKeywordList: true}})
	host := apitest.CreateInteractionIssue(t, handler, "DEPTH", "Harbour logbook", "Daily entries.").Key
	holders := seedSearchMessages(t, database, host, searchkit.SearchKeywordListRows+past)
	apitest.SeedExec(t, database, "the number in every message", `update messages set body = $2 where id::text = any($1::text[])`, holders, "Run "+searchedRunID+" passed.")
	near := searchIssueMessage(t, handler, host, "alice", "The quay is quiet.")
	apitest.EmbedWindowsAs(t, database, embedder, "message_block", "message/"+near, apitest.AngledVector(0.99, 2))
	apitest.ProcessAllPending(t, database, embedder)
	w := runIDWorld{handler: handler}
	for keywordsOnly, byMeaning := range map[string][]string{"false": {near}, "true": nil} {
		t.Run("keywords_only="+keywordsOnly, func(t *testing.T) {
			total, reachable := len(holders)+len(byMeaning), searchkit.SearchKeywordListRows+len(byMeaning)
			var ids []string
			for len(ids) < reachable {
				answer := w.search(t, url.Values{"q": {searchedRunID}, "keywords_only": {keywordsOnly}, "limit": {"50"}, "offset": {strconv.Itoa(len(ids))}})
				if answer.Total != total || answer.Reachable != reachable || answer.TotalCapped || len(answer.Results) == 0 {
					t.Fatalf("offset %d: total=%d reachable=%d total_capped=%t with %d results, want %d, %d, false and results",
						len(ids), answer.Total, answer.Reachable, answer.TotalCapped, len(answer.Results), total, reachable)
				}
				for _, result := range answer.Results {
					ids = append(ids, result.ID)
				}
			}
			if after := ids[searchkit.SearchKeywordListRows:]; !slices.Equal(after, byMeaning) {
				t.Errorf("results after the list = %q, want %q", after, byMeaning)
			}
			held := slices.Clone(ids[:searchkit.SearchKeywordListRows])
			slices.Sort(held)
			if len(slices.Compact(held)) != searchkit.SearchKeywordListRows || slices.ContainsFunc(held, func(id string) bool { return !slices.Contains(holders, id) }) {
				t.Errorf("the first %d results are not as many messages that hold the number", searchkit.SearchKeywordListRows)
			}
		})
	}
}

// TestAnUpdateIsNotedOnlyWhereItGivesAnIndexAnEntry changes comments that stand in written segments.
// A change of a key column on a page with room leaves every index as it is, and no row is noted. On a
// full page the rows move and get new entries, and so do rows with a new text: each of them is noted,
// also while the server counts no updates. In every case the list is right before and after the
// write-out.
//
// Negative control: a trigger that notes the updates which stay on their page, and passes over the others.
func TestAnUpdateIsNotedOnlyWhereItGivesAnIndexAnEntry(t *testing.T) {
	t.Parallel()
	const (
		changed   = 5
		chosen    = ` where kind = 'comment' and id = any($1::text[])`
		key       = `update search_items set subject_project = subject_project` + chosen
		text      = `update search_items set text = 'aurora ' || text, search = search_vector('', search_text('aurora ' || text))` + chosen
		countsOff = `set local track_counts = off`
	)
	for _, row := range []struct {
		name       string
		fill       int
		statements []string
		notes      int
	}{
		{"a key column on pages with room", 40, []string{key}, 0},
		{"a key column on full pages", 100, []string{key}, changed},
		{"the text on pages with room", 40, []string{text}, changed},
		{"a key column on full pages, uncounted", 100, []string{countsOff, key}, changed},
		{"a counted key column, then the text uncounted", 40, []string{key, countsOff, text}, changed},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			draw := rand.New(rand.NewPCG(uint64(row.fill), 71))
			database := newKeywordListWorld(t, edgeComments("HOME", []edgeRows{{7, 120}, {6, 80}, {5, 80}, {4, 80}, {2, 60}}, keywordRowsEpoch, draw), "HOME")
			apitest.DrainSearchItems(t, t.Context(), database)
			for _, statement := range []string{fmt.Sprintf(`alter table search_items set (fillfactor = %d)`, row.fill), `vacuum (full, analyze) search_items`} {
				if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
					t.Fatal(err)
				}
			}
			spillSearchIndexes(t, database)
			var superuser bool
			var ids []string
			if err := database.Pool.QueryRow(t.Context(), `select (select rolsuper from pg_roles where rolname = current_user),
				(select array_agg(id) from (select id from search_items where kind = 'comment' order by ctid limit $1) first)`, changed).Scan(&superuser, &ids); err != nil {
				t.Fatal(err)
			}
			if slices.Contains(row.statements, countsOff) && !superuser {
				testdb.SkipOutsideCI(t, "the test's login is no superuser, and only a superuser may turn track_counts off")
			}
			if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
				for _, statement := range row.statements {
					var arguments []any
					if statement != countsOff {
						arguments = []any{ids}
					}
					if _, err := tx.Exec(t.Context(), statement, arguments...); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			var notes int
			if err := database.Pool.QueryRow(t.Context(), `select count(*) from search_items_unwritten where id = any($1::text[])`, ids).Scan(&notes); err != nil || notes != row.notes {
				t.Errorf("%d of the %d changed rows are noted (%v), want %d", notes, changed, err, row.notes)
			}
			requireBestRows := func(state string) {
				t.Helper()
				for _, wide := range []int{1, 0} {
					list, best := listBesideTheBest(t, database, wide)
					requireSameList(t, fmt.Sprintf("%s, wide from %d rows on", state, wide), list, best)
				}
			}
			requireBestRows("before the write-out")
			spillSearchIndexes(t, database)
			requireBestRows("after the write-out")
		})
	}
}

func listBesideTheBest(t *testing.T, database *store.Store, wide int) (list, best []string) {
	t.Helper()
	search := keywordListSearch{fields: searchkit.SearchParametersFieldsForTest{Viewer: readerOf("HOME"), Project: "HOME", Text: "aurora", WideRows: wide}}
	inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
		engine, err := searchkit.ReadSearchEngine(ctx, tx, "aurora")
		if err != nil {
			t.Fatal(err)
		}
		list = bm25BodyList(readKeywordList(t, ctx, tx, search.parameters(t, oneList)))
		best = itemNames(bestItems(scoredItems(t, ctx, tx, engine, []string{"HOME"}), nil, wide == 0))
	})
	return list, best
}

func requireListRight(t *testing.T, database *store.Store, when string, right bool) {
	t.Helper()
	for _, wide := range []int{1, 0} {
		if list, best := listBesideTheBest(t, database, wide); slices.Equal(list, best) != right {
			t.Errorf("%s, wide from %d rows on: the keyword list is right: %t, want %t", when, wide, !right, right)
		}
	}
}

const changePlantedComments = `update search_items set planted = coalesce(planted, 0) + 1 where kind = 'comment' and id = any($1::text[])`

func plantComments(t *testing.T, database *store.Store) (ids []string) {
	t.Helper()
	for _, statement := range []string{`alter table search_items add column planted bigint`, `create index planted on search_items (planted)`} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	spillSearchIndexes(t, database)
	if err := database.Pool.QueryRow(t.Context(), `select array_agg(id) from (select id from search_items where kind = 'comment' order by ctid limit 5) first`).Scan(&ids); err != nil {
		t.Fatal(err)
	}
	return ids
}

// TestTheFirstPassOfAWorkerWritesOutTheRowsSavedBeforeTheNotes has comments in the memory of the indexes
// with no note, as the migration of the notes finds the rows that were saved before it, and no key fill has
// run. The list is wrong until the first pass of a worker with the one list, and a pass of a worker with
// the lists of each kind before it changes nothing. That holds too for a worker that starts after another
// one found the lease held and ended, and for two workers whose first passes run at once.
//
// Negative control: a migration that leaves search_items_moved where it starts keeps the list wrong.
func TestTheFirstPassOfAWorkerWritesOutTheRowsSavedBeforeTheNotes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := newKeywordListWorld(t, edgeComments("HOME", []edgeRows{{7, 120}, {6, 80}, {5, 80}, {4, 80}, {2, 60}}, keywordRowsEpoch, rand.New(rand.NewPCG(100, 71))), "HOME")
	apitest.DrainSearchItems(t, ctx, database)
	ids := plantComments(t, database)
	saveWithoutNotes := func() {
		t.Helper()
		for _, statement := range []struct {
			text string
			args []any
		}{{changePlantedComments, []any{ids}}, {`delete from search_items_unwritten`, nil}} {
			if tag, err := database.Pool.Exec(ctx, statement.text, statement.args...); err != nil || tag.RowsAffected() != int64(len(ids)) {
				t.Fatalf("%s: %d rows (%v), want %d", statement.text, tag.RowsAffected(), err, len(ids))
			}
		}
	}
	firstPass := func() (ok bool) {
		return search.SearchIndexWriteOutRunForTest(search.NewSearchIndexWriteOutForTest(clock.Real(), database, search.SearchIndexUpkeep{OneList: true}), ctx)
	}

	saveWithoutNotes()
	requireListRight(t, database, "before any pass", false)
	if !search.SearchIndexWriteOutRunForTest(search.NewSearchIndexWriteOutForTest(clock.Real(), database, search.SearchIndexUpkeep{}), ctx) {
		t.Error("the first pass of a worker with the lists of each kind failed")
	}
	requireListRight(t, database, "after the first pass of a worker with the lists of each kind", false)
	other, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Rollback(ctx)
	if took, err := duty.TryTransactionLease(ctx, other, "search-index-compaction"); err != nil || !took {
		t.Fatalf("take the lease as another process's write-out does: took %v, %v", took, err)
	}
	if !firstPass() {
		t.Error("the first pass beside another process's write-out failed")
	}
	if err := other.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	requireListRight(t, database, "after a first pass that found the lease held", false)
	if !firstPass() {
		t.Error("the first pass of the worker that started next failed")
	}
	requireListRight(t, database, "after the first pass of the worker that started next", true)

	saveWithoutNotes()
	ended := make(chan bool, 2)
	for range cap(ended) {
		go func() { ended <- firstPass() }()
	}
	for range cap(ended) {
		if !testwait.Receive(t, "a first pass beside another one", ended) {
			t.Error("a first pass beside another one failed")
		}
	}
	requireListRight(t, database, "after two first passes at once", true)
}

// TestTheRowsThatAKeyFillMovesAreWrittenOutAtTheNextPass changes five comments of written segments in
// batches of a key fill, and each change gives every index new entries. A batch leaves no note, and
// the list is wrong until the next pass of the worker. The second batch belongs to a fill of another
// table whose keys reach the items. It is still open while a pass runs, and once it commits the list
// is right with no further pass: a write-out writes the rows of an open transaction too. The third
// stops inside its statement, with its rows in the indexes and the sequence not yet moved, while a pass
// runs; the pass after it finds the sequence moved. The last is rolled back, which costs a write-out
// and nothing else. A pass before the first batch takes the move of the migration, so each later
// write-out follows from a batch.
//
// Negative control: a worker that does not look at search_items_moved leaves the list wrong.
func TestTheRowsThatAKeyFillMovesAreWrittenOutAtTheNextPass(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := newKeywordListWorld(t, edgeComments("HOME", []edgeRows{{7, 120}, {6, 80}, {5, 80}, {4, 80}, {2, 60}}, keywordRowsEpoch, rand.New(rand.NewPCG(100, 71))), "HOME")
	apitest.DrainSearchItems(t, ctx, database)
	ids := plantComments(t, database)
	const waits = 73020
	for _, statement := range []string{
		fmt.Sprintf(`create function planted() returns trigger language plpgsql as $$ begin perform pg_advisory_xact_lock_shared(%d); return null; end $$`, waits),
		`create trigger planted after update of planted on search_items for each row execute function planted()`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	var moved int64
	batch := func(filled string, meanwhile func(), end func(pgx.Tx) error) {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `select set_config('dispatch.key_fill', $1, true)`, filled); err != nil {
			t.Fatal(err)
		}
		if tag, err := tx.Exec(ctx, changePlantedComments, ids); err != nil || tag.RowsAffected() != int64(len(ids)) {
			t.Fatalf("a batch changes %d comments (%v), want %d", tag.RowsAffected(), err, len(ids))
		}
		before, notes := moved, 0
		if err := tx.QueryRow(ctx, `select last_value, (select count(*) from search_items_unwritten) from search_items_moved`).Scan(&moved, &notes); err != nil {
			t.Fatal(err)
		}
		if moved == before || notes != 0 {
			t.Errorf("a batch of the fill of %s leaves search_items_moved at %d after %d, and %d notes, want it moved on and none", filled, moved, before, notes)
		}
		meanwhile()
		if err := end(tx); err != nil {
			t.Fatal(err)
		}
	}
	sequence := func() (stands int64) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `select last_value from search_items_moved`).Scan(&stands); err != nil {
			t.Fatal(err)
		}
		return stands
	}
	worker := search.NewSearchIndexWriteOutForTest(clock.Real(), database, search.SearchIndexUpkeep{OneList: true})
	pass := func() {
		t.Helper()
		if !search.SearchIndexWriteOutRunForTest(worker, ctx) {
			t.Error("a pass of the worker failed")
		}
	}
	requireRight := func(when string, right bool) {
		t.Helper()
		requireListRight(t, database, when, right)
	}
	commit := func(tx pgx.Tx) error { return tx.Commit(ctx) }
	pass()
	moved = sequence()
	batch("search_items", func() {}, commit)
	requireRight("after a batch and no pass", false)
	pass()
	requireRight("after the next pass", true)
	batch("issues", pass, commit)
	requireRight("after a pass that ran before the batch's commit", true)

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock($1)`, waits); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() {
		ended <- pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `set local dispatch.key_fill = 'search_items'`)
			if err == nil {
				_, err = tx.Exec(ctx, changePlantedComments, ids)
			}
			return err
		})
	}()
	apitest.AwaitLockWaiters(t, database, 1)
	if stands := sequence(); stands != moved {
		t.Errorf("inside the batch's statement search_items_moved stands at %d, want %d as before it", stands, moved)
	}
	pass()
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the batch to end", ended); err != nil {
		t.Fatal(err)
	}
	pass()
	requireRight("after a pass inside the batch's statement and one after it", true)

	batch("search_items", func() {}, func(tx pgx.Tx) error { return tx.Rollback(ctx) })
	pass()
	requireRight("after a batch that was rolled back", true)
}

// A word that stands in the title of an issue or a document alone, and in no text, finds that title,
// on every way of the one keyword list and also where each kind is read from the shared index. The
// keyword list stays empty, and a reader who may not read the title's project does not find it.
//
// Negative control: title scans that ask for a word of the search in the text find nothing.
func TestAWordOfATitleAloneFindsItBesideTheOneKeywordList(t *testing.T) {
	t.Parallel()
	database := newKeywordListWorld(t, []keywordRow{
		{kind: "comment", project: "HOME", text: "aurora harbor", at: keywordRowsEpoch},
		{kind: "document", project: "HOME", text: "aurora harbor", at: keywordRowsEpoch},
	}, "HOME", "SIDE")
	apitest.SeedExec(t, database, "names whose word no text holds", `update search_items set name = 'quillon ledger' where kind in ('issue', 'document')`)
	spillSearchIndexes(t, database)
	var own store.SearchIndexSet
	for _, kind := range keywordListKinds {
		own |= missingSearchIndex(t, searchkit.SearchBM25KindIndexForTest(kind))
	}
	titles := func(project string) (names []string) {
		rows, err := database.Pool.Query(t.Context(), `select kind || ' ' || id from search_items where project_key = $1 and name = 'quillon ledger' order by 1`, project)
		if err == nil {
			names, err = pgx.CollectRows(rows, pgx.RowTo[string])
		}
		if err != nil {
			t.Fatal(err)
		}
		return names
	}
	want := titles("HOME")
	if len(want) < 2 || len(titles("SIDE")) == 0 {
		t.Fatalf("the titles are %v and %v, want an issue and a document in HOME and an issue in SIDE", want, titles("SIDE"))
	}
	for name, fields := range map[string]searchkit.SearchParametersFieldsForTest{
		"wide":                            {WideRows: 1},
		"narrow":                          {},
		"each kind from the shared index": {MissingIndexes: own},
		"an author":                       {Author: "alice"},
	} {
		fields.Text, fields.Viewer = "quillon", readerOf("HOME")
		inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
			read := readKeywordList(t, ctx, tx, keywordListSearch{fields: fields}.parameters(t, oneList))
			var titled []string
			for at, id := range searchkit.SearchBM25ReadIdsForTest(&read) {
				if searchkit.SearchBM25ReadListsForTest(&read)[at] == searchkit.SearchListTitleForTest {
					titled = append(titled, searchkit.SearchBM25ReadKindsForTest(&read)[at]+" "+id)
				}
			}
			slices.Sort(titled)
			if !slices.Equal(titled, want) || len(bm25BodyList(read)) != 0 {
				t.Errorf("%s: the title list holds %v and the keyword list %v, want %v and no row", name, titled, bm25BodyList(read), want)
			}
		})
	}
}

func seedTitlePairs(t *testing.T, database *store.Store, project string, day int) {
	t.Helper()
	apitest.SeedExec(t, database, "issues that differ in their title", `
		insert into issues (key, project_key, number, title, created_by, rank, created_at, updated_at)
		select $1 || '-' || 1000 + n, $1, 1000 + n, 'Lantern ' || word, '{"kind":"user","id":"alice"}', 'L' || n, $2::timestamptz + n * interval '1 day', $2::timestamptz + n * interval '1 day'
		  from unnest(array['sextant', 'compass']) with ordinality s(word, n)`, project, keywordRowsEpoch.AddDate(0, 0, day))
	apitest.SeedExec(t, database, "documents that differ in their name", `
		with made as (
			insert into artifacts (project_key, issue_key, slug, name, kind, created_by, created_at)
			select $1, $1 || '-' || 1001 + (n - 1) % 2, slug, 'Lantern' || gap || word, 'doc', '{"kind":"user","id":"alice"}', $2::timestamptz + n * interval '1 day'
			  from unnest(array['sextant', 'compass', 'sextant', 'compass', 'sextant', 'compass'], array[' ', ' ', E'\n', E'\n', E' guide\n', E' guide\n'],
			              array['doc-1', 'doc-1', 'doc-2', 'doc-2', 'guide', 'guide']) with ordinality s(word, gap, slug, n)
			returning id)
		insert into artifact_versions (artifact_id, number, markdown, authors) select id, 1, 'The lantern stands in the harbour.', '[]' from made`, project, keywordRowsEpoch.AddDate(0, 0, day))
	apitest.SeedExec(t, database, "comments that hold the common word", `
		insert into comments (issue_key, author, body, created_at)
		select $1 || '-1', '{"kind":"user","id":"alice"}', 'A compass beside chart ' || n, $2::timestamptz from generate_series(1, 60) n`, project, keywordRowsEpoch)
	apitest.DrainSearchItems(t, t.Context(), database)
	apitest.SeedExec(t, database, "the documents' times", `update search_items s set written_at = a.created_at from artifacts a where s.kind = 'document' and s.id = a.id::text`)
}

// TestRowsThatDifferInTheirTitleAloneTakeTheirOwnScores writes pairs of one text whose titles differ
// in one word. Each of the two words stands once in the index of the kind for each pair, so a pair has
// one score there; over all kinds one of the words is rare and the other stands in many comments, so the
// pair has two scores in the list. The row with the common word is the newer one: it comes first where
// the list gives both rows one score. The names of two pairs of documents hold a line break, and in one of
// them the first line of the name ends in the document's slug, as the whole head of its text does.
func TestRowsThatDifferInTheirTitleAloneTakeTheirOwnScores(t *testing.T) {
	t.Parallel()
	database := newKeywordListWorld(t, nil, "HOME")
	seedTitlePairs(t, database, "HOME", 0)
	spillSearchIndexes(t, database)
	for kind, pairs := range map[string]int{"issue": 1, "document": 3} {
		search := keywordListSearch{fields: searchkit.SearchParametersFieldsForTest{Viewer: readerOf("HOME"), Project: "HOME", Text: "lantern sextant compass"}, kinds: []string{kind}}
		inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
			engine, err := searchkit.ReadSearchEngine(ctx, tx, search.fields.Text)
			if err != nil {
				t.Fatal(err)
			}
			items := scoredItems(t, ctx, tx, engine, []string{"HOME"})
			best := bestItems(items, search.kinds, true)
			if len(best) != 2*pairs {
				t.Fatalf("%d rows of kind %s hold a word of the search, want %d", len(best), kind, 2*pairs)
			}
			for at := range pairs {
				rare, common := best[at], best[pairs+at]
				if rare.ownExact != common.ownExact || rare.exact >= common.exact || !rare.written.Before(common.written) {
					t.Fatalf("the rows %+v and %+v of kind %s, want one score in the kind's index, two over all kinds and the lower one on the newer row", rare, common, kind)
				}
			}
			requireSameList(t, kind+"s", bm25BodyList(readKeywordList(t, ctx, tx, search.parameters(t, oneList))), itemNames(best))
		})
	}
}

// TestHiddenDocumentsOfOneScoreChangeNothingWhereEachIsScoredByItself reads the pairs of titles again
// after another project, which the reader may not read, got the same ones, each newer. Each hidden
// document has the score of a readable one in the index of the kind. The text of the last pair does
// not tell where its head ends, so each of those is scored by itself. The order stays the same while
// the hidden rows are noted and after the write-out. A reader of both projects who searches in the
// first one gets no other order than before either.
func TestHiddenDocumentsOfOneScoreChangeNothingWhereEachIsScoredByItself(t *testing.T) {
	t.Parallel()
	database := newKeywordListWorld(t, nil, "HOME", "PRIV")
	seedTitlePairs(t, database, "HOME", 0)
	spillSearchIndexes(t, database)
	var searches []keywordListSearch
	for _, reader := range [][]string{{"HOME"}, {"HOME", "PRIV"}} {
		for name, wideRows := range map[string]int{"narrow": 0, "wide": 1} {
			for _, kinds := range [][]string{nil, {"document"}} {
				searches = append(searches, keywordListSearch{name: fmt.Sprintf("%s, kinds %v, a reader of %v", name, kinds, reader), kinds: kinds,
					fields: searchkit.SearchParametersFieldsForTest{Viewer: readerOf(reader...), Project: "HOME", Text: "lantern sextant compass", WideRows: wideRows}})
			}
		}
	}
	documents := func(project string) (rows []scoredItem) {
		inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
			engine, err := searchkit.ReadSearchEngine(ctx, tx, "lantern sextant compass")
			if err != nil {
				t.Fatal(err)
			}
			rows = bestItems(scoredItems(t, ctx, tx, engine, []string{project}), []string{"document"}, true)
		})
		return rows
	}
	first := readLists(t, database, searches, oneList)
	for at, search := range searches {
		if search.kinds != nil {
			requireSameList(t, search.name+", before the hidden rows", first[at], itemNames(documents("HOME")))
		}
	}
	seedTitlePairs(t, database, "PRIV", 10)
	readable := documents("HOME")
	for _, hidden := range documents("PRIV") {
		if !slices.ContainsFunc(readable, func(item scoredItem) bool {
			return item.ownExact == hidden.ownExact && item.written.Before(hidden.written)
		}) {
			t.Errorf("the hidden document %+v has the score of no older readable one, so it stands in no tie", hidden)
		}
	}
	for _, moment := range []string{"while the hidden rows are noted", "after the write-out"} {
		for at, list := range readLists(t, database, searches, oneList) {
			requireSameList(t, searches[at].name+", "+moment, list, first[at])
		}
		spillSearchIndexes(t, database)
	}
}

// TestTheHeadCutOutOfADocumentsTextIsTheOneThatItsWriterPutIn compares what the read takes for the
// name and slug of a document with those that the worker wrote before its body. It cuts none where
// more than one line of the text ends in the slug.
func TestTheHeadCutOutOfADocumentsTextIsTheOneThatItsWriterPutIn(t *testing.T) {
	t.Parallel()
	database := newKeywordListWorld(t, nil, "HOME")
	for _, document := range []struct {
		what, title, slug, body string
		cut                     bool
	}{
		{"a title of one line", "Lantern", "harbour", "The lantern stands.", true},
		{"a line break in the title", "Lantern\nsextant", "mizzen", "The lantern stands.", true},
		{"the slug in the title", "The guide of the lantern", "guide", "The lantern stands.", true},
		{"the slug at the end of the title", "The lantern handbook", "handbook", "The lantern stands.", true},
		{"the slug before the line break of the title", "Lantern atlas\nsextant", "atlas", "The lantern stands.", false},
		{"a body whose first line is the slug", "Lantern", "sextant", "sextant\nThe lantern stands.", true},
		{"a body whose first line ends in the slug", "Lantern", "compass", "Beside the compass\nThe lantern stands.", false},
		{"an empty body", "Lantern", "ledger", "", true},
		{"an empty body and a line break in the title", "Lantern\nsextant", "almanac", "", true},
	} {
		apitest.SeedExec(t, database, document.what, `
			with made as (insert into artifacts (project_key, slug, name, kind, created_by) values ('HOME', $1, $2, 'doc', '{"kind":"user","id":"alice"}') returning id)
			insert into artifact_versions (artifact_id, number, markdown, authors) select id, 1, $3, '[]' from made`, document.slug, document.title, document.body)
		apitest.DrainSearchItems(t, t.Context(), database)
		var text, written string
		var cut *string
		if err := database.Pool.QueryRow(t.Context(), `
			select s.text, search_text(a.name) || ' ' || search_text(a.slug), `+store.SearchDocumentHeadIn("s.text", "s.node_id")+`
			  from search_items s join artifacts a on a.id::text = s.id where s.kind = 'document' and a.slug = $1`, document.slug).Scan(&text, &written, &cut); err != nil {
			t.Fatalf("%s: %v", document.what, err)
		}
		switch {
		case !strings.HasPrefix(text, written+"\n"):
			t.Errorf("%s: the text %q does not begin with the name and slug %q", document.what, text, written)
		case cut == nil && document.cut:
			t.Errorf("%s: no head is cut out of %q, want %q", document.what, text, written)
		case cut != nil && (!document.cut || *cut != written):
			t.Errorf("%s: the head %q is cut out of %q, want one: %t, and then %q", document.what, *cut, text, document.cut, written)
		}
	}
}
