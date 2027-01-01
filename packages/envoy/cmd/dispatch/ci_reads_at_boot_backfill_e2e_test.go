package main

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

const bootReadsBackfillLimit = 15000

const bootReadsBackfillOtherApp = 9101

const (
	bootReadsBackfillFirstActivation  = 25 * time.Minute
	bootReadsBackfillSecondActivation = ciBackfillWait + 15*time.Second
)

var bootReadsVerifyPassLine = logLine("dispatch duty: leased pass ran", "lease", cireconcile.VerifyLease)

func bootReadsBackfillTestSettings() map[string]string {
	return map[string]string{
		"DISPATCH_TEST_CI_RECONCILE_INTERVAL":       "2s",
		"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": "2s",
		"DISPATCH_TEST_LEASE_INTERVAL":              "2s",
	}
}

// bootReadsBackfillTimes are the step's GitHub times. held, B3's and B6's statuses before the first
// lane gap, is after the activation rule's cutoff and before that gap ends; window is after that end.
type bootReadsBackfillTimes struct {
	before, preActivation, activation, held, window, early time.Time
}

type bootReadsBackfillHead struct {
	name                       string
	sha                        string
	number                     int
	merged                     bool
	runs, suites, workflowRuns []map[string]any
	statusPages                [][]map[string]any
	record                     func(lane *bootReadsLane)
}

func bootReadsBackfillSHA(i int) string {
	return strings.Repeat(fmt.Sprintf("%02x", 0xc1+i), 20)
}

func bootReadsBackfillApp() map[string]any {
	return map[string]any{"id": bootReadsBackfillOtherApp, "slug": "external-ci", "name": "External CI"}
}

func bootReadsFillStatuses(id int64, context string, createdAt time.Time, n int) []map[string]any {
	out := make([]map[string]any, n)
	for i := range out {
		out[i] = bootReadsListedStatus(id+int64(i), context, "pending", createdAt.Add(-time.Duration(i+1)*time.Second), nil)
	}
	return out
}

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
	b3.record = whole(b3.runs, b3.suites[0], b3.workflowRuns[0], bootReadsStatusBody(b3.sha, "ci/b3", "success", 83501, at.held, trusted))
	b3.statusPages = [][]map[string]any{{listed(83501, "ci/b3", "success", at.held)}}
	b4.record = whole(b4.runs, b4.suites[0], b4.workflowRuns[0])

	b6 := &heads[5]
	run, suite, workflowRun := bootReadsMergeGroup(b6.sha, 86, at.window)
	b6.number, b6.runs, b6.suites, b6.workflowRuns = 0, []map[string]any{run}, []map[string]any{suite}, []map[string]any{workflowRun}
	b6.record = whole(b6.runs, suite, workflowRun, bootReadsStatusBody(b6.sha, "ci/b6", "success", 86501, at.held, trusted))
	b6.statusPages = [][]map[string]any{{listed(86502, "ci/b6", "failure", at.held.Add(5*time.Second)), listed(86501, "ci/b6", "success", at.held)}}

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

type bootReadsBackfillGitHub struct {
	t       *testing.T
	counter *githubtest.Counter
	mu      sync.Mutex
	heads   map[string]bootReadsBackfillHead
}

func newBootReadsBackfillGitHub(t *testing.T) *bootReadsBackfillGitHub {
	g := &bootReadsBackfillGitHub{t: t, heads: map[string]bootReadsBackfillHead{}}
	g.counter = githubtest.NewCounter(t, githubtest.Spec{Handle: g.serve})
	return g
}

func (g *bootReadsBackfillGitHub) set(heads []bootReadsBackfillHead) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, head := range heads {
		g.heads[head.sha] = head
	}
}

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

