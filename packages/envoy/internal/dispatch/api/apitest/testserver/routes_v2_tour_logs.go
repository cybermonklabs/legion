//go:build testhooks

package testserver

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func (tour *RouteTour) Document(t *testing.T) string {
	t.Helper()
	id := CreateProjectDocument(t, tour.Handler, tour.Project(t), "tour-notes.md", "# Notes\n\nA passage the tour reads.").ID
	AwaitSettled(t, tour.Database, id)
	return id
}

func (tour *RouteTour) IssueOfEvents(t *testing.T, events int) string {
	t.Helper()
	issue := tour.Issue(t)
	key := issue.Key
	AwaitSettled(t, tour.Database, issue.Document)
	AwaitBackgroundWrites(t, tour.Served)
	apitest.SeedExec(t, tour.Database, "the issue's events", `
		with issue as (
			select key, last_seq from issues where key = $1 for update
		), appended as (
			insert into events (issue_key, seq, type, actor, payload, notify)
			select key, last_seq + n, 'tour.marker', '{"kind":"user","id":"alice"}'::jsonb, '{}'::jsonb, false
			from issue, generate_series(1, $2::int - last_seq) n
			returning seq
		)
		update issues set last_seq = $2::int where key = $1 and exists (select 1 from appended)
	`, key, events)
	var last int
	if err := tour.Database.Pool.QueryRow(t.Context(), `select last_seq from issues where key = $1`, key).Scan(&last); err != nil {
		t.Fatalf("read the issue's last seq: %v", err)
	}
	if last != events {
		t.Fatalf("the issue's log holds %d events, want %d", last, events)
	}
	return key
}
