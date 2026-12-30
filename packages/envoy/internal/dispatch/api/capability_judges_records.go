package api

import (
	"context"
	apiMoveContext "context"
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
)

var (
	_ = core.DeclareCapabilityJudge("PUT /api/v2/results/{id}/state", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&server{Server: apiMoveServer}).judgeResultRetraction(arg0, arg1, arg2, arg3)
	})
	_ = core.DeclareCapabilityJudge("POST /api/v2/issues/{key}/results", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&server{Server: apiMoveServer}).judgeResultRecord(arg0, arg1, arg2, arg3)
	})
	_ = core.DeclareCapabilityJudge("POST /api/v2/issues/{key}/result-carries", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&server{Server: apiMoveServer}).judgeResultCarry(arg0, arg1, arg2, arg3)
	})
	_ = core.DeclareCapabilityJudge("POST /api/v2/deploys", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&server{Server: apiMoveServer}).judgeDeploy(arg0, arg1, arg2, arg3)
	})
	_ = core.DeclareCapabilityJudge("POST /api/v2/projects", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&server{Server: apiMoveServer}).judgeProjectCreate(arg0, arg1, arg2, arg3)
	})
	_ = core.DeclareCapabilityJudge("POST /api/v2/projects/{key}/architecture-syncs", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&server{Server: apiMoveServer}).judgeArchitectureSync(arg0, arg1, arg2, arg3)
	})
	_ = core.DeclareCapabilityJudge("POST /api/v2/issues/{key}/handoffs", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&server{Server: apiMoveServer}).judgeIssueHandoff(arg0, arg1, arg2, arg3)
	}, core.JudgeReadsTargets)
	_ = core.DeclareCapabilityJudge("POST /api/v2/issues/{key}/lenses", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&server{Server: apiMoveServer}).judgeLensInvocation(arg0, arg1, arg2, arg3)
	})
)

func (s *server) judgeResultRetraction(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	body := step.Decoded.Body.(retractResultStateInput)
	writer, err := core.IssueWriterOf(ctx, q, caller, body.Actor)
	if err != nil {
		return nil, err
	}
	reasonSent := step.MemberSent("reason")
	body.Reason = retractionReason(body.Reason)
	if reasonSent {
		if err := retractionReasonRefusal(body.Reason); err != nil {
			return nil, err
		}
	}
	id := step.Path.PathValue("id")
	result, err := readRetractedResult(ctx, q, id)
	if err != nil {
		return nil, err
	}
	if err := refuseRetractionOfUncoveredCheck(ctx, q, caller.Project, result.CheckIssueKey); err != nil {
		return nil, err
	}
	if err := s.refuseRetractionBy(ctx, q, writer.Actor, caller.Credential.Holds(model.ScopePerson), result); err != nil {
		return nil, err
	}
	setter := false
	unchanged := retractionUnchangedBy(body, writer.Actor)
	_, err = repeatsStandingRetraction(ctx, q, id, func(standing model.CheckResultRetracted) bool {
		if !reasonSent {
			setter = apiform.IdentityOf(standing.Actor) == apiform.IdentityOf(writer.Actor)
			return false
		}
		return unchanged(standing)
	})
	if err != nil && setter {
		return core.RuleAtCallOf(apicode.ResultRetracted,
			"the caller retracted this result, and only the reason the call names says whether it repeats that retraction"), nil
	}
	return nil, err
}

