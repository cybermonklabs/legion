//go:build testhooks

package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

const (
	spsRepo        = apitest.SettlementRepo
	spsRenamed     = "acme/widgets-next"
	spsBase        = apitest.OriginalPullBaseCommit
	spsInstall     = 77
	spsLaunchPath  = "launch preparation"
	spsSubmitPath  = "report submission"
	spsReplayPath  = "report replay"
	spsReconcile   = "reconciliation"
	spsBackground  = "no request of the test"
	spsPendingCode = "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE"
)

var spsIdentityRead = regexp.MustCompile(`^/repos/([^/]+/[^/]+)/pulls/([0-9]+)$`)

var spsRepositoryRead = regexp.MustCompile(`^/repos/([^/]+/[^/]+)(/branches/[^/]+)?$`)

type spsPull struct {
	repo           string
	number         int
	repoID, pullID int64
	head           string
	action         string
	at             time.Time
	issue          string
}

func spsNewPull(issue string, number int, head string, at time.Time) spsPull {
	repoID, pullID := apitest.TestPullIDs(spsRepo, number)
	return spsPull{repo: spsRepo, number: number, repoID: repoID, pullID: pullID, head: head, action: "opened", at: at, issue: issue}
}

func (p spsPull) repository() map[string]any {
	owner, name, _ := strings.Cut(p.repo, "/")
	return map[string]any{"id": p.repoID, "name": name, "full_name": p.repo, "owner": map[string]string{"login": owner}, "default_branch": "main"}
}

func (p spsPull) object() map[string]any {
	repository := p.repository()
	pull := map[string]any{
		"id": p.pullID, "number": p.number, "state": "open", "merged": false,
		"title": "Widget support", "body": "Dispatch: " + p.issue, "user": map[string]string{"login": "octocat"},
		"html_url":   fmt.Sprintf("https://github.com/%s/pull/%d", p.repo, p.number),
		"created_at": p.at.Add(-time.Hour).Format(time.RFC3339), "updated_at": p.at.Format(time.RFC3339),
		"head": map[string]any{"ref": "legion/widgets", "sha": p.head, "repo": repository},
		"base": map[string]any{"ref": "main", "sha": spsBase, "repo": repository},
	}
	if p.pullID == 0 {
		delete(pull, "id")
	}
	return pull
}

func (p spsPull) event() map[string]any {
	return map[string]any{
		"action": p.action, "number": p.number, "repository": p.repository(), "pull_request": p.object(),
		"installation": map[string]int{"id": int(apitest.TourInstallation)}, "sender": map[string]string{"login": "octocat"},
	}
}

func (p spsPull) subject() string {
	owner, name, _ := strings.Cut(p.repo, "/")
	return contracts.GithubResourceSubject(owner, name, "pr", strconv.Itoa(p.number))
}

func (p spsPull) claim() *report.ResultPullRequest {
	return &report.ResultPullRequest{Repository: p.repo, Number: p.number, RepositoryID: p.repoID, PullID: p.pullID}
}

type spsGitHub struct {
	url    string
	mu     sync.Mutex
	caller string
	reads  map[string]int
	pulls  map[string]spsPull
	others []string
}

func (g *spsGitHub) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	path := r.URL.Path
	if match := spsIdentityRead.FindStringSubmatch(path); r.Method == http.MethodGet && match != nil {
		caller := g.caller
		if caller == "" {
			caller = spsBackground
		}
		g.reads[caller]++
		if pull, held := g.pulls[match[1]+"#"+match[2]]; held {
			_ = json.NewEncoder(w).Encode(pull.object())
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		return
	}
	if match := spsRepositoryRead.FindStringSubmatch(path); r.Method == http.MethodGet && match != nil {
		if match[2] != "" {
			_, _ = fmt.Fprintf(w, `{"name":"main","commit":{"sha":%q}}`, spsBase)
			return
		}
		repositoryID, _ := apitest.TestPullIDs(match[1], 0)
		owner, name, _ := strings.Cut(match[1], "/")
		_ = json.NewEncoder(w).Encode(map[string]any{"id": repositoryID, "name": name, "full_name": match[1],
			"owner": map[string]string{"login": owner}, "default_branch": "main"})
		return
	}
	switch {
	case r.Method == http.MethodGet && path == "/app":
		_, _ = io.WriteString(w, `{"id":4242,"slug":"multiprocess"}`)
	case r.Method == http.MethodGet && path == "/app/installations":
		_, _ = fmt.Fprintf(w, `[{"id":%d,"app_id":4242,"account":{"login":"acme"}}]`, spsInstall)
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/access_tokens"):
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"token":"ghs_signed_story","expires_at":%q}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/installation"):
		_, _ = fmt.Fprintf(w, `{"id":%d,"app_id":4242,"app_slug":"multiprocess","account":{"login":"acme"},"permissions":{"pull_requests":"read","contents":"read","metadata":"read"}}`, spsInstall)
	default:
		g.others = append(g.others, r.Method+" "+path)
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	}
}

func (g *spsGitHub) hold(p spsPull) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pulls[p.repo+"#"+strconv.Itoa(p.number)] = p
}

func (g *spsGitHub) readsBy(caller string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.reads[caller]
}

func (g *spsGitHub) as(caller string, request func()) int {
	g.mu.Lock()
	g.caller = caller
	before := g.reads[caller]
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		g.caller = ""
		g.mu.Unlock()
	}()
	request()
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.reads[caller] - before
}

type spsRig struct {
	top      *testing.T
	base     testserver.TaskWorkflowRig
	server   *dispatchProcess
	listener *rulesListener
	js       natsgo.JetStreamContext
	natsURL  string
	env      map[string]string
	leases   *pgx.Conn
	github   *spsGitHub
	at       time.Time
	issues   int
}

