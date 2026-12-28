package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type closeRefRetryFixture struct {
	rig         *afterMergeRig
	issue, pass string
	deployID    int64
}

func newCloseRefRetryFixture(t *testing.T) closeRefRetryFixture {
	t.Helper()
	return closeRefRetryFixtureForRig(t, newAfterMergeRig(t))
}

func closeRefRetryFixtureForRig(t *testing.T, rig *afterMergeRig) closeRefRetryFixture {
	t.Helper()
	check := ciCheckBlock("c-live", `when="after_merge" subject="production" program="delivery"`)
	issue := rig.issue(t, "The exact branch can move during a close", branchNewestChecks+"\n"+check)
	rig.github.carry("main", branchNewestC, branchNewestX)
	rig.github.hold(branchNewestC, branchNewestX, branchNewestY)
	rig.github.setPull(31, afterMergePull(issue, 31, branchNewestH, "legion/"+issue, "main",
		branchNewestC, "2026-11-20T12:00:00Z"), 0)
	writeHeadOnBase(t, rig.database, closeCheckRepo, 31, branchNewestH, "merged", issue, "main")
	rig.github.shadowBranchWithTag("main", branchNewestX, branchNewestX)

	var deployID int64
	err := rig.database.Pool.QueryRow(t.Context(), `
		insert into deploys (repo, program, commit_sha, deployed_at, source, recorded_by)
		values ($1, 'delivery', $2, now() - interval '1 hour', 'delivery_run', '{"kind":"system","id":"delivery"}')
		returning id`, closeCheckRepo, branchNewestC).Scan(&deployID)
	if err != nil {
		t.Fatalf("seed the checked deployment: %v", err)
	}
	failure := recordBranchResultAsPerson(t, rig.handler, issue, "bob",
		resultBody("c9", "fail", branchNewestC, map[string]any{"failed": 1, "run_branch": "main"}))
	pass := recordBranchResultAsPerson(t, rig.handler, issue, "bob",
		resultBody("c9", "pass", branchNewestC, map[string]any{"run_branch": "main"}))
	annotateTestResult(t, rig.handler, pass.ID, failure.ID)
	rig.record(t, issue, "d9", "tester", "pass", branchNewestC)
	rig.record(t, issue, "c-live", "tester", "pass", branchNewestC)
	before := rig.read(t, issue)
	for _, name := range []string{"c9", "d9", "c-live"} {
		if got := before[name].PassStands.Answer; got != "yes" {
			t.Fatalf("check %s must pass before the branch moves: %q", name, got)
		}
	}
	if got := before["c9"].PassStands.Results; !slices.Equal(got, []string{pass.ID}) {
		t.Fatalf("original supersession stands on %v, want only %s", got, pass.ID)
	}
	return closeRefRetryFixture{rig: rig, issue: issue, pass: pass.ID, deployID: deployID}
}

func (f closeRefRetryFixture) holdDeploy(t *testing.T) pgx.Tx {
	t.Helper()
	holder, err := f.rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(t.Context()) })
	var locked int64
	if err := holder.QueryRow(t.Context(), `select id from deploys where id = $1 for update`, f.deployID).Scan(&locked); err != nil {
		t.Fatalf("hold the checked deployment row: %v", err)
	}
	return holder
}

func (f closeRefRetryFixture) startClose(t *testing.T) <-chan *httptest.ResponseRecorder {
	t.Helper()
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() { answer <- closeCheckPatch(t, f.rig.handler, f.issue, "done") }()
	return answer
}

func (f closeRefRetryFixture) requireCloseEvents(t *testing.T, count int) {
	t.Helper()
	if got := issueEventCount(t, f.rig.database, f.issue, "issue.closed"); got != count {
		t.Fatalf("close events = %d, want %d", got, count)
	}
}

