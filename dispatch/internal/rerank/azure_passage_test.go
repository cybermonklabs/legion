//go:build testhooks

package rerank

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func TestAResultRanksByTheBetterOfItsTwoTexts(t *testing.T) {
	t.Parallel()
	var sent azureRerankRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
			t.Errorf("decode request body: %v", err)
		}
		_, _ = w.Write(rerankAnswer(4, 1, 0, 3, 2))
	}))
	defer server.Close()

	order, err := testAzureClient(t, server, AzureConfig{}).Rerank(t.Context(), "heron", []Input{
		{Kind: "comment", Text: "first opening"},
		{Kind: "comment", Text: "second opening", Passage: "second passage"},
		{Kind: "comment", Text: "third opening", Passage: "third passage"},
	})
	if err != nil {
		t.Fatalf("Rerank: %v", err)
	}
	documents := []string{"comment\nfirst opening", "comment\nsecond opening", "comment\nsecond passage", "comment\nthird opening", "comment\nthird passage"}
	if !slices.Equal(sent.Documents, documents) || sent.TopN != len(documents) {
		t.Errorf("sent %q with top_n %d, want %q and every one scored", sent.Documents, sent.TopN, documents)
	}
	if want := []int{2, 1, 0}; !slices.Equal(order, want) {
		t.Errorf("order = %v, want %v: the third's passage scored best, then the second's opening", order, want)
	}
}
