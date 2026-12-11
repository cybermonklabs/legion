package api

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/citarget"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// ciTargetResultsDescription is what GET /api/v1/issues/{key}/results says of a check that
// carries ci_target: how ciTargetAnswer and citarget.Derive derive it from the stored reports,
// and what its ci and its derived result hold.
var ciTargetResultsDescription = routeDescriptionNumbers.Sprintf("A check that carries ci_target names one absolute Bazel test target, never a pattern; ci_test, which requires it, names one exact reported case, and ci_config, which requires it too, one exact set of declared --config names other than ci. Each is served as written, but a blank ci_config, which selects no configuration, is left out; the rules read the label in Bazel's main-repository spelling. "+
	"ci_target excludes ci_check and keeps the other rules of a check CI proves, and a check with ci_target that does not meet them, or already holds a recorded result, reads as an ordinary check. "+
	"Dispatch reads no check run for such a check and never takes a job's conclusion as its outcome: it derives the check at each head from the target observations and selection snapshots stored through POST /api/v1/projects/{key}/ci-targets and POST /api/v1/projects/{key}/ci-selections. "+
	"The read walks the target's evidence one commit at a time, from the head back through explicit nonselection links alone, at most %d of them (citarget.MaxBaseLinks), inside one read-only repeatable-read transaction, so every commit is read from one snapshot. "+
	"Each commit's read takes every stored row of the target under the head repository's name, at most %d target rows and %d selection rows by the writers' bounds, and that commit's overflow marks, drops none and keeps only the current commit's rows, so one derivation reads at most %d × %d rows. "+
	"Within one (repository, commit, job, unit, bazel_configuration, target) the report of the highest verified check-run ID is the newest, across workflow runs and reruns; a run attempt and the order reports arrived in decide nothing. "+
	"Final Bazel retries are folded within each configured run and shard, apart from CI attempts, an effective failure takes precedence, and external reuse is refused. "+
	"A failure is explained by the failing report of the greatest (check_run_id, report_id). "+
	"At one head the selection report of the highest check-run ID, for each configuration the check accepts, decides whether the target was selected and which base it names; equally new reports that disagree give no base. "+
	"An older selection report decides nothing, its graph tags included: only the newest selection rows of each configuration, and the effective target reports of each commit the walk reads, mark a target external. "+
	"A report at the head decides whatever a selection report says. "+
	"At a commit with a target's overflow mark, a stored newest failure still fails at the head and denies a borrowed pass at a base; otherwise the commit gives no pass, with a reason naming the bound, its value and the commit. "+
	"At a commit with a selection overflow mark, no nonselection there permits a base, and a report at the head still decides. "+
	"An exact case passes only where, in each configured Bazel run, exactly one shard holds the case's one terminal pass; a failing copy anywhere fails.\n\n"+
	"For a target check, ci.run and ci.target are the target the check selects, never a job's name, and ci.test is its case. At a head, case is target_pass, target_fail or target_no_result; no_head, read_failed and not_derived_at read as for a job check. "+
	"ci names the immediate base in selection_base and, where it is a further ancestor, the terminal source commit in source_commit, the effective records' execution kinds (executed, reused-local or reused-remote) in execution, the deciding job in job_name and job_url with its run_id, run_attempt and check_run_id, and the target reports used as evidence in reports. "+
	"line is - Check <id> (before_merge): <state> at <sha>, from Bazel target <label>, followed by its case, configuration, selection base, terminal source and execution kinds where they apply, then the detail's words; with no result it is - Check <id> (before_merge): Bazel target <label> has no result (<case>). "+
	"The label and case keep all their words or the line says the Bazel target the check names instead, and a configuration none of whose words may stand reads the set the check names. "+
	"A passing or failing head contributes a derived result whose id is ci-run:target:<check run id>:<document>:<block>:<repository>:<head>: as a job check's id names its check run, it names the deciding report's verified check run, so an identical delivery retry derives the same result, though the explaining report may change, and a newer check run derives another. "+
	"Its run names the target with its case, configuration, base, source and execution kinds, observed is the detail and the line, actor is {kind: github_app, id: github-actions}, and created_at is when the deciding report was stored. "+
	"A read at a cut derives no target result, so no observation written after the cut reaches it.",
	citarget.MaxBaseLinks, citarget.MaxTargetRows, citarget.MaxSelectionReports, citarget.MaxBaseLinks+1, citarget.MaxTargetRows+citarget.MaxSelectionReports)

