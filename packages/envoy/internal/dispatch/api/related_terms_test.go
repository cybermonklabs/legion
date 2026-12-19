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
	"github.com/sjawhar/envoy/internal/testwait"
)

// relatedTermsServer is a server whose picker a test drives directly, with the handler that
// seeds its items.
func relatedTermsServer(t *testing.T) (http.Handler, *store.Store, *server) {
	t.Helper()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	return handler, database, served
}

// refreshTermStats refreshes the project's statistics and answers its item count;
// refreshTermStatsPass answers the whole of what the pass did.
func refreshTermStats(t *testing.T, database *store.Store, project string) int {
	t.Helper()
	return refreshTermStatsPass(t, database, project).Items
}

// pickTerms picks from text as the related-item check of an ask's question picks, the whole text
// its title: as nobody, for a reader of every project, once the worker has taken every write
// (drainSearchItems), which no test server's worker does.
func pickTerms(t *testing.T, srv *server, project, text string, exclude relatedExclusion) relatedTerms {
	t.Helper()
	return pickTitledTerms(t, srv, project, text, text, exclude)
}

// pickTitledTerms is pickTerms for a text whose title is a part of it, or none.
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

// chooseAmong chooses as the related-item check chooses among a text's lexemes once each is
// counted: tf is each lexeme's frequency in the text, df how many of the project's items hold it,
// and items how many items the project holds. It stands in for a project far larger than a test
// seeds.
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

// wordedRows is how many of the project's rows of search_items hold a word once the worker has
// taken every write (drainSearchItems): the N of a pick by a reader who may be given every row.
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

// A 10,000-word spec offers far more distinctive words than the keyword query may OR together;
// the picker keeps relatedTermLimit of them.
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
	if got := strings.Count(picked.TSQuery, " | ") + 1; got != relatedTermLimit {
		t.Fatalf("tsquery %q holds %d lexemes, want %d", picked.TSQuery, got, relatedTermLimit)
	}
}

// A word in more than a tenth of the project's items, where a tenth is past relatedCommonFloor,
// is what made the old query match thousands of rows; the picker leaves it out and keeps the rare
// words beside it. N is the project's rows that hold a word (wordedRows): each issue's, and not
// the empty primary document an issue created without a spec has.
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

// Numbers, versions, dates and hashes match nothing related, so the picker never chooses them,
// even where they are the rarest lexemes of the text.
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

// The source's own items count toward no df: a word only the source holds, on its issue, its spec
// and its comment, is never picked, while it is for a check with nothing excluded.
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

// Each df counts every item the project holds now: a word each item holds counts, the excluded
// source's items aside, and a word no item holds is not picked.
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

// The pick reads neither search_term_stats nor search_term_totals, which the leased refresh keeps
// for the release before: statistics that say the project holds 100,000 items and every word of
// the text in 40,000 of them change nothing it chooses.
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

// The pick leaves out a term whose df would take the summed df past relatedMatchBudget, which
// bounds the rows the keyword query matches.
func TestRelatedTermsHoldToTheMatchBudget(t *testing.T) {
	t.Parallel()
	// 100,000 items, so no df below is too common, and three lexemes whose df sum past the budget.
	picked := chooseAmong(100000,
		map[string]int{"alpha": 1, "bravo": 1, "charli": 1},
		map[string]int{"alpha": 2000, "bravo": 1500, "charli": 100})
	if got := termLexemes(picked); !slices.Equal(got, []string{"charli", "bravo"}) {
		t.Fatalf("picked %v, want charli and bravo (df 1,600) and not alpha, which would make 3,600", got)
	}
}

// seedTermStats writes a project's statistics directly: items as its N, and each lexeme's df.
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

// summedDF is the df the chosen terms add up to, which relatedMatchBudget bounds.
func summedDF(picked relatedTerms) int {
	sum := 0
	for _, term := range picked.Terms {
		sum += term.DF
	}
	return sum
}

