//go:build testhooks

package routetour

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/cipherwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func init() { addTourSteps("me", meTourSteps) }

func meTourSteps() []testserver.TourStep {
	alice := testserver.TourPerson("alice")
	tokenMissing := []testserver.TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.AgentTokenNotFound}}
	onToken := func(body any) func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
		return func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
			return testserver.TourRequest{Path: map[string]string{"id": tour.AgentToken(t)}, Body: body, As: alice}
		}
	}
	targets := []struct {
		kind    string
		target  func(*testing.T, *testserver.RouteTour) string
		missing []testserver.TourMissing
	}{
		{"issue", func(t *testing.T, tour *testserver.RouteTour) string { return tour.Issue(t).Key }, []testserver.TourMissing{
			{Param: "id", Value: "NOPE-1", Code: apicode.IssueNotFound},
		}},
		{"agent", func(*testing.T, *testserver.RouteTour) string { return apitest.TourRecipient }, nil},
		{"document", func(t *testing.T, tour *testserver.RouteTour) string { return tour.Document(t) }, []testserver.TourMissing{
			{Param: "id", Value: uuid.NewString(), Code: apicode.ArtifactNotFound},
		}},
		{"thread", func(t *testing.T, tour *testserver.RouteTour) string { return tour.Comment(t, tour.Issue(t)) }, []testserver.TourMissing{
			{Param: "id", Value: uuid.NewString(), Code: apicode.ThreadNotFound},
		}},
		{"message", func(t *testing.T, tour *testserver.RouteTour) string { return tour.DirectMessage(t) }, []testserver.TourMissing{
			{Param: "id", Value: uuid.NewString(), Code: apicode.MessageNotFound},
		}},
		{"ask", func(t *testing.T, tour *testserver.RouteTour) string { return tour.Ask(t, tour.Issue(t)) }, []testserver.TourMissing{
			{Param: "id", Value: uuid.NewString(), Code: apicode.AskNotFound},
		}},
	}
	writes := map[string]func(t *testing.T, tour *testserver.RouteTour, target string) any{
		"issue": func(*testing.T, *testserver.RouteTour, string) any {
			return map[string]any{"pinned": true, "last_read_seq": 1, "pinned_items": []string{"pinned_items:event:1"}}
		},
		"agent":    func(*testing.T, *testserver.RouteTour, string) any { return map[string]any{"pinned": true} },
		"document": func(*testing.T, *testserver.RouteTour, string) any { return map[string]any{"read_version": 1} },
		"thread": func(*testing.T, *testserver.RouteTour, string) any {
			return map[string]any{"read_through": apitest.DriveClock(0, time.RFC3339Nano)}
		},
		"message": func(*testing.T, *testserver.RouteTour, string) any { return map[string]any{"dismissed": false} },
		"ask": func(*testing.T, *testserver.RouteTour, string) any {
			return map[string]any{"snoozed_until": apitest.DriveClock(time.Hour, time.RFC3339)}
		},
	}
	onMark := func(kind string, target func(*testing.T, *testserver.RouteTour) string, body func(*testing.T, *testserver.RouteTour, string) any) func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
		return func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
			id := target(t, tour)
			request := testserver.TourRequest{Path: map[string]string{"kind": kind, "id": id}, As: alice}
			if body != nil {
				request.Body = body(t, tour, id)
			}
			return request
		}
	}
	thread := func(t *testing.T, tour *testserver.RouteTour) string { return tour.Comment(t, tour.Issue(t)) }
	ask := func(t *testing.T, tour *testserver.RouteTour) string { return tour.Ask(t, tour.Issue(t)) }
	now := func() string { return apitest.DriveClock(0, time.RFC3339Nano) }
	steps := []testserver.TourStep{
		{
			Method: http.MethodGet, Pattern: "/me/invocations/{id}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				id := "invocation-" + uuid.NewString()
				apitest.SeedInvocationReadOwner(t, tour.Database, "alice", id, strings.Repeat("a", 64))
				return testserver.TourRequest{Path: map[string]string{"id": id}, Query: url.Values{"step_key": {"unsent"}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/me", Status: http.StatusOK,
			Setup: func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/me", Name: "a person's token", Status: http.StatusOK,
			Setup: func(_ *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{As: testserver.TourBearer(tour.PersonToken)}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/me/push", Status: http.StatusOK,
			Setup: func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/me/push-subscriptions", Status: http.StatusOK,
			Setup: func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{As: alice, Header: http.Header{"Origin": {apitest.TestServerURL}}, Body: apitest.PushTestBody(apitest.PushTestEndpoint, "Phone")}
			},
		},
		{
			Method: http.MethodDelete, Pattern: "/me/push-subscriptions/{id}", Status: http.StatusNoContent,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				registered := apitest.PushTestRequest(t, tour.Handler, http.MethodPost, apitest.PushSubscriptionsPath, "alice", apitest.TestServerURL, apitest.PushTestBody(apitest.PushTestEndpoint, "Phone"))
				apitest.WantStatus(t, "push response", registered, http.StatusOK)
				return testserver.TourRequest{Path: map[string]string{"id": apitest.PushTestEndpointID}, As: alice}
			},
			Missing: []testserver.TourMissing{{Param: "id", Value: strings.Repeat("A", 43), Code: apicode.PushSubscriptionNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/me/agent-tokens", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				tour.AgentToken(t)
				return testserver.TourRequest{Query: url.Values{"limit": {"5"}}, As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/me/agent-tokens", Status: http.StatusCreated,
			Setup: func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{Body: map[string]any{"name": "a token the tour mints", "scopes": []string{model.ScopePerson}}, As: alice}
			},
		},
		{
			Method: http.MethodDelete, Pattern: "/me/agent-tokens/{id}", Status: http.StatusNoContent,
			Setup: onToken(nil), Missing: tokenMissing,
		},
		{
			Method: http.MethodDelete, Pattern: "/tokens/{id}", Status: http.StatusNoContent,
			Setup: onToken(nil), Missing: tokenMissing,
		},
		{
			Method: http.MethodPatch, Pattern: "/me/agent-tokens/{id}", Status: http.StatusOK,
			Setup: onToken(map[string]any{"scopes": []string{model.ScopePerson}}), Missing: tokenMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/me/answers", Status: http.StatusOK,
			Setup: func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/me/reviews", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				apitest.ReviewDocument(t, tour.Handler, tour.Document(t), "alice", "approved", "")
				return testserver.TourRequest{As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/me/marks", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				tour.PinIssue(t)
				return testserver.TourRequest{As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/me/marks", Name: "one kind on the targets named", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{Query: url.Values{"kind": {"issue"}, "id": {tour.PinIssue(t), "NOPE-1"}}, As: alice}
			},
		},
		{
			Method: http.MethodPatch, Pattern: "/me/marks", Name: "named marks of several kinds", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				comment := thread(t, tour)
				return testserver.TourRequest{Body: map[string]any{"items": []map[string]any{
					{"kind": "issue", "id": tour.Issue(t).Key, "pinned": true},
					{"kind": "agent", "id": apitest.TourRecipient, "read_through": now()},
					{"kind": "thread", "id": comment, "dismissed": true, "version": tour.ThreadVersion(t, comment)},
					{"kind": "ask", "id": ask(t, tour), "snoozed_until": apitest.DriveClock(time.Hour, time.RFC3339)},
				}}, As: alice}
			},
		},
		{
			Method: http.MethodPatch, Pattern: "/me/marks", Name: "the narrowing read", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				thread(t, tour)
				return testserver.TourRequest{Body: map[string]any{"filter": map[string]any{"kind": []string{"reply"}}, "set": map[string]any{"read_through": now()}}, As: alice}
			},
		},
		{
			Method: http.MethodPatch, Pattern: "/me/marks", Name: "the narrowing dismissed", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				thread(t, tour)
				return testserver.TourRequest{Body: map[string]any{"set": map[string]any{"dismissed_through": now()}}, As: alice}
			},
		},
		{
			Method: http.MethodPatch, Pattern: "/me/marks", Name: "the narrowing put back", Status: http.StatusOK,
			Setup: func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{Body: map[string]any{"filter": map[string]any{}, "set": map[string]any{"dismissed": false}}, As: alice}
			},
		},
		{
			Method: http.MethodPatch, Pattern: "/me/marks/{kind}/{id}", Name: "thread dismissed under its version", Status: http.StatusOK,
			Setup: onMark("thread", thread, func(t *testing.T, tour *testserver.RouteTour, id string) any {
				return map[string]any{"dismissed": true, "version": tour.ThreadVersion(t, id)}
			}),
			Missing: []testserver.TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.ThreadNotFound}},
		},
		{
			Method: http.MethodPatch, Pattern: "/me/marks/{kind}/{id}", Name: "thread put back", Status: http.StatusOK,
			Setup:   onMark("thread", thread, func(*testing.T, *testserver.RouteTour, string) any { return map[string]any{"dismissed": false} }),
			Missing: []testserver.TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.ThreadNotFound}},
		},
		{
			Method: http.MethodPatch, Pattern: "/me/marks/{kind}/{id}", Name: "message dismissed as the page drew it", Status: http.StatusOK,
			Setup: onMark("message", func(t *testing.T, tour *testserver.RouteTour) string { return tour.DirectMessage(t) },
				func(*testing.T, *testserver.RouteTour, string) any {
					return map[string]any{"dismissed": true, "newest_reply": uuid.NewString(), "unread_replies": []string{}}
				}),
			Missing: []testserver.TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.MessageNotFound}},
		},
		{
			Method: http.MethodPatch, Pattern: "/me/marks/{kind}/{id}", Name: "ask un-snoozed", Status: http.StatusOK,
			Setup:   onMark("ask", ask, func(*testing.T, *testserver.RouteTour, string) any { return map[string]any{"snoozed_until": nil} }),
			Missing: []testserver.TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.AskNotFound}},
		},
	}
	for _, target := range targets {
		steps = append(steps,
			testserver.TourStep{
				Method: http.MethodGet, Pattern: "/me/marks/{kind}/{id}", Name: target.kind, Status: http.StatusOK,
				Setup: onMark(target.kind, target.target, nil), Missing: target.missing,
			},
			testserver.TourStep{
				Method: http.MethodPatch, Pattern: "/me/marks/{kind}/{id}", Name: target.kind, Status: http.StatusOK,
				Setup: onMark(target.kind, target.target, writes[target.kind]), Missing: target.missing,
			},
		)
	}
	return append(steps, credentialTourSteps()...)
}

