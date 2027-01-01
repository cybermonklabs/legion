package main

import (
	"slices"
	"testing"
)

func TestGroupTargetsReplayRejectsEvidenceFiles(t *testing.T) {
	t.Parallel()
	checkReplayRejectsEvidenceFiles(t, "group-targets", "--query-file", "--query-run")
}

// Each case is group-targets' pass.json with one planted fault. The run failed: //a:a_test ran and
// passed, //b:b_test (tagged external) came from the cache, a build failure kept //c:c_test from
// running, and //d:d_test ran with no test.xml, a missing output. Reports: 0 a, 1 b, 2 c, 3 d.
func TestGroupTargetsFromFile(t *testing.T) {
	t.Parallel()
	const other = "0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f"
	report := func(i int, path ...any) []any { return append([]any{"batches", 0, "reports", i}, path...) }
	several := severalLines{
		"report-names-no-member": {3, "the report that names no member also leaves each of the two members without a report"},
		"member-at-another-head": {2, "the report that names #102 at another head leaves #102 at its staging head without a report"},
	}
	// suiteNamesManualTest adds a test_suite that names the manual test //e:e_test. The planner asks
	// for it (mergebot/build_command/common.sh), so it is a planned test that the bot reaches and
	// reports (buildTargetBatch, mergebot/build_target_reports.go); the run tested it as //a:a_test.
	suiteNamesManualTest := func(r map[string]any) {
		recordAppend(r, map[string]any{"label": "//e:suite", "class": "test_suite", "tags": []any{}, "tests": []any{"//e:e_test"}}, "query")
		recordAppend(r, map[string]any{"label": "//e:e_test", "class": "go_test", "tags": []any{"manual"}, "size": "medium"}, "query")
		stackSet(r, 7, "query_run", "targets")
		for _, path := range [][]any{{"group", "parts", 0, "bep", "tests"}, {"group", "parts", 0, "test_xml"}} {
			stackSet(r, stackValue(r, append(path, "//a:a_test")...), append(slices.Clone(path), "//e:e_test")...)
		}
		recordAppend(r, "//e:e_test", "batches", 0, "selection", "reached")
		e := recordCopy(r, report(0)...)
		e["target"] = "//e:e_test"
		recordAppend(r, e, "batches", 0, "reports")
	}
	// idlePart adds part 3 with what the reader records of a part the bot gave share as its
	// targets: part.json's share, exit 4 and a bep.json of 0 bytes.
	idlePart := func(r map[string]any, share []any) {
		const name = "mbb-01a2a77e-1-k3x9q2-p3"
		job := recordCopy(r, "push", "build", "jobs", 2)
		job["name"], job["run"], job["part"], job["manager_uid"], job["group_exit"] = name, name, 3, "uid-"+name, "4"
		job["objects"] = job["objects"].([]any)[:4]
		recordAppend(r, job, "push", "build", "jobs")
		recordAppend(r, map[string]any{"job": name, "exit": 4, "share": share, "bep": map[string]any{
			"complete": false, "empty": true, "command": "", "commit": "", "base": "", "options": map[string]any{}, "built": []any{}, "tests": map[string]any{},
		}}, "group", "parts")
	}
	for _, tc := range []struct {
		name  string
		edit  func(map[string]any)
		code  int
		fault string
	}{
		{"pass", nil, 0, "4 test targets of //..., 4 reports at " + sha("5a5a")},
		{"test-target-without-report", func(r map[string]any) { stackDrop(r, 0, "batches", 0, "reports") }, 1,
			"//a:a_test, a test target of //..., has no report at the staging commit " + sha("5a5a")},
		{"pass-over-failed-case", func(r map[string]any) {
			stackSet(r, "FAILED", "group", "parts", 0, "bep", "tests", "//a:a_test", "status")
			stackSet(r, "FAILED", "group", "parts", 0, "test_xml", "//a:a_test", 1, "status")
			stackSet(r, "FAILED", report(0, "cases", 1, "status")...)
		}, 1, "//a:a_test: the report says it passed, but its BEP shows failed"},
		{"result-differs", func(r map[string]any) { stackSet(r, "FLAKY", report(0, "result")...) }, 1,
			`//a:a_test: the report's result "flaky" differs from the BEP's "passed"`},
		{"cache-flag-differs", func(r map[string]any) { stackSet(r, false, report(1, "cached")...) }, 1,
			"//b:b_test: the report's cache flag false differs from the BEP's true"},
		{"ran-cases-differ-from-test-xml", func(r map[string]any) { stackDrop(r, 1, report(0, "cases")...) }, 1,
			"//a:a_test: the report's test cases differ from its test.xml"},
		{"blocked-reported-passed", func(r map[string]any) { stackSet(r, "PASSED", report(2, "result")...) }, 1,
			`//c:c_test: a target that "ANALYSIS_FAILURE: //c:c_lib failed to build" kept from running is reported as "passed"`},
		{"blocked-names-another-failure", func(r map[string]any) { stackSet(r, "timeout", report(2, "failure")...) }, 1,
			`//c:c_test: the report names the failure "timeout", not the BEP's`},
		{"cached-cases-differ-from-cached-test-xml", func(r map[string]any) { stackSet(r, "SKIPPED", report(1, "cases", 0, "status")...) }, 1,
			"//b:b_test: the report's test cases differ from its cached test.xml"},
		{"missing-output-proves-check", func(r map[string]any) { stackSet(r, "PASSED", report(3, "result")...) }, 1,
			"//d:d_test: its output is missing, but its report holds the result passed, which proves a check"},
		{"external-differs-from-tags", func(r map[string]any) { stackSet(r, false, report(1, "external")...) }, 1,
			"//b:b_test: the report's external field is false, but the target's tags give true"},
		{"report-names-no-member", func(r map[string]any) { stackSet(r, []any{}, report(0, "members")...) }, 1,
			"a report of //a:a_test names no member"},
		{"member-at-another-head", func(r map[string]any) { stackSet(r, other, report(0, "members", 1, "head")...) }, 1,
			"a report of //a:a_test names #102 at " + other + ", but the staging holds it at " + sha("a2a2")},
		{"reached-differs-from-list", func(r map[string]any) { stackDrop(r, 3, "batches", 0, "selection", "reached") }, 1,
			"the selection report's reached set (3 targets) differs from the check's list of the test targets of //... (4 targets)"},
		{"reports-of-another-run", func(r map[string]any) { stackSet(r, "01a2a77e-4500-7000-8000-000000000001/2", "batches", 0, "run") }, 1,
			"belong to run 01a2a77e-4500-7000-8000-000000000001/2, not the run 01a2a77e-4500-7000-8000-000000000001/1 that Dispatch accepted"},
		{"bep-unread", func(r map[string]any) { stackSet(r, nil, "group", "parts", 1, "bep") }, 3,
			"part mbb-01a2a77e-1-k3x9q2-p2's BEP and test.xml files were not read whole"},
		{"reports-unread", func(r map[string]any) { stackSet(r, nil, "batches") }, 3, "the target reports at the staging commit"},
		{"no-reports", func(r map[string]any) { stackSet(r, []any{}, "batches") }, 3, "Dispatch holds no target reports at the staging commit"},
		{"no-query-list", func(r map[string]any) { stackSet(r, nil, "query") }, 3, "no list of //... at the staging commit was given (--query-file)"},
		// A test that a suite names is a planned test, manual or not.
		{"suite-names-a-manual-test-the-run-reports", suiteNamesManualTest, 0, "5 test targets of //..., 5 reports at " + sha("5a5a")},
		{"suite-named-test-outside-the-reached-set", func(r map[string]any) {
			suiteNamesManualTest(r)
			stackDrop(r, 4, "batches", 0, "selection", "reached")
		}, 1, "the selection report's reached set (4 targets) differs from the check's list of the test targets of //... (5 targets)"},
		{"suite-names-a-label-outside-the-list", func(r map[string]any) {
			recordAppend(r, map[string]any{"label": "//e:suite", "class": "test_suite", "tags": []any{}, "tests": []any{"//y:gone_test"}}, "query")
			stackSet(r, 6, "query_run", "targets")
		}, 3, "test suite //e:suite names //y:gone_test, which the list of //... does not hold"},
		{"manual-test-without-report-passes", func(r map[string]any) {
			recordAppend(r, map[string]any{"label": "//e:e_test", "class": "go_test", "tags": []any{"manual"}}, "query")
			recordAppend(r, map[string]any{"label": "//a:lib_vet", "class": "nogo_test_findings", "tags": []any{"manual"}}, "query")
			stackSet(r, 7, "query_run", "targets")
		}, 0, "PASS: group-targets"},
		{"second-run-reports-at-commit", func(r map[string]any) {
			batch := recordCopy(r, "batches", 0)
			batch["run"] = "01a2a77e-4500-7000-8000-000000000001/2"
			recordAppend(r, batch, "batches")
		}, 1, "target reports at the staging commit " + sha("5a5a") + " belong to run 01a2a77e-4500-7000-8000-000000000001/2, not the run 01a2a77e-4500-7000-8000-000000000001/1 that Dispatch accepted"},
		{"batch-of-another-commit", func(r map[string]any) { stackSet(r, other, "batches", 0, "commit") }, 1,
			`the batch of run 01a2a77e-4500-7000-8000-000000000001/1 names commit "` + other + `", not the staging commit ` + sha("5a5a")},
		{"missing-output-flag-false", func(r map[string]any) { stackSet(r, false, report(3, "missing_output")...) }, 1,
			"//d:d_test: its output is missing, but its report's missing_output is false"},
		{"query-run-unrecorded", func(r map[string]any) { stackSet(r, nil, "query_run") }, 3,
			"the bazel query run that listed //... was not recorded with its commit, exit and target count (--query-run)"},
		{"query-list-partial", func(r map[string]any) { stackDrop(r, 1, "query") }, 3,
			"the list of //... holds 4 targets, but bazel query listed 5: the list is partial"},
		{"part-that-tested-nothing", func(r map[string]any) { idlePart(r, []any{}) }, 0, "PASS: group-targets"},
		{"part-with-a-share-and-an-empty-bep", func(r map[string]any) { idlePart(r, []any{"//a:a_test"}) }, 3,
			"part mbb-01a2a77e-1-k3x9q2-p3's BEP and test.xml files were not read whole"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := readFixture[map[string]any](t, "group-targets", "pass")
			if tc.edit != nil {
				tc.edit(r)
			}
			code, text := replayRecord(t, "group-targets", r)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.fault}, code, text)
			checkVerdictLines(t, fixtureCase{tc.name, tc.code, tc.fault}, text, several)
		})
	}
}