func TestAnExactBranchCloseRetriesOutsideLocks(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, head string
		carried    []string
		close      bool
	}{
		{"ref stops carrying the result", branchNewestH, []string{branchNewestH}, false},
		{"ref advances and still carries the result", branchNewestY, []string{branchNewestC, branchNewestY}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newCloseRefRetryFixture(t)
			holder := f.holdDeploy(t)
			entered, resume := make(chan struct{}), make(chan struct{})
			var stop sync.Once
			releaseReader := func() { stop.Do(func() { close(resume) }) }
			defer releaseReader()
			var reads atomic.Int32
			f.rig.github.mu.Lock()
			f.rig.github.beforeExactBranch = func() {
				var free bool
				err := f.rig.database.Pool.QueryRow(t.Context(), `
					select pg_try_advisory_xact_lock(hashtextextended('deploy:' || $1 || ':delivery', 0))`, closeCheckRepo).Scan(&free)
				if err != nil || !free {
					t.Errorf("exact GitHub read observed the close holding a deployment exclusion: free=%t error=%v", free, err)
				}
				// The first attempt takes the comparison sample and confirms it once.
				// The third exact read can only come from a fresh attempt while we still hold the row.
				if reads.Add(1) == 3 {
					close(entered)
					<-resume
				}
			}
			f.rig.github.mu.Unlock()
			const key = "close-after-exact-branch-lock-contention"
			closeIssue := keyedSend(t, f.rig.handler, http.MethodPatch, "/api/v1/issues/"+f.issue, map[string]any{"status": "done"})
			answer := make(chan *httptest.ResponseRecorder, 1)
			go func() { answer <- closeIssue(key) }()
			select {
			case <-entered:
			case premature := <-answer:
				t.Fatalf("close ended before rediscovering its exact branch under contention: %d %s", premature.Code, premature.Body.String())
			case <-time.After(4 * time.Second):
				t.Fatal("close did not begin a fresh attempt while another transaction held the deployment")
			}
			f.rig.github.mu.Lock()
			f.rig.github.heads["main"], f.rig.github.carries["main"] = row.head, row.carried
			f.rig.github.mu.Unlock()
			if err := holder.Rollback(t.Context()); err != nil {
				t.Fatalf("release the unchanged deploy: %v", err)
			}
			releaseReader()
			response := testwait.Receive(t, "the original close to finish with a fresh branch read", answer)
			if got := f.rig.github.comparesOf(row.head, branchNewestC); got == 0 {
				t.Fatal("the original close did not compare the result against the moved branch")
			}
			if !row.close {
				closeCheckRefusal(t, response, http.StatusConflict, closeCheckNotPassing, "c9")
				closeCheckStatus(t, f.rig.database, f.issue, "triage", false)
				f.requireCloseEvents(t, 0)
				return
			}
			requireTaken(t, "the original close after an advance retaining the result", response, http.StatusOK)
			closeCheckStatus(t, f.rig.database, f.issue, "done", true)
			if got := f.rig.read(t, f.issue)["c9"].PassStands.Results; !slices.Equal(got, []string{f.pass}) {
				t.Fatalf("retry stands on %v, want only %s", got, f.pass)
			}
			beforeDuplicate := reads.Load()
			replayed := closeIssue(key)
			requireTaken(t, "replay the successful close under the same key", replayed, http.StatusOK)
			if replayed.Body.String() != response.Body.String() {
				t.Fatal("the same close key returned a different answer")
			}
			if got := countRows(t, f.rig.database, `
				select count(*) from request_keys where idempotency_key = $1 and committed_at is not null`, key); got != 1 {
				t.Fatalf("the successful close committed %d request keys, want one", got)
			}
			duplicate := closeCheckPatch(t, f.rig.handler, f.issue, "done")
			closeCheckRefusal(t, duplicate, http.StatusConflict, "ISSUE_CLOSED")
			if got := reads.Load(); got != beforeDuplicate {
				t.Fatalf("duplicate close made %d fresh GitHub branch reads", got-beforeDuplicate)
			}
			f.requireCloseEvents(t, 1)
		})
	}
}

