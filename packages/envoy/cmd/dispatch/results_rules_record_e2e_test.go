//go:build e2e

package main

// The listener of the result-rule tests (results_rules_*_e2e_test.go) and the GitHub webhooks a
// test posts to it, signed, which feed Dispatch's CI record: each check_run, check_suite,
// workflow_run, workflow_job and status delivery (rulesListener), whose copy on GitHub's lane the
// server's CI intake applies to the record (awaitCIApplied); a head fed whole, so the record holds
// it with no gap (postWholeHead, serveHead); the ambiguous rows' feed of a head whose runs a re-run
// placed in attempts (ambiguousPostHead); and the wait until each settle of a head has stored its
// states (ciSettled).

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// rulesWebhookSecret is the secret the listener checks each GitHub delivery's signature with.
const rulesWebhookSecret = "results-rules-webhook-secret"

// rulesListenerAPIToken is the listener's ENVOY_API_TOKEN, which no test call presents.
const rulesListenerAPIToken = "results-rules-listener"

// rulesDispatchAppID is the id of the GitHub App each test's envoy-dispatch runs as (githubAppEnv's
// DISPATCH_APP_ID). It is the listener's ENVOY_MERGE_WINDOW_APP_ID, the one App whose webhook may
// deliver a status the listener copies (webhook.WithStatusApp), and every delivery the tests post
// names that App's webhook as its hook target (send), as GitHub's deliveries to an App's webhook do.
const rulesDispatchAppID = "4242"

// rulesDeliveries numbers the deliveries the tests post, so each has an id of its own.
var rulesDeliveries atomic.Int64

// rulesListener is this checkout's listener a test started, serving on the loopback port port.
// ci is a client of the test's NATS server that reads Dispatch's CI durable (awaitCIApplied).
type rulesListener struct {
	process *cmdtest.Process
	port    int
	ci      *bus.Client
}

// startRulesListenerFrom starts binary, an envoy-listener ("" builds this checkout's), as machine
// machineID on the NATS server natsURL names, which holds the stream ENVOY_NOTIFICATIONS and the
// buckets a listener copies (startRulesServerOn provisions them), with GitHub's webhooks served
// under rulesWebhookSecret and each CI delivery's copy published on GitHub's lane
// (ENVOY_GITHUB_CI_COPIES=on), a status's among them where the webhook of rulesDispatchAppID
// delivered it (ENVOY_MERGE_WINDOW_APP_ID), once /healthz answers 200, on a loopback port the test
// holds. Each copy reaches Dispatch's CI record through the server's CI intake, so it waits first
// for the intake to make its durable, dispatch-ci, which takes no copy published before it is made.
func startRulesListenerFrom(t *testing.T, natsURL, binary, machineID string) *rulesListener {
	t.Helper()
	if binary == "" {
		binary = cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-listener", Dir: "../listener"})
	}
	ci, err := bus.Connect([]string{natsURL}, bus.WithName("results-rules-ci-barrier-"+machineID))
	if err != nil {
		t.Fatalf("connect the CI barrier's client: %v", err)
	}
	t.Cleanup(ci.Close)
	testwait.Until(t, "Dispatch's CI intake to make its durable "+bus.DispatchCIDurable, func() (string, bool) {
		_, err := ci.JS().ConsumerInfo(bus.Stream, bus.DispatchCIDurable)
		return fmt.Sprint(err), err == nil
	})
	held := cmdtest.HoldPort(t)
	cmd := exec.Command(binary)
	cmd.Dir = t.TempDir()
	cmd.Env = []string{
		"PORT=" + strconv.Itoa(held.Port), "ENVOY_LISTEN_HOST=127.0.0.1", "ENVOY_MACHINE_ID=" + machineID,
		"NATS_URLS=" + natsURL, "ENVOY_API_TOKEN=" + rulesListenerAPIToken,
		"ENVOY_WEBHOOKS=github", "ENVOY_GITHUB_WEBHOOK_SECRET=" + rulesWebhookSecret, "ENVOY_REVIEWER_APP_ID=1",
		"ENVOY_GITHUB_CI_COPIES=on", "ENVOY_MERGE_WINDOW_APP_ID=" + rulesDispatchAppID,
		"ENVOY_NOTIFICATIONS_ALLOW_MSG_TTL=true",
	}
	held.Pass(cmd, "ENVOY_LISTEN_FD")
	listener := &rulesListener{process: cmdtest.Start(t, "the listener "+machineID, cmd), port: held.Port, ci: ci}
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
	// A listener can answer /healthz before its webhook route takes a delivery, which answers 503
	// until then.
	testwait.Until(t, "the listener to take a ping delivery", func() (string, bool) {
		status, answer, err := listener.send(testwait.Context(t), "ping", map[string]any{"zen": "Keep it logically awesome.", "hook_id": 1})
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("%d %s", status, answer), status >= 200 && status <= 299
	})
	return listener
}

