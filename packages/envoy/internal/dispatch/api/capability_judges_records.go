package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var (
	_ = declareCapabilityJudge("PUT /api/v2/results/{id}/state", (*server).judgeResultRetraction)
	_ = declareCapabilityJudge("POST /api/v2/issues/{key}/results", (*server).judgeResultRecord)
	_ = declareCapabilityJudge("POST /api/v2/issues/{key}/result-carries", (*server).judgeResultCarry)
	_ = declareCapabilityJudge("POST /api/v2/deploys", (*server).judgeDeploy)
	_ = declareCapabilityJudge("POST /api/v2/projects", (*server).judgeProjectCreate)
	_ = declareCapabilityJudge("POST /api/v2/projects/{key}/architecture-syncs", (*server).judgeArchitectureSync)
	_ = declareCapabilityJudge("POST /api/v2/issues/{key}/handoffs", (*server).judgeIssueHandoff)
	_ = declareCapabilityJudge("POST /api/v2/issues/{key}/lenses", (*server).judgeLensInvocation, readsBodyTargets((*server).lensBodyTargetsHeld))
)

func (s *server) judgeResultRetraction(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	body := step.decoded.body.(retractResultStateInput)
	writer, err := issueWriterOf(caller, body.Actor)
	if err != nil {
		return nil, err
	}
	reasonSent := step.memberSent("reason")
	body.Reason = retractionReason(body.Reason)
	if reasonSent {
		if err := retractionReasonRefusal(body.Reason); err != nil {
			return nil, err
		}
	}
	id := step.path.PathValue("id")
	result, err := readRetractedResult(ctx, q, id)
	if err != nil {
		return nil, err
	}
	if err := refuseRetractionOfUncoveredCheck(ctx, q, caller.project, result.CheckIssueKey); err != nil {
		return nil, err
	}
	if err := s.refuseRetractionBy(ctx, q, writer.actor, caller.credential.Holds(model.ScopePerson), result); err != nil {
		return nil, err
	}
	setter := false
	unchanged := retractionUnchangedBy(body, writer.actor)
	_, err = resultRetractionRefusal(ctx, q, id, func(standing model.CheckResultRetracted) bool {
		if !reasonSent {
			setter = actorIdentity(standing.Actor) == actorIdentity(writer.actor)
			return false
		}
		return unchanged(standing)
	})
	if err != nil && setter {
		return ruleAtCallOf(apicode.ResultRetracted,
			"the caller retracted this result, and only the reason the call names says whether it repeats that retraction"), nil
	}
	return nil, err
}

func (s *server) judgeResultRecord(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	input := step.decoded.body.(checkResultInput)
	if _, err := issueWriterOf(caller, input.Actor); err != nil {
		return nil, err
	}
	if err := input.refusal(); err != nil {
		return nil, err
	}
	key := step.path.PathValue("key")
	check, checkErr := s.resolveResultCheckForStep(ctx, q, caller, key, input.Check)
	if checkErr != nil {
		return nil, checkErr
	}
	if err := refuseUncoveredCheck(ctx, q, caller.project, check.IssueKey, input.Check); err != nil {
		return nil, err
	}
	if err := refuseHiddenResultCheck(ctx, q, caller.project, check.IssueKey, input.Check); err != nil {
		return nil, err
	}
	if check.pin == 0 && check.approvedDocumentVersion == 0 {
		return ruleAtCallOf(apicode.CheckProvedByCI,
			"the ci_check of an unpinned check that no approved Verification version holds is the check block's live attribute, which only the call reads through the document service"), nil
	}
	ci, ciErr := isCIResultCheck(ctx, q, check)
	if ciErr != nil {
		return nil, ciErr
	}
	if ci {
		tested, subjectErr := s.resultCISubject(ctx, q, check, input.Commit)
		if subjectErr != nil {
			return nil, subjectErr
		}
		event, modeErr := s.deps.eventCIServing(ctx, q)
		if modeErr != nil {
			return nil, modeErr
		}
		if !event {
			_, _, problem := ciRecordReadInput(s.deps.CIRecords,
				checkStateHead{repo: tested.repo, sha: tested.head, pullRequests: tested.pullRequests})
			if problem != "" {
				if err := s.requireListenerCIAbsence(ctx, q, check, tested, headCIRecords{problem: problem}); err != nil {
					return nil, err
				}
			}
		}
		if !event || !s.deps.storedCIEvidence() {
			return ruleAtCallOf(apicode.CheckProvedByCI,
				"the call verifies the CI job's absence through the listener's CI record or the configured external CI reader"), nil
		}
		if err := s.requireStoredCIAbsence(ctx, q, check, tested); err != nil {
			return nil, err
		}
		if err := refuseSupersededCIResult(ctx, q, check, tested.repo, input.Commit); err != nil {
			return nil, err
		}
	}
	if !ci {
		lookup, err := s.lookUpResultCommit(ctx, q, check.IssueKey, s.resultCheckRepository(ctx, q, check.IssueKey), input.Commit)
		if err != nil {
			return nil, err
		}
		if lookup.asksGitHub {
			return ruleAtCallOf(apicode.ResultCommitUnknown, "GitHub answers whether a repository holds the commit, which only the call asks"), nil
		}
	}
	recordingOpen, checkOpen, openErr := issuesOpenForResult(ctx, q, key, check.IssueKey)
	if openErr != nil {
		return nil, openErr
	}
	if err := refuseResultOnClosedIssue(recordingOpen, checkOpen, check.BlockID, check.Attributes.When); err != nil {
		return nil, err
	}
	if err := refuseMissingNegativeControl(check.BlockID, resultWrite{checkResultInput: input}); err != nil {
		return nil, err
	}
	return nil, s.refuseResultScreenshots(ctx, q, key, check.IssueKey, input.Screenshots)
}

