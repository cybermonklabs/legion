package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testRepo     = "acme/widgets"
	testWorkflow = ".github/workflows/checks.yaml"
	testDeploy   = ".github/workflows/deploy.yaml"
)

var testSince = time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)

type testRun struct {
	id, attempt int64
	event       string
	headRepo    string
	headBranch  string
	path        string
	prs         []int
	completed   time.Time
}

func ownHeadPullRequestRun(id int64, completed time.Time) testRun {
	return testRun{id: id, attempt: 1, event: "pull_request", headRepo: testRepo, headBranch: fmt.Sprintf("feature-%d", id), path: testWorkflow, prs: []int{int(id)}, completed: completed}
}

func (run testRun) item() map[string]any {
	prs := []any{}
	for _, number := range run.prs {
		prs = append(prs, map[string]any{"number": float64(number), "head": map[string]any{"ref": run.headBranch}, "base": map[string]any{"ref": "main"}})
	}
	return map[string]any{
		"id": float64(run.id), "run_attempt": float64(run.attempt), "name": "checks", "path": run.path, "event": run.event,
		"head_branch": run.headBranch, "head_sha": fmt.Sprintf("%040d", run.id), "status": "completed", "conclusion": "success",
		"created_at": run.completed.Add(-10 * time.Minute).Format(time.RFC3339), "run_started_at": run.completed.Add(-9 * time.Minute).Format(time.RFC3339),
		"updated_at": run.completed.Format(time.RFC3339), "html_url": fmt.Sprintf("https://github.com/%s/actions/runs/%d", testRepo, run.id),
		"head_repository": map[string]any{"full_name": run.headRepo}, "pull_requests": prs,
	}
}

func (run testRun) body() map[string]any {
	return map[string]any{
		"action": "completed", "workflow_run": run.item(),
		"repository": map[string]any{"full_name": testRepo, "name": "widgets", "default_branch": "main", "owner": map[string]any{"login": "acme"}},
	}
}

func (run testRun) delivery() string {
	return fmt.Sprintf("delivery-%d-%d", run.id, run.attempt)
}

