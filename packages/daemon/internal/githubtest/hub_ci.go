package githubtest

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

const hubActionsAppID = 15368

type hubCI struct {
	checkID, suiteID, runID        int64
	head, base, branch, baseBranch string
	pull                           int
	conclusion                     string
	at                             time.Time
}

func (h *Hub) recordCI(g *hubRepository, p PullRequest) {
	files, err := g.pullFiles(p)
	conclusion := "success"
	if err != nil || slices.ContainsFunc(files, func(row map[string]string) bool {
		return row["filename"] == ".fail-me" && row["status"] != "removed" && row["status"] != "modified"
	}) {
		conclusion = "failure"
	}
	ci := hubCI{checkID: h.id(), suiteID: h.id(), runID: h.id(), head: p.headSHA, base: p.baseSHA,
		branch: p.Head, baseBranch: p.Base, pull: p.Number, conclusion: conclusion, at: time.Now().UTC()}
	g.ci = append(g.ci, ci)
	if h.spec.CI {
		const sender = "github-actions[bot]"
		h.emit(g, "check_suite", "completed", sender, map[string]any{"check_suite": ci.suite(g)})
		h.emit(g, "check_run", "completed", sender, map[string]any{"check_run": ci.check(g)})
		h.emit(g, "workflow_run", "completed", sender, map[string]any{"workflow_run": ci.run(g), "workflow": hubWorkflow()})
	}
}

func (g *hubRepository) requiredPassed(p PullRequest) bool {
	if p.Base != g.defaultBranch || len(g.required) == 0 {
		return true
	}
	for _, ci := range slices.Backward(g.ci) {
		if ci.head == p.headSHA && ci.pull == p.Number {
			return ci.conclusion == "success" && !slices.ContainsFunc(g.required, func(name string) bool { return name != "gate" })
		}
	}
	return false
}

func hubActionsApp() map[string]any {
	return map[string]any{"id": hubActionsAppID, "slug": "github-actions", "name": "GitHub Actions", "owner": hubUser("github")}
}

func hubWorkflow() map[string]any {
	return map[string]any{"id": 1, "name": "CI", "path": ".github/workflows/ci.yaml", "state": "active"}
}

func (ci hubCI) pullRefs(g *hubRepository) []map[string]any {
	repo := map[string]any{"id": g.id, "name": g.name, "url": g.apiURL()}
	return []map[string]any{{"id": g.id*10000 + int64(ci.pull), "number": ci.pull, "url": fmt.Sprintf("%s/pulls/%d", g.apiURL(), ci.pull),
		"head": map[string]any{"ref": ci.branch, "sha": ci.head, "repo": repo},
		"base": map[string]any{"ref": ci.baseBranch, "sha": ci.base, "repo": repo}}}
}

func (ci hubCI) suite(g *hubRepository) map[string]any {
	return map[string]any{"id": ci.suiteID, "status": "completed", "conclusion": ci.conclusion,
		"app": hubActionsApp(), "head_sha": ci.head, "head_branch": ci.branch, "pull_requests": ci.pullRefs(g),
		"before": ci.base, "after": ci.head, "created_at": ci.at, "updated_at": ci.at, "latest_check_runs_count": 1,
		"head_commit":    map[string]any{"id": ci.head, "timestamp": ci.at},
		"check_runs_url": fmt.Sprintf("%s/check-suites/%d/check-runs", g.apiURL(), ci.suiteID)}
}

func (ci hubCI) check(g *hubRepository) map[string]any {
	details := fmt.Sprintf("%s/actions/runs/%d/job/%d", g.webURL(), ci.runID, ci.checkID)
	return map[string]any{"id": ci.checkID, "name": "gate", "status": "completed", "conclusion": ci.conclusion,
		"app": hubActionsApp(), "head_sha": ci.head, "started_at": ci.at, "completed_at": ci.at, "details_url": details,
		"html_url": details, "check_suite": map[string]any{"id": ci.suiteID, "created_at": ci.at}, "pull_requests": ci.pullRefs(g),
		"output": map[string]any{"title": "gate", "summary": ci.conclusion, "annotations_count": 0}}
}

func (ci hubCI) run(g *hubRepository) map[string]any {
	return map[string]any{"id": ci.runID, "node_id": fmt.Sprintf("WFR_hub_%d", ci.runID), "name": "CI", "display_title": "CI", "event": "pull_request",
		"status": "completed", "conclusion": ci.conclusion, "head_sha": ci.head, "head_branch": ci.branch, "check_suite_id": ci.suiteID,
		"pull_requests": ci.pullRefs(g), "workflow_id": 1, "run_number": ci.runID, "run_attempt": 1, "path": ".github/workflows/ci.yaml",
		"html_url": fmt.Sprintf("%s/actions/runs/%d", g.webURL(), ci.runID), "url": fmt.Sprintf("%s/actions/runs/%d", g.apiURL(), ci.runID),
		"actor": hubUser("github-actions[bot]"), "triggering_actor": hubUser("github-actions[bot]"),
		"repository": g.metadata(), "head_repository": g.metadata(),
		"head_commit": map[string]any{"id": ci.head, "timestamp": ci.at}, "created_at": ci.at, "updated_at": ci.at, "run_started_at": ci.at}
}

