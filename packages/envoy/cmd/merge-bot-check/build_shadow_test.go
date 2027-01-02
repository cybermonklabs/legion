package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

const shadowCommentLine = "comment c-1 on INFRA-7964, written at 2026-12-24T10:30:00Z before the planted group 01a2a77e-4600-7000-8000-000000000002 started at 2026-12-24T11:00:00Z, names #104 and //c:c_test"

// Passing controls: each world is read live through the stand-ins and replayed from its
// recording, and both pass.
func TestBuildShadowPasses(t *testing.T) {
	t.Parallel()
	unusedFirstFile := func(file func(*mergebot.FailedTargetsFile)) func(*testing.T) *shadowWorld {
		return func(t *testing.T) *shadowWorld {
			w := newShadowWorldB(t)
			w.resetPushes(shadowGroupStaging)
			w.firstRunB(1)
			w.withFile("mbb-0001-1-p1", file)
			w.push(shadowGroupStaging, 2, "second_run", []string{shadowA, shadowB}, 1, map[string]string{shadowA: "FAILED", shadowB: "FAILED"},
				map[string][]string{shadowA: {"new-a"}, shadowB: {"base-b"}})
			return w
		}
	}
	bothRerun := []string{
		"staging 01a2a77e-4500-7000-8000-000000000001: the second run runs exactly its target set //a:a_test, //b:b_test",
		"//b:b_test: first run failed, second run failed, train failed, base match yes",
		"staging 01a2a77e-4500-7000-8000-000000000001: the bot gave failed (outcome failed, verdict leaves)",
		"the train's full run gives failed: new failures //a:a_test",
	}
	for _, tc := range []struct {
		name  string
		world func(*testing.T) *shadowWorld
		want  []string
	}{
		{"a-first-run-passed-and-no-second-run", newShadowWorld, []string{
			"group e05a272a-0909-5a1f-8bbb-000000000001 holds 2 of size 2",
			"staging 01a2a77e-4500-7000-8000-000000000001: the bot gave passed (outcome passed, verdict passed)",
			"staging 01a2a77e-4600-7000-8000-000000000002: the second run runs exactly its target set //c:c_test",
			"comment c-1 on INFRA-7964, written at 2026-12-24T10:30:00Z before the planted group 01a2a77e-4600-7000-8000-000000000002 started at 2026-12-24T11:00:00Z, names #104 and //c:c_test",
			"the train's full run gives passed: new failures none",
		}},
		{"b-second-run-runs-the-new-failure-alone", newShadowWorldB, []string{
			"staging 01a2a77e-4500-7000-8000-000000000001: the second run runs exactly its target set //a:a_test",
			"//a:a_test: first run failed, second run failed, train failed, base match no",
			"//b:b_test: first run failed, second run not run, train failed, base match yes",
			"staging 01a2a77e-4500-7000-8000-000000000001: the bot gave failed (outcome failed, verdict leaves)",
			"the train's full run gives failed: new failures //a:a_test",
		}},
		{"c-a-passed-run-of-main-at-the-base-makes-each-train-failure-new", newShadowWorldC, []string{
			"staging 01a2a77e-4500-7000-8000-000000000001: the second run runs exactly its target set //a:a_test, //b:b_test",
			"//b:b_test: first run failed, second run failed, train failed, base match no",
			"the train's full run gives failed: new failures //a:a_test, //b:b_test",
		}},
		{"d-a-first-run-that-fails-on-the-base-alone-lands", newShadowWorldD, []string{
			"staging 01a2a77e-4500-7000-8000-000000000001: the bot gave passed (outcome failed, verdict lands)",
			"the train's full run gives passed: new failures none",
		}},
		{"e-a-second-run-with-no-result-then-a-run-again-that-passes", func(t *testing.T) *shadowWorld {
			w := newShadowWorldB(t)
			w.resetPushes(shadowGroupStaging)
			w.firstRunB(1)
			w.noResult(shadowGroupStaging, 2, "second_run", []string{shadowA}, 1)
			w.push(shadowGroupStaging, 3, "runs_again", []string{shadowA}, 1, nil, nil)
			s := w.staging(shadowGroupStaging)
			s.Verdict, s.Left = "passed", []dispatchStagingLeft{}
			w.trainRun(map[string]string{shadowB: "FAILED"}, map[string]string{shadowB: "base-b"})
			return w
		}, []string{
			"staging 01a2a77e-4500-7000-8000-000000000001: the second run runs exactly its target set //a:a_test",
			"//a:a_test: first run failed, second run passed, train passed, base match no",
			"staging 01a2a77e-4500-7000-8000-000000000001: the bot gave passed (outcome passed, verdict passed)",
		}},
		{"f-a-second-run-with-no-result-then-an-outside-cancel-push-that-passes", func(t *testing.T) *shadowWorld {
			w := newShadowWorldB(t)
			w.resetPushes(shadowGroupStaging)
			w.firstRunB(1)
			w.noResult(shadowGroupStaging, 2, "second_run", []string{shadowA}, 1)
			w.push(shadowGroupStaging, 3, "outside_cancel", []string{shadowA}, 1, nil, nil)
			s := w.staging(shadowGroupStaging)
			s.Verdict, s.Left = "passed", []dispatchStagingLeft{}
			w.trainRun(map[string]string{shadowB: "FAILED"}, map[string]string{shadowB: "base-b"})
			return w
		}, []string{
			"staging 01a2a77e-4500-7000-8000-000000000001: the second run runs exactly its target set //a:a_test",
			"//a:a_test: first run failed, second run passed, train passed, base match no",
		}},
		{"a-second-run-whose-reason-is-retry", func(t *testing.T) *shadowWorld {
			w := newShadowWorldB(t)
			w.staging(shadowGroupStaging).Pushes[1].Reason = "retry"
			return w
		}, []string{"staging 01a2a77e-4500-7000-8000-000000000001: the second run runs exactly its target set //a:a_test"}},
		{"a-failed-shard-whose-records-match-the-base", func(t *testing.T) *shadowWorld {
			w := newShadowWorldD(t)
			w.train[0].logs[shadowB] = []shadowTrainLog{{path: "shard_1_of_2/test.log", text: "base-b", status: "FAILED", run: 1, shard: 1, attempt: 1}}
			return w
		}, []string{"the train's full run gives passed: new failures none"}},
		{"a-passing-shard-with-a-log-adds-no-record", func(t *testing.T) *shadowWorld {
			w := newShadowWorldD(t)
			w.train[0].logs[shadowB] = []shadowTrainLog{
				{path: "shard_1_of_2/test.log", text: "base-b", status: "FAILED", run: 1, shard: 1, attempt: 1},
				{path: "shard_2_of_2/test.log", text: "a passing shard's output", status: "PASSED", run: 1, shard: 2, attempt: 1},
			}
			return w
		}, []string{"the train's full run gives passed: new failures none"}},
		{"a-build-only-part-that-exits-4", func(t *testing.T) *shadowWorld {
			w := newShadowWorld(t)
			w.buildOnlyPart(shadowGroupStaging, 1)
			return w
		}, []string{"staging 01a2a77e-4500-7000-8000-000000000001: the bot gave passed (outcome passed, verdict passed)"}},
		{"a-flaky-test-in-a-failed-part-is-in-the-set", func(t *testing.T) *shadowWorld {
			w := newShadowWorldB(t)
			w.resetPushes(shadowGroupStaging)
			w.push(shadowGroupStaging, 1, "first", nil, 0, map[string]string{shadowA: "FAILED", shadowB: "FLAKY"}, map[string][]string{shadowA: {"new-a"}, shadowB: {"base-b"}})
			w.push(shadowGroupStaging, 2, "second_run", []string{shadowA, shadowB}, 1, map[string]string{shadowA: "FAILED"}, map[string][]string{shadowA: {"new-a"}})
			return w
		}, []string{"staging 01a2a77e-4500-7000-8000-000000000001: the second run runs exactly its target set //a:a_test, //b:b_test"}},
		{"a-first-run-file-that-leaves-out-a-failed-test", unusedFirstFile(leaveOut(shadowA)), bothRerun},
		{"a-first-run-file-that-lists-targets-only", unusedFirstFile(func(f *mergebot.FailedTargetsFile) { f.TargetsOnly = true }), bothRerun},
		{"a-first-run-file-that-names-no-packages", unusedFirstFile(func(f *mergebot.FailedTargetsFile) { f.Packages = []string{} }), bothRerun},
		{"a-base-file-that-leaves-out-a-target-bazel-aborted", func(t *testing.T) *shadowWorld {
			w := newShadowWorldB(t)
			setShadowPart(w, "mbm-0000-1-p1", func(r *buildPartRead) {
				r.BEP.Built = slices.DeleteFunc(slices.Clone(r.BEP.Built), func(label string) bool { return label == "//a:lib" })
				r.BEP.Failed = map[string]string{"//a:lib": "ANALYSIS_FAILURE: //a:lib does not compile"}
			})
			return w
		}, []string{"//b:b_test: first run failed, second run not run, train failed, base match yes"}},
		{"a-second-run-that-repeats-the-whole-run-because-the-names-do-not-fit", func(t *testing.T) *shadowWorld {
			w := newShadowWorldLong(t, 800)
			w.push(shadowGroupStaging, 2, "second_run", nil, 1, map[string]string{shadowA: "FAILED", shadowB: "FAILED"}, map[string][]string{shadowA: {"new-a"}, shadowB: {"base-b"}})
			return w
		}, []string{
			"staging 01a2a77e-4500-7000-8000-000000000001: the second run, push 2, repeats the whole run and names no test, as the bot does when the names of its set of 801 tests " +
				"do not fit in its command, which the bot keeps below 131072 bytes",
			"//b:b_test: first run failed, second run failed, train failed, base match yes",
			"//c:c_test: first run passed, second run passed, train passed, base match no",
			"the train's full run gives failed: new failures //a:a_test",
		}},
		{"a-second-run-that-repeats-the-whole-run-after-one-with-no-result", func(t *testing.T) *shadowWorld {
			w := newShadowWorldLong(t, 800)
			w.noResult(shadowGroupStaging, 2, "second_run", nil, 1)
			w.push(shadowGroupStaging, 3, "runs_again", nil, 1, map[string]string{shadowA: "FAILED", shadowB: "FAILED"}, map[string][]string{shadowA: {"new-a"}, shadowB: {"base-b"}})
			return w
		}, []string{
			"staging 01a2a77e-4500-7000-8000-000000000001: the second run, push 3, repeats the whole run and names no test, as the bot does when the names of its set of 801 tests " +
				"do not fit in its command, which the bot keeps below 131072 bytes",
			"the train's full run gives failed: new failures //a:a_test",
		}},
		{"a-comment-that-ends-with-the-test", func(t *testing.T) *shadowWorld {
			w := newShadowWorld(t)
			w.comments[0].Body = "Planted break for the rehearsal: #104 breaks //c:c_test."
			return w
		}, []string{"comment c-1 on INFRA-7964, written at 2026-12-24T10:30:00Z before the planted group 01a2a77e-4600-7000-8000-000000000002 started at 2026-12-24T11:00:00Z, names #104 and //c:c_test"}},
		{"a-comment-that-names-the-member-in-parentheses", func(t *testing.T) *shadowWorld {
			w := newShadowWorld(t)
			w.comments[0].Body = "Planted break for the rehearsal: (#104) makes //c:c_test fail."
			return w
		}, []string{"comment c-1 on INFRA-7964, written at 2026-12-24T10:30:00Z before the planted group 01a2a77e-4600-7000-8000-000000000002 started at 2026-12-24T11:00:00Z, names #104 and //c:c_test"}},
		{"a-comment-that-quotes-the-test-in-backticks", func(t *testing.T) *shadowWorld {
			w := newShadowWorld(t)
			w.comments[0].Body = "Planted break for the rehearsal: #104 makes `//c:c_test` fail."
			return w
		}, []string{"comment c-1 on INFRA-7964, written at 2026-12-24T10:30:00Z before the planted group 01a2a77e-4600-7000-8000-000000000002 started at 2026-12-24T11:00:00Z, names #104 and //c:c_test"}},
		// The planted group's second run names one test and the bot starts its 4 native parts, so
		// three of them test nothing: each exits 4 with a bep.json of 0 bytes and names no cache.
		{"a-second-run-with-fewer-tests-than-native-parts", newShadowWorld, []string{
			"staging 01a2a77e-4600-7000-8000-000000000002: the second run runs exactly its target set //c:c_test",
			"staging 01a2a77e-4600-7000-8000-000000000002: the bot gave failed (outcome failed, verdict leaves)",
			shadowCommentLine,
		}},
		{"a-run-of-main-with-a-part-that-tested-nothing", func(t *testing.T) *shadowWorld {
			w := newShadowWorldB(t)
			run := &w.staging(shadowLandStaging).MainRuns[0]
			run.Build.Jobs = append(run.Build.Jobs, w.idlePart("mbm-0000-1", 3))
			return w
		}, []string{"//b:b_test: first run failed, second run not run, train failed, base match yes"}},
		{"a-base-run-whose-landing-staging-is-15-days-before-the-read", func(t *testing.T) *shadowWorld {
			w := newShadowWorldB(t)
			land := w.staging(shadowLandStaging)
			land.StartedAt = shadowTime("2026-12-12T09:00:00Z")
			ended := shadowTime("2026-12-12T10:00:00Z")
			land.EndedAt = &ended
			w.baseDates[shadowBaseCommit] = shadowTime("2026-12-12T09:30:00Z")
			return w
		}, []string{"staging 01a2a77e-4500-7000-8000-000000000001: the second run runs exactly its target set //a:a_test"}},
		{"a-group-that-holds-every-ready-pull-request", func(t *testing.T) *shadowWorld {
			w := newShadowWorld(t)
			w.groupSizes[shadowGroupID] = 3
			return w
		}, []string{"group e05a272a-0909-5a1f-8bbb-000000000001 holds 2 members, every ready pull request, below its size 3"}},
		{"a-staging-on-the-fourteenth-day", func(t *testing.T) *shadowWorld {
			w := newShadowWorld(t)
			w.staging(shadowGroupStaging).StartedAt = shadowTime("2026-12-13T10:00:00Z")
			w.groupOf(shadowGroupID).PassAt = shadowTime("2026-12-13T09:59:00Z")
			return w
		}, []string{"group e05a272a-0909-5a1f-8bbb-000000000001 holds 2 of size 2"}},
		{"a-comment-edited-before-the-start", func(t *testing.T) *shadowWorld {
			w := newShadowWorld(t)
			w.comments[0].EditedAt = new(shadowTime("2026-12-24T10:45:00Z"))
			return w
		}, []string{"comment c-1 on INFRA-7964, written at 2026-12-24T10:30:00Z before the planted group 01a2a77e-4600-7000-8000-000000000002 started at 2026-12-24T11:00:00Z, names #104 and //c:c_test"}},
		{"a-comment-on-the-second-page", func(t *testing.T) *shadowWorld {
			w := newShadowWorld(t)
			planted := w.comments[0]
			w.comments = nil
			for i := range 250 {
				w.comments = append(w.comments, w.comment("other-"+strconv.Itoa(i), "2026-12-24T09:00:00Z", "a note on the rehearsal"))
			}
			w.comments = append(w.comments, planted)
			return w
		}, []string{"comment c-1 on INFRA-7964, written at 2026-12-24T10:30:00Z before the planted group 01a2a77e-4600-7000-8000-000000000002 started at 2026-12-24T11:00:00Z, names #104 and //c:c_test"}},
		{"a-merge-bot-post-for-another-group-at-a-member-head", func(t *testing.T) *shadowWorld {
			w := newShadowWorld(t)
			w.journal = append(w.journal, dispatchJournalEntry{ID: 5, Staging: shadowLandStaging, Action: "success_posted", MainBefore: sha("c0c0"), Layers: []dispatchJournalLayer{},
				IntendedAt: shadowTime("2026-12-24T10:21:00Z")})
			external := "merge-bot-merge-5"
			w.checks[sha("a1a1")] = []shadowCheckRun{{ID: 9, Name: "merge-bot", HeadSHA: sha("a1a1"), StartedAt: shadowTime("2026-12-24T10:21:00Z"), ExternalID: &external}}
			return w
		}, []string{"PASS: build-shadow"}},
		{"a-second-run-that-builds-a-target-the-first-run-did-not", func(t *testing.T) *shadowWorld {
			w := newShadowWorld(t)
			g := shadowGroupStaging
			s := w.staging(g)
			setShadowPart(w, "mbb-0001-1-p1", func(r *buildPartRead) {
				r.Exit = new(1)
				r.BEP.Built = []string{shadowA, shadowB}
				r.BEP.Failed = map[string]string{"//a:lib": "ANALYSIS_FAILURE: //a:lib does not compile"}
			})
			part := w.parts["mbb-0001-1-p1"]
			part.targets = []shadowFailedTarget{{Label: "//a:lib", Status: "FAILED_TO_BUILD"}}
			w.parts["mbb-0001-1-p1"] = part
			s.Pushes[0].Build.Jobs[1].GroupExit = "1"
			s.Pushes[0].Build.Result.Outcome = "failed"
			name := "mbb-0001-2-p1"
			w.parts[name] = shadowWorldPart{read: buildPartRead{Job: name, Exit: new(4), BaseFiles: shadowBaseFiles(), TestXML: map[string][]testCase{}, BEP: &bepRead{
				Complete: true, Command: "test", Commit: s.SHA, Base: s.BaseSHA, Options: map[string]string{"remote_cache": shadowCache, "remote_upload_local_results": "true"},
				Built: []string{"//a:lib"}, Failed: map[string]string{}, Tests: map[string]bepTest{},
			}}}
			intended := s.StartedAt.Add(2 * time.Minute)
			recorded := intended.Add(10 * time.Minute)
			s.Pushes = append(s.Pushes, buildPush{N: 2, Ref: "checks/staged-build/" + g + "/2", Reason: "second_run", IntendedAt: intended, SentAt: &intended,
				Build: &buildService{Jobs: []buildJob{
					{Name: "mbb-0001-2-plan", Run: "rk-mbb-0001-2-plan", Role: "plan", ManagerUID: "uid-mbb-0001-2-plan", End: "complete", Objects: []buildObject{}},
					{Name: name, Run: "rk-" + name, Role: "part", Part: 1, ManagerUID: "uid-" + name, End: "complete", GroupExit: "4", Objects: []buildObject{}},
				}, Result: &buildResult{Outcome: "passed", RecordedAt: &recorded}}, Named: []string{"//a:lib"}, NamedOf: new(1)})
			members := []dispatchReportMember{}
			for _, m := range s.Members {
				members = append(members, dispatchReportMember{Number: m.Number, Head: m.Head})
			}
			w.reports[s.SHA] = append(w.reports[s.SHA], targetReportBatch{Run: g + "/2", Commit: s.SHA, Reports: []targetReport{},
				Selection: &dispatchTargetSelection{Commit: s.SHA, Base: s.BaseSHA, Reached: []string{"//a:lib"}, Universe: []string{"//a:lib"}, NotSelected: []string{}, Members: members}})
			return w
		}, []string{
			"staging 01a2a77e-4500-7000-8000-000000000001: the second run runs exactly its target set //a:lib",
			"staging 01a2a77e-4500-7000-8000-000000000001: the bot gave passed (outcome passed, verdict passed)",
		}},
		{"a-first-run-whose-records-are-a-part-of-the-base-records", func(t *testing.T) *shadowWorld {
			w := newShadowWorldB(t)
			w.resetMainRuns()
			w.mainRun(1, map[string]string{shadowB: "FAILED"}, map[string][]string{shadowB: {"base-b", "another-b"}})
			return w
		}, []string{"//b:b_test: first run failed, second run not run, train failed, base match yes"}},
		{"a-comment-with-no-break-spaces", func(t *testing.T) *shadowWorld {
			w := newShadowWorld(t)
			w.comments[0].Body = "Planted break for the rehearsal:\u00a0#104\u00a0makes\u00a0//c:c_test\u00a0fail."
			return w
		}, []string{shadowCommentLine}},
		{"a-day-whose-first-row-has-no-tester", func(t *testing.T) *shadowWorld {
			w := newShadowWorld(t)
			const id = "01a2a77e-4300-7000-8000-000000000003"
			ended := shadowTime("2026-12-24T09:00:00Z")
			w.stagings = append([]shadowStaging{{
				buildStaging: buildStaging{ID: id, BaseSHA: sha("9f9f"), SHA: sha("d1d1"), Tree: sha("8e8e"), StartedAt: shadowTime("2026-12-24T08:00:00Z"), EndedAt: &ended,
					Verdict: "passed", Tester: "github", Members: []goalMember{{Number: 99, Head: sha("a9a9")}}},
				GroupID: "e05a272a-0909-5a1f-8bbb-000000000003", Left: []dispatchStagingLeft{},
			}}, w.stagings...)
			w.noTester[id] = true
			return w
		}, []string{"group e05a272a-0909-5a1f-8bbb-000000000001 holds 2 of size 2"}},
		{"a-flaky-test-in-a-failed-second-run-and-train-part", func(t *testing.T) *shadowWorld {
			w := newShadowWorldC(t)
			w.resetPushes(shadowGroupStaging)
			w.firstRunB(1)
			w.push(shadowGroupStaging, 2, "second_run", []string{shadowA, shadowB}, 1, map[string]string{shadowA: "FAILED", shadowB: "FLAKY"},
				map[string][]string{shadowA: {"new-a"}, shadowB: {"flaky-b"}})
			w.trainRun(map[string]string{shadowA: "FAILED", shadowB: "FLAKY"}, map[string]string{shadowA: "new-a"})
			w.train[0].logs[shadowB] = []shadowTrainLog{
				{path: "test_attempts/attempt_1.log", text: "flaky-b", status: "FAILED", run: 1, shard: 1, attempt: 1},
				{path: "test.log", text: "flaky-b", status: "PASSED", run: 1, shard: 1, attempt: 2},
			}
			return w
		}, []string{"the train's full run gives failed: new failures //a:a_test, //b:b_test"}},
		{"a-train-record-with-workspace-paths", func(t *testing.T) *shadowWorld {
			const record = "<workspace>/b/b_test.sh: assertion failed"
			w := newShadowWorldD(t)
			w.resetMainRuns()
			w.mainRun(1, map[string]string{shadowB: "FAILED"}, map[string][]string{shadowB: {record}})
			w.resetPushes(shadowGroupStaging)
			w.push(shadowGroupStaging, 1, "first", nil, 0, map[string]string{shadowB: "FAILED"}, map[string][]string{shadowB: {record}})
			w.train[0].logs[shadowB] = []shadowTrainLog{failedLog("/work/legion/b/b_test.sh: assertion failed")}
			w.train[0].workspace = "/work/legion"
			return w
		}, []string{"the train's full run gives passed: new failures none"}},
		{"a-biome-output-test", func(t *testing.T) *shadowWorld {
			const record = "b/probe.ts:1:26 lint/suspicious/noExplicitAny\n\n  × Unexpected any. Specify a different type."
			w := newShadowWorldD(t)
			query := slices.Clone(shadowQuery)
			query[2].Tags = []string{"biome-output"}
			w.queries[shadowGroupCommit] = query
			w.resetMainRuns()
			w.mainRun(1, map[string]string{shadowB: "FAILED"}, map[string][]string{shadowB: {record}})
			w.resetPushes(shadowGroupStaging)
			w.push(shadowGroupStaging, 1, "first", nil, 0, map[string]string{shadowB: "FAILED"}, map[string][]string{shadowB: {record}})
			w.train[0].logs[shadowB] = []shadowTrainLog{failedLog("b/probe.ts:1:26 lint/suspicious/noExplicitAny ━━━━━━━━━━\n\n" +
				"  × Unexpected any. Specify a different type.\n\n" +
				"Checked 1 file in 5ms. No fixes applied.\nFound 1 error.\n" +
				"check ━━━━━━━━━━\n\n  × Some errors were emitted while running checks.")}
			return w
		}, []string{"the train's full run gives passed: new failures none"}},
		{"train-labels-with-the-main-repository-prefix", func(t *testing.T) *shadowWorld {
			w := newShadowWorld(t)
			w.train[0].labels = []string{"@@//a:a_test", "@@//b:b_test"}
			return w
		}, []string{"the train's full run gives passed: new failures none"}},
		{"two-stagings-at-the-planted-commit-with-the-staging-ids", func(t *testing.T) *shadowWorld {
			w := newShadowWorld(t)
			w.plantedRetry()
			w.extra = []string{"--group-staging", shadowGroupStaging, "--planted-staging", shadowPlantedStaging}
			return w
		}, []string{
			"staging 01a2a77e-4600-7000-8000-000000000002: the second run runs exactly its target set //c:c_test",
			"comment c-1 on INFRA-7964, written at 2026-12-24T10:30:00Z before the planted group 01a2a77e-4600-7000-8000-000000000002 started at 2026-12-24T11:00:00Z, names #104 and //c:c_test",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			text := checkShadowWorld(t, tc.world(t), fixtureCase{tc.name, 0, "PASS: build-shadow"}, nil)
			for _, want := range tc.want {
				if !strings.Contains(text, want+"\n") {
					t.Errorf("the output holds no line %q:\n%s", want, text)
				}
			}
		})
	}
}

