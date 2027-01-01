package documents

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/artifacts/{id}/approval-request-reviews", Caller: core.CallerRule{Kind: core.CallerPersonApproveForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Description: "Approve or request changes on the open approval ask named by ask_id. " +
			"Give every document exactly once as {artifact_id, version} in documents, including the artifact in the path. " +
			"Order does not matter. Send state approved or changes_requested, with a reason for changes_requested. " +
			"Returns 201 with the review of the path document. The request is answered and every document receives a review in one transaction. " +
			"Returns 409 REVIEW_VERSION_MOVED if the request is no longer current or its documents or their settled versions differ. " +
			"A stored edit after a settled version also returns that conflict. Reread the request and its documents before reviewing again. " +
			"Send expected_waiting_on_person to require the same effective recipient. A different recipient returns 409 ASK_WAITING_PERSON_CHANGED. " +
			"An approval can also return 409 SPEC_FORM when a covered document breaks The Spec's form. " +
			"List GET /api/v2/artifacts/{id}/reviews for each document to check the recorded ask_id, version, reason and actor. " +
			"GET /api/v1/asks/{id} returns the answer.",
		Handler:  (&Server{Server: s}).createApprovalRequestReview,
		Resource: "approval-request-reviews", Kind: core.KindCollectionForAPI, Key: "{id}",
		Body: core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: approvalRequestReviewInput{}},
		Shape: core.RouteShape{
			Status: http.StatusCreated, Response: model.ArtifactReview{},
			Refusals: []core.RouteAnswer{{Status: http.StatusConflict, Body: core.SpecFormError{}}},
		},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathArtifactForAPI,
		IDs: documentkit.V2DocumentIDs(),
		Refusals: core.SelectedPlanRefusals([]apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, core.DocumentMissingRefusal, core.IssueClosedRefusal, core.DocumentDeletedRefusal, core.ArtifactNotDocumentRefusal,
			core.ActingSessionMismatchRefusal, core.ValuePastBoundRefusal, reviewInvalidRefusal, core.ReasonMissingRefusal,
			{Condition: apicode.ReviewedVersionMoved, Code: apicode.ReviewVersionMoved},
			{Condition: apicode.WaitingPersonMoved, Code: apicode.AskWaitingPersonChanged},
			documentkit.SpecFormBrokenRefusal, core.DocumentServiceDownRefusal, core.DocumentNewerContentRefusal, core.DocumentOutsideSchemaRefusal,
		}...),
		RefusalForm: core.RefusalProblem,
	}
})

type approvalRequestReviewInput struct {
	Actor                   *model.Actor            `json:"actor"`
	State                   string                  `json:"state" required:"true" closedset:"review_state"`
	Reason                  *string                 `json:"reason"`
	AskID                   string                  `json:"ask_id" required:"true"`
	Documents               []approvalReviewVersion `json:"documents" required:"true"`
	ExpectedWaitingOnPerson *string                 `json:"expected_waiting_on_person"`
}

type approvalReviewVersion struct {
	ArtifactID string `json:"artifact_id" required:"true"`
	Version    int    `json:"version" required:"true"`
}

type approvalReviewSnapshot struct {
	askID           string
	versions        map[string]int
	waitingOnPerson *string
}

func (s *Server) createApprovalRequestReview(w http.ResponseWriter, r *http.Request) {
	input := core.V2Body[approvalRequestReviewInput](r)
	actor, ok := s.ActingPerson(w, r)
	if !ok || !documentkit.Of(s.Server).RequireArtifactV2(w, r, r.PathValue("id")) {
		return
	}
	actor, ok = s.ActSessionFromBody(w, r, actor, input.Actor)
	if !ok {
		return
	}
	ask, err := uuid.Parse(input.AskID)
	if err != nil || len(input.Documents) == 0 {
		core.WriteError(w, r, apicode.InvalidReview, "ask_id must name an approval ask and documents must contain the versions reviewed")
		return
	}
	snapshot := approvalReviewSnapshot{
		askID: ask.String(), versions: make(map[string]int, len(input.Documents)), waitingOnPerson: input.ExpectedWaitingOnPerson,
	}
	for _, document := range input.Documents {
		id, err := uuid.Parse(document.ArtifactID)
		if err != nil || document.Version < 1 {
			core.WriteError(w, r, apicode.InvalidReview, "each document needs an artifact_id and a version of 1 or more")
			return
		}
		if _, repeated := snapshot.versions[id.String()]; repeated {
			core.WriteError(w, r, apicode.InvalidReview, "each document must appear exactly once")
			return
		}
		snapshot.versions[id.String()] = document.Version
	}
	s.recordReview(w, r, actor, createArtifactReviewInput{Actor: input.Actor, State: input.State, Reason: input.Reason}, nil, &snapshot)
}

func (expected approvalReviewSnapshot) check(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, lock store.OwnerLock, artifact model.Artifact, open *asks.Ask) error {
	moved := core.Errorf(apicode.ReviewVersionMoved, "the approval request or its document versions changed. Reread the request before reviewing it")
	if open == nil || open.ID != expected.askID || open.Approval == nil || len(open.Approval.Documents) != len(expected.versions) {
		return moved
	}
	own := core.OwnerForArtifact(artifact)
	if core.Deref(own.IssueKey) != core.Deref(open.IssueKey) || core.Deref(own.ArtifactID) != core.Deref(open.ArtifactID) {
		return moved
	}
	ids := slices.Sorted(maps.Keys(expected.versions))
	for _, id := range ids {
		if entry := open.Approval.Document(id); entry == nil || entry.Version != expected.versions[id] {
			return moved
		}
	}
	if len(ids) > 1 {
		current, err := asks.OpenRequest(ctx, ledger.Asks, lock, ids...)
		if err != nil {
			return err
		}
		if current == nil || current.ID != open.ID {
			return moved
		}
	}
	for _, id := range ids {
		member, err := core.ArtifactMetadata(ctx, tx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return moved
		}
		if err != nil {
			return err
		}
		memberOwner := core.OwnerForArtifact(member)
		if member.Kind != "doc" || member.DeletedAt != nil || member.Retired ||
			core.Deref(own.IssueKey) != core.Deref(memberOwner.IssueKey) || core.Deref(own.ArtifactID) != core.Deref(memberOwner.ArtifactID) {
			return moved
		}
		current, err := docs.LockApprovalVersion(ctx, tx, member.ID, expected.versions[id])
		if err != nil {
			return err
		}
		if !current {
			return moved
		}
	}
	return nil
}
