//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	statesPublishedGroup      = "published-state"
	statesPublishedFrontStack = "published-front"

	// Dispatch's duty.LeaseNamespace, in a module whose internal packages this one cannot import.
	statesLeaseNamespace int32 = 0x4C4F4F50

	statesGraphPath     = "the task graph"
	statesDeliveredPath = "delivered work"

	statesPublishedManual = "m1"
)

func init() {
	registerStatesStack(statesPublishedFrontStack, startStatesPublishedFront)
	registerStatesCase(statesCase{
		Name: statesPublishedGroup, Order: 30, Bound: 20 * time.Minute, Repo: liveRepo,
		Stack: []string{statesPublishedFrontStack}, Run: (*statesProof).publishedStates,
	})
}

type statesCloseAsk struct {
	path, issue, id string
	revision        int64
	read            string
	status          int
	outcome, code   string
	reason          string
}

func (a statesCloseAsk) String() string {
	return fmt.Sprintf("%s asked with key %s at revision %d after it read %s; answered %d %s %s",
		a.path, a.id, a.revision, a.read, a.status, a.outcome, a.code)
}

type statesCloseAskKey struct{}

type statesPublishedFront struct {
	url string

	mu       sync.Mutex
	upstream *url.URL
	planted  map[string]bool
	results  map[string]int
	read     map[string][]statesFrontRead
	closes   []*statesCloseAsk
	pairs    map[string]*statesClosePair
}

type statesFrontRead struct {
	at       time.Time
	snapshot dispatch.WorkflowSnapshot
}

type statesClosePair struct {
	arrived map[string]bool
	all     chan struct{}
}

func startStatesPublishedFront(r *statesProof) {
	front := &statesPublishedFront{planted: map[string]bool{}, results: map[string]int{},
		read: map[string][]statesFrontRead{}, pairs: map[string]*statesClosePair{}}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(req *httputil.ProxyRequest) {
			front.mu.Lock()
			upstream := front.upstream
			front.mu.Unlock()
			req.SetURL(upstream)
			req.Out.Header.Set("Accept-Encoding", "identity")
		},
		ModifyResponse: front.answered,
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if issue, route := statesIssueRoute(req.URL.Path); req.Method == http.MethodPost && route == "close" {
			ask, err := front.asked(issue, req)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			req = req.WithContext(context.WithValue(req.Context(), statesCloseAskKey{}, ask))
			front.meet(req.Context(), ask)
		}
		proxy.ServeHTTP(w, req)
	}))
	r.t.Cleanup(server.Close)
	front.url = server.URL
	r.front = front
	r.dispatchEnv = append(r.dispatchEnv, "DISPATCH_PROOF_ORIGINS="+front.url)
}

func (f *statesPublishedFront) forward(base string) error {
	upstream, err := url.Parse(base)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.upstream = upstream
	return nil
}

func statesIssueRoute(path string) (issue, route string) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) != 5 || parts[0] != "api" || parts[2] != "issues" {
		return "", ""
	}
	return parts[3], parts[4]
}

func (f *statesPublishedFront) asked(issue string, req *http.Request) (*statesCloseAsk, error) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	req.Body = io.NopCloser(bytes.NewReader(body))
	var request dispatch.CloseRequest
	if err := json.Unmarshal(body, &request); err != nil {
		return nil, err
	}
	ask := &statesCloseAsk{path: statesDeliveredPath, issue: issue, id: request.RequestID, revision: request.ExpectedRevision, read: "no workflow"}
	if request.RequestID == uuid.NewSHA1(closeRequestNamespace, fmt.Appendf(nil, "task/%s/%d", issue, request.ExpectedRevision)).String() {
		ask.path = statesGraphPath
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if reads := f.read[issue]; len(reads) > 0 {
		last := reads[len(reads)-1].snapshot
		ask.read = fmt.Sprintf("revision %d, status %s, checks %s", last.Revision, last.Status, statesSetLines(last.Checks))
	}
	f.closes = append(f.closes, ask)
	return ask, nil
}

// The first close would end the issue before the other path asks or the fixture labels it, so a paired issue's requests wait for both.
func (f *statesPublishedFront) meet(ctx context.Context, ask *statesCloseAsk) {
	pair := f.arrive(ask.issue, ask.path)
	if pair == nil {
		return
	}
	select {
	case <-pair.all:
	case <-ctx.Done():
	}
}

func (f *statesPublishedFront) arrive(issue, what string) *statesClosePair {
	f.mu.Lock()
	defer f.mu.Unlock()
	pair := f.pairs[issue]
	if pair != nil && !pair.arrived[what] {
		pair.arrived[what] = true
		if len(pair.arrived) == 3 {
			close(pair.all)
		}
	}
	return pair
}

