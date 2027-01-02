//go:build testhooks

package testserver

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
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	apisearch "github.com/sjawhar/envoy/internal/dispatch/api/search"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func init() { addTourSteps("misc", miscTourSteps) }

func miscTourSteps() []TourStep {
	alice := TourPerson("alice")
	asAlice := func(query url.Values) func(*testing.T, *RouteTour) TourRequest {
		return func(*testing.T, *RouteTour) TourRequest { return TourRequest{Query: query, As: alice} }
	}
	window := func() (string, string) {
		return apitest.DriveClock(-time.Hour, time.RFC3339), apitest.DriveClock(time.Minute, time.RFC3339)
	}
	referencedBy := func(surface string, page url.Values) func(*testing.T, *RouteTour) TourRequest {
		return func(t *testing.T, tour *RouteTour) TourRequest {
			query := url.Values{
				"to": {"dispatch://" + tour.Issue(t).Key}, "surface": {surface},
				"kind": {"mentions,attached_to"}, "node_kind": {"artifact,block"},
			}
			maps.Copy(query, page)
			return TourRequest{Query: query, As: alice}
		}
	}
	return []TourStep{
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
			Setup: func(*testing.T, *RouteTour) TourRequest {
				from, to := window()
				return TourRequest{
					Path:  map[string]string{"session_id": apitest.TourRecipient},
					Query: url.Values{"from": {from}, "to": {to}, "max_chars": {"1000"}, "limit": {"10"}},
					As:    alice,
				}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/agents/{session_id}/stream/history", Status: http.StatusOK, Unowned: true,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				tour.Set(t, sidebyside.State{History: &sidebyside.History{Session: apitest.PlannerSessionID, Before: "probe", Frame: json.RawMessage(apitest.AgentHistoryEmptyPage)}})
				return TourRequest{
					Path: map[string]string{"session_id": apitest.PlannerSessionID}, Query: url.Values{"before": {"probe"}}, As: alice,
				}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/agents/{session_id}/unsubscribe-requests", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				caller := NewBrokerCaller(t)
				token := "unsub-tour-get-" + uuid.NewString()
				answer := apitest.LiveNamedToken(caller.Jkt)
				answer.Session = "ses-unsub-tour-" + uuid.NewString()[:8]
				tour.BrokerSays(token, answer)
				user := model.Actor{Kind: "user", ID: "alice"}
				SeedUnsubscribeEvent(t, tour.Database, core.IssueOwnerForTest(issue.Key), "subscription.removed", user, model.SubscriptionRemovedEventPayload{
					SessionID: answer.Session, By: user, Topics: []string{contracts.LegacyDispatchIssueSubject(issue.Key, ">")},
				}, time.Time{})
				return TourRequest{
					Path: map[string]string{"session_id": answer.Session},
					As:   TourCaller{Token: token, Broker: caller},
				}
			},
		},
		{
			Method: http.MethodPut, Pattern: "/agents/{session_id}/unsubscribe-requests/{event_id}/report", Status: http.StatusNoContent,
			Missing: []TourMissing{{Param: "event_id", Value: "dispatch-999999999", Code: apicode.UnsubscribeRequestNotFound}},
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				caller := NewBrokerCaller(t)
				token := "unsub-tour-put-" + uuid.NewString()
				answer := apitest.LiveNamedToken(caller.Jkt)
				answer.Session = "ses-unsub-report-" + uuid.NewString()[:8]
				tour.BrokerSays(token, answer)
				user := model.Actor{Kind: "user", ID: "alice"}
				req := SeedUnsubscribeEvent(t, tour.Database, core.IssueOwnerForTest(issue.Key), "subscription.removed", user, model.SubscriptionRemovedEventPayload{
					SessionID: answer.Session, By: user, Topics: []string{contracts.LegacyDispatchIssueSubject(issue.Key, ">")},
				}, time.Time{})
				return TourRequest{
					Path: map[string]string{"session_id": answer.Session, "event_id": events.EnvelopeEventID(req.ID)},
					As:   TourCaller{Token: token, Broker: caller},
				}
			},
		},
		{
			Method: http.MethodPatch, Pattern: "/agents/{session_id}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				session := "ses-held-tour-" + uuid.NewString()[:8]
				return TourRequest{
					Path: map[string]string{"session_id": session},
					Body: map[string]any{"held_messages": map[string]any{"count": 2, "reason": model.HeldRecordUnsaved}},
					As:   PeopleSession(t, tour, tour.Issue(t), session),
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
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				spec := "dispatch://" + tour.Issue(t).Key + "/spec"
				return TourRequest{Query: url.Values{"from": {spec}, "to": {spec}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/reference-targets", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := "dispatch://" + tour.Issue(t).Key
				return TourRequest{Query: url.Values{"ref": {issue, "dispatch://NOPE-1"}}, As: alice}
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
			Setup: func(*testing.T, *RouteTour) TourRequest { return TourRequest{} },
		},
		{
			Method: http.MethodGet, Pattern: "/openapi", Status: http.StatusOK,
			Setup: func(*testing.T, *RouteTour) TourRequest { return TourRequest{} },
		},
		{
			Method: http.MethodGet, Pattern: "/openapi", Internal: true, Status: http.StatusOK,
			Setup: func(*testing.T, *RouteTour) TourRequest { return TourRequest{} },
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
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				from, to := window()
				return TourRequest{Query: url.Values{
					"q": {"toured issue"}, "project": {tour.Project(t), tour.Project(t)}, "from": {from}, "to": {to},
				}, As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/search-records/{id}/opened-hits", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				search, hit := tour.searchRecord(t)
				return TourRequest{
					Path: map[string]string{"id": search},
					Body: map[string]any{"kind": hit.Kind, "id": hit.ID, "rank": 1},
					As:   alice,
				}
			},
			Missing: []TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.SearchRecordNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/search-records", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				tour.searchRecord(t)
				from, to := window()
				return TourRequest{Query: url.Values{"from": {from}, "to": {to}, "real_callers": {"true"}, "limit": {"10"}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/search-records", Name: "the newest page below a position", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				tour.searchRecord(t)
				before := apitest.DriveClock(time.Minute, time.RFC3339Nano) + "," + uuid.NewString()
				from, to := window()
				return TourRequest{Query: url.Values{"from": {from}, "to": {to}, "before": {before}, "source": {"/api/v2/search-results"}, "limit": {"2"}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/nodes", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				tour.Comment(t, tour.Issue(t))
				return TourRequest{Query: url.Values{"person": {"alice"}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/search-coverage", Status: http.StatusOK,
			Setup: asAlice(nil),
		},
		{
			Method: http.MethodGet, Pattern: "/legion/admission-blocks", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				project := tour.Project(t)
				apitest.NameLegionDaemon(t, tour.Handler, project, "http://legion-tour.example:13370")
				apitest.SeedLegionObservation(t, tour.Database, project, legion.AdmissionKey, legion.FieldAdmission, `{"cap":2}`,
					time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC))
				return TourRequest{As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/delivery-rank", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				first, second := tour.Project(t), tour.Project(t)
				lower := apitest.SeedLegionIssue(t, tour.Database, first, 1, "Issue lower on the board", "b", nil, "")
				higher := apitest.SeedLegionIssue(t, tour.Database, second, 1, "Issue higher on the board", "a", nil, "")
				return TourRequest{Body: issues.DeliveryRankOrderRequestForTest{Issues: []string{lower, higher}}, As: alice}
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
			Setup: func(*testing.T, *RouteTour) TourRequest {
				return TourRequest{Body: map[string]any{"words": "Which way does the tour go?"}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/going-requests/{id}/stream", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Path: map[string]string{"id": tour.goingRequest(t)}, As: alice}
			},
			Missing: []TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.GoingRequestNotFound}},
		},
		{
			Method: http.MethodPut, Pattern: "/going-requests/{id}/cancellation", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Path: map[string]string{"id": tour.goingRequest(t)}, Body: map[string]string{"reason": "stopped"}, As: alice}
			},
			Missing: []TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.GoingRequestNotFound}},
		},
		{
			Method: http.MethodPost, Pattern: "/going-runs", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				if read := tour.Send(t, tour.RequireMounted(t, http.MethodGet, "/me"), TourRequest{As: TourBearer(tour.PersonToken)}, ""); read.Code != http.StatusOK {
					t.Fatalf("read /me with the person's token: %d %s", read.Code, read.Body.String())
				}
				return TourRequest{Body: map[string]string{"words": "Which way does the tour go?"}, As: TourBearer(tour.PersonToken)}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/going-runs/{id}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Path: map[string]string{"id": tour.goingRun(t)}, As: TourBearer(tour.PersonToken)}
			},
			Missing: []TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.GoingRunNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/going-runs/{id}/plan", Status: http.StatusNotFound,
			Name: "the owner's run has no plan",
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				request := TourRequest{Path: map[string]string{"id": tour.goingRun(t)}, As: TourBearer(tour.PersonToken)}
				request.Body = map[string]string{"state": "stopped"}
				stop := tour.Send(t, tour.RequireMounted(t, http.MethodPut, "/going-runs/{id}/state"), request, "")
				if stop.Code != http.StatusOK {
					t.Fatalf("end tour run: status=%d body=%s", stop.Code, stop.Body)
				}
				request.Body = nil
				return request
			},
			Missing: []TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.GoingRunNotFound}},
		},
		{
			Method: http.MethodPut, Pattern: "/going-runs/{id}/plan-review", Status: http.StatusOK,
			SetupIsolated: CommandTourRun(false),
			Missing:       []TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.GoingRunNotFound}},
		},
		{
			Method: http.MethodPut, Pattern: "/going-runs/{id}/reversal", Status: http.StatusOK,
			SetupIsolated: CommandTourRun(true),
			Missing:       []TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.GoingRunNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/going-runs/{id}/events", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				request := TourRequest{Path: map[string]string{"id": tour.goingRun(t)}, As: TourBearer(tour.PersonToken)}
				request.Body = map[string]string{"state": "stopped"}
				stop := tour.Send(t, tour.RequireMounted(t, http.MethodPut, "/going-runs/{id}/state"), request, "")
				if stop.Code != http.StatusOK {
					t.Fatalf("end tour run: status=%d body=%s", stop.Code, stop.Body)
				}
				request.Body = nil
				return request
			},
			Missing: []TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.GoingRunNotFound}},
		},
		{
			Method: http.MethodPut, Pattern: "/going-runs/{id}/state", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{
					Path: map[string]string{"id": tour.goingRun(t)},
					Body: map[string]string{"state": "stopped"},
					As:   TourBearer(tour.PersonToken),
				}
			},
			Missing: []TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.GoingRunNotFound}},
		},
		{
			Method: http.MethodPost, Pattern: "/assistant-runs", Status: http.StatusCreated,
			Setup: func(*testing.T, *RouteTour) TourRequest {
				return TourRequest{Body: map[string]any{"kind": "question", "words": "Which way does the tour go?"}, As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/assistant-runs", Name: "a run", Status: http.StatusCreated,
			Setup: func(_ *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Body: map[string]any{"kind": "run", "words": "Which way does the tour go?"}, As: TourBearer(tour.PersonToken)}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/assistant-runs/{id}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Path: map[string]string{"id": tour.goingRequest(t)}, As: alice}
			},
			Missing: []TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.GoingRunNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/assistant-runs/{id}", Name: "a run", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Path: map[string]string{"id": tour.goingRun(t)}, As: TourBearer(tour.PersonToken)}
			},
			Missing: []TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.GoingRunNotFound}},
		},
		{
			Method: http.MethodPatch, Pattern: "/assistant-runs/{id}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Path: map[string]string{"id": tour.goingRequest(t)}, Body: map[string]string{"state": "withdrawn", "reason": "superseded"}, As: alice}
			},
			Missing: []TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.GoingRunNotFound}},
		},
		{
			Method: http.MethodPatch, Pattern: "/assistant-runs/{id}", Name: "a run", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Path: map[string]string{"id": tour.goingRun(t)}, Body: map[string]string{"state": "stopped"}, As: TourBearer(tour.PersonToken)}
			},
			Missing: []TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.GoingRunNotFound}},
		},
		{
			Method: http.MethodPut, Pattern: "/assistant-runs/{id}/plan-review", Status: http.StatusOK,
			SetupIsolated: CommandTourRun(false),
			Missing:       []TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.GoingRunNotFound}},
		},
		{
			Method: http.MethodPut, Pattern: "/assistant-runs/{id}/reversal", Status: http.StatusOK,
			SetupIsolated:     CommandTourRun(true),
			RefusesUndeclared: true, UndeclaredCode: apicode.InvalidInput,
			Missing: []TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.GoingRunNotFound}},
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
			Setup: func(*testing.T, *RouteTour) TourRequest {
				return TourRequest{Body: map[string]any{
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
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				key := apitest.ReceivingRequestKey(t, tour.Set, "tour-")
				return TourRequest{Path: map[string]string{"key": key}, As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/markdown-round-trips", Status: http.StatusOK,
			Setup: func(*testing.T, *RouteTour) TourRequest {
				return TourRequest{Body: map[string]any{"markdown": "1. one\n1. two\n"}, As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/markdown-round-trips", Name: "a file", Status: http.StatusOK,
			Setup: func(*testing.T, *RouteTour) TourRequest {
				return TourRequest{Body: map[string]any{"file": []byte("1. one\n1. two\n")}, As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/markdown-file-round-trips", Status: http.StatusOK,
			Setup: func(*testing.T, *RouteTour) TourRequest {
				return TourRequest{Body: map[string]any{"file": []byte("1. one\n1. two\n")}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/ci-verification", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				project, _, _ := strings.Cut(issue.Key, "-")
				SetDefaultRepository(t, tour.Handler, project, "acme/widgets")
				return TourRequest{Query: url.Values{
					"issue": {issue.Key}, "owner": {"acme"}, "repo": {"widgets"}, "number": {"17"},
					"sha": {"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
				}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/ci-reconcile-passes", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				apitest.EndedCIPass(t, tour.Database, uuid.NewString(), time.Minute, "complete")
				return TourRequest{Query: url.Values{"limit": {"5"}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/covered-repositories", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				apitest.SeedExec(t, tour.Database, "a merged head of the tour", `
					insert into pull_request_heads (repo, number, head_sha, state)
					values ('acme/toured', 1, '0123456789abcdef0123456789abcdef01234567', 'merged')
					on conflict do nothing
				`)
				caller := NewBrokerCaller(t)
				token := "a-tour-token-for-a-service-" + uuid.NewString()
				tour.BrokerSays(token, apitest.PersonlessAccountToken(caller.Jkt))
				return TourRequest{Query: url.Values{"limit": {"5"}}, As: TourCaller{Token: token, Broker: caller}}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/access/projects/{key}/repositories", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{
					Path: map[string]string{"key": tour.Project(t)},
					As:   TourBearer(tour.ServiceTokens.MintAs(t, apitest.ProjectRepositoryReader)),
				}
			},
			Missing: []TourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/exclusion-roster", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				apitest.CreateTestProject(t, tour.Handler, apitest.TourExclusionProject)
				caller := NewBrokerCaller(t)
				token := "a-tour-roster-token-" + uuid.NewString()
				answer := apitest.ReadOnlyToken(caller.Jkt)
				answer.Service, answer.Session = apitest.TourExclusionService, apitest.TourExclusionService
				tour.BrokerSays(token, answer)
				return TourRequest{Path: map[string]string{"key": apitest.TourExclusionProject}, As: TourCaller{Token: token, Broker: caller}}
			},
			Missing: []TourMissing{{Param: "key", Value: "NOROSTER", Code: apicode.ProjectNotFound}},
		},
	}
}

func (tour *RouteTour) goingRequest(t *testing.T) string {
	t.Helper()
	return tour.GoingRequestOf(t, TourPerson("alice"))
}

func (tour *RouteTour) GoingRequestOf(t *testing.T, asker TourCaller) string {
	t.Helper()
	created := tour.Send(t, tour.RequireMounted(t, http.MethodPost, "/going-requests"), TourRequest{
		Body: map[string]any{"words": "Where does the tour end?"}, As: asker,
	}, "")
	if created.Code != http.StatusCreated {
		t.Fatalf("ask a question: %d %s", created.Code, created.Body.String())
	}
	AwaitBackgroundWrites(t, tour.Served)
	return apitest.DecodeBody[going.GoingRequestForTest](t, created).ID
}

func (tour *RouteTour) goingRun(t *testing.T) string {
	t.Helper()
	created := tour.Send(t, tour.RequireMounted(t, http.MethodPost, "/going-runs"), TourRequest{
		Body: map[string]string{"words": "Where does the tour end?"},
		As:   TourBearer(tour.PersonToken),
	}, "")
	if created.Code != http.StatusCreated {
		t.Fatalf("create tour run: %d %s", created.Code, created.Body.String())
	}
	return apitest.DecodeBody[struct{ ID string }](t, created).ID
}

func CommandTourRun(ended bool) func(*testing.T, RegisterServer) (*RouteTour, TourRequest) {
	return func(t *testing.T, register RegisterServer) (*RouteTour, TourRequest) {
		t.Helper()
		w := NewCookieCommandWitnessOn(t, TestServerOptions{Store: storetest.Open(t), TestHooks: true, Register: register})
		issue := CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original tour title")
		path, client := w.Propose(t, "Rename the issue on the tour", apitest.E4Rename(t, issue, "Approved tour title"))
		plan := w.ReadPlan(t, path)
		ticked := true
		request := TourRequest{
			Path: map[string]string{"id": plan.Run},
			As:   TourCaller{Cookie: w.AliceCookie},
			Body: going.GoingReviewInputForTest{Decision: "approve", Plan: plan.Number, Version: plan.Version,
				Rows: []goingplan.Tick{{Row: 0, Tick: &ticked}}},
		}
		if ended {
			approved := w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true})
			apitest.RequireCommandStatus(t, "approve the tour's plan before reversal", approved, http.StatusOK)
			apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
			request.Body = nil
		}
		return &RouteTour{Handler: w.Handler, Database: w.Db, Served: w.Server, Routes: tourRouteIndex(w.Server)}, request
	}
}

func (tour *RouteTour) searchRecord(t *testing.T) (string, displaymodel.SearchResult) {
	t.Helper()
	issue := tour.Issue(t)
	response := apitest.DispatchRequest(t, tour.Handler, http.MethodGet, "/api/v2/search-results?q="+issue.Key, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("search for the issue %s: %d %s", issue.Key, response.Code, response.Body.String())
	}
	answer := apitest.DecodeBody[apisearch.SearchResultsV2ForTest](t, response)
	if answer.SearchID == "" || len(answer.Items) == 0 || answer.Items[0].ID != issue.Key {
		t.Fatalf("the search for the issue %s answered search_id %q and %d hits, want an id and the issue first: %.500s", issue.Key, answer.SearchID, len(answer.Items), response.Body.String())
	}
	AwaitBackgroundWrites(t, tour.Served)
	return answer.SearchID, answer.Items[0]
}
