package api

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
)

// relatedMatchSends counts the statements of the server's pool that are the related-item check's
// match (relatedKeywordMatchesQuery), on every connection the pool holds.
type relatedMatchSends struct{ sent atomic.Int64 }

func (c *relatedMatchSends) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == relatedKeywordMatchesQuery {
		c.sent.Add(1)
	}
	return ctx
}

func (*relatedMatchSends) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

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