// The live read lists Dispatch's stagings for the 14 UTC days that end on the day of the read,
// the groups of each staging's start day and the day before, and the merge journal from the day
// before the earlier start through the day of the read.
func TestBuildShadowLiveReadsItsDays(t *testing.T) {
	t.Parallel()
	w := newShadowWorld(t)
	code, text, record, served := w.live(t)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, text)
	}
	day := func(path, date string) string { return path + "?day=" + date + "&repo=acme%2Fwidgets" }
	var want []string
	for _, date := range []string{"2026-12-13", "2026-12-19", "2026-12-26"} {
		want = append(want, day("/api/v2/merge-bot/staging", date))
	}
	for _, date := range []string{"2026-12-23", "2026-12-24", "2026-12-26"} {
		want = append(want, day("/api/v2/merge-bot/journal", date))
	}
	want = append(want, day("/api/v2/merge-bot/groups", "2026-12-23"), day("/api/v2/merge-bot/groups", "2026-12-24"),
		"/api/v2/issues/INFRA-7964/comments?limit=200&offset=0",
		"/repos/acme/widgets/actions/runs?created=2026-12-24T10%3A00%3A00Z..2026-12-26T11%3A59%3A59Z&page=1&per_page=100")
	for _, read := range want {
		if !slices.Contains(served.reads, read) {
			t.Errorf("no read of %s: %q", read, served.reads)
		}
	}
	ended := func(date string) string {
		return "/api/v2/merge-bot/staging?by=ended&day=" + date + "&repo=acme%2Fwidgets"
	}
	for _, read := range []string{"/repos/acme/widgets/commits/" + shadowBaseCommit + "?", ended("2026-12-23"), ended("2026-12-26")} {
		if !slices.Contains(served.reads, read) {
			t.Errorf("no read of %s, the base commit's date and the stagings that ended from it through the read: %q", read, served.reads)
		}
	}
	for _, read := range []string{day("/api/v2/merge-bot/staging", "2026-12-12"), day("/api/v2/merge-bot/journal", "2026-12-22"), ended("2026-12-22")} {
		if slices.Contains(served.reads, read) {
			t.Errorf("a read of %s, outside the days the check reads", read)
		}
	}
	b, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	var recorded struct {
		ReadAt      string   `json:"read_at"`
		StagingDays []string `json:"staging_days"`
	}
	if err := json.Unmarshal(b, &recorded); err != nil {
		t.Fatal(err)
	}
	if recorded.ReadAt != "2026-12-26T12:00:00Z" || len(recorded.StagingDays) != 14 || recorded.StagingDays[0] != "2026-12-26" || recorded.StagingDays[13] != "2026-12-13" {
		t.Errorf("the record holds read_at %q and staging days %q, want 2026-12-26T12:00:00Z and the 14 days from 2026-12-26 back to 2026-12-13", recorded.ReadAt, recorded.StagingDays)
	}
	if creates := slices.DeleteFunc(slices.Clone(served.stub.calls), func(call string) bool { return !strings.HasPrefix(call, "gcloud logging read") }); len(creates) != 3 {
		t.Errorf("%d audit reads, want one for each of the three pushes: %q", len(creates), creates)
	}
	generation := func(job, object string) string {
		for _, s := range w.stagings {
			for _, p := range s.Pushes {
				if p.Build == nil {
					continue
				}
				for _, j := range p.Build.Jobs {
					for _, o := range j.Objects {
						if j.Name == job && o.Name == object {
							return strconv.FormatInt(o.Generation, 10)
						}
					}
				}
			}
		}
		t.Fatalf("the world serves no object %s of Job %s", object, job)
		return ""
	}
	for _, call := range []string{
		"gcloud storage cat gs://build-objects/out/legion/rk-mbb-0001-1-p1/bep.json#" + generation("mbb-0001-1-p1", "bep.json"),
		"gcloud storage cat gs://build-objects/out/legion/rk-mbb-0002-1-p2/failed-targets.json#" + generation("mbb-0002-1-p2", "failed-targets.json"),
		// The planted group's second run tests //c:c_test alone, so its part 1 tested nothing and
		// stored a bep.json of 0 bytes, which is read at its generation like any other object.
		"gcloud storage cat gs://build-objects/out/legion/rk-mbb-0002-2-p1/bep.json#" + generation("mbb-0002-2-p1", "bep.json"),
	} {
		if !slices.Contains(served.stub.calls, call) {
			t.Errorf("no storage read %q: %q", call, served.stub.calls)
		}
	}
}

