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
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

const (
	spaRepo        = apitest.SettlementRepo
	spaBase        = apitest.OriginalPullBaseCommit
	spaInstall     = 77
	spaLaunchPath  = "launch preparation"
	spaSubmitPath  = "report submission"
	spaReplayPath  = "report replay"
	spaOwnCheck    = "the test's own check"
	spaBackground  = "no request of the test"
	spaPendingCode = "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE"
)

var spaIdentityRead = regexp.MustCompile(`^/repos/([^/]+/[^/]+)/pulls/([0-9]+)$`)

var spaRepositoryRead = regexp.MustCompile(`^/repos/([^/]+/[^/]+)(/branches/[^/]+)?$`)

type spaPull struct {
	repo           string
	number         int
	repoID, pullID int64
	head           string
	at             time.Time
	issue          string
}

func spaNewPull(issue string, number int, head string, at time.Time) spaPull {
	repoID, pullID := apitest.TestPullIDs(spaRepo, number)
	return spaPull{repo: spaRepo, number: number, repoID: repoID, pullID: pullID, head: head, at: at, issue: issue}
}

func (p spaPull) repository() map[string]any {
	owner, name, _ := strings.Cut(p.repo, "/")
	return map[string]any{"id": p.repoID, "name": name, "full_name": p.repo, "owner": map[string]string{"login": owner}, "default_branch": "main"}
}

func (p spaPull) object() map[string]any {
	repository := p.repository()
	return map[string]any{
		"id": p.pullID, "number": p.number, "state": "open", "merged": false,
		"title": "Widget support", "body": "Dispatch: " + p.issue, "user": map[string]string{"login": "octocat"},
		"html_url":   fmt.Sprintf("https://github.com/%s/pull/%d", p.repo, p.number),
		"created_at": p.at.Add(-time.Hour).Format(time.RFC3339), "updated_at": p.at.Format(time.RFC3339),
		"head": map[string]any{"ref": "legion/widgets", "sha": p.head, "repo": repository},
		"base": map[string]any{"ref": "main", "sha": spaBase, "repo": repository},
	}
}

func (p spaPull) event() map[string]any {
	return map[string]any{
		"action": "opened", "number": p.number, "repository": p.repository(), "pull_request": p.object(),
		"installation": map[string]int{"id": int(apitest.TourInstallation)}, "sender": map[string]string{"login": "octocat"},
	}
}

func (p spaPull) subject() string {
	owner, name, _ := strings.Cut(p.repo, "/")
	return contracts.GithubResourceSubject(owner, name, "pr", strconv.Itoa(p.number))
}

func (p spaPull) claim() *report.ResultPullRequest {
	return &report.ResultPullRequest{Repository: p.repo, Number: p.number, RepositoryID: p.repoID, PullID: p.pullID}
}

type spaGitHub struct {
	url    string
	mu     sync.Mutex
	caller string
	reads  map[string]int
	pulls  map[string]spaPull
	others []string
}

func (g *spaGitHub) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	path := r.URL.Path
	if match := spaIdentityRead.FindStringSubmatch(path); r.Method == http.MethodGet && match != nil {
		caller := g.caller
		if caller == "" {
			caller = spaBackground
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
	if match := spaRepositoryRead.FindStringSubmatch(path); r.Method == http.MethodGet && match != nil {
		if match[2] != "" {
			_, _ = fmt.Fprintf(w, `{"name":"main","commit":{"sha":%q}}`, spaBase)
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
		_, _ = fmt.Fprintf(w, `[{"id":%d,"app_id":4242,"account":{"login":"acme"}}]`, spaInstall)
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/access_tokens"):
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"token":"ghs_assigned_launch","expires_at":%q}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/installation"):
		_, _ = fmt.Fprintf(w, `{"id":%d,"app_id":4242,"app_slug":"multiprocess","account":{"login":"acme"},"permissions":{"pull_requests":"read","contents":"read","metadata":"read"}}`, spaInstall)
	default:
		g.others = append(g.others, r.Method+" "+path)
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	}
}

func (g *spaGitHub) hold(p spaPull) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pulls[p.repo+"#"+strconv.Itoa(p.number)] = p
}

