package api

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/cireports"
	"github.com/sjawhar/envoy/internal/dispatch/citarget"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// targetLabel is the Bazel target every check of these tests names, and targetProject the project
// its reports are stored under.
const (
	targetLabel   = "//example:checks_test"
	targetProject = "TGT"
)

// targetRig is an issue of acme/widgets whose Verification document holds the check `target`,
// proved by targetLabel with selectors, and whose pull request #1 is open at headCommit, on a
// server whose GitHub lists check runs from fake.
type targetRig struct {
	handler  http.Handler
	database *store.Store
	fake     *checkRunsFake
	issue    string
}

func newTargetRig(t *testing.T, selectors string) targetRig {
	t.Helper()
	handler, database, fake := resultsGitHubCheckRuns(t)
	issue := issueInRepository(t, handler, targetProject, "acme/widgets", "A check a Bazel target proves")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		ciCheckBlock("target", `ci_target="`+targetLabel+`" negative_control="Fail the target."`+selectors))
	writeHead(t, database, "acme/widgets", 1, headCommit, "open", issue.Key)
	return targetRig{handler: handler, database: database, fake: fake, issue: issue.Key}
}

// targetReport is one report of targetLabel at commit by check run checkRun of job, whose record
// and summary concluded status from execution.
func targetReport(commit, job string, checkRun int64, status, execution string) citarget.Report {
	return citarget.Report{
		Header: citarget.Header{Repository: "acme/widgets", Commit: commit, Job: job, JobName: "Job " + job,
			JobURL: fmt.Sprintf("https://github.com/acme/widgets/actions/runs/1/job/%d", checkRun), Unit: "checks",
			Invocation: "one", RunID: 1, RunAttempt: 1, CheckRunID: checkRun},
		Records: []citarget.Record{{ID: citarget.ResultID{Label: targetLabel, Configuration: citarget.ConfigurationID{ID: "cfg"}, Run: 1, Shard: 1, Attempt: 1},
			Status: status, Execution: execution, Tags: []string{}, Cases: []citarget.Case{{Name: "TestA/sub", Status: "pass"}}}},
		Summaries: []citarget.Summary{{Label: targetLabel, Configuration: "cfg", Status: status, Runs: 1, Shards: 1, Total: 1}},
	}
}

func (r targetRig) appendTarget(t *testing.T, report citarget.Report) {
	t.Helper()
	if _, err := cireports.AppendTarget(t.Context(), r.database.Pool, targetProject, report); err != nil {
		t.Fatalf("store the target report: %v", err)
	}
}

// appendSelection stores a selection report of check run checkRun at commit, in configuration,
// that selected targetLabel or did not, with tags.
func (r targetRig) appendSelection(t *testing.T, commit string, checkRun int64, configuration string, selected bool, tags ...string) {
	t.Helper()
	if tags == nil {
		tags = []string{}
	}
	header := citarget.Header{Repository: "acme/widgets", Commit: commit, Configuration: configuration, CheckRunID: checkRun}
	if _, err := cireports.AppendSelection(t.Context(), r.database.Pool, targetProject, header, nearHeadCommit,
		[]citarget.SelectedTarget{{Label: targetLabel, Selected: selected, Tags: tags}}); err != nil {
		t.Fatalf("store the selection report: %v", err)
	}
}

func (r targetRig) check(t *testing.T) displaymodel.CheckBlock {
	t.Helper()
	return checkOf(t, readResults(t, r.handler, r.issue), "target")
}

