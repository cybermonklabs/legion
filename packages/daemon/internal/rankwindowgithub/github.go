// Package rankwindowgithub supplies the external GitHub facts the browser stack pass reads,
// through cmd/rank-window-github, and serves that pass alone: no delivery-rank live proof imports
// it. It implements no Dispatch rank or window decision.
package rankwindowgithub

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	Check    = "merge-window"
	Required = "ci-ok"
)

// Stack is a pull request's GitHub stack, not a lending decision.
type Stack struct {
	Number int
	Trunk  string
}

// Pull is one open pull request, approved at its head by an account with write access.
type Pull struct {
	Number                        int
	Head, HeadRef, BaseRef, Title string
	Stack                         *Stack
	ApprovedAt                    time.Time
	ChangesRequestedAt            time.Time
}

// CheckRun is a check run actually posted by the real evaluator, with its patches applied.
type CheckRun struct {
	ID                               int64
	Head, Conclusion, Title, Summary string
	CompletedAt                      time.Time
}

// GitHub answers App, installation, reconcile, attribution and check-run requests. All other
// paths answer 404. Each repository has its own pulls and runs; the root routes to added repos.
type GitHub struct {
	mu       sync.Mutex
	repo     string
	repoID   int
	others   []*GitHub
	base     string
	pulls    map[int]Pull
	runs     []CheckRun
	nextRun  int64
	unserved []string
	report   func(string, ...any)
}

func New(repo, base string, report func(string, ...any)) *GitHub {
	return &GitHub{repo: repo, repoID: 1, base: base, pulls: map[int]Pull{}, nextRun: 1000, report: report}
}

// Add registers another repository before the window starts reading the fixture.
func (g *GitHub) Add(other *GitHub) {
	g.mu.Lock()
	defer g.mu.Unlock()
	other.repoID = len(g.others) + 2
	g.others = append(g.others, other)
}

func (g *GitHub) Repositories() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	repos := []string{g.repo}
	for _, other := range g.others {
		repos = append(repos, other.repo)
	}
	return repos
}

func (g *GitHub) Put(p Pull) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pulls[p.Number] = p
}

// Created returns every run created at head, oldest first, including later patches.
func (g *GitHub) Created(head string) []CheckRun {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.runsAt(head)
}

// runsAt returns every run created at head, oldest first; the caller holds mu.
func (g *GitHub) runsAt(head string) []CheckRun {
	var runs []CheckRun
	for _, run := range g.runs {
		if run.Head == head {
			runs = append(runs, run)
		}
	}
	return runs
}

// Latest returns the last run created at head, with its patches.
func (g *GitHub) Latest(head string) (CheckRun, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for i := len(g.runs) - 1; i >= 0; i-- {
		if run := g.runs[i]; run.Head == head {
			return run, true
		}
	}
	return CheckRun{}, false
}

// CompletedAt returns the newest completion posted at any named head without copying runs.
func (g *GitHub) CompletedAt(heads ...string) time.Time {
	g.mu.Lock()
	defer g.mu.Unlock()
	var latest time.Time
	for _, run := range g.runs {
		if slices.Contains(heads, run.Head) && run.CompletedAt.After(latest) {
			latest = run.CompletedAt
		}
	}
	return latest
}

func (g *GitHub) Count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.runs)
}

func (g *GitHub) Since(mark int) []CheckRun {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.runs[mark:])
}

func (g *GitHub) Unserved() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.unserved)
}

func (g *GitHub) encode(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		g.report("encode the fake GitHub's answer: %v", err)
	}
}

