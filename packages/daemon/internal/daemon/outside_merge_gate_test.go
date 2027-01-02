package daemon

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type gateGroups struct {
	Groups []gateGroup `json:"groups"`
}

type gateGroup struct {
	ID      string        `json:"id"`
	PassAt  time.Time     `json:"pass_at"`
	BaseSHA string        `json:"base_sha"`
	Mode    string        `json:"mode"`
	Members []gateMember  `json:"members"`
	LeftOut []gateLeftOut `json:"left_out"`
}

type gateRank struct {
	Known    bool   `json:"known"`
	Unread   string `json:"unread"`
	HasIssue bool   `json:"has_issue"`
	IssueKey string `json:"issue_key"`
}

type gateMember struct {
	Number int      `json:"number"`
	Head   string   `json:"head"`
	Rank   gateRank `json:"rank"`
}

type gateLeftOut struct {
	Number int      `json:"number"`
	Head   string   `json:"head"`
	Rank   gateRank `json:"rank"`
	Reason string   `json:"reason"`
	Check  string   `json:"check"`
	Fact   string   `json:"fact"`
}

func requireGateAdmitsF(r *tasksRig, client *dispatch.HTTPClient, number int, head, base string) string {
	t := r.t
	t.Helper()
	requireGateFailureStands(r, client, head, "before")
	github := newGateGitHub(r, number)
	worker := startGateWorker(r)
	original := slices.Clone(r.dispatch.env)
	started := time.Now()
	r.dispatch.stop()
	db, err := pgx.Connect(t.Context(), r.dispatch.database)
	if err != nil {
		t.Fatalf("connect to the scratch Dispatch database: %v", err)
	}
	t.Cleanup(func() { _ = db.Close(testwait.Context(t)) })
	if _, err := db.Exec(t.Context(), `delete from duty_passes where lease like 'merge-window%'`); err != nil {
		t.Fatalf("clear the merge window's served periods: %v", err)
	}
	r.dispatch.env = append(r.dispatch.env,
		"DISPATCH_GITHUB_API_BASE="+github.url,
		"DISPATCH_APP_ID=1",
		"DISPATCH_MERGE_WINDOW_REPOS="+liveRepo,
		"DISPATCH_MERGE_WINDOW_WORKER_URL="+worker,
		"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=1s",
		"DISPATCH_MERGE_BOT_MODES="+liveRepo+"=print",
		"DISPATCH_MERGE_BOT_GROUP_SIZES="+liveRepo+"=4",
		"DISPATCH_TEST_MERGE_BOT_FAST=1",
	)
	r.dispatch.start()
	group := awaitGateGroup(r, github, db, number, head, base)
	requireGateFailureStands(r, client, head, "after")
	r.dispatch.stop()
	r.dispatch.env = original
	r.dispatch.start()
	t.Logf("the merge bot's gate took F's pull #%d at %s at base %s in group %s (mode %s, pass %s): members %+v, left out %+v; the observation took %s",
		number, head, base, group.ID, group.Mode, group.PassAt.Format(time.RFC3339Nano), group.Members, group.LeftOut,
		time.Since(started).Round(time.Millisecond))
	return group.BaseSHA
}

func requireGateFailureStands(r *tasksRig, client *dispatch.HTTPClient, head, when string) {
	t := r.t
	t.Helper()
	view := readTypedPlan(t, client, r.key)
	for _, set := range view.Checks {
		if set.Repository != liveRepo || set.Head != head || !set.Current {
			continue
		}
		for _, check := range set.Checks {
			if check.ID == attestationCheck && check.State == "no" && check.Reason == "fail" {
				return
			}
		}
	}
	t.Fatalf("F's failed %s result at %s does not stand %s the merge bot's gate reads F: checks %+v", attestationCheck, head, when, view.Checks)
}

