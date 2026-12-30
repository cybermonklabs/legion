package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func relatedTermsServer(t *testing.T) (http.Handler, *store.Store, *server) {
	t.Helper()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	return handler, database, served
}

func refreshTermStats(t *testing.T, database *store.Store, project string) int {
	t.Helper()
	return refreshTermStatsPass(t, database, project).Items
}

func pickTerms(t *testing.T, srv *server, project, text string, exclude relatedExclusion) relatedTerms {
	t.Helper()
	return pickTitledTerms(t, srv, project, text, text, exclude)
}

func pickTitledTerms(t *testing.T, srv *server, project, text, title string, exclude relatedExclusion) relatedTerms {
	t.Helper()
	ctx := context.Background()
	drainSearchItems(t, ctx, srv.deps.Store)
	picked, err := srv.pickRelatedTerms(ctx, srv.deps.Store.Pool, project, text, title, exclude, model.Actor{}, everyProjectViewer, dropUnheldTerms)
	if err != nil {
		t.Fatalf("pick related terms: %v", err)
	}
	return picked
}

func chooseAmong(items int, tf, df map[string]int) relatedTerms {
	candidates := make([]relatedCandidate, 0, len(tf))
	for lexeme, frequency := range tf {
		candidates = append(candidates, relatedCandidate{
			relatedTerm: relatedTerm{Lexeme: lexeme, DF: df[lexeme]}, tf: frequency, quoted: "'" + lexeme + "'",
		})
	}
	return chooseRelatedTerms(candidates, items, dropUnheldTerms)
}

func termLexemes(picked relatedTerms) []string {
	lexemes := make([]string, len(picked.Terms))
	for index, term := range picked.Terms {
		lexemes[index] = term.Lexeme
	}
	return lexemes
}

func pickedTerm(picked relatedTerms, lexeme string) (relatedTerm, bool) {
	for _, term := range picked.Terms {
		if term.Lexeme == lexeme {
			return term, true
		}
	}
	return relatedTerm{}, false
}

func addIssueComment(t *testing.T, handler http.Handler, issueKey, body string) {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/comments", map[string]any{"body": body}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("comment on %s: status=%d body=%s", issueKey, response.Code, response.Body.String())
	}
}

func wordedRows(t *testing.T, database *store.Store, project string) int {
	t.Helper()
	ctx := context.Background()
	drainSearchItems(t, ctx, database)
	var rows int
	if err := database.Pool.QueryRow(ctx,
		`select count(*) from search_items where project_key = $1 and length(search) > 0`, project).Scan(&rows); err != nil {
		t.Fatalf("count %s's rows of search_items that hold a word: %v", project, err)
	}
	return rows
}

func TestRelatedTermsCapAt25(t *testing.T) {
	t.Parallel()
	handler, _, srv := relatedTermsServer(t)
	createSuggestionProject(t, handler, "CAP")
	var rare []string
	for index := range 30 {
		word := fmt.Sprintf("zorb%c%cvex", 'a'+index/26, 'a'+index%26)
		rare = append(rare, word)
		createSearchIssue(t, handler, "CAP", "Calibrate the "+word, "")
	}

	words := append([]string{}, rare...)
	filler := []string{"lorem", "ipsum", "dolor", "amet", "consectetur", "adipiscing", "elit", "tempor", "incididunt", "labore"}
	for index := 0; len(words) < 10000; index++ {
		words = append(words, filler[index%len(filler)])
	}
	picked := pickTerms(t, srv, "CAP", strings.Join(words, " "), relatedExclusion{})
	if len(picked.Terms) != relatedTermLimit {
		t.Fatalf("picked %d terms %v, want %d of the 30 rare words", len(picked.Terms), termLexemes(picked), relatedTermLimit)
	}
}

func TestRelatedTermsDropAWordInMoreThanATenthOfTheProject(t *testing.T) {
	t.Parallel()
	handler, database, srv := relatedTermsServer(t)
	createSuggestionProject(t, handler, "COMMON")
	for index := range 110 {
		createSearchIssue(t, handler, "COMMON", fmt.Sprintf("Widget fixture %d", index), "")
	}
	for _, word := range []string{"zephyr", "quokka", "marimba", "obsidian"} {
		createSearchIssue(t, handler, "COMMON", "The "+word+" ledger", "")
	}
	items := wordedRows(t, database, "COMMON")
	if items/10 <= relatedCommonFloor {
		t.Fatalf("the project has %d items, too few for a tenth of it to pass %d", items, relatedCommonFloor)
	}

	picked := pickTerms(t, srv, "COMMON", "widget zephyr quokka marimba obsidian", relatedExclusion{})
	if _, ok := pickedTerm(picked, "widget"); ok {
		t.Fatalf("picked %v, want no 'widget': it is in 110 of %d items", termLexemes(picked), items)
	}
	want := []string{"marimba", "obsidian", "quokka", "zephyr"}
	if got := termLexemes(picked); !slices.Equal(got, want) {
		t.Fatalf("picked %v, want the four rare words %v, ordered by lexeme at equal score", got, want)
	}
	if picked.Items != items {
		t.Fatalf("items=%d, want %d", picked.Items, items)
	}
}

