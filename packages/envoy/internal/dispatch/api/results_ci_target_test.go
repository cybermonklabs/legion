package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/citarget"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func TestBazelTargetResultsAtHead(t *testing.T) {
	// Not parallel: this next-release proof enables staged document creation.
	targetConfigurationCreationRows(t)
	restore := pmdoc.CreateStagedForTest()
	defer restore()
	targetConfigurationRows(t)
	targetCaseRows(t)
	targetAttemptRows(t)
	targetBaseRows(t)
	targetStatusRows(t)
	t.Run("target no-result lines keep private references out", func(t *testing.T) {
		check := model.CheckBlock{BlockID: "target", When: "before_merge", CITarget: "//example:checks_test"}
		detail := "LEGION-42 has no result at owner/repo#37"
		ci := ciUnconcluded(check, check.CITarget, nil, model.CIStateNoResult, ciCaseNoHead, detail, lineWordsFor([]string{"LEGION"}, text.Origins{}))
		if ci.Detail != detail {
			t.Fatalf("the private diagnostic changed: %+v", ci)
		}
		for _, private := range []string{"LEGION-42", "owner/repo#37"} {
			if strings.Contains(ci.Line, private) {
				t.Errorf("public line exposes %q: %s", private, ci.Line)
			}
		}
	})
	t.Run("D16 valid selectors round-trip and every manual-result route refuses them", targetSelectorRoundTrip)
	t.Run("D11 legacy job-only results and manual refusal", func(t *testing.T) {
		handler, database, fake := resultsGitHubCheckRuns(t)
		issue := issueInRepository(t, handler, "OLD", "acme/widgets", "Legacy job-only check")
		uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciCheckBlock("c1", ciCheckKept))
		writeHead(t, database, "acme/widgets", 1, headCommit, "open", issue.Key)
		fake.set(headCommit, completedRun(11, ciCheckRun, "success"))
		check := checkOf(t, readResults(t, handler, issue.Key), "c1")
		assertDerived(t, check, 11, ciCheckRun, "success", "pass", headCommit)
		if check.CITarget != "" || check.CI.Target != "" || check.PassStands.Answer != "yes" {
			t.Fatalf("legacy job result changed: %+v", check)
		}
		for _, version := range []string{"v1", "v2"} {
			for _, suffix := range []string{"", "/dry-run"} {
				refused := dispatchRequest(t, handler, http.MethodPost, "/api/"+version+"/issues/"+issue.Key+"/results"+suffix, resultBody("c1", "pass", nearHeadCommit, nil), "alice")
				if code, _ := refusalOf(t, refused); refused.Code != http.StatusConflict || code != "CHECK_PROVED_BY_CI" {
					t.Fatalf("legacy %s%s manual result: %d %s", version, suffix, refused.Code, refused.Body.String())
				}
			}
		}
	})
	for _, row := range []struct {
		name, status, execution, test, want string
		external, base, selected, noReport  bool
	}{
		{name: "D1 executed", status: "PASSED", execution: "executed", want: "pass"},
		{name: "D2 local reuse", status: "PASSED", execution: "reused-local", want: "pass"},
		{name: "D3 remote reuse", status: "PASSED", execution: "reused-remote", want: "pass"},
		{name: "D4 explicit base", status: "PASSED", execution: "executed", base: true, want: "pass"},
		{name: "D5 missing base", base: true, noReport: true, want: "no_result"},
		{name: "D6 selected without report", base: true, selected: true, status: "PASSED", execution: "executed", want: "no_result"},
		{name: "D7 target failed beside passing case", status: "FAILED", execution: "executed", test: "TestChecks/nested", want: "fail"},
		{name: "D8 skipped target", status: "SKIPPED", execution: "executed", want: "no_result"},
		{name: "D9 missing named case", status: "PASSED", execution: "executed", test: "TestAbsent", want: "no_result"},
		{name: "D9 private exact case", status: "PASSED", execution: "executed", test: "TestAbsent LEGION-42 owner/repo#37", want: "no_result"},
		{name: "D10 external local reuse", status: "PASSED", execution: "reused-local", external: true, want: "no_result"},
		{name: "D10 external remote reuse", status: "PASSED", execution: "reused-remote", external: true, want: "no_result"},
		{name: "D10 external base execution", status: "PASSED", execution: "executed", external: true, base: true, want: "pass"},
		{name: "D12 exact nested case", status: "PASSED", execution: "executed", test: "TestChecks/nested", want: "pass"},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newActionsResultsRig(t)
			attributes := `ci_target="//example:checks_test" negative_control="Make the target fail."`
			if row.test != "" {
				attributes += ` ci_test="` + row.test + `"`
			}
			issue := issueOfProject(t, rig.handler, actionsProject, "Bazel target result", ":::check{#target "+attributes+"}\nThe target proves this check.\n:::\n")
			writeHead(t, rig.database, actionsRepository, 1, actionsPullHead, "open", issue)
			if !row.noReport {
				commit := actionsPullHead
				changes := []func(map[string]any){workflowRefs(actionsCIWorkflowPath)}
				if row.base {
					commit = actionsScheduleCommit
					changes = []func(map[string]any){scheduledRun}
				}
				body := targetReportBody(commit)
				record := body["records"].([]any)[0].(map[string]any)
				record["status"], record["execution"] = row.status, row.execution
				if row.external {
					record["tags"] = []string{"external"}
				}
				body["summaries"] = []any{map[string]any{"label": "//example:checks_test", "configuration": "config", "status": row.status, "runs": 1, "shards": 1, "total": 1}}
				token := rig.actionsToken(t, actionsProbeOwnClaims, changes...)
				written := agentRequest(t, rig.handler, http.MethodPost, "/api/v1/projects/"+actionsProject+"/ci-targets", body, token)
				if written.Code != http.StatusCreated {
					t.Fatalf("write target report: %d %s", written.Code, written.Body.String())
				}
			}
			if row.base {
				rig.github.compares["main..."+actionsScheduleCommit] = "behind"
				rig.github.parents[actionsMergeCommit] = []string{actionsScheduleCommit, actionsPullHead}
				tags := []string{}
				if row.external {
					tags = []string{"external"}
				}
				reached, notSelected := []string{}, []string{"//example:checks_test"}
				if row.selected {
					reached, notSelected = notSelected, reached
				}
				body := map[string]any{"commit": actionsPullHead, "tested_tree": actionsMergeCommit, "base": actionsScheduleCommit, "configuration": "ci", "universe": []any{map[string]any{"label": "//example:checks_test", "tags": tags}}, "reached": reached, "not_selected": notSelected}
				token := targetChangesToken(t, rig, "pull_request", "refs/pull/7706/merge", actionsMergeCommit, actionsPullHead)
				written := agentRequest(t, rig.handler, http.MethodPost, "/api/v1/projects/"+actionsProject+"/ci-selections", body, token)
				if written.Code != http.StatusCreated {
					t.Fatalf("write selection report: %d %s", written.Code, written.Body.String())
				}
			}
			response := rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil)
			if response.Code != http.StatusOK {
				t.Fatalf("read target results: %d %s", response.Code, response.Body.String())
			}
			answer := decodeBody[issueCheckResults](t, response)
			if len(answer.Checks) != 1 || answer.Checks[0].CI == nil {
				t.Fatalf("missing target read: %s", response.Body.String())
			}
			check := answer.Checks[0]
			if check.CI.State != row.want || check.CI.Commit != actionsPullHead {
				t.Fatalf("head result=%+v, want %s at %s", check.CI, row.want, actionsPullHead)
			}
			for _, private := range []string{"LEGION-42", "owner/repo#37"} {
				if strings.Contains(check.CI.Line, private) {
					t.Errorf("public line exposes %q: %s", private, check.CI.Line)
				}
			}
			if !strings.Contains(check.CI.Line, actionsPullHead) {
				t.Fatalf("copyable line omits its head: %s", check.CI.Line)
			}
			if row.base && row.want == "pass" && (check.CI.SelectionBase != actionsScheduleCommit || check.CI.SourceCommit != actionsScheduleCommit) {
				t.Fatalf("base pass lost provenance: %+v", check.CI)
			}
			if row.want == "pass" && (!slices.Equal(check.CI.Execution, []string{row.execution}) || check.CI.Target != "//example:checks_test" || check.CI.Test != row.test) {
				t.Fatalf("target execution or case provenance changed: %+v", check.CI)
			}
			if row.want == "pass" && check.PassStands.Answer != "yes" {
				t.Fatalf("target pass does not stand: %+v", check.PassStands)
			}
			if row.want != "pass" && check.PassStands.Answer == "yes" {
				t.Fatalf("no target pass but pass stands: %+v", check.PassStands)
			}
		})
	}
}