func awaitGateGroup(r *tasksRig, github *gateGitHub, db *pgx.Conn, number int, head, base string) gateGroup {
	t := r.t
	t.Helper()
	days := []string{time.Now().UTC().Format(time.DateOnly)}
	var seen []gateGroup
	var taken *gateGroup
	var refused *gateLeftOut
	var waiting []gateLeftOut
	decided := testwait.Holds(outsideMergeGateWait, testwait.Poll, func() bool {
		if day := time.Now().UTC().Format(time.DateOnly); !slices.Contains(days, day) {
			days = append(days, day)
		}
		seen = nil
		for _, day := range days {
			var answer gateGroups
			r.person(http.MethodGet, "/api/v2/merge-bot/groups?repo="+url.QueryEscape(liveRepo)+"&day="+day, nil, http.StatusOK, &answer)
			seen = append(seen, answer.Groups...)
		}
		waiting = nil
		for i, group := range seen {
			if group.BaseSHA != base {
				continue
			}
			for _, member := range group.Members {
				if member.Number == number && member.Head == head {
					taken = &seen[i]
					return true
				}
			}
			for j, left := range group.LeftOut {
				if left.Number != number || left.Head != head {
					continue
				}
				if left.Reason != "fact_not_read" {
					refused = &seen[i].LeftOut[j]
					return true
				}
				waiting = append(waiting, left)
			}
		}
		return false
	})
	switch {
	case refused != nil:
		github.diagnose(db)
		t.Fatalf("the merge bot's gate left F's pull #%d at %s out at base %s: reason %s check %s fact %s (rank %+v)",
			number, head, base, refused.Reason, refused.Check, refused.Fact, refused.Rank)
	case !decided:
		github.diagnose(db)
		t.Fatalf("the merge bot's gate recorded no group holding F's pull #%d at %s at base %s: groups %+v, reads still pending %+v",
			number, head, base, seen, waiting)
	}
	for _, member := range taken.Members {
		if member.Number == number && (!member.Rank.HasIssue || member.Rank.IssueKey != r.key) {
			t.Fatalf("the merge bot's gate took F's pull #%d at %s at base %s without F's issue %s, so it read no issue results: rank %+v",
				number, head, base, r.key, member.Rank)
		}
	}
	return *taken
}

type gateGitHub struct {
	r        *tasksRig
	number   int
	url      string
	forward  *httputil.ReverseProxy
	mu       sync.Mutex
	merges   map[[2]string]string
	runs     []gateCheckRun
	unserved []string
}

type gateCheckRun struct {
	ID                                  int64
	Name, Head, Status, Conclusion      string
	Title, Summary, StartedAt, Finished string
}

