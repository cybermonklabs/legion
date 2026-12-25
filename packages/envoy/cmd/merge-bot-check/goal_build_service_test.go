package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

const (
	goalBuildStaging      = "019b0234-1234-7000-8000-000000000001"
	goalAcceptedJob       = "mbb-019b0234-1-k3x9qa-p1"
	goalSecondPartJob     = "mbb-019b0234-1-k3x9qa-p2"
	goalRestartedJob      = "mbb-019b0234-1-w8d4ne-p1"
	goalPushTwoJob        = "mbb-019b0234-2-h5t8wc-p1"
	goalMainRunJob        = "mbb-019b0234-main-r7m2te-p1"
	goalMainRunLaterJob   = "mbb-019b0234-main-q2v5hn-p1"
	goalMainRunLaterAt    = "2026-12-09T07:40:00Z"
	goalStagingPlan       = "mbb-019b0234-1-k3x9qa-plan"
	goalStagingPlanGen    = 1765263540000001
	goalMainPlan          = "mbb-019b0234-main-r7m2te-plan"
	goalMainPlanGen       = 1765267140000001
	goalAcceptedFileGen   = 1765263600000101
	goalSecondPartFileGen = 1765263600000201
	goalRestartedFileGen  = 1765264500000101
	goalPushTwoFileGen    = 1765264800000101
	goalMainRunFileGen    = 1765267200000101
)

var goalOtherTestKey = strings.Repeat("3", 64)

func goalBuildWeek(t *testing.T) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "goal", "build-week.json"))
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(b))
	decoder.UseNumber()
	var m map[string]any
	if err := decoder.Decode(&m); err != nil {
		t.Fatal(err)
	}
	return m
}

func replayGoalJSON(t *testing.T, m map[string]any) goalReplay {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "record.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"goal", "--from-file", path}, &stdout, &stderr)
	return goalReplay{code: code, stdout: stdout.String(), stderr: stderr.String()}
}

func goalBuildPushRun(m map[string]any) map[string]any {
	return goalJSONRow(goalJSONRow(m, "stagings", 0), "pushes", 0)["build"].(map[string]any)
}

func goalBuildMainRunEntry(m map[string]any) map[string]any {
	return goalJSONRow(goalJSONRow(m, "stagings", 0), "main_runs", 0)
}

func goalBuildMainRun(m map[string]any) map[string]any {
	return goalBuildMainRunEntry(m)["build"].(map[string]any)
}

func goalFakeGcloud(t *testing.T, objects map[string][]byte) func() []string {
	t.Helper()
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls.log")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + calls + "'\ncase \"$*\" in\n"
	i := 0
	for url, data := range objects {
		path := filepath.Join(dir, fmt.Sprintf("object-%d", i))
		i++
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		script += "'storage cat " + url + "') exec cat '" + path + "' ;;\n"
	}
	script += "esac\necho 'ERROR: (gcloud.storage.cat) The following URLs matched no objects or files:' >&2\nexit 1\n"
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "gcloud"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() []string {
		b, err := os.ReadFile(calls)
		if err != nil {
			return nil
		}
		return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	}
}

func goalBuildFileBytes(file *mergebot.FailedTargetsFile) []byte {
	b, err := json.Marshal(file)
	if err != nil {
		panic(err)
	}
	return b
}

func goalBuildRead(m map[string]any, run string, generation int64, data []byte) {
	land := goalJSONRow(m, "landed", 0)
	reads, _ := land["build_objects"].([]any)
	land["build_objects"] = append(reads, map[string]any{"run": run, "name": mergebot.FailedTargetsName, "generation": generation, "data": data})
}

func goalPlanBytes(commit string, count int) []byte {
	parts := make([]map[string]int, count)
	for i := range parts {
		parts[i] = map[string]int{"part": i + 1}
	}
	b, err := json.Marshal(map[string]any{"commit": commit, "parts": parts})
	if err != nil {
		panic(err)
	}
	return b
}

func goalBuildObjectRef(name string, generation int64, data []byte) map[string]any {
	sum := sha256.Sum256(data)
	return map[string]any{"name": name, "generation": generation, "size": len(data), "sha256": hex.EncodeToString(sum[:])}
}

func goalPinPlan(m, run map[string]any, key string, generation int64, commit string, count int) {
	data := goalPlanBytes(commit, count)
	job := goalBuildJobOfRun(run, key)
	objects, _ := job["objects"].([]any)
	objects = slices.DeleteFunc(objects, func(row any) bool { return row.(map[string]any)["name"] == "plan.json" })
	job["objects"] = append(objects, goalBuildObjectRef("plan.json", generation, data))
	land := goalJSONRow(m, "landed", 0)
	reads := goalBuildObjectReads(m)
	reads = slices.DeleteFunc(reads, func(row any) bool {
		read := row.(map[string]any)
		return read["run"] == key && read["name"] == "plan.json"
	})
	land["build_objects"] = append(reads, map[string]any{"run": key, "name": "plan.json", "generation": generation, "data": data})
}