// A word the budget has no room for is skipped, not the end of the pick: two mid-df words a text
// repeats outrank two rare words it names once, and once the first is chosen the second would pass
// the budget, yet the rare words scored below it still fit and are chosen.
func TestRelatedTermsSkipAWordPastTheMatchBudgetAndKeepTheRarerOnes(t *testing.T) {
	t.Parallel()
	// 20,000 items: a tenth is 2,000, so none of these is too common.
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

// In a project where a tenth of the items is past the budget, one allowed word can pass it alone;
// scoring first, it is skipped and the rare words are still chosen, where stopping at it chose
// nothing.
func TestRelatedTermsSkipASingleWordPastTheMatchBudget(t *testing.T) {
	t.Parallel()
	// 100,000 items: a tenth is 10,000, so a df of 5,000 is not too common but passes 3,000.
	picked := chooseAmong(100000,
		map[string]int{"alpha": 50, "quokka": 1, "xanthan": 1},
		map[string]int{"alpha": 5000, "quokka": 1, "xanthan": 2})
	if got, want := termLexemes(picked), []string{"quokka", "xanthan"}; !slices.Equal(got, want) {
		t.Fatalf("picked %v, want %v: alpha (df 5,000) passes the budget alone and is skipped", got, want)
	}
	if picked.TSQuery != "'quokka' | 'xanthan'" {
		t.Fatalf("tsquery = %q, want the two rare words ORed", picked.TSQuery)
	}
}

// The refresh reads each document at its latest version only, as search does, and counts it once.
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
	// Two of the project's items hold the latest version's words: the document, and the issue,
	// whose own vector carries its primary document's text (20261105145242). The title's word is
	// the issue's alone, which is what tells the two items apart in the counts.
	if ndoc["sextant"] != 2 || ndoc["altitud"] != 2 || ndoc["instrument"] != 1 {
		t.Fatalf("statistics %v, want 'sextant' and 'altitud' in the issue and the one latest version, and 'instrument' in the issue alone", ndoc)
	}
}

// The pick's tsquery is cast as it stands (relatedQOpener) and, through search's own keyword
// body, finds the items holding the chosen words and none holding only words it left out.
func TestRelatedTermsQueryCastsAndMatchesTheItemsHoldingTheChosenWords(t *testing.T) {
	t.Parallel()
	handler, database, srv := relatedTermsServer(t)
	createSuggestionProject(t, handler, "CAST")
	walrus := createSearchIssue(t, handler, "CAST", "Walrus migration", "")
	tundra := createSearchIssue(t, handler, "CAST", "Tundra survey", "")
	other := createSearchIssue(t, handler, "CAST", "Glacier survey", "")

	picked := pickTerms(t, srv, "CAST", "Walruses crossing the tundra, 2026", relatedExclusion{})
	if picked.TSQuery != "'walrus' | 'tundra'" && picked.TSQuery != "'tundra' | 'walrus'" {
		t.Fatalf("tsquery = %q, want walrus and tundra quoted and ORed", picked.TSQuery)
	}
	if term, _ := pickedTerm(picked, "walrus"); term.Surface != "Walruses" {
		t.Fatalf("walrus's surface = %q, want the text's own 'Walruses'", term.Surface)
	}
	// The related q binds nothing of its own but the viewer, so the body's own eight parameters
	// are followed by the acting credential at $9, the viewer at $10 and the snippet-origin flag
	// and cut at $11 and $12.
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

// A term is written as the title spells it, and as its lexeme where only the spec holds it: the
// spec's words are never mapped, which is what keeps a 10,000-word spec's pick fast. The title
// chooses no term: the same text picks the same lexemes with no title at all.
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

// A text with no lexeme, blank or stopwords alone, says so, so the check can answer that it made
// no search.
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

// The picker tokenizes a text as a document version's vector is built: the ask blocks removed,
// then search_text, both through search_document_text. Underscore runs either side of an ask block
// written inline join once the block is removed, and search_text then breaks the joined run after
// its sixteenth segment as it breaks any other: the stored vector holds the run's sixteen words and
// the host name after them, and no host name of the whole run, and the picker reads the same.
// Applied in the other order, search_text left the joined run whole and handed the parser a run
// nothing had broken.
func TestRelatedTermsTokenizeATextAsADocumentVersionsVectorIsBuilt(t *testing.T) {
	t.Parallel()
	handler, database, srv := relatedTermsServer(t)
	createSuggestionProject(t, handler, "ORDER")
	// The block splits a segment, so no underscore meets it, which the stored markdown would
	// escape: stripped, "al" and "pha_" join into the run's ninth segment.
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

// pickIn picks text in project, the whole text its title, as who under every project with drop,
// on the pool as the related-item check picks, with no drain before it: a write the worker has not
// taken stays queued.
func pickIn(t *testing.T, srv *server, project, text string, exclude relatedExclusion, who model.Actor, drop bool) relatedTerms {
	t.Helper()
	picked, err := srv.pickRelatedTerms(context.Background(), srv.deps.Store.Pool, project, text, text, exclude, who, everyProjectViewer, drop)
	if err != nil {
		t.Fatalf("pick the terms of %q in %s as %q: %v", text, project, who.ID, err)
	}
	return picked
}

// retitleIssue sets key's title as alice, which queues the issue for the search items worker and
// runs no drain of the queue.
func retitleIssue(t *testing.T, handler http.Handler, key, title string) {
	t.Helper()
	if retitled := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"title": title}, "alice"); retitled.Code != http.StatusOK {
		t.Fatalf("retitle %s: status=%d body=%s", key, retitled.Code, retitled.Body.String())
	}
}