// A recording whose evidence was not read never passes.
func TestBuildShadowRecordThatReadNothingIsUnknown(t *testing.T) {
	t.Parallel()
	_, _, record, _ := newShadowWorld(t).live(t)
	b, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, key string
		value     any
		want      string
	}{
		{"no stagings", "stagings", nil, "UNKNOWN: the recording: stagings is absent"},
		{"no train part", "train", []any{}, "UNKNOWN: no train run was read"},
		{"no comments", "comments", nil, "UNKNOWN: the comments of INFRA-7964 were not read"},
		{"no groups", "groups", nil, "UNKNOWN: Dispatch's groups were not read"},
		{"no journal", "journal", nil, "UNKNOWN: the bot's merge journal was not read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var r map[string]any
			if err := json.Unmarshal(b, &r); err != nil {
				t.Fatal(err)
			}
			if tc.value == nil {
				delete(r, tc.key)
			} else {
				r[tc.key] = tc.value
			}
			code, text := replayShadowRecord(t, r)
			checkResult(t, fixtureCase{tc.name, 3, tc.want}, code, text)
		})
	}
}

func replayShadowRecord(t *testing.T, r map[string]any) (code int, text string) {
	t.Helper()
	defer func() {
		if p := recover(); p != nil {
			t.Errorf("the replay panicked: %v", p)
			code, text = -1, ""
		}
	}()
	return replayRecord(t, "build-shadow", r)
}