type bootReadsRow struct {
	delivery   string
	seq, epoch int64
}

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
	lane := &bootReadsLane{t: t, js: js, stream: cievidence.CopiesStream}
	at := bootReadsBackfillTimes{before: time.Now().UTC().Add(-time.Hour).Truncate(time.Second)}
	github := newBootReadsBackfillGitHub(t)
	listener := makeCIStateBucket(t, natsURL)
	t.Cleanup(listener.StopWatch)
	seed := func(i int) {
		t.Helper()
		number, sha := 201+i, bootReadsBackfillSHA(i)
		state, eventAt, mergedAt := "open", time.Now().Add(-2*cireconcile.UnreadGrace), any(nil)
		if i == 4 {
			eventAt = time.Now().Add(-31 * 24 * time.Hour)
			state, mergedAt = "merged", eventAt
		} else if err := recordLegacyActionsRun(t.Context(), listener, strconv.Itoa(number), sha, at.before); err != nil {
			t.Fatalf("record B%d in the listener's CI store: %v", i+1, err)
		}
		if _, err := database.Pool.Exec(testwait.Context(t), `insert into pull_request_heads (repo, number, head_sha, state, event_at, merged_at,
			checked_at, attribution_rule) values ($1, $2, $3, $4, $5, $6, now(), $7)`,
			bootReadsRepo, number, sha, state, eventAt, mergedAt, delivery.AttributionRuleVersion); err != nil {
			t.Fatalf("seed B%d's pull request: %v", i+1, err)
		}
	}
	seed(4)
	seed(7)
	seed(8)
	_, pemText := githubtest.Key(t)
	app := map[string]string{"DISPATCH_APP_CLIENT_ID": "Iv1.boot-reads-backfill", "DISPATCH_APP_PEM_B64": pemText, "DISPATCH_GITHUB_API_BASE": github.counter.URL()}
	binary := cmdtest.Build(t, "envoy-dispatch")
	settings := maps.Clone(app)
	maps.Copy(settings, bootReadsBackfillTestSettings())
	process := startDispatchProcessWith(t, databaseURL, dispatchOptions{NATSURL: natsURL, Env: settings,
		Binary: cmdtest.Build(t, "envoy-dispatch", serverTag), Without: append(hookSettingNames(), "DISPATCH_TEST_HOOKS")})
	if process.budget > 0 {
		t.Fatalf("this Postgres cannot serve production's pool sizes (the harness's budget is %d); run it on a full-size server", process.budget)
	}
	logOutputOnFailureEvent(t, "envoy-dispatch, the test-hooks build of the backfill step", process)
	process.waitHealthy(t)
	bootReadsAwaitBound(t, js, database.Pool)
	seed(9)
	seed(12)
	bootReadsLaneControl(t, binary, database.Pool, databaseURL, natsURL, contracts.LaneActivate, 1, "boot-reads-backfill-1")
	at.activation = bootReadsMoveLaneControl(t, database.Pool, 1, bootReadsBackfillFirstActivation)
	at.preActivation = at.activation.UTC().Truncate(time.Second).Add(-2 * time.Second)
	if !at.activation.After(at.preActivation.Add(time.Second)) {
		t.Fatalf("the activation is stored at %s, not after B10's and B13's facts of %s", at.activation, at.preActivation)
	}
	at.held = at.activation.Add(5*time.Minute + 10*time.Second).Truncate(time.Second)
	at.window = at.activation.Add(5*time.Minute + 31*time.Second).Truncate(time.Second).Add(time.Second)
	at.early = at.activation.Add(4*time.Minute + 30*time.Second).Truncate(time.Second)
	heads := bootReadsBackfillHeads(at)
	github.set(heads)
	b := func(n int) bootReadsBackfillHead { return heads[n-1] }
	for _, i := range []int{0, 1, 2, 3, 6, 11, 10} {
		seed(i)
	}

	lastSeq := func() uint64 {
		info, err := js.StreamInfo(testnatsstream.NotificationsStream)
		if err != nil {
			t.Fatalf("read %s: %v", testnatsstream.NotificationsStream, err)
		}
		return info.State.LastSeq
	}
	// gap records a lane gap that ended at end, once end is past. The record marks a status known
	// before the end of a lane gap (status_before_lane_gap) by its GitHub time or a later time that
	// a read proved.
	gap := func(label string, end time.Time) {
		testwait.Until(t, "the end of the "+label+" lane gap to be in the past", func() (time.Time, bool) {
			now := time.Now()
			return now, !now.Before(end)
		})
		info, err := js.StreamInfo(cievidence.CopiesStream)
		if err != nil {
			t.Fatalf("read %s: %v", cievidence.CopiesStream, err)
		}
		if _, err := database.Pool.Exec(testwait.Context(t), `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at)
			values ($1, $2, $2, $3, $4, $4)`, info.Created.UnixMicro(), int64(info.State.LastSeq), end.Add(-time.Minute), end); err != nil {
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
	backfillEnv := maps.Clone(app)
	maps.Copy(backfillEnv, map[string]string{"DATABASE_URL": databaseURL, "NATS_URLS": natsURL})
	command := func(args ...string) (string, int) {
		t.Helper()
		cmd := dispatchCommand(t, binary, backfillEnv, append([]string{"ci-backfill"}, args...)...)
		output, err := cmd.CombinedOutput()
		if cmd.ProcessState == nil {
			t.Fatalf("run envoy-dispatch ci-backfill %s: %v", strings.Join(args, " "), err)
		}
		return string(output), cmd.ProcessState.ExitCode()
	}
	unpaced := func(args ...string) (string, int) {
		t.Helper()
		clk := clocktest.New(time.Now())
		clk.MoveAtEachArm(t)
		env := homeEnvironment(t.TempDir())
		maps.Copy(env, backfillEnv)
		var output bytes.Buffer
		code := runCIBackfill(testwait.Context(t), args, envGetter(env), &output, &output, clk, nil)
		return output.String(), code
	}
	run := func(backfill func(...string) (string, int), args ...string) (string, []githubtest.Request, uint64) {
		t.Helper()
		from, seen := lastSeq(), len(github.counter.Requests())
		args = append(args, "--steady-hour", bootReadsOwner+"=5400")
		output, code := backfill(args...)
		t.Logf("envoy-dispatch ci-backfill %s exited %d:\n%s", strings.Join(args, " "), code, output)
		if code != 0 {
			t.Fatalf("envoy-dispatch ci-backfill %s exited %d", strings.Join(args, " "), code)
		}
		copies, err := js.StreamInfo(cievidence.CopiesStream)
		if err != nil {
			t.Fatal(err)
		}
		notifications, err := js.StreamInfo(testnatsstream.NotificationsStream)
		if err != nil {
			t.Fatal(err)
		}
		var lastAnswer uint64
		for _, repair := range lane.repairs(from) {
			if repair.read.Reason != contracts.RepairColdStart || !strings.HasPrefix(repair.id, "backfill:") {
				continue
			}
			want := copies.Created.UnixMicro()
			if repair.read.Kind == contracts.GithubLaneStartCoverKind {
				want = notifications.Created.UnixMicro()
			}
			if repair.read.BoundaryEpoch != want {
				t.Errorf("backfill answer %s used epoch %d, want %d for %s", repair.id, repair.read.BoundaryEpoch, want, repair.read.Kind)
			}
			lastAnswer = repair.seq
		}
		if lastAnswer == 0 {
			t.Fatal("the backfill stored no answers on the notification stream")
		}
		testwait.Until(t, "the repair durable to acknowledge the backfill's answers", func() (string, bool) {
			info, err := js.ConsumerInfo(testnatsstream.NotificationsStream, cievidence.NotificationsDurable)
			if err != nil {
				return err.Error(), false
			}
			return fmt.Sprintf("floor %d", info.AckFloor.Stream), info.AckFloor.Stream >= lastAnswer
		})
		return output, github.counter.Requests()[seen:], from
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
	gap("first", at.held.Add(10*time.Second))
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

	beforeStatuses := snapshot()
	statusesOutput, statusesRequests, statusesFrom := run(command, "--statuses-only")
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
		if incompleteBy(b(3), "ci/b3", cievents.GapStatusBeforeLaneGap) || status.ID != 83501 || status.State != "success" || !status.CreatedAt.Equal(at.held) {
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
	gap("second", time.Now())
	if !incompleteBy(b7, "ci/b7", cievents.GapStatusBeforeLaneGap) || !incompleteBy(b(3), "ci/b3", cievents.GapStatusBeforeLaneGap) {
		t.Fatalf("after the second gap B7's gaps are %+v and B3's %+v, want ci/b7 and ci/b3 incomplete reads", record(b7).Missing, record(b(3)).Missing)
	}
	lane.awaitApplied(lane.status(bootReadsStatusBody(b(6).sha, "ci/b6-late", "success", 86521, at.window, bootReadsTrustedSender())))

	beforeFull := snapshot()
	fullOutput, fullRequests, fullFrom := run(unpaced)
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
	bootReadsLaneControl(t, binary, database.Pool, databaseURL, natsURL, contracts.LaneActivate, 3, "boot-reads-backfill-roll-forward")
	passes := newBootReadsBackfillPasses(t, database.Pool, process)
	t.Run("after the second activation B6's third context reads as an incomplete read by the rule for a status made before the latest activation", func(t *testing.T) {
		logGaps("after the second activation", b(6))
		if !incompleteBy(b(6), "ci/b6-late", cievents.GapBeforeActivation) {
			t.Errorf("B6's gaps after the second activation are %+v, want ci/b6-late read as incomplete by %s", record(b(6)).Missing, cievents.GapBeforeActivation)
		}
	})

	bootReadsMoveLaneControl(t, database.Pool, 2, bootReadsBackfillSecondActivation)
	bootReadsMoveLaneControl(t, database.Pool, 3, bootReadsBackfillSecondActivation)
	beforeThird := snapshot()
	thirdOutput, thirdRequests, thirdFrom := run(unpaced)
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

	passes.awaitEachLoop(t)
	t.Run("each loop ended a pass after the second activation, and the CI reconcile took up every open head", func(t *testing.T) {
		passes.assert(t, github.counter.Requests(), heads)
	})
	t.Run("the server of the backfill step runs its three test settings, and no other", func(t *testing.T) {
		bootReadsOnlyTestSettings(t, process, bootReadsBackfillTestSettings())
	})
	// The merge window has no repository here: the production and with-approval-check steps run its reads per repository.
	t.Run("the fake takes no check-run, suite, workflow-run or status request but the backfill's and the CI repair's", func(t *testing.T) {
		for _, r := range github.counter.Requests() {
			if (bootReadsCIKind(r.Kind) || r.Kind == githubtest.WorkflowRuns || r.Kind == githubtest.GraphQLCheckSuites) &&
				r.UserAgent != ciBackfillUserAgent && r.UserAgent != ciRepairUserAgent {
				t.Errorf("the fake took %s (%s) from %q", bootReadsTarget(r), r.Kind, r.UserAgent)
			}
		}
	})
}

func bootReadsMoveLaneControl(t *testing.T, pool *store.Pool, generation int64, back time.Duration) time.Time {
	t.Helper()
	var moved time.Time
	if err := pool.QueryRow(testwait.Context(t), `update ci_lane_controls set recorded_at = recorded_at - make_interval(secs => $2)
		where generation = $1 returning recorded_at`, generation, back.Seconds()).Scan(&moved); err != nil {
		t.Fatalf("move the lane's generation %d back %s: %v", generation, back, err)
	}
	t.Logf("the lane's generation %d now counts from %s", generation, moved.UTC().Format(time.RFC3339Nano))
	return moved
}

type bootReadsBackfillPasses struct {
	pool          *store.Pool
	process       *dispatchProcess
	from          time.Time
	verifications int
}

func newBootReadsBackfillPasses(t *testing.T, pool *store.Pool, process *dispatchProcess) *bootReadsBackfillPasses {
	t.Helper()
	p := &bootReadsBackfillPasses{pool: pool, process: process, verifications: len(process.linesMatching(bootReadsVerifyPassLine))}
	if err := pool.QueryRow(testwait.Context(t), `select clock_timestamp()`).Scan(&p.from); err != nil {
		t.Fatalf("read the database's clock after the second activation: %v", err)
	}
	return p
}

func (p *bootReadsBackfillPasses) ended(ctx context.Context) (map[string]int, error) {
	ended := map[string]int{cireconcile.VerifyLease: max(0, len(p.process.linesMatching(bootReadsVerifyPassLine))-p.verifications-1)}
	var reconciles int
	if err := p.pool.QueryRow(ctx, `select count(*) from ci_reconcile_passes
		where started_at > $1 and ended_at is not null and outcome = 'complete' and owed_read_at is not null`, p.from).Scan(&reconciles); err != nil {
		return nil, fmt.Errorf("count the CI reconcile's passes: %w", err)
	}
	ended[cireconcile.Lease] = reconciles
	for _, lease := range []string{"delivery-reconcile", "merge-window-reconcile", "architecture-import"} {
		var passes int
		if err := p.pool.QueryRow(ctx, `select count(*) from duty_passes where lease = $1 and boundary > $2`, lease, p.from).Scan(&passes); err != nil {
			return nil, fmt.Errorf("count the passes of %s: %w", lease, err)
		}
		ended[lease] = passes
	}
	return ended, nil
}

func (p *bootReadsBackfillPasses) awaitEachLoop(t *testing.T) {
	t.Helper()
	testwait.Until(t, "each of the server's loops to end a pass that began after the second activation", func() (string, bool) {
		ended, err := p.ended(context.Background())
		if err != nil {
			return err.Error(), false
		}
		for _, passes := range ended {
			if passes == 0 {
				return fmt.Sprintf("passes ended: %v", ended), false
			}
		}
		return fmt.Sprintf("passes ended: %v", ended), true
	})
}

func (p *bootReadsBackfillPasses) assert(t *testing.T, requests []githubtest.Request, heads []bootReadsBackfillHead) {
	t.Helper()
	ended, err := p.ended(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("passes that began after the second activation and ended: %v", ended)
	for lease, passes := range ended {
		if passes == 0 {
			t.Errorf("%s ended no pass after the second activation", lease)
		}
	}
	for _, head := range heads {
		if head.merged || head.number == 0 {
			continue
		}
		var taken bool
		if err := p.pool.QueryRow(testwait.Context(t), `select ci_read_sha is not distinct from head_sha from pull_request_heads where head_sha = $1`,
			head.sha).Scan(&taken); err != nil {
			t.Fatalf("read whether the CI reconcile took up %s: %v", head.name, err)
		}
		if !taken {
			t.Errorf("the CI reconcile never took up %s, so it says nothing of whether it reads the head's CI", head.name)
		}
		pull := fmt.Sprintf("%s/pulls/%d", bootReadsRepoPath, head.number)
		if !slices.ContainsFunc(requests, func(r githubtest.Request) bool { return r.Path == pull }) {
			t.Errorf("the delivery reconcile never read %s, the pull request of %s", pull, head.name)
		}
	}
}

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
