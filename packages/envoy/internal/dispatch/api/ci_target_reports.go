package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/checkrunjob"
	"github.com/sjawhar/envoy/internal/dispatch/citarget"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
)

type ciTargetReportInput = citarget.TargetReportInput
type ciSelectionReportInput = citarget.SelectionReportInput
type ciReportStored struct {
	ID string `json:"id"`
}

func (s *server) recordCITargets(w http.ResponseWriter, r *http.Request) {
	// A present empty configuration is plain; an absent or null member is not.
	var input struct {
		ciTargetReportInput
		Configuration *string `json:"configuration"`
	}
	body, err := readJSONBody(r, &input, maxJSONRequestBytes, errJSONTooLarge)
	if err == nil && len(undeclaredMembers(&input, body)) > 0 {
		err = errorf(apicode.ResultInput, "target reports take observations only, not caller-selected identity")
	}
	if err == nil && (!resultCommitSHA.MatchString(input.Commit) || strings.TrimSpace(input.Unit) == "" || input.Configuration == nil || strings.TrimSpace(input.Invocation) == "") {
		err = errorf(apicode.ResultInput, "a target report names commit, unit, configuration and invocation")
	}
	if err == nil {
		if invalid := citarget.ValidateReport(input.Records, input.Summaries); invalid != nil {
			err = errorf(apicode.ResultInput, "%v", invalid)
		}
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	header, err := s.ciReportIdentity(r, input.Commit)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	header.Unit, header.Configuration, header.Invocation = input.Unit, citarget.ConfigurationKey(*input.Configuration), input.Invocation
	report := citarget.Report{Header: header, Records: input.Records, Summaries: input.Summaries}
	id, err := s.appendCITargetReport(r.Context(), r.PathValue("key"), report)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusCreated, ciReportStored{ID: id})
}

func (s *server) recordCISelection(w http.ResponseWriter, r *http.Request) {
	var input struct {
		ciSelectionReportInput
		Configuration *string `json:"configuration"`
	}
	body, err := readJSONBody(r, &input, maxJSONRequestBytes, errJSONTooLarge)
	if err == nil && len(undeclaredMembers(&input, body)) > 0 {
		err = errorf(apicode.ResultInput, "selection reports take observations only, not caller-selected identity")
	}
	if err == nil && (!resultCommitSHA.MatchString(input.Commit) || !resultCommitSHA.MatchString(input.Base) || !resultCommitSHA.MatchString(input.TestedTree) || input.Configuration == nil) {
		err = errorf(apicode.ResultInput, "a selection names commit, tested_tree, compared base and configuration")
	}
	// Empty arrays are an explicit empty set; an omitted or null set is
	// an incomplete snapshot, not evidence that no targets were reached.
	if err == nil && (input.Universe == nil || input.Reached == nil || input.NotSelected == nil) {
		err = errorf(apicode.ResultInput, "a selection names explicit universe, reached and not_selected arrays, even when empty")
	}
	if err == nil {
		if invalid := citarget.ValidateSelection(input.Universe, input.Reached, input.NotSelected); invalid != nil {
			err = errorf(apicode.ResultInput, "%v", invalid)
		}
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	header, err := s.ciReportIdentity(r, input.Commit)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if input.TestedTree != header.TestedTree {
		s.writeHandlerError(w, r, errorf(apicode.CommitNotTheRuns, "tested_tree is not the verified run's tested tree"))
		return
	}
	if err := s.verifyCISelectionBase(r.Context(), header, input.Base, input.ComparisonHead); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	header.ComparisonHead = input.ComparisonHead
	header.Configuration = citarget.ConfigurationKey(*input.Configuration)
	for index := range input.Universe {
		input.Universe[index].Label = citarget.NormalizeLabel(input.Universe[index].Label)
		input.Universe[index].Selected = slices.ContainsFunc(input.Reached, func(label string) bool { return citarget.NormalizeLabel(label) == input.Universe[index].Label })
	}
	id, err := s.appendCISelection(r.Context(), r.PathValue("key"), header, input.Base, input.Universe)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusCreated, ciReportStored{ID: id})
}