// A recording is read as strictly as the live read: a key it lacks, a null outside a pointer, too
// few staging days or an issue that is no issue key reads UNKNOWN, never a judgement of nothing.
func TestBuildShadowRecordGapsAreUnknown(t *testing.T) {
	t.Parallel()
	sized := func(t *testing.T) *shadowWorld {
		w := newShadowWorld(t)
		w.groupSizes[shadowGroupID] = 3
		return w
	}
	for _, tc := range []struct {
		name  string
		world func(*testing.T) *shadowWorld
		edit  func(map[string]any)
		code  int
		one   bool
		want  string
	}{
		{"no staging days", newShadowWorld, func(r map[string]any) { delete(r, "staging_days") }, 3, false, "UNKNOWN: the recording: staging_days is absent"},
		{"thirteen staging days", newShadowWorld, func(r map[string]any) { r["staging_days"] = r["staging_days"].([]any)[:13] }, 3, false,
			"UNKNOWN: Dispatch's stagings of 2026-12-13 were not read"},
		{"no runs of main", newShadowWorldB, func(r map[string]any) { delete(r, "main_runs") }, 3, false, "UNKNOWN: the recording: main_runs is absent"},
		{"a group below its size with no members", sized, func(r map[string]any) {
			recordDelete(r, "members", "groups", 0)
			recordDelete(r, "left_out", "groups", 0)
		}, 3, false, "UNKNOWN: the recording: groups[0].members is absent"},
		{"a staging with no start", newShadowWorld, func(r map[string]any) { recordDelete(r, "started_at", "stagings", 0) }, 3, false,
			"UNKNOWN: the recording: stagings[0].started_at is absent"},
		{"a part with null tests", newShadowWorldB, func(r map[string]any) {
			bep := stackValue(r, "pushes", 0, "evidence", "parts", 0, "bep").(map[string]any)
			bep["tests"], bep["failed"] = nil, map[string]any{shadowA: "not built"}
		}, 3, false, "UNKNOWN: the recording: pushes[0].evidence.parts[0].bep.tests is null, and only a pointer takes null"},
		{"a part with no exit", newShadowWorldB, func(r map[string]any) { stackSet(r, nil, "pushes", 0, "evidence", "parts", 0, "exit") }, 3, true,
			"UNKNOWN: run " + shadowGroupStaging + "/1: part mbb-0001-1-p1's Bazel exit was not read"},
		{"a comment written at the start", newShadowWorld, func(r map[string]any) { stackSet(r, "2026-12-24T11:00:00Z", "comments", 0, "created_at") }, 1, true,
			"no comment on INFRA-7964 written before the planted group " + shadowPlantedStaging + " started at 2026-12-24T11:00:00Z names #104 and //c:c_test\n"},
		{"an issue that is no issue key", newShadowWorld, func(r map[string]any) { r["issue"] = "not an issue" }, 3, false,
			"UNKNOWN: the record's issue \"not an issue\" is no Dispatch issue key"},
		{"a group staging that is no journal id", newShadowWorld, func(r map[string]any) { r["group_staging"] = "01a2a77e-4500" }, 3, true,
			"UNKNOWN: the record's group_staging \"01a2a77e-4500\" is no journal id of a staging"},
		{"one staging id for both groups", newShadowWorld, func(r map[string]any) {
			r["group_staging"], r["planted_staging"] = shadowGroupStaging, shadowGroupStaging
		}, 3, true,
			"UNKNOWN: the record names staging " + shadowGroupStaging + " for both --group-staging and --planted-staging"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, _, record, _ := tc.world(t).live(t)
			b, err := os.ReadFile(record)
			if err != nil {
				t.Fatal(err)
			}
			var r map[string]any
			if err := json.Unmarshal(b, &r); err != nil {
				t.Fatal(err)
			}
			tc.edit(r)
			code, text := replayShadowRecord(t, r)
			fc := fixtureCase{tc.name, tc.code, tc.want}
			checkResult(t, fc, code, text)
			if tc.one {
				checkVerdictLines(t, fc, text, nil)
			}
		})
	}
}

