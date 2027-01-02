package enroll

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const servingInterval = 10 * time.Minute

const notServingAfter = 3 * servingInterval

const outageGap = notServingAfter + time.Minute

var servingStart = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)

type servingRig struct {
	svc   *Service
	clock *ServingClock
	cred  Credential
}

func newServingRig(t *testing.T) servingRig {
	t.Helper()
	return servingRigOn(t, newService(t))
}

func servingRigOn(t *testing.T, svc *Service) servingRig {
	t.Helper()
	return servingRig{
		svc:   svc,
		clock: &ServingClock{Enrollments: svc, Interval: servingInterval, NotServingAfter: notServingAfter, Clock: clocktest.New(servingStart)},
		cred:  mintCredential(t, svc, str("ada@example.com"), nil, "devbox"),
	}
}

// otherBroker is the service of a second broker on the same database. Each broker has one connection to beat over.
func (r servingRig) otherBroker(t *testing.T) *Service {
	t.Helper()
	st, err := store.Open(context.Background(), r.svc.Store.Pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the other broker's store: %v", err)
	}
	t.Cleanup(st.Close)
	return serviceOn(t, st)
}

func (r servingRig) enroll(t *testing.T, runtimeID string) string {
	t.Helper()
	e, err := r.svc.Create(context.Background(), r.cred, Enrollment{Kind: "session", RuntimeID: runtimeID, Operator: str("ada@example.com"), Thumbprint: "tp-" + runtimeID})
	if err != nil {
		t.Fatalf("Create(%s): %v", runtimeID, err)
	}
	return e.ID.String()
}

func (r servingRig) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := r.svc.Store.Pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func (r servingRig) setLease(t *testing.T, id, expr string, args ...any) {
	t.Helper()
	r.exec(t, `update enrollments set lease_expires_at = `+expr+` where id=$1`, append([]any{id}, args...)...)
}

func (r servingRig) lease(t *testing.T, id string) time.Time {
	t.Helper()
	var lease time.Time
	if err := r.svc.Store.Pool.QueryRow(context.Background(), `select lease_expires_at from enrollments where id=$1`, id).Scan(&lease); err != nil {
		t.Fatal(err)
	}
	return lease
}

func (r servingRig) servingOf(t *testing.T, clock *ServingClock) (time.Time, time.Duration) {
	t.Helper()
	var last time.Time
	var threshold time.Duration
	if err := r.svc.Store.Pool.QueryRow(context.Background(), `select last_serving_at, not_serving_after from broker_serving where process=$1`,
		clock.processID()).Scan(&last, &threshold); err != nil {
		t.Fatalf("read the broker_serving row of process %s: %v", clock.processID(), err)
	}
	return last, threshold
}

func (r servingRig) serving(t *testing.T) (time.Time, time.Duration) {
	t.Helper()
	return r.servingOf(t, r.clock)
}

func (r servingRig) latest(t *testing.T) time.Time {
	t.Helper()
	var last time.Time
	if err := r.svc.Store.Pool.QueryRow(context.Background(), `select max(last_serving_at) from broker_serving`).Scan(&last); err != nil {
		t.Fatal(err)
	}
	return last
}

func (r servingRig) processes(t *testing.T) []string {
	t.Helper()
	var processes []string
	if err := r.svc.Store.Pool.QueryRow(context.Background(), `select coalesce(array_agg(process order by process), '{}') from broker_serving`).Scan(&processes); err != nil {
		t.Fatal(err)
	}
	return processes
}

