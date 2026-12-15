package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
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

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// refreshRuns observes only refs actually pushed to the bare origin, never the bot's journal.
func (h *mergeBotRuntime) refreshRuns() {
	command := exec.Command("git", "--git-dir="+h.bare, "for-each-ref", "--format=%(objectname) %(refname:strip=2)", "refs/heads/automation/merge-bot/")
	command.Env = h.origin.Environment()
	out, err := command.Output()
	if err != nil {
		return
	}
	for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		parts := strings.Split(f[1], "/")
		if len(parts) != 4 {
			continue
		}
		n, _ := strconv.Atoi(parts[3])
		if _, ok := h.runByRef[f[1]]; ok {
			continue
		}
		id := int64(101 + len(h.runByRef))
		h.runByRef[f[1]] = id
		branch := f[1]
		if h.scenario.Scratch {
			branch = "scratch/x"
		}
		run := runtimeRun{ID: id, SHA: f[0], Branch: branch, Event: "push", Status: "completed", Conclusion: "success", Attempt: 1, Push: n}
		if h.scenario.HoldStaging && !h.ciComplete {
			run.Status, run.Conclusion = "in_progress", ""
		}
		if h.scenario.Failure != "" && n == 1 {
			run.Conclusion = "failure"
		}
		if h.scenario.Cancel || h.scenario.FailFast {
			run.Conclusion = "failure"
		}
		if h.scenario.ReRun {
			run.Attempt = 2
		}
		h.runs[id] = run
	}
}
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
	return map[string]any{"id": run.ID, "run_attempt": attempt, "head_sha": run.SHA, "head_branch": run.Branch, "event": run.Event, "display_title": run.Title, "path": path, "status": run.Status, "conclusion": conclusion, "run_started_at": started, "created_at": started, "updated_at": started.Add(time.Minute), "head_repository": map[string]any{"full_name": h.repo()}, "html_url": fmt.Sprintf("https://github.com/%s/actions/runs/%d", h.repo(), run.ID)}
}
func (h *mergeBotRuntime) jobs(run runtimeRun) []any {
	jobs := []any{}
	for i, name := range h.jobNames {
		status, conclusion := "completed", "success"
		step := "Complete job"
		if strings.HasPrefix(name, "test-") {
			step = mergebot.FailedTargetsStep
		}
		// jobs.json holds the verdict jobs as ci.yaml names them on a merge-bot staging dispatch
		// (workflow-expressions.test.sh holds the two equal). Its private-names job runs only on such
		// a dispatch; a push run of the staging CI mode carries the (staging) names instead.
		switch {
		case run.Event == "workflow_dispatch" && name == "private-names (dispatch)" && !run.Staging:
			continue
		case run.Event == "push" && strings.HasSuffix(name, " (dispatch)"):
			name = strings.TrimSuffix(name, " (dispatch)") + " (staging)"
		}
		if run.Event == "workflow_dispatch" && h.dispatchCI() && h.scenario.Failure != "" && name == "ci-ok (dispatch)" {
			conclusion = "failure"
		}
		if run.Event == "workflow_dispatch" && !h.ciComplete && strings.Contains(run.Branch, "gh-readonly-queue/") {
			status, conclusion = "in_progress", ""
		}
		if run.Event == "push" {
			if h.scenario.HoldStaging && !h.ciComplete {
				status, conclusion = "in_progress", ""
			}
			if (h.scenario.Failure != "" && run.Push == 1) || (h.scenario.Cancel || h.scenario.FailFast) {
				if name == "ci-ok (staging)" || name == "test-x86_64 (2)" {
					conclusion = "failure"
				}
			}
			if h.scenario.Cancel || h.scenario.FailFast {
				if name == "test-x86_64 (2)" {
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
		job := map[string]any{"id": run.ID*100 + int64(i), "name": name, "head_sha": run.SHA, "check_run_url": fmt.Sprintf("%s/repos/%s/check-runs/%d", h.githubURL, h.repo(), run.ID*100+int64(i)), "status": status, "conclusion": conclusion, "completed_at": h.day.Add(3 * time.Hour), "steps": []any{map[string]any{"name": step, "status": status, "conclusion": conclusion}}}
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
		data, _ := json.Marshal(mergebot.FailedTargetsFile{Version: 1, Complete: h.scenario.Failure != "incomplete", GlobalNames: []string{"MODULE.bazel"}, GlobalDirs: []string{}, Packages: []string{"pkg"}, Targets: []mergebot.FailedTarget{{Label: "//pkg:x_test", Status: "FAILED", Inputs: inputs, FailedInputKeys: []string{runtimeInputKey}}}})
		return run.ID * 100, "bazel-failed-" + strconv.FormatInt(run.ID*100+4, 10), runtimeZip("failed-targets.json", data)
	}
	if run.Push > 1 && h.scenario.Retry {
		key := runtimeInputKey
		if h.scenario.WrongKey {
			key = strings.Repeat("b", 64)
		}
		data, _ := json.Marshal(map[string]any{"version": 1, "complete": true, "targets": []any{map[string]any{"label": "//pkg:x_test", "status": "PASSED", "spawns": []any{map[string]any{"key": key, "cache_hit": h.scenario.CacheHit}}}}})
		return run.ID * 100, "bazel-executed-" + strconv.FormatInt(run.ID*100+4, 10), runtimeZip("executed-targets.json", data)
	}
	return 0, "", nil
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
	h.refreshRuns()
	status, answer := h.githubAnswer(w, r, body)
	accepted, release := h.accepted, h.release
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
	if accepted != nil && r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/dispatches") {
		h.once.Do(func() { close(accepted) })
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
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
		return encode(map[string]any{"id": 1, "slug": "runtime"})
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
		return encode([]any{map[string]any{"type": "required_status_checks", "parameters": map[string]any{"required_status_checks": []any{map[string]any{"context": "ci-ok"}, map[string]any{"context": "pr-title"}, map[string]any{"context": "private-names"}}}}})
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
		command := exec.Command("git", "--git-dir="+h.bare, "rev-parse", sha+"^{tree}")
		command.Env = h.origin.Environment()
		b, err := command.Output()
		if err != nil {
			return 404, []byte(`{}`)
		}
		return encode(map[string]any{"sha": sha, "tree": map[string]any{"sha": strings.TrimSpace(string(b))}})
	case method == "POST" && path == runtimeRepoPath+"/check-runs":
		var check runtimeCheck
		_ = json.Unmarshal(body, &check)
		h.nextCheck++
		check.ID = h.nextCheck
		check.App.ID = 1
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
	case method == "POST" && path == runtimeRepoPath+"/actions/workflows/ci.yaml/dispatches":
		var dispatch struct {
			Ref    string            `json:"ref"`
			Inputs map[string]string `json:"inputs"`
		}
		_ = json.Unmarshal(body, &dispatch)
		// GitHub refuses a dispatch whose inputs the workflow does not declare, and starts no run.
		var undeclared []string
		for name := range dispatch.Inputs {
			if !h.declared[name] {
				undeclared = append(undeclared, name)
			}
		}
		if len(undeclared) > 0 {
			slices.Sort(undeclared)
			names, _ := json.Marshal(undeclared)
			b, _ := json.Marshal(map[string]string{"message": "Unexpected inputs provided: " + string(names), "documentation_url": "https://docs.github.com/rest/actions/workflows#create-a-workflow-dispatch-event", "status": "422"})
			return http.StatusUnprocessableEntity, b
		}
		h.dispatches++
		mergeGroup := strings.Contains(dispatch.Ref, "gh-readonly-queue/")
		if mergeGroup {
			h.treeDispatches++
		}
		sha := ""
		for _, q := range h.queue {
			if strings.Contains(dispatch.Ref, fmt.Sprintf("/pr-%d-", q.Number)) {
				sha = q.Group
			}
		}
		if dispatch.Inputs["merge-bot-staging"] == "true" && !mergeGroup {
			command := exec.Command("git", "--git-dir="+h.bare, "rev-parse", "refs/heads/"+strings.TrimPrefix(dispatch.Ref, "refs/heads/"))
			command.Env = h.origin.Environment()
			b, err := command.Output()
			if err != nil {
				return http.StatusBadRequest, []byte(`{"message":"unknown staging ref"}`)
			}
			sha = strings.TrimSpace(string(b))
		}
		id := int64(800 + h.dispatches)
		status, conclusion := "completed", "success"
		if dispatch.Inputs["merge-bot-staging"] == "true" && h.scenario.Failure != "" {
			conclusion = "failure"
		}
		// HoldCI holds a merge group's CI, not a dispatch-mode staging's.
		if !h.ciComplete && mergeGroup {
			status, conclusion = "in_progress", ""
		}
		h.runs[id] = runtimeRun{ID: id, SHA: sha, Branch: strings.TrimPrefix(dispatch.Ref, "refs/heads/"), Event: "workflow_dispatch", Title: "merge-bot check " + dispatch.Inputs["merge-bot-intent"], Status: status, Conclusion: conclusion, Attempt: 1, Staging: dispatch.Inputs["merge-bot-staging"] == "true"}
		if dispatch.Inputs["merge-bot-staging"] == "true" {
			return encode(map[string]any{"workflow_run_id": id})
		}
		return 204, nil
	case strings.HasSuffix(path, "/cancel") && method == "POST":
		parts := strings.Split(path, "/")
		id, _ := strconv.ParseInt(parts[len(parts)-2], 10, 64)
		if run, ok := h.runs[id]; ok {
			run.Status, run.Conclusion = "completed", "cancelled"
			h.runs[id] = run
		}
		return 202, []byte(`{}`)
	case path == runtimeRepoPath+"/actions/workflows/ci.yaml/runs":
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
			return encode(map[string]any{"number": number, "title": fmt.Sprintf("ACME-%d: Runtime member", number), "body": "", "state": "open", "user": map[string]any{"login": "octocat"}, "changed_files": len(p.Files), "head": map[string]any{"sha": head, "ref": fmt.Sprintf("feature-%d", number), "repo": map[string]any{"full_name": h.repo()}}, "base": map[string]any{"ref": p.BaseRef, "repo": map[string]any{"full_name": h.repo(), "archived": false}}})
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
		queued := slices.ContainsFunc(h.queue, func(e runtimeQueueEntry) bool { return e.Number == p.Number })
		return map[string]any{"id": fmt.Sprintf("PR_%d", p.Number), "number": p.Number, "state": "OPEN", "merged": false, "updatedAt": h.day, "headRefOid": p.Head, "headRefName": fmt.Sprintf("feature-%d", p.Number), "baseRefName": p.BaseRef, "isCrossRepository": false, "isDraft": false, "isInMergeQueue": queued, "mergeable": "MERGEABLE", "stack": stack, "latestOpinionatedReviews": map[string]any{"pageInfo": page, "nodes": []any{review}}, "reviews": map[string]any{"pageInfo": page, "nodes": []any{review}}, "labels": map[string]any{"nodes": []any{}}}
	}
	switch {
	case strings.Contains(request.Query, "enqueuePullRequest") || strings.Contains(request.Query, "dequeuePullRequest"):
		node, _ := request.Variables["id"].(string)
		intent, _ := request.Variables["intent"].(string)
		number, err := strconv.Atoi(strings.TrimPrefix(node, "PR_"))
		if err != nil || intent == "" {
			return http.StatusOK, []byte(`{"errors":[{"message":"invalid queue mutation"}]}`)
		}
		for _, p := range h.pulls[:h.visible] {
			if p.Number != number {
				continue
			}
			if strings.Contains(request.Query, "enqueuePullRequest") {
				if request.Variables["head"] != p.Head || p.BaseRef != "main" || slices.ContainsFunc(h.queue, func(e runtimeQueueEntry) bool { return e.Number == number }) {
					return http.StatusOK, []byte(`{"errors":[{"message":"head, base or queue mismatch"}]}`)
				}
				h.queue = append(h.queue, runtimeQueueEntry{Number: number, Head: p.Head})
				entry := map[string]any{"position": len(h.queue), "pullRequest": map[string]any{"id": node, "number": number, "headRefOid": p.Head}}
				data = map[string]any{"enqueuePullRequest": map[string]any{"clientMutationId": intent, "mergeQueueEntry": entry}}
			} else {
				index := slices.IndexFunc(h.queue, func(e runtimeQueueEntry) bool { return e.Number == number })
				if index < 0 {
					return http.StatusOK, []byte(`{"errors":[{"message":"not queued"}]}`)
				}
				entry := map[string]any{"position": index + 1, "pullRequest": map[string]any{"id": node, "number": number, "headRefOid": h.queue[index].Head}}
				h.queue = slices.Delete(h.queue, index, index+1)
				data = map[string]any{"dequeuePullRequest": map[string]any{"clientMutationId": intent, "mergeQueueEntry": entry}}
			}
			encoded, _ := json.Marshal(map[string]any{"data": data})
			return http.StatusOK, encoded
		}
		return http.StatusOK, []byte(`{"errors":[{"message":"pull request not found"}]}`)
	case strings.Contains(request.Query, "mergeQueue"):
		nodes := []any{}
		for i, q := range h.queue {
			state := "QUEUED"
			var commit any
			if q.Group != "" {
				state, commit = "AWAITING_CHECKS", map[string]any{"oid": q.Group}
			}
			nodes = append(nodes, map[string]any{"position": i + 1, "state": state, "headCommit": commit, "pullRequest": map[string]any{"number": q.Number, "headRefOid": q.Head}})
		}
		repository["defaultBranchRef"] = map[string]any{"name": "main", "target": map[string]any{"oid": h.base}}
		repository["mergeQueue"] = map[string]any{"entries": map[string]any{"pageInfo": page, "nodes": nodes}}
	case strings.Contains(request.Query, "pullRequests(states:OPEN"):
		nodes := []any{}
		for _, p := range h.pulls[:h.visible] {
			nodes = append(nodes, pull(p))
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

func TestMergeBotRuntimeGitHubPullCommitPagesAndUnknownSubpaths(t *testing.T) {
	t.Parallel()
	origin := mergewindowtest.NewOrigin(t)
	work := origin.Clone(t)
	base := origin.SHA("main")
	first := origin.Commit(t, work, base, "ACME-1: first fixture change", map[string]string{"first.go": "first\n"})
	head := origin.Commit(t, work, first, "ACME-1: second fixture change", map[string]string{"second.go": "second\n"})
	h := &mergeBotRuntime{
		t: t, origin: origin, base: base,
		bare:  filepath.Join(strings.TrimPrefix(origin.URL(), "file://"), "o", "r.git"),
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

// The stand-in models one GitHub enqueue whichever repository a scenario names: it takes a valid
// entry, answering the pull request's node id, and refuses a member already in the queue and a
// member based on another branch than main.
func TestMergeBotRuntimeStandInEnqueuesAlikeForEveryRepository(t *testing.T) {
	t.Parallel()
	for _, repo := range []string{"", personOrderRepo} {
		t.Run("repository "+repo, func(t *testing.T) {
			h := &mergeBotRuntime{t: t, scenario: runtimeScenario{Repo: repo}, visible: 2,
				pulls: []runtimePull{{Number: 1, Head: "head-1", BaseRef: "main"}, {Number: 2, Head: "head-2", BaseRef: "lower"}}}
			enqueue := func(number int, head string) string {
				body, err := json.Marshal(map[string]any{"query": "mutation{enqueuePullRequest}", "variables": map[string]any{"id": fmt.Sprintf("PR_%d", number), "head": head, "intent": "7"}})
				if err != nil {
					t.Fatal(err)
				}
				_, answer := h.graphQL(body)
				return string(answer)
			}
			if answer := enqueue(1, "head-1"); !strings.Contains(answer, `"mergeQueueEntry"`) || !strings.Contains(answer, `"id":"PR_1"`) {
				t.Fatalf("a valid enqueue answered %s, want its queue entry with the pull request's id", answer)
			}
			if answer := enqueue(1, "head-1"); !strings.Contains(answer, `"errors"`) {
				t.Fatalf("a second enqueue of a queued member answered %s, want a refusal", answer)
			}
			if answer := enqueue(2, "head-2"); !strings.Contains(answer, `"errors"`) {
				t.Fatalf("the enqueue of a member based on another branch answered %s, want a refusal", answer)
			}
		})
	}
}
