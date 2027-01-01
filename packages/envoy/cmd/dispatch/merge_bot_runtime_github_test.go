//go:build testhooks

package main

import (
	"bytes"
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
	if attempt > 1 && h.scenario.Failure != "" {
		conclusion = "success"
	}
	path := ".github/workflows/ci.yaml"
	_, writer := h.writerApp()
	bot := map[string]any{"login": writer + "[bot]", "id": 343353655, "type": "Bot"}
	answer := map[string]any{"id": run.ID, "run_attempt": attempt, "head_sha": run.SHA, "head_branch": run.Branch, "event": run.Event, "display_title": run.Title, "path": path, "status": run.Status, "conclusion": conclusion, "run_started_at": started, "created_at": started, "updated_at": started.Add(time.Minute), "head_repository": map[string]any{"full_name": runtimeRepo}, "html_url": fmt.Sprintf("https://github.com/%s/actions/runs/%d", runtimeRepo, run.ID), "actor": bot, "triggering_actor": bot}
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
		if run.Push > 0 {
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
		id := h.jobID(run, name)
		job := map[string]any{"id": id, "name": name, "head_sha": run.SHA, "run_attempt": attempt, "check_run_url": fmt.Sprintf("%s/repos/%s/check-runs/%d", h.githubURL, runtimeRepo, id), "status": "completed", "conclusion": conclusion, "completed_at": h.day.Add(3 * time.Hour), "steps": []any{map[string]any{"name": step, "status": "completed", "conclusion": conclusion}}}
		jobs = append(jobs, job)
	}
	return jobs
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
		return run.ID * 100, "bazel-failed-" + strconv.FormatInt(h.jobID(run, runtimeFailedLeg), 10), runtimeZip("failed-targets.json", data)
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
			run.Branch = "scratch/x"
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
	next := func() (int, []byte) {
		if h.live != nil {
			return h.live.answer(h, w, r, body)
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.githubAnswer(w, r, body)
	}
	var status int
	var answer []byte
	if h.scenario.GitHub != nil {
		status, answer = h.scenario.GitHub(h, r, body, next)
	} else {
		status, answer = next()
	}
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
	if h.live == nil && strings.HasSuffix(r.URL.Path, "/zip") {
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
		if token, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); bearer && (h.broker != nil && h.broker.TokenProfile(token) != "" || h.live.dryWriter(token)) {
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
		checks := []runtimeCheck{}
		for _, c := range h.checks {
			if c.Head == sha && (r.URL.Query().Get("check_name") == "" || r.URL.Query().Get("check_name") == c.Name) {
				checks = append(checks, c)
			}
		}
		return encode(map[string]any{"total_count": len(checks), "check_runs": checks})
	case path == runtimeCIResultsListing("ci-results.yaml") || path == runtimeCIResultsListing("ci-results-push.yaml"):
		return encode(map[string]any{"total_count": 0, "workflow_runs": []any{}})
	case path == runtimeCIResultsWorkflow("ci-results.yaml") || path == runtimeCIResultsWorkflow("ci-results-push.yaml"):
		return encode(map[string]any{"state": "active"})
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
				return 200, b
			}
		}
		return 404, []byte(`{}`)
	case strings.HasPrefix(path, runtimeRepoPath+"/actions/runs/"):
		parts := strings.Split(strings.TrimPrefix(path, runtimeRepoPath+"/actions/runs/"), "/")
		id, _ := strconv.ParseInt(parts[0], 10, 64)
		run, ok := h.runs[id]
		if !ok {
			return 404, []byte(`{}`)
		}
		if parts[len(parts)-1] == "jobs" {
			attempt := run.Attempt
			if len(parts) > 2 && parts[1] == "attempts" {
				if asked, err := strconv.Atoi(parts[2]); err == nil {
					attempt = asked
				}
			}
			jobs := h.jobs(run, attempt)
			if len(parts) > 2 && parts[1] == "attempts" && parts[2] != "1" && h.scenario.Failure != "" {
				for _, job := range jobs {
					item := job.(map[string]any)
					item["status"], item["conclusion"] = "completed", "success"
					for _, step := range item["steps"].([]any) {
						step.(map[string]any)["conclusion"] = "success"
					}
				}
			}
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
				command := exec.CommandContext(r.Context(), "git", "--git-dir="+h.storage(), "log", "--reverse", "--format=%H%x00%B%x00", h.base+".."+p.Head)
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
			if h.scenario.Failure == "stale" {
				head = strings.Repeat("f", 40)
			}
			state, mergeCommit, mergedAt, base := "open", any(nil), any(nil), h.testMerge(number).recorded
			if p.Merged {
				state, mergeCommit, mergedAt, base = "closed", p.MergeCommit, p.MergedAt, h.pullBaseSHA(p)
			}
			return encode(map[string]any{"id": number, "number": number, "title": h.pullTitle(number), "body": h.pullBody(number), "updated_at": h.day, "state": state, "merged": p.Merged, "merge_commit_sha": mergeCommit, "merged_at": mergedAt, "user": map[string]any{"login": "octocat"}, "changed_files": len(p.Files), "head": map[string]any{"sha": head, "ref": h.headRef(number), "repo": map[string]any{"id": runtimeRepoID, "full_name": runtimeRepo}}, "base": map[string]any{"ref": p.BaseRef, "sha": base, "repo": map[string]any{"id": runtimeRepoID, "full_name": runtimeRepo, "archived": false}}})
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
			shown := h.testMerge(p.Number)
			out["baseRef"] = map[string]any{"target": map[string]string{"oid": base}}
			out["baseRefOid"] = shown.recorded
			testMerge := fmt.Sprintf("%x", sha256.Sum256([]byte(shown.base+p.Head)))[:40]
			out["potentialMergeCommit"] = map[string]any{"oid": testMerge, "parents": map[string]any{
				"nodes": []map[string]string{{"oid": shown.base}, {"oid": p.Head}}}, "readinessMerge": nil}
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

// runtimeTestMergeAge is how old GitHub lets a test merge commit get before it makes a new one.
const runtimeTestMergeAge = 12 * time.Hour

type runtimeTestMerge struct {
	recorded string // baseRefOid and the REST base.sha
	base     string // the first parent of potentialMergeCommit
}

// testMerge answers the bases the stand-in GitHub shows for the open pull request number. Since
// 2026-02-19 GitHub makes a new test merge commit only when the head changes, when the merge base
// of the head and the base branch changes, or when the test merge commit is older than 12 hours
// (https://blog.github.com/changelog/2026-02-19-changes-to-test-merge-commit-generation-for-pull-requests/).
// A squash merge of another pull request moves main but keeps the merge base, so the test merge
// commit stays on the old main. Live run 20270101T061747Z-7961306c2fcb-e838 showed this: for ten
// minutes after #109 merged, #110 showed MERGEABLE with a test merge commit whose first parent,
// like baseRefOid and the REST base.sha, was the old main. The recorded base changes only with
// the head: a test merge commit made again by age keeps it (#11 of the same repository). A layer of
// a stack shows its lower layer's head, as before. Callers hold h.mu.
func (h *mergeBotRuntime) testMerge(number int) runtimeTestMerge {
	i := slices.IndexFunc(h.pulls, func(p runtimePull) bool { return p.Number == number })
	if i < 0 {
		return runtimeTestMerge{}
	}
	p := &h.pulls[i]
	current := h.pullBaseSHA(*p)
	if *mergeBotRuntimeFreshTestMerges || p.Merged || p.BaseRef != "main" || current == "" {
		return runtimeTestMerge{recorded: current, base: current}
	}
	now := time.Now()
	switch {
	case p.TestMergeHead != p.Head:
		p.RecordedBase, p.TestMergeBase, p.TestMergeHead, p.TestMergeAt = current, current, p.Head, now
	case now.Sub(p.TestMergeAt) >= runtimeTestMergeAge || !h.sameMergeBase(p.TestMergeBase, current, p.Head):
		p.TestMergeBase, p.TestMergeAt = current, now
	}
	return runtimeTestMerge{recorded: p.RecordedBase, base: p.TestMergeBase}
}

// sameMergeBase is whether head has one merge base with a and with b. A failed read answers
// false, so GitHub makes a new test merge commit, as the stand-in did before testMerge.
func (h *mergeBotRuntime) sameMergeBase(a, b, head string) bool {
	if a == b {
		return true
	}
	x, errA := h.bareGit("merge-base", a, head)
	y, errB := h.bareGit("merge-base", b, head)
	return errA == nil && errB == nil && x == y
}

// storage is the repository the stand-in's answers read: served in the live mode's dry run, where
// the stand-in is GitHub and bare is the harness's mirror; bare otherwise.
func (h *mergeBotRuntime) storage() string {
	if h.served != "" {
		return h.served
	}
	return h.bare
}

func (h *mergeBotRuntime) bareGit(args ...string) (string, error) {
	if h.storage() == "" {
		return "", errors.New("the stand-in has no origin")
	}
	command := exec.Command("git", append([]string{"--git-dir=" + h.storage(), "-c", "user.name=Runtime", "-c", "user.email=runtime@example.com"}, args...)...)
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
	if h.scenario.SquashTree != nil {
		if tree, err = h.scenario.SquashTree(h, p, tree); err != nil {
			return "", http.StatusInternalServerError, "write the squash tree: " + err.Error()
		}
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
	if h.live == nil {
		// In the live mode the harness publishes GitHub's events for the merge GitHub answered
		// (runtimeLive.merged).
		h.publishMerged(h.pulls[i], main)
	}
	return commit, 0, ""
}

// publishMerged publishes GitHub's pull_request closed event for p, merged, and the push of main
// from main to p's merge commit.
func (h *mergeBotRuntime) publishMerged(p runtimePull, main string) {
	repo := map[string]any{"full_name": runtimeRepo, "name": runtimeName, "owner": map[string]any{"login": runtimeOwner}}
	h.publish("pull_request", map[string]any{"action": "closed", "number": p.Number, "repository": repo,
		"pull_request": map[string]any{"number": p.Number, "state": "closed", "merged": true,
			"merge_commit_sha": p.MergeCommit, "merged_at": p.MergedAt, "html_url": fmt.Sprintf("https://github.com/%s/pull/%d", runtimeRepo, p.Number),
			"head": map[string]any{"sha": p.Head, "ref": h.headRef(p.Number), "repo": repo},
			"base": map[string]any{"sha": h.pullBaseSHA(p), "ref": p.BaseRef, "repo": repo},
		}})
	h.publish("push", map[string]any{
		"ref": "refs/heads/main", "before": main, "after": p.MergeCommit,
		"repository": repo,
	})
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

func runtimeCIResultsWorkflow(file string) string {
	return runtimeRepoPath + "/actions/workflows/.github/workflows/" + file
}

func runtimeCIResultsListing(file string) string {
	return runtimeCIResultsWorkflow(file) + "/runs"
}