// ciReportIdentity reuses the Actions verifier, repository guard, event/base
// checks and workflow job mapper used by the YAML-check route. These routes do
// not require a .dispatch/spec check to name the producing job.
func (s *server) ciReportIdentity(r *http.Request, commit string) (citarget.Header, error) {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		return citarget.Header{}, err
	}
	credential := actor.Credential
	if credential == nil || !credential.ResultsOnly || credential.Actions == nil && credential.CI == nil {
		return citarget.Header{}, errorf(apicode.ResultsScopeRequired, "only a verified CI job's results token or GitHub Actions token writes target or selection observations")
	}
	if _, found, err := projectVisibility(r.Context(), s.deps.Store.Pool, r.PathValue("key")); err != nil {
		return citarget.Header{}, err
	} else if !found {
		return citarget.Header{}, errorf(apicode.CIReportProjectNotFound, "the CI report's project is not known")
	}
	if credential.CI != nil {
		return s.ciBrokerReportIdentity(r, commit, *credential.CI)
	}
	token := *credential.Actions
	caller, isCaller := oauthwire.WorkflowPath(token.WorkflowRef, token.Repository, token.Ref)
	workflow, isWorkflow := oauthwire.WorkflowPath(token.JobWorkflowRef, token.Repository, token.Ref)
	file, inWorkflows := strings.CutPrefix(workflow, ".github/workflows/")
	if !isCaller || !isWorkflow || !inWorkflows || file == "" || strings.Contains(file, "/") || !ciTargetProducer(caller, workflow, token.EventName) {
		return citarget.Header{}, errorf(apicode.WorkflowNotCI, "this event and entry/reusable workflow pair is not a target-report producer")
	}
	ctx := r.Context()
	isDefault, err := specresults.IsProjectsDefaultRepository(ctx, s.deps.Store.Pool, s.deps.Renames, r.PathValue("key"), token.Repository)
	if err != nil {
		return citarget.Header{}, err
	}
	if !isDefault {
		return citarget.Header{}, errorf(apicode.RepositoryNotTheProjects, "the verified run's repository is not this project's default repository")
	}
	reader := specresults.NewRepository(s.deps.GitHub, token.Repository)
	var merged []string
	review := token.EventName == "pull_request_review"
	if token.EventName == "pull_request" || review {
		merged, err = s.pullRequestBaseRefusal(ctx, reader, token)
		if err != nil {
			return citarget.Header{}, err
		}
	}
	run := oauthwire.Run{Repository: token.Repository, SHA: token.SHA, CheckRun: token.CheckRun}
	checkRun, err := s.specReads.CheckRun(ctx, reader, token.CheckRun)
	if err != nil {
		return citarget.Header{}, checkRunRefusal(err, run)
	}
	if commit != checkRun.HeadSHA {
		return citarget.Header{}, errorf(apicode.CommitNotTheCheckRuns, "the report commit is not the verified check run's head")
	}
	if token.EventName != "pull_request" && !review && checkRun.HeadSHA != token.SHA {
		return citarget.Header{}, errorf(apicode.CheckRunNotTheRuns, "the check run's head is not the verified run's tested tree")
	}
	if review && token.BaseRef == "" && (len(merged) != 2 || merged[1] != checkRun.HeadSHA) {
		return citarget.Header{}, errorf(apicode.TestedHeadNotTheCheckRuns, "the tested merge tree does not bind this check run's head")
	}
	jobs, err := s.specReads.JobsAt(ctx, reader, token.JobWorkflowSHA, workflow)
	if err != nil {
		return citarget.Header{}, githubReadRefusal(err, "the producing job's workflow", "which maps the verified check run", apicode.WorkflowNotShown, apicode.WorkflowUnreadable)
	}
	named := checkRun.Name
	if review {
		calling, readErr := s.specReads.CallerAt(ctx, reader, token.WorkflowSHA, caller)
		if readErr != nil {
			return citarget.Header{}, githubReadRefusal(readErr, "the entry workflow", "which maps the verified calling job", apicode.WorkflowNotShown, apicode.WorkflowUnreadable)
		}
		named, err = checkrunjob.CalledName(named, calling)
		if err != nil {
			return citarget.Header{}, errorf(apicode.CheckRunNoJob, "%v", err)
		}
	}
	job, err := checkrunjob.JobOf(named, jobs)
	if err != nil {
		return citarget.Header{}, errorf(apicode.CheckRunNoJob, "%v", err)
	}
	return citarget.Header{Repository: strings.ToLower(token.Repository), Commit: checkRun.HeadSHA, TestedTree: token.SHA, Job: job, JobName: checkRun.Name, JobURL: checkRun.HTMLURL, RunID: token.ID, RunAttempt: token.Attempt, CheckRunID: token.CheckRun, EventName: token.EventName, Ref: token.Ref, JobWorkflow: workflow}, nil
}

