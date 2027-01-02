//go:build testhooks

package routetour

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

func init() { addTourSteps("misc", miscTourSteps) }

func miscTourSteps() []testserver.TourStep {
	alice := testserver.TourPerson("alice")
	asAlice := func(query url.Values) func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
		return func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
			return testserver.TourRequest{Query: query, As: alice}
		}
	}
	window := func() (string, string) {
		return apitest.DriveClock(-time.Hour, time.RFC3339), apitest.DriveClock(time.Minute, time.RFC3339)
	}
	referencedBy := func(surface string, page url.Values) func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
		return func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
			query := url.Values{
				"to": {"dispatch://" + tour.Issue(t).Key}, "surface": {surface},
				"kind": {"mentions,attached_to"}, "node_kind": {"artifact,block"},
			}
			maps.Copy(query, page)
			return testserver.TourRequest{Query: query, As: alice}
		}
	}
	return []testserver.TourStep{
		{
			Method: http.MethodGet, Pattern: "/agents", Status: http.StatusOK,
			Setup: asAlice(url.Values{"limit": {"5"}}),
		},
		{
			Method: http.MethodGet, Pattern: "/agents/pods", Status: http.StatusOK,
			Setup: asAlice(url.Values{"id": {apitest.TourRecipient}}),
		},
		{
			Method: http.MethodGet, Pattern: "/agents/states", Status: http.StatusOK,
			Setup: asAlice(url.Values{"id": {apitest.TourRecipient}, "role": {"tour-role"}}),
		},
		{
			Method: http.MethodGet, Pattern: "/agents/{session_id}/answers", Status: http.StatusOK,
			Setup: func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
				from, to := window()
				return testserver.TourRequest{
					Path:  map[string]string{"session_id": apitest.TourRecipient},
					Query: url.Values{"from": {from}, "to": {to}, "max_chars": {"1000"}, "limit": {"10"}},
					As:    alice,
				}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/agents/{session_id}/stream/history", Status: http.StatusOK, Unowned: true,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				tour.Set(t, sidebyside.State{History: &sidebyside.History{Session: apitest.PlannerSessionID, Before: "probe", Frame: json.RawMessage(apitest.AgentHistoryEmptyPage)}})
				return testserver.TourRequest{
					Path: map[string]string{"session_id": apitest.PlannerSessionID}, Query: url.Values{"before": {"probe"}}, As: alice,
				}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/agents/{session_id}/unsubscribe-requests", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := tour.Issue(t)
				caller := testserver.NewBrokerCaller(t)
				token := "unsub-tour-get-" + uuid.NewString()
				answer := apitest.LiveNamedToken(caller.Jkt)
				answer.Session = "ses-unsub-tour-" + uuid.NewString()[:8]
				tour.BrokerSays(token, answer)
				user := model.Actor{Kind: "user", ID: "alice"}
				testserver.SeedUnsubscribeEvent(t, tour.Database, core.IssueOwnerForTest(issue.Key), "subscription.removed", user, model.SubscriptionRemovedEventPayload{
					SessionID: answer.Session, By: user, Topics: []string{contracts.LegacyDispatchIssueSubject(issue.Key, ">")},
				}, time.Time{})
				return testserver.TourRequest{
					Path: map[string]string{"session_id": answer.Session},
					As:   testserver.TourCaller{Token: token, Broker: caller},
				}
			},
		},
		{
			Method: http.MethodPut, Pattern: "/agents/{session_id}/unsubscribe-requests/{event_id}/report", Status: http.StatusNoContent,
			Missing: []testserver.TourMissing{{Param: "event_id", Value: "dispatch-999999999", Code: apicode.UnsubscribeRequestNotFound}},
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := tour.Issue(t)
				caller := testserver.NewBrokerCaller(t)
				token := "unsub-tour-put-" + uuid.NewString()
				answer := apitest.LiveNamedToken(caller.Jkt)
				answer.Session = "ses-unsub-report-" + uuid.NewString()[:8]
				tour.BrokerSays(token, answer)
				user := model.Actor{Kind: "user", ID: "alice"}
				req := testserver.SeedUnsubscribeEvent(t, tour.Database, core.IssueOwnerForTest(issue.Key), "subscription.removed", user, model.SubscriptionRemovedEventPayload{
					SessionID: answer.Session, By: user, Topics: []string{contracts.LegacyDispatchIssueSubject(issue.Key, ">")},
				}, time.Time{})
				return testserver.TourRequest{
					Path: map[string]string{"session_id": answer.Session, "event_id": events.EnvelopeEventID(req.ID)},
					As:   testserver.TourCaller{Token: token, Broker: caller},
				}
			},
		},
		{
			Method: http.MethodPatch, Pattern: "/agents/{session_id}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				session := "ses-held-tour-" + uuid.NewString()[:8]
				return testserver.TourRequest{
					Path: map[string]string{"session_id": session},
					Body: map[string]any{"held_messages": map[string]any{"count": 2, "reason": model.HeldRecordUnsaved}},
					As:   testserver.PeopleSession(t, tour, tour.Issue(t), session),
				}
			},
			RefusesUndeclared: true, UndeclaredCode: apicode.InvalidInput,
		},
		{
			Method: http.MethodGet, Pattern: "/known-sessions", Status: http.StatusOK,
			Setup: asAlice(url.Values{"id": {apitest.TourRecipient, "session-nobody-recorded"}}),
		},
		{
			Method: http.MethodGet, Pattern: "/block-links", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				spec := "dispatch://" + tour.Issue(t).Key + "/spec"
				return testserver.TourRequest{Query: url.Values{"from": {spec}, "to": {spec}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/reference-targets", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := "dispatch://" + tour.Issue(t).Key
				return testserver.TourRequest{Query: url.Values{"ref": {issue, "dispatch://NOPE-1"}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/reference-rows", Status: http.StatusOK,
			Setup: referencedBy("header", nil),
		},
		{
			Method: http.MethodGet, Pattern: "/reference-rows", Name: "a page past the first on the new page", Status: http.StatusOK,
			Setup: referencedBy("details", url.Values{"limit": {"1"}, "offset": {"1"}}),
		},
		{
			Method: http.MethodGet, Pattern: "/reference-row-count", Status: http.StatusOK,
			Setup: referencedBy("details", nil),
		},
		{
			Method: http.MethodGet, Pattern: "/block-schema", Status: http.StatusOK,
			Setup: func(*testing.T, *testserver.RouteTour) testserver.TourRequest { return testserver.TourRequest{} },
		},
		{
			Method: http.MethodGet, Pattern: "/openapi", Status: http.StatusOK,
			Setup: func(*testing.T, *testserver.RouteTour) testserver.TourRequest { return testserver.TourRequest{} },
		},
		{
			Method: http.MethodGet, Pattern: "/openapi", Internal: true, Status: http.StatusOK,
			Setup: func(*testing.T, *testserver.RouteTour) testserver.TourRequest { return testserver.TourRequest{} },
		},
		{
			Method: http.MethodGet, Pattern: "/search-results", Status: http.StatusOK,
			Setup: asAlice(url.Values{"q": {"toured issue"}}),
		},
		{
			Method: http.MethodGet, Pattern: "/search-results", Name: "narrowed to two kinds", Status: http.StatusOK,
			Setup: asAlice(url.Values{"q": {"toured issue"}, "kind": {"issue", "document"}}),
		},
		{
			Method: http.MethodGet, Pattern: "/search-results", Name: "several projects within a window", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				from, to := window()
				return testserver.TourRequest{Query: url.Values{
					"q": {"toured issue"}, "project": {tour.Project(t), tour.Project(t)}, "from": {from}, "to": {to},
				}, As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/search-records/{id}/opened-hits", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				search, hit := tour.SearchRecord(t)
				return testserver.TourRequest{
					Path: map[string]string{"id": search},
					Body: map[string]any{"kind": hit.Kind, "id": hit.ID, "rank": 1},
					As:   alice,
				}
			},
			Missing: []testserver.TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.SearchRecordNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/search-records", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				tour.SearchRecord(t)
				from, to := window()
				return testserver.TourRequest{Query: url.Values{"from": {from}, "to": {to}, "real_callers": {"true"}, "limit": {"10"}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/search-records", Name: "the newest page below a position", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				tour.SearchRecord(t)
				before := apitest.DriveClock(time.Minute, time.RFC3339Nano) + "," + uuid.NewString()
				from, to := window()
				return testserver.TourRequest{Query: url.Values{"from": {from}, "to": {to}, "before": {before}, "source": {"/api/v2/search-results"}, "limit": {"2"}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/nodes", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				tour.Comment(t, tour.Issue(t))
				return testserver.TourRequest{Query: url.Values{"person": {"alice"}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/search-coverage", Status: http.StatusOK,
			Setup: asAlice(nil),
		},
		{
			Method: http.MethodGet, Pattern: "/legion/admission-blocks", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				project := tour.Project(t)
				apitest.NameLegionDaemon(t, tour.Handler, project, "http://legion-tour.example:13370")
				apitest.SeedLegionObservation(t, tour.Database, project, legion.AdmissionKey, legion.FieldAdmission, `{"cap":2}`,
					time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC))
				return testserver.TourRequest{As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/delivery-rank", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				first, second := tour.Project(t), tour.Project(t)
				lower := apitest.SeedLegionIssue(t, tour.Database, first, 1, "Issue lower on the board", "b", nil, "")
				higher := apitest.SeedLegionIssue(t, tour.Database, second, 1, "Issue higher on the board", "a", nil, "")
				return testserver.TourRequest{Body: issues.DeliveryRankOrderRequestForTest{Issues: []string{lower, higher}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/going-actions", Status: http.StatusOK,
			Setup: asAlice(nil),
		},
		{
			Method: http.MethodGet, Pattern: "/going-actions", Name: "a page of it", Status: http.StatusOK,
			Setup: asAlice(url.Values{"limit": {"2"}, "offset": {"1"}}),
		},
		{
			Method: http.MethodPost, Pattern: "/going-requests", Status: http.StatusCreated,
			Setup: func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{Body: map[string]any{"words": "Which way does the tour go?"}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/going-requests/{id}/stream", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{Path: map[string]string{"id": tour.GoingRequest(t)}, As: alice}
			},
			Missing: []testserver.TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.GoingRequestNotFound}},
		},
		{
			Method: http.MethodPut, Pattern: "/going-requests/{id}/cancellation", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{Path: map[string]string{"id": tour.GoingRequest(t)}, Body: map[string]string{"reason": "stopped"}, As: alice}
			},
			Missing: []testserver.TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.GoingRequestNotFound}},
		},
		{
			Method: http.MethodPost, Pattern: "/going-runs", Status: http.StatusCreated,
			Setup: func(_ *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{Body: map[string]string{"words": "Which way does the tour go?"}, As: testserver.TourBearer(tour.PersonToken)}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/going-runs/{id}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{Path: map[string]string{"id": tour.GoingRun(t)}, As: testserver.TourBearer(tour.PersonToken)}
			},
			Missing: []testserver.TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.GoingRunNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/going-runs/{id}/plan", Status: http.StatusNotFound,
			Name: "the owner's run has no plan",
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				request := testserver.TourRequest{Path: map[string]string{"id": tour.GoingRun(t)}, As: testserver.TourBearer(tour.PersonToken)}
				request.Body = map[string]string{"state": "stopped"}
				stop := tour.Send(t, tour.RequireMounted(t, http.MethodPut, "/going-runs/{id}/state"), request, "")
				if stop.Code != http.StatusOK {
					t.Fatalf("end tour run: status=%d body=%s", stop.Code, stop.Body)
				}
				request.Body = nil
				return request
			},
			Missing: []testserver.TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.GoingRunNotFound}},
		},
		{
			Method: http.MethodPut, Pattern: "/going-runs/{id}/plan-review", Status: http.StatusOK,
			SetupIsolated: testserver.CommandTourRun(false),
			Missing:       []testserver.TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.GoingRunNotFound}},
		},
		{
			Method: http.MethodPut, Pattern: "/going-runs/{id}/reversal", Status: http.StatusOK,
			SetupIsolated: testserver.CommandTourRun(true),
			Missing:       []testserver.TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.GoingRunNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/going-runs/{id}/events", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				request := testserver.TourRequest{Path: map[string]string{"id": tour.GoingRun(t)}, As: testserver.TourBearer(tour.PersonToken)}
				request.Body = map[string]string{"state": "stopped"}
				stop := tour.Send(t, tour.RequireMounted(t, http.MethodPut, "/going-runs/{id}/state"), request, "")
				if stop.Code != http.StatusOK {
					t.Fatalf("end tour run: status=%d body=%s", stop.Code, stop.Body)
				}
				request.Body = nil
				return request
			},
			Missing: []testserver.TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.GoingRunNotFound}},
		},
		{
			Method: http.MethodPut, Pattern: "/going-runs/{id}/state", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{
					Path: map[string]string{"id": tour.GoingRun(t)},
					Body: map[string]string{"state": "stopped"},
					As:   testserver.TourBearer(tour.PersonToken),
				}
			},
			Missing: []testserver.TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.GoingRunNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/limit-set", Status: http.StatusOK,
			Setup: asAlice(nil),
		},
		{
			Method: http.MethodGet, Pattern: "/schema", Status: http.StatusOK,
			Setup: asAlice(nil),
		},
		{
			Method: http.MethodPost, Pattern: "/deploys", Status: http.StatusCreated,
			Setup: func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{Body: map[string]any{
					"repo": "acme/widgets", "program": "tour-" + uuid.NewString()[:8], "commit": apitest.TourDeployCommit,
				}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/deploys", Status: http.StatusOK,
			Setup: asAlice(url.Values{"repo": {"acme/widgets"}, "limit": {"5"}}),
		},
		{
			Method: http.MethodGet, Pattern: "/users", Status: http.StatusOK,
			Setup: asAlice(url.Values{"limit": {"5"}}),
		},
		{
			Method: http.MethodGet, Pattern: "/dashboard-builds", Status: http.StatusOK,
			Setup: asAlice(nil),
		},
		{
			Method: http.MethodGet, Pattern: "/request-keys/{key}/received", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				key := apitest.ReceivingRequestKey(t, tour.Set, "tour-")
				return testserver.TourRequest{Path: map[string]string{"key": key}, As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/markdown-round-trips", Status: http.StatusOK,
			Setup: func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{Body: map[string]any{"markdown": "1. one\n1. two\n"}, As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/markdown-round-trips", Name: "a file", Status: http.StatusOK,
			Setup: func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{Body: map[string]any{"file": []byte("1. one\n1. two\n")}, As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/markdown-file-round-trips", Status: http.StatusOK,
			Setup: func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{Body: map[string]any{"file": []byte("1. one\n1. two\n")}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/ci-verification", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := tour.Issue(t)
				project, _, _ := strings.Cut(issue.Key, "-")
				testserver.SetDefaultRepository(t, tour.Handler, project, "acme/widgets")
				return testserver.TourRequest{Query: url.Values{
					"issue": {issue.Key}, "owner": {"acme"}, "repo": {"widgets"}, "number": {"17"},
					"sha": {"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
				}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/ci-reconcile-passes", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				apitest.EndedCIPass(t, tour.Database, uuid.NewString(), time.Minute, "complete")
				return testserver.TourRequest{Query: url.Values{"limit": {"5"}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/covered-repositories", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				apitest.SeedExec(t, tour.Database, "a merged head of the tour", `
					insert into pull_request_heads (repo, number, head_sha, state)
					values ('acme/toured', 1, '0123456789abcdef0123456789abcdef01234567', 'merged')
					on conflict do nothing
				`)
				caller := testserver.NewBrokerCaller(t)
				token := "a-tour-token-for-a-service-" + uuid.NewString()
				tour.BrokerSays(token, apitest.PersonlessAccountToken(caller.Jkt))
				return testserver.TourRequest{Query: url.Values{"limit": {"5"}}, As: testserver.TourCaller{Token: token, Broker: caller}}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/access/projects/{key}/repositories", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{
					Path: map[string]string{"key": tour.Project(t)},
					As:   testserver.TourBearer(tour.ServiceTokens.MintAs(t, apitest.ProjectRepositoryReader)),
				}
			},
			Missing: []testserver.TourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/exclusion-roster", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				apitest.CreateTestProject(t, tour.Handler, apitest.TourExclusionProject)
				caller := testserver.NewBrokerCaller(t)
				token := "a-tour-roster-token-" + uuid.NewString()
				answer := apitest.ReadOnlyToken(caller.Jkt)
				answer.Service, answer.Session = apitest.TourExclusionService, apitest.TourExclusionService
				tour.BrokerSays(token, answer)
				return testserver.TourRequest{Path: map[string]string{"key": apitest.TourExclusionProject}, As: testserver.TourCaller{Token: token, Broker: caller}}
			},
			Missing: []testserver.TourMissing{{Param: "key", Value: "NOROSTER", Code: apicode.ProjectNotFound}},
		},
	}
}