func TestRelatedTermsDropNumbersAndHexRuns(t *testing.T) {
	t.Parallel()
	handler, _, srv := relatedTermsServer(t)
	createSuggestionProject(t, handler, "NOISE")
	title := "Rollout 20261027 broke at deadbeefcafe1234 on 1.2.3"
	createSearchIssue(t, handler, "NOISE", title, "")

	picked := pickTerms(t, srv, "NOISE", title, relatedExclusion{})
	for _, noise := range []string{"20261027", "deadbeefcafe1234", "1.2.3"} {
		if _, ok := pickedTerm(picked, noise); ok {
			t.Fatalf("picked %v, want no %q", termLexemes(picked), noise)
		}
	}
	if _, ok := pickedTerm(picked, "rollout"); !ok {
		t.Fatalf("picked %v, want 'rollout' beside the dropped numbers", termLexemes(picked))
	}
}

func TestRelatedTermsLeaveOutAWordOnlyTheExcludedSourceHolds(t *testing.T) {
	t.Parallel()
	handler, _, srv := relatedTermsServer(t)
	createSuggestionProject(t, handler, "OWN")
	source := createSearchIssue(t, handler, "OWN", "Quixotic rollout plan", "The quixotic part.")
	addIssueComment(t, handler, source, "Still quixotic.")
	createSearchIssue(t, handler, "OWN", "Gizmo inventory", "")

	unexcluded := pickTerms(t, srv, "OWN", "quixotic gizmo", relatedExclusion{})
	if term, ok := pickedTerm(unexcluded, "quixot"); !ok || term.DF != 3 {
		t.Fatalf("with nothing excluded picked %+v, want 'quixot' at df 3 (issue, spec, comment)", unexcluded.Terms)
	}
	excluded := pickTerms(t, srv, "OWN", "quixotic gizmo", relatedExclusion{issueKey: source})
	if got := termLexemes(excluded); !slices.Equal(got, []string{"gizmo"}) {
		t.Fatalf("excluding %s picked %v, want only 'gizmo'", source, got)
	}
}

func TestRelatedTermsCountEveryItemTheIndexHoldsNow(t *testing.T) {
	t.Parallel()
	handler, _, srv := relatedTermsServer(t)
	createSuggestionProject(t, handler, "PROBE")
	createSearchIssue(t, handler, "PROBE", "Harbour crane schedule", "")
	createSearchIssue(t, handler, "PROBE", "Flamingo enclosure", "")
	document := createProjectDocument(t, handler, "PROBE", "Island notes", "# Notes\nZanzibar ferries.\n")

	picked := pickTerms(t, srv, "PROBE", "flamingo pelican zanzibar crane", relatedExclusion{})
	for _, lexeme := range []string{"flamingo", "zanzibar"} {
		if term, ok := pickedTerm(picked, lexeme); !ok || term.DF != 1 {
			t.Fatalf("picked %+v, want %q at df 1", picked.Terms, lexeme)
		}
	}
	if _, ok := pickedTerm(picked, "pelican"); ok {
		t.Fatalf("picked %v, want no 'pelican': no item holds it", termLexemes(picked))
	}

	excluded := pickTerms(t, srv, "PROBE", "flamingo pelican zanzibar crane", relatedExclusion{artifactID: document.ID})
	if _, ok := pickedTerm(excluded, "zanzibar"); ok {
		t.Fatalf("excluding the document picked %v, want no 'zanzibar': only it holds the word", termLexemes(excluded))
	}
}

func TestRelatedTermsLeaveOutAWordOnlyAnOldDocumentVersionHolds(t *testing.T) {
	t.Parallel()
	handler, _, srv := relatedTermsServer(t)
	issue := createInteractionIssue(t, handler, "OLDV", "Range survey", "The herd crosses in spring.")
	for _, latest := range []string{"quagga", "zebra"} {
		uploadIssueDocument(t, handler, issue.Key, "field-notes.md", "# Field notes\n\nThe "+latest+" sightings in the north.\n")
		picked := pickTerms(t, srv, "OLDV", "quagga zebra", relatedExclusion{})
		if got := termLexemes(picked); !slices.Equal(got, []string{latest}) {
			t.Fatalf("picked %v, want %q alone, the word of the document's latest version", got, latest)
		}
	}
}