func (run testRun) key() runKey {
	return keyOf(testRepo, run.id, run.attempt)
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

type fixture struct {
	t     *testing.T
	runs  []testRun
	lines map[int64]bool
}

func (f fixture) logText() string {
	var text strings.Builder
	for at := testSince.Add(-5 * time.Minute); !at.After(testSince.Add(24*time.Hour + 40*time.Minute)); at = at.Add(5 * time.Minute) {
		fmt.Fprintf(&text, "time=%s level=INFO msg=\"dispatch delivery: reconcile workflow run jobs\" jobs_read=0 jobs_skipped=0\n", at.Format(time.RFC3339Nano))
	}
	for _, run := range f.runs {
		if f.lines[run.id] {
			fmt.Fprintf(&text, "time=%s level=INFO msg=%q repo=%s run_id=%d run_attempt=%d conclusion=success\n",
				run.completed.Add(2*time.Second).Format(time.RFC3339Nano), acceptedMessage, testRepo, run.id, run.attempt)
		}
	}
	return text.String()
}

func (f fixture) input() checkInput {
	f.t.Helper()
	in := checkInput{
		settings: deliverySettings{DeployRepo: testRepo, DeployWorkflowPath: testDeploy, PRChecksWorkflowPath: testWorkflow},
		since:    testSince, until: testSince.Add(24 * time.Hour), logsUntil: testSince.Add(24*time.Hour + 30*time.Minute),
		maxLogGap: 15 * time.Minute, copies: map[string][]byte{},
	}
	for _, run := range f.runs {
		in.stored = append(in.stored, storedRun{key: run.key(), deliveryID: run.delivery(), updatedAt: run.completed})
		in.copies[run.delivery()] = mustJSON(f.t, run.body())
		listed, err := listedRunOf(mustJSON(f.t, run.item()), githubRepository{FullName: testRepo, DefaultBranch: "main"})
		if err != nil {
			f.t.Fatal(err)
		}
		in.listing.runs = append(in.listing.runs, listed)
	}
	in.listing.pages = 1
	if err := readLogs(&in.logs, strings.NewReader(f.logText())); err != nil {
		f.t.Fatal(err)
	}
	return in
}

func allLines(runs []testRun) map[int64]bool {
	lines := map[int64]bool{}
	for _, run := range runs {
		lines[run.id] = true
	}
	return lines
}

func TestTheListenersRuleChoosesTheRunsTheCheckExpects(t *testing.T) {
	t.Parallel()
	at := testSince.Add(time.Hour)
	for _, row := range []struct {
		name string
		run  testRun
		want bool
	}{
		{"a pull_request run of the repository's own head that names its pull request", ownHeadPullRequestRun(1, at), true},
		{"a fork's run that names no pull request", testRun{id: 2, attempt: 1, event: "pull_request", headRepo: "fork/widgets", headBranch: "patch", path: testWorkflow, completed: at}, true},
		{"a CI-results push that names a pull request", testRun{id: 3, attempt: 1, event: "push", headRepo: testRepo, headBranch: "feature", path: ".github/workflows/ci-results-push.yaml", prs: []int{3}, completed: at}, true},
		{"a push of a pull request's own branch that names it", testRun{id: 4, attempt: 1, event: "push", headRepo: testRepo, headBranch: "feature", path: testWorkflow, prs: []int{4}, completed: at}, false},
		{"a fork's pull_request run that names a pull request", testRun{id: 5, attempt: 1, event: "pull_request", headRepo: "fork/widgets", headBranch: "patch", path: testWorkflow, prs: []int{5}, completed: at}, false},
	} {
		if got := relayedByListener(row.run.body(), row.run.delivery()); got != row.want {
			t.Errorf("%s: the listener's rule relays it %t, want %t", row.name, got, row.want)
		}
	}
}

func TestARelayedCompletionWithNoAcceptedLineFailsTheCheck(t *testing.T) {
	t.Parallel()
	relayed := ownHeadPullRequestRun(101, testSince.Add(2*time.Hour))
	other := ownHeadPullRequestRun(102, testSince.Add(3*time.Hour))
	pushRun := testRun{id: 103, attempt: 1, event: "push", headRepo: testRepo, headBranch: "feature", path: testWorkflow, prs: []int{9}, completed: testSince.Add(4 * time.Hour)}
	runs := []testRun{relayed, other, pushRun}

	complete := check(fixture{t: t, runs: runs, lines: map[int64]bool{101: true, 102: true}}.input())
	if complete.verdict != verdictPass || len(complete.misses) != 0 || len(complete.unknown) != 0 {
		t.Fatalf("every relayed completion holds a line: verdict %s, misses %v, unknown %v; want PASS with none (the push run of a pull request's branch is no relay)",
			complete.verdict, complete.misses, complete.unknown)
	}
	if complete.storedKept != 2 || complete.listedKept != 2 {
		t.Fatalf("the check kept %d stored and %d listed runs, want 2 and 2", complete.storedKept, complete.listedKept)
	}

	missing := check(fixture{t: t, runs: runs, lines: map[int64]bool{101: true}}.input())
	if missing.verdict != verdictFail || !namesRun(missing.misses, 102) || namesRun(missing.misses, 101) || namesRun(missing.misses, 103) {
		t.Fatalf("run 102 holds no line: verdict %s, misses %v; want FAIL naming run 102 alone", missing.verdict, missing.misses)
	}
}

func TestALineAfterTheLogWindowCannotHideAPlantedMiss(t *testing.T) {
	t.Parallel()
	run := ownHeadPullRequestRun(104, testSince.Add(time.Hour))
	in := fixture{t: t, runs: []testRun{run}}.input()
	late := fmt.Sprintf("time=%s level=INFO msg=%q repo=%s run_id=%d run_attempt=1\n",
		in.logsUntil.Add(time.Minute).Format(time.RFC3339), acceptedMessage, testRepo, run.id)
	if err := readLogs(&in.logs, strings.NewReader(late)); err != nil {
		t.Fatal(err)
	}
	if got := check(in); got.verdict != verdictFail || !namesRun(got.misses, run.id) {
		t.Fatalf("run 104 has an accepted line only after the observed window: verdict %s, misses %v, unknown %v, want a miss",
			got.verdict, got.misses, got.unknown)
	}
}

func TestADispatchRowOfALaterAttemptCoversAnEarlierCompletion(t *testing.T) {
	t.Parallel()
	run := ownHeadPullRequestRun(105, testSince.Add(time.Hour))
	missingRow := func(got report) bool {
		for _, m := range got.misses {
			if m.key.runID == run.id && m.reason == missingDispatchRow {
				return true
			}
		}
		return false
	}
	in := fixture{t: t, runs: []testRun{run}, lines: allLines([]testRun{run})}.input()
	in.dispatchRows = map[runKey]bool{keyOf(testRepo, run.id, 2): true}
	if got := check(in); missingRow(got) || got.verdict != verdictPass {
		t.Fatalf("Dispatch holds attempt 2 of run 105: verdict %s, misses %v, unknown %v, want PASS", got.verdict, got.misses, got.unknown)
	}
	in.dispatchRows = map[runKey]bool{keyOf(testRepo, run.id+1, 1): true}
	if got := check(in); !missingRow(got) || got.verdict != verdictFail {
		t.Fatalf("Dispatch holds no row of run 105: verdict %s, misses %v, want a missing row", got.verdict, got.misses)
	}
}

func TestTheCheckIsUnknownNeverAPassWhenItCannotSee(t *testing.T) {
	t.Parallel()
	run := ownHeadPullRequestRun(201, testSince.Add(5*time.Hour))
	base := func() checkInput {
		return fixture{t: t, runs: []testRun{run}, lines: allLines([]testRun{run})}.input()
	}
	if got := check(base()); got.verdict != verdictPass {
		t.Fatalf("the base input: verdict %s (misses %v, unknown %v), want PASS, or each case below proves nothing", got.verdict, got.misses, got.unknown)
	}
	for _, row := range []struct {
		name   string
		change func(in *checkInput)
		want   string
	}{
		{"events.ci_runs holds no run", func(in *checkInput) { in.stored, in.listing.runs = nil, nil }, "the check read no run"},
		{"the raw copy is missing", func(in *checkInput) { delete(in.copies, run.delivery()) }, "no raw copy"},
		{"the listener's rule relays no stored run", func(in *checkInput) {
			pushRun := testRun{id: 201, attempt: 1, event: "push", headRepo: testRepo, headBranch: "feature", path: testWorkflow, prs: []int{1}, completed: run.completed}
			in.copies[run.delivery()] = mustJSON(t, pushRun.body())
		}, "relays none of them"},
		{"the logs start after the window", func(in *checkInput) {
			in.logs.times = withoutTimes(in.logs.times, in.since.Add(-time.Hour), in.since.Add(time.Minute))
		}, "the logs start"},
		{"the logs end before the slack", func(in *checkInput) {
			in.logs.times = withoutTimes(in.logs.times, in.until, in.logsUntil.Add(time.Hour))
		}, "the logs end"},
		{"the logs miss an hour", func(in *checkInput) {
			in.logs.times = withoutTimes(in.logs.times, in.since.Add(10*time.Hour), in.since.Add(11*time.Hour))
		}, "no line for"},
		{"the GitHub listing is incomplete", func(in *checkInput) { in.listing.problems = []string{"GitHub's listing of x is incomplete"} }, "incomplete"},
		{"a completed delivery of a listed run was too large to store", func(in *checkInput) {
			in.markers = []marker{{deliveryID: "big", runID: 201, action: "completed"}}
		}, "too large to store whole"},
	} {
		in := base()
		row.change(&in)
		got := check(in)
		if got.verdict != verdictUnknown || !strings.Contains(strings.Join(got.unknown, "\n"), row.want) {
			t.Errorf("%s: verdict %s, unknown %q; want UNKNOWN saying %q", row.name, got.verdict, got.unknown, row.want)
		}
	}
}

func withoutTimes(times []time.Time, from, to time.Time) []time.Time {
	var kept []time.Time
	for _, at := range times {
		if at.Before(from) || !at.Before(to) {
			kept = append(kept, at)
		}
	}
	return kept
}

func TestARunGitHubListsThatTheCILaneLacksIsAMiss(t *testing.T) {
	t.Parallel()
	stored := ownHeadPullRequestRun(301, testSince.Add(6*time.Hour))
	lost := ownHeadPullRequestRun(302, testSince.Add(7*time.Hour))
	in := fixture{t: t, runs: []testRun{stored, lost}, lines: allLines([]testRun{stored})}.input()
	in.stored = in.stored[:1]
	delete(in.copies, lost.delivery())
	got := check(in)
	if got.verdict != verdictFail {
		t.Fatalf("run 302's relay publish failed, so neither the CI lane nor Dispatch holds it: verdict %s, misses %v, unknown %v; want FAIL", got.verdict, got.misses, got.unknown)
	}
	var reasons []string
	for _, m := range got.misses {
		if m.key == lost.key() {
			reasons = append(reasons, m.reason)
		}
	}
	if len(reasons) != 2 || !strings.Contains(reasons[0], "events.ci_runs holds no completion") || !strings.Contains(reasons[1], "no accepted-completion line") {
		t.Fatalf("the misses of run 302 say %q, want that events.ci_runs lacks it and that no line names it", reasons)
	}
}

func TestTheNegativeControlsCatchARelayedRunAndRefuseAnUnfitOne(t *testing.T) {
	t.Parallel()
	relayed := ownHeadPullRequestRun(401, testSince.Add(8*time.Hour))
	other := ownHeadPullRequestRun(402, testSince.Add(9*time.Hour))
	pushRun := testRun{id: 403, attempt: 1, event: "push", headRepo: testRepo, headBranch: "feature", path: testWorkflow, prs: []int{4}, completed: testSince.Add(10 * time.Hour)}
	in := fixture{t: t, runs: []testRun{relayed, other, pushRun}, lines: allLines([]testRun{relayed, other})}.input()
	if got := check(in); got.verdict != verdictPass {
		t.Fatalf("the input the controls start from: verdict %s, want PASS", got.verdict)
	}

	caught := control(in, relayed.id)
	if !caught.caught {
		t.Fatalf("the controls on run 401: %v, want both to report it", caught.reasons)
	}
	if caught.lineDropped.verdict != verdictFail || !namesRun(caught.lineDropped.misses, relayed.id) {
		t.Fatalf("run 401's line suppressed: verdict %s, misses %v; want FAIL naming it", caught.lineDropped.verdict, caught.lineDropped.misses)
	}
	if caught.bothDropped.verdict == verdictPass || !namesRun(caught.bothDropped.misses, relayed.id) {
		t.Fatalf("run 401's raw copy, row and line dropped: verdict %s, misses %v; want a miss of it", caught.bothDropped.verdict, caught.bothDropped.misses)
	}

	if unfit := control(in, pushRun.id); unfit.caught {
		t.Fatal("the controls on run 403, a run the listener does not relay, report caught; want refused, since no drop of it can show a miss")
	}
}

func TestTheLogsReadTextJSONAndCloudLoggingRecords(t *testing.T) {
	t.Parallel()
	text := strings.Join([]string{
		`time=2026-12-20T01:00:00.123Z level=INFO msg="dispatch delivery: relayed PR-checks completion accepted" repo=Acme/Widgets run_id=11 run_attempt=2 conclusion=success`,
		`2026-12-20T01:00:01.000000000Z time=2026-12-20T01:00:01Z level=INFO msg="dispatch delivery: relayed PR-checks completion accepted" repo=acme/widgets run_id=11 run_attempt=2 conclusion=failure`,
		`{"time":"2026-12-20T01:05:00Z","level":"INFO","msg":"dispatch delivery: relayed PR-checks completion accepted","repo":"acme/widgets","run_id":12,"run_attempt":1}`,
		`time=2026-12-20T01:06:00Z level=INFO msg="dispatch delivery: check catch-up" repo=acme/widgets run_id=13 run_attempt=1`,
		`not a record`,
	}, "\n")
	var read logRead
	if err := readLogs(&read, strings.NewReader(text)); err != nil {
		t.Fatal(err)
	}
	if read.accepted[keyOf(testRepo, 11, 2)] != 2 || read.accepted[keyOf(testRepo, 12, 1)] != 1 || len(read.accepted) != 2 {
		t.Fatalf("accepted lines %v, want run 11 attempt 2 twice and run 12 attempt 1 once, and no other", read.accepted)
	}
	if len(read.times) != 4 {
		t.Fatalf("timed records %d, want 4", len(read.times))
	}

	export := mustJSON(t, []map[string]any{
		{"timestamp": "2026-12-20T02:00:00.5Z", "textPayload": `time=2026-12-20T02:00:00.5Z level=INFO msg="dispatch delivery: relayed PR-checks completion accepted" repo=acme/widgets run_id=21 run_attempt=1 conclusion=success`},
		{"timestamp": "2026-12-20T02:01:00Z", "jsonPayload": map[string]any{"msg": acceptedMessage, "repo": "acme/widgets", "run_id": 22, "run_attempt": 3}},
	})
	var exported logRead
	if err := readLogs(&exported, bytes.NewReader(append([]byte("  \n"), export...))); err != nil {
		t.Fatal(err)
	}
	if exported.accepted[keyOf(testRepo, 21, 1)] != 1 || exported.accepted[keyOf(testRepo, 22, 3)] != 1 || len(exported.times) != 2 {
		t.Fatalf("the Cloud Logging export read accepted %v and %d times, want runs 21 and 22 and 2 times", exported.accepted, len(exported.times))
	}
}

func writeFile(t *testing.T, dir, name string, content []byte) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestTheSameWorkflowForDeployAndChecksIsSkippedWithNoRead(t *testing.T) {
	t.Parallel()
	settings := writeFile(t, t.TempDir(), "settings.json", mustJSON(t, deliverySettings{DeployRepo: testRepo, DeployWorkflowPath: "ci.yaml", PRChecksWorkflowPath: ".github/workflows/ci.yaml"}))
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"-settings", settings}, &stdout, &stderr, func(string) string { return "" }, nil)
	if code != exitSkip || !strings.Contains(stdout.String(), "VERDICT: SKIP") {
		t.Fatalf("exit %d, stdout %q, stderr %q; want exit %d and SKIP", code, stdout.String(), stderr.String(), exitSkip)
	}
}

