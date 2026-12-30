package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os/exec"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

const rulesWebhookSecretEvent = "results-rules-webhook-secret"

const rulesListenerAPITokenEvent = "results-rules-listener"

const rulesDispatchAppID = "4242"

var rulesDeliveriesEvent atomic.Int64

type rulesListenerEvent struct {
	process       *cmdtest.Process
	port          int
	ci            *envoybustest.Client
	ciStream      string
	receiptReader cievents.StoreReader
}

func startRulesListenerFromEvent(t *testing.T, pool *store.Pool, natsURL, binary, machineID string) *rulesListenerEvent {
	return startRulesListenerOnEvent(t, pool, natsURL, binary, machineID, cievidence.CopiesStream)
}

func startRulesListenerOnEvent(t *testing.T, pool *store.Pool, natsURL, binary, machineID, stream string) *rulesListenerEvent {
	t.Helper()
	if binary == "" {
		binary = cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-listener", Dir: "../listener"})
	}
	ci, err := envoybustest.Connect([]string{natsURL}, envoybustest.WithName("results-rules-ci-barrier-"+machineID))
	if err != nil {
		t.Fatalf("connect the CI barrier's client: %v", err)
	}
	t.Cleanup(ci.Close)
	testwait.Until(t, "the CI consumer "+envoybustest.DispatchCIDurable+" on "+stream, func() (string, bool) {
		_, err := ci.JS().ConsumerInfo(stream, envoybustest.DispatchCIDurable)
		return fmt.Sprint(err), err == nil
	})
	held := cmdtest.HoldPort(t)
	cmd := exec.Command(binary)
	cmd.Dir = t.TempDir()
	cmd.Env = []string{
		"PORT=" + strconv.Itoa(held.Port), "ENVOY_LISTEN_HOST=127.0.0.1", "ENVOY_MACHINE_ID=" + machineID,
		"NATS_URLS=" + natsURL, "ENVOY_API_TOKEN=" + rulesListenerAPITokenEvent,
		"ENVOY_WEBHOOKS=github", "ENVOY_GITHUB_WEBHOOK_SECRET=" + rulesWebhookSecretEvent, "ENVOY_REVIEWER_APP_ID=1",
		"ENVOY_GITHUB_CI_COPIES=on", "ENVOY_MERGE_WINDOW_APP_ID=" + rulesDispatchAppID,
		"ENVOY_NOTIFICATIONS_ALLOW_MSG_TTL=true",
	}
	held.Pass(cmd, "ENVOY_LISTEN_FD")
	listener := &rulesListenerEvent{
		process: cmdtest.Start(t, "the listener "+machineID, cmd), port: held.Port, ci: ci, ciStream: stream,
		receiptReader: cievents.NewServingReader(pool, ci),
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the output of the listener:\n%s", listener.process.Output.String())
		}
	})
	testwait.Until(t, "the listener to answer /healthz 200", func() (string, bool) {
		select {
		case <-listener.process.Exited:
			return "the listener exited:\n" + listener.process.Output.String(), true
		default:
		}
		response, err := dispatchTestClient.Get(listener.url("/healthz"))
		if err != nil {
			return err.Error(), false
		}
		defer response.Body.Close()
		body, _ := io.ReadAll(response.Body)
		return fmt.Sprintf("%d %s", response.StatusCode, body), response.StatusCode == http.StatusOK
	})
	select {
	case <-listener.process.Exited:
		t.Fatalf("the listener exited during its start:\n%s", listener.process.Output.String())
	default:
	}
	testwait.Until(t, "the listener to take a ping delivery", func() (string, bool) {
		status, answer, err := listener.send(testwait.Context(t), "ping", map[string]any{"zen": "Keep it logically awesome.", "hook_id": 1})
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("%d %s", status, answer), status >= 200 && status <= 299
	})
	return listener
}

func (l *rulesListenerEvent) url(path string) string {
	return "http://127.0.0.1:" + strconv.Itoa(l.port) + path
}

var rulesCIEvents = []string{
	contracts.GithubWorkflowJob, contracts.GithubWorkflowRun, contracts.GithubCheckRun, contracts.GithubCheckSuite,
	contracts.GithubStatusKind,
}

