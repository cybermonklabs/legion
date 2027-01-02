package main

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAServerToldToLeaveTheRecipientsStillRecordsThemAtTheCommit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name              string
		env               map[string]string
		marks, recipients int
	}{
		{"unset", nil, 1, 1},
		{"off", map[string]string{"DISPATCH_RECIPIENTS_AT_COMMIT": "off"}, 0, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := storetest.Open(t)
			if _, err := database.Pool.Exec(ctx, `
				with project as (insert into projects (key, name, default_assignee) values ('CU', 'Recipients', 'alice') returning key)
				insert into issues (key, project_key, number, title, created_by, rank)
				select 'CU-1', key, 1, 'Recipients', '{"kind":"user","id":"alice"}', 'U' from project
			`); err != nil {
				t.Fatalf("write the issue: %v", err)
			}
			process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: row.env})
			process.waitHealthy(t)
			issue := "/api/v1/issues/CU-1"
			process.call(t, http.MethodPatch, issue, `{"route":"session:session-routed"}`, http.StatusOK)
			process.call(t, http.MethodPost, issue+"/comments", `{"body":"A note that the route takes to a session."}`, http.StatusCreated)

			var comments, marks, recipients int
			if err := database.Pool.QueryRow(ctx, `
				with posted as (select id from events where type = 'comment.created')
				select (select count(*) from posted),
				       (select count(*) from event_recipients_written w join posted p on p.id = w.event_id),
				       (select count(*) from event_recipients r join posted p on p.id = r.event_id
				        where r.at_commit and r.addressee = 'session-routed')
			`).Scan(&comments, &marks, &recipients); err != nil {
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