type fakeStores struct {
	t          *testing.T
	runs       []testRun
	mu         sync.Mutex
	statements []string
	listings   int
}

func (f *fakeStores) read() (string, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.statements, "\n"), f.listings
}

func (f *fakeStores) clickhouse(w http.ResponseWriter, r *http.Request) {
	statement, _ := io.ReadAll(r.Body)
	text := string(statement)
	f.mu.Lock()
	f.statements = append(f.statements, text)
	f.mu.Unlock()
	switch {
	case strings.Contains(text, "FROM events.ci_runs FINAL"):
		for _, run := range f.runs {
			_, _ = fmt.Fprintf(w, "%s\n", mustJSON(f.t, map[string]any{
				"repository": testRepo, "run_id": run.id, "run_attempt": run.attempt, "delivery_id": run.delivery(),
				"updated_ms": run.completed.UnixMilli(), "received_ms": run.completed.Add(time.Second).UnixMilli(),
			}))
		}
	case strings.Contains(text, "FROM events.bus"):
		for _, run := range f.runs {
			_, _ = fmt.Fprintf(w, "%s\n", mustJSON(f.t, map[string]any{"delivery_id": run.delivery(), "payload": string(mustJSON(f.t, run.body()))}))
		}
	case strings.Contains(text, "FROM events.ci_markers FINAL"):
	default:
		http.Error(w, "unexpected statement", http.StatusBadRequest)
	}
}