func (l *rulesListenerEvent) postGitHubWebhook(t *testing.T, event string, payload any) {
	t.Helper()
	l.sendGitHubWebhook(t, event, payload)
	if slices.Contains(rulesCIEvents, event) {
		l.awaitCIApplied(t)
	}
}

func (l *rulesListenerEvent) sendGitHubWebhook(t *testing.T, event string, payload any) {
	t.Helper()
	status, answer, err := l.send(testwait.Context(t), event, payload)
	if err != nil {
		t.Fatal(err)
	}
	if status < 200 || status > 299 {
		t.Fatalf("the listener answered the %s delivery %d %s, want 2xx", event, status, answer)
	}
}

func (l *rulesListenerEvent) awaitCIApplied(t testing.TB) {
	t.Helper()
	testnats.AwaitConsumed(t, l.ci.JS(), l.ciStream, envoybustest.DispatchCIDurable, "Dispatch's CI intake to apply every CI copy the stream holds")
	l.awaitCIReceiptCoverage(t)
}

func (l *rulesListenerEvent) awaitCIReceiptCoverage(t testing.TB) {
	t.Helper()
	awaitCIReceiptCoverage(t, l.receiptReader)
}

func awaitCIReceiptCoverage(t testing.TB, reader cievents.StoreReader) {
	t.Helper()
	ctx := testwait.Context(t)
	testwait.Until(t, "Dispatch's CI intake to apply every CI receipt and record its checkpoint", func() (string, bool) {
		_, covered, err := reader.AtReceiptBoundary(ctx)
		return fmt.Sprintf("receipt coverage=%t, err=%v", covered, err), covered && err == nil
	})
}

type rulesCIWaitFailure string

type rulesCIWaitProbe struct {
	testing.TB
	deadline time.Time
}

func (p rulesCIWaitProbe) Deadline() (time.Time, bool) { return p.deadline, true }

func (p rulesCIWaitProbe) Fatalf(format string, args ...any) {
	panic(rulesCIWaitFailure(fmt.Sprintf(format, args...)))
}

func (p rulesCIWaitProbe) failure(l *rulesListenerEvent) (text string) {
	defer func() {
		if value := recover(); value != nil {
			if failure, ok := value.(rulesCIWaitFailure); ok {
				text = string(failure)
				return
			}
			panic(value)
		}
	}()
	l.awaitCIApplied(p)
	return ""
}

