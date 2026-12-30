package main

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The share's hour and the facts a writer may read at one event are the spec's own numbers.
const (
	fillRepairHour = 240
	fillRepairName = "results_repair"
)

// fillClock is the run's clock: a fake whose Sleep returns at once, so a test reads what the fill
// waited for rather than waiting itself. Each sleep runs the test's hook first, which is where a
// test frees the hour the fill is waiting on.
type fillClock struct {
	*clocktest.Fake
	mu      sync.Mutex
	sleeps  []time.Duration
	onSleep func(sleep int)
}

func (c *fillClock) Sleep(ctx context.Context, d time.Duration) error {
	c.mu.Lock()
	c.sleeps = append(c.sleeps, d)
	count, hook := len(c.sleeps), c.onSleep
	c.mu.Unlock()
	if hook != nil {
		hook(count)
	}
	c.Fake.Advance(d)
	return ctx.Err()
}

func (c *fillClock) slept() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.sleeps)
}

// fillSettler stands for the settler the fill runs (api.ResultsFacts): it asks the run's permit
// once for each fact it has left to read, as every REST send does, and stops at the first refusal
// with the facts it has not read still missing. facts is what each issue still needs.
type fillSettler struct {
	mu       sync.Mutex
	facts    map[string]int
	settles  map[string]int
	read     map[string]int
	policies []delivery.SettlePolicy
	failWith map[string]error
	unread   map[string]bool
	onSettle func(key string)
}

func newFillSettler(facts map[string]int) *fillSettler {
	return &fillSettler{facts: facts, settles: map[string]int{}, read: map[string]int{}}
}

func (s *fillSettler) Settle(ctx context.Context, key string, policy delivery.SettlePolicy, reads *delivery.ReadCap) (delivery.SettleOutcome, error) {
	s.mu.Lock()
	s.settles[key]++
	s.policies = append(s.policies, policy)
	hook := s.onSettle
	s.mu.Unlock()
	if hook != nil {
		hook(key)
	}
	var outcome delivery.SettleOutcome
	for {
		s.mu.Lock()
		left := s.facts[key]
		s.mu.Unlock()
		if left == 0 {
			break
		}
		if policy.Permit != nil {
			if err := policy.Permit(ctx); err != nil {
				return outcome, err
			}
		}
		s.mu.Lock()
		s.facts[key]--
		s.read[key]++
		s.mu.Unlock()
		outcome.Resolved++
	}
	if err := s.failWith[key]; err != nil {
		if s.unread[key] {
			if stored := delivery.StoreUnread(ctx, poolOf(ctx), delivery.MissingFact{Kind: delivery.FactDefaultBranch, Repo: "acme/widgets"},
				delivery.UnreadReadFailed, policy.FailedBy, err); stored != nil {
				return outcome, stored
			}
			outcome.Unread++
			return outcome, nil
		}
		return outcome, err
	}
	outcome.Complete = true
	return outcome, nil
}

type fillPoolKey struct{}

func poolOf(ctx context.Context) *store.Pool {
	pool, _ := ctx.Value(fillPoolKey{}).(*store.Pool)
	return pool
}

type fillRig struct {
	t       *testing.T
	pool    *store.Pool
	ctx     context.Context
	clock   *fillClock
	settler *fillSettler
	out     bytes.Buffer
	seeded  int
	start   time.Time
	run     *resultsFillRun
}

func newFillRig(t *testing.T, facts map[string]int, perHour int) *fillRig {
	t.Helper()
	database := storetest.Open(t)
	// The run waits for the times the database's clock gives it, so the fake starts on that timeline.
	start := time.Now().UTC()
	fake := clocktest.New(start)
	rig := &fillRig{
		t: t, pool: database.Pool, clock: &fillClock{Fake: fake}, settler: newFillSettler(facts), start: start,
	}
	rig.ctx = context.WithValue(t.Context(), fillPoolKey{}, database.Pool)
	rig.run = &resultsFillRun{
		pool: database.Pool, settler: rig.settler, clock: rig.clock, window: backfillWindow{all: true},
		share:  &delivery.SendAllowance{Pool: database.Pool, Name: fillRepairName, PerHour: perHour},
		sends:  func() map[string]int { return nil },
		out:    &rig.out,
		errOut: &rig.out,
	}
	return rig
}