func (s *server) judgeResultCarry(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	body := step.decoded.body.(carryCheckResultInput)
	input, err := body.resultWrite(step.decoded.raw)
	if err != nil {
		return nil, err
	}
	if _, err := issueWriterOf(caller, input.Actor); err != nil {
		return nil, err
	}
	if err := input.refusal(); err != nil {
		return nil, err
	}
	key := step.path.PathValue("key")
	check, err := s.resolveResultCheckForStep(ctx, q, caller, key, input.Check)
	if err != nil {
		return nil, err
	}
	if err := refuseUncoveredCheck(ctx, q, caller.project, check.IssueKey, input.Check); err != nil {
		return nil, err
	}
	if check.pin == 0 && check.approvedDocumentVersion == 0 {
		if err := refuseHiddenResultCheck(ctx, q, caller.project, check.IssueKey, input.Check); err != nil {
			return nil, err
		}
		return ruleAtCallOf(apicode.CheckProvedByCI,
			"the ci_check and subject of an unpinned check that no approved Verification version holds are live attributes, which only the call reads through the document service; they decide CHECK_PROVED_BY_CI and CHECK_CANNOT_BE_CARRIED"), nil
	}
	if err := refuseHiddenResultCheck(ctx, q, caller.project, check.IssueKey, input.Check); err != nil {
		return nil, err
	}
	recordingOpen, checkOpen, err := issuesOpenForResult(ctx, q, key, check.IssueKey)
	if err != nil {
		return nil, err
	}
	if _, err := s.prepareResultCarry(ctx, q, check, &input); err != nil {
		return nil, err
	}
	if err := refuseResultOnClosedIssue(recordingOpen, checkOpen, check.BlockID, check.Attributes.When); err != nil {
		return nil, err
	}
	if err := refuseMissingNegativeControl(check.BlockID, input); err != nil {
		return nil, err
	}
	return nil, s.refuseResultScreenshots(ctx, q, key, check.IssueKey, input.Screenshots)
}

func (s *server) resolveResultCheckForStep(ctx context.Context, q queryer, caller ruleCaller, key, value string) (resolvedCheck, error) {
	if caller.project == "" || viewerReads(caller.viewer, caller.project) {
		return s.resolveCheckRows(ctx, q, key, caller.project, value)
	}
	read, readErr := s.resolveCheckRows(withHeldViewer(ctx, caller.viewer), q, key, caller.project, value)
	var readRefusal handlerRefusal
	if readErr != nil {
		readRefusal = s.handlerRefusalOf(nil, readErr)
		if readRefusal.status >= http.StatusInternalServerError {
			return resolvedCheck{}, readErr
		}
	}
	check, err := s.resolveCheckRows(ctx, q, key, caller.project, value)
	if readErr == nil && err == nil && read.checkBlockRef == check.checkBlockRef {
		return check, nil
	}
	if err != nil {
		refusal := s.handlerRefusalOf(nil, err)
		if refusal.status >= http.StatusInternalServerError {
			return resolvedCheck{}, err
		}
		if readErr != nil && refusal == readRefusal {
			return resolvedCheck{}, readErr
		}
	}
	return resolvedCheck{}, errStepTargetUnreadable
}

func (s *server) judgeDeploy(_ context.Context, _ queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	input := step.decoded.body.(deployInput)
	repo, err := deployRepository(input.Repo)
	if err != nil {
		return nil, err
	}
	if err := deployBuildRefusal(input.Program, input.Commit); err != nil {
		return nil, err
	}
	if err := s.deps.DeployRecorderRows.refusal(caller.actor, repo, input.Program); err != nil {
		return nil, err
	}
	if err := deployProvenanceRefusal(input.Generation, input.ImageDigest); err != nil {
		return nil, err
	}
	if err := deployFingerprintRefusal(input.ConfigFingerprint); err != nil {
		return nil, err
	}
	if _, err := deployTimeOf(input.DeployedAt, s.clock().Now().UTC()); err != nil {
		return nil, err
	}
	return ruleAtCallOf(apicode.DeployCommitUnknown,
		"GitHub answers whether the repository holds the commit, which only the call asks"), nil
}