func TestResultsRulesFixtureWaitsForTheReceiptConsumer(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	client, err := envoybustest.Connect([]string{url})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	js := client.JS()
	if err := envoybustest.ProvisionCIEvidence(js, 1); err != nil {
		t.Fatal(err)
	}
	pool := storetest.Open(t).Pool
	stream, err := client.CIStreamInfo(t.Context(), cievidence.ReceiptsStream)
	if err != nil {
		t.Fatal(err)
	}
	consumer, err := client.CIConsumerInfoOn(t.Context(), cievidence.ReceiptsStream, cievidence.ReceiptsDurable)
	if err != nil || !consumer.Exists {
		t.Fatalf("read the receipt consumer: %+v, err=%v", consumer, err)
	}
	if _, err := pool.Exec(t.Context(), `insert into ci_event_positions
		(durable, worker, stream_epoch, consumer_created, last_applied_seq, last_applied_published_at, last_commit_at)
		values ($1, 0, $2, $3, 0, now(), now())`, cievidence.ReceiptsDurable, stream.Epoch, consumer.Created); err != nil {
		t.Fatal(err)
	}
	listener := &rulesListenerEvent{
		ci: client, ciStream: cievidence.CopiesStream, receiptReader: cievents.NewServingReader(pool, client),
	}
	receiptSubject := cievidence.ReceiptsSubjectPrefix + "acme.widgets.check_run.completed"
	receipt, err := js.Publish(receiptSubject, []byte("the receipt that intake still owes"))
	if err != nil || receipt == nil || receipt.Stream != cievidence.ReceiptsStream {
		t.Fatalf("publish the held receipt: ack=%+v, err=%v", receipt, err)
	}

	requireWaitFailure := func(what string) {
		t.Helper()
		probe := rulesCIWaitProbe{TB: t, deadline: testwait.DeadlineGivingUpAt(time.Now().Add(500 * time.Millisecond))}
		got := probe.failure(listener)
		if !strings.Contains(got, "apply every CI receipt") {
			t.Errorf("%s: wait returned %q, want a receipt wait failure", what, got)
		} else {
			t.Logf("%s: %s", what, got)
		}
	}
	info, err := js.ConsumerInfo(cievidence.ReceiptsStream, cievidence.ReceiptsDurable)
	if err != nil || info.AckFloor.Stream >= receipt.Sequence {
		t.Fatalf("the receipt must be pending: info=%+v, receipt=%+v, err=%v", info, receipt, err)
	}
	requireWaitFailure("while the receipt is still pending")

	sub, err := js.PullSubscribe(cievidence.ReceiptsSubjects, "", natsgo.Bind(cievidence.ReceiptsStream, cievidence.ReceiptsDurable))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	held, err := sub.Fetch(1, natsgo.Context(testwait.Context(t)))
	if err != nil || len(held) != 1 || held[0].Subject != receiptSubject {
		t.Fatalf("fetch the held receipt: messages=%d, err=%v", len(held), err)
	}
	if err := held[0].AckSync(); err != nil {
		t.Fatal(err)
	}
	info, err = js.ConsumerInfo(cievidence.ReceiptsStream, cievidence.ReceiptsDurable)
	if err != nil || info.AckFloor.Stream != receipt.Sequence {
		t.Fatalf("the broker must have acknowledged the receipt: info=%+v, receipt=%+v, err=%v", info, receipt, err)
	}
	requireWaitFailure("after acknowledgement while the committed checkpoint still lags")
	if tag, err := pool.Exec(t.Context(), `update ci_event_positions set last_applied_seq = $1
		where durable = $2 and worker = 0`, int64(receipt.Sequence), cievidence.ReceiptsDurable); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("advance the committed receipt checkpoint: tag=%v, err=%v", tag, err)
	}
	listener.awaitCIApplied(t)

	if err := js.DeleteConsumer(cievidence.ReceiptsStream, cievidence.ReceiptsDurable); err != nil {
		t.Fatal(err)
	}
	if _, err := js.ConsumerInfo(cievidence.ReceiptsStream, cievidence.ReceiptsDurable); !errors.Is(err, natsgo.ErrConsumerNotFound) {
		t.Fatalf("look up the removed receipt consumer: %v", err)
	}
	requireWaitFailure("with the receipt consumer missing")
}

func (l *rulesListenerEvent) send(ctx context.Context, event string, payload any) (int, []byte, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return 0, nil, fmt.Errorf("encode the %s delivery: %w", event, err)
	}
	mac := hmac.New(sha256.New, []byte(rulesWebhookSecretEvent))
	mac.Write(body)
	delivery := fmt.Sprintf("results-rules-%d-%d", time.Now().UnixNano(), rulesDeliveriesEvent.Add(1))
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, l.url("/webhook/github"), bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-GitHub-Delivery", delivery)
	request.Header.Set("X-GitHub-Event", event)
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	request.Header.Set("X-GitHub-Hook-Installation-Target-Type", "integration")
	request.Header.Set("X-GitHub-Hook-Installation-Target-ID", rulesDispatchAppID)
	response, err := dispatchTestClient.Do(request)
	if err != nil {
		return 0, nil, fmt.Errorf("post the %s delivery %s to the listener: %w", event, delivery, err)
	}
	defer response.Body.Close()
	answer, _ := io.ReadAll(response.Body)
	return response.StatusCode, answer, nil
}

func rulesPullRequestsEvent(repo, head string, number int) (branch string, pullRequests []any) {
	if number == 0 {
		return "main", []any{}
	}
	_, name, _ := strings.Cut(repo, "/")
	branch = fmt.Sprintf("legion/pr-%d", number)
	repository := map[string]any{"name": name, "url": "https://api.github.com/repos/" + repo}
	return branch, []any{map[string]any{
		"number": number, "url": fmt.Sprintf("https://api.github.com/repos/%s/pulls/%d", repo, number),
		"head": map[string]any{"ref": branch, "sha": head, "repo": repository},
		"base": map[string]any{"ref": "main", "sha": rulesObjectIDEvent("base of " + head), "repo": repository},
	}}
}