type gatePull struct {
	Number    int    `json:"number"`
	ID        int64  `json:"id"`
	State     string `json:"state"`
	UpdatedAt string `json:"updated_at"`
	Head      struct {
		Ref string `json:"ref"`
		SHA string `json:"sha"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
		SHA string `json:"sha"`
	} `json:"base"`
}

func newGateGitHub(r *tasksRig, number int) *gateGitHub {
	t := r.t
	t.Helper()
	target, err := url.Parse(r.githubURL)
	if err != nil {
		t.Fatal(err)
	}
	g := &gateGitHub{r: r, number: number, merges: map[[2]string]string{}, forward: httputil.NewSingleHostReverseProxy(target)}
	g.forward.ModifyResponse = g.claimBody
	server := httptest.NewServer(http.HandlerFunc(g.serve))
	t.Cleanup(func() { testwait.Returns(t, "the gate's GitHub stand-in to return as it closes", server.Close) })
	g.url = server.URL
	return g
}

func (g *gateGitHub) diagnose(db *pgx.Conn) {
	g.mu.Lock()
	defer g.mu.Unlock()
	t := g.r.t
	t.Helper()
	if len(g.unserved) > 0 {
		t.Logf("the gate's GitHub stand-in did not answer: %s", strings.Join(g.unserved, "; "))
	}
	var window string
	if err := db.QueryRow(t.Context(), `select coalesce(jsonb_agg(to_jsonb(w))::text, '') from merge_window_repositories w`).Scan(&window); err != nil {
		window = err.Error()
	}
	t.Logf("merge_window_repositories: %s", window)
	var lines []string
	for line := range strings.Lines(g.r.dispatch.output.String()) {
		if strings.Contains(line, "window") || strings.Contains(line, "merge bot") || strings.Contains(line, "merge gate") {
			lines = append(lines, line)
		}
	}
	t.Logf("scratch Dispatch's merge window lines (%d):\n%s", len(lines), strings.Join(lines[max(0, len(lines)-200):], ""))
}

func (g *gateGitHub) answer(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		g.r.t.Errorf("encode the gate's GitHub answer: %v", err)
	}
}

func (g *gateGitHub) serve(w http.ResponseWriter, req *http.Request) {
	repo := "/repos/" + liveRepo
	path := req.URL.Path
	switch {
	case req.Method == http.MethodGet && path == "/app":
		g.answer(w, http.StatusOK, map[string]any{"id": 1, "slug": "dispatch-scratch"})
	case req.Method == http.MethodGet && path == "/app/hook/deliveries":
		g.answer(w, http.StatusOK, []any{})
	case req.Method == http.MethodGet && path == "/app/installations":
		g.answer(w, http.StatusOK, []any{gateInstallation()})
	case req.Method == http.MethodGet && path == repo+"/installation":
		g.answer(w, http.StatusOK, gateInstallation())
	case req.Method == http.MethodPost && strings.HasPrefix(path, "/app/installations/") && strings.HasSuffix(path, "/access_tokens"):
		g.token(w, req)
	case req.Method == http.MethodPost && path == "/graphql":
		g.graphQL(w, req)
	case req.Method == http.MethodGet && path == repo+"/rules/branches/main":
		g.answer(w, http.StatusOK, []any{})
	case req.Method == http.MethodGet && strings.HasPrefix(path, repo+"/commits/") && strings.HasSuffix(path, "/check-runs"):
		g.checkRuns(w, strings.TrimSuffix(strings.TrimPrefix(path, repo+"/commits/"), "/check-runs"))
	case req.Method == http.MethodPost && path == repo+"/check-runs":
		g.createRun(w, req)
	case (req.Method == http.MethodPatch || req.Method == http.MethodGet) && strings.HasPrefix(path, repo+"/check-runs/"):
		g.run(w, req, strings.TrimPrefix(path, repo+"/check-runs/"))
	case req.Method == http.MethodGet && path == repo+"/actions/workflows/ci.yaml/runs":
		g.ownRuns(w, req)
	case req.Method == http.MethodGet && strings.HasPrefix(path, repo+"/actions/runs/") && strings.HasSuffix(path, "/attempts/1/jobs"):
		g.ownJobs(w, strings.TrimSuffix(strings.TrimPrefix(path, repo+"/actions/runs/"), "/attempts/1/jobs"))
	default:
		g.forward.ServeHTTP(w, req)
	}
}

func gateInstallation() map[string]any {
	return map[string]any{"id": 77, "app_slug": "dispatch-scratch", "account": map[string]any{"login": "acme"},
		"permissions": map[string]string{"contents": "read", "metadata": "read", "pull_requests": "read", "checks": "write",
			"statuses": "read", "actions": "read"}}
}

func (g *gateGitHub) token(w http.ResponseWriter, req *http.Request) {
	var grant struct {
		RepositoryIDs []int64           `json:"repository_ids"`
		Repositories  []string          `json:"repositories"`
		Permissions   map[string]string `json:"permissions"`
	}
	_ = json.NewDecoder(req.Body).Decode(&grant)
	answer := map[string]any{"token": doneByChecksAppToken, "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		"permissions": grant.Permissions}
	if grant.Permissions == nil {
		answer["permissions"] = gateInstallation()["permissions"]
	}
	if slices.Contains(grant.RepositoryIDs, attestationRepositoryID) || slices.Contains(grant.Repositories, "widgets") ||
		slices.Contains(grant.Repositories, liveRepo) {
		answer["repositories"] = []any{map[string]any{"id": attestationRepositoryID, "full_name": liveRepo, "name": "widgets",
			"owner": map[string]any{"login": "acme"}}}
	}
	g.answer(w, http.StatusCreated, answer)
}

func (g *gateGitHub) claimBody(resp *http.Response) error {
	if resp.Request.Method != http.MethodGet || resp.StatusCode != http.StatusOK ||
		resp.Request.URL.Path != fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, g.number) {
		return nil
	}
	data, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return err
	}
	var pull map[string]any
	if json.Unmarshal(data, &pull) == nil && pull["state"] == "open" {
		body, _ := pull["body"].(string)
		if !strings.HasPrefix(body, "Dispatch: ") && !strings.Contains(body, "\nDispatch: ") {
			pull["body"] = strings.TrimLeft(body+"\n\nDispatch: "+g.r.key, "\n")
		}
		if data, err = json.Marshal(pull); err != nil {
			return err
		}
	}
	resp.Body = io.NopCloser(bytes.NewReader(data))
	resp.ContentLength = int64(len(data))
	resp.Header.Set("Content-Length", strconv.Itoa(len(data)))
	return nil
}

func (g *gateGitHub) checkRuns(w http.ResponseWriter, head string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	runs := []any{}
	for _, run := range g.runs {
		if run.Head == head {
			runs = append(runs, run.answer())
		}
	}
	g.answer(w, http.StatusOK, map[string]any{"total_count": len(runs), "check_runs": runs})
}

func (run gateCheckRun) answer() map[string]any {
	answer := map[string]any{"id": run.ID, "name": run.Name, "head_sha": run.Head, "status": run.Status, "app": map[string]any{"id": 1},
		"output": map[string]any{"title": run.Title, "summary": run.Summary}, "started_at": run.StartedAt}
	if run.Conclusion != "" {
		answer["conclusion"] = run.Conclusion
	}
	if run.Finished != "" {
		answer["completed_at"] = run.Finished
	}
	return answer
}

type gateRunWrite struct {
	Name        string `json:"name"`
	HeadSHA     string `json:"head_sha"`
	Status      string `json:"status"`
	Conclusion  string `json:"conclusion"`
	StartedAt   string `json:"started_at"`
	CompletedAt string `json:"completed_at"`
	Output      *struct {
		Title   string `json:"title"`
		Summary string `json:"summary"`
	} `json:"output"`
}

func (run *gateCheckRun) apply(write gateRunWrite) {
	run.Name = cmp.Or(write.Name, run.Name)
	run.Head = cmp.Or(write.HeadSHA, run.Head)
	run.Status = cmp.Or(write.Status, run.Status)
	run.Conclusion = cmp.Or(write.Conclusion, run.Conclusion)
	run.StartedAt = cmp.Or(write.StartedAt, run.StartedAt)
	run.Finished = cmp.Or(write.CompletedAt, run.Finished)
	if write.Output != nil {
		run.Title, run.Summary = write.Output.Title, write.Output.Summary
	}
	if run.Conclusion != "" {
		run.Status = "completed"
	}
}

func (g *gateGitHub) createRun(w http.ResponseWriter, req *http.Request) {
	var write gateRunWrite
	if err := json.NewDecoder(req.Body).Decode(&write); err != nil {
		g.answer(w, http.StatusUnprocessableEntity, map[string]any{"message": "Invalid request"})
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	run := gateCheckRun{ID: int64(9000 + len(g.runs) + 1), Status: "queued", StartedAt: time.Now().UTC().Format(time.RFC3339)}
	run.apply(write)
	g.runs = append(g.runs, run)
	g.answer(w, http.StatusCreated, run.answer())
}

func (g *gateGitHub) run(w http.ResponseWriter, req *http.Request, id string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	i := slices.IndexFunc(g.runs, func(run gateCheckRun) bool { return strconv.FormatInt(run.ID, 10) == id })
	if i < 0 {
		g.answer(w, http.StatusNotFound, map[string]any{"message": "Not Found"})
		return
	}
	if req.Method == http.MethodPatch {
		var write gateRunWrite
		if err := json.NewDecoder(req.Body).Decode(&write); err != nil {
			g.answer(w, http.StatusUnprocessableEntity, map[string]any{"message": "Invalid request"})
			return
		}
		g.runs[i].apply(write)
	}
	g.answer(w, http.StatusOK, g.runs[i].answer())
}

func (g *gateGitHub) ownRun(number int) (gatePull, bool) {
	pulls, err := g.pulls()
	if err != nil {
		g.r.t.Errorf("read the pull requests for their own ci: %v", err)
		return gatePull{}, false
	}
	i := slices.IndexFunc(pulls, func(p gatePull) bool { return p.Number == number && p.State == "open" })
	if i < 0 {
		return gatePull{}, false
	}
	return pulls[i], true
}

func (g *gateGitHub) ownRuns(w http.ResponseWriter, req *http.Request) {
	query := req.URL.Query()
	pull, open := g.ownRun(g.number)
	runs := []any{}
	if open && query.Get("event") == "pull_request" && query.Get("head_sha") == pull.Head.SHA && query.Get("page") != "2" {
		at := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)
		runs = append(runs, map[string]any{"id": 7000 + pull.Number, "run_attempt": 1, "head_sha": pull.Head.SHA,
			"html_url": fmt.Sprintf("https://github.com/%s/actions/runs/%d", liveRepo, 7000+pull.Number), "status": "completed",
			"conclusion": "success", "run_started_at": at, "created_at": at, "updated_at": at, "head_branch": pull.Head.Ref,
			"event": "pull_request", "path": ".github/workflows/ci.yaml", "display_title": "ci",
			"repository": map[string]any{"full_name": liveRepo}, "pull_requests": []any{map[string]any{"number": pull.Number}}})
	}
	g.answer(w, http.StatusOK, map[string]any{"total_count": len(runs), "workflow_runs": runs})
}

func (g *gateGitHub) ownJobs(w http.ResponseWriter, run string) {
	pull, open := g.ownRun(g.number)
	if !open || run != strconv.Itoa(7000+pull.Number) {
		g.answer(w, http.StatusNotFound, map[string]any{"message": "Not Found"})
		return
	}
	at := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)
	g.answer(w, http.StatusOK, map[string]any{"total_count": 1, "jobs": []any{map[string]any{
		"check_run_url": fmt.Sprintf("https://api.github.com/repos/%s/check-runs/%d", liveRepo, 8000+pull.Number),
		"name":          "ci", "head_sha": pull.Head.SHA, "run_attempt": 1, "status": "completed", "conclusion": "success",
		"started_at": at, "completed_at": at,
		"steps": []any{map[string]any{"name": "Build and test", "status": "completed", "conclusion": "success"}}}}})
}

func (g *gateGitHub) pulls() ([]gatePull, error) {
	recorded := httptest.NewRecorder()
	g.r.repo.Handler(recorded, httptest.NewRequest(http.MethodGet, "/repos/"+liveRepo+"/pulls?state=all", nil))
	if recorded.Code != http.StatusOK {
		return nil, fmt.Errorf("the repository listed its pull requests with %d: %s", recorded.Code, recorded.Body)
	}
	var pulls []gatePull
	if err := json.Unmarshal(recorded.Body.Bytes(), &pulls); err != nil {
		return nil, fmt.Errorf("decode the repository's pull requests: %w", err)
	}
	slices.SortFunc(pulls, func(a, b gatePull) int { return a.Number - b.Number })
	return pulls, nil
}

func (g *gateGitHub) node(p gatePull) map[string]any {
	g.r.githubMu.Lock()
	_, merged := g.r.merged[p.Number]
	g.r.githubMu.Unlock()
	state, mergeable := "OPEN", "MERGEABLE"
	switch {
	case merged:
		state, mergeable = "MERGED", "UNKNOWN"
	case p.State != "open":
		state, mergeable = "CLOSED", "UNKNOWN"
	}
	review := map[string]any{"databaseId": 100*p.Number + 1, "state": "APPROVED", "submittedAt": p.UpdatedAt,
		"author": map[string]any{"login": "reviewer", "id": "U_reviewer"}, "commit": map[string]any{"oid": p.Head.SHA}}
	node := map[string]any{"number": p.Number, "fullDatabaseId": strconv.FormatInt(p.ID, 10),
		"repository": map[string]any{"fullDatabaseId": strconv.Itoa(attestationRepositoryID)},
		"state":      state, "updatedAt": p.UpdatedAt, "lastEditedAt": nil,
		"headRefOid": p.Head.SHA, "headRefName": p.Head.Ref, "baseRefName": p.Base.Ref, "baseRefOid": p.Base.SHA,
		"isCrossRepository": false, "isDraft": false, "mergeable": mergeable, "reviewDecision": "APPROVED", "stack": nil,
		"labels":                   map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}},
		"reviewRequests":           map[string]any{"totalCount": 0},
		"latestOpinionatedReviews": map[string]any{"pageInfo": map[string]any{"hasNextPage": false, "endCursor": nil}, "nodes": []any{review}},
	}
	if state != "OPEN" {
		return node
	}
	node["baseRef"] = map[string]any{"target": map[string]any{"oid": p.Base.SHA}}
	node["readinessHead"] = map[string]any{"commit": map[string]any{"oid": p.Head.SHA}, "contexts": map[string]any{
		"totalCount": 0, "pageInfo": map[string]any{"hasNextPage": false, "endCursor": nil}, "nodes": []any{}}}
	merge, err := g.potentialMerge(p.Base.SHA, p.Head.SHA)
	if err != nil {
		g.r.t.Errorf("make the potential merge of #%d (%s) into %s: %v", p.Number, p.Head.SHA, p.Base.SHA, err)
		return node
	}
	node["potentialMergeCommit"] = map[string]any{"oid": merge, "readinessMerge": nil,
		"parents": map[string]any{"nodes": []any{map[string]any{"oid": p.Base.SHA}, map[string]any{"oid": p.Head.SHA}}}}
	return node
}

func (g *gateGitHub) potentialMerge(base, head string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if merge, made := g.merges[[2]string{base, head}]; made {
		return merge, nil
	}
	merge, err := g.r.repo.PreviewMerge(base, head, "1700000000 +0000")
	if err != nil {
		return "", err
	}
	g.merges[[2]string{base, head}] = merge
	return merge, nil
}

func (g *gateGitHub) graphQL(w http.ResponseWriter, req *http.Request) {
	var body struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		g.answer(w, http.StatusBadRequest, map[string]any{"message": "Problems parsing JSON"})
		return
	}
	pulls, err := g.pulls()
	if err != nil {
		g.r.t.Errorf("answer the window's GraphQL read: %v", err)
		g.answer(w, http.StatusBadGateway, map[string]any{"message": err.Error()})
		return
	}
	base := ""
	if head, err := g.r.repo.TryHead("main"); err == nil {
		base = head
	}
	data := map[string]any{"rateLimit": map[string]any{"cost": 1, "remaining": 4999}}
	var errs []any
	switch {
	case strings.Contains(body.Query, "mergeQueue"):
		data["repository"] = map[string]any{"nameWithOwner": liveRepo, "isPrivate": false,
			"defaultBranchRef": map[string]any{"name": "main", "target": map[string]any{"oid": base}},
			"mergeQueue":       map[string]any{"entries": map[string]any{"pageInfo": map[string]any{"hasNextPage": false, "endCursor": nil}, "nodes": []any{}}}}
	case strings.Contains(body.Query, "timelineItems"):
		data["repository"] = map[string]any{"pullRequest": map[string]any{"timelineItems": map[string]any{"nodes": []any{}}}}
	case strings.Contains(body.Query, "pullRequests(states:OPEN"):
		nodes := []any{}
		for _, p := range pulls {
			if p.State == "open" {
				nodes = append(nodes, g.node(p))
			}
		}
		data["repository"] = map[string]any{"nameWithOwner": liveRepo, "pullRequests": map[string]any{"totalCount": len(nodes),
			"pageInfo": map[string]any{"hasNextPage": false, "endCursor": strconv.Itoa(len(nodes))}, "nodes": nodes}}
	case strings.Contains(body.Query, "node(id:"):
		data["node"] = nil
	case strings.Contains(body.Query, "object(oid:"):
		data["repository"] = map[string]any{"object": nil}
	case body.Variables["number"] != nil:
		n, _ := body.Variables["number"].(float64)
		i := slices.IndexFunc(pulls, func(p gatePull) bool { return p.Number == int(n) })
		if i < 0 {
			data["repository"] = map[string]any{"pullRequest": nil}
			break
		}
		data["repository"] = map[string]any{"pullRequest": g.node(pulls[i])}
	default:
		repository := map[string]any{"nameWithOwner": liveRepo}
		for i := 0; ; i++ {
			n, ok := body.Variables[fmt.Sprintf("n%d", i)].(float64)
			if !ok {
				break
			}
			alias := fmt.Sprintf("p%d", i)
			if j := slices.IndexFunc(pulls, func(p gatePull) bool { return p.Number == int(n) }); j >= 0 {
				repository[alias] = g.node(pulls[j])
				continue
			}
			repository[alias] = nil
			errs = append(errs, map[string]any{"type": "NOT_FOUND", "path": []any{"repository", alias},
				"message": fmt.Sprintf("Could not resolve to a PullRequest with the number of %d.", int(n))})
		}
		if len(repository) == 1 {
			g.mu.Lock()
			g.unserved = append(g.unserved, "GraphQL "+strings.Join(strings.Fields(body.Query), " "))
			g.mu.Unlock()
		}
		data["repository"] = repository
	}
	answer := map[string]any{"data": data}
	if errs != nil {
		answer["errors"] = errs
	}
	g.answer(w, http.StatusOK, answer)
}

func startGateWorker(r *tasksRig) string {
	t := r.t
	t.Helper()
	server := filepath.Join(t.TempDir(), "server")
	bare := filepath.Join(server, filepath.FromSlash(liveRepo)+".git")
	if err := os.MkdirAll(filepath.Dir(bare), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(r.repo.Dir(), bare); err != nil {
		t.Fatal(err)
	}
	r.git.Run(r.repo.Dir(), "git", "config", "uploadpack.allowFilter", "true")
	r.git.Run(r.repo.Dir(), "git", "config", "uploadpack.allowAnySHA1InWant", "true")
	binary := testbuild.EnvoyBinary(t, "./cmd/merge-window")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	_ = listener.Close()
	cmd := exec.Command(binary)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "MERGE_WINDOW_LISTEN=" + address,
		"MERGE_WINDOW_GIT_DIR=" + t.TempDir(), "MERGE_WINDOW_ORIGIN=file://" + server, "MERGE_WINDOW_PARALLEL=2"}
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
	served := "http://" + address
	if !testwait.Holds(30*time.Second, 50*time.Millisecond, func() bool {
		resp, err := pollClient.Get(served + "/livez")
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}) {
		t.Fatalf("the conflict worker did not serve %s:\n%s", served, logs.String())
	}
	return served
}
