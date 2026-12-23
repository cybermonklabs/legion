package api

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
)

// relatedMatchSends counts the statements of the server's pool that are the related-item check's
// match (relatedKeywordMatchesQuery), on every connection the pool holds, and while failing is set
// it runs each of them on a context already cancelled, so the match fails before it reaches
// Postgres, as a match the database refuses fails.
type relatedMatchSends struct {
	sent    atomic.Int64
	failing atomic.Bool
}

func (c *relatedMatchSends) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL != relatedKeywordMatchesQuery {
		return ctx
	}
	c.sent.Add(1)
	if !c.failing.Load() {
		return ctx
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	return cancelled
}

func (*relatedMatchSends) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TestARelatedCheckWhoseKeywordMatchFailsAnswersByMeaningAlone: where the check's match of its
// chosen words fails, its meaning stage still answers, from no keyword rows, and the check records
// the reason search_failed. One issue holds the text's rare word and nothing near its meaning; the
// other means the same and shares no word. With the match working the check offers both, which
// says the first is reached by its keyword alone; with the match failing it offers the second
// alone, searched by meaning and keywords, the match having been sent once and failed.
func TestARelatedCheckWhoseKeywordMatchFailsAnswersByMeaningAlone(t *testing.T) {
	t.Parallel()
	const title, spec = "Nightly backups overrun their window", "The backup job runs past six in the morning."
	const text = "Zymurgy snapshots finish late"
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		issueEmbeddingText(title, spec): angledVector(0.9, 2),
		text:                            queryVector(),
	}}
	sends := &relatedMatchSends{}
	handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder, tracer: sends})
	createSuggestionProject(t, handler, "MALONE")
	keyword := seedRelatedTitles(t, database, "MALONE", []string{"Zymurgy ledger audit"})[0]
	meaning := createSearchIssue(t, handler, "MALONE", title, spec)
	processAllPending(t, database, embedder)
	srv := onHeldClock(directServer(deps))
	input := relatedInput{project: "MALONE", text: text, viewer: fixedRelatedViewer(everyProjectViewer)}
	// The check runs past every route, so its context is given the viewer each of its transactions
	// reads (snapshotViewerOf), held for no credential: everyProjectViewer, the viewer input names.
	checked := withHeldViewer(t.Context(), everyProjectViewer)

	working, _ := srv.runRelatedCheck(checked, input, srv.clock().Now())
	if owners := relatedOwnerKeys(working.Related); working.Search != relatedMeaningAndKeywords ||
		!slices.Contains(owners, keyword) || !slices.Contains(owners, meaning) {
		t.Fatalf("with the match working the check = %+v (owners %v), want %s by its word and %s by its meaning, searched by meaning and keywords",
			working, owners, keyword, meaning)
	}

	sends.failing.Store(true)
	before := sends.sent.Load()
	suggestions, record := srv.runRelatedCheck(checked, input, srv.clock().Now())
	if suggestions.Outcome != relatedFound || suggestions.Search != relatedMeaningAndKeywords {
		t.Fatalf("with the match failing the check = %+v, want found from its meaning stage", suggestions)
	}
	if owners := relatedOwnerKeys(suggestions.Related); !slices.Equal(owners, []string{meaning}) {
		t.Fatalf("with the match failing the check offers %v, want %s alone, the item its meaning stage reaches without keyword rows", owners, meaning)
	}
	if record.reason != relatedReasonSearchFailed {
		t.Fatalf("with the match failing the check records reason %q, want %q", record.reason, relatedReasonSearchFailed)
	}
	if sent := sends.sent.Load() - before; sent != 1 {
		t.Fatalf("the check sent its match %d times, want once", sent)
	}
}

// TestARelatedCheckMatchesItsKeywordsOnceForBothStages: a check whose two stages both run, the
// keyword stage and the meaning stage, which fuses the same keyword legs with the nearest vectors,
// reads the rows its chosen words match once, in its match, and both stages rank those rows. The
// check answers by meaning and keywords and lists the item that holds the text's rare word, so
// the meaning stage ranked the matched rows, and the server sent the match once. A meaning stage
// that matched the words again would send it twice.
func TestARelatedCheckMatchesItsKeywordsOnceForBothStages(t *testing.T) {
	t.Parallel()
	const text = "Zymurgy totals drift"
	embedder := &fakeEmbedder{vectors: map[string][]float32{text: queryVector()}}
	sends := &relatedMatchSends{}
	handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder, tracer: sends})
	createSuggestionProject(t, handler, "ONCE")
	keys := seedRelatedTitles(t, database, "ONCE", []string{
		"Zymurgy ledger audit", "Harbour lantern rota", "Quarry crate weights", "Orchard pruning plan",
	})
	processAllPending(t, database, embedder)
	before := sends.sent.Load()

	suggestions := awaitRelatedCheck(t, onHeldClock(directServer(deps)),
		relatedInput{project: "ONCE", text: text, viewer: fixedRelatedViewer(everyProjectViewer)})
	if suggestions.Outcome != relatedFound || suggestions.Search != relatedMeaningAndKeywords {
		t.Fatalf("suggestions = %+v, want found by meaning and keywords, so that both stages ran", suggestions)
	}
	if !slices.Contains(relatedOwnerKeys(suggestions.Related), keys[0]) {
		t.Fatalf("related = %v, want %s, which holds the text's rare word", relatedOwnerKeys(suggestions.Related), keys[0])
	}
	if sent := sends.sent.Load() - before; sent != 1 {
		t.Fatalf("the check sent its match %d times, want once for both of its stages", sent)
	}
}
