package policy_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	fanout "github.com/sjawhar/envoy/internal/cipher/reread"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/advisory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The scheduled loader's rows run real processes' Currents (policy.NewCurrentOn) over one real
// PostgreSQL database, each on a fake Go clock of its own. Two clocks are in play and never mixed.
// The fakes drive Go's period arithmetic, timers, attempt deadlines and listing starts; nothing a
// fake does moves PostgreSQL's clock, which alone judges a claim's expiry, a period's end and a
// retry's time. So every row runs on a period PostgreSQL holds current and far from both of its
// ends (periodBefore), and makes a retry or a takeover due by writing the private period row
// relative to PostgreSQL's own clock, never by moving a fake. No row depends on how near the wall
// clock stands to a real five-minute boundary.

// dbClock is PostgreSQL's clock on st, read now.
func dbClock(t *testing.T, st *store.Store) time.Time {
	t.Helper()
	var now time.Time
	if err := st.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	return now.UTC()
}

// periodBefore answers a scheduled period length, a whole number of seconds, whose epoch-aligned
// period began, by PostgreSQL's clock read now, exactly ago before the whole second that clock
// reads, and that period's start. The length is that second less ago, so floor(now/length) is 1:
// the period runs from length to twice it, decades past now.
func periodBefore(t *testing.T, st *store.Store, ago time.Duration) (time.Duration, time.Time) {
	t.Helper()
	seconds := dbClock(t, st).Unix() - int64(ago/time.Second)
	return time.Duration(seconds) * time.Second, time.Unix(seconds, 0).UTC()
}

// periodEndingIn answers a period length whose epoch-aligned period, by PostgreSQL's clock read
// now, ends left after it, a second more at most, and that period's start: half of that end.
func periodEndingIn(t *testing.T, st *store.Store, left time.Duration) (time.Duration, time.Time) {
	t.Helper()
	end := dbClock(t, st).Unix() + int64(left/time.Second)
	seconds := (end + 1) / 2
	return time.Duration(seconds) * time.Second, time.Unix(seconds, 0).UTC()
}

// leaseRig is a revisionRig whose replicas run the scheduled loader on every, a period PostgreSQL
// holds current that began at start, a minute before the rig was made (periodBefore). A replica
// whose fake starts a second before start meets the period's boundary when the test moves it
// there.
type leaseRig struct {
	*revisionRig
	every time.Duration
	start time.Time
}

func newLeaseRig(t *testing.T) *leaseRig {
	t.Helper()
	r := newRevisionRig(t)
	every, start := periodBefore(t, r.st, time.Minute)
	// The request machines a row builds sign their objects by the wall clock, so their own clock
	// stands at the database's.
	r.clock = clocktest.New(dbClock(t, r.st))
	return &leaseRig{revisionRig: r, every: every, start: start}
}

// seconds is the rig's period length as the period row keys it.
func (r *leaseRig) seconds() int64 { return int64(r.every / time.Second) }

// before is a moment a second before the rig's period start, where a replica that is to meet its
// boundary starts.
func (r *leaseRig) before() time.Time { return r.start.Add(-time.Second) }

// after is a moment a second past the rig's period start, where a replica that must meet no
// boundary during the row starts.
func (r *leaseRig) after() time.Time { return r.start.Add(time.Second) }

// leaseView is one replica's view of the rig's store: a policytest.StaleStore that counts every
// List it is asked (calls), failed and held ones included, and can hold its next List (holdNext)
// or its next value Read (holdNextRead).
type leaseView struct {
	*policytest.StaleStore
	calls    atomic.Int64
	mu       sync.Mutex
	next     *storeHold
	nextRead *storeHold
}

// storeHold is one held store call: entered closes once the call is held, and closing release lets
// it go on. A hold that ends with its context answers that context's error once it ends first.
type storeHold struct {
	entered, release chan struct{}
	endsWithContext  bool
}

func newHold(endsWithContext bool) *storeHold {
	return &storeHold{entered: make(chan struct{}), release: make(chan struct{}), endsWithContext: endsWithContext}
}

