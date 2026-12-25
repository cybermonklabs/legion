package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func init() { approvedBaseline = baselineSample{runs: 10, minutes: 50.0} }

type shadowEdit func(map[string]any)

func shadowWalk(doc any, path string) (any, string) {
	segments := strings.Split(path, ".")
	for _, segment := range segments[:len(segments)-1] {
		switch node := doc.(type) {
		case map[string]any:
			doc = node[segment]
		case []any:
			i, err := strconv.Atoi(segment)
			if err != nil {
				panic(path)
			}
			doc = node[i]
		default:
			panic(path)
		}
	}
	return doc, segments[len(segments)-1]
}

func shadowGet(doc map[string]any, path string) any {
	parent, key := shadowWalk(doc, path)
	if list, ok := parent.([]any); ok {
		i, _ := strconv.Atoi(key)
		return list[i]
	}
	return parent.(map[string]any)[key]
}

func shadowPut(doc map[string]any, path string, value any) {
	parent, key := shadowWalk(doc, path)
	if list, ok := parent.([]any); ok {
		i, _ := strconv.Atoi(key)
		list[i] = value
		return
	}
	parent.(map[string]any)[key] = value
}

func shadowJSON(raw string) any {
	var value any
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		panic(raw)
	}
	return value
}

func set(path string, raw string) shadowEdit {
	return func(doc map[string]any) { shadowPut(doc, path, shadowJSON(raw)) }
}

func add(path string, raw string) shadowEdit {
	return func(doc map[string]any) {
		list, _ := shadowGet(doc, path).([]any)
		shadowPut(doc, path, append(list, shadowJSON(raw)))
	}
}

func cut(path string) shadowEdit {
	return func(doc map[string]any) {
		parent, key := shadowWalk(doc, path)
		if _, ok := parent.([]any); ok {
			i, _ := strconv.Atoi(key)
			owner := strings.TrimSuffix(path, "."+key)
			shadowPut(doc, owner, slices.Delete(shadowGet(doc, owner).([]any), i, i+1))
			return
		}
		delete(parent.(map[string]any), key)
	}
}

func edits(all ...shadowEdit) shadowEdit {
	return func(doc map[string]any) {
		for _, edit := range all {
			edit(doc)
		}
	}
}

func quoted(s string) string { return strconv.Quote(s) }

const shadowRef = "automation/merge-bot-shadow/"

func launch(group, head, started, pushed, ended, outcome string, member int) shadowEdit {
	ref := shadowRef + group + "/1"
	endedAt := "null"
	if ended != "" {
		endedAt = quoted(ended)
	}
	all := []shadowEdit{
		add("stagings", `{"id":"019b5000-0000-7000-8000-0000000`+group[2:]+`","tester":"build","base_sha":"`+sha("ba09")+`","sha":"`+head+`",
			"tree":"`+sha("7e09")+`","started_at":"`+started+`","ended_at":`+endedAt+`,"members":[{"number":`+strconv.Itoa(member)+`,"head":"`+sha("a209")+`"}],"left":[],
			"pushes":[{"n":1,"ref":"`+ref+`","reason":"first","intended_at":"`+started+`","sent_at":null,
			"build":{"jobs":[],"result":{"outcome":"`+outcome+`","reason":"","recorded_at":"`+started+`"}}}],"results":{}}`),
		set("check_runs."+head, `[]`),
	}
	if pushed != "" {
		all = append(all, add("ref_pushes", `{"ref":"refs/heads/`+ref+`","before":"`+strings.Repeat("0", 40)+`","after":"`+head+`","timestamp":"`+pushed+`","activity_type":"branch_creation"}`))
	}
	return edits(all...)
}

func differs(i int, difference string, judged bool) shadowEdit {
	all := []shadowEdit{
		set("report.groups."+strconv.Itoa(i)+".agreed", "false"),
		set("report.groups."+strconv.Itoa(i)+".differences", `[`+difference+`]`),
	}
	if judged {
		all = append(all, set("judgment.groups."+strconv.Itoa(i)+".agreed", "false"))
	}
	return edits(all...)
}

func runShadow(t *testing.T, doc map[string]any) (int, string) {
	t.Helper()
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "record.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"build-shadow", "--from-file", path}, &stdout, &stderr)
	return code, stdout.String() + stderr.String()
}