func TestAnExactBranchCloseStopsAtARepeatedContentionDeadline(t *testing.T) {
	t.Parallel()
	f := newCloseRefRetryFixture(t)
	f.holdDeploy(t)
	before := f.rig.github.comparesOf(branchNewestX, branchNewestC)
	began := time.Now()
	answer := f.startClose(t)
	select {
	case response := <-answer:
		closeCheckRefusal(t, response, http.StatusServiceUnavailable, "ISSUE_CHECKS_CHANGED")
	case <-time.After(6 * time.Second):
		t.Fatal("the exact-branch close still waited after the repeated-contention deadline")
	}
	elapsed := time.Since(began)
	if elapsed < time.Second {
		t.Fatalf("close stopped after %s before spending the retry window", elapsed)
	}
	fresh := f.rig.github.comparesOf(branchNewestX, branchNewestC) - before
	if fresh < 4 {
		t.Fatalf("the contended close only made %d exact comparisons", fresh)
	}
	t.Logf("contention ended in HTTP 503 after %s and %d exact branch comparisons", elapsed, fresh)
	closeCheckStatus(t, f.rig.database, f.issue, "triage", false)
	f.requireCloseEvents(t, 0)
}

type closeAcquireTracer struct {
	storetest.StatementCounter
	waiting    chan *pgxpool.Conn
	armed      atomic.Bool
	reset      atomic.Bool
	limitReads atomic.Int32
}

func (trace *closeAcquireTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "github_rate_limits") {
		trace.limitReads.Add(1)
	}
	return trace.StatementCounter.TraceQueryStart(ctx, conn, data)
}

func (trace *closeAcquireTracer) TraceAcquireStart(ctx context.Context, pool *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	if !isCloseTransactionAcquire() {
		return ctx
	}
	if trace.reset.CompareAndSwap(true, false) {
		pool.Reset()
	}
	if !trace.armed.CompareAndSwap(true, false) {
		return ctx
	}
	conn, err := pool.Acquire(ctx)
	if err == nil {
		trace.waiting <- conn
	} else {
		close(trace.waiting)
	}
	return ctx
}

func (*closeAcquireTracer) TraceAcquireEnd(context.Context, *pgxpool.Pool, pgxpool.TraceAcquireEndData) {
}

func isCloseTransactionAcquire() bool {
	var stack [32]uintptr
	n := runtime.Callers(2, stack[:])
	frames := runtime.CallersFrames(stack[:n])
	var begin bool
	for {
		frame, more := frames.Next()
		switch {
		case strings.HasSuffix(frame.Function, "store.(*Pool).BeginTx"),
			strings.HasSuffix(frame.Function, "store.(*Pool).BeginTxAfterAcquire"),
			strings.HasSuffix(frame.Function, "store.(*Pool).BeginTxWithAcquireBound"):
			begin = true
		case strings.HasSuffix(frame.Function, "api.(*server).writeIssueAttempt"):
			return begin
		}
		if !more {
			return false
		}
	}
}

func closeRefRetryFixtureOnOneConnection(t *testing.T, configure func(*pgxpool.Config)) closeRefRetryFixture {
	t.Helper()
	database := storetest.Open(t)
	options, github := afterMergeGitHubOptions(t, nil)
	options.store = storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		configure(config)
	})
	handler, _, _, served := newRegisteredTestServer(t, options)
	return closeRefRetryFixtureForRig(t, &afterMergeRig{
		handler: handler, database: database, served: served, github: github,
	})
}