func (s *server) judgeProjectCreate(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	input := step.decoded.body.(createProjectInput)
	writer, err := issueWriterOf(caller, input.Actor)
	if err != nil {
		return nil, err
	}
	input = input.trimmed()
	if step.memberSent("key") {
		if err := projectKeyRefusal(input.Key); err != nil {
			return nil, err
		}
	}
	if step.memberSent("name") {
		if err := projectNameRefusal(input.Name); err != nil {
			return nil, err
		}
	}
	candidate, err := projectDefaultAssigneeCandidate(writer.actor, input.DefaultAssignee)
	if err != nil {
		return nil, err
	}
	if !step.memberSent("key") {
		return ruleAtCallOf(apicode.ProjectExists, "key names the project, which the check leaves out"), nil
	}
	if err := heldProjectKeyRefusal(ctx, q, input.Key); err != nil {
		return nil, err
	}
	_, err = access.OwnerAllowedRead(ctx, q, candidate)
	return nil, projectDefaultAssigneeRefusal(err)
}

func (s *server) judgeArchitectureSync(ctx context.Context, q queryer, _ ruleCaller, step ruleStep) (*ruleAtCall, error) {
	key := step.path.PathValue("key")
	repos := step.decoded.body.(architectureSyncV2Input).Repos
	if len(repos) == 0 {
		return nil, projectSourcesRefusal(ctx, q, key)
	}
	_, err := namedArchitectureSources(ctx, q, key, repos)
	return nil, err
}

func (s *server) judgeIssueHandoff(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	if err := handoffCallerRefusal(caller.human); err != nil {
		return nil, err
	}
	input := step.decoded.body.(createHandoffV2Input)
	if step.memberSent("phase") {
		if err := handoffPhaseRefusal(input.Phase); err != nil {
			return nil, err
		}
	}
	author, err := sessionActorOf(caller.actor, input.Actor)
	if err != nil {
		return nil, err
	}
	key := step.path.PathValue("key")
	if _, err := handoffStepSession(caller.actor, key, author, input.StepSession); err != nil {
		return nil, err
	}
	if step.memberSent("body") {
		if _, err := handoffBodyText(input.Body); err != nil {
			return nil, err
		}
	}
	return nil, openOwnerRefusal(ctx, q, issueOwner(key), refusedWhenClosed)
}

func (s *server) judgeLensInvocation(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	input := step.decoded.body.(lensInvocationInput)
	if _, err := issueWriterOf(caller, input.Actor); err != nil {
		return nil, err
	}
	var kind, on *string
	if step.memberSent("kind") {
		kind = &input.Kind
	}
	if step.memberSent("on") {
		on = &input.On
	}
	if err := lensInvocationRefusal(kind, on, input.Findings, apiV2); err != nil {
		return nil, err
	}
	if _, err := graphstore.VisibilityFor(input.Visibility, caller.actor); err != nil {
		return nil, err
	}
	key, reader := step.path.PathValue("key"), caller.actor.Recorded()
	if on == nil {
		return ruleAtCallOf(apicode.NodeGone, "on names the node the lens is invoked on, which the check leaves out"), nil
	}
	if kind == nil {
		if _, _, err := findWrittenNode(ctx, q, reader, key, input.On); err != nil {
			return nil, err
		}
		return ruleAtCallOf(apicode.InvalidPointer, "kind names the lens's kind, which the check leaves out"), nil
	}
	invocation, err := readLensInvocation(ctx, q, reader, key, input)
	if err != nil {
		return nil, err
	}
	visibility, err := graphstore.VisibilityFor(invocation.visibility, caller.actor)
	if err != nil {
		return nil, err
	}
	if err := reasoningWriteRefusal(ctx, q, reasoningWrite{issue: key, nodes: invocation.nodes, farEnds: invocation.farEnds}); err != nil {
		return nil, err
	}
	if invocation.on.Visibility == graphstore.VisibilityAuthor && visibility != graphstore.VisibilityAuthor {
		return ruleAtCallOf(apicode.VisibilityWiderThanParent,
			"the node the lens stands on is reserved for its author, and the store's write refuses a lens wider than it"), nil
	}
	return nil, nil
}

func (s *server) lensBodyTargetsHeld(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (bool, error) {
	input := step.decoded.body.(lensInvocationInput)
	key, reader := step.path.PathValue("key"), caller.actor.Recorded()
	if !blankText(input.On) {
		_, _, err := findWrittenNode(ctx, q, reader, key, input.On)
		if held, err := bodyNodeHeld(err); err != nil || !held {
			return false, err
		}
	}
	if input.TriggeredBy != nil {
		_, _, err := findEndUnderIssue(ctx, q, reader, key, *input.TriggeredBy)
		return bodyNodeHeld(err)
	}
	return true, nil
}

func bodyNodeHeld(err error) (bool, error) {
	var refusal *apiError
	if errors.As(err, &refusal) {
		return refusal.code.Status() != http.StatusNotFound, nil
	}
	return err == nil, err
}
