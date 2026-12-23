//go:build e2e

package main

// The backfill step of TestTheServerAtBootReadsNoCIOfTwoHeadsNoEventReached, and what both of its
// steps share: the lane they publish GitHub's deliveries on, the answers both fakes give GitHub's
// App calls, the waits on the server and its record, and the main step's conflict worker.

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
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

// bootReadsBackfillOtherApp is the App of B13's one check suite, which is not GitHub Actions.
const bootReadsBackfillOtherApp = 9101

// bootReadsBackfillTimes are the backfill step's GitHub times, set as the step goes: before is an
// hour before the step, ahead of its intake's first position; preActivation falls after the intake
// stored its first position and more than a second before the lane's first activation; activation
// is that activation's stored time; window falls between 5 minutes 30 seconds and 5 minutes 40
// seconds after it, so window and the 20 seconds after it lie between 5:30 and 6:00; early falls
// between 4 and 5 minutes after it.
type bootReadsBackfillTimes struct {
	before, preActivation, activation, window, early time.Time
}

// bootReadsBackfillHead is one head of the backfill step and what GitHub holds of it.
type bootReadsBackfillHead struct {
	// name is what the step calls it, B1 to B13.
	name string
	// sha is its commit (bootReadsBackfillSHA).
	sha string
	// number is its pull request's, 0 for B6, the merge-group head no pull request names.
	number int
	// merged says its pull request merged 31 days before; every other one is open.
	merged bool
	// runs, suites and workflowRuns are its CI as GitHub holds it.
	runs, suites, workflowRuns []map[string]any
	// statusPages are its status list as GitHub holds it, newest first, one entry for each page
	// GitHub answers; a page past the last answers no status.
	statusPages [][]map[string]any
	// record publishes what the record holds of it before the first run.
	record func(lane *bootReadsLane)
}

// bootReadsBackfillSHA is the commit of the backfill step's head i, B<i+1>.
func bootReadsBackfillSHA(i int) string {
	return strings.Repeat(fmt.Sprintf("%02x", 0xc1+i), 20)
}

// bootReadsBackfillApp is the App of B13's suite.
func bootReadsBackfillApp() map[string]any {
	return map[string]any{"id": bootReadsBackfillOtherApp, "slug": "external-ci", "name": "External CI"}
}

// bootReadsFillStatuses are n pending statuses of context, ids from id on, made a second apart
// going back from before createdAt: the older statuses a long status list holds.
func bootReadsFillStatuses(id int64, context string, createdAt time.Time, n int) []map[string]any {
	out := make([]map[string]any, n)
	for i := range out {
		out[i] = bootReadsListedStatus(id+int64(i), context, "pending", createdAt.Add(-time.Duration(i+1)*time.Second), nil)
	}
	return out
}