func TestRelatedTermsReadNoTermStatistics(t *testing.T) {
	t.Parallel()
	handler, database, srv := relatedTermsServer(t)
	createSuggestionProject(t, handler, "STATS")
	createSearchIssue(t, handler, "STATS", "Lighthouse lens", "")
	createSearchIssue(t, handler, "STATS", "Beacon keeper rota", "")
	const text = "lighthouse beacon"
	before := pickTerms(t, srv, "STATS", text, relatedExclusion{})
	if got, want := termLexemes(before), []string{"beacon", "lighthous"}; !slices.Equal(got, want) {
		t.Fatalf("picked %v before the statistics are written, want %v", got, want)
	}

	seedExec(t, database, "drop the project's statistics", `delete from search_term_stats where project_key = 'STATS'`)
	seedExec(t, database, "drop the project's totals", `delete from search_term_totals where project_key = 'STATS'`)
	seedTermStats(t, database, "STATS", 100000, map[string]int{"lighthous": 40000, "beacon": 40000})
	after := pickTerms(t, srv, "STATS", text, relatedExclusion{})
	if !slices.Equal(after.Terms, before.Terms) || after.Items != before.Items {
		t.Fatalf("with statistics written the pick is %+v over %d items, want %+v over %d as before",
			after.Terms, after.Items, before.Terms, before.Items)
	}
}

// If this test fails because it is brittle, delete it.
func TestRelatedTermsHoldToTheMatchBudget(t *testing.T) {
	t.Parallel()
	picked := chooseAmong(100000,
		map[string]int{"alpha": 1, "bravo": 1, "charli": 1},
		map[string]int{"alpha": 2000, "bravo": 1500, "charli": 100})
	if got := termLexemes(picked); !slices.Equal(got, []string{"charli", "bravo"}) {
		t.Fatalf("picked %v, want charli and bravo (df 1,600) and not alpha, which would make 3,600", got)
	}
}

func TestRelatedTermsHoldToTheMatchBudgetOverTheProjectsItems(t *testing.T) {
	t.Parallel()
	handler, database, srv := relatedTermsServer(t)
	createSuggestionProject(t, handler, "BUDGET")
	issue := createSearchIssue(t, handler, "BUDGET", "Harbour log", "")
	createSearchIssue(t, handler, "BUDGET", "Quokka", "")
	const comments, held, fits = 1500, 140, relatedMatchBudget / 140
	var crowd []string
	for index := range fits + 1 {
		crowd = append(crowd, fmt.Sprintf("zorb%cvex", 'a'+index))
	}
	words := strings.Join(crowd, " ")
	seedExec(t, database, "write the project's comments", `
		insert into comments (issue_key, author, body)
		select $1, '{"kind":"user","id":"alice"}', case when n <= $2::int then $3::text else 'Harbour entry' end
		  from generate_series(1, $4::int) n`, issue, held, words, comments)

	picked := pickTerms(t, srv, "BUDGET", strings.Repeat(words+" ", 5)+"quokka", relatedExclusion{})
	want := append(slices.Clone(crowd[:fits]), "quokka")
	if got := termLexemes(picked); !slices.Equal(got, want) {
		t.Fatalf("picked %v, want %v: %s, in %d items as each word before it is, would take the matches past %d, and quokka, in one, fits",
			got, want, crowd[fits], held, relatedMatchBudget)
	}
	if sum := summedDF(picked); sum != fits*held+1 {
		t.Fatalf("the picked words' summed df = %d, want the %d items that hold each of %d words and the one that holds quokka", sum, held, fits)
	}
}

func seedTermStats(t *testing.T, database *store.Store, project string, items int, df map[string]int) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx,
		`insert into search_term_totals (project_key, items, refreshed_at) values ($1, $2, now())`, project, items); err != nil {
		t.Fatalf("seed %s's totals: %v", project, err)
	}
	for lexeme, ndoc := range df {
		if _, err := database.Pool.Exec(ctx,
			`insert into search_term_stats (project_key, lexeme, ndoc) values ($1, $2, $3)`, project, lexeme, ndoc); err != nil {
			t.Fatalf("seed %s's df of %q: %v", project, lexeme, err)
		}
	}
}

func summedDF(picked relatedTerms) int {
	sum := 0
	for _, term := range picked.Terms {
		sum += term.DF
	}
	return sum
}

func TestRelatedTermsSkipAWordPastTheMatchBudgetAndKeepTheRarerOnes(t *testing.T) {
	t.Parallel()
	picked := chooseAmong(20000,
		map[string]int{"deploy": 30, "rollout": 20, "quokka": 1, "xanthan": 1},
		map[string]int{"deploy": 1800, "rollout": 1500, "quokka": 1, "xanthan": 2})
	if got, want := termLexemes(picked), []string{"deploy", "quokka", "xanthan"}; !slices.Equal(got, want) {
		t.Fatalf("picked %v, want %v: rollout (df 1,500) after deploy (1,800) passes 3,000 and is skipped", got, want)
	}
	if sum := summedDF(picked); sum > relatedMatchBudget {
		t.Fatalf("chosen terms' summed df = %d, past the budget %d", sum, relatedMatchBudget)
	}
}

