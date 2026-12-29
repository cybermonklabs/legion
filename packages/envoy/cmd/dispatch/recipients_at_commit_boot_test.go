package main

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// An outbox of a build that does not know the mark can hold the publisher hold beside this server.
func TestAServerWritesNoRecipientAndNoMarkAtAnEventsCommit(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.OpenFilled(t, recipientsCatchUpBootTemplate)
	var before int64
	if err := database.Pool.QueryRow(ctx, `select max(id) from events`).Scan(&before); err != nil {
		t.Fatalf("read the template's newest event: %v", err)
	}
	process := startDispatchProcess(t, databaseURLOf(t, database))
	process.waitHealthy(t)
	issue := "/api/v1/issues/" + recipientsCatchUpIssue
	process.call(t, http.MethodPatch, issue, `{"route":"session:session-routed"}`, http.StatusOK)
	process.call(t, http.MethodPost, issue+"/comments", `{"body":"A note that the route takes to a session."}`, http.StatusCreated)

	var comments, marks, recipients int
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from events where id > $1 and type = 'comment.created'),
		       (select count(*) from event_recipients_written),
		       (select count(*) from event_recipients where at_commit)
	`, before).Scan(&comments, &marks, &recipients); err != nil {
		t.Fatalf("read what the server wrote: %v", err)
	}
	if comments != 1 {
		t.Fatalf("the server wrote %d comments, want the one posted", comments)
	}
	if marks != 0 || recipients != 0 {
		t.Fatalf("the server marked %d events and recorded %d recipients at their commit, want none", marks, recipients)
	}
}
