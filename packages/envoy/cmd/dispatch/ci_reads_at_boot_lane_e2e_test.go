//go:build e2e

package main

// What both steps of TestTheServerAtBootReadsNoCIOfTwoHeadsNoEventReached share: the lane they
// publish GitHub's deliveries on, the answers both fakes give GitHub's App calls, the waits on the
// server and its record, and the main step's conflict worker.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// bootReadsMergeGroup is a merge-group head's CI as GitHub holds it: one GitHub Actions suite, run
// for the merge_group event and counted from n, of one completed run, so its record is whole; no
// pull request names the head.
func bootReadsMergeGroup(head string, n int64, base time.Time) (run, suite, workflowRun map[string]any) {
	suiteID, runID := n*1000+101, n*1000+201
	branch := "gh-readonly-queue/main/pr-101-" + head[:8]
	run = bootReadsRunObject(head, n*1000+1, suiteID, runID, "merge-group", base, base.Add(5*time.Minute), "success")
	suite = bootReadsSuiteObject(head, 0, suiteID, 1, "success", base, base.Add(6*time.Minute))
	suite["pull_requests"], suite["head_branch"] = []any{}, branch
	workflowRun = bootReadsWorkflowRunObject(head, runID, suiteID, 1, "success", base, base.Add(6*time.Minute))
	workflowRun["event"], workflowRun["head_branch"] = "merge_group", branch
	return run, suite, workflowRun
}

// publishWhole publishes run, suite and workflowRun, one head's whole suite, on lane.
func (l *bootReadsLane) publishWhole(runs []map[string]any, suite, workflowRun map[string]any) uint64 {
	l.t.Helper()
	l.workflowRun(workflowRun)
	for _, run := range runs {
		l.checkRun("completed", run)
	}
	return l.checkSuite(suite)
}

// bootReadsLane publishes GitHub's deliveries on the GitHub lane as the listener does, and reads the
// lane back.
type bootReadsLane struct {
	// t is the run's test.
	t *testing.T
	// js is the hub's JetStream.
	js nats.JetStreamContext
	// sent counts the deliveries, so each takes a delivery id of its own.
	sent int
	// last is the stream sequence of the newest message published.
	last uint64
}

// deliver publishes the copy of GitHub's delivery of event, body, and answers its stream sequence.
func (l *bootReadsLane) deliver(event string, body map[string]any) uint64 {
	l.t.Helper()
	raw, decoded := l.encode(body)
	input := l.input(event, decoded)
	envelope, carried := contracts.GithubCICopy(input, raw)
	if !carried {
		l.t.Fatalf("GitHub's lane carries no copy of the %s delivery %s", event, raw)
	}
	return l.publish(envelope)
}

// marker publishes the lane's marker in place of the copy of a status delivery, body, whose body the
// hub cannot take whole, and answers its stream sequence.
func (l *bootReadsLane) marker(body map[string]any) uint64 {
	l.t.Helper()
	_, decoded := l.encode(body)
	return l.publish(contracts.GithubCICopyMarker(l.input(contracts.GithubStatusKind, decoded), 2_000_000, "past the hub's max payload of 1048576 bytes"))
}

// input is a delivery of event, body as GitHub sent it decoded, under a delivery id of its own.
func (l *bootReadsLane) input(event string, decoded map[string]any) contracts.GithubEnvelopeInput {
	l.sent++
	delivery := fmt.Sprintf("boot-reads-%s-%d", event, l.sent)
	return contracts.GithubEnvelopeInput{Event: event, Delivery: delivery, Body: decoded, EventID: "event-" + delivery, TraceID: "trace-" + delivery}
}

// encode is body as GitHub sends it, and decoded as a listener decodes it.
func (l *bootReadsLane) encode(body map[string]any) ([]byte, map[string]any) {
	l.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		l.t.Fatalf("encode a delivery: %v", err)
	}
	decoded := map[string]any{}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		l.t.Fatalf("decode a delivery: %v", err)
	}
	return raw, decoded
}

