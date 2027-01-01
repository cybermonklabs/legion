package documents

import (
	"context"
	apicontext "context"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var (
	_ = core.DeclareCapabilityJudge("POST /api/v2/artifacts/{id}/edits", func(s *core.Server, ctx apicontext.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
		return Of(s).judgeDocumentEdit(ctx, q, caller, step)
	})
)

func (s *Server) judgeDocumentEdit(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	input := step.Decoded.Body.(editArtifactV2Input)
	if input.Rebuild != nil {
		return s.judgeDocumentRebuild(ctx, q, caller, step, *input.Rebuild)
	}
	if err := documentkit.ReplaceFieldsRefusal(input.Ops, step.Decoded.Raw); err != nil {
		return nil, err
	}
	writer, err := issuekit.IssueWriterOf(ctx, q, caller, input.Actor)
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
	if err := core.OpenOwnerRefusal(ctx, q, core.OwnerForArtifact(artifact), core.RefusedWhenClosed); err != nil {
		return nil, err
	}
	if _, err := documentkit.PlanDocumentWriteRefusal(ctx, q, writer, artifact); err != nil {
		return nil, err
	}
	if err := tokenlessPreconditionRefusal(input.Precondition); err != nil {
		return nil, err
	}
	if input.Precondition != nil && !docs.HasTableAnchorMutation(input.Ops) {
		if err := docs.ValidateEditPrecondition(*input.Precondition); err != nil {
			return nil, err
		}
		return core.RuleAtCallOf(apicode.PreconditionFailed,
			"the document service holds the precondition to the live document's tokens, which only the call itself reads"), nil
	}
	if !input.Precondition.ChecksContent() && docs.RemovesByBlock(input.Ops) {
		return core.RuleAtCallOf(apicode.EditPreconditionRequired,
			"the edit carries no token, and only the call itself reads whether an op removes text that it does not quote"), nil
	}
	return core.RuleAtCallOf(apicode.TargetNotFound,
		"the document service finds each op's anchor in the live document, which only the call itself reads"), nil
}

func (s *Server) judgeDocumentRebuild(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep, input rebuildArtifactInput) (*core.RuleAtCall, error) {
	if _, err := core.ActingPersonOf(ctx, q, caller.Actor, ""); err != nil {
		return nil, err
	}
	artifact, err := s.LoadDocumentOfStep(ctx, q, step)
	if err != nil {
		return nil, err
	}
	if err := editedDocumentRefusal(ctx, q, artifact); err != nil {
		return nil, err
	}
	if input.Markdown != nil {
		writer, err := issuekit.IssueWriterOf(ctx, q, caller, nil)
		if err != nil {
			return nil, err
		}
		if _, err := documentkit.PlanDocumentWriteRefusal(ctx, q, writer, artifact); err != nil {
			return nil, err
		}
		if err := core.OpenOwnerRefusal(ctx, q, core.OwnerForArtifact(artifact), core.RefusedWhenClosed); err != nil {
			return nil, err
		}
	}
	return core.RuleAtCallOf(apicode.DocumentLoads,
		"the document service rebuilds only a stored history that it cannot load, which only the call itself reads"), nil
}

func (s *Server) LoadDocumentOfStep(ctx context.Context, q core.Queryer, step core.RuleStep) (model.Artifact, error) {
	return core.LiveArtifact(s.loadDocumentOfPath(ctx, q, step.Path, step.Route.DocumentOwner, step.Route.Pattern))
}

var (
	_ = core.DeclareCapabilityJudge("POST /api/v2/artifacts/{id}/restores", func(s *core.Server, arg0 apicontext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&Server{Server: s}).judgeDocumentRestore(arg0, arg1, arg2, arg3)
	})
	_ = core.DeclareCapabilityJudge("DELETE /api/v2/artifacts/{id}", func(s *core.Server, arg0 apicontext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&Server{Server: s}).judgeDocumentRemoval(arg0, arg1, arg2, arg3)
	})
)

func (s *Server) judgeDocumentRestore(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	if _, err := requestkit.CorrectionActorOf(ctx, q, caller.Actor, caller.Human, step.Decoded.Body.(core.ActorInput).Actor, ""); err != nil {
		return nil, err
	}
	artifact, err := core.LoadArtifactRowByID(ctx, q, step.Path.PathValue("id"))
	if err != nil {
		return nil, err
	}
	return nil, RestoreRefusal(artifact)
}

func (s *Server) judgeDocumentRemoval(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	if _, err := core.ActingPersonOf(ctx, q, caller.Actor, ""); err != nil {
		return nil, err
	}
	artifact, err := core.LoadArtifactRowByID(ctx, q, step.Path.PathValue("id"))
	if err != nil {
		return nil, err
	}
	open := true
	if artifact.IssueKey != nil {
		if open, err = IssueArtifactWriteOpen(ctx, *artifact.IssueKey, core.PooledOwnerRead(q), true); err != nil {
			return nil, err
		}
	}
	removed, err := ArtifactWriteRow(ctx, q, artifact.ID, true)
	if err != nil || removed.DeletedAt != nil {
		return nil, err
	}
	if err := core.RefuseClosed(open, core.RefusedWhenClosed); err != nil {
		return nil, err
	}
	if err := ArtifactRowIsUntouched(removed); err != nil {
		return nil, err
	}
	return nil, ArtifactIsUntouched(ctx, q, removed)
}
