package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	doneByChecksProject           = "ACME"
	doneByChecksIssue             = "ACME-1"
	doneByChecksTitle             = "The widgets report their merge"
	doneByChecksPull              = 41
	doneByChecksCheck             = "c-after-merge"
	doneByChecksBaseCommit        = "ba5e000000000000000000000000000000000000"
	doneByChecksMergeCommit       = "3e46e00000000000000000000000000000000000"
	doneByChecksLaterCommit       = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
	doneByChecksBranchLaterCommit = "d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5"
	doneByChecksAppToken          = "ghs_done_by_checks_rig"
	doneByChecksRepoNodeID        = "R_kgDOdoneByChecks"
	doneByChecksReadWait          = stepRecordsWait + time.Minute
	doneByChecksOutboxSweep       = time.Second
)

type doneByChecksIssueSpec struct {
	title        string
	verification string
	documents    map[string]string
	number       int
	head         string
	reviewing    bool
	mergedAs     string
	mergedBase   string
}

type doneByChecksRig struct {
	*stepRecordsRig
	standIn                *doneByChecksGitHub
	controllerSession      string
	readAfterDispatchMerge bool
}

func (r *doneByChecksRig) registerController() {
	t := r.t
	t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/controller/secret", api.ControllerSecretRequest{PluginContract: api.DaemonAPIVersion}, true)
	if status != http.StatusOK {
		t.Fatalf("the controller's boot secret = %d %s, want 200", status, body)
	}
	var capability api.ControllerSecretResponse
	if err := json.Unmarshal(body, &capability); err != nil {
		t.Fatalf("decode the controller's boot secret %s: %v", body, err)
	}
	r.controllerSession = "ses_controller_" + randomSuffix(t)
	status, body = r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: capability.Secret, SessionID: r.controllerSession, OmpSessionFile: "/sessions/" + r.controllerSession + ".jsonl",
		AgentID: r.controllerSession, PluginContract: api.DaemonAPIVersion,
	}, false)
	if status != http.StatusOK {
		t.Fatalf("register the controller = %d %s, want 200", status, body)
	}
	var registered api.ControllerRegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		t.Fatalf("decode the controller's registration %s: %v", body, err)
	}
	r.notices.holds(string(claim.ControllerToken(r.project)), r.controllerSession)
	t.Logf("the project's controller is registered as %s (claim %s) and holds its role at the listener", r.controllerSession, registered.ClaimToken)
}

type madeIssue struct {
	createdIssue
	spec string
}

func (r *doneByChecksRig) documents(key string, issue doneByChecksIssueSpec) {
	r.t.Helper()
	names := make([]string, 0, len(issue.documents))
	for name := range issue.documents {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		r.person(http.MethodPost, "/api/v1/issues/"+key+"/artifacts", map[string]string{"name": name, "content": issue.documents[name]}, http.StatusCreated, nil)
	}
	if issue.verification != "" {
		r.person(http.MethodPost, "/api/v1/issues/"+key+"/artifacts",
			map[string]string{"name": "verification.md", "content": issue.verification}, http.StatusCreated, nil)
	}
}

func (r *doneByChecksRig) seedIssue(issue doneByChecksIssueSpec, created madeIssue) {
	t := r.t
	t.Helper()
	ctx := context.Background()
	pull := stepRecordsPullRequest(r.key, issue.number)
	pull.HeadSHA = issue.head
	r.seed(created.Rank, created.LastSeq, created.spec)
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if issue.reviewing {
			seeded, err := r.records.Issue(ctx, tx, r.key)
			if err != nil || seeded == nil {
				return fmt.Errorf("read the seeded %s: %v", r.key, err)
			}
			seeded.Title, seeded.Status, seeded.DispatchStatus = issue.title, "needs_review", "needs_review"
			if _, err := seedIssueAt(ctx, tx, r.records, *seeded, phase.Reviewing); err != nil {
				return err
			}
		}
		return r.records.PutPullRequest(ctx, tx, pull)
	}); err != nil {
		t.Fatalf("seed %s: %v", r.key, err)
	}
	if !issue.reviewing {
		return
	}
	reviewer := r.token(claim.RoleReviewer)
	if _, err := r.st.AdmitClaim(ctx, supervise.Claim{
		Token: reviewer, Project: r.project, Tree: r.key, Issue: r.key, Role: claim.RoleReviewer,
		Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)),
	}); err != nil {
		t.Fatalf("record the reviewer's unfinished launch on %s: %v", r.key, err)
	}
	writePrompt(t, r.cfg, reviewer)
}