func (r *fillRig) openIssue(key string) {
	r.t.Helper()
	if _, err := r.pool.Exec(r.ctx, `
		insert into projects (key, name, default_assignee, default_repo) values ('FILL', 'Fill', 'alice', 'acme/widgets')
		on conflict (key) do nothing
	`); err != nil {
		r.t.Fatalf("seed the project: %v", err)
	}
	r.seeded++
	if _, err := r.pool.Exec(r.ctx, `
		insert into issues (key, project_key, number, title, status, created_by, rank)
		values ($1, 'FILL', $2, $1 || ' the work', 'todo', '{"kind":"system","id":"test"}'::jsonb, $1)
	`, key, r.seeded); err != nil {
		r.t.Fatalf("seed the open issue %s: %v", key, err)
	}
}

func (r *fillRig) cursor() (phase int, key string, finished bool) {
	r.t.Helper()
	var ended *time.Time
	if err := r.pool.QueryRow(r.ctx, `select phase, issue_key, finished_at from results_fill_runs where singleton`).
		Scan(&phase, &key, &ended); err != nil {
		r.t.Fatalf("read the run's cursor: %v", err)
	}
	return phase, key, ended != nil
}

func (r *fillRig) spendHour(left int) {
	r.t.Helper()
	spent := r.run.share.PerHour - left
	if _, err := r.pool.Exec(r.ctx, `
		insert into github_send_allowances (name, sends)
		values ($1, (select coalesce(array_agg(clock_timestamp()), '{}') from generate_series(1, $2::int)))
		on conflict (name) do update set sends = excluded.sends
	`, fillRepairName, spent); err != nil {
		r.t.Fatalf("spend %d of the share's hour: %v", spent, err)
	}
}

func (r *fillRig) freeHour() {
	r.t.Helper()
	if _, err := r.pool.Exec(r.ctx, `
		update github_send_allowances set sends = array(select send - interval '2 hours' from unnest(sends) send)
		where name = $1
	`, fillRepairName); err != nil {
		r.t.Fatalf("free the share's hour: %v", err)
	}
}

func (r *fillRig) lines() []string {
	return strings.Split(strings.TrimSpace(r.out.String()), "\n")
}

// The fill pauses when the share refuses a send, writes nothing unread for the issue it was
// settling, leaves the cursor where it is, and settles the same issue again once the hour frees:
// the facts it already stored are no longer missing, so it resumes where it stopped.
func TestResultsFillPausesOnASpentAllowanceAndResumesAtTheSameIssue(t *testing.T) {
	t.Parallel()
	rig := newFillRig(t, map[string]int{"FILL-1": 5}, 3)
	rig.openIssue("FILL-1")
	rig.clock.onSleep = func(int) { rig.freeHour() }

	if code := rig.run.run(rig.ctx); code != 0 {
		t.Fatalf("the fill answered %d, want 0; it printed:\n%s", code, rig.out.String())
	}

	if read := rig.settler.read["FILL-1"]; read != 5 {
		t.Errorf("the fill read %d facts of FILL-1, want 5: 3 before the pause and 2 after", read)
	}
	if slept := rig.clock.slept(); slept != 1 {
		t.Errorf("the fill paused %d times, want once: the hour of 3 sends holds the first 3 of 5 reads", slept)
	}
	if settles := rig.settler.settles["FILL-1"]; settles != 2 {
		t.Errorf("the fill settled FILL-1 %d times, want twice: once to the pause and once after it", settles)
	}
	if listed, err := delivery.ListUnreadResultsFacts(rig.ctx, rig.pool, 50); err != nil || len(listed) != 0 {
		t.Errorf("the unread results facts after the pause = %v, %v; want none: a refused permit stores nothing", listed, err)
	}
	paused := slices.ContainsFunc(rig.lines(), func(line string) bool { return strings.Contains(line, "FILL-1 paused until") })
	complete := slices.ContainsFunc(rig.lines(), func(line string) bool { return strings.Contains(line, "FILL-1 complete") })
	if !paused || !complete {
		t.Errorf("the fill printed\n%s\nwant a paused line and a complete line for FILL-1", rig.out.String())
	}
	if phase, key, finished := rig.cursor(); phase != 3 || key != "FILL-1" || !finished {
		t.Errorf("the cursor after the run = phase %d, %s, finished %t; want phase 3 past FILL-1, finished", phase, key, finished)
	}
}