func (r servingRig) now(t *testing.T) time.Time {
	t.Helper()
	var now time.Time
	if err := r.svc.Store.Pool.QueryRow(context.Background(), `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	return now
}

func (r servingRig) beat(t *testing.T) (before, after time.Time) {
	t.Helper()
	before = r.now(t)
	if err := r.clock.Beat(context.Background()); err != nil {
		t.Fatalf("Beat: %v", err)
	}
	return before, r.now(t)
}

func (r servingRig) live(t *testing.T, id string) bool {
	t.Helper()
	_, live, err := r.svc.Lookup(context.Background(), id)
	if err != nil {
		t.Fatalf("Lookup(%s): %v", id, err)
	}
	return live
}

func (r servingRig) endLapsed(t *testing.T) []string {
	t.Helper()
	ended, err := r.svc.EndLapsed(context.Background())
	if err != nil {
		t.Fatalf("EndLapsed: %v", err)
	}
	ids := []string{}
	for _, e := range ended {
		ids = append(ids, e.ID)
	}
	return ids
}

func within(t *testing.T, what string, got, low, high time.Time) {
	t.Helper()
	if got.Before(low) || got.After(high) {
		t.Fatalf("%s = %s, want it between %s and %s", what, got, low, high)
	}
}

type logBuffer = logtest.Buffer

func captureSlog(t *testing.T) *logBuffer {
	t.Helper()
	logged := &logBuffer{}
	logtest.SetDefault(t, slog.NewTextHandler(logged, nil))
	return logged
}

func TestBeforeAnyBeatALapsedLeaseIsLapsed(t *testing.T) {
	r := newServingRig(t)
	id := r.enroll(t, "box-unbeaten")
	if processes := r.processes(t); len(processes) != 0 {
		t.Fatalf("broker_serving before any beat holds %v, want no row", processes)
	}
	r.setLease(t, id, `now() - interval '1 minute'`)

	if r.live(t, id) {
		t.Fatal("Lookup answered live a lease that ran out before any broker beat")
	}
	if ended := r.endLapsed(t); len(ended) != 1 || ended[0] != id {
		t.Fatalf("EndLapsed ended %v, want just %s", ended, id)
	}
}

func TestABeatAfterAGapWithinTheThresholdMovesNoLease(t *testing.T) {
	r := newServingRig(t)
	r.beat(t)
	id := r.enroll(t, "box-short-gap")
	r.exec(t, `update broker_serving set last_serving_at = now() - interval '5 seconds'`)
	r.setLease(t, id, `now() - interval '1 second'`)
	last, _ := r.serving(t)
	lease := r.lease(t, id)

	if r.live(t, id) {
		t.Fatal("Lookup answered live a lease that ran out while a broker was serving")
	}
	before, after := r.beat(t)
	if got := r.lease(t, id); !got.Equal(lease) {
		t.Fatalf("lease after a beat within the threshold = %s, want it left at %s", got, lease)
	}
	moved, threshold := r.serving(t)
	within(t, "last_serving_at after the beat", moved, before, after)
	if !moved.After(last) || threshold != notServingAfter {
		t.Fatalf("broker_serving after the beat = %s, %s; want it moved past %s with threshold %s", moved, threshold, last, notServingAfter)
	}
	if ended := r.endLapsed(t); len(ended) != 1 || ended[0] != id {
		t.Fatalf("EndLapsed ended %v, want just %s", ended, id)
	}
}

func TestTheTimeNoBrokerServedIsGivenBackToTheLeasesItRanOut(t *testing.T) {
	r := newServingRig(t)
	ctx := context.Background()
	r.beat(t)
	restorable := r.enroll(t, "box-restorable")
	renewer := r.enroll(t, "box-renewer")
	before := r.enroll(t, "box-ran-out-before")
	revoked := r.enroll(t, "box-revoked")
	capped := r.enroll(t, "box-capped")
	if err := r.svc.Revoke(ctx, r.cred, revoked, "ada@example.com"); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	r.exec(t, `update broker_serving set last_serving_at = now() - $1::interval`, outageGap)
	r.setLease(t, restorable, `now() - interval '1 minute'`)
	r.setLease(t, renewer, `now() - interval '1 minute'`)
	r.setLease(t, revoked, `now() - interval '1 minute'`)
	r.setLease(t, before, `now() - $2::interval`, outageGap+10*time.Minute)
	r.setLease(t, capped, `now() + interval '55 minutes'`)

	for id, want := range map[string]bool{restorable: true, renewer: true, before: false, revoked: false, capped: true} {
		if got := r.live(t, id); got != want {
			t.Fatalf("Lookup(%s) live = %v, want %v", id, got, want)
		}
	}
	if ended := r.endLapsed(t); len(ended) != 1 || ended[0] != before {
		t.Fatalf("EndLapsed ended %v, want just the lease that ran out before the latest beat, %s", ended, before)
	}
	if _, err := r.svc.Renew(ctx, renewer, ""); err != nil {
		t.Fatalf("Renew of a lease that ran out while no broker served: %v", err)
	}
	if _, err := r.svc.Renew(ctx, before, ""); !errors.Is(err, ErrNotLive) {
		t.Fatalf("Renew of the ended enrollment = %v, want ErrNotLive", err)
	}

	last := r.latest(t)
	old := map[string]time.Time{}
	for _, id := range []string{restorable, before, revoked, capped} {
		old[id] = r.lease(t, id)
	}
	beatBefore, beatAfter := r.beat(t)

	within(t, "the restored lease", r.lease(t, restorable), old[restorable].Add(beatBefore.Sub(last)), old[restorable].Add(beatAfter.Sub(last)))
	within(t, "the capped lease", r.lease(t, capped), beatBefore.Add(r.svc.Lease), beatAfter.Add(r.svc.Lease))
	within(t, "the renewed lease", r.lease(t, renewer), beatBefore, beatAfter.Add(r.svc.Lease))
	for _, id := range []string{before, revoked} {
		if got := r.lease(t, id); !got.Equal(old[id]) {
			t.Fatalf("lease of ended enrollment %s = %s after the beat, want it left at %s", id, got, old[id])
		}
	}
	moved, _ := r.serving(t)
	within(t, "last_serving_at after the beat", moved, beatBefore, beatAfter)

	var guard bool
	if err := r.svc.Store.Pool.QueryRow(ctx, `select enrollment_lease_live(now() - interval '1 second')`).Scan(&guard); err != nil {
		t.Fatal(err)
	}
	if guard {
		t.Fatal("enrollment_lease_live answered a lease that just ran out live after the beat gave the time back")
	}
	if !r.lease(t, restorable).After(r.now(t)) || !r.live(t, restorable) {
		t.Fatalf("the restored lease %s is not live on its own value", r.lease(t, restorable))
	}
	if ended := r.endLapsed(t); len(ended) != 0 {
		t.Fatalf("EndLapsed after the beat ended %v, want nothing", ended)
	}
}

func TestTwoBeatsAtOnceGiveTheTimeBackOnce(t *testing.T) {
	r := newServingRig(t)
	ctx := context.Background()
	other := &ServingClock{Enrollments: r.otherBroker(t), Interval: servingInterval, NotServingAfter: notServingAfter, Clock: r.clock.Clock}
	r.beat(t)
	if err := other.Beat(ctx); err != nil {
		t.Fatalf("Beat of the other broker: %v", err)
	}
	id := r.enroll(t, "box-concurrent")
	r.exec(t, `update broker_serving set last_serving_at = now() - $1::interval`, outageGap)
	r.setLease(t, id, `now() - interval '1 minute'`)
	last := r.latest(t)
	old := r.lease(t, id)

	holder, err := r.svc.Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(ctx) })
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock($1)`, servingLock); err != nil {
		t.Fatal(err)
	}
	start := r.now(t)
	done := make(chan error, 2)
	for _, clock := range []*ServingClock{r.clock, other} {
		go func() { done <- clock.Beat(ctx) }()
	}
	storetest.AwaitLockWaiters(t, r.svc.Store.Pool, holder, 2)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := testwait.Receive(t, "both beats to return once the serving lock is let go", done); err != nil {
			t.Fatalf("Beat: %v", err)
		}
	}
	end := r.now(t)

	within(t, "the lease after two beats", r.lease(t, id), old.Add(start.Sub(last)), old.Add(end.Sub(last)))
	for _, clock := range []*ServingClock{r.clock, other} {
		moved, _ := r.servingOf(t, clock)
		within(t, "last_serving_at after the beats", moved, start, end)
	}
}