func goalBuildObjectReads(m map[string]any) []any {
	reads, _ := goalJSONRow(m, "landed", 0)["build_objects"].([]any)
	return reads
}

func goalBuildObjectReadOf(m map[string]any, run, name string) map[string]any {
	for _, row := range goalBuildObjectReads(m) {
		if read := row.(map[string]any); read["run"] == run && read["name"] == name {
			return read
		}
	}
	panic("no object read for " + run + "/" + name)
}

func goalBuildJobOfRun(run map[string]any, key string) map[string]any {
	for _, j := range run["jobs"].([]any) {
		if job := j.(map[string]any); job["run"] == key {
			return job
		}
	}
	panic("no job of run " + key)
}

func goalBuildFailedPart(m, run map[string]any, job string, generation int64, file *mergebot.FailedTargetsFile) {
	data := goalBuildFileBytes(file)
	object := goalBuildObjectRef(mergebot.FailedTargetsName, generation, data)
	run["result"].(map[string]any)["outcome"] = "failed"
	part := goalBuildJobOfRun(run, job)
	objects, _ := part["objects"].([]any)
	part["group_exit"], part["objects"] = "3", append(objects, object)
	goalBuildRead(m, job, generation, data)
}

func goalBuildFails(key string) func(map[string]any) {
	return func(m map[string]any) {
		goalBuildFailedPart(m, goalBuildPushRun(m), goalAcceptedJob, goalAcceptedFileGen, goalFailedTargets(key))
	}
}

func goalBuildOnMainRecord(key string) func(map[string]any) {
	return func(m map[string]any) {
		data := goalJSONRow(goalJSONRow(m, "landed", 0), "publications", 0)["data"].(map[string]any)
		data["failing_on_main"] = append(data["failing_on_main"].([]any), map[string]any{"target": "//tests:new", "input_key": key, "since_run": 190})
	}
}

func goalBuildRestarted(file *mergebot.FailedTargetsFile) func(map[string]any) {
	return func(m map[string]any) {
		run := goalBuildPushRun(m)
		run["jobs"] = append(run["jobs"].([]any), map[string]any{"name": goalRestartedJob + "-v3m8c", "run": goalRestartedJob, "role": "part", "part": 1, "end": "running"})
		goalBuildRead(m, goalRestartedJob, goalRestartedFileGen, goalBuildFileBytes(file))
	}
}

func goalBuildAcceptedFileGone(m map[string]any) {
	for _, r := range goalJSONRow(m, "landed", 0)["build_objects"].([]any) {
		if read := r.(map[string]any); read["run"] == goalAcceptedJob {
			delete(read, "data")
			read["read_error"] = "gcloud storage cat exited 1: ERROR: (gcloud.storage.cat) The following URLs matched no objects or files"
		}
	}
}

func goalBuildMovedMain(m map[string]any) {
	goalJSONRow(m, "landed", 0)["tree"] = "tree-c-after-another-merge"
}

func goalBuildMainRunFails(key string) func(map[string]any) {
	return func(m map[string]any) {
		goalBuildFailedPart(m, goalBuildMainRun(m), goalMainRunJob, goalMainRunFileGen, goalFailedTargets(key))
	}
}

func goalBuildMainRunAt(m map[string]any, i int) map[string]any {
	return goalJSONRow(goalJSONRow(m, "stagings", 0), "main_runs", i)
}

func goalBuildMainRunRelaunch(m map[string]any) {
	goalBuildMainRun(m)["result"] = map[string]any{"outcome": "none", "reason": "lost: evicted"}
	const plan = "mbb-019b0234-main-q2v5hn-plan"
	later := map[string]any{"jobs": []any{
		map[string]any{"name": plan + "-f9g7b", "run": plan, "role": "plan", "part": 0, "end": "complete", "group_exit": "", "objects": []any{}},
		map[string]any{"name": goalMainRunLaterJob + "-b6t2w", "run": goalMainRunLaterJob, "role": "part", "part": 1, "end": "complete", "group_exit": "0", "objects": []any{}},
	}, "result": map[string]any{"outcome": "passed", "reason": ""}}
	staging := goalJSONRow(m, "stagings", 0)
	staging["main_runs"] = append(staging["main_runs"].([]any), map[string]any{"commit": goalBuildMainRunEntry(m)["commit"], "intended_at": goalMainRunLaterAt, "build": later})
	goalPinPlan(m, later, plan, goalMainPlanGen+1000, goalBuildMainRunEntry(m)["commit"].(string), 1)
}