func spsStart(t *testing.T) *spsRig {
	t.Helper()
	db := storetest.Open(t)
	r := &spsRig{top: t, base: testserver.NewTaskWorkflowRigOnStore(t, db), at: time.Now().UTC().Truncate(time.Second).Add(-time.Hour)}
	r.base.HoldSettlementRepository(t)
	_, r.natsURL = testnats.Start(t)
	envoybustest.ProvisionURL(t, r.natsURL, 1)
	observer, err := envoybustest.Connect([]string{r.natsURL}, envoybustest.WithName("signed-pull-story"), envoybustest.WithLogger(envoybustest.Logger(t)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(observer.Close)
	r.js = observer.JS()
	r.github = &spsGitHub{reads: map[string]int{}, pulls: map[string]spsPull{}}
	r.github.url = githubtest.Server(t, githubtest.Spec{Handle: r.github.serve})
	r.env = githubAppEnv(t, r.github.url)
	r.env["DISPATCH_SERVER_URL"] = apitest.TestServerURL
	r.env["DISPATCH_AGENT_SECRETS_URL"] = r.base.BrokerTokens.Server.URL
	r.env["DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE"] = writeFile(t, "dispatch-broker-account", "signed-story-account")
	r.leases = holdBackgroundLeases(t, db.Pool.Config().ConnString())
	r.startDispatch(t)
	r.listener = startRulesListener(t, r.natsURL)
	t.Cleanup(func() {
		if t.Failed() {
			r.github.mu.Lock()
			t.Logf("GitHub identity reads by caller: %v; other GitHub requests: %v", r.github.reads, r.github.others)
			r.github.mu.Unlock()
		}
	})
	return r
}

func (r *spsRig) startDispatch(t *testing.T) {
	t.Helper()
	r.server = startDispatchProcessWith(r.top, r.base.Database.Pool.Config().ConnString(), dispatchOptions{Env: r.env, NATSURL: r.natsURL})
	logOutputOnFailure(r.top, "Dispatch of the signed pull story", r.server)
	r.server.waitHealthy(t)
}

func (r *spsRig) restartDispatch(t *testing.T) {
	t.Helper()
	r.server.Terminate(t)
	r.server.WaitExit(t, "SIGTERM")
	r.startDispatch(t)
}

func (r *spsRig) nextAt() time.Time {
	r.at = r.at.Add(time.Minute)
	return r.at
}

func (r *spsRig) send(t *testing.T, request *http.Request, key string) httpAnswer {
	t.Helper()
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	var body []byte
	if request.Body != nil {
		var err error
		if body, err = io.ReadAll(request.Body); err != nil {
			t.Fatal(err)
		}
	}
	return r.server.send(t, request.Method, request.URL.RequestURI(), string(body), request.Header)
}

func (r *spsRig) webhook(t *testing.T, name string, payload any) httpAnswer {
	t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, r.listener.url("/webhook/github"), bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, []byte(rulesWebhookSecret))
	mac.Write(body)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-GitHub-Event", name)
	request.Header.Set("X-GitHub-Delivery", uuid.NewString())
	request.Header.Set("X-GitHub-Hook-Installation-Target-Type", "integration")
	request.Header.Set("X-GitHub-Hook-Installation-Target-ID", rulesDispatchAppID)
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	response, err := dispatchTestClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return httpAnswer{status: response.StatusCode, body: answer, header: response.Header}
}

func (r *spsRig) deliver(t *testing.T, p spsPull) {
	t.Helper()
	if answer := r.webhook(t, "pull_request", p.event()); answer.status != http.StatusOK {
		t.Fatalf("the listener refused the signed %s event of %s#%d: %s", p.action, p.repo, p.number, answer)
	}
	msg, err := r.js.GetLastMsg(testnatsstream.NotificationsStream, p.subject(), natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("the listener stored no signed event of %s#%d: %v", p.repo, p.number, err)
	}
	ctx, cancel := context.WithTimeout(testwait.Context(t), 10*time.Second)
	defer cancel()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		info, err := r.js.ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable, natsgo.Context(ctx))
		if err == nil && info.AckFloor.Stream >= msg.Sequence {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("Dispatch did not take the signed event of %s#%d (stream sequence %d): %v", p.repo, p.number, msg.Sequence, err)
		case <-tick.C:
		}
	}
}

type spsHead struct {
	found          bool
	repoID, pullID int64
	head, issue    string
	eventAt        time.Time
}

func (r *spsRig) head(t *testing.T, repo string, number int) spsHead {
	t.Helper()
	var h spsHead
	var issue *string
	var repoID, pullID *int64
	var at *time.Time
	err := r.base.Database.Pool.QueryRow(t.Context(), `select pull_repository_id, pull_request_id, head_sha, issue_key, event_at
		from pull_request_heads where repo = $1 and number = $2`, repo, number).Scan(&repoID, &pullID, &h.head, &issue, &at)
	if err == pgx.ErrNoRows {
		return h
	}
	if err != nil {
		t.Fatal(err)
	}
	h.found = true
	if repoID != nil {
		h.repoID = *repoID
	}
	if pullID != nil {
		h.pullID = *pullID
	}
	if issue != nil {
		h.issue = *issue
	}
	if at != nil {
		h.eventAt = at.UTC()
	}
	return h
}

type spsTrial struct {
	rig     *spsRig
	wf      testserver.TaskWorkflowRig
	project string
	task    string
	taskKey string
	attempt string
	binding report.Binding
	worker  testserver.TourCaller
	session string
}