func TestRelatedTermsSkipASingleWordPastTheMatchBudget(t *testing.T) {
	t.Parallel()
	picked := chooseAmong(100000,
		map[string]int{"alpha": 50, "quokka": 1, "xanthan": 1},
		map[string]int{"alpha": 5000, "quokka": 1, "xanthan": 2})
	if got, want := termLexemes(picked), []string{"quokka", "xanthan"}; !slices.Equal(got, want) {
		t.Fatalf("picked %v, want %v: alpha (df 5,000) passes the budget alone and is skipped", got, want)
	}
}

func TestRelatedTermsRefreshCountsADocumentOnceAtItsLatestVersion(t *testing.T) {
	t.Parallel()
	handler, database, _ := relatedTermsServer(t)
	issue := createInteractionIssue(t, handler, "VERS", "Instruments", "The astrolabe measures altitude.\n")
	edit := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops":   []map[string]string{{"op": "replace", "find": "astrolabe", "with": "sextant"}},
		"actor": sessionActor(),
	})
	if edit.Code != http.StatusOK {
		t.Fatalf("edit document: status=%d body=%s", edit.Code, edit.Body.String())
	}
	testwait.Until(t, "the edit's second artifact version (versions counted)", func() (int, bool) {
		var versions int
		if err := database.Pool.QueryRow(context.Background(), "select count(*) from artifact_versions where artifact_id = $1", issue.PrimaryArtifactID).Scan(&versions); err != nil {
			t.Fatalf("count artifact versions: %v", err)
		}
		return versions, versions >= 2
	})

	if items := refreshTermStats(t, database, "VERS"); items != 2 {
		t.Fatalf("items = %d, want 2: the issue and its spec, once", items)
	}
	rows, err := database.Pool.Query(context.Background(), `select lexeme, ndoc from search_term_stats where project_key = 'VERS'`)
	if err != nil {
		t.Fatalf("read statistics: %v", err)
	}
	ndoc := map[string]int{}
	for rows.Next() {
		var lexeme string
		var count int
		if err := rows.Scan(&lexeme, &count); err != nil {
			t.Fatalf("scan statistics: %v", err)
		}
		ndoc[lexeme] = count
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read statistics: %v", err)
	}
	if _, counted := ndoc["astrolab"]; counted {
		t.Fatalf("statistics %v count 'astrolab', which only the older version holds", ndoc)
	}
	if ndoc["sextant"] != 2 || ndoc["altitud"] != 2 || ndoc["instrument"] != 1 {
		t.Fatalf("statistics %v, want 'sextant' and 'altitud' in the issue and the one latest version, and 'instrument' in the issue alone", ndoc)
	}
}

func TestRelatedTermsQueryCastsAndMatchesTheItemsHoldingTheChosenWords(t *testing.T) {
	t.Parallel()
	handler, database, srv := relatedTermsServer(t)
	createSuggestionProject(t, handler, "CAST")
	walrus := createSearchIssue(t, handler, "CAST", "Walrus migration", "")
	tundra := createSearchIssue(t, handler, "CAST", "Tundra survey", "")
	other := createSearchIssue(t, handler, "CAST", "Glacier survey", "")

	picked := pickTerms(t, srv, "CAST", "Walruses crossing the tundra, 2026", relatedExclusion{})
	if term, _ := pickedTerm(picked, "walrus"); term.Surface != "Walruses" {
		t.Fatalf("walrus's surface = %q, want the text's own 'Walruses'", term.Surface)
	}
	const seen = 9
	rows, err := database.Pool.Query(context.Background(), relatedQOpener(seen)+searchQueryBody(searchKeywordLegsSQL, searchFusedSQL, "", seen),
		picked.TSQuery, "CAST", searchMaxLimit, "", headlineOptions, 0, contracts.SearchKindDepth, searchFusionK,
		refs.VisibilityArg(model.Actor{}), access.VisibilityArgument(everyProjectViewer), false, nil)
	if err != nil {
		t.Fatalf("run the keyword body under the related q: %v", err)
	}
	response, err := scanSearchRows(rows, "", searchMaxLimit, 0, false)
	rows.Close()
	if err != nil {
		t.Fatalf("scan the keyword results: %v", err)
	}
	found := map[string]bool{}
	for _, result := range response.Results {
		if result.Kind == "issue" {
			found[result.ID] = true
		}
	}
	if !found[walrus] || !found[tundra] || found[other] {
		t.Fatalf("issues found %v, want %s and %s and not %s", found, walrus, tundra, other)
	}
}

