//go:build e2e

package main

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
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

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

func bootReadsWhole(head string, number int, n int64, base time.Time) (run, suite, workflowRun map[string]any) {
	suiteID, runID := n*1000+101, n*1000+201
	run = bootReadsRunObject(head, n*1000+1, suiteID, runID, "whole", base, base.Add(5*time.Minute), "success")
	suite = bootReadsSuiteObject(head, number, suiteID, 1, "success", base, base.Add(6*time.Minute))
	return run, suite, bootReadsWorkflowRunObject(head, runID, suiteID, 1, "success", base, base.Add(6*time.Minute))
}

func (l *bootReadsLane) publishWhole(runs []map[string]any, suite, workflowRun map[string]any) uint64 {
	l.t.Helper()
	l.workflowRun(workflowRun)
	for _, run := range runs {
		l.checkRun("completed", run)
	}
	return l.checkSuite(suite)
}

type bootReadsLane struct {
	t      *testing.T
	js     nats.JetStreamContext
	sent   int
	last   uint64
	stream string
}

func (l *bootReadsLane) copyStream() string {
	if l.stream == "" {
		return testnatsstream.NotificationsStream
	}
	return l.stream
}

func (l *bootReadsLane) deliver(event string, body map[string]any) uint64 {
	l.t.Helper()
	raw, decoded := l.encode(body)
	input := l.input(event, decoded)
	envelope, carried := contracts.GithubCICopy(input, raw)
	if !carried {
		l.t.Fatalf("GitHub's lane carries no copy of the %s delivery %s", event, raw)
	}
	if l.copyStream() == cievidence.CopiesStream {
		envelope.Topic = contracts.GitHubCICopyReferenceStreamSubject(envelope.Topic)
	}
	return l.publish(envelope)
}

func (l *bootReadsLane) marker(body map[string]any) uint64 {
	l.t.Helper()
	raw, decoded := l.encode(body)
	input := l.input(contracts.GithubStatusKind, decoded)
	copied, carried := contracts.GithubCICopy(input, raw)
	if !carried {
		l.t.Fatalf("GitHub's lane carries no copy of the status delivery %s", raw)
	}
	if l.copyStream() == cievidence.CopiesStream {
		copied.Topic = contracts.GitHubCICopyReferenceStreamSubject(copied.Topic)
	}
	return l.publish(contracts.GithubCICopyMarker(copied, input, 2_000_000, "past the hub's max payload of 1048576 bytes"))
}

func (l *bootReadsLane) input(event string, decoded map[string]any) contracts.GithubEnvelopeInput {
	l.sent++
	delivery := fmt.Sprintf("boot-reads-%s-%d", event, l.sent)
	return contracts.GithubEnvelopeInput{Event: event, Delivery: delivery, Body: decoded, EventID: "event-" + delivery, TraceID: "trace-" + delivery}
}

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

func (l *bootReadsLane) publish(envelope contracts.Envelope) uint64 {
	l.t.Helper()
	data, err := json.Marshal(envelope)
	if err != nil {
		l.t.Fatalf("encode the envelope of %s: %v", envelope.Topic, err)
	}
	header := nats.Header{nats.MsgIdHdr: []string{envoybustest.ForwardMsgID(envelope.DedupeKey, envelope.Topic)}}
	ack, err := l.js.PublishMsg(&nats.Msg{Subject: envelope.Topic, Data: data, Header: header})
	if err != nil {
		l.t.Fatalf("publish %s: %v", envelope.Topic, err)
	}
	l.last = ack.Sequence
	return ack.Sequence
}

func (l *bootReadsLane) checkRun(action string, run map[string]any) uint64 {
	l.t.Helper()
	return l.deliver(contracts.GithubCheckRun, map[string]any{"action": action, "check_run": run, "repository": bootReadsRepository()})
}

func (l *bootReadsLane) checkSuite(suite map[string]any) uint64 {
	l.t.Helper()
	return l.deliver(contracts.GithubCheckSuite, map[string]any{"action": "completed", "check_suite": suite, "repository": bootReadsRepository()})
}

func (l *bootReadsLane) workflowRun(run map[string]any) uint64 {
	l.t.Helper()
	return l.deliver(contracts.GithubWorkflowRun, map[string]any{"action": "completed", "workflow_run": run, "repository": bootReadsRepository()})
}

