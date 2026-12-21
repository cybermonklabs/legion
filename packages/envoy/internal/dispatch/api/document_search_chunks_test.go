package api

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func diagnoseBusy(t *testing.T, database *store.Store, err error) {
	t.Helper()
	ctx := context.Background()
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		t.Logf("DIAG where=%q internal=%q", pgErr.Where, pgErr.InternalQuery)
	}
	for _, statement := range []string{
		`select 'activity', pid::text, backend_type, coalesce(application_name, '') || ' ' || coalesce(state, '') || ' ' ||
			coalesce(wait_event_type, '') || '/' || coalesce(wait_event, '') || ' xid=' || coalesce(backend_xid::text, '') ||
			' xact=' || coalesce(to_char(xact_start, 'HH24:MI:SS.MS'), '') || ' now=' || to_char(clock_timestamp(), 'HH24:MI:SS.MS') || ' ' ||
			left(coalesce(query, ''), 400)
		from pg_stat_activity where datname = current_database() and pid <> pg_backend_pid()`,
		`select 'lock', l.pid::text, coalesce(c.relname, l.locktype), l.mode || ' granted=' || l.granted::text
		from pg_locks l left join pg_class c on c.oid = l.relation
		where l.database = (select oid from pg_database where datname = current_database()) and l.pid <> pg_backend_pid()
		  and (l.mode not in ('AccessShareLock', 'RowShareLock', 'RowExclusiveLock') or not l.granted)`,
		`select 'table', relname, coalesce(to_char(last_autovacuum, 'HH24:MI:SS.MS'), '-') || ' ' || coalesce(to_char(last_autoanalyze, 'HH24:MI:SS.MS'), '-'),
			'vacuums=' || autovacuum_count || ' analyzes=' || autoanalyze_count || ' dead=' || n_dead_tup
		from pg_stat_user_tables where relname like 'document_search%' or relname in ('artifact_versions', 'artifacts', 'search_items_queue', 'search_term_queue')`,
	} {
		rows, qerr := database.Pool.Query(ctx, statement)
		if qerr != nil {
			t.Logf("DIAG %v", qerr)
			continue
		}
		for rows.Next() {
			var a, b, c, d string
			if serr := rows.Scan(&a, &b, &c, &d); serr != nil {
				t.Logf("DIAG scan %v", serr)
				break
			}
			t.Logf("DIAG %s %s %s %s", a, b, c, d)
		}
		rows.Close()
	}
}


func buildOwedDocumentSearch(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `update document_search_owed set next_attempt_at = clock_timestamp()`); err != nil {
		t.Fatalf("make every owed document due: %v", err)
	}
	for range 10000 {
		build, err := database.BuildOwedDocumentSearch(ctx)
		if err != nil {
			diagnoseBusy(t, database, err)
			t.Fatalf("build the owed document search: %v", err)
		}
		if !build.Claimed {
			return
		}
	}
	t.Fatal("the owed document search builds never ended")
}