func TestRelatedTermsSurfacesComeFromTheTitleAlone(t *testing.T) {
	t.Parallel()
	handler, _, srv := relatedTermsServer(t)
	createSuggestionProject(t, handler, "SURF")
	createSearchIssue(t, handler, "SURF", "Walrus migration", "")
	createSearchIssue(t, handler, "SURF", "Tundra survey", "")
	createSearchIssue(t, handler, "SURF", "Glacier survey", "")

	title := "Walruses on the move"
	text := title + "\nThey cross the tundra each spring."
	picked := pickTitledTerms(t, srv, "SURF", text, title, relatedExclusion{})
	walrus, pickedWalrus := pickedTerm(picked, "walrus")
	tundra, pickedTundra := pickedTerm(picked, "tundra")
	if !pickedWalrus || !pickedTundra || walrus.Surface != "Walruses" || tundra.Surface != "" {
		t.Fatalf("terms %+v, want walrus written 'Walruses' as the title has it and tundra, only in the spec, with no surface", picked.Terms)
	}
	untitled := pickTitledTerms(t, srv, "SURF", text, "", relatedExclusion{})
	if got, want := termLexemes(untitled), termLexemes(picked); !slices.Equal(got, want) {
		t.Fatalf("with no title picked %v, want %v as with one", got, want)
	}
}

func TestRelatedTermsSayATextHoldsNoLexeme(t *testing.T) {
	t.Parallel()
	handler, _, srv := relatedTermsServer(t)
	createSuggestionProject(t, handler, "EMPTY")
	for _, text := range []string{"", "   ", "the and of it"} {
		picked := pickTerms(t, srv, "EMPTY", text, relatedExclusion{})
		if !picked.NoLexemes || len(picked.Terms) != 0 {
			t.Fatalf("text %q picked %+v, want no lexemes", text, picked)
		}
	}
}

func TestRelatedTermsTokenizeATextAsADocumentVersionsVectorIsBuilt(t *testing.T) {
	t.Parallel()
	handler, database, srv := relatedTermsServer(t)
	createSuggestionProject(t, handler, "ORDER")
	const inline = "al:::ask{#x} Which? :::pha_"
	document := createProjectDocument(t, handler, "ORDER", "run-notes.md",
		strings.Repeat("alpha_", 8)+inline+strings.Repeat("alpha_", 7)+"beta.example.com\n")
	var markdown string
	var stored []string
	var alphas int
	if err := database.Pool.QueryRow(context.Background(), `
		select markdown, tsvector_to_array(search),
		       coalesce((select array_length(u.positions, 1) from unnest(search) u where u.lexeme = 'alpha'), 0)
		  from artifact_versions
		 where artifact_id = $1 order by number desc limit 1`, document.ID).Scan(&markdown, &stored, &alphas); err != nil {
		t.Fatalf("read the document's version: %v", err)
	}
	if !strings.Contains(markdown, inline) {
		t.Fatalf("stored markdown %q does not keep the inline block inside the run", markdown)
	}
	const host = "beta.example.com"
	if joined := strings.Repeat("alpha_", 16) + host; slices.Contains(stored, joined) || !slices.Contains(stored, host) || alphas != 16 {
		t.Fatalf("stored vector %v of %q, %d positions of alpha: want 16 of alpha and %q, and not %q, the run broken after its sixteenth segment",
			stored, markdown, alphas, host, joined)
	}

	picked := pickTerms(t, srv, "ORDER", markdown, relatedExclusion{})
	if term, ok := pickedTerm(picked, host); !ok || term.DF != 1 {
		t.Fatalf("picked %+v, want %q at df 1, the lexeme the stored vector holds", picked.Terms, host)
	}
	for _, lexeme := range termLexemes(picked) {
		if !slices.Contains(stored, lexeme) {
			t.Fatalf("picked %q, which the stored vector %v does not hold", lexeme, stored)
		}
	}
}

func pickIn(t *testing.T, srv *server, project, text string, exclude relatedExclusion, who model.Actor, drop bool) relatedTerms {
	t.Helper()
	picked, err := srv.pickRelatedTerms(context.Background(), srv.deps.Store.Pool, project, text, text, exclude, who, everyProjectViewer, drop)
	if err != nil {
		t.Fatalf("pick the terms of %q in %s as %q: %v", text, project, who.ID, err)
	}
	return picked
}

func retitleIssue(t *testing.T, handler http.Handler, key, title string) {
	t.Helper()
	if retitled := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"title": title}, "alice"); retitled.Code != http.StatusOK {
		t.Fatalf("retitle %s: status=%d body=%s", key, retitled.Code, retitled.Body.String())
	}
}

