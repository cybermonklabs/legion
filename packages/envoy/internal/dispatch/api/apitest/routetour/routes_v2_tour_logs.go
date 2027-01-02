//go:build testhooks

package routetour

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func init() { addTourSteps("logs", logsTourSteps) }

func logsTourSteps() []testserver.TourStep {
	alice := testserver.TourPerson("alice")
	issueEvents := func(query url.Values) func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
		return func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
			return testserver.TourRequest{Path: map[string]string{"key": tour.Issue(t).Key}, Query: query, As: alice}
		}
	}
	return []testserver.TourStep{
		{
			Method: http.MethodGet, Pattern: "/events", Status: http.StatusOK,
			Setup: func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/events", Name: "a page above an id, newest first", Status: http.StatusOK,
			Setup: func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{Query: url.Values{"after": {"0"}, "sort": {"-id"}, "limit": {"5"}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/events", Status: http.StatusOK,
			Setup:   issueEvents(nil),
			Missing: []testserver.TourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/events", Name: "the newest page below a seq", Status: http.StatusOK,
			Setup:   issueEvents(url.Values{"before": {"1000"}, "limit": {"2"}, "offset": {"1"}, "exclude_types": {"comment.created"}}),
			Missing: []testserver.TourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/events/pages", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				first, second := tour.IssueOfEvents(t, 7), tour.IssueOfEvents(t, 11)
				return testserver.TourRequest{Query: url.Values{
					"issue": {first, "MISSING-404", second}, "issue_before": {first + ":5"}, "events_limit": {"2"},
				}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}/events", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{Path: map[string]string{"id": tour.Document(t)}, Query: url.Values{"after": {"0"}}, As: alice}
			},
			Missing: []testserver.TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.ArtifactNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/references", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{Query: url.Values{"to": {"dispatch://" + tour.Issue(t).Key}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/references", Name: "the mentions above a source_seq", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{Query: url.Values{"to": {"dispatch://" + tour.Issue(t).Key}, "after": {"0"}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/me/threads", Status: http.StatusOK,
			Setup: func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{Query: url.Values{"kind": {"reply,agent"}, "state": {"inbox"}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/me/threads", Name: "the dismissed threads below a position", Status: http.StatusOK,
			Setup: func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
				before := apitest.DriveClock(0, time.RFC3339Nano) + "," + uuid.NewString()
				return testserver.TourRequest{Query: url.Values{"state": {"dismissed"}, "before": {before}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/me/inbox", Status: http.StatusOK,
			Setup: func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{Query: url.Values{"state": {"unread"}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/me/inbox", Name: "the counts alone", Status: http.StatusOK,
			Setup: func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{Query: url.Values{"shape": {"counts"}}, As: alice}
			},
		},
	}
}
