//go:build testhooks

package testserver

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func init() { addTourSteps("ask-flows", askFlowTourSteps) }

func askFlowTourSteps() []TourStep {
	alice := TourPerson("alice")
	artifactMissing := []TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.ArtifactNotFound}}
	askMissing := []TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.AskNotFound}}
	issueMissing := []TourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}}
	edit := func(name string, before func(*testing.T, *RouteTour, apitest.TourIssue), op map[string]any) TourStep {
		return TourStep{
			Method: http.MethodPost, Pattern: "/artifacts/{id}/edits", Name: name, Status: http.StatusOK, Missing: artifactMissing,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				before(t, tour, issue)
				return TourRequest{Path: map[string]string{"id": issue.Document}, Body: tour.EditBody(t, issue, op), As: alice}
			},
		}
	}
	status := func(name, status string, before func(*testing.T, *RouteTour, apitest.TourIssue)) TourStep {
		return TourStep{
			Method: http.MethodPatch, Pattern: "/issues/{key}", Name: name, Status: http.StatusOK, Missing: issueMissing,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				before(t, tour, issue)
				return TourRequest{Path: map[string]string{"key": issue.Key}, Body: map[string]any{"status": status}, As: alice}
			},
		}
	}
	written := func(t *testing.T, tour *RouteTour, issue apitest.TourIssue) { tour.QuestionBlock(t, issue) }
	decided := func(t *testing.T, tour *RouteTour, issue apitest.TourIssue) {
		tour.Answer(t, tour.QuestionBlock(t, issue), "Left.")
		AwaitSettled(t, tour.Database, issue.Document)
	}
	insert := map[string]any{"op": "insert", "after": "end", "markdown": apitest.TourQuestionBlock}
	remove := map[string]any{"op": "delete", "block": "tour-way"}
	openAsks := func(t *testing.T, tour *RouteTour, issue apitest.TourIssue) {
		tour.Ask(t, issue)
		tour.QuestionBlock(t, issue)
		tour.ApprovalRequest(t, issue)
	}
	steps := []TourStep{
		edit("a question block written", func(*testing.T, *RouteTour, apitest.TourIssue) {}, insert),
		edit("a question block reworded", written, map[string]any{"op": "replace", "find": "Which way does the block go?", "with": "Which way does the block go now?"}),
		edit("an answered question block taken out", decided, remove),
		edit("an answered question block put back", func(t *testing.T, tour *RouteTour, issue apitest.TourIssue) {
			decided(t, tour, issue)
			tour.Edit(t, issue, remove)
		}, insert),
		{
			Method: http.MethodPut, Pattern: "/asks/{id}/state", Name: "the answer of a question block", Status: http.StatusOK, Missing: askMissing,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Path: map[string]string{"id": tour.QuestionBlock(t, tour.Issue(t))}, Body: map[string]any{
					"state": "answered", "selected": []string{"Left"}, "text": "West it is.", "expected_edited_at": nil,
				}, As: alice}
			},
		},
		{
			Method: http.MethodPut, Pattern: "/asks/{id}/state", Name: "the change of an answer", Status: http.StatusOK, Missing: askMissing,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				asked := tour.Ask(t, tour.Issue(t))
				tour.Answer(t, asked, "Left.")
				first := apitest.OutsideRead[struct {
					Answer struct {
						At string `json:"at"`
					} `json:"answer"`
				}](t, tour.Handler, "/api/v2/asks/"+asked).Answer.At
				return TourRequest{Path: map[string]string{"id": asked}, Body: map[string]any{
					"state": "answered", "text": "Right.", "expected_edited_at": nil, "expected_answer_at": first,
				}, As: alice}
			},
		},
		status("closed with an open question, block and approval request", "done", openAsks),
		status("reopened with what its close withdrew", "todo", func(t *testing.T, tour *RouteTour, issue apitest.TourIssue) {
			openAsks(t, tour, issue)
			apitest.OutsidePerson("alice").Must(t, tour.Handler, http.MethodPatch, "/api/v2/issues/"+issue.Key, map[string]any{"status": "done"}, http.StatusOK)
			AwaitSettled(t, tour.Database, issue.Document)
		}),
		{
			Method: http.MethodPost, Pattern: "/artifacts/{id}/reviews", Name: "the answer of an open request", Status: http.StatusCreated, Missing: artifactMissing,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				tour.ApprovalRequest(t, issue)
				return TourRequest{Path: map[string]string{"id": issue.Document}, Body: map[string]any{"state": "approved"}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/events/{id}", Status: http.StatusOK,
			Missing: []TourMissing{{Param: "id", Value: "9223372036854775807", Code: apicode.NotFound}},
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				ask := tour.approvalRequest(t, issue)
				if ask.OpenedEventID <= 0 {
					t.Fatalf("approval ask %s has no opening event ID", ask.ID)
				}
				SettleServed(t, tour.Served)
				project, _, _ := strings.Cut(issue.Key, "-")
				return TourRequest{
					Path:  map[string]string{"id": strconv.FormatInt(ask.OpenedEventID, 10)},
					Query: url.Values{"assignee": {"me"}, "kind": {"approval"}, "project": {project}},
					As:    alice,
				}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/asks/{id}/approval-review-corrections",
			Status: http.StatusCreated, Missing: askMissing,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				fixture := closedApprovalForIssue(t, tour.Handler, issue.Key, issue.Document, false)
				return TourRequest{Path: map[string]string{"id": fixture.Ask.ID}, Body: fixture.Body, As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/artifacts/{id}/approval-requests", Name: "a hand-back", Status: http.StatusCreated, Missing: artifactMissing,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				tour.ApprovalRequest(t, issue)
				tour.Edit(t, issue, map[string]any{"op": "insert", "after": "end", "markdown": "A later line."})
				return TourRequest{Path: map[string]string{"id": issue.Document}, Body: map[string]any{"summary": "The spec with its later line."}, As: alice}
			},
		},
	}
	limited := func(name string, as func(t *testing.T, tour *RouteTour, public string) TourCaller) TourStep {
		return TourStep{
			Method: http.MethodGet, Pattern: "/asks", Name: name, Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				hidden, seen := tour.Issue(t), tour.Issue(t)
				openAsks(t, tour, hidden)
				openAsks(t, tour, seen)
				private, _, _ := strings.Cut(hidden.Key, "-")
				public, _, _ := strings.Cut(seen.Key, "-")
				MadePrivateUntilHeld(t, tour, private)
				return TourRequest{Query: url.Values{"state": {"all"}, "sort": {"-created_at"}}, As: as(t, tour, public)}
			},
		}
	}
	steps = append(steps,
		limited("read by a person who does not see a private project", func(*testing.T, *RouteTour, string) TourCaller { return TourPerson("bob") }),
		limited("read by a token that does not name a private project", func(t *testing.T, tour *RouteTour, public string) TourCaller {
			caller, token := NewBrokerCaller(t), "a-tour-token-of-one-public-project-"+uuid.NewString()
			answer := apitest.LiveNamedToken(caller.Jkt)
			answer.Projects = []string{public}
			tour.BrokerSays(token, answer)
			return TourCaller{Token: token, Broker: caller}
		}),
	)
	answered := func(t *testing.T, tour *RouteTour) string {
		asked := tour.Ask(t, tour.Issue(t))
		tour.Answer(t, asked, "Left.")
		return asked
	}
	refused := func(method, pattern, name string, status int, missing []TourMissing, setup func(t *testing.T, tour *RouteTour) (id string, body map[string]any)) TourStep {
		return TourStep{
			Method: method, Pattern: pattern, Name: name, Status: status, Missing: missing,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				id, body := setup(t, tour)
				return TourRequest{Path: map[string]string{missing[0].Param: id}, Body: body, As: alice}
			},
		}
	}
	return append(steps,
		refused(http.MethodPut, "/asks/{id}/state", "the second answer of an answered ask", http.StatusConflict, askMissing, func(t *testing.T, tour *RouteTour) (string, map[string]any) {
			return answered(t, tour), map[string]any{"state": "answered", "text": "Right.", "expected_edited_at": nil}
		}),
		refused(http.MethodPatch, "/asks/{id}", "the reword of an answered ask", http.StatusConflict, askMissing, func(t *testing.T, tour *RouteTour) (string, map[string]any) {
			return answered(t, tour), map[string]any{"question": "Which way did it go?"}
		}),
		refused(http.MethodPost, "/issues/{key}/asks", "on a closed issue", http.StatusConflict, issueMissing, func(t *testing.T, tour *RouteTour) (string, map[string]any) {
			issue := tour.Issue(t)
			apitest.OutsidePerson("alice").Must(t, tour.Handler, http.MethodPatch, "/api/v2/issues/"+issue.Key, map[string]any{"status": "done"}, http.StatusOK)
			return issue.Key, map[string]any{"question": "Does a closed issue take asks?"}
		}),
		refused(http.MethodPost, "/issues/{key}/asks", "with two equal labels", http.StatusBadRequest, issueMissing, func(t *testing.T, tour *RouteTour) (string, map[string]any) {
			return tour.Issue(t).Key, map[string]any{"question": "Which?", "options": []map[string]string{{"label": "Yes"}, {"label": " Yes "}}}
		}),
		refused(http.MethodPost, "/artifacts/{id}/approval-requests", "another summary while the human has the request", http.StatusConflict, artifactMissing,
			func(t *testing.T, tour *RouteTour) (string, map[string]any) {
				issue := tour.Issue(t)
				tour.ApprovalRequest(t, issue)
				return issue.Document, map[string]any{"summary": "Another summary."}
			}),
		refused(http.MethodPost, "/artifacts/{id}/edits", "a question block with an option of no label", http.StatusBadRequest, artifactMissing,
			func(t *testing.T, tour *RouteTour) (string, map[string]any) {
				return tour.Issue(t).Document, apitest.OutsideInsert(apitest.OutsideAskBlock("tour-broken", "Which?\n\n- Ship: Now.\n- : No label."))
			}),
		refused(http.MethodPost, "/artifacts/{id}/edits", "an open question block taken out", http.StatusBadRequest, artifactMissing,
			func(t *testing.T, tour *RouteTour) (string, map[string]any) {
				issue := tour.Issue(t)
				written(t, tour, issue)
				return issue.Document, tour.EditBody(t, issue, remove)
			}),
	)
}