func requireQueuedIssue(t *testing.T, database *store.Store, key, lexeme string) {
	t.Helper()
	var queued, held bool
	if err := database.Pool.QueryRow(context.Background(), `
		select exists (select from search_items_queue where kind = 'issue' and item_id = $1),
		       coalesce((select search @@ quote_literal($2)::tsquery from search_items where kind = 'issue' and id = $1), false)`,
		key, lexeme).Scan(&queued, &held); err != nil {
		t.Fatalf("read whether %s is queued: %v", key, err)
	}
	if !queued || held {
		t.Fatalf("%s queued %t, its row of search_items holding %q %t: want it queued and its row without the word", key, queued, lexeme, held)
	}
}

// TestRelatedTermsAreTheKeptCountsLessTheCheckedIssuesRows: a pick counts each word as the kept
// counts do, less the checked issue's own rows of search_items, over every item of the project. The
// issue "Quixotic rollout plan" says "quixotic" on its row, its spec's and a comment's. A retitle
// that the search items worker has not taken changes no count; once the worker takes it, the words
// it added count, but not for a pick that leaves the issue out.
func TestRelatedTermsAreTheKeptCountsLessTheCheckedIssuesRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, _ := relatedTermsServer(t)
	createSuggestionProject(t, handler, "KEPT")
	source := createSearchIssue(t, handler, "KEPT", "Quixotic rollout plan", "The quixotic part.")
	addIssueComment(t, handler, source, "Still quixotic.")
	createSearchIssue(t, handler, "KEPT", "Quixotic gizmo inventory", "")
	drainSearchItems(t, ctx, database)
	lexemes := []string{"gizmo", "quixot", "rollout", "zebu"}
	require := func(when, issueKey string, want map[string]int) {
		t.Helper()
		var items int
		if err := database.Pool.QueryRow(ctx, `select items from search_word_projects where project_key = 'KEPT' and not listed`).Scan(&items); err != nil {
			t.Fatalf("read KEPT's kept item count: %v", err)
		}
		kept := make(map[string]int)
		rows, err := database.Pool.Query(ctx, `
			select c.word, c.items - (select count(*) from search_items s
			                           where s.project_key = 'KEPT' and s.issue_key = $2 and c.word = any(tsvector_to_array(s.search)))
			  from search_word_counts c where c.project_key = 'KEPT' and c.word = any($1)`, lexemes, issueKey)
		if err != nil {
			t.Fatalf("read KEPT's kept word counts: %v", err)
		}
		var word string
		var count int
		if _, err := pgx.ForEachRow(rows, []any{&word, &count}, func() error { kept[word] = count; return nil }); err != nil {
			t.Fatalf("read KEPT's kept word counts: %v", err)
		}
		gotItems, got, err := readRelatedTermCounts(ctx, database.Pool, "KEPT", lexemes, relatedExclusion{issueKey: issueKey}, model.Actor{}, everyProjectViewer)
		if err != nil {
			t.Fatalf("%s, count the words without %q: %v", when, issueKey, err)
		}
		for _, lexeme := range lexemes {
			if got[lexeme] != want[lexeme] || kept[lexeme] != want[lexeme] {
				t.Errorf("%s, without %q %q counts %d and the kept counts less its rows are %d, want %d", when, issueKey, lexeme, got[lexeme], kept[lexeme], want[lexeme])
			}
		}
		if gotItems != items {
			t.Errorf("%s, without %q the project counts %d items, want the kept %d", when, issueKey, gotItems, items)
		}
	}
	every, others := map[string]int{"gizmo": 1, "quixot": 4, "rollout": 1}, map[string]int{"gizmo": 1, "quixot": 1}
	require("as the worker wrote the rows", "", every)
	require("as the worker wrote the rows", source, others)

	retitleIssue(t, handler, source, "Quixotic zebu plan")
	requireQueuedIssue(t, database, source, "zebu")
	require("with the retitle queued", "", every)
	require("with the retitle queued", source, others)

	drainSearchItems(t, ctx, database)
	require("once the worker took the retitle", "", map[string]int{"gizmo": 1, "quixot": 4, "zebu": 1})
	require("once the worker took the retitle", source, others)
}

