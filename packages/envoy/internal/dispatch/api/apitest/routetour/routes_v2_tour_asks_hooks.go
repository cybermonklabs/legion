//go:build testhooks

package routetour

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

func init() { addTourSteps("asks", asksTourSteps) }

func asksTourSteps() []testserver.TourStep {
	alice := testserver.TourPerson("alice")
	askMissing := []testserver.TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.AskNotFound}}
	issueMissing := []testserver.TourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}}
	onAsk := func(query url.Values, body any) func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
		return func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
			return testserver.TourRequest{Path: map[string]string{"id": tour.Ask(t, tour.Issue(t))}, Query: query, Body: body, As: alice}
		}
	}
	follower := func(session func(*testing.T, *testserver.RouteTour) string) func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
		return func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
			return testserver.TourRequest{Path: map[string]string{"id": tour.Ask(t, tour.Issue(t)), "session_id": session(t, tour)}, As: alice}
		}
	}
	state := func(name string, body map[string]any) testserver.TourStep {
		return testserver.TourStep{
			Method: http.MethodPut, Pattern: "/asks/{id}/state", Name: name, Status: http.StatusOK,
			Setup: onAsk(nil, body), Missing: askMissing,
		}
	}
	dryRun := func(pattern string, path func(*testing.T, *testserver.RouteTour) map[string]string, missing []testserver.TourMissing) testserver.TourStep {
		return testserver.TourStep{
			Method: http.MethodPost, Pattern: pattern, Name: "dry run", Status: http.StatusOK, NeverKept: true,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{Path: path(t, tour), Query: url.Values{"dry_run": {"true"}}, As: testserver.TourBearer("agent-token"), Body: map[string]any{
					"comparison": uuid.NewString(), "question": "Does the tour compare questions?",
					"actor": map[string]any{"kind": "session", "id": apitest.TourSession},
				}}
			},
			Missing: missing,
		}
	}
	decision := func(name string, body map[string]any) testserver.TourStep {
		return testserver.TourStep{
			Method: http.MethodPut, Pattern: "/asks/{id}/state", Name: name, Status: http.StatusOK, Missing: askMissing,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				t.Helper()
				requested := apitest.SessionRequest(t, tour.Handler, http.MethodPost, "/api/v2/artifacts/"+tour.Issue(t).Document+"/approval-requests",
					map[string]any{"summary": "The tour's spec, to decide on.", "actor": map[string]any{"kind": "session", "id": apitest.TourSession}})
				if requested.Code != http.StatusCreated {
					t.Fatalf("request the spec's approval: %d %s", requested.Code, requested.Body.String())
				}
				ask := apitest.DecodeBody[struct {
					Ask struct {
						ID string `json:"id"`
					} `json:"ask"`
				}](t, requested).Ask.ID
				return testserver.TourRequest{Path: map[string]string{"id": ask}, Body: body, As: alice}
			},
		}
	}
	return []testserver.TourStep{
		dryRun("/issues/{key}/asks", func(t *testing.T, tour *testserver.RouteTour) map[string]string {
			return map[string]string{"key": tour.Issue(t).Key}
		}, issueMissing),
		dryRun("/artifacts/{id}/asks", func(t *testing.T, tour *testserver.RouteTour) map[string]string {
			return map[string]string{"id": tour.Document(t)}
		}, []testserver.TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.ArtifactNotFound}}),
		{
			Method: http.MethodGet, Pattern: "/asks", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				tour.Ask(t, tour.Issue(t))
				return testserver.TourRequest{As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/asks", Name: "waiting on me, with the thread and the mark", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := tour.Issue(t)
				tour.Ask(t, issue)
				project, _, _ := strings.Cut(issue.Key, "-")
				return testserver.TourRequest{Query: url.Values{
					"waiting_on": {"me"}, "include": {"thread,mark"}, "state": {"all"},
					"project": {project}, "sort": {"-created_at"},
				}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/asks", Name: "a source's question map", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{Query: url.Values{"source": {"artifact:" + tour.Issue(t).Document}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/asks/{id}", Status: http.StatusOK,
			Setup: onAsk(nil, nil), Missing: askMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/asks/{id}", Name: "with the thread and the mark", Status: http.StatusOK,
			Setup: onAsk(url.Values{"include": {"thread,mark"}}, nil), Missing: askMissing,
		},
		{
			Method: http.MethodPatch, Pattern: "/asks/{id}", Name: "a reword", Status: http.StatusOK,
			Setup: onAsk(nil, map[string]any{"question": "Which way does the tour go now?", "urgency": "high"}), Missing: askMissing,
		},
		{
			Method: http.MethodPatch, Pattern: "/asks/{id}", Name: "a hand-on", Status: http.StatusOK,
			Setup: onAsk(nil, map[string]any{"asked_of": "alice"}), Missing: askMissing,
		},
		{
			Method: http.MethodDelete, Pattern: "/asks/{id}/followers/{session_id}", Status: http.StatusNoContent,
			Setup:   follower(func(*testing.T, *testserver.RouteTour) string { return apitest.TourSession }),
			Missing: askMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/asks/{id}/followers/{session_id}", Status: http.StatusOK,
			Setup:   follower(func(*testing.T, *testserver.RouteTour) string { return "session-tour-follower-" + uuid.NewString()[:8] }),
			Missing: askMissing,
		},
		state("answered", map[string]any{"state": "answered", "text": "Yes.", "expected_edited_at": nil}),
		state("resolved", map[string]any{"state": "resolved", "reason": "Settled on the issue."}),
		state("retracted", map[string]any{"state": "retracted", "reason": "Asked in the wrong place."}),
		state("declined", map[string]any{"state": "declined", "reason": "Decide it yourself."}),
		decision("the approval of a request", map[string]any{"state": "answered", "selected": []string{docs.ApprovalOptionApprove}, "expected_edited_at": nil}),
		decision("the return of a request", map[string]any{
			"state": "answered", "selected": []string{docs.ApprovalOptionRequestChanges}, "text": "Say which way.", "expected_edited_at": nil,
		}),
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/asks", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := tour.Issue(t)
				tour.Ask(t, issue)
				return testserver.TourRequest{Path: map[string]string{"key": issue.Key}, As: alice}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/asks", Name: "the open ones, with the thread and the mark", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := tour.Issue(t)
				tour.Ask(t, issue)
				return testserver.TourRequest{
					Path: map[string]string{"key": issue.Key}, Query: url.Values{"state": {"open"}, "include": {"thread,mark"}}, As: alice,
				}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/ask-threads", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := tour.Issue(t)
				tour.Ask(t, issue)
				return testserver.TourRequest{Path: map[string]string{"key": issue.Key}, As: alice}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/ask-threads", Name: "one author's open ones in a window, with the thread", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := tour.Issue(t)
				tour.Ask(t, issue)
				return testserver.TourRequest{Path: map[string]string{"key": issue.Key}, Query: url.Values{
					"state": {"open"}, "include": {"thread"}, "author": {apitest.TourSession},
					"after": {"2025-01-01T00:00:00.000000Z," + uuid.NewString()}, "before": {"2999-01-01T00:00:00.000000Z," + uuid.NewString()},
				}, As: alice}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/issues/{key}/asks", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{
					Path: map[string]string{"key": tour.Issue(t).Key},
					Body: map[string]any{"question": "Does the tour open asks?", "options": []map[string]any{{"label": "Yes"}, {"label": "No"}}},
					As:   alice,
				}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/me/asks/waiting-count", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				tour.Ask(t, tour.Issue(t))
				return testserver.TourRequest{As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/asks/waiting-count", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := tour.Issue(t)
				tour.Ask(t, issue)
				project, _, _ := strings.Cut(issue.Key, "-")
				return testserver.TourRequest{Path: map[string]string{"key": project}, As: alice}
			},
			Missing: []testserver.TourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/me/asks/by-session", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				tour.Ask(t, tour.Issue(t))
				return testserver.TourRequest{As: alice}
			},
		},
	}
}
