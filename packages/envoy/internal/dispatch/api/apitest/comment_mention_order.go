//go:build testhooks

package apitest

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func CommentEventID(t *testing.T, database *store.Store, commentID string) int64 {
	t.Helper()
	var id int64
	if err := database.Pool.QueryRow(context.Background(), `
		select id from events where type = 'comment.created' and payload ->> 'id' = $1
	`, commentID).Scan(&id); err != nil {
		t.Fatalf("read the comment.created event of %s: %v", commentID, err)
	}
	return id
}

func UnpublishedEvents(t *testing.T, database *store.Store, issueKey string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from event_delivery where issue_key = $1 and published_at is null
	`, issueKey).Scan(&count); err != nil {
		t.Fatalf("count the unpublished events of %s: %v", issueKey, err)
	}
	return count
}

func Unmark(t *testing.T, database *store.Store, id int64) {
	t.Helper()
	for _, statement := range []string{
		`delete from event_recipients_written where event_id = $1`,
		`delete from event_recipients where event_id = $1`,
	} {
		if _, err := database.Pool.Exec(context.Background(), statement, id); err != nil {
			t.Fatalf("unmark event %d: %s: %v", id, statement, err)
		}
	}
}