// TestRelatedTermsCountAMovedPostOnce: a pick reads a moved post's comment alone. Six posts that the
// base wrote as messages say "fathom" on one issue, so the check and the gate pick it at df 6. With
// the rows of the six messages beside their comments', which the base's worker wrote before this
// release's trigger stood, the word counts twice, passes the cut for a common word and is dropped.
// Once the release pass has deleted those rows the picks are as before them, and stay so when the
// base's worker writes the rows again.
func TestRelatedTermsCountAMovedPostOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, srv := relatedTermsServer(t)
	createSuggestionProject(t, handler, "MOVED")
	home := createSearchIssue(t, handler, "MOVED", "Harbour survey", "")
	createSearchIssue(t, handler, "MOVED", "Gannet census", "")
	const posts = 6
	for index := range posts {
		baseIssueMessage(t, database, home, "alice", fmt.Sprintf("The fathom reading of buoy %d.", index))
	}
	drainSearchItems(t, ctx, database)
	const text = "fathom gannet soundings"
	picks := func() [3]relatedTerms {
		t.Helper()
		return [3]relatedTerms{
			pickIn(t, srv, "MOVED", text, relatedExclusion{}, model.Actor{}, dropUnheldTerms),
			pickIn(t, srv, "MOVED", text, relatedExclusion{}, model.Actor{Kind: "user", ID: "alice"}, priceUnheldTerms),
			pickIn(t, srv, "MOVED", text, relatedExclusion{issueKey: home}, model.Actor{}, dropUnheldTerms),
		}
	}
	want := picks()
	for index, name := range []string{"the check", "the gate"} {
		if term, picked := pickedTerm(want[index], "fathom"); !picked || term.DF != posts {
			t.Fatalf("%s picks %+v of posts in their comments' rows alone, want fathom at df %d", name, want[index].Terms, posts)
		}
	}
	write := func(what string) int64 {
		t.Helper()
		written, err := database.Pool.Exec(ctx, `
			insert into search_items (kind, id, project_key, issue_key, author, written_at, node_kind, node_id, name, text, search)
			select 'message', s.id, s.project_key, s.issue_key, s.author, s.written_at, 'message', s.id, s.name, s.text, s.search
			  from search_items s join comments c on c.id::text = s.id
			 where s.kind = 'comment' and c.moved
			on conflict (kind, id) do update set text = excluded.text, search = excluded.search`)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		return written.RowsAffected()
	}
	seedExec(t, database, "stand before this release's trigger", `alter table search_items disable trigger search_items_no_message`)
	if rows := write("write the messages' rows"); rows != posts {
		t.Fatalf("the base's worker wrote %d rows of messages, want %d", rows, posts)
	}
	seedExec(t, database, "stand after this release's trigger", `alter table search_items enable trigger search_items_no_message`)
	if term, picked := pickedTerm(picks()[0], "fathom"); picked {
		t.Fatalf("control: with the messages' rows beside the comments' the check picks fathom at df %d, want it dropped as common", term.DF)
	}
	seedExec(t, database, "a copy that is not done", `update moved_posts_copy set step = '', cursor = null, done = false`)
	storetest.CopyMovedPosts(t, database)
	require := func(when string) {
		t.Helper()
		got := picks()
		for index, name := range []string{"the check's pick", "the gate's pick", "the check's pick without the posts' issue"} {
			if !slices.Equal(got[index].Terms, want[index].Terms) || got[index].Items != want[index].Items {
				t.Errorf("%s, %s = %+v over %d items, want %+v over %d as from the comments' rows alone",
					when, name, got[index].Terms, got[index].Items, want[index].Terms, want[index].Items)
			}
		}
	}
	require("after the release pass")
	if rows := write("write the messages' rows again"); rows != 0 {
		t.Errorf("the base's worker wrote %d rows of messages after the release pass, want none", rows)
	}
	require("after the base's worker wrote again")
}