// publish stores envelope on the stream under the listener's message id and answers its sequence.
func (l *bootReadsLane) publish(envelope contracts.Envelope) uint64 {
	l.t.Helper()
	data, err := json.Marshal(envelope)
	if err != nil {
		l.t.Fatalf("encode the envelope of %s: %v", envelope.Topic, err)
	}
	header := nats.Header{nats.MsgIdHdr: []string{bus.ForwardMsgID(envelope.DedupeKey, envelope.Topic)}}
	ack, err := l.js.PublishMsg(&nats.Msg{Subject: envelope.Topic, Data: data, Header: header})
	if err != nil {
		l.t.Fatalf("publish %s: %v", envelope.Topic, err)
	}
	l.last = ack.Sequence
	return ack.Sequence
}

// checkRun publishes GitHub's check_run delivery of action of run.
func (l *bootReadsLane) checkRun(action string, run map[string]any) uint64 {
	l.t.Helper()
	return l.deliver(contracts.GithubCheckRun, map[string]any{"action": action, "check_run": run, "repository": bootReadsRepository()})
}

// checkSuite publishes GitHub's completed check_suite delivery of suite.
func (l *bootReadsLane) checkSuite(suite map[string]any) uint64 {
	l.t.Helper()
	return l.deliver(contracts.GithubCheckSuite, map[string]any{"action": "completed", "check_suite": suite, "repository": bootReadsRepository()})
}

// workflowRun publishes GitHub's completed workflow_run delivery of run.
func (l *bootReadsLane) workflowRun(run map[string]any) uint64 {
	l.t.Helper()
	return l.deliver(contracts.GithubWorkflowRun, map[string]any{"action": "completed", "workflow_run": run, "repository": bootReadsRepository()})
}

// workflowJob publishes GitHub's completed workflow_job delivery of job.
func (l *bootReadsLane) workflowJob(job map[string]any) uint64 {
	l.t.Helper()
	return l.deliver(contracts.GithubWorkflowJob, map[string]any{"action": "completed", "workflow_job": job, "repository": bootReadsRepository()})
}

// status publishes GitHub's status delivery body.
func (l *bootReadsLane) status(body map[string]any) uint64 {
	l.t.Helper()
	return l.deliver(contracts.GithubStatusKind, body)
}

// rerun publishes r: its two attempts' workflow runs, attempt 1's first; its runs, the withheld one
// left out; the jobs of its attempt-2 runs where they are fed; and its attempt-2 completion.
func (l *bootReadsLane) rerun(r bootReadsRerun) {
	l.t.Helper()
	for attempt := range 2 {
		l.workflowRun(r.workflowRunObject(attempt + 1))
	}
	for attempt, runs := range r.runs {
		for i, run := range runs {
			if attempt == 1 && r.ids[attempt][i] == r.withheld {
				continue
			}
			l.checkRun("completed", run)
		}
	}
	if r.jobs {
		for i, run := range r.runs[1] {
			l.workflowJob(r.job(run, r.ids[1][i]))
		}
	}
	l.checkSuite(r.suiteObject())
}

// awaitApplied waits until the CI intake has applied the stream's messages through seq.
func (l *bootReadsLane) awaitApplied(seq uint64) {
	l.t.Helper()
	bootReadsAwait(l.t, fmt.Sprintf("the CI intake to apply stream sequence %d", seq), func() (string, bool) {
		info, err := l.js.ConsumerInfo(bus.Stream, bus.DispatchCIDurable)
		if err != nil {
			return "dispatch-ci: " + err.Error(), false
		}
		return fmt.Sprintf("floor %d, ack pending %d, pending %d", info.AckFloor.Stream, info.NumAckPending, info.NumPending),
			info.AckFloor.Stream >= seq && info.NumAckPending == 0
	})
}

// bootReadsRepair is one repair message the lane holds: its stream sequence, its id and its payload.
type bootReadsRepair struct {
	// seq is its stream sequence.
	seq uint64
	// id is its message id, the claim of the rows it writes.
	id string
	// read is its payload.
	read contracts.CIRepair
}

// repairs are the repair and backfill messages of the run's repository the lane holds after
// sequence after, oldest first.
func (l *bootReadsLane) repairs(after uint64) []bootReadsRepair {
	l.t.Helper()
	info, err := l.js.StreamInfo(bus.Stream)
	if err != nil {
		l.t.Fatalf("read %s: %v", bus.Stream, err)
	}
	subject := contracts.GithubCIRepairSubject(bootReadsOwner, bootReadsName)
	var repairs []bootReadsRepair
	for seq := max(after+1, info.State.FirstSeq); seq <= info.State.LastSeq; seq++ {
		msg, err := l.js.GetMsg(bus.Stream, seq)
		if err != nil {
			continue
		}
		if msg.Subject != subject {
			continue
		}
		var envelope contracts.Envelope
		if err := json.Unmarshal(msg.Data, &envelope); err != nil {
			l.t.Fatalf("decode the repair message %d: %v", seq, err)
		}
		read, err := contracts.DecodeCIRepair([]byte(envelope.Payload))
		if err != nil {
			l.t.Fatalf("decode the repair payload %d: %v", seq, err)
		}
		repairs = append(repairs, bootReadsRepair{seq: seq, id: envelope.SourceEventID, read: read})
	}
	return repairs
}