// A target that no part built is excused only where the run's plan dropped it as incompatible; a
// test suite that names a label outside the list of //... is unread. Each case adds one rule to the
// list of //... at the group staging's commit (pushes[0], the group staging's first push) and
// raises the query run's target count to match, so the rule it names is the only one that can
// decide it. The control case keeps the same target out of the plan and FAILs.
func TestBuildShadowCoverageReadsThePlanAndSuites(t *testing.T) {
	t.Parallel()
	addRule := func(r map[string]any, rule map[string]any) {
		recordAppend(r, rule, "pushes", 0, "query")
		stackSet(r, len(stackValue(r, "pushes", 0, "query").([]any)), "pushes", 0, "query_run", "targets")
	}
	macOnly := map[string]any{"label": "//x:mac_only", "class": "go_library", "tags": []any{}}
	for _, tc := range []struct {
		name string
		edit func(map[string]any)
		code int
		want string
	}{
		{"incompatible-target-dropped-by-the-plan", func(r map[string]any) {
			addRule(r, macOnly)
			recordAppend(r, map[string]any{"label": "//x:mac_only", "reason": "incompatible"}, "pushes", 0, "evidence", "plan", "dropped")
		}, 0, "PASS: build-shadow"},
		{"incompatible-target-the-plan-did-not-drop", func(r map[string]any) { addRule(r, macOnly) }, 1,
			"FAIL: run " + shadowGroupStaging + "/1: no part built //x:mac_only, a target of //...\n"},
		{"suite-names-a-label-outside-the-list", func(r map[string]any) {
			addRule(r, map[string]any{"label": "//x:suite", "class": "test_suite", "tags": []any{}, "tests": []any{"//y:gone_test"}})
		}, 3, "UNKNOWN: run " + shadowGroupStaging + "/1: test suite //x:suite names //y:gone_test, which the list of //... does not hold\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, _, record, _ := newShadowWorld(t).live(t)
			b, err := os.ReadFile(record)
			if err != nil {
				t.Fatal(err)
			}
			var r map[string]any
			if err := json.Unmarshal(b, &r); err != nil {
				t.Fatal(err)
			}
			if got := stackValue(r, "pushes", 0, "staging"); got != shadowGroupStaging {
				t.Fatalf("pushes[0] is a push of staging %v, not the group staging %s", got, shadowGroupStaging)
			}
			tc.edit(r)
			code, text := replayShadowRecord(t, r)
			fc := fixtureCase{tc.name, tc.code, tc.want}
			checkResult(t, fc, code, text)
			checkVerdictLines(t, fc, text, nil)
		})
	}
}

