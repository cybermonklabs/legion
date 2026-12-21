package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/cireports"
	"github.com/sjawhar/envoy/internal/dispatch/citarget"
)

const actionsReportDescription = "Only a verified GitHub Actions job writes a report. Dispatch obtains its repository, commit, run, attempt and job from the token and GitHub, not the body. A pull request into the default branch must have its head in the same repository. The repository's own ci.yaml may report on pull_request, merge_group, schedule or a push to refs/heads/automation/merge-bot/. A conflicting GitHub identity is refused permanently; 503 CHECK_RUN_UNREADABLE means Dispatch could not read the identity. "

func ciReportRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(more,
		resultInputInvalidRefusal, projectMissingRefusal, valuePastBoundRefusal,
		apicode.Refusal{Condition: apicode.CIReportCredentialRequired, Code: apicode.ResultsScopeRequired},
		apicode.Refusal{Condition: apicode.ActionsReportInvalidAudience, Code: apicode.ActionsTokenAudience},
		apicode.Refusal{Condition: apicode.ActionsReportExpiredToken, Code: apicode.ActionsTokenExpired},
		apicode.Refusal{Condition: apicode.ActionsReportInvalidToken, Code: apicode.ActionsTokenInvalid},
		apicode.Refusal{Condition: apicode.ActionsReportIssuerUnreadable, Code: apicode.ActionsIssuerUnavailable},
		apicode.Refusal{Condition: apicode.CIReportEventRefused, Code: apicode.RunEventRefused},
		apicode.Refusal{Condition: apicode.CIReportWorkflowRefused, Code: apicode.WorkflowNotCI},
		apicode.Refusal{Condition: apicode.CIReportRepositoryRefused, Code: apicode.RepositoryNotTheProjects},
		apicode.Refusal{Condition: apicode.CIReportRepositoryIDsDiffer, Code: apicode.RepositoryIDNotTheProjects},
		apicode.Refusal{Condition: apicode.CIReportRepositoryIDsMissing, Code: apicode.DefaultRepositoryIDsNotRecorded},
		apicode.Refusal{Condition: apicode.CIReportRepositoryIDsUnreadable, Code: apicode.RepositoryIDsUnreadable},
		apicode.Refusal{Condition: apicode.CIReportWrongBaseBranch, Code: apicode.PullRequestBaseNotDefault},
		apicode.Refusal{Condition: apicode.CIReportDefaultBranchNotShown, Code: apicode.DefaultBranchNotShown},
		apicode.Refusal{Condition: apicode.CIReportDefaultBranchUnreadable, Code: apicode.DefaultBranchUnreadable},
		apicode.Refusal{Condition: apicode.CIReportWrongCheckRunCommit, Code: apicode.CommitNotTheCheckRuns},
		apicode.Refusal{Condition: apicode.CIReportWrongCheckRun, Code: apicode.CheckRunNotTheRuns},
		apicode.Refusal{Condition: apicode.CIReportCheckRunNotShown, Code: apicode.CheckRunNotShown},
		apicode.Refusal{Condition: apicode.CIReportCheckRunUnreadable, Code: apicode.CheckRunUnreadable},
		apicode.Refusal{Condition: apicode.CIReportWorkflowNotShown, Code: apicode.WorkflowNotShown},
		apicode.Refusal{Condition: apicode.CIReportWorkflowUnreadable, Code: apicode.WorkflowUnreadable},
		apicode.Refusal{Condition: apicode.CIReportJobMissing, Code: apicode.CheckRunNoJob},
		apicode.Refusal{Condition: apicode.CIReportJobAmbiguous, Code: apicode.CheckRunTwoJobs},
		apicode.Refusal{Condition: apicode.CIReportJobNameShared, Code: apicode.CheckRunJobNameShared},
	)
}

type ciReportStored struct {
	ID string `json:"id"`
}