func goalBuildMainRunRelaunched(key string) func(map[string]any) {
	return func(m map[string]any) {
		goalBuildMainRunRelaunch(m)
		goalBuildFailedPart(m, goalBuildMainRunAt(m, 1)["build"].(map[string]any), goalMainRunLaterJob, goalMainRunFileGen+1000, goalFailedTargets(key))
	}
}

func goalBuildSecondAcceptedMainRun(m map[string]any) {
	first := goalBuildMainRun(m)
	result := first["result"]
	goalBuildMainRunRelaunch(m)
	first["result"] = result
}

func goalBuildFailedPushTwo(edit func(push map[string]any)) func(map[string]any) {
	return func(m map[string]any) {
		two := map[string]any{"n": 2, "intended_at": goalAt(80 * time.Minute), "run": 0, "build": map[string]any{
			"jobs": []any{
				map[string]any{"name": "mbb-019b0234-2-h5t8wc-plan-n4k7d", "run": "mbb-019b0234-2-h5t8wc-plan", "role": "plan", "part": 0, "end": "complete"},
				map[string]any{"name": goalPushTwoJob + "-z8q2r", "run": goalPushTwoJob, "role": "part", "part": 1, "end": "complete", "group_exit": "0", "objects": []any{}},
			},
			"result": map[string]any{"outcome": "passed", "reason": ""},
		}}
		staging := goalJSONRow(m, "stagings", 0)
		staging["pushes"] = append(staging["pushes"].([]any), two)
		goalPinPlan(m, two["build"].(map[string]any), "mbb-019b0234-2-h5t8wc-plan", goalStagingPlanGen+1000, staging["sha"].(string), 1)
		goalBuildFailedPart(m, two["build"].(map[string]any), goalPushTwoJob, goalPushTwoFileGen, goalFailedTargets(goalNewTestKey))
		if edit != nil {
			edit(two)
		}
	}
}

func goalBuildKnownAndNewFailure(m map[string]any) {
	goalBuildEdits(goalBuildFails(goalNewTestKey), goalBuildOnMainRecord(goalNewTestKey))(m)
	goalBuildFailedPart(m, goalBuildPushRun(m), goalSecondPartJob, goalSecondPartFileGen, goalFailedTargets(goalOtherTestKey))
}

func goalBuildAcceptedFailedObject(m map[string]any) map[string]any {
	objects := goalBuildJobOfRun(goalBuildPushRun(m), goalAcceptedJob)["objects"].([]any)
	return objects[len(objects)-1].(map[string]any)
}