func (f *statesPublishedFront) answered(res *http.Response) error {
	issue, route := statesIssueRoute(res.Request.URL.Path)
	ask, closing := res.Request.Context().Value(statesCloseAskKey{}).(*statesCloseAsk)
	workflowRead := res.Request.Method == http.MethodGet && route == "workflow"
	results := res.Request.Method == http.MethodGet && (route == "results" || route == "checks")
	if !closing && !workflowRead && !results {
		return nil
	}
	body, err := io.ReadAll(res.Body)
	if err != nil {
		return err
	}
	_ = res.Body.Close()
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case closing:
		var answer struct {
			Outcome string `json:"outcome"`
			Code    string `json:"code"`
			Error   string `json:"error"`
		}
		if err := json.Unmarshal(body, &answer); err != nil {
			return fmt.Errorf("decode Dispatch's answer to a close request: %w", err)
		}
		ask.status, ask.outcome, ask.code, ask.reason = res.StatusCode, answer.Outcome, answer.Code, answer.Error
	case workflowRead && res.StatusCode == http.StatusOK:
		var snapshot dispatch.WorkflowSnapshot
		if err := json.Unmarshal(body, &snapshot); err != nil {
			return fmt.Errorf("decode the workflow of %s: %w", issue, err)
		}
		f.read[issue] = append(f.read[issue], statesFrontRead{at: time.Now(), snapshot: snapshot})
	case results && f.planted[issue]:
		f.results[issue]++
		if res.StatusCode == http.StatusOK {
			var answer any
			if err := json.Unmarshal(body, &answer); err != nil {
				return fmt.Errorf("decode the results of %s: %w", issue, err)
			}
			statesPlantPass(answer)
			if body, err = json.Marshal(answer); err != nil {
				return err
			}
		}
	}
	res.Body = io.NopCloser(bytes.NewReader(body))
	res.ContentLength = int64(len(body))
	res.Header.Set("Content-Length", strconv.Itoa(len(body)))
	return nil
}

func statesPlantPass(value any) {
	switch value := value.(type) {
	case []any:
		for _, item := range value {
			statesPlantPass(item)
		}
	case map[string]any:
		if _, answers := value["answer"].(string); answers {
			value["answer"] = dispatch.PassStandsYes
			delete(value, "reason")
		}
		for _, item := range value {
			statesPlantPass(item)
		}
	}
}

func (f *statesPublishedFront) plant(issue string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.planted[issue] = true
}

func (f *statesPublishedFront) pair(issue string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pairs[issue] = &statesClosePair{arrived: map[string]bool{}, all: make(chan struct{})}
}

func (f *statesPublishedFront) closesOf(issue string) []statesCloseAsk {
	f.mu.Lock()
	defer f.mu.Unlock()
	var asks []statesCloseAsk
	for _, ask := range f.closes {
		if ask.issue == issue {
			asks = append(asks, *ask)
		}
	}
	return asks
}

func (f *statesPublishedFront) readsSince(issue string, from time.Time) []statesFrontRead {
	f.mu.Lock()
	defer f.mu.Unlock()
	var reads []statesFrontRead
	for _, read := range f.read[issue] {
		if !read.at.Before(from) {
			reads = append(reads, read)
		}
	}
	return reads
}

func (f *statesPublishedFront) resultReads(issue string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.results[issue]
}

func statesSetLines(sets []dispatch.WorkflowCheckSet) string {
	if len(sets) == 0 {
		return "no set"
	}
	lines := make([]string, 0, len(sets))
	for _, set := range sets {
		var checks []string
		for _, check := range set.Checks {
			checks = append(checks, strings.TrimSpace(check.ID+" "+check.State+" "+check.Reason))
		}
		lines = append(lines, fmt.Sprintf("[%s] at %.12s (current: %t)", strings.Join(checks, ", "), set.Head, set.Current))
	}
	return strings.Join(lines, "; ")
}

func statesAskLines(asks []statesCloseAsk) string {
	if len(asks) == 0 {
		return "none"
	}
	lines := make([]string, 0, len(asks))
	for _, ask := range asks {
		lines = append(lines, ask.String())
	}
	return strings.Join(lines, "; ")
}

type statesPublishedRun struct {
	*statesProof
	client  *dispatch.HTTPClient
	number  int
	merging *statesPublishedIssue
	refused *statesPublishedIssue
}

type statesPublishedIssue struct {
	*statesIssue
	team  string
	pull  statesPull
	filed time.Time
}

type statesPublishedLaunch struct {
	task, attempt string
	binding       report.Binding
}

func (r *statesProof) publishedStates() {
	started := time.Now()
	fmt.Printf("== %s\n", statesPublishedGroup)
	c := &statesPublishedRun{statesProof: r, client: r.statesDaemonClient("published-fixture")}
	base, err := strconv.ParseInt(randomSuffix(r.t)[:5], 16, 64)
	if err != nil {
		r.t.Fatal(err)
	}
	c.number = int(base) + 2_000_000
	statesRunIDs = max(statesRunIDs, int64(c.number)*100)
	recordOutboxWrites(r.t, r.st.Pool())
	main := headCommit(statesPublishedGroup, "main")
	r.github.mu.Lock()
	r.github.main = main
	r.github.mu.Unlock()
	if _, err := r.dispatchDB.Exec(r.t.Context(), `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now()) on conflict do nothing`, liveRepo, main); err != nil {
		r.t.Fatalf("record the default branch of %s in Dispatch's database: %v", liveRepo, err)
	}
	failed := len(r.failed)
	for _, row := range []struct {
		name string
		run  func()
	}{
		{"failure-told-once", c.failureToldOnce},
		{"pass-readies-the-merger", c.passReadiesTheMerger},
		{"unread-scope-holds-the-merger", c.unreadScopeHoldsTheMerger},
		{"tester-decides-without-ci", c.testerDecidesWithoutCI},
		{"no-close-while-a-check-holds", c.noCloseWhileACheckHolds},
		{"both-paths-ask-once-it-passes", c.bothPathsAskOnceItPasses},
		{"dispatch-refuses-without-a-set", c.dispatchRefusesWithoutASet},
		{"the-architect-asks-again", c.theArchitectAsksAgain},
	} {
		r.row(row.name, row.run)
	}
	if len(r.failed) != failed {
		fmt.Printf("FAIL %s: the rows %s failed\n", statesPublishedGroup, strings.Join(r.failed[failed:], ", "))
		return
	}
	fmt.Printf("ok %s (%ds)\n", statesPublishedGroup, int(time.Since(started).Seconds()))
}