func (g *spaGitHub) as(caller string, request func()) int {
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

type spaRig struct {
	base     testserver.TaskWorkflowRig
	server   *dispatchProcess
	listener *rulesListener
	js       natsgo.JetStreamContext
	github   *spaGitHub
	at       time.Time
	issues   int
}

func spaStart(t *testing.T) *spaRig {
	t.Helper()
	db := storetest.Open(t)
	r := &spaRig{base: testserver.NewTaskWorkflowRigOnStore(t, db), at: time.Now().UTC().Truncate(time.Second).Add(-time.Hour)}
	r.base.HoldSettlementRepository(t)
	_, natsURL := testnats.Start(t)
	envoybustest.ProvisionURL(t, natsURL, 1)
	observer, err := envoybustest.Connect([]string{natsURL}, envoybustest.WithName("signed-assigned-launch"), envoybustest.WithLogger(envoybustest.Logger(t)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(observer.Close)
	r.js = observer.JS()
	r.github = &spaGitHub{reads: map[string]int{}, pulls: map[string]spaPull{}}
	r.github.url = githubtest.Server(t, githubtest.Spec{Handle: r.github.serve})
	env := githubAppEnv(t, r.github.url)
	env["DISPATCH_SERVER_URL"] = apitest.TestServerURL
	env["DISPATCH_AGENT_SECRETS_URL"] = r.base.BrokerTokens.Server.URL
	env["DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE"] = writeFile(t, "dispatch-broker-account", "signed-assigned-launch-account")
	holdBackgroundLeases(t, db.Pool.Config().ConnString())
	r.server = startDispatchProcessWith(t, db.Pool.Config().ConnString(), dispatchOptions{Env: env, NATSURL: natsURL})
	logOutputOnFailure(t, "Dispatch of the assigned launch", r.server)
	r.server.waitHealthy(t)
	r.listener = startRulesListener(t, natsURL)
	t.Cleanup(func() {
		if t.Failed() {
			r.github.mu.Lock()
			t.Logf("GitHub identity reads by caller: %v; other GitHub requests: %v", r.github.reads, r.github.others)
			r.github.mu.Unlock()
		}
	})
	return r
}

func (r *spaRig) nextAt() time.Time {
	r.at = r.at.Add(time.Minute)
	return r.at
}

func (r *spaRig) send(t *testing.T, request *http.Request) httpAnswer {
	t.Helper()
	var body []byte
	if request.Body != nil {
		var err error
		if body, err = io.ReadAll(request.Body); err != nil {
			t.Fatal(err)
		}
	}
	return r.server.send(t, request.Method, request.URL.RequestURI(), string(body), request.Header)
}

func (r *spaRig) deliver(t *testing.T, p spaPull) {
	t.Helper()
	body, err := json.Marshal(p.event())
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
	request.Header.Set("X-GitHub-Event", "pull_request")
	request.Header.Set("X-GitHub-Delivery", uuid.NewString())
	request.Header.Set("X-GitHub-Hook-Installation-Target-Type", "integration")
	request.Header.Set("X-GitHub-Hook-Installation-Target-ID", rulesDispatchAppID)
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	response, err := dispatchTestClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	answer, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("the listener refused the signed event of %s#%d: %d %s", p.repo, p.number, response.StatusCode, answer)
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

type spaHead struct {
	found          bool
	repoID, pullID int64
	head, issue    string
	signed         bool
}

func (r *spaRig) head(t *testing.T, p spaPull) spaHead {
	t.Helper()
	var h spaHead
	var issue *string
	var repoID, pullID *int64
	err := r.base.Database.Pool.QueryRow(t.Context(), `select h.pull_repository_id, h.pull_request_id, h.head_sha, h.issue_key,
			coalesce(jsonb_typeof(to_jsonb(h)->'signed_launch_observation'), 'null') <> 'null'
		from pull_request_heads h where h.repo = $1 and h.number = $2`, p.repo, p.number).Scan(&repoID, &pullID, &h.head, &issue, &h.signed)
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
	return h
}

func (r *spaRig) issue(t *testing.T) testserver.TaskWorkflowRig {
	t.Helper()
	r.issues++
	if r.issues == 1 {
		return r.base
	}
	created := apitest.DispatchRequest(t, r.base.Handler, http.MethodPost, "/api/v2/issues", map[string]any{
		"project": core.LegionProjectOfForTest(r.base.Issue.Key), "title": fmt.Sprintf("Assigned launch trial %d", r.issues),
		"spec": "# Spec\n\nWidgets.", "force": true}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create an issue: %d %s", created.Code, created.Body.String())
	}
	issue := apitest.DecodeBody[apitest.TourIssue](t, created)
	testserver.AwaitSettled(t, r.base.Database, issue.Document)
	return testserver.TaskWorkflowRig{RouteTour: r.base.RouteTour, Issue: issue, Daemon: r.base.Daemon}
}

type spaTrial struct {
	rig     *spaRig
	wf      testserver.TaskWorkflowRig
	project string
	taskKey string
	attempt string
	binding report.Binding
	worker  testserver.TourCaller
	session string
}

func (r *spaRig) assign(t *testing.T, number int, head string) (*spaTrial, spaPull) {
	t.Helper()
	wf := r.issue(t)
	p := spaNewPull(wf.Issue.Key, number, head, r.nextAt())
	wf.Github.Answer(http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", spaRepo, number), func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(p.object())
	})
	wf.SetPlan(t, map[string]any{"id": "build", "role": "implementer", "repository": spaRepo, "pull_request": number, "text": "Build widget support."})
	r.github.hold(p)
	team := uuid.NewString()
	session := fmt.Sprintf("signed-assigned-%d", number)
	tr := &spaTrial{rig: r, wf: wf, project: core.LegionProjectOfForTest(wf.Issue.Key), session: session, worker: wf.Worker(t, session)}
	tr.attempt = wf.Take(t, "build", team)
	tr.taskKey = testserver.TaskTextRig{TaskWorkflowRig: wf}.TaskKey(t, "build")
	tr.binding = report.Binding{TeamRun: team, BindingID: uuid.NewString(), Repository: spaRepo, Session: session, AgentKey: session,
		PullRequest: number, Revision: head}
	return tr, p
}

func (tr *spaTrial) launch(t *testing.T) (httpAnswer, int) {
	t.Helper()
	tr.binding.ReadinessRevision = tr.wf.LaunchRevision(t, tr.attempt)
	tr.binding.TaskText = &report.TaskText{Text: "Build widget support.", PlanID: testserver.TaskTextRig{TaskWorkflowRig: tr.wf}.PlanID(t)}
	var answer httpAnswer
	reads := tr.rig.github.as(spaLaunchPath, func() {
		answer = tr.rig.send(t, tr.wf.RequestFor(t, http.MethodPut, "/runs/"+tr.attempt+"/launches/1"+apitest.DurableReportBind, tr.wf.Daemon, tr.binding))
	})
	return answer, reads
}

func (tr *spaTrial) placement(t *testing.T, answer httpAnswer, promise string) report.Placement {
	t.Helper()
	var confirmation report.Confirmation
	if err := json.Unmarshal(answer.body, &confirmation); err != nil || answer.status != http.StatusOK || confirmation.Placement == nil {
		t.Fatalf("%s answered %s, want HTTP 200 with a placement: %v", promise, answer, err)
	}
	return *confirmation.Placement
}

func (tr *spaTrial) wantPlacement(p spaPull) report.Placement {
	return report.Placement{Workspace: "issue", PlaceKey: tr.wf.Issue.Key, Repository: p.repo, Revision: p.head,
		PullRequest: p.number, RepositoryID: p.repoID, PullID: p.pullID}
}

type spaLaunchRow struct {
	project, issue, task, attempt string
	launch                        int64
	binding, session              string
	placement                     report.Placement
}

func (tr *spaTrial) launchRows(t *testing.T) []spaLaunchRow {
	t.Helper()
	rows, err := tr.wf.Database.Pool.Query(t.Context(), `select i.project_key, l.issue_key, a.task_key, l.run_id::text, l.launch,
			l.binding_id::text, l.session, l.placement
		from workflow_run_launches l
		join issues i on i.key = l.issue_key
		join workflow_task_attempts a on a.issue_key = l.issue_key and a.id = l.run_id
		where l.issue_key = $1 and l.run_id = $2 order by l.launch`, tr.wf.Issue.Key, tr.attempt)
	if err != nil {
		t.Fatalf("read the launches of %s: %v", tr.attempt, err)
	}
	defer rows.Close()
	var launches []spaLaunchRow
	for rows.Next() {
		var row spaLaunchRow
		if err := rows.Scan(&row.project, &row.issue, &row.task, &row.attempt, &row.launch, &row.binding, &row.session, &row.placement); err != nil {
			t.Fatalf("read the launches of %s: %v", tr.attempt, err)
		}
		launches = append(launches, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the launches of %s: %v", tr.attempt, err)
	}
	return launches
}

func (tr *spaTrial) wantLaunchRow(p spaPull) spaLaunchRow {
	return spaLaunchRow{project: tr.project, issue: tr.wf.Issue.Key, task: tr.taskKey, attempt: tr.attempt, launch: 1,
		binding: tr.binding.BindingID, session: tr.session, placement: tr.wantPlacement(p)}
}

func (tr *spaTrial) workerTask(t *testing.T) (httpAnswer, report.AgentTask) {
	t.Helper()
	route := core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{
		Method: http.MethodGet, Pattern: core.InternalPrefix + "/agents/" + tr.session + "/task"}})
	answer := tr.rig.send(t, tr.wf.Request(t, *route, testserver.TourRequest{As: tr.worker}, ""))
	var task report.AgentTask
	if answer.status == http.StatusOK {
		if err := json.Unmarshal(answer.body, &task); err != nil {
			t.Fatalf("decode the worker's task %s: %v", answer, err)
		}
	}
	return answer, task
}

func (tr *spaTrial) submission(p spaPull) report.Submission {
	return report.Submission{Launch: 1, BindingID: tr.binding.BindingID, Facts: report.Facts{
		Summary: "Widget support is ready.", Commit: p.head, Body: `{}`, PullRequest: p.claim(),
	}}
}

func (tr *spaTrial) report(t *testing.T, caller, key string, submission report.Submission) (httpAnswer, int) {
	t.Helper()
	var answer httpAnswer
	reads := tr.rig.github.as(caller, func() {
		answer = tr.rig.send(t, tr.wf.ReportRequest(t, tr.attempt, tr.worker, submission, key))
	})
	return answer, reads
}

func (tr *spaTrial) receipt(t *testing.T, answer httpAnswer, promise string) report.Receipt {
	t.Helper()
	var receipt report.Receipt
	if err := json.Unmarshal(answer.body, &receipt); answer.status != http.StatusOK || err != nil || receipt.ID == "" {
		t.Fatalf("%s: the report = %s, want HTTP 200 with a receipt: %v", promise, answer, err)
	}
	return receipt
}

func (tr *spaTrial) receipts(t *testing.T) (all, current, events int64) {
	t.Helper()
	all = apitest.CountRows(t, tr.wf.Database, `select count(*) from workflow_run_reports where issue_key = $1 and run_id = $2`,
		tr.wf.Issue.Key, tr.attempt)
	current = apitest.CountRows(t, tr.wf.Database, `select count(*) from workflow_run_reports
		where issue_key = $1 and run_id = $2 and state in ('accepted','applied')`, tr.wf.Issue.Key, tr.attempt)
	events = apitest.CountRows(t, tr.wf.Database, `select count(*) from events
		where issue_key = $1 and type = 'workflow.report.accepted'`, tr.wf.Issue.Key)
	return all, current, events
}

func (tr *spaTrial) requireReceipts(t *testing.T, want int64, promise string) {
	t.Helper()
	if all, current, events := tr.receipts(t); all != want || current != want || events != want {
		t.Errorf("%s: Dispatch holds %d receipts, %d of them current, and %d acceptance events for %s, want %d of each",
			promise, all, current, events, tr.attempt, want)
	}
}

type spaRecord struct {
	project, issue, task, attempt string
	launch                        int64
	repository                    string
	number                        int
	repoID, pullID                int64
	head, receipt                 string
	checked                       bool
}

func (tr *spaTrial) record(t *testing.T) spaRecord {
	t.Helper()
	var rec spaRecord
	var repoID, pullID *int64
	var repository *string
	var number *int
	err := tr.wf.Database.Pool.QueryRow(t.Context(), `select i.project_key, r.issue_key, a.task_key, r.run_id::text, r.launch,
			r.result_pull_request->>'repository', (r.result_pull_request->>'number')::int,
			r.pull_repository_id, r.pull_request_id, r.commit_id, r.id::text, r.pull_identity_checked
		from workflow_run_reports r
		join issues i on i.key = r.issue_key
		join workflow_task_attempts a on a.issue_key = r.issue_key and a.id = r.run_id
		where r.issue_key = $1 and r.run_id = $2 and r.state in ('accepted','applied')`, tr.wf.Issue.Key, tr.attempt).
		Scan(&rec.project, &rec.issue, &rec.task, &rec.attempt, &rec.launch, &repository, &number, &repoID, &pullID, &rec.head, &rec.receipt, &rec.checked)
	if err != nil {
		t.Fatalf("read the stored receipt of %s: %v", tr.attempt, err)
	}
	if repository != nil {
		rec.repository = *repository
	}
	if number != nil {
		rec.number = *number
	}
	if repoID != nil {
		rec.repoID = *repoID
	}
	if pullID != nil {
		rec.pullID = *pullID
	}
	return rec
}

func (tr *spaTrial) wantRecord(p spaPull, receipt string) spaRecord {
	return spaRecord{project: tr.project, issue: tr.wf.Issue.Key, task: tr.taskKey, attempt: tr.attempt, launch: 1,
		repository: p.repo, number: p.number, repoID: p.repoID, pullID: p.pullID, head: p.head, receipt: receipt, checked: true}
}

func spaRequireNoReads(t *testing.T, reads int, caller, promise string) {
	t.Helper()
	if reads != 0 {
		t.Errorf("%s: %s asked GitHub for the pull's identity %d times, want none", promise, caller, reads)
	}
}

// TestAssignedLaunchWaitsForItsSignedPullEvent prepares an assigned implementer launch on real Dispatch, its listener
// and NATS before the pull's signed event, while planning's read of the pull is stored and a GitHub stand-in could
// answer its identity; after the event it compares the launch and its receipt with those of a pull whose event came first.
func TestAssignedLaunchWaitsForItsSignedPullEvent(t *testing.T) {
	t.Parallel()
	r := spaStart(t)
	early, p := r.assign(t, 71, "c7c70001c7c70002c7c70003c7c70004c7c70005")

	var plannedRepoID, plannedPullID int64
	if err := r.base.Database.Pool.QueryRow(t.Context(), `select coalesce(original_repository_id, 0), coalesce(original_pull_request_id, 0)
		from workflow_task_pull_requests where issue_key = $1 and repo = $2 and number = $3`, early.wf.Issue.Key, p.repo, p.number).
		Scan(&plannedRepoID, &plannedPullID); err != nil || plannedRepoID != p.repoID || plannedPullID != p.pullID {
		t.Fatalf("planning kept repository ID %d and pull ID %d for %s#%d, want %d and %d: %v",
			plannedRepoID, plannedPullID, p.repo, p.number, p.repoID, p.pullID, err)
	}
	planned := r.head(t, p)
	if !planned.found || planned.signed || planned.repoID != p.repoID || planned.pullID != p.pullID || planned.head != p.head {
		t.Fatalf("planning's read left the pull record %+v, want an unsigned record of repository ID %d, pull ID %d at %s",
			planned, p.repoID, p.pullID, p.head)
	}
	var couldAnswer struct {
		ID   int64 `json:"id"`
		Base struct {
			Repo struct {
				ID int64 `json:"id"`
			} `json:"repo"`
		} `json:"base"`
	}
	if reads := r.github.as(spaOwnCheck, func() {
		response, err := dispatchTestClient.Get(fmt.Sprintf("%s/repos/%s/pulls/%d", r.github.url, p.repo, p.number))
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		if err := json.NewDecoder(response.Body).Decode(&couldAnswer); err != nil || response.StatusCode != http.StatusOK {
			t.Fatalf("the GitHub stand-in answered HTTP %d for %s#%d: %v", response.StatusCode, p.repo, p.number, err)
		}
	}); reads != 1 || couldAnswer.ID != p.pullID || couldAnswer.Base.Repo.ID != p.repoID {
		t.Fatalf("the GitHub stand-in counted %d reads and named pull ID %d in repository %d, want one read of pull ID %d in %d",
			reads, couldAnswer.ID, couldAnswer.Base.Repo.ID, p.pullID, p.repoID)
	}

	answer, launchReads := early.launch(t)
	if answer.status != http.StatusServiceUnavailable || answer.code() != spaPendingCode {
		t.Errorf("an assigned launch prepared before its signed pull event answered HTTP %d, want HTTP 503 %s: %s",
			answer.status, spaPendingCode, answer)
	}
	spaRequireNoReads(t, launchReads, spaLaunchPath, "an assigned launch prepared before its signed pull event")
	rows := early.launchRows(t)
	if len(rows) != 0 {
		t.Errorf("an assigned launch prepared before its signed pull event bound the launches %+v, want none", rows)
	}
	if h := r.head(t, p); h != planned {
		t.Errorf("an assigned launch prepared before its signed pull event changed the pull record to %+v from %+v", h, planned)
	}
	waiting, task := early.workerTask(t)
	if waiting.status != http.StatusNotFound || waiting.code() != "NO_TASK_READY" {
		t.Errorf("the worker of an assigned launch prepared before its signed pull event read %s %+v, want HTTP 404 NO_TASK_READY", waiting, task)
	}
	refused, reportReads := early.report(t, spaSubmitPath, uuid.NewString(), early.submission(p))
	spaRequireNoReads(t, reportReads, spaSubmitPath, "a report of an assigned launch prepared before its signed pull event")
	if refused.status < http.StatusBadRequest {
		t.Errorf("a report of an assigned launch prepared before its signed pull event = %s, want no receipt", refused)
	}
	early.requireReceipts(t, 0, "an assigned launch prepared before its signed pull event")
	all, current, events := early.receipts(t)
	t.Logf("before the signed event of %s#%d (planning kept repository ID %d, pull ID %d, head %s; GitHub could answer): "+
		"launch HTTP %d %s with %d identity reads, %d launches, worker task HTTP %d %s, report HTTP %d %s with %d identity reads, "+
		"%d receipts (%d current, %d acceptance events)",
		p.repo, p.number, plannedRepoID, plannedPullID, planned.head, answer.status, answer.code(), launchReads, len(rows),
		waiting.status, waiting.code(), refused.status, refused.code(), reportReads, all, current, events)

	r.deliver(t, p)
	if h := r.head(t, p); !h.found || !h.signed || h.repoID != p.repoID || h.pullID != p.pullID || h.head != p.head || h.issue != early.wf.Issue.Key {
		t.Fatalf("the signed event left the pull record %+v, want a signed record of repository ID %d, pull ID %d, head %s for %s",
			h, p.repoID, p.pullID, p.head, early.wf.Issue.Key)
	}
	t.Logf("the signed event left the pull record %+v", r.head(t, p))
	answer, reads := early.launch(t)
	spaRequireNoReads(t, reads, spaLaunchPath, "the assigned launch retried after its signed pull event")
	delayed := early.placement(t, answer, "the assigned launch retried after its signed pull event")

	known, q := r.assign(t, 72, "b7b70001b7b70002b7b70003b7b70004b7b70005")
	r.deliver(t, q)
	answer, reads = known.launch(t)
	spaRequireNoReads(t, reads, spaLaunchPath, "an assigned launch of a pull whose signed event came first")
	direct := known.placement(t, answer, "an assigned launch of a pull whose signed event came first")

	shaped := delayed
	shaped.PlaceKey, shaped.Revision, shaped.PullRequest = direct.PlaceKey, direct.Revision, direct.PullRequest
	shaped.RepositoryID, shaped.PullID = direct.RepositoryID, direct.PullID
	if shaped != direct {
		t.Errorf("the launch retried after its event answered %+v, which differs from the launch of a known pull %+v beyond their own pulls", delayed, direct)
	}

	for _, c := range []struct {
		name      string
		tr        *spaTrial
		pull      spaPull
		placement report.Placement
	}{{"the launch retried after its event", early, p, delayed}, {"the launch of a known pull", known, q, direct}} {
		if want := c.tr.wantPlacement(c.pull); c.placement != want {
			t.Errorf("%s answered the placement %+v, want %+v", c.name, c.placement, want)
		}
		if rows, want := c.tr.launchRows(t), c.tr.wantLaunchRow(c.pull); len(rows) != 1 || rows[0] != want {
			t.Errorf("%s stored the launches %+v, want only %+v", c.name, rows, want)
		}
		taskAnswer, task := c.tr.workerTask(t)
		if taskAnswer.status != http.StatusOK || task.Issue != c.tr.wf.Issue.Key || task.TaskKey != c.tr.taskKey ||
			task.Attempt != c.tr.attempt || task.Launch != 1 || task.BindingID != c.tr.binding.BindingID || task.TeamRun != c.tr.binding.TeamRun {
			t.Errorf("the worker of %s read %s %+v, want launch 1 of %s of %s on %s with binding %s",
				c.name, taskAnswer, task, c.tr.attempt, c.tr.taskKey, c.tr.wf.Issue.Key, c.tr.binding.BindingID)
		}

		replayed, reads := c.tr.launch(t)
		spaRequireNoReads(t, reads, spaLaunchPath, "the replay of "+c.name)
		if got := c.tr.placement(t, replayed, "the replay of "+c.name); got != c.placement {
			t.Errorf("the replay of %s answered the placement %+v, want %+v", c.name, got, c.placement)
		}
		if rows, want := c.tr.launchRows(t), c.tr.wantLaunchRow(c.pull); len(rows) != 1 || rows[0] != want {
			t.Errorf("the replay of %s left the launches %+v, want only %+v", c.name, rows, want)
		}

		key := uuid.NewString()
		submission := c.tr.submission(c.pull)
		accepted, reads := c.tr.report(t, spaSubmitPath, key, submission)
		spaRequireNoReads(t, reads, spaSubmitPath, "the report after "+c.name)
		receipt := c.tr.receipt(t, accepted, "the report after "+c.name)
		if !receipt.ForLaunch(c.tr.wf.Issue.Key, c.tr.attempt, 1, c.tr.session) || receipt.Status != report.Accepted ||
			receipt.Commit != c.pull.head || receipt.PullRequest == nil || *receipt.PullRequest != *c.pull.claim() {
			t.Errorf("the report after %s returned %+v, want the accepted receipt of %s/%s/1 by %s at %s with pull %+v",
				c.name, receipt, c.tr.wf.Issue.Key, c.tr.attempt, c.tr.session, c.pull.head, *c.pull.claim())
		}
		if got, want := c.tr.record(t), c.tr.wantRecord(c.pull, receipt.ID); got != want {
			t.Errorf("the report after %s stored the receipt %+v, want %+v", c.name, got, want)
		}
		again, reads := c.tr.report(t, spaReplayPath, key, submission)
		spaRequireNoReads(t, reads, spaReplayPath, "the replay of the report after "+c.name)
		if got := c.tr.receipt(t, again, "the replay of the report after "+c.name); got.ID != receipt.ID || got.Commit != receipt.Commit ||
			got.PullRequest == nil || *got.PullRequest != *c.pull.claim() {
			t.Errorf("the replay of the report after %s returned %+v, want receipt %s of %+v at %s", c.name, got, receipt.ID, *c.pull.claim(), c.pull.head)
		}
		c.tr.requireReceipts(t, 1, "the report after "+c.name)
		t.Logf("%s: placement %+v, stored launches %+v, worker task %s/%s/%d binding %s, receipt %s %s at %s with pull %+v, stored receipt %+v",
			c.name, c.placement, c.tr.launchRows(t), task.Issue, task.Attempt, task.Launch, task.BindingID,
			receipt.ID, receipt.Status, receipt.Commit, receipt.PullRequest, c.tr.record(t))
	}
}
