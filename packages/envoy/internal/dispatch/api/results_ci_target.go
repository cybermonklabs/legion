package api

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/citarget"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// ciTargetAnswer reads the bounded chain in one database statement and uses the
// canonical target/case outcome calculation. It makes no GitHub job read. The
// outer CI reader has already selected the same repository/head as comparison.
func (s *server) ciTargetAnswer(ctx context.Context, check model.CheckBlock, head delivery.NewestHead, words lineWords) (*model.CheckCI, *model.CheckResult, error) {
	attributes := docs.CheckAttributesOfBlock(check)
	label, test := attributes.CITarget, attributes.CITest
	configuration := citarget.ConfigurationKey(attributes.CIConfig)
	reports, selections, times, err := s.ciTargetEvidence(ctx, head.Repo, head.HeadSHA, label, configuration)
	if err != nil {
		return nil, nil, err
	}
	answer := citarget.Derive(reports, selections, head.Repo, head.HeadSHA, label, test, configuration)
	ci := &model.CheckCI{Run: answer.JobName, State: answer.State, Case: "target_" + answer.State, Detail: answer.Detail, Commit: head.HeadSHA, Repo: head.Repo, Target: label, Test: test, Execution: answer.Execution, SelectionBase: answer.Base, SourceCommit: answer.SourceCommit, JobName: answer.JobName, JobURL: answer.JobURL, RunID: answer.RunID, RunAttempt: answer.RunAttempt, CheckRunID: answer.CheckRunID, Reports: answer.Evidence}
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
	if answer.SourceCommit != "" && answer.SourceCommit != head.HeadSHA {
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
	// Prefix compatibility is intentional. The report and check identity disambiguate
	// target/case evidence without making a target label look like a job name.
	id := ciResultIDPrefix + "target:" + answer.ReportID + ":" + check.ArtifactID + ":" + check.BlockID + ":" + head.Repo + ":" + head.HeadSHA
	ci.Result = id
	result := &model.CheckResult{ID: id, IssueKey: check.IssueKey, CheckIssueKey: check.IssueKey, CheckArtifactID: check.ArtifactID, CheckBlockID: check.BlockID, CheckVersion: check.Version, CheckSHA256: check.SHA256, Role: ciResultRole, Surface: check.Surface, Run: source, Observed: answer.Detail + "\n" + ci.Line, CommitSHA: head.HeadSHA, NegativeControl: check.NegativeControl, Verdict: answer.State, Screenshots: []string{}, Actor: model.Actor{Kind: ciResultActorKind, ID: "github-actions"}, CreatedAt: times[answer.ReportID]}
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

// ciTargetEvidence bounds database work at the same number of links the pure
// outcome helper accepts. Each head has at most one unambiguous nonselection
// base; cycles therefore cannot multiply paths. The terminal head at exactly
// MaxBaseLinks is included, as are its explicit links for the bound diagnostic.
func (s *server) ciTargetEvidence(ctx context.Context, repository, commit, label, configuration string) ([]citarget.Report, []citarget.Selection, map[string]time.Time, error) {
	canonical := refs.CanonicalRepoSQL(s.deps.Renames, "h.repository")
	rows, err := s.deps.Store.Pool.Query(ctx, `
with recursive walk(commit_sha,depth) as (
    select $2::text,0
    union all
    select link.base_sha,walk.depth+1 from walk
    cross join lateral (
        select min(h.base_sha) as base_sha
        from ci_selection_reports h join ci_selection_rows r on r.report_id=h.id
        where h.commit_sha=walk.commit_sha and lower(`+canonical+`)=lower($1)
            and r.target=$3 and ($5='' or h.bazel_configuration=$5)
        having count(distinct h.base_sha)=1 and not bool_or(r.selected)
    ) link where walk.depth<$4
), heads as (select distinct commit_sha from walk)
select 'report',h.header || jsonb_build_object('id',h.id::text,'records',r.records,'summaries',r.summaries),h.recorded_at
from ci_target_reports h join ci_target_rows r on r.report_id=h.id
where lower(`+canonical+`)=lower($1) and h.commit_sha in(select commit_sha from heads) and r.target=$3
union all
select 'selection',jsonb_build_object('repository',h.repository,'commit',h.commit_sha,'base',h.base_sha,'configuration',h.bazel_configuration,'targets',jsonb_build_array(jsonb_build_object('label',r.target,'selected',r.selected,'tags',r.tags))),h.recorded_at
from ci_selection_reports h join ci_selection_rows r on r.report_id=h.id
where lower(`+canonical+`)=lower($1) and h.commit_sha in(select commit_sha from heads) and r.target=$3`, s.deps.Renames.Canonical(repository), commit, citarget.NormalizeLabel(label), citarget.MaxBaseLinks, configuration)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("read target report chain: %w", err)
	}
	defer rows.Close()
	var reports []citarget.Report
	var selections []citarget.Selection
	times := map[string]time.Time{}
	for rows.Next() {
		var kind string
		var data []byte
		var at time.Time
		if err := rows.Scan(&kind, &data, &at); err != nil {
			return nil, nil, nil, err
		}
		if kind == "report" {
			var report citarget.Report
			if err := json.Unmarshal(data, &report); err != nil {
				return nil, nil, nil, err
			}
			report.Repository = repository
			times[report.ID] = at
			reports = append(reports, report)
		} else {
			var selection citarget.Selection
			if err := json.Unmarshal(data, &selection); err != nil {
				return nil, nil, nil, err
			}
			selection.Repository = repository
			selections = append(selections, selection)
		}
	}
	return reports, selections, times, rows.Err()
}
