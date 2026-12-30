package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
)

var (
	_ = declareCapabilityJudge("POST /api/v2/artifacts/{id}/edits", (*server).judgeDocumentEdit)
	_ = declareCapabilityJudge("POST /api/v2/artifacts/{id}/approval-requests", (*server).judgeApprovalRequest)
	_ = declareCapabilityJudge("POST /api/v2/artifacts/{id}/plan-reviews", (*server).judgePlanReview)
	_ = declareCapabilityJudge("POST /api/v2/artifacts/{id}/restores", (*server).judgeDocumentRestore)
	_ = declareCapabilityJudge("DELETE /api/v2/artifacts/{id}", (*server).judgeDocumentRemoval)
)

func (s *server) judgeDocumentEdit(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	input := step.decoded.body.(editArtifactInput)
	if err := replaceFieldsRefusal(input.Ops, step.decoded.raw); err != nil {
		return nil, err
	}
	writer, err := issueWriterOf(ctx, q, caller, input.Actor)
	if err != nil {
		return nil, err
	}
	artifact, err := s.loadDocumentOfStep(ctx, q, step)
	if err != nil {
		return nil, err
	}
	if err := editedDocumentRefusal(ctx, q, artifact); err != nil {
		return nil, err
	}
	if err := openOwnerRefusal(ctx, q, ownerForArtifact(artifact), refusedWhenClosed); err != nil {
		return nil, err
	}
	if _, err := planDocumentWriteRefusal(ctx, q, writer, artifact); err != nil {
		return nil, err
	}
	if err := tokenlessPreconditionRefusal(input.Precondition); err != nil {
		return nil, err
	}
	if input.Precondition != nil && !docs.HasTableAnchorMutation(input.Ops) {
		if err := docs.ValidateEditPrecondition(*input.Precondition); err != nil {
			return nil, err
		}
		return ruleAtCallOf(apicode.PreconditionFailed,
			"the document service holds the precondition to the live document's tokens, which only the call itself reads"), nil
	}
	return ruleAtCallOf(apicode.TargetNotFound,
		"the document service finds each op's anchor in the live document, which only the call itself reads"), nil
}

func (s *server) loadDocumentOfStep(ctx context.Context, q queryer, step ruleStep) (model.Artifact, error) {
	return liveArtifact(s.loadDocumentOfPath(ctx, q, step.path, step.route.DocumentOwner, step.route.Pattern))
}

func (s *server) judgeApprovalRequest(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	input := step.decoded.body.(approvalRequestInput)
	if _, err := loadLiveArtifactRowByID(ctx, q, step.path.PathValue("id")); err != nil {
		return nil, err
	}
	summary, err := approvalSummaryOf(input.Summary)
	if err != nil {
		return nil, err
	}
	if _, err := issueWriterOf(ctx, q, caller, input.Actor); err != nil {
		return nil, err
	}
	artifact, err := s.loadDocumentOfStep(ctx, q, step)
	if err != nil {
		return nil, err
	}
	if err := approvedDocumentRefusal(artifact); err != nil {
		return nil, err
	}
	if err := openOwnerRefusal(ctx, q, ownerForArtifact(artifact), refusedWhenClosed); err != nil {
		return nil, err
	}
	documents, err := s.approvalRequestDocuments(ctx, q, artifact, input.IncludeVerification, apiV2)
	if err != nil {
		return nil, err
	}
	if _, err := approvalQuestion(documents, summary); err != nil {
		return nil, err
	}
	settled, err := approvalRequestSettled(ctx, q, documents, artifact)
	if err != nil || settled {
		return nil, err
	}
	open, judged, err := openApprovalOver(ctx, q, documents)
	if err != nil {
		return nil, err
	}
	if _, err := s.deps.SpecForm.refuseSpecForm(ctx, q, judged, specform.ActRequest); err != nil {
		return nil, err
	}
	if open != nil {
		renewal, err := readApprovalRenewal(ctx, q, open, documents, summary)
		if err != nil {
			return nil, err
		}
		if renewal.waitingOn == "human" && !step.memberSent("summary") {
			return ruleAtCallOf(apicode.ApprovalWaitsOnHuman,
				"the approval request already waits on the human, and the call refuses a summary other than the one they are reading, which the check leaves out"), nil
		}
	}
	return judgeTaskSpecCitations(ctx, q, artifact)
}

func (s *server) judgePlanReview(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	input := step.decoded.body.(createPlanReviewInput)
	if _, err := issueWriterOf(ctx, q, caller, input.Actor); err != nil {
		return nil, err
	}
	artifact, err := s.loadDocumentOfStep(ctx, q, step)
	if err != nil {
		return nil, err
	}
	if err := planReviewDocumentRefusal(artifact); err != nil {
		return nil, err
	}
	if err := openOwnerRefusal(ctx, q, ownerForArtifact(artifact), refusedWhenClosed); err != nil {
		return nil, err
	}
	return nil, planReviewVersionRefusal(ctx, q, artifact.ID, input.Version)
}

func (s *server) judgeDocumentRestore(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	if _, err := correctionActorOf(ctx, q, caller.actor, caller.human, step.decoded.body.(actorInput).Actor, ""); err != nil {
		return nil, err
	}
	artifact, err := loadArtifactRowByID(ctx, q, step.path.PathValue("id"))
	if err != nil {
		return nil, err
	}
	return nil, restoreRefusal(artifact)
}

func (s *server) judgeDocumentRemoval(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	if _, err := actingPersonOf(ctx, q, caller.actor, ""); err != nil {
		return nil, err
	}
	artifact, err := loadArtifactRowByID(ctx, q, step.path.PathValue("id"))
	if err != nil {
		return nil, err
	}
	open := true
	if artifact.IssueKey != nil {
		if open, err = issueArtifactWriteOpen(ctx, *artifact.IssueKey, pooledOwnerRead(q), true); err != nil {
			return nil, err
		}
	}
	removed, err := artifactWriteRow(ctx, q, artifact.ID, true)
	if err != nil || removed.DeletedAt != nil {
		return nil, err
	}
	if err := refuseClosed(open, refusedWhenClosed); err != nil {
		return nil, err
	}
	if err := artifactRowIsUntouched(removed); err != nil {
		return nil, err
	}
	return nil, artifactIsUntouched(ctx, q, removed)
}