func (l *rulesListener) url(path string) string {
	return "http://127.0.0.1:" + strconv.Itoa(l.port) + path
}

// rulesCIEvents are the GitHub events whose copies Dispatch's CI intake applies to Dispatch's CI
// record (contracts.DispatchCIFilterSubjects).
var rulesCIEvents = []string{
	contracts.GithubWorkflowJob, contracts.GithubWorkflowRun, contracts.GithubCheckRun, contracts.GithubCheckSuite,
	contracts.GithubStatusKind,
}

// postGitHubWebhook posts payload to the listener as GitHub posts a delivery of event
// (sendGitHubWebhook). The post of a delivery of rulesCIEvents returns once Dispatch's record holds
// it (awaitCIApplied).
func (l *rulesListener) postGitHubWebhook(t *testing.T, event string, payload any) {
	t.Helper()
	l.sendGitHubWebhook(t, event, payload)
	if slices.Contains(rulesCIEvents, event) {
		l.awaitCIApplied(t)
	}
}

// sendGitHubWebhook posts payload to the listener as GitHub posts a delivery of event (send), and
// fails the test unless the listener takes it (2xx), which it answers once the stream holds the
// delivery's copy. It does not wait for Dispatch's CI intake: a step that posts several deliveries
// sends each in order and awaits the intake once after the last (awaitCIApplied), since the intake
// applies the copies in the stream's order however many of them one fetch brings, and it fetches
// a lone copy only at the end of a pull's wait.
func (l *rulesListener) sendGitHubWebhook(t *testing.T, event string, payload any) {
	t.Helper()
	status, answer, err := l.send(testwait.Context(t), event, payload)
	if err != nil {
		t.Fatal(err)
	}
	if status < 200 || status > 299 {
		t.Fatalf("the listener answered the %s delivery %d %s, want 2xx", event, status, answer)
	}
}

// awaitCIApplied waits until Dispatch's CI intake has applied every CI copy the stream holds: its
// durable, dispatch-ci, has no copy left to deliver and none awaiting its acknowledgement, which
// the intake sends only once the batch that applied the copy committed. The listener answers a
// delivery 2xx once the stream holds its copy, so Dispatch's record then holds each delivery posted
// before the wait.
func (l *rulesListener) awaitCIApplied(t *testing.T) {
	t.Helper()
	testwait.Until(t, "Dispatch's CI intake to apply every CI copy the stream holds", func() (string, bool) {
		info, err := l.ci.JS().ConsumerInfo(bus.Stream, bus.DispatchCIDurable)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("%s holds %d copies to deliver and %d awaiting acknowledgement", bus.DispatchCIDurable, info.NumPending, info.NumAckPending),
			info.NumPending == 0 && info.NumAckPending == 0
	})
}

// send posts payload to the listener as GitHub posts a delivery of event to the webhook of the App
// rulesDispatchAppID: as JSON, signed with rulesWebhookSecret, under a delivery id of its own, with
// that App as its hook target, and answers the listener's status and body.
func (l *rulesListener) send(ctx context.Context, event string, payload any) (int, []byte, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return 0, nil, fmt.Errorf("encode the %s delivery: %w", event, err)
	}
	mac := hmac.New(sha256.New, []byte(rulesWebhookSecret))
	mac.Write(body)
	delivery := fmt.Sprintf("results-rules-%d-%d", time.Now().UnixNano(), rulesDeliveries.Add(1))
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

