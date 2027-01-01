//go:build testhooks

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func (h *mergeBotRuntime) runJSON(run runtimeRun, attemptOne bool) map[string]any {
	attempt := run.Attempt
	if attemptOne {
		attempt = 1
	}
	started := h.day.Add(2 * time.Hour)
	conclusion := run.Conclusion
	if h.laterAttemptPasses(attempt) {
		conclusion = "success"
	}
	path := ".github/workflows/ci.yaml"
	_, writer := h.writerApp()
	bot := map[string]any{"login": writer + "[bot]", "id": 343353655, "type": "Bot"}
	answer := map[string]any{"id": run.ID, "run_attempt": attempt, "head_sha": run.SHA, "head_branch": run.Branch, "event": run.Event, "display_title": run.Title, "path": path, "status": run.Status, "conclusion": conclusion, "run_started_at": started, "created_at": started, "updated_at": started.Add(time.Minute), "head_repository": map[string]any{"full_name": runtimeRepo}, "html_url": fmt.Sprintf("https://github.com/%s/actions/runs/%d", runtimeRepo, run.ID), "actor": bot, "triggering_actor": bot}
	if run.Event == "push" {
		// A staging push run's check suite: its id is the run's (actionsChecksAt).
		answer["check_suite_id"] = run.ID
	}
	if run.Event == "pull_request" {
		answer["pull_requests"] = []any{map[string]any{"number": run.PullNumber,
			"head": map[string]any{"ref": run.Branch, "sha": run.SHA, "repo": map[string]any{"full_name": runtimeRepo}},
			"base": map[string]any{"ref": run.BaseRef, "sha": run.BaseSHA, "repo": map[string]any{"full_name": runtimeRepo}}}}
	}
	return answer
}

const runtimeFailedLeg = "test-x86_64 (2)"

const runtimeBEPFailedLabel = "//tools/tagged-tests:ci_acceptance_failure"
const runtimeBEPMixedTestLabel = "//tools/tagged-tests:interrupted_test"

func (h *mergeBotRuntime) jobID(run runtimeRun, name string) int64 {
	if run.Event == "pull_request" && name == mergebot.CICheck {
		return run.ID * 100
	}
	i := slices.Index(h.jobNames, name)
	if i < 0 {
		panic(fmt.Sprintf("runtime fixture has no job %q", name))
	}
	return run.ID*100 + int64(i)
}

// runtimeAttemptIDs is how far apart the ids of one job in two attempts of a run are: each attempt
// has jobs, and check runs, of its own, the later ones with larger ids, below the next run's.
const runtimeAttemptIDs = 50

// attemptJobID is the id of the job name, and of its check run, in attempt of run.
func (h *mergeBotRuntime) attemptJobID(run runtimeRun, name string, attempt int) int64 {
	return h.jobID(run, name) + int64(max(attempt, 1)-1)*runtimeAttemptIDs
}

// laterAttemptPasses is whether attempt, a later attempt of a failed push run that someone ran
// again (ReRun), passes: it does unless the scenario's failure fails it again (RedAgain).
func (h *mergeBotRuntime) laterAttemptPasses(attempt int) bool {
	return attempt > 1 && h.scenario.Failure != "" && !h.scenario.RedAgain
}

// rerunJournaled is whether the bot journaled a rerun of the failed jobs of Actions run id (spec
// R5), which it does before it asks GitHub for one.
func (h *mergeBotRuntime) rerunJournaled(ctx context.Context, id int64) bool {
	var journaled bool
	err := h.database.Pool.QueryRow(ctx, "select exists (select from merge_bot_staging_reruns where run = $1)", id).Scan(&journaled)
	return err == nil && journaled
}

// runtimeStagingRerun is a rerun of a push in the staging API's answer with attempts=true.
type runtimeStagingRerun struct {
	Run          int64      `json:"run"`
	Attempt      int        `json:"attempt"`
	Commit       string     `json:"commit"`
	RequestedAt  *time.Time `json:"requested_at"`
	RerunAttempt int        `json:"rerun_attempt"`
	Advanced     bool       `json:"advanced"`
	CompletedAt  *time.Time `json:"completed_at"`
}

// runtimeStagingPush is a push in the staging API's answer.
type runtimeStagingPush struct {
	N       int                   `json:"n"`
	Attempt *int                  `json:"attempt"`
	Reruns  []runtimeStagingRerun `json:"reruns"`
}

// stagingPushesRead is the pushes of staging s as GET /api/v2/merge-bot/staging gives them, with
// attempts=true or without it.
func (h *mergeBotRuntime) stagingPushesRead(s mergebot.Staging, attempts bool) []runtimeStagingPush {
	h.t.Helper()
	path := fmt.Sprintf("/api/v2/merge-bot/staging?repo=%s&day=%s", runtimeRepo, s.StartedAt.UTC().Format(time.DateOnly))
	if attempts {
		path += "&attempts=true"
	}
	var answer struct {
		Stagings []struct {
			ID     string               `json:"id"`
			Pushes []runtimeStagingPush `json:"pushes"`
		} `json:"stagings"`
	}
	if err := json.Unmarshal(h.process.call(h.t, http.MethodGet, path, "", http.StatusOK), &answer); err != nil {
		h.t.Fatalf("decode %s: %v", path, err)
	}
	for _, staging := range answer.Stagings {
		if staging.ID == s.ID.String() {
			return staging.Pushes
		}
	}
	h.t.Fatalf("%s gives no staging %s", path, s.ID)
	return nil
}

// assertSecondRun proves the second run of staging s's failed push run (spec R5): the bot asked
// GitHub once to rerun the run's failed jobs, through the stage profile, or not at all where GitHub
// already held a newer attempt (advanced); the staging API with attempts=true gives the push's one
// rerun as the bot journaled it, ended at the newer attempt, and without attempts=true gives none.
func (h *mergeBotRuntime) assertSecondRun(s mergebot.Staging, advanced bool) {
	h.t.Helper()
	run := s.Pushes[0].Run
	rerun := fmt.Sprintf("%s/actions/runs/%d/rerun-failed-jobs", runtimeRepoPath, run)
	want := 1
	if advanced {
		want = 0
	}
	asks := 0
	for _, call := range h.recorder.all() {
		if path, _, _ := strings.Cut(call.URL, "?"); path == rerun && call.Method == http.MethodPost && call.Status == http.StatusCreated {
			asks++
		}
	}
	h.assert("rerun-asked", "c-second-run", nil, asks == want, map[string]int{"asks": asks, "want": want})
	profiles := []string{}
	for _, seen := range h.broker.Seen() {
		if seen.Method == http.MethodPost && seen.Path == rerun {
			profiles = append(profiles, seen.Profile)
		}
	}
	h.assert("rerun-profile", "c-second-run", nil, len(profiles) == want && (want == 0 || profiles[0] == brokertokens.GITHUB_MERGE_BOT_STAGE), profiles)
	pushes := h.stagingPushesRead(s, true)
	ok := len(pushes) == 1 && len(pushes[0].Reruns) == 1
	if ok {
		got := pushes[0].Reruns[0]
		ok = got.Run == run && got.Attempt == 1 && got.Commit == s.SHA && got.RerunAttempt == 2 && got.Advanced == advanced &&
			(got.RequestedAt == nil) == advanced && got.CompletedAt != nil
	}
	h.assert("rerun-journaled", "c-second-run", nil, ok, pushes)
	plain := h.stagingPushesRead(s, false)
	h.assert("reruns-behind-attempts", "c-second-run", nil, !slices.ContainsFunc(plain, func(p runtimeStagingPush) bool { return len(p.Reruns) > 0 || p.Attempt != nil }), plain)
}