// These helpers prepare observations for the existing authenticated HTTP/store
// rig. Expected verdicts and provenance remain explicit in each proof row.
func targetIssue(t *testing.T, rig *actionsResultsRig, selectors string) string {
	t.Helper()
	issue := issueOfProject(t, rig.handler, actionsProject, "Target report proof", ciCheckBlock("target", `ci_target="//example:checks_test" negative_control="Fail the target." `+selectors))
	writeHead(t, rig.database, actionsRepository, 1, actionsPullHead, "open", issue)
	return issue
}

func postTargetObservation(t *testing.T, rig *actionsResultsRig, body map[string]any, job, display string, checkRun, attempt int64) string {
	t.Helper()
	commit := body["commit"].(string)
	workflowSHA := fmt.Sprintf("%040x", checkRun)
	rig.github.workflows[workflowSHA] = map[string]string{actionsCIWorkflowPath: "jobs:\n  " + job + ":\n    name: " + display + "\n    runs-on: ubuntu-latest\n    steps:\n      - run: bazel test //example:checks_test\n"}
	rig.github.checkRuns[checkRun] = specCheckRunAnswer{name: display, headSHA: commit, conclusion: "failure", url: fmt.Sprintf("https://github.com/cybermonklabs/legion/actions/runs/47761148249/job/%d", checkRun)}
	token := rig.actionsToken(t, actionsProbeOwnClaims, eventRun("schedule", "refs/heads/main", commit, checkRun), func(claims map[string]any) {
		claims["workflow_sha"], claims["job_workflow_sha"] = workflowSHA, workflowSHA
		claims["run_attempt"] = strconv.FormatInt(attempt, 10)
	})
	response := agentRequest(t, rig.handler, http.MethodPost, "/api/v1/projects/"+actionsProject+"/ci-targets", body, token)
	if response.Code != http.StatusCreated {
		t.Fatalf("write target observation: %d %s", response.Code, response.Body.String())
	}
	return decodeBody[ciReportStored](t, response).ID
}

