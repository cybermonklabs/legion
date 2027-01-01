package api

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/asks/{id}/approval-review-corrections", Caller: core.CallerRule{Kind: core.CallerPersonApproveForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI, Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathAskForAPI,
		HidesRow: func(id string) error { return askroutes.NoAsk(id) },
		IDs:      &core.IDRoute{Kind: "ask", NotFound: apicode.AskNotFound},
		Description: "Correct an answered approval request as the person who gave its current answer. " +
			"Token callers must name their worker session in actor. Browser callers may omit actor. " +
			"Give its expected_answer_at and expected_edited_at, using null for a request that was never edited. " +
			"Name every document exactly once with its artifact_id, settled version and the ID of its current review in expected_review_id. " +
			"Every current review must belong to this approval request. " +
			"Send state approved or changes_requested. A request for changes needs a reason. " +
			"A moved answer, edited request, changed document set, superseding review, newer version or stored edit after settlement returns 409. " +
			"A full write queue returns 429 EDIT_QUEUE_FULL and Retry-After. It saves nothing. " +
			"Approval applies The Spec's form checks. Returns 201 with the replacement answer and every new review, written in one transaction.",
		Handler: (&server{Server: s}).correctClosedApproval, Resource: "approval-review-corrections", Kind: core.KindCollectionForAPI, Key: "{id}",
		Body: core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: approvalReviewCorrectionInput{}},
		Shape: core.RouteShape{Status: http.StatusCreated, Response: approvalReviewCorrectionResponse{},
			Refusals: []core.RouteAnswer{
				{Status: http.StatusConflict, Body: core.SpecFormError{}},
				{Status: http.StatusTooManyRequests, Body: core.ErrorBody{}},
			}},
		Refusals: core.DocumentRefusals(core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, core.AskMissingRefusal, core.IssueClosedRefusal, core.DocumentDeletedRefusal,
			core.ActingSessionMismatchRefusal, core.ValuePastBoundRefusal, core.ReasonMissingRefusal, documentkit.SpecFormBrokenRefusal,
			apicode.Refusal{Condition: apicode.ReviewInvalid, Code: apicode.InvalidReview},
			apicode.Refusal{Condition: apicode.PersonPodDecision, Code: apicode.PersonPodToken},
			apicode.Refusal{Condition: apicode.AnswerInvalid, Code: apicode.InvalidAnswer},
			apicode.Refusal{Condition: apicode.RevisionMissing, Code: apicode.AskRevisionRequired},
			apicode.Refusal{Condition: apicode.AnswerMoved, Code: apicode.AskAnswerChanged},
			apicode.Refusal{Condition: apicode.QuestionEditedSinceRead, Code: apicode.AskEdited},
			apicode.Refusal{Condition: apicode.NotTheAnswerer, Code: apicode.NotAnswerer},
			apicode.Refusal{Condition: apicode.AskResolvedBefore, Code: apicode.AskResolved},
			apicode.Refusal{Condition: apicode.ApprovalAnsweredBefore, Code: apicode.AskApprovalReview},
			apicode.Refusal{Condition: apicode.ReviewedVersionMoved, Code: apicode.ReviewVersionMoved},
		),
		RefusalForm: core.RefusalProblem,
	}
})

type approvalReviewCorrectionInput struct {
	ExpectedAnswerAt *time.Time                   `json:"expected_answer_at" required:"true" nullable:"false"`
	ExpectedEditedAt json.RawMessage              `json:"expected_edited_at" required:"true"`
	Documents        []approvalCorrectionDocument `json:"documents" required:"true" nullable:"false"`
	State            string                       `json:"state" required:"true" enum:"approved,changes_requested"`
	Reason           *string                      `json:"reason"`
	Actor            *model.Actor                 `json:"actor"`
}

type approvalCorrectionDocument struct {
	ArtifactID       string `json:"artifact_id" required:"true" format:"uuid"`
	Version          int    `json:"version" required:"true" min:"1"`
	ExpectedReviewID string `json:"expected_review_id" required:"true" format:"uuid"`
}

type approvalReviewCorrectionResponse struct {
	Ask     displaymodel.ShapedAsk `json:"ask"`
	Reviews []model.ArtifactReview `json:"reviews"`
}

