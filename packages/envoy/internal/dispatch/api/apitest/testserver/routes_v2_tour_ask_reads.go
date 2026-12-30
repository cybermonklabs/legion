//go:build testhooks

package testserver

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func init() { addTourSteps("ask-reads", comparedAlone(askReadTourSteps)) }

// askReadTourSteps read what the reads of the callers' drives find empty: an agreement with an answer,
// and an approval request whose document has a newer version than the one handed over, whose turn is
// then its agent's. Their Setup reads on /api/v1 what /api/v2 has no route for, and the Inbox and the
// lists of asks by each of their filters, whatever a filter's value is answered.
func askReadTourSteps() []TourStep {
	reads := func(t *testing.T, tour *RouteTour, login string, targets ...string) {
		t.Helper()
		for _, target := range targets {
			apitest.OutsidePerson(login).Must(t, tour.Handler, http.MethodGet, target, nil, http.StatusOK)
		}
	}
	return []TourStep{
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/decisions", Name: "an answer that another person agreed with", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				ask := tour.Ask(t, issue)
				tour.Answer(t, ask, "By the west.")
				answers := apitest.AnswerEventIDsOf(t, tour.Database, ask)
				apitest.OutsidePerson("bob").Must(t, tour.Handler, http.MethodPut, "/api/v1/asks/"+ask+"/agreement",
					map[string]any{"answer_event_id": answers[len(answers)-1], "agreed": true}, http.StatusOK)
				for _, login := range []string{"alice", "bob"} {
					reads(t, tour, login, "/api/v1/me/agreements", "/api/v1/asks/"+ask, "/api/v2/asks/"+ask, "/api/v1/issues/"+issue.Key+"/decisions")
				}
				return TourRequest{Path: map[string]string{"key": issue.Key}, As: TourPerson("bob")}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/asks/{id}", Name: "an approval request whose document moved on", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				tour.Ask(t, issue)
				tour.Comment(t, issue)
				ask := tour.ApprovalRequest(t, issue)
				tour.Edit(t, issue, map[string]any{"op": "insert", "after": "end", "markdown": "A later line."})
				project, _, _ := strings.Cut(issue.Key, "-")
				for _, login := range []string{"alice", "bob"} {
					reads(t, tour, login, "/api/v1/asks/"+ask, "/api/v1/asks/open?project="+project, "/api/v1/asks/open?author_session="+apitest.TourSession,
						"/api/v1/projects/"+project+"/asks/waiting-count", "/api/v2/projects/"+project+"/asks/waiting-count", "/api/v1/inbox?assignee=me", "/api/v2/me/inbox",
						"/api/v1/me/asks/waiting-count", "/api/v2/me/asks/waiting-count", "/api/v2/asks?state=open", "/api/v1/artifacts/"+issue.Document,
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
				return TourRequest{Path: map[string]string{"id": ask}, As: TourPerson("alice")}
			},
		},
	}
}