func (r *spsRig) issue(t *testing.T) testserver.TaskWorkflowRig {
	t.Helper()
	r.issues++
	if r.issues == 1 {
		return r.base
	}
	created := apitest.DispatchRequest(t, r.base.Handler, http.MethodPost, "/api/v2/issues", map[string]any{
		"project": core.LegionProjectOfForTest(r.base.Issue.Key), "title": fmt.Sprintf("Signed pull trial %d", r.issues),
		"spec": "# Spec\n\nWidgets.", "force": true}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create an issue: %d %s", created.Code, created.Body.String())
	}
	issue := apitest.DecodeBody[apitest.TourIssue](t, created)
	testserver.AwaitSettled(t, r.base.Database, issue.Document)
	return testserver.TaskWorkflowRig{RouteTour: r.base.RouteTour, Issue: issue, Daemon: r.base.Daemon}
}

func (r *spsRig) trial(t *testing.T, task string) *spsTrial {
	t.Helper()
	wf := r.issue(t)
	wf.SetPlan(t, map[string]any{"id": task, "role": "implementer", "merges": true, "text": "Build widget support."})
	return spsTake(t, r, wf, task)
}

func spsTake(t *testing.T, r *spsRig, wf testserver.TaskWorkflowRig, task string) *spsTrial {
	t.Helper()
	team := uuid.NewString()
	session := fmt.Sprintf("signed-story-%s-%d", task, r.issues)
	tr := &spsTrial{rig: r, wf: wf, project: core.LegionProjectOfForTest(wf.Issue.Key), task: task, session: session,
		worker: wf.Worker(t, session)}
	tr.attempt = wf.Take(t, task, team)
	tr.taskKey = testserver.TaskTextRig{TaskWorkflowRig: wf}.TaskKey(t, task)
	tr.binding = report.Binding{TeamRun: team, BindingID: uuid.NewString(), Repository: spsRepo, Session: session, AgentKey: session}
	return tr
}

func (tr *spsTrial) planID(t *testing.T) string {
	t.Helper()
	return testserver.TaskTextRig{TaskWorkflowRig: tr.wf}.PlanID(t)
}

func (tr *spsTrial) launch(t *testing.T) (httpAnswer, int) {
	t.Helper()
	tr.binding.ReadinessRevision = tr.wf.LaunchRevision(t, tr.attempt)
	tr.binding.TaskText = &report.TaskText{Text: "Build widget support.", PlanID: tr.planID(t)}
	var answer httpAnswer
	reads := tr.rig.github.as(spsLaunchPath, func() {
		answer = tr.rig.send(t, tr.wf.RequestFor(t, http.MethodPut, "/runs/"+tr.attempt+"/launches/1"+apitest.DurableReportBind, tr.wf.Daemon, tr.binding), "")
	})
	return answer, reads
}

func (tr *spsTrial) launches(t *testing.T) int64 {
	t.Helper()
	return apitest.CountRows(t, tr.wf.Database, `select count(*) from workflow_run_launches where issue_key = $1 and run_id = $2`, tr.wf.Issue.Key, tr.attempt)
}

func (tr *spsTrial) placement(t *testing.T, answer httpAnswer) report.Placement {
	t.Helper()
	var confirmation report.Confirmation
	if err := json.Unmarshal(answer.body, &confirmation); err != nil || answer.status != http.StatusOK || confirmation.Placement == nil {
		t.Fatalf("the daemon's launch of %s = %s, want HTTP 200 with a placement: %v", tr.task, answer, err)
	}
	return *confirmation.Placement
}

func (tr *spsTrial) workerTask(t *testing.T) (httpAnswer, report.AgentTask) {
	t.Helper()
	route := core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{
		Method: http.MethodGet, Pattern: core.InternalPrefix + "/agents/" + tr.session + "/task"}})
	answer := tr.rig.send(t, tr.wf.Request(t, *route, testserver.TourRequest{As: tr.worker}, ""), "")
	var task report.AgentTask
	if answer.status == http.StatusOK {
		if err := json.Unmarshal(answer.body, &task); err != nil {
			t.Fatalf("decode the worker's task %s: %v", answer, err)
		}
	}
	return answer, task
}

func (tr *spsTrial) submission(p spsPull, summary string) report.Submission {
	return report.Submission{Launch: 1, BindingID: tr.binding.BindingID, Facts: report.Facts{
		Summary: summary, Commit: p.head, Body: `{}`, PullRequest: p.claim(),
	}}
}

func (tr *spsTrial) report(t *testing.T, caller, key string, submission report.Submission) (httpAnswer, int) {
	t.Helper()
	var answer httpAnswer
	reads := tr.rig.github.as(caller, func() {
		answer = tr.rig.send(t, tr.wf.ReportRequest(t, tr.attempt, tr.worker, submission, key), "")
	})
	return answer, reads
}

func (tr *spsTrial) reportLosingReply(t *testing.T, key string, submission report.Submission) (httpAnswer, int) {
	t.Helper()
	replied := make(chan httpAnswer, 1)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, err := io.ReadAll(req.Body)
		if err != nil {
			t.Error(err)
			return
		}
		answer, err := tr.rig.server.trySendWithin(req.Context(), req.Method, req.URL.RequestURI(), string(body), req.Header)
		if err != nil {
			t.Error(err)
			return
		}
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		replied <- answer
		_ = conn.Close()
	}))
	defer proxy.Close()
	signed := tr.wf.ReportRequest(t, tr.attempt, tr.worker, submission, key)
	req, err := http.NewRequestWithContext(testwait.Context(t), signed.Method, proxy.URL+signed.URL.RequestURI(), signed.Body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header = signed.Header
	var answer httpAnswer
	reads := tr.rig.github.as(spsSubmitPath, func() {
		response, err := dispatchTestClient.Do(req)
		if err == nil {
			response.Body.Close()
			t.Fatal("the worker received the reply that the proxy drops")
		}
		answer = testwait.Receive(t, "Dispatch to answer the report whose reply the proxy drops", replied)
	})
	return answer, reads
}