func (l *bootReadsLane) workflowJob(job map[string]any) uint64 {
	l.t.Helper()
	return l.deliver(contracts.GithubWorkflowJob, map[string]any{"action": "completed", "workflow_job": job, "repository": bootReadsRepository()})
}

func (l *bootReadsLane) status(body map[string]any) uint64 {
	l.t.Helper()
	return l.deliver(contracts.GithubStatusKind, body)
}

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

func (l *bootReadsLane) awaitApplied(seq uint64) {
	l.t.Helper()
	bootReadsAwait(l.t, fmt.Sprintf("the CI intake to apply stream sequence %d", seq), func() (string, bool) {
		info, err := l.js.ConsumerInfo(l.copyStream(), envoybustest.DispatchCIDurable)
		if err != nil {
			return "dispatch-ci: " + err.Error(), false
		}
		return fmt.Sprintf("floor %d, ack pending %d, pending %d", info.AckFloor.Stream, info.NumAckPending, info.NumPending),
			info.AckFloor.Stream >= seq && info.NumAckPending == 0
	})
}

func (s *bootReadsServer) proveReceiptCoverage() {
	s.t.Helper()
	ctx := testwait.Context(s.t)
	if _, err := s.database.Pool.Exec(ctx, `update ci_lane_receipt_first set migrated_at = migrated_at - interval '1 hour'`); err != nil {
		s.t.Fatalf("move the receipt-first migration an hour back: %v", err)
	}
	bootReadsAwait(s.t, "the receipt intake to start its ledger", func() (string, bool) {
		var started bool
		err := s.database.Pool.QueryRow(ctx, `select exists (select from ci_event_positions where durable = $1 and worker = 0 and ledger_from is not null)`,
			cievidence.ReceiptsDurable).Scan(&started)
		return fmt.Sprintf("started=%t, err=%v", started, err), err == nil && started
	})
	l := s.lane
	raw, decoded := l.encode(map[string]any{"id": 1, "sha": strings.Repeat("e", 40), "context": "ci/receipt", "state": "success", "repository": bootReadsRepository()})
	input := l.input(contracts.GithubStatusKind, decoded)
	copied, carried := contracts.GithubCICopy(input, raw)
	if !carried {
		s.t.Fatalf("GitHub's lane carries no copy of the status delivery %s", raw)
	}
	copied.Topic = contracts.GitHubCICopyReferenceStreamSubject(copied.Topic)
	copies, err := l.js.StreamInfo(cievidence.CopiesStream)
	if err != nil {
		s.t.Fatalf("read %s: %v", cievidence.CopiesStream, err)
	}
	receipt, err := contracts.GitHubCIReceiptFirstForCopy(input, copies.State.LastSeq+1, envoybustest.StreamEpoch(copies.Created))
	if err != nil {
		s.t.Fatal(err)
	}
	receipt = contracts.GitHubCIReceiptForDispatch(copied, receipt)
	data, err := json.Marshal(receipt)
	if err != nil {
		s.t.Fatal(err)
	}
	ack, err := l.js.Publish(receipt.Topic, data)
	if err != nil || ack.Stream != cievidence.ReceiptsStream {
		s.t.Fatalf("publish a receipt on %s: ack=%+v, err=%v", cievidence.ReceiptsStream, ack, err)
	}
	bootReadsAwait(s.t, "the receipt intake to commit the receipt", func() (string, bool) {
		info, err := l.js.ConsumerInfo(cievidence.ReceiptsStream, cievidence.ReceiptsDurable)
		if err != nil {
			return err.Error(), false
		}
		var proved bool
		err = s.database.Pool.QueryRow(ctx, `select exists (select from ci_event_positions
			where durable = $1 and worker = 0 and last_applied_seq >= $2 and ack_unproved_at is null)`,
			cievidence.ReceiptsDurable, int64(ack.Sequence)).Scan(&proved)
		return fmt.Sprintf("floor %d, want %d, recorded=%t, err=%v", info.AckFloor.Stream, ack.Sequence, proved, err),
			err == nil && proved && info.AckFloor.Stream >= ack.Sequence
	})
}

type bootReadsRepair struct {
	seq  uint64
	id   string
	read contracts.CIRepair
}