// rulesPullRequests is how a webhook of a run at head of repo names pull request number of repo, or
// none where it is 0: the run's head branch, and its pull_requests.
func rulesPullRequests(repo, head string, number int) (branch string, pullRequests []any) {
	if number == 0 {
		return "main", []any{}
	}
	_, name, _ := strings.Cut(repo, "/")
	branch = fmt.Sprintf("legion/pr-%d", number)
	repository := map[string]any{"name": name, "url": "https://api.github.com/repos/" + repo}
	return branch, []any{map[string]any{
		"number": number, "url": fmt.Sprintf("https://api.github.com/repos/%s/pulls/%d", repo, number),
		"head": map[string]any{"ref": branch, "sha": head, "repo": repository},
		"base": map[string]any{"ref": "main", "sha": rulesObjectID("base of " + head), "repo": repository},
	}}
}

// rulesRepository is repo as a webhook's repository names it.
func rulesRepository(repo string) map[string]any {
	owner, name, _ := strings.Cut(repo, "/")
	return map[string]any{"id": rulesInstallations[repo], "name": name, "full_name": repo, "owner": map[string]any{"login": owner}}
}

// rulesWorkflowRunWebhook is the payload of GitHub's workflow_run delivery of action (requested,
// in_progress or completed) for run, an attempt of a workflow run of repo at head, naming pull
// request pullRequest of repo, or none where it is 0. A caller that needs a field GitHub leaves out
// deletes it from the payload's workflow_run before it posts it (postGitHubWebhook).
func rulesWorkflowRunWebhook(repo, head string, pullRequest int, action string, run rulesWorkflowRun) map[string]any {
	status := run.Status
	if status == "" {
		status = map[string]string{"requested": "queued", "in_progress": "in_progress", "completed": "completed"}[action]
	}
	conclusion := ""
	if status == "completed" {
		conclusion = run.Conclusion
	}
	branch, pullRequests := rulesPullRequests(repo, head, pullRequest)
	repository := rulesRepository(repo)
	return map[string]any{
		"action": action,
		"workflow_run": map[string]any{
			"id": run.ID, "name": path.Base(run.Path), "path": run.Path, "head_sha": head, "head_branch": branch,
			"event": run.Event, "status": status, "conclusion": nullable(conclusion),
			"run_attempt": run.RunAttempt, "run_started_at": nullable(run.RunStartedAt), "check_suite_id": run.CheckSuiteID,
			"pull_requests": pullRequests, "head_repository": repository, "repository": repository,
			"html_url": fmt.Sprintf("https://github.com/%s/actions/runs/%d", repo, run.ID),
		},
		"repository":   repository,
		"installation": map[string]any{"id": rulesInstallations[repo]},
		"sender":       map[string]any{"login": "github-actions[bot]", "type": "Bot"},
	}
}

// rulesSuiteCreatedAt is the created_at of every check suite a webhook of these tests names: before
// the start of every run and attempt the tests give, as GitHub creates a suite before its runs, and
// long after the activation of the CI lane the harness records (startRulesServerOn), so the record
// takes each run and suite for one made after it.
const rulesSuiteCreatedAt = "2026-11-01T00:00:00Z"

// rulesCheckRunWebhook is the payload of GitHub's check_run delivery of action (created or
// completed) for run, a check run as GitHub lists it at head of repo (setRuns' runs, a fixture's
// lines), naming pull request pullRequest of repo, or none where it is 0. Its check_suite carries
// the suite's created_at (rulesSuiteCreatedAt), as GitHub's delivery does.
func rulesCheckRunWebhook(repo, head string, pullRequest int, action string, run map[string]any) map[string]any {
	branch, pullRequests := rulesPullRequests(repo, head, pullRequest)
	checkRun := maps.Clone(run)
	suite := map[string]any{"head_branch": branch, "head_sha": head, "created_at": rulesSuiteCreatedAt}
	if listed, ok := run["check_suite"].(map[string]any); ok {
		suite["id"] = listed["id"]
	}
	checkRun["head_sha"], checkRun["check_suite"], checkRun["pull_requests"] = head, suite, pullRequests
	return map[string]any{
		"action":       action,
		"check_run":    checkRun,
		"repository":   rulesRepository(repo),
		"installation": map[string]any{"id": rulesInstallations[repo]},
		"sender":       map[string]any{"login": "github-actions[bot]", "type": "Bot"},
	}
}