func TestABeatNeverMovesTheClockBackward(t *testing.T) {
	r := newServingRig(t)
	r.exec(t, `insert into broker_serving (process, last_serving_at, not_serving_after) values ($1, now() + interval '1 hour', interval '1 second')`, r.clock.processID())
	ahead, _ := r.serving(t)
	r.beat(t)
	if got, threshold := r.serving(t); !got.Equal(ahead) || threshold != notServingAfter {
		t.Fatalf("broker_serving after the beat = %s, %s; want it left at %s with threshold %s", got, threshold, ahead, notServingAfter)
	}
}

func TestABeatRecreatesADeletedRow(t *testing.T) {
	r := newServingRig(t)
	r.beat(t)
	id := r.enroll(t, "box-no-row")
	r.exec(t, `delete from broker_serving`)
	r.setLease(t, id, `now() - interval '1 minute'`)
	if r.live(t, id) {
		t.Fatal("Lookup answered live a lapsed lease with no broker_serving row")
	}
	before, after := r.beat(t)
	last, threshold := r.serving(t)
	within(t, "the recreated last_serving_at", last, before, after)
	if threshold != notServingAfter {
		t.Fatalf("the recreated threshold = %s, want %s", threshold, notServingAfter)
	}
}

func TestABeatPrunesRowsAnHourBehindTheLatest(t *testing.T) {
	r := newServingRig(t)
	r.exec(t, `insert into broker_serving (process, last_serving_at, not_serving_after) values
		('gone', now() - interval '2 hours', interval '15 seconds'),
		('recent', now() - interval '30 minutes', interval '15 seconds')`)
	r.beat(t)
	if got, want := sortedCopy(r.processes(t)), sortedCopy([]string{r.clock.processID(), "recent"}); !slices.Equal(got, want) {
		t.Fatalf("broker_serving after the beat holds %v, want %v", got, want)
	}

	r.exec(t, `delete from broker_serving`)
	r.exec(t, `insert into broker_serving (process, last_serving_at, not_serving_after) values ('ahead', now() + interval '2 hours', interval '15 seconds')`)
	r.beat(t)
	if got := r.processes(t); !slices.Contains(got, "ahead") {
		t.Fatalf("broker_serving after the beat holds %v, want it to keep the latest row, ahead", got)
	}
}