func (f *fakeStores) github(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-RateLimit-Remaining", "4999")
	switch r.URL.Path {
	case "/repos/acme/widgets":
		_, _ = w.Write(mustJSON(f.t, map[string]any{"full_name": testRepo, "default_branch": "main"}))
	case "/repos/acme/widgets/actions/workflows/checks.yaml/runs":
		f.mu.Lock()
		f.listings++
		f.mu.Unlock()
		items := []any{}
		for _, run := range f.runs {
			items = append(items, run.item())
		}
		_, _ = w.Write(mustJSON(f.t, map[string]any{"total_count": len(items), "workflow_runs": items}))
	default:
		http.NotFound(w, r)
	}
}

func TestTheCommandReadsTheStoresAndGitHubAndReportsEachMiss(t *testing.T) {
	t.Parallel()
	runs := []testRun{ownHeadPullRequestRun(501, testSince.Add(time.Hour)), ownHeadPullRequestRun(502, testSince.Add(20*time.Hour))}
	stores := &fakeStores{t: t, runs: runs}
	clickhouse := httptest.NewServer(http.HandlerFunc(stores.clickhouse))
	defer clickhouse.Close()
	github := httptest.NewServer(http.HandlerFunc(stores.github))
	defer github.Close()
	dir := t.TempDir()
	settings := writeFile(t, dir, "settings.json", mustJSON(t, deliverySettings{DeployRepo: testRepo, DeployWorkflowPath: testDeploy, PRChecksWorkflowPath: "checks.yaml"}))
	rows := writeFile(t, dir, "rows.csv", []byte("repo,run_id,run_attempt\nacme/widgets,501,1\nacme/widgets,502,1\n"))
	args := func(logs string, extra ...string) []string {
		return append([]string{"-settings", settings, "-since", testSince.Add(-time.Minute).Format(time.RFC3339),
			"-first-listener-start", testSince.Format(time.RFC3339), "-after-drain", testSince.Format(time.RFC3339),
			"-dispatch-rows", rows, "-logs", logs,
			"-clickhouse-url", clickhouse.URL, "-clickhouse-user", "reader", "-github-api", github.URL}, extra...)
	}
	getenv := func(name string) string {
		return map[string]string{"GITHUB_TOKEN": "token", "CLICKHOUSE_PASSWORD": "secret"}[name]
	}

	whole := writeFile(t, dir, "whole.log", []byte(fixture{t: t, runs: runs, lines: allLines(runs)}.logText()))
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), args(whole), &stdout, &stderr, getenv, github.Client()); code != exitPass {
		t.Fatalf("every completion holds its line: exit %d, stdout %s, stderr %s; want %d", code, stdout.String(), stderr.String(), exitPass)
	}
	statements, listings := stores.read()
	for _, want := range []string{"repository = 'acme/widgets'", "path IN ('checks.yaml', '.github/workflows/checks.yaml')", "action = 'completed'",
		"subject IN ('notifications.ci.acme.widgets.workflow_run'", "event = 'workflow_run'"} {
		if !strings.Contains(statements, want) {
			t.Errorf("no statement holds %q: %s", want, statements)
		}
	}
	if listings != 1 {
		t.Errorf("the check read %d listing pages, want 1", listings)
	}

	short := writeFile(t, dir, "short.log", []byte(fixture{t: t, runs: runs, lines: map[int64]bool{501: true}}.logText()))
	stdout.Reset()
	if code := run(context.Background(), args(short), &stdout, &stderr, getenv, github.Client()); code != exitFail || !strings.Contains(stdout.String(), "MISS acme/widgets run 502 attempt 1") {
		t.Fatalf("run 502 holds no line: exit %d, stdout %s; want %d and a miss of run 502", code, stdout.String(), exitFail)
	}

	stdout.Reset()
	if code := run(context.Background(), args(whole, "-control-run", "502"), &stdout, &stderr, getenv, github.Client()); code != exitPass || !strings.Contains(stdout.String(), "CONTROL: CAUGHT") {
		t.Fatalf("the controls on run 502: exit %d, stdout %s; want %d and CAUGHT", code, stdout.String(), exitPass)
	}
}