func goalBuild13951Push(m map[string]any) {
	b, err := os.ReadFile(filepath.Join("testdata", "goal", "build-13951-push.json"))
	if err != nil {
		panic(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(b))
	decoder.UseNumber()
	var push map[string]any
	if err := decoder.Decode(&push); err != nil {
		panic(err)
	}
	goalJSONRow(m, "stagings", 0)["pushes"] = []any{push}
	goalPinPlan(m, push["build"].(map[string]any), goalStagingPlan, goalStagingPlanGen, "staged-c", 2)
	goalBuildRead(m, goalSecondPartJob, goalSecondPartFileGen, goalBuildFileBytes(goalFailedTargets(goalNewTestKey)))
}

func goalBuildPartial(m map[string]any) {
	three := goalJSONRow(m, "pull_requests", 2)
	three["merged_at"], three["merge_commit_sha"], three["merged_by"], three["merged_by_type"] = nil, "", "", ""
	m["merged"] = []any{1, 2}
	history := m["main_history"].(map[string]any)
	history["commits"] = slices.DeleteFunc(history["commits"].([]any), func(c any) bool { return c.(map[string]any)["sha"] == "landed-c" })
	m["journal"] = slices.DeleteFunc(m["journal"].([]any), func(row any) bool {
		return row.(map[string]any)["layers"].([]any)[0].(map[string]any)["commit"] == "landed-c"
	})
	rank := goalJSONRow(goalJSONRow(m, "groups", 1), "members", 2)["rank"]
	m["groups"] = append(m["groups"].([]any), map[string]any{"id": "dropped", "pass_at": "2026-12-09T08:00:00Z", "judgement": 3, "members": []any{},
		"left_out": []any{map[string]any{"number": 3, "head": strings.Repeat("c", 40), "reason": "check_not_passed", "rank": rank}}})
	land := goalJSONRow(m, "landed", 0)
	land["commit"], land["tree"] = "landed-2", "tree-landed-2"
	goalBuildMainRunEntry(m)["commit"] = "landed-2"
	goalPinPlan(m, goalBuildMainRun(m), goalMainPlan, goalMainPlanGen, "landed-2", 2)
}

func goalBuildEdits(edits ...func(map[string]any)) func(map[string]any) {
	return func(m map[string]any) {
		for _, edit := range edits {
			edit(m)
		}
	}
}

func goalBuildAttempts(outcomes ...string) func(map[string]any) {
	return func(m map[string]any) {
		members := goalJSONRow(m, "stagings", 0)["members"]
		start := goalAt(time.Hour + 30*time.Second)
		for i, outcome := range outcomes {
			at := start.Add(time.Duration(i) * 40 * time.Second)
			build := map[string]any{"jobs": []any{}, "result": nil}
			switch outcome {
			case "none":
				build["result"] = map[string]any{"outcome": "none", "reason": "lost: evicted"}
			case "":
			default:
				build["result"] = map[string]any{"outcome": outcome, "reason": ""}
			}
			m["stagings"] = append(m["stagings"].([]any), map[string]any{
				"id": fmt.Sprintf("019b0234-1234-7000-8000-%012d", 100+i), "sha": fmt.Sprintf("staged-attempt-%d", i), "tree": "tree-attempt",
				"started_at": at, "ended_at": at.Add(30 * time.Second), "members": members, "tester": "build",
				"pushes": []any{map[string]any{"n": 1, "intended_at": at.Add(5 * time.Second), "run": 0, "build": build}},
			})
		}
	}
}

func goalGitHubRun(conclusion string) func(map[string]any) {
	return func(m map[string]any) {
		m["runs"] = append(m["runs"].([]any), map[string]any{"id": 301, "event": "push", "head_branch": "automation/merge-bot/019b0234-1234-7000-8000-000000000099/1",
			"head_sha": "staged-github", "conclusion": conclusion, "status": "completed", "run_attempt": 1, "created_at": goalAt(50 * time.Minute)})
	}
}

// Each planted fault of c-goal's build-service controls is its own case on the recorded build week.
func TestGoalFromFileUnderTheBuildService(t *testing.T) {
	t.Parallel()
	const staging = "staging " + goalBuildStaging
	const groupRun = "landed commit landed-c, the last merge of " + staging + " (#1, #2, #3), in the accepted job " + goalAcceptedJob + " of its staging's full run, "
	const partTwoRun = "landed commit landed-c, the last merge of " + staging + " (#1, #2, #3), in the accepted job " + goalSecondPartJob + " of its staging's full run, "
	const mainRun = "the accepted job " + goalMainRunJob + " of the full run of main at that commit, "
	const movedMain = staging + ": main's tree tree-c-after-another-merge after its merges is not the tested tree tree-c; judged on the accepted result of the full run of main at landed commit landed-c"
	for _, tc := range []struct {
		name  string
		edit  func(map[string]any)
		code  int
		fault string
	}{
		{"build-week", nil, 0, staging + " is judged on the accepted result of its full run, push 1"},
		{"build-known-failure", goalBuildEdits(goalBuildFails(goalNewTestKey), goalBuildOnMainRecord(goalNewTestKey)), 0, staging + " is judged on the accepted result of its full run, push 1"},
		{"build-new-failed-test", goalBuildFails(goalNewTestKey), 1, groupRun + "added failed target //tests:new at input key " + goalNewTestKey},
		{"build-restarted-job-later-result-hides-the-failure", goalBuildEdits(goalBuildFails(goalNewTestKey), goalBuildOnMainRecord(goalOtherTestKey), goalBuildRestarted(goalFailedTargets(goalOtherTestKey))),
			1, groupRun + "added failed target //tests:new at input key " + goalNewTestKey},
		{"build-later-result-other-records", goalBuildEdits(goalBuildFails(goalNewTestKey), goalBuildOnMainRecord(goalNewTestKey), goalBuildRestarted(goalFailedTargets(goalOtherTestKey))),
			0, staging + " is judged on the accepted result of its full run, push 1"},
		{"build-accepted-file-gone", goalBuildEdits(goalBuildFails(goalNewTestKey), goalBuildOnMainRecord(goalOtherTestKey), goalBuildRestarted(goalFailedTargets(goalOtherTestKey)), goalBuildAcceptedFileGone),
			3, "the failed-target file of accepted job " + goalAcceptedJob + " at generation 1765263600000101 cannot be read"},
		{"build-accepted-file-not-read", goalBuildEdits(goalBuildFails(goalNewTestKey), func(m map[string]any) {
			goalJSONRow(m, "landed", 0)["build_objects"] = slices.DeleteFunc(goalBuildObjectReads(m), func(row any) bool {
				return row.(map[string]any)["run"] == goalAcceptedJob
			})
		}),
			3, "the failed-target file of accepted job " + goalAcceptedJob + " at generation 1765263600000101 was not read"},
		{"build-accepted-file-bytes-differ", goalBuildEdits(goalBuildFails(goalNewTestKey), func(m map[string]any) {
			goalBuildObjectReadOf(m, goalAcceptedJob, mergebot.FailedTargetsName)["data"] = goalBuildFileBytes(goalFailedTargets(goalOtherTestKey))
		}), 3, "is not the accepted SHA-256"},
		{"build-failed-part-stored-no-file", func(m map[string]any) {
			run := goalBuildPushRun(m)
			run["result"].(map[string]any)["outcome"] = "failed"
			goalBuildJobOfRun(run, goalAcceptedJob)["group_exit"] = "3"
		}, 3, "accepted job " + goalAcceptedJob + " failed and stored no failed-target file"},
		{"build-no-accepted-result", goalBuildEdits(func(m map[string]any) {
			goalBuildPushRun(m)["result"] = map[string]any{"outcome": "none", "reason": "lost: evicted"}
		}, goalBuildAttempts("passed", "passed", "passed", "passed", "passed")), 3, "push 1 has no accepted result: outcome none (lost: evicted)"},
		{"build-later-push-new-failed-test", goalBuildFailedPushTwo(nil),
			1, "landed commit landed-c, the last merge of " + staging + " (#1, #2, #3), in the accepted job " + goalPushTwoJob + " of its staging's full run, added failed target //tests:new at input key " + goalNewTestKey},
		{"build-push-without-n", goalBuildFailedPushTwo(func(push map[string]any) { delete(push, "n") }), 3, "push 2 of 2 of " + staging + " has no push number n, so its last push is ambiguous"},
		{"build-push-number-repeated", goalBuildFailedPushTwo(func(push map[string]any) { push["n"] = 1 }), 3, staging + " has more than one push numbered 1, so its last push is ambiguous"},
		{"build-known-and-new-failure", goalBuildKnownAndNewFailure, 1, partTwoRun + "added failed target //tests:new at input key " + goalOtherTestKey},
		{"build-new-failure-exit-omitted", goalBuildEdits(goalBuildKnownAndNewFailure, func(m map[string]any) {
			delete(goalBuildJobOfRun(goalBuildPushRun(m), goalSecondPartJob), "group_exit")
		}), 3, "part job " + goalSecondPartJob + " of the accepted result: group_exit holds no exit"},
		{"build-exit-not-a-number", func(m map[string]any) { goalBuildJobOfRun(goalBuildPushRun(m), goalAcceptedJob)["group_exit"] = "x" },
			3, "part job " + goalAcceptedJob + ` of the accepted result: group_exit holds "x", which is no exit`},
		{"build-new-failed-test-exit-of-two-fields", goalBuildEdits(goalBuildFails(goalNewTestKey), func(m map[string]any) {
			goalBuildJobOfRun(goalBuildPushRun(m), goalAcceptedJob)["group_exit"] = "3 0"
		}), 1, groupRun + "added failed target //tests:new at input key " + goalNewTestKey},
		{"build-passed-no-part-job", func(m map[string]any) { run := goalBuildPushRun(m); run["jobs"] = run["jobs"].([]any)[:1] },
			3, "parts[1] has no complete Job"},
		{"build-accepted-file-generation-missing", goalBuildEdits(goalBuildFails(goalNewTestKey), goalBuildOnMainRecord(goalNewTestKey), func(m map[string]any) {
			delete(goalBuildAcceptedFailedObject(m), "generation")
			delete(goalBuildObjectReadOf(m, goalAcceptedJob, mergebot.FailedTargetsName), "generation")
		}), 3, "the failed-target file of accepted job " + goalAcceptedJob + " has no generation"},
		{"build-accepted-job-run-missing", goalBuildEdits(goalBuildFails(goalNewTestKey), goalBuildOnMainRecord(goalNewTestKey), func(m map[string]any) {
			delete(goalBuildJobOfRun(goalBuildPushRun(m), goalAcceptedJob), "run")
			delete(goalBuildObjectReadOf(m, goalAcceptedJob, mergebot.FailedTargetsName), "run")
		}), 3, "complete part 1 job " + goalAcceptedJob + "-lgnr6 of the accepted result has no run key"},
		{"build-part-job-without-run", func(m map[string]any) { delete(goalBuildJobOfRun(goalBuildPushRun(m), goalAcceptedJob), "run") },
			3, "complete part 1 job " + goalAcceptedJob + "-lgnr6 of the accepted result has no run key"},
		{"build-13951-wire-new-failed-test", goalBuild13951Push, 1, partTwoRun + "added failed target //tests:new at input key " + goalNewTestKey},
		{"build-landed-differently-main-run-passes", goalBuildMovedMain, 0,
			staging + ": main's tree tree-c-after-another-merge after its merges is not the tested tree tree-c; judged on the accepted result of the full run of main at landed commit landed-c"},
		{"build-green-staging-landed-differently-failed-test", goalBuildEdits(goalBuildMovedMain, goalBuildMainRunFails(goalNewTestKey)),
			1, "landed commit landed-c, the last merge of " + staging + " (#1, #2, #3), in " + mainRun + "added failed target //tests:new at input key " + goalNewTestKey},
		{"build-landed-differently-no-main-run", goalBuildEdits(goalBuildMovedMain, func(m map[string]any) { delete(goalJSONRow(m, "stagings", 0), "main_runs") }),
			3, "no full run of main at landed commit landed-c is recorded"},
		{"build-landed-differently-main-run-of-another-commit", goalBuildEdits(goalBuildMovedMain, func(m map[string]any) { goalBuildMainRunEntry(m)["commit"] = "landed-2" }),
			3, "the recorded full run of main tested landed-2, not landed commit landed-c"},
		{"build-landed-differently-two-accepted-main-runs", goalBuildEdits(goalBuildMovedMain, goalBuildSecondAcceptedMainRun),
			3, "2 full runs of main at landed commit landed-c have an accepted result"},
		{"build-landed-differently-main-run-relaunched-failed-test", goalBuildEdits(goalBuildMovedMain, goalBuildMainRunRelaunched(goalNewTestKey)),
			1, "landed commit landed-c, the last merge of " + staging + " (#1, #2, #3), in the accepted job " + goalMainRunLaterJob + " of the full run of main at that commit, added failed target //tests:new at input key " + goalNewTestKey},
		{"build-landed-differently-main-run-relaunched-passes", goalBuildEdits(goalBuildMovedMain, goalBuildMainRunRelaunch), 0, movedMain},
		{"build-landed-differently-main-runs-not-oldest-first", goalBuildEdits(goalBuildMovedMain, goalBuildMainRunRelaunch, func(m map[string]any) {
			slices.Reverse(goalJSONRow(m, "stagings", 0)["main_runs"].([]any))
		}), 3, "launch 2 of the staging's main_runs, at 2026-12-09T07:00:30Z, is listed after launch 1 at " + goalMainRunLaterAt + ", so the list is not oldest first"},
		{"build-landed-differently-main-run-without-launch-time", goalBuildEdits(goalBuildMovedMain, goalBuildMainRunRelaunch, func(m map[string]any) { delete(goalBuildMainRunAt(m, 1), "intended_at") }),
			3, "launch 2 of the staging's main_runs has no intended_at"},
		{"build-landed-differently-main-run-without-commit", goalBuildEdits(goalBuildMovedMain, goalBuildSecondAcceptedMainRun, func(m map[string]any) { delete(goalBuildMainRunAt(m, 1), "commit") }),
			3, "launch 2 of the staging's main_runs has no commit"},
		{"build-landed-differently-main-run-without-build", goalBuildEdits(goalBuildMovedMain, goalBuildSecondAcceptedMainRun, func(m map[string]any) { delete(goalBuildMainRunAt(m, 1), "build") }),
			3, "launch 2 of the staging's main_runs has no build"},
		{"build-partial-landing-main-run-passes", goalBuildPartial, 0,
			staging + ": main's tree tree-landed-2 after its merges is not the tested tree tree-c; judged on the accepted result of the full run of main at landed commit landed-2"},
		{"build-green-staging-partial-landing-failed-test", goalBuildEdits(goalBuildPartial, goalBuildMainRunFails(goalNewTestKey)),
			1, "landed commit landed-2, the last merge of " + staging + " (#1, #2), in " + mainRun + "added failed target //tests:new at input key " + goalNewTestKey},
		{"build-cancelled-20pct", goalBuildAttempts("none", "passed", "failed", "passed"), 1, "1 of 5 group runs cancelled (at least 20%)"},
		{"build-cancelled-under-20pct", goalBuildAttempts("none", "passed", "failed", "passed", "passed"), 0, "group runs cancelled: 1 of 6"},
		{"build-group-run-without-end", goalBuildAttempts(""), 3, "build-service group run of staging 019b0234-1234-7000-8000-000000000100 push 1 has no end yet"},
		{"github-and-build-runs-cancelled-20pct", goalBuildEdits(goalGitHubRun("cancelled"), goalBuildAttempts("passed", "passed", "passed")), 1, "1 of 5 group runs cancelled (at least 20%)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := goalBuildWeek(t)
			if tc.edit != nil {
				tc.edit(m)
			}
			checkGoalReplay(t, replayGoalJSON(t, m), fixtureCase{tc.name, tc.code, tc.fault})
		})
	}
}