func TestTargetCheckResultsAtAPullRequestHead(t *testing.T) {
	// Not parallel: pmdoc.CreateStagedForTest sets the process-wide permission to create staged elements.
	restore := pmdoc.CreateStagedForTest()
	defer restore()
	for _, row := range []struct {
		name, selectors, state, ciCase, stands string
		reports                                []citarget.Report
		arrange                                func(t *testing.T, r targetRig)
	}{
		{name: "D1 executed", state: "pass", ciCase: "target_pass", stands: "yes", reports: []citarget.Report{targetReport(headCommit, "tests", 10, "PASSED", "executed")}},
		{name: "D2 local reuse", state: "pass", ciCase: "target_pass", stands: "yes", reports: []citarget.Report{targetReport(headCommit, "tests", 10, "PASSED", "reused-local")}},
		{name: "D3 remote reuse", state: "pass", ciCase: "target_pass", stands: "yes", reports: []citarget.Report{targetReport(headCommit, "tests", 10, "PASSED", "reused-remote")}},
		{name: "D7 a failure in one job beside a pass in another", state: "fail", ciCase: "target_fail", stands: "no",
			reports: []citarget.Report{targetReport(headCommit, "tests", 10, "PASSED", "executed"), targetReport(headCommit, "race", 11, "FAILED", "executed")}},
		{name: "D8 skipped", state: "no_result", ciCase: "target_no_result", stands: "no", reports: []citarget.Report{targetReport(headCommit, "tests", 10, "SKIPPED", "executed")}},
		{name: "D9 an absent exact case", selectors: ` ci_test="TestAbsent"`, state: "no_result", ciCase: "target_no_result", stands: "no",
			reports: []citarget.Report{targetReport(headCommit, "tests", 10, "PASSED", "executed")}},
		{name: "D9 a private exact case", selectors: ` ci_test="TestAbsent ` + targetProject + `-42 owner/repo#37"`, state: "no_result", ciCase: "target_no_result", stands: "no",
			reports: []citarget.Report{targetReport(headCommit, "tests", 10, "PASSED", "executed")}},
		{name: "D10 external reuse", state: "no_result", ciCase: "target_no_result", stands: "no",
			arrange: func(t *testing.T, r targetRig) {
				report := targetReport(headCommit, "tests", 10, "PASSED", "reused-remote")
				report.Records[0].Tags = []string{"external"}
				r.appendTarget(t, report)
			}},
		{name: "D12 an exact nested case", selectors: ` ci_test="TestA/sub"`, state: "pass", ciCase: "target_pass", stands: "yes",
			reports: []citarget.Report{targetReport(headCommit, "tests", 10, "PASSED", "executed")}},
		{name: "D14 the per-target bound", state: "no_result", ciCase: "target_no_result", stands: "no",
			arrange: func(t *testing.T, r targetRig) {
				for invocation := range citarget.MaxTargetRows {
					report := targetReport(headCommit, "tests", 10, "PASSED", "executed")
					report.Invocation = fmt.Sprint(invocation)
					r.appendTarget(t, report)
				}
				report := targetReport(headCommit, "tests", 10, "PASSED", "executed")
				report.Invocation = "past the bound"
				if _, err := cireports.AppendTarget(t.Context(), r.database.Pool, targetProject, report); err == nil {
					t.Fatal("a report past the per-target bound was stored")
				}
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newTargetRig(t, row.selectors)
			for _, report := range row.reports {
				r.appendTarget(t, report)
			}
			if row.arrange != nil {
				row.arrange(t, r)
			}
			check := r.check(t)
			// No check-run page is read for a target check; this comes before the state, which a
			// read of check runs would also get wrong, so the failure names the read.
			if r.fake.allReads() != 0 {
				t.Fatalf("the read of a target check listed %d pages of check runs", r.fake.allReads())
			}
			assertTargetCI(t, check, row.state, row.ciCase, row.stands)
			for _, private := range []string{targetProject + "-42", "owner/repo#37"} {
				if strings.Contains(check.CI.Line, private) {
					t.Errorf("the line names %q: %s", private, check.CI.Line)
				}
			}
		})
	}
	t.Run("D13 an identical retry keeps the result id, and a newer check run derives another", func(t *testing.T) {
		r := newTargetRig(t, "")
		report := targetReport(headCommit, "tests", 10, "PASSED", "executed")
		r.appendTarget(t, report)
		first := r.check(t).CI.Result
		r.appendTarget(t, report)
		if again := r.check(t).CI.Result; again != first {
			t.Fatalf("an identical retry moved the derived result from %s to %s", first, again)
		}
		r.appendTarget(t, targetReport(headCommit, "tests", 12, "PASSED", "executed"))
		if newer := r.check(t).CI.Result; newer == first || !strings.Contains(newer, ":12:") {
			t.Fatalf("a newer check run derived %s, want an id of check run 12 other than %s", newer, first)
		}
	})
	for _, status := range []string{"FAILED", "TIMEOUT", "REMOTE_FAILURE", "INCOMPLETE", "FAILED_TO_BUILD", "TOOL_HALTED_BEFORE_TESTING", "NO_STATUS", "UNKNOWN"} {
		t.Run("D15 "+status, func(t *testing.T) {
			r := newTargetRig(t, "")
			r.appendTarget(t, targetReport(headCommit, "tests", 10, status, "executed"))
			state, ciCase, stands := "fail", "target_fail", "no"
			if status == "NO_STATUS" || status == "UNKNOWN" {
				state, ciCase = "no_result", "target_no_result"
			}
			assertTargetCI(t, r.check(t), state, ciCase, stands)
		})
	}
	t.Run("D11 a job-only check still reads its run", func(t *testing.T) {
		handler, database, fake := resultsGitHubCheckRuns(t)
		issue := issueInRepository(t, handler, "OLD", "acme/widgets", "A job-only check")
		uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciCheckBlock("c1", ciCheckKept))
		writeHead(t, database, "acme/widgets", 1, headCommit, "open", issue.Key)
		fake.set(headCommit, completedRun(11, ciCheckRun, "success"))
		check := checkOf(t, readResults(t, handler, issue.Key), "c1")
		if check.CI == nil || check.CI.State != "pass" || check.CI.Target != "" || check.PassStands.Answer != "yes" || fake.reads(headCommit) == 0 {
			t.Fatalf("the job-only check reads %+v, %+v after %d reads, want its run's pass", check.CI, check.PassStands, fake.reads(headCommit))
		}
	})
	t.Run("target no-result lines keep private references out", func(t *testing.T) {
		// A label with an underscore leaves the line whole (plainPunctuation), so this one has none.
		const plain = "//example:checks"
		check := displaymodel.CheckBlock{BlockID: "target", When: "before_merge", CITarget: plain}
		detail := "LEGION-42 has no result at owner/repo#37"
		ci := ciUnconcluded(check, check.CITarget, nil, model.CIStateNoResult, ciCaseNoHead, detail, lineWordsFor([]string{"LEGION"}, text.Origins{}))
		if ci.Detail != detail {
			t.Fatalf("the detail changed: %+v", ci)
		}
		for _, private := range []string{"LEGION-42", "owner/repo#37"} {
			if strings.Contains(ci.Line, private) {
				t.Errorf("the line names %q: %s", private, ci.Line)
			}
		}
		if !strings.Contains(ci.Line, "Bazel target "+plain) {
			t.Errorf("the line does not name the target: %s", ci.Line)
		}
		check.CITarget = targetLabel
		if dropped := ciUnconcluded(check, check.CITarget, nil, model.CIStateNoResult, ciCaseNoHead, detail, lineWordsFor([]string{"LEGION"}, text.Origins{})); !strings.Contains(dropped.Line, "the Bazel target the check names") {
			t.Errorf("a label the line cannot keep whole is named in part: %s", dropped.Line)
		}
	})
}

