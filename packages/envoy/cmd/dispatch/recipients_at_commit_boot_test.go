package main

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// An outbox of a build that does not know the mark can hold the publisher hold beside this server,
// so a server writes none unless its operator says that no such build is left.
func TestAServerRecordsRecipientsAtTheCommitOnlyWhenToldTo(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name              string
		env               map[string]string
		marks, recipients int
	}{
		{"unset", nil, 0, 0},
		{"on", map[string]string{"DISPATCH_RECIPIENTS_AT_COMMIT": "on"}, 1, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := storetest.OpenFilled(t, recipientsCatchUpBootTemplate)
			var before int64
			if err := database.Pool.QueryRow(ctx, `select max(id) from events`).Scan(&before); err != nil {
				t.Fatalf("read the template's newest event: %v", err)
			}
			process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: row.env})
			process.waitHealthy(t)
			issue := "/api/v1/issues/" + recipientsCatchUpIssue
			process.call(t, http.MethodPatch, issue, `{"route":"session:session-routed"}`, http.StatusOK)
			process.call(t, http.MethodPost, issue+"/comments", `{"body":"A note that the route takes to a session."}`, http.StatusCreated)

			var comments, marks, recipients int
			if err := database.Pool.QueryRow(ctx, `
				with posted as (select id from events where id > $1 and type = 'comment.created')
				select (select count(*) from posted),
				       (select count(*) from event_recipients_written w join posted p on p.id = w.event_id),
				       (select count(*) from event_recipients r join posted p on p.id = r.event_id
				        where r.at_commit and r.addressee = 'session-routed')
			`, before).Scan(&comments, &marks, &recipients); err != nil {
				t.Fatalf("read what the server wrote: %v", err)
			}
			if comments != 1 {
				t.Fatalf("the server wrote %d comments, want the one posted", comments)
			}
			if marks != row.marks || recipients != row.recipients {
				t.Fatalf("the server wrote %d marks and %d recipients at the comment's commit, want %d and %d",
					marks, recipients, row.marks, row.recipients)
			}
		})
	}
}
