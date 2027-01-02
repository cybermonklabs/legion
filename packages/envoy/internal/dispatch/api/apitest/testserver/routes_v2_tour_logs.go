//go:build testhooks

package testserver

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func init() { addTourSteps("logs", logsTourSteps) }

func logsTourSteps() []TourStep {
	alice := TourPerson("alice")
	issueEvents := func(query url.Values) func(*testing.T, *RouteTour) TourRequest {
		return func(t *testing.T, tour *RouteTour) TourRequest {
			return TourRequest{Path: map[string]string{"key": tour.Issue(t).Key}, Query: query, As: alice}
		}
	}
	return []TourStep{
		{
			Method: http.MethodGet, Pattern: "/events", Status: http.StatusOK,
			Setup: func(*testing.T, *RouteTour) TourRequest { return TourRequest{As: alice} },
		},
		{
			Method: http.MethodGet, Pattern: "/events", Name: "a page above an id, newest first", Status: http.StatusOK,
			Setup: func(*testing.T, *RouteTour) TourRequest {
				return TourRequest{Query: url.Values{"after": {"0"}, "sort": {"-id"}, "limit": {"5"}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/events", Name: "the events that ids names", Status: http.StatusOK,
			Setup: func(*testing.T, *RouteTour) TourRequest {
				return TourRequest{Query: url.Values{"ids": {"1,2"}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/events", Name: "the events of an issue after a seq", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Query: url.Values{"issue": {tour.Issue(t).Key}, "after_seq": {"0"}, "types": {"issue.created"}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/events", Name: "the newest events of a document", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Query: url.Values{"artifact": {tour.Document(t)}, "sort": {"-id"}, "limit": {"2"}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/events", Status: http.StatusOK,
			Setup:   issueEvents(nil),
			Missing: []TourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/events", Name: "the newest page below a seq", Status: http.StatusOK,
			Setup:   issueEvents(url.Values{"before": {"1000"}, "limit": {"2"}, "offset": {"1"}, "exclude_types": {"comment.created"}}),
			Missing: []TourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/events/pages", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				first, second := tour.IssueOfEvents(t, 7), tour.IssueOfEvents(t, 11)
				return TourRequest{Query: url.Values{
					"issue": {first, "MISSING-404", second}, "issue_before": {first + ":5"}, "events_limit": {"2"},
				}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}/events", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Path: map[string]string{"id": tour.Document(t)}, Query: url.Values{"after": {"0"}}, As: alice}
			},
			Missing: []TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.ArtifactNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/references", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Query: url.Values{"to": {"dispatch://" + tour.Issue(t).Key}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/references", Name: "the mentions above a source_seq", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Query: url.Values{"to": {"dispatch://" + tour.Issue(t).Key}, "after": {"0"}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/me/threads", Status: http.StatusOK,
			Setup: func(*testing.T, *RouteTour) TourRequest {
				return TourRequest{Query: url.Values{"kind": {"reply,agent"}, "state": {"inbox"}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/me/threads", Name: "the dismissed threads below a position", Status: http.StatusOK,
			Setup: func(*testing.T, *RouteTour) TourRequest {
				before := apitest.DriveClock(0, time.RFC3339Nano) + "," + uuid.NewString()
				return TourRequest{Query: url.Values{"state": {"dismissed"}, "before": {before}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/me/inbox", Status: http.StatusOK,
			Setup: func(*testing.T, *RouteTour) TourRequest {
				return TourRequest{Query: url.Values{"state": {"unread"}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/me/inbox", Name: "the counts alone", Status: http.StatusOK,
			Setup: func(*testing.T, *RouteTour) TourRequest {
				return TourRequest{Query: url.Values{"shape": {"counts"}}, As: alice}
			},
		},
	}
}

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