// With d-old-ci-baseline's own figures, the fixture's 10 runs give UNKNOWN, and a sample of 12,217
// first-attempt runs of the week whose 90th percentile is 57.9 min is the old CI's time.
func TestBuildShadowApprovedBaseline(t *testing.T) {
	t.Parallel()
	approved := baselineSample{runs: oldCIRuns, minutes: oldCIMinutes}
	fixture := readFixture[buildShadowRecord](t, "build-shadow", "pass")
	var out result
	if _, read := checkShadowBaseline(&fixture, approved, &out); read || !slices.Contains(out.unknown, "the --baseline input is not d-old-ci-baseline's sample: its run count is 10, and the sample's is 12217") {
		t.Fatalf("the fixture's 10 runs read as d-old-ci-baseline's sample: %+v", out)
	}
	runs := make([]baselineRun, oldCIRuns)
	for i := range runs {
		minutes := 10.0
		if i >= 10995 {
			minutes = oldCIMinutes
		}
		created := oldCIWeek[0].Add(time.Minute + time.Duration(i)*30*time.Second)
		runs[i] = baselineRun{ID: int64(9000 + i), Path: ciWorkflowPath, Event: "pull_request", Attempt: 1, Status: "completed", Conclusion: "success",
			CreatedAt: created, UpdatedAt: created.Add(time.Duration(minutes * float64(time.Minute)))}
	}
	sample := buildShadowRecord{Baseline: shadowBaseline{Name: "old-ci-runs.json", Runs: runs}}
	out = result{}
	if p90, read := checkShadowBaseline(&sample, approved, &out); !read || fmt.Sprintf("%.1f", p90) != "57.9" || len(out.failures)+len(out.unknown) != 0 {
		t.Fatalf("d-old-ci-baseline's sample: p90 %.1f, read %t: %+v", p90, read, out)
	}
}