// ciTargetProducer is exactly the four existing workflow/event pairs. An
// inventoried producer outside them remains explicitly unreported.
func ciTargetProducer(entry, workflow, event string) bool {
	if entry == actionsResultWorkflow {
		return event == "pull_request" || event == "merge_group" || event == "schedule"
	}
	return entry == actionsReviewWorkflow && event == "pull_request_review"
}

func jsonBytes(value any) ([]byte, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("encode CI observations: %w", err)
	}
	return data, nil
}

func (s *server) appendCITargetReport(ctx context.Context, project string, report citarget.Report) (string, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	header, err := jsonBytes(report.Header)
	if err != nil {
		return "", err
	}
	lock := fmt.Sprintf("ci-target:%s:%d:%d:%d:%s:%s:%s", report.Repository, report.RunID, report.RunAttempt, report.CheckRunID, report.Unit, report.Configuration, report.Invocation)
	if _, err = tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended($1,0))`, lock); err != nil {
		return "", err
	}
	byTarget := map[string]*citarget.Report{}
	get := func(label string) *citarget.Report {
		label = citarget.NormalizeLabel(label)
		if byTarget[label] == nil {
			byTarget[label] = &citarget.Report{Records: []citarget.Record{}, Summaries: []citarget.Summary{}}
		}
		return byTarget[label]
	}
	for _, record := range report.Records {
		record.ID.Label = citarget.NormalizeLabel(record.ID.Label)
		target := get(record.ID.Label)
		target.Records = append(target.Records, record)
	}
	for _, summary := range report.Summaries {
		summary.Label = citarget.NormalizeLabel(summary.Label)
		target := get(summary.Label)
		target.Summaries = append(target.Summaries, summary)
	}
	var id string
	err = tx.QueryRow(ctx, `insert into ci_target_reports(project_key,repository,commit_sha,job,unit,bazel_configuration,run_id,run_attempt,check_run_id,invocation,header) values($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11) returning id::text`, project, report.Repository, report.Commit, report.Job, report.Unit, report.Configuration, report.RunID, report.RunAttempt, report.CheckRunID, report.Invocation, header).Scan(&id)
	if err != nil {
		return "", err
	}
	for label, target := range byTarget {
		records, err := jsonBytes(target.Records)
		if err != nil {
			return "", err
		}
		summaries, err := jsonBytes(target.Summaries)
		if err != nil {
			return "", err
		}
		var contradiction bool
		err = tx.QueryRow(ctx, `select exists(select 1 from ci_target_reports h join ci_target_rows r on r.report_id=h.id where h.repository=$1 and h.run_id=$2 and h.run_attempt=$3 and h.check_run_id=$4 and h.unit=$5 and h.bazel_configuration=$6 and h.invocation=$7 and r.target=$8 and (r.records<>$9::jsonb or r.summaries<>$10::jsonb))`, report.Repository, report.RunID, report.RunAttempt, report.CheckRunID, report.Unit, report.Configuration, report.Invocation, label, records, summaries).Scan(&contradiction)
		if err != nil {
			return "", err
		}
		if contradiction {
			return "", errorf(apicode.ResultContradicts, "target %s contradicts a previously recorded immutable invocation identity", label)
		}
		if _, err = tx.Exec(ctx, `insert into ci_target_rows(report_id,target,records,summaries) values($1::uuid,$2,$3,$4)`, id, label, records, summaries); err != nil {
			return "", err
		}
	}
	return id, tx.Commit(ctx)
}

func (s *server) appendCISelection(ctx context.Context, project string, header citarget.Header, base string, targets []citarget.SelectedTarget) (string, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	encoded, err := jsonBytes(header)
	if err != nil {
		return "", err
	}
	var id string
	if err = tx.QueryRow(ctx, `insert into ci_selection_reports(project_key,repository,commit_sha,base_sha,bazel_configuration,header) values($1,$2,$3,$4,$5,$6) returning id::text`, project, header.Repository, header.Commit, base, header.Configuration, encoded).Scan(&id); err != nil {
		return "", err
	}
	for _, target := range targets {
		tags, err := jsonBytes(target.Tags)
		if err != nil {
			return "", err
		}
		if _, err = tx.Exec(ctx, `insert into ci_selection_rows(report_id,target,selected,tags) values($1::uuid,$2,$3,$4)`, id, target.Label, target.Selected, tags); err != nil {
			return "", err
		}
	}
	return id, tx.Commit(ctx)
}