// bootReadsBackfillHeads are B1 to B13 at the step's times at, each GitHub Actions suite of one
// workflow run, with a status list of backfillPerPage statuses to a full page:
//
//   - B1, open, pushed after the activation: no row; GitHub's status list holds no status.
//   - B2, open, pushed after the activation: one run of its completed suite missing; GitHub's list
//     holds a status of a context the record lacks.
//   - B3, open, pushed after the activation: whole but for ci/b3, which reads as an incomplete read
//     after the step's first lane gap; GitHub's list's newest status of ci/b3 is the record's.
//   - B4, open, pushed after the activation: whole, with no status.
//   - B5, merged 31 days before: no row.
//   - B6, the merge-group head: ci/b6 an incomplete read after the first gap, GitHub's list holding
//     a newer status of it, which no run may read; ci/b6-early, whose only stored status GitHub made
//     before the activation and the intake applied after it; ci/b6-late, made in window, which the
//     step applies after its second lane gap and before its second activation.
//   - B7, open, pushed after the activation: no row until the first run has ended; the step then
//     publishes its whole record and ci/b7, and its second gap makes ci/b7 an incomplete read;
//     GitHub's list holds the newer status.
//   - B8, open at the activation: the record holds an older success of ci/b8, made before the
//     activation, from a delivery the intake applied after it; GitHub's list holds ci/b8's newer
//     failure, made before the activation, on its first, full page and a failure of ci/b8-more, which
//     the record lacks, on its second.
//   - B9, as B8, with a status list of 11 full pages.
//   - B10, open, pushed after the intake's first position and before the activation: the record holds
//     an older success of ci/b10 the intake applied after the activation; GitHub's list's newest is a
//     newer failure, both made before the activation.
//   - B11, as B10 but pushed before the first position, whose pull request first reaches Dispatch
//     after the activation.
//   - B12, open, pushed after the activation, whole on GitHub and in the record, every fact made
//     early, between 4 and 5 minutes after the activation.
//   - B13, open, pushed before the activation: one completed suite of another App, made before the
//     activation, and its one check run, which the App started in window, whole on GitHub and in
//     the record.
func bootReadsBackfillHeads(at bootReadsBackfillTimes) []bootReadsBackfillHead {
	ci := func(head string, number int, n int64, from time.Time, names ...string) (runs, suites, workflowRuns []map[string]any) {
		suite, workflowRun := n*1000+101, n*1000+201
		for i, name := range names {
			runs = append(runs, bootReadsRunObject(head, n*1000+1+int64(i), suite, workflowRun, name, from, from.Add(10*time.Second), "success"))
		}
		suites = []map[string]any{bootReadsSuiteObject(head, number, suite, len(names), "success", from, from.Add(15*time.Second))}
		workflowRuns = []map[string]any{bootReadsWorkflowRunObject(head, workflowRun, suite, 1, "success", from, from.Add(15*time.Second))}
		return runs, suites, workflowRuns
	}
	whole := func(runs []map[string]any, suite, workflowRun map[string]any, statuses ...map[string]any) func(*bootReadsLane) {
		return func(lane *bootReadsLane) {
			lane.publishWhole(runs, suite, workflowRun)
			for _, status := range statuses {
				lane.status(status)
			}
		}
	}
	statusAlone := func(status map[string]any) func(*bootReadsLane) {
		return func(lane *bootReadsLane) { lane.status(status) }
	}
	listed := func(id int64, context, state string, createdAt time.Time) map[string]any {
		return bootReadsListedStatus(id, context, state, createdAt, nil)
	}
	trusted := bootReadsTrustedSender()
	heads := make([]bootReadsBackfillHead, 13)
	for i := range heads {
		heads[i] = bootReadsBackfillHead{name: fmt.Sprintf("B%d", i+1), sha: bootReadsBackfillSHA(i), number: 201 + i, merged: i == 4,
			record: func(*bootReadsLane) {}}
	}
	for _, i := range []int{0, 1, 2, 3, 6} {
		names := []string{"build"}
		if i == 1 {
			names = append(names, "lint")
		}
		heads[i].runs, heads[i].suites, heads[i].workflowRuns = ci(heads[i].sha, heads[i].number, int64(81+i), at.window, names...)
	}
	heads[4].runs, heads[4].suites, heads[4].workflowRuns = ci(heads[4].sha, heads[4].number, 85, at.before, "build")

	b2, b3, b4 := &heads[1], &heads[2], &heads[3]
	b2.record = whole(b2.runs[:1], b2.suites[0], b2.workflowRuns[0])
	b2.statusPages = [][]map[string]any{{listed(82501, "ci/b2", "success", at.window)}}
	b3.record = whole(b3.runs, b3.suites[0], b3.workflowRuns[0], bootReadsStatusBody(b3.sha, "ci/b3", "success", 83501, at.window, trusted))
	b3.statusPages = [][]map[string]any{{listed(83501, "ci/b3", "success", at.window)}}
	b4.record = whole(b4.runs, b4.suites[0], b4.workflowRuns[0])

	b6 := &heads[5]
	run, suite, workflowRun := bootReadsMergeGroup(b6.sha, 86, at.window)
	b6.number, b6.runs, b6.suites, b6.workflowRuns = 0, []map[string]any{run}, []map[string]any{suite}, []map[string]any{workflowRun}
	b6.record = whole(b6.runs, suite, workflowRun, bootReadsStatusBody(b6.sha, "ci/b6", "success", 86501, at.window, trusted))
	b6.statusPages = [][]map[string]any{{listed(86502, "ci/b6", "failure", at.window.Add(20*time.Second)), listed(86501, "ci/b6", "success", at.window)}}

	heads[6].statusPages = [][]map[string]any{{listed(87502, "ci/b7", "failure", at.window.Add(20*time.Second)), listed(87501, "ci/b7", "success", at.window)}}

	b8, b9 := &heads[7], &heads[8]
	b8.record = statusAlone(bootReadsStatusBody(b8.sha, "ci/b8", "success", 88501, at.before, trusted))
	b8.statusPages = [][]map[string]any{
		append([]map[string]any{listed(88502, "ci/b8", "failure", at.before.Add(time.Minute)), listed(88501, "ci/b8", "success", at.before)},
			bootReadsFillStatuses(88600, "ci/b8", at.before, backfillPerPage-2)...),
		{listed(88503, "ci/b8-more", "failure", at.before.Add(30*time.Second))},
	}
	b9.record = statusAlone(bootReadsStatusBody(b9.sha, "ci/b9", "success", 89501, at.before, trusted))
	b9.statusPages = [][]map[string]any{
		append([]map[string]any{listed(89502, "ci/b9", "failure", at.before.Add(time.Minute)), listed(89501, "ci/b9", "success", at.before)},
			bootReadsFillStatuses(89600, "ci/b9", at.before, backfillPerPage-2)...),
		append([]map[string]any{listed(89503, "ci/b9-more", "failure", at.before.Add(30*time.Second))},
			bootReadsFillStatuses(89700, "ci/b9-more", at.before, backfillPerPage-1)...),
	}
	for page := 3; page <= 11; page++ {
		b9.statusPages = append(b9.statusPages, bootReadsFillStatuses(int64(900000+page*1000), "ci/b9", at.before.Add(-time.Duration(page)*time.Hour), backfillPerPage))
	}

	b10, b11 := &heads[9], &heads[10]
	b10.record = statusAlone(bootReadsStatusBody(b10.sha, "ci/b10", "success", 90501, at.preActivation, trusted))
	b10.statusPages = [][]map[string]any{{listed(90502, "ci/b10", "failure", at.preActivation.Add(time.Second)), listed(90501, "ci/b10", "success", at.preActivation)}}
	b11.record = statusAlone(bootReadsStatusBody(b11.sha, "ci/b11", "success", 91501, at.before, trusted))
	b11.statusPages = [][]map[string]any{{listed(91502, "ci/b11", "failure", at.before.Add(time.Minute)), listed(91501, "ci/b11", "success", at.before)}}

	b12 := &heads[11]
	b12.runs, b12.suites, b12.workflowRuns = ci(b12.sha, b12.number, 92, at.early, "build")
	b12.record = whole(b12.runs, b12.suites[0], b12.workflowRuns[0])

	b13 := &heads[12]
	external := bootReadsRunObject(b13.sha, 93001, 93101, 0, "external", at.window, at.window.Add(10*time.Second), "success")
	external["app"] = bootReadsBackfillApp()
	externalSuite := bootReadsSuiteObject(b13.sha, b13.number, 93101, 1, "success", at.preActivation, at.window.Add(15*time.Second))
	externalSuite["app"] = bootReadsBackfillApp()
	b13.runs, b13.suites = []map[string]any{external}, []map[string]any{externalSuite}
	b13.record = func(lane *bootReadsLane) {
		lane.checkRun("completed", external)
		lane.checkSuite(externalSuite)
	}
	return heads
}