func (c *statesPublishedRun) create(title string, reviewed bool, checks string) *statesPublishedIssue {
	var created struct {
		Key string `json:"key"`
	}
	c.dispatch.user(http.MethodPost, "/api/v1/issues",
		map[string]any{"project": c.cfg.Project, "title": title, "repo": liveRepo, "force": true}, http.StatusCreated, &created)
	if created.Key == "" {
		c.t.Fatalf("Dispatch created the issue %q with no key", title)
	}
	c.front.plant(created.Key)
	c.dispatch.user(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"status": "in_progress"}, http.StatusOK, nil)
	c.number++
	issue := &statesPublishedIssue{team: uuid.NewString(), filed: time.Now(), statesIssue: &statesIssue{
		key: created.Key, title: title, number: c.number, branch: claim.IssueBranch(created.Key)}}
	var verification struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	c.dispatch.user(http.MethodPost, "/api/v1/issues/"+issue.key+"/artifacts",
		map[string]any{"name": "verification.md", "content": checks}, http.StatusCreated, &verification)
	for _, document := range []string{c.dispatch.issue(issue.key).PrimaryArtifactID, verification.Artifact.ID} {
		c.dispatch.user(http.MethodPost, "/api/v1/artifacts/"+document+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated, nil)
	}
	issue.pull = issue.pullAt(issue.head("opened"), time.Now())
	issue.pull.id, issue.pull.body = int64(issue.number)+10_000_000, statesClaim(issue.key)
	c.github.pull(issue.pull)
	c.listener.post("pull_request", pullRequestHook("opened", issue.pull, ""))
	c.appWait("pull-opened", func() (bool, string) {
		var state, head, key string
		err := c.dispatchDB.QueryRow(context.Background(), `select state, head_sha, coalesce(issue_key, '')
			from pull_request_heads where lower(repo) = lower($1) and number = $2`, liveRepo, issue.number).Scan(&state, &head, &key)
		return err == nil && state == "open" && head == issue.pull.head && key == issue.key,
			fmt.Sprintf("#%d = %q %q %q (%v), want open at %s for %s", issue.number, state, head, key, err, issue.pull.head, issue.key)
	})
	tasks := []dispatch.WorkflowTask{
		{ID: "work", Role: "implementer", Type: "implementation", Agent: "implementer", Needs: []string{}, Merges: new(true),
			Repository: liveRepo, PullRequest: issue.number},
		{ID: "check", Role: "tester", Type: "testing", Agent: "tester", Needs: []string{"work"}, Attests: []string{"work"}, Merges: new(false)},
	}
	if reviewed {
		tasks = append(tasks, dispatch.WorkflowTask{ID: "review", Role: "reviewer", Type: "review", Agent: "reviewer",
			Needs: []string{"work"}, Attests: []string{"work"}, Merges: new(false)})
	}
	if _, err := c.client.PutTaskPlan(c.t.Context(), issue.key, workflow.PlanID(issue.key, 1),
		dispatch.TaskPlanWrite{Generation: 1, Source: "default", Group: "owner", Tasks: tasks}); err != nil {
		c.fail("published-fixture", "write the plan of %s: %v", issue.key, err)
	}
	c.note("filed %s %q with its pull request #%d open at %.12s; the fixture's team %s holds its tasks",
		issue.key, title, issue.number, issue.pull.head, issue.team)
	return issue
}

func (c *statesPublishedRun) snapshot(issue *statesPublishedIssue) dispatch.WorkflowSnapshot {
	snapshot, err := c.client.WorkflowSnapshot(c.t.Context(), issue.key)
	if err != nil {
		c.fail("published-fixture", "read the workflow of %s: %v", issue.key, err)
	}
	return snapshot
}

func statesSlotOf(snapshot dispatch.WorkflowSnapshot, task string) dispatch.WorkflowTaskSlot {
	for _, slot := range snapshot.Tasks {
		if slot.ID == task {
			return slot
		}
	}
	return dispatch.WorkflowTaskSlot{}
}

func (c *statesPublishedRun) launch(issue *statesPublishedIssue, task string) statesPublishedLaunch {
	launched := statesPublishedLaunch{task: task, binding: report.Binding{TeamRun: issue.team, BindingID: uuid.NewString(),
		Session: "published-" + uuid.NewString(), Repository: liveRepo, Revision: issue.pull.head, PullRequest: issue.number}}
	c.appWait("published-fixture", func() (bool, string) {
		slot := statesSlotOf(c.snapshot(issue), task)
		var err error
		if slot.Ready {
			_, err = c.client.TakeTask(c.t.Context(), issue.key, slot.Key,
				dispatch.TaskTake{TeamRun: issue.team, RequestID: uuid.NewString(), ReadinessRevision: slot.ReadinessRevision})
		} else if slot.Attempt != "" && slot.LaunchReady {
			launched.attempt, launched.binding.AgentKey, launched.binding.ReadinessRevision = slot.Attempt, slot.Role, slot.ReadinessRevision
			if _, err = c.client.ConfirmTaskLaunch(c.t.Context(), issue.key, slot.Attempt, 1, launched.binding); err == nil {
				return true, ""
			}
		}
		if err != nil && !dispatchRefusalIs(err, http.StatusConflict, "RUN_REPORT_CONFLICT") {
			c.fail("published-fixture", "start the %s of %s: %v", task, issue.key, err)
		}
		return false, fmt.Sprintf("the slot of %s's %s is %+v (%v), want its launch confirmed", issue.key, task, slot, err)
	})
	return launched
}