func sortedCopy(s []string) []string {
	s = slices.Clone(s)
	slices.Sort(s)
	return s
}

func TestABeatCountsTheBrokersStillBeating(t *testing.T) {
	r := newServingRig(t)
	var counted []int
	r.clock.OnReplicas = func(replicas int) { counted = append(counted, replicas) }
	r.beat(t)
	r.beat(t)
	if want := []int{1, 1}; !slices.Equal(counted, want) {
		t.Fatalf("a lone broker's two beats counted %v, want %v", counted, want)
	}
	counted = nil
	r.exec(t, `insert into broker_serving (process, last_serving_at, not_serving_after) values
		('peer-1', now(), $1::interval),
		('peer-2', now(), $1::interval),
		('peer-3', now(), $1::interval),
		('peer-4', now(), $1::interval)`, notServingAfter)
	r.beat(t)
	if want := []int{5}; !slices.Equal(counted, want) {
		t.Fatalf("a beat beside four beating peers counted %v, want %v: the four and this process's own row", counted, want)
	}
	r.exec(t, `update broker_serving set last_serving_at = now() - $1::interval where process like 'peer-%'`, outageGap)
	r.beat(t)
	if want := []int{5, 1}; !slices.Equal(counted, want) {
		t.Fatalf("a beat beside four peers a minute past their own %s threshold counted %v, want %v", notServingAfter, counted, want)
	}
}