// requireQueuedIssue fails t unless a row of search_items_queue names the issue key and its row of
// search_items does not hold lexeme yet: a pick that reads search_items as it stands reads the
// issue without its last write.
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

// TestRelatedTermsCountAQueuedEditBeforeTheWorkerTakesIt: a pick counts a write the search items
// worker has not taken as the worker will write it. "Harbour crane schedule" retitled "Harbour
// zeppelin schedule", whose queue row no batch has taken while search_items holds the old title,
// counts toward "zeppelin" and no longer toward "crane"; once a batch takes it the pick is the
// same.
func TestRelatedTermsCountAQueuedEditBeforeTheWorkerTakesIt(t *testing.T) {
	t.Parallel()
	handler, database, srv := relatedTermsServer(t)
	createSuggestionProject(t, handler, "QUEUED")
	edited := createSearchIssue(t, handler, "QUEUED", "Harbour crane schedule", "")
	createSearchIssue(t, handler, "QUEUED", "Flamingo enclosure", "")
	drainSearchItems(t, context.Background(), database)
	retitleIssue(t, handler, edited, "Harbour zeppelin schedule")
	requireQueuedIssue(t, database, edited, "zeppelin")

	const text = "zeppelin crane flamingo"
	before := pickIn(t, srv, "QUEUED", text, relatedExclusion{}, model.Actor{}, dropUnheldTerms)
	if term, ok := pickedTerm(before, "zeppelin"); !ok || term.DF != 1 {
		t.Fatalf("before the worker takes the retitle picked %+v, want 'zeppelin' at df 1: the retitled issue holds it", before.Terms)
	}
	if _, ok := pickedTerm(before, "crane"); ok {
		t.Fatalf("before the worker takes the retitle picked %v, want no 'crane': only the issue's old title held it", termLexemes(before))
	}
	drainSearchItems(t, context.Background(), database)
	if after := pickIn(t, srv, "QUEUED", text, relatedExclusion{}, model.Actor{}, dropUnheldTerms); !slices.Equal(after.Terms, before.Terms) || after.Items != before.Items {
		t.Fatalf("once the worker took the retitle picked %+v over %d items, want %+v over %d as before it",
			after.Terms, after.Items, before.Terms, before.Items)
	}
}

// TestRelatedTermsCountARowReservedForItsAuthorForItsAuthorAlone: a row whose node is reserved for
// its author counts in its author's pick and in no other reader's. With "Quillwort survey"
// reserved for alice, her pick counts "quillwort" at df 1 and bob's leaves the word out over one
// item fewer; so it stays while a queue row names the issue, which the pick reads live.
func TestRelatedTermsCountARowReservedForItsAuthorForItsAuthorAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, srv := relatedTermsServer(t)
	createSuggestionProject(t, handler, "RESERVE")
	reserved := createSearchIssue(t, handler, "RESERVE", "Quillwort survey", "")
	createSearchIssue(t, handler, "RESERVE", "Harbour lantern rota", "")
	drainSearchItems(t, ctx, database)
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		return reserveSearchItemNode(ctx, tx, "issue", reserved)
	}); err != nil {
		t.Fatalf("reserve %s's node for %s: %v", reserved, searchItemsAuthor.ID, err)
	}
	const text = "quillwort harbour"
	requireAuthorAlone := func(when string) {
		t.Helper()
		author := pickIn(t, srv, "RESERVE", text, relatedExclusion{}, searchItemsAuthor, dropUnheldTerms)
		reader := pickIn(t, srv, "RESERVE", text, relatedExclusion{}, searchItemsReader, dropUnheldTerms)
		if term, ok := pickedTerm(author, "quillwort"); !ok || term.DF != 1 {
			t.Errorf("%s, %s's pick = %+v, want 'quillwort' at df 1: the node is reserved for her", when, searchItemsAuthor.ID, author.Terms)
		}
		if _, ok := pickedTerm(reader, "quillwort"); ok || reader.Items != author.Items-1 {
			t.Errorf("%s, %s's pick = %+v over %d items, want no 'quillwort' over one item fewer than %s's %d",
				when, searchItemsReader.ID, reader.Terms, reader.Items, searchItemsAuthor.ID, author.Items)
		}
	}
	requireAuthorAlone("with the issue as the worker wrote it")
	seedExec(t, database, "a queue row naming the reserved issue",
		`insert into search_items_queue (kind, item_id) values ('issue', $1)`, reserved)
	requireAuthorAlone("with a queue row naming the issue")
}