func (h *mergeBotRuntime) jobs(run runtimeRun, attempt int) []any {
	jobs := []any{}
	names := h.jobNames
	if run.Event == "pull_request" {
		names = []string{mergebot.CICheck}
	}
	for _, name := range names {
		conclusion := "success"
		step := "Judge every job of this run"
		switch name {
		case mergebot.CICheck:
			step = runner.BazelBuildStep
		case mergebot.CIOKCheck:
		default:
			step = "Run the job's own work"
		}
		if strings.HasPrefix(name, "test-") {
			step = mergebot.FailedTargetsStep
		}
		if run.Push > 0 && !h.laterAttemptPasses(attempt) {
			if (h.scenario.Failure != "" && run.Push == 1) || (h.scenario.Cancel || h.scenario.FailFast) {
				if name == mergebot.CIOKCheck || name == runtimeFailedLeg || name == mergebot.CICheck {
					conclusion = "failure"
				}
			}
			if h.scenario.Cancel || h.scenario.FailFast {
				if name == runtimeFailedLeg {
					if h.scenario.Cancel {
						conclusion = "cancelled"
					} else {
						step = "Set up runner"
					}
				}
				if name == "test-browser (1)" {
					conclusion = "cancelled"
				}
			}
		}
		id := h.attemptJobID(run, name, attempt)
		job := map[string]any{"id": id, "name": name, "head_sha": run.SHA, "run_attempt": attempt, "check_run_url": fmt.Sprintf("%s/repos/%s/check-runs/%d", h.githubURL, runtimeRepo, id), "status": "completed", "conclusion": conclusion, "completed_at": h.day.Add(3 * time.Hour), "steps": []any{map[string]any{"name": step, "status": "completed", "conclusion": conclusion}}}
		if run.Status == "in_progress" {
			job["status"], job["conclusion"], job["completed_at"] = "in_progress", nil, nil
			job["steps"] = []any{map[string]any{"name": step, "status": "in_progress", "conclusion": nil}}
		}
		jobs = append(jobs, job)
	}
	return jobs
}

// actionsChecksAt is the check run of each job of each attempt of each Actions run at sha: GitHub
// Actions (App 15368) posts one check run per job of an attempt, named as the job, with the job's
// id, status and conclusion, and keeps those of the earlier attempts beside the later ones. A check
// run of a staging push run is in the run's check suite, whose id is the run's.
func (h *mergeBotRuntime) actionsChecksAt(sha string) []runtimeCheck {
	var checks []runtimeCheck
	for _, id := range sortedRuntimeRunIDs(h.runs) {
		run := h.runs[id]
		if run.SHA != sha {
			continue
		}
		for attempt := 1; attempt <= max(run.Attempt, 1); attempt++ {
			for _, job := range h.jobs(run, attempt) {
				item := job.(map[string]any)
				conclusion, _ := item["conclusion"].(string)
				check := runtimeCheck{ID: item["id"].(int64), Name: item["name"].(string), Head: sha, Status: item["status"].(string), Conclusion: conclusion}
				if run.Event == "push" {
					check.Suite = &runtimeSuite{ID: run.ID}
				}
				check.App.ID = 15368
				checks = append(checks, check)
			}
		}
	}
	return checks
}

// sawChecksTurnGreen is whether the bot read, at the staging commit, a listing of name's check runs
// that held a failed one of the push run's first attempt and a passed one of its later attempt, the
// passed one newer: the first attempt was red, and the later one green.
func (h *mergeBotRuntime) sawChecksTurnGreen(s mergebot.Staging, name string) bool {
	p := fmt.Sprintf("%s/commits/%s/check-runs", runtimeRepoPath, s.SHA)
	for _, call := range h.recorder.all() {
		path, _, _ := strings.Cut(call.URL, "?")
		if path != p || call.Method != http.MethodGet || call.Status != http.StatusOK {
			continue
		}
		var listing struct {
			Checks []runtimeCheck `json:"check_runs"`
		}
		if json.Unmarshal([]byte(call.Answer), &listing) != nil {
			continue
		}
		var failed, passed int64
		for _, check := range listing.Checks {
			switch {
			case check.Name != name || check.Status != "completed":
			case check.Conclusion == "failure":
				failed = max(failed, check.ID)
			case check.Conclusion == "success":
				passed = max(passed, check.ID)
			}
		}
		if failed > 0 && passed > failed {
			return true
		}
	}
	return false
}

func (h *mergeBotRuntime) sawStagedJob(s mergebot.Staging, name, conclusion string) bool {
	p := fmt.Sprintf("%s/actions/runs/%d/attempts/1/jobs", runtimeRepoPath, s.Pushes[0].Run)
	for _, call := range h.recorder.all() {
		path, _, _ := strings.Cut(call.URL, "?")
		if path != p || call.Method != http.MethodGet || call.Status != http.StatusOK {
			continue
		}
		var listing struct {
			Jobs []runtimeCheck `json:"jobs"`
		}
		if json.Unmarshal([]byte(call.Answer), &listing) != nil || (name == mergebot.CICheck && len(listing.Jobs) != 1) {
			continue
		}
		for _, job := range listing.Jobs {
			if job.ID > 0 && job.Name == name && job.Head == s.SHA && job.Status == "completed" && job.Conclusion == conclusion {
				return true
			}
		}
	}
	return false
}

func (h *mergeBotRuntime) bazelArtifact(evidence string) []byte {
	bep := runtimeZipEntry{"bep.json", []byte(evidence)}
	if h.scenario.BazelOOM == "" {
		return runtimeZipEntries(bep)
	}
	return runtimeZipEntries(bep, runtimeZipEntry{"oom-kills.json", []byte(h.scenario.BazelOOM)})
}

