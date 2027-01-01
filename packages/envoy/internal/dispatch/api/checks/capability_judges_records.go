package checks

import (
	"context"
	apiMoveContext "context"
	"errors"
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/checkkit"

	apiissues "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/apiform"
)

var (
	_ = core.DeclareCapabilityJudge("POST /api/v2/issues/{key}/results", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&Server{Server: apiMoveServer}).judgeResultRecord(arg0, arg1, arg2, arg3)
	})
	_ = core.DeclareCapabilityJudge("POST /api/v2/issues/{key}/result-carries", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&Server{Server: apiMoveServer}).judgeResultCarry(arg0, arg1, arg2, arg3)
	})

	_ = core.DeclareCapabilityJudge("POST /api/v2/projects/{key}/architecture-syncs", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&Server{Server: apiMoveServer}).judgeArchitectureSync(arg0, arg1, arg2, arg3)
	})
)

func (s *Server) JudgeResultRetraction(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	body := step.Decoded.Body.(RetractResultStateInput)
	writer, err := issuekit.IssueWriterOf(ctx, q, caller, body.Actor)
	if err != nil {
		return nil, err
	}
	reasonSent := step.MemberSent("reason")
	body.Reason = RetractionReason(body.Reason)
	if reasonSent {
		if err := RetractionReasonRefusal(body.Reason); err != nil {
			return nil, err
		}
	}
	id := step.Path.PathValue("id")
	result, err := ReadRetractedResult(ctx, q, id)
	if err != nil {
		return nil, err
	}
	if err := RefuseRetractionOfUncoveredCheck(ctx, q, caller.Project, result.CheckIssueKey); err != nil {
		return nil, err
	}
	if err := (&Server{Server: s.Server}).RefuseRetractionBy(ctx, q, writer.Actor, caller.Credential.Holds(model.ScopePerson), result); err != nil {
		return nil, err
	}
	setter := false
	unchanged := RetractionUnchangedBy(body, writer.Actor)
	_, err = RepeatsStandingRetraction(ctx, q, id, func(standing model.CheckResultRetracted) bool {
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

func (s *Server) judgeResultRecord(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	input := step.Decoded.Body.(checkkit.CheckResultInput)
	if _, err := issuekit.IssueWriterOf(ctx, q, caller, input.Actor); err != nil {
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
			_, _, problem := checkkit.CiRecordReadInput(s.Deps.CIRecords,
				checkkit.CheckStateHead{Repo: tested.Repo, Sha: tested.Head, PullRequests: tested.PullRequests})
			if problem != "" {
				if err := (&apiissues.Server{Server: s.Server}).RequireListenerCIAbsence(ctx, q, check, tested, checkkit.HeadCIRecords{Problem: problem}); err != nil {
					return nil, err
				}
			}
		}
		if !event || !s.Deps.StoredCIEvidence() {
			return core.RuleAtCallOf(apicode.CheckProvedByCI,
				"the call verifies the CI job's absence through the listener's CI record or the configured external CI reader"), nil
		}
		if err := apiissues.Of(s.Server).RequireStoredCIAbsence(ctx, q, check, tested); err != nil {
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
	if err := apiissues.RefuseMissingNegativeControl(check.BlockID, checkkit.ResultWrite{CheckResultInput: input}); err != nil {
		return nil, err
	}
	return nil, (&apiissues.Server{Server: s.Server}).RefuseResultScreenshots(ctx, q, key, check.IssueKey, input.Screenshots)
}

func (s *Server) judgeResultCarry(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	body := step.Decoded.Body.(checkkit.CarryCheckResultInput)
	input, err := body.ResultWrite(step.Decoded.Raw)
	if err != nil {
		return nil, err
	}
	writer, err := issuekit.IssueWriterOf(ctx, q, caller, input.Actor)
	if err != nil {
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
	if _, err := (&apiissues.Server{Server: s.Server}).PrepareResultCarry(ctx, q, key, writer.Actor, check, &input); err != nil {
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

func (s *Server) resolveResultCheckForStep(ctx context.Context, q core.Queryer, caller core.RuleCaller, key, value string) (apiissues.ResolvedCheck, error) {
	if caller.Project.Key() == "" || caller.Viewer.Reads(caller.Project.Key()) {
		return (&apiissues.Server{Server: s.Server}).ResolveCheckRows(ctx, q, key, caller.Project, value)
	}
	read, readErr := (&apiissues.Server{Server: s.Server}).ResolveCheckRows(core.WithHeldViewer(ctx, caller.Viewer), q, key, caller.Project, value)
	var readRefusal requestkit.HandlerRefusal
	if readErr != nil {
		readRefusal = requestkit.Of(s.Server).HandlerRefusalOf(nil, readErr)
		if readRefusal.Status >= http.StatusInternalServerError {
			return apiissues.ResolvedCheck{}, readErr
		}
	}
	check, err := (&apiissues.Server{Server: s.Server}).ResolveCheckRows(ctx, q, key, caller.Project, value)
	if readErr == nil && err == nil && read.CheckBlockRef == check.CheckBlockRef {
		return check, nil
	}
	if err != nil {
		refusal := requestkit.Of(s.Server).HandlerRefusalOf(nil, err)
		if refusal.Status >= http.StatusInternalServerError {
			return apiissues.ResolvedCheck{}, err
		}
		if readErr != nil && refusal == readRefusal {
			return apiissues.ResolvedCheck{}, readErr
		}
	}
	return apiissues.ResolvedCheck{}, core.ErrStepTargetUnreadable
}

func (s *Server) judgeArchitectureSync(ctx context.Context, q core.Queryer, _ core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	key := step.Path.PathValue("key")
	repos := step.Decoded.Body.(ArchitectureSyncV2Input).Repos
	if len(repos) == 0 {
		return nil, projectSourcesRefusal(ctx, q, key)
	}
	_, err := NamedArchitectureSources(ctx, q, key, repos)
	return nil, err
}