// postCheckRun posts the check_run delivery of action for run to the listener
// (rulesCheckRunWebhook, postGitHubWebhook).
func (l *rulesListener) postCheckRun(t *testing.T, repo, head string, pullRequest int, action string, run map[string]any) {
	t.Helper()
	l.postGitHubWebhook(t, "check_run", rulesCheckRunWebhook(repo, head, pullRequest, action, run))
}

// postWorkflowRun posts the workflow_run delivery of action for run to the listener
// (rulesWorkflowRunWebhook, postGitHubWebhook).
func (l *rulesListener) postWorkflowRun(t *testing.T, repo, head string, pullRequest int, action string, run rulesWorkflowRun) {
	t.Helper()
	l.postGitHubWebhook(t, "workflow_run", rulesWorkflowRunWebhook(repo, head, pullRequest, action, run))
}

// postCheckRuns posts each of runs to the listener as GitHub's check_run delivery at head of repo
// for pull request number (sendCheckRuns), and returns once Dispatch's record holds them all
// (awaitCIApplied).
func (l *rulesListener) postCheckRuns(t *testing.T, repo, head string, number int, runs ...map[string]any) {
	t.Helper()
	l.sendCheckRuns(t, repo, head, number, runs...)
	l.awaitCIApplied(t)
}

// sendCheckRuns sends each of runs to the listener as GitHub's check_run delivery at head of repo
// for pull request number, completed where it completed, else created, in order, and does not wait
// for Dispatch's CI intake (sendGitHubWebhook).
func (l *rulesListener) sendCheckRuns(t *testing.T, repo, head string, number int, runs ...map[string]any) {
	t.Helper()
	for _, run := range runs {
		action := "created"
		if run["status"] == "completed" {
			action = "completed"
		}
		l.sendGitHubWebhook(t, "check_run", rulesCheckRunWebhook(repo, head, number, action, run))
	}
}

// postWorkflowRuns posts each of attempts to the listener as GitHub's workflow_run delivery at head
// of repo for pull request number (sendWorkflowRuns), and returns once Dispatch's record holds them
// all (awaitCIApplied).
func (l *rulesListener) postWorkflowRuns(t *testing.T, repo, head string, number int, attempts ...rulesWorkflowRun) {
	t.Helper()
	l.sendWorkflowRuns(t, repo, head, number, attempts...)
	l.awaitCIApplied(t)
}

// sendWorkflowRuns sends each of attempts to the listener as GitHub's workflow_run delivery at head
// of repo, completed where it concluded and in progress where not, listing pull request number, as
// GitHub lists a pull request whose head a run of any event ran at, in order, and does not wait for
// Dispatch's CI intake (sendGitHubWebhook).
func (l *rulesListener) sendWorkflowRuns(t *testing.T, repo, head string, number int, attempts ...rulesWorkflowRun) {
	t.Helper()
	for _, attempt := range attempts {
		action := "completed"
		if attempt.Conclusion == "" {
			action = "in_progress"
		}
		l.sendGitHubWebhook(t, "workflow_run", rulesWorkflowRunWebhook(repo, head, number, action, attempt))
	}
}

// rulesCheckSuite is a check suite of a head, completed, as GitHub's check_suite delivery names it:
// its id, its App (the app object of its runs, as GitHub lists them) and the runs of its newest
// attempt. Dispatch's record holds a suite whole once its completion is current: a GitHub Actions
// suite's workflow_run delivery comes before it.
type rulesCheckSuite struct {
	ID         any
	App        any
	Count      int
	Conclusion string
}

// rulesSuiteClock is the updated_at, in Unix seconds, of the newest check_suite delivery the tests
// built of each suite, by its id (rulesSuiteUpdated).
var rulesSuiteClock = struct {
	sync.Mutex
	last map[string]int64
}{last: map[string]int64{}}

