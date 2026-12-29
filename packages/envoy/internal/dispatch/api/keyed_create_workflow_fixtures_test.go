//go:build testhooks

package api

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func workflowCreateProofFixtures() []createProofFixture {
	fixtures := []createProofFixture{
		{
			Route:   "PUT /api/v2/issues/{key}/steps/{id}",
			Variant: "full-identity-step-create",
			Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
				return tour, stepWriteOf(tour.issue(t), uuid.NewString(), tourStepStart())
			},
			Status:          http.StatusOK,
			Primary:         []string{"workflow_nodes"},
			Source:          "routes_v2_tour_steps_test.go: tourStepStart; stepWriteOf; routeTour.writeStep; workflowstore.PutStep",
			NaturalIdentity: "workflow_nodes (kind = step, id = the supplied run UUID); PutStep sets only facts the node does not hold and does not create a second run for that UUID",
		},
		{
			Route:   "PUT /api/v2/issues/{key}/steps/{id}/experiment",
			Variant: "full-identity-experiment-step-create",
			Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
				body := tourStepStart()
				maps.Copy(body, tourExperiment())
				return tour, stepWriteOf(tour.issue(t), uuid.NewString(), body)
			},
			Change: func(t *testing.T, request tourRequest) tourRequest {
				t.Helper()
				body := maps.Clone(request.Body.(map[string]any))
				body["variant"] = "a"
				request.Body = body
				return request
			},
			Status:          http.StatusOK,
			Primary:         []string{"workflow_nodes"},
			Source:          "routes_v2_tour_steps_test.go: tourStepStart; tourExperiment; stepWriteOf; steps.go: putIssueStepExperimentFrom; workflowstore.PutStep",
			NaturalIdentity: "workflow_nodes (kind = step, id = the supplied run UUID); the complete identity creates the run rather than updating a seeded run",
		},
		{
			Route:   "PUT /api/v2/issues/{key}/steps/{id}/rating",
			Variant: "full-identity-rated-retro-create",
			Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
				body := tourRetroStart()
				maps.Copy(body, tourRating())
				return tour, stepWriteOf(tour.issue(t), uuid.NewString(), body)
			},
			Status:          http.StatusOK,
			Primary:         []string{"workflow_nodes"},
			Source:          "routes_v2_tour_steps_test.go: tourRetroStart; tourRating; stepWriteOf; steps.go: putIssueStepRatingFrom; workflowstore.PutStep",
			NaturalIdentity: "workflow_nodes (kind = step, id = the supplied retro run UUID); the run's kind attribute is retro and its complete identity creates a new node",
		},
		{
			Route:   "PUT /api/v2/issues/{key}/steps/{id}/commit-set",
			Variant: "full-identity-commit-step-create",
			Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
				body := tourStepStart()
				delete(body, "started_at")
				maps.Copy(body, tourCommits())
				return tour, stepWriteOf(tour.issue(t), uuid.NewString(), body)
			},
			Status:          http.StatusOK,
			Primary:         []string{"workflow_nodes"},
			Source:          "routes_v2_tour_steps_test.go: tourStepStart; tourCommits; stepWriteOf; steps.go: stepCommitsInput; putIssueStepCommits; workflowstore.PutStep",
			NaturalIdentity: "workflow_nodes (kind = step, id = the supplied run UUID); the commit-set route accepts identity fields, not started_at, and creates the run before its separate start write",
		},
	}
	for _, endpoint := range []struct {
		route string
		state bool
	}{
		{route: "POST /api/v1/asks/{id}/answer"},
		{route: "PUT /api/v2/asks/{id}/state", state: true},
	} {
		for _, answer := range []struct {
			variant  string
			selected string
			text     string
		}{
			{variant: "approval-approved", selected: "Approve"},
			{variant: "approval-changes-requested", selected: "Request changes", text: "Name the rollback path."},
		} {
			for _, verification := range []bool{false, true} {
				variant := answer.variant + "-spec"
				if verification {
					variant += "-and-verification"
				}
				var covered []model.AskApprovalDocument
				var issueKey string
				fixtures = append(fixtures, createProofFixture{
					Route:   endpoint.route,
					Variant: variant,
					Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
						issue := tour.issue(t)
						issueKey = issue.Key
						covered = []model.AskApprovalDocument{{ArtifactID: issue.Document, Version: tour.latestVersion(t, issue.Document)}}
						if verification {
							document := tour.issueDocument(t, issue.Key, "verification.md", "# Verification\n\nOne.\n")
							covered = append(covered, model.AskApprovalDocument{ArtifactID: document.ID, Version: tour.latestVersion(t, document.ID)})
						}
						opened := dispatchRequest(t, tour.handler, http.MethodPost,
							"/api/v1/artifacts/"+issue.Document+"/approval-requests", map[string]any{
								"summary": "The tour asks for the spec's approval.", "include_verification": verification,
							}, "alice")
						if opened.Code != http.StatusCreated {
							t.Fatalf("open approval request: %d %s", opened.Code, opened.Body.String())
						}
						approval := decodeBody[approvalRequestResponse](t, opened)
						if approval.Ask == nil || approval.Ask.ID == "" {
							t.Fatalf("approval request names no ask: %s", opened.Body.String())
						}
						body := map[string]any{
							"selected": []string{answer.selected}, "expected_edited_at": approval.Ask.EditedAt,
						}
						if answer.text != "" {
							body["text"] = answer.text
						}
						if endpoint.state {
							body["state"] = "answered"
						}
						return tour, tourRequest{
							Path: map[string]string{"id": approval.Ask.ID}, Body: body, As: tourPerson("alice"),
						}
					},
					Before: func(t *testing.T, tour *routeTour, request tourRequest) func(*testing.T, *httptest.ResponseRecorder, []createProofRow, []createProofEvent) {
						ask, err := createProofEventServer(t, tour).loadAsk(t.Context(), tour.database.Pool, request.Path["id"])
						if err != nil {
							t.Fatal(err)
						}
						if ask.IssueKey == nil || *ask.IssueKey != issueKey || ask.Approval == nil || len(ask.Approval.Documents) != len(covered) {
							t.Fatalf("approval fixture lost its setup owner or covered documents: %+v", ask)
						}
						for index, document := range covered {
							stored := ask.Approval.Documents[index]
							if stored.ArtifactID != document.ArtifactID || stored.Version != document.Version {
								t.Fatalf("approval document %d differs from setup: %+v want %+v", index, stored, document)
							}
						}
						return createProofApprovalEffects(t, request, issueKey, slices.Clone(covered), answer.selected)
					},
					Status:          http.StatusOK,
					Primary:         []string{"artifact_reviews"},
					AckRowFields:    []string{"ask_id"},
					Source:          "routes_v2_tour_documents_test.go: documentsTourSteps approval-request setup; routeTour.issueDocument; approval_versions_test.go: TestApprovalRequestFollowsDocumentVersions; approval_verification_test.go: TestApprovalRequestWithTheVerificationDocumentReviewsBoth; reviews.go: reviewFromAnswer; queueApprovalReviews",
					NaturalIdentity: "one answer of the open approval ask creates a person review per covered document version; replacing an approval answer is refused with ASK_APPROVAL_REVIEW",
				})
			}
		}
	}
	for _, endpoint := range []struct {
		route string
		state bool
	}{
		{route: "POST /api/v1/comments/{id}/accept"},
		{route: "PUT /api/v2/comments/{id}/state", state: true},
	} {
		for _, kind := range []string{"replace", "insert", "delete"} {
			fixtures = append(fixtures, createProofFixture{
				Route:   endpoint.route,
				Variant: "anchored-" + kind + "-suggestion-accepted",
				Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
					var id string
					if kind == "replace" {
						id = tour.suggestion(t, tour.issue(t), true)
					} else {
						tour = newRouteTour(t)
						service, ok := documentServiceOf(tour.served.deps.Docs)
						if !ok {
							t.Fatalf("browser suggestion setup needs a document service, got %T", tour.served.deps.Docs)
						}
						issue := tour.issue(t)
						writeBrowserMark(t, tour.database, service, issue.Document, docs.MarkSpec{
							Kind: docs.MarkSuggestion, ID: "m-browser",
							Attrs: browserSuggestionAttrs("m-browser", "user:alice", kind),
						}, "A passage")
						replacement := "A passage"
						if kind == "delete" {
							replacement = ""
						}
						comment := createThreadComment(t, tour.handler, issue.Key, map[string]any{
							"body":       "Decide this browser suggestion.",
							"anchor":     map[string]any{"artifact": "spec", "mark_id": "m-browser"},
							"suggestion": map[string]string{"replace_with": replacement},
						}, "alice")
						awaitSettled(t, tour.database, issue.Document)
						id = comment.ID
					}
					body := map[string]any{}
					if endpoint.state {
						body["state"] = "accepted"
					}
					return tour, tourRequest{Path: map[string]string{"id": id}, Body: body, As: tourPerson("alice")}
				},
				Status:          http.StatusOK,
				Primary:         []string{"doc_updates", "artifact_versions"},
				AckRowFields:    []string{"accepted_from"},
				Source:          "routes_v2_tour_threads_test.go: threadsTourSteps accepted; routeTour.suggestion; routes_v2_tour_fixtures_test.go: newRouteTour; anchors_test.go: writeBrowserMark; browserSuggestionAttrs; comment_delete_suggestion_kind_test.go: TestASuggestionStoresTheKindOfItsMarkAndNoAnswerCarriesIt; TestADecidedSuggestionKeepsTheKindOfItsMarkAndNoAnswerCarriesIt; comment_actions.go: commentActionAs; Docs.AcceptSuggestion; Docs.NamedVersion",
				NaturalIdentity: "an anchored suggestion can be accepted once; its document update and named artifact version carry the existing comment identity in artifact_versions.accepted_from; the comment reread retains lost from the kept answer",
			})
		}
	}
	fixtures = append(fixtures,
		createProofFixture{
			Route:   "PUT /api/v2/going-runs/{id}/plan-review",
			Variant: "approve-decision-step",
			Setup: func(t *testing.T, _ *routeTour) (*routeTour, tourRequest) {
				return commandTourRun(false)(t)
			},
			Before:          createProofBeforePlanReview,
			Status:          http.StatusOK,
			Primary:         []string{"going_run_steps"},
			AckRowFields:    []string{"run_id"},
			Source:          "routes_v2_tour_misc_test.go: commandTourRun(false); testCommandSignInReplays; going_plan_review.go: keepGoingReviewOn; goingrun.RecordPlanReview",
			NaturalIdentity: "one waiting plan review appends a person decision step in going_run_steps under (run_id, step) and moves the plan out of waiting so a later review is refused GOING_PLAN_CHANGED",
		},
		createProofFixture{
			Route:   "PUT /api/v2/going-runs/{id}/plan-review",
			Variant: "reject-decision-step",
			Setup: func(t *testing.T, _ *routeTour) (*routeTour, tourRequest) {
				tour, request := commandTourRun(false)(t)
				review := request.Body.(goingReviewInput)
				review.Decision = "reject"
				review.Rows = nil
				request.Body = review
				return tour, request
			},
			Before:          createProofBeforePlanReview,
			Status:          http.StatusOK,
			Primary:         []string{"going_run_steps"},
			AckRowFields:    []string{"run_id"},
			Source:          "routes_v2_tour_misc_test.go: commandTourRun(false); going_command_review_controls_test.go: TestCommandRejectionDoesNotReleaseRows; going_plan_review.go: keepGoingReviewOn; goingrun.RecordPlanReview",
			NaturalIdentity: "one waiting plan rejection appends a person decision step in going_run_steps under (run_id, step) and ends the run as stopped",
		},
		createProofFixture{
			Route:   "PUT /api/v2/going-runs/{id}/reversal",
			Variant: "reject-landed-suggestion-document-update",
			Setup: func(t *testing.T, _ *routeTour) (*routeTour, tourRequest) {
				fixture := newCommandDocument(t)
				plan := fixture.approveDocument(t, commandDocumentWords, fixture.suggestChange(t), 0)
				return &routeTour{handler: fixture.alice, database: fixture.db, served: fixture.server}, tourRequest{
					Path: map[string]string{"id": plan.Run},
				}
			},
			Before:          createProofBeforeReversal,
			Status:          http.StatusOK,
			Primary:         []string{"doc_updates"},
			Source:          "going_command_document_test.go: newCommandDocument; commandDocumentFixture.approveDocument; TestKeyedReversalChecksTheArtifactOfItsHeldSuggestion; going_plan_undo.go: authorizeGoingReversalKey; requireAbsentReversalBody; comment_actions.go: commentActionAs reject",
			NaturalIdentity: "reversal records one successful suggestion-rejection receipt on the existing going_plan_landings row, document updates and exactly one suggestion.rejected event; supplied-body 400 preserves the key and the next authorized absent-body replay",
		},
	)
	return fixtures
}
