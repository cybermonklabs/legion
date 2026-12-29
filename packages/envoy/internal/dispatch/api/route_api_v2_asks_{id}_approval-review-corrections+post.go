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
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/asks/{id}/approval-review-corrections", Caller: callerRule{Kind: callerPersonApprove}, Versions: onlyV2,
		Sight: sightPath, Scope: scopeProject, ProjectOf: projectPathAsk, HidesRow: missingAskV2,
		IDs: v2AskIDs(),
		Description: "Correct an answered approval request as the person who gave its current answer. " +
			"Give its expected_answer_at and expected_edited_at, using null for a request that was never edited. " +
			"Name every document exactly once with its artifact_id, settled version and the ID of its current review in expected_review_id. " +
			"Every current review must belong to this approval request. " +
			"Send state approved or changes_requested. A request for changes needs a reason. " +
			"A moved answer, edited request, changed document set, superseding review, newer version or stored edit after settlement returns 409. " +
			"Approval applies The Spec's form checks. Returns 201 with the replacement answer and every new review, written in one transaction.",
		Handler: s.correctClosedApproval, Resource: "approval-review-corrections", Kind: kindCollection, Key: "{id}",
		Body: requestBody{Kind: bodyJSON, Type: approvalReviewCorrectionInput{}},
		Shape: routeShape{Status: http.StatusCreated, Response: approvalReviewCorrectionResponse{},
			Refusals: []routeAnswer{{Status: http.StatusConflict, Body: specFormError{}}}},
		Refusals: documentRefusals(undeclaredKeyRefusal, askMissingRefusal, issueClosedRefusal, documentDeletedRefusal,
			actingSessionMismatchRefusal, valuePastBoundRefusal, reviewInvalidRefusal, reasonMissingRefusal, specFormBrokenRefusal,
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
	Actor            model.Actor                  `json:"actor" required:"true"`
}

type approvalCorrectionDocument struct {
	ArtifactID       string `json:"artifact_id" required:"true" format:"uuid"`
	Version          int    `json:"version" required:"true" min:"1"`
	ExpectedReviewID string `json:"expected_review_id" required:"true" format:"uuid"`
}

type approvalReviewCorrectionResponse struct {
	Ask     shapedAsk              `json:"ask"`
	Reviews []model.ArtifactReview `json:"reviews"`
}

func (s *server) correctClosedApproval(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.requireReadV2(w, r, id, askNotFoundV2(id), projectPathAsk) || s.refusePersonPodDecision(w, r, "correcting an approval") {
		return
	}
	input := v2Body[approvalReviewCorrectionInput](r)
	if input.Actor.Kind != "session" || strings.TrimSpace(input.Actor.ID) == "" {
		writeError(w, r, apicode.InvalidReview, "actor must name the worker session")
		return
	}
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	actor, ok = s.actSessionFromBody(w, r, actor, &input.Actor)
	if !ok {
		return
	}
	if input.ExpectedAnswerAt == nil {
		writeError(w, r, apicode.InvalidAnswer, "expected_answer_at must name the current answer's RFC3339 timestamp")
		return
	}
	editedAt, provided, err := parseAnswerPrecondition("expected_edited_at", input.ExpectedEditedAt)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !provided {
		writeError(w, r, apicode.AskRevisionRequired, "expected_edited_at is required")
		return
	}
	if editedAt != nil {
		value, err := time.Parse(time.RFC3339Nano, *editedAt)
		if err != nil {
			writeError(w, r, apicode.InvalidAnswer, "expected_edited_at must be an RFC3339 timestamp or null")
			return
		}
		editedAt = new(timestampValue(value))
	}
	state := strings.TrimSpace(input.State)
	var label string
	switch state {
	case "approved":
		label = docs.ApprovalOptionApprove
	case "changes_requested":
		label = docs.ApprovalOptionRequestChanges
	default:
		writeError(w, r, apicode.InvalidReview, "state must be approved or changes_requested")
		return
	}
	if input.Reason != nil {
		input.Reason = new(pmdoc.LineFeeds(*input.Reason))
	}
	selected := []string{label}
	_, reason, err := reviewFromAnswer(selected, input.Reason)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if reason != nil && text.Units16(*reason) > contracts.DispatchEventBodyMax {
		capExceeded(w, r, "reason", text.Units16(*reason), contracts.DispatchEventBodyMax)
		return
	}
	expected, err := correctionDocuments(input.Documents)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	ctx := r.Context()
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	documentCtx, ledger := s.deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	var artifacts map[string]model.Artifact
	transition := answerTransition(actor, selected, reason, answerOptions{
		Revision: &answerRevision{EditedAt: editedAt}, ReplacesAnswer: input.ExpectedAnswerAt,
		ReviewCorrection: func(ctx context.Context, tx pgx.Tx, ask model.Ask) (err error) {
			artifacts, err = lockCorrectionDocuments(ctx, tx, ask, expected)
			return err
		},
	})
	var reviews []model.ArtifactReview
	transition.After = func(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, ask model.Ask) ([]*model.Event, error) {
		documents, err := s.deps.SpecForm.approvalDocuments(ctx, tx, ask.Approval, ask.Approval.Documents[0], state)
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
	ask, events, err := s.closeAskTx(documentCtx, tx, ledger, id, actor, transition)
	if err == nil {
		err = ledger.Commit(ctx)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(ctx, appendedEvents(events...)...)
	WriteJSON(w, http.StatusCreated, approvalReviewCorrectionResponse{Ask: newShapedAsk(ask, wantsDisplayTrees(r)), Reviews: reviews})
}

func correctionDocuments(documents []approvalCorrectionDocument) (map[string]approvalCorrectionDocument, error) {
	expected := make(map[string]approvalCorrectionDocument, len(documents))
	for _, document := range documents {
		artifactID, artifactErr := uuid.Parse(document.ArtifactID)
		reviewID, reviewErr := uuid.Parse(document.ExpectedReviewID)
		if artifactErr != nil || reviewErr != nil || document.Version < 1 {
			return nil, errorf(apicode.InvalidReview, "each document needs an artifact_id, expected_review_id and positive version")
		}
		if _, repeated := expected[artifactID.String()]; repeated {
			return nil, errorf(apicode.InvalidReview, "each document must appear exactly once")
		}
		document.ExpectedReviewID = reviewID.String()
		expected[artifactID.String()] = document
	}
	return expected, nil
}

func lockCorrectionDocuments(ctx context.Context, tx pgx.Tx, ask model.Ask, expected map[string]approvalCorrectionDocument) (map[string]model.Artifact, error) {
	moved := errorf(apicode.ReviewVersionMoved, "the approval request, document versions or current reviews changed; reread them before correcting the approval")
	if ask.Approval == nil || len(expected) == 0 || len(ask.Approval.Documents) != len(expected) {
		return nil, moved
	}
	artifacts := make(map[string]model.Artifact, len(expected))
	for _, id := range slices.Sorted(maps.Keys(expected)) {
		want := expected[id]
		if document := ask.Approval.Document(id); document == nil || document.Version != want.Version {
			return nil, moved
		}
		artifact, err := artifactMetadata(ctx, tx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, moved
		}
		if err != nil {
			return nil, err
		}
		owner := ownerForArtifact(artifact)
		if artifact.Kind != "doc" || artifact.DeletedAt != nil || artifact.Retired ||
			deref(owner.IssueKey) != deref(ask.IssueKey) || deref(owner.ArtifactID) != deref(ask.ArtifactID) {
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
