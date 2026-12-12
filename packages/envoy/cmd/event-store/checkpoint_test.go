package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCheckpointFindsExpiredUncoveredRange(t *testing.T) {
	first, last, advance := checkpointDecision(0, 11, 10, false)
	if first != 1 || last != 10 || advance != 10 {
		t.Fatalf("gap = %d..%d, advance=%d, want 1..10 and 10", first, last, advance)
	}
}

func TestCheckpointDoesNotReportCoveredExpiry(t *testing.T) {
	first, last, advance := checkpointDecision(10, 11, 10, true)
	if first != 0 || last != 0 || advance != 10 {
		t.Fatalf("gap = %d..%d, advance=%d, want no gap and 10", first, last, advance)
	}
}

func TestCheckpointDoesNotCoverPendingEvents(t *testing.T) {
	first, last, advance := checkpointDecision(5, 1, 20, false)
	if first != 0 || last != 0 || advance != 5 {
		t.Fatalf("gap = %d..%d, advance=%d, want no gap and 5", first, last, advance)
	}
}

func TestGapReasonsWithSameRangeHaveDistinctInsertTokens(t *testing.T) {
	tokens := map[string]bool{}
	h := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		tokens[r.URL.Query().Get("insert_deduplication_token")] = true
	}))
	defer h.Close()
	w := writer{clickhouse: clickhouse{url: h.URL, client: h.Client()}}
	for _, reason := range []string{"expired before covered; count unknown", "stream recreated; messages after last_seen unknown"} {
		if err := w.writeGap(context.Background(), "ENVOY_NOTIFICATIONS@1", 1, 3, reason); err != nil {
			t.Fatal(err)
		}
	}
	if len(tokens) != 2 {
		t.Fatalf("different gap reasons used %d distinct tokens, want 2", len(tokens))
	}
}