func (r *doneByChecksRig) walk(step string, run func()) {
	r.t.Helper()
	run()
	r.t.Logf("the walk: %s done; the daemon's state route shows %s in %s", step, r.key, r.d.state().Issues[r.key].Phase)
}

func (r *doneByChecksRig) relaunched(c *stepClaimant) {
	t := r.t
	t.Helper()
	launch := lastLaunch(t, r.rt, c.token)
	c.attach(launch)
	t.Logf("the daemon launched %s again (%q resumed); its pane comes up in session %s", c.token, launch.ResumeSessionFile, c.session)
}

func (r *doneByChecksRig) awaitProcessed(source, event string) time.Time {
	t := r.t
	t.Helper()
	var processedAt time.Time
	if !testwait.Holds(stepRecordsWait, 20*time.Millisecond, func() bool {
		err := r.st.Pool().QueryRow(context.Background(),
			"select processed_at from processed_events where source = $1 and event_id = $2", source, event).Scan(&processedAt)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("read the processed event %s of %s: %v", event, source, err)
		}
		return err == nil
	}) {
		t.Fatalf("the daemon wrote no processed_events row of %s event %s within %s", source, event, stepRecordsWait)
	}
	return processedAt
}

func (r *doneByChecksRig) record(verdict, commit string) string {
	r.t.Helper()
	return r.recordCheck(doneByChecksCheck, verdict, commit)
}

func (r *doneByChecksRig) recordCheck(check, verdict, commit string) string {
	t := r.t
	t.Helper()
	tester, ok := r.claims[r.token(claim.RoleTester)]
	if !ok {
		t.Fatalf("no tester of %s registered before its result", r.key)
	}
	status, answer := r.agent(http.MethodPost, "/api/v1/issues/"+r.key+"/results", map[string]any{
		"actor": map[string]string{"kind": "session", "id": tester.session}, "check": check,
		"verdict": verdict, "commit": commit, "surface": "cli", "run": "go test ./internal/widgets/", "observed": "the widgets reported " + verdict,
		"negative_control": "a widget built broken fails go test ./internal/widgets/",
	})
	if status != http.StatusCreated {
		t.Fatalf("record a %s of %s at %s = %d %s, want 201", verdict, check, commit, status, answer)
	}
	var recorded struct {
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	}
	if err := json.Unmarshal(answer, &recorded); err != nil || recorded.Result.ID == "" {
		t.Fatalf("decode the recorded result %s: %v", answer, err)
	}
	t.Logf("recorded a %s of %s of %s at %s as the tester (%s): result %s", verdict, check, r.key, commit, tester.session, recorded.Result.ID)
	return recorded.Result.ID
}

func (r *doneByChecksRig) issueRow(issue string) record.Issue {
	r.t.Helper()
	return recordOf(r.t, r.st.Pool(), r.records, issue)
}

func (r *doneByChecksRig) dispatchStatus(issue string) (string, error) {
	var shown struct {
		Status string `json:"status"`
	}
	err := r.personRead("/api/v1/issues/"+issue, &shown)
	return shown.Status, err
}

func (r *doneByChecksRig) controllerNotices(kind string) []listenerPublish {
	r.t.Helper()
	var got []listenerPublish
	for _, published := range r.notices.acceptedOn(notify.RoleTopicPrefix + string(claim.ControllerToken(r.project))) {
		var payload record.Notice
		if err := json.Unmarshal([]byte(published.Payload), &payload); err != nil {
			r.t.Fatalf("decode the controller notice %q: %v", published.Payload, err)
		}
		if string(payload.Kind) == kind {
			published.Payload = payload.Reason
			got = append(got, published)
		}
	}
	return got
}

func (r *doneByChecksRig) editDocument(issue string, c *stepClaimant, name, content string) (int, []byte) {
	t := r.t
	t.Helper()
	slug := strings.ReplaceAll(name, ".", "-")
	var current struct {
		Token string `json:"token"`
	}
	if err := r.personRead("/api/v1/issues/"+issue+"/artifacts/"+slug+"/text", &current); err != nil || current.Token == "" {
		t.Fatalf("read the token of %s of %s: %v", name, issue, err)
	}
	return r.agent(http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]any{
		"name": name, "content": content, "actor": map[string]string{"kind": "session", "id": c.session},
		"precondition": map[string]string{"document": current.Token},
	})
}