func (s *server) correctClosedApproval(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.RequireReadV2(w, r, id, askroutes.NoAsk(id), core.ProjectPathAskForAPI) {
		return
	}
	caller, browser, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	if err := askroutes.RefusePersonPod(caller.Credential, "correcting an approval"); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	input := core.V2Body[approvalReviewCorrectionInput](r)
	if (!browser || input.Actor != nil) && (input.Actor == nil || input.Actor.Kind != "session" || strings.TrimSpace(input.Actor.ID) == "") {
		core.WriteError(w, r, apicode.InvalidReview, "actor must name the worker session")
		return
	}
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	if !browser {
		actor, ok = s.ActSessionFromBody(w, r, actor, input.Actor)
		if !ok {
			return
		}
	}
	if input.ExpectedAnswerAt == nil {
		core.WriteError(w, r, apicode.InvalidAnswer, "expected_answer_at must name the current answer's RFC3339 timestamp")
		return
	}
	answer, err := askroutes.AnswerOf(askroutes.AnswerAskInput{ExpectedEditedAt: input.ExpectedEditedAt})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if answer.EditedAt != nil {
		value, err := time.Parse(time.RFC3339Nano, *answer.EditedAt)
		if err != nil {
			core.WriteError(w, r, apicode.InvalidAnswer, "expected_edited_at must be an RFC3339 timestamp or null")
			return
		}
		answer.EditedAt = new(apiform.Timestamp(value))
	}
	state := strings.TrimSpace(input.State)
	var label string
	switch state {
	case "approved":
		label = docs.ApprovalOptionApprove
	case "changes_requested":
		label = docs.ApprovalOptionRequestChanges
	default:
		core.WriteError(w, r, apicode.InvalidReview, "state must be approved or changes_requested")
		return
	}
	if input.Reason != nil {
		input.Reason = new(pmdoc.LineFeeds(*input.Reason))
	}
	selected := []string{label}
	_, reason, err := asking.ReviewOf(selected, input.Reason)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if reason != nil && text.Units16(*reason) > contracts.DispatchEventBodyMax {
		core.CapExceeded(w, r, "reason", text.Units16(*reason), contracts.DispatchEventBodyMax)
		return
	}
	expected, err := correctionDocuments(input.Documents)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer.Selected, answer.Replaces, answer.Text, answer.ApproveOnly = selected, input.ExpectedAnswerAt, reason, caller.Credential.ApproveOnly
	var reviews documentkit.ApprovalReviews
	conversations := conversationkit.Of(s.Server)
	correction := asking.ApprovalCorrection{
		Check: func(ctx context.Context, tx pgx.Tx, ask asks.Ask) error {
			return lockCorrectionDocuments(ctx, tx, ask, expected)
		},
		Review: func(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, ask asks.Ask) ([]*model.Event, error) {
			artifact, document, err := conversations.RequestedDocument(ctx, tx, ask)
			if err != nil {
				return nil, err
			}
			reviews, err = documentkit.Of(s.Server).QueueApprovalReviewReceipts(ctx, tx, ledger, artifact, ask.Approval, document, state, actor, reason, &ask.ID)
			return reviews.Events, err
		},
	}
	ctx := r.Context()
	written, err := conversations.AskUses().CorrectApproval(ctx, id, answer, actor, correction)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(ctx, written.Events...)
	shaped := displaymodel.ShapedAsk{Ask: written.Ask.Wire()}
	trees := s.ReadDisplayTrees(ctx, texttrees.Wanted(r))
	trees.ShapeAsk(&shaped)
	trees.Resolve()
	result := approvalReviewCorrectionResponse{Ask: shaped, Reviews: make([]model.ArtifactReview, 0, len(reviews.All))}
	for _, review := range reviews.All {
		result.Reviews = append(result.Reviews, *review)
	}
	core.WriteJSON(w, http.StatusCreated, result)
}

func correctionDocuments(documents []approvalCorrectionDocument) (map[string]approvalCorrectionDocument, error) {
	expected := make(map[string]approvalCorrectionDocument, len(documents))
	for _, document := range documents {
		artifactID, artifactErr := uuid.Parse(document.ArtifactID)
		reviewID, reviewErr := uuid.Parse(document.ExpectedReviewID)
		if artifactErr != nil || reviewErr != nil || document.Version < 1 {
			return nil, core.Errorf(apicode.InvalidReview, "each document needs an artifact_id, expected_review_id and positive version")
		}
		if _, repeated := expected[artifactID.String()]; repeated {
			return nil, core.Errorf(apicode.InvalidReview, "each document must appear exactly once")
		}
		document.ExpectedReviewID = reviewID.String()
		expected[artifactID.String()] = document
	}
	return expected, nil
}

func lockCorrectionDocuments(ctx context.Context, tx pgx.Tx, ask asks.Ask, expected map[string]approvalCorrectionDocument) error {
	moved := core.Errorf(apicode.ReviewVersionMoved, "the approval request, document versions or current reviews changed; reread them before correcting the approval")
	if ask.Approval == nil || len(expected) == 0 || len(ask.Approval.Documents) != len(expected) {
		return moved
	}
	for _, id := range slices.Sorted(maps.Keys(expected)) {
		want := expected[id]
		if document := ask.Approval.Document(id); document == nil || document.Version != want.Version {
			return moved
		}
		artifact, err := core.ArtifactMetadata(ctx, tx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return moved
		}
		if err != nil {
			return err
		}
		owner := core.OwnerForArtifact(artifact)
		if artifact.Kind != "doc" || artifact.DeletedAt != nil || artifact.Retired ||
			core.Deref(owner.IssueKey) != core.Deref(ask.IssueKey) || core.Deref(owner.ArtifactID) != core.Deref(ask.ArtifactID) {
			return moved
		}
		current, err := docs.LockApprovalVersion(ctx, tx, id, want.Version)
		if err != nil {
			return err
		}
		if !current {
			return moved
		}
		review, err := docs.NewestReview(ctx, tx, id)
		if err != nil {
			return err
		}
		if review == nil || review.ID != want.ExpectedReviewID || review.Version != want.Version ||
			review.Kind != docs.ReviewKindPerson || review.AskID == nil || *review.AskID != ask.ID {
			return moved
		}
	}
	return nil
}