// A run stopped partway leaves the cursor at the issue it was settling, and the next run starts
// at that issue.
func TestResultsFillResumesFromItsCursor(t *testing.T) {
	t.Parallel()
	rig := newFillRig(t, map[string]int{"FILL-1": 1, "FILL-2": 1, "FILL-3": 1}, fillRepairHour)
	for _, key := range []string{"FILL-1", "FILL-2", "FILL-3"} {
		rig.openIssue(key)
	}
	stopped, stop := context.WithCancel(rig.ctx)
	rig.settler.onSettle = func(key string) {
		if key == "FILL-2" {
			stop()
		}
	}

	if code := rig.run.run(stopped); code != 1 {
		t.Fatalf("the stopped run answered %d, want 1; it printed:\n%s", code, rig.out.String())
	}
	phase, key, finished := rig.cursor()
	if phase != 1 || key != "FILL-2" || finished {
		t.Fatalf("the cursor after the stopped run = phase %d, at %s, finished %t; want phase 1 at FILL-2, the issue it was settling, unfinished",
			phase, key, finished)
	}

	rig.settler.onSettle = nil
	rig.settler.facts["FILL-2"], rig.settler.facts["FILL-3"] = 1, 1
	before := rig.settler.settles["FILL-1"]
	if code := rig.run.run(rig.ctx); code != 0 {
		t.Fatalf("the rerun answered %d, want 0; it printed:\n%s", code, rig.out.String())
	}
	if again := rig.settler.settles["FILL-1"] - before; again != 0 {
		t.Errorf("the rerun settled FILL-1 %d times, want none: the cursor is past it", again)
	}
	if rig.settler.settles["FILL-2"] < 1 || rig.settler.settles["FILL-3"] != 1 {
		t.Errorf("the rerun settled FILL-2 %d times and FILL-3 %d times, want it to start at FILL-2",
			rig.settler.settles["FILL-2"], rig.settler.settles["FILL-3"])
	}
	if phase, key, finished := rig.cursor(); phase != 3 || key != "FILL-3" || !finished {
		t.Errorf("the cursor after the rerun = phase %d, %s, finished %t; want phase 3 past FILL-3, finished", phase, key, finished)
	}
}

// --restart starts the run again at the first issue of the first phase.
func TestResultsFillRestartsAtTheFirstIssue(t *testing.T) {
	t.Parallel()
	rig := newFillRig(t, map[string]int{"FILL-1": 1, "FILL-2": 1}, fillRepairHour)
	for _, key := range []string{"FILL-1", "FILL-2"} {
		rig.openIssue(key)
	}
	if _, err := rig.pool.Exec(rig.ctx, `
		insert into results_fill_runs (singleton, phase, issue_key, started_at) values (true, 1, 'FILL-1', now())
	`); err != nil {
		t.Fatalf("seed the cursor of a run that stopped: %v", err)
	}
	rig.run.restart = true

	if code := rig.run.run(rig.ctx); code != 0 {
		t.Fatalf("the restarted run answered %d, want 0; it printed:\n%s", code, rig.out.String())
	}
	if settles := rig.settler.settles["FILL-1"]; settles != 1 {
		t.Errorf("the restarted run settled FILL-1 %d times, want once: --restart starts at the first issue", settles)
	}
}