func rulesRepositoryEvent(repo string) map[string]any {
	owner, name, _ := strings.Cut(repo, "/")
	return map[string]any{"id": rulesInstallationsEvent[repo], "name": name, "full_name": repo, "owner": map[string]any{"login": owner}}
}

func rulesWorkflowRunWebhookEvent(repo, head string, pullRequest int, action string, run rulesWorkflowRunEvent) map[string]any {
	status := run.Status
	if status == "" {
		status = map[string]string{"requested": "queued", "in_progress": "in_progress", "completed": "completed"}[action]
	}
	conclusion := ""
	if status == "completed" {
		conclusion = run.Conclusion
	}
	branch, pullRequests := rulesPullRequestsEvent(repo, head, pullRequest)
	repository := rulesRepositoryEvent(repo)
	return map[string]any{
		"action": action,
		"workflow_run": map[string]any{
			"id": run.ID, "name": path.Base(run.Path), "path": run.Path, "head_sha": head, "head_branch": branch,
			"event": run.Event, "status": status, "conclusion": nullableEvent(conclusion),
			"run_attempt": run.RunAttempt, "run_started_at": nullableEvent(run.RunStartedAt), "check_suite_id": run.CheckSuiteID,
			"pull_requests": pullRequests, "head_repository": repository, "repository": repository,
			"html_url": fmt.Sprintf("https://github.com/%s/actions/runs/%d", repo, run.ID),
		},
		"repository":   repository,
		"installation": map[string]any{"id": rulesInstallationsEvent[repo]},
		"sender":       map[string]any{"login": "github-actions[bot]", "type": "Bot"},
	}
}

const rulesSuiteCreatedAt = "2026-11-01T00:00:00Z"

func rulesCheckRunWebhookEvent(repo, head string, pullRequest int, action string, run map[string]any) map[string]any {
	branch, pullRequests := rulesPullRequestsEvent(repo, head, pullRequest)
	checkRun := maps.Clone(run)
	suite := map[string]any{"head_branch": branch, "head_sha": head, "created_at": rulesSuiteCreatedAt}
	if listed, ok := run["check_suite"].(map[string]any); ok {
		suite["id"] = listed["id"]
	}
	checkRun["head_sha"], checkRun["check_suite"], checkRun["pull_requests"] = head, suite, pullRequests
	return map[string]any{
		"action":       action,
		"check_run":    checkRun,
		"repository":   rulesRepositoryEvent(repo),
		"installation": map[string]any{"id": rulesInstallationsEvent[repo]},
		"sender":       map[string]any{"login": "github-actions[bot]", "type": "Bot"},
	}
}

func (l *rulesListenerEvent) postCheckRun(t *testing.T, repo, head string, pullRequest int, action string, run map[string]any) {
	t.Helper()
	l.postGitHubWebhook(t, "check_run", rulesCheckRunWebhookEvent(repo, head, pullRequest, action, run))
}

func (l *rulesListenerEvent) postWorkflowRun(t *testing.T, repo, head string, pullRequest int, action string, run rulesWorkflowRunEvent) {
	t.Helper()
	l.postGitHubWebhook(t, "workflow_run", rulesWorkflowRunWebhookEvent(repo, head, pullRequest, action, run))
}

func (l *rulesListenerEvent) postCheckRuns(t *testing.T, repo, head string, number int, runs ...map[string]any) {
	t.Helper()
	l.sendCheckRuns(t, repo, head, number, runs...)
	l.awaitCIApplied(t)
}

func (l *rulesListenerEvent) sendCheckRuns(t *testing.T, repo, head string, number int, runs ...map[string]any) {
	t.Helper()
	for _, run := range runs {
		action := "created"
		if run["status"] == "completed" {
			action = "completed"
		}
		l.sendGitHubWebhook(t, "check_run", rulesCheckRunWebhookEvent(repo, head, number, action, run))
	}
}