func TestGoalBuildAcceptedResultEvidence(t *testing.T) {
	t.Parallel()
	const landed = "landed-c"
	const stagingResult = "staging " + goalBuildStaging + " is judged on the accepted result of its full run, push 1"
	const mainResult = "judged on the accepted result of the full run of main at landed commit " + landed
	const newFailure = "in the accepted job " + goalSecondPartJob + " of its staging's full run, added failed target //tests:new at input key "

	editSecondPart := func(edit func(map[string]any)) func(map[string]any) {
		return goalBuildEdits(goalBuildKnownAndNewFailure, func(m map[string]any) {
			edit(goalBuildJobOfRun(goalBuildPushRun(m), goalSecondPartJob))
		})
	}
	threeParts := goalBuildEdits(goalBuildKnownAndNewFailure, func(m map[string]any) {
		const third = "mbb-019b0234-1-k3x9qa-p3"
		run := goalBuildPushRun(m)
		run["jobs"] = append(run["jobs"].([]any), map[string]any{
			"name": third + "-c5q8z", "run": third, "role": "part", "part": 3, "end": "complete", "group_exit": "0",
		})
		goalPinPlan(m, run, goalStagingPlan, goalStagingPlanGen, "staged-c", 3)
	})
	knownFailure := goalBuildEdits(goalBuildFails(goalNewTestKey), goalBuildOnMainRecord(goalNewTestKey))
	restartedPart := func(end string) func(map[string]any) {
		return goalBuildEdits(knownFailure, func(m map[string]any) {
			run := goalBuildPushRun(m)
			run["jobs"] = append(run["jobs"].([]any), map[string]any{
				"name": goalRestartedJob + "-v3m8c", "run": goalRestartedJob, "role": "part", "part": 1, "end": end,
			})
			goalBuildFailedPart(m, run, goalRestartedJob, goalRestartedFileGen, goalFailedTargets(goalOtherTestKey))
		})
	}
	laterObject := goalBuildEdits(knownFailure, func(m map[string]any) {
		goalBuildFailedPart(m, goalBuildPushRun(m), goalAcceptedJob, goalRestartedFileGen, goalFailedTargets(goalOtherTestKey))
	})
	twoAcceptedMainRuns := goalBuildEdits(goalBuildMovedMain, goalBuildSecondAcceptedMainRun)

	for _, tc := range []struct {
		name  string
		edit  func(map[string]any)
		code  int
		fault string
	}{
		{"complete-three-parts-report-new-failure", threeParts, 1, newFailure + goalOtherTestKey},
		{"all-parts-in-pinned-plan-pass", knownFailure, 0, stagingResult},
		{"missing-trailing-part-in-pinned-plan", goalBuildEdits(knownFailure, func(m map[string]any) {
			run := goalBuildPushRun(m)
			run["jobs"] = slices.DeleteFunc(run["jobs"].([]any), func(row any) bool {
				return row.(map[string]any)["run"] == goalSecondPartJob
			})
		}), 3, "parts[2] has no complete Job"},
		{"pinned-plan-generation-not-read", goalBuildEdits(knownFailure, func(m map[string]any) {
			goalBuildObjectReadOf(m, goalStagingPlan, "plan.json")["generation"] = goalStagingPlanGen + 1
		}), 3, "plan.json of accepted job " + goalStagingPlan + " at generation 1765263540000001 was not read"},
		{"pinned-plan-digest-differs", goalBuildEdits(knownFailure, func(m map[string]any) {
			goalBuildObjectReadOf(m, goalStagingPlan, "plan.json")["data"] = goalPlanBytes("staged-c", 1)
		}), 3, "is not the accepted SHA-256"},
		{"repeated-job-run", goalBuildEdits(knownFailure, func(m map[string]any) {
			run := goalBuildPushRun(m)
			run["jobs"] = append(run["jobs"].([]any), goalBuildJobOfRun(run, goalAcceptedJob))
		}), 3, "duplicates the key " + goalAcceptedJob},
		{"repeated-object-read", goalBuildEdits(knownFailure, func(m map[string]any) {
			read := goalBuildObjectReadOf(m, goalAcceptedJob, mergebot.FailedTargetsName)
			goalJSONRow(m, "landed", 0)["build_objects"] = append(goalBuildObjectReads(m), read)
		}), 3, "was read more than once"},
		{"failed-part-without-role", editSecondPart(func(job map[string]any) { delete(job, "role") }), 3, landed},
		{"failed-part-without-end", editSecondPart(func(job map[string]any) { delete(job, "end") }), 3, landed},
		{"failed-part-still-running", editSecondPart(func(job map[string]any) { job["end"] = "running" }), 3, landed},
		{"failed-part-lost", editSecondPart(func(job map[string]any) { job["end"] = "lost" }), 3, landed},
		{"failed-part-missing-between-complete-parts", goalBuildEdits(threeParts, func(m map[string]any) {
			secondPart := func(row any) bool { return row.(map[string]any)["run"] == goalSecondPartJob }
			run := goalBuildPushRun(m)
			run["jobs"] = slices.DeleteFunc(run["jobs"].([]any), secondPart)
			land := goalJSONRow(m, "landed", 0)
			land["build_objects"] = slices.DeleteFunc(land["build_objects"].([]any), secondPart)
		}), 3, landed},
		{"passing-part-with-run-key-but-without-server-name", func(m map[string]any) {
			delete(goalBuildJobOfRun(goalBuildPushRun(m), goalAcceptedJob), "name")
		}, 0, stagingResult},
		{"running-rerun-does-not-supplant-complete-part", restartedPart("running"), 0, stagingResult},
		{"two-complete-jobs-for-one-part", restartedPart("complete"), 3, landed},
		{"two-generations-listed-for-failed-targets-object", laterObject, 3, landed},
		{"unlisted-later-generation-does-not-supplant-accepted-object", goalBuildEdits(laterObject, func(m map[string]any) {
			part := goalBuildJobOfRun(goalBuildPushRun(m), goalAcceptedJob)
			objects := part["objects"].([]any)
			part["objects"] = objects[:len(objects)-1]
		}), 0, stagingResult},
		{"two-accepted-full-runs-at-landed-commit", twoAcceptedMainRuns, 3, "2 full runs of main at landed commit " + landed},
		{"first-full-run-without-outcome", goalBuildEdits(twoAcceptedMainRuns, func(m map[string]any) {
			delete(goalBuildMainRun(m)["result"].(map[string]any), "outcome")
		}), 3, landed},
		{"first-full-run-without-result", goalBuildEdits(twoAcceptedMainRuns, func(m map[string]any) {
			delete(goalBuildMainRun(m), "result")
		}), 3, landed},
		{"explicit-none-allows-later-full-run-at-landed-commit", goalBuildEdits(goalBuildMovedMain, goalBuildMainRunRelaunch), 0, mainResult},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := goalBuildWeek(t)
			tc.edit(m)
			checkGoalReplay(t, replayGoalJSON(t, m), fixtureCase{tc.name, tc.code, tc.fault})
		})
	}
}