func (h *mergeBotRuntime) artifact(run runtimeRun) (int64, string, []byte) {
	if h.scenario.OneCIJob {
		if run.Push != 1 || h.scenario.Failure == "" || h.scenario.Failure == "missing" {
			return 0, "", nil
		}
		var completion string
		var testEvents string
		switch h.scenario.Failure {
		case "failed-build", "failed-build-test-killed", "failed-build-test-killed-no-summary":
			completion = `{"failureDetail":{"message":"compiler: missing semicolon","spawn":{"code":"NON_ZERO_EXIT","spawnExitCode":1}}}`
		case "build-killed":
			completion = `{"failureDetail":{"message":"compiler was killed","spawn":{"code":"NON_ZERO_EXIT","spawnExitCode":137}}}`
		case "build-no-detail":
			completion = `{"success":false}`
		}
		if h.scenario.Failure == "failed-build-test-killed" || h.scenario.Failure == "failed-build-test-killed-no-summary" {
			testEvents = fmt.Sprintf(`{"id":{"testResult":{"label":%q}},"testResult":{"status":"FAILED","executionInfo":{"exitCode":137}}}`+"\n", runtimeBEPMixedTestLabel)
			if h.scenario.Failure == "failed-build-test-killed" {
				testEvents += fmt.Sprintf(`{"id":{"testSummary":{"label":%q}},"testSummary":{"overallStatus":"FAILED"}}`+"\n", runtimeBEPMixedTestLabel)
			}
		}
		if completion != "" {
			evidence := fmt.Sprintf(`{"id":{"started":{}},"started":{"command":"test"}}
{"id":{"targetConfigured":{"label":%[1]q}},"children":[{"targetCompleted":{"label":%[1]q,"configuration":{"id":"compile"}}}],"configured":{"testSize":"SMALL"}}
{"id":{"targetCompleted":{"label":%[1]q,"configuration":{"id":"compile"}}},"completed":%[2]s}
%[3]s{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"BUILD_FAILURE","code":1}},"lastMessage":true}
`, runtimeBEPFailedLabel, completion, testEvents)
			return run.ID * 100, "bazel-bep", h.bazelArtifact(h.identifiedBEP(run, evidence))
		}
		label := runtimeBEPFailedLabel
		if h.scenario.Failure == "unrelated" {
			label = "//outsider:failed_test"
		}
		var execution string
		if h.scenario.Failure == "test-killed" {
			execution = fmt.Sprintf("{\"id\":{\"testResult\":{\"label\":%q}},\"testResult\":{\"status\":\"FAILED\",\"executionInfo\":{\"exitCode\":137}}}\n", label)
		}
		evidence := fmt.Sprintf(`{"id":{"started":{}},"started":{"command":"test"}}
%s{"id":{"testSummary":{"label":%q}},"testSummary":{"overallStatus":"FAILED"}}
{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"TESTS_FAILED","code":3}},"lastMessage":true}
`, execution, label)
		return run.ID * 100, "bazel-bep", h.bazelArtifact(h.identifiedBEP(run, evidence))
	}
	if run.Push == 1 && h.scenario.Failure != "" && h.scenario.Failure != "missing" {
		inputs := []string{"pkg/BUILD.bazel", "pkg/one.go"}
		if h.scenario.Failure == "two" {
			inputs = append(inputs, "pkg/two.go")
		}
		if h.scenario.Failure == "unrelated" || h.scenario.Failure == "incomplete" {
			inputs = []string{"pkg/BUILD.bazel", "pkg/unrelated.go"}
		}
		data, _ := json.Marshal(mergebot.FailedTargetsFile{Version: mergebot.FailedTargetsVersion, Complete: h.scenario.Failure != "incomplete", GlobalNames: []string{"MODULE.bazel"}, GlobalDirs: []string{}, Packages: []string{"pkg"}, Targets: []mergebot.FailedTarget{{Label: "//pkg:x_test", Status: "FAILED", Inputs: inputs, FailedInputKeys: []string{runtimeInputKey}}}})
		// The file is the failed leg's of the run's newest attempt, the one whose check failed last.
		return run.ID * 100, "bazel-failed-" + strconv.FormatInt(h.attemptJobID(run, runtimeFailedLeg, run.Attempt), 10), runtimeZip("failed-targets.json", data)
	}
	return 0, "", nil
}

func (h *mergeBotRuntime) identifiedBEP(run runtimeRun, evidence string) string {
	if h.scenario.Failure == "unstamped" {
		return evidence
	}
	options, _ := json.Marshal(map[string]any{"id": map[string]any{"optionsParsed": map[string]any{}}, "optionsParsed": map[string]any{"cmdLine": []string{
		"--repo_env=LEGION_BASE_SHA=" + run.Base, "--repo_env=LEGION_BASE_KIND=merged-range", "--repo_env=REGISTRY_MODE=merged-range",
		"--repo_env=REGISTRY_BASE_SHA=" + run.Base, "--repo_env=REGISTRY_HEAD_SHA=" + run.SHA,
	}}})
	metadata, _ := json.Marshal(map[string]any{"id": map[string]any{"buildMetadata": map[string]any{}}, "buildMetadata": map[string]any{"metadata": map[string]string{"COMMIT_SHA": run.SHA}}})
	started, rest, _ := strings.Cut(evidence, "\n")
	return started + "\n" + string(options) + "\n" + string(metadata) + "\n" + rest
}

func (h *mergeBotRuntime) stagingBase(head string) string {
	chain, err := h.bareGit("rev-list", "--first-parent", head, "--not", "refs/heads/main")
	commits := strings.Fields(chain)
	if err != nil || len(commits) == 0 {
		h.t.Errorf("find the comparison base of staging push %s: %v (%q)", head, err, chain)
		return ""
	}
	base, err := h.bareGit("rev-parse", "--verify", "--quiet", commits[len(commits)-1]+"^1")
	if err != nil {
		h.t.Errorf("read the parent of staged commit %s: %v", commits[len(commits)-1], err)
	}
	return base
}

