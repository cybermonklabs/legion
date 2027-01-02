//go:build testhooks

package routetour

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func init() { addTourSteps("ask-reads", comparedAlone(askReadTourSteps)) }

func askReadTourSteps() []testserver.TourStep {
	reads := func(t *testing.T, tour *testserver.RouteTour, login string, targets ...string) {
		t.Helper()
		for _, target := range targets {
			apitest.OutsidePerson(login).Must(t, tour.Handler, http.MethodGet, target, nil, http.StatusOK)
		}
	}
	return []testserver.TourStep{
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/decisions", Name: "an answer that another person agreed with", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := tour.Issue(t)
				ask := tour.Ask(t, issue)
				tour.Answer(t, ask, "By the west.")
				answers := apitest.AnswerEventIDsOf(t, tour.Database, ask)
				apitest.OutsidePerson("bob").Must(t, tour.Handler, http.MethodPut, "/api/v1/asks/"+ask+"/agreement",
					map[string]any{"answer_event_id": answers[len(answers)-1], "agreed": true}, http.StatusOK)
				for _, login := range []string{"alice", "bob"} {
					reads(t, tour, login, "/api/v1/me/agreements", "/api/v1/asks/"+ask, "/api/v2/asks/"+ask, "/api/v1/issues/"+issue.Key+"/decisions")
				}
				return testserver.TourRequest{Path: map[string]string{"key": issue.Key}, As: testserver.TourPerson("bob")}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/asks/{id}", Name: "an approval request whose document moved on", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := tour.Issue(t)
				tour.Ask(t, issue)
				tour.Comment(t, issue)
				ask := tour.ApprovalRequest(t, issue)
				tour.Edit(t, issue, map[string]any{"op": "insert", "after": "end", "markdown": "A later line."})
				project, _, _ := strings.Cut(issue.Key, "-")
				for _, login := range []string{"alice", "bob"} {
					reads(t, tour, login, "/api/v1/asks/"+ask, "/api/v1/asks/open?project="+project, "/api/v1/asks/open?author_session="+apitest.TourSession,
						"/api/v1/projects/"+project+"/asks/waiting-count", "/api/v2/projects/"+project+"/asks/waiting-count", "/api/v1/inbox?assignee=me", "/api/v2/me/inbox",
						"/api/v2/me/asks/waiting-count", "/api/v2/asks?state=open", "/api/v1/artifacts/"+issue.Document,
						"/api/v2/artifacts/"+issue.Document, "/api/v1/issues/"+issue.Key+"/asks", "/api/v2/issues/"+issue.Key+"/asks",
						"/api/v1/issues/"+issue.Key+"/decisions", "/api/v2/issues/"+issue.Key+"/decisions", "/api/v1/issues/"+issue.Key)
					span := url.Values{"from": {apitest.DriveClock(-time.Hour, time.RFC3339)}, "to": {apitest.DriveClock(time.Minute, time.RFC3339)}, "state": {"all"}}
					for _, target := range []string{
						"/api/v2/me/inbox?type=question", "/api/v2/me/inbox?type=approval", "/api/v2/me/inbox?type=thread", "/api/v2/me/inbox?type=decision",
						"/api/v2/me/inbox?issue=" + issue.Key, "/api/v2/me/inbox?artifact=" + issue.Document, "/api/v2/me/inbox?shape=counts",
						"/api/v2/me/inbox?waiting_on=me", "/api/v2/me/inbox?waiting_on=agent", "/api/v2/me/inbox?waiting_on=" + login, "/api/v1/inbox?assignee=all",
						"/api/v1/inbox?assignee=" + login, "/api/v1/inbox?project=" + project, "/api/v2/asks?state=all&author_session=" + apitest.TourSession,
						"/api/v2/asks?waiting_on=" + login, "/api/v2/asks?waiting_on=none", "/api/v2/asks?" + span.Encode(),
					} {
						apitest.OutsidePerson(login).Send(t, tour.Handler, http.MethodGet, target, nil)
					}
				}
				return testserver.TourRequest{Path: map[string]string{"id": ask}, As: testserver.TourPerson("alice")}
			},
		},
	}
}
