//go:build testhooks

package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/internal/pgmigrate"
	"github.com/cybermonklabs/legion/internal/testkit/logtest"
)

const wordIndex = "search_items_search"

const earlierWordIndex = `create index search_items_search on search_items using gin (search) with (fastupdate = off)`

const (
	wordIndexProject   = "SWAP"
	wordIndexWord      = "zymurgy"
	wordIndexRows      = 30
	wordIndexOtherRows = 15
)

const wordIndexCappedCount = `select count(*) from (select 1 from search_items s
   where (($1::text = '' or s.project_key = $1::text)) is true
     and numnode(plainto_tsquery('english', $2::text)) > 0 and s.search @@ plainto_tsquery('english', $2::text)
   limit 1001) matched`

var productionSearchIndexes = []string{
	`CREATE INDEX search_items_kind_written_at ON public.search_items USING btree (kind, written_at DESC, id)`,
	`CREATE INDEX search_items_author ON public.search_items USING btree (((author ->> 'id'::text)))`,
	`CREATE INDEX search_items_name_bm25_issue ON public.search_items USING bm25 (name) WITH (text_config=english) WHERE ((kind = 'issue'::text) AND (name <> ''::text))`,
	`CREATE INDEX search_items_name_bm25_document ON public.search_items USING bm25 (name) WITH (text_config=english) WHERE ((kind = 'document'::text) AND (name <> ''::text))`,
	`CREATE INDEX search_items_name_bm25 ON public.search_items USING bm25 (((name || ''::text))) WITH (text_config=english) WHERE (name <> ''::text)`,
	`CREATE INDEX search_items_bm25_ask ON public.search_items USING bm25 (text) WITH (text_config=english) WHERE (kind = 'ask'::text)`,
	`CREATE INDEX search_items_bm25_message ON public.search_items USING bm25 (text) WITH (text_config=english) WHERE (kind = 'message'::text)`,
	`CREATE INDEX search_items_bm25_issue ON public.search_items USING bm25 (text) WITH (text_config=english) WHERE (kind = 'issue'::text)`,
	`CREATE INDEX search_items_bm25_comment ON public.search_items USING bm25 (text) WITH (text_config=english) WHERE (kind = 'comment'::text)`,
	`CREATE INDEX search_items_bm25_document ON public.search_items USING bm25 (text) WITH (text_config=english) WHERE (kind = 'document'::text)`,
	earlierWordIndex,
	`CREATE INDEX search_items_bm25 ON public.search_items USING bm25 (((text || ''::text))) WITH (text_config=english)`,
}

