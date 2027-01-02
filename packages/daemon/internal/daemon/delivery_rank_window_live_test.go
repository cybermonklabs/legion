//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const rankWindowCheck = "merge-window"

type rankWindow struct {
	t      *testing.T
	repo   string
	git    fixturegit.Runner
	server string
	work   string
	base   string
	github *rankWindowGitHub
}

func (w *rankWindow) origin() {
	t := w.t
	root := t.TempDir()
	if w.server == "" {
		w.server = filepath.Join(root, "server")
	}
	bare := filepath.Join(w.server, filepath.FromSlash(w.repo)+".git")
	if err := os.MkdirAll(filepath.Dir(bare), 0o700); err != nil {
		t.Fatal(err)
	}
	w.git = fixturegit.Isolated(t, root).With("GIT_ALLOW_PROTOCOL=file", "GIT_AUTHOR_NAME=Delivery rank", "GIT_AUTHOR_EMAIL=rank@example.test",
		"GIT_COMMITTER_NAME=Delivery rank", "GIT_COMMITTER_EMAIL=rank@example.test")
	w.git.Run(root, fixturegit.InitBare(bare, "main")...)
	w.git.Run(bare, "git", "config", "uploadpack.allowFilter", "true")
	w.git.Run(bare, "git", "config", "uploadpack.allowAnySHA1InWant", "true")
	w.work = filepath.Join(root, "work")
	w.git.Run(root, fixturegit.InitWorkTree(w.work, "main")...)
	w.git.Run(w.work, "git", "remote", "add", "origin", "file://"+bare)
	w.base = w.commit("", "main: the widgets", map[string]string{"s.txt": "base\n", "README": "widgets\n"})
	w.git.Run(w.work, "git", "push", "--quiet", "origin", w.base+":refs/heads/main")
}

func (w *rankWindow) commit(parent, message string, files map[string]string) string {
	if parent != "" {
		w.git.Run(w.work, "git", "checkout", "--quiet", "--detach", parent)
	}
	for name, content := range files {
		path := filepath.Join(w.work, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			w.t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			w.t.Fatal(err)
		}
	}
	w.git.Run(w.work, "git", "add", "-A")
	w.git.Run(w.work, "git", "commit", "--quiet", "-m", message)
	sha := w.git.Run(w.work, "git", "rev-parse", "HEAD")
	w.git.Run(w.work, "git", "push", "--quiet", "origin", sha+":refs/fixture/"+sha)
	return sha
}

func (w *rankWindow) startWorker() string {
	t := w.t
	binary := testbuild.EnvoyBinary(t, "./cmd/merge-window")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	listener.Close()
	cmd := exec.Command(binary)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "MERGE_WINDOW_LISTEN=" + address,
		"MERGE_WINDOW_GIT_DIR=" + t.TempDir(), "MERGE_WINDOW_ORIGIN=file://" + w.server, "MERGE_WINDOW_PARALLEL=2"}
	logs := &syncBuffer{}
	cmd.Stdout, cmd.Stderr = logs, logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	t.Cleanup(func() {
		_ = cmd.Process.Signal(os.Interrupt)
		select {
		case <-exited:
		case <-time.After(15 * time.Second):
			_ = cmd.Process.Kill()
			testwait.Receive(t, "the conflict worker to exit after its kill", exited)
		}
		if t.Failed() {
			t.Logf("conflict worker log:\n%s", logs.String())
		}
	})
	url := "http://" + address
	if !testwait.Holds(30*time.Second, 50*time.Millisecond, func() bool {
		resp, err := pollClient.Get(url + "/livez")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}) {
		t.Fatalf("the conflict worker did not serve %s:\n%s", url, logs.String())
	}
	return url
}

type rankWindowPull struct {
	Number                        int
	Head, HeadRef, BaseRef, Title string
	Body                          string
	ApprovedAt                    time.Time
	fields                        map[string]any
}

type rankCheckRun struct {
	ID                               int64
	Head, Conclusion, Title, Summary string
	ExternalID                       string
	CompletedAt                      time.Time
}

// rankCheckWrite is one create (POST) or update (PATCH) of a check run, in the order the stand-in
// took it: the run's name, head and id, and the conclusion and title the write left it with.
type rankCheckWrite struct {
	Name, Head, Method, Conclusion, Title string
	ID                                    int64
	At                                    time.Time
}

