package documents

import (
	"context"
	apicontext "context"
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/deleteflag"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var (
	_ = core.DeclareCapabilityJudge("POST /api/v2/artifacts/{id}/edits", func(s *core.Server, ctx apicontext.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
		return Of(s).judgeDocumentEdit(ctx, q, caller, step)
	})
)

func (s *Server) judgeDocumentEdit(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	input := step.Decoded.Body.(documentkit.EditArtifactInput)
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
	return core.RuleAtCallOf(apicode.TargetNotFound,
		"the document service finds each op's anchor in the live document, which only the call itself reads"), nil
}

func (s *Server) LoadDocumentOfStep(ctx context.Context, q core.Queryer, step core.RuleStep) (model.Artifact, error) {
	return core.LiveArtifact(s.loadDocumentOfPath(ctx, q, step.Path, step.Route.DocumentOwner, step.Route.Pattern))
}

var (
	_ = core.DeclareCapabilityJudge("POST /api/v2/artifacts/{id}/restores", func(s *core.Server, arg0 apicontext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&Server{Server: s}).JudgeDocumentRestore(arg0, arg1, arg2, arg3)
	})
	_ = core.DeclareCapabilityJudge("DELETE /api/v2/artifacts/{id}", func(s *core.Server, arg0 apicontext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&Server{Server: s}).judgeDocumentRemoval(arg0, arg1, arg2, arg3)
	})
)

func (s *Server) JudgeDocumentRestore(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	if _, err := requestkit.CorrectionActorOf(ctx, q, caller.Actor, caller.Human, step.Decoded.Body.(core.ActorInput).Actor, ""); err != nil {
		return nil, err
	}
	flag := s.DocumentDeleteFlag()
	artifact, err := core.LoadArtifactRowByID(ctx, q, step.Path.PathValue("id"))
	if err != nil {
		return nil, err
	}
	if !flag.Allows(artifact.Project) {
		return nil, RestoreRefusal(artifact, false)
	}
	restored, _, err := judgedMarkWrite(ctx, q, artifact)
	if err != nil {
		return nil, err
	}
	return nil, RestoreRefusal(restored, true)
}

func (s *Server) judgeDocumentRemoval(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	flag, _ := ctx.Value(DocumentDeleteRequestFlagKey{}).(deleteflag.Flag)
	artifact, loadErr := core.LoadArtifactRowByID(ctx, q, step.Path.PathValue("id"))
	if errors.Is(loadErr, requestkit.ErrStepReadsStandIn) && flag.Mode() == "project" {
		return nil, loadErr
	}
	if flag.Allows(artifact.Project) {
		if _, err := requestkit.CorrectionActorOf(ctx, q, caller.Actor, caller.Human, step.Decoded.Body.(core.ActorInput).Actor, ""); err != nil {
			return nil, err
		}
		if loadErr != nil {
			return nil, loadErr
		}
		marked, _, err := judgedMarkWrite(ctx, q, artifact)
		if err != nil {
			return nil, err
		}
		return nil, MarkedDeleteRefusal(ctx, q, marked)
	}
	if _, err := core.ActingPersonOf(ctx, q, caller.Actor, ""); err != nil {
		return nil, err
	}
	if loadErr != nil {
		return nil, loadErr
	}
	removed, open, err := judgedMarkWrite(ctx, q, artifact)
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

func judgedMarkWrite(ctx context.Context, q core.Queryer, artifact model.Artifact) (model.Artifact, bool, error) {
	open := true
	if artifact.IssueKey != nil {
		var err error
		if open, err = IssueArtifactWriteOpen(ctx, *artifact.IssueKey, core.PooledOwnerRead(q), true); err != nil {
			return model.Artifact{}, false, err
		}
	}
	row, err := ArtifactWriteRow(ctx, q, artifact.ID, true)
	return row, open, err
}
