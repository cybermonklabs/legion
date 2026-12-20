//go:build e2e

package main

// The backfill step of TestTheServerAtBootReadsNoCIOfTwoHeadsNoEventReached, and what both of its
// steps share: the lane they publish GitHub's deliveries on, the answers both fakes give GitHub's
// App calls, the waits on the server and its record, and the main step's conflict worker.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// bootReadsBackfillLimit is the core limit the backfill step's fake answers, so --steady-hour
// cybermonklabs=5400 leaves the backfill an allowance of 600.
const bootReadsBackfillLimit = 15000

// bootReadsBackfillHead is one head of the backfill step and what GitHub holds of it.
type bootReadsBackfillHead struct {
	// name is what the step calls it, B1 to B5.
	name string
	// sha is its commit.
	sha string
	// number is its pull request's.
	number int
	// merged says its pull request merged 31 days before; every other one is open.
	merged bool
	// runs, suites and workflowRuns are its CI as GitHub holds it.
	runs, suites, workflowRuns []map[string]any
	// statuses are its status list as GitHub holds it, newest first.
	statuses []map[string]any
	// record publishes what the record holds of it before the backfill runs.
	record func(lane *bootReadsLane)
}

// bootReadsBackfillHeads are B1 to B5, each with one GitHub Actions suite counted from base: B2's of
// two runs.
func bootReadsBackfillHeads(base time.Time) []bootReadsBackfillHead {
	ci := func(head string, number int, n int64, names ...string) ([]map[string]any, []map[string]any, []map[string]any) {
		suite, workflowRun := n*1000+101, n*1000+201
		var runs []map[string]any
		for i, name := range names {
			runs = append(runs, bootReadsRunObject(head, n*1000+1+int64(i), suite, workflowRun, name, base, base.Add(5*time.Minute), "success"))
		}
		suites := []map[string]any{bootReadsSuiteObject(head, number, suite, len(names), "success", base, base.Add(6*time.Minute))}
		workflowRuns := []map[string]any{bootReadsWorkflowRunObject(head, workflowRun, suite, 1, "success", base, base.Add(6*time.Minute))}
		return runs, suites, workflowRuns
	}
	whole := func(runs, suites, workflowRuns []map[string]any) func(lane *bootReadsLane) {
		return func(lane *bootReadsLane) {
			lane.workflowRun(workflowRuns[0])
			for _, run := range runs {
				lane.checkRun("completed", run)
			}
			lane.checkSuite(suites[0])
		}
	}
	heads := make([]bootReadsBackfillHead, 5)
	for i := range heads {
		n := int64(81 + i)
		head := bootReadsBackfillHead{name: fmt.Sprintf("B%d", i+1), sha: strings.Repeat(fmt.Sprintf("c%d", i+1), 20), number: 201 + i, merged: i == 4}
		names := []string{"build"}
		if i == 1 {
			names = append(names, "lint")
		}
		head.runs, head.suites, head.workflowRuns = ci(head.sha, head.number, n, names...)
		heads[i] = head
	}
	heads[0].record = func(*bootReadsLane) {}
	heads[1].record = whole(heads[1].runs[:1], heads[1].suites, heads[1].workflowRuns)
	status := bootReadsStatusBody(heads[2].sha, "ci/b3", "success", 83501, base, bootReadsTrustedSender())
	heads[2].statuses = []map[string]any{bootReadsListedStatus(83501, "ci/b3", "success", base, bootReadsCreator("legion-ci[bot]", 4242))}
	b3 := whole(heads[2].runs, heads[2].suites, heads[2].workflowRuns)
	heads[2].record = func(lane *bootReadsLane) {
		b3(lane)
		lane.status(status)
	}
	heads[3].record = whole(heads[3].runs, heads[3].suites, heads[3].workflowRuns)
	heads[4].record = func(*bootReadsLane) {}
	return heads
}

// bootReadsBackfillGitHub is the backfill step's GitHub: the App's installation and token, the rate
// reading's and the redelivery sweep's reads, GET /rate_limit, and each head's CI and status list,
// with the rate headers on every answer. It keeps each request with its User-Agent.
type bootReadsBackfillGitHub struct {
	// t is the step's test.
	t *testing.T
	// counter is the fake's server.
	counter *githubtest.Counter
	// heads are what GitHub holds of each head, by commit.
	heads map[string]bootReadsBackfillHead
}

func newBootReadsBackfillGitHub(t *testing.T, heads []bootReadsBackfillHead) *bootReadsBackfillGitHub {
	g := &bootReadsBackfillGitHub{t: t, heads: map[string]bootReadsBackfillHead{}}
	for _, head := range heads {
		g.heads[head.sha] = head
	}
	g.counter = githubtest.NewCounter(t, githubtest.Spec{Handle: g.serve})
	return g
}

