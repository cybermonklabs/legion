package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (h *mergeBotRuntime) runJSON(run runtimeRun, attemptOne bool) map[string]any {
	attempt := run.Attempt
	if attemptOne {
		attempt = 1
	}
	started := h.day.Add(2 * time.Hour)
	if attempt > 1 {
		started = started.Add(time.Hour)
	}
	conclusion := run.Conclusion
	if attempt > 1 && h.scenario.Failure != "" {
		conclusion = "success"
	}
	path := ".github/workflows/ci.yaml"
	if run.ID == 900 {
		path = ".github/workflows/ci-main-record.yaml"
	}
	// The bot's writer App pushed every branch a run here ran on, so GitHub names its bot user the
	// run's actor and triggering actor: App 5341240's, legion-implementer[bot], whose slug /app
	// answers, since merge-bot-check staging fails a run started by any other identity.
	_, writer := h.writerApp()
	bot := map[string]any{"login": writer + "[bot]", "id": 343353655, "type": "Bot"}
	return map[string]any{"id": run.ID, "run_attempt": attempt, "head_sha": run.SHA, "head_branch": run.Branch, "event": run.Event, "display_title": run.Title, "path": path, "status": run.Status, "conclusion": conclusion, "run_started_at": started, "created_at": started, "updated_at": started.Add(time.Minute), "head_repository": map[string]any{"full_name": h.repo()}, "html_url": fmt.Sprintf("https://github.com/%s/actions/runs/%d", h.repo(), run.ID), "actor": bot, "triggering_actor": bot}
}

// runtimeFailedLeg is the test leg the stand-in fails on a red staging's first push. Its
// failed-target file is the artifact bazel-failed-<its check run id>, as ci.yaml's test legs
// upload it.
const runtimeFailedLeg = "test-x86_64 (2)"

// jobID is the id GitHub gives run's job name, which is also its check run's id (check_run_url):
// one per job of jobs.json, by its place there.
func (h *mergeBotRuntime) jobID(run runtimeRun, name string) int64 {
	i := slices.Index(h.jobNames, name)
	if i < 0 {
		panic(fmt.Sprintf("jobs.json holds no job %q", name))
	}
	return run.ID*100 + int64(i)
}