func (l *rulesListenerEvent) postWorkflowRuns(t *testing.T, repo, head string, number int, attempts ...rulesWorkflowRunEvent) {
	t.Helper()
	l.sendWorkflowRuns(t, repo, head, number, attempts...)
	l.awaitCIApplied(t)
}

func (l *rulesListenerEvent) sendWorkflowRuns(t *testing.T, repo, head string, number int, attempts ...rulesWorkflowRunEvent) {
	t.Helper()
	for _, attempt := range attempts {
		action := "completed"
		if attempt.Conclusion == "" {
			action = "in_progress"
		}
		l.sendGitHubWebhook(t, "workflow_run", rulesWorkflowRunWebhookEvent(repo, head, number, action, attempt))
	}
}

type rulesCheckSuite struct {
	ID         any
	App        any
	Count      int
	Conclusion string
}

var rulesSuiteClock = struct {
	sync.Mutex
	last map[string]int64
}{last: map[string]int64{}}

func rulesSuiteUpdated(id any) string {
	rulesSuiteClock.Lock()
	defer rulesSuiteClock.Unlock()
	key := fmt.Sprint(id)
	next := max(time.Now().Unix(), rulesSuiteClock.last[key]+1)
	rulesSuiteClock.last[key] = next
	return time.Unix(next, 0).UTC().Format(time.RFC3339)
}

func rulesCheckSuiteWebhook(repo, head string, pullRequest int, action string, suite rulesCheckSuite) map[string]any {
	branch, pullRequests := rulesPullRequestsEvent(repo, head, pullRequest)
	conclusion := suite.Conclusion
	if conclusion == "" {
		conclusion = "success"
	}
	return map[string]any{
		"action": action,
		"check_suite": map[string]any{
			"id": suite.ID, "head_sha": head, "head_branch": branch, "status": "completed", "conclusion": conclusion,
			"latest_check_runs_count": suite.Count, "app": suite.App, "pull_requests": pullRequests,
			"created_at": rulesSuiteCreatedAt, "updated_at": rulesSuiteUpdated(suite.ID),
		},
		"repository":   rulesRepositoryEvent(repo),
		"installation": map[string]any{"id": rulesInstallationsEvent[repo]},
		"sender":       map[string]any{"login": "github-actions[bot]", "type": "Bot"},
	}
}

func (l *rulesListenerEvent) postCheckSuite(t *testing.T, repo, head string, pullRequest int, suite rulesCheckSuite) {
	t.Helper()
	l.postGitHubWebhook(t, "check_suite", rulesCheckSuiteWebhook(repo, head, pullRequest, "completed", suite))
}

func (l *rulesListenerEvent) sendCheckSuite(t *testing.T, repo, head string, pullRequest int, suite rulesCheckSuite) {
	t.Helper()
	l.sendGitHubWebhook(t, "check_suite", rulesCheckSuiteWebhook(repo, head, pullRequest, "completed", suite))
}

func rulesWorkflowJobWebhook(repo, head string, attempt rulesWorkflowRunEvent, run map[string]any) map[string]any {
	action := "in_progress"
	if run["status"] == "completed" {
		action = "completed"
	}
	return map[string]any{
		"action": action,
		"workflow_job": map[string]any{
			"id": run["id"], "run_id": attempt.ID, "run_attempt": attempt.RunAttempt, "name": run["name"],
			"workflow_name": path.Base(attempt.Path), "head_sha": head, "status": run["status"], "conclusion": run["conclusion"],
			"started_at": run["started_at"], "completed_at": run["completed_at"], "html_url": run["html_url"],
		},
		"repository":   rulesRepositoryEvent(repo),
		"installation": map[string]any{"id": rulesInstallationsEvent[repo]},
		"sender":       map[string]any{"login": "github-actions[bot]", "type": "Bot"},
	}
}

func (l *rulesListenerEvent) postWorkflowJobs(t *testing.T, repo, head string, attempt rulesWorkflowRunEvent, runs ...map[string]any) {
	t.Helper()
	for _, run := range runs {
		l.sendGitHubWebhook(t, contracts.GithubWorkflowJob, rulesWorkflowJobWebhook(repo, head, attempt, run))
	}
	l.awaitCIApplied(t)
}