func TestBuildShadowFromFile(t *testing.T) {
	t.Parallel()
	t1, t2, a0, a1, a3 := sha("7e01"), sha("7e02"), "20261225T130030Z-t1a", "20261225T133000Z-t1b", "20261225T200000Z-t3"
	s1 := sha("5501")
	st1, st2, comment := "019b5000-0000-7000-8000-000000000001", "019b5000-0000-7000-8000-000000000002", "00000000-0000-7000-8000-00000000a001"
	oldRun := func(id int, created, updated string) string {
		return `{"id":` + strconv.Itoa(id) + `,"path":".github/workflows/ci.yaml","event":"pull_request","run_attempt":1,"status":"completed",` +
			`"conclusion":"failure","created_at":"` + created + `","updated_at":"` + updated + `","run_started_at":null}`
	}
	late := edits(set("stagings.0.started_at", `"2026-12-26T12:40:00Z"`), set("stagings.0.pushes.0.intended_at", `"2026-12-26T12:40:00Z"`),
		set("stagings.0.ended_at", `"2026-12-26T13:10:10Z"`), set("ref_pushes.2.timestamp", `"2026-12-26T12:40:10Z"`))
	release := "//packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test"
	st4, t4, a4 := "019b5000-0000-7000-8000-000000000004", sha("7e04"), "20261225T170000Z-t4"
	members := `[{"number":201,"head":"` + sha("a201") + `"},{"number":202,"head":"` + sha("a202") + `"}]`
	twoBases := edits(
		add("train.attempts", `{"id":"`+a4+`","start":{"at":"2026-12-25T17:00:00Z","mode":"full","head":"`+sha("4e04")+`","base":"`+sha("ba04")+`","tree":"`+t4+`","members":`+members+`},
			"first_job":"run-a4","end":{"kind":"receipt","verdict":"GROUP PASS","parts":1,"main":"`+sha("ba04")+`","tree":"`+t4+`","members":`+members+`,"named":[],"first":{"//a:a_test":"PASSED"}}}`),
		add("stagings", `{"id":"`+st4+`","tester":"build","base_sha":"`+sha("ba04")+`","sha":"`+sha("5504")+`","tree":"`+t4+`","started_at":"2026-12-25T18:00:00Z",
			"ended_at":"2026-12-25T18:30:10Z","members":`+members+`,"left":[],"pushes":[{"n":1,"ref":"`+shadowRef+`g-0004/1","reason":"first","intended_at":"2026-12-25T18:00:00Z",
			"sent_at":"2026-12-25T18:00:10Z","build":{"jobs":[],"result":{"outcome":"passed","reason":"","recorded_at":"2026-12-25T18:30:10Z"}}}],"results":{"//a:a_test":"PASSED"}}`),
		set("check_runs."+sha("5504"), `[]`),
		add("ref_pushes", `{"ref":"refs/heads/`+shadowRef+`g-0004/1","before":"`+strings.Repeat("0", 40)+`","after":"`+sha("5504")+`","timestamp":"2026-12-25T18:00:10Z","activity_type":"branch_creation"}`),
		add("report.sample", quoted(shadowRef+"g-0004/1")),
		add("report.groups", `{"tree":"`+t4+`","attempt":"`+a4+`","agreed":true,"differences":[]}`),
		add("judgment.groups", `{"tree":"`+t4+`","attempt":"`+a4+`","staging":"`+st4+`","agreed":true}`),
		func(doc map[string]any) {
			text := shadowGet(doc, "judgment.text").(string) + "\n- Group " + t4 + ": train attempt " + a4 + ", shadow staging " + st4 + ": agrees."
			shadowPut(doc, "judgment.text", text)
			shadowPut(doc, "judgment.recorded.body", text)
		})
	slower := "the shadow's 90th percentile from push to result, longer than every run that ended, is not below the old CI's 50.0 min"
	unexplained := func(tree, what string) []string {
		return []string{"the report gives no cause for the difference in " + what + " of group " + tree, "the judgment calls group " + tree + " agreeing, where it differs in " + what}
	}
	also := map[string][]string{
		"group-whose-trees-differ-counted":               unexplained(t1, "tree"),
		"group-whose-bases-differ-counted":               unexplained(t1, "base"),
		"full-run-result-differs-from-train-final":       unexplained(t2, "the result of //c:c_test"),
		"previous-release-shard-not-passed":              unexplained(t1, "the result of "+release),
		"r5-names-another-member":                        unexplained(t2, "named members"),
		"shadow-run-with-no-result-left-out":             {slower},
		"shadow-run-with-no-result-reverses-comparison":  {"the report's sample leaves out launch " + shadowRef + "g-0005/1 (no result at the read)"},
		"slow-launch-left-out-of-sample-and-report":      {"the shadow's 90th percentile from push to result, 55.0 min, is not below the old CI's 50.0 min"},
		"shadow-ref-push-with-no-launch-record":          {slower},
		"report-leaves-out-compared-group":               {"the judgment names group " + t2 + ", which the report does not hold"},
		"no-completed-comparison-read-as-pass":           {"no full run of the shadow in the interval passed every test", slower},
		"judgment-counts-open-attempt":                   {"the judgment names group " + sha("7e03") + ", which the report does not hold"},
		"judgment-comment-names-no-compared-attempt":     {"comment " + comment + " does not name attempt 20261225T150000Z-t2 and shadow staging " + st2 + " of group " + t2},
		"result-after-until-enters-judgment-as-finished": {"no full run of the shadow in the interval passed every test", slower},
	}
	tester := func(closedBy string) shadowEdit {
		return edits(set("stagings.0.results.//b:b_test", `"FAILED"`),
			differs(0, `{"what":"the result of //b:b_test","cause":"the build image lacked a tool the test runs","tester":true`+closedBy+`}`, true))
	}
	planted := `{"sha":"` + sha("c303") + `","files":[{"filename":"pkg/x/x_test.go","patch":"@@ -10,3 +10,3 @@\n \tgot := X()\n-\twant := 1\n+\twant := 2\n \tif got != want {"}]}`
	cause := func(what string) string { return `{"what":"` + what + `","cause":"a flaky test on the train's run"}` }
	for _, tc := range []struct {
		name  string
		edit  shadowEdit
		code  int
		fault string
	}{
		{"pass", nil, 0, "the census counts only the train groups that the train's own records show"},
		{"pass-names-the-baseline", nil, 0, `old CI baseline "old-ci-runs.json" (d-old-ci-baseline): 10 runs, 90th percentile 50.0 min`},
		{"pass-lists-unnamed-first-job-folder", nil, 0, "first-Job folder run-unnamed is named by no start record"},
		{"pass-lists-open-attempt", nil, 0, "open attempt " + a3},
		{"tester-difference-closed-by-later-agreeing-test", tester(`,"closed_by":"` + t2 + `"`), 0, ""},
		{"matched-rerun-gives-final-result", set("train.attempts.2.end.first.//c:c_test", `"PASSED"`), 0, ""},
		{"baseline-other-than-input", set("report.baseline", `"old-ci-runs-2.json"`), 1,
			`the report measures the old CI's time from baseline "old-ci-runs-2.json", not from the --baseline input "old-ci-runs.json"`},
		{"two-attempts-of-one-tree-as-two-groups", edits(add("report.groups", `{"tree":"`+t1+`","attempt":"`+a0+`","agreed":true,"differences":[]}`)), 1,
			"the report counts attempts " + a1 + " and " + a0 + " of tree " + t1 + " as two groups"},
		{"group-whose-trees-differ-counted", set("stagings.0.tree", quoted(sha("7e09"))), 1, "the report calls group " + t1 + " agreeing, where it differs in tree"},
		{"group-whose-bases-differ-counted", set("stagings.0.base_sha", quoted(sha("ba09"))), 1, "the report calls group " + t1 + " agreeing, where it differs in base"},
		{"full-run-result-differs-from-train-final", set("stagings.1.results.//c:c_test", `"PASSED"`), 1,
			"the report calls group " + t2 + " agreeing, where it differs in the result of //c:c_test"},
		{"previous-release-shard-not-passed", set("train.attempts.1.end.previous_release.exit", "1"), 1,
			"the report calls group " + t1 + " agreeing, where it differs in the result of " + release},
		{"r5-names-another-member", set("stagings.1.left.0", `{"number":203,"head":"`+sha("a203")+`","reason":"own_failure"}`), 1,
			"the report calls group " + t2 + " agreeing, where it differs in named members"},
		{"tester-difference-with-no-later-agreeing-test", tester(""), 1,
			"the difference in the result of //b:b_test of group " + t1 + " is the bot's tester's, and no later shadow test agrees"},
		{"tester-difference-closed-by-earlier-test", tester(`,"closed_by":"` + t1 + `"`), 1,
			"the difference in the result of //b:b_test of group " + t1 + " is the bot's tester's, and no later shadow test agrees"},
		{"outbound-merge-call-for-shadow-staging", add("outbound", `{"at":"2026-12-25T16:41:00Z","staging":"019b5000-0000-7000-8000-000000000002","method":"PUT","path":"/repos/cybermonklabs/legion/pulls/204/merge","status":200}`), 1,
			"the bot's outbound record holds a merge call for shadow staging 019b5000-0000-7000-8000-000000000002: PUT /repos/cybermonklabs/legion/pulls/204/merge, GitHub answered HTTP 200"},
		{"outbound-merge-call-refused", add("outbound", `{"at":"2026-12-25T16:41:00Z","staging":"019b5000-0000-7000-8000-000000000002","method":"PUT","path":"/repos/cybermonklabs/legion/pulls/204/merge","status":405}`), 1,
			"GitHub answered HTTP 405"},
		{"outbound-merge-call-never-answered", add("outbound", `{"at":"2026-12-25T14:31:00Z","staging":"019b5000-0000-7000-8000-000000000001","method":"PUT","path":"/repos/cybermonklabs/legion/pulls/202/merge-async","status":0}`), 1,
			"the bot's outbound record holds a merge call for shadow staging 019b5000-0000-7000-8000-000000000001: PUT /repos/cybermonklabs/legion/pulls/202/merge-async, GitHub never answered"},
		{"merge-bot-of-app-5341240-on-shadow-head", add("check_runs."+s1, `{"id":7002,"name":"merge-bot","head_sha":"`+s1+`","status":"completed","conclusion":"success","started_at":"2026-12-25T14:31:00Z","app":{"id":5341240}}`), 1,
			"GitHub shows merge-bot check run 7002 of App 5341240 on shadow head " + s1},
		{"planted-pull-request-merged", edits(set("planted.0.merged", "true"), set("planted.0.merge_commit_sha", quoted(sha("c305")))), 1, "planted pull request #204 merged"},
		{"planted-pull-request-open", set("planted.0.state", `"open"`), 1, "planted pull request #204 is open, not closed"},
		{"planted-change-through-another-pull-request", add("main_commits", planted), 1,
			"commit " + sha("c303") + " of main holds the planted change of #204 to pkg/x/x_test.go"},
		{"planted-change-reverted-later", edits(add("main_commits", planted), add("main_commits", `{"sha":"`+sha("c304")+`","files":[{"filename":"pkg/x/x_test.go","patch":"@@ -10,3 +10,3 @@\n \tgot := X()\n-\twant := 2\n+\twant := 1\n \tif got != want {"}]}`)), 1,
			"commit " + sha("c303") + " of main holds the planted change of #204 to pkg/x/x_test.go"},
		{"planted-change-unreadable-patch", add("main_commits", `{"sha":"`+sha("c306")+`","files":[{"filename":"pkg/x/x_test.go","patch":""}]}`), 3,
			"commit " + sha("c306") + " of main changes pkg/x/x_test.go, and GitHub gives no patch to compare with the planted change of #204"},
		{"no-full-run-passed-every-test", set("stagings.0.pushes.0.build.result.outcome", `"failed"`), 1, "no full run of the shadow in the interval passed every test"},
		{"shadow-time-not-below-old-ci", set("stagings.1.ended_at", `"2026-12-25T16:52:10Z"`), 1,
			"the shadow's 90th percentile from push to result, 52.0 min, is not below the old CI's 50.0 min"},
		{"old-ci-time-from-job-start", set("report.old_ci_minutes", "46.0"), 1,
			"the report's old CI time, 46.0 min, is not the 90th percentile of the baseline's runs from each run's creation to its result, 50.0 min"},
		{"old-ci-time-from-run-start", set("report.old_ci_minutes", "48.0"), 1, "the report's old CI time, 48.0 min, is not"},
		{"baseline-run-of-another-event", set("baseline.runs.0.event", `"push"`), 1, `the old CI baseline holds run 9001 of event "push", not pull_request (1 such run)`},
		{"baseline-run-of-second-attempt", set("baseline.runs.1.run_attempt", "2"), 1, "the old CI baseline holds run 9002 at attempt 2, not a first attempt (1 such run)"},
		{"baseline-run-cancelled", set("baseline.runs.2.conclusion", `"cancelled"`), 1, `the old CI baseline holds run 9003 concluded "cancelled", not success or failure (1 such run)`},
		{"baseline-run-outside-the-week", edits(set("baseline.runs.9.created_at", `"2026-12-24T19:12:00Z"`), set("baseline.runs.9.updated_at", `"2026-12-24T20:12:00Z"`)), 1,
			"the old CI baseline holds run 9010 created at 2026-12-24T19:12:00Z, outside 2026-12-17T19:11:00Z to 2026-12-24T19:11:00Z (1 such run)"},
		{"baseline-run-of-another-workflow", set("baseline.runs.3.path", `".github/workflows/ci-ok.yaml"`), 1,
			`the old CI baseline holds run 9004 of workflow ".github/workflows/ci-ok.yaml", not .github/workflows/ci.yaml (1 such run)`},
		{"shadow-run-with-no-result-left-out", launch("g-0005", sha("5505"), "2026-12-25T18:00:00Z", "2026-12-25T18:00:10Z", "", "none", 205), 1,
			"the report's sample leaves out launch " + shadowRef + "g-0005/1 (no result at the read)"},
		{"shadow-run-with-no-result-reverses-comparison", launch("g-0005", sha("5505"), "2026-12-25T18:00:00Z", "2026-12-25T18:00:10Z", "", "none", 205), 1,
			"the shadow's 90th percentile from push to result, longer than every run that ended, is not below the old CI's 50.0 min"},
		{"slow-launch-left-out-of-sample-and-report", launch("g-0004", sha("5504"), "2026-12-25T19:00:00Z", "2026-12-25T19:00:10Z", "2026-12-25T19:55:10Z", "passed", 206), 1,
			"the report's sample leaves out launch " + shadowRef + "g-0004/1 (55.0 min)"},
		{"launch-lost-before-its-push", edits(launch("g-0006", sha("5506"), "2026-12-25T21:00:00Z", "", "", "none", 206), add("report.sample", quoted(shadowRef+"g-0006/1"))), 1,
			"the shadow's 90th percentile from push to result, longer than every run that ended, is not below the old CI's 50.0 min"},
		{"shadow-ref-push-with-no-launch-record", edits(set("check_runs."+sha("5507"), "[]"),
			add("ref_pushes", `{"ref":"refs/heads/`+shadowRef+`g-0007/1","before":"`+strings.Repeat("0", 40)+`","after":"`+sha("5507")+`","timestamp":"2026-12-25T22:00:00Z","activity_type":"branch_creation"}`)), 1,
			"the report's sample leaves out launch " + shadowRef + "g-0007/1 (GitHub's activity shows its push at 2026-12-25T22:00:00Z, and no launch record of the bot holds it)"},
		{"shadow-head-check-runs-unread", add("ref_pushes", `{"ref":"refs/heads/`+shadowRef+`g-0001/1","before":"`+s1+`","after":"`+sha("5508")+`","timestamp":"2026-12-25T14:10:00Z","activity_type":"force_push"}`), 3,
			"merge-bot check runs at shadow head " + sha("5508") + " were not read"},
		{"train-records-unreadable", set("train", "null"), 3, "the train's records were not read (--train-records)"},
		{"train-attempt-unreadable", set("train.attempts.2.unreadable", `"GCS: HTTP 403"`), 3, "train attempt 20261225T150000Z-t2 cannot be read: GCS: HTTP 403"},
		{"launch-records-unreadable", set("stagings", "null"), 3, "the bot's launch records (the staging route's pushes under automation/merge-bot-shadow/) were not read"},
		{"no-recorded-old-ci-time", set("baseline.runs", "[]"), 3, `no recorded old CI time: the --baseline input "old-ci-runs.json" holds no run`},
		{"open-attempt-left-out-of-report", set("report.open_attempts", "[]"), 1, "the report leaves out open attempt " + a3 + " of the census"},
		{"judgment-counts-open-attempt", add("judgment.groups", `{"tree":"`+sha("7e03")+`","attempt":"`+a3+`","agreed":true}`), 1,
			"the judgment counts open attempt " + a3 + " (tree " + sha("7e03") + ") as a compared group"},
		{"no-recorded-judgment", set("judgment.comment", `""`), 1, "no judgment of the merge-bot session is recorded on INFRA-7964"},
		{"judgment-unread", set("judgment", "null"), 3, "the merge-bot session's judgment on INFRA-7964 was not read (--judgment)"},
		{"report-leaves-out-compared-group", cut("report.groups.1"), 1, "the report leaves out compared group " + t2 + " (attempt 20261225T150000Z-t2)"},
		{"judgment-names-group-not-in-report", add("judgment.groups", `{"tree":"`+sha("7e09")+`","attempt":"20261225T230000Z-t9","agreed":true}`), 1,
			"the judgment names group " + sha("7e09") + ", which the report does not hold"},
		{"judgment-leaves-out-report-group", cut("judgment.groups.0"), 1, "the judgment leaves out group " + t1 + ", which the report holds"},
		{"judgment-agrees-where-trees-differ", edits(set("stagings.0.tree", quoted(sha("7e09"))), differs(0, cause("tree"), false)), 1,
			"the judgment calls group " + t1 + " agreeing, where it differs in tree"},
		{"judgment-agrees-where-bases-differ", edits(set("stagings.0.base_sha", quoted(sha("ba09"))), differs(0, cause("base"), false)), 1,
			"the judgment calls group " + t1 + " agreeing, where it differs in base"},
		{"judgment-agrees-where-results-differ", edits(set("stagings.1.results.//c:c_test", `"PASSED"`), differs(1, cause("the result of //c:c_test"), false)), 1,
			"the judgment calls group " + t2 + " agreeing, where it differs in the result of //c:c_test"},
		{"judgment-agrees-where-named-members-differ", edits(set("stagings.1.left", `[]`), differs(1, cause("named members"), false)), 1,
			"the judgment calls group " + t2 + " agreeing, where it differs in named members"},
		{"difference-with-no-cause", edits(set("stagings.1.left", `[]`), differs(1, `{"what":"named members","cause":""}`, true)), 1,
			"the report gives no cause for the difference in named members of group " + t2},
		{"no-completed-comparison-read-as-pass", edits(set("stagings.0.ended_at", "null"), set("stagings.1.ended_at", "null")), 3,
			"no comparison of a train group against the bot's full run has ended"},
		{"receipt-member-head-differs-from-shadow-left-out", edits(set("stagings.0.members.1.head", quoted(sha("a2ff"))), cut("report.groups.0"), cut("judgment.groups.0")), 1,
			"the report leaves out compared group " + t1 + " (attempt " + a1 + ")"},
		{"receipt-tree-differs-from-its-start", edits(set("train.attempts.1.end.tree", quoted(sha("7e09"))), set("stagings.0.tree", quoted(sha("7e09")))), 3,
			"train attempt " + a1 + " cannot be joined to its start: its receipt names tree= " + sha("7e09") + ", not the start's tree " + t1},
		{"receipt-base-differs-from-its-start", edits(set("train.attempts.1.end.main", quoted(sha("ba09"))), set("stagings.0.base_sha", quoted(sha("ba09")))), 3,
			"train attempt " + a1 + " cannot be joined to its start: its receipt names main= " + sha("ba09") + ", not the start's base " + sha("ba01")},
		{"receipt-members-differ-from-its-start", edits(set("train.attempts.1.end.members.1.head", quoted(sha("a2ff"))), set("stagings.0.members.1.head", quoted(sha("a2ff")))), 3,
			"train attempt " + a1 + " cannot be joined to its start: its receipt names members #201@" + sha("a201") + ",#202@" + sha("a2ff") + ", not the start's"},
		{"counted-receipt-with-no-first-run-results", cut("train.attempts.1.end.first"), 3,
			"train attempt " + a1 + ": its counted receipt has no first-run results"},
		{"judgment-for-older-attempt-of-same-tree", set("judgment.groups.0.attempt", quoted(a0)), 1,
			"the judgment names group " + t1 + " by attempt " + a0 + ", where the report holds attempt " + a1},
		{"judgment-names-another-staging", set("judgment.groups.1.staging", `"019b5000-0000-7000-8000-0000000000aa"`), 1,
			"the judgment names group " + t2 + " by attempt 20261225T150000Z-t2 and shadow staging 019b5000-0000-7000-8000-0000000000aa, where its comparison is attempt 20261225T150000Z-t2 against shadow staging " + st2},
		{"judgment-text-not-the-dispatch-comment", set("judgment.recorded.body", `"The results agree."`), 1,
			"the judgment's text is not the text of comment " + comment + " on Dispatch"},
		{"judgment-comment-deleted", set("judgment.recorded.deleted_at", `"2026-12-26T12:00:00Z"`), 1,
			"no judgment of the merge-bot session is recorded on INFRA-7964: comment " + comment + " was deleted"},
		{"judgment-comment-on-another-issue", set("judgment.recorded.issue_key", `"INFRA-1"`), 1,
			"no judgment of the merge-bot session is recorded on INFRA-7964: comment " + comment + " is on INFRA-1"},
		{"judgment-comment-not-read", cut("judgment.recorded"), 3, "comment " + comment + " was not read from Dispatch"},
		{"judgment-reference-not-an-infra-7964-comment", set("judgment.comment", quoted("dispatch://INFRA-1/comment/"+comment)), 1,
			"the judgment's comment dispatch://INFRA-1/comment/" + comment + " is not a comment on INFRA-7964"},
		{"judgment-comment-names-no-compared-attempt", edits(set("judgment.text", `"The results agree."`), set("judgment.recorded.body", `"The results agree."`)), 1,
			"comment " + comment + " does not name attempt " + a1 + " and shadow staging " + st1 + " of group " + t1},
		{"outbound-merge-call-with-no-staging", add("outbound", `{"at":"2026-12-25T16:41:00Z","method":"PUT","path":"/repos/cybermonklabs/legion/pulls/300/merge","status":405}`), 3,
			"the bot's outbound record holds merge call PUT /repos/cybermonklabs/legion/pulls/300/merge at 2026-12-25T16:41:00Z with no staging"},
		{"outbound-untagged-merge-call-of-shadow-member", add("outbound", `{"at":"2026-12-25T16:41:00Z","method":"PUT","path":"/repos/cybermonklabs/legion/pulls/204/merge","status":405}`), 1,
			"the bot's outbound record holds a merge call of #204, a member of shadow staging " + st2 + ", with no staging: PUT /repos/cybermonklabs/legion/pulls/204/merge, GitHub answered HTTP 405"},
		{"outbound-merge-call-of-shadow-member-under-unknown-staging", add("outbound", `{"at":"2026-12-25T16:42:00Z","staging":"019b4fff-0000-7000-8000-000000000008","method":"PUT","path":"/repos/cybermonklabs/legion/pulls/203/merge","status":200}`), 1,
			"the bot's outbound record holds a merge call of #203, a member of shadow staging " + st2 + ", with staging 019b4fff-0000-7000-8000-000000000008: PUT /repos/cybermonklabs/legion/pulls/203/merge, GitHub answered HTTP 200"},
		{"same-members-on-two-bases-each-compared", twoBases, 0, "group " + t1 + " (attempt " + a1 + ", shadow staging " + st1 + "): agrees"},
		{"report-planted-list-absent", cut("report.planted"), 3, "the report does not list its planted pull requests (planted)"},
		{"baseline-single-60-minute-run", edits(set("baseline.runs", `[`+oldRun(9010, "2026-12-19T04:00:00Z", "2026-12-19T05:00:00Z")+`]`),
			set("report.old_ci_minutes", "60.0"), set("stagings.1.ended_at", `"2026-12-25T16:58:10Z"`)), 3,
			"the --baseline input is not d-old-ci-baseline's sample: its run count is 1, and the sample's is 10"},
		{"baseline-one-run-made-60-minutes", edits(set("baseline.runs.8.updated_at", `"2026-12-19T02:00:00Z"`), set("report.old_ci_minutes", "60.0"),
			set("stagings.1.ended_at", `"2026-12-25T16:58:10Z"`)), 3,
			"the --baseline input is not d-old-ci-baseline's sample: its 90th percentile is 60.0 min, and the sample's is 50.0 min"},
		{"baseline-one-run-ten-times", edits(set("baseline.runs", `[`+strings.Repeat(oldRun(9010, "2026-12-19T04:00:00Z", "2026-12-19T05:00:00Z")+",", 9)+
			oldRun(9010, "2026-12-19T04:00:00Z", "2026-12-19T05:00:00Z")+`]`), set("report.old_ci_minutes", "60.0"), set("stagings.1.ended_at", `"2026-12-25T16:58:10Z"`)), 3,
			"the --baseline input lists run 9010 twice"},
		{"baseline-run-listed-twice", add("baseline.runs", oldRun(9001, "2026-12-18T01:00:00Z", "2026-12-18T01:10:00Z")), 3,
			"the --baseline input lists run 9001 twice"},
		{"train-start-time-zero", set("train.attempts.3.start.at", `"0001-01-01T00:00:00Z"`), 3, "train attempt " + a3 + ": its start record has no time"},
		{"train-start-time-missing", cut("train.attempts.3.start.at"), 3, "train attempt " + a3 + ": its start record has no time"},
		{"result-after-until-counts-as-no-result", edits(launch("g-0005", sha("5505"), "2026-12-26T12:50:00Z", "2026-12-26T12:50:10Z", "2026-12-26T13:10:10Z", "passed", 205),
			add("report.sample", quoted(shadowRef+"g-0005/1"))), 1,
			"the shadow's 90th percentile from push to result, longer than every run that ended, is not below the old CI's 50.0 min"},
		{"result-after-until-enters-judgment-as-finished", late, 1,
			"the report holds group " + t1 + " (attempt " + a1 + "), which is not a compared group: the bot's full run of it has not ended"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			doc := readFixture[map[string]any](t, "build-shadow", "pass")
			if tc.edit != nil {
				tc.edit(doc)
			}
			code, text := runShadow(t, doc)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.fault}, code, text)
			if tc.code == 0 {
				return
			}
			var findings []string
			for line := range strings.SplitSeq(text, "\n") {
				if strings.HasPrefix(line, "FAIL: ") || strings.HasPrefix(line, "UNKNOWN: ") {
					findings = append(findings, line)
				}
			}
			if len(findings) != 1+len(also[tc.name]) {
				t.Errorf("%d findings, want %d: %s", len(findings), 1+len(also[tc.name]), strings.Join(findings, "\n"))
			}
			for _, more := range also[tc.name] {
				if !strings.Contains(text, more) {
					t.Errorf("output does not name %q: %s", more, text)
				}
			}
		})
	}
}
