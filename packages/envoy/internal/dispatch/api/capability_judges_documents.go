package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apidocuments "github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

var (
	_ = core.DeclareCapabilityJudge("POST /api/v2/artifacts/{id}/approval-requests", func(s *core.Server, arg0 context.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&server{Server: s}).judgeApprovalRequest(arg0, arg1, arg2, arg3)
	})
	_ = core.DeclareCapabilityJudge("POST /api/v2/artifacts/{id}/plan-reviews", func(s *core.Server, arg0 context.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&server{Server: s}).judgePlanReview(arg0, arg1, arg2, arg3)
	})
	_ = core.DeclareCapabilityJudge("POST /api/v2/artifacts/{id}/restores", func(s *core.Server, arg0 context.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&server{Server: s}).judgeDocumentRestore(arg0, arg1, arg2, arg3)
	})
	_ = core.DeclareCapabilityJudge("DELETE /api/v2/artifacts/{id}", func(s *core.Server, arg0 context.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&server{Server: s}).judgeDocumentRemoval(arg0, arg1, arg2, arg3)
	})
)

func (s *server) judgeApprovalRequest(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	input := step.Decoded.Body.(apidocuments.ApprovalRequestInput)
	if _, err := core.LoadLiveArtifactRowByID(ctx, q, step.Path.PathValue("id")); err != nil {
		return nil, err
	}
	summary, err := apidocuments.ApprovalSummaryOf(input.Summary)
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
	if err := apidocuments.ApprovedDocumentRefusal(artifact); err != nil {
		return nil, err
	}
	if err := core.OpenOwnerRefusal(ctx, q, core.OwnerForArtifact(artifact), core.RefusedWhenClosed); err != nil {
		return nil, err
	}
	documents, err := (&apidocuments.Server{Server: s.Server}).ApprovalRequestDocuments(ctx, q, artifact, input.IncludeVerification, core.ApiV2)
	if err != nil {
		return nil, err
	}
	if err := apidocuments.RefuseLongSummary(documents, summary); err != nil {
		return nil, err
	}
	settled, err := apidocuments.ApprovalRequestSettled(ctx, q, documents, artifact)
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
	input := step.Decoded.Body.(apidocuments.CreatePlanReviewInput)
	if _, err := core.IssueWriterOf(ctx, q, caller, input.Actor); err != nil {
		return nil, err
	}
	artifact, err := s.LoadDocumentOfStep(ctx, q, step)
	if err != nil {
		return nil, err
	}
	if err := apidocuments.PlanReviewDocumentRefusal(artifact); err != nil {
		return nil, err
	}
	if err := core.OpenOwnerRefusal(ctx, q, core.OwnerForArtifact(artifact), core.RefusedWhenClosed); err != nil {
		return nil, err
	}
	return nil, apidocuments.PlanReviewVersionRefusal(ctx, q, artifact.ID, input.Version)
}

func (s *server) judgeDocumentRestore(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	if _, err := correctionActorOf(ctx, q, caller.Actor, caller.Human, step.Decoded.Body.(core.ActorInput).Actor, ""); err != nil {
		return nil, err
	}
	artifact, err := core.LoadArtifactRowByID(ctx, q, step.Path.PathValue("id"))
	if err != nil {
		return nil, err
	}
	return nil, apidocuments.RestoreRefusal(artifact)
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
		if open, err = apidocuments.IssueArtifactWriteOpen(ctx, *artifact.IssueKey, core.PooledOwnerRead(q), true); err != nil {
			return nil, err
		}
	}
	removed, err := apidocuments.ArtifactWriteRow(ctx, q, artifact.ID, true)
	if err != nil || removed.DeletedAt != nil {
		return nil, err
	}
	if err := core.RefuseClosed(open, core.RefusedWhenClosed); err != nil {
		return nil, err
	}
	if err := apidocuments.ArtifactRowIsUntouched(removed); err != nil {
		return nil, err
	}
	return nil, apidocuments.ArtifactIsUntouched(ctx, q, removed)
}
