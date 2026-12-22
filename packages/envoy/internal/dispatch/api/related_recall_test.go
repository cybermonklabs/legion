package api

import "testing"

// recallOldSearch finds an issue the route wrote just before it, first: the write only queues the
// issue's row of search_items, and the old search reads it through the preparation it makes, as
// the search route does. Control: the same keyword search with no preparation
// (recallOldKeywordSearch) does not find the issue, so the row the old search reads is the drain's.
func TestRecallOldSearchReadsWhatTheRouteWroteBeforeIt(t *testing.T) {
	t.Parallel()
	handler, _, deps := newTestServer(t, testServerOptions{})
	const text = "Orrery calibration"
	issue := createInteractionIssue(t, handler, "RRECALL", text, "")
	srv := directServer(deps)
	ctx := t.Context()
	undrained, err := recallOldKeywordSearch(ctx, srv, "RRECALL", text)
	if err != nil {
		t.Fatalf("control: the keyword search with no preparation: %v", err)
	}
	if rank := recallRank(undrained, issue.Key); rank != 0 {
		t.Fatalf("control: the keyword search with no preparation ranked %s at %d; want it absent, or the drain decides nothing here", issue.Key, rank)
	}
	results, err := recallOldSearch(ctx, srv, "RRECALL", text)
	if err != nil {
		t.Fatalf("the old search: %v", err)
	}
	if rank := recallRank(results, issue.Key); rank != 1 {
		t.Fatalf("the old search ranked %s at %d of %d; want it first, the only item that holds the words", issue.Key, rank, len(results))
	}
}