func (h *mergeBotRuntime) startPushRuns() {
	out, err := h.bareGit("for-each-ref", "--format=%(refname:strip=2) %(objectname)", "refs/heads/")
	if err != nil {
		h.t.Errorf("list the origin's branches: %v", err)
		return
	}
	for line := range strings.SplitSeq(out, "\n") {
		branch, sha, ok := strings.Cut(line, " ")
		if !ok || !runtimeStagingBranch(branch) || h.pushed[branch] == sha {
			continue
		}
		h.pushed[branch] = sha
		h.pushRuns++
		run := runtimeRun{ID: int64(800 + h.pushRuns), SHA: sha, Branch: branch, Event: "push", Title: "merge bot staging", Status: "completed", Conclusion: "success", Attempt: 1}
		parts := strings.Split(branch, "/")
		run.Push, _ = strconv.Atoi(parts[len(parts)-1])
		if h.scenario.OneCIJob {
			run.Base = h.stagingBase(sha)
		}
		if (h.scenario.Failure != "" && run.Push == 1) || h.scenario.Cancel || h.scenario.FailFast {
			run.Conclusion = "failure"
		}
		if h.scenario.ReRun {
			run.Attempt = 2
		}
		if h.scenario.Scratch {
			// A run of the staging commit on another ref, which still runs: the bot does not take
			// it as its push's run. Its listed check at the commit still runs, so the push waits
			// for it past the start grace, and then has no result. (A run there whose listed checks
			// all passed passes the staging, spec R21.)
			run.Branch, run.Status, run.Conclusion = "scratch/x", "in_progress", ""
		}
		h.runs[run.ID] = run
	}
}

