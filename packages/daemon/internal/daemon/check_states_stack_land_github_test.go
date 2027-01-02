//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/ciphertest"
)

const statesWriterApp int64 = 5341240

type statesLandCheck struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	Head       string `json:"head_sha"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	App        struct {
		ID int64 `json:"id"`
	} `json:"app"`
}

type statesLandRun struct {
	id                 int64
	repo, branch, head string
	at                 time.Time
}

type statesLandMerge struct {
	pull   rankWindowPull
	commit string
	at     time.Time
}

type statesLandGitHub struct {
	proof              *statesProof
	broker             *ciphertest.AccountSessionRig
	active             atomic.Bool
	rulesReads         atomic.Int64
	mu                 sync.Mutex
	checks             map[string][]statesLandCheck
	runs               map[int64]statesLandRun
	branches           map[string]string
	merged             map[string]statesLandMerge
	nextCheck, nextRun int64
}

func newStatesLandGitHub(r *statesProof, broker *ciphertest.AccountSessionRig) *statesLandGitHub {
	return &statesLandGitHub{proof: r, broker: broker, checks: map[string][]statesLandCheck{}, runs: map[int64]statesLandRun{}, branches: map[string]string{}, merged: map[string]statesLandMerge{}, nextCheck: 50000, nextRun: 80000}
}

func statesLandKey(repo string, number int) string { return repo + "#" + strconv.Itoa(number) }

func (g *statesLandGitHub) mergedPull(repo string, number int) (statesLandMerge, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	merge, ok := g.merged[statesLandKey(repo, number)]
	return merge, ok
}

func (g *statesLandGitHub) git(repo string, args ...string) (string, error) {
	w := g.proof.windows[repo]
	bare := filepath.Join(w.server, filepath.FromSlash(repo)+".git")
	command := append([]string{"git", "--git-dir=" + bare, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test"}, args...)
	output, err := w.git.Try(w.work, command...)
	return strings.TrimSpace(output), err
}

var statesLandComparison = regexp.MustCompile(`^/repos/([^/]+/[^/]+)/compare/([0-9a-f]{40})\.\.\.([0-9a-f]{40})$`)

func (g *statesLandGitHub) compare(repo, base, head string) (int, any, bool) {
	shared, err := g.git(repo, "merge-base", "--", base, head)
	if err != nil {
		return http.StatusNotFound, map[string]string{"message": "Not Found"}, true
	}
	status := "diverged"
	switch {
	case base == head:
		status = "identical"
	case shared == head:
		status = "behind"
	case shared == base:
		status = "ahead"
	}
	return http.StatusOK, map[string]any{"status": status, "merge_base_commit": map[string]string{"sha": shared}}, true
}

func (g *statesLandGitHub) answer(req *http.Request, body []byte) (int, any, bool) {
	if req.URL.Path == "/graphql" && req.Method == http.MethodPost {
		return g.graphQL(req, body)
	}
	if match := statesLandComparison.FindStringSubmatch(req.URL.Path); match != nil && req.Method == http.MethodGet && g.proof.windows[match[1]] != nil {
		return g.compare(match[1], match[2], match[3])
	}
	if !g.active.Load() {
		return 0, nil, false
	}
	if req.URL.Path == "/app" && req.Method == http.MethodGet {
		return http.StatusOK, map[string]any{"id": statesWriterApp, "slug": "legion-implementer"}, true
	}
	parts := strings.Split(strings.TrimPrefix(req.URL.Path, "/repos/"), "/")
	if !strings.HasPrefix(req.URL.Path, "/repos/") || len(parts) < 2 {
		return 0, nil, false
	}
	repo := parts[0] + "/" + parts[1]
	w := g.proof.windows[repo]
	if w == nil {
		return 0, nil, false
	}
	path := "/" + strings.Join(parts[2:], "/")
	method := req.Method
	switch {
	case method == http.MethodGet && path == "/":
		return http.StatusOK, map[string]any{"id": w.github.repoID, "full_name": repo, "default_branch": "main", "archived": false}, true
	case method == http.MethodGet && path == "/rules/branches/main":
		g.rulesReads.Add(1)
		return http.StatusOK, []any{map[string]any{"type": "required_status_checks", "parameters": map[string]any{"required_status_checks": []any{
			map[string]any{"context": statesWindowCIJob, "integration_id": 15368}, map[string]any{"context": "merge-bot", "integration_id": statesWriterApp},
		}}}}, true
	case method == http.MethodGet && strings.HasPrefix(path, "/git/ref/heads/"):
		branch := strings.TrimPrefix(path, "/git/ref/heads/")
		sha, err := g.git(repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
		if err != nil {
			return http.StatusNotFound, map[string]string{"message": "Not Found"}, true
		}
		return http.StatusOK, map[string]any{"ref": "refs/heads/" + branch, "object": map[string]any{"type": "commit", "sha": sha}}, true
	case method == http.MethodGet && strings.HasPrefix(path, "/compare/main..."):
		head := strings.TrimPrefix(path, "/compare/main...")
		base, err := g.git(repo, "merge-base", "--", "refs/heads/main", head)
		if err != nil {
			return http.StatusNotFound, map[string]string{"message": "cannot compare commits"}, true
		}
		return http.StatusOK, map[string]any{"merge_base_commit": map[string]string{"sha": base}}, true
	case method == http.MethodGet && strings.HasPrefix(path, "/git/commits/"):
		sha := strings.TrimPrefix(path, "/git/commits/")
		tree, err := g.git(repo, "rev-parse", "--verify", "--quiet", sha+"^{tree}")
		if err != nil {
			return http.StatusNotFound, map[string]any{}, true
		}
		line, err := g.git(repo, "show", "-s", "--format=%P", sha)
		if err != nil {
			return http.StatusNotFound, map[string]any{}, true
		}
		parents := []any{}
		for _, parent := range strings.Fields(line) {
			parents = append(parents, map[string]string{"sha": parent})
		}
		return http.StatusOK, map[string]any{"sha": sha, "tree": map[string]string{"sha": tree}, "parents": parents}, true
	case method == http.MethodPost && path == "/check-runs":
		var check statesLandCheck
		if json.Unmarshal(body, &check) != nil || check.Name != "merge-bot" {
			return 0, nil, false
		}
		if g.broker.TokenProfile(statesCredential(req.Header.Get("Authorization"))) != "GITHUB_DISPATCH_CHECKS" {
			return http.StatusForbidden, map[string]string{"message": "wrong check writer"}, true
		}
		g.mu.Lock()
		g.nextCheck++
		check.ID, check.App.ID = g.nextCheck, statesWriterApp
		g.checks[repo] = append(g.checks[repo], check)
		g.mu.Unlock()
		return http.StatusCreated, check, true
	case method == http.MethodPatch && strings.HasPrefix(path, "/check-runs/"):
		id, _ := strconv.ParseInt(strings.TrimPrefix(path, "/check-runs/"), 10, 64)
		var patch statesLandCheck
		_ = json.Unmarshal(body, &patch)
		g.mu.Lock()
		defer g.mu.Unlock()
		for i := range g.checks[repo] {
			check := &g.checks[repo][i]
			if check.ID == id {
				check.Status, check.Conclusion = patch.Status, patch.Conclusion
				return http.StatusOK, *check, true
			}
		}
		return 0, nil, false
	case method == http.MethodGet && strings.HasPrefix(path, "/commits/") && strings.HasSuffix(path, "/status"):
		// The merge bot reads a staged commit's combined status beside its check runs (ChecksAt).
		// No commit of the proof has a commit status, so GitHub answers none, state pending.
		sha := strings.TrimSuffix(strings.TrimPrefix(path, "/commits/"), "/status")
		if _, err := g.git(repo, "rev-parse", "--verify", "--quiet", sha+"^{commit}"); err != nil {
			return http.StatusNotFound, map[string]string{"message": "No commit found for SHA: " + sha}, true
		}
		return http.StatusOK, map[string]any{"state": "pending", "sha": sha, "total_count": 0, "statuses": []any{}}, true
	case method == http.MethodGet && strings.HasPrefix(path, "/commits/") && strings.HasSuffix(path, "/check-runs"):
		head := strings.TrimSuffix(strings.TrimPrefix(path, "/commits/"), "/check-runs")
		name := req.URL.Query().Get("check_name")
		if err := g.noteRuns(repo); err != nil {
			return http.StatusInternalServerError, map[string]string{"message": err.Error()}, true
		}
		g.mu.Lock()
		checks := slices.Clone(g.checks[repo])
		var jobs []statesLandRun
		for _, run := range g.runs {
			if run.repo == repo && run.head == head {
				jobs = append(jobs, run)
			}
		}
		g.mu.Unlock()
		var runs []any
		for _, check := range checks {
			if check.Head == head && (name == "" || name == check.Name) {
				runs = append(runs, check)
			}
		}
		// Each ci job of the bot's staging runs is a GitHub Actions check run at the run's head, as
		// on GitHub. The landing proves each check of the rules there (passedAtStaging).
		for _, run := range jobs {
			if name == "" || name == statesWindowCIJob {
				runs = append(runs, map[string]any{"id": run.id * 100, "name": statesWindowCIJob, "head_sha": head, "status": "completed", "conclusion": "success", "app": map[string]any{"id": statesActionsAppID}})
			}
		}
		for _, run := range w.github.created(head) {
			if name != "" && name != "merge-window" {
				continue
			}
			runs = append(runs, map[string]any{"id": run.ID, "name": "merge-window", "head_sha": head, "status": "completed", "conclusion": run.Conclusion, "app": map[string]any{"id": 1}})
		}
		if runs == nil {
			runs = []any{}
		}
		return http.StatusOK, map[string]any{"total_count": len(runs), "check_runs": runs}, true
	case method == http.MethodGet && path == "/actions/workflows/ci.yaml/runs" && req.URL.Query().Get("event") != "pull_request":
		return g.listRuns(repo, req)
	case method == http.MethodGet && strings.HasPrefix(path, "/actions/runs/"):
		return g.runRead(repo, path)
	case method == http.MethodGet && path == "/actions/artifacts":
		return http.StatusOK, map[string]any{"total_count": 0, "artifacts": []any{}}, true
	case strings.HasPrefix(path, "/pulls/"):
		return g.pullReadOrMerge(repo, strings.TrimPrefix(path, "/pulls/"), req, body)
	}
	return 0, nil, false
}

func (g *statesLandGitHub) graphQL(req *http.Request, body []byte) (int, any, bool) {
	var query rankWindowQuery
	if err := json.Unmarshal(body, &query); err != nil {
		return http.StatusBadRequest, map[string]string{"message": err.Error()}, true
	}
	if query.Variables == nil {
		query.Variables = map[string]any{}
	}
	if _, found := query.Variables["name"]; !found {
		query.Variables["name"] = query.Variables["repo"]
	}
	normalized, err := json.Marshal(query)
	if err != nil {
		return http.StatusInternalServerError, map[string]string{"message": err.Error()}, true
	}
	recorder := httptest.NewRecorder()
	req.Body = io.NopCloser(bytes.NewReader(normalized))
	g.proof.github.window.serve(recorder, req)
	var answer map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		return http.StatusInternalServerError, map[string]string{"message": err.Error()}, true
	}
	data, _ := answer["data"].(map[string]any)
	repository, _ := data["repository"].(map[string]any)
	repo, _ := repository["nameWithOwner"].(string)
	appID := int64(1)
	if g.active.Load() {
		appID = statesWriterApp
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	var enrich func(any)
	enrich = func(value any) {
		switch node := value.(type) {
		case []any:
			for _, child := range node {
				enrich(child)
			}
		case map[string]any:
			if head, ok := node["headRefOid"].(string); ok && head != "" {
				node["mergeable"] = "MERGEABLE"
				var checks []any
				for _, check := range g.checks[repo] {
					if check.Head == head {
						checks = append(checks, map[string]any{"databaseId": check.ID, "name": check.Name, "conclusion": strings.ToUpper(check.Conclusion)})
					}
				}
				if checks == nil {
					checks = []any{}
				}
				page := map[string]any{"hasNextPage": false}
				suite := map[string]any{"app": map[string]any{"databaseId": appID}, "commit": map[string]any{"oid": head}, "checkRuns": map[string]any{"pageInfo": page, "nodes": checks}}
				node["commits"] = map[string]any{"nodes": []any{map[string]any{"commit": map[string]any{"oid": head, "checkSuites": map[string]any{"pageInfo": page, "nodes": []any{suite}}}}}}
			}
			for _, child := range node {
				enrich(child)
			}
		}
	}
	enrich(answer)
	return recorder.Code, answer, true
}

// noteRuns records a push run of the bot's CI workflow for each staging branch head that it has not
// seen, as GitHub starts one on each push.
func (g *statesLandGitHub) noteRuns(repo string) error {
	output, err := g.git(repo, "for-each-ref", "--format=%(refname:strip=2) %(objectname)", "refs/heads/automation/merge-bot/")
	if err != nil {
		return err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, line := range strings.Split(output, "\n") {
		branch, sha, ok := strings.Cut(line, " ")
		if !ok || branch == "" || g.branches[repo+":"+branch] == sha {
			continue
		}
		g.branches[repo+":"+branch] = sha
		g.nextRun++
		g.runs[g.nextRun] = statesLandRun{id: g.nextRun, repo: repo, branch: branch, head: sha, at: time.Now().UTC()}
	}
	return nil
}

func (g *statesLandGitHub) listRuns(repo string, req *http.Request) (int, any, bool) {
	if err := g.noteRuns(repo); err != nil {
		return http.StatusInternalServerError, map[string]string{"message": err.Error()}, true
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	var runs []any
	for _, run := range g.runs {
		if run.repo != repo || req.URL.Query().Get("head_sha") != "" && req.URL.Query().Get("head_sha") != run.head {
			continue
		}
		if event := req.URL.Query().Get("event"); event != "" && event != "push" {
			continue
		}
		runs = append(runs, g.runJSON(run))
	}
	if runs == nil {
		runs = []any{}
	}
	return http.StatusOK, map[string]any{"total_count": len(runs), "workflow_runs": runs}, true
}

func (g *statesLandGitHub) runJSON(run statesLandRun) map[string]any {
	bot := map[string]any{"login": "legion-implementer[bot]", "id": 343353655, "type": "Bot"}
	return map[string]any{"id": run.id, "run_attempt": 1, "head_sha": run.head, "head_branch": run.branch, "event": "push", "display_title": "merge bot staging", "path": ".github/workflows/ci.yaml", "status": "completed", "conclusion": "success", "run_started_at": run.at, "created_at": run.at, "updated_at": run.at, "head_repository": map[string]any{"full_name": run.repo}, "html_url": fmt.Sprintf("https://github.com/%s/actions/runs/%d", run.repo, run.id), "actor": bot, "triggering_actor": bot}
}

func (g *statesLandGitHub) runRead(repo, path string) (int, any, bool) {
	parts := strings.Split(strings.TrimPrefix(path, "/actions/runs/"), "/")
	id, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return http.StatusNotFound, map[string]any{}, true
	}
	g.mu.Lock()
	run, found := g.runs[id]
	g.mu.Unlock()
	if !found || run.repo != repo {
		return 0, nil, false
	}
	if parts[len(parts)-1] == "jobs" {
		jobID := run.id * 100
		job := map[string]any{
			"id": jobID, "name": statesWindowCIJob, "head_sha": run.head,
			"check_run_url": fmt.Sprintf("%s/repos/%s/check-runs/%d", g.proof.github.url, repo, jobID),
			"status":        "completed", "conclusion": "success", "completed_at": run.at,
			"steps": []any{map[string]any{"name": "Build and test", "status": "completed", "conclusion": "success"}},
		}
		return http.StatusOK, map[string]any{"total_count": 1, "jobs": []any{job}}, true
	}
	if parts[len(parts)-1] == "artifacts" {
		return http.StatusOK, map[string]any{"total_count": 0, "artifacts": []any{}}, true
	}
	return http.StatusOK, g.runJSON(run), true
}

func (g *statesLandGitHub) pullReadOrMerge(repo, rest string, req *http.Request, body []byte) (int, any, bool) {
	parts := strings.Split(rest, "/")
	number, err := strconv.Atoi(parts[0])
	if err != nil {
		return http.StatusNotFound, map[string]any{}, true
	}
	if req.Method == http.MethodPut && len(parts) == 2 && parts[1] == "merge" {
		return g.merge(repo, number, req, body)
	}
	if req.Method == http.MethodGet && len(parts) == 1 {
		if merge, ok := g.mergedPull(repo, number); ok {
			return http.StatusOK, map[string]any{"id": merge.pull.ID, "number": number, "title": merge.pull.Title, "body": merge.pull.Body, "state": "closed", "merged": true, "merge_commit_sha": merge.commit, "merged_at": merge.at, "head": map[string]any{"sha": merge.pull.Head, "ref": merge.pull.HeadRef, "repo": statesRepository(repo)}, "base": map[string]any{"ref": "main", "repo": statesRepository(repo)}}, true
		}
	}
	if req.Method == http.MethodGet && len(parts) == 2 && parts[1] == "files" {
		w := g.proof.windows[repo]
		w.github.mu.Lock()
		pull, found := w.github.pulls[number]
		w.github.mu.Unlock()
		if !found {
			return http.StatusNotFound, map[string]any{}, true
		}
		output, err := g.git(repo, "diff", "--name-only", "main..."+pull.Head)
		if err != nil {
			return http.StatusInternalServerError, map[string]string{"message": err.Error()}, true
		}
		var files []any
		for _, file := range strings.Split(output, "\n") {
			if file != "" {
				files = append(files, map[string]any{"filename": file, "status": "modified"})
			}
		}
		if files == nil {
			files = []any{}
		}
		return http.StatusOK, files, true
	}
	return 0, nil, false
}

func (g *statesLandGitHub) merge(repo string, number int, req *http.Request, body []byte) (int, any, bool) {
	if g.broker.TokenProfile(statesCredential(req.Header.Get("Authorization"))) != "GITHUB_MERGE_BOT_LAND" {
		return http.StatusForbidden, map[string]string{"message": "wrong merge writer"}, true
	}
	var request struct {
		Method string `json:"merge_method"`
		SHA    string `json:"sha"`
	}
	if json.Unmarshal(body, &request) != nil || request.Method != "squash" {
		return http.StatusBadRequest, map[string]string{"message": "invalid merge"}, true
	}
	w := g.proof.windows[repo]
	w.github.mu.Lock()
	pull, found := w.github.pulls[number]
	w.github.mu.Unlock()
	if !found {
		return http.StatusNotFound, map[string]string{"message": "Not Found"}, true
	}
	if request.SHA != pull.Head {
		return http.StatusConflict, map[string]string{"message": "Head branch was modified"}, true
	}
	g.mu.Lock()
	passed := false
	for _, check := range g.checks[repo] {
		if check.Name == "merge-bot" && check.Head == pull.Head {
			passed = check.Status == "completed" && check.Conclusion == "success"
		}
	}
	g.mu.Unlock()
	if !passed {
		return http.StatusMethodNotAllowed, map[string]string{"message": "Required status check merge-bot is expected"}, true
	}
	main, err := g.git(repo, "rev-parse", "refs/heads/main")
	if err != nil {
		return http.StatusInternalServerError, map[string]string{"message": err.Error()}, true
	}
	tree, err := g.git(repo, "merge-tree", "--write-tree", main, pull.Head)
	if err != nil {
		return http.StatusMethodNotAllowed, map[string]string{"message": "Pull Request is not mergeable"}, true
	}
	commit, err := g.git(repo, "commit-tree", tree, "-p", main, "-m", fmt.Sprintf("%s (#%d)", pull.Title, number))
	if err != nil {
		return http.StatusInternalServerError, map[string]string{"message": err.Error()}, true
	}
	if _, err := g.git(repo, "update-ref", "refs/heads/main", commit, main); err != nil {
		return http.StatusInternalServerError, map[string]string{"message": err.Error()}, true
	}
	merge := statesLandMerge{pull: pull, commit: commit, at: time.Now().UTC()}
	g.mu.Lock()
	g.merged[statesLandKey(repo, number)] = merge
	g.mu.Unlock()
	w.github.mu.Lock()
	delete(w.github.pulls, number)
	w.github.base = commit
	w.github.mu.Unlock()
	g.proof.appLandedEvent(repo, merge)
	return http.StatusOK, map[string]any{"sha": commit, "merged": true, "message": "Pull Request successfully merged"}, true
}