func postTargetSelection(t *testing.T, rig *actionsResultsRig, head, base, configuration string, tags []string) {
	t.Helper()
	checkRun := int64(146600000000 + len(rig.github.checkRuns))
	tree := fmt.Sprintf("%040x", checkRun)
	rig.github.workflows[tree] = map[string]string{actionsCIWorkflowPath: "jobs:\n  changes:\n    runs-on: ubuntu-latest\n    steps:\n      - run: bazel/bazel-select.sh answer\n"}
	rig.github.checkRuns[checkRun] = specCheckRunAnswer{name: "changes", headSHA: head}
	rig.github.parents[tree] = []string{base, head}
	rig.github.compares["main..."+base] = "behind"
	body := selectionBody(head, tree, base, "")
	body["configuration"] = configuration
	body["universe"].([]any)[0].(map[string]any)["tags"] = tags
	token := rig.actionsToken(t, actionsProbeOwnClaims, workflowRefs(actionsCIWorkflowPath), func(claims map[string]any) {
		claims["sha"], claims["workflow_sha"], claims["job_workflow_sha"] = tree, tree, tree
		claims["check_run_id"] = strconv.FormatInt(checkRun, 10)
	})
	response := agentRequest(t, rig.handler, http.MethodPost, "/api/v1/projects/"+actionsProject+"/ci-selections", body, token)
	if response.Code != http.StatusCreated {
		t.Fatalf("write explicit link %s -> %s: %d %s", head, base, response.Code, response.Body.String())
	}
}