func (h *mergeBotRuntime) serveGitHub(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	if r.URL.Path == "/graphql" && bytes.Contains(body, []byte("mergeQueue")) {
		select {
		case <-h.ready:
		case <-r.Context().Done():
			return
		}
	}
	h.mu.Lock()
	status, answer := h.githubAnswer(w, r, body)
	h.mu.Unlock()
	record := runtimeHTTP{At: time.Now().UTC(), Method: r.Method, URL: r.URL.RequestURI(), Bearer: r.Header.Get("Authorization"), Body: string(body), Status: status}
	if utf8.Valid(answer) {
		record.Answer = string(answer)
	} else {
		record.AnswerBytes = answer
	}
	h.recorder.add(record)
	if status == 0 {
		githubtest.Unexpected(h.t, w, r)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/zip") {
		w.Header().Set("Location", h.githubURL+"/download/"+strings.Split(r.URL.Path, "/")[len(strings.Split(r.URL.Path, "/"))-2])
	}
	w.WriteHeader(status)
	_, _ = w.Write(answer)
}
func (h *mergeBotRuntime) githubAnswer(w http.ResponseWriter, r *http.Request, body []byte) (int, []byte) {
	encode := func(v any) (int, []byte) { b, _ := json.Marshal(v); return 200, b }
	path := r.URL.Path
	method := r.Method
	permissions := map[string]string{"checks": "write", "contents": "write", "actions": "write", "metadata": "read", "pull_requests": "write", "merge_queues": "read"}
	switch {
	case path == "/test-token" && method == http.MethodPost:
		return encode(map[string]any{"access_token": "runtime-google-token", "token_type": "Bearer", "expires_in": 3600})
	case path == "/app/installations" || path == "/app/hook/deliveries":
		return encode([]any{})
	case path == "/app":
		return encode(map[string]any{"id": mergewindow.MergeBotApp, "slug": "legion-implementer"})
	case path == runtimeRepoPath+"/installation" || path == "/app/installations/1":
		return encode(map[string]any{"id": 1, "permissions": permissions})
	case path == runtimeRepoPath:
		return encode(map[string]any{"id": runtimeRepoID, "full_name": runtimeRepo, "default_branch": "main", "archived": false})
	case path == "/app/installations/1/access_tokens":
		var grant struct {
			Permissions map[string]string `json:"permissions"`
		}
		_ = json.Unmarshal(body, &grant)
		token := "ghs_runtime_app"
		if grant.Permissions["contents"] == "write" {
			token = "ghs_runtime_push"
		}
		b, _ := json.Marshal(map[string]any{"token": token, "expires_at": time.Now().UTC().Add(time.Hour), "permissions": grant.Permissions, "repositories": []any{map[string]any{"id": runtimeRepoID, "full_name": runtimeRepo}}})
		return 201, b
	case path == "/graphql":
		return h.graphQL(body)
	case path == runtimeRepoPath+"/rules/branches/main":
		return encode([]any{map[string]any{"type": "required_status_checks", "parameters": map[string]any{"required_status_checks": []any{
			map[string]any{"context": "ci-ok", "integration_id": 15368}, map[string]any{"context": "pr-title", "integration_id": 15368},
			map[string]any{"context": "merge-bot", "integration_id": mergewindow.MergeBotApp}}}}})
	case method == http.MethodGet && strings.HasPrefix(path, runtimeRepoPath+"/git/ref/heads/"):
		branch := strings.TrimPrefix(path, runtimeRepoPath+"/git/ref/heads/")
		sha, err := h.bareGit("rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
		if err != nil {
			return http.StatusNotFound, []byte(`{"message":"Not Found"}`)
		}
		return encode(map[string]any{"ref": "refs/heads/" + branch, "object": map[string]any{"type": "commit", "sha": sha}})
	case method == http.MethodGet && strings.HasPrefix(path, runtimeRepoPath+"/compare/"):
		from, head, _ := strings.Cut(strings.TrimPrefix(path, runtimeRepoPath+"/compare/"), "...")
		if from == "main" {
			from = "refs/heads/main"
		}
		base, baseErr := h.bareGit("rev-parse", "--verify", "--quiet", from+"^{commit}")
		shared, err := h.bareGit("merge-base", "--", from, head)
		if baseErr != nil || err != nil {
			return http.StatusNotFound, []byte(`{"message":"cannot compare commits"}`)
		}
		comparison := "diverged"
		switch {
		case base == head:
			comparison = "identical"
		case shared == head:
			comparison = "behind"
		case shared == base:
			comparison = "ahead"
		}
		return encode(map[string]any{"status": comparison, "merge_base_commit": map[string]string{"sha": shared}})
	case strings.HasPrefix(path, runtimeRepoPath+"/git/commits/"):
		sha := strings.TrimPrefix(path, runtimeRepoPath+"/git/commits/")
		tree, err := h.bareGit("rev-parse", "--verify", "--quiet", sha+"^{tree}")
		if err != nil {
			return 404, []byte(`{}`)
		}
		line, err := h.bareGit("show", "-s", "--format=%P", sha)
		if err != nil {
			return 404, []byte(`{}`)
		}
		parents := []any{}
		for _, parent := range strings.Fields(line) {
			parents = append(parents, map[string]any{"sha": parent})
		}
		message, err := h.bareGit("show", "-s", "--format=%B", sha)
		if err != nil {
			return 404, []byte(`{}`)
		}
		return encode(map[string]any{"sha": sha, "tree": map[string]any{"sha": tree}, "parents": parents, "message": message})
	case method == "POST" && path == runtimeRepoPath+"/check-runs":
		var check runtimeCheck
		_ = json.Unmarshal(body, &check)
		if check.Status == "" && check.Conclusion != "" {
			check.Status = "completed"
		} else if check.Status == "" {
			check.Status = "queued"
		}
		h.nextCheck++
		check.ID = h.nextCheck
		check.App.ID = 1
		if token, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); bearer && h.broker != nil && h.broker.TokenProfile(token) != "" {
			check.App.ID = brokertokens.WriterAppID
		}
		h.checks = append(h.checks, check)
		b, _ := json.Marshal(check)
		return 201, b
	case method == "GET" && strings.HasPrefix(path, runtimeRepoPath+"/check-runs/") && strings.HasSuffix(path, "/annotations"):
		return encode([]any{})
	case method == "PATCH" && strings.HasPrefix(path, runtimeRepoPath+"/check-runs/"):
		id, _ := strconv.ParseInt(path[strings.LastIndex(path, "/")+1:], 10, 64)
		var patch runtimeCheck
		_ = json.Unmarshal(body, &patch)
		for i := range h.checks {
			if h.checks[i].ID == id {
				h.checks[i].Status = patch.Status
				h.checks[i].Conclusion = patch.Conclusion
				return encode(h.checks[i])
			}
		}
		return 404, []byte(`{}`)
	case strings.HasPrefix(path, runtimeRepoPath+"/commits/") && strings.HasSuffix(path, "/check-runs"):
		sha := strings.TrimSuffix(strings.TrimPrefix(path, runtimeRepoPath+"/commits/"), "/check-runs")
		h.startPushRuns()
		checks := []runtimeCheck{}
		for _, c := range append(slices.Clone(h.checks), h.actionsChecksAt(sha)...) {
			if c.Head == sha && (r.URL.Query().Get("check_name") == "" || r.URL.Query().Get("check_name") == c.Name) {
				checks = append(checks, c)
			}
		}
		return encode(map[string]any{"total_count": len(checks), "check_runs": checks})
	case method == http.MethodGet && strings.HasPrefix(path, runtimeRepoPath+"/commits/") && strings.HasSuffix(path, "/status"):
		// The runtime's CI posts no commit status: the combined status holds none.
		sha := strings.TrimSuffix(strings.TrimPrefix(path, runtimeRepoPath+"/commits/"), "/status")
		return encode(map[string]any{"sha": sha, "state": "pending", "total_count": 0, "statuses": []any{}})
	case method == http.MethodGet && strings.HasPrefix(path, runtimeRepoPath+"/commits/") && strings.HasSuffix(path, "/pulls"):
		sha := strings.TrimSuffix(strings.TrimPrefix(path, runtimeRepoPath+"/commits/"), "/pulls")
		pulls := []json.RawMessage{}
		for _, p := range h.pulls[:min(h.visible, len(h.pulls))] {
			if sha != p.Head && sha != p.MergeCommit {
				continue
			}
			request := r.Clone(r.Context())
			request.URL.Path = fmt.Sprintf("%s/pulls/%d", runtimeRepoPath, p.Number)
			status, pull := h.githubAnswer(w, request, nil)
			if status != http.StatusOK {
				return status, pull
			}
			pulls = append(pulls, pull)
		}
		return encode(pulls)
	case method == http.MethodGet && strings.HasPrefix(path, runtimeRepoPath+"/commits/"):
		sha := strings.TrimPrefix(path, runtimeRepoPath+"/commits/")
		if fullCommit.MatchString(sha) {
			message, err := h.bareGit("show", "-s", "--format=%B", sha)
			if err != nil {
				return http.StatusNotFound, []byte(`{"message":"Not Found"}`)
			}
			return encode(map[string]any{"sha": sha, "commit": map[string]any{"message": message}})
		}
	case path == runtimeRepoPath+"/actions/workflows/ci.yaml/runs":
		h.startPushRuns()
		runs := []any{}
		for _, id := range sortedRuntimeRunIDs(h.runs) {
			run := h.runs[id]
			if (r.URL.Query().Get("head_sha") == "" || run.SHA == r.URL.Query().Get("head_sha")) && (r.URL.Query().Get("event") == "" || run.Event == r.URL.Query().Get("event")) {
				runs = append(runs, h.runJSON(run, false))
			}
		}
		return encode(map[string]any{"total_count": len(runs), "workflow_runs": runs})
	case strings.HasPrefix(path, runtimeRepoPath+"/actions/artifacts/") && strings.HasSuffix(path, "/zip"):
		return 302, nil
	case strings.HasPrefix(path, "/download/"):
		id, _ := strconv.ParseInt(strings.TrimPrefix(path, "/download/"), 10, 64)
		for _, run := range h.runs {
			aid, _, b := h.artifact(run)
			if aid == id {
				h.stagingArtifactRead = h.stagingArtifactRead || run.Event == "push"
				return 200, b
			}
		}
		return 404, []byte(`{}`)
	case path == runtimeRepoPath+"/actions/runs":
		// Every Actions run at a commit, of any workflow and event (ActionsRunsOfChecks,
		// ActionsSuiteBranches).
		h.startPushRuns()
		runs := []any{}
		for _, id := range sortedRuntimeRunIDs(h.runs) {
			if run := h.runs[id]; r.URL.Query().Get("head_sha") == "" || run.SHA == r.URL.Query().Get("head_sha") {
				runs = append(runs, h.runJSON(run, false))
			}
		}
		return encode(map[string]any{"total_count": len(runs), "workflow_runs": runs})
	case strings.HasPrefix(path, runtimeRepoPath+"/actions/runs/"):
		parts := strings.Split(strings.TrimPrefix(path, runtimeRepoPath+"/actions/runs/"), "/")
		id, _ := strconv.ParseInt(parts[0], 10, 64)
		run, ok := h.runs[id]
		if !ok {
			return 404, []byte(`{}`)
		}
		if method == http.MethodPost && len(parts) == 2 && parts[1] == "rerun-failed-jobs" {
			// GitHub starts the run's next attempt with its failed jobs (spec R5); that attempt
			// passes unless the scenario fails it again (RedAgain).
			run.Attempt++
			h.runs[id] = run
			return http.StatusCreated, []byte(`{}`)
		}
		if method == http.MethodGet && len(parts) == 1 && h.scenario.AdvanceUnasked && run.Attempt == 1 && h.rerunJournaled(r.Context(), id) {
			// Someone else reran the run after the bot journaled its rerun and before the bot
			// asked: GitHub already holds the next attempt, which the bot reads without asking.
			run.Attempt++
			h.runs[id] = run
		}
		if parts[len(parts)-1] == "jobs" {
			attempt := run.Attempt
			if len(parts) > 2 && parts[1] == "attempts" {
				if asked, err := strconv.Atoi(parts[2]); err == nil {
					attempt = asked
				}
			}
			jobs := h.jobs(run, attempt)
			return encode(map[string]any{"total_count": len(jobs), "jobs": jobs})
		}
		if parts[len(parts)-1] == "artifacts" {
			id, name, b := h.artifact(run)
			artifacts := []any{}
			if id != 0 {
				artifacts = append(artifacts, h.artifactJSON(id, name, b, run.ID))
			}
			return encode(map[string]any{"total_count": len(artifacts), "artifacts": artifacts})
		}
		return encode(h.runJSON(run, len(parts) > 2 && parts[1] == "attempts" && parts[2] == "1"))
	case strings.HasPrefix(path, runtimeRepoPath+"/pulls/"):
		parts := strings.Split(strings.TrimPrefix(path, runtimeRepoPath+"/pulls/"), "/")
		switch number, _ := strconv.Atoi(parts[0]); {
		case len(parts) == 2 && parts[1] == "merge" && method == http.MethodPut:
			return h.mergePull(number, body)
		case len(parts) == 2 && parts[1] == "merge-async" && method == http.MethodPut:
			return h.mergeStack(number, body)
		case len(parts) == 3 && parts[1] == "merge-async" && method == http.MethodGet:
			return h.stackMergeStatus(number, parts[2])
		}
		if len(parts) > 1 && (len(parts) != 2 || (parts[1] != "files" && parts[1] != "commits")) {
			h.t.Logf("unmodeled runtime GitHub pull subpath: %s %s", method, r.URL.RequestURI())
			return http.StatusNotFound, []byte("unmodeled runtime GitHub pull subpath: " + r.URL.RequestURI())
		}
		number, _ := strconv.Atoi(parts[0])
		for _, p := range h.pulls {
			if p.Number != number {
				continue
			}
			if len(parts) == 2 && parts[1] == "commits" && method == http.MethodGet {
				perPage, page := 30, 1
				var err error
				if raw := r.URL.Query().Get("per_page"); raw != "" {
					perPage, err = strconv.Atoi(raw)
					if err != nil || perPage < 1 || perPage > 100 {
						return http.StatusBadRequest, []byte("invalid per_page: " + r.URL.RequestURI())
					}
				}
				if raw := r.URL.Query().Get("page"); raw != "" {
					page, err = strconv.Atoi(raw)
					if err != nil || page < 1 {
						return http.StatusBadRequest, []byte("invalid page: " + r.URL.RequestURI())
					}
				}
				command := exec.CommandContext(r.Context(), "git", "--git-dir="+h.bare, "log", "--reverse", "--format=%H%x00%B%x00", h.base+".."+p.Head)
				command.Env = h.origin.Environment()
				output, err := command.Output()
				if err != nil {
					h.t.Errorf("read fixture commits for pull %d: %v", number, err)
					return http.StatusInternalServerError, []byte("cannot read fixture commits")
				}
				fields := strings.Split(string(output), "\x00")
				commits := make([]any, 0, len(fields)/2)
				for i := 0; i+1 < len(fields); i += 2 {
					commits = append(commits, map[string]any{"sha": strings.TrimSpace(fields[i]), "commit": map[string]any{"message": fields[i+1]}})
				}
				start := len(commits)
				if page-1 <= len(commits)/perPage {
					start = (page - 1) * perPage
				}
				end := min(start+perPage, len(commits))
				if end < len(commits) {
					next := *r.URL
					query := next.Query()
					query.Set("page", strconv.Itoa(page+1))
					next.RawQuery = query.Encode()
					w.Header().Set("Link", fmt.Sprintf("<%s>; rel=\"next\"", githubtest.URL(r, next.RequestURI())))
				}
				return encode(commits[start:end])
			}
			if len(parts) == 2 && parts[1] == "files" && method == http.MethodGet {
				files := []any{}
				for _, f := range p.Files {
					files = append(files, map[string]any{"filename": f, "status": "modified"})
				}
				return encode(files)
			}
			if len(parts) != 1 {
				h.t.Logf("unmodeled runtime GitHub pull subpath: %s %s", method, r.URL.RequestURI())
				return http.StatusNotFound, []byte("unmodeled runtime GitHub pull subpath: " + r.URL.RequestURI())
			}
			head := p.Head
			// The stale scenario moves every head after the staging was built, and no earlier: the bot's
			// cause read follows its read of the failed staging run's artifact. A moved head served to the
			// window's own reads before its first complete judgement gives every pull request the same
			// unknown head, no pull request is ready, and no staging starts.
			if h.scenario.Failure == "stale" && h.stagingArtifactRead {
				head = strings.Repeat("f", 40)
			}
			state, mergeCommit, mergedAt := "open", any(nil), any(nil)
			if p.Merged {
				state, mergeCommit, mergedAt = "closed", p.MergeCommit, p.MergedAt
			}
			return encode(map[string]any{"id": number, "number": number, "title": h.pullTitle(number), "body": h.pullBody(number), "updated_at": h.day, "state": state, "merged": p.Merged, "merge_commit_sha": mergeCommit, "merged_at": mergedAt, "user": map[string]any{"login": "octocat"}, "changed_files": len(p.Files), "head": map[string]any{"sha": head, "ref": h.headRef(number), "repo": map[string]any{"id": runtimeRepoID, "full_name": runtimeRepo}}, "base": map[string]any{"ref": p.BaseRef, "sha": h.pullBaseSHA(p), "repo": map[string]any{"id": runtimeRepoID, "full_name": runtimeRepo, "archived": false}}})
		}
	}
	return 0, nil
}
func sortedRuntimeRunIDs(runs map[int64]runtimeRun) []int64 {
	ids := make([]int64, 0, len(runs))
	for id := range runs {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}
func (h *mergeBotRuntime) artifactJSON(id int64, name string, b []byte, run int64) map[string]any {
	return map[string]any{"id": id, "name": name, "created_at": h.day.Add(90 * time.Minute), "size_in_bytes": len(b), "digest": fmt.Sprintf("sha256:%x", sha256.Sum256(b)), "workflow_run": map[string]any{"id": run}}
}
func (h *mergeBotRuntime) graphQL(body []byte) (int, []byte) {
	var request struct {
		Query     string
		Variables map[string]any
	}
	_ = json.Unmarshal(body, &request)
	data := map[string]any{"rateLimit": map[string]any{"cost": 1}}
	repository := map[string]any{"nameWithOwner": runtimeRepo}
	data["repository"] = repository
	page := map[string]any{"hasNextPage": false, "endCursor": nil}
	pull := func(p runtimePull) any {
		review := map[string]any{"databaseId": 700 + p.Number, "state": "APPROVED", "submittedAt": h.day.Add(-time.Hour), "author": map[string]any{"login": "alice"}, "commit": map[string]any{"oid": p.Head}, "authorCanPushToRepository": true}
		var stack any
		if h.scenario.Stacked && (p.Number == 1 || p.Number == 2) {
			stack = map[string]any{"number": 1, "baseRefName": "main"}
		}
		state := "OPEN"
		if p.Merged {
			state = "MERGED"
		}
		runs := []any{}
		for _, c := range h.checks {
			if c.Head == p.Head && c.App.ID == mergewindow.MergeBotApp {
				runs = append(runs, map[string]any{"databaseId": c.ID, "name": c.Name, "conclusion": strings.ToUpper(c.Conclusion)})
			}
		}
		suite := map[string]any{"app": map[string]any{"databaseId": mergewindow.MergeBotApp}, "commit": map[string]any{"oid": p.Head}, "checkRuns": map[string]any{"pageInfo": page, "nodes": runs}}
		commits := map[string]any{"nodes": []any{map[string]any{"commit": map[string]any{"oid": p.Head, "checkSuites": map[string]any{"pageInfo": page, "nodes": []any{suite}}}}}}
		out := map[string]any{"id": fmt.Sprintf("PR_%d", p.Number), "number": p.Number, "state": state, "merged": p.Merged, "updatedAt": h.day, "headRefOid": p.Head, "headRefName": h.headRef(p.Number), "baseRefName": p.BaseRef, "isCrossRepository": false, "isDraft": false, "isInMergeQueue": false, "mergeable": "MERGEABLE", "stack": stack, "reviewDecision": "APPROVED", "latestOpinionatedReviews": map[string]any{"pageInfo": page, "nodes": []any{review}}, "reviews": map[string]any{"pageInfo": page, "nodes": []any{review}}, "labels": map[string]any{"nodes": []any{}}, "commits": commits}
		if base := h.pullBaseSHA(p); base != "" {
			out["baseRef"] = map[string]any{"target": map[string]string{"oid": base}}
			testMerge := fmt.Sprintf("%x", sha256.Sum256([]byte(base+p.Head)))[:40]
			out["potentialMergeCommit"] = map[string]any{"oid": testMerge, "parents": map[string]any{
				"nodes": []map[string]string{{"oid": base}, {"oid": p.Head}}}, "readinessMerge": nil}
			if strings.Contains(request.Query, "statusCheckRollup") {
				contexts := []any{}
				for _, at := range h.pulls {
					if at.Head != p.Head {
						continue
					}
					for i, name := range []string{"ci-ok", "pr-title"} {
						contexts = append(contexts, map[string]any{"__typename": "CheckRun", "name": name,
							"databaseId": at.Number*10 + i, "status": "COMPLETED", "conclusion": "SUCCESS",
							"checkSuite": map[string]any{"app": map[string]any{"databaseId": runtimeActionsApp}}})
					}
				}
				out["readinessHead"] = map[string]any{"commit": map[string]string{"oid": p.Head},
					"contexts": map[string]any{"pageInfo": page, "totalCount": len(contexts), "nodes": contexts}}
			}
		}
		return out
	}
	switch {
	case strings.Contains(request.Query, "mergeQueue"):
		head, err := h.bareGit("rev-parse", "refs/heads/main")
		if err != nil {
			head = h.base
		}
		repository["defaultBranchRef"] = map[string]any{"name": "main", "target": map[string]any{"oid": head}}
		repository["mergeQueue"] = map[string]any{"entries": map[string]any{"pageInfo": page, "nodes": []any{}}}
	case strings.Contains(request.Query, "pullRequests(states:OPEN"):
		nodes := []any{}
		for _, p := range h.pulls[:h.visible] {
			if !p.Merged {
				nodes = append(nodes, pull(p))
			}
		}
		repository["pullRequests"] = map[string]any{"totalCount": len(nodes), "pageInfo": page, "nodes": nodes}
	case strings.Contains(request.Query, "pullRequest("):
		for key, value := range request.Variables {
			number, ok := value.(float64)
			if !ok {
				continue
			}
			alias := "p" + strings.TrimPrefix(key, "n")
			for _, p := range h.pulls {
				if p.Number == int(number) {
					repository[alias] = pull(p)
					repository["pullRequest"] = pull(p)
				}
			}
		}
	default:
		return 0, nil
	}
	b, _ := json.Marshal(map[string]any{"data": data})
	return 200, b
}

func (h *mergeBotRuntime) pullBaseSHA(p runtimePull) string {
	if p.BaseRef == "main" {
		sha, _ := h.bareGit("rev-parse", "refs/heads/main")
		return sha
	}
	for _, lower := range h.pulls {
		if p.BaseRef == h.headRef(lower.Number) {
			return lower.Head
		}
	}
	return ""
}

func (h *mergeBotRuntime) bareGit(args ...string) (string, error) {
	if h.bare == "" {
		return "", errors.New("the stand-in has no origin")
	}
	command := exec.Command("git", append([]string{"--git-dir=" + h.bare, "-c", "user.name=Runtime", "-c", "user.email=runtime@example.com"}, args...)...)
	command.Env = h.origin.Environment()
	out, err := command.Output()
	return strings.TrimSpace(string(out)), err
}

func githubMessage(status int, message string) (int, []byte) {
	b, _ := json.Marshal(map[string]string{"message": message})
	return status, b
}

func (h *mergeBotRuntime) pullIndex(number int) int {
	return slices.IndexFunc(h.pulls[:min(h.visible, len(h.pulls))], func(p runtimePull) bool { return p.Number == number })
}

func (h *mergeBotRuntime) mergePull(number int, body []byte) (int, []byte) {
	var request struct {
		MergeMethod   string `json:"merge_method"`
		SHA           string `json:"sha"`
		CommitMessage string `json:"commit_message"`
	}
	if err := json.Unmarshal(body, &request); err != nil {
		return githubMessage(http.StatusBadRequest, "Problems parsing JSON")
	}
	i := h.pullIndex(number)
	switch {
	case i < 0:
		return githubMessage(http.StatusNotFound, "Not Found")
	case request.MergeMethod != "squash":
		return githubMessage(http.StatusMethodNotAllowed, "Merge commits are not allowed on this repository.")
	case h.pulls[i].BaseRef != "main":
		return githubMessage(http.StatusMethodNotAllowed, "the stand-in merges into main alone: a stacked layer lands through its stack's merge-async")
	}
	if status, message := h.mergeRefusal(h.pulls[i], request.SHA); status != 0 {
		return githubMessage(status, message)
	}
	commit, status, message := h.squash(i, request.CommitMessage)
	if status != 0 {
		return githubMessage(status, message)
	}
	b, _ := json.Marshal(map[string]any{"sha": commit, "merged": true, "message": "Pull Request successfully merged"})
	return http.StatusOK, b
}

func (h *mergeBotRuntime) mergeRefusal(p runtimePull, sha string) (int, string) {
	switch {
	case p.Merged:
		return http.StatusMethodNotAllowed, "Pull Request is not mergeable"
	case sha != p.Head:
		return http.StatusConflict, "Head branch was modified. Review and try the merge again."
	case h.botCheck(p.Head) != "success":
		return http.StatusMethodNotAllowed, "Repository rule violations found\n\nRequired status check \"merge-bot\" is expected."
	}
	return 0, ""
}

func (h *mergeBotRuntime) botCheck(head string) string {
	app, _ := h.writerApp()
	conclusion := ""
	for _, c := range h.checks {
		if c.Name == "merge-bot" && c.Head == head && c.App.ID == app {
			conclusion = c.Conclusion
			if c.Status != "completed" {
				conclusion = ""
			}
		}
	}
	return conclusion
}

func (h *mergeBotRuntime) squash(i int, message string) (string, int, string) {
	p := h.pulls[i]
	main, err := h.bareGit("rev-parse", "refs/heads/main")
	if err != nil {
		return "", http.StatusInternalServerError, "read main: " + err.Error()
	}
	tree, err := h.bareGit("merge-tree", "--write-tree", main, p.Head)
	if err != nil {
		return "", http.StatusMethodNotAllowed, "Pull Request is not mergeable"
	}
	args := []string{"commit-tree", tree, "-p", main, "-m", fmt.Sprintf("ACME-%d: Runtime member (#%d)", p.Number, p.Number)}
	if message != "" {
		args = append(args, "-m", "GitHub adds this explanation.\n"+message+"\nSigned-off-by: Fixture Person <person@example.invalid>")
	}
	commit, err := h.bareGit(args...)
	if err != nil {
		return "", http.StatusInternalServerError, "write the squash commit: " + err.Error()
	}
	if _, err := h.bareGit("update-ref", "refs/heads/main", commit, main); err != nil {
		return "", http.StatusInternalServerError, "move main: " + err.Error()
	}
	h.pulls[i].Merged, h.pulls[i].MergeCommit, h.pulls[i].MergedAt = true, commit, time.Now().UTC().Truncate(time.Second)
	repo := map[string]any{"full_name": runtimeRepo, "name": runtimeName, "owner": map[string]any{"login": runtimeOwner}}
	h.publish("pull_request", map[string]any{"action": "closed", "number": p.Number, "repository": repo,
		"pull_request": map[string]any{"number": p.Number, "state": "closed", "merged": true,
			"merge_commit_sha": commit, "merged_at": h.pulls[i].MergedAt, "html_url": fmt.Sprintf("https://github.com/%s/pull/%d", runtimeRepo, p.Number),
			"head": map[string]any{"sha": p.Head, "ref": h.headRef(p.Number), "repo": repo},
			"base": map[string]any{"sha": h.pullBaseSHA(p), "ref": p.BaseRef, "repo": repo},
		}})
	h.publish("push", map[string]any{
		"ref": "refs/heads/main", "before": main, "after": commit,
		"repository": repo,
	})
	return commit, 0, ""
}

func (h *mergeBotRuntime) stackLayers(top int) []int {
	i := h.pullIndex(top)
	if i < 0 {
		return nil
	}
	layers := []int{i}
	for base := h.pulls[i].BaseRef; base != "main"; base = h.pulls[i].BaseRef {
		i = slices.IndexFunc(h.pulls[:min(h.visible, len(h.pulls))], func(p runtimePull) bool { return h.headRef(p.Number) == base })
		if i < 0 || slices.Contains(layers, i) {
			return nil
		}
		layers = append([]int{i}, layers...)
	}
	return layers
}

func (h *mergeBotRuntime) mergeStack(top int, body []byte) (int, []byte) {
	var request struct {
		MergeMethod   string  `json:"merge_method"`
		SHA           string  `json:"sha"`
		MergeAction   *string `json:"merge_action"`
		CommitMessage string  `json:"commit_message"`
	}
	if err := json.Unmarshal(body, &request); err != nil {
		return githubMessage(http.StatusBadRequest, "Problems parsing JSON")
	}
	layers := h.stackLayers(top)
	switch {
	case layers == nil:
		return githubMessage(http.StatusNotFound, "Not Found")
	case request.MergeAction != nil:
		return githubMessage(http.StatusUnprocessableEntity, "Enqueuer is not authorized to merge")
	case request.MergeMethod != "squash":
		return githubMessage(http.StatusMethodNotAllowed, "Merge commits are not allowed on this repository.")
	}
	numbers := make([]int, len(layers))
	for k, i := range layers {
		numbers[k] = h.pulls[i].Number
		sha := h.pulls[i].Head
		if numbers[k] == top {
			sha = request.SHA
		}
		if status, message := h.mergeRefusal(h.pulls[i], sha); status != 0 {
			return githubMessage(status, fmt.Sprintf("#%d: %s", numbers[k], message))
		}
	}
	id := fmt.Sprintf("0b3d5f7e-0000-4000-8000-%012d", len(h.stackMerges)+1)
	h.stackMerges = append(h.stackMerges, runtimeStackMerge{ID: id, Top: top, Head: request.SHA, Layers: numbers, Status: "pending", CommitMessage: request.CommitMessage})
	b, _ := json.Marshal(map[string]any{"uuid": id})
	return http.StatusAccepted, b
}

func (h *mergeBotRuntime) stackMergeStatus(top int, id string) (int, []byte) {
	k := slices.IndexFunc(h.stackMerges, func(m runtimeStackMerge) bool { return m.ID == id && m.Top == top })
	if k < 0 {
		return githubMessage(http.StatusNotFound, "Not Found")
	}
	m := &h.stackMerges[k]
	m.Reads++
	if m.Reads == 1 {
		m.Status = "merged"
		for _, number := range m.Layers {
			i := h.pullIndex(number)
			sha := h.pulls[i].Head
			if number == m.Top {
				sha = m.Head
			}
			status, message := h.mergeRefusal(h.pulls[i], sha)
			if status == 0 {
				_, status, message = h.squash(i, m.CommitMessage)
			}
			if status != 0 {
				m.Status, m.Message = "failed", fmt.Sprintf("#%d: %s", number, message)
				break
			}
		}
		b, _ := json.Marshal(map[string]any{"status": "pending", "details": map[string]any{}})
		return http.StatusOK, b
	}
	details := map[string]any{"message": m.Message}
	if m.Status == "merged" {
		details["sha"] = h.pulls[h.pullIndex(m.Top)].MergeCommit
	}
	b, _ := json.Marshal(map[string]any{"status": m.Status, "details": details})
	return http.StatusOK, b
}