// A present empty configuration means plain; an absent or null configuration is invalid.
type ciTargetReportBody struct {
	citarget.TargetReportInput
	Configuration *string `json:"configuration" nullable:"false"`
}

type ciSelectionReportBody struct {
	citarget.SelectionReportInput
	Configuration *string `json:"configuration" nullable:"false"`
}

type ciTargetReportsQuery struct {
	Commit string `query:"commit"`
	Target string `query:"target"`
}

type ciTargetReports struct {
	Reports []cireports.TargetReport `json:"reports" nullable:"false"`
}

func (s *server) recordCITargets(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	input := v2Body[ciTargetReportBody](r)
	if err := validCITargetReport(input, v2BodyMembers(r)); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	header, _, err := s.ciReportIdentity(r, input.Commit)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := setCIReportMembers(&header, input.Members); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	header.Unit, header.Configuration, header.Invocation = input.Unit, *input.Configuration, input.Invocation
	id, err := cireports.AppendTarget(r.Context(), s.deps.Store.Pool, r.PathValue("key"), citarget.Report{
		Header: header, Records: input.Records, Summaries: input.Summaries,
	})
	s.writeCIReport(w, r, id, err)
}

func validCITargetReport(input ciTargetReportBody, members map[string]json.RawMessage) error {
	if hasUndeclaredReportMember[ciTargetReportBody](members) {
		return errorf(apicode.ResultInput, "target reports take observations only, not caller-selected identity")
	}
	if !resultCommitSHA.MatchString(input.Commit) || strings.TrimSpace(input.Unit) == "" || input.Configuration == nil || strings.TrimSpace(input.Invocation) == "" {
		return errorf(apicode.ResultInput, "a target report names commit, unit, configuration and invocation")
	}
	if invalid := citarget.ValidateReport(input.Records, input.Summaries); invalid != nil {
		return errorf(apicode.ResultInput, "%v", invalid)
	}
	if invalid := citarget.ValidateGroupMembers(input.Members, resultCommitSHA.MatchString); invalid != nil {
		return errorf(apicode.ResultInput, "%v", invalid)
	}
	return nil
}

func (s *server) recordCISelection(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	input := v2Body[ciSelectionReportBody](r)
	if err := validCISelectionReport(input, v2BodyMembers(r)); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	header, verified, err := s.ciReportIdentity(r, input.Commit)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if input.TestedTree != header.TestedTree {
		writeError(w, r, apicode.CommitNotTheRuns, "tested_tree is not the verified run's tested tree")
		return
	}
	if err := setCIReportMembers(&header, input.Members); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	switch header.EventName {
	case "pull_request":
		if input.ComparisonHead != "" {
			writeError(w, r, apicode.ResultInput, "a pull request selection has no comparison_head")
			return
		}
	case "merge_group":
		if !resultCommitSHA.MatchString(input.ComparisonHead) {
			writeError(w, r, apicode.ResultInput, "a merge group selection names a 40-hex comparison_head")
			return
		}
	default:
		if input.ComparisonHead != "" && !resultCommitSHA.MatchString(input.ComparisonHead) {
			writeError(w, r, apicode.ResultInput, "comparison_head must be a 40-hex commit when supplied")
			return
		}
	}
	if err := s.verifyCISelectionProducer(r.Context(), verified, header.Job, input.Producer.CheckRunID); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	header.ProducerJob, header.ProducerCheckRunID = selectionProducerJob, input.Producer.CheckRunID
	header.ComparisonHead, header.Configuration = input.ComparisonHead, *input.Configuration
	reached := make(map[string]struct{}, len(input.Reached))
	for _, label := range input.Reached {
		reached[citarget.NormalizeLabel(label)] = struct{}{}
	}
	targets := make([]citarget.SelectedTarget, 0, len(input.Universe))
	for _, target := range input.Universe {
		label := citarget.NormalizeLabel(target.Label)
		_, selected := reached[label]
		targets = append(targets, citarget.SelectedTarget{Label: label, Tags: target.Tags, Selected: selected})
	}
	id, err := cireports.AppendSelection(r.Context(), s.deps.Store.Pool, r.PathValue("key"), header, input.Base, targets)
	s.writeCIReport(w, r, id, err)
}