// If this test fails because it is brittle, delete it.
func TestAHeldServingLockFailsTheBeatAndAnotherBrokerKeepsTheGuardOff(t *testing.T) {
	r := newServingRig(t)
	ctx := context.Background()
	stuckTimers, servingTimers := clocktest.New(servingStart), clocktest.New(servingStart)
	stuck := &ServingClock{Enrollments: r.svc, Interval: servingInterval, NotServingAfter: notServingAfter, Clock: stuckTimers}
	serving := &ServingClock{Enrollments: r.otherBroker(t), Interval: servingInterval, NotServingAfter: notServingAfter, Clock: servingTimers}
	for _, clock := range []*ServingClock{stuck, serving} {
		if err := clock.Beat(ctx); err != nil {
			t.Fatalf("Beat: %v", err)
		}
	}
	id := r.enroll(t, "box-held")
	logged := captureSlog(t)
	r.exec(t, `update broker_serving set last_serving_at = now() - $2::interval where process = $1`, stuck.processID(), outageGap)
	r.setLease(t, id, `now() - interval '1 minute'`)

	holder, err := r.svc.Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(ctx) })
	if _, err := holder.Exec(ctx, `select from broker_serving where process=$1 for update`, stuck.processID()); err != nil {
		t.Fatal(err)
	}
	stuckLast, _ := r.servingOf(t, stuck)
	servingLast, _ := r.servingOf(t, serving)

	held := make(chan error, 1)
	go func() { held <- stuck.Beat(ctx) }()
	storetest.AwaitLockWaiters(t, r.svc.Store.Pool, holder, 1)
	deadline := stuckTimers.AwaitArmed(t, "the held beat's deadline", 1)
	if want := servingStart.Add(servingInterval); len(deadline) != 1 || !deadline[0].Equal(want) {
		t.Fatalf("the held beat armed %v, want one deadline at %s, Interval from its start", deadline, want)
	}
	stuckTimers.Set(deadline[0])
	if err := testwait.Receive(t, "the held beat to end at its deadline", held); err == nil || !beatTimedOut(err) {
		t.Fatalf("Beat on a held row = %v, want its own timeout", err)
	}

	runs, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	for _, clock := range []*ServingClock{stuck, serving} {
		wg.Go(func() { clock.Run(runs) })
	}
	first := r.beatsPast(t, serving, servingLast)
	tick := testwait.Until(t, "the serving broker's Run to wait on its tick alone", func() ([]time.Time, bool) {
		armed := servingTimers.Armed()
		return armed, len(armed) == 1
	})
	servingTimers.Set(tick[0])
	r.beatsPast(t, serving, first)
	stuckBeat := func(what string) {
		armed := stuckTimers.AwaitArmed(t, what, 2)
		stuckTimers.Set(armed[1])
	}
	stuckBeat("the stuck broker's tick and its first beat's deadline")
	testwait.Next(t, "Run's warning that the stuck broker could not beat", logged.Stream(), func(line string) bool {
		return strings.Contains(line, "level=WARN") && strings.Contains(line, "process="+stuck.processID())
	})
	stuckBeat("the stuck broker's next tick and its second beat's deadline")
	stuckTimers.AwaitArmed(t, "the stuck broker's tick and its third beat's deadline", 2)
	live := r.live(t, id)
	ended := r.endLapsed(t)
	cancel()
	testwait.Returns(t, "both brokers' Run to return once their context ended", wg.Wait)

	if live {
		t.Fatal("Lookup answered live a lease that ran out while another broker was serving")
	}
	if !slices.Contains(ended, id) {
		t.Fatalf("EndLapsed ended %v, want it to end %s", ended, id)
	}
	if last, _ := r.servingOf(t, serving); !last.After(first) {
		t.Fatalf("the serving broker's last_serving_at = %s, want it past %s, its first beat under Run: it beat again at its tick while the other row was held", last, first)
	}
	if last, _ := r.servingOf(t, stuck); !last.Equal(stuckLast) {
		t.Fatalf("the stuck broker's last_serving_at = %s, want it left at %s while its row is held", last, stuckLast)
	}
	warnings := []string{}
	for line := range strings.Lines(logged.String()) {
		if strings.Contains(line, "level=WARN") && strings.Contains(line, "process="+stuck.processID()) {
			warnings = append(warnings, line)
		}
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "the serving clock could not beat") || !strings.Contains(warnings[0], "timed_out=true") {
		t.Fatalf("Run logged %q for the stuck broker over two beats that timed out, want one warning that the serving clock could not beat, with timed_out=true", warnings)
	}
}

func (r servingRig) beatsPast(t *testing.T, clock *ServingClock, want time.Time) time.Time {
	t.Helper()
	return testwait.Until(t, "the serving broker's last_serving_at to pass "+want.String(), func() (time.Time, bool) {
		last, _ := r.servingOf(t, clock)
		return last, last.After(want)
	})
}

func TestRunBeatsAtOnceAndReturnsWhenItsContextEnds(t *testing.T) {
	r := newServingRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		r.clock.Run(ctx)
		close(done)
	}()
	testwait.Until(t, "Run to beat", func() ([]string, bool) {
		processes := r.processes(t)
		return processes, slices.Contains(processes, r.clock.processID())
	})
	cancel()
	testwait.Receive(t, "Run to return once its context ended", done)
}

type outageRow struct {
	process   string
	behind    time.Duration
	threshold time.Duration
}