// wait holds the call h holds, on ctx.
func (h *storeHold) wait(ctx context.Context) error {
	close(h.entered)
	if !h.endsWithContext {
		<-h.release
		return nil
	}
	select {
	case <-h.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (v *leaseView) holdNext(endsWithContext bool) *storeHold {
	h := newHold(endsWithContext)
	v.mu.Lock()
	v.next = h
	v.mu.Unlock()
	return h
}

func (v *leaseView) holdNextRead() *storeHold {
	h := newHold(false)
	v.mu.Lock()
	v.nextRead = h
	v.mu.Unlock()
	return h
}

func (v *leaseView) List(ctx context.Context, prefix string, opts secretstore.ReadOptions) ([]secretstore.Listing, error) {
	v.calls.Add(1)
	v.mu.Lock()
	h := v.next
	v.next = nil
	v.mu.Unlock()
	if h != nil {
		if err := h.wait(ctx); err != nil {
			return nil, err
		}
	}
	return v.StaleStore.List(ctx, prefix, opts)
}

func (v *leaseView) Read(ctx context.Context, source string, opts secretstore.ReadOptions) (string, error) {
	v.mu.Lock()
	h := v.nextRead
	v.nextRead = nil
	v.mu.Unlock()
	if h != nil {
		if err := h.wait(ctx); err != nil {
			return "", err
		}
	}
	return v.StaleStore.Read(ctx, source, opts)
}

// pin makes view answer listing, the store as it stood when the row read it, for its List and for
// each Describe of a source listing holds; unpin makes it answer the store live again.
func pin(view *leaseView, listing []secretstore.Listing) {
	view.Listed = listing
	view.Described = make(map[string]secretstore.Listing, len(listing))
	for _, ls := range listing {
		view.Described[ls.ID] = ls
	}
}

func unpin(view *leaseView) { view.Listed, view.Described = nil, nil }

// watched is a policy.Revisions over the rig's store that counts its head reads, identity reads,
// commits and claims. It runs afterHead, once, after the next head read has returned and before
// its caller sees it: a barrier after the one complete head a follower captures; and afterClaim,
// once, after the next claim transaction has committed and before its answer reaches the caller:
// an answer that comes back late.
type watched struct {
	policy.Revisions
	heads, identities, commits, claims atomic.Int64
	afterHead, afterClaim              atomic.Pointer[func()]
}

func (w *watched) PolicyHead(ctx context.Context) (policyrev.Head, error) {
	head, err := w.Revisions.PolicyHead(ctx)
	w.heads.Add(1)
	if after := w.afterHead.Swap(nil); after != nil {
		(*after)()
	}
	return head, err
}

func (w *watched) PolicyIdentity(ctx context.Context) (policyrev.Head, error) {
	w.identities.Add(1)
	return w.Revisions.PolicyIdentity(ctx)
}

func (w *watched) CommitPolicyRevision(ctx context.Context, candidate policyrev.Candidate) (policyrev.Head, error) {
	w.commits.Add(1)
	return w.Revisions.CommitPolicyRevision(ctx, candidate)
}

func (w *watched) ClaimPolicyLoad(ctx context.Context, request policyrev.LoaderRequest) (policyrev.LoaderAnswer, error) {
	w.claims.Add(1)
	answer, err := w.Revisions.ClaimPolicyLoad(ctx, request)
	if after := w.afterClaim.Swap(nil); after != nil {
		(*after)()
	}
	return answer, err
}

// replica is one broker process of the rig: its Current on a fake clock of its own, its view of the
// store, its revisions counter, its own metrics registry and its claimant identity.
type replica struct {
	*policy.Current
	clock     *clocktest.Fake
	view      *leaseView
	revisions *watched
	registry  *metrics.Registry
	claimant  string
	stop      context.CancelFunc
}

// replica starts one process of the rig on the rig's store, its fake standing at at, and fails t
// when its first loads fail. It waits for the initial scheduling inspection to finish and the
// scheduler to arm its next boundary or recheck timer. configure edits its loader before it starts.
func (r *leaseRig) replica(at time.Time, configure ...func(*policy.Loader)) *replica {
	r.t.Helper()
	rep, err := r.startReplica(r.st, at, configure...)
	if err != nil {
		r.t.Fatalf("start a replica: %v", err)
	}
	rep.awaitWake(r.t)
	return rep
}

// startReplica is replica over base's revisions, answering the start's error.
func (r *leaseRig) startReplica(base policy.Revisions, at time.Time, configure ...func(*policy.Loader)) (*replica, error) {
	rep := &replica{
		clock:     clocktest.New(at),
		view:      &leaseView{StaleStore: &policytest.StaleStore{Store: r.secrets, Lag: policytest.ListLag}},
		revisions: &watched{Revisions: base},
		registry:  metrics.New(),
		claimant:  uuid.NewString(),
	}
	loader := r.loader
	loader.Store, loader.Revisions, loader.Claimant = rep.view, rep.revisions, rep.claimant
	loader.StoreReads, loader.FullLoads = policy.NewStoreReads(rep.registry), policy.NewFullLoads(rep.registry)
	for _, edit := range configure {
		edit(&loader)
	}
	ctx, stop := context.WithCancel(r.t.Context())
	rep.stop = stop
	current, err := policy.NewCurrentOn(ctx, loader, r.every, rep.clock)
	if err != nil {
		stop()
		return nil, err
	}
	rep.Current = current
	policy.NewPolicyGauges(rep.registry, current)
	return rep, nil
}

// series is the sample registry writes for name with labels, as its text.
func series(t *testing.T, registry *metrics.Registry, name, labels string) string {
	t.Helper()
	prefix := name + labels + " "
	text := string(registry.Text(name))
	for line := range strings.SplitSeq(text, "\n") {
		if value, ok := strings.CutPrefix(line, prefix); ok {
			return value
		}
	}
	t.Fatalf("%s%s has no sample in\n%s", name, labels, text)
	return ""
}

// loads is rep's broker_policy_full_loads_total of cause and result.
func (rep *replica) loads(t *testing.T, cause, result string) int64 {
	t.Helper()
	n, err := strconv.ParseInt(series(t, rep.registry, "broker_policy_full_loads_total", fmt.Sprintf(`{cause="%s",result="%s"}`, cause, result)), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// rawLists is rep's unchanged broker_policy_store_reads_total{read="list"}.
func (rep *replica) rawLists(t *testing.T) int64 {
	t.Helper()
	n, err := strconv.ParseInt(series(t, rep.registry, "broker_policy_store_reads_total", `{read="list"}`), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// served is rep's broker_policy_loader_served_period_start_seconds.
func (rep *replica) served(t *testing.T) float64 {
	t.Helper()
	v, err := strconv.ParseFloat(series(t, rep.registry, "broker_policy_loader_served_period_start_seconds", ""), 64)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// evidence is rep's load evidence: its view's actual List calls ("calls"), its raw list counter
// ("raw"), and each cause and result of its full-load counter ("cause/result").
func (rep *replica) evidence(t *testing.T) map[string]int64 {
	t.Helper()
	e := map[string]int64{"calls": rep.view.calls.Load(), "raw": rep.rawLists(t)}
	for _, cause := range []string{"initial", "scheduled", "catch_up"} {
		for _, result := range []string{"success", "failure", "lost_claim"} {
			if result == "lost_claim" && cause != "scheduled" {
				continue
			}
			e[cause+"/"+result] = rep.loads(t, cause, result)
		}
	}
	return e
}

// requireEvidence fails t unless rep's evidence moved from before by want exactly: a key want
// leaves out by nothing.
func requireEvidence(t *testing.T, rep *replica, before, want map[string]int64) {
	t.Helper()
	after := rep.evidence(t)
	for key, was := range before {
		if got := after[key] - was; got != want[key] {
			t.Errorf("%s moved by %d, want %d (before %v, after %v)", key, got, want[key], before, after)
		}
	}
}

// awaitWake waits until rep's scheduler waits on its one timer, at the next boundary or at a
// recheck, with no claim or release statement bound (15 seconds), attempt bound or head-follow
// bound (policyrev.LoaderAttempt) pending beside it, and answers the moment that timer is armed
// for. rep's fake does not move meanwhile.
func (rep *replica) awaitWake(t *testing.T) time.Time {
	t.Helper()
	armed := testwait.Until(t, "the scheduler to wait on its one timer alone", func() ([]time.Time, bool) {
		now, armed := rep.clock.Now(), rep.clock.Armed()
		return armed, len(armed) == 1 && !armed[0].Equal(now.Add(15*time.Second)) && !armed[0].Equal(now.Add(policyrev.LoaderAttempt))
	})
	return armed[0]
}

// fire moves rep's fake to at, at or past the rig's period start, which fires its boundary tick
// for the period's start however late, once the scheduler has armed it.
func (r *leaseRig) fire(t *testing.T, rep *replica, at time.Time) {
	t.Helper()
	rep.clock.AwaitArmedAt(t, "the replica's period boundary", r.start)
	rep.clock.Set(at)
}

// tick is fire and then awaitWake.
func (r *leaseRig) tick(t *testing.T, rep *replica, at time.Time) time.Time {
	t.Helper()
	r.fire(t, rep, at)
	return rep.awaitWake(t)
}

// row is the rig's period row as stored.
func (r *leaseRig) row(t *testing.T) policyrev.LoaderPeriod {
	t.Helper()
	p, err := r.st.PolicyLoaderPeriod(t.Context(), r.seconds())
	if err != nil {
		t.Fatalf("read the period row: %v", err)
	}
	return p
}

// exec runs a private statement on the rig's database, as a writer other than the broker would.
func (r *leaseRig) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := r.st.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// expire makes the rig's period row's claim lapse a microsecond before PostgreSQL's clock.
func (r *leaseRig) expire(t *testing.T) {
	t.Helper()
	r.exec(t, `update policy_loader_periods set claim_until=clock_timestamp() - interval '1 microsecond' where period_seconds=$1`, r.seconds())
}

// retryDue makes the rig's period row's retry fall due a microsecond before PostgreSQL's clock,
// for the process whose attempt failed too where failedToo (policyrev.LoaderRecheck earlier).
func (r *leaseRig) retryDue(t *testing.T, failedToo bool) {
	t.Helper()
	slack := time.Microsecond
	if failedToo {
		slack += policyrev.LoaderRecheck
	}
	r.exec(t, `update policy_loader_periods set retry_at=clock_timestamp() - make_interval(secs => $2) where period_seconds=$1`, r.seconds(), slack.Seconds())
}

// claim is the store's claim of the rig's period for claimant, failing t on an error.
func (r *leaseRig) claim(t *testing.T, claimant string) policyrev.LoaderAnswer {
	t.Helper()
	answer, err := r.st.ClaimPolicyLoad(t.Context(), policyrev.LoaderRequest{PeriodSeconds: r.seconds(), PeriodStart: r.start, ClaimantID: claimant})
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	return answer
}

// commitElsewhere has another process, a replica of the rig with a live view, change name's tag and
// commit the complete revision that change makes, and answers the head it left.
func (r *leaseRig) commitElsewhere(t *testing.T, other *replica, name, tag, value string) policyrev.Head {
	t.Helper()
	head, err := policytest.CommitThrough(t.Context(), r.st, other.Current, func() { r.retag(name, tag, value) })
	if err != nil {
		t.Fatalf("commit elsewhere: %v", err)
	}
	return head
}

// awaitLoads waits until rep's full-load counter of cause and result reads want.
func (rep *replica) awaitLoads(t *testing.T, cause, result string, want int64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the replica's %s,%s loads to reach %d", cause, result, want), func() (int64, bool) {
		got := rep.loads(t, cause, result)
		return got, got == want
	})
}

// awaitFollowed waits until rep's head follower has woken on the hint the row just gave and gone
// idle again: no follow bound pending on its fake.
func (rep *replica) awaitFollowed(t *testing.T) {
	t.Helper()
	testwait.Until(t, "the replica's head follower to finish", func() ([]time.Time, bool) {
		now, armed := rep.clock.Now(), rep.clock.Armed()
		for _, at := range armed {
			if at.Equal(now.Add(policyrev.LoaderAttempt)) {
				return armed, false
			}
		}
		return armed, true
	})
}

// gatedDial is a dial of a replica's LISTEN connection that waits while shut and dials again once
// opened, so a row can keep a hub from reconnecting while it commits a hint nobody hears.
type gatedDial struct {
	st   *store.Store
	mu   sync.Mutex
	gate chan struct{}
}

func (g *gatedDial) dial(ctx context.Context) (*pgx.Conn, error) {
	g.mu.Lock()
	gate := g.gate
	g.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return g.st.Listener(ctx)
}

func (g *gatedDial) shut() {
	g.mu.Lock()
	g.gate = make(chan struct{})
	g.mu.Unlock()
}

func (g *gatedDial) open() {
	g.mu.Lock()
	close(g.gate)
	g.gate = nil
	g.mu.Unlock()
}

// listen runs a LISTEN connection for rep as cmd/cipherd's policyListener wires the broker's one:
// a pglisten.Hub over dial carrying the reread fan-out's receiving half, under rep's claimant as
// its sender and rereading through refresh (rep's RefreshOne where nil), and the head hints, which
// with each LISTEN that succeeds wake rep's head follower. It waits for the first LISTEN and
// answers the channel each later one signals on; the hub stops when t ends.
func (r *leaseRig) listen(t *testing.T, rep *replica, dial func(context.Context) (*pgx.Conn, error), refresh func(context.Context, string) error) <-chan struct{} {
	t.Helper()
	if dial == nil {
		dial = r.st.Listener
	}
	if refresh == nil {
		refresh = func(ctx context.Context, name string) error {
			_, err := rep.RefreshOne(ctx, name)
			if errors.Is(err, policy.ErrValueUnchecked) {
				return nil
			}
			return err
		}
	}
	connected := make(chan struct{}, 1)
	hub := &pglisten.Hub{Owner: "broker", Dial: dial}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := (&fanout.Listener{Sender: rep.claimant, Refresh: refresh, OnConnected: func() {
		select {
		case connected <- struct{}{}:
		default:
		}
	}}).Register(ctx, hub)
	hub.Handle(policyrev.HeadChangedChannel, func(string) { rep.HeadChanged() })
	hub.OnConnected(rep.HeadChanged)
	ran := make(chan struct{})
	go func() {
		defer close(ran)
		hub.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the replica's hub to stop", ran)
		testwait.Receive(t, "the replica's reread worker to stop", stopped)
	})
	testwait.Receive(t, "the replica's first LISTEN", connected)
	return connected
}

// dropListeners ends every LISTEN connection on the rig's database and waits until none is left.
func (r *leaseRig) dropListeners(t *testing.T) {
	t.Helper()
	r.exec(t, `select pg_terminate_backend(pid) from pg_stat_activity where datname=current_database() and pid <> pg_backend_pid() and query like 'listen %'`)
	testwait.Until(t, "the LISTEN connections to end", func() (int, bool) {
		var n int
		if err := r.st.Pool.QueryRow(t.Context(), `select count(*) from pg_stat_activity where datname=current_database() and pid <> pg_backend_pid() and query like 'listen %'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n, n == 0
	})
}

// TestFourReplicasMakeOneListingPerPeriod: four initialized replicas meet one period's boundary at
// once. Their initialization is counted apart, as initial loads. Exactly one of them lists the
// store for the scheduled load, its commit marks the period served, and only its own gauge reads
// the period's start; a replica that found that claim held looks again at its recheck, finds the
// period served and lists nothing. Control: lock-only scheduling with no durable period lets each
// replica list in turn.
func TestFourReplicasMakeOneListingPerPeriod(t *testing.T) {
	t.Parallel()
	r := newLeaseRig(t)
	replicas := make([]*replica, 4)
	before := make([]int64, 4)
	for i := range replicas {
		replicas[i] = r.replica(r.before())
		if got := replicas[i].loads(t, "initial", "success"); got != 1 {
			t.Fatalf("replica %d counted %d initial loads; want its one", i, got)
		}
		replicas[i].clock.AwaitArmedAt(t, "the replica's period boundary", r.start)
		before[i] = replicas[i].view.calls.Load()
	}
	revisions, rows := r.counts()
	for _, rep := range replicas {
		rep.clock.Set(r.start)
	}
	var server *replica
	lists, successes := int64(0), int64(0)
	for i, rep := range replicas {
		rep.awaitWake(t)
		lists += rep.view.calls.Load() - before[i]
		successes += rep.loads(t, "scheduled", "success")
		switch got := rep.served(t); {
		case got == float64(r.start.Unix()):
			if server != nil {
				t.Fatal("two replicas' gauges read the period they served")
			}
			server = rep
		case !math.IsNaN(got):
			t.Fatalf("replica %d's served gauge reads %v; want NaN, it served nothing", i, got)
		}
	}
	if lists != 1 || successes != 1 || server == nil {
		t.Fatalf("the period's scheduled listings = %d, successes = %d, server found = %t; want one of each", lists, successes, server != nil)
	}
	if row := r.row(t); !row.Served || row.ClaimantID != server.claimant || !row.PeriodStart.Equal(r.start) || row.AttemptNumber != 1 || row.PeriodSeconds != r.seconds() {
		t.Fatalf("the period row = %+v; want the serving replica's first attempt of the period, served", row)
	}
	requireCounts(t, r.revisionRig, revisions, rows)
	for _, rep := range replicas {
		if rep == server {
			continue
		}
		if at := rep.awaitWake(t); at.Before(r.start.Add(r.every)) {
			rep.clock.Set(at)
			rep.awaitWake(t)
		}
	}
	total := int64(0)
	for i, rep := range replicas {
		total += rep.view.calls.Load() - before[i]
	}
	if total != 1 {
		t.Fatalf("after every recheck the replicas listed the store %d times for the period; want once", total)
	}
}

// TestStaggeredReplicasDoNotRepeatAServedPeriod: four replicas' ticks for one period fall
// staggered within it, the later ones overdue - due at the period's start, taken 30 seconds, two
// minutes and four minutes late. The first serves the period; each overdue tick keeps its due time,
// reads the durable served period and lists nothing. Control: a lock without durable periods, or
// ignoring the served row, lists again for each.
func TestStaggeredReplicasDoNotRepeatAServedPeriod(t *testing.T) {
	t.Parallel()
	r := newLeaseRig(t)
	lates := []time.Duration{0, 30 * time.Second, 2 * time.Minute, 4 * time.Minute}
	replicas := make([]*replica, len(lates))
	before := make([]int64, len(lates))
	for i := range replicas {
		replicas[i] = r.replica(r.before())
		before[i] = replicas[i].view.calls.Load()
	}
	for i, rep := range replicas {
		if at := r.tick(t, rep, r.start.Add(lates[i])); !at.Equal(r.start.Add(r.every)) {
			t.Fatalf("replica %d, its tick %v late, waits next until %s; want the next period's boundary %s", i, lates[i], at, r.start.Add(r.every))
		}
	}
	for i, rep := range replicas {
		want := int64(0)
		if i == 0 {
			want = 1
		}
		if got := rep.view.calls.Load() - before[i]; got != want {
			t.Fatalf("replica %d, %v late, listed the store %d times; want %d", i, lates[i], got, want)
		}
		if got := rep.loads(t, "scheduled", "success"); got != want {
			t.Fatalf("replica %d counted %d scheduled successes; want %d", i, got, want)
		}
	}
	if row := r.row(t); !row.Served || row.ClaimantID != replicas[0].claimant || row.AttemptNumber != 1 {
		t.Fatalf("the period row = %+v; want the first replica's attempt, served", row)
	}
}

// TestRestartKeepsTheServedPeriod: a replica started in a served period lists only for its own
// initialization and never repeats the period's scheduled load; one started where the period's
// attempt failed takes part in its retry; and one started in a period no process has claimed
// creates no attempt of it, waiting for the next boundary. Control: process-only served state
// repeats the served period.
func TestRestartKeepsTheServedPeriod(t *testing.T) {
	t.Parallel()
	t.Run("served_period", func(t *testing.T) {
		t.Parallel()
		r := newLeaseRig(t)
		first := r.replica(r.before())
		r.tick(t, first, r.start)
		served := r.row(t)
		restarted := r.replica(r.start.Add(10 * time.Second))
		if at := restarted.awaitWake(t); !at.Equal(r.start.Add(r.every)) {
			t.Fatalf("the restarted replica waits until %s; want the next period's boundary %s", at, r.start.Add(r.every))
		}
		if got := restarted.view.calls.Load(); got != 1 {
			t.Fatalf("the restarted replica listed the store %d times; want its own initialization alone", got)
		}
		if got := restarted.loads(t, "initial", "success"); got != 1 {
			t.Fatalf("the restarted replica counted %d initial loads; want one", got)
		}
		if got := restarted.served(t); !math.IsNaN(got) {
			t.Fatalf("the restarted replica's served gauge reads %v; want NaN, another process served the period", got)
		}
		if row := r.row(t); row != served {
			t.Fatalf("the restart changed the period row from %+v to %+v", served, row)
		}
	})
	t.Run("unserved_retry", func(t *testing.T) {
		t.Parallel()
		r := newLeaseRig(t)
		first := r.replica(r.before())
		r.secrets.FailNext("list", errors.New("fixture: the listing failed"))
		r.tick(t, first, r.start)
		if row := r.row(t); row.Served || row.RetryAt.IsZero() {
			t.Fatalf("the failed attempt left the period row %+v; want it released with a retry time", row)
		}
		restarted := r.replica(r.start.Add(10 * time.Second))
		recheck := restarted.awaitWake(t)
		if !recheck.Before(r.start.Add(r.every)) {
			t.Fatalf("the restarted replica waits until %s; want a recheck of the period's pending retry", recheck)
		}
		r.retryDue(t, false)
		restarted.clock.Set(recheck)
		restarted.awaitWake(t)
		row := r.row(t)
		if !row.Served || row.ClaimantID != restarted.claimant || row.AttemptNumber != 2 {
			t.Fatalf("the period row after the restarted replica's recheck = %+v; want its second attempt, served", row)
		}
		if got := restarted.view.calls.Load(); got != 2 {
			t.Fatalf("the restarted replica listed the store %d times; want its initialization and the retry", got)
		}
	})
	t.Run("no_row_no_attempt", func(t *testing.T) {
		t.Parallel()
		r := newLeaseRig(t)
		restarted := r.replica(r.start.Add(10 * time.Second))
		if at := restarted.awaitWake(t); !at.Equal(r.start.Add(r.every)) {
			t.Fatalf("a replica started mid-period waits until %s; want the next period's boundary %s", at, r.start.Add(r.every))
		}
		if row := r.row(t); row.Found {
			t.Fatalf("a replica started mid-period with no period row created %+v; want no attempt", row)
		}
		if got := restarted.view.calls.Load(); got != 1 {
			t.Fatalf("the replica listed the store %d times; want its initialization alone", got)
		}
	})
}

// TestNextPeriodListsAgain: a period row of the period before the rig's, served, admits the rig's
// period's first attempt, which lists once and serves it; and each claim-state row of the store's
// claim transaction, decided at PostgreSQL's clock, takes the claim or refuses it as its row says.
func TestNextPeriodListsAgain(t *testing.T) {
	t.Parallel()
	r := newLeaseRig(t)
	previous := r.start.Add(-r.every)
	t.Run("prior_period_served_lists_again", func(t *testing.T) {
		r.exec(t, `insert into policy_loader_periods values ($1, $2, gen_random_uuid(), gen_random_uuid(), $2, 3, null, true)`, r.seconds(), previous)
		rep := r.replica(r.before())
		before := rep.view.calls.Load()
		r.tick(t, rep, r.start)
		if got := rep.view.calls.Load() - before; got != 1 {
			t.Fatalf("the next period's scheduled load listed the store %d times; want once", got)
		}
		row := r.row(t)
		if !row.PeriodStart.Equal(r.start) || row.AttemptNumber != 1 || !row.Served || row.ClaimantID != rep.claimant || !row.RetryAt.IsZero() {
			t.Fatalf("the period row = %+v; want the next period's first attempt, served", row)
		}
		rep.stop()
	})
	reset := func(t *testing.T) { r.exec(t, `delete from policy_loader_periods`) }
	t.Run("no_row_one_of_contenders_claims", func(t *testing.T) {
		reset(t)
		answers := make(chan policyrev.LoaderAnswer, 4)
		for range 4 {
			go func() {
				answer, err := r.st.ClaimPolicyLoad(context.Background(), policyrev.LoaderRequest{PeriodSeconds: r.seconds(), PeriodStart: r.start, ClaimantID: uuid.NewString()})
				if err != nil {
					t.Error(err)
				}
				answers <- answer
			}()
		}
		claimed := 0
		for range 4 {
			if answer := testwait.Receive(t, "a contender's claim", answers); answer.State == policyrev.LoaderClaimed {
				claimed++
				if answer.Claim.AttemptNumber != 1 || answer.Claim.AttemptID == "" || answer.Budget != policyrev.LoaderAttempt {
					t.Fatalf("the claim = %+v; want attempt 1 with its whole budget", answer)
				}
			}
		}
		if claimed != 1 {
			t.Fatalf("%d of four contenders claimed the unclaimed period; want one", claimed)
		}
	})
	t.Run("older_period_replaced_newer_due", func(t *testing.T) {
		reset(t)
		r.exec(t, `insert into policy_loader_periods values ($1, $2, gen_random_uuid(), gen_random_uuid(), $2, 4, $2, true)`, r.seconds(), previous)
		answer := r.claim(t, uuid.NewString())
		row := r.row(t)
		if answer.State != policyrev.LoaderClaimed || row.AttemptNumber != 1 || row.Served || !row.RetryAt.IsZero() || !row.PeriodStart.Equal(r.start) {
			t.Fatalf("a claim over the older period's row = %+v, row %+v; want attempt 1 of the new period, unserved", answer, row)
		}
	})
	t.Run("same_period_served", func(t *testing.T) {
		reset(t)
		r.exec(t, `insert into policy_loader_periods values ($1, $2, gen_random_uuid(), gen_random_uuid(), $2, 1, null, true)`, r.seconds(), r.start)
		before := r.row(t)
		if answer := r.claim(t, uuid.NewString()); answer.State != policyrev.LoaderServed || answer.Recheck != 0 {
			t.Fatalf("a claim of a served period = %+v; want served, looking again at the next period", answer)
		}
		if row := r.row(t); row != before {
			t.Fatalf("the refused claim changed the row from %+v to %+v", before, row)
		}
	})
	t.Run("same_period_live_claim", func(t *testing.T) {
		reset(t)
		holder := r.claim(t, uuid.NewString())
		answer := r.claim(t, uuid.NewString())
		ended := dbClock(t, r.st)
		if answer.State != policyrev.LoaderHeld {
			t.Fatalf("a claim beside a live claim = %+v; want held", answer)
		}
		if expiry := holder.Claim.ClaimUntil.Sub(ended); answer.Recheck <= 0 || answer.Recheck > policyrev.LoaderRecheck || answer.Recheck >= expiry {
			t.Fatalf("the held claim's recheck is %v; want one within five seconds, before the claim's expiry %v later, so a release ahead of that expiry is found", answer.Recheck, expiry)
		}
	})
	t.Run("same_period_expired_attempt", func(t *testing.T) {
		reset(t)
		first := r.claim(t, uuid.NewString())
		r.expire(t)
		next := r.claim(t, uuid.NewString())
		if next.State != policyrev.LoaderClaimed || next.Claim.AttemptNumber != 2 || next.Claim.AttemptID == first.Claim.AttemptID {
			t.Fatalf("a claim after the first attempt expired = %+v; want attempt 2 under a new identity (the first was %s)", next, first.Claim.AttemptID)
		}
	})
	t.Run("same_period_retry_in_future", func(t *testing.T) {
		reset(t)
		failed := r.claim(t, uuid.NewString())
		if _, err := r.st.ReleasePolicyLoad(t.Context(), failed.Claim); err != nil {
			t.Fatal(err)
		}
		before := r.row(t)
		if answer := r.claim(t, uuid.NewString()); answer.State != policyrev.LoaderBackoff || answer.Recheck <= 0 || answer.Recheck > policyrev.LoaderBackoffAfter(1) {
			t.Fatalf("a claim before the retry time = %+v; want backoff until the retry time", answer)
		}
		if row := r.row(t); row != before {
			t.Fatalf("the refused claim changed the row from %+v to %+v", before, row)
		}
	})
	t.Run("same_period_retry_due_one_of_contenders_claims", func(t *testing.T) {
		reset(t)
		failed := r.claim(t, uuid.NewString())
		if _, err := r.st.ReleasePolicyLoad(t.Context(), failed.Claim); err != nil {
			t.Fatal(err)
		}
		r.retryDue(t, false)
		answers := make(chan policyrev.LoaderAnswer, 4)
		for range 4 {
			go func() {
				answer, err := r.st.ClaimPolicyLoad(context.Background(), policyrev.LoaderRequest{PeriodSeconds: r.seconds(), PeriodStart: r.start, ClaimantID: uuid.NewString()})
				if err != nil {
					t.Error(err)
				}
				answers <- answer
			}()
		}
		claimed := 0
		for range 4 {
			if testwait.Receive(t, "a contender's claim", answers).State == policyrev.LoaderClaimed {
				claimed++
			}
		}
		if claimed != 1 || r.row(t).AttemptNumber != 2 {
			t.Fatalf("%d of four contenders claimed the due retry (row %+v); want one, attempt 2", claimed, r.row(t))
		}
	})
	t.Run("later_period_stored_old_due", func(t *testing.T) {
		reset(t)
		r.claim(t, uuid.NewString())
		before := r.row(t)
		answer, err := r.st.ClaimPolicyLoad(t.Context(), policyrev.LoaderRequest{PeriodSeconds: r.seconds(), PeriodStart: previous, ClaimantID: uuid.NewString()})
		if err != nil || answer.State != policyrev.LoaderSuperseded {
			t.Fatalf("a claim of the older period over the later one's row = %+v, %v; want superseded", answer, err)
		}
		if row := r.row(t); row != before {
			t.Fatalf("the older due time changed the later period's row from %+v to %+v", before, row)
		}
	})
	t.Run("period_ended", func(t *testing.T) {
		reset(t)
		answer, err := r.st.ClaimPolicyLoad(t.Context(), policyrev.LoaderRequest{PeriodSeconds: r.seconds(), PeriodStart: previous, ClaimantID: uuid.NewString()})
		if err != nil || answer.State != policyrev.LoaderEnded {
			t.Fatalf("a claim of an ended period = %+v, %v; want ended", answer, err)
		}
		if row := r.row(t); row.Found {
			t.Fatalf("the refused claim of an ended period wrote %+v", row)
		}
	})
	t.Run("registry_lock_serializes_claims", func(t *testing.T) {
		reset(t)
		holder, err := r.st.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer holder.Rollback(context.Background())
		if err := advisory.Xact(t.Context(), holder, advisory.PolicyLoader()); err != nil {
			t.Fatal(err)
		}
		answered := make(chan policyrev.LoaderAnswer, 1)
		go func() {
			answer, err := r.st.ClaimPolicyLoad(context.Background(), policyrev.LoaderRequest{PeriodSeconds: r.seconds(), PeriodStart: r.start, ClaimantID: uuid.NewString()})
			if err != nil {
				t.Error(err)
			}
			answered <- answer
		}()
		waiters := storetest.AwaitLockWaiters(t, r.st.Pool, holder, 1)
		var advisoryWaits int
		if err := r.st.Pool.QueryRow(t.Context(), `select count(*) from pg_locks where pid=$1 and not granted and locktype='advisory'`, int32(waiters[0])).Scan(&advisoryWaits); err != nil {
			t.Fatal(err)
		}
		if advisoryWaits != 1 {
			t.Fatalf("the claim's backend %d holds %d ungranted advisory lock requests in pg_locks; want it waiting on the policy-loader class", waiters[0], advisoryWaits)
		}
		if row := r.row(t); row.Found {
			t.Fatalf("the waiting claim wrote %+v before it held the class", row)
		}
		if err := holder.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		if answer := testwait.Receive(t, "the claim once the class was released", answered); answer.State != policyrev.LoaderClaimed {
			t.Fatalf("the claim after the release = %+v; want claimed", answer)
		}
		if row := r.row(t); !row.Found || row.AttemptNumber != 1 {
			t.Fatalf("the committed claim's row = %+v; want attempt 1", row)
		}
	})
	t.Run("exact_instants", func(t *testing.T) {
		now := r.start.Add(time.Hour)
		self, other := uuid.NewString(), uuid.NewString()
		request := policyrev.LoaderRequest{PeriodSeconds: r.seconds(), PeriodStart: r.start, ClaimantID: self}
		held := policyrev.LoaderPeriod{Found: true, PeriodSeconds: r.seconds(), PeriodStart: r.start, AttemptID: uuid.NewString(), ClaimantID: other, AttemptNumber: 1}
		for _, row := range []struct {
			name    string
			row     policyrev.LoaderPeriod
			request policyrev.LoaderRequest
			state   policyrev.LoaderState
			recheck time.Duration
		}{
			{"claim_lapses_at_its_expiry", edited(held, func(p *policyrev.LoaderPeriod) { p.ClaimUntil = now }), request, policyrev.LoaderClaimed, 0},
			{"claim_live_a_microsecond_before", edited(held, func(p *policyrev.LoaderPeriod) { p.ClaimUntil = now.Add(time.Microsecond) }), request, policyrev.LoaderHeld, policyrev.LoaderRecheck},
			{"claim_live_a_whole_lease_before", edited(held, func(p *policyrev.LoaderPeriod) { p.ClaimUntil = now.Add(policyrev.LoaderLease) }), request, policyrev.LoaderHeld, policyrev.LoaderRecheck},
			{"retry_due_at_its_time", edited(held, func(p *policyrev.LoaderPeriod) { p.ClaimUntil, p.RetryAt = now.Add(-time.Minute), now }), request, policyrev.LoaderClaimed, 0},
			{"retry_pending_a_microsecond_before", edited(held, func(p *policyrev.LoaderPeriod) {
				p.ClaimUntil, p.RetryAt = now.Add(-time.Minute), now.Add(time.Microsecond)
			}), request, policyrev.LoaderBackoff, time.Microsecond},
			{"failed_claimant_due_five_seconds_later", edited(held, func(p *policyrev.LoaderPeriod) {
				p.ClaimantID, p.ClaimUntil, p.RetryAt = self, now.Add(-time.Minute), now.Add(-policyrev.LoaderRecheck)
			}), request, policyrev.LoaderClaimed, 0},
			{"failed_claimant_waits_a_microsecond_before", edited(held, func(p *policyrev.LoaderPeriod) {
				p.ClaimantID, p.ClaimUntil, p.RetryAt = self, now.Add(-time.Minute), now.Add(-policyrev.LoaderRecheck+time.Microsecond)
			}), request, policyrev.LoaderBackoff, time.Microsecond},
			{"period_ends_at_its_end", policyrev.LoaderPeriod{}, policyrev.LoaderRequest{PeriodSeconds: 300, PeriodStart: now.Add(-300 * time.Second), ClaimantID: self}, policyrev.LoaderEnded, 0},
			{"period_starts_at_its_start", policyrev.LoaderPeriod{}, policyrev.LoaderRequest{PeriodSeconds: 300, PeriodStart: now, ClaimantID: self}, policyrev.LoaderClaimed, 0},
			{"period_not_started_a_microsecond_before", policyrev.LoaderPeriod{}, policyrev.LoaderRequest{PeriodSeconds: 300, PeriodStart: now.Add(time.Microsecond), ClaimantID: self}, policyrev.LoaderNotStarted, time.Microsecond},
		} {
			t.Run(row.name, func(t *testing.T) {
				answer := policyrev.DecideClaim(row.row, row.request, now)
				if answer.State != row.state || answer.Recheck != row.recheck {
					t.Fatalf("DecideClaim = %+v; want %s with recheck %v", answer, row.state, row.recheck)
				}
			})
		}
		t.Run("period_end_caps_the_lease_and_budget", func(t *testing.T) {
			request := policyrev.LoaderRequest{PeriodSeconds: 300, PeriodStart: now.Add(-300*time.Second + time.Microsecond), ClaimantID: self}
			answer := policyrev.DecideClaim(policyrev.LoaderPeriod{}, request, now)
			if answer.State != policyrev.LoaderClaimed || !answer.Claim.ClaimUntil.Equal(now.Add(time.Microsecond)) || answer.Budget != time.Microsecond {
				t.Fatalf("a claim a microsecond before the period's end = %+v; want its lease and budget capped there", answer)
			}
			whole := policyrev.DecideClaim(policyrev.LoaderPeriod{}, policyrev.LoaderRequest{PeriodSeconds: 3600, PeriodStart: now, ClaimantID: self}, now)
			if !whole.Claim.ClaimUntil.Equal(now.Add(policyrev.LoaderLease)) || whole.Budget != policyrev.LoaderAttempt {
				t.Fatalf("a claim at a period's start = %+v; want a %v lease and a %v budget", whole, policyrev.LoaderLease, policyrev.LoaderAttempt)
			}
		})
	})
}

// edited is p with edit made to a copy of it.
func edited(p policyrev.LoaderPeriod, edit func(*policyrev.LoaderPeriod)) policyrev.LoaderPeriod {
	edit(&p)
	return p
}

// TestAFailedListingRetriesInItsPeriod: a scheduled load whose listing fails releases its own
// attempt with the shared retry time; a peer claims the period's next attempt when that retry
// falls due, under a new identity, and serves the same period. A peer that met the boundary while
// the failing attempt's claim still stood looks again within five seconds, finds the release and
// claims at the shared retry time, never waiting for the released claim's expiry. Its rows hold the
// release and backoff rules, each against PostgreSQL's clock. Control: next-period-only retry
// leaves the period unserved; rechecking a live claim only past its expiry leaves the peer waiting
// out a claim its holder already released.
func TestAFailedListingRetriesInItsPeriod(t *testing.T) {
	t.Parallel()
	t.Run("peer_retries_in_the_period", func(t *testing.T) {
		t.Parallel()
		r := newLeaseRig(t)
		failing, peer := r.replica(r.before()), r.replica(r.before())
		r.secrets.FailNext("list", errors.New("fixture: the listing failed"))
		failingBefore := failing.evidence(t)
		r.tick(t, failing, r.start)
		requireEvidence(t, failing, failingBefore, map[string]int64{"calls": 1, "raw": 1, "scheduled/failure": 1})
		released := r.row(t)
		if released.Served || released.RetryAt.IsZero() || released.ClaimantID != failing.claimant || released.AttemptNumber != 1 {
			t.Fatalf("the failed attempt left the period row %+v; want its attempt released with a retry time", released)
		}
		recheck := r.tick(t, peer, r.start)
		if !recheck.Before(r.start.Add(r.every)) {
			t.Fatalf("the peer waits until %s; want a recheck at the retry time within the period", recheck)
		}
		r.retryDue(t, false)
		peerBefore := peer.evidence(t)
		peer.clock.Set(recheck)
		peer.awaitWake(t)
		requireEvidence(t, peer, peerBefore, map[string]int64{"calls": 1, "raw": 1, "scheduled/success": 1})
		retried := r.row(t)
		if !retried.Served || retried.AttemptNumber != 2 || retried.AttemptID == released.AttemptID || retried.ClaimantID != peer.claimant || !retried.PeriodStart.Equal(r.start) {
			t.Fatalf("the period row after the retry = %+v; want the peer's second attempt of the same period, served, under a new identity", retried)
		}
		if got := failing.served(t); !math.IsNaN(got) {
			t.Fatalf("the failed replica's served gauge reads %v; want NaN", got)
		}
		if got := peer.served(t); got != float64(r.start.Unix()) {
			t.Fatalf("the peer's served gauge reads %v; want %d", got, r.start.Unix())
		}
	})
	t.Run("peer_finds_a_held_claims_early_release", func(t *testing.T) {
		t.Parallel()
		r := newLeaseRig(t)
		failing, peer := r.replica(r.before()), r.replica(r.before())
		hold := failing.view.holdNext(false)
		t.Cleanup(func() {
			select {
			case <-hold.release:
			default:
				close(hold.release)
			}
		})
		r.fire(t, failing, r.start)
		testwait.Receive(t, "the failing attempt's listing to be held", hold.entered)
		held := r.row(t)
		// The peer meets the boundary while that attempt's claim stands, LoaderLease from its
		// expiry, and looks again within five seconds. Its boundary tick also wakes its head
		// follower, which the row lets read the head and finish, so that the peer's later waits
		// are its scheduler's alone.
		identities := peer.revisions.identities.Load()
		recheck := r.tick(t, peer, r.start)
		if wait := recheck.Sub(r.start); wait <= 0 || wait > policyrev.LoaderRecheck {
			t.Fatalf("the peer that found the live claim %+v rechecks %v after the boundary; want within five seconds, never at the claim's expiry", held, wait)
		}
		testwait.Until(t, "the peer's head follower to read the head", func() (int64, bool) {
			n := peer.revisions.identities.Load()
			return n, n > identities
		})
		peer.awaitFollowed(t)
		// The held listing fails, and its attempt releases its claim with the shared retry time,
		// long before the claim's expiry.
		r.secrets.FailNext("list", errors.New("fixture: the held listing failed"))
		close(hold.release)
		released := testwait.Until(t, "the failed attempt's release", func() (policyrev.LoaderPeriod, bool) {
			row := r.row(t)
			return row, row.AttemptID == held.AttemptID && !row.Served && !row.RetryAt.IsZero() && !row.ClaimUntil.After(dbClock(t, r.st))
		})
		// The peer's next look finds the release and waits only until the shared retry time.
		begun := dbClock(t, r.st)
		peer.clock.Set(recheck)
		eligible := peer.awaitWake(t)
		ended := dbClock(t, r.st)
		if wait := eligible.Sub(recheck); wait < released.RetryAt.Sub(ended) || wait > released.RetryAt.Sub(begun) {
			t.Fatalf("the peer that found the release waits %v more; want until the shared retry time %s", wait, released.RetryAt)
		}
		// The retry falls due by PostgreSQL's clock, and at that wake the peer claims and serves the
		// period's next attempt, the released claim's expiry still far off.
		r.retryDue(t, false)
		peerBefore := peer.evidence(t)
		peer.clock.Set(eligible)
		peer.awaitWake(t)
		requireEvidence(t, peer, peerBefore, map[string]int64{"calls": 1, "raw": 1, "scheduled/success": 1})
		retried := r.row(t)
		if !retried.Served || retried.AttemptNumber != 2 || retried.AttemptID == held.AttemptID || retried.ClaimantID != peer.claimant || !retried.PeriodStart.Equal(r.start) {
			t.Fatalf("the period row after the peer's retry = %+v; want the peer's second attempt of the same period, served, under a new identity", retried)
		}
		if !eligible.Before(r.start.Add(policyrev.LoaderLease)) {
			t.Fatalf("the peer claimed at %s; want at the shared retry time, before the released claim's expiry %v after the boundary", eligible, policyrev.LoaderLease)
		}
		if got := peer.served(t); got != float64(r.start.Unix()) {
			t.Fatalf("the peer's served gauge reads %v; want %d", got, r.start.Unix())
		}
	})
	t.Run("release_and_backoff", func(t *testing.T) {
		t.Parallel()
		r := newLeaseRig(t)
		reset := func(t *testing.T) { r.exec(t, `delete from policy_loader_periods`) }
		// released releases claim and fails t unless the retry time it set is PostgreSQL's clock at
		// the release plus backoff, and the wait it answered backoff plus the recheck slack.
		released := func(t *testing.T, claim policyrev.LoaderClaim, backoff time.Duration) policyrev.LoaderPeriod {
			t.Helper()
			begun := dbClock(t, r.st)
			wait, err := r.st.ReleasePolicyLoad(t.Context(), claim)
			if err != nil {
				t.Fatal(err)
			}
			ended := dbClock(t, r.st)
			row := r.row(t)
			if row.RetryAt.Before(begun.Add(backoff)) || row.RetryAt.After(ended.Add(backoff)) {
				t.Fatalf("attempt %d's release set the retry time %s; want PostgreSQL's clock at the release, between %s and %s, plus %v", claim.AttemptNumber, row.RetryAt, begun, ended, backoff)
			}
			if row.ClaimUntil.After(ended) || row.Served {
				t.Fatalf("attempt %d's release left the row %+v; want its claim lapsed by the release, unserved", claim.AttemptNumber, row)
			}
			if gap := wait - (backoff + policyrev.LoaderRecheck); gap < -time.Millisecond || gap > time.Millisecond {
				t.Fatalf("attempt %d's release answered a wait of %v; want %v", claim.AttemptNumber, wait, backoff+policyrev.LoaderRecheck)
			}
			return row
		}
		t.Run("backoff_by_attempt", func(t *testing.T) {
			reset(t)
			claimant := uuid.NewString()
			for attempt, backoff := range []time.Duration{15 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute, 2 * time.Minute} {
				answer := r.claim(t, claimant)
				if answer.State != policyrev.LoaderClaimed || answer.Claim.AttemptNumber != int64(attempt+1) {
					t.Fatalf("claim %d = %+v; want attempt %d", attempt+1, answer, attempt+1)
				}
				released(t, answer.Claim, backoff)
				r.retryDue(t, true)
			}
		})
		t.Run("abandoned_then_known_failure_uses_attempt_two", func(t *testing.T) {
			reset(t)
			abandoned := r.claim(t, uuid.NewString())
			r.expire(t)
			taken := r.claim(t, uuid.NewString())
			if taken.Claim.AttemptNumber != 2 || taken.Claim.AttemptID == abandoned.Claim.AttemptID {
				t.Fatalf("the takeover = %+v; want attempt 2", taken)
			}
			// Attempt 2's known failure follows an abandoned attempt 1: the backoff counts
			// attempts, 30 seconds, where counting known failures alone would set 15.
			row := released(t, taken.Claim, 30*time.Second)
			if got := row.RetryAt.Sub(row.ClaimUntil); got < 29*time.Second {
				t.Fatalf("the mixed failure's retry falls %v after its release; want 30 seconds, not a known-failures-only 15", got)
			}
		})
		t.Run("backoff_capped_at_the_period_end", func(t *testing.T) {
			every, start := periodEndingIn(t, r.st, 10*time.Second)
			end := start.Add(every)
			claimant := uuid.NewString()
			request := policyrev.LoaderRequest{PeriodSeconds: int64(every / time.Second), PeriodStart: start, ClaimantID: claimant}
			answer, err := r.st.ClaimPolicyLoad(t.Context(), request)
			if err != nil || answer.State != policyrev.LoaderClaimed || !answer.Claim.ClaimUntil.Equal(end) || answer.Budget >= policyrev.LoaderAttempt {
				t.Fatalf("a claim ten seconds before its period's end = %+v, %v; want its lease capped at the end %s and its budget below %v", answer, err, end, policyrev.LoaderAttempt)
			}
			if _, err := r.st.ReleasePolicyLoad(t.Context(), answer.Claim); err != nil {
				t.Fatal(err)
			}
			row, err := r.st.PolicyLoaderPeriod(t.Context(), request.PeriodSeconds)
			if err != nil || !row.RetryAt.Equal(end) {
				t.Fatalf("the release set the retry time %s (%v); want the period's end %s, before which 15 seconds do not fit", row.RetryAt, err, end)
			}
			peer := request
			peer.ClaimantID = uuid.NewString()
			if late := policyrev.DecideClaim(row, peer, end); late.State != policyrev.LoaderEnded {
				t.Fatalf("a claim at the capped retry time = %+v; want the period ended", late)
			}
			if early, err := r.st.ClaimPolicyLoad(t.Context(), peer); err != nil || early.State != policyrev.LoaderBackoff {
				t.Fatalf("a peer's claim before the capped retry time = %+v, %v; want backoff", early, err)
			}
		})
		t.Run("release_from_a_replaced_attempt", func(t *testing.T) {
			reset(t)
			stale := r.claim(t, uuid.NewString())
			r.expire(t)
			r.claim(t, uuid.NewString())
			before := r.row(t)
			if wait, err := r.st.ReleasePolicyLoad(t.Context(), stale.Claim); err != nil || wait != 0 {
				t.Fatalf("the replaced attempt's release = %v, %v; want nothing released", wait, err)
			}
			if row := r.row(t); row != before {
				t.Fatalf("the replaced attempt's release changed the replacement from %+v to %+v", before, row)
			}
		})
		t.Run("release_after_its_own_served_commit", func(t *testing.T) {
			reset(t)
			own := r.claim(t, uuid.NewString())
			r.exec(t, `update policy_loader_periods set served=true where period_seconds=$1`, r.seconds())
			before := r.row(t)
			if wait, err := r.st.ReleasePolicyLoad(t.Context(), own.Claim); err != nil || wait != 0 {
				t.Fatalf("the served attempt's release = %v, %v; want nothing released", wait, err)
			}
			if row := r.row(t); row != before || !row.Served {
				t.Fatalf("the served attempt's release changed the row from %+v to %+v; want it served still", before, row)
			}
		})
		t.Run("failed_claimant_waits_while_a_peer_claims", func(t *testing.T) {
			reset(t)
			failed := uuid.NewString()
			answer := r.claim(t, failed)
			released(t, answer.Claim, 15*time.Second)
			r.retryDue(t, false)
			if again := r.claim(t, failed); again.State != policyrev.LoaderBackoff || again.Recheck <= 0 || again.Recheck > policyrev.LoaderRecheck {
				t.Fatalf("the failed claimant's claim at the retry time = %+v; want backoff for at most %v more", again, policyrev.LoaderRecheck)
			}
			if peer := r.claim(t, uuid.NewString()); peer.State != policyrev.LoaderClaimed || peer.Claim.AttemptNumber != 2 {
				t.Fatalf("a peer's claim at the retry time = %+v; want attempt 2", peer)
			}
		})
		t.Run("known_failure_budget", func(t *testing.T) {
			if total := policyrev.LoaderAttempt + policyrev.LoaderBackoffAfter(1) + policyrev.LoaderRecheck + policyrev.LoaderAttempt; total != 260*time.Second {
				t.Fatalf("a known timeout and its retry take %v; want 120 + 15 + 5 + 120 = 260 seconds", total)
			}
		})
	})
}

// TestAnAttemptPastItsDeadlineReleasesAndRetries: a scheduled listing that does not answer, and
// does not honor its context either, as an external read of unknown outcome may not, is cut at the
// attempt's 120-second deadline on the replica's clock. Read at once, with that listing still
// held and before any retry falls due, the durable row holds the attempt released and the shared
// retry time at PostgreSQL's clock plus 15 seconds; the replica's recheck is five seconds past it.
// The listing then finishes late, and its attempt commits nothing. The retry fits the known
// failure's 260-second budget. Control: a claim retained past the deadline until its 135-second
// expiry, or a release that waits for the listing to return, reaches the same 260-second
// completion, so only the released row read at the deadline catches it.
func TestAnAttemptPastItsDeadlineReleasesAndRetries(t *testing.T) {
	t.Parallel()
	r := newLeaseRig(t)
	rep := r.replica(r.before())
	hold := rep.view.holdNext(false)
	t.Cleanup(func() {
		select {
		case <-hold.release:
		default:
			close(hold.release)
		}
	})
	r.fire(t, rep, r.start)
	testwait.Receive(t, "the scheduled listing to be held", hold.entered)
	deadline := r.start.Add(policyrev.LoaderAttempt)
	rep.clock.AwaitArmedAt(t, "the attempt's deadline", deadline)
	claimed, head, published := r.row(t), r.head(), rep.Get()
	begun := dbClock(t, r.st)
	rep.clock.Set(deadline)
	recheck := rep.awaitWake(t)
	ended := dbClock(t, r.st)
	t.Run("released_at_the_deadline", func(t *testing.T) {
		select {
		case <-hold.release:
			t.Fatal("the fixture released the listing before the deadline's row was read")
		default:
		}
		row := r.row(t)
		if row.AttemptID != claimed.AttemptID || row.Served || row.ClaimUntil.After(ended) || row.ClaimUntil.Before(begun) {
			t.Fatalf("right after the deadline, its listing still held, the row is %+v; want the attempt's claim released between %s and %s", row, begun, ended)
		}
		backoff := policyrev.LoaderBackoffAfter(1)
		if row.RetryAt.Before(begun.Add(backoff)) || row.RetryAt.After(ended.Add(backoff)) {
			t.Fatalf("right after the deadline the retry time is %s; want PostgreSQL's clock, between %s and %s, plus 15 seconds", row.RetryAt, begun, ended)
		}
		wait := recheck.Sub(deadline)
		if wait < row.RetryAt.Add(policyrev.LoaderRecheck).Sub(ended) || wait > row.RetryAt.Add(policyrev.LoaderRecheck).Sub(begun) {
			t.Fatalf("the replica rechecks %v after its deadline; want five seconds past the retry time", wait)
		}
		if got := rep.served(t); !math.IsNaN(got) {
			t.Fatalf("the cut attempt's gauge reads %v; want NaN", got)
		}
	})
	t.Run("late_listing_commits_nothing", func(t *testing.T) {
		released := r.row(t)
		close(hold.release)
		rep.awaitLoads(t, "scheduled", "failure", 1)
		if got := rep.loads(t, "scheduled", "success"); got != 0 {
			t.Fatalf("the late attempt counted %d scheduled successes; want none", got)
		}
		if rep.Get() != published {
			t.Fatal("the late attempt published a set")
		}
		if after := r.head(); after.Revision != head.Revision || !after.ValidatedAt.Equal(head.ValidatedAt) {
			t.Fatalf("the late attempt moved the head from %+v to %+v", head, after)
		}
		if row := r.row(t); row != released {
			t.Fatalf("the late attempt changed the released row from %+v to %+v", released, row)
		}
	})
	t.Run("retry_within_the_known_failure_budget", func(t *testing.T) {
		r.retryDue(t, true)
		retry := rep.view.holdNext(false)
		rep.clock.Set(recheck)
		testwait.Receive(t, "the retry's listing to be held", retry.entered)
		retryDeadline := recheck.Add(policyrev.LoaderAttempt)
		rep.clock.AwaitArmedAt(t, "the retry's deadline", retryDeadline)
		if budget := r.start.Add(260 * time.Second); retryDeadline.After(budget) {
			t.Fatalf("the retry's deadline is %s; want it within 260 seconds of the first claim, by %s", retryDeadline, budget)
		}
		close(retry.release)
		rep.awaitWake(t)
		row := r.row(t)
		if !row.Served || row.AttemptNumber != 2 || row.ClaimantID != rep.claimant {
			t.Fatalf("after the retry the row is %+v; want attempt 2, served", row)
		}
		if completed := rep.clock.Now(); completed.After(r.start.Add(260 * time.Second)) {
			t.Fatalf("the retry completed at %s; want within 260 seconds of the first claim", completed)
		}
	})
	t.Run("delayed_claim_answer", func(t *testing.T) {
		q := newLeaseRig(t)
		late := q.replica(q.before())
		late.awaitWake(t)
		// The claim commits at the boundary, and its answer reaches the scheduler 30 seconds later
		// by the replica's own clock. The attempt still ends 120 seconds after the claim's
		// decision on that clock, never 120 seconds after the late answer.
		delay := func() { late.clock.Advance(30 * time.Second) }
		late.revisions.afterClaim.Store(&delay)
		held := late.view.holdNext(false)
		t.Cleanup(func() {
			select {
			case <-held.release:
			default:
				close(held.release)
			}
		})
		q.fire(t, late, q.start)
		testwait.Receive(t, "the late-answered attempt's listing to be held", held.entered)
		deadline := q.start.Add(policyrev.LoaderAttempt)
		late.clock.AwaitArmedAt(t, "the attempt's deadline, from the claim's decision", deadline)
		for _, at := range late.clock.Armed() {
			if at.Equal(deadline.Add(30 * time.Second)) {
				t.Fatalf("the late-answered attempt holds a deadline at %s; want only %s, the decision's moment plus its budget", at, deadline)
			}
		}
		close(held.release)
		// The attempt's deadline stays armed until its outcome reaches the scheduler, so the row
		// waits for that outcome as the database holds it, the period served, and then for the one
		// timer a scheduler that served its period arms: the next period's boundary.
		row := testwait.Until(t, "the late-answered attempt's period to be served", func() (policyrev.LoaderPeriod, bool) {
			period := q.row(t)
			return period, period.Served
		})
		if row.ClaimantID != late.claimant || row.AttemptNumber != 1 {
			t.Fatalf("the late-answered attempt left the row %+v; want its own attempt served", row)
		}
		next := q.start.Add(q.every)
		if armed := late.clock.AwaitArmedAt(t, "the next period's boundary, once the late-answered attempt served", next); len(armed) != 1 {
			t.Fatalf("after its listing the late-answered attempt holds timers at %v; want only the next period's boundary %s", armed, next)
		}
	})
}

// TestFailedPublicationCannotClaimSuccess: a real SQL failure of the guarded commit, a trigger
// refusing the head's update, rolls back the validation (or the new revision) and the served mark
// together; the scheduled load counts a failure, publishes nothing and releases its attempt, and
// the same period's retry serves it once the commit succeeds. Control: marking success or
// publishing before the commit.
func TestFailedPublicationCannotClaimSuccess(t *testing.T) {
	t.Parallel()
	for _, row := range []string{"unchanged_validation", "changed_revision"} {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			r := newLeaseRig(t)
			rep := r.replica(r.before())
			if row == "changed_revision" {
				r.retag("KEY", policy.TagTier, policy.TierHuman)
			}
			allow := storetest.RefuseHeadUpdates(t, r.st)
			head, published := r.head(), rep.Get()
			revisions, rows := r.counts()
			before := rep.evidence(t)
			recheck := r.tick(t, rep, r.start)
			requireEvidence(t, rep, before, map[string]int64{"calls": 1, "raw": 1, "scheduled/failure": 1})
			if got := rep.served(t); !math.IsNaN(got) {
				t.Fatalf("the failed publication's gauge reads %v; want NaN", got)
			}
			if rep.Get() != published {
				t.Fatal("the failed publication published a set")
			}
			if after := r.head(); after.Revision != head.Revision || !after.ValidatedAt.Equal(head.ValidatedAt) {
				t.Fatalf("the failed publication left the head %d validated at %s; want %d at %s", after.Revision, after.ValidatedAt, head.Revision, head.ValidatedAt)
			}
			requireCounts(t, r.revisionRig, revisions, rows)
			if period := r.row(t); period.Served || period.RetryAt.IsZero() {
				t.Fatalf("the failed publication left the period row %+v; want it unserved, released", period)
			}
			allow()
			r.retryDue(t, true)
			rep.clock.Set(recheck)
			rep.awaitWake(t)
			if period := r.row(t); !period.Served || period.AttemptNumber != 2 {
				t.Fatalf("the retry left the period row %+v; want attempt 2, served", period)
			}
			if after := r.head(); after.ValidatedRevision != after.Revision || !after.ValidatedAt.Equal(recheck.UTC().Truncate(time.Microsecond)) {
				t.Fatalf("the retry left the head %d validated %d at %s; want it validated at the retry's listing start %s", after.Revision, after.ValidatedRevision, after.ValidatedAt, recheck)
			}
			if got := rep.loads(t, "scheduled", "success"); got != 1 {
				t.Fatalf("the retry counted %d scheduled successes; want one", got)
			}
		})
	}
}

// takeover is the abandoned-claim fixture: a claimant whose scheduled listing never answers (killed
// holds it), and a survivor that finds its live claim at the period's boundary and rechecks within
// five seconds, as it goes on doing while that claim stands. A row makes the abandoned claim lapse
// by PostgreSQL's clock before it wakes the survivor, and the survivor then takes the period over.
type takeover struct {
	killed, survivor *replica
	hold             *storeHold
	abandoned        policyrev.LoaderPeriod
	recheck          time.Time
}

func (r *leaseRig) abandon(t *testing.T) *takeover {
	t.Helper()
	k := &takeover{killed: r.replica(r.before()), survivor: r.replica(r.before())}
	k.hold = k.killed.view.holdNext(false)
	r.fire(t, k.killed, r.start)
	testwait.Receive(t, "the claimant's scheduled listing to be held", k.hold.entered)
	t.Cleanup(func() {
		select {
		case <-k.hold.release:
		default:
			close(k.hold.release)
		}
	})
	begun := dbClock(t, r.st)
	k.abandoned = r.row(t)
	if k.abandoned.ClaimantID != k.killed.claimant || k.abandoned.ClaimUntil.After(begun.Add(policyrev.LoaderLease)) || k.abandoned.Served {
		t.Fatalf("the claimant's committed claim is %+v; want its own, lapsing at most %v after it", k.abandoned, policyrev.LoaderLease)
	}
	k.recheck = r.tick(t, k.survivor, r.start)
	if wait := k.recheck.Sub(r.start); wait <= 0 || wait > policyrev.LoaderRecheck {
		t.Fatalf("the survivor rechecks %v after the boundary; want within five seconds, long before the live claim's expiry at %s", wait, k.abandoned.ClaimUntil)
	}
	return k
}

// TestAKilledClaimantIsTakenOverInItsPeriod: a claimant that never finishes leaves an expiring claim,
// never a served period, and no terminal outcome of its own. The survivor takes the period over
// after the claim's expiry, under a new attempt identity, and serves the same period within the
// unknown attempt's 260-second budget: it looks again every five seconds while the claim stands,
// and the row wakes it at the latest of those looks that finds the claim lapsed, 135 + 5 seconds
// after the claim, the budget's worst case. Control: treating an abandoned claim as served.
func TestAKilledClaimantIsTakenOverInItsPeriod(t *testing.T) {
	t.Parallel()
	r := newLeaseRig(t)
	k := r.abandon(t)
	if period := r.row(t); period.Served {
		t.Fatalf("the killed claimant's period reads served: %+v", period)
	}
	for _, result := range []string{"success", "failure", "lost_claim"} {
		if got := k.killed.loads(t, "scheduled", result); got != 0 {
			t.Fatalf("the killed claimant counted %d scheduled %s; want no outcome while it never finished", got, result)
		}
	}
	// The claim lapses 135 seconds after it, and the survivor's last look before that finds it
	// still standing; its next, five seconds on, finds it lapsed. The row lapses the claim by
	// PostgreSQL's clock and wakes the survivor that late, its five-second timer firing past due.
	late := r.start.Add(policyrev.LoaderLease + policyrev.LoaderRecheck)
	r.expire(t)
	retry := k.survivor.view.holdNext(false)
	k.survivor.clock.Set(late)
	testwait.Receive(t, "the takeover's listing to be held", retry.entered)
	t.Run("unknown_attempt_budget", func(t *testing.T) {
		deadline := late.Add(policyrev.LoaderAttempt)
		k.survivor.clock.AwaitArmedAt(t, "the takeover's deadline, a whole attempt from its late wake", deadline)
		if deadline.After(r.start.Add(260 * time.Second)) {
			t.Fatalf("the takeover's deadline is %s; want within 135 + 5 + 120 = 260 seconds of the claim", deadline)
		}
	})
	close(retry.release)
	k.survivor.awaitWake(t)
	row := r.row(t)
	if !row.Served || row.ClaimantID != k.survivor.claimant || row.AttemptNumber != 2 || row.AttemptID == k.abandoned.AttemptID || !row.PeriodStart.Equal(r.start) {
		t.Fatalf("after the takeover the row is %+v; want the survivor's second attempt of the period, served, under a new identity", row)
	}
	if got := k.survivor.served(t); got != float64(r.start.Unix()) {
		t.Fatalf("the survivor's gauge reads %v; want %d", got, r.start.Unix())
	}
}

// TestAnExpiredClaimCannotPublish: the abandoned claimant resumes after the survivor's takeover.
// Its late completion changes no published set, head, observation, period row, revision or audit
// row, lists nothing more, and counts lost_claim. A takeover also changes the attempt's identity,
// so expired_claim_nobody_replaced commits an attempt whose claim lapsed while the row still names
// it, which only the claim's expiry refuses. Control: accepting an expired attempt.
func TestAnExpiredClaimCannotPublish(t *testing.T) {
	t.Parallel()
	r := newLeaseRig(t)
	k := r.abandon(t)
	r.expire(t)
	k.survivor.clock.Set(k.recheck)
	k.survivor.awaitWake(t)
	head, period, published := r.head(), r.row(t), k.killed.Get()
	revisions, rows := r.counts()
	before := k.killed.evidence(t)
	close(k.hold.release)
	k.killed.awaitLoads(t, "scheduled", "lost_claim", 1)
	k.killed.awaitWake(t)
	requireEvidence(t, k.killed, before, map[string]int64{"scheduled/lost_claim": 1})
	if k.killed.Get() != published {
		t.Fatal("the expired attempt published a set")
	}
	if after := r.head(); after.Revision != head.Revision || after.ValidatedRevision != head.ValidatedRevision || !after.ValidatedAt.Equal(head.ValidatedAt) {
		t.Fatalf("the expired attempt moved the head from %+v to %+v", head, after)
	}
	if after := r.row(t); after != period {
		t.Fatalf("the expired attempt changed the period row from %+v to %+v", period, after)
	}
	requireCounts(t, r.revisionRig, revisions, rows)
	if got := k.killed.served(t); !math.IsNaN(got) {
		t.Fatalf("the expired attempt's gauge reads %v; want NaN", got)
	}
	t.Run("claim_outside_its_period", func(t *testing.T) {
		// A private row whose claim lapses an hour from now, of a period that ended, or of one
		// that has not begun, by PostgreSQL's clock: the guarded commit refuses it, whatever the
		// row's claim_until, and rolls back its validation with it.
		q := newLeaseRig(t)
		q.replica(q.after())
		head := q.head()
		revisions, rows := q.counts()
		for _, start := range []time.Time{q.start.Add(-q.every), q.start.Add(q.every)} {
			attempt, claimant := uuid.NewString(), uuid.NewString()
			q.exec(t, `insert into policy_loader_periods values ($1, $2, $3::uuid, $4::uuid, clock_timestamp() + interval '1 hour', 1, null, false)
				on conflict (period_seconds) do update set period_start=excluded.period_start, attempt_id=excluded.attempt_id,
				claimant_id=excluded.claimant_id, claim_until=excluded.claim_until, attempt_number=1, retry_at=null, served=false`,
				q.seconds(), start, attempt, claimant)
			candidate := policyrev.Candidate{
				Base: head.Revision, SnapshotDigest: head.SnapshotDigest, ProfileGeneration: head.ProfileGeneration,
				ProfileFileDigest: head.ProfileFileDigest, ConfigurationDigest: head.ConfigurationDigest,
				DescriptorVersion: head.DescriptorVersion, Snapshot: head.Snapshot, Full: true, Started: dbClock(t, q.st),
				Claim: &policyrev.LoaderClaim{PeriodSeconds: q.seconds(), PeriodStart: start, AttemptID: attempt, ClaimantID: claimant, AttemptNumber: 1},
			}
			if _, err := q.st.CommitPolicyRevision(t.Context(), candidate); !errors.Is(err, policyrev.ErrClaimLost) {
				t.Fatalf("a commit whose claim names the period from %s answered %v; want policyrev.ErrClaimLost", start, err)
			}
			if after := q.head(); after.ValidatedRevision != head.ValidatedRevision || !after.ValidatedAt.Equal(head.ValidatedAt) {
				t.Fatalf("the refused commit moved the observation from %+v to %+v", head, after)
			}
			if row := q.row(t); row.Served {
				t.Fatalf("the refused commit served the row %+v", row)
			}
			requireCounts(t, q.revisionRig, revisions, rows)
		}
	})
	t.Run("expired_claim_nobody_replaced", func(t *testing.T) {
		// A private row of the current period that still names the attempt, unserved, whose claim
		// lapsed a second ago by PostgreSQL's clock, as a release at the attempt's deadline leaves
		// it, and that no other attempt has replaced yet: the guarded commit refuses it on the
		// expiry alone. The same commit, once the row's claim is live again, serves the period,
		// so the refusal is the expiry's and no other part of the fixture's.
		q := newLeaseRig(t)
		q.replica(q.after())
		head := q.head()
		revisions, rows := q.counts()
		attempt, claimant := uuid.NewString(), uuid.NewString()
		q.exec(t, `insert into policy_loader_periods values ($1, $2, $3::uuid, $4::uuid, clock_timestamp() - interval '1 second', 1, null, false)
			on conflict (period_seconds) do update set period_start=excluded.period_start, attempt_id=excluded.attempt_id,
			claimant_id=excluded.claimant_id, claim_until=excluded.claim_until, attempt_number=1, retry_at=null, served=false`,
			q.seconds(), q.start, attempt, claimant)
		expired := q.row(t)
		candidate := policyrev.Candidate{
			Base: head.Revision, SnapshotDigest: head.SnapshotDigest, ProfileGeneration: head.ProfileGeneration,
			ProfileFileDigest: head.ProfileFileDigest, ConfigurationDigest: head.ConfigurationDigest,
			DescriptorVersion: head.DescriptorVersion, Snapshot: head.Snapshot, Full: true, Started: dbClock(t, q.st),
			Claim: &policyrev.LoaderClaim{PeriodSeconds: q.seconds(), PeriodStart: q.start, AttemptID: attempt, ClaimantID: claimant, AttemptNumber: 1},
		}
		if _, err := q.st.CommitPolicyRevision(t.Context(), candidate); !errors.Is(err, policyrev.ErrClaimLost) {
			t.Fatalf("a commit whose own attempt's claim lapsed, unreplaced, answered %v; want policyrev.ErrClaimLost", err)
		}
		if after := q.head(); after.ValidatedRevision != head.ValidatedRevision || !after.ValidatedAt.Equal(head.ValidatedAt) {
			t.Fatalf("the expired attempt's commit moved the observation from %+v to %+v", head, after)
		}
		if row := q.row(t); row != expired {
			t.Fatalf("the expired attempt's commit changed the row from %+v to %+v", expired, row)
		}
		requireCounts(t, q.revisionRig, revisions, rows)
		q.exec(t, `update policy_loader_periods set claim_until=clock_timestamp() + interval '1 hour' where period_seconds=$1`, q.seconds())
		if _, err := q.st.CommitPolicyRevision(t.Context(), candidate); err != nil {
			t.Fatalf("the same commit with its claim live again answered %v; want it to serve the period", err)
		}
		if row := q.row(t); !row.Served || row.AttemptID != attempt {
			t.Fatalf("the live claim's commit left the row %+v; want its attempt served", row)
		}
	})
}

// TestALostCommitAcknowledgmentListsNoAgain: the scheduled load's guarded commit commits, and a
// real relay drops its COMMIT answer (pgrelay.CommitAnswer). The load reads the durable period,
// served by its own attempt, and the head, its own candidate's identity, and adopts it: one listing,
// one scheduled success, its gauge set. A replica that starts in the period lists nothing for it.
// Control: ignoring the durable served state lists again or counts a failure.
func TestALostCommitAcknowledgmentListsNoAgain(t *testing.T) {
	t.Parallel()
	r := newLeaseRig(t)
	raw := r.st.Pool.Config().ConnString()
	server, err := url.Parse(raw)
	if err != nil {
		t.Fatal("the test database URL does not parse")
	}
	relay := pgrelay.Start(t, server.Host)
	through, err := relay.URL(raw)
	if err != nil {
		t.Fatal(err)
	}
	relayed, err := store.Open(t.Context(), through, func(cfg *pgxpool.Config) { cfg.MaxConns, cfg.MinConns, cfg.MinIdleConns = 1, 0, 0 })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relayed.Close)
	rep, err := r.startReplica(relayed, r.before())
	if err != nil {
		t.Fatal(err)
	}
	rep.awaitWake(t)
	var pid uint32
	if err := relayed.Pool.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	// The claim's own transaction commits on the same connection first, whole; the commit after it,
	// the guarded one, loses its answer.
	cut, err := relay.ArmAfterCommits(pid, pgrelay.CommitAnswer, 1)
	if err != nil {
		t.Fatal(err)
	}
	before := rep.evidence(t)
	next := r.tick(t, rep, r.start)
	if got := testwait.Receive(t, "the guarded commit's answer to be cut", cut); got.PID != pid || got.Kind != pgrelay.CommitAnswer {
		t.Fatalf("the cut = %+v; want backend %d's COMMIT answer", got, pid)
	}
	requireEvidence(t, rep, before, map[string]int64{"calls": 1, "raw": 1, "scheduled/success": 1})
	if !next.Equal(r.start.Add(r.every)) {
		t.Fatalf("after the lost answer the replica waits until %s; want the next period's boundary, nothing to retry", next)
	}
	period := r.row(t)
	if !period.Served || period.ClaimantID != rep.claimant || period.AttemptNumber != 1 {
		t.Fatalf("the committed period row is %+v; want the replica's attempt, served", period)
	}
	head := r.head()
	if head.ValidatedRevision != head.Revision || !head.ValidatedAt.Equal(r.start.UTC()) || rep.Get().Head.Revision != head.Revision || !rep.Get().Head.ValidatedAt.Equal(head.ValidatedAt) {
		t.Fatalf("the head is %d validated %d at %s, and the replica publishes %+v; want the committed validation at the listing start %s, adopted", head.Revision, head.ValidatedRevision, head.ValidatedAt, rep.Get().Head, r.start)
	}
	if got := rep.served(t); got != float64(r.start.Unix()) {
		t.Fatalf("the replica's gauge reads %v; want %d", got, r.start.Unix())
	}
	restarted := r.replica(r.start.Add(10 * time.Second))
	if at := restarted.awaitWake(t); !at.Equal(r.start.Add(r.every)) || restarted.view.calls.Load() != 1 {
		t.Fatalf("a replica started in the served period waits until %s having listed %d times; want the next boundary and its initialization alone", at, restarted.view.calls.Load())
	}
}

// TestAScheduledListHoldsNoLockAcrossTheStoreCall: while the scheduled load's listing is held, the
// database holds no open transaction, no advisory lock and no lock on the policy head of any
// process but the test's own reads, and a fenced decision commits meanwhile. Control: holding a
// database transaction, the registry lock or the head lock across List.
func TestAScheduledListHoldsNoLockAcrossTheStoreCall(t *testing.T) {
	t.Parallel()
	r := newLeaseRig(t)
	claimant, decider := r.replica(r.before()), r.replica(r.after())
	hold := claimant.view.holdNext(false)
	r.fire(t, claimant, r.start)
	testwait.Receive(t, "the scheduled listing to be held", hold.entered)
	defer func() {
		select {
		case <-hold.release:
		default:
			close(hold.release)
		}
	}()
	if period := r.row(t); period.ClaimantID != claimant.claimant || period.Served {
		t.Fatalf("the held listing's claim is %+v; want it committed before the listing", period)
	}
	var open, advisories, headLocks int
	if err := r.st.Pool.QueryRow(t.Context(), `select
		(select count(*) from pg_stat_activity where datname=current_database() and backend_type='client backend' and pid <> pg_backend_pid() and xact_start is not null),
		(select count(*) from pg_locks l join pg_database d on d.oid=l.database where d.datname=current_database() and l.locktype='advisory'),
		(select count(*) from pg_locks l join pg_database d on d.oid=l.database where d.datname=current_database() and l.relation='policy_head'::regclass and l.pid <> pg_backend_pid())`).Scan(&open, &advisories, &headLocks); err != nil {
		t.Fatal(err)
	}
	if open != 0 || advisories != 0 || headLocks != 0 {
		t.Fatalf("during the scheduled listing the database holds %d open transactions, %d advisory locks and %d policy_head locks; want none", open, advisories, headLocks)
	}
	m := r.machineOf(decider.Current)
	enrollment, key := ciphertest.InsertSession(t, r.st.Pool, "ada@example.com")
	decided := make(chan error, 1)
	go func() {
		request, err := m.Create(context.Background(), enrollment, r.signed(m, key, "KEY"), "")
		if err == nil && request.State != "granted" {
			err = fmt.Errorf("Create answered %s; want a grant at once", request.State)
		}
		decided <- err
	}()
	if err := testwait.Receive(t, "a fenced decision during the scheduled listing", decided); err != nil {
		t.Fatalf("the fenced decision during the scheduled listing: %v", err)
	}
	close(hold.release)
	claimant.awaitWake(t)
	if period := r.row(t); !period.Served {
		t.Fatalf("the scheduled load did not serve its period after the decision: %+v", period)
	}
}

// TestUnchangedValidationDoesNotRewriteRevisionOrAudit: an unchanged scheduled load advances the
// matching observation alone, to its listing start, writing no revision and no policy.changed row;
// a changed one writes one revision and one row per changed name. Control: new revisions or audit
// rows on unchanged validation.
func TestUnchangedValidationDoesNotRewriteRevisionOrAudit(t *testing.T) {
	t.Parallel()
	for _, row := range []string{"unchanged", "changed"} {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			r := newLeaseRig(t)
			rep := r.replica(r.before())
			before := r.head()
			revisions, rows := r.counts()
			if row == "changed" {
				r.retag("KEY", policy.TagTier, policy.TierHuman)
			}
			r.tick(t, rep, r.start)
			after := r.head()
			if after.ValidatedRevision != after.Revision || !after.ValidatedAt.Equal(r.start.UTC()) {
				t.Fatalf("the scheduled load left the head %d validated %d at %s; want its own revision at its listing start %s", after.Revision, after.ValidatedRevision, after.ValidatedAt, r.start)
			}
			if row == "unchanged" {
				requireCounts(t, r.revisionRig, revisions, rows)
				if after.Revision != before.Revision {
					t.Fatalf("the unchanged load moved the head from %d to %d", before.Revision, after.Revision)
				}
				return
			}
			requireCounts(t, r.revisionRig, revisions+1, rows+1)
		})
	}
}

// TestThePeriodRecordIsNotPolicyAuthority: the period row holds the eight scheduling columns alone,
// no policy, digest, revision or validation time; and a served period of the current period, which
// another process's row names, neither sets this process's gauge, nor makes the head's age known,
// nor spares an operation's catch-up: with that catch-up's listing failing, it refuses
// POLICY_STALE. Control: trusting a period row as policy evidence or freshness.
func TestThePeriodRecordIsNotPolicyAuthority(t *testing.T) {
	t.Parallel()
	r := newLeaseRig(t)
	rows, err := r.st.Pool.Query(t.Context(), `select column_name from information_schema.columns where table_schema=current_schema() and table_name='policy_loader_periods' order by ordinal_position`)
	if err != nil {
		t.Fatal(err)
	}
	columns, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(columns, ","), "period_seconds,period_start,attempt_id,claimant_id,claim_until,attempt_number,retry_at,served"; got != want {
		t.Fatalf("policy_loader_periods holds %s; want the scheduling columns %s alone", got, want)
	}
	rep := r.replica(r.after())
	r.retag("KEY", policy.TagTier, policy.TierHuman)
	mustReread(t, rep.Current, "KEY")
	partial := r.head()
	if partial.ValidatedRevision == partial.Revision {
		t.Fatalf("the partial reread validated its own revision: %+v", partial)
	}
	r.exec(t, `insert into policy_loader_periods values ($1, $2, gen_random_uuid(), gen_random_uuid(), clock_timestamp(), 1, null, true)`, r.seconds(), r.start)
	if got := rep.served(t); !math.IsNaN(got) {
		t.Fatalf("another process's served period set this process's gauge to %v; want NaN", got)
	}
	if got := series(t, rep.registry, "broker_policy_age_seconds", ""); got != "NaN" {
		t.Fatalf("with a served period and no matching validation the age reads %s; want NaN", got)
	}
	r.secrets.FailNext("list", errors.New("fixture: the listing failed"))
	if err := rep.CatchUp(policy.OneCatchUp(t.Context())); !errors.Is(err, policy.ErrPolicyStale) {
		t.Fatalf("an operation's catch-up beside a served period row, its listing failing, answered %v; want policy.ErrPolicyStale", err)
	}
	if after := r.head(); after.ValidatedRevision != partial.ValidatedRevision || !after.ValidatedAt.Equal(partial.ValidatedAt) {
		t.Fatalf("the served period row moved the observation from %+v to %+v", partial, after)
	}
}

// TestAReplicaServesANewPolicyOnlyWhenItsListingGivesThePublishedDigest: a scheduled load commits a
// changed policy. A follower whose own listing gives the head's complete identity verifies and
// adopts it; one whose listing gives another view publishes nothing and commits nothing, until its
// view gives the head's identity too. Control: adopting a mismatched configured snapshot.
func TestAReplicaServesANewPolicyOnlyWhenItsListingGivesThePublishedDigest(t *testing.T) {
	t.Parallel()
	r := newLeaseRig(t)
	writer := r.replica(r.before())
	matching, behind := r.replica(r.after()), r.replica(r.after())
	pin(behind.view, listings(t, r.secrets))
	initial := r.head()
	r.retag("KEY", policy.TagTier, policy.TierHuman)
	r.tick(t, writer, r.start)
	committed := r.head()
	if committed.Revision == initial.Revision || committed.ValidatedRevision != committed.Revision {
		t.Fatalf("the scheduled load left the head %+v; want a new, validated revision", committed)
	}
	revisions, rows := r.counts()
	matching.HeadChanged()
	behind.HeadChanged()
	matching.awaitLoads(t, "catch_up", "success", 1)
	behind.awaitLoads(t, "catch_up", "failure", 1)
	if got := matching.Get(); got.Head.Revision != committed.Revision || got.Secrets["KEY"].Tier != policy.TierHuman {
		t.Fatalf("the matching follower publishes revision %d with KEY %s; want revision %d with KEY human", got.Head.Revision, got.Secrets["KEY"].Tier, committed.Revision)
	}
	if got := behind.Get(); got.Head.Revision != initial.Revision || got.Secrets["KEY"].Tier != policy.TierAgent {
		t.Fatalf("the follower whose listing differs publishes revision %d with KEY %s; want its own revision %d with KEY agent", got.Head.Revision, got.Secrets["KEY"].Tier, initial.Revision)
	}
	requireCounts(t, r.revisionRig, revisions, rows)
	if after := r.head(); after.Revision != committed.Revision {
		t.Fatalf("a verification moved the head from %d to %d", committed.Revision, after.Revision)
	}
	behind.awaitFollowed(t)
	unpin(behind.view)
	behind.HeadChanged()
	behind.awaitLoads(t, "catch_up", "success", 1)
	if got := behind.Get(); got.Head.Revision != committed.Revision || got.Secrets["KEY"].Tier != policy.TierHuman {
		t.Fatalf("after its view caught up the follower publishes revision %d; want %d", got.Head.Revision, committed.Revision)
	}
	requireCounts(t, r.revisionRig, revisions, rows)
}

// TestAScheduledLoadWhoseStartHeadMovedServesNothing: another process commits a head while the
// scheduled load lists. The load commits no policy, validation or served mark, counts a failure and
// releases its attempt; the same period's retry validates the current head. Control: removing the
// start-head comparison.
func TestAScheduledLoadWhoseStartHeadMovedServesNothing(t *testing.T) {
	t.Parallel()
	r := newLeaseRig(t)
	rep, other := r.replica(r.before()), r.replica(r.after())
	published := rep.Get()
	hold := rep.view.holdNext(false)
	r.fire(t, rep, r.start)
	testwait.Receive(t, "the scheduled listing to be held", hold.entered)
	moved := r.commitElsewhere(t, other, "OTHER", policy.TagGuidance, "another process's revision")
	revisions, rows := r.counts()
	close(hold.release)
	recheck := rep.awaitWake(t)
	if rep.Get() != published {
		t.Fatal("the moved-head attempt published a set")
	}
	if head := r.head(); head.Revision != moved.Revision || head.ValidatedRevision != moved.ValidatedRevision || !head.ValidatedAt.Equal(moved.ValidatedAt) {
		t.Fatalf("the moved-head attempt changed the head from %+v to %+v", moved, head)
	}
	requireCounts(t, r.revisionRig, revisions, rows)
	if period := r.row(t); period.Served || period.RetryAt.IsZero() || period.ClaimantID != rep.claimant {
		t.Fatalf("the moved-head attempt left the period row %+v; want its attempt released, unserved", period)
	}
	if got := rep.loads(t, "scheduled", "failure"); got != 1 {
		t.Fatalf("the moved-head attempt counted %d scheduled failures; want one", got)
	}
	r.retryDue(t, true)
	rep.clock.Set(recheck)
	rep.awaitWake(t)
	if period := r.row(t); !period.Served || period.AttemptNumber != 2 {
		t.Fatalf("the retry left the period row %+v; want attempt 2, served", period)
	}
	if head := r.head(); head.Revision != moved.Revision || head.ValidatedRevision != moved.Revision || !head.ValidatedAt.Equal(recheck.UTC().Truncate(time.Microsecond)) || rep.Get().Head.Revision != moved.Revision {
		t.Fatalf("the retry left the head %+v and published %d; want the moved head validated at the retry's listing start, adopted", head, rep.Get().Head.Revision)
	}
}

// TestAScheduledValidationUsesItsListingStart: the observation a scheduled load commits is stamped
// at its listing start, never its completion, however long it runs; an anchored describe the load
// makes itself after its listing start is part of what it commits; and a reread another process
// commits during the listing is no part of it, its start head having moved. Control: recording the
// completion time, or substituting another operation's read.
func TestAScheduledValidationUsesItsListingStart(t *testing.T) {
	t.Parallel()
	t.Run("delayed_completion", func(t *testing.T) {
		t.Parallel()
		r := newLeaseRig(t)
		rep := r.replica(r.before())
		rep.view.Fetched = func() { rep.clock.Advance(30 * time.Second) }
		r.tick(t, rep, r.start)
		if head := r.head(); !head.ValidatedAt.Equal(r.start.UTC()) || rep.clock.Now().Before(r.start.Add(30*time.Second)) {
			t.Fatalf("the load that ran 30 seconds past its listing start validated at %s; want its listing start %s", head.ValidatedAt, r.start)
		}
	})
	t.Run("own_anchored_describe", func(t *testing.T) {
		t.Parallel()
		r := newLeaseRig(t)
		rep := r.replica(r.before())
		stale := listings(t, r.secrets)
		r.retag("KEY", policy.TagGuidance, "read by the replica's own reread")
		mustReread(t, rep.Current, "KEY")
		rep.view.Listed = stale
		rep.view.Fetched = func() { r.retag("KEY", policy.TagTier, policy.TierHuman) }
		r.tick(t, rep, r.start)
		head := r.head()
		if head.ValidatedRevision != head.Revision || !head.ValidatedAt.Equal(r.start.UTC()) || rep.Get().Secrets["KEY"].Tier != policy.TierHuman {
			t.Fatalf("the load whose listing lagged committed %+v with KEY %s; want its own describe after its listing start, KEY human, validated at %s", head, rep.Get().Secrets["KEY"].Tier, r.start)
		}
	})
	t.Run("another_operations_reread_is_no_part_of_it", func(t *testing.T) {
		t.Parallel()
		r := newLeaseRig(t)
		rep, other := r.replica(r.before()), r.replica(r.after())
		validated := r.head()
		hold := rep.view.holdNext(false)
		r.fire(t, rep, r.start)
		testwait.Receive(t, "the scheduled listing to be held", hold.entered)
		r.retag("KEY", policy.TagTier, policy.TierHuman)
		mustReread(t, other.Current, "KEY")
		close(hold.release)
		rep.awaitWake(t)
		head := r.head()
		if head.ValidatedRevision != validated.ValidatedRevision || !head.ValidatedAt.Equal(validated.ValidatedAt) {
			t.Fatalf("the load validated %d at %s over another operation's reread; want the observation left at %d, %s", head.ValidatedRevision, head.ValidatedAt, validated.ValidatedRevision, validated.ValidatedAt)
		}
		if got := rep.loads(t, "scheduled", "failure"); got != 1 {
			t.Fatalf("the load counted %d scheduled failures; want one", got)
		}
	})
}

// valueRefusedSecret is a type secret every replica serves by its tags and refuses by its value,
// which no decoder reads: a local value refusal the whole-candidate comparison must not read.
func valueRefusedSecret() string { return "BADVALUE" }

// TestLoaderHintsPreserveTheWholeCandidateShortcut: with head hints active and a local value
// refusal on every replica, a reread fanned out from one replica over a consistent fleet
// (all_matching) is adopted by each peer whose whole candidate equals the partial head, with no
// commit and no listing; and where a peer's published candidate holds another stale name
// (stale_other_name), its one anchored ordinary catch-up commits its different complete view as a
// new fully validated head, which each other replica then verifies once, failing, committing
// nothing. Controls: always listing after peer rereads fails all_matching; comparing only the
// reread name, or the withheld set, fails stale_other_name.
func TestLoaderHintsPreserveTheWholeCandidateShortcut(t *testing.T) {
	t.Parallel()
	refused := func(r *leaseRig) {
		r.secrets.Put(policytest.TypeSecret(valueRefusedSecret(), "ada@example.com", policy.TierAgent, policy.TypeGoogleServiceAccount, "not a key"))
	}
	t.Run("all_matching", func(t *testing.T) {
		t.Parallel()
		r := newLeaseRig(t)
		refused(r)
		origin := r.replica(r.after())
		peers := []*replica{r.replica(r.after()), r.replica(r.after()), r.replica(r.after())}
		r.listen(t, origin, nil, nil)
		for _, peer := range peers {
			r.listen(t, peer, nil, nil)
			if _, withheld := peer.Get().Refused[policytest.ID(valueRefusedSecret())]; !withheld {
				t.Fatal("the fixture's local value refusal did not take")
			}
		}
		before := make([]map[string]int64, len(peers))
		commits := make([]int64, len(peers))
		for i, peer := range peers {
			before[i], commits[i] = peer.evidence(t), peer.revisions.commits.Load()
		}
		r.retag("KEY", policy.TagGuidance, "the fan-out's reread")
		mustReread(t, origin.Current, "KEY")
		partial := r.head()
		if err := fanout.Notifier(r.st.Pool, origin.claimant)(t.Context(), "KEY"); err != nil {
			t.Fatal(err)
		}
		for i, peer := range peers {
			testwait.Until(t, fmt.Sprintf("peer %d to adopt the partial head", i), func() (int64, bool) {
				got := peer.Get().Head.Revision
				return got, got == partial.Revision
			})
			peer.awaitFollowed(t)
			requireEvidence(t, peer, before[i], nil)
			if got := peer.revisions.commits.Load() - commits[i]; got != 0 {
				t.Fatalf("peer %d committed %d times adopting the equal partial head; want none", i, got)
			}
		}
		if head := r.head(); head.Revision != partial.Revision || head.ValidatedRevision == head.Revision {
			t.Fatalf("after the fan-out the head is %+v; want the partial revision, its observation still unmatched", head)
		}
		if err := peers[0].CatchUp(policy.OneCatchUp(t.Context())); err != nil {
			t.Fatalf("the age-sensitive operation's catch-up: %v", err)
		}
		if head := r.head(); head.ValidatedRevision != partial.Revision {
			t.Fatalf("one full validation left the head %+v; want the partial revision validated", head)
		}
	})
	t.Run("stale_other_name", func(t *testing.T) {
		t.Parallel()
		r := newLeaseRig(t)
		refused(r)
		origin := r.replica(r.after())
		peers := []*replica{r.replica(r.after()), r.replica(r.after())}
		divergent := r.replica(r.after())
		r.listen(t, origin, nil, nil)
		for _, peer := range peers {
			r.listen(t, peer, nil, nil)
		}
		// OTHER's change reaches every replica but the divergent one, whose LISTEN starts after
		// its notification and whose view keeps OTHER's old listing and describe.
		beforeOther := listings(t, r.secrets)
		r.retag("OTHER", policy.TagOwner, "bob@example.com")
		mustReread(t, origin.Current, "OTHER")
		if err := fanout.Notifier(r.st.Pool, origin.claimant)(t.Context(), "OTHER"); err != nil {
			t.Fatal(err)
		}
		first := r.head()
		for i, peer := range peers {
			testwait.Until(t, fmt.Sprintf("peer %d to adopt OTHER's partial head", i), func() (int64, bool) {
				got := peer.Get().Head.Revision
				return got, got == first.Revision
			})
		}
		// Its listing and its describe of OTHER give OTHER as it stood before the change; its
		// describes of every other name, KEY's reread among them, read the store live.
		divergent.view.Listed = beforeOther
		divergent.view.Described = map[string]secretstore.Listing{}
		for _, ls := range beforeOther {
			if ls.ID == policytest.ID("OTHER") {
				divergent.view.Described[ls.ID] = ls
			}
		}
		release := make(chan struct{})
		identities := divergent.revisions.identities.Load()
		r.listen(t, divergent, nil, func(ctx context.Context, name string) error {
			<-release
			_, err := divergent.RefreshOne(ctx, name)
			return err
		})
		testwait.Until(t, "the divergent replica's head read at its LISTEN", func() (int64, bool) {
			got := divergent.revisions.identities.Load()
			return got, got > identities
		})
		divergent.awaitFollowed(t)
		if got := divergent.view.calls.Load(); got != 1 {
			t.Fatalf("the divergent replica listed %d times at OTHER's partial head; want its initialization alone", got)
		}
		r.retag("KEY", policy.TagTier, policy.TierHuman)
		mustReread(t, origin.Current, "KEY")
		if err := fanout.Notifier(r.st.Pool, origin.claimant)(t.Context(), "KEY"); err != nil {
			t.Fatal(err)
		}
		second := r.head()
		for i, peer := range peers {
			testwait.Until(t, fmt.Sprintf("peer %d to adopt KEY's partial head", i), func() (int64, bool) {
				got := peer.Get().Head.Revision
				return got, got == second.Revision
			})
			peer.awaitFollowed(t)
		}
		others := append([]*replica{origin}, peers...)
		baselines := make([]map[string]int64, len(others))
		commits := make([]int64, len(others))
		for i, other := range others {
			baselines[i], commits[i] = other.evidence(t), other.revisions.commits.Load()
		}
		divergentBefore := divergent.evidence(t)
		revisions, rows := r.counts()
		close(release)
		divergent.awaitLoads(t, "catch_up", "success", divergentBefore["catch_up/success"]+1)
		third := r.head()
		if third.Revision <= second.Revision || third.ValidatedRevision != third.Revision || divergent.Get().Head.Revision != third.Revision {
			t.Fatalf("the divergent replica's catch-up left the head %+v; want its different complete view as a new, fully validated revision", third)
		}
		if got := divergent.Get().Secrets["OTHER"].Owner; got != "ada@example.com" {
			t.Fatalf("the divergent replica's catch-up serves OTHER owned by %s; want its own stale view, ada", got)
		}
		requireEvidence(t, divergent, divergentBefore, map[string]int64{"calls": 1, "raw": 1, "catch_up/success": 1})
		for i, other := range others {
			other.awaitLoads(t, "catch_up", "failure", baselines[i]["catch_up/failure"]+1)
			other.awaitFollowed(t)
			requireEvidence(t, other, baselines[i], map[string]int64{"calls": 1, "raw": 1, "catch_up/failure": 1})
			if got := other.revisions.commits.Load() - commits[i]; got != 0 {
				t.Fatalf("replica %d committed %d times verifying the divergent head; want none", i, got)
			}
		}
		if head := r.head(); head.Revision != third.Revision || head.ValidatedRevision != third.ValidatedRevision || !head.ValidatedAt.Equal(third.ValidatedAt) {
			t.Fatalf("the failed verifications moved the head from %+v to %+v", third, head)
		}
		requireCounts(t, r.revisionRig, revisions+1, rows+1)
	})
}

// TestAHeadHintDoesNotOvertakeAPeerReread: the originating replica's partial reread commits and its
// value read is held. Its head hint reaches the peer first: the peer reads the head, finds a
// partial head its candidate differs from, and lists nothing while the value read is held. Released,
// the originator's notification reaches the peer, whose equal whole candidate adopts the head with
// no commit and no listing; the observation stays unmatched. Control: an ordinary catch-up on the
// partial-head hint lists while the value read is held.
func TestAHeadHintDoesNotOvertakeAPeerReread(t *testing.T) {
	t.Parallel()
	r := newLeaseRig(t)
	r.secrets.Put(policytest.TypeSecret("KEY", "ada@example.com", policy.TierAgent, policy.TypeGoogleServiceAccount, policytest.TypeValue(policy.TypeGoogleServiceAccount)))
	origin, peer := r.replica(r.after()), r.replica(r.after())
	r.listen(t, peer, nil, nil)
	before, commits, identities := peer.evidence(t), peer.revisions.commits.Load(), peer.revisions.identities.Load()
	changed, _ := r.secrets.Get(policytest.ID("KEY"))
	changed.Tags[policy.TagGuidance] = "a new value and tag"
	changed.Value = policytest.TypeValue(policy.TypeGoogleServiceAccount) + " "
	r.secrets.Put(changed)
	valueRead := origin.view.holdNextRead()
	reread1 := make(chan error, 1)
	go func() {
		_, err := origin.RefreshOne(context.Background(), "KEY")
		reread1 <- err
	}()
	testwait.Receive(t, "the originating reread's value read to be held", valueRead.entered)
	partial := r.head()
	if partial.ValidatedRevision == partial.Revision || origin.Get().Head.Revision != partial.Revision {
		t.Fatalf("the originating reread's partial commit left the head %+v; want a new revision without its own validation", partial)
	}
	testwait.Until(t, "the peer's read of the partial head", func() (int64, bool) {
		got := peer.revisions.identities.Load()
		return got, got > identities
	})
	peer.awaitFollowed(t)
	requireEvidence(t, peer, before, nil)
	if peer.Get().Head.Revision == partial.Revision {
		t.Fatal("the peer adopted the partial head before its reread")
	}
	close(valueRead.release)
	if err := testwait.Receive(t, "the originating reread", reread1); err != nil {
		t.Fatalf("the originating reread: %v", err)
	}
	if err := fanout.Notifier(r.st.Pool, origin.claimant)(t.Context(), "KEY"); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the peer to adopt the partial head", func() (int64, bool) {
		got := peer.Get().Head.Revision
		return got, got == partial.Revision
	})
	peer.awaitFollowed(t)
	requireEvidence(t, peer, before, nil)
	if got := peer.revisions.commits.Load() - commits; got != 0 {
		t.Fatalf("the peer committed %d times adopting the equal partial head; want none", got)
	}
	if head := r.head(); head.ValidatedRevision == head.Revision {
		t.Fatalf("the adoption validated the partial head: %+v", head)
	}
}

// verificationRig is TestAHintVerificationCannotCommitADifferentView's fixture: a writer replica
// that commits a fully validated changed head, and a follower behind it whose own listing and
// describes give the view from before that change.
type verificationRig struct {
	*leaseRig
	writer, follower *replica
	initial          policyrev.Head
}

func newVerificationRig(t *testing.T) *verificationRig {
	t.Helper()
	r := newLeaseRig(t)
	v := &verificationRig{leaseRig: r, writer: r.replica(r.after()), follower: r.replica(r.after())}
	pin(v.follower.view, listings(t, r.secrets))
	v.initial = r.head()
	return v
}

// change has the writer commit KEY's change as a new, fully validated revision.
func (v *verificationRig) change(t *testing.T) policyrev.Head {
	t.Helper()
	head := v.commitElsewhere(t, v.writer, "KEY", policy.TagTier, policy.TierHuman)
	if head.ValidatedRevision != head.Revision {
		t.Fatalf("the writer's commit left the head %+v; want it fully validated", head)
	}
	return head
}

// requireRejected fails t unless the follower's verification of head listed once, counted one
// catch_up failure, and changed no head, revision, audit row or published set.
func (v *verificationRig) requireRejected(t *testing.T, head policyrev.Head, before map[string]int64, published *policy.Set, revisions, rows int) {
	t.Helper()
	v.follower.awaitLoads(t, "catch_up", "failure", before["catch_up/failure"]+1)
	v.follower.awaitFollowed(t)
	requireEvidence(t, v.follower, before, map[string]int64{"calls": 1, "raw": 1, "catch_up/failure": 1})
	if after := v.head(); after.Revision != head.Revision || after.ValidatedRevision != head.ValidatedRevision || !after.ValidatedAt.Equal(head.ValidatedAt) {
		t.Fatalf("the rejected verification changed the head from %+v to %+v", head, after)
	}
	requireCounts(t, v.revisionRig, revisions, rows)
	if v.follower.Get() != published {
		t.Fatal("the rejected verification published a set")
	}
}

// TestAHintVerificationCannotCommitADifferentView: a follower behind a fully validated changed head,
// whose own listing and describes give another view, verifies on a hint, a reconnection and the
// periodic check alike: one listing, one catch_up failure, and no head, audit, validation or
// publication change, and no new hint. Repaired, its view verifies and adopts the head with no new
// revision. A head that moves after the captured head read or during the listing is rejected too,
// as is an attempt that reaches its deadline. An operation's catch-up, a scheduled claimant and an
// explicit Refresh keep their committing semantics and commit the different view. Controls:
// ordinary committing catch-up for a wake; a later head substituted as Base.
func TestAHintVerificationCannotCommitADifferentView(t *testing.T) {
	t.Parallel()
	t.Run("hint", func(t *testing.T) {
		t.Parallel()
		v := newVerificationRig(t)
		hints := listenRaw(t, v.st)
		v.listen(t, v.follower, nil, nil)
		before, published := v.follower.evidence(t), v.follower.Get()
		head := v.change(t)
		revisions, rows := v.counts()
		v.requireRejected(t, head, before, published, revisions, rows)
		if got := nextHint(t, hints); got != "" {
			t.Fatalf("the first hint after the change carries %q; want the writer's empty hint", got)
		}
		v.exec(t, `select pg_notify($1, 'sentinel')`, policyrev.HeadChangedChannel)
		if got := nextHint(t, hints); got != "sentinel" {
			t.Fatalf("the hint after the rejected verification carries %q; want the sentinel, no hint of the follower's", got)
		}
	})
	t.Run("reconnect", func(t *testing.T) {
		t.Parallel()
		v := newVerificationRig(t)
		dial := &gatedDial{st: v.st}
		connected := v.listen(t, v.follower, dial.dial, nil)
		v.follower.awaitFollowed(t)
		before, published := v.follower.evidence(t), v.follower.Get()
		dial.shut()
		v.dropListeners(t)
		head := v.change(t)
		revisions, rows := v.counts()
		dial.open()
		testwait.Receive(t, "the follower's LISTEN again", connected)
		v.requireRejected(t, head, before, published, revisions, rows)
	})
	t.Run("periodic", func(t *testing.T) {
		t.Parallel()
		r := newLeaseRig(t)
		writer, follower := r.replica(r.before()), r.replica(r.before())
		pin(follower.view, listings(t, r.secrets))
		v := &verificationRig{leaseRig: r, writer: writer, follower: follower, initial: r.head()}
		r.retag("KEY", policy.TagTier, policy.TierHuman)
		r.tick(t, writer, r.start)
		head := r.head()
		revisions, rows := r.counts()
		before, published := follower.evidence(t), follower.Get()
		r.tick(t, follower, r.start)
		v.requireRejected(t, head, before, published, revisions, rows)
		t.Run("repaired_view", func(t *testing.T) {
			unpin(follower.view)
			before := follower.evidence(t)
			follower.HeadChanged()
			follower.awaitLoads(t, "catch_up", "success", before["catch_up/success"]+1)
			follower.awaitFollowed(t)
			requireEvidence(t, follower, before, map[string]int64{"calls": 1, "raw": 1, "catch_up/success": 1})
			if got := follower.Get().Head; got.Revision != head.Revision {
				t.Fatalf("the repaired follower publishes revision %d; want the head's %d", got.Revision, head.Revision)
			}
			requireCounts(t, r.revisionRig, revisions, rows)
		})
	})
	for _, row := range []string{"head_moves_before_listing", "head_moves_during_listing"} {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			v := newVerificationRig(t)
			head := v.change(t)
			// The follower's view gives the changed head's own view: only the head moving under
			// it can refuse its verification.
			pin(v.follower.view, listings(t, v.secrets))
			moved := make(chan policyrev.Head, 1)
			move := func() {
				head, err := policytest.CommitThrough(context.Background(), v.st, v.writer.Current, func() { v.retag("OTHER", policy.TagGuidance, "moved under the verification") })
				if err != nil {
					t.Error(err)
				}
				moved <- head
			}
			if row == "head_moves_before_listing" {
				v.follower.revisions.afterHead.Store(&move)
			} else {
				v.follower.view.FirstList = move
			}
			heads := v.follower.revisions.heads.Load()
			before, published := v.follower.evidence(t), v.follower.Get()
			v.follower.HeadChanged()
			later := testwait.Receive(t, "the head to move under the verification", moved)
			revisions, rows := v.counts()
			v.requireRejected(t, later, before, published, revisions, rows)
			if got := v.follower.revisions.heads.Load() - heads; got != 1 {
				t.Fatalf("the verification read the complete head %d times; want its one captured read", got)
			}
			if later.Revision == head.Revision {
				t.Fatal("the fixture did not move the head")
			}
		})
	}
	t.Run("deadline", func(t *testing.T) {
		t.Parallel()
		v := newVerificationRig(t)
		head := v.change(t)
		hold := v.follower.view.holdNext(true)
		before, published := v.follower.evidence(t), v.follower.Get()
		revisions, rows := v.counts()
		v.follower.HeadChanged()
		testwait.Receive(t, "the verification's listing to be held", hold.entered)
		deadline := v.follower.clock.Now().Add(policyrev.LoaderAttempt)
		v.follower.clock.AwaitArmedAt(t, "the verification's deadline", deadline)
		v.follower.clock.Set(deadline)
		v.requireRejected(t, head, before, published, revisions, rows)
	})
	ordinary := func(t *testing.T, v *verificationRig, head policyrev.Head, load func() error) {
		t.Helper()
		revisions, rows := v.counts()
		if err := load(); err != nil {
			t.Fatalf("the ordinary load: %v", err)
		}
		after := v.head()
		if after.Revision <= head.Revision || after.ValidatedRevision != after.Revision || v.follower.Get().Head.Revision != after.Revision {
			t.Fatalf("the ordinary load left the head %+v; want the follower's different view committed as a new, validated revision", after)
		}
		if got := v.follower.Get().Secrets["KEY"].Tier; got != policy.TierAgent {
			t.Fatalf("the ordinary load serves KEY %s; want the follower's own view, agent", got)
		}
		requireCounts(t, v.revisionRig, revisions+1, rows+1)
	}
	t.Run("operation_catch_up_commits_a_different_view", func(t *testing.T) {
		t.Parallel()
		v := newVerificationRig(t)
		head := v.change(t)
		ordinary(t, v, head, func() error { return v.follower.CatchUp(policy.OneCatchUp(t.Context())) })
	})
	t.Run("explicit_refresh_commits_a_different_view", func(t *testing.T) {
		t.Parallel()
		v := newVerificationRig(t)
		head := v.change(t)
		ordinary(t, v, head, func() error { return v.follower.Refresh(t.Context()) })
	})
	t.Run("scheduled_claimant_commits_a_different_view", func(t *testing.T) {
		t.Parallel()
		r := newLeaseRig(t)
		v := &verificationRig{leaseRig: r, writer: r.replica(r.after()), follower: r.replica(r.before())}
		pin(v.follower.view, listings(t, r.secrets))
		head := v.change(t)
		ordinary(t, v, head, func() error {
			r.tick(t, v.follower, r.start)
			if period := r.row(t); !period.Served || period.ClaimantID != v.follower.claimant {
				return fmt.Errorf("the scheduled load left the period row %+v", period)
			}
			return nil
		})
	})
}

// listenRaw is a LISTEN of the test's own on policyrev.HeadChangedChannel, closed when t ends.
func listenRaw(t *testing.T, st *store.Store) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), st.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(t.Context(), `listen `+policyrev.HeadChangedChannel); err != nil {
		t.Fatal(err)
	}
	return conn
}

// nextHint is the payload of the next notification conn receives.
func nextHint(t *testing.T, conn *pgx.Conn) string {
	t.Helper()
	note, err := conn.WaitForNotification(testwait.Context(t))
	if err != nil {
		t.Fatalf("wait for a head hint: %v", err)
	}
	return note.Payload
}

// TestAHeadCommitNotifiesFollowers: the guarded transaction that moves the head's revision notifies
// policyrev.HeadChangedChannel with an empty payload, delivered once the head it names has
// committed; a commit that rolls back delivers none, and an unchanged validation sends none. Each
// silent case is proved by order: a sentinel sent after it is the next notification received.
// Control: removing the notification, sending it before the commit, or on unchanged validation.
func TestAHeadCommitNotifiesFollowers(t *testing.T) {
	t.Parallel()
	t.Run("changed_commit", func(t *testing.T) {
		t.Parallel()
		r := newLeaseRig(t)
		writer := r.replica(r.after())
		hints := listenRaw(t, r.st)
		head := r.commitElsewhere(t, writer, "KEY", policy.TagTier, policy.TierHuman)
		if got := nextHint(t, hints); got != "" {
			t.Fatalf("the head hint carries %q; want an empty payload", got)
		}
		if committed := r.head(); committed.Revision != head.Revision {
			t.Fatalf("at the hint the head is %d; want the committed %d", committed.Revision, head.Revision)
		}
	})
	for _, row := range []string{"rollback", "unchanged_validation"} {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			r := newLeaseRig(t)
			writer := r.replica(r.after())
			hints := listenRaw(t, r.st)
			if row == "rollback" {
				allow := storetest.RefuseHeadUpdates(t, r.st)
				r.retag("KEY", policy.TagTier, policy.TierHuman)
				if err := writer.Refresh(t.Context()); err == nil {
					t.Fatal("the refused commit answered no error")
				}
				allow()
			} else {
				mustRefresh(t, writer.Current)
			}
			r.exec(t, `select pg_notify($1, 'sentinel')`, policyrev.HeadChangedChannel)
			if got := nextHint(t, hints); got != "sentinel" {
				t.Fatalf("the first notification after the %s carries %q; want the sentinel", row, got)
			}
		})
	}
}

// TestLostNotificationFindsTheHead: a follower that heard no hint for a head another process
// committed reads the head at the period's boundary, where another process served the period
// (periodic), and after its LISTEN connection comes back (reconnect), and verifies and adopts it.
// Control: removing the fallback or the reconnect head read leaves it behind.
func TestLostNotificationFindsTheHead(t *testing.T) {
	t.Parallel()
	t.Run("periodic", func(t *testing.T) {
		t.Parallel()
		r := newLeaseRig(t)
		writer, follower := r.replica(r.before()), r.replica(r.before())
		r.retag("KEY", policy.TagTier, policy.TierHuman)
		r.tick(t, writer, r.start)
		head := r.head()
		if follower.Get().Head.Revision == head.Revision {
			t.Fatal("the follower published the head before its boundary")
		}
		before := follower.evidence(t)
		r.tick(t, follower, r.start)
		follower.awaitLoads(t, "catch_up", "success", before["catch_up/success"]+1)
		follower.awaitFollowed(t)
		requireEvidence(t, follower, before, map[string]int64{"calls": 1, "raw": 1, "catch_up/success": 1})
		if follower.Get().Head.Revision != head.Revision {
			t.Fatalf("after its boundary the follower publishes %d; want the head %d", follower.Get().Head.Revision, head.Revision)
		}
	})
	t.Run("reconnect", func(t *testing.T) {
		t.Parallel()
		r := newLeaseRig(t)
		writer, follower := r.replica(r.after()), r.replica(r.after())
		dial := &gatedDial{st: r.st}
		connected := r.listen(t, follower, dial.dial, nil)
		follower.awaitFollowed(t)
		dial.shut()
		r.dropListeners(t)
		head := r.commitElsewhere(t, writer, "KEY", policy.TagTier, policy.TierHuman)
		if follower.Get().Head.Revision == head.Revision {
			t.Fatal("the follower published the head while it had no LISTEN")
		}
		dial.open()
		testwait.Receive(t, "the follower's LISTEN again", connected)
		testwait.Until(t, "the follower to find the head at its reconnection", func() (int64, bool) {
			got := follower.Get().Head.Revision
			return got, got == head.Revision
		})
	})
}

// TestLoaderEvidenceCountsActualLoads: each full load of the inventory counts exactly one cause and
// result, and each actual List call, failed and held ones included, moves the unchanged raw list
// counter; a refused claim, a matching follower's head read and an equal-candidate adoption list
// nothing and count nothing; a killed claimant counts no invented outcome; a scheduled success is
// counted, and its gauge set, only once its commit has committed; no gauge copies another process's
// period; and each claim line names its committed claim row exactly. Controls: omitting failed List
// calls, counting success before the commit, copying a peer's served gauge, or omitting the
// mismatching verification's failure.
func TestLoaderEvidenceCountsActualLoads(t *testing.T) {
	// Not parallel: logtest.SetDefault captures the scheduled loader's claim lines from the
	// process-wide logger.
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	claimLines := func(claimant string) []map[string]any {
		var lines []map[string]any
		for _, record := range capture.Records() {
			if record.Message != policy.LoaderClaimMessage {
				continue
			}
			fields := map[string]any{}
			record.Attrs(func(a slog.Attr) bool {
				fields[a.Key] = a.Value.Any()
				return true
			})
			if fields["claimant_id"] == claimant {
				lines = append(lines, fields)
			}
		}
		return lines
	}
	t.Run("initial_success", func(t *testing.T) {
		r := newLeaseRig(t)
		rep := r.replica(r.after())
		zero := map[string]int64{}
		for key := range rep.evidence(t) {
			zero[key] = 0
		}
		requireEvidence(t, rep, zero, map[string]int64{"calls": 1, "raw": 1, "initial/success": 1})
	})
	t.Run("moved_head_startup_attempt", func(t *testing.T) {
		r := newLeaseRig(t)
		other := r.replica(r.after())
		holds := make(chan *storeHold, 1)
		started := make(chan *replica, 1)
		go func() {
			rep, err := r.startReplica(r.st, r.after(), func(l *policy.Loader) { holds <- l.Store.(*leaseView).holdNext(false) })
			if err != nil {
				t.Error(err)
			}
			started <- rep
		}()
		hold := testwait.Receive(t, "the starting replica's first listing to be armed", holds)
		testwait.Receive(t, "the first listing", hold.entered)
		r.commitElsewhere(t, other, "OTHER", policy.TagGuidance, "moved under the first load")
		close(hold.release)
		rep := testwait.Receive(t, "the replica's start", started)
		if rep == nil {
			t.FailNow()
		}
		requireEvidence(t, rep, map[string]int64{"calls": 0, "raw": 0, "initial/success": 0, "initial/failure": 0}, map[string]int64{"calls": 2, "raw": 2, "initial/failure": 1, "initial/success": 1})
	})
	for _, row := range []string{"boot_catch_up", "explicit_refresh_by_another_caller"} {
		t.Run(row, func(t *testing.T) {
			r := newLeaseRig(t)
			rep := r.replica(r.after())
			before := rep.evidence(t)
			if row == "boot_catch_up" {
				mustRefresh(t, rep.Current)
			} else {
				r.commitElsewhere(t, rep, "KEY", policy.TagTier, policy.TierHuman)
			}
			requireEvidence(t, rep, before, map[string]int64{"calls": 1, "raw": 1, "catch_up/success": 1})
		})
	}
	t.Run("scheduled_success_and_its_claim_line", func(t *testing.T) {
		r := newLeaseRig(t)
		rep, peer := r.replica(r.before()), r.replica(r.before())
		before, peerBefore := rep.evidence(t), peer.evidence(t)
		r.tick(t, rep, r.start)
		requireEvidence(t, rep, before, map[string]int64{"calls": 1, "raw": 1, "scheduled/success": 1})
		if got := rep.served(t); got != float64(r.start.Unix()) {
			t.Fatalf("the serving replica's gauge reads %v; want %d", got, r.start.Unix())
		}
		row := r.row(t)
		lines := claimLines(rep.claimant)
		if len(lines) != 1 {
			t.Fatalf("the serving replica wrote %d claim lines; want one", len(lines))
		}
		want := map[string]any{
			"period_seconds": row.PeriodSeconds, "period_start": row.PeriodStart.UTC().Format(time.RFC3339Nano),
			"attempt_id": row.AttemptID, "claimant_id": row.ClaimantID,
			"claim_until": row.ClaimUntil.UTC().Format(time.RFC3339Nano), "attempt_number": row.AttemptNumber,
		}
		for key, value := range want {
			if lines[0][key] != value {
				t.Errorf("the claim line's %s is %v (%T); want the committed row's %v (%T)", key, lines[0][key], lines[0][key], value, value)
			}
		}
		if len(lines[0]) != len(want) {
			t.Errorf("the claim line carries %v; want exactly %v", lines[0], want)
		}
		r.tick(t, peer, r.start)
		requireEvidence(t, peer, peerBefore, nil)
		if got := peer.served(t); !math.IsNaN(got) {
			t.Fatalf("the peer whose claim the served period refused reads %v; want NaN, never a copy of another's period", got)
		}
		if got := claimLines(peer.claimant); len(got) != 0 {
			t.Fatalf("the refused peer wrote claim lines %v; want none", got)
		}
	})
	t.Run("failed_listing", func(t *testing.T) {
		r := newLeaseRig(t)
		rep := r.replica(r.before())
		before := rep.evidence(t)
		r.secrets.FailNext("list", errors.New("fixture: the listing failed"))
		r.tick(t, rep, r.start)
		requireEvidence(t, rep, before, map[string]int64{"calls": 1, "raw": 1, "scheduled/failure": 1})
	})
	t.Run("timed_out_listing", func(t *testing.T) {
		r := newLeaseRig(t)
		rep := r.replica(r.before())
		before := rep.evidence(t)
		hold := rep.view.holdNext(true)
		r.fire(t, rep, r.start)
		testwait.Receive(t, "the listing to be held", hold.entered)
		rep.clock.AwaitArmedAt(t, "the attempt's deadline", r.start.Add(policyrev.LoaderAttempt))
		rep.clock.Set(r.start.Add(policyrev.LoaderAttempt))
		rep.awaitWake(t)
		// The attempt ends at its deadline; the load, its listing answering the deadline, counts its
		// own failure as it returns.
		rep.awaitLoads(t, "scheduled", "failure", 1)
		requireEvidence(t, rep, before, map[string]int64{"calls": 1, "raw": 1, "scheduled/failure": 1})
	})
	t.Run("failed_publication", func(t *testing.T) {
		r := newLeaseRig(t)
		rep := r.replica(r.before())
		storetest.RefuseHeadUpdates(t, r.st)
		before := rep.evidence(t)
		r.tick(t, rep, r.start)
		requireEvidence(t, rep, before, map[string]int64{"calls": 1, "raw": 1, "scheduled/failure": 1})
	})
	t.Run("killed_claimant_then_lost_claim", func(t *testing.T) {
		r := newLeaseRig(t)
		k := r.abandon(t)
		killed := k.killed.evidence(t)
		r.expire(t)
		k.survivor.clock.Set(k.recheck)
		k.survivor.awaitWake(t)
		requireEvidence(t, k.killed, killed, nil)
		close(k.hold.release)
		k.killed.awaitLoads(t, "scheduled", "lost_claim", 1)
		requireEvidence(t, k.killed, killed, map[string]int64{"scheduled/lost_claim": 1})
	})
	t.Run("success_counted_only_after_its_commit", func(t *testing.T) {
		r := newLeaseRig(t)
		rep := r.replica(r.before())
		before := rep.evidence(t)
		holder, err := r.st.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer holder.Rollback(context.Background())
		if _, err := holder.Exec(t.Context(), `select 1 from policy_head where singleton for update`); err != nil {
			t.Fatal(err)
		}
		r.fire(t, rep, r.start)
		storetest.AwaitLockWaiters(t, r.st.Pool, holder, 1)
		requireEvidence(t, rep, before, map[string]int64{"calls": 1, "raw": 1})
		if got := rep.served(t); !math.IsNaN(got) {
			t.Fatalf("the gauge reads %v while the commit waits; want NaN", got)
		}
		if err := holder.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		rep.awaitWake(t)
		requireEvidence(t, rep, before, map[string]int64{"calls": 1, "raw": 1, "scheduled/success": 1})
	})
	t.Run("operation_and_reread_catch_up", func(t *testing.T) {
		r := newLeaseRig(t)
		rep, other := r.replica(r.after()), r.replica(r.after())
		r.commitElsewhere(t, other, "OTHER", policy.TagGuidance, "ahead of the replica")
		before := rep.evidence(t)
		if err := rep.CatchUp(policy.OneCatchUp(t.Context())); err != nil {
			t.Fatal(err)
		}
		requireEvidence(t, rep, before, map[string]int64{"calls": 1, "raw": 1, "catch_up/success": 1})
		r.commitElsewhere(t, other, "OTHER", policy.TagGuidance, "ahead again")
		r.retag("KEY", policy.TagTier, policy.TierHuman)
		before = rep.evidence(t)
		mustReread(t, rep.Current, "KEY")
		requireEvidence(t, rep, before, map[string]int64{"calls": 1, "raw": 1, "catch_up/success": 1})
	})
	t.Run("head_verifications", func(t *testing.T) {
		for _, row := range []string{"matches", "differs", "moved_head", "deadline"} {
			t.Run(row, func(t *testing.T) {
				v := newVerificationRig(t)
				head := v.change(t)
				want := map[string]int64{"calls": 1, "raw": 1, "catch_up/failure": 1}
				switch row {
				case "matches":
					unpin(v.follower.view)
					want = map[string]int64{"calls": 1, "raw": 1, "catch_up/success": 1}
				case "moved_head":
					pin(v.follower.view, listings(t, v.secrets))
					move := func() {
						if _, err := policytest.CommitThrough(context.Background(), v.st, v.writer.Current, func() { v.retag("OTHER", policy.TagGuidance, "moved") }); err != nil {
							t.Error(err)
						}
					}
					v.follower.revisions.afterHead.Store(&move)
				}
				var hold *storeHold
				if row == "deadline" {
					hold = v.follower.view.holdNext(true)
				}
				before := v.follower.evidence(t)
				v.follower.HeadChanged()
				if hold != nil {
					testwait.Receive(t, "the verification's listing to be held", hold.entered)
					deadline := v.follower.clock.Now().Add(policyrev.LoaderAttempt)
					v.follower.clock.AwaitArmedAt(t, "the verification's deadline", deadline)
					v.follower.clock.Set(deadline)
				}
				result := "failure"
				if row == "matches" {
					result = "success"
				}
				v.follower.awaitLoads(t, "catch_up", result, before["catch_up/"+result]+1)
				v.follower.awaitFollowed(t)
				requireEvidence(t, v.follower, before, want)
				if row == "matches" && v.follower.Get().Head.Revision != head.Revision {
					t.Fatalf("the matching verification publishes %d; want %d", v.follower.Get().Head.Revision, head.Revision)
				}
			})
		}
	})
	t.Run("no_listing_rows", func(t *testing.T) {
		r := newLeaseRig(t)
		rep, other := r.replica(r.after()), r.replica(r.after())
		// A matching follower's head read: another process validates the same revision.
		before, identities := rep.evidence(t), rep.revisions.identities.Load()
		mustRefresh(t, other.Current)
		rep.HeadChanged()
		testwait.Until(t, "the follower's head read", func() (int64, bool) {
			got := rep.revisions.identities.Load()
			return got, got > identities
		})
		rep.awaitFollowed(t)
		requireEvidence(t, rep, before, nil)
		// An equal-candidate adoption: the replica's own reread of a name another process
		// committed adopts that head.
		r.retag("KEY", policy.TagGuidance, "committed by another process's reread")
		mustReread(t, other.Current, "KEY")
		commits := rep.revisions.commits.Load()
		mustReread(t, rep.Current, "KEY")
		rep.HeadChanged()
		rep.awaitFollowed(t)
		requireEvidence(t, rep, before, nil)
		if rep.Get().Head.Revision != r.head().Revision || rep.revisions.commits.Load() != commits {
			t.Fatalf("the equal candidate published %d committing %d times; want the head %d adopted with no commit", rep.Get().Head.Revision, rep.revisions.commits.Load()-commits, r.head().Revision)
		}
	})
}