func (g *bootReadsBackfillGitHub) serve(w http.ResponseWriter, r *http.Request) {
	bootReadsRateHeaders(w.Header(), bootReadsBackfillLimit)
	path := r.URL.Path
	switch {
	case r.Method == http.MethodGet && path == "/rate_limit":
		bootReadsWrite(w, http.StatusOK, bootReadsRateLimit(bootReadsBackfillLimit))
	case r.Method == http.MethodGet && path == "/app":
		bootReadsWrite(w, http.StatusOK, map[string]any{"id": bootReadsAppID, "slug": "dispatch", "name": "Dispatch"})
	case r.Method == http.MethodGet && (path == "/app/installations" || path == "/app/hook/deliveries"):
		bootReadsWrite(w, http.StatusOK, []any{})
	case r.Method == http.MethodGet && (path == bootReadsRepoPath+"/installation" || path == fmt.Sprintf("/app/installations/%d", bootReadsInstallation)):
		bootReadsWrite(w, http.StatusOK, bootReadsInstallationObject(bootReadsInstallation, bootReadsOwner))
	case r.Method == http.MethodPost && path == fmt.Sprintf("/app/installations/%d/access_tokens", bootReadsInstallation):
		bootReadsMint(g.t, w, r)
	default:
		g.head(w, r)
	}
}

// head answers a read of a head's check runs, suites, workflow runs or status list: page 1 holds
// them all, and each later page none.
func (g *bootReadsBackfillGitHub) head(w http.ResponseWriter, r *http.Request) {
	repo, rest, ok := bootReadsSplitRepoPath(r.URL.Path)
	query := r.URL.Query()
	first := query.Get("page") == "" || query.Get("page") == "1"
	list := func(member string, objects []map[string]any) {
		if objects == nil || !first {
			objects = []map[string]any{}
		}
		bootReadsWrite(w, http.StatusOK, map[string]any{"total_count": len(objects), member: objects})
	}
	if !ok || repo != bootReadsRepo || r.Method != http.MethodGet {
		bootReadsNotFound(w)
		return
	}
	if rest == "/actions/runs" {
		list("workflow_runs", g.heads[query.Get("head_sha")].workflowRuns)
		return
	}
	sha, kind, found := strings.Cut(strings.TrimPrefix(rest, "/commits/"), "/")
	head, held := g.heads[sha]
	switch {
	case !strings.HasPrefix(rest, "/commits/") || !found || !held:
		bootReadsNotFound(w)
	case kind == "check-runs":
		list("check_runs", head.runs)
	case kind == "check-suites":
		list("check_suites", head.suites)
	case kind == "statuses" && first && head.statuses != nil:
		bootReadsWrite(w, http.StatusOK, head.statuses)
	case kind == "statuses":
		bootReadsWrite(w, http.StatusOK, []any{})
	default:
		bootReadsNotFound(w)
	}
}

// bootReadsRow is one row of a head's record: the id it carries and its stream pair.
type bootReadsRow struct {
	// delivery is the id of the message whose state it holds.
	delivery string
	// seq and epoch are its stream pair.
	seq, epoch int64
}