func credentialTourSteps() []testserver.TourStep {
	alice := testserver.TourPerson("alice")
	brokerMissing := func(path, value string) func(*testserver.RouteTour) {
		return func(tour *testserver.RouteTour) {
			tour.Secrets.Answer(http.MethodPost, path, http.StatusNotFound, map[string]string{"code": "NOT_FOUND", "error": "no such " + value})
		}
	}
	onID := func(missing func(*testserver.RouteTour)) func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
		return func(_ *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
			missing(tour)
			return testserver.TourRequest{Path: map[string]string{"id": uuid.NewString()}, As: alice}
		}
	}
	decide := func(state, holds string) func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
		return func(_ *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
			record := "tour-record-" + uuid.NewString()
			tour.Secrets.Answer(http.MethodPost, "/v1/machine-logins/lookup", http.StatusOK, apitest.TourLoginRecord(record, holds))
			tour.Secrets.Answer(http.MethodPost, "/v1/credential-requests/"+record+"/approve", http.StatusOK,
				map[string]any{"credential_id": "tour-credential", "state": "approved"})
			tour.Secrets.Answer(http.MethodPost, "/v1/credential-requests/"+record+"/deny", http.StatusOK, map[string]any{"state": "denied"})
			brokerMissing("/v1/credential-requests/no-such-request/"+map[string]string{"approved": "approve", "denied": "deny"}[state],
				"credential request")(tour)
			return testserver.TourRequest{Path: map[string]string{"id": record}, Body: map[string]any{"state": state, "code": "ABCD-1234"}, As: alice}
		}
	}
	dismiss := func(_ *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
		record := "tour-record-" + uuid.NewString()
		tour.Secrets.Answer(http.MethodPost, "/v1/credential-requests/"+record+"/dismiss", http.StatusOK, map[string]any{
			"record_id": record, "dismissed_by": "alice", "dismissed_at": "2026-11-19T00:00:00Z",
		})
		brokerMissing("/v1/credential-requests/no-such-request/dismiss", "credential request")(tour)
		return testserver.TourRequest{Path: map[string]string{"id": record}, Body: map[string]any{"state": "dismissed"}, As: alice}
	}
	requestMissing := []testserver.TourMissing{{Param: "id", Value: "no-such-request", Code: apicode.CredentialRequestNotFound}}
	return []testserver.TourStep{
		{
			Method: http.MethodGet, Pattern: "/credential-grants", Status: http.StatusOK,
			Setup: func(_ *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				tour.Secrets.Answer(http.MethodGet, "/v1/grants", http.StatusOK, map[string]any{"grants": []map[string]any{
					{"grant_id": "tour-grant-1", "granted": "automatic", "names": []string{"TOUR_SECRET"}, "approver": "alice"},
					{"grant_id": "tour-grant-2", "granted": "approval", "names": []string{"TOUR_SECRET"}, "approver": "alice"},
				}})
				return testserver.TourRequest{Query: url.Values{"limit": {"1"}, "offset": {"1"}}, As: alice}
			},
		},
		{
			Method: http.MethodDelete, Pattern: "/credential-grants/{id}", Status: http.StatusNoContent,
			Setup:   onID(brokerMissing("/v1/grants/no-such-grant/revoke-by-approver", "grant")),
			Missing: []testserver.TourMissing{{Param: "id", Value: "no-such-grant", Code: apicode.CredentialGrantNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/credential-requests", Status: http.StatusOK,
			Setup: func(_ *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				tour.Secrets.Answer(http.MethodGet, "/v1/pending", http.StatusOK, map[string]any{"pending": []map[string]any{
					{"record_id": "tour-record", "kind": "launcher_credential", "identifiers": []string{"tour-host"}, "session": map[string]any{}},
				}})
				return testserver.TourRequest{As: alice}
			},
		},
		{
			Method: http.MethodPut, Pattern: "/credential-requests/{id}/state", Status: http.StatusOK,
			Setup: decide("approved", "pending"), Missing: requestMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/credential-requests/{id}/state", Name: "denied", Status: http.StatusOK,
			Setup: decide("denied", "pending"), Missing: requestMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/credential-requests/{id}/state", Name: "approved already by its approver",
			Status: http.StatusOK, Setup: decide("approved", "approved"),
		},
		{
			Method: http.MethodPut, Pattern: "/credential-requests/{id}/state", Name: "dismissed", Status: http.StatusOK,
			Setup: dismiss, Missing: requestMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/machine-login-lookups", Status: http.StatusOK,
			Setup: func(_ *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				tour.Secrets.Answer(http.MethodPost, "/v1/machine-logins/lookup", http.StatusOK,
					apitest.TourLoginRecord("tour-record-"+uuid.NewString(), "pending"))
				return testserver.TourRequest{Body: map[string]any{"code": "ABCD-1234"}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/machine-logins", Status: http.StatusOK,
			Setup: func(_ *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				tour.Secrets.Answer(http.MethodGet, "/v1/launcher-credentials", http.StatusOK,
					cipherwire.LauncherCredentialsResponse{Credentials: apitest.TourMachineLogins("alice")})
				return testserver.TourRequest{As: alice}
			},
		},
		{
			Method: http.MethodDelete, Pattern: "/machine-logins/{id}", Status: http.StatusNoContent,
			Setup:   onID(brokerMissing("/v1/launcher-credentials/no-such-login/revoke-by-approver", "machine login")),
			Missing: []testserver.TourMissing{{Param: "id", Value: "no-such-login", Code: apicode.MachineLoginNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/me/signins", Status: http.StatusOK,
			Setup: func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{As: alice}
			},
		},
		{
			Method: http.MethodDelete, Pattern: "/me/signins/{id}", Status: http.StatusOK,
			Setup:   onID(brokerMissing("/v1/person-signins/no-such-signin/revoke", "sign-in")),
			Missing: []testserver.TourMissing{{Param: "id", Value: "no-such-signin", Code: apicode.SigninNotFound}},
		},
	}
}