func (c *statesPublishedRun) report(issue *statesPublishedIssue, launched statesPublishedLaunch) {
	facts := report.Facts{Summary: "The " + launched.task + " of " + issue.key + " is complete.", Commit: issue.pull.head}
	if report.HandoffPhase(launched.binding.AgentKey) != "" {
		facts.Body = `{}`
	}
	if launched.task == "work" {
		facts.PullRequest = &report.ResultPullRequest{Repository: liveRepo, Number: issue.number}
	} else {
		facts.Verdict = "pass"
	}
	if _, err := c.client.SubmitRunReport(c.t.Context(), issue.key, launched.attempt, report.Submission{
		Launch: 1, BindingID: launched.binding.BindingID, Session: launched.binding.Session, Facts: facts,
	}); err != nil {
		c.fail("published-fixture", "report the %s of %s: %v", launched.task, issue.key, err)
	}
}

func (c *statesPublishedRun) complete(issue *statesPublishedIssue, tasks ...string) {
	for _, task := range tasks {
		launched := c.launch(issue, task)
		c.report(issue, launched)
		c.appWait("published-fixture", func() (bool, string) {
			attempt, _ := taskAttemptOf(c.snapshot(issue), launched.attempt)
			return attempt.PassStands, fmt.Sprintf("the reported %s of %s decided %q (its pass stands: %t)", task, issue.key, attempt.Decision, attempt.PassStands)
		})
	}
}

func (c *statesPublishedRun) adopt(issue *statesPublishedIssue, architect bool) time.Time {
	ctx := c.t.Context()
	listed := c.dispatch.issue(issue.key)
	if _, err := c.st.OpenTreeLifecycle(ctx, c.project, issue.key, treelifecycle.AuthorityWorkflow); err != nil {
		c.t.Fatalf("open the lifecycle of %s: %v", issue.key, err)
	}
	engine := workflow.New(c.records, engineConfig(c.cfg, "", nil), quietLogger(), workflowtest.Core)
	if err := seedTransact(ctx, c.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		seeded := record.Issue{Key: issue.key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: issue.key,
			Project: c.cfg.Project, Title: issue.title, Phase: phase.Admitted, Generation: 1, Status: "in_progress",
			DispatchStatus: "in_progress", Rank: listed.Rank, LastDispatchSeq: listed.LastSeq, HandedOver: true}
		if err := c.records.PutStanding(ctx, tx, seeded, record.PhaseCopy{Phase: phase.Admitted}); err != nil {
			return err
		}
		if err := c.admit(ctx, tx, issue.key); err != nil {
			return err
		}
		if !architect {
			return nil
		}
		opened := engine.OpenFact(ctx)
		if err := engine.StartArchitect(opened, tx, seeded); err != nil {
			return err
		}
		return engine.SettleFact(opened, tx)
	}); err != nil {
		c.t.Fatalf("record %s with the daemon: %v", issue.key, err)
	}
	labelled := time.Now()
	c.dispatch.user(http.MethodPatch, "/api/v1/issues/"+issue.key, map[string]any{"labels": []string{"legion"}}, http.StatusOK, nil)
	c.front.arrive(issue.key, "label")
	c.awaitDaemonRead(issue, labelled)
	c.note("recorded %s with the daemon and gave it the label legion; the daemon then read its workflow", issue.key)
	return labelled
}

func (c *statesPublishedRun) awaitDaemonRead(issue *statesPublishedIssue, from time.Time) {
	c.appWait("daemon-read", func() (bool, string) {
		return slices.ContainsFunc(c.front.readsSince(issue.key, from), func(read statesFrontRead) bool { return read.snapshot.Labeled }),
			fmt.Sprintf("the daemon read no labelled workflow of %s since %s", issue.key, from.UTC().Format("15:04:05.000"))
	})
}

func (c *statesPublishedRun) postRun(issue *statesPublishedIssue, conclusion string) {
	run := nextRun("completed", conclusion, time.Now().Add(-time.Minute))
	c.github.holds(issue.pull.head, run)
	c.listener.post("check_run", checkRunHook("completed", issue.pull, issue.pull.head, run))
	c.completeSuite(issue.pull, issue.pull.head, run)
	c.note("posted %s's run %d at %.12s with the conclusion %s", statesCIJob, run.id, issue.pull.head, conclusion)
}

func (c *statesPublishedRun) runCI(issue *statesPublishedIssue, conclusion, state string) {
	c.postRun(issue, conclusion)
	c.appWait("published", func() (bool, string) {
		got, reason, ciCase, held := c.publishedState(issue.key, "k3", issue.pull.head)
		return held && got == state && ciCase == conclusion,
			fmt.Sprintf("Dispatch publishes k3 at %.12s as %q (%s/%s, held %t), want %s on %s", issue.pull.head, got, reason, ciCase, held, state, conclusion)
	})
}