// assertTargetCI holds check's ci at headCommit to state and case, its pass to stands, and a pass or
// a fail to a result derived from the target's reports.
func assertTargetCI(t *testing.T, check displaymodel.CheckBlock, state, ciCase, stands string) {
	t.Helper()
	ci := check.CI
	if ci == nil || ci.State != state || ci.Case != ciCase || ci.Commit != headCommit || ci.Run != targetLabel || ci.Target != targetLabel {
		t.Fatalf("ci=%+v, want %s (%s) of %s at %s", ci, state, ciCase, targetLabel, headCommit)
	}
	if check.PassStands.Answer != stands {
		t.Fatalf("pass_stands=%+v, want %s", check.PassStands, stands)
	}
	derived := state == "pass" || state == "fail"
	if derived != strings.HasPrefix(ci.Result, ciResultIDPrefix+"target:") {
		t.Fatalf("result=%q, want a derived target result only for a pass or a fail", ci.Result)
	}
	if !derived {
		return
	}
	index := slices.IndexFunc(check.Results, func(result displaymodel.CheckResult) bool { return result.ID == ci.Result })
	if index < 0 {
		t.Fatalf("the derived result %s is not among the check's results %+v", ci.Result, check.Results)
	}
	// The line is ci.line's; the result's observed words are the reports' answer alone.
	if observed := check.Results[index].Observed; observed != ci.Detail {
		t.Fatalf("the derived result observed %q, want the detail %q", observed, ci.Detail)
	}
}

