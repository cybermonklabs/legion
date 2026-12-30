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
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/asks/{id}/approval-review-corrections", Caller: core.CallerRule{Kind: core.CallerPersonApproveForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI, Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathAskForAPI, HidesRow: missingAskV2,
		IDs: v2AskIDs(),
		Description: "Correct an answered approval request as the person who gave its current answer. " +
			"Token callers must name their worker session in actor. Browser callers may omit actor. " +
			"Give its expected_answer_at and expected_edited_at, using null for a request that was never edited. " +
			"Name every document exactly once with its artifact_id, settled version and the ID of its current review in expected_review_id. " +
			"Every current review must belong to this approval request. " +
			"Send state approved or changes_requested. A request for changes needs a reason. " +
			"A moved answer, edited request, changed document set, superseding review, newer version or stored edit after settlement returns 409. " +
			"Approval applies The Spec's form checks. Returns 201 with the replacement answer and every new review, written in one transaction.",
		Handler: (&server{Server: s}).correctClosedApproval, Resource: "approval-review-corrections", Kind: core.KindCollectionForAPI, Key: "{id}",
		Body: core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: approvalReviewCorrectionInput{}},
		Shape: core.RouteShape{Status: http.StatusCreated, Response: approvalReviewCorrectionResponse{},
			Refusals: []core.RouteAnswer{{Status: http.StatusConflict, Body: core.SpecFormError{}}}},
		Refusals: core.DocumentRefusals(core.UndeclaredKeyRefusal, core.AskMissingRefusal, core.IssueClosedRefusal, core.DocumentDeletedRefusal,
			core.ActingSessionMismatchRefusal, core.ValuePastBoundRefusal, reviewInvalidRefusal, core.ReasonMissingRefusal, core.SpecFormBrokenRefusal,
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
		DecisionBlockExempt: "the review reason is also the answer's text, which the approval and answer routes leave alone",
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
	Ask     core.ShapedAsk         `json:"ask"`
	Reviews []model.ArtifactReview `json:"reviews"`
}

func (s *server) correctClosedApproval(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.RequireReadV2(w, r, id, core.AskNotFoundV2(id), core.ProjectPathAskForAPI) || s.refusePersonPodDecision(w, r, "correcting an approval") {
		return
	}
	input := core.V2Body[approvalReviewCorrectionInput](r)
	_, browser, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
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
	editedAt, provided, err := parseAnswerPrecondition("expected_edited_at", input.ExpectedEditedAt)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !provided {
		core.WriteError(w, r, apicode.AskRevisionRequired, "expected_edited_at is required")
		return
	}
	if editedAt != nil {
		value, err := time.Parse(time.RFC3339Nano, *editedAt)
		if err != nil {
			core.WriteError(w, r, apicode.InvalidAnswer, "expected_edited_at must be an RFC3339 timestamp or null")
			return
		}
		editedAt = new(core.TimestampValue(value))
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
	_, reason, err := core.ReviewFromAnswer(selected, input.Reason)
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
	ctx := r.Context()
	tx, err := s.Begin(ctx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	documentCtx, ledger := s.Deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	var artifacts map[string]model.Artifact
	transition := core.AnswerTransition(actor, selected, reason, core.AnswerOptions{
		Revision: &core.AnswerRevision{EditedAt: editedAt}, ReplacesAnswer: input.ExpectedAnswerAt,
		ReviewCorrection: func(ctx context.Context, tx pgx.Tx, ask model.Ask) (err error) {
			artifacts, err = lockCorrectionDocuments(ctx, tx, ask, expected)
			return err
		},
	})
	var reviews []model.ArtifactReview
	transition.After = func(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, ask model.Ask) ([]*model.Event, error) {
		documents, err := s.Deps.SpecForm.ApprovalDocuments(ctx, tx, ask.Approval, ask.Approval.Documents[0], state)
		if err != nil {
			return nil, err
		}
		reviews = make([]model.ArtifactReview, len(documents))
		events := make([]*model.Event, 0, len(documents))
		for i, document := range documents {
			event, err := s.queueApprovalReview(ctx, tx, ledger, artifacts[document.ArtifactID], document, state, actor, reason, &ask.ID, &reviews[i])
			if err != nil {
				return nil, err
			}
			events = append(events, event)
		}
		return events, nil
	}
	ask, events, err := s.CloseAskTx(documentCtx, tx, ledger, id, actor, transition)
	if err == nil {
		err = ledger.Commit(ctx)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(ctx, core.AppendedEvents(events...)...)
	core.WriteJSON(w, http.StatusCreated, approvalReviewCorrectionResponse{Ask: core.NewShapedAsk(ask, core.WantsDisplayTrees(r)), Reviews: reviews})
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

func lockCorrectionDocuments(ctx context.Context, tx pgx.Tx, ask model.Ask, expected map[string]approvalCorrectionDocument) (map[string]model.Artifact, error) {
	moved := core.Errorf(apicode.ReviewVersionMoved, "the approval request, document versions or current reviews changed; reread them before correcting the approval")
	if ask.Approval == nil || len(expected) == 0 || len(ask.Approval.Documents) != len(expected) {
		return nil, moved
	}
	artifacts := make(map[string]model.Artifact, len(expected))
	for _, id := range slices.Sorted(maps.Keys(expected)) {
		want := expected[id]
		if document := ask.Approval.Document(id); document == nil || document.Version != want.Version {
			return nil, moved
		}
		artifact, err := core.ArtifactMetadata(ctx, tx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, moved
		}
		if err != nil {
			return nil, err
		}
		owner := core.OwnerForArtifact(artifact)
		if artifact.Kind != "doc" || artifact.DeletedAt != nil || artifact.Retired ||
			core.Deref(owner.IssueKey) != core.Deref(ask.IssueKey) || core.Deref(owner.ArtifactID) != core.Deref(ask.ArtifactID) {
			return nil, moved
		}
		current, err := docs.LockApprovalVersion(ctx, tx, id, want.Version)
		if err != nil {
			return nil, err
		}
		if !current {
			return nil, moved
		}
		review, err := docs.NewestReview(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		if review == nil || review.ID != want.ExpectedReviewID || review.Version != want.Version ||
			review.Kind != docs.ReviewKindPerson || review.AskID == nil || *review.AskID != ask.ID {
			return nil, moved
		}
		artifacts[id] = artifact
	}
	return artifacts, nil
}
