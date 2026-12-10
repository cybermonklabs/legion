package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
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
	if !s.requireAuthenticated(w, r) {
		return
	}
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
		s.writeAuthenticationError(w, r, err)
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
	if !s.requireAuthenticated(w, r) {
		return
	}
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
		s.writeAuthenticationError(w, r, err)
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
	reached := make(map[string]bool, len(input.Reached))
	for _, label := range input.Reached {
		reached[citarget.NormalizeLabel(label)] = true
	}
	targets := make([]citarget.SelectedTarget, 0, len(input.Universe))
	for _, target := range input.Universe {
		label := citarget.NormalizeLabel(target.Label)
		targets = append(targets, citarget.SelectedTarget{Label: label, Tags: target.Tags, Selected: reached[label]})
	}
	id, err := s.appendCISelection(r.Context(), r.PathValue("key"), header, input.Base, targets)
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
	if !isCaller || !isWorkflow || !inWorkflows || file == "" || strings.Contains(file, "/") || !ciTargetProducer(caller, token.EventName) {
		return citarget.Header{}, errorf(apicode.WorkflowNotCI, "this event and entry/reusable workflow pair is not a target-report producer")
	}
	ctx := r.Context()
	if err := s.requireDefaultRepository(ctx, r.PathValue("key"), token.Repository); err != nil {
		return citarget.Header{}, err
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
	var job string
	if review {
		calling, readErr := s.specReads.CallerAt(ctx, reader, token.WorkflowSHA, caller)
		if readErr != nil {
			return citarget.Header{}, githubReadRefusal(readErr, "the entry workflow", "which maps the verified calling job", apicode.WorkflowNotShown, apicode.WorkflowUnreadable)
		}
		job, err = checkrunjob.JobOfCalled(checkRun.Name, calling, jobs)
	} else {
		job, err = checkrunjob.JobOf(checkRun.Name, jobs)
	}
	if err != nil {
		return citarget.Header{}, errorf(checkRunJobErrorCode(err), "%v", err)
	}
	return citarget.Header{Repository: strings.ToLower(token.Repository), Commit: checkRun.HeadSHA, TestedTree: token.SHA, Job: job, JobName: checkRun.Name, JobURL: checkRun.HTMLURL, RunID: token.ID, RunAttempt: token.Attempt, CheckRunID: token.CheckRun, EventName: token.EventName, Ref: token.Ref, JobWorkflow: workflow}, nil
}

// ciTargetProducer is exactly the four existing workflow/event pairs. An
// inventoried producer outside them remains explicitly unreported.
func ciTargetProducer(entry, event string) bool {
	if entry == actionsResultWorkflow {
		return event == "pull_request" || event == "merge_group" || event == "schedule"
	}
	return entry == actionsReviewWorkflow && event == "pull_request_review"
}

func (s *server) requireDefaultRepository(ctx context.Context, project, repository string) error {
	isDefault, err := specresults.IsProjectsDefaultRepository(ctx, s.deps.Store.Pool, s.deps.Renames, project, repository)
	if err != nil {
		return err
	}
	if !isDefault {
		return errorf(apicode.RepositoryNotTheProjects, "the verified run's repository is not this project's default repository")
	}
	return nil
}

