package api

import (
	"context"
	apiMoveContext "context"
	"errors"
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	apiaccess "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/checks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	apidelivery "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
	apiissues "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/apiform"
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
	body := step.Decoded.Body.(checks.RetractResultStateInput)
	writer, err := core.IssueWriterOf(ctx, q, caller, body.Actor)
	if err != nil {
		return nil, err
	}
	reasonSent := step.MemberSent("reason")
	body.Reason = checks.RetractionReason(body.Reason)
	if reasonSent {
		if err := checks.RetractionReasonRefusal(body.Reason); err != nil {
			return nil, err
		}
	}
	id := step.Path.PathValue("id")
	result, err := checks.ReadRetractedResult(ctx, q, id)
	if err != nil {
		return nil, err
	}
	if err := checks.RefuseRetractionOfUncoveredCheck(ctx, q, caller.Project, result.CheckIssueKey); err != nil {
		return nil, err
	}
	if err := (&checks.Server{Server: s.Server}).RefuseRetractionBy(ctx, q, writer.Actor, caller.Credential.Holds(model.ScopePerson), result); err != nil {
		return nil, err
	}
	setter := false
	unchanged := checks.RetractionUnchangedBy(body, writer.Actor)
	_, err = checks.RepeatsStandingRetraction(ctx, q, id, func(standing model.CheckResultRetracted) bool {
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
	if err := apiissues.RefuseUncoveredCheck(ctx, q, caller.Project, check.IssueKey, input.Check); err != nil {
		return nil, err
	}
	if err := apiissues.RefuseHiddenResultCheck(ctx, q, caller.Project, check.IssueKey, input.Check); err != nil {
		return nil, err
	}
	if check.Pin == 0 && check.ApprovedDocumentVersion == 0 {
		return core.RuleAtCallOf(apicode.CheckProvedByCI,
			"the ci_check of an unpinned check that no approved Verification version holds is the check block's live attribute, which only the call reads through the document service"), nil
	}
	ci, ciErr := apiissues.IsCIResultCheck(ctx, q, check)
	if ciErr != nil {
		return nil, ciErr
	}
	if ci {
		tested, subjectErr := (&apiissues.Server{Server: s.Server}).ResultCISubject(ctx, q, check, input.Commit)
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
				if err := (&apiissues.Server{Server: s.Server}).RequireListenerCIAbsence(ctx, q, check, tested, core.HeadCIRecords{Problem: problem}); err != nil {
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
		if err := apiissues.RefuseSupersededCIResult(ctx, q, check, tested.Repo, input.Commit); err != nil {
			return nil, err
		}
	}
	if !ci {
		lookup, err := (&apiissues.Server{Server: s.Server}).LookUpResultCommit(ctx, q, check.IssueKey, (&apiissues.Server{Server: s.Server}).ResultCheckRepository(ctx, q, check.IssueKey), input.Commit)
		if err != nil {
			return nil, err
		}
		if lookup.AsksGitHub {
			return core.RuleAtCallOf(apicode.ResultCommitUnknown, "GitHub answers whether a repository holds the commit, which only the call asks"), nil
		}
	}
	recordingOpen, checkOpen, openErr := apiissues.IssuesOpenForResult(ctx, q, key, check.IssueKey)
	if openErr != nil {
		return nil, openErr
	}
	if err := apiissues.RefuseResultOnClosedIssue(recordingOpen, checkOpen, check.BlockID, check.Attributes.When); err != nil {
		return nil, err
	}
	if err := apiissues.RefuseMissingNegativeControl(check.BlockID, core.ResultWrite{CheckResultInput: input}); err != nil {
		return nil, err
	}
	return nil, (&apiissues.Server{Server: s.Server}).RefuseResultScreenshots(ctx, q, key, check.IssueKey, input.Screenshots)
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
	if err := apiissues.RefuseUncoveredCheck(ctx, q, caller.Project, check.IssueKey, input.Check); err != nil {
		return nil, err
	}
	if check.Pin == 0 && check.ApprovedDocumentVersion == 0 {
		if err := apiissues.RefuseHiddenResultCheck(ctx, q, caller.Project, check.IssueKey, input.Check); err != nil {
			return nil, err
		}
		return core.RuleAtCallOf(apicode.CheckProvedByCI,
			"the ci_check and subject of an unpinned check that no approved Verification version holds are live attributes, which only the call reads through the document service; they decide CHECK_PROVED_BY_CI and CHECK_CANNOT_BE_CARRIED"), nil
	}
	if err := apiissues.RefuseHiddenResultCheck(ctx, q, caller.Project, check.IssueKey, input.Check); err != nil {
		return nil, err
	}
	recordingOpen, checkOpen, err := apiissues.IssuesOpenForResult(ctx, q, key, check.IssueKey)
	if err != nil {
		return nil, err
	}
	if _, err := (&apiissues.Server{Server: s.Server}).PrepareResultCarry(ctx, q, check, &input); err != nil {
		return nil, err
	}
	if err := apiissues.RefuseResultOnClosedIssue(recordingOpen, checkOpen, check.BlockID, check.Attributes.When); err != nil {
		return nil, err
	}
	if err := apiissues.RefuseMissingNegativeControl(check.BlockID, input); err != nil {
		return nil, err
	}
	return nil, (&apiissues.Server{Server: s.Server}).RefuseResultScreenshots(ctx, q, key, check.IssueKey, input.Screenshots)
}

func resultIndexAtCall(err error) (*core.RuleAtCall, error) {
	var refusal *apicode.Refused
	if errors.As(err, &refusal) && refusal.Code == apicode.BlockIndexOwed {
		return core.RuleAtCallOf(apicode.BlockIndexOwed,
			"the result write retries a check whose block index is owed, and only that retry determines whether the index is ready"), nil
	}
	return nil, err
}

func (s *server) resolveResultCheckForStep(ctx context.Context, q core.Queryer, caller core.RuleCaller, key, value string) (apiissues.ResolvedCheck, error) {
	if caller.Project == "" || caller.Viewer.Reads(caller.Project) {
		return (&apiissues.Server{Server: s.Server}).ResolveCheckRows(ctx, q, key, caller.Project, value)
	}
	read, readErr := (&apiissues.Server{Server: s.Server}).ResolveCheckRows(core.WithHeldViewer(ctx, caller.Viewer), q, key, caller.Project, value)
	var readRefusal handlerRefusal
	if readErr != nil {
		readRefusal = s.handlerRefusalOf(nil, readErr)
		if readRefusal.status >= http.StatusInternalServerError {
			return apiissues.ResolvedCheck{}, readErr
		}
	}
	check, err := (&apiissues.Server{Server: s.Server}).ResolveCheckRows(ctx, q, key, caller.Project, value)
	if readErr == nil && err == nil && read.CheckBlockRef == check.CheckBlockRef {
		return check, nil
	}
	if err != nil {
		refusal := s.handlerRefusalOf(nil, err)
		if refusal.status >= http.StatusInternalServerError {
			return apiissues.ResolvedCheck{}, err
		}
		if readErr != nil && refusal == readRefusal {
			return apiissues.ResolvedCheck{}, readErr
		}
	}
	return apiissues.ResolvedCheck{}, core.ErrStepTargetUnreadable
}

func (s *server) judgeDeploy(_ context.Context, _ core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	input := step.Decoded.Body.(apidelivery.DeployInput)
	repo, err := apidelivery.DeployRepository(input.Repo)
	if err != nil {
		return nil, err
	}
	if err := apidelivery.DeployBuildRefusal(input.Program, input.Commit); err != nil {
		return nil, err
	}
	if err := s.Deps.DeployRecorderRows.Refusal(caller.Actor, repo, input.Program); err != nil {
		return nil, err
	}
	if err := apidelivery.DeployProvenanceRefusal(input.Generation, input.ImageDigest); err != nil {
		return nil, err
	}
	if err := apidelivery.DeployFingerprintRefusal(input.ConfigFingerprint); err != nil {
		return nil, err
	}
	if _, err := apidelivery.DeployTimeOf(input.DeployedAt, s.Clock().Now().UTC()); err != nil {
		return nil, err
	}
	return core.RuleAtCallOf(apicode.DeployCommitUnknown,
		"GitHub answers whether the repository holds the commit, which only the call asks"), nil
}

func (s *server) judgeProjectCreate(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	input := step.Decoded.Body.(apiaccess.CreateProjectInput)
	writer, err := core.IssueWriterOf(ctx, q, caller, input.Actor)
	if err != nil {
		return nil, err
	}
	input = input.Trimmed()
	if err := apiaccess.ProjectKeyRefusal(input.Key); err != nil {
		return nil, err
	}
	if step.MemberSent("name") {
		if err := apiaccess.ProjectNameRefusal(input.Name); err != nil {
			return nil, err
		}
	}
	candidate, err := apiaccess.ProjectDefaultAssigneeCandidate(writer.Actor, input.DefaultAssignee)
	if err != nil {
		return nil, err
	}
	return nil, apiaccess.ProjectCreateRefusal(access.ProjectRefusal(ctx, q, access.NewProject{Key: input.Key, DefaultAssignee: candidate}))
}

func (s *server) judgeArchitectureSync(ctx context.Context, q core.Queryer, _ core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	key := step.Path.PathValue("key")
	repos := step.Decoded.Body.(checks.ArchitectureSyncV2Input).Repos
	if len(repos) == 0 {
		return nil, projectSourcesRefusal(ctx, q, key)
	}
	_, err := checks.NamedArchitectureSources(ctx, q, key, repos)
	return nil, err
}

func (s *server) judgeIssueHandoff(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	if err := s.stepTargetsReadable(ctx, q, caller, step); err != nil {
		return nil, err
	}
	input := step.Decoded.Body.(apiissues.CreateHandoffV2Input)
	if err := apiissues.HandoffPhaseRefusal(input.Phase); err != nil {
		return nil, err
	}
	author, err := core.SessionActorOf(ctx, q, caller.Actor, input.Actor)
	if err != nil {
		return nil, err
	}
	key := step.Path.PathValue("key")
	if _, err := apiissues.HandoffStepSession(caller.Actor, key, author, input.StepSession); err != nil {
		return nil, err
	}
	if step.MemberSent("body") {
		if _, err := apiissues.HandoffBodyText(input.Body); err != nil {
			return nil, err
		}
	}
	return nil, core.OpenOwnerRefusal(ctx, q, core.IssueOwner(key), core.RefusedWhenClosed)
}

func (s *server) judgeLensInvocation(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	input := step.Decoded.Body.(apiissues.LensInvocationInput)
	if _, err := core.IssueWriterOf(ctx, q, caller, input.Actor); err != nil {
		return nil, err
	}
	if err := apiissues.LensInvocationRefusal(input.Kind, input.On, input.Findings, core.ApiV2); err != nil {
		return nil, err
	}
	if _, err := graphstore.VisibilityFor(input.Visibility, caller.Actor); err != nil {
		return nil, err
	}
	key, reader := step.Path.PathValue("key"), boundReader(ctx, caller.Actor, caller.Viewer).Reader()
	invocation, err := apiissues.ReadLensInvocation(ctx, q, reader, key, input)
	if err != nil {
		return nil, missingNodeUnreadable(err)
	}
	visibility, err := graphstore.VisibilityFor(invocation.Visibility, caller.Actor)
	if err != nil {
		return nil, err
	}
	if err := core.ReasoningWriteRefusal(ctx, q, core.ReasoningWrite{Issue: key, Nodes: invocation.Nodes, FarEnds: invocation.FarEnds}); err != nil {
		return nil, err
	}
	for _, tuple := range invocation.Nodes[0].Tuples {
		if err := graphstore.CheckTupleEnds(tuple); err != nil {
			return nil, err
		}
	}
	if invocation.On.Visibility == graphstore.VisibilityAuthor && visibility != graphstore.VisibilityAuthor {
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
