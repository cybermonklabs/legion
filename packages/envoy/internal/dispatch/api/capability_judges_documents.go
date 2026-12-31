package api

import (
	"context"
	apiMoveContext "context"
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveDocuments "github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/deleteflag"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

var (
	_ = core.DeclareCapabilityJudge("POST /api/v2/artifacts/{id}/approval-requests", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&server{Server: apiMoveServer}).judgeApprovalRequest(arg0, arg1, arg2, arg3)
	})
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

func (s *server) judgeApprovalRequest(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	input := step.Decoded.Body.(apiMoveDocuments.ApprovalRequestInput)
	if _, err := core.LoadLiveArtifactRowByID(ctx, q, step.Path.PathValue("id")); err != nil {
		return nil, err
	}
	summary, err := apiMoveDocuments.ApprovalSummaryOf(input.Summary)
	if err != nil {
		return nil, err
	}
	if _, err := core.IssueWriterOf(ctx, q, caller, input.Actor); err != nil {
		return nil, err
	}
	artifact, err := s.LoadDocumentOfStep(ctx, q, step)
	if err != nil {
		return nil, err
	}
	if err := apiMoveDocuments.ApprovedDocumentRefusal(artifact); err != nil {
		return nil, err
	}
	if err := core.OpenOwnerRefusal(ctx, q, core.OwnerForArtifact(artifact), core.RefusedWhenClosed); err != nil {
		return nil, err
	}
	documents, err := (&apiMoveDocuments.Server{Server: s.Server}).ApprovalRequestDocuments(ctx, q, artifact, input.IncludeVerification, core.ApiV2)
	if err != nil {
		return nil, err
	}
	if err := apiMoveDocuments.RefuseLongSummary(documents, summary); err != nil {
		return nil, err
	}
	settled, err := apiMoveDocuments.ApprovalRequestSettled(ctx, q, documents, artifact)
	if err != nil || settled {
		return nil, err
	}
	named := make([]string, len(documents))
	for index, document := range documents {
		named[index] = document.ArtifactID
	}
	open, err := asks.OpenRequestUnchecked(ctx, q, named...)
	if err != nil {
		return nil, err
	}
	judged := asking.RequestedOver(open, documents)
	if _, err := s.Deps.SpecForm.RefuseSpecForm(ctx, q, core.TermsUnheld(), judged, specform.ActRequest); err != nil {
		return nil, err
	}
	if open != nil {
		facts, err := asks.FactsUnchecked(ctx, q, open.ID)
		if err != nil {
			return nil, err
		}
		if err := asking.RefuseRenewing(*open, judged, summary, facts.Turn); err != nil {
			return nil, err
		}
		if facts.Turn == "human" && !step.MemberSent("summary") {
			return core.RuleAtCallOf(apicode.ApprovalWaitsOnHuman,
				"the approval request already waits on the human, and the call refuses a summary other than the one they are reading, which the check leaves out"), nil
		}
	}
	return judgeTaskSpecCitations(ctx, q, artifact)
}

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
	if _, err := correctionActorOf(ctx, q, caller.Actor, caller.Human, step.Decoded.Body.(core.ActorInput).Actor, ""); err != nil {
		return nil, err
	}
	flag := s.DocumentDeleteFlag()
	artifact, err := core.LoadArtifactRowByID(ctx, q, step.Path.PathValue("id"))
	if err != nil {
		return nil, err
	}
	if !flag.Allows(artifact.Project) {
		return nil, apiMoveDocuments.RestoreRefusal(artifact, false)
	}
	restored, _, err := judgedMarkWrite(ctx, q, artifact)
	if err != nil {
		return nil, err
	}
	return nil, apiMoveDocuments.RestoreRefusal(restored, true)
}

func (s *server) judgeDocumentRemoval(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	flag, _ := ctx.Value(apiMoveDocuments.DocumentDeleteRequestFlagKey{}).(deleteflag.Flag)
	artifact, loadErr := core.LoadArtifactRowByID(ctx, q, step.Path.PathValue("id"))
	if errors.Is(loadErr, errStepReadsStandIn) && flag.Mode() == "project" {
		return nil, loadErr
	}
	if flag.Allows(artifact.Project) {
		if _, err := correctionActorOf(ctx, q, caller.Actor, caller.Human, step.Decoded.Body.(core.ActorInput).Actor, ""); err != nil {
			return nil, err
		}
		if loadErr != nil {
			return nil, loadErr
		}
		marked, _, err := judgedMarkWrite(ctx, q, artifact)
		if err != nil {
			return nil, err
		}
		return nil, apiMoveDocuments.MarkedDeleteRefusal(ctx, q, marked)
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
	if err := apiMoveDocuments.ArtifactRowIsUntouched(removed); err != nil {
		return nil, err
	}
	return nil, apiMoveDocuments.ArtifactIsUntouched(ctx, q, removed)
}

func judgedMarkWrite(ctx context.Context, q core.Queryer, artifact model.Artifact) (model.Artifact, bool, error) {
	open := true
	if artifact.IssueKey != nil {
		var err error
		if open, err = apiMoveDocuments.IssueArtifactWriteOpen(ctx, *artifact.IssueKey, core.PooledOwnerRead(q), true); err != nil {
			return model.Artifact{}, false, err
		}
	}
	row, err := apiMoveDocuments.ArtifactWriteRow(ctx, q, artifact.ID, true)
	return row, open, err
}
