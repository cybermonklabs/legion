package api

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/searchtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// mainDuplicateScoreQuery is main's duplicateScoreQuery, the release before migration
// 20261220105300: the issue's own vector and its primary document's.
var mainDuplicateScoreQuery = `
with term_weights as (
  select quote_literal(w.lexeme)::tsquery as tq, w.lexeme, w.idf
    from unnest($2::text[], $3::float8[]) w(lexeme, idf)
),
picked as (select coalesce(sum(idf), 0) as weight from term_weights),
hits as (
  select i.key, w.lexeme, w.idf
    from term_weights w
    join issues i on i.search @@ w.tq
   where i.project_key = $1 and i.status <> 'done' and i.key <> all($4::text[])
  union
  select i.key, w.lexeme, w.idf
    from term_weights w
    join document_search d on d.search @@ w.tq
    join artifacts a on a.id = d.artifact_id and a.kind = 'doc' and a.is_primary
    join issues i on i.key = a.issue_key
   where i.project_key = $1 and i.status <> 'done' and i.key <> all($4::text[])
),
scored as (
  select h.key, sum(h.idf) / nullif((select weight from picked), 0) as score,
         count(*)::int as shared, array_agg(h.lexeme) as shared_lex
    from hits h
   group by h.key
)
` + duplicateCandidatesSQL(`select s.key, i.title, i.status, s.shared, s.score, s.shared_lex, i.updated_at
    from scored s join issues i on i.key = s.key
   where s.score >= $5
     and not (`+duplicateNamesAnotherIssue("$6")+`)
   order by s.score desc, i.updated_at desc`)

// mainIssueRows is the database main holds for the issues of a database of this release: every
// issue row whole, as main's triggers write it (issue_search_vector), a narrowed row written whole
// again and a row that stayed whole (a stale stored vector, a spec near the tsvector limit) kept as
// it is stored. Main's statements run after it, in a transaction that rolls back, with the triggers
// off so the write is that and nothing else.
var mainIssueRows = []string{
	`set local session_replication_role = replica`,
	`update issues set search = issue_search_vector(key, title, issue_embedding_spec(key)) where not issue_search_whole(search)`,
}

