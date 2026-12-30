//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func init() { addTourSteps("workflow-asks", comparedAlone(workflowAskTourSteps)) }

// workflowAskTourSteps meet an ask where the task engine reads it: on the page of an issue's workflow,
// in the readiness of a task that waits on the spec's approval, and in a close that keeps a record of
// its request.
func workflowAskTourSteps() []TourStep {
	alice := TourPerson("alice")
	line := func(text string) map[string]any {
		return map[string]any{"op": "insert", "after": "end", "markdown": text}
	}
	// The daemon is handed on, since a second one of its project has the same token under another key, which
	// the server refuses while it holds the broker's answer on the first.
	gated := func(t *testing.T, tour *RouteTour) (apitest.TourIssue, TourCaller) {
		t.Helper()
		issue := tour.Issue(t)
		project := core.LegionProjectOfForTest(issue.Key)
		rig := TaskWorkflowRig{RouteTour: tour, Issue: issue, Daemon: OutageByItsDaemon(t, tour, project, nil).As}
		rig.SetPlan(t, map[string]any{"id": "take", "role": "implementer"})
		apitest.PublishGatedSteps(t, tour.Handler, project, []string{model.GatedStepSpec})
		return issue, rig.Daemon
	}
	openAsks := func(t *testing.T, tour *RouteTour, issue apitest.TourIssue) string {
		t.Helper()
		ask := tour.Ask(t, issue)
		tour.questionBlock(t, issue)
		tour.ApprovalRequest(t, issue)
		return ask
	}
	reply := func(t *testing.T, tour *RouteTour, issue apitest.TourIssue, ask string) {
		t.Helper()
		apitest.OutsidePerson("alice").Must(t, tour.Handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
			map[string]any{"ask_id": ask, "body": "Which of the two is it?"}, http.StatusCreated)
	}
	architectOf := func(t *testing.T, tour *RouteTour, issue apitest.TourIssue) (string, TourCaller) {
		t.Helper()
		session := "session-" + uuid.NewString()
		return session, PeopleSession(t, tour, issue, session)
	}
	page := func(name string, header http.Header) TourStep {
		return TourStep{
			Method: http.MethodGet, Pattern: "/issues/{key}/workflow", Name: name, Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue, daemon := gated(t, tour)
				session, architect := architectOf(t, tour, issue)
				PublishPeopleArchitect(t, tour, issue.Key, session, daemon)
				people := PeopleReviewFixture{Tour: tour, Issue: issue, Architect: architect, Daemon: daemon, Person: alice, Path: "/api/v2/issues/" + issue.Key}
				people.Wait(t)
				answered, _ := people.Wait(t)
				people.Answer(t, answered, people.Person, "The release branch.", nil)
				reply(t, tour, issue, openAsks(t, tour, issue))
				tour.Edit(t, issue, line("A line that the approval request does not name."))
				return TourRequest{Path: map[string]string{"key": issue.Key}, Header: header, As: alice}
			},
		}
	}
	approval := func(name string, before func(*testing.T, *RouteTour, apitest.TourIssue)) TourStep {
		return TourStep{
			Method: http.MethodPost, Pattern: "/artifacts/{id}/approval-requests", Name: name, Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue, _ := gated(t, tour)
				before(t, tour, issue)
				return TourRequest{Path: map[string]string{"id": issue.Document}, Body: map[string]any{"summary": "The spec as it stands now."}, As: alice}
			},
		}
	}
	// A joint request names the spec and its Verification document, which its answer lists. The Setup of a
	// step sends the same request to /api/v1 too, for another issue brought to the same place.
	jointly := map[string]any{"include_verification": true}
	asked := func(t *testing.T, tour *RouteTour, version, document string, body map[string]any, status int) {
		t.Helper()
		apitest.OutsidePerson("alice").Must(t, tour.Handler, http.MethodPost, apitest.ApprovalRequestsAt(version, document), body, status)
	}
	approved := func(t *testing.T, tour *RouteTour, document string) {
		t.Helper()
		apitest.OutsidePerson("alice").Must(t, tour.Handler, http.MethodPost, "/api/v2/artifacts/"+document+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated)
	}
	joint := func(name string, status int, before func(t *testing.T, tour *RouteTour, issue apitest.TourIssue, verification string)) TourStep {
		return TourStep{
			Method: http.MethodPost, Pattern: "/artifacts/{id}/approval-requests", Name: name, Status: status,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				placed := func() string {
					issue := tour.Issue(t)
					before(t, tour, issue, tour.IssueDocument(t, issue.Key, "verification.md", "# Verification\n\nThe tour ends where it began.\n").ID)
					return issue.Document
				}
				asked(t, tour, "v1", placed(), jointly, status)
				return TourRequest{Path: map[string]string{"id": placed()}, Body: jointly, As: alice}
			},
		}
	}
	later := func(t *testing.T, tour *RouteTour, document string) {
		t.Helper()
		tour.Edit(t, apitest.TourIssue{Document: document}, line("A line after the request."))
	}
	closeOf := func(t *testing.T, tour *RouteTour, issue apitest.TourIssue, as TourCaller, extra map[string]any) TourRequest {
		t.Helper()
		AwaitSettled(t, tour.Database, issue.Document)
		AwaitBackgroundWrites(t, tour.Served)
		body := map[string]any{"request_id": uuid.NewString(), "expected_revision": apitest.ReadMarkedIssueState(t, tour.Database, issue.Key).LastSeq}
		for name, value := range extra {
			body[name] = value
		}
		return TourRequest{Path: map[string]string{"key": issue.Key}, Body: body, As: as}
	}
	verifiedClose := func(name string, status int, before func(*testing.T, *RouteTour, apitest.TourIssue)) TourStep {
		return TourStep{
			Method: http.MethodPost, Pattern: "/issues/{key}/close", Name: name, Status: status,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				before(t, tour, issue)
				apitest.SeedExec(t, tour.Database, "the default branch of the toured repository",
					`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
					values ($1, 'main', 'base', '{}', now()) on conflict (repo) do nothing`, apitest.TourCloseRepo)
				apitest.WriteKnownMergeOnBase(t, tour.Database, apitest.TourCloseRepo, 1000+int(tour.Keys.Add(1)), apitest.HeadCommit, issue.Key, "main", apitest.MergeCommit)
				return closeOf(t, tour, issue, alice, nil)
			},
		}
	}
	return []TourStep{
		page("with asks open, answered, replied to and moved on from", nil),
		page("with asks and their display trees", http.Header{"Dispatch-Trees": {"1"}}),
		approval("for a spec that a task waits on", func(*testing.T, *RouteTour, apitest.TourIssue) {}),
		approval("renewed for a newer version of a spec that a task waits on", func(t *testing.T, tour *RouteTour, issue apitest.TourIssue) {
			apitest.ApproveAdviceDocument(t, tour.Handler, issue.Document)
			tour.Edit(t, issue, line("A second deliverable."))
			reply(t, tour, issue, tour.ApprovalRequest(t, issue))
			tour.Edit(t, issue, line("The second deliverable is the report."))
		}),
		joint("first, for a spec and its Verification document", http.StatusCreated, func(*testing.T, *RouteTour, apitest.TourIssue, string) {}),
		joint("adding the Verification document to an open request that a person replied to", http.StatusCreated, func(t *testing.T, tour *RouteTour, issue apitest.TourIssue, _ string) {
			reply(t, tour, issue, tour.ApprovalRequest(t, issue))
		}),
		joint("for two documents, renewed after the spec changed", http.StatusCreated, func(t *testing.T, tour *RouteTour, issue apitest.TourIssue, _ string) {
			asked(t, tour, "v2", issue.Document, jointly, http.StatusCreated)
			later(t, tour, issue.Document)
		}),
		joint("for two documents, renewed after the Verification document changed", http.StatusCreated, func(t *testing.T, tour *RouteTour, issue apitest.TourIssue, verification string) {
			asked(t, tour, "v2", issue.Document, jointly, http.StatusCreated)
			later(t, tour, verification)
		}),
		joint("for two documents, repeated unchanged over an approved spec and a revised Verification document", http.StatusOK,
			func(t *testing.T, tour *RouteTour, issue apitest.TourIssue, verification string) {
				approved(t, tour, issue.Document)
				approved(t, tour, verification)
				later(t, tour, verification)
				asked(t, tour, "v2", issue.Document, jointly, http.StatusCreated)
			}),
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/workflow/waits/{id}", Name: "on an ask that no row holds", Status: http.StatusNotFound,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				session, architect := architectOf(t, tour, issue)
				PeopleReviewFixtureFor(t, tour, issue, session, architect)
				return TourRequest{Path: map[string]string{"key": issue.Key, "id": uuid.NewString()},
					Body: map[string]any{"ask_id": uuid.NewString(), "ask_revision": 1}, As: architect}
			},
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/workflow/waits/{id}", Name: "on an open ask", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				session, architect := architectOf(t, tour, issue)
				ask := PeopleReviewFixtureFor(t, tour, issue, session, architect).Open(t)
				return TourRequest{Path: map[string]string{"key": issue.Key, "id": uuid.NewString()},
					Body: map[string]any{"ask_id": ask.ID, "ask_revision": PeopleAskEvent(t, tour, issue.Key, ask.ID, "ask.opened").Seq}, As: architect}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/close", Name: "with open asks", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				openAsks(t, tour, issue)
				return TourRequest{Path: map[string]string{"key": issue.Key}, As: alice}
			},
		},
		verifiedClose("with open asks", http.StatusConflict, func(t *testing.T, tour *RouteTour, issue apitest.TourIssue) { openAsks(t, tour, issue) }),
		verifiedClose("with an answered ask", http.StatusOK, func(t *testing.T, tour *RouteTour, issue apitest.TourIssue) {
			tour.Answer(t, tour.Ask(t, issue), "By the west.")
		}),
		{
			Method: http.MethodPost, Pattern: "/issues/{key}/close", Name: "by the parent's architect, with open asks", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				// A session manages a child's close as the architect of a parent that Legion works on.
				parent := tour.Issue(t)
				apitest.OutsidePerson("alice").Must(t, tour.Handler, http.MethodPatch, "/api/v1/issues/"+parent.Key, map[string]any{"labels": []string{"legion"}}, http.StatusOK)
				child := apitest.DecodeBody[apitest.TourIssue](t, apitest.OutsidePerson("alice").Must(t, tour.Handler, http.MethodPost, "/api/v1/issues", map[string]any{
					"project": tour.ProjectOf(t, parent), "parent": parent.Key, "title": "A child that its parent cancels", "spec": "# Spec\n\nWork that is no longer wanted.",
				}, http.StatusCreated))
				AwaitSettled(t, tour.Database, child.Document)
				openAsks(t, tour, child)
				session, architect := architectOf(t, tour, parent)
				PublishPeopleArchitect(t, tour, parent.Key, session, OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(parent.Key), nil).As)
				return closeOf(t, tour, child, architect, map[string]any{"reason": "The parent no longer wants this work."})
			},
		},
	}
}
