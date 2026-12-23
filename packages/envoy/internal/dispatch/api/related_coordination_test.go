package api

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The texts of relatedOverPostIndex by the names the plan, access, timing and catalog tests give
// them: the meaning search's second statement, every scope's, and the walks of each scope.
var (
	relatedKeywordQuery            = relatedOverPostIndex.keyword.plain
	relatedKeywordExcludingQuery   = relatedOverPostIndex.keyword.excluding
	relatedMeaningQuery            = relatedOverPostIndex.meaningEvery.plain
	relatedMeaningExcludingQuery   = relatedOverPostIndex.meaningEvery.excluding
	relatedMeaningWalksQuery       = relatedOverPostIndex.meaningEvery.walks.text
	relatedMeaningScopedWalksQuery = relatedOverPostIndex.meaningScoped.walks.text
	relatedMeaningJoinedWalksQuery = relatedOverPostIndex.meaningJoined.walks.text
)

// relatedHeadStatement is one of the related-item check's statements as the head before the
// coordination CTEs wrote it (2d6a4536), kept whole in testdata, with the statement of this build
// in each form that is held to answer its pages. Its final select ends with two columns the head
// did not cut, the headline of a joined name's parts and the text it is cut from
// (searchPartsSelectSQL): null, as the statement answers them for every row whose first headline
// marks something, so a comparison of rows still compares the head's ranking, scores and totals.
type relatedHeadStatement struct {
	name, file string
	meaning    bool
	excluding  bool
	// of is the statement of this build in a form (relatedStatements).
	of func(relatedStatements) relatedStatement
}

var relatedHeadStatements = []relatedHeadStatement{
	{"the keyword statement", "head-related-keyword-query.sql", false, false,
		func(s relatedStatements) relatedStatement { return s.keyword }},
	{"the keyword statement, excluding owners", "head-related-keyword-excluding-query.sql", false, true,
		func(s relatedStatements) relatedStatement { return s.keyword }},
	{"the scoped meaning statement", "head-related-meaning-scoped-query.sql", true, false,
		func(s relatedStatements) relatedStatement { return s.meaningScoped }},
	{"the scoped meaning statement, excluding owners", "head-related-meaning-scoped-excluding-query.sql", true, true,
		func(s relatedStatements) relatedStatement { return s.meaningScoped }},
}

// text is the head's statement, read from testdata.
func (h relatedHeadStatement) text(t *testing.T) string {
	t.Helper()
	text, err := os.ReadFile(filepath.Join("testdata", h.file))
	if err != nil {
		t.Fatalf("read the head's %s: %v", h.name, err)
	}
	return string(text)
}

// relatedWalked is what walks answer on q over plain, the arguments of the plain shape of their
// meaning statement: the rows that statement reads (relatedWalkedArms).
func relatedWalked(t *testing.T, ctx context.Context, q queryer, walks relatedWalks, plain []any) []byte {
	t.Helper()
	var walked []byte
	if err := q.QueryRow(ctx, walks.text, walks.arguments(plain)...).Scan(&walked); err != nil {
		t.Fatalf("run the meaning search's walks: %v", err)
	}
	return walked
}

// textOf is statement's text in h's shape: the plain one, or the excluding one.
func (h relatedHeadStatement) textOf(statement relatedStatement) string {
	if h.excluding {
		return statement.excluding
	}
	return statement.plain
}

