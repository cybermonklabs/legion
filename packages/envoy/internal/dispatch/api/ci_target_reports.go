package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/citarget"
)

type ciTargetReportInput = citarget.TargetReportInput
type ciSelectionReportInput = citarget.SelectionReportInput
type ciReportStored struct {
	ID string `json:"id"`
}

// ciReportStoreDescription is what the descriptions of both report routes say of the name their
// rows and marks are stored under, the lock each bound is checked under, and what a rollback
// leaves. It is one definition for the reason commentPartiesDescription is: the two rows state
// one rule.
const ciReportStoreDescription = "Rows and overflow marks keep the repository name GitHub gave the verified run, compared without case, and nothing renames it: GitHub names a renamed repository's runs by its new name, so a run under a former name is a run of another repository (specresults.IsProjectsDefaultRepository). " +
	"Each writer checks its bound under a transaction advisory lock of the bound, that name in lower case and the commit, taken before the target writer's invocation lock, so concurrent writes cannot pass a bound; every process that accepts a name takes that one lock and counts that name's rows alone, whatever rename pairs it read at boot. " +
	"The results read resolves only the requested head's repository, which a pull request names, to its current name, and matches stored reports, selection reports and marks by that exact name, so a former name's evidence, marks and bounds never reach the current repository's result. " +
	"An overflow mark is written once and never removed. " +
	"No retention deletes a report: reports remain append-only, and a binary rollback leaves their tables and rows, the marks included, in place."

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
	header, _, err := s.ciReportIdentity(r, input.Commit)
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
	if err == nil && (input.Producer == nil || input.Producer.CheckRunID <= 0) {
		err = errorf(apicode.ResultInput, "a selection names its producer, ci.yaml's changes job, by that job's own check run in producer.check_run_id")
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
	header, verified, err := s.ciReportIdentity(r, input.Commit)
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
	producerJob, err := s.verifyCISelectionProducer(r.Context(), verified, input.Producer.CheckRunID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	header.ProducerJob = producerJob
	header.ProducerCheckRunID = input.Producer.CheckRunID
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

// ciReportIdentity is the reporting identity of a target or selection report at commit, taken
// from the verified CI run alone, and that run. A GitHub Actions token's run is verified as the
// YAML-check route verifies it (verifyActionsRun), and a broker results token's from GitHub's run
// attempt and tested merge (verifyBrokerReportRun); either check run maps to its job as that
// route maps it (verifiedJob). These routes do not require a .dispatch/spec check to name the
// producing job. A project that does not exist is 404 PROJECT_NOT_FOUND, a refusal of the
// registered route's resource, never the router's NOT_FOUND.
func (s *server) ciReportIdentity(r *http.Request, commit string) (citarget.Header, *verifiedRun, error) {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		return citarget.Header{}, nil, err
	}
	credential := actor.Credential
	if credential == nil || !credential.ResultsOnly || credential.Actions == nil && credential.CI == nil {
		return citarget.Header{}, nil, errorf(apicode.ResultsScopeRequired, "only a verified CI job's results token or GitHub Actions token writes target or selection observations")
	}
	ctx, project := r.Context(), r.PathValue("key")
	if _, found, err := projectVisibility(ctx, s.deps.Store.Pool, project); err != nil {
		return citarget.Header{}, nil, err
	} else if !found {
		return citarget.Header{}, nil, errProjectNotFound()
	}
	var verified verifiedRun
	if credential.CI != nil {
		verified, err = s.verifyBrokerReportRun(ctx, project, commit, *credential.CI)
	} else {
		verified, err = s.verifyActionsRun(ctx, project, *credential.Actions, commit)
	}
	if err != nil {
		return citarget.Header{}, nil, err
	}
	job, _, err := s.verifiedJob(ctx, &verified)
	if err != nil {
		return citarget.Header{}, nil, err
	}
	return verified.header(job), &verified, nil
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