type doneByChecksGitHub struct {
	*rigGitHubCore
	options      doneByChecksGitHubOptions
	pulls        map[int]*doneByChecksPullRequest
	opened       []int
	seenRequests []string
	pullReviews  githubReviews
}

type doneByChecksGitHubOptions struct {
	base, pullTitle, repositoryID string
	repository                    string
	pullLabels                    []any
	pullAge                       time.Duration
	timeline                      bool
}

type doneByChecksPullRequest struct {
	rigGitHubPull
	removals []doneByChecksRemoval
	prose    *doneByChecksPullProse
}

type doneByChecksPullProse struct {
	title, body string
}

type doneByChecksRemoval struct {
	at   time.Time
	head string
}

func newDoneByChecksGitHub(t *testing.T) *doneByChecksGitHub {
	t.Helper()
	return newDoneByChecksGitHubWith(t, doneByChecksGitHubOptions{
		base: doneByChecksBaseCommit, pullTitle: doneByChecksTitle, repositoryID: doneByChecksRepoNodeID,
		pullLabels: []any{map[string]any{"name": "non-task"}},
	})
}

func newDoneByChecksGitHubWith(t *testing.T, options doneByChecksGitHubOptions) *doneByChecksGitHub {
	t.Helper()
	if options.repository == "" {
		options.repository = liveRepo
	}
	g := &doneByChecksGitHub{
		rigGitHubCore: newRigGitHubCore(t, options.base),
		options:       options,
		pulls:         map[int]*doneByChecksPullRequest{},
	}
	repo := "/repos/" + options.repository
	routes := http.NewServeMux()
	g.registerRoutes(routes, repo)
	routes.HandleFunc("GET "+repo, g.repository)
	routes.HandleFunc("GET "+repo+"/pulls", g.pullsRoute)
	routes.HandleFunc("GET "+repo+"/pulls/{number}", g.pullRequestRoute)
	routes.HandleFunc("GET "+repo+"/pulls/{number}/commits", g.pullCommits)
	routes.HandleFunc("GET "+repo+"/pulls/{number}/reviews", g.reviews)
	routes.HandleFunc("POST "+repo+"/pulls/{number}/reviews", g.reviews)
	routes.HandleFunc("GET "+repo+"/commits/{sha}/pulls", g.commitPulls)
	routes.HandleFunc("GET "+repo+"/git/trees/{sha}", g.tree)
	handle := routes.ServeHTTP
	if options.timeline {
		routes.HandleFunc("GET "+repo+"/commits/{sha}/check-runs", func(w http.ResponseWriter, r *http.Request) {
			t.Errorf("github stand-in: %s %s %s: Dispatch takes CI only from its own CI record, and asks GitHub for no check runs",
				standInCaller(r), r.Method, r.URL.RequestURI())
			g.write(w, http.StatusGone, map[string]string{"message": "the stand-in serves no check runs"})
		})
		routes.HandleFunc("POST /graphql", g.timeline)
	} else {
		routes.HandleFunc("POST /graphql", g.graphql)
		g.requests = &rigGitHubRequests{}
		handle = func(w http.ResponseWriter, r *http.Request) {
			g.mu.Lock()
			g.seenRequests = append(g.seenRequests, standInCaller(r)+" "+r.Method+" "+r.URL.Path)
			g.mu.Unlock()
			answered := &doneByChecksStatus{ResponseWriter: w, status: http.StatusOK}
			routes.ServeHTTP(answered, r)
			t.Logf("github stand-in: %s %s %s answered %d", standInCaller(r), r.Method, r.URL.RequestURI(), answered.status)
		}
	}
	g.url = githubtest.Server(t, githubtest.Spec{Handle: handle})
	return g
}

type doneByChecksStatus struct {
	http.ResponseWriter
	status int
}

func (a *doneByChecksStatus) WriteHeader(status int) {
	a.status = status
	a.ResponseWriter.WriteHeader(status)
}

func (g *doneByChecksGitHub) requestsSince(from int) ([]string, int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.seenRequests[from:]), len(g.seenRequests)
}

func (g *doneByChecksGitHub) repository(w http.ResponseWriter, _ *http.Request) {
	answer := map[string]any{"full_name": g.options.repository, "default_branch": "main", "private": false}
	if g.options.repositoryID != "" {
		answer["node_id"] = g.options.repositoryID
	}
	g.write(w, http.StatusOK, answer)
}

func (g *doneByChecksGitHub) open(number int, branch, head string) {
	g.openOn(number, branch, head, "main")
}