func TestTheCommandComparesCutoverRowsBeforeRequiringAcceptedLines(t *testing.T) {
	t.Parallel()
	early := ownHeadPullRequestRun(503, testSince.Add(20*time.Minute))
	late := ownHeadPullRequestRun(504, testSince.Add(time.Hour))
	runs := []testRun{early, late}
	stores := &fakeStores{t: t, runs: runs}
	clickhouse := httptest.NewServer(http.HandlerFunc(stores.clickhouse))
	defer clickhouse.Close()
	github := httptest.NewServer(http.HandlerFunc(stores.github))
	defer github.Close()
	dir := t.TempDir()
	settings := writeFile(t, dir, "settings.json", mustJSON(t, deliverySettings{DeployRepo: testRepo, DeployWorkflowPath: testDeploy, PRChecksWorkflowPath: "checks.yaml"}))
	logs := writeFile(t, dir, "dispatch.log", []byte(fixture{t: t, runs: runs, lines: allLines([]testRun{late})}.logText()))
	header := "repo,run_id,run_attempt\n"
	lateRow := "acme/widgets,504,1\n"
	withoutEarly := writeFile(t, dir, "short.csv", []byte(header+lateRow))
	bothRows := writeFile(t, dir, "complete.csv", []byte(header+"acme/widgets,503,1\n"+lateRow))
	args := func(rows string) []string {
		return []string{"-settings", settings, "-since", testSince.Format(time.RFC3339), "-logs", logs,
			"-first-listener-start", testSince.Add(10 * time.Minute).Format(time.RFC3339),
			"-after-drain", testSince.Add(30 * time.Minute).Format(time.RFC3339), "-window", "23h",
			"-dispatch-rows", rows,
			"-clickhouse-url", clickhouse.URL, "-clickhouse-user", "reader", "-github-api", github.URL}
	}
	var stdout, stderr bytes.Buffer
	getenv := func(string) string { return "test" }
	if code := run(t.Context(), args(withoutEarly), &stdout, &stderr, getenv, github.Client()); code != exitFail ||
		!strings.Contains(stdout.String(), "MISS acme/widgets run 503 attempt 1: Dispatch holds no completed PR-checks row") {
		t.Fatalf("CI saw run 503 during the roll and Dispatch lacks its row: exit %d, stdout %s, stderr %s", code, &stdout, &stderr)
	}
	stdout.Reset()
	stderr.Reset()
	if code := run(t.Context(), args(bothRows), &stdout, &stderr, getenv, github.Client()); code != exitPass ||
		!strings.Contains(stdout.String(), "VERDICT: PASS") {
		t.Fatalf("Dispatch holds both rows and the post-drain line: exit %d, stdout %s, stderr %s", code, &stdout, &stderr)
	}
}

