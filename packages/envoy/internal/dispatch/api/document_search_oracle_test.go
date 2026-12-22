package api

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// meaningDocumentDateFixture holds documents with three dated versions and two windows each.
var meaningDocumentDateBase = time.Date(2026, time.March, 1, 0, 0, 0, 0, time.UTC)

const meaningDocumentDateWord = "heron"

type meaningDocumentDateFixture struct {
	database              *store.Store
	embedder              *fakeEmbedder
	project, otherProject string
	issueKey              string
	since                 time.Time
	documents             []meaningDocumentDateDocument
}

type meaningDocumentDateDocument struct {
	id, project    string
	issueUpdatedAt *time.Time
	versions       []time.Time
}

func newMeaningDocumentDateFixture(t *testing.T) meaningDocumentDateFixture {
	t.Helper()
	embedder := &fakeEmbedder{vectors: map[string][]float32{}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	fixture := meaningDocumentDateFixture{
		database: database, embedder: embedder, project: "MARSH", otherProject: "DELTA", issueKey: "MARSH-1",
		since: meaningDocumentDateBase.Add(18*24*time.Hour + 12*time.Hour),
	}
	createTestProject(t, handler, fixture.project, fixture.otherProject)
	ctx := context.Background()
	for _, step := range []struct {
		what, statement string
		arguments       []any
	}{
		{"the issues", `
			insert into issues (key, project_key, number, title, status, created_by, rank, created_at, updated_at)
			select $1::text || '-' || n, $1::text, n, 'Heron survey ' || n, case when n % 2 = 0 then 'done' else 'todo' end,
			       '{"kind":"user","id":"alice"}', lpad(n::text, 20, '0'),
			       $2::timestamptz, $2::timestamptz + make_interval(days => n)
			from generate_series(1, 6) n
		`, []any{fixture.project, meaningDocumentDateBase}},
		{"the documents", `
			insert into artifacts (project_key, issue_key, slug, name, kind, created_by)
			select case when n <= 10 then $1::text else $2::text end, case when n <= 6 then $1::text || '-' || n end,
			       'heron-notes-' || n, 'Heron notes ' || n || '.md', 'doc', '{"kind":"user","id":"alice"}'
			from generate_series(1, 12) n
		`, []any{fixture.project, fixture.otherProject}},
		{"their versions", `
			insert into artifact_versions (artifact_id, number, markdown, authors, created_at)
			select a.id, v,
			       '# Heron notes ' || d.n || E'\n\n' || case when v = 3 then 'Heron counts at the marsh, sheet ' || d.n
			                                                  else 'Draft ' || v || ' of sheet ' || d.n end || E'.\n',
			       '[]', $1::timestamptz + make_interval(days => d.n + 5 * v)
			from artifacts a
			cross join lateral (select split_part(a.slug, '-', 3)::int as n) d
			cross join generate_series(1, 3) v
			where a.slug like 'heron-notes-%'
		`, []any{meaningDocumentDateBase}},
		{"their windows", `
			insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers)
			select 'document_block', a.id::text || '#b' || w, 'Window b' || w || ' of ' || a.name,
			       md5(a.id::text || w), md5(a.id::text || w), $1,
			       ` + pairVectorSQL("1", "2 + 2 * d.n + w", "0.9 - 0.02 * d.n - 0.01 * w") + `,
			       now(), array['b' || w]
			from artifacts a
			cross join lateral (select split_part(a.slug, '-', 3)::int as n) d
			cross join generate_series(1, 2) w
			where a.slug like 'heron-notes-%'
		`, []any{embedder.Identity()}},
		{"the statistics", `analyze`, nil},
	} {
		if _, err := database.Pool.Exec(ctx, step.statement, step.arguments...); err != nil {
			t.Fatalf("write %s: %v", step.what, err)
		}
	}
	rows, err := database.Pool.Query(ctx, `
		select a.id::text, a.project_key, i.updated_at, array_agg(v.created_at order by v.number)
		from artifacts a
		left join issues i on i.key = a.issue_key
		join artifact_versions v on v.artifact_id = a.id
		where a.slug like 'heron-notes-%'
		group by a.id, a.project_key, i.updated_at`)
	if err != nil {
		t.Fatalf("read the documents back: %v", err)
	}
	defer rows.Close()
	straddled := 0
	for rows.Next() {
		var document meaningDocumentDateDocument
		if err := rows.Scan(&document.id, &document.project, &document.issueUpdatedAt, &document.versions); err != nil {
			t.Fatalf("scan a document: %v", err)
		}
		if newest := len(document.versions) - 1; newest > 0 && document.versions[newest-1].Before(fixture.since) && !document.versions[newest].Before(fixture.since) {
			straddled++
		}
		fixture.documents = append(fixture.documents, document)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the documents back: %v", err)
	}
	if len(fixture.documents) != 12 || straddled == 0 {
		t.Fatalf("the fixture holds %d documents, %d straddling since; want 12 and some", len(fixture.documents), straddled)
	}
	return fixture
}

// pairVectorSQL is a vector of embed.Dimension as SQL, built as angledVector builds one in Go: a
// unit vector holding similarity at the 1-based position axis and the rest of its length at the
// position other, above axis, so that its cosine with the unit vector of axis is similarity. Each
// argument is an SQL expression, similarity a number between 0 and 1. A fixture writes a corpus's
// vectors with it in one statement, where a vector built in Go would be a parameter of its own
// per row.
func pairVectorSQL(axis, other, similarity string) string {
	return fmt.Sprintf(`('[' || repeat('0,', (%[1]s) - 1) || ((%[3]s)::float8)::text
	        || ',' || repeat('0,', (%[2]s) - (%[1]s) - 1) || sqrt(1 - ((%[3]s)::float8) ^ 2)::text
	        || repeat(',0', %[4]d - (%[2]s)) || ']')::vector`, axis, other, similarity, embed.Dimension)
}

// fullMeaningArmStatement exercises the shared arm generator without the present-time mask.
// Live present and related statements mask comment and document arms; separate tests check that
// mask. These statements retain direct checks on the full-arm generator.
func fullMeaningArmStatement(scope meaningProjectScope, kinds searchKinds) string {
	arms := kinds.candidateKinds()
	return searchQOpener(12, true) + searchMeaningArms(searchMeaningSeenParam, scope, searchSince, arms) +
		searchMeaningRankedPage(searchKeywordLegsSQL, searchFusedSQL, kinds.exclusion(), searchPresentTexts, "", searchMeaningSeenParam, arms)
}

func fullRelatedMeaningArmStatement(scope meaningProjectScope, excluding bool) string {
	seen, excluded := 14, ""
	if excluding {
		seen, excluded = 15, relatedExcludedOwners(14)
	}
	return relatedQOpener(seen) + relatedTermWeights(12) + searchMeaningArms(seen, scope, searchSince, 0) +
		searchMeaningRankedPage(relatedKeywordLegs, relatedFusedSQL, excluded, searchPresentTexts, "", seen, 0)
}

// meaningDocumentArmStatement pairs the full shared arm generator with the frozen reference.
// The present-time mask is checked on the actual statements by the mask tests.
type meaningDocumentArmStatement struct {
	name, live, main string
	// mainArm is main's meaning_document_candidates as search_oracle_test.go names it apart, for
	// search's three statements; the related-item check's arm is not named apart there.
	mainArm                  string
	project                  string
	since                    *time.Time
	arguments, mainArguments []any
}

// statements covers every project scope, date filter and related exclusion over the arm generator.
func (f meaningDocumentDateFixture) statements(t *testing.T) []meaningDocumentArmStatement {
	t.Helper()
	word := meaningDocumentDateWord
	related := func(project string, excluding bool) []any {
		arguments := slices.Concat(
			[]any{"'" + word + "'", project, suggestionSearchDepth, word, headlineOptions, 0, contracts.SearchKindDepth, searchFusionK},
			[]any{embed.Literal(queryVector()), searchMeaningFloor, f.embedder.Identity()},
			[]any{[]string{word}, []float64{2.5}})
		if excluding {
			arguments = append(arguments, []string{"issue:" + f.issueKey})
		}
		return append(arguments, documentSearchSeen()...)
	}
	var statements []meaningDocumentArmStatement
	for _, search := range []struct {
		name, main, mainArm string
		scope               meaningProjectScope
		projects            []string
	}{
		{"meaningEvery", mainAt4975SearchQueryMeaning, mainAt4975MeaningDocumentCandidates, meaningEveryProject, []string{""}},
		{"meaningScoped", mainAt4975SearchQueryMeaningScoped, mainAt4975MeaningDocumentCandidatesScoped, meaningOneProject, []string{f.project}},
		{"meaningJoined", mainAt4975SearchQueryMeaningJoined, mainAt4975MeaningDocumentCandidatesJoined, meaningOneProjectJoined, []string{"", f.project}},
	} {
		for _, project := range search.projects {
			for _, since := range []*time.Time{nil, &f.since} {
				name := search.name + ", every project"
				if project != "" {
					name = search.name + ", " + project
				}
				if since != nil {
					name += ", updated since"
				}
				parameters := searchParameters{text: word, project: project, limit: searchDefaultLimit, since: since, viewer: everyProjectViewer}
				arguments := searchMeaningQueryArguments(t.Context(), parameters, queryVector(), f.embedder.Identity())
				statements = append(statements, meaningDocumentArmStatement{
					name: name, live: fullMeaningArmStatement(search.scope, 0), main: search.main, mainArm: search.mainArm, project: project, since: since,
					arguments:     arguments,
					mainArguments: mainAt4975Arguments(arguments, true),
				})
			}
		}
	}
	for _, check := range []meaningDocumentArmStatement{
		{name: "relatedMeaningQuery", live: fullRelatedMeaningArmStatement(meaningEveryProject, false), main: mainAt4975RelatedMeaningQuery,
			arguments: related("", false)},
		{name: "relatedMeaningScopedQuery", live: fullRelatedMeaningArmStatement(meaningOneProject, false), main: mainAt4975RelatedMeaningScopedQuery,
			project: f.project, arguments: related(f.project, false)},
		{name: "relatedMeaningJoinedQuery", live: fullRelatedMeaningArmStatement(meaningOneProjectJoined, false), main: mainAt4975RelatedMeaningJoinedQuery,
			project: f.project, arguments: related(f.project, false)},
		{name: "relatedMeaningExcludingQuery", live: fullRelatedMeaningArmStatement(meaningEveryProject, true),
			main: mainAt4975RelatedMeaningExcludingQuery, arguments: related("", true)},
		{name: "relatedMeaningScopedExcludingQuery", live: fullRelatedMeaningArmStatement(meaningOneProject, true),
			main: mainAt4975RelatedMeaningScopedExcludingQuery, project: f.project, arguments: related(f.project, true)},
		{name: "relatedMeaningJoinedExcludingQuery", live: fullRelatedMeaningArmStatement(meaningOneProjectJoined, true),
			main: mainAt4975RelatedMeaningJoinedExcludingQuery, project: f.project, arguments: related(f.project, true)},
	} {
		check.mainArguments = withoutViewer(searchArgumentsWithoutOrigins(check.arguments))
		statements = append(statements, check)
	}
	return statements
}

// meaningDocumentArmRow is one row of meaning_document_candidates as R2a reads it: the document,
// the window that matched, the date the arm gives the row, and the row's cosine to the query.
type meaningDocumentArmRow struct {
	id, window string
	updatedAt  time.Time
	r          float64
}

// The text a meaning statement holds its candidate CTEs between: the first of them opens after
// the statement's q (and the related-item check's term weights), and the document arm is
// followed by the arm over it, meaning_document.
const (
	meaningArmsStart        = "meaning_issue_candidates as ("
	meaningDocumentArmStart = "meaning_document_candidates as ("
	meaningDocumentArmEnd   = "\n),\nmeaning_document as ("
)

// meaningDocumentArmOf cuts statement into what opens it, everything before its first candidate
// CTE, and its meaning_document_candidates CTE from its name to its closing parenthesis, which
// is how search_oracle_test.go names main's arm apart.
func meaningDocumentArmOf(t *testing.T, statement string) (opener, arm string) {
	t.Helper()
	arms := strings.Index(statement, meaningArmsStart)
	start := strings.Index(statement, meaningDocumentArmStart)
	if arms < 0 || start < arms {
		t.Fatalf("the statement holds no %q after its opener:\n%s", meaningDocumentArmStart, statement)
	}
	length := strings.Index(statement[start:], meaningDocumentArmEnd)
	if length < 0 {
		t.Fatalf("the statement's document arm is followed by no %q:\n%s", meaningDocumentArmEnd, statement)
	}
	return statement[:arms], statement[start : start+length+len("\n)")]
}

// meaningDocumentArmRows runs statement's meaning_document_candidates alone, bound to arguments,
// and returns its rows ordered by document and window. similarity is the score expression for
// that statement's candidate row shape. The arm runs behind the statement's opener, beside a CTE
// that names every parameter cast to the type Postgres gives it in
// the whole statement (statementLiterals): the CTE reads only some of them, and a parameter no
// part of a statement reads has no type Postgres can bind it with. Nothing reads that CTE, so
// it is planned away.
func meaningDocumentArmRows(t *testing.T, connection *pgxpool.Conn, statement, similarity string, arguments []any) []meaningDocumentArmRow {
	t.Helper()
	ctx := context.Background()
	opener, arm := meaningDocumentArmOf(t, statement)
	types, _ := statementLiterals(t, connection, statement, arguments)
	typed := make([]string, len(types))
	for index, name := range types {
		typed[index] = fmt.Sprintf("$%d::%s", index+1, name)
	}
	rows, err := connection.Query(ctx, opener+arm+",\nevery_parameter as (select "+strings.Join(typed, ", ")+")\n"+
		"select id::text, window_id, updated_at, "+similarity+" from meaning_document_candidates order by id, window_id", arguments...)
	if err != nil {
		t.Fatalf("run the meaning document arm alone: %v", err)
	}
	defer rows.Close()
	var read []meaningDocumentArmRow
	for rows.Next() {
		var row meaningDocumentArmRow
		if err := rows.Scan(&row.id, &row.window, &row.updatedAt, &row.r); err != nil {
			t.Fatalf("scan a row of the meaning document arm: %v", err)
		}
		row.updatedAt = row.updatedAt.UTC()
		read = append(read, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the meaning document arm: %v", err)
	}
	return read
}

// requireDocumentsAndDates holds rows, this build's meaning document arm over the fixture for a
// statement narrowed to project (every project when empty) and to since (none when nil), to the
// fixture itself: both windows of every document in that project whose newest version is no
// older than since, and nothing else, each dated by its issue's updated_at, or by that newest
// version's created_at for a project's document, which is the date document_search holds.
func (f meaningDocumentDateFixture) requireDocumentsAndDates(t *testing.T, rows []meaningDocumentArmRow, project string, since *time.Time) {
	t.Helper()
	answered := map[string][]meaningDocumentArmRow{}
	for _, row := range rows {
		answered[row.id] = append(answered[row.id], row)
	}
	for _, document := range f.documents {
		windows := answered[document.id]
		delete(answered, document.id)
		newest := document.versions[len(document.versions)-1]
		if project != "" && document.project != project || since != nil && newest.Before(*since) {
			if len(windows) > 0 {
				t.Errorf("the arm answered document %s of %s, newest version %s, which the project or updated_since leaves out: %v",
					document.id, document.project, newest, windows)
			}
			continue
		}
		if len(windows) != 2 {
			t.Errorf("the arm answered %d windows of document %s, want its two: %v", len(windows), document.id, windows)
		}
		want, whose := newest, "its newest version's created_at"
		if document.issueUpdatedAt != nil {
			want, whose = *document.issueUpdatedAt, "its issue's updated_at"
		}
		for _, window := range windows {
			if !window.updatedAt.Equal(want) {
				t.Errorf("the arm dated window %s %s, want %s, %s", window.window, window.updatedAt, want, whose)
			}
		}
	}
	for id, windows := range answered {
		t.Errorf("the arm answered %s, no document of the fixture: %v", id, windows)
	}
}

// TestTheMeaningDocumentArmAnswersMainsRowsAndDates compares the shared arm generator's rows,
// dates and complete weighted answers with the frozen statements for every scope and exclusion.
// Present-time statements mask this arm; separate tests check their actual mask and keyword hits.
func TestTheMeaningDocumentArmAnswersMainsRowsAndDates(t *testing.T) {
	t.Parallel()
	fixture := newMeaningDocumentDateFixture(t)
	ctx := context.Background()
	connection, err := fixture.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the arm's reads: %v", err)
	}
	defer connection.Release()

	for _, statement := range fixture.statements(t) {
		t.Run(statement.name, func(t *testing.T) {
			if statement.mainArm != "" {
				if _, arm := meaningDocumentArmOf(t, statement.main); arm != statement.mainArm {
					t.Fatalf("the arm cut from main's statement is not main's frozen arm:\n%s\nwant\n%s", arm, statement.mainArm)
				}
			}
			want := meaningDocumentArmRows(t, connection, statement.main, "r", statement.mainArguments)
			got := meaningDocumentArmRows(t, connection, statement.live, searchMeaningSimilarity, statement.arguments)
			if !slices.Equal(got, want) {
				t.Errorf("this build's meaning document arm answered\n%v\nwant main's\n%v", got, want)
			}
			fixture.requireDocumentsAndDates(t, got, statement.project, statement.since)

			settings := searchScanSettings(searchMeaningScan, searchStatementBound)
			wantAnswer := readStatementAnswer(t, ctx, fixture.database, statement.main, statement.mainArguments, settings)
			gotAnswer := readStatementAnswer(t, ctx, fixture.database, statement.live, statement.arguments, settings)
			if !slices.Equal(gotAnswer.uncapped, wantAnswer.rows) {
				// This build's page carries total_capped last (searchPageAndTailReading), which
				// main's text predates, so the rows are compared without it.
				t.Errorf("this build's statement answered\n%s\nwant main's\n%s", strings.Join(gotAnswer.uncapped, "\n"), strings.Join(wantAnswer.rows, "\n"))
			}
			answer := strings.Join(wantAnswer.rows, "\n")
			if !slices.ContainsFunc(fixture.documents, func(document meaningDocumentDateDocument) bool {
				return strings.Contains(answer, document.id)
			}) {
				t.Errorf("main's statement named no document of the fixture, so the comparison decided nothing:\n%s", answer)
			}
		})
	}
}