func TestBuildShadowUnreadableRecordIsUnknown(t *testing.T) {
	t.Parallel()
	for name, content := range map[string]string{"not JSON": "{", "a list": "[]"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "record.json")
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"build-shadow", "--from-file", path}, &stdout, &stderr)
			if code != 3 || !strings.HasPrefix(stderr.String(), "UNKNOWN: ") || strings.Contains(stdout.String(), "PASS") {
				t.Fatalf("exit %d, stdout %q, stderr %q: want 3 and UNKNOWN", code, &stdout, &stderr)
			}
		})
	}
}

func TestBuildShadowReplaySelectors(t *testing.T) {
	t.Parallel()
	_, _, record, _ := newShadowWorld(t).live(t)
	_, _, withIDs, _ := newShadowWorld(t).live(t, "--group-staging", shadowGroupStaging, "--planted-staging", shadowPlantedStaging)
	for _, tc := range []struct {
		name   string
		record string
		flags  []string
		code   int
		want   string
	}{
		{"same group", record, []string{"--group", shadowGroupCommit}, 0, "PASS: build-shadow"},
		{"another group", record, []string{"--group", shadowOther}, 3, `--group "` + shadowOther + `" differs from the recorded group`},
		{"another planted group", record, []string{"--planted", shadowOther}, 3, `--planted "` + shadowOther + `" differs from the recorded planted`},
		{"another repository", record, []string{"--repo", "other/repo"}, 3, `--repo="other/repo" differs from recorded "acme/widgets"`},
		{"another principal", record, []string{"--principal", "other@example.com"}, 3, `--principal "other@example.com" differs from the recorded principal`},
		{"another objects source", record, []string{"--objects", "gs://other-bucket/out/legion/"}, 3, `--objects "gs://other-bucket/out/legion/" differs from the recorded objects`},
		{"a train run", record, []string{"--train-run", shadowTrainRun}, 2, "--train-run applies to a live run, not to --from-file"},
		{"a query directory", record, []string{"--query-dir", "queries"}, 2, "--query-dir applies to a live run, not to --from-file"},
		{"an issue", record, []string{"--issue", "INFRA-1"}, 2, "--issue applies to a live run, not to --from-file"},
		{"an invalid group", record, []string{"--group", "main"}, 2, "--group must be a 40-hex staging commit"},
		{"the v155 window", record, []string{"--since", "2026-12-24T09:00:00Z"}, 2, "flag provided but not defined: -since"},
		{"the v155 session file", record, []string{"--session", "s.json"}, 2, "flag provided but not defined: -session"},
		// A staging id the live run did not take cannot choose evidence on a replay.
		{"a group staging the record does not name", record, []string{"--group-staging", shadowGroupStaging}, 3,
			`--group-staging "` + shadowGroupStaging + `" differs from the recorded group-staging ""`},
		{"an invalid planted staging", record, []string{"--planted-staging", "main"}, 2, "--planted-staging must be the journal id of a staging, a UUIDv7"},
		{"the same staging ids", withIDs, []string{"--group-staging", shadowGroupStaging, "--planted-staging", shadowPlantedStaging}, 0, "PASS: build-shadow"},
		{"no staging ids on a record with them", withIDs, nil, 0, "PASS: build-shadow"},
		{"another planted staging", withIDs, []string{"--planted-staging", shadowRetryStaging}, 3,
			`--planted-staging "` + shadowRetryStaging + `" differs from the recorded planted-staging "` + shadowPlantedStaging + `"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), append([]string{"build-shadow", "--from-file", tc.record}, tc.flags...), &stdout, &stderr)
			if text := stdout.String() + stderr.String(); code != tc.code || !strings.Contains(text, tc.want) {
				t.Errorf("exit %d with %q, want %d naming %q", code, text, tc.code, tc.want)
			}
		})
	}
}

func TestBuildShadowLiveArguments(t *testing.T) {
	t.Parallel()
	manager := []string{"--cluster", "build-cluster", "--project", "build-project", "--namespace", "builds-ns", "--principal", shadowPrincipal}
	line := func(drop string, extra ...string) []string {
		args := []string{"build-shadow", "--repo", "acme/widgets"}
		for _, pair := range [][2]string{{"--group", shadowGroupCommit}, {"--planted", shadowPlantedCommit}, {"--train-run", shadowTrainRun}, {"--objects", stubObjects}, {"--query-dir", "q"}} {
			if pair[0] != drop {
				args = append(args, pair[0], pair[1])
			}
		}
		if drop != "manager" {
			args = append(args, manager...)
		}
		return append(args, extra...)
	}
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"the v155 run line", []string{"build-shadow", "--repo", "cybermonklabs/legion", "--since", "2026-12-24T09:00:00Z", "--until", "2026-12-24T12:00:00Z"}, "flag provided but not defined: -since"},
		{"no group", line("--group"), "--group must be a 40-hex staging commit: the staging commit of the group of the largest size"},
		{"no planted group", line("--planted"), "--planted must be a 40-hex staging commit: the staging commit of the group with the planted break"},
		{"a short group", line("--group", "--group", "5a5a5a5"), "--group must be a 40-hex staging commit"},
		{"one commit twice", line("--planted", "--planted", shadowGroupCommit), "--group and --planted must name two different staging commits"},
		{"no train run", line("--train-run"), "build-shadow requires --train-run, the gs:// URL of a run-record.json of the train's full run"},
		{"a train run that is no gs:// URL", line("", "--train-run", "https://example.com/run-record.json"), "--train-run must be the gs:// URL of a run-record.json"},
		{"one train run twice", line("", "--train-run", shadowTrainRun), "--train-run names gs://train-runs/out/legion/run-1/run-record.json twice"},
		{"no objects source", line("--objects"), "--objects must be the gs:// prefix of the Jobs' objects"},
		{"no query directory", line("--query-dir"), "build-shadow requires --query-dir"},
		{"no build manager", line("manager"), "build-shadow requires --principal"},
		{"an invalid issue", line("", "--issue", "infra 7964"), "--issue must name a Dispatch issue, such as INFRA-7964"},
		{"an invalid prefix", line("", "--ref-prefix", "refs/heads/x/"), "--ref-prefix must name the build tester branch prefix"},
		{"another group that is not hex", line("--group", "--group", strings.Repeat("g", 40)), "--group must be a 40-hex staging commit"},
		{"a planted commit in capitals", line("--planted", "--planted", strings.ToUpper(shadowOther)), "--planted must be a 40-hex staging commit"},
		{"a group staging that is no UUIDv7", line("", "--group-staging", "01a2a77e-4500-4000-8000-000000000001"), "--group-staging must be the journal id of a staging, a UUIDv7"},
		{"a planted staging in capitals", line("", "--planted-staging", strings.ToUpper(shadowPlantedStaging)), "--planted-staging must be the journal id of a staging, a UUIDv7"},
		{"one staging twice", line("", "--group-staging", shadowGroupStaging, "--planted-staging", shadowGroupStaging), "--group-staging and --planted-staging must name two different stagings"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), tc.args, &stdout, &stderr)
			if code != 2 || !strings.Contains(stderr.String(), tc.want) {
				t.Errorf("exit %d with %q, want 2 naming %q", code, &stderr, tc.want)
			}
		})
	}
}

func TestBuildShadowHelpGivesPurposeEvidenceRulesAndExits(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"build-shadow", "--help"}, &stdout, &stderr); code != 0 {
		t.Fatalf("help exit = %d: %s%s", code, &stdout, &stderr)
	}
	text := stdout.String() + stderr.String()
	for _, want := range []string{
		"the train's full run", "planted break", "Evidence:", "Rules:", "second run", "target set", "failure records", "named_of", "run-record.json", "artifacts",
		"A FLAKY result counts as failed in a part that exits 1 or 3; in a train part that exits 0 it counts as passed, and a part of the bot's run that exits 0 beside it has no result.",
		"comment", "INFRA-7964", "14 UTC days", "largest size", "every ready pull request", "Exit status: 0 PASS, 1 FAIL, 2 invalid arguments, 3 UNKNOWN",
		"-group", "-planted", "-train-run", "-issue", "-objects", "-query-dir", "-ref-prefix", "-principal", "-cluster", "-project", "-namespace",
		"-group-staging", "-planted-staging", "since one commit can have more than one staging",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("help omits %q:\n%s", want, text)
		}
	}
	for _, gone := range []string{"-since", "-until", "-session", "-record-issue", "-record-artifact", "merged_stack"} {
		if strings.Contains(text, gone) {
			t.Errorf("help still names %q:\n%s", gone, text)
		}
	}
	stdout.Reset()
	stderr.Reset()
	if code := run(t.Context(), []string{"--help"}, &stdout, &stderr); code != 0 || !strings.Contains(stderr.String(), "  build-shadow   Checks the bot's rehearsal on the build service") {
		t.Errorf("top-level help (exit %d) lists no build-shadow purpose: %s", code, &stderr)
	}
}

// Spec R3: the checker's code names no bucket, workflow, identity, Job name or operator: each
// location comes from a flag. scanLocations reads every production Go file of a directory line by
// line and leaves out the import block, whose paths name Go modules, not locations the check reads.
// The controls run through that same file list: a temporary directory holds one planted file of
// each kind, which the scan must report with exactly its pattern; a test file, prose that names the
// gs:// scheme alone and an import path, which it must not report; and each allowed line of
// GitHub's workflow directory, which it allows only in the file its allowance names. The scan of
// the package then reports nothing, and it must have read the package's production files.
func TestBuildShadowCodeNamesNoLocation(t *testing.T) {
	t.Parallel()
	const imported = "package main\n\nimport (\n\t\"github.com/sjawhar/envoy/clock\"\n)\n\n"
	const workflowPath = `func workflowPath(name string) string { return ".github/workflows/" + name }`
	const inputsHelp = "out .github/workflows/ and test files, and also such a name whose link leaves the checkout."
	const inputsScan = `if strings.HasPrefix(candidate, ".github/") && !strings.HasPrefix(candidate, ".github/workflows/") && !executedScript(candidate) && !executedTest(candidate) {`
	planted := map[string]string{
		"bucket.go":          "package main\n\nconst objects = \"gs://build-objects/out/\"\n",
		"identity.go":        "package main\n\nconst who = \"dispatch@build-project.iam.gserviceaccount.com\"\n",
		"member.go":          "package main\n\nconst member = \"build-project.svc.id.goog[builds/dispatch]\"\n",
		"workflow_dir.go":    "package main\n\nconst dir = \".github/workflows/\"\n",
		"workflow_file.go":   "package main\n\nconst workflow = \"ci.yaml\"\n",
		"job.go":             "package main\n\nconst job = \"mbb-\" + key\n",
		"repo.go":            "package main\n\nconst repo = \"cybermonklabs/legion\"\n",
		"operator.go":        "package main\n\nconst who = \"sjawhar\"\n",
		"after_imports.go":   imported + "const who = \"sjawhar\"\n",
		"imports_only.go":    imported + "const who = \"\"\n",
		"prose.go":           "package main\n\nvar errObjects = errors.New(\"--objects must be the gs:// prefix of the Jobs' objects\")\n",
		"planted_test.go":    "package main\n\nconst objects = \"gs://build-objects/out/\"\n",
		"commands.go":        "package main\n\n" + workflowPath + "\n",
		"executed_inputs.go": "package main\n\nconst help = `\n" + inputsHelp + "\n`\n\nfunc scan() {\n\t" + inputsScan + "\n\t}\n}\n",
		"workflow_path.go":   "package main\n\n" + workflowPath + "\n",
		"inputs_help.go":     "package main\n\nconst help = `\n" + inputsHelp + "\n`\n",
		"inputs_scan.go":     "package main\n\nfunc scan() {\n\t" + inputsScan + "\n\t}\n}\n",
	}
	want := map[string][]string{
		"bucket.go":        {`gs://[a-z0-9]`},
		"identity.go":      {`\.iam\.gserviceaccount\.com`},
		"member.go":        {`svc\.id\.goog`},
		"workflow_dir.go":  {`\.github/workflows/`},
		"workflow_file.go": {`[A-Za-z0-9_-]\.ya?ml\b`},
		"job.go":           {`mb[bm]-`},
		"repo.go":          {`cybermonklabs`},
		"operator.go":      {`sjawhar`},
		"after_imports.go": {`sjawhar`},
		"workflow_path.go": {`\.github/workflows/`},
		"inputs_help.go":   {`\.github/workflows/`},
		"inputs_scan.go":   {`\.github/workflows/`},
	}
	dir := t.TempDir()
	for name, text := range planted {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	found, read := scanLocations(t, dir)
	if read != 16 {
		t.Fatalf("UNKNOWN: the scan read %d of the 16 planted production files", read)
	}
	for name := range planted {
		if !slices.Equal(found[name], want[name]) {
			t.Errorf("the scan reports %q in the planted %s, want %q", found[name], name, want[name])
		}
	}
	found, read = scanLocations(t, ".")
	if read < 50 {
		t.Fatalf("UNKNOWN: the scan read %d production files of the package, and the package holds at least 50", read)
	}
	for name, patterns := range found {
		t.Errorf("%s names %q", name, patterns)
	}
}

func scanLocations(t *testing.T, dir string) (found map[string][]string, read int) {
	t.Helper()
	forbidden := []*regexp.Regexp{
		regexp.MustCompile(`gs://[a-z0-9]`),
		regexp.MustCompile(`\.iam\.gserviceaccount\.com`),
		regexp.MustCompile(`svc\.id\.goog`),
		regexp.MustCompile(`\.github/workflows/`),
		regexp.MustCompile(`[A-Za-z0-9_-]\.ya?ml\b`),
		regexp.MustCompile(`mb[bm]-`),
		regexp.MustCompile(`cybermonklabs`),
		regexp.MustCompile(`sjawhar`),
	}
	type allowance struct {
		file, pattern string
		line          *regexp.Regexp
		reason        string
	}
	allowed := []allowance{
		{"commands.go", `\.github/workflows/`, regexp.MustCompile(`^func workflowPath\(name string\) string \{ return "\.github/workflows/" \+ name \}$`),
			"GitHub's required workflow directory joined with the caller's configured file name"},
		{"executed_inputs.go", `\.github/workflows/`, regexp.MustCompile(`^out \.github/workflows/ and test files, `),
			"the help names the standard directory that the scan leaves out"},
		{"executed_inputs.go", `\.github/workflows/`, regexp.MustCompile(`^if strings\.HasPrefix\(candidate, "\.github/"\) && !strings\.HasPrefix\(candidate, "\.github/workflows/"\) && `),
			"the standard directory left out of a scan"},
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	found = map[string][]string{}
	for _, file := range files {
		name := filepath.Base(file)
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		read++
		imports := false
		for n, line := range strings.Split(string(b), "\n") {
			if line == "import (" {
				imports = true
				continue
			}
			if imports {
				imports = line != ")"
				continue
			}
			line = strings.TrimSpace(line)
			for _, f := range forbidden {
				if !f.MatchString(line) {
					continue
				}
				if i := slices.IndexFunc(allowed, func(a allowance) bool {
					return a.file == name && a.pattern == f.String() && a.line.MatchString(line)
				}); i >= 0 {
					t.Logf("%s:%d: %s allowed: %s", file, n+1, f, allowed[i].reason)
					continue
				}
				t.Logf("%s:%d: %s: %s", file, n+1, f, line)
				if !slices.Contains(found[name], f.String()) {
					found[name] = append(found[name], f.String())
				}
			}
		}
	}
	return found, read
}