// Ready repair goes first: while the reconcile holds the share's priority the fill's sends are
// refused, and the fill waits until the priority ends rather than storing anything unread.
func TestReadyRepairGoesBeforeTheFill(t *testing.T) {
	t.Parallel()
	rig := newFillRig(t, map[string]int{"FILL-1": 2}, fillRepairHour)
	rig.openIssue("FILL-1")
	repair := &delivery.SendAllowance{Pool: rig.pool, Name: fillRepairName, PerHour: fillRepairHour}
	if err := repair.HoldPriority(rig.ctx, time.Minute); err != nil {
		t.Fatalf("hold the share's priority for the repair: %v", err)
	}
	var until time.Time
	if err := rig.pool.QueryRow(rig.ctx, `select priority_until from github_send_allowances where name = $1`, fillRepairName).
		Scan(&until); err != nil {
		t.Fatalf("read the priority the repair holds: %v", err)
	}
	rig.clock.onSleep = func(int) {
		if err := repair.ReleasePriority(rig.ctx); err != nil {
			t.Errorf("release the share's priority: %v", err)
		}
	}

	if code := rig.run.run(rig.ctx); code != 0 {
		t.Fatalf("the fill answered %d, want 0; it printed:\n%s", code, rig.out.String())
	}
	if slept := rig.clock.slept(); slept != 1 {
		t.Errorf("the fill paused %d times, want once: the repair held the share's priority", slept)
	}
	if read := rig.settler.read["FILL-1"]; read != 2 {
		t.Errorf("the fill read %d facts after the priority ended, want 2", read)
	}
	wanted := fmt.Sprintf("FILL-1 paused until %s", until.UTC().Format(time.RFC3339))
	if !slices.ContainsFunc(rig.lines(), func(line string) bool { return strings.Contains(line, wanted) }) {
		t.Errorf("the fill printed\n%s\nwant a pause until %s, when the repair's priority ends", rig.out.String(), until.UTC())
	}
}

// The fill and the delivery reconcile's repair draw on one share of 240 sends an hour: the 241st
// send of the two is refused. The control is the same reads with no permit, which make a 241st.
func TestResultsFillAndRepairShareTwoHundredFortyAnHour(t *testing.T) {
	t.Parallel()
	rig := newFillRig(t, map[string]int{"FILL-1": 2}, fillRepairHour)
	rig.openIssue("FILL-1")
	repair := &delivery.SendAllowance{Pool: rig.pool, Name: fillRepairName, PerHour: fillRepairHour}
	for send := range fillRepairHour - 1 {
		if err := repair.Permit(rig.ctx); err != nil {
			t.Fatalf("the repair's send %d of %d: %v", send+1, fillRepairHour, err)
		}
	}
	paused := 0
	rig.clock.onSleep = func(sleep int) {
		paused = sleep
		rig.freeHour()
	}

	if code := rig.run.run(rig.ctx); code != 0 {
		t.Fatalf("the fill answered %d, want 0; it printed:\n%s", code, rig.out.String())
	}
	if paused != 1 {
		t.Errorf("the fill paused %d times with one send left of the %d, want once: its second send is the 241st", paused, fillRepairHour)
	}

	control := newFillSettler(map[string]int{"FILL-1": 2})
	before := allowanceSendCount(t, rig.ctx, rig.pool)
	if _, err := control.Settle(rig.ctx, "FILL-1", delivery.SettlePolicy{FailedBy: "control"}, delivery.NewReadCap(0)); err != nil {
		t.Fatalf("control: the same reads with no permit: %v", err)
	}
	if control.read["FILL-1"] != 2 || allowanceSendCount(t, rig.ctx, rig.pool) != before {
		t.Errorf("control: reads with no permit made %d reads and moved the share's sends; want 2 reads admitted by nothing",
			control.read["FILL-1"])
	}
}

func allowanceSendCount(t *testing.T, ctx context.Context, pool *store.Pool) int {
	t.Helper()
	var sends int
	if err := pool.QueryRow(ctx, `
		select coalesce(cardinality(sends), 0) from github_send_allowances where name = $1
	`, fillRepairName).Scan(&sends); err != nil {
		t.Fatalf("read the share's sends: %v", err)
	}
	return sends
}

