package api

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// relatedRankOracleQuery is the check's keyword match as it ranked when the rank read each kept
// row's vector out of search_items once for each chosen lexeme: term_weights written once into
// the rank's subquery, where Postgres builds each lexeme's tsquery again for each row it reads it
// for, and the subquery and ts_rank_cd testing the row's own stored vector. It keeps the rows by
// the same tests as relatedKeywordMatches, whose fragments it takes from the package, so the two
// differ in the rank alone. Its parameters are relatedKeywordMatchesQuery's (relatedMatchArguments).
var relatedRankOracleQuery = `
with q as (select $1::tsquery as tsq, $6::jsonb as viewer),
term_weights as (
  select quote_literal(w.lexeme)::tsquery as tq, w.idf from unnest($3::text[], $4::float8[]) w(lexeme, idf)
)
select s.kind, s.id, ((select sum(w.idf) from term_weights w where s.search @@ w.tq) + 0.001 * ts_rank_cd(s.search, q.tsq, 32)) as r
  from search_items s, q
 where ` + searchBM25Label(searchOneProject) + ` and s.search @@ q.tsq
   and ` + searchBM25OwnerFilter(searchOneProject, searchViewer) + `
   and ` + refs.VisibleEnd(searchRowKinds, "s.node_kind", "s.node_id", true, "$5")

// relatedRankTerm is the k-th of the oracle test's 25 chosen words, a word the english
// configuration keeps as it is written.
func relatedRankTerm(k int) string { return fmt.Sprintf("rq%c%cz", 'a'+k%26, 'a'+k/26) }

// relatedRankSpec is a spec of filler words of its own, as many as filler, with the chosen words
// of terms written into it, each at the place its index in terms gives and repeated times times,
// so the items differ in which words they hold, how often and where, which is what ts_rank_cd
// reads. The filler makes the item's vector a few tens of kilobytes, held out of line in TOAST, as
// most kept vectors are in production.
func relatedRankSpec(item, filler int, terms []int, times int) string {
	words := make([]string, 0, filler+len(terms)*times)
	for index := range filler {
		words = append(words, fmt.Sprintf("f%dq%d", item, index))
	}
	for at, term := range terms {
		for repeat := range times {
			place := (at*997 + repeat*131) % len(words)
			words = slices.Insert(words, place, relatedRankTerm(term))
		}
	}
	return strings.Join(words, " ")
}