func TestTheRawCopyDecidesARunTheListingNowDescribesOtherwise(t *testing.T) {
	t.Parallel()
	relayed := ownHeadPullRequestRun(601, testSince.Add(2*time.Hour))
	merged := testRun{id: 602, attempt: 1, event: "push", headRepo: testRepo, headBranch: "feature-602", path: testWorkflow, prs: []int{602}, completed: testSince.Add(3 * time.Hour)}
	opened := testRun{id: 603, attempt: 1, event: "push", headRepo: testRepo, headBranch: "feature-603", path: testWorkflow, completed: testSince.Add(4 * time.Hour)}
	mergedNow, openedNow := merged, opened
	mergedNow.prs, openedNow.prs = nil, []int{int(opened.id)}
	listedNow := map[int64]listedRun{}
	for _, run := range []testRun{mergedNow, openedNow} {
		listed, err := listedRunOf(mustJSON(t, run.item()), githubRepository{FullName: testRepo, DefaultBranch: "main"})
		if err != nil {
			t.Fatal(err)
		}
		listedNow[run.id] = listed
	}
	for _, run := range []testRun{merged, opened} {
		if relayedByListener(listedNow[run.id].body, "") == relayedByListener(run.body(), run.delivery()) {
			t.Fatalf("run %d: the listing and the raw copy agree on whether the listener relays it, so the case proves nothing", run.id)
		}
	}
	input := func(lines map[int64]bool) checkInput {
		t.Helper()
		in := fixture{t: t, runs: []testRun{relayed, merged, opened}, lines: lines}.input()
		for i, run := range in.listing.runs {
			if now, changed := listedNow[run.key.runID]; changed {
				in.listing.runs[i] = now
			}
		}
		return in
	}

	in := input(map[int64]bool{601: true, 603: true})
	if got := check(in); got.verdict != verdictPass || len(got.misses) != 0 || len(got.unknown) != 0 {
		t.Fatalf("a push run whose copy names its pull request, which has merged since, and one whose copy names none, whose pull request opened since: verdict %s, misses %v, unknown %v; want PASS, each decided by its raw copy",
			got.verdict, got.misses, got.unknown)
	}

	missing := check(input(map[int64]bool{601: true}))
	if missing.verdict != verdictFail || !namesRun(missing.misses, opened.id) || namesRun(missing.misses, relayed.id) || namesRun(missing.misses, merged.id) {
		t.Fatalf("run 603, which its raw copy shows relayed, holds no line: verdict %s, misses %v; want FAIL naming run 603 alone", missing.verdict, missing.misses)
	}
}

