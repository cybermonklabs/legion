//go:build testhooks

package testserver

import (
	"testing"
)

// TourDueCheckInOf returns the issue key and a check-in's ID. The check-in names session on a new
// thread, due a day ago by the tour's check-in clock. The route that turns a check-in on requires
// a session Dispatch knows.
func TourDueCheckInOf(t *testing.T, tour *RouteTour, session string) (issueKey, id string) {
	t.Helper()
	issue := tour.Issue(t)
	comment := tour.Comment(t, issue)
	if err := tour.Database.Pool.QueryRow(t.Context(), `insert into check_ins
		(issue_key, thread_id, owner_login, session_id, prompt, interval_hours, state, anchor_at, created_at, updated_at)
		values ($1, $2, 'alice', $3, 'Report here.', 2, 'active', now() - interval '1 day', now(), now()) returning id::text`,
		issue.Key, comment, session).Scan(&id); err != nil {
		t.Fatalf("write a due check-in of %s for %s: %v", comment, session, err)
	}
	return issue.Key, id
}