// TestRelatedTermsTakeTheExcludedOwnersRowsOffTheWordsAlone: the excluded owner's rows count
// toward no df and still count in N, as the rows the pick reads hold them. With the issue
// "Quixotic rollout plan" excluded, which says "quixotic" on its row, its spec's and a comment's,
// the word is not picked, over the N of a pick with nothing excluded. Retitled to say "zebu" too,
// a write the worker has not taken, the issue counts toward "zebu" for a pick with nothing
// excluded and toward no word for one that excludes it; once the worker takes the retitle both
// picks are the same.
func TestRelatedTermsTakeTheExcludedOwnersRowsOffTheWordsAlone(t *testing.T) {
	t.Parallel()
	handler, database, srv := relatedTermsServer(t)
	createSuggestionProject(t, handler, "OWNED")
	source := createSearchIssue(t, handler, "OWNED", "Quixotic rollout plan", "The quixotic part.")
	addIssueComment(t, handler, source, "Still quixotic.")
	createSearchIssue(t, handler, "OWNED", "Gizmo inventory", "")
	drainSearchItems(t, context.Background(), database)
	const text = "quixotic gizmo zebu"
	picks := func() (unexcluded, excluded relatedTerms) {
		t.Helper()
		return pickIn(t, srv, "OWNED", text, relatedExclusion{}, model.Actor{}, dropUnheldTerms),
			pickIn(t, srv, "OWNED", text, relatedExclusion{issueKey: source}, model.Actor{}, dropUnheldTerms)
	}
	unexcluded, excluded := picks()
	if term, ok := pickedTerm(unexcluded, "quixot"); !ok || term.DF != 3 {
		t.Fatalf("with nothing excluded picked %+v, want 'quixot' at df 3 (the issue, its spec, its comment)", unexcluded.Terms)
	}
	if got := termLexemes(excluded); !slices.Equal(got, []string{"gizmo"}) || excluded.Items != unexcluded.Items {
		t.Fatalf("excluding %s picked %v over %d items, want only 'gizmo' over the %d items of a pick with nothing excluded",
			source, got, excluded.Items, unexcluded.Items)
	}

	retitleIssue(t, handler, source, "Quixotic zebu rollout plan")
	requireQueuedIssue(t, database, source, "zebu")
	unexcluded, excluded = picks()
	if term, ok := pickedTerm(unexcluded, "zebu"); !ok || term.DF != 1 {
		t.Fatalf("with the retitle queued and nothing excluded picked %+v, want 'zebu' at df 1: the retitled issue holds it", unexcluded.Terms)
	}
	if got := termLexemes(excluded); !slices.Equal(got, []string{"gizmo"}) || excluded.Items != unexcluded.Items {
		t.Fatalf("with the retitle queued, excluding %s picked %v over %d items, want only 'gizmo' over the %d items of a pick with nothing excluded",
			source, got, excluded.Items, unexcluded.Items)
	}
	drainSearchItems(t, context.Background(), database)
	takenUnexcluded, takenExcluded := picks()
	for _, compared := range []struct {
		name          string
		before, after relatedTerms
	}{{"with nothing excluded", unexcluded, takenUnexcluded}, {"excluding " + source, excluded, takenExcluded}} {
		if !slices.Equal(compared.after.Terms, compared.before.Terms) || compared.after.Items != compared.before.Items {
			t.Errorf("%s, once the worker took the retitle picked %+v over %d items, want %+v over %d as before it",
				compared.name, compared.after.Terms, compared.after.Items, compared.before.Terms, compared.before.Items)
		}
	}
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
	listed := func() bool {
		t.Helper()
		var listed bool
		if err := database.Pool.QueryRow(ctx, `select `+store.SearchWordCountsListedSQL, "WALKED").Scan(&listed); err != nil {
			t.Fatalf("read whether WALKED is on the not-filled list: %v", err)
		}
		return listed
	}
	if err := database.RecountSearchWordCounts(ctx, "WALKED"); err != nil {
		t.Fatalf("list WALKED for a recount: %v", err)
	}
	if !listed() {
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
	if _, err := database.FillSearchWordCounts(ctx); err != nil {
		t.Fatalf("walk search_items for the listed project: %v", err)
	}
	if listed() {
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