func (g *doneByChecksGitHub) openOn(number int, branch, head, base string) {
	g.putRigPull(number, branch, head, base, false)
}

func (g *doneByChecksGitHub) putRigPull(number int, branch, head, base string, closed bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now().Add(-g.options.pullAge)
	if _, held := g.refs[base]; !held {
		g.refs[base] = g.refs["main"]
	}
	parent, held := g.refs[branch]
	if !held || parent == head {
		parent = g.refs[base]
	}
	g.parents[head] = []string{parent}
	g.refs[branch] = head
	g.pulls[number] = &doneByChecksPullRequest{rigGitHubPull: rigGitHubPull{number: number, branch: branch, head: head, base: base, openedAt: now, updatedAt: now, repository: g.options.repository, closed: closed}}
	g.opened = append(g.opened, number)
}

func (g *doneByChecksGitHub) seedRigBasePull(base record.PullRequest) {
	g.putRigPull(base.Number, base.Branch, base.HeadSHA, base.Base, base.State == record.PullRequestClosed)
}

func (g *doneByChecksGitHub) merge(number int, commit string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	pull, held := g.pulls[number]
	if !held || pull.merged || pull.closed {
		g.t.Fatalf("GitHub merged pull request #%d, which is not open", number)
	}
	now := time.Now()
	g.parents[commit] = []string{g.refs[pull.base], pull.head}
	g.refs[pull.base] = commit
	pull.merged, pull.merge, pull.mergedAt, pull.updatedAt = true, commit, now, now
	return commit
}

func (g *doneByChecksGitHub) commitOnMain(commit string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.parents[commit] = []string{g.refs["main"]}
	g.refs["main"] = commit
	return commit
}

func (g *doneByChecksGitHub) pullRequest(number int) (doneByChecksPullRequest, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	pull, held := g.pulls[number]
	if !held {
		return doneByChecksPullRequest{}, false
	}
	return *pull, true
}

func (g *doneByChecksGitHub) head(branch string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.refs[branch]
}

func (g *doneByChecksGitHub) thePullRequest(r *http.Request) (doneByChecksPullRequest, bool) {
	number, err := strconv.Atoi(r.PathValue("number"))
	if err != nil {
		return doneByChecksPullRequest{}, false
	}
	return g.pullRequest(number)
}

func (g *doneByChecksGitHub) pullAnswer(pull *doneByChecksPullRequest) map[string]any {
	answer := pull.answer(g.options.pullTitle, g.options.pullLabels)
	if pull.prose != nil {
		answer["title"], answer["body"] = pull.prose.title, pull.prose.body
	}
	answer["base"].(map[string]any)["sha"] = g.refs[pull.base]
	return answer
}

func (g *doneByChecksGitHub) pullsRoute(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	if page := query.Get("page"); page != "" && page != "1" {
		g.write(w, http.StatusOK, []any{})
		return
	}
	state := query.Get("state")
	if state == "" {
		state = "open"
	}
	_, branch, named := strings.Cut(query.Get("head"), ":")
	g.mu.Lock()
	listed := []any{}
	for _, number := range g.opened {
		pull := g.pulls[number]
		closed := pull.closed || pull.merged
		if state == "open" && closed || state == "closed" && !closed || named && pull.branch != branch {
			continue
		}
		listed = append(listed, g.pullAnswer(pull))
	}
	g.mu.Unlock()
	g.write(w, http.StatusOK, listed)
}