// answer is statement's answer over r in h's shape, as the check reads it: a keyword statement
// alone, and a meaning statement's walks and then its page over the walks' rows, in one
// REPEATABLE READ transaction (relatedMeaningRead).
func (h relatedHeadStatement) answer(t *testing.T, ctx context.Context, database *store.Store, statement relatedStatement, r relatedRun) statementAnswer {
	t.Helper()
	text := h.textOf(statement)
	if !h.meaning {
		return readStatementAnswer(t, ctx, database, text, r.arguments(h), nil)
	}
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin the meaning search's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	walked := relatedWalked(t, ctx, tx, statement.walks, r.arguments(relatedHeadStatement{meaning: true}))
	answer := statementAnswer{rows: []string{}}
	rows, err := tx.Query(ctx, text, append(r.arguments(h), walked)...)
	if err != nil {
		t.Fatalf("run %s over its walks' rows: %v", h.name, err)
	}
	defer rows.Close()
	for rows.Next() {
		if err := answer.read(rows); err != nil {
			t.Fatalf("read a row of %s: %v", h.name, err)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read %s's rows: %v", h.name, err)
	}
	return answer
}

// relatedRun is one binding of the check's statements: the project the check is of, the caller's
// viewer, the chosen lexemes and their idf, the owners an excluding shape leaves out, and the page.
type relatedRun struct {
	name     string
	project  string
	viewer   model.Viewer
	lexemes  []string
	idf      []float64
	excluded []string
	limit    int
}

// arguments is what relatedSearch binds statement h over r.
func (r relatedRun) arguments(h relatedHeadStatement) []any {
	quoted := make([]string, len(r.lexemes))
	for i, lexeme := range r.lexemes {
		quoted[i] = "'" + lexeme + "'"
	}
	arguments := []any{strings.Join(quoted, " | "), r.project, cmp.Or(r.limit, suggestionSearchDepth), r.lexemes[0], headlineOptions,
		0, contracts.SearchKindDepth, searchFusionK}
	if h.meaning {
		arguments = append(arguments, embed.Literal(queryVector()), searchMeaningFloor, (&fakeEmbedder{}).Identity())
	}
	arguments = append(arguments, r.lexemes, r.idf)
	if h.excluding {
		arguments = append(arguments, r.excluded)
	}
	return appendSearchOrigins(context.Background(),
		append(arguments, refs.VisibilityArg(model.Actor{}), access.VisibilityArgument(r.viewer)), false)
}

// relatedTieLexeme is the lexeme every item of the fixture's tie groups holds and no other chosen
// one, so every such item of a kind has one coordination sum and T alone orders them.
const relatedTieLexeme = "garnet"

// relatedCoordinationFixture is the generated corpus the check's statements are held to the head's
// on. Project RC holds, of each kind, a group of items holding relatedTieLexeme alone, n times for
// the n-th, written the later the fewer times they hold it, so T orders the group against recency:
// issues RC-2 to RC-15 and their spec documents, project documents sheet-1 to sheet-14, comments
// on the board document, asks and messages. Beside them: an issue, a document and a comment holding
// zircon, quartz and basalt, whose idf sum depends on its order (0.1 + 0.2 + 0.3); a document whose
// old version alone holds the tie lexeme; a deleted document; a document read from its
// document_search row, its state put behind it; a chunk of a build in flight holding the tie lexeme
// for the zircon document, which its state's digest does not name; a deleted comment and a deleted
// message; issues read narrowed through their spec rows (the issue spec cutover and narrowing run)
// and RC-16 kept whole beside a stale spec row; and the tie lexeme in projects RX and RH, the
// second hidden from relatedRestrictedViewer, each with a comment.
type relatedCoordinationFixture struct {
	database *store.Store
	// excluded is the owners an excluding shape leaves out: an issue of the tie group, a sheet and an
	// ask.
	excluded []string
	// behind is the document read from its document_search row.
	behind string
}

// relatedRestrictedViewer sees RC and RX, and not RH.
var relatedRestrictedViewer = model.Viewer{Person: "bob", Restricted: true, Sees: []string{"RC", "RX"}}

// relatedFixtureTerms are the fixture's chosen lexemes and their idf, in the order term_weights
// sums them.
var relatedFixtureTerms = struct {
	lexemes []string
	idf     []float64
}{[]string{relatedTieLexeme, "zircon", "quartz", "basalt"}, []float64{2.5, 0.1, 0.2, 0.3}}

func newRelatedCoordinationFixture(t *testing.T) relatedCoordinationFixture {
	t.Helper()
	database := storetest.Open(t)
	ctx := context.Background()
	exec := func(what, statement string, arguments ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement, arguments...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	id := func(what, statement string, arguments ...any) string {
		t.Helper()
		var value string
		if err := database.Pool.QueryRow(ctx, statement, arguments...).Scan(&value); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		return value
	}
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	repeated := func(n int) string { return strings.TrimSpace(strings.Repeat(relatedTieLexeme+" ", n)) }
	exec("seed the projects", `insert into projects (key, name, default_assignee) values ('RC', 'RC', 'alice'), ('RX', 'RX', 'alice'), ('RH', 'RH', 'alice')`)
	issue := func(key string, number int, title, spec string) {
		t.Helper()
		exec("seed "+key, `with i as (
				insert into issues (key, project_key, number, title, created_by, rank)
				values ($1, split_part($1, '-', 1), $2, $3, '{"kind":"user","id":"alice"}', $5) returning key),
			a as (
				insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
				select key, split_part(key, '-', 1), 'spec-' || key, 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}' from i returning id)
			insert into artifact_versions (artifact_id, number, markdown, authors, created_at) select id, 1, $4, '[]', $6 from a`,
			key, number, title, spec, fmt.Sprintf("r%03d", number), base.Add(-time.Duration(number)*time.Hour))
	}
	document := func(project, slug string, at time.Time, versions ...string) string {
		t.Helper()
		artifact := id("seed "+slug, `insert into artifacts (project_key, slug, name, kind, created_by)
			values ($1, $2, $2 || '.md', 'doc', '{"kind":"user","id":"alice"}') returning id::text`, project, slug)
		for number, markdown := range versions {
			exec("seed a version of "+slug, `insert into artifact_versions (artifact_id, number, markdown, authors, created_at)
				values ($1::uuid, $2, $3, '[]', $4)`, artifact, number+1, markdown, at)
		}
		return artifact
	}

	issue("RC-1", 1, "Rock samples", "The zircon, quartz and basalt samples.")
	for n := 2; n <= 15; n++ {
		issue(fmt.Sprintf("RC-%d", n), n, fmt.Sprintf("Field log %d", n), "Notes: "+repeated(n-1)+".")
	}
	issue("RC-16", 16, "Kept whole", "Notes: "+repeated(3)+".")
	issue("RX-1", 1, "Elsewhere", "Notes: "+repeated(2)+".")
	issue("RH-1", 1, "Hidden", "Notes: "+repeated(2)+".")
	var sheets []string
	for n := 1; n <= 14; n++ {
		sheets = append(sheets, document("RC", fmt.Sprintf("sheet-%02d", n), base.Add(-time.Duration(n)*time.Hour), "# Sheet\n\n"+repeated(n)+"\n"))
	}
	rocks := document("RC", "rocks", base, "# Rocks\n\nZircon, quartz and basalt.\n")
	document("RC", "old", base, "# Old\n\n"+repeated(5)+"\n", "# Old\n\nNothing of note.\n")
	gone := document("RC", "gone", base, "# Gone\n\n"+repeated(20)+"\n")
	behind := document("RC", "behind", base.Add(-30*time.Minute), "# Behind\n\n"+repeated(4)+"\n")
	board := document("RC", "board", base, "# Board\n\nThe board.\n")
	document("RX", "elsewhere", base, "# Elsewhere\n\n"+repeated(3)+"\n")

	author := `{"kind":"user","id":"alice"}`
	for n := 1; n <= 14; n++ {
		exec("seed a board comment", `insert into comments (artifact_id, author, body, created_at) values ($1::uuid, $2, $3, $4)`,
			board, author, "Board note: "+repeated(n), base.Add(-time.Duration(n)*time.Hour))
	}
	exec("seed the rock comment", `insert into comments (issue_key, author, body) values ('RC-1', $1, 'Zircon and basalt.')`, author)
	deletedComment := id("seed the comment to delete", `insert into comments (artifact_id, author, body) values ($1::uuid, $2, $3) returning id::text`,
		board, author, "Deleted: "+repeated(30))
	exec("seed the other projects' comments", `insert into comments (issue_key, author, body) values ('RX-1', $1, $2), ('RH-1', $1, $2)`,
		author, "Elsewhere: "+repeated(6))
	var asks []string
	for n := 3; n <= 6; n++ {
		asks = append(asks, id("seed an ask", `insert into asks (issue_key, author, question, state) values ($1, $2, $3, 'open') returning id::text`,
			fmt.Sprintf("RC-%d", n), author, "Count the "+repeated(n-2)+"?"))
	}
	for n := 7; n <= 10; n++ {
		exec("seed a message", `insert into messages (issue_key, author, body) values ($1, $2, $3)`,
			fmt.Sprintf("RC-%d", n), author, "Message: "+repeated(n-6))
	}
	deletedMessage := id("seed the message to delete", `insert into messages (issue_key, author, body) values ('RC-11', $1, $2) returning id::text`,
		author, "Deleted: "+repeated(30))
	exec("delete the comment", `update comments set body = '', suggestion = null, deleted_at = now(), deleted_by = $2 where id = $1::uuid`, deletedComment, author)
	exec("delete the message", `update messages set body = '', deleted_at = now(), deleted_by = $2 where id = $1::uuid`, deletedMessage, author)
	exec("delete the gone document", `insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count) values ($1::uuid, now(), $2, 1)`,
		gone, author)

	storetest.WriteOwedIssueSearch(t, database)
	noEarlier := func(context.Context, store.Queryer) (bool, error) { return false, nil }
	for step := 0; ; step++ {
		got, err := database.StepIssueSpecSearch(ctx, noEarlier)
		if err != nil {
			t.Fatalf("step the issue spec passes: %v", err)
		}
		if got.Done {
			break
		}
		if step > 200 {
			t.Fatal("the issue spec cutover and narrowing never ended")
		}
	}
	exec("date the issues", `update issues set updated_at = $1::timestamptz - number * interval '1 hour'`, base)
	exec("keep RC-16 whole beside a stale spec row", `begin;
		set local session_replication_role = replica;
		update issues set search = issue_head_vector(key, title) || setweight(to_tsvector('english', 'Notes: garnet basalt.'), 'C')
		 where key = 'RC-16';
		commit`)

	buildOwedDocumentSearch(t, database)
	exec("put the behind document's state behind its document_search row", `update search_chunk_state set number = -number where kind = 'document' and id = $1::text`, behind)
	exec("write a chunk of a build in flight", `insert into search_chunks (kind, id, buckets, bucket, digest, lexemes)
		select s.kind, s.id, s.buckets, 0, '\x00ff'::bytea, to_tsvector('english', 'garnet garnet garnet')
		  from search_chunk_state s where s.kind = 'document' and s.id = $1::text`, rocks)
	var narrowed, legacy, states int
	if err := database.Pool.QueryRow(ctx, `select (select count(*) from issues where project_key = 'RC' and not issue_search_whole(search)),
		(select count(*) from document_search d where not exists (select from search_chunk_state s where s.kind = 'document' and s.artifact_id = d.artifact_id and s.number >= d.number)),
		(select count(*) from search_chunk_state where kind = 'document')`).Scan(&narrowed, &legacy, &states); err != nil {
		t.Fatalf("read the fixture's states: %v", err)
	}
	if narrowed < 14 || legacy != 1 || states < 20 {
		t.Fatalf("the fixture holds %d narrowed issues, %d documents read from document_search and %d states; want 14 or more, 1 and 20 or more",
			narrowed, legacy, states)
	}
	drainThenAnalyze(t, ctx, database, "analyze")
	return relatedCoordinationFixture{database: database, behind: behind,
		excluded: []string{"issue:RC-4", "document:" + sheets[9], "ask:" + asks[1]}}
}

// runs is the bindings each statement is compared under: the tie group and the order-dependent sum
// together, the tie lexeme alone, the check of the hidden project, and every project, each for the
// server's viewer and for one that does not see RH.
func (f relatedCoordinationFixture) runs() []relatedRun {
	terms := relatedFixtureTerms
	var runs []relatedRun
	for _, viewer := range []struct {
		name   string
		viewer model.Viewer
	}{{"every project", everyProjectViewer}, {"RC and RX", relatedRestrictedViewer}} {
		for _, run := range []relatedRun{
			{name: "RC, every term", project: "RC", lexemes: terms.lexemes, idf: terms.idf},
			{name: "RC, the tie lexeme", project: "RC", lexemes: terms.lexemes[:1], idf: terms.idf[:1]},
			{name: "RC, the tie lexeme, page of 30", project: "RC", lexemes: terms.lexemes[:1], idf: terms.idf[:1], limit: 30},
			{name: "RH, the tie lexeme", project: "RH", lexemes: terms.lexemes[:1], idf: terms.idf[:1]},
			{name: "every project, every term", project: "", lexemes: terms.lexemes, idf: terms.idf},
		} {
			run.name += ", viewer sees " + viewer.name
			run.viewer, run.excluded = viewer.viewer, f.excluded
			runs = append(runs, run)
		}
	}
	return runs
}

// requireHeadsPages holds each statement of statements, in both forms, to the head's page for
// every run, the meaning statements to runs of one project, as the check binds them.
func requireHeadsPages(t *testing.T, database *store.Store, runs []relatedRun, state string) {
	t.Helper()
	ctx := context.Background()
	for _, head := range relatedHeadStatements {
		oracle := head.text(t)
		for _, run := range runs {
			if head.meaning && run.project == "" {
				continue
			}
			want := readStatementAnswer(t, ctx, database, oracle, run.arguments(head), nil)
			for _, form := range []struct {
				name       string
				statements relatedStatements
			}{{"over the post index", relatedOverPostIndex}, {"over the live tables", relatedOverLiveTables}} {
				got := head.answer(t, ctx, database, head.of(form.statements), run)
				if !slices.Equal(got.uncapped, want.uncapped) {
					t.Errorf("%s: %s %s, %s, answered\n%s\nwant the head's\n%s", state, head.name, form.name, run.name,
						strings.Join(got.uncapped, "\n"), strings.Join(want.uncapped, "\n"))
				}
			}
		}
	}
}

// relatedMeaningWindows writes, in project RC of database, a vector near queryVector for issue
// RC-1, and an ask on RC-2 and a message on RC-12 that hold none of relatedFixtureTerms, each with a
// window near queryVector, and answers the three items: what the scoped meaning statement's issue,
// ask and message arms find by meaning alone in the tie lexeme's runs.
func relatedMeaningWindows(t *testing.T, database *store.Store) []string {
	t.Helper()
	ctx := context.Background()
	identity := (&fakeEmbedder{}).Identity()
	tag, err := database.Pool.Exec(ctx, `update embeddings set embedding = $1::vector, model = $2, project_key = 'RC', embedded_hash = content_hash,
		embedded_at = now() where kind = 'issue' and id = 'RC-1'`, embed.Literal(angledVector(0.9, 2)), identity)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("give RC-1 a vector: %v (%d rows)", err, tag.RowsAffected())
	}
	author := `{"kind":"user","id":"alice"}`
	var ask, message string
	if err := database.Pool.QueryRow(ctx, `insert into asks (issue_key, author, question, state) values ('RC-2', $1, 'Which pebbles came first?', 'open')
		returning id::text`, author).Scan(&ask); err != nil {
		t.Fatalf("seed the ask: %v", err)
	}
	if err := database.Pool.QueryRow(ctx, `insert into messages (issue_key, author, body) values ('RC-12', $1, 'The pebbles are sorted.')
		returning id::text`, author).Scan(&message); err != nil {
		t.Fatalf("seed the message: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into embeddings (kind, id, project_key, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at, covers)
		values ('ask_part', 'ask/' || $1 || '#w1', 'RC', 'A window', 'h1', 'h1', $3::vector, $5, now(), array['b1']),
		       ('message_block', 'message/' || $2 || '#w1', 'RC', 'A window', 'h1', 'h1', $4::vector, $5, now(), array['b1'])
		on conflict (kind, id) do update set embedding = excluded.embedding, model = excluded.model, project_key = excluded.project_key`,
		ask, message, embed.Literal(angledVector(0.85, 3)), embed.Literal(angledVector(0.8, 4)), identity); err != nil {
		t.Fatalf("seed the ask's and the message's windows: %v", err)
	}
	return []string{"issue/RC-1", "ask/" + ask, "message/" + message}
}

// The check's statements, in both forms, answer the head's statement's page, row for row, on the
// generated corpus (relatedCoordinationFixture): every row, with its score, the total and the
// reachable. The pages hold each kind, the tie groups at the page's boundary, so the comparison
// decides the tie step; RH's check for a viewer who does not see RH answers nothing. The meaning
// statements' pages hold an item each of the issue, ask and message arms finds by meaning alone,
// so the comparison decides the rows the walks hand to the page too.
func TestTheRelatedStatementsAnswerTheHeadsPages(t *testing.T) {
	t.Parallel()
	fixture := newRelatedCoordinationFixture(t)
	nearest := relatedMeaningWindows(t, fixture.database)
	runs := fixture.runs()
	requireHeadsPages(t, fixture.database, runs, "the generated corpus")

	ctx := context.Background()
	kinds := map[string]bool{}
	for _, run := range runs[:3] {
		for _, item := range readStatementAnswer(t, ctx, fixture.database, relatedHeadStatements[0].text(t), run.arguments(relatedHeadStatements[0]), nil).items {
			kinds[strings.SplitN(item, "/", 2)[0]] = true
		}
	}
	if len(kinds) != 5 {
		t.Fatalf("the head's pages hold the kinds %v; want all five, so every arm is compared", kinds)
	}
	wide := runs[2]
	meaning := relatedHeadStatements[2]
	if items := readStatementAnswer(t, ctx, fixture.database, meaning.text(t), wide.arguments(meaning), nil).items; !slices.Equal(
		slices.DeleteFunc(slices.Clone(nearest), func(item string) bool { return !slices.Contains(items, item) }), nearest) {
		t.Fatalf("the head's %s, %s, answered %v; want %v among them, found by meaning alone", meaning.name, wide.name, items, nearest)
	}
	at := slices.IndexFunc(runs, func(run relatedRun) bool { return run.project == "RH" && run.viewer.Restricted })
	if at < 0 {
		t.Fatal("no run checks RH for a viewer who does not see it")
	}
	hidden := runs[at]
	if items := readStatementAnswer(t, ctx, fixture.database, relatedKeywordQuery, hidden.arguments(relatedHeadStatements[0]), nil).items; len(items) != 0 {
		t.Fatalf("%s answered %v; want nothing of a project the viewer does not see", hidden.name, items)
	}
}

// The check's meaning search walks its meaning arms in a statement of their own before the
// statement that reads its keywords, in one REPEATABLE READ transaction. The test holds
// search_chunks, which of the two only the keyword CTEs read (doc_chunk_hits), so the
// second statement waits on it; by then the walks have read embeddings, whose lock the
// transaction holds to its end, and a walk inside or after the keyword statement would not have.
// While it waits, the issue only the keyword arm answers is renamed and the hold released: the page
// answers the issue's title as it stood when the walks read, the transaction's one snapshot.
func TestTheRelatedMeaningSearchWalksBeforeItReadsItsKeywordsInOneSnapshot(t *testing.T) {
	t.Parallel()
	const word = "obsidian"
	const nearTitle, nearSpec = "Nightly backups overrun their window", "The backup job runs past six in the morning."
	const keywordTitle = "The " + word + " core samples"
	embedder := &fakeEmbedder{vectors: map[string][]float32{issueEmbeddingText(nearTitle, nearSpec): angledVector(0.9, 2)}}
	handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder, searchItemsWorkerRuns: true})
	srv := directServer(deps)
	ctx := context.Background()
	createSuggestionProject(t, handler, "RORD")
	near := createSearchIssue(t, handler, "RORD", nearTitle, nearSpec)
	keyword := createSearchIssue(t, handler, "RORD", keywordTitle, "")
	processAllPending(t, database, embedder)
	drainSearchItems(t, ctx, database)

	hold, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the hold: %v", err)
	}
	defer func() { _ = hold.Rollback(ctx) }()
	if _, err := hold.Exec(ctx, `lock table search_chunks in access exclusive mode`); err != nil {
		t.Fatalf("hold search_chunks: %v", err)
	}
	type searched struct {
		response displaymodel.SearchResponse
		err      error
	}
	answered := make(chan searched, 1)
	go func() {
		picked := relatedTerms{Terms: []relatedTerm{{Lexeme: word, IDF: 3}}, TSQuery: "'" + word + "'"}
		response, err := srv.relatedMeaningSearch(ctx, "RORD", everyProjectViewer, picked, queryVector(), nil)
		answered <- searched{response, err}
	}()
	awaitLockWaits(t, ctx, database, "the check's keyword statement to wait on search_chunks", func(waiting func(like string) int) bool {
		return waiting("%doc_chunk_hits as materialized%") == 1
	})
	var walked bool
	if err := database.Pool.QueryRow(ctx, `select exists (
		select from pg_locks w join pg_locks e on e.pid = w.pid
		 where w.database = (select oid from pg_database where datname = current_database()) and w.relation = 'search_chunks'::regclass
		   and not w.granted and e.database = w.database and e.relation = 'embeddings'::regclass and e.granted)`).Scan(&walked); err != nil {
		t.Fatalf("read the waiting transaction's locks: %v", err)
	}
	if !walked {
		t.Fatal("the statement that reads the keywords waits in a transaction that has read no embeddings; want the walks run before it")
	}
	if _, err := hold.Exec(ctx, `update issues set title = 'Renamed while the check waits' where key = $1`, keyword); err != nil {
		t.Fatalf("rename %s: %v", keyword, err)
	}
	if err := hold.Commit(ctx); err != nil {
		t.Fatalf("release the hold: %v", err)
	}
	got := testwait.Receive(t, "the meaning search's answer", answered)
	if got.err != nil {
		t.Fatalf("the meaning search: %v", got.err)
	}
	titles := map[string]string{}
	for _, result := range got.response.Results {
		if result.Kind == "issue" {
			titles[result.ID] = result.Owner.Title
		}
	}
	if _, found := titles[near]; !found || titles[keyword] != keywordTitle {
		t.Fatalf("the page's issues are %v; want %s, found by meaning, and %s titled %q, as the walks' snapshot holds it", titles, near, keyword, keywordTitle)
	}
}

// relatedIssueWalk is the check's scoped meaning walks with the issue walk alone (relatedWalks),
// walking as walk says, so no other walk's gate (searchMeaningWalkCalls) ends the statement before
// the issue walk's.
func relatedIssueWalk(walk searchMeaningWalk) relatedWalks {
	arms := searchMeaningUnindexedKinds | 1<<searchAskKind | 1<<searchMessageKind
	return relatedNumbered(relatedQOpener(relatedMeaningSeen) +
		searchMeaningArms(relatedMeaningSeen, meaningOneProject, searchSince, arms, walk) + `issue_rows as (
  select 1 from meaning_issue
)
select count(*) from issue_rows`)
}

// beginRelatedWalkRead opens a read transaction on database as the check's meaning search opens
// its own (searchScanSettings over searchMeaningScan at searchStatementBound), so it records its
// deadline, searchStatementBound past its start (searchDeadlineSetting), which its walks are gated
// against (searchWalkDeadline), with every path but the index's ordered scan off, so a fixture of a
// few rows walks embeddings_cosine_issue as the check walks it on production's corpus; settings
// follow those.
func beginRelatedWalkRead(t *testing.T, ctx context.Context, database *store.Store, settings ...string) pgx.Tx {
	t.Helper()
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin the walk's transaction: %v", err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.WithoutCancel(ctx)) })
	for _, setting := range append(slices.Concat(searchScanSettings(searchMeaningScan, searchStatementBound), []string{`set local enable_seqscan = off`, `set local enable_sort = off`}), settings...) {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	return tx
}

// meaningTransactionTimeout is the transaction_timeout of a meaning transaction on a server of
// production's bound, a search's or the check's (searchScanSettings), and of beginRelatedWalkRead's.
var meaningTransactionTimeout = store.StatementTimeout(searchStatementBound + searchTransactionMargin)

// unrecordedDeadline empties the deadline a transaction recorded (searchDeadlineSetting), as a
// pooled session leaves it past the transaction that set it, so its walks are gated as those of a
// transaction that records none (searchWalkDeadline). No server transaction runs a long statement
// so: each reads the deadline it records (searchStatementLeft).
var unrecordedDeadline = `select set_config('` + searchDeadlineParameter + `', '', true)`

// walkGate is how long after its transaction's start a walk may last start a call of its index,
// where the transaction's deadline (searchWalkDeadline) is end past its start: the milliseconds
// its gate names (searchWalkLeft).
func walkGate(end time.Duration, call searchWalkCall) int64 {
	return (end - searchWalkLeft(call)).Milliseconds()
}

// awaitTransactionAge waits on Postgres's clock until tx is at least ms old.
func awaitTransactionAge(t *testing.T, ctx context.Context, tx pgx.Tx, ms int64) {
	t.Helper()
	testwait.UntilPolling(t, 10*time.Millisecond, fmt.Sprintf("the walk's transaction to be %d ms old", ms), func() (bool, bool) {
		var past bool
		if err := tx.QueryRow(ctx, `select clock_timestamp() >= transaction_timestamp() + $1::bigint * interval '1 millisecond'`, ms).Scan(&past); err != nil {
			t.Fatalf("read the transaction's clock: %v", err)
		}
		return past, past
	})
}

// runRelatedIssueWalk runs walks on tx in a savepoint, rolled back where the walk fails, and
// answers how many rows embeddings_cosine_issue handed up meanwhile and how the walk ended.
func runRelatedIssueWalk(t *testing.T, ctx context.Context, tx pgx.Tx, walks relatedWalks, plain []any) (int64, error) {
	t.Helper()
	returned := func() int64 {
		var rows int64
		if err := tx.QueryRow(ctx, `select pg_stat_get_xact_tuples_returned('embeddings_cosine_issue'::regclass)`).Scan(&rows); err != nil {
			t.Fatalf("read the rows the issue index handed up: %v", err)
		}
		return rows
	}
	before := returned()
	if _, err := tx.Exec(ctx, `savepoint issue_walk`); err != nil {
		t.Fatalf("open the walk's savepoint: %v", err)
	}
	_, walked := tx.Exec(ctx, walks.text, walks.arguments(plain)...)
	if walked != nil {
		if _, err := tx.Exec(ctx, `rollback to savepoint issue_walk`); err != nil {
			t.Fatalf("roll back the walk's savepoint: %v", err)
		}
	}
	return returned() - before, walked
}

// requireGateEnded fails the test unless err is the statement a walk's gate ended at ms into its
// transaction (meaning_walk_within, walkGate): SQLSTATE 57014, as its bound ends one.
func requireGateEnded(t *testing.T, what string, err error, ms int64) {
	t.Helper()
	if !searchStatementEnded(err) || !strings.Contains(err.Error(), fmt.Sprintf("reached its gate %d ms", ms)) {
		t.Fatalf("%s answered %v; want the statement ended by the gate at %d ms (SQLSTATE 57014)", what, err, ms)
	}
}

// relatedGateWord is the word every check of relatedGateFixture picks.
const relatedGateWord = "obsidian"

// relatedGateFixture is project RGATE with an issue whose vector is near the query and an issue
// holding relatedGateWord, keyword, so a check of the word finds keyword by keywords alone; a
// server whose checks run on a held clock (onHeldClock), so no bound of the check's own ends one,
// and whose log is logged; and the arguments of the check's scoped walks, plain.
type relatedGateFixture struct {
	srv      *server
	database *store.Store
	keyword  string
	plain    []any
	logged   *logBuffer
	identity string
}

func newRelatedGateFixture(t *testing.T) relatedGateFixture {
	t.Helper()
	const nearTitle, nearSpec = "Nightly backups overrun their window", "The backup job runs past six in the morning."
	embedder := &fakeEmbedder{vectors: map[string][]float32{issueEmbeddingText(nearTitle, nearSpec): angledVector(0.9, 2), relatedGateWord: queryVector()}}
	logged, logger := serverLog()
	handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder, searchItemsWorkerRuns: true, logger: logger})
	ctx := context.Background()
	createSuggestionProject(t, handler, "RGATE")
	createSearchIssue(t, handler, "RGATE", nearTitle, nearSpec)
	keyword := createSearchIssue(t, handler, "RGATE", "The "+relatedGateWord+" core samples", "")
	processAllPending(t, database, embedder)
	drainSearchItems(t, ctx, database)
	picked := relatedTerms{Terms: []relatedTerm{{Lexeme: relatedGateWord, IDF: 3}}, TSQuery: "'" + relatedGateWord + "'"}
	plain, err := relatedArguments(ctx, "RGATE", everyProjectViewer, picked, nil, embed.Literal(queryVector()), searchMeaningFloor, embedder.Identity())
	if err != nil {
		t.Fatalf("the walks' arguments: %v", err)
	}
	return relatedGateFixture{srv: onHeldClock(directServer(deps)), database: database, keyword: keyword, plain: plain, logged: logged,
		identity: embedder.Identity()}
}

// checkPastAWalkGate is what a check of relatedGateWord answers whose meaning walks wait on a hold
// of embeddings (holdMeaningStatements), which no statement of their transaction reads before
// them, until that transaction is ms old.
func (f relatedGateFixture) checkPastAWalkGate(t *testing.T, ms int64) *model.Suggestions {
	t.Helper()
	release := holdMeaningStatements(t, f.database)
	answered := checkOnTheSide(f.srv, t.Context(), relatedInput{project: "RGATE", text: relatedGateWord, viewer: fixedRelatedViewer(everyProjectViewer)})
	testwait.UntilPolling(t, 10*time.Millisecond, fmt.Sprintf("the check's walks to wait on embeddings %d ms into their transaction", ms), func() (bool, bool) {
		var past bool
		if err := f.database.Pool.QueryRow(t.Context(), `select coalesce(bool_or(clock_timestamp() >= a.xact_start + $1::bigint * interval '1 millisecond'), false)
			  from pg_stat_activity a join pg_locks l on l.pid = a.pid
			 where a.datname = current_database() and l.database = (select oid from pg_database where datname = current_database())
			   and l.relation = 'embeddings'::regclass and not l.granted and a.query like '%meaning_issue_walk_gate as materialized%'`, ms).Scan(&past); err != nil {
			t.Fatalf("read the waiting walks' transaction start: %v", err)
		}
		return past, past
	})
	release()
	return testwait.Receive(t, "the related check to answer", answered)
}

// requireKeywordsOnlyPastTheGate fails the test unless suggestions list the fixture's keyword issue
// found by keywords alone, marked as a meaning search that did not answer, and the check logged a
// walk's gate at ms ending its meaning search.
func (f relatedGateFixture) requireKeywordsOnlyPastTheGate(t *testing.T, suggestions *model.Suggestions, ms int64) {
	t.Helper()
	if suggestions.Search != relatedKeywordsOnly || suggestions.SearchNote != relatedKeywordsOnlyNote(relatedReasonMeaningTimeout, relatedMeaningAllowance) ||
		!slices.Contains(relatedOwnerKeys(suggestions.Related), f.keyword) {
		t.Fatalf("suggestions = %+v, want %s found by keywords only, marked as a meaning search that did not answer", suggestions, f.keyword)
	}
	if gate := fmt.Sprintf("reached its gate %d ms", ms); !strings.Contains(f.logged.String(), gate) {
		t.Fatalf("the check logged no %q ending its meaning search:\n%s", gate, f.logged.String())
	}
}

// A walk whose transaction has passed its first call's gate (searchMeaningWalkCalls) ends its
// statement before the index's first call, as a statement timeout ends one, and the check answers
// by keywords alone, marked as a meaning search that did not answer. The transactions record their
// deadline, as every search transaction does (searchDeadlineSetting), so the gate is measured from
// it (searchWalkDeadline). The test's own transaction waits on Postgres's clock past the issue
// walk's gate, and the index hands up no row; then a check runs its walks once their transaction is
// past the gate.
func TestARelatedMeaningWalkPastItsFirstCallGateCallsNoIndexAndAnswersByKeywords(t *testing.T) {
	t.Parallel()
	fixture := newRelatedGateFixture(t)
	ctx := context.Background()
	first := walkGate(searchStatementBound, searchMeaningWalkCalls["meaning_issue"].check.first)
	walks := relatedIssueWalk(searchMeaningWalkOfTheCheck)

	tx := beginRelatedWalkRead(t, ctx, fixture.database)
	var plan string
	if err := tx.QueryRow(ctx, "explain (format json) "+walks.text, walks.arguments(fixture.plain)...).Scan(&plan); err != nil {
		t.Fatalf("explain the issue walk: %v", err)
	}
	if !strings.Contains(plan, `"embeddings_cosine_issue"`) {
		t.Fatalf("the issue walk's plan reads no embeddings_cosine_issue, so its gate decides nothing:\n%s", plan)
	}
	awaitTransactionAge(t, ctx, tx, first)
	returned, walked := runRelatedIssueWalk(t, ctx, tx, walks, fixture.plain)
	if returned != 0 {
		t.Fatalf("the issue walk's index handed up %d rows past its first call's gate; want none", returned)
	}
	requireGateEnded(t, "the issue walk past its first call's gate", walked, first)
	// The walk keeps its lock on embeddings until this transaction ends, and the check's hold waits
	// for it.
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("end the walk's transaction: %v", err)
	}

	fixture.requireKeywordsOnlyPastTheGate(t, fixture.checkPastAWalkGate(t, first), first)
}

// A walk whose transaction records no deadline and sets no transaction_timeout is gated at the
// server's 5 s from its start (searchWalkDeadline), not let through: past its first call's gate the
// index hands up no row and the walk ends its statement as a statement timeout ends one. A check's
// meaning transaction records its deadline whatever its other settings, so one that sets no
// transaction_timeout is gated at that deadline and answers by keywords alone, marked as a meaning
// search that did not answer.
func TestARelatedMeaningWalkWhoseTransactionSetsNoBoundIsGatedAtTheServersFiveSeconds(t *testing.T) {
	// Not parallel: it writes the package variable searchMeaningScan.
	fixture := newRelatedGateFixture(t)
	ctx := context.Background()
	const unbounded = `set local transaction_timeout = 0`
	first := walkGate(searchTransactionEnd, searchMeaningWalkCalls["meaning_issue"].check.first)

	tx := beginRelatedWalkRead(t, ctx, fixture.database, unbounded, unrecordedDeadline)
	awaitTransactionAge(t, ctx, tx, first)
	returned, walked := runRelatedIssueWalk(t, ctx, tx, relatedIssueWalk(searchMeaningWalkOfTheCheck), fixture.plain)
	if returned != 0 {
		t.Fatalf("the issue walk of a transaction with no transaction_timeout handed up %d rows past its first call's gate at %d ms; want none", returned, first)
	}
	requireGateEnded(t, "the issue walk of a transaction with no transaction_timeout", walked, first)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("end the walk's transaction: %v", err)
	}

	healthy := searchMeaningScan
	searchMeaningScan = append(slices.Clip(healthy), unbounded)
	testcleanup.Add(t, func() { searchMeaningScan = healthy })
	recorded := walkGate(searchStatementBound, searchMeaningWalkCalls["meaning_issue"].check.first)
	fixture.requireKeywordsOnlyPastTheGate(t, fixture.checkPastAWalkGate(t, recorded), recorded)
}

// A walk whose transaction records no deadline is gated at its start plus its transaction_timeout
// (searchWalkDeadline), before the server's 5 s: past its first call's gate the index hands up no
// row and the walk ends its statement as a statement timeout ends one.
func TestARelatedMeaningWalkWhoseTransactionRecordsNoDeadlineIsGatedAtItsTransactionTimeout(t *testing.T) {
	t.Parallel()
	fixture := newRelatedGateFixture(t)
	ctx := context.Background()
	first := walkGate(meaningTransactionTimeout, searchMeaningWalkCalls["meaning_issue"].check.first)

	tx := beginRelatedWalkRead(t, ctx, fixture.database, unrecordedDeadline)
	awaitTransactionAge(t, ctx, tx, first)
	returned, walked := runRelatedIssueWalk(t, ctx, tx, relatedIssueWalk(searchMeaningWalkOfTheCheck), fixture.plain)
	if returned != 0 {
		t.Fatalf("the issue walk of a transaction that records no deadline handed up %d rows past its first call's gate at %d ms; want none", returned, first)
	}
	requireGateEnded(t, "the issue walk of a transaction that records no deadline", walked, first)
}

// A walk whose transaction passes the gate of the call that would resume it
// (searchMeaningWalkCalls) after its first call ends its statement on a row that call handed up, so
// the index makes no second call (requireIssueWalkEndsAtItsResumeGate), and the check answers by
// keywords alone, marked as a meaning search that did not answer, once its walks' transaction is
// past the resume gate and short of the first call's.
func TestARelatedMeaningWalkPastItsResumeGateMakesNoFurtherCallAndAnswersByKeywords(t *testing.T) {
	t.Parallel()
	fixture := newRelatedGateFixture(t)
	resumed := requireIssueWalkEndsAtItsResumeGate(t, fixture, searchMeaningWalkOfTheCheck)
	fixture.requireKeywordsOnlyPastTheGate(t, fixture.checkPastAWalkGate(t, resumed), resumed)
}

// requireIssueWalkEndsAtItsResumeGate fails the test unless the issue walk of fixture's project,
// walking as walk says (relatedIssueWalk), in a transaction that records its deadline as a meaning
// transaction does (beginRelatedWalkRead, with settings after it) and is past the walk's resume
// gate and short of its first call's, hands up some of its first call's rows and no more and ends
// its statement at the resume gate; it answers that gate, in milliseconds into the transaction.
// The transaction reads the index ten rows a call (hnsw.ef_search), past thirty issues of another
// project nearer the query than the one the walk keeps. The resume gate comes before the first
// call's: a resumed call reads more of the graph than a first call. The walk runs once first, with
// both gates open, so its run past the resume gate plans on catalogs its session has already read
// and reaches the index before the first call's gate, which a search of the present's issue walk
// sets soon after its resume gate (searchMeaningWalkCalls).
func requireIssueWalkEndsAtItsResumeGate(t *testing.T, fixture relatedGateFixture, walk searchMeaningWalk, settings ...string) int64 {
	t.Helper()
	ctx := context.Background()
	const nearer, perCall = 30, 10
	for i := range nearer {
		if _, err := fixture.database.Pool.Exec(ctx, `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, project_key)
			values ('issue', $1, '', 'nearer', 'nearer', $2, $3::vector, now(), 'ROTHER')`,
			fmt.Sprintf("ROTHER-%d", i+1), fixture.identity, embed.Literal(angledVector(0.95, 10+i))); err != nil {
			t.Fatalf("store a nearer issue of another project: %v", err)
		}
	}
	calls := searchMeaningWalkCalls["meaning_issue"].of(walk)
	first, resumed := walkGate(searchStatementBound, calls.first), walkGate(searchStatementBound, calls.resumed)
	if resumed >= first {
		t.Fatalf("the issue walk's resume gate (%d ms) is not before its first call's (%d ms), so no transaction is between them", resumed, first)
	}
	tx := beginRelatedWalkRead(t, ctx, fixture.database, append(slices.Clip(settings), fmt.Sprintf("set local hnsw.ef_search = %d", perCall))...)
	walks := relatedIssueWalk(walk)
	if _, err := runRelatedIssueWalk(t, ctx, tx, walks, fixture.plain); err != nil {
		t.Fatalf("the issue walk with both its gates open: %v", err)
	}
	awaitTransactionAge(t, ctx, tx, resumed)
	returned, walked := runRelatedIssueWalk(t, ctx, tx, walks, fixture.plain)
	if returned > perCall {
		t.Fatalf("the issue walk's index handed up %d rows past its resume gate; want at most its first call's %d", returned, perCall)
	}
	if returned == 0 {
		t.Fatalf("the issue walk's index handed up no row, so its first call's gate (%d ms) ended it, not its resume gate (%d ms): %v", first, resumed, walked)
	}
	requireGateEnded(t, "the issue walk past its resume gate", walked, resumed)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("end the walk's transaction: %v", err)
	}
	return resumed
}

// itemCoordination is the coordination sum of the item kind/id on the lexemes of run, summed in
// their order, read off its search_items vector, which is the vector each arm matches.
func itemCoordination(t *testing.T, database *store.Store, item string, run relatedRun) float64 {
	t.Helper()
	kind, id, _ := strings.Cut(item, "/")
	var coordination float64
	if err := database.Pool.QueryRow(context.Background(), `select coalesce(sum(w.idf order by w.ord), 0)
		  from search_items s cross join unnest($3::text[], $4::float8[]) with ordinality w(lexeme, idf, ord)
		 where s.kind = $1 and s.id = $2 and s.search @@ quote_literal(w.lexeme)::tsquery`, kind, id, run.lexemes, run.idf).Scan(&coordination); err != nil {
		t.Fatalf("read the coordination sum of %s: %v", item, err)
	}
	return coordination
}

// itemsOfKind is items' items of kind, in their order.
func itemsOfKind(items []string, kind string) []string {
	var of []string
	for _, item := range items {
		if strings.HasPrefix(item, kind+"/") {
			of = append(of, item)
		}
	}
	return of
}

// With a tie bound of one row, the keyword statement marks its answer capped, and its page, read
// deep enough to hold every match of each kind, differs from the head's only in the order of rows
// whose coordination sums are equal: each kind lists the same items, and where its list and the
// head's name different items at a place, the two hold the same sum. The control is the fallback's
// own: with T ordering each tie group against recency, the one-row bound's order differs from the
// head's somewhere, and the check's own bound (relatedTieLimit) answers the head's page with capped
// false.
func TestARelatedTieStepPastItsBoundMarksItsAnswerAndReordersOnlyATie(t *testing.T) {
	t.Parallel()
	fixture := newRelatedCoordinationFixture(t)
	ctx := context.Background()
	head := relatedHeadStatements[0]
	run := relatedRun{name: "RC, the tie lexeme", project: "RC", viewer: everyProjectViewer,
		lexemes: relatedFixtureTerms.lexemes[:1], idf: relatedFixtureTerms.idf[:1], limit: 200}
	want := readStatementAnswer(t, ctx, fixture.database, head.text(t), run.arguments(head), nil)
	capped := func(statement string) bool {
		t.Helper()
		var marked bool
		runSearchStatement(t, ctx, fixture.database, statement, run.arguments(head), nil, func(row pgx.CollectableRow) error {
			values, err := row.Values()
			if err == nil {
				marked, _ = values[len(values)-1].(bool)
			}
			return err
		})
		return marked
	}
	exact := readStatementAnswer(t, ctx, fixture.database, relatedKeywordQuery, run.arguments(head), nil)
	if !slices.Equal(exact.uncapped, want.uncapped) || capped(relatedKeywordQuery) {
		t.Fatalf("the check's own bound answered\n%s\ncapped %t; want the head's page uncapped\n%s",
			strings.Join(exact.uncapped, "\n"), capped(relatedKeywordQuery), strings.Join(want.uncapped, "\n"))
	}

	oneRow := newRelatedStatements(true, relatedTieBound{rows: 1, bytes: 1 << 20})
	got := readStatementAnswer(t, ctx, fixture.database, oneRow.keyword.plain, run.arguments(head), nil)
	if !capped(oneRow.keyword.plain) {
		t.Fatalf("the one-row bound answered capped false; want true:\n%s", strings.Join(got.rows, "\n"))
	}
	if got.total != want.total || got.reachable != want.reachable {
		t.Fatalf("the one-row bound counted %d matches and %d reachable; want the head's %d and %d", got.total, got.reachable, want.total, want.reachable)
	}
	reordered := 0
	for _, kind := range searchIndexedKinds {
		gotKind, wantKind := itemsOfKind(got.items, kind), itemsOfKind(want.items, kind)
		if len(wantKind) < 2 {
			t.Fatalf("the head lists %d %s rows of the tie lexeme; want a tie group", len(wantKind), kind)
		}
		gotSet, wantSet := slices.Clone(gotKind), slices.Clone(wantKind)
		slices.Sort(gotSet)
		slices.Sort(wantSet)
		if !slices.Equal(gotSet, wantSet) {
			t.Fatalf("the one-row bound lists the %s rows %v; want the head's %v", kind, gotKind, wantKind)
		}
		for place := range wantKind {
			if gotKind[place] == wantKind[place] {
				continue
			}
			reordered++
			if a, b := itemCoordination(t, fixture.database, gotKind[place], run), itemCoordination(t, fixture.database, wantKind[place], run); a != b {
				t.Errorf("at %s place %d the one-row bound lists %s (sum %v) and the head %s (sum %v): a row moved outside its tie",
					kind, place+1, gotKind[place], a, wantKind[place], b)
			}
		}
	}
	if reordered == 0 {
		t.Fatal("the one-row bound ordered every tie as T does, so the comparison decided nothing")
	}
}

// The meaning statements rank every tied keyword row by its vector, whatever the tie bound: they
// fuse each kind's keyword places to $7 (relatedMeaningDepth), so a tied row's place moves its own
// score and its neighbours'. Under a one-row bound, which caps the keyword statement's answer, each
// answers the head's page row for row, score for score, uncapped.
func TestTheRelatedMeaningStatementsRankEveryTiedKeywordRowAsTheHeadDoes(t *testing.T) {
	t.Parallel()
	fixture := newRelatedCoordinationFixture(t)
	ctx := context.Background()
	bound := relatedTieBound{rows: 1, bytes: 1 << 20}
	tie := relatedRun{name: "RC, the tie lexeme", project: "RC", viewer: everyProjectViewer,
		lexemes: relatedFixtureTerms.lexemes[:1], idf: relatedFixtureTerms.idf[:1]}
	keyword := newRelatedStatements(true, bound).keyword.plain
	var capped bool
	runSearchStatement(t, ctx, fixture.database, keyword, tie.arguments(relatedHeadStatements[0]), nil, func(row pgx.CollectableRow) error {
		values, err := row.Values()
		if err == nil {
			capped, _ = values[len(values)-1].(bool)
		}
		return err
	})
	if !capped {
		t.Fatal("the one-row bound left the keyword statement uncapped, so it reaches no tie the meaning statements read")
	}
	for _, head := range relatedHeadStatements {
		if !head.meaning {
			continue
		}
		oracle := head.text(t)
		for _, run := range fixture.runs() {
			if run.project == "" {
				continue
			}
			want := readStatementAnswer(t, ctx, fixture.database, oracle, run.arguments(head), nil)
			for _, posts := range []bool{true, false} {
				got := head.answer(t, ctx, fixture.database, head.of(newRelatedStatements(posts, bound)), run)
				if !slices.Equal(got.rows, want.rows) {
					t.Errorf("%s under a one-row tie bound (posts %t), %s, answered\n%s\nwant the head's\n%s", head.name, posts, run.name,
						strings.Join(got.rows, "\n"), strings.Join(want.rows, "\n"))
				}
			}
		}
	}
}

// relatedCutoverStates are the states of the document search cutover row: before the fill, the
// fill done, the fill done and cut over, and a rollback's rebuild begun after the cutover. Only the
// third lets the document arm skip the legacy rows (documentSearchLegacyRead).
var relatedCutoverStates = []struct {
	name, set string
	legacy    bool
}{
	{"before the fill", `update search_chunk_cutover set filled_at = null, cut_at = null, rebuild_started_at = null where family = 'document'`, true},
	{"the fill done", `update search_chunk_cutover set filled_at = now(), cut_at = null, rebuild_started_at = null where family = 'document'`, true},
	{"the fill done and cut over", `update search_chunk_cutover set filled_at = now(), cut_at = now(), rebuild_started_at = null where family = 'document'`, false},
	{"a rebuild begun after the cutover", `update search_chunk_cutover set filled_at = now(), cut_at = now(), rebuild_started_at = now() where family = 'document'`, true},
}

// In each state of the cutover row the statements answer the head's pages, the behind document read
// from its document_search row wherever the state lets one be read. Cut over, the fixture's states
// are put back at their versions first, as the fill leaves them. The control plants a document_search
// row newer than its document's state while cut over, which no writer leaves then: the head reads
// the document from that row and lists it for a word only that row holds, and the statements, which
// skip the legacy rows in that state alone, do not; in the next state, a rebuild begun, they read it
// again and list it.
func TestTheRelatedDocumentArmSkipsTheLegacyRowsOnlyAfterTheFillAndTheCutover(t *testing.T) {
	t.Parallel()
	fixture := newRelatedCoordinationFixture(t)
	ctx := context.Background()
	exec := func(what, statement string, arguments ...any) {
		t.Helper()
		if _, err := fixture.database.Pool.Exec(ctx, statement, arguments...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	runs := fixture.runs()
	for _, state := range relatedCutoverStates {
		if !state.legacy {
			exec("put every state back at its version", `update search_chunk_state set number = abs(number) where kind = 'document'`)
		}
		exec(state.name, state.set)
		requireHeadsPages(t, fixture.database, runs, state.name)
	}

	head := relatedHeadStatements[0]
	planted := relatedRun{name: "RC, the planted word", project: "RC", viewer: everyProjectViewer,
		lexemes: []string{"obsidian"}, idf: []float64{3}}
	exec("plant a document_search row newer than its state", `update document_search set number = number + 1, search = to_tsvector('english', 'obsidian')
		where artifact_id = $1::uuid`, fixture.behind)
	listsBehind := func(statement string) bool {
		return slices.Contains(readStatementAnswer(t, ctx, fixture.database, statement, planted.arguments(head), nil).items, "document/"+fixture.behind)
	}
	for _, state := range relatedCutoverStates[2:] {
		exec(state.name, state.set)
		if !listsBehind(head.text(t)) {
			t.Fatalf("%s: the head does not list the document read from its planted row, so the control decides nothing", state.name)
		}
		if got := listsBehind(relatedKeywordQuery); got != state.legacy {
			t.Errorf("%s: the keyword statement lists the document read from its planted row %t; want %t", state.name, got, state.legacy)
		}
	}
}

// The comment, ask and message arms leave out what the head's leave out, row for row, totals with
// them, read from search_items before the worker has drained a delete as after: a deleted comment
// and a deleted message (the fixture's, drained, and one more of each deleted after the drain), a
// comment and an ask whose rows are removed after the drain, which search_items still holds until
// it, every item of a project the viewer does not see (RH for relatedRestrictedViewer), and an
// item reserved for its author, which the store refuses on every kind the arms read
// (graphstore.CheckVisibilityAdmitted)
// and admits on the kinds it reserves (the control of that refusal). The control of the comparison
// plants a comment's node reserved for another author around the store's refusal: the head reads
// graph_nodes for every row and leaves that comment out, the statements' gate reads no node of a
// kind the store refuses and list it, so the pages differ there and only there.
func TestTheRelatedPostArmsLeaveOutWhatTheHeadLeavesOut(t *testing.T) {
	t.Parallel()
	fixture := newRelatedCoordinationFixture(t)
	ctx := context.Background()
	exec := func(what, statement string, arguments ...any) {
		t.Helper()
		if _, err := fixture.database.Pool.Exec(ctx, statement, arguments...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	for _, kind := range []string{"issue", "artifact", graphstore.KindComment, "ask", "message"} {
		if err := graphstore.CheckVisibilityAdmitted(kind, "x", graphstore.VisibilityAuthor); err == nil {
			t.Fatalf("the store admits %s reserved for its author; the gate the statements read is exact only where it refuses it", kind)
		}
	}
	reserved := graphstore.AuthorOnlyKinds()
	if len(reserved) == 0 || graphstore.CheckVisibilityAdmitted(reserved[0], "x", graphstore.VisibilityAuthor) != nil {
		t.Fatalf("the store admits no kind reserved for its author (%v), so its refusal above decides nothing", reserved)
	}
	exec("delete a comment and a message after the drain", `with c as (
			update comments set body = '', suggestion = null, deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}'
			 where id = (select id from comments where body like 'Board note: garnet garnet garnet%' order by length(body) limit 1) returning id)
		update messages set body = '', deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}'
		 where id = (select id from messages where body like 'Message: garnet garnet%' order by length(body) limit 1)`)
	var removedComment, removedAsk string
	if err := fixture.database.Pool.QueryRow(ctx, `with c as (
			delete from comments where id = (select id from comments where body like 'Board note: garnet garnet garnet garnet%' order by length(body) limit 1)
			returning id::text),
		k as (delete from asks where id = (select id from asks where question like 'Count the garnet garnet garnet?%' limit 1) returning id::text)
		select (select id from c), (select id from k)`).Scan(&removedComment, &removedAsk); err != nil {
		t.Fatalf("remove a comment and an ask after the drain: %v", err)
	}
	var queued, stillIndexed int
	if err := fixture.database.Pool.QueryRow(ctx, `select (select count(*) from search_items_queue),
		(select count(*) from search_items where (kind, id) in (('comment', $1), ('ask', $2)))`, removedComment, removedAsk).Scan(&queued, &stillIndexed); err != nil ||
		queued == 0 || stillIndexed != 2 {
		t.Fatalf("search_items_queue holds %d rows and search_items %d of the removed comment and ask (%v); want the removals not yet drained",
			queued, stillIndexed, err)
	}
	requireHeadsPages(t, fixture.database, fixture.runs(), "a delete not yet drained")
	drainSearchItems(t, ctx, fixture.database)
	requireHeadsPages(t, fixture.database, fixture.runs(), "every delete drained")

	head := relatedHeadStatements[0]
	run := relatedRun{name: "RC, the tie lexeme", project: "RC", viewer: everyProjectViewer,
		lexemes: relatedFixtureTerms.lexemes[:1], idf: relatedFixtureTerms.idf[:1], limit: 200}
	var reservedComment string
	if err := fixture.database.Pool.QueryRow(ctx, `select id::text from comments where body like 'Board note: %' and deleted_at is null
		order by length(body) desc limit 1`).Scan(&reservedComment); err != nil {
		t.Fatalf("read the comment to reserve: %v", err)
	}
	exec("reserve the comment's node for another author around the store", `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('comment', $1, 'comment', 'author', 'live', now(), '{"kind":"user","id":"other-author"}', 0)
		on conflict (kind, id) do update set visibility = 'author', made_by = excluded.made_by`, reservedComment)
	want := readStatementAnswer(t, ctx, fixture.database, head.text(t), run.arguments(head), nil).items
	got := readStatementAnswer(t, ctx, fixture.database, relatedKeywordQuery, run.arguments(head), nil).items
	item := "comment/" + reservedComment
	if slices.Contains(want, item) || !slices.Contains(got, item) {
		t.Fatalf("with a comment's node planted reserved for another author the head lists %t of it and the statement %t; want false and true",
			slices.Contains(want, item), slices.Contains(got, item))
	}
	for _, kind := range searchIndexedKinds {
		gotKind := slices.DeleteFunc(itemsOfKind(got, kind), func(other string) bool { return other == item })
		if wantKind := itemsOfKind(want, kind); !slices.Equal(gotKind, wantKind) {
			t.Errorf("with the planted comment left aside, the statement lists the %s rows\n%v\nwant the head's\n%v", kind, gotKind, wantKind)
		}
	}
}

// relatedLagWord is a word only the comments of the lag tests hold.
const relatedLagWord = "obsidian"

// relatedLagSearch is the check's keyword search of RLAG for relatedLagWord, as the check runs it
// (relatedKeywordSearch), and whether its page lists comment.
func relatedLagSearch(t *testing.T, srv *server, comment string) bool {
	t.Helper()
	picked := relatedTerms{Terms: []relatedTerm{{Lexeme: relatedLagWord, IDF: 3}}, TSQuery: "'" + relatedLagWord + "'"}
	response, err := srv.relatedKeywordSearch(t.Context(), "RLAG", everyProjectViewer, picked, nil)
	if err != nil {
		t.Fatalf("the check's keyword search: %v", err)
	}
	for _, result := range response.Results {
		if result.Kind == "comment" && result.ID == comment {
			return true
		}
	}
	return false
}

// postRelatedLagComment posts a comment holding relatedLagWord on issue through the route, which
// queues its search_items row for the worker, and answers its id.
func postRelatedLagComment(t *testing.T, handler http.Handler, issue string) string {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body": "The " + relatedLagWord + " core is cracked.",
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("post the comment: status=%d body=%s", response.Code, response.Body.String())
	}
	var comment struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &comment); err != nil || comment.ID == "" {
		t.Fatalf("read the comment's id from %s: %v", response.Body.String(), err)
	}
	return comment.ID
}

// A comment just posted is missing from the check's page until the search items worker has drained
// it into search_items, and listed once it has: a server whose process runs the worker drains
// nothing before the check (Deps.SearchItemsWorkerRuns). The control is the live tables' form
// (relatedOverLiveTables), which lists it before the drain, so the miss is the lag and nothing else.
func TestARelatedCheckFindsAJustPostedCommentOnlyOnceTheWorkerHasDrainedIt(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{searchItemsWorkerRuns: true})
	srv := directServer(deps)
	createSuggestionProject(t, handler, "RLAG")
	issue := createSearchIssue(t, handler, "RLAG", "Core samples", "")
	ctx := context.Background()
	drainSearchItems(t, ctx, database)
	comment := postRelatedLagComment(t, handler, issue)

	if relatedLagSearch(t, srv, comment) {
		t.Fatal("the check lists the comment before the worker has drained it; want it missing until then")
	}
	live := readStatementAnswer(t, ctx, database, relatedOverLiveTables.keyword.plain, relatedRun{project: "RLAG", viewer: everyProjectViewer,
		lexemes: []string{relatedLagWord}, idf: []float64{3}}.arguments(relatedHeadStatements[0]), nil)
	if !slices.Contains(live.items, "comment/"+comment) {
		t.Fatalf("the live tables' form lists %v before the drain; want the comment, so the miss is the lag", live.items)
	}
	drainSearchItems(t, ctx, database)
	if !relatedLagSearch(t, srv, comment) {
		t.Fatal("the check does not list the comment once the worker has drained it")
	}
}

// Until the small items' partial GIN serves (store.SearchItemsSmallForm: the index valid and the
// item fill done) the check reads its comment, ask and message arms from the live tables
// (relatedOverLiveTables), so a comment just posted is listed before any drain; with the index built
// and the fill not done it still does; once both hold it reads search_items, so the next comment is
// missing until the drain, and the server reads the catalog no more (relatedPostsIndexed).
func TestARelatedCheckReadsThePostsFromTheLiveTablesUntilTheSmallItemsIndexServes(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{searchItemsWorkerRuns: true})
	srv := directServer(deps)
	createSuggestionProject(t, handler, "RLAG")
	issue := createSearchIssue(t, handler, "RLAG", "Core samples", "")
	ctx := context.Background()
	drainSearchItems(t, ctx, database)
	at := slices.IndexFunc(store.SearchIndexes(), func(index store.SearchIndex) bool { return index.Name == store.SearchItemsSmallSearchIndex })
	if at < 0 {
		t.Fatalf("store.SearchIndexes holds no %s", store.SearchItemsSmallSearchIndex)
	}
	dropSearchIndex(t, database, store.SearchItemsSmallSearchIndex)
	fill := func(done string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `update search_chunk_cutover set filled_at = `+done+` where family = 'item'`); err != nil {
			t.Fatalf("set the item fill's filled_at to %s: %v", done, err)
		}
	}
	fill("null")

	first := postRelatedLagComment(t, handler, issue)
	if indexed, err := srv.relatedPostsIndexed(ctx); err != nil || indexed {
		t.Fatalf("with the partial GIN dropped relatedPostsIndexed answered %t (%v); want false", indexed, err)
	}
	if !relatedLagSearch(t, srv, first) {
		t.Fatal("with the partial GIN dropped the check does not list a comment just posted; want the live tables' arms")
	}
	buildSearchIndex(t, database, store.SearchIndexes()[at])
	if indexed, err := srv.relatedPostsIndexed(ctx); err != nil || indexed {
		t.Fatalf("with the partial GIN built and the item fill not done relatedPostsIndexed answered %t (%v); want false", indexed, err)
	}

	fill("now()")
	second := postRelatedLagComment(t, handler, issue)
	if relatedLagSearch(t, srv, second) {
		t.Fatal("with the partial GIN built and the item fill done the check lists a comment the worker has not drained; want search_items' arms")
	}
	if !srv.relatedPostsRead.Load() {
		t.Fatal("the server did not keep that the partial GIN serves")
	}
	drainSearchItems(t, ctx, database)
	if !relatedLagSearch(t, srv, second) {
		t.Fatal("the check does not list the comment once the worker has drained it")
	}
}

// relatedPlanNode is what the plan controls read of one node of an EXPLAIN (ANALYZE) plan.
type relatedPlanNode struct {
	NodeType    string            `json:"Node Type"`
	Relation    string            `json:"Relation Name"`
	Function    string            `json:"Function Name"`
	SubplanName string            `json:"Subplan Name"`
	ActualLoops float64           `json:"Actual Loops"`
	Plans       []relatedPlanNode `json:"Plans"`
}

// relatedVectorTables are the tables whose rows are a document's or a node's: a statement that
// reads them for every candidate reads the vectors and the nodes the coordination CTEs exist not to.
var relatedVectorTables = []string{"artifact_versions", "document_search", "graph_nodes"}

// vectorReadsOutsideTheTieSteps names each node of plan that ran and read one of
// relatedVectorTables inside a CTE other than a tie step's (<kind>_tied, <kind>_tie); the main
// query, the page's text and snippet, may read them for its own rows.
func vectorReadsOutsideTheTieSteps(t *testing.T, plan json.RawMessage) []string {
	t.Helper()
	var root []struct {
		Plan relatedPlanNode `json:"Plan"`
	}
	if err := json.Unmarshal(plan, &root); err != nil || len(root) != 1 {
		t.Fatalf("decode the plan: %v", err)
	}
	var found []string
	var walk func(node relatedPlanNode, cte string)
	walk = func(node relatedPlanNode, cte string) {
		if name, ok := strings.CutPrefix(node.SubplanName, "CTE "); ok {
			cte = name
		}
		if slices.Contains(relatedVectorTables, node.Relation) && node.ActualLoops > 0 && cte != "" &&
			!strings.HasSuffix(cte, "_tied") && !strings.HasSuffix(cte, "_tie") {
			found = append(found, fmt.Sprintf("%s of %s in CTE %s", node.NodeType, node.Relation, cte))
		}
		for _, child := range node.Plans {
			walk(child, cte)
		}
	}
	walk(root[0].Plan, "")
	return found
}

// Cut over, each statement reads no artifact_versions, document_search or graph_nodes row but in
// its tie steps and its page: the coordination sums come from the GIN probes, and the kinds CTE's
// gate reads no node. The control is the head's keyword statement, whose arms read every
// candidate's version under the same walk.
func TestTheRelatedStatementsReadNoVectorTableOutsideTheirTieSteps(t *testing.T) {
	t.Parallel()
	fixture := newRelatedCoordinationFixture(t)
	ctx := context.Background()
	for _, statement := range []string{`update search_chunk_state set number = abs(number) where kind = 'document'`, relatedCutoverStates[2].set, "analyze"} {
		if _, err := fixture.database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	explain := func(statement string, arguments []any) json.RawMessage {
		t.Helper()
		var plan json.RawMessage
		if err := fixture.database.Pool.QueryRow(ctx, "explain (analyze, format json) "+statement, arguments...).Scan(&plan); err != nil {
			t.Fatalf("explain: %v", err)
		}
		return plan
	}
	run := fixture.runs()[0]
	for _, head := range relatedHeadStatements {
		for _, form := range []relatedStatements{relatedOverPostIndex, relatedOverLiveTables} {
			statement, arguments := head.of(form), run.arguments(head)
			if head.meaning {
				plain := run.arguments(relatedHeadStatement{meaning: true})
				if found := vectorReadsOutsideTheTieSteps(t, explain(statement.walks.text, statement.walks.arguments(plain))); len(found) != 0 {
					t.Errorf("%s's walks read outside its tie steps: %v", head.name, found)
				}
				arguments = append(arguments, relatedWalked(t, ctx, fixture.database.Pool, statement.walks, plain))
			}
			if found := vectorReadsOutsideTheTieSteps(t, explain(head.textOf(statement), arguments)); len(found) != 0 {
				t.Errorf("%s reads outside its tie steps: %v", head.name, found)
			}
		}
	}
	if found := vectorReadsOutsideTheTieSteps(t, explain(relatedHeadStatements[0].text(t), run.arguments(relatedHeadStatements[0]))); len(found) == 0 {
		t.Fatal("the walk finds no read of a vector table in the head's keyword statement, so it decides nothing")
	}
}

// relatedByKeyReads are the CTEs of the keyword statement that read rows of relatedByKeyTables by
// their keys, each with the function it reads an array of keys through, "" where it reads its keys
// from a CTE and a plain array: each post kind's live rows, the posts' issues and artifacts, each
// post kind's rows, which join them, and the document band with its issues.
var relatedByKeyReads = map[string]string{
	"comment_live": relatedCommentsByID, "ask_live": relatedAsksByID, "message_live": relatedMessagesByID,
	"post_issues": relatedIssuesByKey, "post_artifacts": "", "comment_rows": "", "ask_rows": "", "message_rows": "",
	"doc_issues": relatedIssuesByKey, "doc_band": "",
}

// relatedByKeyTables are the tables relatedByKeyReads read.
var relatedByKeyTables = []string{"issues", "artifacts", "comments", "asks", "messages"}

// relatedWatchedTables are the tables whose other reads the by-key test holds to their shape: the
// posts, search_items and the graph.
var relatedWatchedTables = []string{"search_items", "comments", "asks", "messages", "graph_nodes", "graph_tuples"}

// relatedPlanShape is what the by-key test reads of a plan: each read of a relatedByKeyTables table
// in a CTE of relatedByKeyReads that ran more than once, the check's functions each such CTE scans,
// the relatedWatchedTables tables a sequential scan reads anywhere, the plan's CTEs, and the sorts
// of each CTE ("" being the statement's own query).
type relatedPlanShape struct {
	rowAtATime []string
	functions  map[string][]string
	seqScans   map[string]bool
	ctes       map[string]bool
	sorts      map[string]int
}

func readRelatedPlanShape(t *testing.T, plan json.RawMessage) relatedPlanShape {
	t.Helper()
	var root []struct {
		Plan relatedPlanNode `json:"Plan"`
	}
	if err := json.Unmarshal(plan, &root); err != nil || len(root) != 1 {
		t.Fatalf("decode the plan: %v", err)
	}
	shape := relatedPlanShape{functions: map[string][]string{}, seqScans: map[string]bool{}, ctes: map[string]bool{}, sorts: map[string]int{}}
	var walk func(node relatedPlanNode, cte string)
	walk = func(node relatedPlanNode, cte string) {
		if name, ok := strings.CutPrefix(node.SubplanName, "CTE "); ok {
			cte = name
			shape.ctes[cte] = true
		}
		if _, byKey := relatedByKeyReads[cte]; byKey {
			if slices.Contains(relatedByKeyTables, node.Relation) && node.ActualLoops > 1 {
				shape.rowAtATime = append(shape.rowAtATime, fmt.Sprintf("%s: %s of %s x%g", cte, node.NodeType, node.Relation, node.ActualLoops))
			}
			if node.NodeType == "Function Scan" && strings.HasPrefix(node.Function, "related_") {
				shape.functions[cte] = append(shape.functions[cte], node.Function)
			}
		}
		if node.NodeType == "Seq Scan" && slices.Contains(relatedWatchedTables, node.Relation) {
			shape.seqScans[node.Relation] = true
		}
		if node.NodeType == "Sort" || node.NodeType == "Incremental Sort" {
			shape.sorts[cte]++
		}
		for _, child := range node.Plans {
			walk(child, cte)
		}
	}
	walk(root[0].Plan, "")
	return shape
}

// seedRelatedByKeyFillers writes 10,000 issues of project, a document of each and a comment, an ask
// and a message on each, with the triggers off: they give the tables the size at which the planner
// reads a few keys by an index probe a row, and hold no word any statement here searches.
func seedRelatedByKeyFillers(t *testing.T, database *store.Store, project string) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the fillers: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
		t.Fatalf("turn the triggers off: %v", err)
	}
	for _, statement := range []string{
		`insert into issues (key, project_key, number, title, created_by, rank)
		   select $1 || '-' || n, $1, n, 'Filler ' || n, '{"kind":"user","id":"alice"}', 'f' || n from generate_series(1001, 11000) n`,
		`insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		   select $1 || '-' || n, $1, 'filler-' || n, 'filler.md', 'doc', '{"kind":"user","id":"alice"}' from generate_series(1001, 11000) n`,
		`insert into comments (issue_key, author, body)
		   select $1 || '-' || n, '{"kind":"user","id":"alice"}', 'Filler note ' || n from generate_series(1001, 11000) n`,
		`insert into asks (issue_key, author, question, state)
		   select $1 || '-' || n, '{"kind":"user","id":"alice"}', 'Filler question ' || n || '?', 'open' from generate_series(1001, 11000) n`,
		`insert into messages (issue_key, author, body)
		   select $1 || '-' || n, '{"kind":"user","id":"alice"}', 'Filler message ' || n from generate_series(1001, 11000) n`,
	} {
		if _, err := tx.Exec(ctx, statement, project); err != nil {
			t.Fatalf("seed %s's fillers: %v", project, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit %s's fillers: %v", project, err)
	}
	if _, err := database.Pool.Exec(ctx, `analyze issues, artifacts, comments, asks, messages`); err != nil {
		t.Fatalf("analyze the fillers: %v", err)
	}
}

// The keyword statement reads each table its post arms and its document band read by key once,
// not once a row: each post kind's live rows and the issues of the posts and of the band's
// documents through the functions that read an array of keys by one bitmap heap scan
// (relatedCommentsByID and its siblings), the posts' artifacts from doc_project where it holds
// them and the rest by one array. Every other read of search_items, the posts and the graph keeps
// the shape it has in the statement that read those keys a row at a time
// (testdata/rowwise-related-keyword-query.sql): no sequential scan that statement lacks, and no
// more sorts in any of its CTEs or its own query. That statement's final select is this build's
// page (searchPageAndTailReading), whose outer select sorts the page once more, so the sorts of the
// two statements' own queries count the same page. The corpus holds enough other issues, documents
// and posts that the planner probes a few keys a row at a time where it may, and the control is
// that statement, which does.
func TestTheRelatedKeywordStatementReadsEachTableByKeyOnce(t *testing.T) {
	t.Parallel()
	fixture := newRelatedCoordinationFixture(t)
	seedRelatedByKeyFillers(t, fixture.database, "RX")
	rowwise, err := os.ReadFile(filepath.Join("testdata", "rowwise-related-keyword-query.sql"))
	if err != nil {
		t.Fatalf("read the row-at-a-time statement: %v", err)
	}
	explain := func(statement string, arguments []any) relatedPlanShape {
		t.Helper()
		var plan json.RawMessage
		if err := fixture.database.Pool.QueryRow(context.Background(), "explain (analyze, format json) "+statement, arguments...).Scan(&plan); err != nil {
			t.Fatalf("explain: %v", err)
		}
		return readRelatedPlanShape(t, plan)
	}
	arguments := fixture.runs()[0].arguments(relatedHeadStatements[0])
	shape, control := explain(relatedKeywordQuery, arguments), explain(string(rowwise), arguments)
	if len(shape.rowAtATime) > 0 {
		t.Errorf("the keyword statement reads by key a row at a time: %v", shape.rowAtATime)
	}
	for cte, function := range relatedByKeyReads {
		var want []string
		if function != "" {
			want = []string{function}
		}
		if !slices.Equal(shape.functions[cte], want) {
			t.Errorf("%s reads its keys through %v, want %v", cte, shape.functions[cte], want)
		}
	}
	for table := range shape.seqScans {
		if !control.seqScans[table] {
			t.Errorf("the keyword statement reads %s by a sequential scan, which the row-at-a-time statement does not", table)
		}
	}
	for cte, sorts := range shape.sorts {
		if (cte == "" || control.ctes[cte]) && sorts > control.sorts[cte] {
			t.Errorf("CTE %q sorts %d times, where the row-at-a-time statement's sorts %d", cte, sorts, control.sorts[cte])
		}
	}
	if len(control.rowAtATime) == 0 {
		t.Fatal("the row-at-a-time statement reads no key a row at a time on this corpus, so it decides nothing")
	}
}

// relatedByKeyFunction is one of the functions the check reads an array of keys of one table
// through, with that table and the type of its keys.
type relatedByKeyFunction struct{ name, table, keys string }

var relatedByKeyFunctions = []relatedByKeyFunction{
	{relatedCommentsByID, "comments", "uuid[]"}, {relatedAsksByID, "asks", "uuid[]"},
	{relatedMessagesByID, "messages", "uuid[]"}, {relatedIssuesByKey, "issues", "text[]"},
}

// relatedByKeyStatement is the one statement of function's body and its settings, as pg_proc holds
// them, with its array argument left as the parameter $1.
func relatedByKeyStatement(t testing.TB, database *store.Store, function relatedByKeyFunction) (statement string, settings []string) {
	t.Helper()
	var source, argument string
	if err := database.Pool.QueryRow(context.Background(), `select p.prosrc, coalesce(p.proconfig, '{}'), p.proargnames[1]
		  from pg_catalog.pg_proc p
		 where p.proname = $1 and p.pronamespace = 'public'::regnamespace`, function.name).Scan(&source, &settings, &argument); err != nil {
		t.Fatalf("read the definition of %s: %v", function.name, err)
	}
	statement = strings.ReplaceAll(source, "any("+argument+")", "any($1::pg_catalog."+function.keys+")")
	if !strings.Contains(statement, "any($1::") {
		t.Fatalf("%s's body tests no key against any(%s): %s", function.name, argument, source)
	}
	return statement, settings
}

// relatedByKeyPlan is the generic plan of function's statement under settings, as a function the
// planner never inlines plans its statement once it keeps a generic one.
func relatedByKeyPlan(t testing.TB, database *store.Store, statement string, settings []string) json.RawMessage {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	for _, setting := range settings {
		name, value, _ := strings.Cut(setting, "=")
		if _, err := tx.Exec(ctx, `select pg_catalog.set_config($1, $2, true)`, name, value); err != nil {
			t.Fatalf("set %s: %v", setting, err)
		}
	}
	// The simple protocol sends the text as written, so pgx binds nothing to the generic plan's $1.
	results, err := tx.Conn().PgConn().Exec(ctx, "explain (generic_plan, format json) "+statement).ReadAll()
	if err != nil || len(results) != 1 || len(results[0].Rows) != 1 {
		t.Fatalf("explain %q: %v", statement, err)
	}
	return explaintest.OnePlan(t, results[0].Rows[0][0])
}

// requireOneBitmapHeapScan holds plan to reading table by one bitmap heap scan and by no other read.
func requireOneBitmapHeapScan(t testing.TB, name, table string, plan json.RawMessage) {
	t.Helper()
	var heap int
	var other []string
	for _, node := range explaintest.Nodes(t, plan) {
		switch {
		case node.Type == "Bitmap Heap Scan" && node.Relation == table:
			heap++
		case node.Relation == table:
			other = append(other, node.String())
		}
	}
	if heap != 1 || len(other) > 0 {
		t.Errorf("%s reads %s by %d bitmap heap scans and by %v, want one such scan and no other read:\n%s",
			name, table, heap, other, explaintest.Outline(t, plan))
	}
}

// Each function the check reads an array of keys of one table through sets plain index scans off
// for its own statement alone: planned under its settings, as PostgreSQL plans the statement of a
// function it never inlines, the statement reads its table by one bitmap heap scan; and once the
// function returns, the transaction's index scans are on again. The tables hold the fillers, so a
// sequential scan is no cheaper. The controls: the statement planned with bitmap scans off as well,
// which reads otherwise; and a transaction that sets index scans off itself, which keeps them off.
func TestTheRelatedReadsByKeyTurnIndexScansOffForTheirOwnStatementAlone(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('RF', 'RF', 'alice')`); err != nil {
		t.Fatalf("seed the project: %v", err)
	}
	seedRelatedByKeyFillers(t, database, "RF")
	for _, function := range relatedByKeyFunctions {
		statement, settings := relatedByKeyStatement(t, database, function)
		if want := []string{"enable_indexscan=off", "search_path=pg_catalog"}; !slices.Equal(settings, want) {
			t.Errorf("%s sets %v, want %v", function.name, settings, want)
		}
		requireOneBitmapHeapScan(t, function.name+"'s statement", function.table, relatedByKeyPlan(t, database, statement, settings))
		control := relatedByKeyPlan(t, database, statement, append(slices.Clone(settings), "enable_bitmapscan=off"))
		explaintest.RequireControlFails(t, function.name+"'s statement with bitmap scans off", "the control",
			"a bitmap heap scan from another read", control,
			func(tb testing.TB) { requireOneBitmapHeapScan(tb, "the control", function.table, control) })
	}
	after := func(setting string) string {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if setting != "" {
			if _, err := tx.Exec(ctx, setting); err != nil {
				t.Fatalf("%s: %v", setting, err)
			}
		}
		var rows int
		if err := tx.QueryRow(ctx, `select count(*) from public.`+relatedCommentsByID+`(array(select id from comments limit 3))`).Scan(&rows); err != nil || rows != 3 {
			t.Fatalf("read three comments through %s: %d rows, %v", relatedCommentsByID, rows, err)
		}
		var indexScans string
		if err := tx.QueryRow(ctx, `select current_setting('enable_indexscan')`).Scan(&indexScans); err != nil {
			t.Fatalf("read enable_indexscan after the read: %v", err)
		}
		return indexScans
	}
	check := func(tb testing.TB, name, indexScans string) {
		tb.Helper()
		if indexScans != "on" {
			tb.Errorf("%s runs with enable_indexscan %s after the read, want on", name, indexScans)
		}
	}
	check(t, "the transaction", after(""))
	leaked := after("set local enable_indexscan = off")
	explaintest.RequireControlFails(t, "a transaction that sets index scans off itself", "the control",
		"a setting that holds for the function's statement alone from one that holds for the transaction", nil,
		func(tb testing.TB) { check(tb, "the control", leaked) })
}