type recordingStore struct {
	statements []string
	answer     func(statement string) string
}

func (s *recordingStore) Query(_ context.Context, statement string) (string, error) {
	s.statements = append(s.statements, statement)
	return s.answer(statement), nil
}

func TestTheRawCopiesAreReadOneHourOfEventsBusAStatement(t *testing.T) {
	t.Parallel()
	runs := []testRun{ownHeadPullRequestRun(701, testSince.Add(time.Hour)), ownHeadPullRequestRun(702, testSince.Add(20*time.Hour+30*time.Minute))}
	var stored []storedRun
	for _, run := range runs {
		stored = append(stored, storedRun{key: run.key(), deliveryID: run.delivery(), updatedAt: run.completed})
	}
	bounds := regexp.MustCompile(`written_at >= fromUnixTimestamp64Milli\((\d+), 'UTC'\) AND written_at < fromUnixTimestamp64Milli\((\d+), 'UTC'\)`)
	var windows [][2]time.Time
	store := &recordingStore{answer: func(statement string) string {
		match := bounds.FindStringSubmatch(statement)
		if match == nil {
			t.Errorf("a statement bounds no written_at: %s", statement)
			return ""
		}
		start, _ := strconv.ParseInt(match[1], 10, 64)
		end, _ := strconv.ParseInt(match[2], 10, 64)
		windows = append(windows, [2]time.Time{time.UnixMilli(start).UTC(), time.UnixMilli(end).UTC()})
		var answer strings.Builder
		for _, run := range runs {
			if written := run.completed.Add(time.Second).UnixMilli(); written >= start && written < end {
				fmt.Fprintf(&answer, "%s\n", mustJSON(t, map[string]any{"delivery_id": run.delivery(), "payload": string(mustJSON(t, run.body()))}))
			}
		}
		return answer.String()
	}}
	from, to := testSince.Add(-time.Hour), testSince.Add(25*time.Hour+30*time.Minute)
	copies, err := readCopies(context.Background(), store, githubRepository{FullName: testRepo}, stored, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if len(store.statements) != 27 {
		t.Fatalf("the read of 26.5 hours of raw copies sent %d statements, want 27, one an hour, so each stays within the reader role's limits", len(store.statements))
	}
	for i, window := range windows {
		start := from.Add(time.Duration(i) * time.Hour)
		end := start.Add(time.Hour)
		if to.Before(end) {
			end = to
		}
		if !window[0].Equal(start) || !window[1].Equal(end) {
			t.Fatalf("statement %d reads events.bus written from %s to %s, want %s to %s", i+1, stamp(window[0]), stamp(window[1]), stamp(start), stamp(end))
		}
	}
	if len(copies) != 2 || copies[runs[0].delivery()] == nil || copies[runs[1].delivery()] == nil {
		t.Fatalf("the read kept the copies of %d deliveries, want both runs' copies from their two windows", len(copies))
	}
}

func TestTheLogsTakeTheMessageOnlyFromTheHeadOfASlogTextRecord(t *testing.T) {
	t.Parallel()
	line := func(format string, args ...any) string {
		return "time=2026-12-20T03:00:00Z level=INFO " + fmt.Sprintf(format, args...)
	}
	text := strings.Join([]string{
		line(`msg=%q repo=acme/widgets run_id=30 run_attempt=1 conclusion=success`, acceptedMessage),
		line(`msg="dispatch delivery: other" msg=%q repo=acme/widgets run_id=31 run_attempt=1`, acceptedMessage),
		fmt.Sprintf(`forged text msg=%q repo=acme/widgets run_id=32 run_attempt=1`, acceptedMessage),
		line(`msg="dispatch delivery: other" detail=%q`, fmt.Sprintf(`msg=%q repo=acme/widgets run_id=33 run_attempt=1`, acceptedMessage)),
		fmt.Sprintf(`2026/12/20 03:00:00 msg=%q repo=acme/widgets run_id=34 run_attempt=1`, acceptedMessage),
	}, "\n")
	var read logRead
	if err := readLogs(&read, strings.NewReader(text)); err != nil {
		t.Fatal(err)
	}
	if read.accepted[keyOf(testRepo, 30, 1)] != 1 {
		t.Fatalf("accepted lines %v, want the slog record of run 30 counted, or the cases below prove nothing", read.accepted)
	}
	if len(read.accepted) != 1 {
		t.Fatalf("accepted lines %v, want run 30 alone: a msg key after the record's own, after text that is no slog head, or inside a quoted value names no accepted completion", read.accepted)
	}
}
