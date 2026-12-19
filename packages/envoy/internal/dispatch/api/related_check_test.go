package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// relatedOwnerKeys is the issue each related item stands for, in order.
func relatedOwnerKeys(related []model.WriteSuggestion) []string {
	keys := make([]string, len(related))
	for index, item := range related {
		keys[index] = item.Owner.Key
	}
	return keys
}

// issueSuggestions reads a write response's advice.suggestions, failing when it has none.
func issueSuggestions(t *testing.T, what string, response *httptest.ResponseRecorder) testSuggestions {
	t.Helper()
	var envelope struct {
		Advice *testAdvisedSuggestions `json:"advice"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode %s: %v", what, err)
	}
	if envelope.Advice == nil || envelope.Advice.Suggestions == nil {
		t.Fatalf("%s: advice.suggestions missing: %s", what, response.Body.String())
	}
	return *envelope.Advice.Suggestions
}

// relatedCheckRow is one related_checks row as a test reads it.
type relatedCheckRow struct {
	Project      string
	SourceKind   string
	SourceIssue  *string
	SourceAsk    *string
	ActorKind    string
	ActorID      string
	Outcome      string
	Search       *string
	Reason       *string
	Terms        []string
	KeywordMS    *int
	MeaningMS    *int
	TotalMS      int
	RelatedCount int
}

func readRelatedCheckRows(t *testing.T, database *store.Store, where string, args ...any) []relatedCheckRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select project_key, source_kind, source_issue_key, source_ask_id::text, actor_kind, actor_id, outcome, search,
		       reason, terms, keyword_ms, meaning_ms, total_ms, related_count
		  from related_checks where `+where+` order by created_at`, args...)
	if err != nil {
		t.Fatalf("read related_checks: %v", err)
	}
	defer rows.Close()
	var found []relatedCheckRow
	for rows.Next() {
		var row relatedCheckRow
		if err := rows.Scan(&row.Project, &row.SourceKind, &row.SourceIssue, &row.SourceAsk, &row.ActorKind, &row.ActorID,
			&row.Outcome, &row.Search, &row.Reason, &row.Terms, &row.KeywordMS, &row.MeaningMS, &row.TotalMS, &row.RelatedCount); err != nil {
			t.Fatalf("scan related_checks: %v", err)
		}
		found = append(found, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read related_checks: %v", err)
	}
	return found
}

// seedRelatedTitles writes a title-only corpus without running a write and its own check
// for each row. High numbers leave room for the fixture's real creates.
func seedRelatedTitles(t *testing.T, database *store.Store, project string, titles []string) []string {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		insert into issues (key, project_key, number, title, status, created_by, rank)
		select $1::text || '-' || (1000 + n), $1, 1000 + n, title, 'todo',
		       '{"kind":"user","id":"alice"}', 'Z' || (1000 + n)
		  from unnest($2::text[]) with ordinality as fixture(title, n)
	`, project, titles); err != nil {
		t.Fatalf("seed %s issue titles: %v", project, err)
	}
	keys := make([]string, len(titles))
	for i := range titles {
		keys[i] = fmt.Sprintf("%s-%d", project, 1001+i)
	}
	return keys
}

// seedRelatedVectors puts settled vectors of real issue rows into the same index the check reads.
func seedRelatedVectors(t *testing.T, database *store.Store, embedder embed.Embedder, keys []string, vectors [][]float32) {
	t.Helper()
	literals := make([]string, len(vectors))
	for i, vector := range vectors {
		literals[i] = embed.Literal(vector)
	}
	tag, err := database.Pool.Exec(t.Context(), `
		update embeddings e
		   set embedding = v.embedding::vector, model = $3, embedded_hash = e.content_hash, embedded_at = now()
		  from unnest($1::text[], $2::text[]) as v(key, embedding)
		 where e.kind = 'issue' and e.id = v.key
	`, keys, literals, embedder.Identity())
	if err != nil || tag.RowsAffected() != int64(len(keys)) {
		t.Fatalf("seed %d issue vectors: updated %d, error %v", len(keys), tag.RowsAffected(), err)
	}
}

// openRelatedFixtureAsks uses the route so each ask starts with its opening event
// and the projections the answer and resolve routes need.
func openRelatedFixtureAsks(t *testing.T, handler http.Handler, owners, questions []string) []string {
	t.Helper()
	ids := make([]string, len(owners))
	for i, owner := range owners {
		ids[i] = openRelatedAsk(t, handler, owner, questions[i])
	}
	return ids
}

// One word every item of the project shares and words only one item holds: the check searches
// for the rare words, so it lists that one item and none of the thirty that share only the common
// word. The old query ORed every word of the text and listed common-word matches beside it.
func TestRelatedCheckListsTheRareWordMatchNotTheCommonWordMatches(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{clock: clocktest.Held()})
	createSuggestionProject(t, handler, "RARE")
	titles := make([]string, 30)
	for index := range titles {
		titles[index] = fmt.Sprintf("Dashboard tile quo%c%cvex", 'a'+index/26, 'a'+index%26)
	}
	keys := seedRelatedTitles(t, database, "RARE", append(titles, "Dashboard ledger for zymurgy batches"))
	common, target := keys[:len(titles)], keys[len(titles)]
	refreshTermStats(t, database, "RARE")

	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "RARE", "title": "Zymurgy ledger totals are wrong on the dashboard", "force": true,
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", response.Code, response.Body.String())
	}
	suggestions := issueSuggestions(t, "the new issue", response)
	if len(suggestions.Related) != 1 || relatedIndex(suggestions.Related, target) != 0 {
		t.Fatalf("related = %+v, want %s alone, none of the issues sharing only \"dashboard\" (%v)", suggestions.Related, target, common[:3])
	}
	if suggestions.Outcome != "found" || suggestions.Search != "keywords_only" || suggestions.SearchNote != "meaning search is off on this server" {
		t.Fatalf("suggestions = %+v, want found, keywords only, because meaning search is off", suggestions)
	}
	if !strings.Contains(suggestions.SearchQuery, "Zymurgy") || !strings.Contains(suggestions.SearchQuery, "ledger") ||
		strings.Contains(strings.ToLower(suggestions.SearchQuery), "dashboard") {
		t.Fatalf("search_query = %q, want the rare words as the title spells them and not the common one", suggestions.SearchQuery)
	}
}

// An item holding three of the text's rare words once each is listed above one repeating a
// fourth, as rare, eight times, by both of the check's queries: an item ranks by the summed idf
// of the chosen words it holds, where ts_rank_cd's cover density counted every repetition and
// listed the repeater first. The meaning stage answers here with no item near the text's
// meaning, so its order is its keyword arms'.
func TestRelatedCheckRanksMoreChosenWordsAboveOneRepeated(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{clock: clocktest.Held()})
	createSuggestionProject(t, handler, "COORD")
	titles := []string{strings.Repeat("Marmot ", 8), "Zymurgy ledger quokka"}
	for index := range 5 {
		titles = append(titles, fmt.Sprintf("Unrelated filler issue %d", index))
	}
	keys := seedRelatedTitles(t, database, "COORD", titles)
	repeater, holder := keys[0], keys[1]
	refreshTermStats(t, database, "COORD")
	// Neither check records anything, so both can read the same corpus and statistics.
	for _, stage := range []struct {
		name     string
		embedder embed.Embedder
		search   string
	}{
		{"keywords only", nil, "keywords_only"},
		{"meaning and keywords", &fakeEmbedder{}, "meaning_and_keywords"},
	} {
		t.Run(stage.name, func(t *testing.T) {
			t.Parallel()
			deps := deps
			deps.Embedder = stage.embedder
			suggestions := awaitRelatedCheck(t, directServer(deps),
				relatedInput{project: "COORD", text: "Zymurgy ledger quokka marmot", viewer: fixedRelatedViewer(everyProjectViewer)})
			if suggestions.Search != stage.search {
				t.Fatalf("suggestions = %+v, want searched by %s", suggestions, stage.search)
			}
			if got := relatedOwnerKeys(suggestions.Related); !slices.Equal(got, []string{holder, repeater}) {
				t.Fatalf("related = %v, want %s (three chosen words once each) above %s (one chosen word eight times)", got, holder, repeater)
			}
		})
	}
}

// meaningServer is a server with embedder configured, and the direct server a test runs the check
// on.
func meaningServer(t *testing.T, embedder *fakeEmbedder) (http.Handler, *store.Store, *server) {
	t.Helper()
	handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder})
	return handler, database, directServer(deps)
}

// meaningVerdictBound is the bound a case of another file gives the related-item check when its
// verdict is what the check's meaning stage found (withRelatedBound,
// testServerOptions.relatedBound): the moment the shared wait gives up (testwait.GiveUpAt), read
// now, and under -timeout 0 a span past the run. The stage's own answer then decides, and a stage
// that never answers ends the check with the keyword stage's answer, which fails the case by name.
// This file's cases hold the server's clock instead (onHeldClock); the helper stays for the
// callers in other files until they hold the clock too.
func meaningVerdictBound(t *testing.T) time.Duration {
	t.Helper()
	return sharedWaitBound(t)
}

// sharedWaitBound is the time left before the shared wait gives up, or a span past the run
// when the test binary has no deadline.
func sharedWaitBound(t *testing.T) time.Duration {
	t.Helper()
	end, bounded := testwait.GiveUpAt(t)
	if !bounded {
		return pastTheRun
	}
	return max(time.Nanosecond, end.Sub(testwait.Now()))
}

// withRelatedBound gives s's related-item check bound for its meaning allowance and its wait for
// the cross-project leg (meaningBound, crossProjectWait), and bound plus the time production leaves
// the keyword stage past the meaning allowance for its own allowance (suggestionTimeout). The
// meaning deadline still comes first, so a meaning stage that never answers ends the check by
// keywords, saying the meaning search did not answer, as in production; with both at bound the
// check's own deadline would fall a moment later and race it. Zero leaves s on production's
// bounds. It answers s.
func (s *server) withRelatedBound(bound time.Duration) *server {
	if bound != 0 {
		s.meaningBound, s.crossProjectWait = bound, bound
		s.suggestionTimeout = bound + relatedCheckAllowance - relatedMeaningAllowance
	}
	return s
}

// meaningVerdictServer gives a direct check the shared wait's bound so that callers that
// invoke relatedCheck synchronously can still get an answer if the meaning stage never answers.
func meaningVerdictServer(t *testing.T, deps Deps) *server {
	t.Helper()
	return directServer(deps).withRelatedBound(meaningVerdictBound(t))
}

// onHeldClock puts srv on a clock that moves only when the case moves it (clocktest.Held), so no
// bound of a check - its allowance, its meaning deadline, its record's bound - ends on its own.
func onHeldClock(srv *server) *server {
	srv.deps.Clock = clocktest.Held()
	return srv
}

// binaryDeadlineMargin is what the shared wait leaves of the test binary's deadline for a failed
// case's cleanups (testwait's margin), named here for the callers in other files that print it.
const binaryDeadlineMargin = 30 * time.Second

// binaryDeadlineGuard fires at the moment the shared wait gives up (testwait.GiveUpAt), and never
// when the binary runs without a deadline (-timeout 0), for the callers in other files that select
// on a channel. It takes no bound of its own: the moment is the shared wait's.
func binaryDeadlineGuard(t *testing.T) <-chan time.Time {
	t.Helper()
	end, bounded := testwait.GiveUpAt(t)
	if !bounded {
		return nil
	}
	ch := make(chan time.Time, 1)
	if !testwait.Now().Before(end) {
		ch <- end
		return ch
	}
	stop := context.AfterFunc(testwait.Context(t), func() { ch <- end })
	testcleanup.Add(t, func() { stop() })
	return ch
}

// answeredBeforeTheBinaryDeadline runs run on another goroutine and receives its answer
// through the shared wait. run must not call FailNow.
func answeredBeforeTheBinaryDeadline[T any](t *testing.T, what string, run func() T) T {
	t.Helper()
	answered := make(chan T, 1)
	go func() { answered <- run() }()
	return testwait.Receive(t, what+" to answer", answered)
}

// heldQueryEmbedder reaches the caller's embedding context but never produces a vector.
type heldQueryEmbedder struct {
	*fakeEmbedder
	called chan context.Context
}

func (e *heldQueryEmbedder) Embed(ctx context.Context, _ []string, _ embed.InputType) ([][]float32, error) {
	e.called <- ctx
	<-ctx.Done()
	return nil, ctx.Err()
}

// An item whose meaning matches and which holds none of the text's words is found by the meaning
// search, and the result says it searched by meaning and keywords.
func TestRelatedCheckMeaningListsASameMeaningItemWithNoSharedWord(t *testing.T) {
	t.Parallel()
	const title, spec = "Nightly backups overrun their window", "The backup job runs past six in the morning."
	const text = "Archive snapshots finish late"
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		issueEmbeddingText(title, spec): angledVector(0.9, 2),
		text:                            queryVector(),
	}}
	handler, database, srv := meaningServer(t, embedder)
	createSuggestionProject(t, handler, "MEAN")
	key := createSearchIssue(t, handler, "MEAN", title, spec)
	processAllPending(t, database, embedder)

	suggestions := awaitRelatedCheck(t, onHeldClock(srv), relatedInput{project: "MEAN", text: text, viewer: fixedRelatedViewer(everyProjectViewer)})
	if suggestions.Outcome != "found" || suggestions.Search != "meaning_and_keywords" || suggestions.SearchNote != "" {
		t.Fatalf("suggestions = %+v, want found by meaning and keywords", suggestions)
	}
	if !slices.Contains(relatedOwnerKeys(suggestions.Related), key) {
		t.Fatalf("related = %+v, want %s, which means the same and shares no word", suggestions.Related, key)
	}
}

// The same item behind a full page of keyword matches. The check pages suggestionSearchDepth
// rows, and ten items each holding one chosen word of the text fill it; the eleventh item holds
// no word of the text at all and only means the same. It is listed because the check scores its
// two legs by the rank each gave a row (relatedFusedSQL), under which the meaning leg's first
// row stands level with the keyword leg's first row. Scored by search's weighted sum
// (searchFusedSQL) the check cannot list it: that sum weighs the keyword leg's
// relatedCoordinationRank, a sum of BM25 idf worth about two for one matched lexeme, against a
// cosine worth at most searchMeaningWeight, so each of the ten outscores the meaning-only item
// several times over and takes a place in the page ahead of it.
//
// The keyword-only run first is what says the page really is crowded: every item it lists is one
// of the ten, so the meaning-only item is reached by the meaning leg and by nothing else.
func TestRelatedCheckMeaningListsASameMeaningItemBehindAFullKeywordPage(t *testing.T) {
	t.Parallel()
	const title, spec = "Nightly backups overrun their window", "The backup job runs past six in the morning."
	// One word per crowding item, each held by that item alone, so the picker chooses all ten: it
	// drops a word no item of the project holds and a word more than a tenth of the project holds
	// (pickRelatedTerms), and these are neither. The text's own words share nothing with the
	// same-meaning issue's title or spec.
	words := make([]string, suggestionSearchDepth)
	for index := range words {
		words[index] = fmt.Sprintf("zymur%cvex", 'a'+index)
	}
	text := "Archive snapshots finish late " + strings.Join(words, " ")
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		issueEmbeddingText(title, spec): angledVector(0.9, 2),
		text:                            queryVector(),
	}}
	handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder, clock: clocktest.Held()})
	srv := directServer(deps)
	createSuggestionProject(t, handler, "CROWD")
	titles := make([]string, len(words))
	vectors := make([][]float32, len(words))
	for index, word := range words {
		titles[index] = fmt.Sprintf("Filler %d holding %s", index, word)
		vectors[index] = defaultVector() // Well under searchMeaningFloor.
	}
	crowd := seedRelatedTitles(t, database, "CROWD", titles)
	seedRelatedVectors(t, database, embedder, crowd, vectors)
	key := createSearchIssue(t, handler, "CROWD", title, spec)
	refreshTermStats(t, database, "CROWD")
	processAllPending(t, database, embedder)

	crowded := awaitRelatedCheck(t, srv, relatedInput{project: "CROWD", text: text, keywordsOnly: true, viewer: fixedRelatedViewer(everyProjectViewer)})
	if crowded.Outcome != "found" || crowded.Search != "keywords_only" || len(crowded.Related) != suggestionRelatedCount {
		t.Fatalf("the keyword-only check = %+v, want %d items found by keywords only", crowded, suggestionRelatedCount)
	}
	for _, owner := range relatedOwnerKeys(crowded.Related) {
		if !slices.Contains(crowd, owner) {
			t.Fatalf("the keyword-only check listed %s, want only the %d issues each holding a chosen word (%v): "+
				"its page is not crowded, so the meaning run below would decide nothing", owner, len(crowd), crowd)
		}
	}

	suggestions := awaitRelatedCheck(t, srv, relatedInput{project: "CROWD", text: text, viewer: fixedRelatedViewer(everyProjectViewer)})
	if suggestions.Outcome != "found" || suggestions.Search != "meaning_and_keywords" || suggestions.SearchNote != "" {
		t.Fatalf("suggestions = %+v, want found by meaning and keywords", suggestions)
	}
	if !slices.Contains(relatedOwnerKeys(suggestions.Related), key) {
		t.Fatalf("related = %v, want %s, which means the same and shares no word, among them though %d items each share one",
			relatedOwnerKeys(suggestions.Related), key, len(crowd))
	}
}

// The meaning stage runs the exclusion too, in the statement it reads the index with: ten
// excluded issues nearer the text than the keeper fill the window the page takes
// (suggestionSearchDepth rows), and the check still finds the keeper and still says it searched
// by meaning and keywords. Left out after the page instead, the ten take every place in it and
// the keeper, eleventh by vector, is never seen (INFRA-1160).
func TestRelatedCheckMeaningLeavesExcludedIssuesOutOfItsWindow(t *testing.T) {
	t.Parallel()
	const text = "Archive snapshots finish late"
	const keeperTitle = "Our own nightly backup cousin"
	embedder := &fakeEmbedder{vectors: map[string][]float32{text: queryVector()}}
	handler, database, deps := newTestServer(t, testServerOptions{clock: clocktest.Held()})
	deps.Embedder = embedder
	srv := directServer(deps)
	createSuggestionProject(t, handler, "MWIN")
	titles, vectors := relatedVectorCrowd(suggestionSearchDepth)
	keys := seedRelatedTitles(t, database, "MWIN", append(titles, keeperTitle))
	seedRelatedVectors(t, database, embedder, keys, append(vectors, relatedArcVector(0.8)))
	excluded, keeper := keys[:len(titles)], keys[len(titles)]
	crowded := awaitRelatedCheck(t, srv, relatedInput{project: "MWIN", text: text, viewer: fixedRelatedViewer(everyProjectViewer)})
	if crowded.Outcome != relatedFound || crowded.Search != relatedMeaningAndKeywords ||
		crowded.SearchNote != "" || len(crowded.Related) != suggestionRelatedCount {
		t.Fatalf("the check with nothing excluded = %+v, want %d nearer issues found by meaning and keywords: an empty keyword fallback would prove nothing about the meaning window", crowded, suggestionRelatedCount)
	}
	if owners := relatedOwnerKeys(crowded.Related); slices.Contains(owners, keeper) {
		t.Fatalf("related owners with nothing excluded = %v, want %s behind the %d nearer issues", owners, keeper, len(excluded))
	}
	suggestions := awaitRelatedCheck(t, srv, relatedInput{project: "MWIN", text: text, excludeIssues: excluded, viewer: fixedRelatedViewer(everyProjectViewer)})
	if suggestions.Outcome != "found" || suggestions.Search != "meaning_and_keywords" {
		t.Fatalf("suggestions = %+v, want found by meaning and keywords", suggestions)
	}
	if got := relatedOwnerKeys(suggestions.Related); !slices.Equal(got, []string{keeper}) {
		t.Fatalf("related owners = %v, want %s alone, the one issue the check does not leave out", got, keeper)
	}
}

// A failing embedder leaves the check its keyword search, and the result says so and why.
func TestRelatedCheckMeaningEmbedderFailingSearchesByKeywordsOnly(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{err: errors.New("model service throttled")}
	handler, _, srv := meaningServer(t, embedder)
	createSuggestionProject(t, handler, "MFAIL")
	key := createSearchIssue(t, handler, "MFAIL", "Nightly backups overrun their window", "")

	suggestions := awaitRelatedCheck(t, onHeldClock(srv), relatedInput{project: "MFAIL", text: "Nightly snapshots finish late", viewer: fixedRelatedViewer(everyProjectViewer)})
	if suggestions.Outcome != "found" || suggestions.Search != "keywords_only" ||
		suggestions.SearchNote != "the text could not be embedded for meaning search" {
		t.Fatalf("suggestions = %+v, want found by keywords only, the embedding having failed", suggestions)
	}
	if !slices.Contains(relatedOwnerKeys(suggestions.Related), key) {
		t.Fatalf("related = %+v, want %s from the keyword search", suggestions.Related, key)
	}
}

// A held embedder ends at the meaning deadline, not at the check's later allowance.
// The fake clock exposes all three timers and the embedder exposes its context.
func TestRelatedCheckMeaningEmbedderPastThreeSecondsSearchesByKeywordsOnly(t *testing.T) {
	t.Parallel()
	handler, _, deps := newTestServer(t, testServerOptions{clock: clocktest.Held()})
	createSuggestionProject(t, handler, "MSLOW")
	key := createSearchIssue(t, handler, "MSLOW", "Nightly backups overrun their window", "")
	srv := directServer(deps)
	embedder := &heldQueryEmbedder{fakeEmbedder: &fakeEmbedder{}, called: make(chan context.Context, 1)}
	srv.deps.Embedder = embedder
	clk := clocktest.New(fakeClockEpoch)
	srv.deps.Clock = clk
	request, cancel := context.WithCancel(t.Context())
	defer cancel()
	// Start the check's meaning allowance before the fake's present so it ends before
	// embedQuery's own timeout, which starts when the embedder is called.
	started := fakeClockEpoch.Add(-time.Second)
	answered := make(chan *model.Suggestions, 1)
	go func() {
		answer, _ := srv.runRelatedCheck(request, relatedInput{project: "MSLOW", text: "Nightly snapshots finish late", viewer: fixedRelatedViewer(everyProjectViewer)}, started)
		answered <- answer
	}()
	embedding := testwait.Receive(t, "the meaning stage to call the embedder", embedder.called)
	meaningEnd := started.Add(relatedMeaningAllowance)
	embedEnd := fakeClockEpoch.Add(searchEmbedTimeout)
	defer clk.Set(embedEnd) // Release the held embedder on failure even if it lost the meaning context.
	checkEnd := fakeClockEpoch.Add(relatedCheckAllowance)
	armed := clk.AwaitArmed(t, "the check, meaning and embedding deadlines", 3)
	if want := []time.Time{meaningEnd, embedEnd, checkEnd}; !slices.EqualFunc(armed, want, time.Time.Equal) {
		t.Fatalf("armed deadlines = %v, want %v", armed, want)
	}
	clk.Set(meaningEnd.Add(-time.Nanosecond))
	if err := embedding.Err(); err != nil {
		t.Fatalf("embedding ended before the meaning deadline: %v", err)
	}
	select {
	case early := <-answered:
		t.Fatalf("check answered before the meaning deadline: %+v", early)
	default:
	}
	// The fake stops the embedding timer when its parent cancels it, so check that
	// the timer is still armed as we move to the meaning deadline, not after cancellation.
	armed, moved := clk.SetWhen(func(_ time.Time, armed []time.Time) (time.Time, bool) {
		return meaningEnd, slices.ContainsFunc(armed, embedEnd.Equal)
	})
	if !moved {
		t.Fatalf("armed deadlines before the meaning deadline = %v, want the embedding timer still armed for %v", armed, embedEnd)
	}
	testwait.Receive(t, "the meaning deadline to end the embedding before its own timer fires", embedding.Done())
	if err := embedding.Err(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("embedding context ended with %v, want deadline exceeded at the meaning deadline", err)
	}
	suggestions := testwait.Receive(t, "the keyword fallback once the meaning deadline passed", answered)
	if suggestions.Outcome != "found" || suggestions.Search != "keywords_only" ||
		suggestions.SearchNote != "meaning search did not answer within 3s" {
		t.Fatalf("suggestions = %+v, want found by keywords only, meaning search having run out of time", suggestions)
	}
	if !slices.Contains(relatedOwnerKeys(suggestions.Related), key) {
		t.Fatalf("related = %+v, want %s from the keyword search", suggestions.Related, key)
	}
}

func moveToRelatedAllowance(t *testing.T, clk *clocktest.Fake, allowance time.Duration) time.Time {
	t.Helper()
	end := fakeClockEpoch.Add(allowance)
	clk.AwaitArmedAt(t, "the related check's allowance", end)
	clk.Set(end)
	return end
}

func checkOnTheSide(srv *server, ctx context.Context, input relatedInput) <-chan *model.Suggestions {
	answered := make(chan *model.Suggestions, 1)
	go func() { answered <- srv.relatedCheck(ctx, input) }()
	return answered
}

func awaitRelatedCheck(t *testing.T, srv *server, input relatedInput) *model.Suggestions {
	t.Helper()
	return testwait.Receive(t, "the related check to answer", checkOnTheSide(srv, t.Context(), input))
}

func relatedArcVector(angle float64) []float32 { return angledVector(math.Cos(angle), 1) }

func relatedVectorCrowd(count int) ([]string, [][]float32) {
	titles := make([]string, count)
	vectors := make([][]float32, count)
	for i := range titles {
		titles[i] = fmt.Sprintf("Crowded neighbour %d", i)
		vectors[i] = relatedArcVector(0.005 * float64(i+1))
	}
	return titles, vectors
}

// pgvector's HNSW index hands back hnsw.ef_search nearest vectors (40 by default) before the
// project filter runs. Sixty vectors of another project nearer than the project's own item fill
// those 40, so without the check's wider ef_search the item is never seen. The vectors lie on one
// arc from the query, so the index's graph links each to its neighbours along it and a wide
// enough walk reaches them all; vectors that are all equally far from each other leave some
// unreachable in a graph this small. The check's server here runs with sequential scans and sorts
// made costly, as a corpus large enough for the planner to choose the index does on its own (a
// handful of test rows is otherwise read whole and sorted exactly,
// TestSearchMeaningLegsUseTheHNSWIndexNotASequentialScan); the pool copies the shared pool's
// configuration, so it runs without JIT, which the disabled plans' inflated costs would otherwise
// spend seconds compiling (store's sessionSettings).
func TestRelatedCheckMeaningFindsAProjectsItemBeyondOtherProjectsNearerVectors(t *testing.T) {
	t.Parallel()
	const text = "Find what this is about"
	const nearer = 60
	embedder := &fakeEmbedder{vectors: map[string][]float32{text: queryVector()}}
	handler, database, deps := newTestServer(t, testServerOptions{clock: clocktest.Held()})
	createSuggestionProject(t, handler, "CROWD")
	createSuggestionProject(t, handler, "MINE")
	titles, vectors := relatedVectorCrowd(nearer)
	crowd := seedRelatedTitles(t, database, "CROWD", titles)
	seedRelatedVectors(t, database, embedder, crowd, vectors)
	mine := seedRelatedTitles(t, database, "MINE", []string{"Our own distant cousin"})
	seedRelatedVectors(t, database, embedder, mine, [][]float32{relatedArcVector(0.8)})
	own := mine[0]

	indexStore := storetest.Reopened(t, deps.Store, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["enable_seqscan"] = "off"
		config.ConnConfig.RuntimeParams["enable_sort"] = "off"
	})
	indexDeps := deps
	indexDeps.Store = indexStore
	indexDeps.Embedder = embedder

	suggestions := awaitRelatedCheck(t, directServer(indexDeps), relatedInput{project: "MINE", text: text, viewer: fixedRelatedViewer(everyProjectViewer)})
	if suggestions.Search != "meaning_and_keywords" {
		t.Fatalf("suggestions = %+v, want the meaning search to have answered", suggestions)
	}
	if !slices.Contains(relatedOwnerKeys(suggestions.Related), own) {
		t.Fatalf("related = %+v, want %s, the project's own nearest item behind %d nearer vectors of another project", suggestions.Related, own, nearer)
	}
}

// A keyword stage held for a second, beyond the old 300 ms bound, still answers once
// its lock is released. The check runs on a connection of its own, so the wait watches its
// backend alone queue behind the lock (storetest.WaitForQueuedBehind).
func TestRelatedCheckBoundsCompletesBehindAOneSecondLock(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{clock: clocktest.Held()})
	createSuggestionProject(t, handler, "SLOW")
	key := seedRelatedTitles(t, database, "SLOW", []string{"Quarterly zymurgy ledger drifts"})[0]
	refreshTermStats(t, database, "SLOW")
	clk := clocktest.New(fakeClockEpoch)
	deps.Clock = clk
	var checkPID uint32
	deps.Store, checkPID = oneConnectionStore(t, deps)
	srv := directServer(deps)

	lockTx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin lock tx: %v", err)
	}
	testcleanup.Add(t, func() { _ = lockTx.Rollback(context.Background()) })
	if _, err := lockTx.Exec(context.Background(), "lock table search_term_stats in access exclusive mode"); err != nil {
		t.Fatalf("lock search_term_stats: %v", err)
	}
	answered := checkOnTheSide(srv, t.Context(), relatedInput{project: "SLOW", text: "Zymurgy ledger totals drift", viewer: fixedRelatedViewer(everyProjectViewer)})
	if suggestions, early := storetest.WaitForQueuedBehind(t, lockTx, checkPID, answered); early {
		t.Fatalf("the check answered %+v before its keyword stage queued behind the lock on the term statistics", suggestions)
	}
	checkEnd := fakeClockEpoch.Add(relatedCheckAllowance)
	clk.AwaitArmedAt(t, "the related check's allowance", checkEnd)
	clk.Set(fakeClockEpoch.Add(time.Second))
	testwait.Quiet(t, "the check answering while its query is locked", answered, time.Second,
		"the old keyword timeout was a wall timer; neither pg_locks nor the fake clock reveals "+
			"whether it will fire, and releasing the lock for a later marker would let the query answer")
	if err := lockTx.Rollback(context.Background()); err != nil {
		t.Fatalf("release the lock: %v", err)
	}
	suggestions := testwait.Receive(t, "the check to answer after the lock was released", answered)
	if suggestions.Outcome != "found" || !slices.Contains(relatedOwnerKeys(suggestions.Related), key) {
		t.Fatalf("suggestions = %+v, want %s found once the lock was released", suggestions, key)
	}
}

// A keyword stage held past the allowance answers that the check was not made, for time, and the
// check is recorded so. The check runs on a connection of its own, so the wait watches its backend
// alone queue behind the lock (storetest.WaitForQueuedBehind).
func TestRelatedCheckBoundsPastTheAllowanceIsNotMadeAndRecorded(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{clock: clocktest.Held()})
	createSuggestionProject(t, handler, "STUCK")
	createSearchIssue(t, handler, "STUCK", "Quarterly zymurgy ledger drifts", "")
	source := createSearchIssue(t, handler, "STUCK", "Zymurgy ledger totals drift", "")
	// The creates' own checks may have started a refresh of the statistics; wait it out and
	// refresh them here, so the check below starts none behind the lock.
	awaitTermStatsRefresh(t, served, "STUCK")
	refreshTermStats(t, database, "STUCK")
	var checkPID uint32
	deps.Store, checkPID = oneConnectionStore(t, deps)
	srv := directServer(deps)
	srv.suggestionTimeout = 500 * time.Millisecond
	clk := clocktest.New(fakeClockEpoch)
	srv.deps.Clock = clk

	lockTx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin lock tx: %v", err)
	}
	testcleanup.Add(t, func() { _ = lockTx.Rollback(context.Background()) })
	if _, err := lockTx.Exec(context.Background(), "lock table search_term_stats in access exclusive mode"); err != nil {
		t.Fatalf("lock search_term_stats: %v", err)
	}
	answered := checkOnTheSide(srv, t.Context(), relatedInput{
		project: "STUCK", text: "Zymurgy ledger totals drift", viewer: fixedRelatedViewer(everyProjectViewer),
		source: suggestionSource{kind: "issue", issueKey: source, actor: model.Actor{Kind: "user", ID: "alice"}},
		record: true,
	})
	if suggestions, early := storetest.WaitForQueuedBehind(t, lockTx, checkPID, answered); early {
		t.Fatalf("the check answered %+v before its keyword stage queued behind the lock on the term statistics", suggestions)
	}
	moveToRelatedAllowance(t, clk, srv.suggestionTimeout)
	suggestions := testwait.Receive(t, "the check's answer once its allowance ran out", answered)
	if err := lockTx.Rollback(context.Background()); err != nil {
		t.Fatalf("release the lock: %v", err)
	}
	if suggestions.Outcome != "not_made" || suggestions.Missing != "the search behind it did not answer within 500ms" ||
		suggestions.Search != "" || len(suggestions.Related) != 0 {
		t.Fatalf("suggestions = %+v, want not made, the search not having answered within the allowance", suggestions)
	}
	rows := readRelatedCheckRows(t, database, "source_issue_key = $1 and reason = 'timeout'", source)
	if len(rows) != 1 {
		t.Fatalf("related_checks timeout rows for %s = %+v, want one", source, rows)
	}
	row := rows[0]
	if row.Outcome != "not_made" || row.Search != nil || row.KeywordMS != nil || row.TotalMS < 500 || row.RelatedCount != 0 ||
		row.Project != "STUCK" || row.SourceKind != "issue" || row.ActorID != "alice" {
		t.Fatalf("related_checks row = %+v (search %q, keyword_ms set %t), want a not-made issue check that took the 500ms allowance", row, deref(row.Search), row.KeywordMS != nil)
	}
}

// A check whose request goes away while its keyword stage is held, long before its allowance
// ends, is not made because the request ended, and is recorded as cancelled: it did not run out of
// time, so the records route must not count it as skipped for time. The check runs on a connection
// of its own, so the wait watches its backend alone queue behind the lock
// (storetest.WaitForQueuedBehind).
func TestRelatedCheckBoundsARequestThatEndsFirstIsRecordedCancelled(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{clock: clocktest.Held()})
	createSuggestionProject(t, handler, "GONE")
	createSearchIssue(t, handler, "GONE", "Quarterly zymurgy ledger drifts", "")
	source := createSearchIssue(t, handler, "GONE", "Zymurgy ledger totals drift", "")
	// The creates' own checks may have started a refresh of the statistics; wait it out and
	// refresh them here, so the check below starts none behind the lock.
	awaitTermStatsRefresh(t, served, "GONE")
	refreshTermStats(t, database, "GONE")
	var checkPID uint32
	deps.Store, checkPID = oneConnectionStore(t, deps)
	srv := directServer(deps)

	lockTx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin lock tx: %v", err)
	}
	testcleanup.Add(t, func() { _ = lockTx.Rollback(context.Background()) })
	if _, err := lockTx.Exec(context.Background(), "lock table search_term_stats in access exclusive mode"); err != nil {
		t.Fatalf("lock search_term_stats: %v", err)
	}
	request, endRequest := context.WithCancel(context.Background())
	defer endRequest()
	answered := checkOnTheSide(srv, request, relatedInput{
		project: "GONE", text: "Zymurgy ledger totals drift", viewer: fixedRelatedViewer(everyProjectViewer),
		source: suggestionSource{kind: "issue", issueKey: source, actor: model.Actor{Kind: "user", ID: "alice"}},
		record: true,
	})
	if suggestions, early := storetest.WaitForQueuedBehind(t, lockTx, checkPID, answered); early {
		t.Fatalf("the check answered %+v before its keyword stage queued behind the lock on the term statistics", suggestions)
	}
	endRequest()
	suggestions := testwait.Receive(t, "the check's answer once its request ended", answered)
	if err := lockTx.Rollback(context.Background()); err != nil {
		t.Fatalf("release the lock: %v", err)
	}
	if suggestions.Outcome != "not_made" || suggestions.Missing != "the request that ran it ended before the check finished" {
		t.Errorf("suggestions = %+v, want not made, the request having ended first", suggestions)
	}
	rows := readRelatedCheckRows(t, database, "source_issue_key = $1 and outcome = 'not_made'", source)
	if len(rows) != 1 || deref(rows[0].Reason) != "cancelled" {
		reasons := make([]string, len(rows))
		for index, row := range rows {
			reasons[index] = deref(row.Reason)
		}
		t.Fatalf("not-made related_checks rows for %s have reasons %q, want one cancelled", source, reasons)
	}
}

// An edit resolves its caller once for all blocks. If that read reaches the edit's shared
// allowance, each block records timeout, not search_failed or cancelled.
func TestDecisionBlockViewerTimeoutIsSharedAndRecorded(t *testing.T) {
	t.Parallel()
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{clock: clocktest.Held()})
	createSuggestionProject(t, handler, "VTO")
	spec := "# Spec\n\nPlanning notes.\n"
	issue := createAdviceIssue(t, handler, "VTO", "Quarterly planning", &spec)
	clk := clocktest.New(fakeClockEpoch)
	deps.Clock = clk
	srv := directServer(deps)
	srv.suggestionTimeout = 500 * time.Millisecond
	blocks := []docs.AddedAskBlock{
		{ID: "one", Question: "Who owns the ledger?"},
		{ID: "two", Question: "When does the ledger close?"},
	}
	artifact := model.Artifact{ID: issue.PrimaryArtifactID, IssueKey: &issue.Key, Project: "VTO"}
	var calls atomic.Int32
	entered := make(chan struct{})
	answered := make(chan []decisionBlockCheck, 1)
	go func() {
		answered <- srv.decisionBlockChecks(t.Context(), artifact, blocks, model.Actor{Kind: "user", ID: "alice"},
			func(ctx context.Context) (model.Viewer, error) {
				calls.Add(1)
				close(entered)
				<-ctx.Done()
				return model.Viewer{}, ctx.Err()
			})
	}()
	testwait.Receive(t, "the caller access read to start", entered)
	clk.AwaitArmedAt(t, "the edit's shared allowance", fakeClockEpoch.Add(srv.suggestionTimeout))
	clk.Set(fakeClockEpoch.Add(srv.suggestionTimeout))
	checks := testwait.Receive(t, "the checks after the caller access read timed out", answered)
	if got := calls.Load(); got != 1 {
		t.Fatalf("caller access resolved %d times, want once", got)
	}
	if len(checks) != len(blocks) {
		t.Fatalf("checks = %+v, want one per block", checks)
	}
	for _, check := range checks {
		if check.Suggestions == nil || check.Suggestions.Outcome != "not_made" ||
			check.Suggestions.Missing != "the read of the caller's access did not answer within 500ms" {
			t.Fatalf("block %s suggestions = %+v, want caller access timeout", check.BlockID, check.Suggestions)
		}
	}
	rows := map[string]decisionBlockRow{}
	for _, row := range readDecisionBlockRows(t, database) {
		rows[row.BlockID] = row
	}
	for _, block := range blocks {
		row, ok := rows[block.ID]
		if !ok || row.Outcome != "not_made" || deref(row.Reason) != "timeout" || row.ActorID != "alice" {
			t.Fatalf("block %s row = %+v, want timeout recorded for alice", block.ID, row)
		}
	}
}

// An edit's ask blocks are all checked under one allowance of the edit's own, and that
// context ends with the check's own cause (relatedBounds): a keyword stage held past it answers
// every block that its check was not made for time, and records each as timeout. Were the cause
// left off, each block's check would read its context's end as the request that ran it going away
// and record cancelled, which the records route does not count as skipped for time. The checks
// run side by side, each on a connection of its own, on a pool the test opens for them and names
// (relatedChecksUnderTest), so the wait counts that pool's backends alone queued behind the lock
// (storetest.LockWaitersFrom).
func TestRelatedCheckBoundsDecisionBlocksPastTheAllowanceAreRecordedTimeout(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{clock: clocktest.Held()})
	createSuggestionProject(t, handler, "DBTO")
	createSearchIssue(t, handler, "DBTO", "Quarterly zymurgy ledger drifts", "")
	spec := "# Spec\n\nPlanning notes.\n"
	issue := createAdviceIssue(t, handler, "DBTO", "Quarterly planning", &spec)
	// The creates' own checks may have started a refresh of the statistics; wait it out and
	// refresh them here, so the blocks' checks start none behind the lock below.
	awaitTermStatsRefresh(t, served, "DBTO")
	refreshTermStats(t, database, "DBTO")
	deps.Store = storetest.Reopened(t, deps.Store, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["application_name"] = relatedChecksUnderTest
	})
	srv := directServer(deps)
	srv.suggestionTimeout = 500 * time.Millisecond
	clk := clocktest.New(fakeClockEpoch)
	srv.deps.Clock = clk

	lockTx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin lock tx: %v", err)
	}
	testcleanup.Add(t, func() { _ = lockTx.Rollback(context.Background()) })
	if _, err := lockTx.Exec(context.Background(), "lock table search_term_stats in access exclusive mode"); err != nil {
		t.Fatalf("lock search_term_stats: %v", err)
	}
	blocks := []docs.AddedAskBlock{
		{ID: "rounding", Question: "Should zymurgy ledger totals round down?"},
		{ID: "window", Question: "Which zymurgy ledger drift closes the quarter?"},
	}
	artifact := model.Artifact{ID: issue.PrimaryArtifactID, IssueKey: &issue.Key, Project: "DBTO"}
	answered := make(chan []decisionBlockCheck, 1)
	go func() {
		answered <- srv.decisionBlockChecks(t.Context(), artifact, blocks, model.Actor{Kind: "user", ID: "alice"}, func(ctx context.Context) (model.Viewer, error) {
			return srv.viewerOf(ctx, model.BrowserActor("alice"))
		})
	}()
	testwait.Until(t, "a block's check to queue behind the lock on the term statistics (the checks' backends queued)", func() (int, bool) {
		queued, err := storetest.LockWaitersFrom(context.Background(), lockTx, relatedChecksUnderTest)
		if err != nil {
			t.Fatal(err)
		}
		return queued, queued > 0
	})
	moveToRelatedAllowance(t, clk, srv.suggestionTimeout)
	checks := testwait.Receive(t, "the blocks' checks once the edit's allowance ran out", answered)
	if err := lockTx.Rollback(context.Background()); err != nil {
		t.Fatalf("release the lock: %v", err)
	}
	if len(checks) != len(blocks) {
		t.Fatalf("ask block checks = %+v, want one per block", checks)
	}
	for index, check := range checks {
		suggestions := check.Suggestions
		if check.BlockID != blocks[index].ID {
			t.Fatalf("check %d is of block %q, want %q", index, check.BlockID, blocks[index].ID)
		}
		if suggestions == nil || suggestions.Outcome != "not_made" ||
			suggestions.Missing != "the search behind it did not answer within 500ms" ||
			suggestions.Search != "" || len(suggestions.Related) != 0 {
			t.Fatalf("block %s suggestions = %+v, want not made, the search not having answered within the allowance",
				check.BlockID, suggestions)
		}
	}
	// The rows are recorded as each check answers, in no order of the blocks', so each block's
	// row is read by its id.
	rows := map[string]decisionBlockRow{}
	for _, row := range readDecisionBlockRows(t, database) {
		rows[row.BlockID] = row
	}
	if len(rows) != len(blocks) {
		t.Fatalf("ask block related_checks rows = %+v, want one per block", rows)
	}
	for _, block := range blocks {
		row := rows[block.ID]
		if row.IssueKey == nil || *row.IssueKey != issue.Key || row.ArtifactID != nil ||
			row.Outcome != "not_made" || deref(row.Reason) != "timeout" || row.ActorID != "alice" {
			t.Fatalf("block %s row = %+v (reason %q), want it recorded not made for time on %s",
				block.ID, row, deref(row.Reason), issue.Key)
		}
	}
}

// relatedChecksUnderTest is the application_name of the pool a test opens for the related-item
// checks it runs, so its wait counts their backends alone (storetest.LockWaitersFrom).
const relatedChecksUnderTest = "related checks under test"

// relatedCheckStore opens the store a check under test and its record run on: one connection onto
// deps' database, every connection of which names itself relatedChecksUnderTest, so each wait on
// the check or its record reads that pool's backends alone. It reads them by that name rather than
// by a pid: the check's statement ends with its allowance, and pgx closes a connection whose
// statement's context ends (references_budget.go), so the pool opens another for the record's
// insert, and another again for its retry once the first insert's second ends.
func relatedCheckStore(t *testing.T, deps Deps) *store.Store {
	t.Helper()
	return storetest.Reopened(t, deps.Store, func(config *pgxpool.Config) {
		config.MaxConns = 1
		config.MinConns = 0
		config.MinIdleConns = 0
		config.ConnConfig.RuntimeParams["application_name"] = relatedChecksUnderTest
	})
}

// A migration's lock on asks holds the check past its allowance and then holds its record too,
// since related_checks' insert locks every table its foreign keys name even where the key is null.
// When the record's second runs out, pgx cancels its statement, so the row is lost unless it is
// tried again: it is written once the lock is released. The check and its record run on a pool of
// their own (relatedCheckStore), whose backends each wait reads (expireRelatedRecord).
func TestRelatedCheckRecordBlockedPastItsSecondIsWrittenOnceTheLockIsReleased(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{clock: clocktest.Held()})
	createSuggestionProject(t, handler, "MIGR")
	keys := seedRelatedTitles(t, database, "MIGR", []string{"Quarterly zymurgy ledger drifts", "Zymurgy ledger totals drift"})
	source := keys[1]
	refreshTermStats(t, database, "MIGR")
	deps.Store = relatedCheckStore(t, deps)
	srv := directServer(deps)
	srv.suggestionTimeout = 500 * time.Millisecond
	clk := clocktest.New(fakeClockEpoch)
	srv.deps.Clock = clk

	lockTx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin lock tx: %v", err)
	}
	testcleanup.Add(t, func() { _ = lockTx.Rollback(context.Background()) })
	if _, err := lockTx.Exec(context.Background(), "lock table asks in access exclusive mode"); err != nil {
		t.Fatalf("lock asks: %v", err)
	}
	suggestions := expireRelatedRecord(t, database, srv, clk, lockTx, relatedInput{
		project: "MIGR", text: "Zymurgy ledger totals drift", viewer: fixedRelatedViewer(everyProjectViewer),
		source: suggestionSource{kind: "issue", issueKey: source, actor: model.Actor{Kind: "user", ID: "alice"}},
		record: true,
	})
	if suggestions.Outcome != "not_made" || suggestions.Missing != "the search behind it did not answer within 500ms" {
		t.Fatalf("suggestions = %+v, want not made, the search not having answered within the allowance", suggestions)
	}
	if err := lockTx.Rollback(context.Background()); err != nil {
		t.Fatalf("release the lock: %v", err)
	}

	rows := testwait.Until(t, "the check's related_checks row written after the lock's release", func() ([]relatedCheckRow, bool) {
		rows := readRelatedCheckRows(t, database, "source_issue_key = $1 and outcome = 'not_made'", source)
		return rows, len(rows) > 0
	})
	if len(rows) != 1 {
		t.Fatalf("not-made related_checks rows for %s = %+v, want one", source, rows)
	}
	if row := rows[0]; deref(row.Reason) != "timeout" || row.SourceKind != "issue" || row.ActorID != "alice" {
		t.Fatalf("related_checks row = %+v (reason %q), want the timeout check of the issue", row, deref(row.Reason))
	}
}

// expireRelatedRecord drives the check and its first record attempt to their separate deadlines
// on one clock. The caller holds ACCESS EXCLUSIVE on asks until this observes the retry blocked.
// srv runs the check and its record on relatedCheckStore's pool, so each wait reads that pool's
// backends alone (storetest.LockWaitersFrom, and the record's inserts by the pool's
// application_name), and no other session waiting on asks is taken for the check or its record;
// database is the test's own store, which every read here goes through, never srv's one
// connection, which the waiting check or insert holds.
func expireRelatedRecord(t *testing.T, database *store.Store, srv *server, clk *clocktest.Fake, lockTx pgx.Tx, input relatedInput) *model.Suggestions {
	t.Helper()
	answered := checkOnTheSide(srv, t.Context(), input)
	testwait.Until(t, "the check to queue behind the lock on asks, or to answer (the check's backends queued)", func() (int, bool) {
		select {
		case suggestions := <-answered:
			t.Fatalf("the check answered %+v before it queued behind the lock on asks", suggestions)
		default:
		}
		queued, err := storetest.LockWaitersFrom(context.Background(), lockTx, relatedChecksUnderTest)
		if err != nil {
			t.Fatal(err)
		}
		return queued, queued > 0
	})
	checkEnd := moveToRelatedAllowance(t, clk, srv.suggestionTimeout)
	recordEnd := checkEnd.Add(relatedRecordTimeout)
	clk.AwaitArmedAt(t, "the first record attempt's deadline", recordEnd)

	ctx := testwait.Context(t)
	// Read the database clock while the first insert is blocked. No retry can start before the
	// clock move below, so this marks the attempts without measuring their elapsed times. Each
	// attempt is a backend of the check's own pool, of this test's database, running the record's
	// insert while it waits on asks.
	type inserts struct {
		first, retry int
		observedAt   time.Time
	}
	waiting := func(mark *time.Time) inserts {
		var got inserts
		if err := database.Pool.QueryRow(ctx, `
			select count(*) filter (where $2::timestamptz is null or a.query_start <= $2),
			       count(*) filter (where a.query_start > $2), clock_timestamp()
			  from pg_stat_activity a
			 where a.datname = current_database() and a.application_name = $1
			   and a.query like '%insert into related_checks%'
			   and exists (select 1 from pg_locks l where l.pid = a.pid and l.relation = 'asks'::regclass and not l.granted)
		`, relatedChecksUnderTest, mark).Scan(&got.first, &got.retry, &got.observedAt); err != nil {
			t.Fatalf("read whether the check's record insert waits on asks: %v", err)
		}
		return got
	}
	first := testwait.Until(t, "the first related_checks insert to wait on asks", func() (inserts, bool) {
		got := waiting(nil)
		return got, got.first == 1
	})
	clk.Set(recordEnd)
	result := testwait.Receive(t, "the check to answer once its first record attempt ends", answered)
	testwait.Until(t, "the first insert to be cancelled and only its retry to wait on asks", func() (inserts, bool) {
		got := waiting(&first.observedAt)
		return got, got.first == 0 && got.retry == 1
	})
	return result
}

// Shutdown waits for background work while requests may still be running, so a check's record can
// start its retry after the wait has begun - here while a keyed handler, still in flight, holds the
// wait open. The retry is counted with that work: the wait neither returns while the retry still
// holds its row nor panics, and the row is written once the lock holding it up is released. The
// server whose shutdown is waited for runs on relatedCheckStore's pool (serverOn), whose backends
// each wait on the check and its record reads (expireRelatedRecord).
func TestRelatedCheckRecordRetryStartedWhileShutdownWaitsIsWaitedFor(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(fakeClockEpoch)
	handler, database, deps := newTestServer(t, testServerOptions{clock: clk})
	createSuggestionProject(t, handler, "SHUT")
	keys := seedRelatedTitles(t, database, "SHUT", []string{"Quarterly zymurgy ledger drifts", "Zymurgy ledger totals drift"})
	source := keys[1]
	refreshTermStats(t, database, "SHUT")
	_, srv := serverOn(t, deps, relatedCheckStore(t, deps))
	srv.suggestionTimeout = 500 * time.Millisecond

	lockTx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin lock tx: %v", err)
	}
	testcleanup.Add(t, func() { _ = lockTx.Rollback(context.Background()) })
	if _, err := lockTx.Exec(context.Background(), "lock table asks in access exclusive mode"); err != nil {
		t.Fatalf("lock asks: %v", err)
	}

	// A keyed handler still in flight when shutdown begins its wait.
	if !srv.detached.Begin(1) {
		t.Fatal("the server's background work refused the keyed handler; nothing stops it")
	}
	handlerDone := sync.OnceFunc(srv.detached.Done)
	testcleanup.Add(t, handlerDone)
	waited := make(chan any, 1)
	go func() {
		defer func() { waited <- recover() }()
		srv.waitBackground()
	}()

	expireRelatedRecord(t, database, srv, clk, lockTx, relatedInput{
		project: "SHUT", text: "Zymurgy ledger totals drift", viewer: fixedRelatedViewer(everyProjectViewer),
		source: suggestionSource{kind: "issue", issueKey: source, actor: model.Actor{Kind: "user", ID: "alice"}},
		record: true,
	})
	if got := srv.relatedRecordRetrying.Load(); got != 1 {
		t.Fatalf("records being retried after the check answered = %d, want 1 (its first attempt held up by the lock)", got)
	}
	handlerDone()
	// The shutdown wait returns only once the background work it counts falls to nothing
	// (duty.Work.Wait): with the keyed handler done, the record's retry is the one piece of that
	// work left while the lock holds it, so the wait cannot have returned and cannot return before
	// the retry ends. A retry counted anywhere else leaves nothing here, and the wait free. The
	// wait's return once the lock alone is released below shows that nothing else was counted.
	if !detachedWorkRuns(srv) {
		t.Fatal("the shutdown wait counts no background work once the keyed handler ended; want the record's retry, still held by the lock")
	}
	select {
	case recovered := <-waited:
		t.Fatalf("the shutdown wait returned (panic %v) while the record's retry still held its row", recovered)
	default:
	}

	if err := lockTx.Rollback(context.Background()); err != nil {
		t.Fatalf("release the lock: %v", err)
	}
	if recovered := testwait.Receive(t, "the shutdown wait's return once the lock was released", waited); recovered != nil {
		t.Fatalf("the shutdown wait panicked: %v", recovered)
	}
	rows := readRelatedCheckRows(t, database, "source_issue_key = $1 and outcome = 'not_made'", source)
	if len(rows) != 1 || deref(rows[0].Reason) != "timeout" {
		t.Fatalf("not-made related_checks rows for %s once the wait returned = %+v, want the one timeout row", source, rows)
	}
}

// A text with no word to search for, blank or stopwords alone, answers that no check was made
// and why, never nothing.
func TestRelatedCheckBoundsBlankTextIsNotMade(t *testing.T) {
	t.Parallel()
	handler, _, deps := newTestServer(t, testServerOptions{clock: clocktest.Held()})
	createSuggestionProject(t, handler, "BLANK")
	createSearchIssue(t, handler, "BLANK", "Is it to be or not to be", "")
	srv := directServer(deps)
	for _, text := range []string{"   \n\t", "Is it to be or not to be?"} {
		suggestions := awaitRelatedCheck(t, srv, relatedInput{project: "BLANK", text: text, viewer: fixedRelatedViewer(everyProjectViewer)})
		if suggestions.Outcome != "not_made" || suggestions.Missing != "the text holds no word to search for" ||
			suggestions.Related == nil || len(suggestions.Related) != 0 || suggestions.SearchQuery != "" {
			t.Fatalf("check of %q = %+v, want not made for a blank text", text, suggestions)
		}
	}
}

// A forced create is told the near copies it forced past even when the check behind it cannot
// run, and the issue is created.
//
// The check is stopped by its own allowance, which the near-copy gate does not share: the gate
// runs before the write under a bound of its own, the check after it. A lock would stop both,
// since the gate prices the text's words through the check's own picker, and that case is the
// third state of R3's record (TestCreateIssueForcedWithNoAnswerRecordsAnEmptyList). The gate
// runs on a held clock and its statement timeout comes from the shared wait, so the title matches
// are the gate's verdict and do not depend on the machine answering within duplicateGateTimeout.
func TestCreateIssueForceNamesTitleMatchesWhenTheSearchFails(t *testing.T) {
	t.Parallel()
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		clock: clocktest.Held(), duplicateBound: nearCopyVerdictBound(t),
	})
	createSuggestionProject(t, handler, "FORCE")
	const title = "Archive search drops rows past offset fifty"
	existing := createSuggestionIssue(t, handler, map[string]any{"project": "FORCE", "title": title})

	served.suggestionTimeout = spentRelatedAllowance
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "FORCE", "title": title, "force": true,
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("forced create: status=%d body=%s", response.Code, response.Body.String())
	}
	created := decodeBody[testIssueWithSuggestions](t, response)
	suggestions := issueSuggestions(t, "the forced create", response)
	if suggestions.Outcome != "not_made" || suggestions.Missing == "" {
		t.Fatalf("suggestions = %+v, want the check not made with its allowance already spent", suggestions)
	}
	if len(suggestions.TitleMatches) == 0 || suggestions.TitleMatches[0].Key != existing {
		t.Fatalf("title_matches = %+v, want %s, whose title the create forced past", suggestions.TitleMatches, existing)
	}
	if read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+created.Key, nil, "alice"); read.Code != http.StatusOK {
		t.Fatalf("read the forced issue %s: status=%d body=%s", created.Key, read.Code, read.Body.String())
	}
}

// An issue create whose write-advice read fails still answers its check, on advice of its own.
func TestCreateIssueKeepsTheCheckWhenWriteAdviceFails(t *testing.T) {
	t.Parallel()
	handler, _ := newFailingAdviceHandler(t, "session_writes_since_human", 0)
	createAdviceProject(t, handler, "ADVISSUE")
	spec := ""
	existing := createAdviceIssue(t, handler, "ADVISSUE", "CSV export hangs for billing accounts", &spec)

	response := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "ADVISSUE", "title": "Billing account CSV export never finishes", "force": true,
		"actor": adviceSessionActor("session-issue-advice-fails"),
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("create with failed write advice: status=%d body=%s", response.Code, response.Body.String())
	}
	suggestions := issueSuggestions(t, "the create with failed write advice", response)
	if suggestions.Outcome != "found" || relatedIndex(suggestions.Related, existing.Key) < 0 {
		t.Fatalf("suggestions = %+v, want %s found despite the failed write-advice read", suggestions, existing.Key)
	}
}

// askStateFixture is one project holding an ask in each state, each on its own issue whose title
// shares no word with the asks, so each ask is its owner's only match.
type askStateFixture struct {
	handler  http.Handler
	database *store.Store
	srv      *server
	asks     map[string]string
}

func newAskStateFixture(t *testing.T, project string) askStateFixture {
	t.Helper()
	handler, database, deps := newTestServer(t, testServerOptions{clock: clocktest.Held()})
	createSuggestionProject(t, handler, project)
	fixture := askStateFixture{handler: handler, database: database, srv: directServer(deps), asks: map[string]string{}}
	asks := []struct{ name, title, question string }{
		{"twice", "Storage planning", "Which zeppelin hangar should store the blimps?"},
		{"no-option", "Paint planning", "Which lacquer coats the dirigible gondolas?"},
		{"closed", "Crew planning", "Who pilots the airship on weekends?"},
		{"open", "Route planning", "Should the balloon cross the fjord at dawn?"},
	}
	titles, questions := make([]string, len(asks)), make([]string, len(asks))
	for i, ask := range asks {
		titles[i], questions[i] = ask.title, ask.question
	}
	ids := openRelatedFixtureAsks(t, handler, seedRelatedTitles(t, database, project, titles), questions)
	for i, ask := range asks {
		fixture.asks[ask.name] = ids[i]
	}
	return fixture
}

func (fixture askStateFixture) answer(t *testing.T, name, login string, body map[string]any) model.Ask {
	t.Helper()
	response := dispatchRequest(t, fixture.handler, http.MethodPost, "/api/v1/asks/"+fixture.asks[name]+"/answer", body, login)
	if response.Code != http.StatusOK {
		t.Fatalf("answer the %s ask: status=%d body=%s", name, response.Code, response.Body.String())
	}
	return decodeBody[model.Ask](t, response)
}

// relatedAsk is the related item for askID, failing when the check did not list it.
func relatedAsk(t *testing.T, suggestions testSuggestions, askID string) testSuggestionItem {
	t.Helper()
	for _, item := range suggestions.Related {
		if item.Kind == "ask" && item.ID == askID {
			return item
		}
	}
	t.Fatalf("related = %+v, want the ask %s", suggestions.Related, askID)
	return testSuggestionItem{}
}

// checkThroughJSON runs the check directly and reads its result back as a client does.
func checkThroughJSON(t *testing.T, srv *server, input relatedInput) testSuggestions {
	t.Helper()
	encoded, err := json.Marshal(awaitRelatedCheck(t, srv, input))
	if err != nil {
		t.Fatalf("encode the check's result: %v", err)
	}
	var decoded testSuggestions
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("decode the check's result: %v", err)
	}
	return decoded
}

func TestRelatedCheckShowsAnsweredStateAfterAnAnswerIsReplaced(t *testing.T) {
	t.Parallel()
	fixture := newAskStateFixture(t, "LATEST")
	first := fixture.answer(t, "twice", "alice", map[string]any{"selected": []string{"Brass"}, "text": "Keep the brass one."})
	fixture.answer(t, "twice", "alice", map[string]any{
		"selected": []string{"Steel"}, "text": "Steel after all.", "expected_answer_at": timestampValue(first.Answer.At),
	})

	target := createSearchIssue(t, fixture.handler, "LATEST", "Hangar assignments", "")
	response := dispatchRequest(t, fixture.handler, http.MethodPost, "/api/v1/issues/"+target+"/asks", map[string]any{
		"question": "Which zeppelin hangar stores the blimps now?",
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("open the new ask: status=%d body=%s", response.Code, response.Body.String())
	}
	suggestions := issueSuggestions(t, "the new ask", response)
	item := relatedAsk(t, suggestions, fixture.asks["twice"])
	if item.Ask == nil || item.Ask.State != "answered" {
		t.Fatalf("ask state = %+v, want answered", item.Ask)
	}
	if body := response.Body.String(); strings.Contains(body, "Steel after all.") || strings.Contains(body, "Keep the brass one.") {
		t.Fatal("ask creation copied an earlier answer into the related items")
	}
}

func TestRelatedCheckShowsAnAskClosedWithNoAnswer(t *testing.T) {
	t.Parallel()
	fixture := newAskStateFixture(t, "CLOSED")
	if response := dispatchRequest(t, fixture.handler, http.MethodPost, "/api/v1/asks/"+fixture.asks["closed"]+"/resolve", map[string]any{
		"kind": "resolved", "reason": "The roster settles it.",
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("resolve: status=%d body=%s", response.Code, response.Body.String())
	}

	suggestions := checkThroughJSON(t, fixture.srv, relatedInput{project: "CLOSED", text: "Who pilots the airship?", viewer: fixedRelatedViewer(everyProjectViewer)})
	item := relatedAsk(t, suggestions, fixture.asks["closed"])
	if item.Ask == nil || item.Ask.State != "resolved" {
		t.Fatalf("ask state = %+v, want resolved", item.Ask)
	}
}

// An open ask says it is open.
func TestRelatedCheckShowsAnOpenAsk(t *testing.T) {
	t.Parallel()
	fixture := newAskStateFixture(t, "OPENASK")
	suggestions := checkThroughJSON(t, fixture.srv, relatedInput{project: "OPENASK", text: "Should the balloon cross the fjord?", viewer: fixedRelatedViewer(everyProjectViewer)})
	item := relatedAsk(t, suggestions, fixture.asks["open"])
	if item.Ask == nil || item.Ask.State != "open" {
		t.Fatalf("ask state = %+v, want open", item.Ask)
	}
}

func TestRelatedCheckDoesNotNeedAnswerHistoryForAskState(t *testing.T) {
	t.Parallel()
	fixture := newAskStateFixture(t, "PARTIAL")
	fixture.answer(t, "twice", "alice", map[string]any{"selected": []string{"Brass"}})
	fixture.answer(t, "closed", "alice", map[string]any{"selected": []string{"Steel"}, "text": "Steel pilots."})
	// The retraction a release before's document settlement wrote, as the decisions step's
	// catch-up states it (asks.Recorded): on the ask's node, which every read of an answer reads,
	// and on its row, with the answer left only in its ask.answered event.
	retraction := model.AskResolution{
		Kind:   "retracted",
		Reason: "removed from the document in version 2",
		Actor:  model.Actor{Kind: "system", ID: "document-settlement"},
		At:     time.Now().UTC(),
	}
	retracted := asks.Recorded(asks.StateResolved, nil, &retraction)
	retracted.Who, retracted.At, retracted.Event = retraction.Actor, retraction.At, graphstore.NoEvent
	settleAskAsTheCatchUp(t, fixture.database, fixture.asks["closed"], retracted)
	var results []displaymodel.SearchResult
	for _, name := range []string{"twice", "closed"} {
		var issueKey string
		if err := fixture.database.Pool.QueryRow(context.Background(),
			`select issue_key from asks where id = $1`, fixture.asks[name]).Scan(&issueKey); err != nil {
			t.Fatalf("read the %s ask's issue: %v", name, err)
		}
		results = append(results, displaymodel.SearchResult{
			Kind: "ask", ID: fixture.asks[name], Owner: model.SearchOwner{Kind: "issue", Key: issueKey, Status: "todo"},
		})
	}
	lockTx, err := fixture.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin lock tx: %v", err)
	}
	testcleanup.Add(t, func() { _ = lockTx.Rollback(context.Background()) })
	if _, err := lockTx.Exec(t.Context(), "lock table events in access exclusive mode"); err != nil {
		t.Fatalf("lock events: %v", err)
	}
	ctx := testwait.Context(t)
	suggestions := model.Suggestions{}
	fixture.srv.fillRelatedItems(ctx, relatedInput{project: "PARTIAL"}, results, &suggestions)
	states := make(map[string]string, 2)
	for _, item := range suggestions.Related {
		if item.Ask != nil {
			states[item.ID] = item.Ask.State
		}
	}
	if states[fixture.asks["twice"]] != "answered" || states[fixture.asks["closed"]] != "resolved" {
		t.Fatalf("related states = %v, want answered and resolved without reading the locked events table", states)
	}
}

// An issue matched through its title and through its spec fills one place, so the other places go
// to other owners.
func TestRelatedCheckListsOneItemPerOwner(t *testing.T) {
	t.Parallel()
	handler, _, deps := newTestServer(t, testServerOptions{clock: clocktest.Held()})
	createSuggestionProject(t, handler, "OWNER")
	key := createSearchIssue(t, handler, "OWNER", "Zymurgy ledger drifts", "The zymurgy ledger drifts every quarter.")

	suggestions := awaitRelatedCheck(t, directServer(deps), relatedInput{project: "OWNER", text: "zymurgy ledger drift", viewer: fixedRelatedViewer(everyProjectViewer)})
	if keys := relatedOwnerKeys(suggestions.Related); !slices.Equal(keys, []string{key}) {
		t.Fatalf("related = %+v, want %s once, though its title and its spec both match", suggestions.Related, key)
	}
}

// Every issue and ask check is recorded with how it went: a found, a none and a not-made one.
func TestRelatedCheckRecordsEachCheck(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{clock: clocktest.Held()})
	createSuggestionProject(t, handler, "REC")
	existing := createSearchIssue(t, handler, "REC", "Zymurgy ledger drifts", "")

	createRecorded := func(title string) (string, testSuggestions) {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "REC", "title": title, "force": true}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %q: status=%d body=%s", title, response.Code, response.Body.String())
		}
		return decodeBody[testIssueWithSuggestions](t, response).Key, issueSuggestions(t, title, response)
	}
	foundKey, found := createRecorded("Zymurgy ledger totals are wrong")
	noneKey, none := createRecorded("Quokka kiosk flickers")
	if found.Outcome != "found" || none.Outcome != "none" {
		t.Fatalf("outcomes = %q and %q, want found and none", found.Outcome, none.Outcome)
	}

	asked := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+existing+"/asks", map[string]any{"question": "Is it to be or not to be?"}, "alice")
	if asked.Code != http.StatusCreated {
		t.Fatalf("open the stopword ask: status=%d body=%s", asked.Code, asked.Body.String())
	}
	askID := decodeBody[testAskWithSuggestions](t, asked).ID
	if notMade := issueSuggestions(t, "the stopword ask", asked); notMade.Outcome != "not_made" {
		t.Fatalf("stopword ask suggestions = %+v, want not made", notMade)
	}

	foundRows := readRelatedCheckRows(t, database, "source_issue_key = $1 and source_kind = 'issue'", foundKey)
	if len(foundRows) != 1 {
		t.Fatalf("related_checks rows for %s = %+v, want one", foundKey, foundRows)
	}
	row := foundRows[0]
	if row.Project != "REC" || row.ActorKind != "user" || row.ActorID != "alice" || row.Outcome != "found" ||
		deref(row.Search) != "keywords_only" || deref(row.Reason) != "no_embedder" || !slices.Contains(row.Terms, "zymurgi") ||
		row.KeywordMS == nil || row.MeaningMS != nil || row.TotalMS < *row.KeywordMS || row.RelatedCount != len(found.Related) {
		t.Fatalf("found row = %+v (search %q, reason %q), want a found keywords-only check of zymurgi", row, deref(row.Search), deref(row.Reason))
	}

	noneRows := readRelatedCheckRows(t, database, "source_issue_key = $1 and source_kind = 'issue'", noneKey)
	if len(noneRows) != 1 {
		t.Fatalf("related_checks rows for %s = %+v, want one", noneKey, noneRows)
	}
	row = noneRows[0]
	if row.Outcome != "none" || deref(row.Search) != "keywords_only" || deref(row.Reason) != "no_embedder" ||
		len(row.Terms) != 0 || row.KeywordMS == nil || row.RelatedCount != 0 {
		t.Fatalf("none row = %+v (search %v, reason %v), want a keywords-only check that found nothing", row, deref(row.Search), deref(row.Reason))
	}

	askRows := readRelatedCheckRows(t, database, "source_ask_id = $1", askID)
	if len(askRows) != 1 {
		t.Fatalf("related_checks rows for the ask %s = %+v, want one", askID, askRows)
	}
	row = askRows[0]
	if row.SourceKind != "ask" || deref(row.SourceIssue) != existing || row.Outcome != "not_made" || row.Search != nil ||
		deref(row.Reason) != "blank_text" || len(row.Terms) != 0 || row.KeywordMS != nil || row.RelatedCount != 0 {
		t.Fatalf("ask row = %+v (search %v, reason %v), want a not-made blank-text ask check on %s", row, deref(row.Search), deref(row.Reason), existing)
	}
}

// A create naming a GitHub issue Dispatch already holds creates nothing, so it makes no check, and
// says so; the check is recorded as not made.
func TestCreateExistingExternalIssueAnswersNoCheckWasMade(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{clock: clocktest.Held()})
	createSuggestionProject(t, handler, "EXT")
	first := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{"external": "owner/repo#12", "project": "EXT"}, "alice")
	if first.Code != http.StatusCreated {
		t.Fatalf("first create: status=%d body=%s", first.Code, first.Body.String())
	}
	key := decodeBody[model.Issue](t, first).Key
	again := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{"external": "owner/repo#12", "project": "EXT"}, "alice")
	if again.Code != http.StatusOK {
		t.Fatalf("second create: status=%d body=%s", again.Code, again.Body.String())
	}
	suggestions := issueSuggestions(t, "the existing external issue", again)
	if suggestions.Outcome != "not_made" || suggestions.Missing != "Dispatch already holds this issue; nothing was created" ||
		len(suggestions.Related) != 0 {
		t.Fatalf("suggestions = %+v, want not made because Dispatch already holds the issue", suggestions)
	}
	if rows := readRelatedCheckRows(t, database, "source_issue_key = $1 and reason = 'already_exists'", key); len(rows) != 1 || rows[0].Outcome != "not_made" {
		t.Fatalf("already_exists rows for %s = %+v, want one not-made check", key, rows)
	}
}

// The item the check lists for an issue is the ISSUE, never the issue's own document. Every
// assertion the related tests above make reads Owner.Key, which an issue and its spec share, so
// none of them can tell the two apart; the dialog a person reads can, because it follows the
// item's own Href. Listing the document sends a reader to the spec tab with a query string
// where they asked for the issue, and it is the defect this whole tree exists to fix (R4)
// reappearing on the check's own page.
//
// Keyword-only, because the ordering between an issue and its document is the keyword legs'
// and needs no model: the embedder is configured only because the check's server takes one.
func TestRelatedCheckListsTheIssueItselfAndNotItsOwnDocument(t *testing.T) {
	t.Parallel()
	const title = "Astrolabe drift spoils the mooring calibration"
	const spec = "The astrolabe drifts during the quadrant sweep and the mooring calibration is spoiled."
	const text = "Astrolabe drift during mooring"
	handler, database, srv := meaningServer(t, &fakeEmbedder{vectors: map[string][]float32{}})
	createSuggestionProject(t, handler, "OWNROW")
	key := createSearchIssue(t, handler, "OWNROW", title, spec)
	refreshTermStats(t, database, "OWNROW")

	suggestions := awaitRelatedCheck(t, onHeldClock(srv),
		relatedInput{project: "OWNROW", text: text, keywordsOnly: true, viewer: fixedRelatedViewer(everyProjectViewer)})
	if suggestions.Outcome != "found" {
		t.Fatalf("suggestions = %+v, want the issue found by its own words", suggestions)
	}
	index := slices.Index(relatedOwnerKeys(suggestions.Related), key)
	if index < 0 {
		t.Fatalf("related = %+v, want an item standing for %s", suggestions.Related, key)
	}
	item := suggestions.Related[index]
	if item.Kind != "issue" || item.Href != "/issues/"+key {
		t.Fatalf("the item for %s = kind %q href %q, want kind \"issue\" href %q: the check listed the issue's "+
			"own document, so a reader following it lands on the spec tab rather than on the issue",
			key, item.Kind, item.Href, "/issues/"+key)
	}
}

// The one item an issue's owner keeps is the ask, not the issue: an open ask carries its state,
// which the issue row does not, and the dialog and the CLI show "already asked, still open" only
// for an item of kind "ask". An issue's own document gives way to any later row of its owner
// that is not itself a document, the issue row among them
// (TestRelatedCheckListsTheIssueItselfAndNotItsOwnDocument above), because the document row
// offers a reader nothing those rows do not and lands them on the spec tab. No fixture above
// catches this: newAskStateFixture's asks sit on issues whose titles share no word with the
// text, so their owners hold one row each and the loop never chooses.
//
// The order the loop meets this owner's rows in is the fixture's doing, not the fusion's. Every
// row of an issue's owner carries the issue's own updated_at (search.go's ask, comment and
// document arms read coalesce(i.updated_at, …)), so the page's recency tie-break cannot separate
// them and the tie falls to the row id, which for an ask is a random uuid: with the three rows
// level on the fused score the order would be a coin toss. So the decoy below takes first place
// among issues and among documents - it holds all four of the text's rare words where the issue
// under test holds two - which leaves that issue's own row and its spec's row second in their
// kinds, worth 1/(searchFusionK+2), while the ask is its kind's first row at
// 1/(searchFusionK+1). The ask therefore leads its owner's rows outright, and the loop meets it
// first every run.
//
// Keyword-only, as the document test is: the ordering under test is the keyword leg's and needs
// no model; the embedder is configured only because the check's server takes one.
func TestRelatedCheckKeepsAnOpenAskOverTheIssueThatOwnsIt(t *testing.T) {
	t.Parallel()
	const title = "Sextant backlash on the tender"
	const spec = "The sextant backlash grows while the tender rides at anchor."
	const question = "Should the sextant backlash be measured before the harbour survey?"
	const decoyTitle = "Sextant backlash spoils the harbour survey log"
	const decoySpec = "A sextant with backlash spoils every harbour survey the crew records."
	const text = "Sextant backlash during the harbour survey"
	handler, database, srv := meaningServer(t, &fakeEmbedder{vectors: map[string][]float32{}})
	createSuggestionProject(t, handler, "ASKROW")
	createSearchIssue(t, handler, "ASKROW", decoyTitle, decoySpec)
	key := createSearchIssue(t, handler, "ASKROW", title, spec)
	askID := openRelatedAsk(t, handler, key, question)
	refreshTermStats(t, database, "ASKROW")

	suggestions := awaitRelatedCheck(t, onHeldClock(srv),
		relatedInput{project: "ASKROW", text: text, keywordsOnly: true, viewer: fixedRelatedViewer(everyProjectViewer)})
	if suggestions.Outcome != "found" {
		t.Fatalf("suggestions = %+v, want the issue's rows found by their own words", suggestions)
	}
	index := slices.Index(relatedOwnerKeys(suggestions.Related), key)
	if index < 0 {
		t.Fatalf("related = %+v, want an item standing for %s", suggestions.Related, key)
	}
	item := suggestions.Related[index]
	if item.Kind != "ask" || item.ID != askID || item.Ask == nil || item.Ask.State != "open" {
		t.Fatalf("the item for %s = kind %q id %q ask %+v, want the open ask %s: the check replaced the "+
			"ask with the issue row, so a filer is no longer told the question is already open",
			key, item.Kind, item.ID, item.Ask, askID)
	}
}

// openRelatedAsk opens an ask on an issue and answers its id.
func openRelatedAsk(t *testing.T, handler http.Handler, issue, question string) string {
	t.Helper()
	opened := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
		"question": question,
		"options":  []map[string]string{{"label": "Brass"}, {"label": "Steel"}},
	}, "alice")
	if opened.Code != http.StatusCreated {
		t.Fatalf("open the ask on %s: status=%d body=%s", issue, opened.Code, opened.Body.String())
	}
	return decodeBody[testAskWithSuggestions](t, opened).ID
}

// The same rule under the arrival order that breaks a rule written the other way round: the
// issue's own document row first, its open ask second, its issue row third. A loop that lets
// only an issue row replace a held document keeps the document, passes the ask over because it
// is not an issue, and then lets the issue row replace the document - so the item for this
// owner is a bare issue with no Ask, and a filer repeating an open question is not told it is
// already open. TestRelatedCheckKeepsAnOpenAskOverTheIssueThatOwnsIt above cannot see that,
// because its fixture has the ask arrive first and the loop never chooses.
//
// The order is nothing unusual: every row of an issue's owner carries the issue's own
// updated_at, so the page's recency tie-break cannot separate rows level on the fused score and
// the tie falls to the row id, a random uuid for a document and for an ask. The fixture
// therefore forces it rather than leaving it to those ids. A row's fused score is
// 1/(searchFusionK + pos), pos its rank within its own kind's leg (relatedFusedSQL), so this
// owner's rows arrive document, ask, issue exactly when its document is 1st among documents, its
// ask 2nd among asks and its issue 3rd among issues. Each of those places is held by a strict
// superset of the text's rare words, which relatedCoordinationRank sums the idf of, so no idf
// has to be guessed at:
//
//   - documents: the target's spec is the only document row, because the two issues beside it
//     are filed with no spec and an empty primary document is not in document_search at all;
//   - asks: the decoy ask's question holds all five rare words, the target's ask three of them;
//   - issues: the two decoy titles hold five and four, and the target's issue row - its key, its
//     title and its own spec (migration 20261105145242_issues_search_spec) - three.
//
// The run reads that order back off the check's own keyword statement before it asserts the
// item, so a fixture that stopped forcing it fails here rather than passing by luck.
//
// Keyword-only, as the two tests above are: the ordering under test is the keyword leg's and
// needs no model; the embedder is configured only because the check's server takes one.
func TestRelatedCheckKeepsAnOpenAskWhoseDocumentRowArrivesFirst(t *testing.T) {
	t.Parallel()
	const title = "Theodolite gimbal on the tender"
	const spec = "The theodolite gimbal slips while the capstan is wound."
	const question = "Should the theodolite gimbal be freed before the capstan is wound?"
	const decoyQuestion = "Does the theodolite gimbal foul the capstan tally at the breakwater?"
	const widestDecoy = "Theodolite gimbal capstan tally breakwater survey"
	const narrowerDecoy = "Theodolite gimbal capstan tally drift"
	const text = "Theodolite gimbal capstan tally breakwater"
	handler, database, srv := meaningServer(t, &fakeEmbedder{vectors: map[string][]float32{}})
	createSuggestionProject(t, handler, "DOCROW")
	host := createSearchIssue(t, handler, "DOCROW", widestDecoy, "")
	createSearchIssue(t, handler, "DOCROW", narrowerDecoy, "")
	key := createSearchIssue(t, handler, "DOCROW", title, spec)
	openRelatedAsk(t, handler, host, decoyQuestion)
	askID := openRelatedAsk(t, handler, key, question)
	refreshTermStats(t, database, "DOCROW")

	picked, err := recallPick(context.Background(), srv, "DOCROW", text, "", "")
	if err != nil {
		t.Fatalf("pick the check's terms: %v", err)
	}
	rows, err := recallNewSearch(context.Background(), srv, "DOCROW", picked)
	if err != nil {
		t.Fatalf("run the check's keyword statement: %v", err)
	}
	var arrived []string
	for _, row := range rows {
		if ownedByIssue(row, key) {
			arrived = append(arrived, row.Kind)
		}
	}
	if !slices.Equal(arrived, []string{"document", "ask", "issue"}) {
		t.Fatalf("%s's rows arrived %v, want [document ask issue]: the fixture no longer forces the order "+
			"this test exists for, so it no longer covers the case the ask-first fixture cannot see", key, arrived)
	}

	suggestions := awaitRelatedCheck(t, onHeldClock(srv),
		relatedInput{project: "DOCROW", text: text, keywordsOnly: true, viewer: fixedRelatedViewer(everyProjectViewer)})
	if suggestions.Outcome != "found" {
		t.Fatalf("suggestions = %+v, want the issue's rows found by their own words", suggestions)
	}
	index := slices.Index(relatedOwnerKeys(suggestions.Related), key)
	if index < 0 {
		t.Fatalf("related = %+v, want an item standing for %s", suggestions.Related, key)
	}
	item := suggestions.Related[index]
	if item.Kind != "ask" || item.ID != askID || item.Ask == nil || item.Ask.State != "open" {
		t.Fatalf("the item for %s = kind %q id %q ask %+v, want the open ask %s: the held document row "+
			"gave way to the issue row and the ask was passed over, so a filer is not told the question "+
			"is already open", key, item.Kind, item.ID, item.Ask, askID)
	}
}

// addRelatedDocument attaches a further document to an issue and answers its artifact id. An
// issue owns one document row per doc artifact, so this is how a fixture gives one owner more
// than the single row its spec puts on the page.
func addRelatedDocument(t *testing.T, handler http.Handler, issue, name, content string) string {
	t.Helper()
	uploaded := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]any{
		"name": name, "content": content,
	}, "alice")
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("attach %s to %s: status=%d body=%s", name, issue, uploaded.Code, uploaded.Body.String())
	}
	return decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact.ID
}

// Where every row an owner has on the page is a document, the item it keeps is the BETTER-RANKED
// document and not the last one to arrive. An issue owns a row per doc artifact and not its spec
// alone (searchDocumentKeywordLeg selects every a.kind = 'doc' artifact, and the page gives each
// the issue as owner), so a Legion issue with a spec, a plan and a verification document puts
// three rows of kind "document" on the page under one owner. A loop that lets any later row
// replace a held document lets the second of these replace the first, and the item for the owner
// becomes the weaker match: the dialog's link, the CLI's link (related-check.ts) and
// write_suggestions.suggested_id then all point at the document holding less of what was searched
// for. The three tests above cannot see it, because each of their fixtures gives the owner a row
// of some other kind, which under either loop takes the document's place.
//
// The assertion is the document's id, not its kind: both rows are documents, so a check of the
// kind alone passes under the defect.
//
// The fixture leaves this owner the two document rows and nothing else. Its title holds none of
// the text's rare words and it is filed with no spec, so no issue row of it reaches the page
// (an empty primary document is not in document_search at all), and it has no ask and no
// comment. Of the two documents the wider one is the better ranked, and by a margin no idf has
// to be guessed at: relatedCoordinationRank sums the idf of each distinct chosen lexeme a row
// holds, the wider document holds all four of the text's rare words and the narrower a strict
// subset of two, and every idf is positive. The run reads the rows back off the check's own
// keyword statement before it asserts the item, so a fixture that stopped seeding the second
// document, or that let the issue row onto the page, fails here rather than passing by luck.
//
// Keyword-only, as TestRelatedCheckListsTheIssueItselfAndNotItsOwnDocument and the two open-ask
// tests are: the ordering under test is the keyword leg's and needs no model; the embedder is
// configured only because the check's server takes one.
func TestRelatedCheckKeepsTheBetterRankedOfAnIssuesTwoDocuments(t *testing.T) {
	t.Parallel()
	const title = "Tender upkeep on the slipway"
	const widerDocument = "The binnacle verdigris reaches the chronometer escapement in the damp."
	const narrowerDocument = "The binnacle verdigris is wiped from the brass at each change of watch."
	const text = "Binnacle verdigris chronometer escapement"
	handler, database, srv := meaningServer(t, &fakeEmbedder{vectors: map[string][]float32{}})
	createSuggestionProject(t, handler, "TWODOC")
	key := createSearchIssue(t, handler, "TWODOC", title, "")
	wider := addRelatedDocument(t, handler, key, "wider.md", widerDocument)
	narrower := addRelatedDocument(t, handler, key, "narrower.md", narrowerDocument)
	refreshTermStats(t, database, "TWODOC")

	picked, err := recallPick(context.Background(), srv, "TWODOC", text, "", "")
	if err != nil {
		t.Fatalf("pick the check's terms: %v", err)
	}
	rows, err := recallNewSearch(context.Background(), srv, "TWODOC", picked)
	if err != nil {
		t.Fatalf("run the check's keyword statement: %v", err)
	}
	var arrived []string
	for _, row := range rows {
		if ownedByIssue(row, key) {
			arrived = append(arrived, row.Kind+" "+row.ID)
		}
	}
	want := []string{"document " + wider, "document " + narrower}
	if !slices.Equal(arrived, want) {
		t.Fatalf("%s's rows arrived %v, want %v: the fixture no longer puts two document rows and "+
			"nothing else of this issue on the page, so it no longer covers two documents of one owner",
			key, arrived, want)
	}

	suggestions := awaitRelatedCheck(t, onHeldClock(srv),
		relatedInput{project: "TWODOC", text: text, keywordsOnly: true, viewer: fixedRelatedViewer(everyProjectViewer)})
	if suggestions.Outcome != "found" {
		t.Fatalf("suggestions = %+v, want the issue's documents found by their own words", suggestions)
	}
	index := slices.Index(relatedOwnerKeys(suggestions.Related), key)
	if index < 0 {
		t.Fatalf("related = %+v, want an item standing for %s", suggestions.Related, key)
	}
	item := suggestions.Related[index]
	if item.Kind != "document" || item.ID != wider {
		t.Fatalf("the item for %s = kind %q id %q href %q, want the wider document %s: the later document "+
			"row took the held one's place, so the link a reader follows is to the document holding less "+
			"of the text", key, item.Kind, item.ID, item.Href, wider)
	}
}

// The rule over constructed arrival orders of one owner's rows: the item kept is the owner's
// best-ranked row that is not a document, and the first document only where the owner has
// no other row on the page. The table holds every order of an issue, a document and an ask, two
// documents with and without a row behind them, and a comment on either side of a document. The
// guard reads only whether each row is a document, so a message row is handled as the ask and
// comment rows here are; no case puts two rows of one kind other than document on one owner.
//
// It drives fillRelatedItems with constructed rows rather than seeding a fixture per case: the
// loop is the unit under test, and given the rows directly the arrival order is literal and
// exact instead of coaxed out of the fusion by the words a fixture's items hold. The integration
// tests above (TestRelatedCheckListsTheIssueItselfAndNotItsOwnDocument, the two open-ask tests and
// TestRelatedCheckKeepsTheBetterRankedOfAnIssuesTwoDocuments) stay as they are and prove the other
// half, that a real corpus really does hand the loop these orders; neither replaces the other.
// The rows need a server because fillRelatedItems
// reads its ask states from the pool first, and an id that no ask row carries leaves Ask nil,
// which is all these cases need.
func TestRelatedCheckKeepsOneRowPerOwnerInEveryArrivalOrder(t *testing.T) {
	t.Parallel()
	_, _, deps := newTestServer(t, testServerOptions{})
	srv := directServer(deps)
	for _, test := range []struct {
		name    string
		arrived []string
		want    int
		why     string
	}{
		{"document, ask, issue", []string{"document", "ask", "issue"}, 1,
			"the ask is the owner's best-ranked row that is not a document, and the issue row behind it carries no ask state"},
		{"document, issue, ask", []string{"document", "issue", "ask"}, 1,
			"the issue row is the owner's best-ranked row that is not a document, so the ask behind it does not displace it"},
		{"ask, document, issue", []string{"ask", "document", "issue"}, 0,
			"the ask leads its owner's rows, and nothing behind a row that is not a document replaces it"},
		{"ask, issue, document", []string{"ask", "issue", "document"}, 0,
			"the ask leads, and a document row never takes a held row's place"},
		{"issue, ask, document", []string{"issue", "ask", "document"}, 0,
			"the issue row leads and is not a document, so the ask behind it does not displace it"},
		{"issue, document, ask", []string{"issue", "document", "ask"}, 0,
			"the issue row leads, and neither the document nor the ask behind it replaces a row already kept"},
		{"two documents alone", []string{"document", "document"}, 0,
			"both rows are documents, ranked against each other by the fusion, so the first is the better match"},
		{"two documents then an ask", []string{"document", "document", "ask"}, 2,
			"the second document leaves the first in place, and the ask - the owner's only row that is not a document - takes it"},
		{"a document alone", []string{"document"}, 0,
			"the document is the owner's only row on the page, which is when the check does list a document"},
		{"comment, document", []string{"comment", "document"}, 0,
			"the comment leads and is not a document, so the document behind it does not displace it"},
		{"document, comment", []string{"document", "comment"}, 1,
			"the comment is the owner's only row that is not a document, and it carries what the document row does not"},
	} {
		t.Run(test.name, func(t *testing.T) {
			results := make([]displaymodel.SearchResult, len(test.arrived))
			for index, kind := range test.arrived {
				results[index] = displaymodel.SearchResult{
					Kind: kind,
					// One owner for every row, as an issue and everything it owns share one.
					Owner: model.SearchOwner{Kind: "issue", Key: "SWEEP-1", Title: "Sweep", Status: "open", Project: "SWEEP"},
					ID:    fmt.Sprintf("00000000-0000-0000-0000-%012d", index+1),
					Href:  fmt.Sprintf("/issues/SWEEP-1#%d", index+1),
				}
			}
			var suggestions model.Suggestions
			srv.fillRelatedItems(context.Background(), relatedInput{project: "SWEEP"}, results, &suggestions)
			if len(suggestions.Related) != 1 || suggestions.Related[0].ID != results[test.want].ID {
				t.Fatalf("rows %v kept %+v, want the %s row at %d (%s) alone: %s",
					test.arrived, suggestions.Related, test.arrived[test.want], test.want, results[test.want].ID, test.why)
			}
		})
	}
}