// bootReadsInstallationObject is installation id of the App on owner's repositories, with the
// permissions each of the server's readers and the window's check writes need.
func bootReadsInstallationObject(id int64, owner string) map[string]any {
	permissions := map[string]any{"actions": "read", "checks": "write", "contents": "read", "issues": "read", "metadata": "read", "pull_requests": "read", "statuses": "read"}
	return map[string]any{"id": id, "app_id": bootReadsAppID, "app_slug": "dispatch", "account": map[string]any{"login": owner}, "permissions": permissions, "repository_selection": "selected"}
}

// bootReadsRepositoryObject is repo as GitHub answers a read of it.
func bootReadsRepositoryObject(repo string) map[string]any {
	owner, name, _ := strings.Cut(repo, "/")
	id := bootReadsRepoID
	if repo == bootReadsOtherRepo {
		id = bootReadsOtherRepoID
	}
	return map[string]any{"id": id, "name": name, "full_name": repo, "owner": map[string]any{"login": owner}, "default_branch": "main", "private": false}
}

// bootReadsMint answers a token mint with the permissions it asked for and, for a mint scoped to
// repositories, those repositories.
func bootReadsMint(t *testing.T, w http.ResponseWriter, r *http.Request) {
	var grant struct {
		Permissions   map[string]string `json:"permissions"`
		RepositoryIDs []int64           `json:"repository_ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&grant); err != nil {
		t.Errorf("decode a token mint: %v", err)
	}
	token := map[string]any{"token": "ghs_bootreads", "expires_at": bootReadsGitHubTime(time.Now().Add(time.Hour)), "permissions": grant.Permissions}
	if len(grant.RepositoryIDs) > 0 {
		repositories := []any{}
		for _, id := range grant.RepositoryIDs {
			repo := bootReadsRepo
			if id == bootReadsOtherRepoID {
				repo = bootReadsOtherRepo
			}
			repositories = append(repositories, map[string]any{"id": id, "full_name": repo})
		}
		token["repositories"], token["repository_selection"] = repositories, "selected"
	}
	bootReadsWrite(w, http.StatusCreated, token)
}

// bootReadsRateHeaders writes the rate headers every answer of GitHub carries, of limit.
func bootReadsRateHeaders(header http.Header, limit int) {
	header.Set("X-RateLimit-Limit", strconv.Itoa(limit))
	header.Set("X-RateLimit-Remaining", strconv.Itoa(limit-1))
	header.Set("X-RateLimit-Used", "1")
	header.Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
	header.Set("X-RateLimit-Resource", "core")
}

// bootReadsRateLimit is GitHub's answer to GET /rate_limit, of limit.
func bootReadsRateLimit(limit int) map[string]any {
	bucket := map[string]any{"limit": limit, "used": 1, "remaining": limit - 1, "reset": time.Now().Add(time.Hour).Unix()}
	return map[string]any{"resources": map[string]any{"core": bucket, "graphql": bucket}, "rate": bucket}
}

// bootReadsWrite answers status with value.
func bootReadsWrite(w http.ResponseWriter, status int, value any) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

// bootReadsNotFound answers 404 as GitHub does.
func bootReadsNotFound(w http.ResponseWriter) {
	bootReadsWrite(w, http.StatusNotFound, map[string]any{"message": "Not Found"})
}

// bootReadsSplitRepoPath is the repository and the rest of a path under /repos/{owner}/{name}.
func bootReadsSplitRepoPath(path string) (repo, rest string, ok bool) {
	tail, found := strings.CutPrefix(path, "/repos/")
	if !found {
		return "", "", false
	}
	parts := strings.SplitN(tail, "/", 3)
	if len(parts) < 2 {
		return "", "", false
	}
	if len(parts) == 3 {
		rest = "/" + parts[2]
	}
	return parts[0] + "/" + parts[1], rest, true
}

// bootReadsTarget is r's method, path and query.
func bootReadsTarget(r githubtest.Request) string {
	if r.Query == "" {
		return r.Method + " " + r.Path
	}
	return r.Method + " " + r.Path + "?" + r.Query
}

// bootReadsValues are the segments of r's path and the values of its query.
func bootReadsValues(r githubtest.Request) []string {
	values := strings.Split(strings.Trim(r.Path, "/"), "/")
	query, _ := url.ParseQuery(r.Query)
	for _, named := range query {
		values = append(values, named...)
	}
	return values
}

// bootReadsCIKind reports whether kind is a read of check runs, check suites, statuses or rollups.
func bootReadsCIKind(kind githubtest.Kind) bool {
	return kind == githubtest.CheckRuns || kind == githubtest.CheckSuites || kind == githubtest.Statuses || kind == githubtest.Rollups
}

// bootReadsCredentialRead reports whether r reads no CI: an installation lookup, a token mint or
// another of the App's own reads.
func bootReadsCredentialRead(r githubtest.Request) bool {
	return strings.HasSuffix(r.Path, "/installation") || r.Path == "/app" || strings.HasPrefix(r.Path, "/app/")
}

// bootReadsMetrics is what process's /metrics serves.
func bootReadsMetrics(t *testing.T, process *dispatchProcess) string {
	t.Helper()
	return string(process.call(t, http.MethodGet, "/metrics", "", http.StatusOK))
}

// bootReadsSample is the value of name, a series with no labels, in text, and whether text holds a
// sample of it: a counter serves none until it counts.
func bootReadsSample(text, name string) (float64, bool) {
	for line := range strings.Lines(text) {
		value, found := strings.CutPrefix(strings.TrimSpace(line), name+" ")
		if !found {
			continue
		}
		parsed, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
		return parsed, err == nil
	}
	return 0, false
}

// bootReadsAwait waits up to bootReadsWait until read holds, and fails the run naming what it
// waited for and its last reading.
func bootReadsAwait(t *testing.T, what string, read func() (string, bool)) {
	t.Helper()
	bootReadsAwaitFor(t, bootReadsWait, what, read)
}

// bootReadsAwaitFor is bootReadsAwait bounded by bound.
func bootReadsAwaitFor(t *testing.T, bound time.Duration, what string, read func() (string, bool)) {
	t.Helper()
	var last string
	if !testwait.Holds(bound, testwait.Poll, func() bool {
		var holds bool
		last, holds = read()
		return holds
	}) {
		t.Fatalf("waited %v for %s; the last reading: %s", bound, what, last)
	}
}

// bootReadsAwaitBound waits until the server's CI intake has made dispatch-ci and stored its
// position, after which a message published on the lane reaches the record, and answers dispatch-ci
// as the hub then holds it.
func bootReadsAwaitBound(t *testing.T, js nats.JetStreamContext, pool *store.Pool) *nats.ConsumerInfo {
	t.Helper()
	var bound *nats.ConsumerInfo
	bootReadsAwait(t, "the CI intake to make dispatch-ci and store its position", func() (string, bool) {
		info, err := js.ConsumerInfo(bus.Stream, bus.DispatchCIDurable)
		if err != nil {
			return "dispatch-ci: " + err.Error(), false
		}
		bound = info
		var positions int
		if err := pool.QueryRow(context.Background(), `select count(*) from ci_event_positions where durable = $1`, bus.DispatchCIDurable).Scan(&positions); err != nil {
			return "ci_event_positions: " + err.Error(), false
		}
		return fmt.Sprintf("%d positions stored", positions), positions > 0
	})
	return bound
}

// bootReadsLaneControl records the CI lane control op (contracts.LaneActivate or LaneSuspend) of
// generation, with the fresh id id, as the cutover and a rollback do: it runs binary's
// `ci-lane <op>`, an activation with an operator's evidence record of one receiver whose one
// replica copies every CI delivery, against databaseURL and natsURL, and returns the control's
// stored time, which the CI intake took from the database's clock when it applied the control,
// read through pool.
func bootReadsLaneControl(t *testing.T, binary string, pool *store.Pool, databaseURL, natsURL, op string, generation int64, id string) time.Time {
	t.Helper()
	home := t.TempDir()
	args := []string{"ci-lane", op, "--generation", strconv.FormatInt(generation, 10), "--id", id}
	if op == contracts.LaneActivate {
		evidence, err := json.Marshal(contracts.LaneEvidence{ObservedAt: time.Now().UTC(), Receivers: []contracts.LaneReceiver{{
			Name: "listener", Platform: "k8s", Endpoints: []string{"listener-0"}, Replicas: []contracts.LaneReplica{{ID: "listener-0", Copies: true}},
		}}})
		if err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(home, "evidence.json")
		if err := os.WriteFile(file, evidence, 0o600); err != nil {
			t.Fatal(err)
		}
		args = append(args, "--evidence", file)
	}
	cmd := exec.CommandContext(testwait.Context(t), binary, args...)
	cmd.Dir = home
	cmd.Env = []string{"HOME=" + home, "XDG_CONFIG_HOME=" + home, "DATABASE_URL=" + databaseURL, "NATS_URLS=" + natsURL}
	output, err := cmd.CombinedOutput()
	t.Logf("envoy-dispatch %s: %v\n%s", strings.Join(args, " "), err, output)
	if err != nil {
		t.Fatalf("envoy-dispatch %s: %v", strings.Join(args, " "), err)
	}
	var recorded time.Time
	if err := pool.QueryRow(testwait.Context(t), `select recorded_at from ci_lane_controls where generation = $1 and id = $2 and op = $3`,
		generation, id, op).Scan(&recorded); err != nil {
		t.Fatalf("read the lane's %s of generation %d (%s): %v", op, generation, id, err)
	}
	t.Logf("the lane's %s of generation %d is stored at %s", op, generation, recorded.UTC().Format(time.RFC3339Nano))
	return recorded
}

// bootReadsWorker is a conflict worker that answers every question clean.
func bootReadsWorker(t *testing.T) string {
	t.Helper()
	worker := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request conflicts.Request
		if r.Method != http.MethodPost || r.URL.Path != "/v1/conflicts" || json.NewDecoder(r.Body).Decode(&request) != nil {
			http.NotFound(w, r)
			return
		}
		answers := make([]conflicts.Answer, len(request.Questions))
		for i, question := range request.Questions {
			answers[i] = conflicts.Answer{Question: question, Verdict: conflicts.VerdictClean, Method: conflicts.MethodVersion}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(conflicts.Response{Answers: answers})
	}))
	_ = worker.Listener.Close()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the conflict worker: %v", err)
	}
	worker.Listener = listener
	worker.Start()
	t.Cleanup(worker.Close)
	return worker.URL
}

// dumpRepairFactsOnFailure logs, once the run has failed, what the repair decides suite's need from:
// H1's pull request row, suite's workflow runs, its suite row, its runs' placement and read facts
// and its repair needs, each as its row's JSON, and every CI repair and intake line of the serving
// process, so a short suite nothing read can be placed on its inputs.
func (s *bootReadsServer) dumpRepairFactsOnFailure(suite int64) {
	if !s.t.Failed() {
		return
	}
	for _, query := range []struct {
		what, sql string
		arg       any
	}{
		{"H1's pull request", `select row_to_json(x)::text from pull_request_heads x where head_sha = $1`, bootReadsH1},
		{"the suite's workflow runs", `select row_to_json(x)::text from ci_workflow_runs x where check_suite_id = $1`, suite},
		{"the suite's row", `select row_to_json(x)::text from ci_check_suites x where check_suite_id = $1`, suite},
		{"the suite's run", `select json_build_object('id', check_run_id, 'name', name, 'status', status, 'stub', stub,
			'listed_attempt', listed_attempt, 'read_at', read_at, 'read_status', read_status, 'read_phase', read_phase)::text
			from ci_check_runs where check_suite_id = $1 order by check_run_id`, suite},
		{"the suite's repair needs", `select row_to_json(x)::text from ci_repair_needs x where suite_id = $1`, suite},
	} {
		rows, err := s.database.Pool.Query(context.Background(), query.sql, query.arg)
		if err != nil {
			s.t.Logf("%s: %v", query.what, err)
			continue
		}
		for rows.Next() {
			var row string
			if err := rows.Scan(&row); err == nil {
				s.t.Logf("%s: %s", query.what, row)
			}
		}
		rows.Close()
	}
	s.t.Logf("the CI repair and intake lines:\n%s", s.process.Output.Lines(`msg="dispatch ci `))
}