// appendCITargetReport stores one atomic target batch. It takes the commit's target-capacity
// lock (lockCICapacity), then the invocation's lock: every target writer takes both in that
// order, and the selection writer takes only a capacity lock of its own, so no two writers wait
// on each other in a cycle. Under them it refuses a contradiction of the invocation's immutable
// identity, then a batch that would store any target's row past MaxTargetRows at the commit
// under the run's repository name. That refusal stores none of the batch's rows and commits a
// permanent overflow mark, under the same name, for every target the batch carried.
func (s *server) appendCITargetReport(ctx context.Context, project string, report citarget.Report) (string, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	header, err := encodeJSON(report.Header)
	if err != nil {
		return "", err
	}
	if err := lockCICapacity(ctx, tx, "ci-target-capacity", report.Repository, report.Commit); err != nil {
		return "", err
	}
	lock := fmt.Sprintf("ci-target:%s:%d:%d:%d:%s:%s:%s", report.Repository, report.RunID, report.RunAttempt, report.CheckRunID, report.Unit, report.Configuration, report.Invocation)
	if _, err = tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended($1,0))`, lock); err != nil {
		return "", err
	}
	byTarget := map[string]*citarget.Report{}
	get := func(label string) *citarget.Report {
		if byTarget[label] == nil {
			byTarget[label] = &citarget.Report{Records: []citarget.Record{}, Summaries: []citarget.Summary{}}
		}
		return byTarget[label]
	}
	// The canonical spelling is what the contradiction check below compares, as validation and
	// derivation compare it.
	for _, record := range report.Records {
		record = record.Canonical()
		target := get(record.ID.Label)
		target.Records = append(target.Records, record)
	}
	for _, summary := range report.Summaries {
		summary = summary.Canonical()
		target := get(summary.Label)
		target.Summaries = append(target.Summaries, summary)
	}
	labels := make([]string, 0, len(byTarget))
	for label := range byTarget {
		labels = append(labels, label)
	}
	slices.Sort(labels)
	records, summaries := make([]string, 0, len(labels)), make([]string, 0, len(labels))
	for _, label := range labels {
		target := byTarget[label]
		encodedRecords, err := encodeJSON(target.Records)
		if err != nil {
			return "", err
		}
		encodedSummaries, err := encodeJSON(target.Summaries)
		if err != nil {
			return "", err
		}
		records = append(records, string(encodedRecords))
		summaries = append(summaries, string(encodedSummaries))
	}
	var contradiction string
	err = tx.QueryRow(ctx, `select r.target from ci_target_reports h
		join ci_target_rows r on r.report_id=h.id
		join unnest($8::text[],$9::jsonb[],$10::jsonb[]) as n(target,records,summaries) on n.target=r.target
		where h.repository=$1 and h.run_id=$2 and h.run_attempt=$3 and h.check_run_id=$4
			and h.unit=$5 and h.bazel_configuration=$6 and h.invocation=$7
			and (r.records<>n.records or r.summaries<>n.summaries)
		order by r.target limit 1`, report.Repository, report.RunID, report.RunAttempt, report.CheckRunID, report.Unit, report.Configuration, report.Invocation, labels, records, summaries).Scan(&contradiction)
	if err == nil {
		return "", errorf(apicode.ResultContradicts, "target %s contradicts a previously recorded immutable invocation identity", contradiction)
	}
	if err != pgx.ErrNoRows {
		return "", err
	}
	// Each batch adds one row for each target it carries, identical retries included.
	var full string
	var held int
	err = tx.QueryRow(ctx, `select r.target,count(*) from ci_target_reports h
		join ci_target_rows r on r.report_id=h.id and r.target=any($3::text[])
		where h.commit_sha=$2 and lower(h.repository)=lower($1)
		group by r.target having count(*)>=$4
		order by r.target limit 1`, report.Repository, report.Commit, labels, citarget.MaxTargetRows).Scan(&full, &held)
	if err == nil {
		if _, err := tx.Exec(ctx, `insert into ci_report_overflow(kind,repository,commit_sha,target)
			select 'target',$1,$2,n.target from unnest($3::text[]) as n(target)
			on conflict do nothing`, report.Repository, report.Commit, labels); err != nil {
			return "", err
		}
		if err := tx.Commit(ctx); err != nil {
			return "", err
		}
		return "", errorf(apicode.CapExceeded, "target %s at commit %s already holds %d stored rows, the per-target report bound of %d; the whole batch was refused, and each of its %d targets is marked over the bound at that commit", full, report.Commit, held, citarget.MaxTargetRows, len(labels))
	}
	if err != pgx.ErrNoRows {
		return "", err
	}
	var id string
	err = tx.QueryRow(ctx, `insert into ci_target_reports(project_key,repository,commit_sha,job,unit,bazel_configuration,run_id,run_attempt,check_run_id,invocation,header) values($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11) returning id::text`, project, report.Repository, report.Commit, report.Job, report.Unit, report.Configuration, report.RunID, report.RunAttempt, report.CheckRunID, report.Invocation, header).Scan(&id)
	if err != nil {
		return "", err
	}
	if _, err = tx.Exec(ctx, `insert into ci_target_rows(report_id,target,records,summaries)
		select $1::uuid,n.target,n.records,n.summaries from unnest($2::text[],$3::jsonb[],$4::jsonb[]) as n(target,records,summaries)`, id, labels, records, summaries); err != nil {
		return "", err
	}
	return id, tx.Commit(ctx)
}

// appendCISelection stores one complete selection snapshot. Under the commit's
// selection-capacity lock it refuses a report that would store the commit's selection report
// past MaxSelectionReports under the run's repository name. That refusal stores nothing of the
// report and commits the commit's permanent overflow mark under the same name.
func (s *server) appendCISelection(ctx context.Context, project string, header citarget.Header, base string, targets []citarget.SelectedTarget) (string, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	encoded, err := encodeJSON(header)
	if err != nil {
		return "", err
	}
	if err := lockCICapacity(ctx, tx, "ci-selection-capacity", header.Repository, header.Commit); err != nil {
		return "", err
	}
	var held int
	if err = tx.QueryRow(ctx, `select count(*) from ci_selection_reports h
		where h.commit_sha=$2 and lower(h.repository)=lower($1)`, header.Repository, header.Commit).Scan(&held); err != nil {
		return "", err
	}
	if held >= citarget.MaxSelectionReports {
		if _, err := tx.Exec(ctx, `insert into ci_report_overflow(kind,repository,commit_sha,target)
			values('selection',$1,$2,'') on conflict do nothing`, header.Repository, header.Commit); err != nil {
			return "", err
		}
		if err := tx.Commit(ctx); err != nil {
			return "", err
		}
		return "", errorf(apicode.CapExceeded, "commit %s already holds %d stored selection reports, the per-commit selection bound of %d; this report was refused whole, and the commit is marked over the bound", header.Commit, held, citarget.MaxSelectionReports)
	}
	var id string
	if err = tx.QueryRow(ctx, `insert into ci_selection_reports(project_key,repository,commit_sha,base_sha,bazel_configuration,header) values($1,$2,$3,$4,$5,$6) returning id::text`, project, header.Repository, header.Commit, base, header.Configuration, encoded).Scan(&id); err != nil {
		return "", err
	}
	labels, selected, tags := make([]string, 0, len(targets)), make([]bool, 0, len(targets)), make([]string, 0, len(targets))
	for _, target := range targets {
		encodedTags, err := encodeJSON(target.Tags)
		if err != nil {
			return "", err
		}
		labels, selected, tags = append(labels, target.Label), append(selected, target.Selected), append(tags, string(encodedTags))
	}
	if _, err = tx.Exec(ctx, `insert into ci_selection_rows(report_id,target,selected,tags)
		select $1::uuid,n.target,n.selected,n.tags from unnest($2::text[],$3::bool[],$4::jsonb[]) as n(target,selected,tags)`, id, labels, selected, tags); err != nil {
		return "", err
	}
	return id, tx.Commit(ctx)
}

// lockCICapacity takes the transaction's advisory lock on one stored bound at one commit. kind
// names the bound, and repository is the name GitHub gave the verified run, in lower case. It is
// never put through the rename pairs: a run's repository is never renamed, and the name a process
// accepted is its own current name (specresults.IsProjectsDefaultRepository), so every process
// that accepts a name takes this one lock for it, whatever pairs its boot read, and counts the
// rows stored under that name alone.
func lockCICapacity(ctx context.Context, tx pgx.Tx, kind, repository, commit string) error {
	_, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended($1,0))`, kind+":"+strings.ToLower(repository)+":"+commit)
	return err
}
