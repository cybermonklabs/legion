//go:build testhooks

package testserver

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

func tourRecipientCaller(t *testing.T, tour *RouteTour, issue apitest.TourIssue, session string) TourCaller {
	t.Helper()
	caller := NewBrokerCaller(t)
	token := "check-in-tour-" + uuid.NewString()
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Session, answer.Projects = session, []string{tour.ProjectOf(t, issue)}
	tour.BrokerSays(token, answer)
	return TourCaller{Token: token, Broker: caller}
}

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

func tourDueCheckIn(t *testing.T, tour *RouteTour) (apitest.TourIssue, string, string) {
	t.Helper()
	issue, session := tourCheckedIn(t, tour)
	var id string
	if err := tour.Database.Pool.QueryRow(t.Context(), `update check_ins set anchor_at = anchor_at - interval '1 day'
		where issue_key = $1 and state <> 'removed' returning id::text`, issue.Key).Scan(&id); err != nil {
		t.Fatalf("bring the check-in of %s due: %v", issue.Key, err)
	}
	return issue, session, id
}

func init() { addTourSteps("check-ins", checkInsTourSteps) }

func tourKnownRecipient(t *testing.T, tour *RouteTour, issue apitest.TourIssue) string {
	t.Helper()
	session := "session-check-in-" + strings.ToLower(issue.Key)
	caller := tourRecipientCaller(t, tour, issue, session)
	posted := caller.Broker.Presenting(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", caller.Token,
		map[string]string{"body": "Report on the tour here."})
	if response := tour.Serve(posted); response.Code != http.StatusCreated {
		t.Fatalf("post on %s as %s: status=%d body=%s", issue.Key, session, response.Code, response.Body.String())
	}
	return session
}

func tourCheckedIn(t *testing.T, tour *RouteTour) (apitest.TourIssue, string) {
	t.Helper()
	issue := tour.Issue(t)
	session := tourKnownRecipient(t, tour, issue)
	comment := tour.Comment(t, issue)
	response := apitest.DispatchRequest(t, tour.Handler, http.MethodPut, "/api/v2/issues/"+issue.Key+"/check-in",
		map[string]any{"thread_id": comment, "session_id": session}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("turn on a check-in of %s in the thread of comment %s: status=%d body=%s", issue.Key, comment, response.Code, response.Body.String())
	}
	return issue, session
}

func checkInsTourSteps() []TourStep {
	alice := TourPerson("alice")
	issueMissing := []TourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}}
	on := func(object func(*testing.T, *RouteTour) (string, any)) func(*testing.T, *RouteTour) TourRequest {
		return func(t *testing.T, tour *RouteTour) TourRequest {
			key, body := object(t, tour)
			return TourRequest{Path: map[string]string{"key": key}, Body: body, As: alice}
		}
	}
	checkedIn := func(body any) func(*testing.T, *RouteTour) (string, any) {
		return func(t *testing.T, tour *RouteTour) (string, any) {
			issue, _ := tourCheckedIn(t, tour)
			return issue.Key, body
		}
	}
	const reminders = "/issues/{key}/check-in/reminders"
	record := func(t *testing.T, tour *RouteTour) TourRequest {
		issue, session, id := tourDueCheckIn(t, tour)
		return TourRequest{
			Path: map[string]string{"key": issue.Key},
			Body: map[string]any{"check_in_id": id},
			As:   tourRecipientCaller(t, tour, issue, session),
		}
	}
	return []TourStep{
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/check-in", Status: http.StatusCreated, Missing: issueMissing,
			Setup: on(func(t *testing.T, tour *RouteTour) (string, any) {
				issue := tour.Issue(t)
				session := tourKnownRecipient(t, tour, issue)
				return issue.Key, map[string]any{"thread_id": tour.Comment(t, issue), "session_id": session}
			}),
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/check-in", Name: "a pause", Status: http.StatusOK, Missing: issueMissing,
			Setup: on(checkedIn(map[string]any{"state": "paused"})),
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/check-in", Name: "a move", Status: http.StatusCreated, Missing: issueMissing,
			Setup: on(func(t *testing.T, tour *RouteTour) (string, any) {
				issue, _ := tourCheckedIn(t, tour)
				return issue.Key, map[string]any{"thread_id": tour.Comment(t, issue)}
			}),
		},
		{
			Method: http.MethodDelete, Pattern: "/issues/{key}/check-in", Status: http.StatusOK, Missing: issueMissing,
			Setup: on(checkedIn(nil)),
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/check-in", Status: http.StatusOK, Missing: issueMissing,
			Setup: on(checkedIn(nil)),
		},
		{
			Method: http.MethodGet, Pattern: "/agents/{session_id}/check-ins", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue, session := tourCheckedIn(t, tour)
				return TourRequest{Path: map[string]string{"session_id": session}, As: tourRecipientCaller(t, tour, issue, session)}
			},
		},
		{
			Method: http.MethodGet, Pattern: reminders, Status: http.StatusOK, Missing: issueMissing,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				request := record(t, tour)
				route := tour.StepRoute(t, TourStep{Method: http.MethodPost, Pattern: reminders})
				response := tour.Send(t, route, request, "")
				if response.Code != http.StatusCreated {
					t.Fatalf("record the reminder of %s: status=%d body=%s", request.Path["key"], response.Code, response.Body.String())
				}
				return TourRequest{Path: request.Path, As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: reminders, Status: http.StatusCreated,
			Setup: record, Missing: issueMissing,
		},
	}
}