func (h *Hub) serveCommit(w http.ResponseWriter, r *http.Request, g *hubRepository, tail string) bool {
	ref, detail := tail, ""
	for _, suffix := range []string{"check-runs", "check-suites", "status", "pulls"} {
		if name, ok := strings.CutSuffix(tail, "/"+suffix); ok {
			ref, detail = name, suffix
			break
		}
	}
	if ref == "" {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if strings.Contains(ref, "/") && !strings.HasPrefix(ref, "refs/heads/") {
		if sha, _ := g.head(ref); sha == "" {
			return false
		}
	}
	sha, err := g.commitOf(strings.TrimPrefix(ref, "refs/heads/"))
	if err != nil || sha == "" {
		hubMessage(w, 404, "Not Found")
		return true
	}
	if detail == "" {
		commit, err := g.restCommit(sha)
		if err != nil {
			g.failed(w, "read commit", err)
			return true
		}
		hubJSON(w, 200, commit)
		return true
	}
	if detail == "status" {
		state := "pending"
		for _, ci := range slices.Backward(g.ci) {
			if ci.head == sha {
				state = ci.conclusion
				break
			}
		}
		hubJSON(w, 200, map[string]any{"sha": sha, "state": state, "statuses": []any{}, "total_count": 0, "repository": g.metadata()})
		return true
	}
	if detail == "pulls" {
		rows := []map[string]any{}
		for _, p := range g.pulls {
			p = g.currentPull(p)
			if p.headSHA == sha || p.MergeCommitSHA == sha {
				rows = append(rows, g.restPull(p))
			}
		}
		hubJSON(w, 200, hubPage(w, r, rows))
		return true
	}
	rows := []map[string]any{}
	for _, ci := range slices.Backward(g.ci) {
		if ci.head != sha {
			continue
		}
		switch detail {
		case "check-runs":
			if name := r.URL.Query().Get("check_name"); name == "" || name == "gate" {
				rows = append(rows, ci.check(g))
			}
		case "check-suites":
			rows = append(rows, ci.suite(g))
		}
		if detail == "check-runs" && r.URL.Query().Get("filter") != "all" {
			break
		}
	}
	hubJSON(w, 200, map[string]any{"total_count": len(rows), strings.ReplaceAll(detail, "-", "_"): hubPage(w, r, rows)})
	return true
}

func (g *hubRepository) restCommit(sha string) (map[string]any, error) {
	out, err := g.git("show", "-s", "--format=%H%n%T%n%P%n%an%n%ae%n%aI%n%cn%n%ce%n%cI%n%B", sha)
	if err != nil {
		return nil, err
	}
	f := strings.SplitN(out, "\n", 10)
	if len(f) < 9 {
		return nil, fmt.Errorf("invalid git commit data for %s", sha)
	}
	parents := []map[string]string{}
	for _, parent := range strings.Fields(f[2]) {
		parents = append(parents, map[string]string{"sha": parent})
	}
	message := ""
	if len(f) == 10 {
		message = f[9]
	}
	return map[string]any{"sha": sha, "parents": parents, "html_url": g.webURL() + "/commit/" + sha,
		"commit": map[string]any{"message": message, "tree": map[string]string{"sha": f[1]},
			"author":    map[string]string{"name": f[3], "email": f[4], "date": f[5]},
			"committer": map[string]string{"name": f[6], "email": f[7], "date": f[8]}}}, nil
}

func (h *Hub) serveActions(w http.ResponseWriter, r *http.Request, g *hubRepository, route string) bool {
	if route == "runs" || route == "workflows/ci.yaml/runs" || route == "workflows/1/runs" {
		rows := []map[string]any{}
		for _, ci := range slices.Backward(g.ci) {
			q := r.URL.Query()
			if head, branch := q.Get("head_sha"), q.Get("branch"); (head == "" || head == ci.head) && (branch == "" || branch == ci.branch) {
				rows = append(rows, ci.run(g))
			}
		}
		hubJSON(w, 200, map[string]any{"total_count": len(rows), "workflow_runs": hubPage(w, r, rows)})
		return true
	}
	if route == "workflows" {
		hubJSON(w, 200, map[string]any{"total_count": 1, "workflows": hubPage(w, r, []map[string]any{hubWorkflow()})})
		return true
	}
	if route == "workflows/ci.yaml" || route == "workflows/1" {
		hubJSON(w, 200, hubWorkflow())
		return true
	}
	if id, ok := strings.CutPrefix(route, "runs/"); ok && !strings.Contains(id, "/") {
		for _, ci := range g.ci {
			if id == strconv.FormatInt(ci.runID, 10) {
				hubJSON(w, 200, ci.run(g))
				return true
			}
		}
		hubMessage(w, 404, "Not Found")
		return true
	}
	return false
}
