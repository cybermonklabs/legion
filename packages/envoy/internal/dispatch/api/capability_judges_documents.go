package api

// capability_judges_documents.go holds the judges of the document routes a capability check
// judges: an edit, an approval request, a plan review, a restore and a removal of a document, each
// running its route's handler rules in the handler's order on the check's read-only transaction,
// with the predicates the handler calls.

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

// judgeDocumentEdit judges a step of POST /api/v2/artifacts/{id}/edits as applyEdits answers it:
// the replace members the body's bytes name, its writer, the document its path names, what that
// row refuses and its owner's refusals, read with no lock. The document service applies the ops
// to the live document, which only the call does, so the step is at-call there, with the version,
// the snapshot and the commit the write makes after it: a precondition is held to the live
// document's tokens, and every other edit to the anchors its ops name.
func (s *server) judgeDocumentEdit(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	input := step.decoded.body.(editArtifactInput)
	if err := replaceFieldsRefusal(input.Ops, step.decoded.raw); err != nil {
		return nil, err
	}
	if _, err := issueWriterOf(caller, input.Actor); err != nil {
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
	if input.Precondition != nil {
		return ruleAtCallOf(apicode.PreconditionFailed,
			"the document service holds the precondition to the live document's tokens, which only the call itself reads"), nil
	}
	return ruleAtCallOf(apicode.TargetNotFound,
		"the document service finds each op's anchor in the live document, which only the call itself reads"), nil
}

// loadDocumentOfStep is the document step's path names, as loadArtifactForRequest reads it for
// the write: a document an earlier build's delete marked is refused 410 ARTIFACT_DELETED.
func (s *server) loadDocumentOfStep(ctx context.Context, q queryer, step ruleStep) (model.Artifact, error) {
	return liveArtifact(s.loadDocumentOfPath(ctx, q, step.path, step.route.DocumentOwner, step.route.Pattern))
}

// judgeApprovalRequest judges a step of POST /api/v2/artifacts/{id}/approval-requests as
// requestArtifactApprovalV2 and requestApproval answer it, in their order: the live document, the
// summary, the writer, the document again as the write reads it, its owner, the documents the
// request names and its question. The coverage the answer carries refuses nothing. A request over
// documents approved at their versions opens nothing; any other is held to the form of The Spec,
// read with no lock (unlockedSpecTerms), and to the turn of the request already open over them.
func (s *server) judgeApprovalRequest(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	input := step.decoded.body.(approvalRequestInput)
	if _, err := loadLiveArtifactRowByID(ctx, q, step.path.PathValue("id")); err != nil {
		return nil, err
	}
	summary, err := approvalSummaryOf(input.Summary)
	if err != nil {
		return nil, err
	}
	if _, err := issueWriterOf(caller, input.Actor); err != nil {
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
	settled, err := docs.NamedDocumentsApproved(ctx, q, documents, artifact.ID,
		artifact.Approval != nil && artifact.Approval.State == "approved")
	if err != nil || settled {
		return nil, err
	}
	named := make([]string, 0, len(documents))
	for _, document := range documents {
		named = append(named, document.ArtifactID)
	}
	open, err := docs.OpenApprovalAskForDocuments(ctx, q, named)
	if err != nil {
		return nil, err
	}
	judged := documents
	if open != nil {
		judged = renewedApprovalDocuments(open.Approval.Documents, documents)
	}
	if _, err := s.deps.SpecForm.refuseSpecForm(ctx, q, judged, specform.ActRequest, unlockedSpecTerms); err != nil {
		return nil, err
	}
	if open != nil {
		if _, err := readApprovalRenewal(ctx, q, open, documents, summary); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

// judgePlanReview judges a step of POST /api/v2/artifacts/{id}/plan-reviews as recordPlanReview
// answers it: its writer, the document its path names, whether it is a plan, its owner, then the
// version the review names.
func (s *server) judgePlanReview(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	input := step.decoded.body.(createPlanReviewInput)
	if _, err := issueWriterOf(caller, input.Actor); err != nil {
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

// judgeDocumentRestore judges a step of POST /api/v2/artifacts/{id}/restores as restoreArtifact
// answers it: its writer (correctionActorOf), whose session parameter no planned step sends, then
// the refusal every restore of the artifact its path names answers.
func (s *server) judgeDocumentRestore(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	if _, err := correctionActorOf(caller.actor, caller.human, step.decoded.body.(actorInput).Actor, ""); err != nil {
		return nil, err
	}
	artifact, err := loadArtifactRowByID(ctx, q, step.path.PathValue("id"))
	if err != nil {
		return nil, err
	}
	return nil, restoreRefusal(artifact)
}

// judgeDocumentRemoval judges a step of DELETE /api/v2/artifacts/{id} as removeArtifact answers
// it: the person it acts for, whose session parameter no planned step sends, then the artifact as
// beginRemovalWrite reads it, read with no lock. A document an earlier build's delete marked is
// answered with nothing removed; any other is held to its open issue, to what its row reads and to
// what it holds (artifactIsUntouched), read with no room lock.
func (s *server) judgeDocumentRemoval(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	if err := routeScopeRefusal(caller.credential, routeScopeSet{model.ScopePerson}); err != nil {
		return nil, err
	}
	if _, err := actingPersonOf(caller.actor, ""); err != nil {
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
