package api

import (
	"context"
	apiMoveContext "context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveDocuments "github.com/sjawhar/envoy/internal/dispatch/api/documents"
)

var (
	_ = core.DeclareCapabilityJudge("POST /api/v2/artifacts/{id}/plan-reviews", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&server{Server: apiMoveServer}).judgePlanReview(arg0, arg1, arg2, arg3)
	})
	_ = core.DeclareCapabilityJudge("POST /api/v2/artifacts/{id}/restores", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&server{Server: apiMoveServer}).judgeDocumentRestore(arg0, arg1, arg2, arg3)
	})
	_ = core.DeclareCapabilityJudge("DELETE /api/v2/artifacts/{id}", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&server{Server: apiMoveServer}).judgeDocumentRemoval(arg0, arg1, arg2, arg3)
	})
)

func (s *server) judgePlanReview(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	input := step.Decoded.Body.(apiMoveDocuments.CreatePlanReviewInput)
	if _, err := core.IssueWriterOf(ctx, q, caller, input.Actor); err != nil {
		return nil, err
	}
	artifact, err := s.LoadDocumentOfStep(ctx, q, step)
	if err != nil {
		return nil, err
	}
	if err := apiMoveDocuments.PlanReviewDocumentRefusal(artifact); err != nil {
		return nil, err
	}
	if err := core.OpenOwnerRefusal(ctx, q, core.OwnerForArtifact(artifact), core.RefusedWhenClosed); err != nil {
		return nil, err
	}
	return nil, apiMoveDocuments.PlanReviewVersionRefusal(ctx, q, artifact.ID, input.Version)
}

func (s *server) judgeDocumentRestore(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	if _, err := core.CorrectionActorOf(ctx, q, caller.Actor, caller.Human, step.Decoded.Body.(core.ActorInput).Actor, ""); err != nil {
		return nil, err
	}
	artifact, err := core.LoadArtifactRowByID(ctx, q, step.Path.PathValue("id"))
	if err != nil {
		return nil, err
	}
	return nil, apiMoveDocuments.RestoreRefusal(artifact)
}

func (s *server) judgeDocumentRemoval(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	if _, err := core.ActingPersonOf(ctx, q, caller.Actor, ""); err != nil {
		return nil, err
	}
	artifact, err := core.LoadArtifactRowByID(ctx, q, step.Path.PathValue("id"))
	if err != nil {
		return nil, err
	}
	open := true
	if artifact.IssueKey != nil {
		if open, err = apiMoveDocuments.IssueArtifactWriteOpen(ctx, *artifact.IssueKey, core.PooledOwnerRead(q), true); err != nil {
			return nil, err
		}
	}
	removed, err := apiMoveDocuments.ArtifactWriteRow(ctx, q, artifact.ID, true)
	if err != nil || removed.DeletedAt != nil {
		return nil, err
	}
	if err := core.RefuseClosed(open, core.RefusedWhenClosed); err != nil {
		return nil, err
	}
	if err := apiMoveDocuments.ArtifactRowIsUntouched(removed); err != nil {
		return nil, err
	}
	return nil, apiMoveDocuments.ArtifactIsUntouched(ctx, q, removed)
}
