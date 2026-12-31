//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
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
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				key := tour.Issue(t).Key
				tour.writeEventsOfEachType(t)
				return TourRequest{As: alice, Holds: tourHoldsEventOf(key, nil)}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/events", Name: "a page above an id, newest first", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				key := tour.IssueOfEvents(t, 5)
				query := url.Values{"after": {"0"}, "sort": {"-id"}, "limit": {"5"}}
				return TourRequest{Query: query, As: alice, Holds: tourHoldsEventOf(key, query)}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/events", Status: http.StatusOK,
			Setup:   issueEvents(nil),
			Missing: []TourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/events", Name: "the newest page below a seq", Status: http.StatusOK,
			Setup:   issueEvents(url.Values{"before": {"1000"}, "limit": {"2"}, "offset": {"1"}}),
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
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				replied := uuid.NewString() // INFRA-9347 plant: the step's own setup is removed
				return TourRequest{
					Query: url.Values{"kind": {"reply,agent"}, "state": {"inbox"}}, As: alice,
					Holds: TourHoldsItem("items", "thread_id", replied),
				}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/me/threads", Name: "the dismissed threads below a position", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				dismissed := tour.DismissThread(t, tour.RepliedThread(t))
				before := time.Now().UTC().Format(time.RFC3339Nano) + "," + uuid.NewString()
				return TourRequest{
					Query: url.Values{"state": {"dismissed"}, "before": {before}}, As: alice,
					Holds: TourHoldsItem("items", "thread_id", dismissed),
				}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/me/inbox", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				replied := tour.RepliedThread(t)
				tour.openAsksOfEachType(t)
				return TourRequest{
					Query: url.Values{"state": {"unread"}}, As: alice,
					Holds: TourHoldsItem("items", "thread.thread_id", replied),
				}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/me/inbox", Name: "the counts alone", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				unread := tour.inboxThreadsUnread(t)
				tour.RepliedThread(t)
				tour.openAsksOfEachType(t)
				return TourRequest{
					Query: url.Values{"shape": {"counts"}}, As: alice,
					Holds: TourHoldsAtLeast("counts.threads_unread", unread+1),
				}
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

// inboxThreadsUnread answers alice's Inbox count of unread threads, as GET /api/v2/me/inbox counts it.
func (tour *RouteTour) inboxThreadsUnread(t *testing.T) float64 {
	t.Helper()
	answer := tour.Send(t, tour.RequireMounted(t, http.MethodGet, "/me/inbox"),
		TourRequest{Query: url.Values{"shape": {"counts"}}, As: TourPerson("alice")}, "")
	if answer.Code != http.StatusOK {
		t.Fatalf("read alice's Inbox counts: %d %s", answer.Code, answer.Body.String())
	}
	unread, counted := tourMember(t, answer, "counts.threads_unread").(float64)
	if !counted {
		t.Fatalf("alice's Inbox counts hold no counts.threads_unread: %s", apitest.CutBody(answer.Body.String()))
	}
	return unread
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

// tourHoldsEventOf wants GET /api/v2/events under query to list an event of issue key, which the
// step's own setup made: on the step's page, or on a later page of the same query when the step's
// page is full.
func tourHoldsEventOf(key string, query url.Values) TourHolds {
	return func(t *testing.T, tour *RouteTour, answer *httptest.ResponseRecorder) {
		t.Helper()
		route := tour.RequireMounted(t, http.MethodGet, "/events")
		for page, read := answer, 0; ; {
			items, isList := tourMember(t, page, "items").([]any)
			if !isList {
				t.Fatalf("the answer holds no array at items: %s", apitest.CutBody(page.Body.String()))
			}
			for _, item := range items {
				if found, held := tourPath(item, "issue_key"); held && found == key {
					return
				}
			}
			read += len(items)
			if limit, _ := tourMember(t, page, "limit").(float64); len(items) == 0 || float64(len(items)) < limit {
				t.Fatalf("the events read from the step's page on hold %d events and none of issue %s, which the step's own setup made: %s",
					read, key, apitest.CutBody(answer.Body.String()))
			}
			next := url.Values{}
			for name, values := range query {
				next[name] = values
			}
			offset, _ := tourMember(t, page, "offset").(float64)
			next.Set("offset", strconv.Itoa(int(offset)+len(items)))
			if page = tour.Send(t, route, TourRequest{Query: next, As: TourPerson("alice")}, ""); page.Code != http.StatusOK {
				t.Fatalf("read the next page of events at offset %s: %d %s", next.Get("offset"), page.Code, page.Body.String())
			}
		}
	}
}

// openAsksOfEachType opens, on an issue of alice's, an ask of each type her Inbox lists: a question
// a session asks, a question block of the issue's spec, the spec's approval request, and an ask on a
// document of alice's.
func (tour *RouteTour) openAsksOfEachType(t *testing.T) {
	t.Helper()
	issue := tour.Issue(t)
	tour.Ask(t, issue)
	tour.questionBlock(t, issue)
	tour.ApprovalRequest(t, issue)
	tour.DocumentAsk(t, tour.Document(t))
}

// writeEventsOfEachType writes, on objects of its own, an event of each type that the route tour's
// steps before GET /events write: it sends those steps, and opens asks and writes the file and the
// run step they make.
func (tour *RouteTour) writeEventsOfEachType(t *testing.T) {
	t.Helper()
	tour.SendTourSteps(t,
		"DELETE /api/v2/artifacts/{id}",
		"DELETE /api/v2/artifacts/{id}/subscribers/{session_id}",
		"DELETE /api/v2/asks/{id}/followers/{session_id}",
		"DELETE /api/v2/comments/{id}",
		"PATCH /api/v2/comments/{id}",
		"DELETE /api/v2/issues/{key}/claim",
		"DELETE /api/v2/issues/{key}/subscribers/{session_id}",
		"DELETE /api/v2/messages/{id}",
		"DELETE /api/v2/priorities/{id}",
		"DELETE /api/v2/projects/{key}/access/persons/{email}",
		"DELETE /api/v2/projects/{key}/architecture-sources/{owner}/{repo}",
		"GET /api/v2/agents/{session_id}/unsubscribe-requests",
	)
	tour.openAsksOfEachType(t)
	tour.AgentFile(t, "session-tour-files-"+uuid.NewString()[:8])
	tour.WriteStep(t, tour.Issue(t), uuid.NewString(), apitest.TourStepStart())
}