func TestAnExactBranchCloseCannotUseEvidenceFromBeforeAPoolWait(t *testing.T) {
	for _, arm := range []struct {
		name    string
		carries []string
		closes  bool
	}{
		{name: "ref drops the result", carries: []string{branchNewestH}},
		{name: "ref retains the result", carries: []string{branchNewestH, branchNewestC}, closes: true},
	} {
		t.Run(arm.name, func(t *testing.T) {
			trace := &closeAcquireTracer{waiting: make(chan *pgxpool.Conn, 1)}
			f := closeRefRetryFixtureOnOneConnection(t, func(config *pgxpool.Config) {
				config.ConnConfig.Tracer = trace
			})
			github := f.rig.github
			if trace.limitReads.Load() == 0 {
				t.Fatal("GitHub did not read its rate limits from the one-connection pool")
			}
			before := github.comparesOf(branchNewestX, branchNewestC)
			github.mu.Lock()
			github.beforeExactBranch = func() { trace.armed.Store(true) }
			github.mu.Unlock()

			answer := f.startClose(t)
			held := testwait.Receive(t, "the only connection to be held while the close starts acquisition", trace.waiting)
			if held == nil {
				t.Fatal("the fixture could not saturate the writer pool")
			}
			var release sync.Once
			defer release.Do(held.Release)
			if github.comparesOf(branchNewestX, branchNewestC) <= before {
				t.Fatal("the pool hold started before the close gathered its branch evidence")
			}
			if stats := f.rig.served.deps.Store.Pool.Stat(); stats.MaxConns() != 1 || stats.AcquiredConns() != 1 {
				t.Fatalf("the close started acquisition without one held connection: maximum=%d acquired=%d", stats.MaxConns(), stats.AcquiredConns())
			}
			github.mu.Lock()
			github.beforeExactBranch = nil
			github.heads["main"], github.carries["main"] = branchNewestH, arm.carries
			github.mu.Unlock()
			// Keep acquisition waiting after the GitHub ref advances.
			time.Sleep(25 * time.Millisecond)
			release.Do(held.Release)

			response := testwait.Receive(t, "the close to settle after the pool releases its connection", answer)
			events := issueEventCount(t, f.rig.database, f.issue, "issue.closed")
			if !arm.closes && response.Code == http.StatusOK && events == 1 {
				t.Fatalf("close committed stale branch evidence after pool acquisition: HTTP %d close_events=%d", response.Code, events)
			}
			if github.comparesOf(branchNewestH, branchNewestC) == 0 {
				t.Fatalf("the close did not read the moved branch with its shared pool: HTTP %d close_events=%d", response.Code, events)
			}
			if arm.closes {
				requireTaken(t, "close after the new branch retains the result", response, http.StatusOK)
				closeCheckStatus(t, f.rig.database, f.issue, "done", true)
				f.requireCloseEvents(t, 1)
			} else {
				closeCheckRefusal(t, response, http.StatusConflict, closeCheckNotPassing, "c9")
				closeCheckStatus(t, f.rig.database, f.issue, "triage", false)
				f.requireCloseEvents(t, 0)
			}
		})
	}
}

func TestAnExactBranchCloseKeepsAnAvailableConnectionAfterASlowHealthCheck(t *testing.T) {
	var healthChecks atomic.Int32
	f := closeRefRetryFixtureOnOneConnection(t, func(config *pgxpool.Config) {
		config.ShouldPing = func(_ context.Context, params pgxpool.ShouldPingParams) bool {
			if !isCloseTransactionAcquire() {
				return params.IdleDuration > time.Second
			}
			healthChecks.Add(1)
			time.Sleep(25 * time.Millisecond)
			return true
		}
	})
	pool := f.rig.served.deps.Store.Pool
	before := pool.Stat().EmptyAcquireCount()
	response := testwait.Receive(t, "the close to finish after a slow health check", f.startClose(t))
	if healthChecks.Load() == 0 {
		t.Fatal("the close did not acquire the connection through the health check")
	}
	if waits := pool.Stat().EmptyAcquireCount() - before; waits != 0 {
		t.Fatalf("health-check control had %d actual pool waits, want zero", waits)
	}
	if response.Code != http.StatusOK {
		t.Fatalf("healthy pool without a wait refused the exact close: HTTP %d %s", response.Code, response.Body.String())
	}
	f.requireCloseEvents(t, 1)
}

func TestAnExactBranchCloseRetriesAfterAPoolConnectionIsCreated(t *testing.T) {
	trace := &closeAcquireTracer{}
	f := closeRefRetryFixtureOnOneConnection(t, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = trace
	})
	pool := f.rig.served.deps.Store.Pool
	before := pool.Stat().NewConnsCount()
	reads := f.rig.github.comparesOf(branchNewestX, branchNewestC)
	trace.reset.Store(true)
	response := testwait.Receive(t, "the close to retry after opening a pool connection", f.startClose(t))
	if opened := pool.Stat().NewConnsCount() - before; trace.reset.Load() || opened != 1 {
		t.Fatalf("the cold close did not open exactly one connection: opened=%d", opened)
	}
	if got := f.rig.github.comparesOf(branchNewestX, branchNewestC) - reads; got < 3 {
		t.Fatalf("the cold close did not re-read GitHub after opening the connection: %d comparisons", got)
	}
	requireTaken(t, "close with the warmed pool", response, http.StatusOK)
	f.requireCloseEvents(t, 1)
}