type rankWindowGitHub struct {
	t             *testing.T
	mu            sync.Mutex
	repo          string
	repoID        int
	others        []*rankWindowGitHub
	base          string
	requiredCheck string
	pulls         map[int]rankWindowPull
	reviewNodes   map[string]map[string]any
	dismissalRead func(string)
	runs          []rankCheckRun
	nextRun       int64
	unserved      []string
	// verification, set by the stack part statesWriterStack, makes the stand-in take
	// `Dispatch verification` runs, kept apart from the window's runs in verificationRuns.
	verification     bool
	verificationRuns []rankCheckRun
	writes           []rankCheckWrite
	// The stack part statesMergeQueueStack and the merge group cases set these
	// (check_states_live_merge_groups_queue_test.go): mergeQueue adds the merge_queue rule to the
	// branch rules, queue is the merge queue's entries, answered queuePage at a time when set,
	// reads logs the reads the reconcile-read watch tells apart, branches adds pushed branches to
	// the branch listings, and loseCreate answers the next `Dispatch verification` create at a
	// head 502 after taking it.
	mergeQueue bool
	queue      []rankQueueEntry
	queuePage  int
	reads      []rankWindowRead
	branches   map[string]string
	loseCreate map[string]bool
}

func newRankWindowGitHub(t *testing.T, repo, base string) *rankWindowGitHub {
	t.Helper()
	g := &rankWindowGitHub{t: t, repo: repo, repoID: 1, base: base, pulls: map[int]rankWindowPull{}, nextRun: 1000}
	t.Cleanup(func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		if t.Failed() && len(g.unserved) > 0 {
			t.Logf("fake GitHub answered 404 to: %s", strings.Join(g.unserved, "; "))
		}
	})
	return g
}

func (g *rankWindowGitHub) put(p rankWindowPull) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pulls[p.Number] = p
}

func (g *rankWindowGitHub) created(head string) []rankCheckRun {
	g.mu.Lock()
	defer g.mu.Unlock()
	var runs []rankCheckRun
	for _, run := range g.runs {
		if run.Head == head {
			runs = append(runs, run)
		}
	}
	return runs
}

func (g *rankWindowGitHub) encode(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		g.t.Errorf("encode the fake GitHub's answer: %v", err)
	}
}

