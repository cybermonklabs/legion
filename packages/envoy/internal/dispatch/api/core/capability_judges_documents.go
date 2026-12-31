package core

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	if !input.Precondition.ChecksContent() && docs.RemovesByBlock(input.Ops) {
		return RuleAtCallOf(apicode.EditPreconditionRequired,
			"the edit carries no token, and only the call itself reads whether an op removes text that it does not quote"), nil
	}
	return RuleAtCallOf(apicode.TargetNotFound,
		"the document service finds each op's anchor in the live document, which only the call itself reads"), nil
}

func (s *Server) LoadDocumentOfStep(ctx context.Context, q Queryer, step RuleStep) (model.Artifact, error) {
	return LiveArtifact(s.loadDocumentOfPath(ctx, q, step.Path, step.Route.DocumentOwner, step.Route.Pattern))
}
