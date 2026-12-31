//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

// tourRecipientCaller is a broker credential that proves the session apitest.TourRecipient, which
// the tour's check-ins name.
func tourRecipientCaller(t *testing.T, tour *RouteTour, name string) TourCaller {
	t.Helper()
	caller := NewBrokerCaller(t)
	token := "check-in-tour-" + name + "-" + uuid.NewString()
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Session = apitest.TourRecipient
	tour.BrokerSays(token, answer)
	return TourCaller{Token: token, Broker: caller}
}

// TourDueCheckInOf is the id of a check-in that names session on a new thread of a new issue, due a
// day ago by the tour's check-in clock. It is written as a row, since a check-in turned on through
// the route must name a session Dispatch knows.
func TourDueCheckInOf(t *testing.T, tour *RouteTour, session string) string {
	t.Helper()
	issue := tour.Issue(t)
	comment := tour.Comment(t, issue)
	var id string
	if err := tour.Database.Pool.QueryRow(t.Context(), `insert into check_ins
		(issue_key, thread_id, owner_login, session_id, prompt, interval_hours, state, anchor_at, created_at, updated_at)
		values ($1, $2, 'alice', $3, 'Report here.', 2, 'active', now() - interval '1 day', now(), now()) returning id::text`,
		issue.Key, comment, session).Scan(&id); err != nil {
		t.Fatalf("write a due check-in of %s for %s: %v", comment, session, err)
	}
	return id
}

// tourDueCheckIn is the id of a check-in whose next due time has passed by the tour's check-in
// clock.
func tourDueCheckIn(t *testing.T, tour *RouteTour) string {
	t.Helper()
	issue := tourCheckedIn(t, tour)
	var id string
	if err := tour.Database.Pool.QueryRow(t.Context(), `update check_ins set anchor_at = anchor_at - interval '1 day'
		where issue_key = $1 and state <> 'removed' returning id::text`, issue).Scan(&id); err != nil {
		t.Fatalf("bring the check-in of %s due: %v", issue, err)
	}
	return id
}

func init() { addTourSteps("check-ins", checkInsTourSteps) }

// tourKnownRecipient makes apitest.TourRecipient a session Dispatch knows, which a check-in must
// name: alice's direct message to it is such a record.
func tourKnownRecipient(t *testing.T, tour *RouteTour) {
	t.Helper()
	sent := apitest.PostAgentMessage(t, tour.Handler, apitest.TourRecipient, map[string]any{"body": "Report on the tour here.", "delivery": "btw"}, "alice")
	if sent.Code != http.StatusCreated {
		t.Fatalf("message %s: status=%d body=%s", apitest.TourRecipient, sent.Code, sent.Body.String())
	}
}

func tourCheckedIn(t *testing.T, tour *RouteTour) string {
	t.Helper()
	tourKnownRecipient(t, tour)
	issue := tour.Issue(t)
	comment := tour.Comment(t, issue)
	response := apitest.DispatchRequest(t, tour.Handler, http.MethodPut, "/api/v2/issues/"+issue.Key+"/check-in",
		map[string]any{"thread_id": comment, "session_id": apitest.TourRecipient}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("turn on a check-in of %s in the thread of comment %s: status=%d body=%s", issue.Key, comment, response.Code, response.Body.String())
	}
	return issue.Key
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
		return func(t *testing.T, tour *RouteTour) (string, any) { return tourCheckedIn(t, tour), body }
	}
	return []TourStep{
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/check-in", Status: http.StatusCreated, Missing: issueMissing,
			Setup: on(func(t *testing.T, tour *RouteTour) (string, any) {
				tourKnownRecipient(t, tour)
				issue := tour.Issue(t)
				return issue.Key, map[string]any{"thread_id": tour.Comment(t, issue), "session_id": apitest.TourRecipient}
			}),
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/check-in", Name: "a pause", Status: http.StatusOK, Missing: issueMissing,
			Setup: on(checkedIn(map[string]any{"state": "paused"})),
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/check-in", Name: "a move", Status: http.StatusCreated, Missing: issueMissing,
			Setup: on(func(t *testing.T, tour *RouteTour) (string, any) {
				key := tourCheckedIn(t, tour)
				return key, map[string]any{"thread_id": tour.Comment(t, apitest.TourIssue{Key: key})}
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
				tourCheckedIn(t, tour)
				return TourRequest{Path: map[string]string{"session_id": apitest.TourRecipient}, As: tourRecipientCaller(t, tour, "list")}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/check-ins/{id}/reminders", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Path: map[string]string{"id": tourDueCheckIn(t, tour)}, As: tourRecipientCaller(t, tour, "record")}
			},
			Missing: []TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.CheckInNotFound}},
		},
	}
}