// A check whose answering statement reached its tie bound records it in its related_checks row
// (tie_capped): 34 issues tie on the one word a new issue's check picks, past the bound's 32 rows.
// The control is the same check where 20 issues tie, within the bound, recorded false.
func TestARelatedCheckWhoseTieStepReachedItsBoundRecordsIt(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	ctx := context.Background()
	for _, project := range []struct {
		key    string
		tied   int
		capped bool
	}{{"RTIE", 34, true}, {"RFIT", 20, false}} {
		createSuggestionProject(t, handler, project.key)
		titles := make([]string, 0, 400)
		for n := range 360 {
			titles = append(titles, fmt.Sprintf("Filler item %d of the ledger", n))
		}
		for n := range project.tied {
			titles = append(titles, fmt.Sprintf("Garnet survey %d", n))
		}
		seedRelatedTitles(t, database, project.key, titles)
		if _, err := refreshSearchTermStats(ctx, database.Pool, project.key); err != nil {
			t.Fatalf("refresh %s's term statistics: %v", project.key, err)
		}
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": project.key, "title": "Garnet", "spec": "Garnet.", "force": true,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create the %s issue: status=%d body=%s", project.key, response.Code, response.Body.String())
		}
		key := decodeBody[testIssueWithSuggestions](t, response).Key
		var terms []string
		var tieCapped *bool
		if err := database.Pool.QueryRow(ctx, `select terms, tie_capped from related_checks where source_issue_key = $1`, key).Scan(&terms, &tieCapped); err != nil {
			t.Fatalf("read %s's related_checks row: %v", key, err)
		}
		if !slices.Equal(terms, []string{relatedTieLexeme}) || tieCapped == nil || *tieCapped != project.capped {
			t.Errorf("%s's check searched %v and recorded tie_capped %v; want [%s] and %t", project.key, terms, tieCapped, relatedTieLexeme, project.capped)
		}
	}
}