// Until its swap, a document saved after the cutover is read by every reader at its previous
// version, though its build has written every chunk of the new one: a chunk is read only through the
// digest its document's complete state names. After the swap each reader finds the new word.
func TestNoReaderFindsAWordOfADocumentsBuildBeforeItsSwap(t *testing.T) {
	t.Parallel()
	fixture := newDocumentSearchFixture(t)
	database := fixture.database
	ctx := context.Background()
	buildOwedDocumentSearch(t, database)
	var document string
	if err := database.Pool.QueryRow(ctx, `select artifact_id::text from document_search order by artifact_id limit 1`).Scan(&document); err != nil {
		t.Fatal(err)
	}
	var words strings.Builder
	for i := range 3000 {
		fmt.Fprintf(&words, "w%dx ", i)
	}
	words.WriteString("The quetzal nests high.")
	if _, err := database.Pool.Exec(ctx, `update document_search_cutover set cut_at = now()`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors)
		select $1::uuid, max(number) + 1, $2, '[]' from artifact_versions where artifact_id = $1::uuid`, document, words.String()); err != nil {
		t.Fatalf("save a version of %s: %v", document, err)
	}
	if build, err := database.BuildOwedDocumentSearch(ctx); err != nil || !build.Planned || build.Swapped {
		t.Fatalf("the first unit of a 3,000-word version answered %+v, %v; want its plan alone", build, err)
	}
	for range 100 {
		var remaining int
		if err := database.Pool.QueryRow(ctx, `select remaining_buckets from document_search_chunk_pass($1::uuid, $2::integer)`,
			document, store.DocumentSearchLexemeBudget).Scan(&remaining); err != nil {
			t.Fatal(err)
		}
		if remaining == 0 {
			break
		}
	}
	readers := map[string]string{
		"a GIN reader of one lexeme (documentSearchHolding)": `select exists (select from (` +
			documentSearchHolding(`'quetzal'::tsquery`) + `) h where h.artifact_id = $1::uuid)`,
		"a GIN reader of a query (documentSearchMatching)": `with q as (select to_tsquery('english', 'quetzal') as tsq)
			select exists (select from ` + documentSearchMatching("(select q.tsq from q)") + ` v where v.artifact_id = $1::uuid)`,
		"a GIN reader of a phrase (documentSearchMatching)": `with q as (select to_tsquery('english', 'quetzal <-> nest') as tsq)
			select exists (select from ` + documentSearchMatching("(select q.tsq from q)") + ` v where v.artifact_id = $1::uuid)`,
		"a reader of document_search_current": `select exists (select from document_search_current
			where artifact_id = $1::uuid and search @@ to_tsquery('english', 'quetzal'))`,
	}
	read := func(stage string, want bool) {
		t.Helper()
		for name, statement := range readers {
			var found bool
			if err := database.Pool.QueryRow(ctx, statement, document).Scan(&found); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if found != want {
				t.Errorf("%s: %s found the new word %t; want %t", stage, name, found, want)
			}
		}
	}
	read("every chunk written, before the swap", false)
	if _, err := database.Pool.Exec(ctx, `select * from document_search_swap($1::uuid)`, document); err != nil {
		t.Fatalf("swap: %v", err)
	}
	read("after the swap", true)
}

// A conjunction of plain lexemes reads each lexeme once in the chunk GIN and then reads only the
// documents whose chunks hold them all: each one's state and document_search row once, and no
// version, since the chunks decide the match. Two thousand documents hold 'note', three 'zebra',
// one both, so a read of the documents holding either word shows.
func TestAConjunctionReadsOnlyTheStatesOfTheDocumentsHoldingEveryWord(t *testing.T) {
	t.Parallel()
	fixture := newDocumentSearchFixture(t)
	database := fixture.database
	ctx := context.Background()
	buildOwedDocumentSearch(t, database)
	if _, err := database.Pool.Exec(ctx, `analyze document_search, document_search_state, document_search_chunks`); err != nil {
		t.Fatal(err)
	}
	query := `'note' & 'zebra'`
	var either, both int
	if err := database.Pool.QueryRow(ctx, `select count(*) filter (where search @@ $1::tsquery), count(*) filter (where search @@ $2::tsquery)
		from document_search`, `'note' | 'zebra'`, query).Scan(&either, &both); err != nil {
		t.Fatal(err)
	}
	if both != 1 || either < 2000 {
		t.Fatalf("%d documents hold both words and %d either; want one and at least two thousand, or the plan decides nothing", both, either)
	}
	plan, text := explaintest.AnalyzedPlan(t, ctx, database.Pool, `select count(*) from `+documentSearchMatching("$1::tsquery")+` m`, query)
	var states, versions float64
	for _, node := range explaintest.Nodes(t, plan) {
		switch node.Relation {
		case "document_search_state":
			states += node.Loops
		case "artifact_versions":
			versions += node.Loops
		}
	}
	// The chunk arm reads the state of each document holding both words, and the legacy arm's
	// reading rule the state of each document_search row holding both.
	if states > float64(2*both) {
		t.Fatalf("the read of %s read document_search_state %.0f times for %d document holding both words of %d holding either:\n%s", query, states, both, either, text)
	}
	if versions > 0 {
		t.Fatalf("the read of %s read artifact_versions %.0f times, where the chunks decide a conjunction of plain lexemes:\n%s", query, versions, text)
	}
}

// The term pass counts each document at the version it is read at: the step pass equals a full
// rebuild after a save before the cutover, the swap of the version document_search already holds,
// a save after the cutover before and after its swap, and a save during a build of many passes.
func TestTheTermPassCountsADocumentAtTheVersionItIsReadAt(t *testing.T) {
	t.Parallel()
	fixture := newTermFixture(t, "TDOC")
	database := fixture.database
	ctx := context.Background()
	var spec string
	if err := database.Pool.QueryRow(ctx, `insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1, $2, 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}') returning id`,
		fixture.issueKey, fixture.project).Scan(&spec); err != nil {
		t.Fatalf("seed the issue's spec: %v", err)
	}
	version := 0
	save := func(markdown string) {
		t.Helper()
		version++
		if _, err := database.Pool.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, $2, $3, '[]')`,
			spec, version, markdown); err != nil {
			t.Fatalf("save the spec: %v", err)
		}
	}
	stepped := func(stage string) {
		t.Helper()
		if pass := refreshTermStatsPass(t, database, fixture.project); pass.Mode == searchTermModeFull {
			t.Fatalf("%s: the pass counted the project in full; want it to apply the queue", stage)
		}
		t.Logf("%s: comparing the step pass's counts with a full rebuild's", stage)
		assertCountsEqualAFullRebuild(t, database, fixture.project)
	}
	save("The zebrafish migrates north.")
	stepped("a save before the cutover")
	buildOwedDocumentSearch(t, database)
	stepped("the swap of the version document_search holds")
	if _, err := database.Pool.Exec(ctx, `update document_search_cutover set cut_at = now()`); err != nil {
		t.Fatal(err)
	}
	save("The axolotl stays in the lake.")
	stepped("a save after the cutover, before its swap")
	buildOwedDocumentSearch(t, database)
	stepped("its swap")
	var words strings.Builder
	for i := range 3000 {
		fmt.Fprintf(&words, "w%dx ", i)
	}
	save(words.String())
	if build, err := database.BuildOwedDocumentSearch(ctx); err != nil || !build.Planned || build.Swapped {
		t.Fatalf("the first unit of a 3,000-word version answered %+v, %v; want its plan alone", build, err)
	}
	save("The okapi hides in the forest.")
	buildOwedDocumentSearch(t, database)
	stepped("a save during a build of many passes, then its swap")
}