// bootReadsRows are sha's rows of the record by their object.
func bootReadsRows(t *testing.T, pool *store.Pool, sha string) map[string]bootReadsRow {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
		select 'check_run ' || check_run_id, delivery, stream_seq, stream_epoch from ci_check_runs where head_sha = $1
		union all select 'check_suite ' || check_suite_id, delivery, stream_seq, stream_epoch from ci_check_suites where head_sha = $1
		union all select 'workflow_run ' || run_id || '/' || run_attempt, delivery, stream_seq, stream_epoch from ci_workflow_runs where head_sha = $1
		union all select 'status ' || context, delivery, stream_seq, stream_epoch from ci_commit_statuses where head_sha = $1`, sha)
	if err != nil {
		t.Fatalf("read the record's rows of %s: %v", sha, err)
	}
	defer rows.Close()
	out := map[string]bootReadsRow{}
	for rows.Next() {
		var object string
		var row bootReadsRow
		if err := rows.Scan(&object, &row.delivery, &row.seq, &row.epoch); err != nil {
			t.Fatalf("read the record's rows of %s: %v", sha, err)
		}
		out[object] = row
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the record's rows of %s: %v", sha, err)
	}
	return out
}

// bootReadsBackfillStep runs the backfill's step: B1 to B5 on a database, a hub and a fake of their
// own, the production build serving with its CI intake on, and `envoy-dispatch ci-backfill` run once
// as an operator runs it.
func bootReadsBackfillStep(t *testing.T) {
	database := storetest.Open(t)
	databaseURL := databaseURLOf(t, database)
	_, natsURL := testnats.Start(t)
	conn := testnats.Connect(t, natsURL)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	lane := &bootReadsLane{t: t, js: js}
	base := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	heads := bootReadsBackfillHeads(base)
	github := newBootReadsBackfillGitHub(t, heads)
	for _, head := range heads {
		state, mergedAt := "open", any(nil)
		if head.merged {
			state, mergedAt = "merged", time.Now().Add(-31*24*time.Hour)
		}
		if _, err := database.Pool.Exec(testwait.Context(t), `insert into pull_request_heads (repo, number, head_sha, state, event_at, merged_at,
			checked_at, attribution_rule) values ($1, $2, $3, $4, coalesce($5, now()), $5, now(), $6)`,
			bootReadsRepo, head.number, head.sha, state, mergedAt, delivery.AttributionRuleVersion); err != nil {
			t.Fatalf("seed %s's pull request: %v", head.name, err)
		}
	}
	_, pemText := githubtest.Key(t)
	app := map[string]string{"DISPATCH_APP_CLIENT_ID": "Iv1.boot-reads-backfill", "DISPATCH_APP_PEM_B64": pemText, "DISPATCH_GITHUB_API_BASE": github.counter.URL()}
	binary := cmdtest.Build(t, "envoy-dispatch")
	process := startDispatchProcessWith(t, databaseURL, dispatchOptions{NATSURL: natsURL, Env: app, Binary: binary})
	logOutputOnFailure(t, "envoy-dispatch, the production build of the backfill step", process)
	process.waitHealthy(t)
	bootReadsAwaitBound(t, js, database.Pool)

	for _, head := range heads {
		head.record(lane)
	}
	lane.awaitApplied(lane.last)
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read %s: %v", bus.Stream, err)
	}
	gapTo := time.Now()
	if _, err := database.Pool.Exec(testwait.Context(t), `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at)
		values ($1, $2, $2, $3, $4, $4)`, info.Created.UnixMicro(), int64(info.State.LastSeq), gapTo.Add(-time.Minute), gapTo); err != nil {
		t.Fatalf("record the lane gap: %v", err)
	}
	record := func(head bootReadsBackfillHead) cievents.Head {
		read, err := cievents.Read(context.Background(), database.Pool, bootReadsRepo, head.sha)
		if err != nil {
			t.Fatalf("read the record of %s: %v", head.name, err)
		}
		return read
	}
	b1, b2, b3, b4, b5 := heads[0], heads[1], heads[2], heads[3], heads[4]
	b2Suite := int64(82101)
	switch {
	case record(b1).Known || record(b5).Known:
		t.Fatalf("B1 or B5 holds a row before the backfill: %+v, %+v", record(b1), record(b5))
	case !slices.ContainsFunc(record(b2).Missing, func(gap cievents.Gap) bool { return gap.SuiteID == b2Suite && gap.Reason == cievents.GapSuiteShort }):
		t.Fatalf("B2's gaps before the backfill are %+v, want its suite short", record(b2).Missing)
	case len(record(b3).Missing) != 1 || record(b3).Missing[0].Name != "ci/b3" || record(b3).Missing[0].Reason != cievents.GapStatusBeforeLaneGap:
		t.Fatalf("B3's gaps before the backfill are %+v, want ci/b3 read as incomplete after the lane gap alone", record(b3).Missing)
	case !record(b4).Known || !record(b4).Whole():
		t.Fatalf("B4 before the backfill is known %t with gaps %+v, want whole", record(b4).Known, record(b4).Missing)
	}
	before := map[string]map[string]bootReadsRow{}
	for _, head := range heads[:4] {
		before[head.name] = bootReadsRows(t, database.Pool, head.sha)
	}

	home := t.TempDir()
	cmd := exec.CommandContext(testwait.Context(t), binary, "ci-backfill", "--steady-hour", bootReadsOwner+"=5400")
	cmd.Dir = home
	cmd.Env = []string{"HOME=" + home, "XDG_CONFIG_HOME=" + home, "DATABASE_URL=" + databaseURL, "NATS_URLS=" + natsURL}
	for name, value := range app {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	output, err := cmd.CombinedOutput()
	if cmd.ProcessState == nil {
		t.Fatalf("run envoy-dispatch ci-backfill: %v", err)
	}
	t.Logf("envoy-dispatch ci-backfill --steady-hour %s=5400 exited %d:\n%s", bootReadsOwner, cmd.ProcessState.ExitCode(), output)
	if cmd.ProcessState.ExitCode() != 0 {
		t.Fatalf("envoy-dispatch ci-backfill exited %d: %v", cmd.ProcessState.ExitCode(), err)
	}
	requests := github.counter.Requests()

	t.Run("it reads B1, B2 and B3 under ci_backfill, their statuses from the commit's status list", func(t *testing.T) {
		for _, head := range []bootReadsBackfillHead{b1, b2, b3} {
			var reads []string
			for _, r := range requests {
				if r.UserAgent == ciBackfillUserAgent && slices.Contains(bootReadsValues(r), head.sha) {
					reads = append(reads, bootReadsTarget(r))
				}
			}
			t.Logf("%s (%s): %s", head.name, head.sha, strings.Join(reads, "; "))
			if !slices.ContainsFunc(reads, func(read string) bool {
				return strings.HasPrefix(read, "GET "+bootReadsRepoPath+"/commits/"+head.sha+"/statuses")
			}) {
				t.Errorf("the backfill read no status list of %s", head.name)
			}
		}
	})

	t.Run("B3's context reads as the status the record held, with the list's creator, not as an incomplete read", func(t *testing.T) {
		head := record(b3)
		var status cievidence.Status
		for _, served := range head.Statuses {
			if served.Context == "ci/b3" {
				status = served
			}
		}
		if len(head.Missing) != 0 || status.ID != 83501 || status.State != "success" || !status.CreatedAt.Equal(base) ||
			status.CreatorLogin != "legion-ci[bot]" || status.CreatorID != 4242 {
			t.Errorf("B3 holds ci/b3 as %+v with gaps %+v, want the success 83501 of legion-ci[bot] (4242) and no gap", status, head.Missing)
		}
	})

	t.Run("each row it adds carries the id, the stream sequence and the epoch of one of its own lane messages", func(t *testing.T) {
		own := map[string]contracts.CIRepair{}
		for _, repair := range lane.repairs(0) {
			if repair.read.Reason == contracts.RepairColdStart {
				own[repair.id] = repair.read
			}
		}
		added := 0
		for _, head := range heads[:4] {
			for object, row := range bootReadsRows(t, database.Pool, head.sha) {
				if _, held := before[head.name][object]; held {
					continue
				}
				added++
				read, ours := own[row.delivery]
				t.Logf("%s: added %s, carrying %s at (%d, %d)", head.name, object, row.delivery, row.epoch, row.seq)
				if !ours || int64(read.Boundary) != row.seq || read.BoundaryEpoch != row.epoch {
					t.Errorf("%s's row %s carries %s at (%d, %d), want the id of one of the backfill's %d lane messages and that message's boundary",
						head.name, object, row.delivery, row.epoch, row.seq, len(own))
				}
			}
		}
		if added != 4 {
			t.Errorf("the backfill added %d rows, want B1's run, suite and workflow run and B2's missing run", added)
		}
	})

	t.Run("nothing reads B4 or B5", func(t *testing.T) {
		for _, r := range requests {
			if values := bootReadsValues(r); slices.Contains(values, b4.sha) || slices.Contains(values, b5.sha) {
				t.Errorf("the fake took %s from %s", bootReadsTarget(r), r.UserAgent)
			}
		}
	})

	t.Run("its last line counts the calls the fake took from its User-Agent, 3 heads read, none whole before read, and its allowance", func(t *testing.T) {
		last := lastLine(t, string(output))
		calls := 0
		for _, r := range requests {
			if r.UserAgent == ciBackfillUserAgent && r.Path != "/rate_limit" {
				calls++
			}
		}
		allowance := fmt.Sprintf("%s: reading 5400, limit %d, allowance 600", bootReadsOwner, bootReadsBackfillLimit)
		t.Logf("the backfill read B1 (%s), B2 (%s) and B3 (%s); %s; %d GitHub calls on its line, %d at the fake", b1.sha, b2.sha, b3.sha, allowance, last.calls, calls)
		if last.calls != calls || last.read != 3 || last.wholeBefore != 0 || !strings.Contains(last.installations, allowance) {
			t.Errorf("the last line reads %+v, want %d calls, 3 heads read, 0 whole before read and %q", last, calls, allowance)
		}
	})

	t.Run("the fake takes no check-run, suite, workflow-run or status request without the backfill's User-Agent", func(t *testing.T) {
		for _, r := range requests {
			if (bootReadsCIKind(r.Kind) || r.Kind == githubtest.WorkflowRuns) && r.UserAgent != ciBackfillUserAgent {
				t.Errorf("the fake took %s (%s) from %q", bootReadsTarget(r), r.Kind, r.UserAgent)
			}
		}
	})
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