func (c *statesPublishedRun) failAndFix(issue *statesPublishedIssue) {
	c.runCI(issue, "failure", "no")
	c.complete(issue, "work", "check")
	c.note("the fix that Dispatch opened for the failed run was reported at the same head, and the tester passed again")
}

func (c *statesPublishedRun) merge(issue *statesPublishedIssue) {
	issue.pull.updatedAt, issue.pull.state, issue.pull.merged = time.Now(), "closed", true
	issue.pull.mergedAt, issue.pull.mergeCommit = issue.pull.updatedAt, headCommit(issue.pull.head, "merge")
	c.github.pull(issue.pull)
	c.listener.post("pull_request", pullRequestHook("closed", issue.pull, ""))
	c.appWait("merged", func() (bool, string) {
		pulls := c.snapshot(issue).PullRequests
		return len(pulls) == 1 && pulls[0].State == "merged" && pulls[0].Protected, fmt.Sprintf("%s has the pull requests %+v", issue.key, pulls)
	})
	c.complete(issue, "generated/retro/1/default/work")
	c.appWait("delivered", func() (bool, string) {
		snapshot := c.snapshot(issue)
		undelivered := slices.DeleteFunc(slices.Clone(snapshot.Tasks), func(slot dispatch.WorkflowTaskSlot) bool {
			attempt, held := taskAttemptOf(snapshot, slot.Attempt)
			return slot.Cancelled || held && (attempt.Delivered || attempt.PassStands)
		})
		return len(undelivered) == 0, fmt.Sprintf("%s has the undelivered slots %+v", issue.key, undelivered)
	})
	c.note("merged #%d as %.12s; every task of %s, its retro too, is done", issue.number, issue.pull.mergeCommit, issue.key)
}

// holdSettler takes the lease under which Dispatch settles the issue's check states, so its set outlives the merge.
func (c *statesPublishedRun) holdSettler(issue *statesPublishedIssue) (release func()) {
	conn, err := c.dispatchDB.Acquire(c.t.Context())
	if err != nil {
		c.t.Fatalf("take a connection to Dispatch's database: %v", err)
	}
	name := "check-states:" + issue.key
	c.appWait("settler-lease", func() (bool, string) {
		var held bool
		err := conn.QueryRow(c.t.Context(), `select pg_try_advisory_lock($1, hashtext($2))`, statesLeaseNamespace, name).Scan(&held)
		return held, fmt.Sprintf("the lease %s is held by Dispatch (%v)", name, err)
	})
	var once sync.Once
	return func() {
		once.Do(func() {
			defer conn.Release()
			if _, err := conn.Exec(context.Background(), `select pg_advisory_unlock($1, hashtext($2))`, statesLeaseNamespace, name); err != nil {
				c.t.Errorf("free the lease %s: %v", name, err)
			}
		})
	}
}

func statesMergerReady(snapshot dispatch.WorkflowSnapshot) bool {
	return slices.ContainsFunc(snapshot.Tasks, func(slot dispatch.WorkflowTaskSlot) bool {
		return strings.HasPrefix(slot.Key, "generated/merger/") && !slot.Cancelled && (slot.Ready || slot.Attempt != "")
	})
}

func (c *statesPublishedRun) mergerStaysUnready(assertion string, issue *statesPublishedIssue, also func() string) {
	var broken string
	if testwait.Holds(statesHold, 500*time.Millisecond, func() bool {
		if snapshot := c.snapshot(issue); statesMergerReady(snapshot) {
			broken = fmt.Sprintf("the merger of %s is ready with checks %s", issue.key, statesSetLines(snapshot.Checks))
		} else if also != nil {
			broken = also()
		}
		return broken != ""
	}) {
		c.fail(assertion, "%s", broken)
	}
	c.note("for %s the merger of %s stayed unready with checks %s", statesHold, issue.key, statesSetLines(c.snapshot(issue).Checks))
}

func (c *statesPublishedRun) awaitMerger(issue *statesPublishedIssue) {
	c.appWait("merger-ready", func() (bool, string) {
		snapshot := c.snapshot(issue)
		return statesMergerReady(snapshot), fmt.Sprintf("%s has the slots %+v with checks %s", issue.key, snapshot.Tasks, statesSetLines(snapshot.Checks))
	})
	c.note("the merger of %s is ready with checks %s", issue.key, statesSetLines(c.snapshot(issue).Checks))
}

func (c *statesPublishedRun) awaitRetro(issue *statesPublishedIssue) {
	c.appWait("retro-runs", func() (bool, string) {
		snapshot := c.snapshot(issue)
		return slices.ContainsFunc(snapshot.Attempts, func(attempt dispatch.WorkflowAttempt) bool {
			return attempt.Definition.Role == string(claim.RoleRetro) && attempt.Current && attempt.Report == nil && len(attempt.Launches) > 0
		}), fmt.Sprintf("%s has the slots %+v, want the daemon to run its retro", issue.key, snapshot.Tasks)
	})
	c.note("the daemon runs the retro of %s beside its open pull request", issue.key)
}

func (c *statesPublishedRun) failureNotices(issue *statesPublishedIssue) []string {
	return textRows(c.t, c.st.Pool(), `select payload->>'role' || ': ' || split_part(payload->>'body', E'\n', 1) from outbox_written
		where issue = $1 and kind = 'role_message' and payload->>'body' like 'The CI job for check%' order by id`, issue.key)
}