func withTheEarlierWordIndex(t *testing.T, store *Store) {
	t.Helper()
	ctx := context.Background()
	for _, statement := range []string{`drop index ` + wordIndex, earlierWordIndex} {
		if _, err := store.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	writeWordIndexRows(t, store)
}

func withProductionSearchIndexes(t *testing.T, store *Store) {
	t.Helper()
	dropSearchIndexes(t, store)
	for _, statement := range productionSearchIndexes {
		if _, err := store.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	writeWordIndexRows(t, store)
}

func writeWordIndexRows(t *testing.T, store *Store) {
	t.Helper()
	if _, err := store.Pool.Exec(context.Background(), `insert into search_items (kind, id, project_key, written_at, node_kind, node_id, text, search)
		select 'comment', 'swap-' || i, case when i <= $1::int then $2::text else 'SWAPOTHER' end, now(), 'comment', 'swap-' || i,
			'a zymurgy ledger', to_tsvector('english', 'a zymurgy ledger')
		from generate_series(1, $1::int + $3::int) i`, wordIndexRows, wordIndexProject, wordIndexOtherRows); err != nil {
		t.Fatalf("write the rows of search_items the capped count counts: %v", err)
	}
}

type wordIndexReader struct {
	store *Store
	conn  *pgx.Conn
}

func readWordIndex(t *testing.T, store *Store) *wordIndexReader {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.ConnectConfig(ctx, store.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	reader := &wordIndexReader{store: store, conn: conn}
	if err := reader.read(ctx); err != nil {
		t.Fatalf("before the swap: %v", err)
	}
	return reader
}

func (r *wordIndexReader) read(ctx context.Context) error {
	missing, err := r.store.MissingSearchIndexes(ctx)
	if err != nil {
		return fmt.Errorf("read which search indexes are missing: %w", err)
	}
	if missing != 0 {
		return fmt.Errorf("MissingSearchIndexes answered %b; want none missing", missing)
	}
	var counted int
	if err := r.conn.QueryRow(ctx, wordIndexCappedCount, wordIndexProject, wordIndexWord).Scan(&counted); err != nil {
		return fmt.Errorf("the capped count failed: %w", err)
	}
	if counted != wordIndexRows {
		return fmt.Errorf("the capped count answered %d; want %d", counted, wordIndexRows)
	}
	return nil
}

func (r *wordIndexReader) pause(ctx context.Context, _ string) error {
	return r.read(ctx)
}

func requireWordIndexOutcome(t *testing.T, results []SearchIndexBuildResult, want SearchIndexBuildOutcome, when string) {
	t.Helper()
	if len(results) != 1 || results[0].Outcome != want {
		t.Fatalf("%s returned %+v; want one index with outcome %q", when, results, want)
	}
}

func requireWordIndexReady(t *testing.T, store *Store, reader *wordIndexReader, when string) {
	t.Helper()
	requireSearchIndexesReady(t, store, true, when)
	if err := reader.read(context.Background()); err != nil {
		t.Fatalf("%s: %v", when, err)
	}
}

func TestTheWordIndexTakesItsNewDefinitionUnderItsOwnName(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	definition := searchIndexNamed(t, wordIndex).Definition
	build := searchIndexStatement(searchIndexNext(wordIndex), definition)

	t.Run("from gin (search)", func(t *testing.T) {
		store := openTestStore(t)
		withTheEarlierWordIndex(t, store)
		reader := readWordIndex(t, store)
		store.searchIndexHooks.afterStatement = reader.pause
		built, err := store.BuildSearchIndexes(ctx)
		if err != nil {
			t.Fatalf("the build over gin (search): %v", err)
		}
		requireWordIndexReady(t, store, reader, "after the build over gin (search)")
		requireWordIndexOutcome(t, built, SearchIndexBuilt, "the build over gin (search)")
	})

	t.Run("production's indexes, bm25 under text_config=english", func(t *testing.T) {
		store := openTestStore(t)
		withProductionSearchIndexes(t, store)
		reader := readWordIndex(t, store)
		store.searchIndexHooks.afterStatement = reader.pause
		built, err := store.BuildSearchIndexes(ctx)
		if err != nil {
			t.Fatalf("the build over production's indexes: %v", err)
		}
		requireWordIndexReady(t, store, reader, "after the build over production's indexes")
		want := []SearchIndexBuildResult{{Name: SearchAuthorIndex, Outcome: SearchIndexBuilt}, {Name: wordIndex, Outcome: SearchIndexBuilt}}
		for _, index := range searchFilteredPassIndexes {
			want = append(want, SearchIndexBuildResult{Name: index.Name, Outcome: SearchIndexBuilt})
		}
		if !slices.Equal(built, want) {
			t.Fatalf("the build over production's indexes returned %+v; want the author's and the word index built under their new definitions, then the filtered pass's indexes, which production's indexes do not include: %+v", built, want)
		}
	})

	t.Run("a new index built and never swapped", func(t *testing.T) {
		store := openTestStore(t)
		withTheEarlierWordIndex(t, store)
		reader := readWordIndex(t, store)
		errBeforeSwap := errors.New("the test ends the build before its swap")
		store.searchIndexHooks.afterStatement = func(ctx context.Context, statement string) error {
			if err := reader.read(ctx); err != nil {
				return err
			}
			if statement == build {
				return errBeforeSwap
			}
			return nil
		}
		if built, err := store.BuildSearchIndexes(ctx); !errors.Is(err, errBeforeSwap) || len(built) != 0 {
			t.Fatalf("the interrupted swap returned %+v, %v; want no completed index and the test's end", built, err)
		}
		requireSearchIndexesReady(t, store, false, "with the temporary index built and not swapped")
		store.searchIndexHooks.afterStatement = reader.pause
		swapped, err := store.BuildSearchIndexes(ctx)
		if err != nil {
			t.Fatalf("the build that finds the temporary index valid: %v", err)
		}
		requireWordIndexOutcome(t, swapped, SearchIndexSwapFinished, "the build that finds the temporary index valid")
		requireWordIndexReady(t, store, reader, "after finishing the interrupted swap")
	})

	t.Run("a new index left not valid", func(t *testing.T) {
		store := openTestStore(t)
		withTheEarlierWordIndex(t, store)
		reader := readWordIndex(t, store)
		writer, err := pgx.ConnectConfig(ctx, store.Pool.Config().ConnConfig)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { writer.Close(context.Background()) })
		holding, err := writer.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := holding.Exec(ctx, "lock table search_items in row exclusive mode"); err != nil {
			t.Fatalf("hold ROW EXCLUSIVE on search_items: %v", err)
		}
		store.locking.IndexBuildTimeout = 200 * time.Millisecond
		store.searchIndexHooks.afterStatement = reader.pause
		var timedOut *pgmigrate.LockTimeoutError
		if built, err := store.BuildSearchIndexes(ctx); !errors.As(err, &timedOut) || len(built) != 0 {
			t.Fatalf("the build beside the writer returned %+v, %v; want no completed index and a lock timeout", built, err)
		}
		requireSearchIndexesReady(t, store, false, "with the temporary index left not valid")
		if err := reader.read(ctx); err != nil {
			t.Fatalf("after the temporary build timed out: %v", err)
		}
		if err := holding.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		store.locking.IndexBuildTimeout = 0
		built, err := store.BuildSearchIndexes(ctx)
		if err != nil {
			t.Fatalf("the build that finds the temporary index not valid: %v", err)
		}
		requireWordIndexOutcome(t, built, SearchIndexBuilt, "the build that finds the temporary index not valid")
		requireWordIndexReady(t, store, reader, "after rebuilding the invalid temporary index")
	})
}

func freeTheJobsKey(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	var freed bool
	if err := conn.QueryRow(context.Background(), "select pg_advisory_unlock($1)", OwedIndexLockKey).Scan(&freed); err != nil || !freed {
		t.Fatalf("free the owed index build's key: %t, %v; want it freed", freed, err)
	}
}

// While another session holds the owed index build's key, a pass over an index of an earlier
// definition drops and builds nothing: the earlier index serves under its name, and the leftover
// that an earlier swap's drop left stands. The control is a pass that drops the leftover before it
// reads the key, which leaves no search_items_search_old.
func TestAChangedDefinitionWaitsForTheOwedBuildBeforeItsFirstDropOrBuild(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	withTheEarlierWordIndex(t, store)
	if _, err := store.Pool.Exec(ctx, "create index "+searchIndexOld(wordIndex)+" on search_items (written_at)"); err != nil {
		t.Fatalf("leave an index under the swap's old name: %v", err)
	}
	reader := readWordIndex(t, store)
	earlier, _, _ := indexValidity(t, store, wordIndex)
	leftover, _, _ := indexValidity(t, store, searchIndexOld(wordIndex))
	job := connectWithTheJobsKey(t, store, "swap-test-job")
	built, err := store.BuildSearchIndexes(ctx)
	if !errors.Is(err, ErrIndexBuildDeferred) || len(built) != 0 {
		t.Fatalf("the build beside the owed build's key returned %+v, %v; want nothing built and ErrIndexBuildDeferred", built, err)
	}
	if serving, _, _ := indexValidity(t, store, wordIndex); serving != earlier {
		t.Fatalf("after the deferred build %s is index %d; want the earlier one, %d", wordIndex, serving, earlier)
	}
	if left, valid, _ := indexValidity(t, store, searchIndexOld(wordIndex)); left != leftover || !valid {
		t.Fatalf("after the deferred build %s is index %d, valid %t; want the leftover untouched, %d", searchIndexOld(wordIndex), left, valid, leftover)
	}
	if _, _, found := indexValidity(t, store, searchIndexNext(wordIndex)); found {
		t.Fatalf("%s stands after the deferred build; want no build started", searchIndexNext(wordIndex))
	}
	if err := reader.read(ctx); err != nil {
		t.Fatalf("after the deferred build: %v", err)
	}
	freeTheJobsKey(t, job)
	built, err = store.BuildSearchIndexes(ctx)
	if err != nil {
		t.Fatalf("the build once the key was free: %v", err)
	}
	requireWordIndexOutcome(t, built, SearchIndexBuilt, "the build once the key was free")
	requireWordIndexReady(t, store, reader, "after the build once the key was free")
}

// A pass that finds the new index built and not swapped swaps the names before it reads another
// build's key, so two indexes of one column stand beside each other no longer than they must; it
// then leaves the drop of the replaced index to a later pass. The control is a pass that reads the
// key first, which swaps nothing.
func TestABuiltReplacementIsSwappedInBeforeTheDropDefers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	withTheEarlierWordIndex(t, store)
	if _, err := store.Pool.Exec(ctx, searchIndexStatement(searchIndexNext(wordIndex), searchIndexNamed(t, wordIndex).Definition)); err != nil {
		t.Fatalf("build the replacement and leave it unswapped: %v", err)
	}
	earlier, _, _ := indexValidity(t, store, wordIndex)
	replacement, _, _ := indexValidity(t, store, searchIndexNext(wordIndex))
	reader := readWordIndex(t, store)
	store.searchIndexHooks.afterStatement = reader.pause
	job := connectWithTheJobsKey(t, store, "swap-test-job")
	built, err := store.BuildSearchIndexes(ctx)
	if !errors.Is(err, ErrIndexBuildDeferred) {
		t.Fatalf("the pass beside the owed build's key returned %+v, %v; want ErrIndexBuildDeferred for the drop", built, err)
	}
	requireWordIndexOutcome(t, built, SearchIndexSwapFinished, "the pass beside the owed build's key")
	if serving, valid, _ := indexValidity(t, store, wordIndex); serving != replacement || !valid {
		t.Fatalf("%s is index %d, valid %t; want the replacement, %d", wordIndex, serving, valid, replacement)
	}
	if left, _, _ := indexValidity(t, store, searchIndexOld(wordIndex)); left != earlier {
		t.Fatalf("%s is index %d; want the replaced index, %d, left for a later pass", searchIndexOld(wordIndex), left, earlier)
	}
	requireSearchIndexesReady(t, store, false, "with the replaced index not dropped")
	freeTheJobsKey(t, job)
	if built, err := store.BuildSearchIndexes(ctx); err != nil || len(built) != 0 {
		t.Fatalf("the pass once the key was free returned %+v, %v; want the drop alone and no result", built, err)
	}
	requireWordIndexReady(t, store, reader, "after the pass that dropped the replaced index")
}

// Once the new index is built, another session that takes the owed index build's key stops neither
// the swap nor the drop of the replaced index: the pass that built it finishes both. The control is
// a pass that reads the key again before the swap, which leaves both indexes of the column.
func TestAKeyTakenAfterTheReplacementIsBuiltStopsNeitherTheSwapNorTheDrop(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	withTheEarlierWordIndex(t, store)
	reader := readWordIndex(t, store)
	replacement := searchIndexStatement(searchIndexNext(wordIndex), searchIndexNamed(t, wordIndex).Definition)
	var taken int
	store.searchIndexHooks.afterStatement = func(ctx context.Context, statement string) error {
		if statement == replacement {
			connectWithTheJobsKey(t, store, "swap-test-job")
			taken++
		}
		return reader.read(ctx)
	}
	built, err := store.BuildSearchIndexes(ctx)
	if err != nil || taken != 1 {
		t.Fatalf("the build returned %+v, %v with the owed build's key taken %d times after %s; want it to finish and the key taken once", built, err, taken, replacement)
	}
	requireWordIndexOutcome(t, built, SearchIndexBuilt, "the build whose key was taken after its statement")
	requireWordIndexReady(t, store, reader, "after the build whose key was taken after its statement")
	for _, name := range []string{searchIndexNext(wordIndex), searchIndexOld(wordIndex)} {
		if _, _, found := indexValidity(t, store, name); found {
			t.Errorf("%s stands after the build; want the swap and the drop finished in one pass", name)
		}
	}
}

const mostItemsAuthor, mostItemsOf, mostItemsAll = "busy@example.test", 600, 1000

func writeAuthorRows(t *testing.T, store *Store) {
	t.Helper()
	if _, err := store.Pool.Exec(context.Background(), `alter table search_items set (autovacuum_enabled = false)`); err != nil {
		t.Fatalf("keep an automatic ANALYZE from the rows: %v", err)
	}
	if _, err := store.Pool.Exec(context.Background(), `insert into search_items (kind, id, project_key, written_at, node_kind, node_id, text, search, author)
		select 'comment', 'author-' || i, 'SWAP', now(), 'comment', 'author-' || i, 'a zymurgy ledger', to_tsvector('english', 'a zymurgy ledger'),
			jsonb_build_object('id', case when i <= $1::int then $2::text else 'author-' || i end)
		from generate_series(1, $3::int) i`, mostItemsOf, mostItemsAuthor, mostItemsAll); err != nil {
		t.Fatalf("write rows of authors: %v", err)
	}
}

func authorStatistics(ctx context.Context, store *Store, index string) (rows int, err error) {
	err = store.Pool.QueryRow(ctx, `select count(*) from pg_stats where schemaname = 'public' and tablename = $1`, index).Scan(&rows)
	return rows, err
}

func expectedAuthorRows(t *testing.T, store *Store) int {
	t.Helper()
	var raw []byte
	if err := store.Pool.QueryRow(context.Background(), `explain (format json) select from search_items where author->>'id' = '`+mostItemsAuthor+`'`).Scan(&raw); err != nil {
		t.Fatalf("explain the items of one author: %v", err)
	}
	var plans []struct {
		Plan struct {
			Rows int `json:"Plan Rows"`
		}
	}
	if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
		t.Fatalf("the plan of one author's items is %s, %v", raw, err)
	}
	return plans[0].Plan.Rows
}