func TestTheOutageRuleAgreesWithTheBeatsOldCondition(t *testing.T) {
	r := newServingRig(t)
	const threshold = 15 * time.Second
	for _, c := range []struct {
		name       string
		rows       []outageRow
		lease      time.Duration
		wantOutage bool
		wantLive   bool
	}{
		{name: "no row at all and a lease that has run out", lease: -time.Second},
		{name: "no row at all and a lease still running", lease: time.Second, wantLive: true},
		{
			name:  "a gap below the threshold",
			rows:  []outageRow{{process: "p1", behind: 10 * time.Second, threshold: threshold}},
			lease: -time.Second,
		},
		{
			name:  "a gap exactly on the threshold",
			rows:  []outageRow{{process: "p1", behind: threshold, threshold: threshold}},
			lease: -time.Second,
		},
		{
			name:       "a gap one microsecond past the threshold",
			rows:       []outageRow{{process: "p1", behind: threshold + time.Microsecond, threshold: threshold}},
			lease:      -time.Second,
			wantOutage: true,
			wantLive:   true,
		},
		{
			name:       "a lease that ran out before the latest beat",
			rows:       []outageRow{{process: "p1", behind: time.Minute, threshold: threshold}},
			lease:      -90 * time.Second,
			wantOutage: true,
		},
		{
			name:       "a lease that ran out exactly at the latest beat",
			rows:       []outageRow{{process: "p1", behind: time.Minute, threshold: threshold}},
			lease:      -time.Minute,
			wantOutage: true,
		},
		{
			name:       "a lease that ran out after the latest beat",
			rows:       []outageRow{{process: "p1", behind: time.Minute, threshold: threshold}},
			lease:      -30 * time.Second,
			wantOutage: true,
			wantLive:   true,
		},
		{
			name:       "a lease still running while no broker serves",
			rows:       []outageRow{{process: "p1", behind: time.Minute, threshold: threshold}},
			lease:      time.Second,
			wantOutage: true,
			wantLive:   true,
		},
		{
			name: "the latest row's own threshold decides, not an older row's",
			rows: []outageRow{
				{process: "older", behind: time.Minute, threshold: threshold},
				{process: "latest", behind: 20 * time.Second, threshold: 30 * time.Second},
			},
			lease: -time.Second,
		},
		{
			name: "an older row within its own generous threshold is not read",
			rows: []outageRow{
				{process: "older", behind: 5 * time.Minute, threshold: time.Hour},
				{process: "latest", behind: 20 * time.Second, threshold: threshold},
			},
			lease:      -10 * time.Second,
			wantOutage: true,
			wantLive:   true,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			tx, err := r.svc.Store.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			var at time.Time
			if err := tx.QueryRow(ctx, `select now()`).Scan(&at); err != nil {
				t.Fatal(err)
			}
			for _, row := range c.rows {
				if _, err := tx.Exec(ctx, `insert into broker_serving (process, last_serving_at, not_serving_after)
					values ($1, $2::timestamptz - $3::interval, $4::interval)`, row.process, at, row.behind, row.threshold); err != nil {
					t.Fatalf("insert the broker_serving row of %s: %v", row.process, err)
				}
			}
			lease := at.Add(c.lease)
			var outageSince, latest *time.Time
			var live, atIsNow bool
			if err := tx.QueryRow(ctx, `select broker_outage_since($1::timestamptz), enrollment_lease_live($2::timestamptz),
					(select max(last_serving_at) from broker_serving), now() = $1::timestamptz`,
				at, lease).Scan(&outageSince, &live, &latest, &atIsNow); err != nil {
				t.Fatal(err)
			}
			if !atIsNow {
				t.Fatalf("the transaction's now() is not %s, the instant its rows are placed against: enrollment_lease_live would measure from another instant", at)
			}
			outage := outageSince != nil
			if outage != c.wantOutage {
				t.Fatalf("broker_outage_since(%s) is not null = %t, want %t", at, outage, c.wantOutage)
			}
			if outage && (latest == nil || !outageSince.Equal(*latest)) {
				t.Fatalf("broker_outage_since(%s) = %s, want the latest row's last_serving_at %v: that is the instant the beat gives the gap back from",
					at, *outageSince, latest)
			}
			if live != c.wantLive {
				t.Fatalf("enrollment_lease_live(%s) = %t, want %t", lease, live, c.wantLive)
			}
		})
	}
}
