package api

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/cireports"
	"github.com/sjawhar/envoy/internal/dispatch/citarget"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// ciTargetResultsDescription is what the results routes say of a check that carries ci_target:
// how targetCheckCI and citarget.DeriveAt derive it from the reports stored at one commit, and
// what its ci and its derived result hold.
var ciTargetResultsDescription = routeDescriptionNumbers.Sprintf("A check that carries ci_target names one absolute Bazel test target, never a pattern; ci_test, which requires it, names one exact reported case, and ci_config, which requires it too, one exact set of declared --config names other than ci. Each is served as written, but a blank ci_config, which selects no configuration, is left out; the rules read the label in Bazel's main-repository spelling. "+
	"ci_target excludes ci_check and keeps the other rules of a check CI proves, and a check with ci_target that does not meet them, or already holds a recorded result, reads as an ordinary check. "+
	"Dispatch reads no check run for such a check and never takes a job's conclusion as its outcome: it derives the check at each head from the target reports and selection reports CI stored at that one commit, and from no other commit's. "+
	"Each read takes every stored row of the target at the head under the head repository's name, compared without case, at most %d target rows and %d selection reports by the writers' bounds, and the commit's overflow marks. "+
	"Within one (repository, commit, job, unit, bazel_configuration, target) the report of the highest verified check-run ID is the newest, across workflow runs and reruns; a run attempt and the order reports arrived in decide nothing. "+
	"Final Bazel retries are folded within each configured run and shard, apart from CI attempts, an effective failure takes precedence, and external reuse is refused. "+
	"A failing report in any configuration fails the check, explained by the failing report of the greatest (check_run_id, report_id); a pass counts only in the configuration ci_config names, or in any where it names none. "+
	"Where no report decides, the newest selection report of each configuration the check accepts says whether the pull request's run selected the target: a target it did not select is not due at that head (state not_selected, which pass_stands reads as yes with no result), and the merge group's run decides it; a target it selected, and a target no selection report names, have no result. Equally new selection reports that disagree count as selected. "+
	"At a commit with a target's overflow mark, a stored newest failure still fails; otherwise the commit gives no pass, with a reason naming the bound, its value and the commit. At a commit with a selection overflow mark, the selection there is unknown, and a report still decides. "+
	"An exact case passes only where, in each configured Bazel run, exactly one shard holds the case's one terminal pass; a failing copy anywhere fails.\n\n"+
	"For a target check, ci.run and ci.target are the target the check selects, never a job's name, and ci.test is its case. At a head, case is target_pass, target_fail, target_no_result or target_not_selected; no_head, read_failed and not_derived_at read as for a job check. "+
	"ci names the effective records' execution kinds (executed, reused-local or reused-remote) in execution, the deciding job in job_name and job_url with its run_id, run_attempt and check_run_id, and the target reports used as evidence in reports. "+
	"line is - Check <id> (before_merge): <state> at <sha>, from Bazel target <label>, followed by its case, configuration and execution kinds where they apply, then the detail's words; for a target the run did not select it is - Check <id> (before_merge): not due at <sha>: the pull request's run did not select Bazel target <label>; the merge group's run decides it.; and with no head it is - Check <id> (before_merge): Bazel target <label> has no result (<case>). "+
	"The label and case keep all their words or the line says the Bazel target the check names instead, and a configuration none of whose words may stand reads the set the check names. "+
	"A passing or failing head contributes a derived result whose id is ci-run:target:<check run id>:<document>:<block>:<repository>:<head>, with <repository> lower-cased: it names the deciding report's verified check run, so an identical delivery retry derives the same result, though the explaining report may change, and a newer check run derives another. "+
	"Its run names the target with its case, configuration and execution kinds, observed is the detail (ci.line holds the line), actor is {kind: github_app, id: github-actions}, and created_at is when the deciding report was stored.",
	citarget.MaxTargetRows, citarget.MaxSelectionReports)

// targetCheckCI derives check, a check that names ci_target, at head from the reports CI stored at
// that one commit (cireports.StateAt), and reads no check run: its `ci` member and, for a pass or
// a fail, the result derived from the deciding report. It is a function of q rather than a method,
// so the check states settler derives a target check through it too.
func targetCheckCI(ctx context.Context, q cireports.Querier, check displaymodel.CheckBlock, head delivery.NewestHead, words lineWords) (*model.CheckCI, *displaymodel.CheckResult, error) {
	attributes := docs.CheckAttributesOfBlock(check)
	label, test := attributes.CITarget, attributes.CITest
	answer, err := cireports.StateAt(ctx, q, head.Repo, head.HeadSHA, citarget.Selector{Target: label, Test: test, Config: attributes.CIConfig})
	if err != nil {
		return nil, nil, err
	}
	_, _, ciCase := answer.CheckState()
	// Run is the proof the check selects, its target, on every path of a target check; the
	// deciding job stays in JobName, JobURL and the run identities.
	ci := &model.CheckCI{Run: label, State: answer.State, Case: ciCase, Detail: answer.Detail, Commit: head.HeadSHA, Repo: head.Repo, Target: label, Test: test, Execution: answer.Execution, JobName: answer.JobName, JobURL: answer.JobURL, RunID: answer.RunID, RunAttempt: answer.RunAttempt, CheckRunID: answer.CheckRunID, Reports: answer.Evidence}
	if answer.State == citarget.StateNotSelected {
		ci.Line = fmt.Sprintf("- Check %s (%s): not due at %s: the pull request's run did not select %s; the merge group's run decides it.", check.BlockID, check.When, head.HeadSHA, ciTargetOfLine("Bazel target "+label, words))
		return ci, nil, nil
	}
	source := "Bazel target " + label
	if test != "" {
		source += fmt.Sprintf(" case %q", test)
	}
	lineSource := ciTargetOfLine(source, words)
	if configuration := citarget.ConfigurationKey(attributes.CIConfig); configuration != "" {
		source += "; configuration " + configuration
		public := words.cut(words.keepThrough(configuration, len(configuration)))
		if public == "" {
			public = "the set the check names"
		}
		lineSource += "; configuration " + public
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
	if answer.State != citarget.StatePass && answer.State != citarget.StateFail {
		return ci, nil, nil
	}
	// As a job check's derived result is named by its check run, a target's is named by the
	// deciding report's verified check run, qualified by the check and head, never by one report's
	// append-only id: an identical delivery retry derives the same result, and a newer check run
	// another one. The repository is lower-cased because the settler reads its subject's repository
	// so, and check_states and check.state_changed must name the id a results read serves.
	id := ciResultIDPrefix + "target:" + strconv.FormatInt(answer.CheckRunID, 10) + ":" + check.ArtifactID + ":" + check.BlockID + ":" + strings.ToLower(head.Repo) + ":" + head.HeadSHA
	ci.Result = id
	result := &displaymodel.CheckResult{ID: id, IssueKey: check.IssueKey, CheckIssueKey: check.IssueKey, CheckArtifactID: check.ArtifactID, CheckBlockID: check.BlockID, CheckVersion: check.Version, CheckSHA256: check.SHA256, Role: ciResultRole, Surface: check.Surface, Run: source, Observed: answer.Detail, CommitSHA: head.HeadSHA, NegativeControl: check.NegativeControl, Verdict: answer.State, Screenshots: []string{}, Actor: model.Actor{Kind: ciResultActorKind, ID: "github-actions"}, CreatedAt: answer.RecordedAt}
	result.CommitRepo = &ci.Repo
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
