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
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// ciTargetAnswer derives a target check at head with the canonical target/case outcome
// calculation, reading the stored evidence one commit at a time (ciTargetEvidence) inside one
// read-only repeatable-read transaction, so every commit of the walk is read from one snapshot.
// It makes no GitHub job read. The outer CI reader has already selected the same repository/head
// as comparison.
func (s *server) ciTargetAnswer(ctx context.Context, check model.CheckBlock, head delivery.NewestHead, words lineWords) (*model.CheckCI, *model.CheckResult, error) {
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
	result := &model.CheckResult{ID: id, IssueKey: check.IssueKey, CheckIssueKey: check.IssueKey, CheckArtifactID: check.ArtifactID, CheckBlockID: check.BlockID, CheckVersion: check.Version, CheckSHA256: check.SHA256, Role: ciResultRole, Surface: check.Surface, Run: source, Observed: answer.Detail + "\n" + ci.Line, CommitSHA: head.HeadSHA, NegativeControl: check.NegativeControl, Verdict: answer.State, Screenshots: []string{}, Actor: model.Actor{Kind: ciResultActorKind, ID: "github-actions"}, CreatedAt: recordedAt}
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