// rulesSuiteUpdated is the updated_at of a new check_suite delivery of suite id: now, to the second,
// as GitHub writes it, or a second past the newest delivery of that suite built before where now is
// not later, as GitHub's updated_at of each later state of a suite is later. Dispatch's record keeps
// the state it holds of a suite against one of the same updated_at and status (cievents'
// compareUpdates), so a second completion of a suite in the same second, a re-run's with its own
// count of runs among them, would change nothing.
func rulesSuiteUpdated(id any) string {
	rulesSuiteClock.Lock()
	defer rulesSuiteClock.Unlock()
	key := fmt.Sprint(id)
	next := max(time.Now().Unix(), rulesSuiteClock.last[key]+1)
	rulesSuiteClock.last[key] = next
	return time.Unix(next, 0).UTC().Format(time.RFC3339)
}

// rulesCheckSuiteWebhook is the payload of GitHub's check_suite delivery of action for suite at head
// of repo, naming pull request pullRequest of repo, or none where it is 0, created at
// rulesSuiteCreatedAt and updated later than any delivery of the suite built before it
// (rulesSuiteUpdated).
func rulesCheckSuiteWebhook(repo, head string, pullRequest int, action string, suite rulesCheckSuite) map[string]any {
	branch, pullRequests := rulesPullRequests(repo, head, pullRequest)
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
		"repository":   rulesRepository(repo),
		"installation": map[string]any{"id": rulesInstallations[repo]},
		"sender":       map[string]any{"login": "github-actions[bot]", "type": "Bot"},
	}
}

// postCheckSuite posts suite's completed check_suite delivery at head of repo for pull request
// pullRequest to the listener (rulesCheckSuiteWebhook, postGitHubWebhook).
func (l *rulesListener) postCheckSuite(t *testing.T, repo, head string, pullRequest int, suite rulesCheckSuite) {
	t.Helper()
	l.postGitHubWebhook(t, "check_suite", rulesCheckSuiteWebhook(repo, head, pullRequest, "completed", suite))
}

// sendCheckSuite sends suite's completed check_suite delivery at head of repo for pull request
// pullRequest to the listener, and does not wait for Dispatch's CI intake (sendGitHubWebhook).
func (l *rulesListener) sendCheckSuite(t *testing.T, repo, head string, pullRequest int, suite rulesCheckSuite) {
	t.Helper()
	l.sendGitHubWebhook(t, "check_suite", rulesCheckSuiteWebhook(repo, head, pullRequest, "completed", suite))
}

// rulesWorkflowJobWebhook is the payload of GitHub's workflow_job delivery of the job whose check
// run is run, a check run of GitHub Actions at head of repo, in attempt, an attempt of its workflow
// run: completed where run completed, else in progress. A job's id is its check run's, so
// Dispatch's record places run in that attempt, as it must each run it counts of a suite whose
// newest attempt is above 1 (cievents.Suite.Short, which the store function ci_suite_short
// computes).
func rulesWorkflowJobWebhook(repo, head string, attempt rulesWorkflowRun, run map[string]any) map[string]any {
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
		"repository":   rulesRepository(repo),
		"installation": map[string]any{"id": rulesInstallations[repo]},
		"sender":       map[string]any{"login": "github-actions[bot]", "type": "Bot"},
	}
}

// postWorkflowJobs posts the workflow_job delivery of each of runs in attempt at head of repo to the
// listener, in order (rulesWorkflowJobWebhook, sendGitHubWebhook), and returns once Dispatch's
// record holds them all (awaitCIApplied).
func (l *rulesListener) postWorkflowJobs(t *testing.T, repo, head string, attempt rulesWorkflowRun, runs ...map[string]any) {
	t.Helper()
	for _, run := range runs {
		l.sendGitHubWebhook(t, contracts.GithubWorkflowJob, rulesWorkflowJobWebhook(repo, head, attempt, run))
	}
	l.awaitCIApplied(t)
}

// rulesSuitesOf is each check suite runs name, in the order they first name it, with its App and the
// count of runs that name it; a run that names no suite is in none.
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
		if rulesFailed(run) {
			suites[at].Conclusion = "failure"
		}
	}
	return suites
}

