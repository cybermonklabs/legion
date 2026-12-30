package api

import (
	"context"
	apiMoveContext "context"
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/deleteflag"
	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/specform"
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
	input := step.Decoded.Body.(approvalRequestInput)
	if _, err := core.LoadLiveArtifactRowByID(ctx, q, step.Path.PathValue("id")); err != nil {
		return nil, err
	}
	summary, err := approvalSummaryOf(input.Summary)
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
	if err := approvedDocumentRefusal(artifact); err != nil {
		return nil, err
	}
	if err := core.OpenOwnerRefusal(ctx, q, core.OwnerForArtifact(artifact), core.RefusedWhenClosed); err != nil {
		return nil, err
	}
	documents, err := s.approvalRequestDocuments(ctx, q, artifact, input.IncludeVerification, core.ApiV2)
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
	if _, err := s.Deps.SpecForm.RefuseSpecForm(ctx, q, judged, specform.ActRequest); err != nil {
		return nil, err
	}
	if open != nil {
		renewal, err := readApprovalRenewal(ctx, q, open, documents, summary)
		if err != nil {
			return nil, err
		}
		if renewal.waitingOn == "human" && !step.MemberSent("summary") {
			return core.RuleAtCallOf(apicode.ApprovalWaitsOnHuman,
				"the approval request already waits on the human, and the call refuses a summary other than the one they are reading, which the check leaves out"), nil
		}
	}
	return judgeTaskSpecCitations(ctx, q, artifact)
}

func (s *server) judgePlanReview(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	input := step.Decoded.Body.(createPlanReviewInput)
	if _, err := core.IssueWriterOf(ctx, q, caller, input.Actor); err != nil {
		return nil, err
	}
	artifact, err := s.LoadDocumentOfStep(ctx, q, step)
	if err != nil {
		return nil, err
	}
	if err := planReviewDocumentRefusal(artifact); err != nil {
		return nil, err
	}
	if err := core.OpenOwnerRefusal(ctx, q, core.OwnerForArtifact(artifact), core.RefusedWhenClosed); err != nil {
		return nil, err
	}
	return nil, planReviewVersionRefusal(ctx, q, artifact.ID, input.Version)
}

// judgeDocumentRestore answers as restoreArtifact: the actor first, then the flag for the
// document's project, then what the row of a write of a mark answers.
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
		return nil, restoreRefusal(artifact, false)
	}
	restored, _, err := judgedMarkWrite(ctx, q, artifact)
	if err != nil {
		return nil, err
	}
	return nil, restoreRefusal(restored, true)
}

// judgeDocumentRemoval answers as deleteArtifactRequest: the flag judgeCallerScopes read picks a
// marked delete or a permanent removal by the document's project, and the actor of that path is
// judged before the document's own refusals.
func (s *server) judgeDocumentRemoval(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	flag, _ := ctx.Value(documentDeleteRequestFlagKey{}).(deleteflag.Flag)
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
		return nil, markedDeleteRefusal(ctx, q, marked)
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
	if err := artifactRowIsUntouched(removed); err != nil {
		return nil, err
	}
	return nil, artifactIsUntouched(ctx, q, removed)
}

// judgedMarkWrite reads what lockArtifactWrite reads for a write of a mark: the row, and whether
// the issue of an issue's document is open.
func judgedMarkWrite(ctx context.Context, q core.Queryer, artifact model.Artifact) (model.Artifact, bool, error) {
	open := true
	if artifact.IssueKey != nil {
		var err error
		if open, err = issueArtifactWriteOpen(ctx, *artifact.IssueKey, core.PooledOwnerRead(q), true); err != nil {
			return model.Artifact{}, false, err
		}
	}
	row, err := artifactWriteRow(ctx, q, artifact.ID, true)
	return row, open, err
}