func (g *rankWindowGitHub) serve(w http.ResponseWriter, r *http.Request) {
	repo := "/repos/" + g.repo
	path := r.URL.Path
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, other := range g.others {
		if path == "/repos/"+other.repo || strings.HasPrefix(path, "/repos/"+other.repo+"/") {
			other.serve(w, r)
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
		rules := []any{map[string]any{"type": "required_status_checks",
			"parameters": map[string]any{"required_status_checks": []any{
				map[string]any{"context": g.requiredCheck}, map[string]any{"context": rankWindowCheck},
			}}}}
		if g.mergeQueue {
			rules = append(rules, rankMergeQueueRule)
		}
		g.noteRead(rankReadRules, "")
		g.encode(w, http.StatusOK, rules)
	case r.Method == http.MethodGet && g.branches != nil && (path == repo+"/branches" || strings.HasPrefix(path, repo+"/git/matching-refs/heads/")):
		g.encode(w, http.StatusOK, g.branchesAnswer(path, repo))
	case r.Method == http.MethodGet && g.mergeQueue && strings.HasPrefix(path, repo+"/actions/workflows/") && !strings.HasSuffix(path, "/runs"):
		g.encode(w, http.StatusOK, rankWorkflowState(strings.TrimPrefix(path, repo+"/actions/workflows/")))
	case r.Method == http.MethodGet && strings.HasPrefix(path, repo+"/commits/") && strings.HasSuffix(path, "/check-runs"):
		head := strings.TrimSuffix(strings.TrimPrefix(path, repo+"/commits/"), "/check-runs")
		g.checkRuns(w, r, head)
	case r.Method == http.MethodPost && path == repo+"/check-runs":
		var run struct {
			Name, Status, Conclusion string
			HeadSHA                  string `json:"head_sha"`
			ExternalID               string `json:"external_id"`
			Output                   struct{ Title, Summary string }
			CompletedAt              time.Time `json:"completed_at"`
		}
		err := json.NewDecoder(r.Body).Decode(&run)
		verification := g.verification && run.Name == statesVerificationCheck
		if err != nil || (run.Name != rankWindowCheck && !verification) {
			g.t.Errorf("the window created a check run that is not %s: %+v (%v)", rankWindowCheck, run, err)
		}
		g.nextRun++
		created := rankCheckRun{ID: g.nextRun, Head: run.HeadSHA, Conclusion: run.Conclusion, Title: run.Output.Title,
			Summary: run.Output.Summary, ExternalID: run.ExternalID, CompletedAt: run.CompletedAt}
		name := rankWindowCheck
		if verification {
			name = statesVerificationCheck
			g.verificationRuns = append(g.verificationRuns, created)
		} else {
			g.runs = append(g.runs, created)
		}
		g.writes = append(g.writes, rankCheckWrite{Name: name, Head: run.HeadSHA, Method: r.Method, ID: g.nextRun,
			Conclusion: run.Conclusion, Title: run.Output.Title, At: time.Now()})
		if verification && g.dropAnswer(run.HeadSHA) {
			g.encode(w, http.StatusBadGateway, map[string]any{"message": "the stand-in took this create and lost its answer"})
			return
		}
		g.encode(w, http.StatusCreated, map[string]any{"id": g.nextRun})
	case r.Method == http.MethodPatch && strings.HasPrefix(path, repo+"/check-runs/"):
		id, _ := strconv.ParseInt(strings.TrimPrefix(path, repo+"/check-runs/"), 10, 64)
		var patch struct {
			Status, Conclusion string
			Output             struct{ Title, Summary string }
		}
		_ = json.NewDecoder(r.Body).Decode(&patch)
		if i := slices.IndexFunc(g.verificationRuns, func(run rankCheckRun) bool { return run.ID == id }); i >= 0 {
			g.verificationRuns[i].Title, g.verificationRuns[i].Summary = patch.Output.Title, patch.Output.Summary
			if patch.Conclusion != "" {
				g.verificationRuns[i].Conclusion = patch.Conclusion
			}
			g.writes = append(g.writes, rankCheckWrite{Name: statesVerificationCheck, Head: g.verificationRuns[i].Head, Method: r.Method,
				ID: id, Conclusion: g.verificationRuns[i].Conclusion, Title: patch.Output.Title, At: time.Now()})
			g.encode(w, http.StatusOK, map[string]any{"id": id})
			return
		}
		i := slices.IndexFunc(g.runs, func(run rankCheckRun) bool { return run.ID == id })
		if i < 0 {
			g.encode(w, http.StatusNotFound, map[string]any{"message": "Not Found"})
			return
		}
		g.runs[i].Title, g.runs[i].Summary = patch.Output.Title, patch.Output.Summary
		g.writes = append(g.writes, rankCheckWrite{Name: rankWindowCheck, Head: g.runs[i].Head, Method: r.Method, ID: id,
			Conclusion: g.runs[i].Conclusion, Title: patch.Output.Title, At: time.Now()})
		g.encode(w, http.StatusOK, map[string]any{"id": id})
	case r.Method == http.MethodGet && strings.HasPrefix(path, repo+"/pulls/"):
		g.pull(w, strings.TrimPrefix(path, repo+"/pulls/"))
	default:
		g.unserved = append(g.unserved, r.Method+" "+r.URL.RequestURI())
		g.encode(w, http.StatusNotFound, map[string]any{"message": "Not Found"})
	}
}

// checkRuns answers the runs at head: the `Dispatch verification` runs where the read names that
// check, else the window's runs. An unnamed read answers the window's runs alone, as before the
// writer's stack part, so no CI read of another case sees the writer's runs.
func (g *rankWindowGitHub) checkRuns(w http.ResponseWriter, r *http.Request, head string) {
	source, name := g.runs, rankWindowCheck
	if r.URL.Query().Get("check_name") == statesVerificationCheck {
		source, name = g.verificationRuns, statesVerificationCheck
	}
	var runs []rankCheckRun
	for _, run := range source {
		if run.Head == head {
			runs = append(runs, run)
		}
	}
	if r.URL.Query().Get("filter") == "latest" && len(runs) > 0 {
		latest := runs[0]
		for _, run := range runs[1:] {
			if run.CompletedAt.After(latest.CompletedAt) || run.CompletedAt.Equal(latest.CompletedAt) && run.ID > latest.ID {
				latest = run
			}
		}
		runs = []rankCheckRun{latest}
	}
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	start := min(max(page-1, 0)*100, len(runs))
	end := min(start+100, len(runs))
	answer := []any{}
	for _, run := range runs[start:end] {
		answer = append(answer, map[string]any{"id": run.ID, "name": name, "head_sha": head, "status": "completed",
			"conclusion": run.Conclusion, "completed_at": run.CompletedAt, "app": map[string]any{"id": 1},
			"external_id": run.ExternalID, "output": map[string]any{"title": run.Title, "summary": run.Summary}})
	}
	g.encode(w, http.StatusOK, map[string]any{"total_count": len(runs), "check_runs": answer})
}

func (g *rankWindowGitHub) pull(w http.ResponseWriter, rest string) {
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
			"number": n, "title": p.Title, "body": p.Body, "html_url": fmt.Sprintf("https://github.com/%s/pull/%d", g.repo, n),
			"state": "open", "merged": false, "updated_at": p.ApprovedAt.Format(time.RFC3339),
			"head": map[string]any{"ref": p.HeadRef, "sha": p.Head, "repo": map[string]any{"full_name": g.repo}},
			"base": map[string]any{"ref": p.BaseRef, "repo": map[string]any{"full_name": g.repo}},
		})
	}
}