// postWholeHead sends runs at head of repo for pull request number (sendCheckRuns), each of
// attempts (sendWorkflowRuns), and then each suite the runs name completed (sendCheckSuite), so
// Dispatch's record holds the head with no gap, where each GitHub Actions suite the runs name has
// its workflow run among attempts. It returns once the record holds every delivery
// (awaitCIApplied).
func (l *rulesListener) postWholeHead(t *testing.T, repo, head string, number int, runs []map[string]any, attempts ...rulesWorkflowRun) {
	t.Helper()
	l.sendCheckRuns(t, repo, head, number, runs...)
	l.sendWorkflowRuns(t, repo, head, number, attempts...)
	for _, suite := range rulesSuitesOf(runs) {
		l.sendCheckSuite(t, repo, head, number, suite)
	}
	l.awaitCIApplied(t)
}

// rulesCountedSuite is the one attempt of the pull_request run of .github/workflows/ci.yaml, a
// workflow GitHub counts for a pull request, at the head of pull request number: its check suite
// holds each run of GitHub Actions a test gives no suite of its own (serveHead).
func rulesCountedSuite(number int) rulesWorkflowRun {
	return rulesWorkflowRun{
		ID: 48800000000 + int64(number), CheckSuiteID: 131800000000 + int64(number), Path: ".github/workflows/ci.yaml",
		Event: "pull_request", RunAttempt: 1, RunStartedAt: "2026-12-03T09:00:00Z", Conclusion: "success",
	}
}

// rulesAppSuite is the check suite of App app, another App than GitHub Actions whose id is below
// 100,000, at the head of pull request number: it holds each run of that App a test gives no suite
// of its own (serveHead), as GitHub makes one suite for each App that writes checks at a commit.
func rulesAppSuite(number int, app int64) int64 { return 131900000000 + int64(number)*100000 + app }

// serveHead feeds runs, the check runs of head of repo, the head of pull request number, to
// Dispatch's CI record whole, as GitHub's webhooks deliver them (postWholeHead): each run of GitHub
// Actions that names no check suite stands in the head's counted suite (rulesCountedSuite), started
// a minute after it, and each run of another App that names none in that App's suite of the head
// (rulesAppSuite); each run is posted as its check_run delivery, the counted suite's run as its
// workflow_run delivery, which says GitHub counts its runs for the pull request, and each suite then
// as its completed check_suite delivery, which counts the runs of it among runs. A later call for
// the same head gives every run of each suite again. It answers the runs as GitHub lists them. The
// loopback GitHub is given none of them: the results read and the check states settler read the
// record alone.
func (s *rulesServer) serveHead(t *testing.T, repo, head string, number int, runs ...map[string]any) []map[string]any {
	t.Helper()
	suite := rulesCountedSuite(number)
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
		if appID != rulesActionsApp {
			listed[index]["check_suite"] = map[string]any{"id": rulesAppSuite(number, appID)}
			continue
		}
		listed[index]["check_suite"] = map[string]any{"id": suite.CheckSuiteID}
		listed[index]["started_at"] = "2026-12-03T09:01:00Z"
	}
	s.listener.postWholeHead(t, repo, head, number, listed, suite)
	return listed
}