func TestAnIndexOnAnExpressionHasStatisticsBeforeItTakesItsName(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	withProductionSearchIndexes(t, store)
	writeAuthorRows(t, store)
	next := searchIndexNext(SearchAuthorIndex)
	built, swap := searchIndexStatement(next, searchIndexNamed(t, SearchAuthorIndex).Definition), searchIndexSwapStatements(SearchAuthorIndex)[0]
	with := map[string]int{}
	store.searchIndexHooks.afterStatement = func(ctx context.Context, statement string) error {
		if statement != built && statement != swap {
			return nil
		}
		rows, err := authorStatistics(ctx, store, next)
		with[statement] = rows
		return err
	}
	if _, err := store.BuildSearchIndexes(ctx); err != nil {
		t.Fatalf("the build over production's indexes: %v", err)
	}
	if want := map[string]int{built: 0, swap: 1}; !maps.Equal(with, want) {
		t.Fatalf("%s had statistics of %v expressions after each statement; want %v: none once it is built, and its one by the swap", next, with, want)
	}
	if rows, err := authorStatistics(ctx, store, SearchAuthorIndex); err != nil || rows != 1 {
		t.Fatalf("after the swap %s has statistics of %d expressions, %v; want 1", SearchAuthorIndex, rows, err)
	}
	requireSearchIndexesReady(t, store, true, "after the swap")
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the pass's lines.
func TestAPassGivesAnIndexLeftWithoutStatisticsItsStatistics(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	writeAuthorRows(t, store)
	index := searchIndexNamed(t, SearchAuthorIndex)
	for _, statement := range []string{
		"analyze search_items",
		searchIndexStatement(searchIndexNext(index.Name), index.Definition),
		"drop index " + index.Name,
		"alter index " + searchIndexNext(index.Name) + " rename to " + index.Name,
	} {
		if _, err := store.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if rows, err := authorStatistics(ctx, store, index.Name); err != nil || rows != 0 {
		t.Fatalf("the swapped index has statistics of %d expressions, %v; want none", rows, err)
	}
	if rows := expectedAuthorRows(t, store); rows >= mostItemsOf/2 {
		t.Fatalf("without statistics the planner expects %d items of the author, who has %d of %d; want a guess far below", rows, mostItemsOf, mostItemsAll)
	}
	requireSearchIndexesReady(t, store, false, "with an index on an expression without statistics")
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	for pass := range 2 {
		if built, err := store.BuildSearchIndexes(ctx); err != nil || len(built) != 0 {
			t.Fatalf("pass %d returned %+v, %v; want no build and no swap", pass+1, built, err)
		}
		oneLine(t, records, searchIndexesAnalyzedLine)
		requireSearchIndexesReady(t, store, true, "after the pass")
	}
	if rows := expectedAuthorRows(t, store); rows < mostItemsOf*9/10 || rows > mostItemsOf*11/10 {
		t.Fatalf("with statistics the planner expects %d items of the author, want about %d", rows, mostItemsOf)
	}
}