// TestTheKeywordMatchRanksAsTheRankThatReadEachVectorOncePerLexeme holds the check's keyword match
// (relatedKeywordMatchesQuery), whose rank reads each kept row's vector once and builds each
// chosen lexeme's tsquery once for the statement, to the rank as it was written before
// (relatedRankOracleQuery), on texts with the most terms the picker chooses, 25: the same rows,
// each with the same rank to the last bit, so the same order and the same ties. Each item is an
// issue with a spec, which search_items holds as two rows, the issue's and its spec's, each with
// a vector in TOAST. Two of the issues are twins, the same title and spec, whose specs' rows tie.
// The idf of each lexeme is a fraction of its own, so a sum taken in another order than the
// lexemes' differs in its last bits.
func TestTheKeywordMatchRanksAsTheRankThatReadEachVectorOncePerLexeme(t *testing.T) {
	t.Parallel()
	const project = "RANK"
	ctx := context.Background()
	handler, database, _ := newTestServer(t, testServerOptions{})
	createSuggestionProject(t, handler, project)

	every := make([]int, relatedTermLimit)
	for k := range every {
		every[k] = k
	}
	items := []struct {
		title string
		terms []int
		times int
	}{
		{"Every chosen word", every, 1},
		{"Every chosen word, often", every, 4},
		{"Twin of the first half", every[:13], 2},
		{"Twin of the first half", every[:13], 2},
		{"The second half", every[12:], 1},
		{"Every third word", []int{0, 3, 6, 9, 12, 15, 18, 21, 24}, 3},
		{"Three words", []int{7, 11, 19}, 1},
		{"One word", []int{24}, 6},
	}
	titles, specs := make([]string, len(items)), make([]string, len(items))
	for index, item := range items {
		titles[index] = item.title + " " + relatedRankTerm(item.terms[0])
		specs[index] = relatedRankSpec(index, 3000, item.terms, item.times)
	}
	// The twins hold the same spec, written by the same item.
	specs[3] = specs[2]
	seedRelatedRankItems(t, database, project, titles, specs)
	drainThenAnalyze(t, ctx, database, "analyze")
	var toasted int
	if err := database.Pool.QueryRow(ctx, `select count(*) from search_items where project_key = $1 and pg_column_toast_chunk_id(search) is not null`,
		project).Scan(&toasted); err != nil {
		t.Fatalf("count the vectors held in TOAST: %v", err)
	}
	if toasted < 2*len(items) {
		t.Fatalf("%d of the %d rows' vectors are held in TOAST, want every one, as the rank's reads of a vector are what it changed", toasted, 2*len(items))
	}

	picked := relatedTerms{}
	quoted := make([]string, relatedTermLimit)
	total := 0.0
	for k := range relatedTermLimit {
		idf := 2 + 1/float64(k+3)
		picked.Terms = append(picked.Terms, relatedTerm{Lexeme: relatedRankTerm(k), IDF: idf})
		quoted[k] = "'" + relatedRankTerm(k) + "'"
		total += idf
	}
	picked.TSQuery = strings.Join(quoted, " | ")

	matches := relatedMatchesOver(t, database, project, everyProjectViewer, picked)
	got := map[string]float64{}
	for index := range matches.ids {
		got[matches.kinds[index]+" "+matches.ids[index]] = matches.ranks[index]
	}
	rows, err := database.Pool.Query(ctx, relatedRankOracleQuery, relatedMatchArguments(project, everyProjectViewer, picked)...)
	if err != nil {
		t.Fatalf("rank the rows as the rank was written before: %v", err)
	}
	want := map[string]float64{}
	for rows.Next() {
		var kind, id string
		var rank float64
		if err := rows.Scan(&kind, &id, &rank); err != nil {
			t.Fatalf("scan the oracle's row: %v", err)
		}
		want[kind+" "+id] = rank
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the oracle's rows: %v", err)
	}

	if len(want) != 2*len(items) {
		t.Fatalf("the oracle ranked %d rows, want the %d rows of the %d items, each holding a chosen word", len(want), 2*len(items), len(items))
	}
	holdsEvery, ties := 0, 0
	ranks := map[uint64]int{}
	for row, rank := range want {
		if rank >= total {
			holdsEvery++
		}
		ranks[math.Float64bits(rank)]++
		have, found := got[row]
		switch {
		case !found:
			t.Errorf("the match leaves out %s, which the oracle ranks %v", row, rank)
		case math.Float64bits(have) != math.Float64bits(rank):
			t.Errorf("the match ranks %s %v (%016x), the oracle %v (%016x)", row, have, math.Float64bits(have), rank, math.Float64bits(rank))
		}
	}
	for row, rank := range got {
		if _, found := want[row]; !found {
			t.Errorf("the match ranks %s %v, which the oracle does not answer", row, rank)
		}
	}
	for _, count := range ranks {
		if count > 1 {
			ties++
		}
	}
	if holdsEvery == 0 || ties == 0 {
		t.Fatalf("the oracle ranked %d rows holding all %d words and %d ranks shared by more than one row, want at least one of each, or the comparison decides nothing about 25 terms or about ties: %v",
			holdsEvery, relatedTermLimit, ties, want)
	}
}

// seedRelatedRankItems writes one issue of project for each title, with the spec of the same
// index as its primary document, without running a write or its check, and answers nothing: the
// test reads the rows search_items makes of them.
func seedRelatedRankItems(t *testing.T, database *store.Store, project string, titles, specs []string) {
	t.Helper()
	seedExec(t, database, "the ranked issues", `
		insert into issues (key, project_key, number, title, status, created_by, rank)
		select $1::text || '-' || (1000 + n), $1, 1000 + n, title, 'todo', '{"kind":"user","id":"alice"}', 'Z' || (1000 + n)
		  from unnest($2::text[]) with ordinality as fixture(title, n)`, project, titles)
	seedExec(t, database, "their specs", `
		insert into artifacts (project_key, issue_key, slug, name, kind, is_primary, created_by)
		select $1, $1::text || '-' || (1000 + n), 'spec-' || n, 'Spec ' || n || '.md', 'doc', true, '{"kind":"user","id":"alice"}'
		  from generate_series(1, $2::int) n`, project, len(specs))
	seedExec(t, database, "the specs' text", `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		select a.id, 1, fixture.spec, '[]'
		  from unnest($2::text[]) with ordinality as fixture(spec, n)
		  join artifacts a on a.project_key = $1 and a.issue_key = $1::text || '-' || (1000 + fixture.n) and a.is_primary`, project, specs)
}