func (tr *spsTrial) receipt(t *testing.T, answer httpAnswer, promise string) report.Receipt {
	t.Helper()
	var receipt report.Receipt
	if err := json.Unmarshal(answer.body, &receipt); answer.status != http.StatusOK || err != nil || receipt.ID == "" {
		t.Fatalf("%s: the report = %s, want HTTP 200 with a receipt: %v", promise, answer, err)
	}
	return receipt
}

func (tr *spsTrial) requireAccepted(t *testing.T, receipt report.Receipt, p spsPull, promise string) {
	t.Helper()
	if !receipt.ForLaunch(tr.wf.Issue.Key, tr.attempt, 1, tr.session) || receipt.Status != report.Accepted ||
		receipt.Commit != p.head || receipt.PullRequest == nil || *receipt.PullRequest != *p.claim() {
		t.Errorf("%s: receipt %+v, want the accepted receipt of %s/%s/1 by %s at %s with pull %+v",
			promise, receipt, tr.wf.Issue.Key, tr.attempt, tr.session, p.head, *p.claim())
	}
}

func (tr *spsTrial) current(t *testing.T) (receipts, events int64) {
	t.Helper()
	receipts = apitest.CountRows(t, tr.wf.Database, `select count(*) from workflow_run_reports
		where issue_key = $1 and run_id = $2 and state in ('accepted','applied')`, tr.wf.Issue.Key, tr.attempt)
	events = apitest.CountRows(t, tr.wf.Database, `select count(*) from events
		where issue_key = $1 and type = 'workflow.report.accepted'`, tr.wf.Issue.Key)
	return receipts, events
}

func (tr *spsTrial) requireCurrent(t *testing.T, want int64, promise string) {
	t.Helper()
	if receipts, events := tr.current(t); receipts != want || events != want {
		t.Errorf("%s: Dispatch holds %d current receipts and %d acceptance events for %s, want %d of each",
			promise, receipts, events, tr.attempt, want)
	}
}

type spsRecord struct {
	project, issue, task, attempt string
	launch                        int64
	repoID, pullID                int64
	head, receipt                 string
	checked                       bool
}

func (tr *spsTrial) record(t *testing.T) spsRecord {
	t.Helper()
	var rec spsRecord
	var repoID, pullID *int64
	err := tr.wf.Database.Pool.QueryRow(t.Context(), `select i.project_key, r.issue_key, a.task_key, r.run_id::text, r.launch,
			r.pull_repository_id, r.pull_request_id, r.commit_id, r.id::text, r.pull_identity_checked
		from workflow_run_reports r
		join issues i on i.key = r.issue_key
		join workflow_task_attempts a on a.issue_key = r.issue_key and a.id = r.run_id
		where r.issue_key = $1 and r.run_id = $2 and r.state in ('accepted','applied')`, tr.wf.Issue.Key, tr.attempt).
		Scan(&rec.project, &rec.issue, &rec.task, &rec.attempt, &rec.launch, &repoID, &pullID, &rec.head, &rec.receipt, &rec.checked)
	if err != nil {
		t.Fatalf("read the stored receipt of %s: %v", tr.attempt, err)
	}
	if repoID != nil {
		rec.repoID = *repoID
	}
	if pullID != nil {
		rec.pullID = *pullID
	}
	return rec
}

func (tr *spsTrial) wantRecord(p spsPull, receipt string) spsRecord {
	return spsRecord{project: tr.project, issue: tr.wf.Issue.Key, task: tr.taskKey, attempt: tr.attempt, launch: 1,
		repoID: p.repoID, pullID: p.pullID, head: p.head, receipt: receipt, checked: true}
}

func (tr *spsTrial) requireRecord(t *testing.T, p spsPull, receipt, promise string) {
	t.Helper()
	if got, want := tr.record(t), tr.wantRecord(p, receipt); got != want {
		t.Errorf("%s: the stored receipt is %+v, want %+v", promise, got, want)
	}
}

func (tr *spsTrial) launchIdentity(t *testing.T) report.Placement {
	t.Helper()
	var placement report.Placement
	err := tr.wf.Database.Pool.QueryRow(t.Context(), `select placement from workflow_run_launches
		where issue_key = $1 and run_id = $2 and launch = 1`, tr.wf.Issue.Key, tr.attempt).Scan(&placement)
	if err != nil {
		t.Fatalf("read the placement of %s: %v", tr.attempt, err)
	}
	return placement
}

func spsRequirePending(t *testing.T, answer httpAnswer, promise string) {
	t.Helper()
	if answer.status != http.StatusServiceUnavailable || answer.code() != spsPendingCode {
		t.Errorf("%s: Dispatch answered %s, want HTTP 503 %s", promise, answer, spsPendingCode)
	}
}

func spsRequireNoReads(t *testing.T, reads int, caller, promise string) {
	t.Helper()
	if reads != 0 {
		t.Errorf("%s: %s asked GitHub for the pull's identity %d times, want none", promise, caller, reads)
	}
}

func (r *spsRig) calibrate(t *testing.T, caller string) {
	t.Helper()
	reads := r.github.as(caller, func() {
		response, err := dispatchTestClient.Get(r.github.url + "/repos/" + spsRepo + "/pulls/1")
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
	})
	if reads != 1 {
		t.Fatalf("the counter of %s saw %d of one deliberate identity read", caller, reads)
	}
}