// A read that failed leaves its fact unread with the failure and the run's own id, and the issue
// is reported incomplete, not complete.
func TestResultsFillLeavesAFailedReadUnreadWithItsCause(t *testing.T) {
	t.Parallel()
	rig := newFillRig(t, map[string]int{"FILL-1": 0}, fillRepairHour)
	rig.openIssue("FILL-1")
	rig.settler.failWith = map[string]error{"FILL-1": &testGatewayFailure{}}
	rig.settler.unread = map[string]bool{"FILL-1": true}

	if code := rig.run.run(rig.ctx); code != 0 {
		t.Fatalf("the fill answered %d, want 0; it printed:\n%s", code, rig.out.String())
	}
	var reason, failedBy, failure string
	if err := rig.pool.QueryRow(rig.ctx, `
		select unread_reason, failed_by, failure from repository_default_branch_outcomes where repo = 'acme/widgets'
	`).Scan(&reason, &failedBy, &failure); err != nil {
		t.Fatalf("read the unread default branch: %v", err)
	}
	if reason != "read_failed" || !strings.Contains(failure, "502") || !strings.HasPrefix(failedBy, "results-fill:") ||
		!strings.HasSuffix(failedBy, ":FILL-1") {
		t.Errorf("the unread row = %s by %s with %q; want read_failed by the run's id of FILL-1, with the 502", reason, failedBy, failure)
	}
	if !slices.ContainsFunc(rig.lines(), func(line string) bool { return strings.Contains(line, "FILL-1 incomplete") }) {
		t.Errorf("the fill printed\n%s\nwant FILL-1 reported incomplete", rig.out.String())
	}
	if !slices.ContainsFunc(rig.lines(), func(line string) bool {
		return strings.Contains(line, "0 issues complete, 1 incomplete") && strings.Contains(line, "default_branch/read_failed=1")
	}) {
		t.Errorf("the fill's last line is\n%s\nwant one issue incomplete and the unread fact counted by kind and reason", rig.out.String())
	}
}

type testGatewayFailure struct{}

func (*testGatewayFailure) Error() string { return "GitHub answered 502 Bad Gateway" }

// The fill settles each issue once: an issue that both is open and holds an explicit link is one
// issue of phase 1, and the fill's phases do not settle it twice.
func TestResultsFillSettlesEachIssueOnce(t *testing.T) {
	t.Parallel()
	rig := newFillRig(t, map[string]int{"FILL-1": 1, "FILL-2": 1}, fillRepairHour)
	for _, key := range []string{"FILL-1", "FILL-2"} {
		rig.openIssue(key)
	}
	if _, err := rig.pool.Exec(rig.ctx, `
		insert into issue_external_links (issue_key, url, kind) values ('FILL-1', 'https://github.com/acme/widgets/pull/9', 'pull_request')
	`); err != nil {
		t.Fatalf("link FILL-1 to a pull request: %v", err)
	}

	if code := rig.run.run(rig.ctx); code != 0 {
		t.Fatalf("the fill answered %d, want 0; it printed:\n%s", code, rig.out.String())
	}
	for _, key := range []string{"FILL-1", "FILL-2"} {
		if settles := rig.settler.settles[key]; settles != 1 {
			t.Errorf("the fill settled %s %d times, want once", key, settles)
		}
	}
}

// The second phase settles the issues closed in the last 30 days that hold a merged pull request,
// and leaves the issues closed longer ago to a reader's own miss.
func TestResultsFillSecondPhaseTakesTheIssuesClosedRecently(t *testing.T) {
	t.Parallel()
	rig := newFillRig(t, map[string]int{"FILL-1": 1, "FILL-2": 1, "FILL-3": 1}, fillRepairHour)
	for _, key := range []string{"FILL-1", "FILL-2", "FILL-3"} {
		rig.openIssue(key)
	}
	closed := map[string]time.Duration{"FILL-1": 24 * time.Hour, "FILL-2": 90 * 24 * time.Hour}
	number := 0
	for _, key := range []string{"FILL-1", "FILL-2"} {
		ago := closed[key]
		number++
		if _, err := rig.pool.Exec(rig.ctx, `update issues set closed_at = $2 where key = $1`, key, rig.start.Add(-ago)); err != nil {
			t.Fatalf("close %s: %v", key, err)
		}
		issue := key
		if err := delivery.UpsertPullRequestHead(rig.ctx, rig.pool, nil, delivery.PullRequestHead{
			Repo: "acme/widgets", Number: number, HeadSHA: fmt.Sprintf("%040d", number),
			HeadRef: "legion/" + key, BaseRef: "main", State: "merged", IssueKey: &issue,
			AttributionSource: "branch", AttributionComplete: true,
		}); err != nil {
			t.Fatalf("store the merged pull request of %s: %v", key, err)
		}
	}

	if code := rig.run.run(rig.ctx); code != 0 {
		t.Fatalf("the fill answered %d, want 0; it printed:\n%s", code, rig.out.String())
	}
	if rig.settler.settles["FILL-1"] != 1 {
		t.Errorf("the fill settled FILL-1, closed yesterday with a merged pull request, %d times; want once", rig.settler.settles["FILL-1"])
	}
	if rig.settler.settles["FILL-2"] != 0 {
		t.Errorf("the fill settled FILL-2, closed 90 days ago, %d times; want none", rig.settler.settles["FILL-2"])
	}
	if rig.settler.settles["FILL-3"] != 1 {
		t.Errorf("the fill settled FILL-3, still open, %d times; want once", rig.settler.settles["FILL-3"])
	}
}