func setCIReportMembers(header *citarget.Header, members []citarget.GroupMember) error {
	if len(members) == 0 {
		return nil
	}
	if header.EventName != "push" || !strings.HasPrefix(header.Ref, "refs/heads/"+mergeBotStagingBranches) {
		return errorf(apicode.ResultInput, "only the merge bot's staging push reports group members")
	}
	header.Members = members
	return nil
}

func validCISelectionReport(input ciSelectionReportBody, members map[string]json.RawMessage) error {
	if hasUndeclaredReportMember[ciSelectionReportBody](members) {
		return errorf(apicode.ResultInput, "selection reports take observations only, not caller-selected identity")
	}
	if !resultCommitSHA.MatchString(input.Commit) || !resultCommitSHA.MatchString(input.Base) || !resultCommitSHA.MatchString(input.TestedTree) || input.Configuration == nil {
		return errorf(apicode.ResultInput, "a selection names commit, tested_tree, base and configuration")
	}
	// An empty array is an explicit empty set; omitted and null arrays prove nothing.
	if input.Universe == nil || input.Reached == nil || input.NotSelected == nil {
		return errorf(apicode.ResultInput, "a selection names explicit universe, reached and not_selected arrays, even when empty")
	}
	if input.Producer == nil || input.Producer.CheckRunID <= 0 {
		return errorf(apicode.ResultInput, "a selection names the check run of ci.yaml's targets job in producer.check_run_id")
	}
	if invalid := citarget.ValidateSelection(input.Universe, input.Reached, input.NotSelected); invalid != nil {
		return errorf(apicode.ResultInput, "%v", invalid)
	}
	if invalid := citarget.ValidateGroupMembers(input.Members, resultCommitSHA.MatchString); invalid != nil {
		return errorf(apicode.ResultInput, "%v", invalid)
	}
	return nil
}

func hasUndeclaredReportMember[T any](members map[string]json.RawMessage) bool {
	declared := membersDeclaredBy(reflect.TypeFor[T]())
	for member := range members {
		if !declaresMember(declared, member) {
			return true
		}
	}
	return false
}

func (s *server) writeCIReport(w http.ResponseWriter, r *http.Request, id string, err error) {
	var bound *cireports.BoundError
	var contradiction *cireports.ContradictionError
	switch {
	case err == nil:
		WriteJSON(w, http.StatusCreated, ciReportStored{ID: id})
	case errors.As(err, &bound):
		writeError(w, r, apicode.CapExceeded, bound.Error())
	case errors.As(err, &contradiction):
		writeError(w, r, apicode.ResultContradicts, contradiction.Error())
	default:
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) getCITargetReports(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) || !s.readsProjectOf(w, r, s.projectOfProject, errProjectNotFound()) {
		return
	}
	query := v2Query[ciTargetReportsQuery](r)
	commit, label := query.Commit, citarget.NormalizeLabel(query.Target)
	if !resultCommitSHA.MatchString(commit) || label == "" {
		writeError(w, r, apicode.ResultInput, "name a 40-hex commit and a Bazel target label")
		return
	}
	ctx := r.Context()
	pool := s.deps.Store.Pool
	project := r.PathValue("key")
	var repository string
	err := pool.QueryRow(ctx, `select coalesce(default_repo, '') from projects where key = $1`, project).Scan(&repository)
	if errors.Is(err, pgx.ErrNoRows) {
		err = errProjectNotFound()
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reports := []cireports.TargetReport{}
	if repository != "" {
		reports, err = cireports.TargetReportsAt(ctx, pool, project, repository, commit, label)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	WriteJSON(w, http.StatusOK, ciTargetReports{Reports: reports})
}