func TestATargetThePullRequestRunDidNotSelectIsNotDueAtItsHead(t *testing.T) {
	// Not parallel: pmdoc.CreateStagedForTest sets the process-wide permission to create staged elements.
	restore := pmdoc.CreateStagedForTest()
	defer restore()
	t.Run("not selected", func(t *testing.T) {
		r := newTargetRig(t, "")
		r.appendSelection(t, headCommit, 20, "", false)
		check := r.check(t)
		if check.CI == nil || check.CI.State != "not_selected" || check.CI.Case != "target_not_selected" || check.CI.Result != "" {
			t.Fatalf("ci=%+v, want not_selected with no result", check.CI)
		}
		if check.PassStands.Answer != "yes" || len(check.PassStands.Results) != 0 {
			t.Fatalf("pass_stands=%+v, want yes with no result", check.PassStands)
		}
		if !strings.Contains(check.CI.Line, "not due at "+headCommit) || !strings.Contains(check.CI.Line, "merge group") {
			t.Fatalf("line=%q, want it to say the check is not due at the head and the merge group decides it", check.CI.Line)
		}
		if r.fake.allReads() != 0 {
			t.Fatalf("the read listed %d pages of check runs", r.fake.allReads())
		}
	})
	t.Run("selected with no report", func(t *testing.T) {
		r := newTargetRig(t, "")
		r.appendSelection(t, headCommit, 20, "", true)
		check := r.check(t)
		if check.CI == nil || check.CI.State != "no_result" || check.PassStands.Answer != "no" ||
			len(check.PassStands.Subjects) != 1 || check.PassStands.Subjects[0].Reason != model.PassSubjectReasonNoResult {
			t.Fatalf("ci=%+v pass_stands=%+v, want no_result and no for no_result at the one subject", check.CI, check.PassStands)
		}
	})
}

func TestATargetFailureInAnyConfigurationFailsAConfiguredCheck(t *testing.T) {
	// Not parallel: pmdoc.CreateStagedForTest sets the process-wide permission to create staged elements.
	restore := pmdoc.CreateStagedForTest()
	defer restore()
	r := newTargetRig(t, ` ci_config="race"`)
	plain := targetReport(headCommit, "tests", 10, "FAILED", "executed")
	race := targetReport(headCommit, "race", 11, "PASSED", "executed")
	race.Configuration = "race"
	r.appendTarget(t, plain)
	r.appendTarget(t, race)
	assertTargetCI(t, r.check(t), "fail", "target_fail", "no")
}