// TestSignedPullEventProvesEachReportAndLaunchWithoutAskingGitHub follows one project through real Dispatch, its
// listener and NATS while a GitHub stand-in counts each pull read by the request that caused it.
func TestSignedPullEventProvesEachReportAndLaunchWithoutAskingGitHub(t *testing.T) {
	t.Parallel()
	r := spsStart(t)

	t.Run("CountersSeeADeliberateRead", func(t *testing.T) {
		for _, caller := range []string{spsLaunchPath, spsSubmitPath, spsReplayPath} {
			r.calibrate(t, caller)
		}
	})

	t.Run("ReportBeforeItsEventAcrossRestartAndLostReply", func(t *testing.T) {
		tr := r.trial(t, "work")
		answer, reads := tr.launch(t)
		spsRequireNoReads(t, reads, spsLaunchPath, "a launch with no pull yet")
		placement := tr.placement(t, answer)
		if placement.PullRequest != 0 || placement.PullID != 0 || placement.Repository != spsRepo {
			t.Fatalf("the launch before any pull exists bound %+v, want %s with no pull", placement, spsRepo)
		}
		taskAnswer, task := tr.workerTask(t)
		if taskAnswer.status != http.StatusOK || task.Issue != tr.wf.Issue.Key || task.Attempt != tr.attempt || task.Launch != 1 || task.BindingID != tr.binding.BindingID {
			t.Fatalf("the worker's own read of its task = %s %+v, want launch 1 of %s on %s", taskAnswer, task, tr.attempt, tr.wf.Issue.Key)
		}

		p := spsNewPull(tr.wf.Issue.Key, 74, "acac0001acac0002acac0003acac0004acac0005", r.nextAt())
		r.github.hold(p)
		key := uuid.NewString()
		submission := tr.submission(p, "Widget support is ready.")
		pending, reads := tr.report(t, spsSubmitPath, key, submission)
		spsRequirePending(t, pending, "a report sent before its signed pull event")
		spsRequireNoReads(t, reads, spsSubmitPath, "a report sent before its signed pull event")
		tr.requireCurrent(t, 0, "a report sent before its signed pull event")
		if h := r.head(t, p.repo, p.number); h.found {
			t.Errorf("a report sent before its signed pull event left a pull record %+v", h)
		}
		if got := tr.launchIdentity(t); got != placement {
			t.Errorf("a report sent before its signed pull event changed the launch's placement to %+v from %+v", got, placement)
		}

		r.restartDispatch(t)
		again, reads := tr.report(t, spsSubmitPath, key, submission)
		spsRequirePending(t, again, "the report retried after a restart and still before its signed pull event")
		spsRequireNoReads(t, reads, spsSubmitPath, "the report retried before its signed pull event")
		tr.requireCurrent(t, 0, "the report retried before its signed pull event")

		r.deliver(t, p)
		if h := r.head(t, p.repo, p.number); !h.found || h.repoID != p.repoID || h.pullID != p.pullID || h.head != p.head || h.issue != tr.wf.Issue.Key {
			t.Fatalf("the signed event left the pull record %+v, want repository ID %d, pull ID %d, head %s for %s", h, p.repoID, p.pullID, p.head, tr.wf.Issue.Key)
		}
		accepted, reads := tr.reportLosingReply(t, key, submission)
		spsRequireNoReads(t, reads, spsSubmitPath, "the report retried after its signed pull event")
		first := tr.receipt(t, accepted, "the report retried with its first key after its signed pull event")
		tr.requireAccepted(t, first, p, "the report retried with its first key after its signed pull event")

		replayed, reads := tr.report(t, spsReplayPath, key, submission)
		spsRequireNoReads(t, reads, spsReplayPath, "the replay of the report whose reply was lost")
		if got := tr.receipt(t, replayed, "the replay of the report whose reply was lost"); got.ID != first.ID {
			t.Errorf("the replay of the report whose reply was lost returned receipt %s, want %s", got.ID, first.ID)
		}
		tr.requireCurrent(t, 1, "one receipt after a lost reply")

		r.restartDispatch(t)
		after, reads := tr.report(t, spsReplayPath, key, submission)
		spsRequireNoReads(t, reads, spsReplayPath, "the replay of the report after a restart")
		got := tr.receipt(t, after, "the replay of the report after a restart")
		tr.requireAccepted(t, got, p, "the replay of the report after a restart")
		if got.ID != first.ID {
			t.Errorf("the replay of the report after a restart returned receipt %s, want %s", got.ID, first.ID)
		}
		tr.requireCurrent(t, 1, "one receipt after a restart")
		tr.requireRecord(t, p, first.ID, "the receipt of the report sent before its event")

		changed := submission
		changed.Summary = "Other words under the same key."
		refused, reads := tr.report(t, spsReplayPath, key, changed)
		spsRequireNoReads(t, reads, spsReplayPath, "a changed report under a used key")
		if refused.status != http.StatusUnprocessableEntity || refused.code() != "KEY_REUSED" {
			t.Errorf("a changed report under a used key = %s, want HTTP 422 KEY_REUSED", refused)
		}
		tr.requireCurrent(t, 1, "a changed report under a used key")
	})

	t.Run("EventBeforeItsReport", func(t *testing.T) {
		tr := r.trial(t, "work")
		tr.launchUnassigned(t)
		p := spsNewPull(tr.wf.Issue.Key, 75, "bcbc0001bcbc0002bcbc0003bcbc0004bcbc0005", r.nextAt())
		r.github.hold(p)
		r.deliver(t, p)
		key := uuid.NewString()
		submission := tr.submission(p, "Widget support is ready.")
		first := tr.accept(t, key, submission, p, "a report sent after its signed pull event")
		replayed, reads := tr.report(t, spsReplayPath, key, submission)
		spsRequireNoReads(t, reads, spsReplayPath, "the replay of a report sent after its signed pull event")
		if got := tr.receipt(t, replayed, "the replay of a report sent after its signed pull event"); got.ID != first.ID {
			t.Errorf("the replay of a report sent after its signed pull event returned receipt %s, want %s", got.ID, first.ID)
		}
		tr.requireCurrent(t, 1, "one receipt for a report sent after its signed pull event")
		tr.requireRecord(t, p, first.ID, "the receipt of the report sent after its event")
	})

	t.Run("AssignedLaunchWaitsForItsEvent", func(t *testing.T) {
		assign := func(number int, head string) (*spsTrial, spsPull) {
			wf := r.issue(t)
			p := spsNewPull(wf.Issue.Key, number, head, r.nextAt())
			wf.Github.Answer(http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", spsRepo, number), func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(p.object())
			})
			wf.SetPlan(t, map[string]any{"id": "build", "role": "implementer", "repository": spsRepo, "pull_request": number, "text": "Build widget support."})
			apitest.SeedExec(t, wf.Database, "forget the pull head that planning read from GitHub",
				`delete from pull_request_heads where repo = $1 and number = $2`, spsRepo, number)
			apitest.SeedExec(t, wf.Database, "keep only the name and number of the assigned pull",
				`update workflow_task_pull_requests set original_repository_id = null, original_pull_request_id = null where issue_key = $1`, wf.Issue.Key)
			r.github.hold(p)
			tr := spsTake(t, r, wf, "build")
			tr.binding.PullRequest, tr.binding.Revision = number, head
			return tr, p
		}
		early, p := assign(71, "c7c70001c7c70002c7c70003c7c70004c7c70005")
		answer, reads := early.launch(t)
		if answer.status != http.StatusConflict || answer.code() != "RUN_REPORT_CONFLICT" {
			t.Errorf("an assigned launch prepared before its signed pull event = %s, want HTTP 409 RUN_REPORT_CONFLICT", answer)
		}
		spsRequireNoReads(t, reads, spsLaunchPath, "an assigned launch prepared before its signed pull event")
		if n := early.launches(t); n != 0 {
			t.Errorf("an assigned launch prepared before its signed pull event bound %d launches, want none", n)
		}
		if h := r.head(t, p.repo, p.number); h.found {
			t.Errorf("an assigned launch prepared before its signed pull event left a pull record %+v", h)
		}
		if taskAnswer, _ := early.workerTask(t); taskAnswer.status == http.StatusOK {
			t.Errorf("the worker of an assigned launch read a task to run before its signed pull event: %s", taskAnswer)
		}
		early.requireCurrent(t, 0, "an assigned launch prepared before its signed pull event")

		r.deliver(t, p)
		answer, reads = early.launch(t)
		spsRequireNoReads(t, reads, spsLaunchPath, "the assigned launch retried after its signed pull event")
		delayed := early.placement(t, answer)
		known, knownPull := assign(72, "b7b70001b7b70002b7b70003b7b70004b7b70005")
		r.deliver(t, knownPull)
		answer, reads = known.launch(t)
		spsRequireNoReads(t, reads, spsLaunchPath, "an assigned launch of a pull whose signed event came first")
		direct := known.placement(t, answer)
		for _, c := range []struct {
			name      string
			tr        *spsTrial
			pull      spsPull
			placement report.Placement
		}{{"the launch retried after its event", early, p, delayed}, {"the launch of a known pull", known, knownPull, direct}} {
			if c.placement.Repository != c.pull.repo || c.placement.PullRequest != c.pull.number || c.placement.Revision != c.pull.head ||
				c.placement.RepositoryID != c.pull.repoID || c.placement.PullID != c.pull.pullID {
				t.Errorf("%s bound %+v, want %s#%d with repository ID %d, pull ID %d and head %s",
					c.name, c.placement, c.pull.repo, c.pull.number, c.pull.repoID, c.pull.pullID, c.pull.head)
			}
			taskAnswer, task := c.tr.workerTask(t)
			if taskAnswer.status != http.StatusOK || task.Issue != c.tr.wf.Issue.Key || task.Attempt != c.tr.attempt || task.Launch != 1 || task.TaskKey != c.tr.taskKey {
				t.Errorf("the worker of %s read %s %+v, want launch 1 of %s", c.name, taskAnswer, task, c.tr.attempt)
			}
			receipt := c.tr.accept(t, uuid.NewString(), c.tr.submission(c.pull, "Widget support is ready."), c.pull, "the report after "+c.name)
			c.tr.requireCurrent(t, 1, "the report after "+c.name)
			c.tr.requireRecord(t, c.pull, receipt.ID, "the report after "+c.name)
		}
	})

	t.Run("MissingPullIDKeepsTheReportPending", func(t *testing.T) {
		tr := r.trial(t, "work")
		tr.launchUnassigned(t)
		p := spsNewPull(tr.wf.Issue.Key, 76, "cdcd0001cdcd0002cdcd0003cdcd0004cdcd0005", r.nextAt())
		r.github.hold(p)
		partial := p
		partial.pullID = 0
		r.deliver(t, partial)
		key := uuid.NewString()
		submission := tr.submission(p, "Widget support is ready.")
		pending, reads := tr.report(t, spsSubmitPath, key, submission)
		spsRequirePending(t, pending, "a report whose signed event lacked the pull ID")
		spsRequireNoReads(t, reads, spsSubmitPath, "a report whose signed event lacked the pull ID")
		tr.requireCurrent(t, 0, "a report whose signed event lacked the pull ID")
		p.action, p.at = "synchronize", r.nextAt()
		r.deliver(t, p)
		tr.accept(t, key, submission, p, "the report retried after a complete signed event")
		tr.requireCurrent(t, 1, "the report retried after a complete signed event")
	})

	t.Run("ConflictingIdentityIsRefused", func(t *testing.T) {
		tr := r.trial(t, "work")
		tr.launchUnassigned(t)
		p := spsNewPull(tr.wf.Issue.Key, 77, "dede0001dede0002dede0003dede0004dede0005", r.nextAt())
		r.github.hold(p)
		r.deliver(t, p)
		wrong := tr.submission(p, "Widget support is ready.")
		claim := *p.claim()
		claim.PullID++
		wrong.PullRequest = &claim
		refused, reads := tr.report(t, spsSubmitPath, uuid.NewString(), wrong)
		spsRequireNoReads(t, reads, spsSubmitPath, "a report that claims another pull ID")
		if refused.status != http.StatusConflict || refused.code() != "RUN_REPORT_CONFLICT" {
			t.Errorf("a report that claims another pull ID than its signed event = %s, want HTTP 409 RUN_REPORT_CONFLICT", refused)
		}
		tr.requireCurrent(t, 0, "a report that claims another pull ID")
		other := p
		other.repo, other.pullID, other.action, other.at = spsRenamed, p.pullID+1, "synchronize", r.nextAt()
		r.deliver(t, other)
		refused, reads = tr.report(t, spsSubmitPath, uuid.NewString(), tr.submission(p, "Widget support is ready."))
		spsRequireNoReads(t, reads, spsSubmitPath, "a report of a pull that two signed events identify apart")
		if refused.status != http.StatusConflict || refused.code() != "RUN_REPORT_CONFLICT" {
			t.Errorf("a report of a pull that two signed events identify apart = %s, want HTTP 409 RUN_REPORT_CONFLICT", refused)
		}
		tr.requireCurrent(t, 0, "a report of a pull that two signed events identify apart")
	})

	t.Run("StaleEventCannotProveOrReplace", func(t *testing.T) {
		tr := r.trial(t, "work")
		tr.launchUnassigned(t)
		p := spsNewPull(tr.wf.Issue.Key, 78, "efef0001efef0002efef0003efef0004efef0005", r.nextAt())
		r.github.hold(p)
		former := p
		former.repoID, former.pullID, former.at = p.repoID-1, p.pullID-1, p.at.Add(-30*time.Second)
		r.deliver(t, former)
		key := uuid.NewString()
		submission := tr.submission(p, "Widget support is ready.")
		pending, reads := tr.report(t, spsSubmitPath, key, submission)
		spsRequirePending(t, pending, "a report whose only signed event came from the name's former repository")
		spsRequireNoReads(t, reads, spsSubmitPath, "a report whose only signed event came from the name's former repository")
		tr.requireCurrent(t, 0, "a report whose only signed event came from the name's former repository")
		r.deliver(t, p)
		first := tr.accept(t, key, submission, p, "the report retried after its own signed event")
		late := former
		late.action = "closed"
		r.deliver(t, late)
		if h := r.head(t, p.repo, p.number); h.repoID != p.repoID || h.pullID != p.pullID || h.head != p.head {
			t.Errorf("a late event of the former repository replaced the pull record with %+v, want repository ID %d and pull ID %d", h, p.repoID, p.pullID)
		}
		replayed, reads := tr.report(t, spsReplayPath, key, submission)
		spsRequireNoReads(t, reads, spsReplayPath, "the replay after a stale event")
		if got := tr.receipt(t, replayed, "the replay after a stale event"); got.ID != first.ID {
			t.Errorf("the replay after a stale event returned receipt %s, want %s", got.ID, first.ID)
		}
		tr.requireCurrent(t, 1, "one receipt after a stale event")
		tr.requireRecord(t, p, first.ID, "the receipt after a stale event")
	})

	t.Run("StoppedAttemptGetsNoCurrentReceipt", func(t *testing.T) {
		tr := r.trial(t, "work")
		tr.launchUnassigned(t)
		p := spsNewPull(tr.wf.Issue.Key, 79, "f0f00001f0f00002f0f00003f0f00004f0f00005", r.nextAt())
		r.github.hold(p)
		r.deliver(t, p)
		if answer := r.send(t, tr.wf.RequestFor(t, http.MethodPatch, "", testserver.TourPerson("alice"), map[string]string{"status": "backlog"}), ""); answer.status != http.StatusOK {
			t.Fatalf("stop the issue's team = %s, want HTTP 200", answer)
		}
		answer, reads := tr.report(t, spsSubmitPath, uuid.NewString(), tr.submission(p, "Widget support is ready."))
		spsRequireNoReads(t, reads, spsSubmitPath, "a report of a stopped attempt")
		if answer.status == http.StatusOK {
			if receipt := tr.receipt(t, answer, "a report of a stopped attempt"); receipt.Status != report.Historical {
				t.Errorf("a report of a stopped attempt returned a %s receipt, want a historical one", receipt.Status)
			}
		} else if answer.status < http.StatusBadRequest {
			t.Errorf("a report of a stopped attempt = %s, want a historical receipt or a refusal", answer)
		}
		tr.requireCurrent(t, 0, "a report of a stopped attempt")
	})

	t.Run("ProvedIdentitySurvivesRenameAndReuse", func(t *testing.T) {
		renamed, reused := r.trial(t, "work"), r.trial(t, "work")
		type proved struct {
			tr         *spsTrial
			p          spsPull
			key        string
			submission report.Submission
			receipt    report.Receipt
		}
		var trials []proved
		for i, tr := range []*spsTrial{renamed, reused} {
			tr.launchUnassigned(t)
			p := spsNewPull(tr.wf.Issue.Key, 80+i, fmt.Sprintf("a1a1000%da1a10002a1a10003a1a10004a1a10005", i), r.nextAt())
			r.github.hold(p)
			r.deliver(t, p)
			key := uuid.NewString()
			submission := tr.submission(p, "Widget support is ready.")
			trials = append(trials, proved{tr, p, key, submission, tr.accept(t, key, submission, p, "the report before the rename")})
		}

		moved := spsPull{repo: spsRenamed, repoID: trials[0].p.repoID}
		if answer := r.webhook(t, "repository", map[string]any{
			"action": "renamed", "repository": moved.repository(),
			"changes":      map[string]any{"repository": map[string]any{"name": map[string]string{"from": "widgets"}}},
			"installation": map[string]int{"id": int(apitest.TourInstallation)}, "sender": map[string]string{"login": "octocat"},
		}); answer.status != http.StatusOK {
			t.Fatalf("the signed rename of %s = %s, want HTTP 200", spsRepo, answer)
		}
		next := trials[0].p
		next.repo, next.action, next.at = spsRenamed, "synchronize", r.nextAt()
		r.deliver(t, next)
		stale := trials[0].p
		stale.action, stale.at = "closed", trials[0].p.at.Add(-30*time.Second)
		r.deliver(t, stale)

		other := trials[1].p
		other.repoID, other.pullID = apitest.TestPullIDs("acme/widgets-reused", other.number)
		other.action, other.at = "opened", r.nextAt()
		r.deliver(t, other)

		for _, pr := range trials {
			replayed, reads := pr.tr.report(t, spsReplayPath, pr.key, pr.submission)
			spsRequireNoReads(t, reads, spsReplayPath, "the replay after the rename and reuse")
			got := pr.tr.receipt(t, replayed, "the replay after the rename and reuse")
			pr.tr.requireAccepted(t, got, pr.p, "the replay after the rename and reuse")
			if got.ID != pr.receipt.ID {
				t.Errorf("the replay after the rename and reuse returned receipt %s, want %s", got.ID, pr.receipt.ID)
			}
			again, reads := pr.tr.report(t, spsSubmitPath, uuid.NewString(), pr.submission)
			spsRequireNoReads(t, reads, spsSubmitPath, "the same report under a new key after the rename and reuse")
			if got := pr.tr.receipt(t, again, "the same report under a new key after the rename and reuse"); got.ID != pr.receipt.ID {
				t.Errorf("the same report under a new key after the rename and reuse returned receipt %s, want %s", got.ID, pr.receipt.ID)
			}
			nameOnly := pr.submission
			nameOnly.PullRequest = &report.ResultPullRequest{Repository: pr.p.repo, Number: pr.p.number}
			answer, reads := pr.tr.report(t, spsSubmitPath, uuid.NewString(), nameOnly)
			spsRequireNoReads(t, reads, spsSubmitPath, "a report that names only the former spelling")
			if answer.status == http.StatusOK {
				if got := pr.tr.receipt(t, answer, "a report that names only the former spelling"); got.ID != pr.receipt.ID {
					t.Errorf("a report that names only the former spelling made receipt %s beside %s", got.ID, pr.receipt.ID)
				}
			}
			pr.tr.requireCurrent(t, 1, "one receipt after the rename and reuse")
			pr.tr.requireRecord(t, pr.p, pr.receipt.ID, "the receipt after the rename and reuse")
		}
	})

	t.Run("ReconciliationReadsAnUnreadPull", func(t *testing.T) {
		r.server.Terminate(t)
		r.server.WaitExit(t, "SIGTERM")
		apitest.SeedExec(t, r.base.Database, "mark one signed pull unread", `update pull_request_heads set checked_at = null where number = $1`, 75)
		if _, err := r.leases.Exec(t.Context(), `select pg_advisory_unlock($1, hashtext($2))`, advisorystore.LeaseNamespace, "delivery-reconcile"); err != nil {
			t.Fatal(err)
		}
		r.env["DISPATCH_TEST_RECONCILE_AT_START"] = "1"
		reads := r.github.as(spsReconcile, func() {
			r.startDispatch(t)
			ctx, cancel := context.WithTimeout(testwait.Context(t), 10*time.Second)
			defer cancel()
			tick := time.NewTicker(20 * time.Millisecond)
			defer tick.Stop()
			for r.github.readsBy(spsReconcile) == 0 {
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
				}
			}
		})
		if reads == 0 {
			t.Fatalf("reconciliation made no identity read of the pull marked unread, so its counter shows nothing")
		}
	})
}

func (tr *spsTrial) launchUnassigned(t *testing.T) {
	t.Helper()
	answer, reads := tr.launch(t)
	spsRequireNoReads(t, reads, spsLaunchPath, "a launch before its pull opens")
	tr.placement(t, answer)
}

func (tr *spsTrial) accept(t *testing.T, key string, submission report.Submission, p spsPull, promise string) report.Receipt {
	t.Helper()
	answer, reads := tr.report(t, spsSubmitPath, key, submission)
	spsRequireNoReads(t, reads, spsSubmitPath, promise)
	receipt := tr.receipt(t, answer, promise)
	tr.requireAccepted(t, receipt, p, promise)
	return receipt
}