func (g *doneByChecksGitHub) pullRequestRoute(w http.ResponseWriter, r *http.Request) {
	pull, held := g.thePullRequest(r)
	if !held {
		g.write(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
		return
	}
	g.mu.Lock()
	answer := g.pullAnswer(&pull)
	g.mu.Unlock()
	g.write(w, http.StatusOK, answer)
}

func (g *doneByChecksGitHub) pullCommits(w http.ResponseWriter, r *http.Request) {
	pull, held := g.thePullRequest(r)
	if !held {
		g.write(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
		return
	}
	at := pull.openedAt.UTC().Format(time.RFC3339)
	g.write(w, http.StatusOK, []any{map[string]any{"sha": pull.head, "commit": map[string]any{
		"message": g.options.pullTitle, "author": map[string]any{"date": at}, "committer": map[string]any{"date": at},
	}}})
}

func (g *doneByChecksGitHub) reviews(w http.ResponseWriter, r *http.Request) {
	if _, held := g.thePullRequest(r); !held {
		g.write(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
		return
	}
	g.pullReviews.serve(w, r)
}

func (g *doneByChecksGitHub) commitPulls(w http.ResponseWriter, r *http.Request) {
	sha := r.PathValue("sha")
	g.mu.Lock()
	listed := []any{}
	for _, number := range g.opened {
		if pull := g.pulls[number]; sha == pull.head || pull.merged && sha == pull.merge {
			listed = append(listed, g.pullAnswer(pull))
		}
	}
	g.mu.Unlock()
	g.write(w, http.StatusOK, listed)
}

func (g *doneByChecksGitHub) tree(w http.ResponseWriter, r *http.Request) {
	sha := r.PathValue("sha")
	g.mu.Lock()
	_, held := g.parents[sha]
	g.mu.Unlock()
	if !held {
		g.write(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
		return
	}
	g.write(w, http.StatusOK, map[string]any{"sha": sha, "tree": []any{}, "truncated": false})
}

func (g *doneByChecksGitHub) timeline(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		g.write(w, http.StatusBadRequest, map[string]string{"message": "cannot read the query"})
		return
	}
	var asked struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	if err := json.Unmarshal(body, &asked); err != nil || !strings.Contains(asked.Query, "timelineItems") {
		g.writeGraphQLPull(w, nil)
		return
	}
	number := 0
	switch asked := asked.Variables["number"].(type) {
	case float64:
		number = int(asked)
	case string:
		number, _ = strconv.Atoi(asked)
	}
	pull, held := g.pullRequest(number)
	if !held {
		g.writeGraphQLPull(w, nil)
		return
	}
	nodes := make([]any, 0, len(pull.removals))
	for _, removal := range pull.removals {
		nodes = append(nodes, map[string]any{
			"__typename": "RemovedFromMergeQueueEvent", "createdAt": removal.at.UTC().Format(time.RFC3339),
			"beforeCommit": map[string]any{"oid": removal.head},
		})
	}
	g.writeGraphQLPull(w, map[string]any{"timelineItems": map[string]any{
		"nodes": nodes, "pageInfo": map[string]any{"hasPreviousPage": false, "startCursor": nil},
	}})
}

func (g *doneByChecksGitHub) writeGraphQLPull(w http.ResponseWriter, pull any) {
	g.write(w, http.StatusOK, map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": pull}}})
}

func (g *doneByChecksGitHub) graphql(w http.ResponseWriter, r *http.Request) {
	if standInCaller(r) != "daemon" {
		g.noRoute(w, r)
		return
	}
	var sent struct {
		Query     string `json:"query"`
		Variables struct {
			RepositoryID string `json:"repositoryId"`
			Name         string `json:"name"`
			BeforeOID    string `json:"beforeOid"`
			AfterOID     string `json:"afterOid"`
			Force        bool   `json:"force"`
		} `json:"variables"`
	}
	if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
		g.write(w, http.StatusBadRequest, map[string]any{"message": "Problems parsing JSON"})
		return
	}
	if !strings.Contains(sent.Query, "updateRefs") {
		g.writeGraphQLPull(w, nil)
		return
	}
	if sent.Variables.RepositoryID != g.options.repositoryID {
		g.write(w, http.StatusOK, map[string]any{"errors": []any{map[string]any{"message": "Could not resolve to a Repository with the id " + sent.Variables.RepositoryID}}})
		return
	}
	if why := g.updateRefsMove(sent.Variables.Name, sent.Variables.BeforeOID, sent.Variables.AfterOID, sent.Variables.Force); why != "" {
		g.write(w, http.StatusOK, map[string]any{"errors": []any{map[string]any{"message": why}}})
		return
	}
	g.write(w, http.StatusOK, map[string]any{"data": map[string]any{"updateRefs": map[string]any{"clientMutationId": nil}}})
}

func (g *doneByChecksGitHub) updateRefsMove(ref, before, after string, force bool) string {
	branch, isBranch := strings.CutPrefix(ref, "refs/heads/")
	if !isBranch {
		return "Could not resolve to a Ref with the name " + ref
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	tip, held := g.refs[branch]
	if !held {
		return "Could not resolve to a Ref with the name " + ref
	}
	if _, known := g.parents[after]; !known {
		return "Could not resolve to a GitObjectID with the oid " + after
	}
	if tip != before {
		return "The ref " + ref + " is at " + tip + " and not at " + before
	}
	if !force && !g.holds(after, tip) {
		return "Updating the ref " + ref + " is not a fast forward"
	}
	g.setRef(branch, after, "updateRefs", "daemon")
	return ""
}