func (g *GitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	repo := "/repos/" + g.repo
	path := r.URL.Path
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, other := range g.others {
		if path == "/repos/"+other.repo || strings.HasPrefix(path, "/repos/"+other.repo+"/") {
			other.ServeHTTP(w, r)
			return
		}
	}
	switch {
	case r.Method == http.MethodGet && path == "/app":
		g.encode(w, http.StatusOK, map[string]any{"id": 1, "slug": "delivery-rank-window"})
	case r.Method == http.MethodGet && (path == "/app/installations" || path == "/app/hook/deliveries"):
		g.encode(w, http.StatusOK, []any{})
	case r.Method == http.MethodGet && path == repo+"/installation":
		g.encode(w, http.StatusOK, map[string]any{"id": 1, "app_slug": "delivery-rank-window",
			"permissions": map[string]string{"contents": "read", "metadata": "read", "pull_requests": "read", "checks": "write"}})
	case r.Method == http.MethodGet && path == repo:
		g.encode(w, http.StatusOK, map[string]any{"id": g.repoID, "full_name": g.repo, "default_branch": "main"})
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/app/installations/") && strings.HasSuffix(path, "/access_tokens"):
		var grant struct {
			RepositoryIDs []int             `json:"repository_ids"`
			Permissions   map[string]string `json:"permissions"`
		}
		_ = json.NewDecoder(r.Body).Decode(&grant)
		var scope []map[string]any
		if len(grant.RepositoryIDs) > 0 {
			if slices.Contains(grant.RepositoryIDs, g.repoID) {
				scope = append(scope, map[string]any{"id": g.repoID, "full_name": g.repo})
			}
			for _, repository := range g.others {
				if slices.Contains(grant.RepositoryIDs, repository.repoID) {
					scope = append(scope, map[string]any{"id": repository.repoID, "full_name": repository.repo})
				}
			}
		}
		token := "ghs_delivery_rank_window_read"
		if grant.Permissions["checks"] == "write" {
			token = "ghs_delivery_rank_window_checks"
		}
		g.encode(w, http.StatusCreated, map[string]any{"token": token, "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339),
			"permissions": grant.Permissions, "repositories": scope})
	case r.Method == http.MethodPost && path == "/graphql":
		g.graphQL(w, r)
	case r.Method == http.MethodGet && path == repo+"/rules/branches/main":
		g.encode(w, http.StatusOK, []any{map[string]any{"type": "required_status_checks",
			"parameters": map[string]any{"required_status_checks": []any{map[string]any{"context": Required}}}}})
	case r.Method == http.MethodGet && strings.HasPrefix(path, repo+"/commits/") && strings.HasSuffix(path, "/check-runs"):
		head := strings.TrimSuffix(strings.TrimPrefix(path, repo+"/commits/"), "/check-runs")
		g.checkRuns(w, r, head)
	case r.Method == http.MethodPost && path == repo+"/check-runs":
		var run struct {
			Name, Status, Conclusion string
			HeadSHA                  string `json:"head_sha"`
			Output                   struct{ Title, Summary string }
			CompletedAt              time.Time `json:"completed_at"`
		}
		if err := json.NewDecoder(r.Body).Decode(&run); err != nil || run.Name != Check {
			g.report("the window created a check run that is not %s: %+v (%v)", Check, run, err)
		}
		g.nextRun++
		g.runs = append(g.runs, CheckRun{ID: g.nextRun, Head: run.HeadSHA, Conclusion: run.Conclusion, Title: run.Output.Title,
			Summary: run.Output.Summary, CompletedAt: run.CompletedAt})
		g.encode(w, http.StatusCreated, map[string]any{"id": g.nextRun})
	case r.Method == http.MethodPatch && strings.HasPrefix(path, repo+"/check-runs/"):
		id, _ := strconv.ParseInt(strings.TrimPrefix(path, repo+"/check-runs/"), 10, 64)
		var patch struct {
			Output struct{ Title, Summary string }
		}
		_ = json.NewDecoder(r.Body).Decode(&patch)
		i := slices.IndexFunc(g.runs, func(run CheckRun) bool { return run.ID == id })
		if i < 0 {
			g.encode(w, http.StatusNotFound, map[string]any{"message": "Not Found"})
			return
		}
		g.runs[i].Title, g.runs[i].Summary = patch.Output.Title, patch.Output.Summary
		g.encode(w, http.StatusOK, map[string]any{"id": id})
	case r.Method == http.MethodGet && strings.HasPrefix(path, repo+"/pulls/"):
		g.pull(w, strings.TrimPrefix(path, repo+"/pulls/"))
	default:
		g.unserved = append(g.unserved, r.Method+" "+r.URL.RequestURI())
		g.encode(w, http.StatusNotFound, map[string]any{"message": "Not Found"})
	}
}

func (g *GitHub) checkRuns(w http.ResponseWriter, r *http.Request, head string) {
	runs := g.runsAt(head)
	if r.URL.Query().Get("filter") == "latest" && len(runs) > 0 {
		latest := runs[0]
		for _, run := range runs[1:] {
			if run.CompletedAt.After(latest.CompletedAt) || run.CompletedAt.Equal(latest.CompletedAt) && run.ID > latest.ID {
				latest = run
			}
		}
		runs = []CheckRun{latest}
	}
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	start := min(max(page-1, 0)*100, len(runs))
	end := min(start+100, len(runs))
	answer := []any{}
	for _, run := range runs[start:end] {
		answer = append(answer, map[string]any{"id": run.ID, "name": Check, "head_sha": head, "status": "completed",
			"conclusion": run.Conclusion, "completed_at": run.CompletedAt, "app": map[string]any{"id": 1},
			"output": map[string]any{"title": run.Title, "summary": run.Summary}})
	}
	g.encode(w, http.StatusOK, map[string]any{"total_count": len(runs), "check_runs": answer})
}

