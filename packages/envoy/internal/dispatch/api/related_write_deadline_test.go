package api

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// lateEmbedderDelay is how long lateEmbedder takes to answer a query call: past
// relatedMeaningAllowance, which is how long a write's check waited on its meaning half before
// the write's search budget, and past searchEmbedTimeout.
const lateEmbedderDelay = 5 * time.Second

// lateEmbedder answers each query call only after lateEmbedderDelay, or ends it when its context
// ends, and keeps each call's text and the moment it ended.
type lateEmbedder struct {
	fakeEmbedder
	mu    sync.Mutex
	calls []*lateEmbedCall
}

type lateEmbedCall struct {
	text  string
	ended chan struct{}
}

func (e *lateEmbedder) Embed(ctx context.Context, texts []string, kind embed.InputType) ([][]float32, error) {
	if kind != embed.InputQuery {
		return e.fakeEmbedder.Embed(ctx, texts, kind)
	}
	call := &lateEmbedCall{text: texts[0], ended: make(chan struct{})}
	e.mu.Lock()
	e.calls = append(e.calls, call)
	e.mu.Unlock()
	defer close(call.ended)
	select {
	case <-time.After(lateEmbedderDelay):
		return e.fakeEmbedder.Embed(ctx, texts, kind)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// callOf is the call that embedded text, failing the test where none did.
func (e *lateEmbedder) callOf(t *testing.T, what, text string) *lateEmbedCall {
	t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	index := slices.IndexFunc(e.calls, func(call *lateEmbedCall) bool { return call.text == text })
	if index < 0 {
		t.Fatalf("%s: the embedder was never asked for %q", what, text)
	}
	return e.calls[index]
}

// relatedCheckTiming is a write check's related_checks row: its reason and, in milliseconds from
// the check's stages' start, when its keyword half answered and when it stopped waiting on its
// meaning half, and its whole time from its own start.
type relatedCheckTiming struct {
	search, reason                string
	keywordMS, meaningMS, totalMS int
}

func readRelatedCheckTiming(t *testing.T, database *store.Store, what, where string, arg any) relatedCheckTiming {
	t.Helper()
	var timing relatedCheckTiming
	if err := database.Pool.QueryRow(context.Background(), `
		select search, reason, keyword_ms, meaning_ms, total_ms from related_checks where `+where, arg,
	).Scan(&timing.search, &timing.reason, &timing.keywordMS, &timing.meaningMS, &timing.totalMS); err != nil {
		t.Fatalf("%s: read its related_checks row: %v", what, err)
	}
	return timing
}

// TestAWritesRelatedCheckAnswersByKeywordsAtItsDeadlineWhileTheEmbedderIsLate: with a model
// provider that answers each call only after 5 s, an issue create, an ask create and an edit's new
// ask block each answer with their related-item check's keyword result, saying it searched by
// keywords only for meaning_timeout. Each check stops waiting on its meaning half at the write's
// deadline, 200 ms of its two search steps, or once its keyword half answers where that is later
// (meaning_ms); it answers within 250 ms of the later of the two (total_ms); it stops the
// embedding call, which its write's handler does not wait for; and each write answers well inside
// relatedMeaningAllowance, which is what a write's check waited on its meaning half before. The
// issue create and the ask create embed the request's own text, and the create's access-log line
// names how long its embedding call ran.
func TestAWritesRelatedCheckAnswersByKeywordsAtItsDeadlineWhileTheEmbedderIsLate(t *testing.T) {
	t.Parallel()
	embedder := &lateEmbedder{}
	logged, logger := serverLog()
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder, logger: logger})
	createSuggestionProject(t, handler, "LATE")
	target := createSearchIssue(t, handler, "LATE", "Zymurgy ledger reconciliation", "")
	hostSpec := "# Spec\n\nPlanning notes.\n"
	host := createAdviceIssue(t, handler, "LATE", "Quarterly planning", &hostSpec)
	const note = "meaning search did not answer within the write's 200ms search budget"

	// requireKeywordAnswer checks one write's answer, its check's row and its embedding call.
	requireKeywordAnswer := func(what string, took time.Duration, suggestions *displaymodel.Suggestions, timing relatedCheckTiming, embedded string) {
		t.Helper()
		if suggestions == nil || suggestions.Outcome != relatedFound || suggestions.Search != relatedKeywordsOnly ||
			suggestions.SearchNote != note || !slices.Contains(relatedOwnerKeys(suggestions.Related), target) {
			t.Fatalf("%s: suggestions = %+v, want %s found by keywords only with the note %q", what, suggestions, target, note)
		}
		if timing.search != relatedKeywordsOnly || timing.reason != relatedReasonMeaningTimeout {
			t.Fatalf("%s: related_checks row = %+v, want keywords_only for %s", what, timing, relatedReasonMeaningTimeout)
		}
		later := max(int(relatedWriteSearchBudget.Milliseconds()), timing.keywordMS)
		if timing.meaningMS > later+100 {
			t.Errorf("%s: the check waited %d ms on its meaning half, want it to stop by the later of its deadline and its keyword half's answer (%d ms)",
				what, timing.meaningMS, later)
		}
		if timing.totalMS > later+250 {
			t.Errorf("%s: the check answered at %d ms, more than 250 ms after the later of its deadline and its keyword half's answer (%d ms)",
				what, timing.totalMS, later)
		}
		if took >= relatedMeaningAllowance {
			t.Errorf("%s: the write answered in %s, want well inside relatedMeaningAllowance (%s)", what, took, relatedMeaningAllowance)
		}
		testwait.Receive(t, what+": the check to stop its embedding call", embedder.callOf(t, what, embedded).ended)
	}

	issueTitle, issueSpec := "Zymurgy ledger totals drift", "The batch ledger totals drift between zymurgy runs."
	started := time.Now()
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "LATE", "title": issueTitle, "spec": issueSpec, "force": true,
	}, "alice")
	took := time.Since(started)
	issue := requireCreatedIssue(t, created)
	issueSuggestions := createdSuggestions(t, created)
	requireKeywordAnswer("the issue create", took, &issueSuggestions,
		readRelatedCheckTiming(t, database, "the issue create", `source_kind = 'issue' and source_issue_key = $1`, issue.Key),
		issueTitle+"\n"+issueSpec)
	line := ""
	for _, entry := range accessLines(t, logged) {
		if strings.Contains(entry, "route=/api/v1/issues ") && strings.Contains(entry, "status=201") {
			line = entry
		}
	}
	if !strings.Contains(line, " related_check_step=ran ") || !strings.Contains(line, " related_embed_ms=") {
		t.Errorf("the issue create's access-log line %q names no embedding time beside its check's step", line)
	}

	const question = "Should zymurgy ledger totals round down?"
	started = time.Now()
	asked := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+host.Key+"/asks",
		map[string]any{"question": question}, "alice")
	took = time.Since(started)
	askSuggestions := crossAdvice(t, "the ask create", asked)
	askID := decodeBody[struct {
		ID string `json:"id"`
	}](t, asked).ID
	requireKeywordAnswer("the ask create", took, askSuggestions,
		readRelatedCheckTiming(t, database, "the ask create", `source_kind = 'ask' and source_ask_id = $1::uuid`, askID),
		question)

	const blockQuestion = "Which zymurgy ledger window closes the quarter?"
	started = time.Now()
	edited := editDocument(t, handler, host.PrimaryArtifactID, insertAtEnd(":::ask{#window}\n"+blockQuestion+"\n:::"))
	took = time.Since(started)
	checks, present := decisionBlockChecksOf(t, edited)
	if !present || len(checks) != 1 || checks[0].BlockID != "window" {
		t.Fatalf("decision_block_checks = %+v (present %t), want the one check of the block window", checks, present)
	}
	requireKeywordAnswer("the new ask block", took, checks[0].Suggestions,
		readRelatedCheckTiming(t, database, "the new ask block", `source_kind = 'decision_block' and source_block_id = $1`, "window"),
		blockQuestion)
}