func (p rankWindowPull) node() map[string]any {
	review := map[string]any{"databaseId": 100*p.Number + 1, "state": "APPROVED", "submittedAt": p.ApprovedAt.Format(time.RFC3339Nano),
		"author": map[string]any{"login": "alice"}, "commit": map[string]any{"oid": p.Head}}
	history := maps.Clone(review)
	history["authorCanPushToRepository"] = true
	node := map[string]any{"number": p.Number, "state": "OPEN", "updatedAt": p.ApprovedAt.Format(time.RFC3339Nano),
		"headRefOid": p.Head, "headRefName": p.HeadRef, "baseRefName": p.BaseRef,
		"isCrossRepository": false, "isDraft": false, "isInMergeQueue": false, "mergeable": "MERGEABLE",
		"reviewDecision": "APPROVED", "stack": nil, "title": p.Title,
		"labels":                   map[string]any{"nodes": []any{}},
		"latestOpinionatedReviews": map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{review}},
		"reviews":                  map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{history}}}
	maps.Copy(node, p.fields)
	return node
}

type rankWindowQuery struct {
	Query     string         `json:"query"`
	Variables map[string]any `json:"variables"`
}

func (g *rankWindowGitHub) graphQL(w http.ResponseWriter, r *http.Request) {
	var body rankWindowQuery
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		g.t.Errorf("decode a GraphQL request: %v", err)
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

func (g *rankWindowGitHub) answerGraphQL(w http.ResponseWriter, body rankWindowQuery) {
	numbers := make([]int, 0, len(g.pulls))
	for n := range g.pulls {
		numbers = append(numbers, n)
	}
	slices.Sort(numbers)
	nodes := make([]any, 0, len(numbers))
	for _, n := range numbers {
		if node := g.pulls[n].node(); node["state"] == "OPEN" {
			nodes = append(nodes, node)
		}
	}
	data := map[string]any{"rateLimit": map[string]any{"cost": 1, "remaining": 4999}}
	var errs []any
	switch {
	case strings.Contains(body.Query, "mergeQueue"):
		data["repository"] = g.queueAnswer(body)
	case strings.Contains(body.Query, "pullRequests(states:OPEN"):
		if strings.Contains(body.Query, "reviewRequests") {
			g.noteRead(rankReadCensus, "")
		}
		data["repository"] = map[string]any{"nameWithOwner": g.repo,
			"pullRequests": map[string]any{"totalCount": len(nodes), "pageInfo": map[string]any{"hasNextPage": false, "endCursor": strconv.Itoa(len(nodes))}, "nodes": nodes}}
	case strings.Contains(body.Query, "search("):
		data["search"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": nodes}
	case strings.Contains(body.Query, "node(id:$id)"):
		id, _ := body.Variables["id"].(string)
		node := g.reviewNodes[id]
		data["node"] = node
		if g.dismissalRead != nil && node["state"] == "DISMISSED" {
			g.dismissalRead(id)
		}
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