func (s *server) judgeResultRecord(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	input := step.Decoded.Body.(core.CheckResultInput)
	if _, err := core.IssueWriterOf(ctx, q, caller, input.Actor); err != nil {
		return nil, err
	}
	if err := input.Refusal(); err != nil {
		return nil, err
	}
	key := step.Path.PathValue("key")
	check, checkErr := s.resolveResultCheckForStep(ctx, q, caller, key, input.Check)
	if checkErr != nil {
		return resultIndexAtCall(checkErr)
	}
	if err := refuseUncoveredCheck(ctx, q, caller.Project, check.IssueKey, input.Check); err != nil {
		return nil, err
	}
	if err := refuseHiddenResultCheck(ctx, q, caller.Project, check.IssueKey, input.Check); err != nil {
		return nil, err
	}
	if check.pin == 0 && check.approvedDocumentVersion == 0 {
		return core.RuleAtCallOf(apicode.CheckProvedByCI,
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
		event, modeErr := s.Deps.EventCIServing(ctx, q)
		if modeErr != nil {
			return nil, modeErr
		}
		if !event {
			_, _, problem := core.CiRecordReadInput(s.Deps.CIRecords,
				core.CheckStateHead{Repo: tested.Repo, Sha: tested.Head, PullRequests: tested.PullRequests})
			if problem != "" {
				if err := s.requireListenerCIAbsence(ctx, q, check, tested, core.HeadCIRecords{Problem: problem}); err != nil {
					return nil, err
				}
			}
		}
		if !event || !s.Deps.StoredCIEvidence() {
			return core.RuleAtCallOf(apicode.CheckProvedByCI,
				"the call verifies the CI job's absence through the listener's CI record or the configured external CI reader"), nil
		}
		if err := s.requireStoredCIAbsence(ctx, q, check, tested); err != nil {
			return nil, err
		}
		if err := refuseSupersededCIResult(ctx, q, check, tested.Repo, input.Commit); err != nil {
			return nil, err
		}
	}
	if !ci {
		lookup, err := s.lookUpResultCommit(ctx, q, check.IssueKey, s.resultCheckRepository(ctx, q, check.IssueKey), input.Commit)
		if err != nil {
			return nil, err
		}
		if lookup.asksGitHub {
			return core.RuleAtCallOf(apicode.ResultCommitUnknown, "GitHub answers whether a repository holds the commit, which only the call asks"), nil
		}
	}
	recordingOpen, checkOpen, openErr := issuesOpenForResult(ctx, q, key, check.IssueKey)
	if openErr != nil {
		return nil, openErr
	}
	if err := refuseResultOnClosedIssue(recordingOpen, checkOpen, check.BlockID, check.Attributes.When); err != nil {
		return nil, err
	}
	if err := refuseMissingNegativeControl(check.BlockID, core.ResultWrite{CheckResultInput: input}); err != nil {
		return nil, err
	}
	return nil, s.refuseResultScreenshots(ctx, q, key, check.IssueKey, input.Screenshots)
}

func (s *server) judgeResultCarry(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	body := step.Decoded.Body.(core.CarryCheckResultInput)
	input, err := body.ResultWrite(step.Decoded.Raw)
	if err != nil {
		return nil, err
	}
	if _, err := core.IssueWriterOf(ctx, q, caller, input.Actor); err != nil {
		return nil, err
	}
	if err := input.Refusal(); err != nil {
		return nil, err
	}
	key := step.Path.PathValue("key")
	check, err := s.resolveResultCheckForStep(ctx, q, caller, key, input.Check)
	if err != nil {
		return resultIndexAtCall(err)
	}
	if err := refuseUncoveredCheck(ctx, q, caller.Project, check.IssueKey, input.Check); err != nil {
		return nil, err
	}
	if check.pin == 0 && check.approvedDocumentVersion == 0 {
		if err := refuseHiddenResultCheck(ctx, q, caller.Project, check.IssueKey, input.Check); err != nil {
			return nil, err
		}
		return core.RuleAtCallOf(apicode.CheckProvedByCI,
			"the ci_check and subject of an unpinned check that no approved Verification version holds are live attributes, which only the call reads through the document service; they decide CHECK_PROVED_BY_CI and CHECK_CANNOT_BE_CARRIED"), nil
	}
	if err := refuseHiddenResultCheck(ctx, q, caller.Project, check.IssueKey, input.Check); err != nil {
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

func resultIndexAtCall(err error) (*core.RuleAtCall, error) {
	var refusal *apicode.Refused
	if errors.As(err, &refusal) && refusal.Code == apicode.BlockIndexOwed {
		return core.RuleAtCallOf(apicode.BlockIndexOwed,
			"the result write retries a check whose block index is owed, and only that retry determines whether the index is ready"), nil
	}
	return nil, err
}

func (s *server) resolveResultCheckForStep(ctx context.Context, q core.Queryer, caller core.RuleCaller, key, value string) (resolvedCheck, error) {
	if caller.Project == "" || core.ViewerReads(caller.Viewer, caller.Project) {
		return s.resolveCheckRows(ctx, q, key, caller.Project, value)
	}
	read, readErr := s.resolveCheckRows(core.WithStepViewer(ctx, caller.Actor, caller.Viewer), q, key, caller.Project, value)
	var readRefusal handlerRefusal
	if readErr != nil {
		readRefusal = s.handlerRefusalOf(nil, readErr)
		if readRefusal.status >= http.StatusInternalServerError {
			return resolvedCheck{}, readErr
		}
	}
	check, err := s.resolveCheckRows(ctx, q, key, caller.Project, value)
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
	return resolvedCheck{}, core.ErrStepTargetUnreadable
}

func (s *server) judgeDeploy(_ context.Context, _ core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	input := step.Decoded.Body.(deployInput)
	repo, err := deployRepository(input.Repo)
	if err != nil {
		return nil, err
	}
	if err := deployBuildRefusal(input.Program, input.Commit); err != nil {
		return nil, err
	}
	if err := s.Deps.DeployRecorderRows.Refusal(caller.Actor, repo, input.Program); err != nil {
		return nil, err
	}
	if err := deployProvenanceRefusal(input.Generation, input.ImageDigest); err != nil {
		return nil, err
	}
	if err := deployFingerprintRefusal(input.ConfigFingerprint); err != nil {
		return nil, err
	}
	if _, err := deployTimeOf(input.DeployedAt, s.Clock().Now().UTC()); err != nil {
		return nil, err
	}
	return core.RuleAtCallOf(apicode.DeployCommitUnknown,
		"GitHub answers whether the repository holds the commit, which only the call asks"), nil
}

func (s *server) judgeProjectCreate(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	input := step.Decoded.Body.(createProjectInput)
	writer, err := core.IssueWriterOf(ctx, q, caller, input.Actor)
	if err != nil {
		return nil, err
	}
	input = input.trimmed()
	if err := projectKeyRefusal(input.Key); err != nil {
		return nil, err
	}
	if step.MemberSent("name") {
		if err := projectNameRefusal(input.Name); err != nil {
			return nil, err
		}
	}
	candidate, err := projectDefaultAssigneeCandidate(writer.Actor, input.DefaultAssignee)
	if err != nil {
		return nil, err
	}
	return nil, projectCreateRefusal(access.ProjectRefusal(ctx, q, access.NewProject{Key: input.Key, DefaultAssignee: candidate}))
}

func (s *server) judgeArchitectureSync(ctx context.Context, q core.Queryer, _ core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	key := step.Path.PathValue("key")
	repos := step.Decoded.Body.(architectureSyncV2Input).Repos
	if len(repos) == 0 {
		return nil, projectSourcesRefusal(ctx, q, key)
	}
	_, err := namedArchitectureSources(ctx, q, key, repos)
	return nil, err
}

func (s *server) judgeIssueHandoff(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	if err := s.stepTargetsReadable(ctx, q, caller, step); err != nil {
		return nil, err
	}
	input := step.Decoded.Body.(createHandoffV2Input)
	if err := handoffPhaseRefusal(input.Phase); err != nil {
		return nil, err
	}
	author, err := core.SessionActorOf(ctx, q, caller.Actor, input.Actor)
	if err != nil {
		return nil, err
	}
	key := step.Path.PathValue("key")
	if _, err := handoffStepSession(caller.Actor, key, author, input.StepSession); err != nil {
		return nil, err
	}
	if step.MemberSent("body") {
		if _, err := handoffBodyText(input.Body); err != nil {
			return nil, err
		}
	}
	return nil, core.OpenOwnerRefusal(ctx, q, core.IssueOwner(key), core.RefusedWhenClosed)
}

func (s *server) judgeLensInvocation(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	input := step.Decoded.Body.(lensInvocationInput)
	if _, err := core.IssueWriterOf(ctx, q, caller, input.Actor); err != nil {
		return nil, err
	}
	if err := lensInvocationRefusal(input.Kind, input.On, input.Findings, core.ApiV2); err != nil {
		return nil, err
	}
	if _, err := graphstore.VisibilityFor(input.Visibility, caller.Actor); err != nil {
		return nil, err
	}
	key, reader := step.Path.PathValue("key"), boundReader(ctx, caller.Actor, caller.Viewer).Reader()
	invocation, err := readLensInvocation(ctx, q, reader, key, input)
	if err != nil {
		return nil, missingNodeUnreadable(err)
	}
	visibility, err := graphstore.VisibilityFor(invocation.visibility, caller.Actor)
	if err != nil {
		return nil, err
	}
	if err := core.ReasoningWriteRefusal(ctx, q, core.ReasoningWrite{Issue: key, Nodes: invocation.nodes, FarEnds: invocation.farEnds}); err != nil {
		return nil, err
	}
	for _, tuple := range invocation.nodes[0].Tuples {
		if err := graphstore.CheckTupleEnds(tuple); err != nil {
			return nil, err
		}
	}
	if invocation.on.Visibility == graphstore.VisibilityAuthor && visibility != graphstore.VisibilityAuthor {
		return core.RuleAtCallOf(apicode.VisibilityWiderThanParent,
			"the node the lens stands on is reserved for its author, and the store's write refuses a lens wider than it"), nil
	}
	return nil, nil
}

func missingNodeUnreadable(err error) error {
	var refusal *apicode.Refused
	if errors.As(err, &refusal) && refusal.Code.Status() == http.StatusNotFound {
		return core.ErrStepTargetUnreadable
	}
	return err
}