// TestTheMergeBotGateReadsATargetCheckFromStoredReports holds the gate to the reports CI stored at
// #70's head for a check that names a Bazel target, in both forms the gate reads a check. A check
// that names no branch is answered by the gate's read at the head alone, which answers a job check
// from the bot's snapshot. A check that names #70's branch also gets the gate's ordinary read,
// which lists GitHub's check runs for a job check and decides the check. Neither read lists a page
// for the target.
func TestTheMergeBotGateReadsATargetCheckFromStoredReports(t *testing.T) {
	// Not parallel: pmdoc.CreateStagedForTest sets the process-wide permission to create staged elements.
	restore := pmdoc.CreateStagedForTest()
	defer restore()
	const branch = "legion/GATE-1-p1"
	for _, row := range []struct {
		name     string
		arrange  func(t *testing.T, r gateRig)
		failing  bool
		recorded bool
	}{
		{name: "a target pass", arrange: func(t *testing.T, r gateRig) {
			if _, err := cireports.AppendTarget(t.Context(), r.served.deps.Store.Pool, "GATE", targetReport(headCommit, "tests", 10, "PASSED", "executed")); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "group_only_not_due_at_head", arrange: func(t *testing.T, r gateRig) {
			gateSelection(t, r, false)
		}},
		{name: "a selected target with no report", failing: true, arrange: func(t *testing.T, r gateRig) {
			gateSelection(t, r, true)
		}},
		{name: "agent_recorded_not_group", recorded: true, arrange: func(t *testing.T, r gateRig) {
			pool := r.served.deps.Store.Pool
			awaitSettledDocuments(t, r.served.deps.Store)
			tag, err := pool.Exec(t.Context(), `insert into check_results (issue_key, check_issue_key, check_artifact_id,
				check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor, commit_repo)
				select $1, $1, b.artifact_id, b.block_id, b.changed_version, b.text_sha256, 'tester', $2,
					'pass', '{"kind":"session","id":"ses-tester"}', $3
				from document_blocks b join artifacts a on a.id=b.artifact_id
				where a.issue_key=$1 and b.block_id='target'`, r.issue, headCommit, r.repo)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("seed the ordinary recorded result: %v, wrote %d rows", err, tag.RowsAffected())
			}
		}},
	} {
		for _, named := range []bool{false, true} {
			form := "naming no branch"
			if named {
				form = "naming #70's branch"
			}
			t.Run(row.name+", "+form, func(t *testing.T) {
				attributes := `ci_target="` + targetLabel + `" negative_control="Fail the target."`
				if named {
					attributes += ` branches="` + branch + `"`
				}
				r := newGateRig(t, ciCheckBlock("target", attributes))
				if named {
					r.head(t, 70, branch, headCommit, nil)
				}
				row.arrange(t, r)
				results, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70, r.evidence)
				// This comes before the answer, which a read of check runs would also get wrong, so
				// the failure names the read.
				if reads := r.github.allReads(); reads != 0 {
					t.Fatalf("the gate listed %d pages of check runs for a target check", reads)
				}
				if err != nil {
					t.Fatalf("the gate's answer: %v", err)
				}
				if failing := slices.Contains(results.Failing, "target"); failing != row.failing || !results.Read {
					t.Fatalf("the gate answers %+v, want target failing %t", results, row.failing)
				}
				if row.recorded {
					if len(results.GroupChecks) != 0 {
						t.Fatalf("an agent-recorded result must not require staging proof: %+v", results.GroupChecks)
					}
				} else if !slices.Equal(results.GroupChecks, []mergebot.GroupTargetCheck{{Block: "target", Target: targetLabel}}) {
					t.Fatalf("the staging must prove target even when it was not due at the pull request head: %+v", results.GroupChecks)
				}
				if !row.failing {
					if ready := botReadiness(r.issue, headCommit, 70, results); !ready.Ready {
						t.Fatalf("the member must enter staging: %+v", ready)
					}
				}
			})
		}
	}
}

// gateSelection stores a selection report at headCommit of the gate rig's repository that selected
// targetLabel or did not.
func gateSelection(t *testing.T, r gateRig, selected bool) {
	t.Helper()
	header := citarget.Header{Repository: "acme/widgets", Commit: headCommit, CheckRunID: 20}
	if _, err := cireports.AppendSelection(t.Context(), r.served.deps.Store.Pool, "GATE", header, nearHeadCommit,
		[]citarget.SelectedTarget{{Label: targetLabel, Selected: selected, Tags: []string{}}}); err != nil {
		t.Fatal(err)
	}
}

// allReads is how many pages of check runs GitHub has been asked for, at any head.
func (g *ciEachHeadGitHub) allReads() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	total := 0
	for _, asked := range g.asked {
		total += asked
	}
	return total
}