func (c *statesPublishedRun) failureNotice(issue *statesPublishedIssue) string {
	implementer, err := claim.NewToken(c.project, issue.key, claim.RoleImplementer)
	if err != nil {
		c.t.Fatal(err)
	}
	return fmt.Sprintf("%s: The CI job for check %q failed for %s#%d at %s.", implementer, "k3", liveRepo, issue.number, issue.pull.head)
}

func (c *statesPublishedRun) awaitNotice(issue *statesPublishedIssue) {
	want := []string{c.failureNotice(issue)}
	c.appWait("failure-notice", func() (bool, string) {
		got := c.failureNotices(issue)
		return slices.Equal(got, want), fmt.Sprintf("the daemon wrote the failure notices %q, want %q", got, want)
	})
	c.note("the daemon wrote one failure notice: %s", want[0])
}

func (c *statesPublishedRun) toldOnce(issue *statesPublishedIssue) func() string {
	return func() string {
		if got := c.failureNotices(issue); len(got) != 1 {
			return fmt.Sprintf("the daemon wrote %d failure notices of %s, want the first alone: %q", len(got), issue.key, got)
		}
		return ""
	}
}

func (c *statesPublishedRun) onlyPublishedStateRead(issue *statesPublishedIssue) {
	if reads := c.front.resultReads(issue.key); reads != 0 {
		c.fail("results-reads", "the daemon asked Dispatch's results routes %d times about %s, want none", reads, issue.key)
	}
	var reads []statesLoggedRequest
	for _, request := range c.github.readsOf(issue.pull.head, issue.filed) {
		if request.maker == statesMakerDaemon {
			reads = append(reads, request)
		}
	}
	if len(reads) != 0 {
		c.fail("github-reads", "the daemon asked GitHub for CI at %.12s: %s", issue.pull.head, requestLines(reads))
	}
	c.note("the daemon asked neither Dispatch's results routes about %s nor GitHub about CI at %.12s", issue.key, issue.pull.head)
}

func (c *statesPublishedRun) failureToldOnce() {
	issue := c.create("A failed run is told once and holds the merger", false, statesCIVerification)
	c.complete(issue, "work", "check")
	c.adopt(issue, false)
	c.awaitRetro(issue)
	c.runCI(issue, "failure", "no")
	c.awaitNotice(issue)
	c.complete(issue, "work", "check")
	c.note("the fix that Dispatch opened for the failed run was reported at the same head, and the tester passed again")
	c.mergerStaysUnready("merger-unready", issue, c.toldOnce(issue))
	restarted := time.Now()
	c.d.stop()
	rebindHeldPorts(c.t, &c.cfg)
	c.startDaemon()
	c.awaitDaemonRead(issue, restarted)
	c.note("restarted the daemon, which read the workflow of %s again", issue.key)
	c.mergerStaysUnready("told-once-after-restart", issue, c.toldOnce(issue))
	c.onlyPublishedStateRead(issue)
	c.merging = issue
}

func (c *statesPublishedRun) passReadiesTheMerger() {
	issue := c.merging
	if issue == nil {
		c.fail("published-fixture", "the row before this one left no issue whose failed check alone holds its merger")
	}
	c.runCI(issue, "success", "yes")
	c.awaitMerger(issue)
	if got := c.toldOnce(issue)(); got != "" {
		c.fail("failure-notice", "%s", got)
	}
	c.onlyPublishedStateRead(issue)
}

func (c *statesPublishedRun) unreadScopeHoldsTheMerger() {
	issue := c.create("A set that is not current, or whose scope is unread, holds the merger", true, statesCIVerification)
	c.complete(issue, "work", "check")
	c.runCI(issue, "success", "yes")
	release := c.holdSettler(issue)
	defer release()
	exec := func(statement string) {
		if tag, err := c.dispatchDB.Exec(c.t.Context(), statement, issue.key); err != nil || tag.RowsAffected() != 1 {
			c.fail("published-fixture", "%s: %v (%d rows)", statement, err, tag.RowsAffected())
		}
	}
	exec(`update check_state_serials set basis_owed = pg_current_xact_id() where issue_key = $1`)
	c.complete(issue, "review")
	if snapshot := c.snapshot(issue); len(snapshot.Checks) != 1 || snapshot.Checks[0].Current || snapshot.Checks[0].Checks[0].State != "yes" {
		c.fail("not-current", "%s has checks %s, want k3 yes in a set that is not current", issue.key, statesSetLines(snapshot.Checks))
	}
	c.mergerStaysUnready("not-current", issue, nil)
	exec(`insert into check_state_pull_scope_owed (issue_key, generation) values ($1, pg_current_xact_id())`)
	exec(`update check_state_serials set basis_owed = null where issue_key = $1`)
	if snapshot := c.snapshot(issue); len(snapshot.Checks) != 1 || !snapshot.Checks[0].Current {
		c.fail("scope-unread", "%s has checks %s, want a current set whose scope alone is owed", issue.key, statesSetLines(snapshot.Checks))
	}
	c.mergerStaysUnready("scope-unread", issue, nil)
	release()
	c.awaitMerger(issue)
}

