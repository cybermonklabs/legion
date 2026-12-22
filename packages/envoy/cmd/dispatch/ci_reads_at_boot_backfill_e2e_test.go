//go:build e2e

package main

// The backfill step of TestTheServerAtBootReadsNoCIOfTwoHeadsNoEventReached, and what both of its
// steps share: the lane they publish GitHub's deliveries on, the answers both fakes give GitHub's
// App calls, the waits on the server and its record, and the main step's conflict worker.

import (
	"context"
	"fmt"
	"net/http"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// bootReadsBackfillLimit is the core limit the backfill step's fake answers, so --steady-hour
// cybermonklabs=5400 leaves the backfill an allowance of 600.
const bootReadsBackfillLimit = 15000

// bootReadsBackfillHead is one head of the backfill step and what GitHub holds of it.
type bootReadsBackfillHead struct {
	// name is what the step calls it, B1 to B7.
	name string
	// sha is its commit.
	sha string
	// number is its pull request's, 0 for B6, the merge-group head no pull request names.
	number int
	// merged says its pull request merged 31 days before; every other one is open.
	merged bool
	// runs, suites and workflowRuns are its CI as GitHub holds it.
	runs, suites, workflowRuns []map[string]any
	// statuses are its status list as GitHub holds it, newest first.
	statuses []map[string]any
	// record publishes what the record holds of it before the first run.
	record func(lane *bootReadsLane)
}

// bootReadsBackfillHeads are B1 to B7, each with one GitHub Actions suite counted from base, B2's of
// two runs and B6's run for the merge_group event:
//
//   - B1, open: no row; GitHub's status list holds no status.
//   - B2, open: one run of its completed suite missing; GitHub's list holds a status, with a creator,
//     of a context the record lacks.
//   - B3, open: whole but for ci/b3, which reads as an incomplete read after the step's first lane
//     gap; GitHub's list's newest status of ci/b3 is the record's, by the same creator.
//   - B4, open: whole, with no status.
//   - B5, merged 31 days before: no row.
//   - B6, the merge-group head: whole but for ci/b6, incomplete after the first gap; GitHub's list
//     holds a newer status of it, which no run may read.
//   - B7, open: no row until the first run has ended; the step then publishes its whole record and
//     ci/b7, and its second gap makes ci/b7 an incomplete read; GitHub's list holds the newer status.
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
	creator := bootReadsCreator("legion-ci[bot]", 4242)
	heads := make([]bootReadsBackfillHead, 7)
	for i := range heads {
		n := int64(81 + i)
		head := bootReadsBackfillHead{name: fmt.Sprintf("B%d", i+1), sha: strings.Repeat(fmt.Sprintf("c%d", i+1), 20), number: 201 + i, merged: i == 4}
		names := []string{"build"}
		if i == 1 {
			names = append(names, "lint")
		}
		head.runs, head.suites, head.workflowRuns = ci(head.sha, head.number, n, names...)
		if i == 5 {
			run, suite, workflowRun := bootReadsMergeGroup(head.sha, n, base)
			head.number, head.runs, head.suites, head.workflowRuns = 0, []map[string]any{run}, []map[string]any{suite}, []map[string]any{workflowRun}
		}
		head.record = func(*bootReadsLane) {}
		heads[i] = head
	}
	whole := func(head bootReadsBackfillHead, runs []map[string]any, statuses ...map[string]any) func(lane *bootReadsLane) {
		return func(lane *bootReadsLane) {
			lane.publishWhole(runs, head.suites[0], head.workflowRuns[0])
			for _, status := range statuses {
				lane.status(status)
			}
		}
	}
	b2, b3, b4, b6 := heads[1], heads[2], heads[3], heads[5]
	heads[1].record = whole(b2, b2.runs[:1])
	heads[1].statuses = []map[string]any{bootReadsListedStatus(82501, "ci/b2", "success", base, creator)}
	heads[2].record = whole(b3, b3.runs, bootReadsStatusBody(b3.sha, "ci/b3", "success", 83501, base, bootReadsTrustedSender()))
	heads[2].statuses = []map[string]any{bootReadsListedStatus(83501, "ci/b3", "success", base, creator)}
	heads[3].record = whole(b4, b4.runs)
	heads[5].record = whole(b6, b6.runs, bootReadsStatusBody(b6.sha, "ci/b6", "success", 86501, base, bootReadsTrustedSender()))
	heads[5].statuses = []map[string]any{bootReadsListedStatus(86502, "ci/b6", "failure", base.Add(2*time.Minute), creator),
		bootReadsListedStatus(86501, "ci/b6", "success", base, creator)}
	heads[6].statuses = []map[string]any{bootReadsListedStatus(87502, "ci/b7", "failure", base.Add(2*time.Minute), creator),
		bootReadsListedStatus(87501, "ci/b7", "success", base, creator)}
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

// bootReadsBackfillStep runs the backfill's step: B1 to B7 on a database, a hub and a fake of their
// own, the production build serving with its CI intake on, and `envoy-dispatch ci-backfill` run as
// an operator runs it: first with --statuses-only, as the gap's alert says, then, after a second
// lane gap at B7, in full.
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
	b1, b2, b3, b4, b5, b6, b7 := heads[0], heads[1], heads[2], heads[3], heads[4], heads[5], heads[6]
	github := newBootReadsBackfillGitHub(t, heads)
	for _, head := range heads {
		if head.number == 0 {
			continue
		}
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

	lastSeq := func() uint64 {
		info, err := js.StreamInfo(bus.Stream)
		if err != nil {
			t.Fatalf("read %s: %v", bus.Stream, err)
		}
		return info.State.LastSeq
	}
	gap := func(label string) {
		info, err := js.StreamInfo(bus.Stream)
		if err != nil {
			t.Fatalf("read %s: %v", bus.Stream, err)
		}
		gapTo := time.Now()
		if _, err := database.Pool.Exec(testwait.Context(t), `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at)
			values ($1, $2, $2, $3, $4, $4)`, info.Created.UnixMicro(), int64(info.State.LastSeq), gapTo.Add(-time.Minute), gapTo); err != nil {
			t.Fatalf("record the %s lane gap: %v", label, err)
		}
	}
	record := func(head bootReadsBackfillHead) cievents.Head {
		read, err := cievents.Read(context.Background(), database.Pool, bootReadsRepo, head.sha)
		if err != nil {
			t.Fatalf("read the record of %s: %v", head.name, err)
		}
		return read
	}
	incomplete := func(head bootReadsBackfillHead, context string) bool {
		return slices.ContainsFunc(record(head).Missing, func(gap cievents.Gap) bool {
			return gap.Name == context && gap.Reason == cievents.GapStatusBeforeLaneGap
		})
	}
	statusOf := func(head bootReadsBackfillHead, context string) cievidence.Status {
		for _, served := range record(head).Statuses {
			if served.Context == context {
				return served
			}
		}
		return cievidence.Status{}
	}
	snapshot := func() map[string]map[string]bootReadsRow {
		rows := map[string]map[string]bootReadsRow{}
		for _, head := range heads {
			rows[head.name] = bootReadsRows(t, database.Pool, head.sha)
		}
		return rows
	}
	run := func(args ...string) (string, []githubtest.Request, uint64) {
		t.Helper()
		from, seen := lastSeq(), len(github.counter.Requests())
		home := t.TempDir()
		cmd := exec.CommandContext(testwait.Context(t), binary, append(append([]string{"ci-backfill"}, args...), "--steady-hour", bootReadsOwner+"=5400")...)
		cmd.Dir = home
		cmd.Env = []string{"HOME=" + home, "XDG_CONFIG_HOME=" + home, "DATABASE_URL=" + databaseURL, "NATS_URLS=" + natsURL}
		for name, value := range app {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
		output, err := cmd.CombinedOutput()
		if cmd.ProcessState == nil {
			t.Fatalf("run envoy-dispatch ci-backfill %s: %v", strings.Join(args, " "), err)
		}
		t.Logf("envoy-dispatch ci-backfill %s --steady-hour %s=5400 exited %d:\n%s", strings.Join(args, " "), bootReadsOwner, cmd.ProcessState.ExitCode(), output)
		if cmd.ProcessState.ExitCode() != 0 {
			t.Fatalf("envoy-dispatch ci-backfill %s exited %d: %v", strings.Join(args, " "), cmd.ProcessState.ExitCode(), err)
		}
		lane.awaitApplied(lastSeq())
		return string(output), github.counter.Requests()[seen:], from
	}

	for _, head := range heads {
		head.record(lane)
	}
	lane.awaitApplied(lane.last)
	gap("first")
	switch {
	case record(b1).Known || record(b5).Known || record(b7).Known:
		t.Fatalf("B1, B5 or B7 holds a row before the first run: %+v, %+v, %+v", record(b1), record(b5), record(b7))
	case !slices.ContainsFunc(record(b2).Missing, func(gap cievents.Gap) bool { return gap.SuiteID == 82101 && gap.Reason == cievents.GapSuiteShort }):
		t.Fatalf("B2's gaps before the first run are %+v, want its suite short", record(b2).Missing)
	case len(record(b3).Missing) != 1 || !incomplete(b3, "ci/b3"):
		t.Fatalf("B3's gaps before the first run are %+v, want ci/b3 read as incomplete after the lane gap alone", record(b3).Missing)
	case !record(b4).Known || !record(b4).Whole():
		t.Fatalf("B4 before the first run is known %t with gaps %+v, want whole", record(b4).Known, record(b4).Missing)
	case len(record(b6).Missing) != 1 || !incomplete(b6, "ci/b6"):
		t.Fatalf("B6's gaps before the first run are %+v, want ci/b6 read as incomplete after the lane gap alone", record(b6).Missing)
	}

	beforeStatuses := snapshot()
	statusesOutput, statusesRequests, statusesFrom := run("--statuses-only")
	t.Run("--statuses-only reads B2's and B3's status lists and nothing else", func(t *testing.T) {
		read := map[string][]string{}
		for _, r := range statusesRequests {
			if bootReadsCredentialRead(r) || r.Path == "/rate_limit" {
				continue
			}
			if r.Kind == githubtest.CheckRuns || r.Kind == githubtest.CheckSuites || r.Kind == githubtest.WorkflowRuns {
				t.Errorf("--statuses-only took %s (%s)", bootReadsTarget(r), r.Kind)
			}
			for _, head := range heads {
				if slices.Contains(bootReadsValues(r), head.sha) {
					read[head.name] = append(read[head.name], bootReadsTarget(r))
				}
			}
		}
		t.Logf("--statuses-only read %v", read)
		for _, head := range []bootReadsBackfillHead{b2, b3} {
			if !slices.ContainsFunc(read[head.name], func(target string) bool {
				return strings.HasPrefix(target, "GET "+bootReadsRepoPath+"/commits/"+head.sha+"/statuses")
			}) {
				t.Errorf("--statuses-only read no status list of %s", head.name)
			}
		}
		for _, head := range []bootReadsBackfillHead{b1, b4, b5, b6, b7} {
			if len(read[head.name]) > 0 {
				t.Errorf("--statuses-only read %s: %v", head.name, read[head.name])
			}
		}
	})
	t.Run("after --statuses-only B2's listed status has a row and B3's context reads as the status the record held, with the list's creator", func(t *testing.T) {
		if status := statusOf(b2, "ci/b2"); status.ID != 82501 || status.CreatorLogin != "legion-ci[bot]" || status.CreatorID != 4242 {
			t.Errorf("B2 holds ci/b2 as %+v, want the listed success 82501 of legion-ci[bot] (4242)", status)
		}
		status := statusOf(b3, "ci/b3")
		if incomplete(b3, "ci/b3") || status.ID != 83501 || status.State != "success" || !status.CreatedAt.Equal(base) ||
			status.CreatorLogin != "legion-ci[bot]" || status.CreatorID != 4242 {
			t.Errorf("B3 holds ci/b3 as %+v with gaps %+v, want the success 83501 of legion-ci[bot] (4242) and no incomplete read", status, record(b3).Missing)
		}
	})
	bootReadsBackfillRows(t, "--statuses-only", lane, database.Pool, heads, statusesFrom, beforeStatuses,
		map[string][]string{"B2": {"status ci/b2"}}, map[string]bool{"B2": true, "B3": true})
	bootReadsBackfillLine(t, "--statuses-only", statusesOutput, statusesRequests, 2)

	lane.publishWhole(b7.runs, b7.suites[0], b7.workflowRuns[0])
	lane.awaitApplied(lane.status(bootReadsStatusBody(b7.sha, "ci/b7", "success", 87501, base, bootReadsTrustedSender())))
	if !record(b7).Whole() {
		t.Fatalf("B7 before the second gap has gaps %+v, want whole", record(b7).Missing)
	}
	gap("second")
	if !incomplete(b7, "ci/b7") || !incomplete(b3, "ci/b3") {
		t.Fatalf("after the second gap B7's gaps are %+v and B3's %+v, want ci/b7 and ci/b3 incomplete reads", record(b7).Missing, record(b3).Missing)
	}

	beforeFull := snapshot()
	fullOutput, fullRequests, fullFrom := run()
	t.Run("the full run reads B1, B2, B3 and B7 and nothing of B4, B5 or B6", func(t *testing.T) {
		read := map[string][]string{}
		for _, r := range fullRequests {
			for _, head := range heads {
				if slices.Contains(bootReadsValues(r), head.sha) {
					read[head.name] = append(read[head.name], bootReadsTarget(r))
				}
			}
		}
		for _, head := range []bootReadsBackfillHead{b1, b2, b3, b7} {
			t.Logf("%s (%s): %s", head.name, head.sha, strings.Join(read[head.name], "; "))
			if len(read[head.name]) == 0 {
				t.Errorf("the full run read nothing of %s", head.name)
			}
		}
		for _, head := range []bootReadsBackfillHead{b4, b5, b6} {
			if len(read[head.name]) > 0 {
				t.Errorf("the full run read %s: %v", head.name, read[head.name])
			}
		}
	})
	t.Run("after the full run B7's context reads as the newer status GitHub's list holds", func(t *testing.T) {
		status := statusOf(b7, "ci/b7")
		if incomplete(b7, "ci/b7") || status.ID != 87502 || status.State != "failure" || !status.CreatedAt.Equal(base.Add(2*time.Minute)) ||
			status.CreatorLogin != "legion-ci[bot]" || status.CreatorID != 4242 {
			t.Errorf("B7 holds ci/b7 as %+v with gaps %+v, want the failure 87502 of legion-ci[bot] (4242) and no incomplete read", status, record(b7).Missing)
		}
	})
	bootReadsBackfillRows(t, "the full run", lane, database.Pool, heads, fullFrom, beforeFull,
		map[string][]string{"B1": {"check_run 81001", "check_suite 81101", "workflow_run 81201/1"}, "B2": {"check_run 82002"}, "B7": {"status ci/b7"}},
		map[string]bool{"B1": true, "B2": true, "B3": true, "B7": true})
	bootReadsBackfillLine(t, "the full run", fullOutput, fullRequests, 4)

	t.Run("after both runs B6's context still reads as an incomplete read, and neither run read B4, B5 or B6", func(t *testing.T) {
		if !incomplete(b6, "ci/b6") {
			t.Errorf("B6's gaps after both runs are %+v, want ci/b6 an incomplete read", record(b6).Missing)
		}
		for _, r := range append(slices.Clone(statusesRequests), fullRequests...) {
			if values := bootReadsValues(r); slices.Contains(values, b4.sha) || slices.Contains(values, b5.sha) || slices.Contains(values, b6.sha) {
				t.Errorf("the fake took %s from %s", bootReadsTarget(r), r.UserAgent)
			}
		}
	})
	t.Run("the fake takes no check-run, suite, workflow-run or status request without the backfill's User-Agent", func(t *testing.T) {
		for _, r := range github.counter.Requests() {
			if (bootReadsCIKind(r.Kind) || r.Kind == githubtest.WorkflowRuns) && r.UserAgent != ciBackfillUserAgent {
				t.Errorf("the fake took %s (%s) from %q", bootReadsTarget(r), r.Kind, r.UserAgent)
			}
		}
	})
}

// bootReadsBackfillRows checks the rows one backfill run, label, wrote: each row of heads new since
// before, or holding another message's state, carries the id of one of the run's own lane messages
// (backfill:<kind>:…, published after stream sequence from) and that message's boundary pair; the
// run writes only the heads writable names; and it writes each object required names.
func bootReadsBackfillRows(t *testing.T, label string, lane *bootReadsLane, pool *store.Pool, heads []bootReadsBackfillHead, from uint64,
	before map[string]map[string]bootReadsRow, required map[string][]string, writable map[string]bool) {
	t.Helper()
	t.Run(label+"'s rows each carry one of its own lane messages", func(t *testing.T) {
		own := map[string]contracts.CIRepair{}
		for _, repair := range lane.repairs(from) {
			if repair.read.Reason == contracts.RepairColdStart && strings.HasPrefix(repair.id, "backfill:") {
				own[repair.id] = repair.read
			}
		}
		for _, head := range heads {
			wrote := map[string]bool{}
			for object, row := range bootReadsRows(t, pool, head.sha) {
				if held, found := before[head.name][object]; found && held.delivery == row.delivery {
					continue
				}
				wrote[object] = true
				read, ours := own[row.delivery]
				t.Logf("%s wrote %s's %s, carrying %s at (%d, %d)", label, head.name, object, row.delivery, row.epoch, row.seq)
				switch {
				case !writable[head.name]:
					t.Errorf("%s wrote %s's %s, a head it must not write", label, head.name, object)
				case !ours || int64(read.Boundary) != row.seq || read.BoundaryEpoch != row.epoch:
					t.Errorf("%s's row %s of %s carries %s at (%d, %d), want the id of one of its %d lane messages and that message's boundary",
						label, object, head.name, row.delivery, row.epoch, row.seq, len(own))
				}
			}
			for _, object := range required[head.name] {
				if !wrote[object] {
					t.Errorf("%s wrote no %s of %s", label, object, head.name)
				}
			}
		}
	})
}

// bootReadsBackfillLine checks one backfill run's last line, label: it counts the calls the fake
// took from the backfill's User-Agent in requests, read heads read, none whole before read, and the
// allowance of --steady-hour cybermonklabs=5400.
func bootReadsBackfillLine(t *testing.T, label, output string, requests []githubtest.Request, read int) {
	t.Helper()
	t.Run(label+"'s last line counts its calls, its heads and its allowance", func(t *testing.T) {
		last := lastLine(t, output)
		calls := 0
		for _, r := range requests {
			if r.UserAgent == ciBackfillUserAgent && r.Path != "/rate_limit" {
				calls++
			}
		}
		allowance := fmt.Sprintf("%s: reading 5400, limit %d, allowance 600", bootReadsOwner, bootReadsBackfillLimit)
		if last.calls != calls || last.read != read || last.wholeBefore != 0 || !strings.Contains(last.installations, allowance) {
			t.Errorf("%s's last line reads %+v, want %d calls, %d heads read, 0 whole before read and %q", label, last, calls, read, allowance)
		}
	})
}