// Every keyword reader of an issue's vector that this release changed answers over its rows what
// main's statement answers over main's rows (mainIssueRows), row for row, rank and score for rank
// and score: the related-item check's keyword stage (R1), the duplicate check's scores (R2), the
// related-terms probe (R4) and the term statistics' items (R6). R1's legs are read in search's
// weighted keyword statement too (searchQueryBody over searchKeywordLegsSQL, the statement the
// split measures), for a search that names the narrowed issue by key, so the arm of the issues a
// query names runs as well as the arm of its matches; main's side is the same statement over
// main's frozen legs (mainAt4975SearchKeywordLegs). The rows hold a spec-only hit, a title hit, a
// done issue, an issue of another project, a stale stored vector, a spec row near the tsvector
// limit (crafted: a null spec row beside a whole row) and an issue whose whole vector passes the
// single-row bound, narrowed before the cutover, and are compared in four states: before the
// cutover (that one narrowed, the rest whole), after it with one row more narrowed, after the
// narrowing, and after issue-search-widen with a spec version its swap catches up, where main's
// statements, a build before this one's, read the rows as they stand: each holds its whole vector,
// the stale one as it was stored.
func TestEveryIssueKeywordReaderAnswersMainsRowsThroughTheNarrowingAndTheWiden(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	exec := func(what, statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	exec("seed the projects", `insert into projects (key, name, default_assignee) values ('EQL', 'EQL', 'alice'), ('EQLP', 'EQLP', 'alice')`)
	for n, issue := range []struct{ key, title, spec string }{
		{"EQL-1", "Astrolabe survey", "The zebrafish migrates north."},
		{"EQL-2", "Zebrafish tank", "Nothing of note."},
		{"EQL-3", "Done zebrafish", "The zebrafish was counted."},
		{"EQL-4", "Stale plan", "The zebrafish sleeps."},
		{"EQL-5", "Limit plan", "The zebrafish swims north at the limit."},
		{"EQLP-1", "Elsewhere", "The zebrafish of another project."},
		{"EQL-6", "Wide plan", "The zebrafish dives deep. " + searchtest.DistinctWords(store.IssueSearchWholeRewriteBound, " ")},
	} {
		project := strings.Split(issue.key, "-")[0]
		exec("seed "+issue.key, `with i as (
				insert into issues (key, project_key, number, title, created_by, rank)
				values ($1, $2, $3, $4, '{"kind":"user","id":"alice"}', $6) returning key),
			a as (
				insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
				select key, $2, 'spec-' || key, 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}' from i returning id)
			insert into artifact_versions (artifact_id, number, markdown, authors) select id, 1, $5, '[]' from a`,
			issue.key, project, n+1, issue.title, issue.spec, strconv.Itoa(n+1))
	}
	storetest.WriteOwedIssueSearch(t, database)
	exec("close EQL-3", `update issues set status = 'done', closed_at = now() where key = 'EQL-3'`)
	exec("store a stale vector for EQL-4", `begin;
		set local session_replication_role = replica;
		update issues set search = issue_head_vector(key, title) || setweight(to_tsvector('english', 'The zebrafish slept long ago.'), 'C')
		 where key = 'EQL-4';
		commit`)
	exec("give EQL-5 a spec row near the limit", `update issue_spec_search set search = null where issue_key = 'EQL-5'`)

	lexemes, weights := []string{"zebrafish", "north"}, []float64{2.5, 1.5}
	relatedKeyword := []any{"'zebrafish' | 'north'", "EQL", suggestionSearchDepth, "zebrafish north", headlineOptions,
		0, contracts.SearchKindDepth, searchFusionK, lexemes, weights}
	weightedKeyword := func(legs string) string {
		return searchQOpener(9, false) + searchQueryBody(legs, searchFusedSQL, "", searchSeenParam)
	}
	namingWide := searchQueryArguments(ctx, searchParameters{text: "zebrafish", project: "EQL", limit: searchDefaultLimit,
		viewer: everyProjectViewer, ownKeys: []string{"EQL-6"}})
	items := func(statement string) string {
		return `select coalesce(search::text, '<null>') from (` + strings.ReplaceAll(statement, "{project}", "$1::text") + `) items`
	}
	compare := func(state string, mainRows []string) {
		t.Helper()
		for _, reader := range []struct {
			name              string
			statement, oracle string
			arguments, main   []any
			uncapped          bool
			holds             string
		}{
			{"R1, the related-item check's keyword stage", relatedKeywordQuery, mainRelatedKeywordQuery,
				slices.Concat(relatedKeyword, documentSearchSeen()), relatedKeyword, true, "EQL-1"},
			{"R2, the duplicate check's scores", duplicateScoreQuery, mainDuplicateScoreQuery,
				[]any{"EQL", lexemes, weights, []string{}, 0.0, "Zebrafish survey"}, nil, false, "EQL-1"},
			{"R4, the related-terms probe", relatedProbeSQL, mainRelatedProbeSQL,
				[]any{"EQL", []string{"zebrafish", "north", "sleep", "slept", "limit"}, "", (*string)(nil)}, nil, false, "zebrafish"},
			{"R6, the term statistics' items", items(searchTermItemsSQL), items(searchTermItemsBeforeSnapshotsSQL),
				[]any{"EQL"}, nil, false, "'zebrafish':"},
			// A page row prints its kind, its owner's kind and its issue together, so this is EQL-6's
			// own row and not its spec document's.
			{"R1's legs in search's weighted keyword statement, EQL-6 named by key", weightedKeyword(searchKeywordLegsSQL),
				weightedKeyword(mainAt4975SearchKeywordLegs), namingWide, nil, false, "issueissueEQL-6"},
		} {
			main := reader.main
			if main == nil {
				main = reader.arguments
			}
			var got, want []string
			if reader.uncapped {
				got = readStatementAnswer(t, ctx, database, reader.statement, reader.arguments, nil).uncapped
				want = readStatementAnswer(t, ctx, database, reader.oracle, main, mainRows).rows
			} else {
				got = documentSearchRows(t, ctx, database, reader.statement, reader.arguments, nil)
				want = documentSearchRows(t, ctx, database, reader.oracle, main, mainRows)
				slices.Sort(got)
				slices.Sort(want)
			}
			if !slices.Equal(got, want) {
				t.Errorf("%s: %s answered\n%v\nwant main's rows\n%v", state, reader.name, strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
			if !strings.Contains(strings.Join(want, "\n"), reader.holds) {
				t.Errorf("%s: main's %s named nothing of %q, so the comparison decided nothing:\n%v", state, reader.name, reader.holds, want)
			}
		}
	}

	var wideNarrowed bool
	if err := database.Pool.QueryRow(ctx, `select not issue_search_whole(i.search) and s.narrowed_before_cut
		from issues i join issue_spec_search s on s.issue_key = i.key where i.key = 'EQL-6'`).Scan(&wideNarrowed); err != nil || !wideNarrowed {
		t.Fatalf("before the cutover EQL-6, over the single-row bound, is narrowed %t (%v); want it narrowed", wideNarrowed, err)
	}
	compare("before the cutover, EQL-6 narrowed and the rest whole", mainIssueRows)
	noEarlier := func(context.Context, store.Queryer) (bool, error) { return false, nil }
	for step := 0; ; step++ {
		got, err := database.StepIssueSpecSearch(ctx, noEarlier)
		if err != nil {
			t.Fatalf("step the issue spec passes: %v", err)
		}
		if got.Cut {
			break
		}
		if step > 100 {
			t.Fatal("the fill never reached the cutover")
		}
	}
	exec("narrow EQL-1 alone, as a narrowing batch does", `update issues i set search = issue_head_vector(i.key, i.title)
		from issue_spec_search s where s.issue_key = i.key and i.key = 'EQL-1' and i.search = issue_head_vector(i.key, i.title) || s.search`)
	compare("after the cutover, EQL-1 narrowed and the rest whole", mainIssueRows)
	for step := 0; ; step++ {
		got, err := database.StepIssueSpecSearch(ctx, noEarlier)
		if err != nil {
			t.Fatalf("step the narrowing: %v", err)
		}
		if got.Done {
			break
		}
		if step > 100 {
			t.Fatal("the narrowing never ended")
		}
	}
	var narrowed, whole []string
	rows, err := database.Pool.Query(ctx, `select key, issue_search_whole(search) from issues where project_key = 'EQL' order by key`)
	if err != nil {
		t.Fatalf("read the rows' shapes: %v", err)
	}
	for rows.Next() {
		var key string
		var isWhole bool
		if err := rows.Scan(&key, &isWhole); err != nil {
			t.Fatalf("read a row's shape: %v", err)
		}
		if isWhole {
			whole = append(whole, key)
		} else {
			narrowed = append(narrowed, key)
		}
	}
	rows.Close()
	if !slices.Equal(whole, []string{"EQL-4", "EQL-5"}) {
		t.Fatalf("after the narrowing %v are narrowed and %v whole; want the stale EQL-4 and the near-limit EQL-5 alone whole", narrowed, whole)
	}
	compare("after the narrowing", mainIssueRows)
	stepWiden := func(what string, until func(store.IssueSearchWidenStep) bool) {
		t.Helper()
		for step := 0; ; step++ {
			got, err := database.StepIssueSearchWiden(ctx, func(context.Context, store.Queryer) (bool, error) { return false, nil })
			if err != nil && !errors.Is(err, store.ErrIssueSpecSearchBusy) {
				t.Fatalf("step the widen to %s: %v", what, err)
			}
			if err == nil && until(got) {
				return
			}
			if step > 100 {
				t.Fatalf("the widen never reached %s", what)
			}
		}
	}
	stepWiden("its rebuilt column's index", func(s store.IssueSearchWidenStep) bool { return s.Indexed })
	exec("save a spec version of EQL-2 behind the rebuild, which the widen's swap alone catches up", `insert into artifact_versions (artifact_id, number, markdown, authors)
		select a.id, 2, 'The north wind blows.', '[]' from artifacts a where a.issue_key = 'EQL-2' and a.is_primary`)
	stepWiden("its end", func(s store.IssueSearchWidenStep) bool { return s.Done })
	var other []string
	if err := database.Pool.QueryRow(ctx, `select coalesce(array_agg(key order by key), '{}') from issues
		where search is distinct from issue_search_vector(key, title, issue_embedding_spec(key))`).Scan(&other); err != nil {
		t.Fatalf("compare the widened rows: %v", err)
	}
	if !slices.Equal(other, []string{"EQL-4"}) {
		t.Errorf("after the widen %v hold a vector other than their whole one; want the stale EQL-4 alone, kept as stored", other)
	}
	compare("after the widen, its rows read as stored", nil)
}