// Every settle the fill makes names the fill as its writer, stamps its unread rows with the run's
// own id, takes no cap of reads, and paces itself on the share's last permit, behind ready repair.
func TestTheFillSettlesAsTheLastCallerOfTheShare(t *testing.T) {
	t.Parallel()
	rig := newFillRig(t, map[string]int{"FILL-1": 1}, fillRepairHour)
	rig.openIssue("FILL-1")
	if code := rig.run.run(rig.ctx); code != 0 {
		t.Fatalf("the fill answered %d, want 0; it printed:\n%s", code, rig.out.String())
	}
	if len(rig.settler.policies) != 1 {
		t.Fatalf("the fill made %d settles, want one", len(rig.settler.policies))
	}
	policy := rig.settler.policies[0]
	if policy.Writer != "fill" || policy.RefuseOnFailure || !strings.HasSuffix(policy.FailedBy, ":FILL-1") {
		t.Errorf("the fill settled under %+v, want writer fill, no refusal on failure, and an id naming the issue", policy)
	}
	if err := (&delivery.SendAllowance{Pool: rig.pool, Name: fillRepairName, PerHour: fillRepairHour}).
		HoldPriority(rig.ctx, time.Minute); err != nil {
		t.Fatalf("hold the share's priority: %v", err)
	}
	if err := policy.Permit(rig.ctx); err == nil {
		t.Error("the fill's permit was admitted while the repair held the share's priority, want it refused as a last caller's")
	}
}

// results-fill is a subcommand of envoy-dispatch, and refuses an argument it does not take.
func TestResultsFillIsAnOperatorsSubcommand(t *testing.T) {
	t.Parallel()
	if !slices.ContainsFunc(subcommands, func(s subcommand) bool { return s.name == "results-fill" }) {
		t.Fatal("envoy-dispatch has no results-fill subcommand")
	}
	var out bytes.Buffer
	if code := runResultsFill(t.Context(), []string{"--hours", "not-hours"}, envGetter(map[string]string{}), &out, &out, clock.Real()); code != 2 {
		t.Errorf("results-fill --hours not-hours answered %d, want 2; it printed:\n%s", code, out.String())
	}
}

// The server gives the delivery intakes the results settler, and only the one wiring does: a
// results route or another loop that built its own would settle facts no intake event settles.
// The control: the scan finds the module's own files, startup_delivery.go among them.
func TestTheServerWiresTheSettlerIntoIntake(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "..")
	var scanned int
	wiring := map[string]bool{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && path != root && (entry.Name() == "node_modules" || strings.HasPrefix(entry.Name(), ".")) {
			return filepath.SkipDir
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		text, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		scanned++
		if strings.Contains(string(text), "delivery.WithResultsSettler(") {
			relative, _ := filepath.Rel(root, path)
			wiring[filepath.ToSlash(relative)] = true
		}
		return nil
	})
	if err != nil {
		t.Fatalf("scan the module: %v", err)
	}
	var files []string
	for file := range wiring {
		files = append(files, file)
	}
	slices.Sort(files)
	if scanned < 500 || !slices.Equal(files, []string{"cmd/dispatch/startup_delivery.go"}) {
		t.Errorf("the scan read %d Go files and found the settler given to the intakes in %v, want only cmd/dispatch/startup_delivery.go",
			scanned, files)
	}
}