func (l *bootReadsLane) repairs(after uint64) []bootReadsRepair {
	l.t.Helper()
	info, err := l.js.StreamInfo(testnatsstream.NotificationsStream)
	if err != nil {
		l.t.Fatalf("read %s: %v", testnatsstream.NotificationsStream, err)
	}
	subject := contracts.GithubCIRepairSubject(bootReadsOwner, bootReadsName)
	var repairs []bootReadsRepair
	for seq := max(after+1, info.State.FirstSeq); seq <= info.State.LastSeq; seq++ {
		msg, err := l.js.GetMsg(testnatsstream.NotificationsStream, seq)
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

func bootReadsInstallationObject(id int64, owner string) map[string]any {
	permissions := map[string]any{"actions": "read", "checks": "write", "contents": "read", "issues": "read", "metadata": "read", "pull_requests": "read", "statuses": "read"}
	return map[string]any{"id": id, "app_id": bootReadsAppID, "app_slug": "dispatch", "account": map[string]any{"login": owner}, "permissions": permissions, "repository_selection": "selected"}
}

func bootReadsRepositoryObject(repo string) map[string]any {
	owner, name, _ := strings.Cut(repo, "/")
	id := bootReadsRepoID
	if repo == bootReadsOtherRepo {
		id = bootReadsOtherRepoID
	}
	return map[string]any{"id": id, "name": name, "full_name": repo, "owner": map[string]any{"login": owner}, "default_branch": "main", "private": false}
}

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

func bootReadsRateHeaders(header http.Header, limit int) {
	header.Set("X-RateLimit-Limit", strconv.Itoa(limit))
	header.Set("X-RateLimit-Remaining", strconv.Itoa(limit-1))
	header.Set("X-RateLimit-Used", "1")
	header.Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
	header.Set("X-RateLimit-Resource", "core")
}

func bootReadsRateLimit(limit int) map[string]any {
	bucket := map[string]any{"limit": limit, "used": 1, "remaining": limit - 1, "reset": time.Now().Add(time.Hour).Unix()}
	return map[string]any{"resources": map[string]any{"core": bucket, "graphql": bucket}, "rate": bucket}
}

func bootReadsWrite(w http.ResponseWriter, status int, value any) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func bootReadsNotFound(w http.ResponseWriter) {
	bootReadsWrite(w, http.StatusNotFound, map[string]any{"message": "Not Found"})
}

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

func bootReadsTarget(r githubtest.Request) string {
	if r.Query == "" {
		return r.Method + " " + r.Path
	}
	return r.Method + " " + r.Path + "?" + r.Query
}

func bootReadsValues(r githubtest.Request) []string {
	values := strings.Split(strings.Trim(r.Path, "/"), "/")
	query, _ := url.ParseQuery(r.Query)
	for _, named := range query {
		values = append(values, named...)
	}
	return values
}

func bootReadsCIKind(kind githubtest.Kind) bool {
	return kind == githubtest.CheckRuns || kind == githubtest.CheckSuites || kind == githubtest.Statuses || kind == githubtest.Rollups
}

func bootReadsCredentialRead(r githubtest.Request) bool {
	return strings.HasSuffix(r.Path, "/installation") || r.Path == "/app" || strings.HasPrefix(r.Path, "/app/")
}

func bootReadsMetrics(t *testing.T, process *dispatchProcess) string {
	t.Helper()
	return string(process.call(t, http.MethodGet, "/metrics", "", http.StatusOK))
}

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

func bootReadsAwait(t *testing.T, what string, read func() (string, bool)) {
	t.Helper()
	bootReadsAwaitFor(t, bootReadsWait, what, read)
}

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

func bootReadsAwaitBound(t *testing.T, js nats.JetStreamContext, pool *store.Pool) *nats.ConsumerInfo {
	t.Helper()
	var bound *nats.ConsumerInfo
	bootReadsAwait(t, "the CI intake to make dispatch-ci and store its position", func() (string, bool) {
		info, err := js.ConsumerInfo(cievidence.CopiesStream, envoybustest.DispatchCIDurable)
		if err != nil {
			return "dispatch-ci: " + err.Error(), false
		}
		bound = info
		var positions int
		if err := pool.QueryRow(context.Background(), `select count(*) from ci_event_positions where durable = $1`, envoybustest.DispatchCICopiesPosition).Scan(&positions); err != nil {
			return "ci_event_positions: " + err.Error(), false
		}
		return fmt.Sprintf("%d positions stored", positions), positions > 0
	})
	return bound
}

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
	s.t.Logf("the CI repair and intake lines:\n%s", rawLines(s.process.linesMatching(logLineStarting("dispatch ci "))))
}
