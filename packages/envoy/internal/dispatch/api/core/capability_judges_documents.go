package core

import (
	"context"

	apiMoveContext "context"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
)

var (
	_ = DeclareCapabilityJudge("POST /api/v2/artifacts/{id}/edits", (*Server).judgeDocumentEdit)
)

func (s *Server) judgeDocumentEdit(ctx context.Context, q Queryer, caller RuleCaller, step RuleStep) (*RuleAtCall, error) {
	input := step.Decoded.Body.(EditArtifactInput)
	if err := replaceFieldsRefusal(input.Ops, step.Decoded.Raw); err != nil {
		return nil, err
	}
	writer, err := IssueWriterOf(ctx, q, caller, input.Actor)
	if err != nil {
		return nil, err
	}
	artifact, err := s.LoadDocumentOfStep(ctx, q, step)
	if err != nil {
		return nil, err
	}
	if err := editedDocumentRefusal(ctx, q, artifact); err != nil {
		return nil, err
	}
	if err := OpenOwnerRefusal(ctx, q, OwnerForArtifact(artifact), RefusedWhenClosed); err != nil {
		return nil, err
	}
	if _, err := PlanDocumentWriteRefusal(ctx, q, writer, artifact); err != nil {
		return nil, err
	}
	if err := tokenlessPreconditionRefusal(input.Precondition); err != nil {
		return nil, err
	}
	if input.Precondition != nil && !docs.HasTableAnchorMutation(input.Ops) {
		if err := docs.ValidateEditPrecondition(*input.Precondition); err != nil {
			return nil, err
		}
		return RuleAtCallOf(apicode.PreconditionFailed,
			"the document service holds the precondition to the live document's tokens, which only the call itself reads"), nil
	}
	return RuleAtCallOf(apicode.TargetNotFound,
		"the document service finds each op's anchor in the live document, which only the call itself reads"), nil
}

func (s *Server) LoadDocumentOfStep(ctx context.Context, q Queryer, step RuleStep) (model.Artifact, error) {
	return LiveArtifact(s.loadDocumentOfPath(ctx, q, step.Path, step.Route.DocumentOwner, step.Route.Pattern))
}

var (
	_ = DeclareCapabilityJudge("POST /api/v2/artifacts/{id}/approval-requests", func(apiMoveServer *Server, arg0 apiMoveContext.Context, arg1 Queryer, arg2 RuleCaller, arg3 RuleStep) (*RuleAtCall, error) {
		return (&(*apiMoveServer)).judgeApprovalRequest(arg0, arg1, arg2, arg3)
	})
)

func (s *Server) judgeApprovalRequest(ctx context.Context, q Queryer, caller RuleCaller, step RuleStep) (*RuleAtCall, error) {
	input := step.Decoded.Body.(ApprovalRequestInput)
	if _, err := LoadLiveArtifactRowByID(ctx, q, step.Path.PathValue("id")); err != nil {
		return nil, err
	}
	summary, err := ApprovalSummaryOf(input.Summary)
	if err != nil {
		return nil, err
	}
	if _, err := IssueWriterOf(ctx, q, caller, input.Actor); err != nil {
		return nil, err
	}
	artifact, err := s.LoadDocumentOfStep(ctx, q, step)
	if err != nil {
		return nil, err
	}
	if err := ApprovedDocumentRefusal(artifact); err != nil {
		return nil, err
	}
	if err := OpenOwnerRefusal(ctx, q, OwnerForArtifact(artifact), RefusedWhenClosed); err != nil {
		return nil, err
	}
	documents, err := s.ApprovalRequestDocuments(ctx, q, artifact, input.IncludeVerification, ApiV2)
	if err != nil {
		return nil, err
	}
	if _, err := ApprovalQuestion(documents, summary); err != nil {
		return nil, err
	}
	settled, err := ApprovalRequestSettled(ctx, q, documents, artifact)
	if err != nil || settled {
		return nil, err
	}
	open, judged, err := OpenApprovalOver(ctx, q, documents)
	if err != nil {
		return nil, err
	}
	if _, err := s.Deps.SpecForm.RefuseSpecForm(ctx, q, judged, specform.ActRequest); err != nil {
		return nil, err
	}
	if open != nil {
		renewal, err := ReadApprovalRenewal(ctx, q, open, documents, summary)
		if err != nil {
			return nil, err
		}
		if renewal.WaitingOn == "human" && !step.MemberSent("summary") {
			return RuleAtCallOf(apicode.ApprovalWaitsOnHuman,
				"the approval request already waits on the human, and the call refuses a summary other than the one they are reading, which the check leaves out"), nil
		}
	}
	return judgeTaskSpecCitations(ctx, q, artifact)
}