// bootReadsBackfillGitHub is the backfill step's GitHub: the App's installation and token, the rate
// reading's and the redelivery sweep's reads, GET /rate_limit, and each head's CI and status list,
// with the rate headers on every answer. It keeps each request with its User-Agent. The step sets
// its heads once the lane's activation fixes their times (set).
type bootReadsBackfillGitHub struct {
	// t is the step's test.
	t *testing.T
	// counter is the fake's server.
	counter *githubtest.Counter
	// mu guards heads.
	mu sync.Mutex
	// heads are what GitHub holds of each head, by commit.
	heads map[string]bootReadsBackfillHead
}

func newBootReadsBackfillGitHub(t *testing.T) *bootReadsBackfillGitHub {
	g := &bootReadsBackfillGitHub{t: t, heads: map[string]bootReadsBackfillHead{}}
	g.counter = githubtest.NewCounter(t, githubtest.Spec{Handle: g.serve})
	return g
}

// set makes heads what GitHub holds.
func (g *bootReadsBackfillGitHub) set(heads []bootReadsBackfillHead) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, head := range heads {
		g.heads[head.sha] = head
	}
}

// held is what GitHub holds of sha.
func (g *bootReadsBackfillGitHub) held(sha string) (bootReadsBackfillHead, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	head, found := g.heads[sha]
	return head, found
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

// head answers a read of a head's check runs, suites, workflow runs or status list: page 1 of a
// list of CI holds it all and each later page none; page n of a status list is the head's nth
// status page, and a page past the last holds none.
func (g *bootReadsBackfillGitHub) head(w http.ResponseWriter, r *http.Request) {
	repo, rest, ok := bootReadsSplitRepoPath(r.URL.Path)
	query := r.URL.Query()
	page := 1
	if named := query.Get("page"); named != "" {
		page, _ = strconv.Atoi(named)
	}
	list := func(member string, objects []map[string]any) {
		if objects == nil || page != 1 {
			objects = []map[string]any{}
		}
		bootReadsWrite(w, http.StatusOK, map[string]any{"total_count": len(objects), member: objects})
	}
	if !ok || repo != bootReadsRepo || r.Method != http.MethodGet {
		bootReadsNotFound(w)
		return
	}
	if rest == "/actions/runs" {
		head, _ := g.held(query.Get("head_sha"))
		list("workflow_runs", head.workflowRuns)
		return
	}
	sha, kind, found := strings.Cut(strings.TrimPrefix(rest, "/commits/"), "/")
	head, held := g.held(sha)
	switch {
	case !strings.HasPrefix(rest, "/commits/") || !found || !held:
		bootReadsNotFound(w)
	case kind == "check-runs":
		list("check_runs", head.runs)
	case kind == "check-suites":
		list("check_suites", head.suites)
	case kind == "statuses" && page >= 1 && page <= len(head.statusPages):
		// GitHub names the next and last pages in its Link header, on the API's own origin, and a
		// client walks them by it: the last page names no next.
		link := func(n int) string {
			return fmt.Sprintf("<http://%s%s?page=%d&per_page=%d>", r.Host, r.URL.Path, n, backfillPerPage)
		}
		if page < len(head.statusPages) {
			w.Header().Set("Link", link(page+1)+`; rel="next", `+link(len(head.statusPages))+`; rel="last"`)
		}
		bootReadsWrite(w, http.StatusOK, head.statusPages[page-1])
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

// bootReadsBackfillStep runs the backfill's step: B1 to B13 on a database, a hub and a fake of their
// own, the production build serving with its CI intake on, and `envoy-dispatch ci-backfill` run as
// an operator runs it. Before the intake stores its first position, B5's pull request has merged and
// B6, B8, B9 and B11 are pushed; B10 and B13 are pushed after that position and before the lane's
// activation, which the step records as the cutover does; B1 to B4, B7 and B12 are pushed after
// the activation, and B11's pull request first reaches Dispatch after it. The step runs the
// backfill first with --statuses-only, as the gap's alert tells an operator to, then, after a
// second lane gap at B7, in full; then it records a second activation, as a roll forward after a
// listener rollback (a suspension, then an activation), and runs the backfill in full a third time.
// Each run starts more than ciBackfillWait after the latest activation's stored time.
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
	at := bootReadsBackfillTimes{before: time.Now().UTC().Add(-time.Hour).Truncate(time.Second)}
	github := newBootReadsBackfillGitHub(t)
	seed := func(i int) {
		t.Helper()
		state, mergedAt := "open", any(nil)
		if i == 4 {
			state, mergedAt = "merged", time.Now().Add(-31*24*time.Hour)
		}
		if _, err := database.Pool.Exec(testwait.Context(t), `insert into pull_request_heads (repo, number, head_sha, state, event_at, merged_at,
			checked_at, attribution_rule) values ($1, $2, $3, $4, coalesce($5, now()), $5, now(), $6)`,
			bootReadsRepo, 201+i, bootReadsBackfillSHA(i), state, mergedAt, delivery.AttributionRuleVersion); err != nil {
			t.Fatalf("seed B%d's pull request: %v", i+1, err)
		}
	}
	seed(4)
	seed(7)
	seed(8)
	_, pemText := githubtest.Key(t)
	app := map[string]string{"DISPATCH_APP_CLIENT_ID": "Iv1.boot-reads-backfill", "DISPATCH_APP_PEM_B64": pemText, "DISPATCH_GITHUB_API_BASE": github.counter.URL()}
	binary := cmdtest.Build(t, "envoy-dispatch")
	process := startDispatchProcessWith(t, databaseURL, dispatchOptions{NATSURL: natsURL, Env: app, Binary: binary})
	logOutputOnFailure(t, "envoy-dispatch, the production build of the backfill step", process)
	process.waitHealthy(t)
	bootReadsAwaitBound(t, js, database.Pool)
	at.preActivation = time.Now().UTC().Truncate(time.Second).Add(2 * time.Second)
	seed(9)
	seed(12)
	testwait.Until(t, "the pre-activation facts to be in the past", func() (time.Time, bool) {
		now := time.Now()
		return now, !now.Before(at.preActivation.Add(2 * time.Second))
	})
	at.activation = bootReadsLaneControl(t, binary, database.Pool, databaseURL, natsURL, contracts.LaneActivate, 1, "boot-reads-backfill-1")
	if !at.activation.After(at.preActivation.Add(time.Second)) {
		t.Fatalf("the activation is stored at %s, not after B10's and B13's facts of %s", at.activation, at.preActivation)
	}
	at.window = at.activation.Add(5*time.Minute + 31*time.Second).Truncate(time.Second).Add(time.Second)
	at.early = at.activation.Add(4*time.Minute + 30*time.Second).Truncate(time.Second)
	heads := bootReadsBackfillHeads(at)
	github.set(heads)
	b := func(n int) bootReadsBackfillHead { return heads[n-1] }
	for _, i := range []int{0, 1, 2, 3, 6, 11, 10} {
		seed(i)
	}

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
	incompleteBy := func(head bootReadsBackfillHead, context, reason string) bool {
		return slices.ContainsFunc(record(head).Missing, func(gap cievents.Gap) bool { return gap.Name == context && gap.Reason == reason })
	}
	logGaps := func(when string, heads ...bootReadsBackfillHead) {
		for _, head := range heads {
			read := record(head)
			t.Logf("%s, %s: known %t, whole %t, gaps %+v", when, head.name, read.Known, read.Whole(), read.Missing)
		}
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
	readsOf := func(requests []githubtest.Request) map[string][]string {
		read := map[string][]string{}
		for _, r := range requests {
			for _, head := range heads {
				if slices.Contains(bootReadsValues(r), head.sha) {
					read[head.name] = append(read[head.name], bootReadsTarget(r))
				}
			}
		}
		return read
	}
	statusPagesRead := func(requests []githubtest.Request, head bootReadsBackfillHead) []int {
		var pages []int
		for _, r := range requests {
			if r.Path != bootReadsRepoPath+"/commits/"+head.sha+"/statuses" {
				continue
			}
			query, _ := url.ParseQuery(r.Query)
			page := 1
			if named := query.Get("page"); named != "" {
				page, _ = strconv.Atoi(named)
			}
			pages = append(pages, page)
		}
		slices.Sort(pages)
		return slices.Compact(pages)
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
	waitPast := func(activation time.Time) {
		start := activation.Add(ciBackfillWait + 15*time.Second)
		t.Logf("waiting until %s, more than %s after the latest activation's stored time %s, to start the next run", start.Format(time.RFC3339), ciBackfillWait, activation.Format(time.RFC3339Nano))
		testwait.Until(t, "the activation to be old enough for backfill", func() (time.Time, bool) {
			now := time.Now()
			return now, !now.Before(start)
		})
	}
	open := func(names ...string) map[string]bool {
		allowed := map[string]bool{}
		for _, name := range names {
			allowed[name] = true
		}
		return allowed
	}

	for _, head := range heads {
		head.record(lane)
	}
	lane.awaitApplied(lane.last)
	gap("first")
	lane.awaitApplied(lane.status(bootReadsStatusBody(b(6).sha, "ci/b6-early", "success", 86511, at.before, bootReadsTrustedSender())))
	logGaps("before either run", heads...)
	switch {
	case record(b(1)).Known || record(b(5)).Known || record(b(7)).Known:
		t.Fatalf("B1, B5 or B7 holds a row before the first run: %+v, %+v, %+v", record(b(1)), record(b(5)), record(b(7)))
	case !slices.ContainsFunc(record(b(2)).Missing, func(gap cievents.Gap) bool { return gap.SuiteID == 82101 && gap.Reason == cievents.GapSuiteShort }):
		t.Fatalf("B2's gaps before the first run are %+v, want its suite short", record(b(2)).Missing)
	case len(record(b(3)).Missing) != 1 || !incompleteBy(b(3), "ci/b3", cievents.GapStatusBeforeLaneGap):
		t.Fatalf("B3's gaps before the first run are %+v, want ci/b3 read as incomplete after the lane gap alone", record(b(3)).Missing)
	case !record(b(4)).Known || !record(b(4)).Whole():
		t.Fatalf("B4 before the first run is known %t with gaps %+v, want whole", record(b(4)).Known, record(b(4)).Missing)
	case !incompleteBy(b(6), "ci/b6", cievents.GapStatusBeforeLaneGap):
		t.Fatalf("B6's gaps before the first run are %+v, want ci/b6 read as incomplete after the lane gap", record(b(6)).Missing)
	case !incompleteBy(b(6), "ci/b6-early", cievents.GapBeforeActivation):
		t.Fatalf("B6's gaps before the first run are %+v, want ci/b6-early read as incomplete by the rule for a status made before the activation (%s)",
			record(b(6)).Missing, cievents.GapBeforeActivation)
	}
	for _, n := range []int{8, 9, 10, 11, 12, 13} {
		if record(b(n)).Whole() {
			t.Fatalf("%s reads whole before either run, want not whole: %+v", b(n).name, record(b(n)))
		}
	}

	waitPast(at.activation)
	beforeStatuses := snapshot()
	statusesOutput, statusesRequests, statusesFrom := run("--statuses-only")
	statusesRead := readsOf(statusesRequests)
	t.Run("--statuses-only reads no check run, suite or workflow run, B2's and B3's status lists, and no status list of B4, B5 or B6", func(t *testing.T) {
		t.Logf("--statuses-only read %v", statusesRead)
		for _, r := range statusesRequests {
			if r.Kind == githubtest.CheckRuns || r.Kind == githubtest.CheckSuites || r.Kind == githubtest.WorkflowRuns {
				t.Errorf("--statuses-only took %s (%s)", bootReadsTarget(r), r.Kind)
			}
		}
		for _, head := range []bootReadsBackfillHead{b(2), b(3)} {
			if len(statusPagesRead(statusesRequests, head)) == 0 {
				t.Errorf("--statuses-only read no status list of %s", head.name)
			}
		}
		for _, head := range []bootReadsBackfillHead{b(4), b(5), b(6)} {
			if len(statusesRead[head.name]) > 0 {
				t.Errorf("--statuses-only read %s: %v", head.name, statusesRead[head.name])
			}
		}
	})
	t.Run("after --statuses-only B2's listed status has a row and B3's context reads as the status the record held", func(t *testing.T) {
		if status := statusOf(b(2), "ci/b2"); status.ID != 82501 || status.State != "success" || !status.CreatedAt.Equal(at.window) {
			t.Errorf("B2 holds ci/b2 as %+v, want the listed success 82501 made at %s", status, at.window)
		}
		status := statusOf(b(3), "ci/b3")
		if incompleteBy(b(3), "ci/b3", cievents.GapStatusBeforeLaneGap) || status.ID != 83501 || status.State != "success" || !status.CreatedAt.Equal(at.window) {
			t.Errorf("B3 holds ci/b3 as %+v with gaps %+v, want the success 83501 and no incomplete read", status, record(b(3)).Missing)
		}
	})
	t.Run("after --statuses-only B8 to B13 still read as not whole", func(t *testing.T) {
		for _, n := range []int{8, 9, 10, 11, 12, 13} {
			if read := record(b(n)); read.Whole() {
				t.Errorf("%s reads whole after --statuses-only, want not whole (the run read %v)", b(n).name, statusesRead[b(n).name])
			}
		}
	})
	bootReadsBackfillRows(t, "--statuses-only", lane, database.Pool, heads, statusesFrom, beforeStatuses,
		map[string][]string{"B2": {"status ci/b2"}}, open("B1", "B2", "B3", "B7", "B8", "B9", "B10", "B11", "B12", "B13"))
	bootReadsBackfillLine(t, "--statuses-only", statusesOutput, statusesRequests, len(statusesRead), -1)

	b7 := b(7)
	lane.publishWhole(b7.runs, b7.suites[0], b7.workflowRuns[0])
	lane.awaitApplied(lane.status(bootReadsStatusBody(b7.sha, "ci/b7", "success", 87501, at.window, bootReadsTrustedSender())))
	if !record(b7).Whole() {
		t.Fatalf("B7 before the second gap has gaps %+v, want whole", record(b7).Missing)
	}
	gap("second")
	if !incompleteBy(b7, "ci/b7", cievents.GapStatusBeforeLaneGap) || !incompleteBy(b(3), "ci/b3", cievents.GapStatusBeforeLaneGap) {
		t.Fatalf("after the second gap B7's gaps are %+v and B3's %+v, want ci/b7 and ci/b3 incomplete reads", record(b7).Missing, record(b(3)).Missing)
	}
	lane.awaitApplied(lane.status(bootReadsStatusBody(b(6).sha, "ci/b6-late", "success", 86521, at.window, bootReadsTrustedSender())))

	beforeFull := snapshot()
	fullOutput, fullRequests, fullFrom := run()
	fullRead := readsOf(fullRequests)
	t.Run("the full run reads B1, B2, B3 and B7 to B13 and nothing of B4, B5 or B6", func(t *testing.T) {
		for _, n := range []int{1, 2, 3, 7, 8, 9, 10, 11, 12, 13} {
			t.Logf("%s (%s): %s", b(n).name, b(n).sha, strings.Join(fullRead[b(n).name], "; "))
			if len(fullRead[b(n).name]) == 0 {
				t.Errorf("the full run read nothing of %s", b(n).name)
			}
		}
		for _, n := range []int{4, 5, 6} {
			if len(fullRead[b(n).name]) > 0 {
				t.Errorf("the full run read %s: %v", b(n).name, fullRead[b(n).name])
			}
		}
	})
	t.Run("the full run reads B8's status list to its end and B9's first ten pages, never its eleventh", func(t *testing.T) {
		if pages := statusPagesRead(fullRequests, b(8)); !slices.Equal(pages, []int{1, 2}) {
			t.Errorf("the full run read B8's status pages %v, want 1 and 2, its end", pages)
		}
		if pages := statusPagesRead(fullRequests, b(9)); !slices.Equal(pages, []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}) {
			t.Errorf("the full run read B9's status pages %v, want 1 to 10 and not 11", pages)
		}
	})
	t.Run("after the full run B7's context reads as the newer status GitHub's list holds", func(t *testing.T) {
		status := statusOf(b7, "ci/b7")
		if incompleteBy(b7, "ci/b7", cievents.GapStatusBeforeLaneGap) || status.ID != 87502 || status.State != "failure" || !status.CreatedAt.Equal(at.window.Add(20*time.Second)) {
			t.Errorf("B7 holds ci/b7 as %+v with gaps %+v, want the failure 87502 and no incomplete read", status, record(b7).Missing)
		}
	})
	t.Run("after the full run B8, B10, B11, B12 and B13 read whole, each listed context as the list's newest, and B9 still not whole", func(t *testing.T) {
		logGaps("after the full run", b(8), b(9), b(10), b(11), b(12), b(13))
		for _, n := range []int{8, 10, 11, 12, 13} {
			if read := record(b(n)); !read.Known || !read.Whole() {
				t.Errorf("%s after the full run is known %t with gaps %+v, want whole", b(n).name, read.Known, read.Missing)
			}
		}
		for _, want := range []struct {
			head    bootReadsBackfillHead
			context string
			id      int64
		}{{b(8), "ci/b8", 88502}, {b(8), "ci/b8-more", 88503}, {b(10), "ci/b10", 90502}, {b(11), "ci/b11", 91502}} {
			if status := statusOf(want.head, want.context); status.ID != want.id || status.State != "failure" {
				t.Errorf("%s holds %s as %+v, want the listed failure %d", want.head.name, want.context, status, want.id)
			}
		}
		if record(b(9)).Whole() {
			t.Errorf("B9 reads whole after a status-list read cut at 10 pages: %+v", record(b(9)))
		}
	})
	// B8's, B10's and B11's statuses are not required here: the --statuses-only run reads those
	// status lists too, and an unchanged status writes no new row.
	bootReadsBackfillRows(t, "the full run", lane, database.Pool, heads, fullFrom, beforeFull,
		map[string][]string{"B1": {"check_run 81001", "check_suite 81101", "workflow_run 81201/1"}, "B2": {"check_run 82002"}, "B7": {"status ci/b7"}},
		open("B1", "B2", "B3", "B7", "B8", "B9", "B10", "B11", "B12", "B13"))
	bootReadsBackfillLine(t, "the full run", fullOutput, fullRequests, 10, 1)

	t.Run("after both runs B6's first two contexts still read as incomplete reads, and neither run read B4, B5 or B6", func(t *testing.T) {
		if !incompleteBy(b(6), "ci/b6", cievents.GapStatusBeforeLaneGap) || !slices.ContainsFunc(record(b(6)).Missing, func(gap cievents.Gap) bool { return gap.Name == "ci/b6-early" }) {
			t.Errorf("B6's gaps after both runs are %+v, want ci/b6 and ci/b6-early incomplete reads", record(b(6)).Missing)
		}
		for _, r := range append(slices.Clone(statusesRequests), fullRequests...) {
			if values := bootReadsValues(r); slices.Contains(values, b(4).sha) || slices.Contains(values, b(5).sha) || slices.Contains(values, b(6).sha) {
				t.Errorf("the fake took %s from %s", bootReadsTarget(r), r.UserAgent)
			}
		}
	})

	bootReadsLaneControl(t, binary, database.Pool, databaseURL, natsURL, contracts.LaneSuspend, 2, "boot-reads-backfill-rollback")
	second := bootReadsLaneControl(t, binary, database.Pool, databaseURL, natsURL, contracts.LaneActivate, 3, "boot-reads-backfill-roll-forward")
	t.Run("after the second activation B6's third context reads as an incomplete read by the rule for a status made before the latest activation", func(t *testing.T) {
		logGaps("after the second activation", b(6))
		if !incompleteBy(b(6), "ci/b6-late", cievents.GapBeforeActivation) {
			t.Errorf("B6's gaps after the second activation are %+v, want ci/b6-late read as incomplete by %s", record(b(6)).Missing, cievents.GapBeforeActivation)
		}
	})

	waitPast(second)
	beforeThird := snapshot()
	thirdOutput, thirdRequests, thirdFrom := run()
	thirdRead := readsOf(thirdRequests)
	t.Run("the third run reads each open pull request's current head again, B4 among them, and neither B5 nor B6", func(t *testing.T) {
		for _, n := range []int{1, 2, 3, 4, 7, 8, 9, 10, 11, 12, 13} {
			t.Logf("%s (%s): %s", b(n).name, b(n).sha, strings.Join(thirdRead[b(n).name], "; "))
			if len(thirdRead[b(n).name]) == 0 {
				t.Errorf("the third run read nothing of %s", b(n).name)
			}
		}
		for _, n := range []int{5, 6} {
			if len(thirdRead[b(n).name]) > 0 {
				t.Errorf("the third run read %s: %v", b(n).name, thirdRead[b(n).name])
			}
		}
	})
	bootReadsBackfillRows(t, "the third run", lane, database.Pool, heads, thirdFrom, beforeThird, nil,
		open("B1", "B2", "B3", "B4", "B7", "B8", "B9", "B10", "B11", "B12", "B13"))
	bootReadsBackfillLine(t, "the third run", thirdOutput, thirdRequests, 11, -1)

	// The server's CI repair reads a short suite on its own (B2's); no results read and no
	// merge-window read starts any CI read of the step.
	t.Run("the fake takes no check-run, suite, workflow-run or status request but the backfill's and the CI repair's", func(t *testing.T) {
		for _, r := range github.counter.Requests() {
			if (bootReadsCIKind(r.Kind) || r.Kind == githubtest.WorkflowRuns) && r.UserAgent != ciBackfillUserAgent && r.UserAgent != ciRepairUserAgent {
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
// took from the backfill's User-Agent in requests, read heads read, none whole before read, the
// allowance of --steady-hour cybermonklabs=5400 and, where capped is not -1, capped heads whose
// status list stopped at 10 pages.
func bootReadsBackfillLine(t *testing.T, label, output string, requests []githubtest.Request, read, capped int) {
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
		if last.calls != calls || last.read != read || last.wholeBefore != 0 || !strings.Contains(last.installations, allowance) || capped != -1 && last.capped != capped {
			t.Errorf("%s's last line reads %+v, want %d calls, %d heads read, 0 whole before read, %d capped (-1: unchecked) and %q", label, last, calls, read, capped, allowance)
		}
	})
}