// ciTargetAnswer derives a target check at head with the canonical target/case outcome
// calculation, reading the stored evidence one commit at a time (ciTargetEvidence) inside one
// read-only repeatable-read transaction, so every commit of the walk is read from one snapshot.
// It makes no GitHub job read. The outer CI reader has already selected the same repository/head
// as comparison.
func (s *server) ciTargetAnswer(ctx context.Context, check displaymodel.CheckBlock, head delivery.NewestHead, words lineWords) (*model.CheckCI, *displaymodel.CheckResult, error) {
	attributes := docs.CheckAttributesOfBlock(check)
	label, test := attributes.CITarget, attributes.CITest
	configuration := citarget.ConfigurationKey(attributes.CIConfig)
	var answer citarget.Answer
	var recordedAt time.Time
	err := pgx.BeginTxFunc(ctx, s.deps.Store.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		evidence := s.ciTargetEvidence(tx, head.Repo, label)
		var err error
		answer, err = citarget.Derive(func(commit string) (citarget.Evidence, error) { return evidence.at(ctx, commit) }, head.HeadSHA, label, test, configuration)
		// A pass or a fail is decided at the last commit the walk read, whose times evidence holds.
		recordedAt = evidence.recorded[answer.ReportID]
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	// Run is the proof the check selects, its target, on every path of a target check
	// (ciUnconcluded's too); the deciding job stays in JobName, JobURL and the run identities.
	ci := &model.CheckCI{Run: label, State: answer.State, Case: "target_" + answer.State, Detail: answer.Detail, Commit: head.HeadSHA, Repo: head.Repo, Target: label, Test: test, Execution: answer.Execution, SelectionBase: answer.Base, SourceCommit: answer.SourceCommit, JobName: answer.JobName, JobURL: answer.JobURL, RunID: answer.RunID, RunAttempt: answer.RunAttempt, CheckRunID: answer.CheckRunID, Reports: answer.Evidence}
	source := "Bazel target " + label
	if test != "" {
		source += fmt.Sprintf(" case %q", test)
	}
	lineSource := ciTargetOfLine(source, words)
	if configuration != "" {
		source += "; configuration " + configuration
		public := words.cut(words.keepThrough(configuration, len(configuration)))
		if public == "" {
			public = "the set the check names"
		}
		lineSource += "; configuration " + public
	}
	if answer.Base != "" {
		source += "; selection base " + answer.Base
		lineSource += "; selection base " + answer.Base
	}
	// The terminal source is named only where it is a further ancestor than the immediate base.
	if answer.SourceCommit != "" && answer.SourceCommit != head.HeadSHA && answer.SourceCommit != answer.Base {
		source += "; terminal source " + answer.SourceCommit
		lineSource += "; terminal source " + answer.SourceCommit
	}
	if len(answer.Execution) > 0 {
		execution := strings.Join(answer.Execution, ", ")
		source += "; " + execution
		lineSource += "; " + execution
	}
	ci.Line = fmt.Sprintf("- Check %s (%s): %s at %s, from %s.", check.BlockID, check.When, answer.State, head.HeadSHA, lineSource)
	if detail := words.cut(words.keepThrough(answer.Detail, checkResultReadingRunes)); detail != "" {
		ci.Line += " " + detail
	}
	if answer.State != model.CIStatePass && answer.State != model.CIStateFail {
		return ci, nil, nil
	}
	// Prefix compatibility is intentional. As a job check's derived result is named by its check
	// run, a target's is named by the deciding report's verified check run, qualified by the
	// check and head, never by one report's append-only id: an identical delivery retry derives
	// the same result, and a newer check run another one. A target label never takes a job
	// name's place.
	id := ciResultIDPrefix + "target:" + strconv.FormatInt(answer.CheckRunID, 10) + ":" + check.ArtifactID + ":" + check.BlockID + ":" + head.Repo + ":" + head.HeadSHA
	ci.Result = id
	result := &displaymodel.CheckResult{ID: id, IssueKey: check.IssueKey, CheckIssueKey: check.IssueKey, CheckArtifactID: check.ArtifactID, CheckBlockID: check.BlockID, CheckVersion: check.Version, CheckSHA256: check.SHA256, Role: ciResultRole, Surface: check.Surface, Run: source, Observed: answer.Detail + "\n" + ci.Line, CommitSHA: head.HeadSHA, NegativeControl: check.NegativeControl, Verdict: answer.State, Screenshots: []string{}, Actor: model.Actor{Kind: ciResultActorKind, ID: "github-actions"}, CreatedAt: recordedAt}
	return ci, result, nil
}

// ciTargetOfLine applies the same all-or-nothing name rule as ciRunOfLine.
// A partial label or case is not the identity the check's author selected.
func ciTargetOfLine(source string, words lineWords) string {
	fields := strings.Fields(source)
	for _, word := range fields {
		if words.drops(word) {
			return "the Bazel target the check names"
		}
	}
	return strings.Join(fields, " ")
}

// targetEvidence reads one target's stored evidence, one commit at a time, in one repository's
// scope, through one snapshot transaction. recorded holds the storage times of the reports of the
// commit read last, and nothing of any earlier commit.
type targetEvidence struct {
	tx         pgx.Tx
	repository string
	label      string
	recorded   map[string]time.Time
}

// ciTargetEvidence is the evidence of label for the head of repository. Only the requested head's
// repository, a mutable scope a pull request names, is resolved to its current name
// (refs.Renames.Canonical). Stored report headers, selection headers and overflow marks keep the
// repository GitHub named their verified run by, which is never renamed, since a run under a former
// name is a run of another repository (specresults.IsProjectsDefaultRepository). So each is matched
// by that exact name, without case, and keeps its own attribution; no other repository's rows are
// read. The writers hold each accepted name to MaxTargetRows report rows of a target and
// MaxSelectionReports selection reports at a commit, under one lock of that name whatever rename
// pairs a process read, so each commit's read is bounded whole and nothing it reads is dropped.
func (s *server) ciTargetEvidence(tx pgx.Tx, repository, label string) *targetEvidence {
	return &targetEvidence{tx: tx, repository: strings.ToLower(s.deps.Renames.Canonical(repository)), label: citarget.NormalizeLabel(label), recorded: map[string]time.Time{}}
}

// targetEvidenceRead is one commit's evidence of one target: its report rows, its selection rows
// and the commit's overflow marks for it, each matched by the repository's exact name.
const targetEvidenceRead = `
select 'report',h.header || jsonb_build_object('id',h.id::text,'records',r.records,'summaries',r.summaries),h.recorded_at
from ci_target_reports h join ci_target_rows r on r.report_id=h.id and r.target=$3
where h.commit_sha=$2 and lower(h.repository)=$1
union all
select 'selection',jsonb_build_object('repository',h.repository,'commit',h.commit_sha,'base',h.base_sha,'configuration',h.bazel_configuration,'check_run_id',coalesce((h.header->>'check_run_id')::bigint,0),'targets',jsonb_build_array(jsonb_build_object('label',r.target,'selected',r.selected,'tags',r.tags))),h.recorded_at
from ci_selection_reports h join ci_selection_rows r on r.report_id=h.id and r.target=$3
where h.commit_sha=$2 and lower(h.repository)=$1
union all
select m.kind||'_overflow',null,m.recorded_at from ci_report_overflow m
where m.commit_sha=$2 and lower(m.repository)=$1 and (m.kind='selection' or m.target=$3)`

// at is the target's evidence at commit.
func (e *targetEvidence) at(ctx context.Context, commit string) (citarget.Evidence, error) {
	clear(e.recorded)
	rows, err := e.tx.Query(ctx, targetEvidenceRead, e.repository, commit, e.label)
	if err != nil {
		return citarget.Evidence{}, fmt.Errorf("read target evidence at %s: %w", commit, err)
	}
	defer rows.Close()
	var evidence citarget.Evidence
	for rows.Next() {
		var kind string
		var data []byte
		var at time.Time
		if err := rows.Scan(&kind, &data, &at); err != nil {
			return citarget.Evidence{}, err
		}
		switch kind {
		case "report":
			var report citarget.Report
			if err := json.Unmarshal(data, &report); err != nil {
				return citarget.Evidence{}, err
			}
			e.recorded[report.ID] = at
			evidence.Reports = append(evidence.Reports, report)
		case "selection":
			var selection citarget.Selection
			if err := json.Unmarshal(data, &selection); err != nil {
				return citarget.Evidence{}, err
			}
			evidence.Selections = append(evidence.Selections, selection)
		case "target_overflow":
			evidence.TargetOverflow = true
		case "selection_overflow":
			evidence.SelectionOverflow = true
		}
	}
	return evidence, rows.Err()
}