// A build week whose collection found no group run, neither a run of ci.yaml nor a
// build-service push, reads UNKNOWN for the cancelled rule, not a pass. The week's
// staging then has no push, so its failed-test rule is UNKNOWN too.
func TestGoalBuildWeekWithNoGroupRunIsUnknown(t *testing.T) {
	t.Parallel()
	m := goalBuildWeek(t)
	goalJSONRow(m, "stagings", 0)["pushes"] = []any{}
	g := replayGoalJSON(t, m)
	unknowns := g.faults("UNKNOWN: ")
	if g.code != 3 || len(g.faults("FAIL: ")) != 0 || strings.Contains(g.stdout, "PASS") || !slices.Contains(unknowns, "window enumerated no group runs") {
		t.Fatalf("exit %d, unknown %q: %s; want exit 3 with UNKNOWN \"window enumerated no group runs\" and no FAIL", g.code, unknowns, g.report())
	}
}

func TestGoalRecordsTheBuildServiceFactsAgain(t *testing.T) {
	t.Parallel()
	m := goalBuildWeek(t)
	goalBuildEdits(goalBuildFails(goalNewTestKey), goalBuildOnMainRecord(goalNewTestKey))(m)
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	in, again := filepath.Join(dir, "in.json"), filepath.Join(dir, "again.json")
	if err := os.WriteFile(in, b, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"goal", "--from-file", in, "--record", again}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s%s", code, &stdout, &stderr)
	}
	recorded, err := os.ReadFile(again)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"tester": "build"`, `"main_runs": [`, `"run": "` + goalAcceptedJob + `"`, `"generation": 1765263600000101`, `"build_objects": [`, `"group_exit": "3"`} {
		if !bytes.Contains(recorded, []byte(want)) {
			t.Errorf("the record written again omits %s:\n%s", want, recorded)
		}
	}
	stdout.Reset()
	stderr.Reset()
	if code := run(t.Context(), []string{"goal", "--from-file", again}, &stdout, &stderr); code != 0 {
		t.Fatalf("the record written again replays exit %d: %s%s", code, &stdout, &stderr)
	}
}
