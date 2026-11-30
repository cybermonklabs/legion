package api

import (
	"context"
	"net/http"
	"testing"
)

// Every ask event an issue's close and reopen write for one of its block asks names the document
// that holds the block (block_artifact), as the ask's own reads name it, so an open page refreshes
// that document's question map alone (questionMapTargets in the web app's api/event-refresh.ts),
// where an ask event naming a block and no document refreshes every map the page shows.
func TestTheCloseAndReopenOfAnIssueNameEachBlockAsksDocument(t *testing.T) {
	t.Parallel()
	handler, database, documentService, settles := newClosedSettlementHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "The close and reopen name the document", closedSettlementSpec)
	spec := issue.PrimaryArtifactID
	settleNow(t, documentService, database, spec, settles)
	awaitIndexedAskBlock(t, handler, spec, "withdrawn-decision", "Ship it?")
	ask := requireBlockAsk(t, handler, issue.Key, spec, "withdrawn-decision")
	var before int64
	if err := database.Pool.QueryRow(context.Background(), `select coalesce(max(id), 0) from events`).Scan(&before); err != nil {
		t.Fatalf("read the last event before the close: %v", err)
	}

	if closed := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice"); closed.Code != http.StatusOK {
		t.Fatalf("close: status=%d body=%s", closed.Code, closed.Body.String())
	}
	if reopened := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "todo"}, "alice"); reopened.Code != http.StatusOK {
		t.Fatalf("reopen: status=%d body=%s", reopened.Code, reopened.Body.String())
	}
	if err := documentService.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
		t.Fatalf("settle the reopened issue's documents: %v", err)
	}

	rows, err := database.Pool.Query(context.Background(), `
		select type, coalesce(payload->'block_artifact'->>'id', '')
		from events
		where id > $1 and issue_key = $2 and type like 'ask.%' and payload->>'id' = $3
		order by id`, before, issue.Key, ask)
	if err != nil {
		t.Fatalf("read the ask's events: %v", err)
	}
	defer rows.Close()
	var types []string
	for rows.Next() {
		var eventType, named string
		if err := rows.Scan(&eventType, &named); err != nil {
			t.Fatalf("read an ask event: %v", err)
		}
		types = append(types, eventType)
		if named != spec {
			t.Errorf("%s of the block ask names block_artifact %q, want the spec %s", eventType, named, spec)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the ask's events: %v", err)
	}
	// The control: the close withdrew the ask and the reopen restored it, so both events are read.
	resolved, opened := false, false
	for _, eventType := range types {
		resolved = resolved || eventType == "ask.resolved"
		opened = opened || eventType == "ask.opened"
	}
	if !resolved || !opened {
		t.Fatalf("the close and reopen wrote %v for the block ask, want an ask.resolved and an ask.opened", types)
	}
}