func readTargetOutcome(t *testing.T, rig *actionsResultsRig, issue, want string) model.CheckBlock {
	t.Helper()
	response := rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("read target result: %d %s", response.Code, response.Body.String())
	}
	answer := decodeBody[issueCheckResults](t, response)
	if len(answer.Checks) != 1 || answer.Checks[0].CI == nil {
		t.Fatalf("missing target result: %s", response.Body.String())
	}
	check := answer.Checks[0]
	if check.CI.State != want || check.CI.Commit != actionsPullHead || check.CI.Target != "//example:checks_test" ||
		!strings.Contains(check.CI.Line, actionsPullHead) || (check.PassStands.Answer == "yes") != (want == "pass") {
		t.Fatalf("target result: %s, want %s at %s", response.Body.String(), want, actionsPullHead)
	}
	if want == "pass" || want == "fail" {
		if !strings.HasPrefix(check.CI.Result, "ci-run:target:") {
			t.Fatalf("target verdict lost its derived result identity: %+v", check.CI)
		}
		found := false
		for _, result := range check.Results {
			if result.ID == check.CI.Result {
				found = result.Verdict == want && result.CommitSHA == actionsPullHead
			}
		}
		if !found {
			t.Fatalf("target verdict has no matching derived result: %+v", check)
		}
	}
	return check
}

func targetCaseRows(t *testing.T) {
	t.Helper()
	for _, row := range []struct {
		name, selected, status, want string
		cases                        []any
	}{
		{"D12 exact case pass", "TestA", "PASSED", "pass", []any{map[string]any{"name": "TestA", "status": "pass"}}},
		{"D12 exact case fail", "TestA", "PASSED", "fail", []any{map[string]any{"name": "TestA", "status": "fail"}}},
		{"D12 exact case skip", "TestA", "PASSED", "no_result", []any{map[string]any{"name": "TestA", "status": "skip"}}},
		{"D12 exact case unfinished", "TestA", "PASSED", "no_result", []any{map[string]any{"name": "TestA", "status": "unfinished"}}},
		{"D12 exact case absent", "TestAbsent", "PASSED", "no_result", []any{map[string]any{"name": "TestA", "status": "pass"}}},
		{"D12 qualified duplicate selects exact suite", "suite-a/TestSame", "PASSED", "pass", []any{map[string]any{"name": "suite-a/TestSame", "status": "pass"}, map[string]any{"name": "suite-b/TestSame", "status": "fail"}}},
		{"D12 unqualified duplicate is not exact", "TestSame", "PASSED", "no_result", []any{map[string]any{"name": "suite-a/TestSame", "status": "pass"}, map[string]any{"name": "suite-b/TestSame", "status": "pass"}}},
		{"D12 repeated unqualified identity is ambiguous", "TestSame", "PASSED", "no_result", []any{map[string]any{"name": "TestSame", "status": "pass"}, map[string]any{"name": "TestSame", "status": "pass"}}},
		{"D12 failed target beside passing case", "TestA", "FAILED", "fail", []any{map[string]any{"name": "TestA", "status": "pass"}}},
		{"D12 failed target beside absent case", "TestAbsent", "FAILED", "fail", []any{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newActionsResultsRig(t)
			issue := targetIssue(t, rig, `ci_test="`+row.selected+`"`)
			body := completeTargetReportBody(actionsPullHead)
			record := body["records"].([]any)[0].(map[string]any)
			record["status"], record["cases"] = row.status, row.cases
			body["summaries"].([]any)[0].(map[string]any)["status"] = row.status
			id := postTargetObservation(t, rig, body, "checks", "renamed checks (share 7)", 201, 1)
			check := readTargetOutcome(t, rig, issue, row.want)
			if check.CI.Test != row.selected || (row.want != "no_result" && !slices.Contains(check.CI.Reports, id)) {
				t.Fatalf("case identity or evidence lost: %+v", check.CI)
			}
			if row.want == "no_result" && !strings.Contains(check.CI.Detail, row.selected) {
				t.Fatalf("missing case reason omits exact selector: %+v", check.CI)
			}
		})
	}
}