func (g *GitHub) pull(w http.ResponseWriter, rest string) {
	number, tail, _ := strings.Cut(rest, "/")
	n, err := strconv.Atoi(number)
	p, held := g.pulls[n]
	switch {
	case err != nil || !held || (tail != "" && tail != "commits"):
		g.encode(w, http.StatusNotFound, map[string]any{"message": "Not Found"})
	case tail == "commits":
		g.encode(w, http.StatusOK, []any{})
	default:
		g.encode(w, http.StatusOK, map[string]any{
			"number": n, "title": p.Title, "body": "", "html_url": fmt.Sprintf("https://github.com/%s/pull/%d", g.repo, n),
			"state": "open", "merged": false, "updated_at": p.ApprovedAt.Format(time.RFC3339),
			"head": map[string]any{"ref": p.HeadRef, "sha": p.Head, "repo": map[string]any{"full_name": g.repo}},
			"base": map[string]any{"ref": p.BaseRef, "repo": map[string]any{"full_name": g.repo}},
		})
	}
}

func (p Pull) node() map[string]any {
	var stack any
	if p.Stack != nil {
		stack = map[string]any{"number": p.Stack.Number, "baseRefName": p.Stack.Trunk}
	}
	review := map[string]any{"databaseId": 100*p.Number + 1, "state": "APPROVED", "submittedAt": p.ApprovedAt.Format(time.RFC3339Nano),
		"author": map[string]any{"login": "alice"}, "commit": map[string]any{"oid": p.Head}}
	history := maps.Clone(review)
	history["authorCanPushToRepository"] = true
	opinion := review
	histories := []any{history}
	if !p.ChangesRequestedAt.IsZero() {
		opinion = maps.Clone(review)
		opinion["databaseId"] = 100*p.Number + 2
		opinion["state"] = "CHANGES_REQUESTED"
		opinion["submittedAt"] = p.ChangesRequestedAt.Format(time.RFC3339Nano)
		changed := maps.Clone(opinion)
		changed["authorCanPushToRepository"] = true
		histories = append(histories, changed)
	}
	return map[string]any{"number": p.Number, "state": "OPEN", "headRefOid": p.Head, "headRefName": p.HeadRef, "baseRefName": p.BaseRef,
		"isCrossRepository": false, "isDraft": false, "isInMergeQueue": false, "stack": stack, "title": p.Title,
		"labels":                   map[string]any{"nodes": []any{}},
		"latestOpinionatedReviews": map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{opinion}},
		"reviews":                  map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": histories}}
}

type query struct {
	Query     string         `json:"query"`
	Variables map[string]any `json:"variables"`
}

func (g *GitHub) graphQL(w http.ResponseWriter, r *http.Request) {
	var body query
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		g.report("decode a GraphQL request: %v", err)
	}
	owner, _ := body.Variables["owner"].(string)
	name, _ := body.Variables["name"].(string)
	search, _ := body.Variables["query"].(string)
	for _, other := range g.others {
		if owner+"/"+name == other.repo || strings.Contains(search, "repo:"+other.repo+" ") {
			other.mu.Lock()
			defer other.mu.Unlock()
			other.answerGraphQL(w, body)
			return
		}
	}
	g.answerGraphQL(w, body)
}

// nodes returns every pull's GraphQL node, in pull-request number order; the caller holds mu.
func (g *GitHub) nodes() []any {
	numbers := slices.Sorted(maps.Keys(g.pulls))
	nodes := make([]any, len(numbers))
	for i, n := range numbers {
		nodes[i] = g.pulls[n].node()
	}
	return nodes
}

func (g *GitHub) answerGraphQL(w http.ResponseWriter, body query) {
	data := map[string]any{"rateLimit": map[string]any{"cost": 1, "remaining": 4999}}
	var errs []any
	switch {
	case strings.Contains(body.Query, "mergeQueue"):
		data["repository"] = map[string]any{"nameWithOwner": g.repo, "defaultBranchRef": map[string]any{"name": "main", "target": map[string]any{"oid": g.base}},
			"mergeQueue": map[string]any{"entries": map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}}}}
	case strings.Contains(body.Query, "pullRequests(states:OPEN"):
		nodes := g.nodes()
		data["repository"] = map[string]any{"nameWithOwner": g.repo,
			"pullRequests": map[string]any{"pageInfo": map[string]any{"hasNextPage": false, "endCursor": strconv.Itoa(len(nodes))}, "nodes": nodes}}
	case strings.Contains(body.Query, "search("):
		data["search"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": g.nodes()}
	default:
		repository := map[string]any{"nameWithOwner": g.repo}
		for i := 0; ; i++ {
			n, ok := body.Variables[fmt.Sprintf("n%d", i)].(float64)
			if !ok {
				break
			}
			alias := fmt.Sprintf("p%d", i)
			if p, found := g.pulls[int(n)]; found {
				repository[alias] = p.node()
				continue
			}
			repository[alias] = nil
			errs = append(errs, map[string]any{"type": "NOT_FOUND", "message": fmt.Sprintf("Could not resolve to a PullRequest with the number of %d.", int(n)), "path": []any{"repository", alias}})
		}
		data["repository"] = repository
	}
	answer := map[string]any{"data": data}
	if errs != nil {
		answer["errors"] = errs
	}
	g.encode(w, http.StatusOK, answer)
}