func rulesSuitesOf(runs []map[string]any) []rulesCheckSuite {
	var suites []rulesCheckSuite
	index := map[string]int{}
	for _, run := range runs {
		listed, ok := run["check_suite"].(map[string]any)
		if !ok || listed["id"] == nil {
			continue
		}
		key := fmt.Sprint(listed["id"])
		at, seen := index[key]
		if !seen {
			at = len(suites)
			index[key] = at
			suites = append(suites, rulesCheckSuite{ID: listed["id"], App: run["app"]})
		}
		suites[at].Count++
		if rulesFailedEvent(run) {
			suites[at].Conclusion = "failure"
		}
	}
	return suites
}

func (l *rulesListenerEvent) postWholeHead(t *testing.T, repo, head string, number int, runs []map[string]any, attempts ...rulesWorkflowRunEvent) {
	t.Helper()
	l.sendCheckRuns(t, repo, head, number, runs...)
	l.sendWorkflowRuns(t, repo, head, number, attempts...)
	for _, suite := range rulesSuitesOf(runs) {
		l.sendCheckSuite(t, repo, head, number, suite)
	}
	l.awaitCIApplied(t)
}

func rulesCountedSuiteEvent(number int) rulesWorkflowRunEvent {
	return rulesWorkflowRunEvent{
		ID: 48800000000 + int64(number), CheckSuiteID: 131800000000 + int64(number), Path: ".github/workflows/ci.yaml",
		Event: "pull_request", RunAttempt: 1, RunStartedAt: "2026-12-03T09:00:00Z", Conclusion: "success",
	}
}

func rulesAppSuite(number int, app int64) int64 { return 131900000000 + int64(number)*100000 + app }

func (s *rulesServerEvent) serveHead(t *testing.T, repo, head string, number int, runs ...map[string]any) []map[string]any {
	t.Helper()
	suite := rulesCountedSuiteEvent(number)
	listed := make([]map[string]any, len(runs))
	for index, run := range runs {
		listed[index] = run
		if _, named := run["check_suite"]; named {
			continue
		}
		app, _ := run["app"].(map[string]any)
		appID, err := strconv.ParseInt(fmt.Sprint(app["id"]), 10, 64)
		if err != nil {
			t.Fatalf("check run %v names no App id: %v", run["id"], err)
		}
		listed[index] = maps.Clone(run)
		if appID != rulesActionsAppEvent {
			listed[index]["check_suite"] = map[string]any{"id": rulesAppSuite(number, appID)}
			continue
		}
		listed[index]["check_suite"] = map[string]any{"id": suite.CheckSuiteID}
		listed[index]["started_at"] = "2026-12-03T09:01:00Z"
	}
	s.listener.postWholeHead(t, repo, head, number, listed, suite)
	return listed
}

func (s *rulesServerEvent) ciSettled(t *testing.T, issue string, number int, head string) {
	t.Helper()
	records := ciStateBucket(t, s.natsURL)
	key := cirecord.Key(rulesOwnerEvent, rulesNameEvent, strconv.Itoa(number), head)
	testwait.Until(t, fmt.Sprintf("the listener to publish its settlement of #%d at %s", number, head), func() (string, bool) {
		entry, err := records.Get(key)
		if err != nil {
			return fmt.Sprintf("read %s: %v", key, err), false
		}
		var state cirecord.State
		if err := json.Unmarshal(entry.Value(), &state); err != nil {
			return fmt.Sprintf("decode %s: %v", key, err), false
		}
		return fmt.Sprintf("settled_emitted %t, emitted_count %d", state.SettledEmitted, state.EmittedCount), state.SettledEmitted
	})
	testnats.AwaitConsumed(t, s.publisher.JS(), testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable, "Dispatch's delivery intake to take every envelope")
	s.listener.awaitCIApplied(t)
	s.awaitMarksTaken(t, issue)
}

func (s *rulesServerEvent) awaitMarksTaken(t *testing.T, issue string) {
	t.Helper()
	wake := s.checkStateRetryWake(t)
	ctx := testwait.Context(t)
	testwait.Until(t, "the check states settler to take every mark of "+issue, func() (string, bool) {
		var marks int
		err := s.database.Pool.QueryRow(ctx, `select count(*) from check_states_owed where issue_key = $1`, issue).Scan(&marks)
		if err == nil && marks != 0 {
			wake(issue)
		}
		return fmt.Sprintf("check_states_owed holds %d marks of %s (%v)", marks, issue, err), err == nil && marks == 0
	})
}