// ciSettled waits until each settle the CI of pull request number of rulesRepo at head has asked
// for so far has stored its states, so that a stored state that moves after it has a later cause:
// the listener has published its checks settlement of the head from its own record (the record in
// the listener's CI bucket reads settled_emitted), Dispatch's delivery intake has taken every
// envelope, the settlement's among them, for which it marks issue owed (handleChecksEnvelope),
// Dispatch's CI intake has applied every CI copy, each batch with its marks (awaitCIApplied), and
// issue holds no check states mark, which the settler deletes once it has stored the states it
// read.
func (s *rulesServer) ciSettled(t *testing.T, issue string, number int, head string) {
	t.Helper()
	records := ciStateBucket(t, s.natsURL)
	key := cistore.Key(rulesOwner, rulesName, strconv.Itoa(number), head)
	testwait.Until(t, fmt.Sprintf("the listener to publish its settlement of #%d at %s", number, head), func() (string, bool) {
		entry, err := records.Get(key)
		if err != nil {
			return fmt.Sprintf("read %s: %v", key, err), false
		}
		var state cistore.State
		if err := json.Unmarshal(entry.Value(), &state); err != nil {
			return fmt.Sprintf("decode %s: %v", key, err), false
		}
		return fmt.Sprintf("settled_emitted %t, emitted_count %d", state.SettledEmitted, state.EmittedCount), state.SettledEmitted
	})
	testwait.Until(t, "Dispatch's delivery intake to take every envelope", func() (string, bool) {
		info, err := s.publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("%s holds %d envelopes to deliver and %d awaiting acknowledgement", bus.DispatchDeliveryDurable, info.NumPending, info.NumAckPending),
			info.NumPending == 0 && info.NumAckPending == 0
	})
	s.listener.awaitCIApplied(t)
	testwait.Until(t, "the check states settler to take every mark of "+issue, func() (string, bool) {
		var marks int
		err := s.database.Pool.QueryRow(t.Context(), `select count(*) from check_states_owed where issue_key = $1`, issue).Scan(&marks)
		return fmt.Sprintf("check_states_owed holds %d marks of %s (%v)", marks, issue, err), err == nil && marks == 0
	})
}

// ambiguousSuiteOf is the id of the check suite run names, as text.
func ambiguousSuiteOf(run map[string]any) string {
	suite, _ := run["check_suite"].(map[string]any)
	return fmt.Sprint(suite["id"])
}

// ambiguousPostHead feeds Dispatch's record of head of repo, the head of pull request number, the
// whole of runs as GitHub's webhooks give it, in this order: each run's check_run delivery
// (rulesListener.sendCheckRuns), each of attempts' workflow_run delivery
// (rulesListener.sendWorkflowRuns), and then, for each suite the runs name, a workflow_job delivery
// of each run its newest attempt holds where that attempt is above 1, and the suite's completed
// check_suite delivery, whose latest_check_runs_count counts the runs of its newest attempt
// (rulesListener.sendCheckSuite). It returns once the record holds every delivery: it awaits
// Dispatch's CI intake once, after the last (rulesListener.awaitCIApplied). placed is the attempt
// each run is a job of, by run id. A suite whose newest attempt is above 1 needs those jobs: the
// record counts only the runs placed in that attempt against the count (cievents.Suite.Short,
// which the store function ci_suite_short computes).
func ambiguousPostHead(t *testing.T, server *rulesServer, repo, head string, number int, runs []map[string]any, placed map[string]int, attempts ...rulesWorkflowRun) {
	t.Helper()
	listener := server.listener
	listener.sendCheckRuns(t, repo, head, number, runs...)
	listener.sendWorkflowRuns(t, repo, head, number, attempts...)
	newest := map[string]rulesWorkflowRun{}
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
				if rulesFailed(run) {
					suite.Conclusion = "failure"
				}
			}
		}
		listener.sendCheckSuite(t, repo, head, number, suite)
	}
	listener.awaitCIApplied(t)
}

// ambiguousNewestOfEachName places the runs of a captured head whose fixture names no job's
// attempt: in each suite whose newest attempt among attempts is above 1, the run of each name with
// the highest id is a job of that attempt, as a re-run's run, or GitHub's copy of a job it did not
// run again, has a higher id than the run before it. It answers the attempt of each run it places,
// by run id.
func ambiguousNewestOfEachName(t *testing.T, runs []map[string]any, attempts []rulesWorkflowRun) map[string]int {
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

// ambiguousWorkflowJobWebhook is the payload of GitHub's workflow_job delivery for run, a check run
// at head of repo (a job's check run has the job's id), as a job of attempt, in the state run is
// in, for pull request number.
func ambiguousWorkflowJobWebhook(repo, head string, number int, run map[string]any, attempt rulesWorkflowRun) map[string]any {
	branch, _ := rulesPullRequests(repo, head, number)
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
		"repository":   rulesRepository(repo),
		"installation": map[string]any{"id": rulesInstallations[repo]},
		"sender":       map[string]any{"login": "github-actions[bot]", "type": "Bot"},
	}
}