func (c *statesPublishedRun) testerDecidesWithoutCI() {
	for _, verdict := range []string{"pass", "fail"} {
		issue := c.create("A tester's other evidence decides "+verdict, false, statesCIVerification+"\n"+statesDoneCheck(statesPublishedManual, "before_merge", "", ""))
		c.complete(issue, "work")
		tester := c.launch(issue, "check")
		c.adopt(issue, false)
		c.runCI(issue, "failure", "no")
		c.awaitNotice(issue)
		c.report(issue, tester)
		c.awaitDecision(issue, tester, string(report.TaskWaiting))
		c.dispatch.user(http.MethodPost, "/api/v1/issues/"+issue.key+"/results", map[string]any{
			"check": statesPublishedManual, "commit": issue.pull.head, "verdict": verdict, "surface": "cli",
			"run": "check " + statesPublishedManual, "observed": "observed " + verdict, "negative_control": "a broken check fails",
		}, http.StatusCreated, nil)
		c.awaitDecision(issue, tester, verdict)
		c.mergerStaysUnready("fix-pending", issue, func() string {
			snapshot := c.snapshot(issue)
			fix, held := taskAttemptOf(snapshot, statesSlotOf(snapshot, "work").Attempt)
			if !held || fix.FixCheck == "" || fix.Report != nil {
				return fmt.Sprintf("the work of %s stands at %+v, want the fix that Dispatch opened for k3, not yet reported", issue.key, fix)
			}
			if asks := c.front.closesOf(issue.key); len(asks) != 0 {
				return fmt.Sprintf("the daemon asked to close %s while its fix is pending: %s", issue.key, statesAskLines(asks))
			}
			return c.toldOnce(issue)()
		})
		c.onlyPublishedStateRead(issue)
	}
}

func (c *statesPublishedRun) awaitDecision(issue *statesPublishedIssue, launched statesPublishedLaunch, want string) {
	c.appWait("tester-decision", func() (bool, string) {
		snapshot := c.snapshot(issue)
		attempt, _ := taskAttemptOf(snapshot, launched.attempt)
		return attempt.Decision == want, fmt.Sprintf("the tester of %s decided %q with checks %s, want %s", issue.key, attempt.Decision, statesSetLines(snapshot.Checks), want)
	})
	c.note("the tester's report on %s decided %s while k3 was no", issue.key, want)
}

func (c *statesPublishedRun) mergedSetAt(issue *statesPublishedIssue, state string) {
	snapshot := c.snapshot(issue)
	if len(snapshot.Checks) != 1 || !snapshot.Checks[0].Current || snapshot.Checks[0].Head != issue.pull.head || snapshot.Checks[0].Checks[0].State != state {
		c.fail("set-after-merge", "%s has checks %s after its merge, want a current set with k3 %s", issue.key, statesSetLines(snapshot.Checks), state)
	}
}

func statesAsksBy(asks []statesCloseAsk, path string) []statesCloseAsk {
	return slices.DeleteFunc(slices.Clone(asks), func(ask statesCloseAsk) bool { return ask.path != path })
}

func (c *statesPublishedRun) noCloseWhileACheckHolds() {
	issue := c.create("Delivered work whose published check is no", false, statesCIVerification)
	c.complete(issue, "work", "check")
	c.failAndFix(issue)
	release := c.holdSettler(issue)
	defer release()
	c.merge(issue)
	c.mergedSetAt(issue, "no")
	c.adopt(issue, false)
	testwait.Holds(statesHold, 500*time.Millisecond, func() bool {
		asks := c.front.closesOf(issue.key)
		return len(statesAsksBy(asks, statesGraphPath)) > 0 && len(statesAsksBy(asks, statesDeliveredPath)) > 0
	})
	asks := c.front.closesOf(issue.key)
	if len(asks) != 0 {
		c.fail("close-requests", "%s asked %d times and %s %d times to close %s while Dispatch published k3 at no, want 0 and 0: %s",
			statesGraphPath, len(statesAsksBy(asks, statesGraphPath)), statesDeliveredPath, len(statesAsksBy(asks, statesDeliveredPath)), issue.key, statesAskLines(asks))
	}
	c.mergedSetAt(issue, "no")
	c.note("for %s after the daemon read %s, neither path asked for its close", statesHold, issue.key)
	c.onlyPublishedStateRead(issue)
}

func (c *statesPublishedRun) bothPathsAskOnceItPasses() {
	issue := c.create("Delivered work whose published check is yes", false, statesCIVerification)
	c.complete(issue, "work", "check")
	c.runCI(issue, "success", "yes")
	release := c.holdSettler(issue)
	defer release()
	c.front.pair(issue.key)
	c.merge(issue)
	c.mergedSetAt(issue, "yes")
	c.adopt(issue, false)
	var asks []statesCloseAsk
	c.appWait("both-paths-ask", func() (bool, string) {
		asks = slices.DeleteFunc(c.front.closesOf(issue.key), func(ask statesCloseAsk) bool { return ask.status == 0 })
		return len(statesAsksBy(asks, statesGraphPath)) > 0 && len(statesAsksBy(asks, statesDeliveredPath)) > 0 &&
			slices.ContainsFunc(asks, func(ask statesCloseAsk) bool { return ask.outcome == "closed" }), statesAskLines(asks)
	})
	others := slices.DeleteFunc(slices.Clone(asks), func(ask statesCloseAsk) bool { return ask.outcome == "closed" })
	if len(others) != len(asks)-1 || slices.ContainsFunc(others, func(ask statesCloseAsk) bool {
		return ask.outcome != "already_closed" && ask.code != dispatch.CloseRevisionStale
	}) {
		c.fail("one-close", "want one request closed and every other already_closed or %s: %s", dispatch.CloseRevisionStale, statesAskLines(asks))
	}
	c.requireClosed(issue, true)
	c.note("%s", statesAskLines(asks))
	c.onlyPublishedStateRead(issue)
}