func ambiguousSuiteOf(run map[string]any) string {
	suite, _ := run["check_suite"].(map[string]any)
	return fmt.Sprint(suite["id"])
}

func ambiguousPostHead(t *testing.T, server *rulesServerEvent, repo, head string, number int, runs []map[string]any, placed map[string]int, attempts ...rulesWorkflowRunEvent) {
	t.Helper()
	listener := server.listener
	listener.sendCheckRuns(t, repo, head, number, runs...)
	listener.sendWorkflowRuns(t, repo, head, number, attempts...)
	newest := map[string]rulesWorkflowRunEvent{}
	for _, attempt := range attempts {
		key := strconv.FormatInt(attempt.CheckSuiteID, 10)
		if held, ok := newest[key]; !ok || attempt.RunAttempt > held.RunAttempt {
			newest[key] = attempt
		}
	}
	for _, suite := range rulesSuitesOf(runs) {
		if attempt := newest[fmt.Sprint(suite.ID)]; attempt.RunAttempt > 1 {
			suite.Count, suite.Conclusion = 0, ""
			for _, run := range runs {
				if ambiguousSuiteOf(run) != fmt.Sprint(suite.ID) || placed[fmt.Sprint(run["id"])] != attempt.RunAttempt {
					continue
				}
				listener.sendGitHubWebhook(t, "workflow_job", ambiguousWorkflowJobWebhook(repo, head, number, run, attempt))
				suite.Count++
				if rulesFailedEvent(run) {
					suite.Conclusion = "failure"
				}
			}
		}
		listener.sendCheckSuite(t, repo, head, number, suite)
	}
	listener.awaitCIApplied(t)
}

func ambiguousNewestOfEachName(t *testing.T, runs []map[string]any, attempts []rulesWorkflowRunEvent) map[string]int {
	t.Helper()
	newest := map[string]int{}
	for _, attempt := range attempts {
		key := strconv.FormatInt(attempt.CheckSuiteID, 10)
		newest[key] = max(newest[key], attempt.RunAttempt)
	}
	type name struct{ suite, name string }
	highest := map[name]int64{}
	for _, run := range runs {
		id, err := strconv.ParseInt(fmt.Sprint(run["id"]), 10, 64)
		if err != nil {
			t.Fatalf("the check run %v has no whole id: %v", run["id"], err)
		}
		key := name{ambiguousSuiteOf(run), fmt.Sprint(run["name"])}
		highest[key] = max(highest[key], id)
	}
	placed := map[string]int{}
	for key, id := range highest {
		if attempt := newest[key.suite]; attempt > 1 {
			placed[strconv.FormatInt(id, 10)] = attempt
		}
	}
	return placed
}

func ambiguousWorkflowJobWebhook(repo, head string, number int, run map[string]any, attempt rulesWorkflowRunEvent) map[string]any {
	branch, _ := rulesPullRequestsEvent(repo, head, number)
	action := "completed"
	if run["status"] != "completed" {
		action = "in_progress"
	}
	return map[string]any{
		"action": action,
		"workflow_job": map[string]any{
			"id": run["id"], "run_id": attempt.ID, "run_attempt": attempt.RunAttempt, "workflow_name": path.Base(attempt.Path),
			"head_sha": head, "head_branch": branch, "name": run["name"], "status": run["status"],
			"conclusion": run["conclusion"], "started_at": run["started_at"], "completed_at": run["completed_at"],
			"html_url":      run["html_url"],
			"run_url":       fmt.Sprintf("https://api.github.com/repos/%s/actions/runs/%d", repo, attempt.ID),
			"check_run_url": fmt.Sprintf("https://api.github.com/repos/%s/check-runs/%v", repo, run["id"]),
		},
		"repository":   rulesRepositoryEvent(repo),
		"installation": map[string]any{"id": rulesInstallationsEvent[repo]},
		"sender":       map[string]any{"login": "github-actions[bot]", "type": "Bot"},
	}
}