// TestRelatedTermsReadNothingOfAProjectTheReaderMayNotRead: a reader who may not read the project
// reads no count of it. bob reads OPEN and not VAULT, alice's private project: his picks of
// VAULT's own words, the related-item check's and the near-copy gate's, count no item and no word,
// while alice's count them.
func TestRelatedTermsReadNothingOfAProjectTheReaderMayNotRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, deps, srv := newRegisteredTestServer(t, testServerOptions{})
	createSuggestionProject(t, handler, "OPEN")
	createSuggestionProject(t, handler, "VAULT")
	seedMember(t, database, deps, "bob", "full", "")
	createSearchIssue(t, handler, "VAULT", "Vault ledger audit", "")
	createSearchIssue(t, handler, "VAULT", "Vault ledger rota", "")
	accessWrite(t, database, "give VAULT to alice and make it private", func(tx pgx.Tx) error {
		by := model.Actor{Kind: "user", ID: "alice"}
		if _, _, err := access.SetOwner(ctx, tx, deps.Events, "VAULT", "alice", by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(ctx, tx, deps.Events, "VAULT", model.ProjectPrivate, by)
		return err
	})
	drainSearchItems(t, ctx, database)
	const text = "Vault ledger audit"
	pick := func(login string, drop bool) relatedTerms {
		t.Helper()
		viewer, err := access.Resolve(ctx, database.Pool, model.BrowserActor(login))
		if err != nil {
			t.Fatalf("resolve %s's projects: %v", login, err)
		}
		picked, err := srv.pickRelatedTerms(ctx, database.Pool, "VAULT", text, text, relatedExclusion{},
			model.Actor{Kind: "user", ID: login}, viewer, drop)
		if err != nil {
			t.Fatalf("pick VAULT's words as %s: %v", login, err)
		}
		return picked
	}
	if check := pick("bob", dropUnheldTerms); len(check.Terms) != 0 || check.Items != 0 {
		t.Errorf("bob's check pick of VAULT's words = %+v over %d items, want none over none: he may read no row of VAULT", check.Terms, check.Items)
	}
	if gate := pick("bob", priceUnheldTerms); gate.Items != 0 || slices.ContainsFunc(gate.Terms, func(term relatedTerm) bool { return term.DF != 1 }) {
		t.Errorf("bob's gate pick of VAULT's words = %+v over %d items, want every word priced at df 1 over none: he may read no row of VAULT", gate.Terms, gate.Items)
	}
	if readable := pick("alice", dropUnheldTerms); len(readable.Terms) == 0 || readable.Items == 0 {
		t.Errorf("alice's pick of VAULT's words = %+v over %d items, want them counted: she reads VAULT", readable.Terms, readable.Items)
	}
}

// TestRelatedTermsCountAListedProjectLiveAndTheSameOnceTheWalkFillsIt: a project on the
// not-filled list is counted over search_items as it stands, since its kept counts hold none of
// its rows; once the walk has filled it, the kept counts give the same terms with the same df and
// idf over the same N, for the related-item check's pick and the near-copy gate's. Both N are of
// the rows that hold a word: the project's issues created without a spec each have an empty
// primary document, which holds none.
func TestRelatedTermsCountAListedProjectLiveAndTheSameOnceTheWalkFillsIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, srv := relatedTermsServer(t)
	createSuggestionProject(t, handler, "WALKED")
	for index := range 12 {
		createSearchIssue(t, handler, "WALKED", fmt.Sprintf("Lighthouse lamp %d", index), "")
	}
	createSearchIssue(t, handler, "WALKED", "Beacon keeper rota", "The beacon keeper logs each lamp.")
	createSearchIssue(t, handler, "WALKED", "Foghorn drill", "")
	drainSearchItems(t, ctx, database)
	if err := database.RecountSearchWordCounts(ctx, "WALKED"); err != nil {
		t.Fatalf("list WALKED for a recount: %v", err)
	}
	if !searchWordsListed(t, database, "WALKED") {
		t.Fatal("WALKED is off the not-filled list after its recount listed it")
	}
	const text = "lighthouse beacon keeper foghorn lamp"
	gate := model.Actor{Kind: "user", ID: "alice"}
	before := [2]relatedTerms{
		pickIn(t, srv, "WALKED", text, relatedExclusion{}, model.Actor{}, dropUnheldTerms),
		pickIn(t, srv, "WALKED", text, relatedExclusion{}, gate, priceUnheldTerms),
	}
	if len(before[0].Terms) == 0 || before[0].Items != wordedRows(t, database, "WALKED") {
		t.Fatalf("the listed project's check pick = %+v over %d items, want terms over its rows that hold a word, counted live: its kept counts hold none",
			before[0].Terms, before[0].Items)
	}
	if _, err := database.FillSearchWordCounts(ctx, map[string]int{}); err != nil {
		t.Fatalf("walk search_items for the listed project: %v", err)
	}
	if searchWordsListed(t, database, "WALKED") {
		t.Fatal("WALKED is still on the not-filled list after the walk")
	}
	after := [2]relatedTerms{
		pickIn(t, srv, "WALKED", text, relatedExclusion{}, model.Actor{}, dropUnheldTerms),
		pickIn(t, srv, "WALKED", text, relatedExclusion{}, gate, priceUnheldTerms),
	}
	for index, name := range []string{"the check's pick", "the gate's pick"} {
		if !slices.Equal(after[index].Terms, before[index].Terms) || after[index].Items != before[index].Items {
			t.Errorf("%s from the kept counts = %+v over %d items, want %+v over %d as counted live before the walk",
				name, after[index].Terms, after[index].Items, before[index].Terms, before[index].Items)
		}
	}
}

func searchWordsListed(t *testing.T, database *store.Store, project string) bool {
	t.Helper()
	var listed bool
	if err := database.Pool.QueryRow(t.Context(), `select exists (select from search_word_projects where project_key = $1 and listed)`, project).Scan(&listed); err != nil {
		t.Fatalf("read whether %s is on the word counts' list: %v", project, err)
	}
	return listed
}