func targetAttemptRows(t *testing.T) {
	t.Helper()
	type observation struct {
		job, display, unit, configuration, status string
		checkRun, attempt                         int64
	}
	for _, row := range []struct {
		name, want   string
		observations []observation
		deciding     int
	}{
		{"renamed job and share", "pass", []observation{{"renamed", "renamed target (share 19)", "share-19", "", "PASSED", 301, 1}}, 0},
		{"newest run attempt supersedes failure", "pass", []observation{{"checks", "checks", "checks", "", "FAILED", 399, 1}, {"checks", "checks", "checks", "", "PASSED", 302, 2}}, 1},
		{"highest check-run ID breaks attempt tie", "pass", []observation{{"checks", "checks", "checks", "", "FAILED", 301, 2}, {"checks", "checks", "checks", "", "PASSED", 302, 2}}, 1},
		{"newest failing attempt supersedes pass", "fail", []observation{{"checks", "checks", "checks", "", "PASSED", 399, 1}, {"checks", "checks", "checks", "", "FAILED", 302, 2}}, 1},
		{"failure in distinct job dominates", "fail", []observation{{"other", "other checks (share 2)", "checks", "", "FAILED", 301, 1}, {"checks", "checks", "checks", "", "PASSED", 302, 3}}, 0},
		{"failure in distinct unit dominates", "fail", []observation{{"checks", "checks", "other-unit", "", "FAILED", 301, 1}, {"checks", "checks", "checks", "", "PASSED", 302, 3}}, 0},
		{"failure in distinct configuration dominates", "fail", []observation{{"checks", "checks", "checks", "race", "FAILED", 301, 1}, {"checks", "checks", "checks", "", "PASSED", 302, 3}}, 0},
		{"greatest failing attempt explains failure", "fail", []observation{{"first", "first failed job", "checks", "", "FAILED", 399, 1}, {"second", "second failed job", "checks", "", "FAILED", 302, 2}, {"checks", "passing job", "checks", "", "PASSED", 400, 4}}, 1},
		{"target pass in failed scheduled run stays pass", "pass", []observation{{"checks", "failed scheduled job", "checks", "", "PASSED", 301, 1}}, 0},
	} {
		// Only two or more reports have an arrival order to reverse.
		orders := []bool{false}
		if len(row.observations) >= 2 {
			orders = append(orders, true)
		}
		for _, reversed := range orders {
			name := "D13 " + row.name
			if reversed {
				name += " in reversed arrival order"
			}
			t.Run(name, func(t *testing.T) {
				rig := newActionsResultsRig(t)
				issue := targetIssue(t, rig, "")
				ids := make([]string, len(row.observations))
				for n := range row.observations {
					index := n
					if reversed {
						index = len(row.observations) - 1 - n
					}
					observation := row.observations[index]
					body := completeTargetReportBody(actionsPullHead)
					body["unit"], body["configuration"] = observation.unit, observation.configuration
					body["records"].([]any)[0].(map[string]any)["status"] = observation.status
					body["summaries"].([]any)[0].(map[string]any)["status"] = observation.status
					ids[index] = postTargetObservation(t, rig, body, observation.job, observation.display, observation.checkRun, observation.attempt)
				}
				check := readTargetOutcome(t, rig, issue, row.want)
				want := row.observations[row.deciding]
				if check.CI.JobName != want.display || check.CI.Run != want.display || check.CI.RunAttempt != want.attempt || check.CI.CheckRunID != want.checkRun ||
					check.CI.RunID != 47761148249 || !strings.HasSuffix(check.CI.JobURL, fmt.Sprintf("/job/%d", want.checkRun)) ||
					check.CI.SourceCommit != actionsPullHead || !strings.Contains(check.CI.Result, ids[row.deciding]) {
					t.Fatalf("wrong deciding report, want %+v: %+v", want, check.CI)
				}
				for index, observation := range row.observations {
					if row.want == "fail" && observation.status == "FAILED" && !slices.Contains(check.CI.Reports, ids[index]) {
						t.Fatalf("effective failure omitted from evidence: %+v", check.CI)
					}
				}
			})
		}
	}
}