func (c *statesPublishedRun) requireClosed(issue *statesPublishedIssue, closed bool) {
	state, err := c.client.ReadCloseState(c.t.Context(), issue.key)
	if err != nil {
		c.fail("close-state", "read the close of %s: %v", issue.key, err)
	}
	if (state.State == "closed") != closed || closed && state.Disposition != "verified" {
		c.fail("close-state", "%s is %s (%s), want it closed as verified: %t", issue.key, state.State, state.Disposition, closed)
	}
}

func (c *statesPublishedRun) dispatchRefusesWithoutASet() {
	for _, row := range []struct {
		title, code string
		failed      bool
	}{
		{"Delivered work whose check failed at the merged head", "CLOSE_CHECK_FAILED", true},
		{"Delivered work whose check has no CI evidence", "CLOSE_CHECK_PENDING", false},
	} {
		issue := c.create(row.title, false, statesCIVerification)
		c.complete(issue, "work", "check")
		if row.failed {
			c.failAndFix(issue)
		}
		c.front.pair(issue.key)
		c.merge(issue)
		c.appWait("set-removed", func() (bool, string) {
			checks := c.snapshot(issue).Checks
			return len(checks) == 0, fmt.Sprintf("%s has checks %s after its merge", issue.key, statesSetLines(checks))
		})
		c.adopt(issue, row.failed)
		c.appWait("dispatch-refuses", func() (bool, string) {
			asks := c.front.closesOf(issue.key)
			refused := func(path string) bool {
				return slices.ContainsFunc(statesAsksBy(asks, path), func(ask statesCloseAsk) bool {
					return ask.code == row.code && strings.Contains(ask.reason, "k3")
				})
			}
			return refused(statesGraphPath) && refused(statesDeliveredPath),
				fmt.Sprintf("want each path refused with %s naming k3: %s", row.code, statesAskLines(asks))
		})
		c.requireClosed(issue, false)
		c.note("%s", statesAskLines(c.front.closesOf(issue.key)))
		c.onlyPublishedStateRead(issue)
		if row.failed {
			c.refused = issue
		}
	}
}

func (c *statesPublishedRun) theArchitectAsksAgain() {
	issue := c.refused
	if issue == nil {
		c.fail("published-fixture", "the row before this one left no issue whose close Dispatch refused for k3")
	}
	c.postRun(issue, "success")
	c.appWait("approved-check-passes", func() (bool, string) {
		check, found := statesAppCheck(c.appResults(issue.statesIssue), "k3")
		return found && check.PassStands.Answer == dispatch.PassStandsYes, fmt.Sprintf("k3 of %s stands %+v at the merged head", issue.key, check.PassStands)
	})
	before := c.front.closesOf(issue.key)
	isNew := func(ask statesCloseAsk) bool {
		return !slices.ContainsFunc(before, func(held statesCloseAsk) bool { return held.id == ask.id })
	}
	if testwait.Holds(statesHold, 500*time.Millisecond, func() bool { return slices.ContainsFunc(c.front.closesOf(issue.key), isNew) }) {
		c.fail("no-close-on-ci", "the daemon asked again to close %s because its CI changed: %s", issue.key, statesAskLines(c.front.closesOf(issue.key)))
	}
	c.requireClosed(issue, false)
	c.note("for %s after the passing run the daemon made no new close request of %s", statesHold, issue.key)

	architect, err := claim.NewToken(c.project, issue.key, claim.RoleArchitect)
	if err != nil {
		c.t.Fatal(err)
	}
	var started fake.Call
	c.appWait("architect-session", func() (bool, string) {
		spawns := c.runtime.CallsOf("Spawn")
		at := slices.IndexFunc(spawns, func(call fake.Call) bool { return call.Spec.Claim == architect })
		if at >= 0 {
			started = spawns[at]
		}
		return at >= 0, fmt.Sprintf("the daemon started no architect of %s in %d starts", issue.key, len(spawns))
	})
	session, secret := registerLaunch(c.t, c.d, started.Spec)
	status, body := c.d.request(http.MethodPost, "/legion/v1/roots/close", map[string]any{
		"grantId": sessionGrants(c.t, c.d, session, secret, issue.key)(), "issue": issue.key,
		"reason": "Every approved check passes at the merged head.",
	}, false)
	if status != http.StatusOK {
		c.fail("close-root", "the architect's close_root of %s = %d %s, want 200", issue.key, status, body)
	}
	var closing statesCloseAsk
	c.appWait("closed-again", func() (bool, string) {
		asks := c.front.closesOf(issue.key)
		at := slices.IndexFunc(asks, func(ask statesCloseAsk) bool { return isNew(ask) && ask.outcome == "closed" })
		if at >= 0 {
			closing = asks[at]
		}
		return at >= 0, statesAskLines(asks)
	})
	for _, held := range before {
		if closing.revision <= held.revision {
			c.fail("new-revision", "the architect's close named revision %d, no later than the refused %d", closing.revision, held.revision)
		}
	}
	c.requireClosed(issue, true)
	c.note("after close_root came a request with key %s at revision %d, on which Dispatch closed %s", closing.id, closing.revision, issue.key)
}