func (tour *RouteTour) Edit(t *testing.T, issue apitest.TourIssue, op map[string]any) {
	t.Helper()
	apitest.OutsidePerson("alice").Must(t, tour.Handler, http.MethodPost, "/api/v2/artifacts/"+issue.Document+"/edits",
		tour.EditBody(t, issue, op), http.StatusOK)
	AwaitSettled(t, tour.Database, issue.Document)
}

func (tour *RouteTour) EditBody(t *testing.T, issue apitest.TourIssue, op map[string]any) map[string]any {
	t.Helper()
	body := map[string]any{"ops": []map[string]any{op}}
	if op["op"] == "delete" {
		body["precondition"] = map[string]any{"document": apitest.ReadDocumentPrecondition(t, tour.Handler, issue.Document).Token}
	}
	return body
}

func (tour *RouteTour) Answer(t *testing.T, ask, text string) {
	t.Helper()
	apitest.OutsidePerson("alice").Must(t, tour.Handler, http.MethodPut, "/api/v2/asks/"+ask+"/state",
		map[string]any{"state": "answered", "text": text, "expected_edited_at": nil}, http.StatusOK)
}

func (tour *RouteTour) QuestionBlock(t *testing.T, issue apitest.TourIssue) string {
	t.Helper()
	tour.Edit(t, issue, map[string]any{"op": "insert", "after": "end", "markdown": apitest.TourQuestionBlock})
	id, _, _ := strings.Cut(strings.TrimPrefix(apitest.TourQuestionBlock, ":::ask{#"), "}")
	return apitest.OutsideAskOfBlock(t, apitest.OutsideAsksOf(t, tour.Handler, issue.Key, "all"), id).ID
}

func (tour *RouteTour) ApprovalRequest(t *testing.T, issue apitest.TourIssue) string {
	t.Helper()
	return tour.approvalRequest(t, issue).ID
}

func (tour *RouteTour) approvalRequest(t *testing.T, issue apitest.TourIssue) *apitest.OutsideAsk {
	t.Helper()
	answer := apitest.DecodeBody[apitest.OutsideApprovalAnswer](t, apitest.OutsideSession(apitest.TourSession).Must(t, tour.Handler, http.MethodPost,
		apitest.ApprovalRequestsAt("v2", issue.Document), map[string]any{"summary": "The tour's spec as it stands."}, http.StatusCreated))
	if answer.Ask == nil {
		t.Fatalf("the approval request for %s returned no ask", issue.Document)
	}
	return answer.Ask
}