func targetBaseRows(t *testing.T) {
	t.Helper()
	for _, row := range []struct {
		name, terminalStatus, execution, want, reason string
		links                                         int
		broken, cycle, conflict, headFailure          bool
		externalAt                                    int
	}{
		{name: "two explicit links", links: 2, terminalStatus: "PASSED", execution: "executed", want: "pass", externalAt: -1},
		{name: "broken second link", links: 2, broken: true, want: "no_result", reason: "no report or explicit nonselection", externalAt: -1},
		{name: "base failure is no head failure", links: 2, terminalStatus: "FAILED", execution: "executed", want: "no_result", reason: "base target failed", externalAt: -1},
		{name: "head failure dominates terminal pass", links: 2, terminalStatus: "PASSED", execution: "executed", headFailure: true, want: "fail", reason: "FAILED", externalAt: -1},
		{name: "cycle", links: 2, cycle: true, want: "no_result", reason: "cycle", externalAt: -1},
		{name: "conflicting bases", links: 2, conflict: true, terminalStatus: "PASSED", execution: "executed", want: "no_result", reason: "conflicting selection bases", externalAt: -1},
		{name: "external head rejects reused terminal", links: 2, terminalStatus: "PASSED", execution: "reused-remote", want: "no_result", reason: "external", externalAt: 0},
		{name: "external intermediate rejects retagged terminal", links: 3, terminalStatus: "PASSED", execution: "reused-local", want: "no_result", reason: "external", externalAt: 1},
		{name: "external terminal rejects reuse", links: 2, terminalStatus: "PASSED", execution: "reused-remote", want: "no_result", reason: "external", externalAt: 2},
		{name: "external intermediate permits executed terminal", links: 3, terminalStatus: "PASSED", execution: "executed", want: "pass", externalAt: 1},
	} {
		t.Run("D14 "+row.name, func(t *testing.T) {
			rig := newActionsResultsRig(t)
			issue := targetIssue(t, rig, "")
			heads := []string{actionsPullHead}
			for index := 1; index <= row.links; index++ {
				heads = append(heads, fmt.Sprintf("%040x", 1000+index))
			}
			for index := range row.links {
				if row.broken && index == 1 {
					continue
				}
				base := heads[index+1]
				if row.cycle && index == row.links-1 {
					base = heads[0]
				}
				tags := []string{}
				if index == row.externalAt {
					tags = []string{"external"}
				}
				postTargetSelection(t, rig, heads[index], base, "", tags)
			}
			if row.conflict {
				postTargetSelection(t, rig, heads[0], actionsOtherCommit, "", []string{})
			}
			if row.terminalStatus != "" {
				body := completeTargetReportBody(heads[row.links])
				record := body["records"].([]any)[0].(map[string]any)
				record["status"], record["execution"] = row.terminalStatus, row.execution
				if row.externalAt == row.links {
					record["tags"] = []string{"external"}
				}
				body["summaries"].([]any)[0].(map[string]any)["status"] = row.terminalStatus
				postTargetObservation(t, rig, body, "terminal", "terminal job (share 4)", 401, 1)
			}
			if row.headFailure {
				body := completeTargetReportBody(actionsPullHead)
				body["records"].([]any)[0].(map[string]any)["status"] = "FAILED"
				body["summaries"].([]any)[0].(map[string]any)["status"] = "FAILED"
				postTargetObservation(t, rig, body, "head", "failing head job", 402, 1)
			}
			check := readTargetOutcome(t, rig, issue, row.want)
			if row.reason != "" && !strings.Contains(check.CI.Detail, row.reason) {
				t.Fatalf("missing base refusal %q: %+v", row.reason, check.CI)
			}
			if !row.conflict && !row.headFailure && check.CI.SelectionBase != heads[1] {
				t.Fatalf("immediate base lost: %+v", check.CI)
			}
			if row.want == "pass" && (check.CI.SourceCommit != heads[row.links] || !strings.Contains(check.CI.Line, heads[1]) || !strings.Contains(check.CI.Line, heads[row.links])) {
				t.Fatalf("terminal or immediate provenance lost: %+v", check.CI)
			}
			if row.headFailure && (check.CI.SelectionBase != "" || check.CI.SourceCommit != actionsPullHead || check.CI.JobName != "failing head job") {
				t.Fatalf("head failure borrowed base provenance: %+v", check.CI)
			}
		})
	}
	for _, links := range []int{citarget.MaxBaseLinks, citarget.MaxBaseLinks + 1} {
		t.Run(fmt.Sprintf("D14 explicit boundary %d links", links), func(t *testing.T) {
			rig := newActionsResultsRig(t)
			issue := targetIssue(t, rig, "")
			// Only the large boundary fixture bypasses authenticated POSTs.
			// Both terminal evidence and the deciding read use the real routes.
			_, err := rig.database.Pool.Exec(t.Context(), `
with headers as (
    insert into ci_selection_reports(project_key,repository,commit_sha,base_sha,bazel_configuration,header)
    select $1,$2,case when n=0 then $3 else lpad(to_hex(n),40,'0') end,
           lpad(to_hex(n+1),40,'0'),'','{}'::jsonb
    from generate_series(0,$4::int-1) n returning id
)
insert into ci_selection_rows(report_id,target,selected,tags)
select id,'//example:checks_test',false,'[]'::jsonb from headers`,
				actionsProject, actionsRepository, actionsPullHead, links)
			if err != nil {
				t.Fatal(err)
			}
			body := completeTargetReportBody(fmt.Sprintf("%040x", links))
			postTargetObservation(t, rig, body, "terminal", "terminal", 501, 1)
			want := "pass"
			if links > citarget.MaxBaseLinks {
				want = "no_result"
			}
			check := readTargetOutcome(t, rig, issue, want)
			if check.CI.SelectionBase != fmt.Sprintf("%040x", 1) {
				t.Fatalf("bound fixture lost immediate base: %+v", check.CI)
			}
			if want == "pass" && check.CI.SourceCommit != fmt.Sprintf("%040x", links) {
				t.Fatalf("exact-bound pass lost terminal: %+v", check.CI)
			}
			if want == "no_result" && !strings.Contains(check.CI.Detail, fmt.Sprintf("%d-link", citarget.MaxBaseLinks)) {
				t.Fatalf("over-bound reason omits bound: %+v", check.CI)
			}
		})
	}
}