func (h *mergeBotRuntime) jobs(run runtimeRun) []any {
	jobs := []any{}
	for _, name := range h.jobNames {
		status, conclusion := "completed", "success"
		// Each job lists one step of its own work, which a failure of the job is: ci-ok's verdict
		// step, a test leg's configuration groups, else a step no recovery reads as setup. A runner
		// step such as Complete job would read as setup (mergebot.StagingSetupStep), and the bot
		// would run the staging again instead of judging the failure.
		step := "Judge every job of this run"
		if name != mergebot.CIOKCheck {
			step = "Run the job's own work"
		}
		if strings.HasPrefix(name, "test-") {
			step = mergebot.FailedTargetsStep
		}
		// jobs.json holds the verdict jobs as ci.yaml names them on the merge bot's push run
		// (workflow-expressions.test.sh holds the two equal).
		if run.Push > 0 {
			if h.scenario.HoldStaging && !h.ciComplete {
				status, conclusion = "in_progress", ""
			}
			if (h.scenario.Failure != "" && run.Push == 1) || (h.scenario.Cancel || h.scenario.FailFast) {
				if name == mergebot.CIOKCheck || name == runtimeFailedLeg {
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
		job := map[string]any{"id": id, "name": name, "head_sha": run.SHA, "check_run_url": fmt.Sprintf("%s/repos/%s/check-runs/%d", h.githubURL, h.repo(), id), "status": status, "conclusion": conclusion, "completed_at": h.day.Add(3 * time.Hour), "steps": []any{map[string]any{"name": step, "status": status, "conclusion": conclusion}}}
		jobs = append(jobs, job)
	}
	return jobs
}
func (h *mergeBotRuntime) artifact(run runtimeRun) (int64, string, []byte) {
	if run.ID == 900 {
		b, err := os.ReadFile(filepath.Join(h.root, "packages/envoy/internal/dispatch/mergebot/testdata/main-record.json"))
		if err != nil {
			panic(err)
		}
		var record map[string]any
		if err := json.Unmarshal(b, &record); err != nil {
			panic(err)
		}
		record["repository"] = h.repo()
		record["read_from"] = h.day.Add(-24 * time.Hour)
		record["read_through"] = h.day.Add(time.Hour)
		record["complete"] = true
		record["confirmed_flaky"] = []any{map[string]any{"target": "//pkg:x_test", "input_key": runtimeInputKey, "main_commit": h.base, "excluded_runs": []int64{1, 2}, "confirmation": map[string]any{"at": h.day.Add(time.Hour), "run": 4, "attempt": 1}, "failed": map[string]any{"run": 1, "attempt": 1}, "passed": map[string]any{"run": 2, "attempt": 1}}}
		if !h.scenario.Retry {
			record["confirmed_flaky"] = []any{}
		}
		data, _ := json.Marshal(record)
		return 900, "main-record", runtimeZip("main-record.json", data)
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
	if run.Push > 1 && h.scenario.Retry {
		key := runtimeInputKey
		if h.scenario.WrongKey {
			key = strings.Repeat("b", 64)
		}
		data, _ := json.Marshal(map[string]any{"version": 1, "complete": true, "targets": []any{map[string]any{"label": "//pkg:x_test", "status": "PASSED", "spawns": []any{map[string]any{"key": key, "cache_hit": h.scenario.CacheHit}}}}})
		return run.ID * 100, "bazel-executed-" + strconv.FormatInt(h.jobID(run, runtimeFailedLeg), 10), runtimeZip("executed-targets.json", data)
	}
	return 0, "", nil
}

// startPushRuns is GitHub's push trigger of ci.yaml: each branch of the bare origin that ci.yaml's
// push trigger names starts one push run at each commit pushed there, as the bot's staging worker
// pushed it. The stand-in starts the run when the bot next lists runs, so a run exists from the
// first listing after its push, with the scenario's scripted CI of its push: held, failed on the
// staging's first push, cancelled or failed fast, re-run, or listed on another branch.
func (h *mergeBotRuntime) startPushRuns() {
	out, err := h.bareGit("for-each-ref", "--format=%(refname:strip=2) %(objectname)", "refs/heads/")
	if err != nil {
		h.t.Errorf("list the origin's branches: %v", err)
		return
	}
	for line := range strings.SplitSeq(out, "\n") {
		branch, sha, ok := strings.Cut(line, " ")
		if !ok || !h.pushTriggers(branch) || h.pushed[branch] == sha {
			continue
		}
		h.pushed[branch] = sha
		h.pushRuns++
		run := runtimeRun{ID: int64(800 + h.pushRuns), SHA: sha, Branch: branch, Event: "push", Title: "merge bot staging", Status: "completed", Conclusion: "success", Attempt: 1}
		parts := strings.Split(branch, "/")
		run.Push, _ = strconv.Atoi(parts[len(parts)-1])
		if h.scenario.HoldStaging && !h.ciComplete {
			run.Status, run.Conclusion = "in_progress", ""
		} else if (h.scenario.Failure != "" && run.Push == 1) || h.scenario.Cancel || h.scenario.FailFast {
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
	path = strings.Replace(path, "/repos/"+h.repo(), runtimeRepoPath, 1)
	method := r.Method
	permissions := map[string]string{"checks": "write", "contents": "write", "actions": "write", "metadata": "read", "pull_requests": "write", "merge_queues": "read"}
	switch {
	case path == "/app/installations" || path == "/app/hook/deliveries":
		return encode([]any{})
	case path == "/app":
		return encode(map[string]any{"id": mergebot.MergeBotApp, "slug": "legion-implementer"})
	case path == runtimeRepoPath+"/installation" || path == "/app/installations/1":
		return encode(map[string]any{"id": 1, "permissions": permissions})
	case path == runtimeRepoPath:
		return encode(map[string]any{"id": 1, "full_name": h.repo(), "default_branch": "main", "archived": false})
	case path == "/app/installations/1/access_tokens":
		var grant struct {
			Permissions map[string]string `json:"permissions"`
		}
		_ = json.Unmarshal(body, &grant)
		token := "ghs_runtime_app"
		if grant.Permissions["contents"] == "write" {
			token = "ghs_runtime_push"
		}
		b, _ := json.Marshal(map[string]any{"token": token, "expires_at": time.Now().UTC().Add(time.Hour), "permissions": grant.Permissions, "repositories": []any{map[string]any{"id": 1, "full_name": h.repo()}}})
		return 201, b
	case path == "/graphql":
		return h.graphQL(body)
	case path == runtimeRepoPath+"/rules/branches/main":
		// The cutover ruleset's checks, each from its one App: merge-bot from the bot's own, beside
		// CI's from GitHub Actions, and no merge_queue rule. Land mode lands only under these rules.
		return encode([]any{map[string]any{"type": "required_status_checks", "parameters": map[string]any{"required_status_checks": []any{
			map[string]any{"context": "ci-ok", "integration_id": 15368}, map[string]any{"context": "pr-title", "integration_id": 15368},
			map[string]any{"context": "merge-bot", "integration_id": mergebot.MergeBotApp}}}}})
	case method == http.MethodGet && strings.HasPrefix(path, runtimeRepoPath+"/git/ref/heads/"):
		branch := strings.TrimPrefix(path, runtimeRepoPath+"/git/ref/heads/")
		sha, err := h.bareGit("rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
		if err != nil {
			return http.StatusNotFound, []byte(`{"message":"Not Found"}`)
		}
		return encode(map[string]any{"ref": "refs/heads/" + branch, "object": map[string]any{"type": "commit", "sha": sha}})
	case method == http.MethodGet && strings.HasPrefix(path, runtimeRepoPath+"/compare/main..."):
		head := strings.TrimPrefix(path, runtimeRepoPath+"/compare/main...")
		command := exec.CommandContext(r.Context(), "git", "--git-dir="+h.bare, "merge-base", "--", "refs/heads/main", head)
		command.Env = h.origin.Environment()
		base, err := command.Output()
		if err != nil {
			return http.StatusNotFound, []byte(`{"message":"cannot compare commits"}`)
		}
		return encode(map[string]any{"merge_base_commit": map[string]string{"sha": strings.TrimSpace(string(base))}})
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
		return encode(map[string]any{"sha": sha, "tree": map[string]any{"sha": tree}, "parents": parents})
	case method == "POST" && path == runtimeRepoPath+"/check-runs":
		var check runtimeCheck
		_ = json.Unmarshal(body, &check)
		// GitHub sets the status of a check run created with a conclusion to completed, and of one
		// created with neither to queued, so a listing of it always names a status.
		if check.Status == "" && check.Conclusion != "" {
			check.Status = "completed"
		} else if check.Status == "" {
			check.Status = "queued"
		}
		h.nextCheck++
		check.ID = h.nextCheck
		// A check run posted with a token the broker issued is the broker's App's, and one posted
		// with the stand-in's own installation token is that App's.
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
		checks := []runtimeCheck{}
		for _, c := range h.checks {
			if c.Head == sha && (r.URL.Query().Get("check_name") == "" || r.URL.Query().Get("check_name") == c.Name) {
				checks = append(checks, c)
			}
		}
		return encode(map[string]any{"total_count": len(checks), "check_runs": checks})
	case path == runtimeCIResultsListing("ci-results.yaml") || path == runtimeCIResultsListing("ci-results-push.yaml"):
		// The delivery reconcile's CI-results repair lists the CI-results workflows' runs each pass,
		// with or without delivery settings; the merge bot's runs are of ci.yaml, so it lists none.
		return encode(map[string]any{"total_count": 0, "workflow_runs": []any{}})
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
	case path == runtimeRepoPath+"/actions/artifacts":
		run := runtimeRun{ID: 900, SHA: h.base, Branch: "main", Event: "workflow_dispatch", Status: "completed", Conclusion: "success", Attempt: 1}
		h.runs[900] = run
		id, name, zipped := h.artifact(run)
		return encode(map[string]any{"total_count": 1, "artifacts": []any{h.artifactJSON(id, name, zipped, 900)}})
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
			jobs := h.jobs(run)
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
					w.Header().Set("Link", fmt.Sprintf("<http://%s%s>; rel=\"next\"", r.Host, next.RequestURI()))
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
			state, mergeCommit, mergedAt := "open", any(nil), any(nil)
			if p.Merged {
				state, mergeCommit, mergedAt = "closed", p.MergeCommit, p.MergedAt
			}
			return encode(map[string]any{"number": number, "title": h.pullTitle(number), "body": "", "state": state, "merged": p.Merged, "merge_commit_sha": mergeCommit, "merged_at": mergedAt, "user": map[string]any{"login": "octocat"}, "changed_files": len(p.Files), "head": map[string]any{"sha": head, "ref": fmt.Sprintf("feature-%d", number), "repo": map[string]any{"full_name": h.repo()}}, "base": map[string]any{"ref": p.BaseRef, "repo": map[string]any{"full_name": h.repo(), "archived": false}}})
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
	repository := map[string]any{"nameWithOwner": h.repo()}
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
		// The start sweep's list reads the check runs the bot's App posted at each head in one suite
		// of that App (mergebotgithub's openPullRequestsQuery). GitHub would filter them by the
		// check's name; the stand-in answers them all, which the reader must sort itself.
		runs := []any{}
		for _, c := range h.checks {
			if c.Head == p.Head && c.App.ID == mergebot.MergeBotApp {
				runs = append(runs, map[string]any{"databaseId": c.ID, "name": c.Name, "conclusion": strings.ToUpper(c.Conclusion)})
			}
		}
		suite := map[string]any{"app": map[string]any{"databaseId": mergebot.MergeBotApp}, "commit": map[string]any{"oid": p.Head}, "checkRuns": map[string]any{"pageInfo": page, "nodes": runs}}
		commits := map[string]any{"nodes": []any{map[string]any{"commit": map[string]any{"oid": p.Head, "checkSuites": map[string]any{"pageInfo": page, "nodes": []any{suite}}}}}}
		return map[string]any{"id": fmt.Sprintf("PR_%d", p.Number), "number": p.Number, "state": state, "merged": p.Merged, "updatedAt": h.day, "headRefOid": p.Head, "headRefName": fmt.Sprintf("feature-%d", p.Number), "baseRefName": p.BaseRef, "isCrossRepository": false, "isDraft": false, "isInMergeQueue": false, "mergeable": "MERGEABLE", "stack": stack, "latestOpinionatedReviews": map[string]any{"pageInfo": page, "nodes": []any{review}}, "reviews": map[string]any{"pageInfo": page, "nodes": []any{review}}, "labels": map[string]any{"nodes": []any{}}, "commits": commits}
	}
	switch {
	case strings.Contains(request.Query, "mergeQueue"):
		// The repository has no merge queue: the window's read finds main's head and no entry.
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
		repository["pullRequests"] = map[string]any{"pageInfo": page, "nodes": nodes}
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

// bareGit runs git on the stand-in's origin, committing as the stand-in, and answers its output
// trimmed. It is its own runner, not testbaseline.Git, because each caller turns a git failure
// into the API's answer (404, 405 "not mergeable" or 500), so it returns the error and never ends
// the test, and it runs with --git-dir on the bare origin and the fixture's h.origin.Environment().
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

// pullIndex is the place in h.pulls of open-or-merged pull request number, or -1 for one the
// scenario has not opened.
func (h *mergeBotRuntime) pullIndex(number int) int {
	return slices.IndexFunc(h.pulls[:min(h.visible, len(h.pulls))], func(p runtimePull) bool { return p.Number == number })
}

// mergePull is GitHub's merge API (PUT /pulls/{n}/merge) as the cutover ruleset holds it: a squash
// merge of an open pull request into main at the head the request pins, refused while a required
// check does not pass at that head (mergeRefusal). Its 200 names the squash commit, which main
// points at from then on.
func (h *mergeBotRuntime) mergePull(number int, body []byte) (int, []byte) {
	var request struct {
		MergeMethod string `json:"merge_method"`
		SHA         string `json:"sha"`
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
	commit, status, message := h.squash(i)
	if status != 0 {
		return githubMessage(status, message)
	}
	b, _ := json.Marshal(map[string]any{"sha": commit, "merged": true, "message": "Pull Request successfully merged"})
	return http.StatusOK, b
}

// mergeRefusal is GitHub's refusal of a merge of p pinned to sha, or 0 where it merges: p must be
// open at sha, and the ruleset's checks must pass at its head. The stand-in holds ci-ok as passed,
// pr-title as the scenario sets it (FailedTitle), and merge-bot as the App's check runs say: the
// latest one on the head must be a success.
func (h *mergeBotRuntime) mergeRefusal(p runtimePull, sha string) (int, string) {
	switch {
	case p.Merged:
		return http.StatusMethodNotAllowed, "Pull Request is not mergeable"
	case sha != p.Head:
		return http.StatusConflict, "Head branch was modified. Review and try the merge again."
	case p.Number == h.scenario.FailedTitle:
		return http.StatusMethodNotAllowed, "Repository rule violations found\n\nRequired status check \"pr-title\" is failing."
	case h.botCheck(p.Head) != "success":
		return http.StatusMethodNotAllowed, "Repository rule violations found\n\nRequired status check \"merge-bot\" is expected."
	}
	return 0, ""
}

// botCheck is the conclusion of the latest merge-bot check run the writer App completed on head,
// or "": the ruleset requires merge-bot from that App.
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

// squash makes GitHub's squash commit of h.pulls[i] on main: main's tree with the pull request's
// change applied, main its one parent, the title and number its subject; main then points at it.
// A change that does not apply to main merges nothing.
func (h *mergeBotRuntime) squash(i int) (string, int, string) {
	p := h.pulls[i]
	main, err := h.bareGit("rev-parse", "refs/heads/main")
	if err != nil {
		return "", http.StatusInternalServerError, "read main: " + err.Error()
	}
	tree, err := h.bareGit("merge-tree", "--write-tree", main, p.Head)
	if err != nil {
		return "", http.StatusMethodNotAllowed, "Pull Request is not mergeable"
	}
	commit, err := h.bareGit("commit-tree", tree, "-p", main, "-m", fmt.Sprintf("ACME-%d: Runtime member (#%d)", p.Number, p.Number))
	if err != nil {
		return "", http.StatusInternalServerError, "write the squash commit: " + err.Error()
	}
	if _, err := h.bareGit("update-ref", "refs/heads/main", commit, main); err != nil {
		return "", http.StatusInternalServerError, "move main: " + err.Error()
	}
	h.pulls[i].Merged, h.pulls[i].MergeCommit, h.pulls[i].MergedAt = true, commit, time.Now().UTC().Truncate(time.Second)
	return commit, 0, ""
}

// stackLayers is the places in h.pulls of the stack whose top layer is top, bottom first: each
// layer's base branch is the head branch of the one below it, and the bottom's is main. It is nil
// where a base names no open pull request.
func (h *mergeBotRuntime) stackLayers(top int) []int {
	i := h.pullIndex(top)
	if i < 0 {
		return nil
	}
	layers := []int{i}
	for base := h.pulls[i].BaseRef; base != "main"; base = h.pulls[i].BaseRef {
		i = slices.IndexFunc(h.pulls[:min(h.visible, len(h.pulls))], func(p runtimePull) bool { return fmt.Sprintf("feature-%d", p.Number) == base })
		if i < 0 || slices.Contains(layers, i) {
			return nil
		}
		layers = append([]int{i}, layers...)
	}
	return layers
}

// mergeStack is GitHub's asynchronous merge of a stack (PUT /pulls/{top}/merge-async): top pinned
// to sha and each layer below it, bottom first, squashed onto main one commit each. GitHub refuses
// an App the merge queue's merge_action. It refuses as mergePull does while a layer cannot merge,
// and otherwise answers 202 with the request's id, having merged nothing yet (stackMergeStatus).
func (h *mergeBotRuntime) mergeStack(top int, body []byte) (int, []byte) {
	var request struct {
		MergeMethod string  `json:"merge_method"`
		SHA         string  `json:"sha"`
		MergeAction *string `json:"merge_action"`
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
	h.stackMerges = append(h.stackMerges, runtimeStackMerge{ID: id, Top: top, Head: request.SHA, Layers: numbers, Status: "pending"})
	b, _ := json.Marshal(map[string]any{"uuid": id})
	return http.StatusAccepted, b
}

// stackMergeStatus reads stack merge request id of top (GET /pulls/{top}/merge-async/{id}). Its
// first read runs the merge, layer by layer, and still answers pending, as GitHub answers while it
// works; a later read answers merged, with the top layer's squash commit, or failed, naming the
// layer that could not merge and why.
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
				_, status, message = h.squash(i)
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

func TestMergeBotRuntimeGitHubPullCommitPagesAndUnknownSubpaths(t *testing.T) {
	t.Parallel()
	origin := mergewindowtest.NewOrigin(t)
	work := origin.Clone(t)
	base := origin.SHA("main")
	first := origin.Commit(t, work, base, "ACME-1: first fixture change", map[string]string{"first.go": "first\n"})
	head := origin.Commit(t, work, first, "ACME-1: second fixture change", map[string]string{"second.go": "second\n"})
	h := &mergeBotRuntime{
		t: t, origin: origin, base: base,
		bare:  origin.Repository(),
		pulls: []runtimePull{{Number: 1, Head: head, BaseRef: "main"}},
	}
	type commitRow struct {
		SHA    string `json:"sha"`
		Commit struct {
			Message string `json:"message"`
		} `json:"commit"`
	}
	for i, want := range []struct{ sha, message string }{
		{first, "ACME-1: first fixture change\n"},
		{head, "ACME-1: second fixture change\n"},
	} {
		r := httptest.NewRequest(http.MethodGet, fmt.Sprintf("http://fixture%s/pulls/1/commits?per_page=1&page=%d", runtimeRepoPath, i+1), nil)
		w := httptest.NewRecorder()
		status, body := h.githubAnswer(w, r, nil)
		var got []commitRow
		if err := json.Unmarshal(body, &got); err != nil || status != http.StatusOK || len(got) != 1 || got[0].SHA != want.sha || got[0].Commit.Message != want.message {
			t.Fatalf("commit page %d does not reflect real git: status=%d body=%s err=%v", i+1, status, body, err)
		}
		if next := w.Header().Get("Link"); (i == 0 && !strings.Contains(next, "page=2")) || (i == 1 && next != "") {
			t.Fatalf("commit page %d Link=%q", i+1, next)
		}
	}
	for _, page := range []string{"3", strconv.Itoa(int(^uint(0) >> 1))} {
		r := httptest.NewRequest(http.MethodGet, "http://fixture"+runtimeRepoPath+"/pulls/1/commits?per_page=1&page="+page, nil)
		w := httptest.NewRecorder()
		status, body := h.githubAnswer(w, r, nil)
		if status != http.StatusOK || string(body) != "[]" || w.Header().Get("Link") != "" {
			t.Fatalf("past-end commit page returned invented work: status=%d body=%s", status, body)
		}
	}
	for _, subpath := range []string{"reviews", "files/unmodeled", "commits/unmodeled"} {
		r := httptest.NewRequest(http.MethodGet, "http://fixture"+runtimeRepoPath+"/pulls/1/"+subpath, nil)
		status, body := h.githubAnswer(httptest.NewRecorder(), r, nil)
		if status != http.StatusNotFound || !strings.Contains(string(body), r.URL.RequestURI()) {
			t.Fatalf("unknown pull subpath masqueraded as a pull: status=%d body=%s", status, body)
		}
	}
}

// runtimeMergeRig is a stand-in GitHub on a real origin whose main is base, with pulls opened,
// for the stand-in's own tests: call sends it one request as the bot's client would, and main
// reads where main points.
type runtimeMergeRig struct {
	t    *testing.T
	h    *mergeBotRuntime
	base string
}

func newRuntimeMergeRig(t *testing.T, files map[string]string, pulls func(origin *mergewindowtest.Origin, work, base string) []runtimePull) runtimeMergeRig {
	origin := mergewindowtest.NewOrigin(t)
	work := origin.Clone(t)
	base := origin.Commit(t, work, origin.SHA("main"), "runtime base", files)
	bare := origin.Repository()
	origin.Git(t, bare, "update-ref", "refs/heads/main", base)
	opened := pulls(origin, work, base)
	return runtimeMergeRig{t: t, base: base, h: &mergeBotRuntime{t: t, origin: origin, base: base, bare: bare, pulls: opened, visible: len(opened), nextCheck: 5000}}
}

func (r runtimeMergeRig) call(method, path string, body any) (int, string) {
	r.t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		r.t.Fatal(err)
	}
	if body == nil {
		encoded = nil
	}
	request := httptest.NewRequest(method, "http://fixture"+runtimeRepoPath+path, bytes.NewReader(encoded))
	status, answer := r.h.githubAnswer(httptest.NewRecorder(), request, encoded)
	return status, string(answer)
}

// check posts a completed merge-bot run with conclusion on head, as the App posts one.
func (r runtimeMergeRig) check(head, conclusion string) {
	r.t.Helper()
	if status, answer := r.call(http.MethodPost, "/check-runs", map[string]any{"name": "merge-bot", "head_sha": head, "status": "completed", "conclusion": conclusion}); status != http.StatusCreated {
		r.t.Fatalf("post merge-bot %s on %s: %d %s", conclusion, head, status, answer)
	}
}

func (r runtimeMergeRig) main() string {
	r.t.Helper()
	return r.h.origin.Git(r.t, r.h.bare, "rev-parse", "refs/heads/main")
}

// file is path's content at commit.
func (r runtimeMergeRig) file(commit, path string) string {
	r.t.Helper()
	return r.h.origin.Git(r.t, r.h.bare, "show", commit+":"+path)
}

// The stand-in's merge API holds the cutover ruleset as GitHub holds it: it squash-merges an open
// pull request into main only at the pinned head and only while the App's latest merge-bot run on
// that head is a success, refuses a merge commit, a merged pull request and a change that does not
// apply, and its 200 names a commit on main whose one parent is main as it stood. A stand-in that
// merges without the check, at another head, or with any other parent fails here, before a runtime
// case could read such a merge as the bot's.
func TestMergeBotRuntimeStandInMergesAsTheRulesetHolds(t *testing.T) {
	t.Parallel()
	r := newRuntimeMergeRig(t, map[string]string{"pkg/one.go": "one\n", "pkg/two.go": "two\n"}, func(origin *mergewindowtest.Origin, work, base string) []runtimePull {
		one := origin.Commit(t, work, base, "member 1", map[string]string{"pkg/one.go": "changed 1\n"})
		other := origin.Commit(t, work, base, "member 2", map[string]string{"pkg/one.go": "changed 2\n"})
		return []runtimePull{{Number: 1, Head: one, BaseRef: "main", Files: []string{"pkg/one.go"}}, {Number: 2, Head: other, BaseRef: "main", Files: []string{"pkg/one.go"}}}
	})
	one, other := r.h.pulls[0].Head, r.h.pulls[1].Head
	merge := func(number int, method, sha string) (int, string) {
		return r.call(http.MethodPut, fmt.Sprintf("/pulls/%d/merge", number), map[string]string{"merge_method": method, "sha": sha})
	}
	if status, answer := merge(1, "squash", one); status != http.StatusMethodNotAllowed || !strings.Contains(answer, "merge-bot") || r.main() != r.base {
		t.Fatalf("a merge with no merge-bot run answered %d %s and left main at %s, want 405 naming merge-bot and main at %s", status, answer, r.main(), r.base)
	}
	r.check(one, "success")
	r.check(one, "failure")
	if status, answer := merge(1, "squash", one); status != http.StatusMethodNotAllowed || !strings.Contains(answer, "merge-bot") {
		t.Fatalf("a merge whose latest merge-bot run failed answered %d %s, want 405 naming merge-bot", status, answer)
	}
	r.check(one, "success")
	if status, answer := merge(1, "squash", strings.Repeat("f", 40)); status != http.StatusConflict || r.main() != r.base {
		t.Fatalf("a merge pinned to another head answered %d %s, want 409 and main unmoved", status, answer)
	}
	if status, answer := merge(1, "merge", one); status != http.StatusMethodNotAllowed || r.main() != r.base {
		t.Fatalf("a merge commit answered %d %s, want 405 and main unmoved", status, answer)
	}
	status, answer := merge(1, "squash", one)
	var merged struct {
		SHA    string `json:"sha"`
		Merged bool   `json:"merged"`
	}
	if err := json.Unmarshal([]byte(answer), &merged); status != http.StatusOK || err != nil || !merged.Merged || merged.SHA != r.main() {
		t.Fatalf("the merge answered %d %s (%v), want 200 naming main's new commit %s", status, answer, err, r.main())
	}
	if parents := r.h.origin.Git(t, r.h.bare, "show", "-s", "--format=%P", merged.SHA); parents != r.base || r.file(merged.SHA, "pkg/one.go") != "changed 1" || r.file(merged.SHA, "pkg/two.go") != "two" {
		t.Fatalf("the squash commit %s has parents %q and one.go %q, want the one parent %s and #1's change on it", merged.SHA, parents, r.file(merged.SHA, "pkg/one.go"), r.base)
	}
	var pull struct {
		State          string `json:"state"`
		Merged         bool   `json:"merged"`
		MergeCommitSHA string `json:"merge_commit_sha"`
	}
	if status, answer := r.call(http.MethodGet, "/pulls/1", nil); json.Unmarshal([]byte(answer), &pull) != nil || status != http.StatusOK || pull.State != "closed" || !pull.Merged || pull.MergeCommitSHA != merged.SHA {
		t.Fatalf("the merged pull request reads %d %s, want closed, merged as %s", status, answer, merged.SHA)
	}
	var open struct {
		Data struct {
			Repository struct {
				PullRequests struct {
					Nodes []struct {
						Number int `json:"number"`
					} `json:"nodes"`
				} `json:"pullRequests"`
			} `json:"repository"`
		} `json:"data"`
	}
	if _, answer := r.h.graphQL([]byte(`{"query":"query{repository{pullRequests(states:OPEN){nodes{number}}}}"}`)); json.Unmarshal(answer, &open) != nil ||
		len(open.Data.Repository.PullRequests.Nodes) != 1 || open.Data.Repository.PullRequests.Nodes[0].Number != 2 {
		t.Fatalf("the open pull requests read %s, want #2 alone", answer)
	}
	if status, answer := merge(1, "squash", one); status != http.StatusMethodNotAllowed || r.main() != merged.SHA {
		t.Fatalf("a second merge of #1 answered %d %s, want 405 and main unmoved", status, answer)
	}
	r.check(other, "success")
	if status, answer := merge(2, "squash", other); status != http.StatusMethodNotAllowed || r.main() != merged.SHA {
		t.Fatalf("the merge of a change that no longer applies answered %d %s, want 405 and main unmoved", status, answer)
	}
	var ref struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if status, answer := r.call(http.MethodGet, "/git/ref/heads/main", nil); json.Unmarshal([]byte(answer), &ref) != nil || status != http.StatusOK || ref.Object.SHA != merged.SHA {
		t.Fatalf("main's ref reads %d %s, want %s", status, answer, merged.SHA)
	}
}

// A stack merges as GitHub's merge-async merges it: one request on the top layer, pinned to its
// head and with no merge_action, refused while any layer lacks merge-bot success; its 202 merges
// nothing; and once the request runs each layer is one squash commit on main in stack order, the
// top's the commit the request answers. A squash merge of the upper layer alone is refused, since
// it would land on the lower layer's branch, not main.
func TestMergeBotRuntimeStandInMergesAStackInOneRequest(t *testing.T) {
	t.Parallel()
	r := newRuntimeMergeRig(t, map[string]string{"pkg/one.go": "one\n", "pkg/two.go": "two\n"}, func(origin *mergewindowtest.Origin, work, base string) []runtimePull {
		lower := origin.Commit(t, work, base, "layer 1", map[string]string{"pkg/one.go": "changed 1\n"})
		upper := origin.Commit(t, work, lower, "layer 2", map[string]string{"pkg/two.go": "changed 2\n"})
		return []runtimePull{{Number: 1, Head: lower, BaseRef: "main", Files: []string{"pkg/one.go"}}, {Number: 2, Head: upper, BaseRef: "feature-1", Files: []string{"pkg/two.go"}}}
	})
	lower, upper := r.h.pulls[0].Head, r.h.pulls[1].Head
	stack := func(body map[string]string) (int, string) {
		return r.call(http.MethodPut, "/pulls/2/merge-async", body)
	}
	r.check(upper, "success")
	if status, answer := r.call(http.MethodPut, "/pulls/2/merge", map[string]string{"merge_method": "squash", "sha": upper}); status != http.StatusMethodNotAllowed || r.main() != r.base {
		t.Fatalf("a squash merge of the upper layer alone answered %d %s, want 405 and main unmoved", status, answer)
	}
	if status, answer := stack(map[string]string{"merge_method": "squash", "sha": upper}); status != http.StatusMethodNotAllowed || !strings.Contains(answer, "#1") {
		t.Fatalf("a stack merge with no merge-bot run on the lower layer answered %d %s, want 405 naming #1", status, answer)
	}
	r.check(lower, "success")
	if status, answer := stack(map[string]string{"merge_method": "squash", "sha": upper, "merge_action": "merge_queue"}); status != http.StatusUnprocessableEntity {
		t.Fatalf("a stack merge with the merge queue's merge_action answered %d %s, want 422", status, answer)
	}
	status, answer := stack(map[string]string{"merge_method": "squash", "sha": upper})
	var accepted struct {
		UUID string `json:"uuid"`
	}
	if err := json.Unmarshal([]byte(answer), &accepted); status != http.StatusAccepted || err != nil || accepted.UUID == "" || r.main() != r.base {
		t.Fatalf("the stack merge answered %d %s (%v) with main at %s, want 202 with an id and main unmoved at %s", status, answer, err, r.main(), r.base)
	}
	read := func() (string, string) {
		status, answer := r.call(http.MethodGet, "/pulls/2/merge-async/"+accepted.UUID, nil)
		var state struct {
			Status  string `json:"status"`
			Details struct {
				SHA string `json:"sha"`
			} `json:"details"`
		}
		if err := json.Unmarshal([]byte(answer), &state); status != http.StatusOK || err != nil {
			t.Fatalf("read the stack merge: %d %s (%v)", status, answer, err)
		}
		return state.Status, state.Details.SHA
	}
	if state, _ := read(); state != "pending" {
		t.Fatalf("the stack merge's first read answered %s, want pending", state)
	}
	top := r.main()
	first := r.h.origin.Git(t, r.h.bare, "show", "-s", "--format=%P", top)
	if parent := r.h.origin.Git(t, r.h.bare, "show", "-s", "--format=%P", first); parent != r.base || !r.h.pulls[0].Merged || r.h.pulls[0].MergeCommit != first || r.h.pulls[1].MergeCommit != top {
		t.Fatalf("main is %s on %s on %s, pulls %+v; want #1's squash on %s and #2's on it", top, first, parent, r.h.pulls, r.base)
	}
	if r.file(first, "pkg/one.go") != "changed 1" || r.file(first, "pkg/two.go") != "two" || r.file(top, "pkg/two.go") != "changed 2" {
		t.Fatalf("the layers' squash commits %s and %s do not hold one layer's change each", first, top)
	}
	if state, sha := read(); state != "merged" || sha != top {
		t.Fatalf("the stack merge's next read answered %s at %s, want merged at %s", state, sha, top)
	}
	if status, answer := r.call(http.MethodGet, "/pulls/2/merge-async/0b3d5f7e-0000-4000-8000-999999999999", nil); status != http.StatusNotFound {
		t.Fatalf("an unknown stack merge request reads %d %s, want 404", status, answer)
	}
}

// runtimeCIResultsListing is the path of the listing of workflow file's runs in the runtime
// repository, as the delivery reconcile's CI-results repair asks it.
func runtimeCIResultsListing(file string) string {
	return runtimeRepoPath + "/actions/workflows/.github/workflows/" + file + "/runs"
}

// awaitCIResultsRepairListed waits until the fake has answered the CI-results repair's listing of
// each CI-results workflow with 200: the repair, which W2-D runs in the delivery reconcile before
// its settings gate, ran in this process and read the fake's answer.
func (h *mergeBotRuntime) awaitCIResultsRepairListed(t *testing.T) {
	t.Helper()
	testwait.Until(t, "the CI-results repair to list both CI-results workflows", func() (string, bool) {
		answered := map[string]bool{}
		for _, request := range h.recorder.all() {
			path, _, _ := strings.Cut(request.URL, "?")
			if request.Method == http.MethodGet && request.Status == http.StatusOK {
				answered[path] = true
			}
		}
		want := []string{runtimeCIResultsListing("ci-results.yaml"), runtimeCIResultsListing("ci-results-push.yaml")}
		return fmt.Sprintf("answered %v", want), answered[want[0]] && answered[want[1]]
	})
}
