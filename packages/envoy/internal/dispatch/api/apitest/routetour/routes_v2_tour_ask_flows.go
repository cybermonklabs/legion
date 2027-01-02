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
)

func init() { addTourSteps("ask-flows", askFlowTourSteps) }

func askFlowTourSteps() []testserver.TourStep {
	alice := testserver.TourPerson("alice")
	artifactMissing := []testserver.TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.ArtifactNotFound}}
	askMissing := []testserver.TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.AskNotFound}}
	issueMissing := []testserver.TourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}}
	edit := func(name string, before func(*testing.T, *testserver.RouteTour, apitest.TourIssue), op map[string]any) testserver.TourStep {
		return testserver.TourStep{
			Method: http.MethodPost, Pattern: "/artifacts/{id}/edits", Name: name, Status: http.StatusOK, Missing: artifactMissing,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := tour.Issue(t)
				before(t, tour, issue)
				return testserver.TourRequest{Path: map[string]string{"id": issue.Document}, Body: tour.EditBody(t, issue, op), As: alice}
			},
		}
	}
	status := func(name, status string, before func(*testing.T, *testserver.RouteTour, apitest.TourIssue)) testserver.TourStep {
		return testserver.TourStep{
			Method: http.MethodPatch, Pattern: "/issues/{key}", Name: name, Status: http.StatusOK, Missing: issueMissing,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := tour.Issue(t)
				before(t, tour, issue)
				return testserver.TourRequest{Path: map[string]string{"key": issue.Key}, Body: map[string]any{"status": status}, As: alice}
			},
		}
	}
	written := func(t *testing.T, tour *testserver.RouteTour, issue apitest.TourIssue) { tour.QuestionBlock(t, issue) }
	decided := func(t *testing.T, tour *testserver.RouteTour, issue apitest.TourIssue) {
		tour.Answer(t, tour.QuestionBlock(t, issue), "Left.")
		testserver.AwaitSettled(t, tour.Database, issue.Document)
	}
	insert := map[string]any{"op": "insert", "after": "end", "markdown": apitest.TourQuestionBlock}
	remove := map[string]any{"op": "delete", "block": "tour-way"}
	openAsks := func(t *testing.T, tour *testserver.RouteTour, issue apitest.TourIssue) {
		tour.Ask(t, issue)
		tour.QuestionBlock(t, issue)
		tour.ApprovalRequest(t, issue)
	}
	steps := []testserver.TourStep{
		edit("a question block written", func(*testing.T, *testserver.RouteTour, apitest.TourIssue) {}, insert),
		edit("a question block reworded", written, map[string]any{"op": "replace", "find": "Which way does the block go?", "with": "Which way does the block go now?"}),
		edit("an answered question block taken out", decided, remove),
		edit("an answered question block put back", func(t *testing.T, tour *testserver.RouteTour, issue apitest.TourIssue) {
			decided(t, tour, issue)
			tour.Edit(t, issue, remove)
		}, insert),
		{
			Method: http.MethodPut, Pattern: "/asks/{id}/state", Name: "the answer of a question block", Status: http.StatusOK, Missing: askMissing,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{Path: map[string]string{"id": tour.QuestionBlock(t, tour.Issue(t))}, Body: map[string]any{
					"state": "answered", "selected": []string{"Left"}, "text": "West it is.", "expected_edited_at": nil,
				}, As: alice}
			},
		},
		{
			Method: http.MethodPut, Pattern: "/asks/{id}/state", Name: "the change of an answer", Status: http.StatusOK, Missing: askMissing,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				asked := tour.Ask(t, tour.Issue(t))
				tour.Answer(t, asked, "Left.")
				first := apitest.OutsideRead[struct {
					Answer struct {
						At string `json:"at"`
					} `json:"answer"`
				}](t, tour.Handler, "/api/v2/asks/"+asked).Answer.At
				return testserver.TourRequest{Path: map[string]string{"id": asked}, Body: map[string]any{
					"state": "answered", "text": "Right.", "expected_edited_at": nil, "expected_answer_at": first,
				}, As: alice}
			},
		},
		status("closed with an open question, block and approval request", "done", openAsks),
		status("reopened with what its close withdrew", "todo", func(t *testing.T, tour *testserver.RouteTour, issue apitest.TourIssue) {
			openAsks(t, tour, issue)
			apitest.OutsidePerson("alice").Must(t, tour.Handler, http.MethodPatch, "/api/v2/issues/"+issue.Key, map[string]any{"status": "done"}, http.StatusOK)
			testserver.AwaitSettled(t, tour.Database, issue.Document)
		}),
		{
			Method: http.MethodPost, Pattern: "/artifacts/{id}/reviews", Name: "the answer of an open request", Status: http.StatusCreated, Missing: artifactMissing,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := tour.Issue(t)
				tour.ApprovalRequest(t, issue)
				return testserver.TourRequest{Path: map[string]string{"id": issue.Document}, Body: map[string]any{"state": "approved"}, As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/artifacts/{id}/approval-requests", Name: "a hand-back", Status: http.StatusCreated, Missing: artifactMissing,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := tour.Issue(t)
				tour.ApprovalRequest(t, issue)
				tour.Edit(t, issue, map[string]any{"op": "insert", "after": "end", "markdown": "A later line."})
				return testserver.TourRequest{Path: map[string]string{"id": issue.Document}, Body: map[string]any{"summary": "The spec with its later line."}, As: alice}
			},
		},
	}
	limited := func(name string, as func(t *testing.T, tour *testserver.RouteTour, public string) testserver.TourCaller) testserver.TourStep {
		return testserver.TourStep{
			Method: http.MethodGet, Pattern: "/asks", Name: name, Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				hidden, seen := tour.Issue(t), tour.Issue(t)
				openAsks(t, tour, hidden)
				openAsks(t, tour, seen)
				private, _, _ := strings.Cut(hidden.Key, "-")
				public, _, _ := strings.Cut(seen.Key, "-")
				testserver.MadePrivateUntilHeld(t, tour, private)
				return testserver.TourRequest{Query: url.Values{"state": {"all"}, "sort": {"-created_at"}}, As: as(t, tour, public)}
			},
		}
	}
	steps = append(steps,
		limited("read by a person who does not see a private project", func(*testing.T, *testserver.RouteTour, string) testserver.TourCaller {
			return testserver.TourPerson("bob")
		}),
		limited("read by a token that does not name a private project", func(t *testing.T, tour *testserver.RouteTour, public string) testserver.TourCaller {
			caller, token := testserver.NewBrokerCaller(t), "a-tour-token-of-one-public-project-"+uuid.NewString()
			answer := apitest.LiveNamedToken(caller.Jkt)
			answer.Projects = []string{public}
			tour.BrokerSays(token, answer)
			return testserver.TourCaller{Token: token, Broker: caller}
		}),
	)
	answered := func(t *testing.T, tour *testserver.RouteTour) string {
		asked := tour.Ask(t, tour.Issue(t))
		tour.Answer(t, asked, "Left.")
		return asked
	}
	refused := func(method, pattern, name string, status int, missing []testserver.TourMissing, setup func(t *testing.T, tour *testserver.RouteTour) (id string, body map[string]any)) testserver.TourStep {
		return testserver.TourStep{
			Method: method, Pattern: pattern, Name: name, Status: status, Missing: missing,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				id, body := setup(t, tour)
				return testserver.TourRequest{Path: map[string]string{missing[0].Param: id}, Body: body, As: alice}
			},
		}
	}
	return append(steps,
		refused(http.MethodPut, "/asks/{id}/state", "the second answer of an answered ask", http.StatusConflict, askMissing, func(t *testing.T, tour *testserver.RouteTour) (string, map[string]any) {
			return answered(t, tour), map[string]any{"state": "answered", "text": "Right.", "expected_edited_at": nil}
		}),
		refused(http.MethodPatch, "/asks/{id}", "the reword of an answered ask", http.StatusConflict, askMissing, func(t *testing.T, tour *testserver.RouteTour) (string, map[string]any) {
			return answered(t, tour), map[string]any{"question": "Which way did it go?"}
		}),
		refused(http.MethodPost, "/issues/{key}/asks", "on a closed issue", http.StatusConflict, issueMissing, func(t *testing.T, tour *testserver.RouteTour) (string, map[string]any) {
			issue := tour.Issue(t)
			apitest.OutsidePerson("alice").Must(t, tour.Handler, http.MethodPatch, "/api/v2/issues/"+issue.Key, map[string]any{"status": "done"}, http.StatusOK)
			return issue.Key, map[string]any{"question": "Does a closed issue take asks?"}
		}),
		refused(http.MethodPost, "/issues/{key}/asks", "with two equal labels", http.StatusBadRequest, issueMissing, func(t *testing.T, tour *testserver.RouteTour) (string, map[string]any) {
			return tour.Issue(t).Key, map[string]any{"question": "Which?", "options": []map[string]string{{"label": "Yes"}, {"label": " Yes "}}}
		}),
		refused(http.MethodPost, "/artifacts/{id}/approval-requests", "another summary while the human has the request", http.StatusConflict, artifactMissing,
			func(t *testing.T, tour *testserver.RouteTour) (string, map[string]any) {
				issue := tour.Issue(t)
				tour.ApprovalRequest(t, issue)
				return issue.Document, map[string]any{"summary": "Another summary."}
			}),
		refused(http.MethodPost, "/artifacts/{id}/edits", "a question block with an option of no label", http.StatusBadRequest, artifactMissing,
			func(t *testing.T, tour *testserver.RouteTour) (string, map[string]any) {
				return tour.Issue(t).Document, apitest.OutsideInsert(apitest.OutsideAskBlock("tour-broken", "Which?\n\n- Ship: Now.\n- : No label."))
			}),
		refused(http.MethodPost, "/artifacts/{id}/edits", "an open question block taken out", http.StatusBadRequest, artifactMissing,
			func(t *testing.T, tour *testserver.RouteTour) (string, map[string]any) {
				issue := tour.Issue(t)
				written(t, tour, issue)
				return issue.Document, tour.EditBody(t, issue, remove)
			}),
	)
}