func targetStatusRows(t *testing.T) {
	t.Helper()
	for _, row := range []struct{ status, want string }{
		{"TIMEOUT", "fail"}, {"REMOTE_FAILURE", "fail"}, {"INCOMPLETE", "fail"},
		{"FAILED_TO_BUILD", "fail"}, {"TOOL_HALTED_BEFORE_TESTING", "fail"},
		{"NO_STATUS", "no_result"}, {"FUTURE_UNKNOWN", "no_result"},
	} {
		t.Run("D15 Bazel status "+row.status, func(t *testing.T) {
			rig := newActionsResultsRig(t)
			issue := targetIssue(t, rig, "")
			body := completeTargetReportBody(actionsPullHead)
			body["records"].([]any)[0].(map[string]any)["status"] = row.status
			body["summaries"].([]any)[0].(map[string]any)["status"] = row.status
			postTargetObservation(t, rig, body, "checks", "checks", 601, 1)
			check := readTargetOutcome(t, rig, issue, row.want)
			if !strings.Contains(check.CI.Detail, row.status) {
				t.Fatalf("Bazel status missing from explanation: %+v", check.CI)
			}
		})
	}
	for _, row := range []struct {
		name, want                                                                string
		retry, missingShard, missingSummary, external, multipleRuns, finalFailure bool
	}{
		{name: "FLAKY completed final retries", retry: true, want: "pass"},
		{name: "FLAKY without completed summary", retry: true, missingSummary: true, want: "no_result"},
		{name: "FLAKY final retry still failed", retry: true, finalFailure: true, want: "fail"},
		{name: "missing required shard", missingShard: true, want: "no_result"},
		{name: "mixed effective execution kinds", want: "pass"},
		{name: "external mixed execution kinds", external: true, want: "no_result"},
		{name: "multiple required runs", multipleRuns: true, want: "pass"},
		{name: "missing required run", multipleRuns: true, missingShard: true, want: "no_result"},
	} {
		t.Run("D15 "+row.name, func(t *testing.T) {
			rig := newActionsResultsRig(t)
			issue := targetIssue(t, rig, `ci_test="TestChecks/nested"`)
			body := completeTargetReportBody(actionsPullHead)
			first := body["records"].([]any)[0].(map[string]any)
			summary := body["summaries"].([]any)[0].(map[string]any)
			summary["shards"], summary["total"] = 2, 2
			if row.external {
				first["tags"] = []string{"external"}
			}
			second := targetReportBody(actionsPullHead)["records"].([]any)[0].(map[string]any)
			second["id"].(map[string]any)["shard"] = 2
			second["execution"] = "reused-remote"
			if row.multipleRuns {
				summary["runs"], summary["shards"] = 2, 1
				second["id"].(map[string]any)["run"] = 2
				second["id"].(map[string]any)["shard"] = 1
			}
			if row.retry {
				first["status"] = "FAILED"
				first["cases"] = []any{map[string]any{"name": "TestChecks/nested", "status": "fail"}}
				second["id"].(map[string]any)["shard"] = 1
				second["id"].(map[string]any)["attempt"] = 2
				second["execution"] = "executed"
				summary["status"], summary["shards"] = "FLAKY", 1
				if row.finalFailure {
					second["status"] = "FAILED"
				}
			}
			if !row.missingShard {
				body["records"] = []any{first, second}
			}
			if row.missingSummary {
				body["summaries"] = []any{}
			}
			id := postTargetObservation(t, rig, body, "checks", "checks", 602, 1)
			check := readTargetOutcome(t, rig, issue, row.want)
			if row.want == "pass" {
				wantKinds := []string{"executed", "reused-remote"}
				if row.retry {
					wantKinds = []string{"executed"}
				}
				if !slices.Equal(check.CI.Execution, wantKinds) || !slices.Contains(check.CI.Reports, id) {
					t.Fatalf("effective execution/evidence: %+v, want %v", check.CI, wantKinds)
				}
			}
			if row.retry {
				var raw []byte
				if err := rig.database.Pool.QueryRow(t.Context(), `select records from ci_target_rows where report_id=$1::uuid`, id).Scan(&raw); err != nil {
					t.Fatal(err)
				}
				var records []citarget.Record
				if err := json.Unmarshal(raw, &records); err != nil {
					t.Fatal(err)
				}
				wantFinal := "PASSED"
				if row.finalFailure {
					wantFinal = "FAILED"
				}
				if len(records) != 2 || records[0].Status != "FAILED" || records[0].Cases[0].Status != "fail" || records[1].ID.Attempt != 2 || records[1].Status != wantFinal {
					t.Fatalf("raw failed retry was discarded: %s", raw)
				}
			}
		})
	}
	targetMalformedRows(t)
}

func targetMalformedRows(t *testing.T) {
	t.Helper()
	for _, row := range []struct {
		name   string
		change func(map[string]any)
	}{
		{"partial result identity", func(body map[string]any) {
			delete(body["records"].([]any)[0].(map[string]any)["id"].(map[string]any), "shard")
		}},
		{"missing status", func(body map[string]any) { delete(body["records"].([]any)[0].(map[string]any), "status") }},
		{"unknown execution", func(body map[string]any) { body["records"].([]any)[0].(map[string]any)["execution"] = "job-success" }},
		{"malformed case", func(body map[string]any) {
			body["records"].([]any)[0].(map[string]any)["cases"] = []any{map[string]any{"name": "TestA", "status": "unknown"}}
		}},
		{"missing declared configuration", func(body map[string]any) { delete(body, "configuration") }},
		{"contradictory duplicate", func(body map[string]any) {
			other := targetReportBody(actionsPullHead)["records"].([]any)[0].(map[string]any)
			other["status"] = "FAILED"
			body["records"] = append(body["records"].([]any), other)
		}},
		{"oversized batch", func(body map[string]any) {
			records := make([]any, citarget.MaxRecords+1)
			for index := range records {
				records[index] = body["records"].([]any)[0]
			}
			body["records"] = records
		}},
	} {
		t.Run("D15 atomic refusal "+row.name, func(t *testing.T) {
			rig := newActionsResultsRig(t)
			issue := targetIssue(t, rig, "")
			body := completeTargetReportBody(actionsPullHead)
			row.change(body)
			// A valid earlier target in the same request must not survive.
			valid := targetReportBody(actionsPullHead)["records"].([]any)[0].(map[string]any)
			valid["id"].(map[string]any)["label"] = "//example:other_test"
			body["records"] = append([]any{valid}, body["records"].([]any)...)
			token := rig.actionsToken(t, actionsProbeOwnClaims, workflowRefs(actionsCIWorkflowPath))
			response := agentRequest(t, rig.handler, http.MethodPost, "/api/v1/projects/"+actionsProject+"/ci-targets", body, token)
			if code, _ := refusalOf(t, response); response.Code != http.StatusBadRequest || code != "RESULT_INPUT" {
				t.Fatalf("invalid report accepted: %d %s", response.Code, response.Body.String())
			}
			for _, table := range []string{"ci_target_reports", "ci_target_rows"} {
				var count int
				if err := rig.database.Pool.QueryRow(t.Context(), "select count(*) from "+table).Scan(&count); err != nil {
					t.Fatal(err)
				}
				if count != 0 {
					t.Fatalf("refused report left %d rows in %s", count, table)
				}
			}
			readTargetOutcome(t, rig, issue, "no_result")
		})
	}
}
