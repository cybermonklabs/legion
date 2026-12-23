package cistore

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// verdictNames names a verdict in a failure message.
var verdictNames = map[verdict]string{verdictIdle: "idle", verdictWait: "wait", verdictHeld: "held", verdictStuck: "stuck", verdictAttempt: "attempt"}

// predicates is what the predicates say of a record at one millisecond.
type predicates struct{ due, claimFresh, heldBack, stuck bool }

// heldBack reports whether st would be due but for legacyBacklog.
func heldBack(st State, now int64, debounce time.Duration) bool {
	return !st.SettledEmitted && SettlementReady(st) && legacyBacklog(cachedOf(st, 0), now, debounce)
}

// stuck reports whether st is unsettled, not ready and has had no event for heldAfter by now: the
// pass names what holds it.
func stuck(st State, now int64) bool {
	return !st.SettledEmitted && !SettlementReady(st) && now-st.LastEventAt >= heldAfter.Milliseconds()
}

func predicatesAt(st State, now int64, debounce time.Duration) predicates {
	row := cachedOf(st, 0)
	return predicates{due(row, now, debounce), claimFresh(row, now, debounce), heldBack(st, now, debounce), stuck(st, now)}
}

// The summary loop queues a record by schedule's verdict and reads it again only when the verdict
// changes, so schedule must agree with the predicates a pass acts on at every millisecond: it
// attempts exactly the due records with no fresh claim, holds exactly the heldBack ones, calls
// exactly the stuck ones stuck, calls a record idle or stuck only when no later millisecond makes
// it due or held or changes whether it is stuck, and wakes a waiting record at exactly the first
// millisecond at which the predicates change - a later wake would settle late, count a held record
// late, or name a held head late; an earlier one would find nothing changed. A record that is not
// ready waits until heldAfter past its last event and is then stuck, which the pass files idle.
func TestScheduleMatchesThePredicates(t *testing.T) {
	const last = int64(10_000_000)
	grace := handoverGrace.Milliseconds()
	ready := func(edits ...func(*State)) State {
		st := State{
			Owner: "example-org", Repo: "example-repo", Number: "42", SHA: "5c4ed0000000000000000000000000000000beef",
			Checks: map[string]Check{
				"build": {Name: "build", CheckRunID: 700, Status: "completed", Conclusion: "success", ObservedAt: "2026-09-25T10:00:00Z"},
			},
			Suites: map[string]Suite{
				"9001": {ID: "9001", AppID: "15368", Status: "completed", Conclusion: "success", ObservedAt: "2026-09-25T10:00:00Z"},
			},
			LastEventAt: last,
			Generation:  3,
			Schema:      recordSchema,
		}
		for _, edit := range edits {
			edit(&st)
		}
		return st
	}
	unstamped := func(st *State) { st.Schema = 0 }
	claimed := func(generation uint64, at int64) func(*State) {
		return func(st *State) { st.Claim = &SettlementClaim{Hash: "claimed", Generation: generation, ClaimedAt: at} }
	}
	const debounce = 20 * time.Millisecond
	d := last + debounce.Milliseconds()
	g := d + grace

	// Reasons are part of the observer contract, not arbitrary labels on a verdict. Pin each
	// one and its spelling independently so an attempted settlement cannot be reported idle.
	stopped := ready()
	stopped.VerifyStopped = stopped.Hash()
	retrying := stopped
	retrying.VerifyRetryAt = d + 200
	verifying := ready(claimed(3, d+10))
	verifying.Claim.Verify = true
	for _, tc := range []struct {
		name    string
		state   State
		now     int64
		reason  scheduleReason
		label   string
		verdict verdict
	}{
		{"settled", ready(func(st *State) { st.SettledEmitted = true }), d, reasonIdle, "idle", verdictIdle},
		{"given up", stopped, d, reasonIdle, "idle", verdictIdle},
		{"retry", retrying, d, reasonRetry, "retry", verdictWait},
		{"not ready", ready(func(st *State) { st.Checks["build"] = Check{Name: "build", Status: "in_progress"} }), d, reasonNotReady, "not-ready", verdictWait},
		{"debounce", ready(), last, reasonDebounce, "debounce", verdictWait},
		{"held", ready(unstamped), g + 1, reasonHeld, "held", verdictHeld},
		{"stuck", ready(func(st *State) { st.Checks["build"] = Check{Name: "build", Status: "in_progress"} }), last + heldAfter.Milliseconds(), reasonStuck, "stuck", verdictStuck},
		{"claim", ready(claimed(3, d+10)), d + 10, reasonClaim, "claim", verdictWait},
		{"verify", verifying, d + 10, reasonVerify, "verify", verdictWait},
		{"attempt", ready(), d, reasonAttempt, "attempt", verdictAttempt},
	} {
		t.Run("reason/"+tc.name, func(t *testing.T) {
			reason, _ := schedule(cachedOf(tc.state, 0), tc.now, debounce)
			if reason != tc.reason || reason.String() != tc.label {
				t.Fatalf("schedule reason = %d (%q), want %d (%q)", reason, reason.String(), tc.reason, tc.label)
			}
			if got := reason.verdict(); got != tc.verdict {
				t.Fatalf("reason %s acts as %s, want %s", reason, verdictNames[got], verdictNames[tc.verdict])
			}
		})
	}

	for _, tc := range []struct {
		name     string
		st       State
		debounce time.Duration
		want     []verdict // every verdict the windows meet
	}{
		{"settled", ready(func(st *State) { st.SettledEmitted = true; st.EmittedCount = 1 }), debounce, []verdict{verdictIdle}},
		{"not ready", ready(func(st *State) { st.Checks["build"] = Check{Name: "build", CheckRunID: 700, Status: "in_progress"} }), debounce, []verdict{verdictWait, verdictStuck}},
		{"not ready and unstamped", ready(unstamped, func(st *State) {
			st.Suites["9002"] = Suite{ID: "9002", AppID: contracts.GithubActionsAppID, Status: "queued"}
		}), debounce, []verdict{verdictWait, verdictStuck}},
		{"another App's empty suite beside the finished run", ready(func(st *State) {
			st.Suites["9003"] = Suite{ID: "9003", AppID: "5789269", Status: "queued"}
		}), debounce, []verdict{verdictWait, verdictAttempt}},
		{"overflowed", ready(func(st *State) { st.Overflowed = true }), debounce, []verdict{verdictWait, verdictStuck}},
		{"stamped and terminal", ready(), debounce, []verdict{verdictWait, verdictAttempt}},
		{"unstamped and terminal", ready(unstamped), debounce, []verdict{verdictWait, verdictAttempt, verdictHeld}},
		{"a fresh claim of the record's generation", ready(claimed(3, d+10)), debounce, []verdict{verdictWait, verdictAttempt}},
		{"a claim of an older generation", ready(claimed(2, d+10)), debounce, []verdict{verdictWait, verdictAttempt}},
		{"unstamped with a fresh claim that outlasts the grace", ready(unstamped, claimed(3, g-10)), debounce, []verdict{verdictWait, verdictHeld}},
		{"no debounce", ready(), 0, []verdict{verdictWait, verdictAttempt}},
		{"no debounce, unstamped and claimed", ready(unstamped, claimed(3, last+5)), 0, []verdict{verdictWait, verdictAttempt, verdictHeld}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wait := tc.debounce.Milliseconds()
			marks := []int64{last + wait, last + wait + grace, last + heldAfter.Milliseconds()}
			if claim := tc.st.Claim; claim != nil {
				marks = append(marks, claim.ClaimedAt, claim.ClaimedAt+2*wait+1)
			}
			// far is past every mark: an idle or stuck record must stay so there too.
			far := last + 10*grace
			row := cachedOf(tc.st, 0)
			seen := map[verdict]bool{}
			for _, mark := range marks {
				for now := mark - 50; now <= mark+50; now++ {
					reason, at := schedule(row, now, tc.debounce)
					v := reason.verdict()
					seen[v] = true
					p := predicatesAt(tc.st, now, tc.debounce)
					if attempt := p.due && !p.claimFresh; (v == verdictAttempt) != attempt {
						t.Fatalf("at %d: schedule = %s, but due && !claimFresh = %v", now, verdictNames[v], attempt)
					}
					if (v == verdictHeld) != p.heldBack {
						t.Fatalf("at %d: schedule = %s, but heldBack = %v", now, verdictNames[v], p.heldBack)
					}
					if (v == verdictStuck) != p.stuck {
						t.Fatalf("at %d: schedule = %s, but stuck = %v", now, verdictNames[v], p.stuck)
					}
					switch v {
					case verdictIdle, verdictStuck:
						for _, later := range append(append([]int64(nil), marks...), far) {
							for _, q := range []int64{later - 1, later, later + 1} {
								if q < now {
									continue
								}
								if p := predicatesAt(tc.st, q, tc.debounce); p.due || p.heldBack || p.stuck != (v == verdictStuck) {
									t.Fatalf("at %d: schedule = %s, but at %d the record is %+v", now, verdictNames[v], q, p)
								}
							}
						}
					case verdictWait:
						if at <= now {
							t.Fatalf("at %d: schedule waits until %d, not a later millisecond", now, at)
						}
						if before, beforeAt := schedule(row, at-1, tc.debounce); before.verdict() != verdictWait || beforeAt != at {
							t.Fatalf("at %d: schedule waits until %d, but at %d it is %s until %d", now, at, at-1, verdictNames[before.verdict()], beforeAt)
						}
						if after, afterAt := schedule(row, at, tc.debounce); after.verdict() == verdictWait && afterAt == at {
							t.Fatalf("at %d: schedule waits until %d, and at %d it still waits until %d", now, at, at, afterAt)
						}
						if before, after := predicatesAt(tc.st, at-1, tc.debounce), predicatesAt(tc.st, at, tc.debounce); before == after {
							t.Fatalf("at %d: schedule waits until %d, but nothing changes there: %+v at %d and at %d", now, at, before, at-1, at)
						}
					}
				}
			}
			for _, v := range tc.want {
				if !seen[v] {
					t.Errorf("the windows never met verdict %s", verdictNames[v])
				}
			}
			if len(seen) != len(tc.want) {
				t.Errorf("the windows met %d verdicts, want %d", len(seen), len(tc.want))
			}
		})
	}
}

// SummaryPasses counts the passes one summary loop ended: it is that loop's store's
// SummaryObserver (WithSummaryObserver), so a row that moved the loop's clock waits for the pass
// the move fired to end (RunSummaryLoopTo). It is exported, as RunSummaryLoopTo is, for the rows of
// package cistore_test.
type SummaryPasses struct {
	mu    sync.Mutex
	ended int
}

func (p *SummaryPasses) SummaryScheduled(string, uint64, string) {}

func (p *SummaryPasses) SummaryPassEnded() {
	p.mu.Lock()
	p.ended++
	p.mu.Unlock()
}

// Count is how many passes the loop has ended.
func (p *SummaryPasses) Count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.ended
}

// RunSummaryLoopTo runs the one summary loop on fake through each pass it arms up to until: it
// moves fake to the instant the loop's timer is armed for, earliest first, while that is no later
// than until, and returns once the loop's timer is armed past until or not at all. passes is the
// counter of that one loop, its store's SummaryObserver. It counts every pass the loop ran when
// this is called if the loop has run none yet, or if every move of fake since the loop started was
// made here: a call returns only once the pass its last move fired has ended. A pass that a move
// made elsewhere fired arms the loop's next instant before the loop reports it ended
// (StartSummaryLoop), so a row that saw that arm can call this before passes counts that pass, and
// the first move here would take its end for the end of the pass the move fired. Nothing but the
// loop's timer is armed on fake up to until meanwhile: the expiry sweep the loop starts
// (keepExpiry) arms its next read an expirySweep on, which no caller's until reaches.
//
// It moves fake only while the loop is parked, its timer armed, and only to that timer's instant,
// which fires the timer. The loop arms each timer at its grid instant in one hold of the fake's
// lock (clock.Timer's ResetAt, StartSummaryLoop), so a move that overtakes the instant a loop arms
// on a wake fires that arm at once, and that is the move's one pass: the arm drains what the move
// sent at the instant the timer stood at before it, and the pass stands at the instant the move
// reached, so the instant it arms next is after that one. It never moves fake while the loop has
// no timer armed, as a loop arming on a wake after a pass that armed nothing has not: a move then
// that overtook the instant the wake arms would run a pass no move waited for. So each move runs
// one pass, which has ended once passes counts more than it did before the move, and once this
// returns no pass runs, and none does until the fake moves again: a loop with nothing armed up to
// until runs none until a change wakes it, and arms on that wake an instant the fake has not
// reached.
func RunSummaryLoopTo(t testing.TB, fake *clocktest.Fake, passes *SummaryPasses, until time.Time) {
	t.Helper()
	for {
		before := passes.Count()
		var at time.Time
		fake.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			if len(armed) == 0 || armed[0].After(until) {
				return now, false
			}
			at = armed[0]
			return at, true
		})
		if at.IsZero() {
			return
		}
		testwait.Until(t, "the summary pass the move to "+at.Format(time.RFC3339Nano)+" fired to end", func() (int, bool) {
			got := passes.Count() - before
			return got, got >= 1
		})
	}
}

// RunSummaryLoopAt runs the loop on fake through each pass it arms up to at (RunSummaryLoopTo) and
// fails t unless the fake then stands at at: the loop armed at, and its pass there, which what
// names, has run and ended. passes is the counter of that one loop, as RunSummaryLoopTo's is. A
// loop that never arms at, as one that never wakes for the deadline at is, leaves the fake short of
// it, and the failure names what, at and where the fake stands.
func RunSummaryLoopAt(t testing.TB, fake *clocktest.Fake, passes *SummaryPasses, at time.Time, what string) {
	t.Helper()
	RunSummaryLoopTo(t, fake, passes, at)
	if now := fake.Now(); !now.Equal(at) {
		t.Fatalf("%s, at %s, never ran: the loop armed nothing there, and the fake stands at %s", what, at.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano))
	}
}

// gridInstant is the first instant start + k*tick of a summary loop's grid at or after the
// millisecond at, read apart from the loop's own arithmetic (gridIndexAtOrAfter).
func gridInstant(start time.Time, tick time.Duration, at int64) time.Time {
	k := (time.UnixMilli(at).Sub(start) + tick - 1) / tick
	return start.Add(k * tick)
}

// gaugeReads is the value met serves on /metrics for the gauge name.
func gaugeReads(t *testing.T, met *metrics.Registry, name string) int64 {
	t.Helper()
	recorder := httptest.NewRecorder()
	met.Handler().ServeHTTP(recorder, httptest.NewRequest("GET", "/metrics", nil))
	for _, line := range strings.Split(recorder.Body.String(), "\n") {
		if value, ok := strings.CutPrefix(line, name+" "); ok {
			n, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatalf("gauge line %q: %v", line, err)
			}
			return n
		}
	}
	t.Fatalf("/metrics serves no gauge %s:\n%s", name, recorder.Body.String())
	return 0
}

const (
	// loopDebounce and loopTick are the summary loop's debounce and tick as cmd/listener runs it:
	// ENVOY_CI_DEBOUNCE's default and the loop's one-second tick.
	loopDebounce = 5 * time.Second
	loopTick     = time.Second
)

// loopStart is where the fake of a row that runs the loop at loopDebounce and loopTick stands as
// the row starts the loop, so the loop's grid starts there.
var loopStart = time.Date(2026, 9, 7, 3, 0, 0, 0, time.UTC)

// A record that falls due while nothing else changes settles on the first tick at or after its
// debounce runs out: the loop wakes for the deadline itself, not for a write. The record is
// written, and stamped where the fake stands, before the loop starts, so no write wakes the loop.
// The loop runs at cmd/listener's debounce and tick on a fake clock the test moves through each
// pass the loop arms (RunSummaryLoopTo): up to just before that tick, by which nothing is
// published; up to that tick, where the fake must stand and the record is published once; up to
// the next tick, the loop's look at the record after its attempt, where the fake must stand too;
// and on to three ticks past the attempt, by which the record is still published once and is
// marked settled.
func TestARecordFallingDueSettlesWithNoOtherChange(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := clocktest.New(loopStart)
	passes := &SummaryPasses{}
	store := openStore(t, conn, WithClock(fake), WithSummaryObserver(passes))
	pub := &recPub{}
	const (
		owner  = "example-org"
		repo   = "example-repo"
		number = "42"
		sha    = "abcdef1234567890abcdef1234567890abcdef12"
	)
	if err := recordCheck(store, owner, repo, number, sha, "build", "820", "https://example.test/820", "completed", "success", "2026-09-07T03:00:00Z"); err != nil {
		t.Fatalf("record the terminal check: %v", err)
	}
	waitCacheChecks(t, store, owner, repo, number, sha, 1)
	due := getState(t, store, owner, repo, number, sha).LastEventAt + loopDebounce.Milliseconds()
	dueAt := gridInstant(loopStart, loopTick, due)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	StartSummaryLoop(ctx, store, pub, loopDebounce, loopTick, metrics.New().NewGauge("held", ""), logging.New("test"))

	// The loop's grid runs from loopStart. Its first pass finds the record inside its debounce,
	// and the loop arms the first instant at or after the debounce's end with no write to wake it.
	// Until the fake first moves, the loop's timer stands at the grid's first instant: a wake the
	// loop takes then arms no earlier one.
	fake.AwaitArmedAt(t, "the loop's first pass", loopStart.Add(loopTick))
	RunSummaryLoopTo(t, fake, passes, dueAt.Add(-time.Nanosecond))
	if got := pub.count(); got != 0 {
		t.Fatalf("the record published %d settlements before its debounce ran out at %d, want none", got, due)
	}
	RunSummaryLoopAt(t, fake, passes, dueAt, "the loop's pass at the first instant past the record's debounce")
	if got := pub.count(); got != 1 {
		t.Fatalf("the record falling due published %d settlements on the first tick at or after its debounce ran out at %d, want 1", got, due)
	}
	// The pass there attempts the record, and the loop arms the next instant to look at it again,
	// once the cache holds the record the settlement marked; and so on, three ticks past the
	// attempt.
	cachedAsStored(t, store, head{owner, repo, number, sha})
	RunSummaryLoopAt(t, fake, passes, dueAt.Add(loopTick), "the loop's look at the record after its attempt")
	RunSummaryLoopTo(t, fake, passes, dueAt.Add(3*loopTick))
	if got := pub.count(); got != 1 {
		t.Fatalf("the record published %d settlements, want 1", got)
	}
	if !getState(t, store, owner, repo, number, sha).SettledEmitted {
		t.Fatal("the record was not marked settled")
	}
}

// A summary loop started again on one store once the loop before it is done takes the store over.
// A loop cancelled while its pass is still publishing detaches only once that pass returns,
// and the channel StartSummaryLoop returns closes after it has: a loop started then attaches
// without the second-attach panic, and settles a record written after it started.
func TestASummaryLoopStartedAfterThePreviousOneIsDoneTakesOverTheStore(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	store := openStore(t, conn)
	const (
		debounce = 100 * time.Millisecond
		tick     = 50 * time.Millisecond
		owner    = "example-org"
		repo     = "example-repo"
		sha      = "abcdef1234567890abcdef1234567890abcdef12"
	)
	inPass, release := make(chan struct{}), make(chan struct{})
	first := &recPub{beforePublish: func() {
		select {
		case inPass <- struct{}{}:
		default:
		}
		<-release
	}}
	ctx, cancel := context.WithCancel(context.Background())
	done := StartSummaryLoop(ctx, store, first, debounce, tick, metrics.New().NewGauge("held", ""), logging.New("test"))
	if err := recordCheck(store, owner, repo, "41", sha, "build", "810", "https://example.test/810", "completed", "success", "2026-09-07T03:00:00Z"); err != nil {
		t.Fatalf("record the first check: %v", err)
	}
	select {
	case <-inPass:
	case <-time.After(10 * time.Second):
		t.Fatal("the first loop never began publishing")
	}
	cancel()
	select {
	case <-done:
		t.Fatal("the first loop reported itself done while its pass was still publishing")
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the first loop never reported itself done after its pass returned")
	}

	second := &recPub{}
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	StartSummaryLoop(ctx2, store, second, debounce, tick, metrics.New().NewGauge("held", ""), logging.New("test"))
	if err := recordCheck(store, owner, repo, "42", sha, "build", "820", "https://example.test/820", "completed", "success", "2026-09-07T03:00:00Z"); err != nil {
		t.Fatalf("record the second check: %v", err)
	}
	waitCacheChecks(t, store, owner, repo, "42", sha, 1)
	testwait.Until(t, "the second loop's settlement", func() (int, bool) {
		published := second.count()
		return published, published >= 1
	})
}

// A pass that runs past the instant its timer was set for stands at the last instant the clock has
// reached, as one does whose timer fired while the loop was away, or whose arm on a wake came after
// the clock had passed the instant it read: a record it attempts is looked at again at the next
// instant after that one, as after any attempt, and not at once at the instant it ran at. The loop
// runs at cmd/listener's debounce and tick on a fake clock, over a record written before it starts.
// Once the loop has taken the wake attaching it sent, the fake moves in one step from the grid's
// start to the record's debounce, past the first pass's instant: the first pass runs there, once,
// publishes the record and arms the next instant, where the loop looks at the record again. The
// expiry sweep the loop starts (keepExpiry) runs on the same clock: once its first read has
// answered, its next read is armed an expirySweep after the grid's start, beside the loop's timer.
func TestAPassPastItsInstantLooksAgainAtTheNextOne(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := clocktest.New(loopStart)
	passes := &SummaryPasses{}
	store := openStore(t, conn, WithClock(fake), WithSummaryObserver(passes))
	pub := &recPub{}
	const (
		owner  = "example-org"
		repo   = "example-repo"
		number = "42"
		sha    = "abcdef1234567890abcdef1234567890abcdef12"
	)
	if err := recordCheck(store, owner, repo, number, sha, "build", "823", "https://example.test/823", "completed", "success", "2026-09-07T03:00:00Z"); err != nil {
		t.Fatalf("record the terminal check: %v", err)
	}
	waitCacheChecks(t, store, owner, repo, number, sha, 1)
	dueAt := gridInstant(loopStart, loopTick, getState(t, store, owner, repo, number, sha).LastEventAt+loopDebounce.Milliseconds())

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	StartSummaryLoop(ctx, store, pub, loopDebounce, loopTick, metrics.New().NewGauge("held", ""), logging.New("test"))
	fake.AwaitArmedAt(t, "the loop's first pass", loopStart.Add(loopTick))
	sweep := loopStart.Add(expirySweep)
	fake.AwaitArmedAt(t, "the expiry sweep's next read of the MaxAge", sweep)
	// With the fake where the loop started, the wake attaching it sent arms no earlier instant.
	testwait.Until(t, "the loop to take the wake attaching it sent", func() (int, bool) {
		waiting := len(store.changedWake)
		return waiting, waiting == 0
	})
	fake.Set(dueAt)
	testwait.Until(t, "the pass the move to the record's debounce fired to end", func() (int, bool) {
		got := passes.Count()
		return got, got >= 1
	})
	next := dueAt.Add(loopTick)
	if armed, ended := fake.Armed(), passes.Count(); ended != 1 || len(armed) != 2 || !armed[0].Equal(next) || !armed[1].Equal(sweep) {
		t.Fatalf("after the pass past its instant %d passes ended and timers are armed at %v; want one pass, the loop's timer at the next instant, %s, and the expiry sweep's at %s",
			ended, armed, next.Format(time.RFC3339Nano), sweep.Format(time.RFC3339Nano))
	}
	if got := pub.count(); got != 1 {
		t.Fatalf("the pass at the record's debounce published %d settlements, want 1", got)
	}
	cachedAsStored(t, store, head{owner, repo, number, sha})
	RunSummaryLoopAt(t, fake, passes, next, "the loop's look at the record after its attempt")
	if got := pub.count(); got != 1 {
		t.Fatalf("the record published %d settlements, want 1", got)
	}
}

// A claim a replica took and never released - the replica died - is reclaimed once it goes stale,
// and the record settles once, with nothing else written to wake the loop. The loop runs at
// cmd/listener's debounce and tick on a fake clock the test moves through each pass the loop arms
// (RunSummaryLoopTo), and the claim is stamped where the fake stands as the loop starts: up to just
// before the first tick past the claim's staleness, by which nothing is published; up to that
// tick, where the reclaim runs; up to the next, where the record is published once; up to the
// next again, the loop's look at the record after its attempt; and on to three ticks past the
// attempt, by which the record is still published once and settled with no claim. The fake must
// stand at each of those three ticks.
func TestAStaleClaimIsReclaimedWithNoOtherChange(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := clocktest.New(loopStart)
	passes := &SummaryPasses{}
	store := openStore(t, conn, WithClock(fake), WithSummaryObserver(passes))
	pub := &recPub{}
	const (
		owner  = "example-org"
		repo   = "example-repo"
		number = "42"
		sha    = "abcdef1234567890abcdef1234567890abcdef12"
	)
	h := head{owner, repo, number, sha}
	if err := recordCheck(store, owner, repo, number, sha, "build", "821", "https://example.test/821", "completed", "success", "2026-09-07T03:00:00Z"); err != nil {
		t.Fatalf("record the terminal check: %v", err)
	}
	waitCacheChecks(t, store, owner, repo, number, sha, 1)
	setLastEventAt(t, store, owner, repo, number, sha, 0)
	state := getState(t, store, owner, repo, number, sha)
	claimedAt := fake.Now().UnixMilli()
	setClaim(t, store, owner, repo, number, sha, &SettlementClaim{Hash: state.Hash(), Generation: state.Generation, ClaimedAt: claimedAt})
	stale := claimedAt + (2 * loopDebounce).Milliseconds() + 1
	// The loop's first pass reads the claim, so the cache holds it before the loop starts.
	cachedAsStored(t, store, h)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	StartSummaryLoop(ctx, store, pub, loopDebounce, loopTick, metrics.New().NewGauge("held", ""), logging.New("test"))

	// The loop's grid runs from loopStart. Its first pass finds the claim fresh, and the loop arms
	// the first instant at or after the claim goes stale with no write to wake it. Until the fake
	// first moves, the loop's timer stands at the grid's first instant: a wake the loop takes then
	// arms no earlier one.
	fake.AwaitArmedAt(t, "the loop's first pass", loopStart.Add(loopTick))
	reclaimAt := gridInstant(loopStart, loopTick, stale)
	RunSummaryLoopTo(t, fake, passes, reclaimAt.Add(-time.Nanosecond))
	if got := pub.count(); got != 0 {
		t.Fatalf("the record published %d settlements while its claim was fresh until %d, want none", got, stale)
	}
	// The reclaim and the claim that follows it take two passes: the reclaim moves the record's
	// generation, so the claim the same pass then asks for is refused, and the loop arms the next
	// instant to look at the record again, where it reads the reclaimed record once the cache
	// holds it.
	RunSummaryLoopAt(t, fake, passes, reclaimAt, "the loop's pass at the first instant past the claim's staleness")
	settleAt := reclaimAt.Add(loopTick)
	cachedAsStored(t, store, h)
	RunSummaryLoopAt(t, fake, passes, settleAt, "the loop's look at the record after the reclaim")
	if got := pub.count(); got != 1 {
		t.Fatalf("the record behind a dead replica's claim published %d settlements by the second tick at or after its claim went stale at %d, want 1", got, stale)
	}
	// The loop looks at the record again at the next instant, once the cache holds the record the
	// settlement marked; and so on, three ticks past the attempt.
	cachedAsStored(t, store, h)
	RunSummaryLoopAt(t, fake, passes, settleAt.Add(loopTick), "the loop's look at the record after its attempt")
	RunSummaryLoopTo(t, fake, passes, settleAt.Add(3*loopTick))
	if got := pub.count(); got != 1 {
		t.Fatalf("the record published %d settlements, want 1", got)
	}
	if settled := getState(t, store, owner, repo, number, sha); !settled.SettledEmitted || settled.Claim != nil {
		t.Fatalf("final state = %+v, want settled with no claim", settled)
	}
}

// An unsettled record a head-gated listener left inside the handover grace, which a fresh claim
// keeps from settling, is counted as held once the grace ends, with nothing written to wake the
// loop. The loop runs at cmd/listener's debounce and tick on a fake clock the test moves through
// each pass the loop arms (RunSummaryLoopTo): up to just before the first tick past the grace, by
// which the gauge reads 0 held, and up to that tick, where the fake must stand and the gauge reads
// 1 held, with nothing published. Every pass sets the held gauge, so the value the test writes
// there first survives only until the first pass.
func TestARecordPastTheGraceIsCountedWithNoOtherChange(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := clocktest.New(loopStart)
	passes := &SummaryPasses{}
	store := openStore(t, conn, WithClock(fake), WithSummaryObserver(passes))
	pub := &recPub{}
	const (
		gauge  = "envoy_ci_legacy_records_held"
		noPass = -1
	)
	now := loopStart.UnixMilli()
	// The grace ends 3.5 s from now, between two instants of the loop's grid; the claim stays
	// fresh for 10 s.
	graceEnds := now + 3500
	putHeadGatedRecord(t, store, legacyHead, graceEnds-(loopDebounce+handoverGrace).Milliseconds(), func(st *State) {
		st.Claim = &SettlementClaim{Hash: "claimed", Generation: st.Generation, ClaimedAt: now}
	})
	met := metrics.New()
	held := met.NewGauge(gauge, "held")
	held.Set(noPass)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	StartSummaryLoop(ctx, store, pub, loopDebounce, loopTick, held, logging.New("test"))

	// The loop's grid runs from loopStart. Its first pass holds nothing back, since the grace has
	// not ended, and the loop arms the first instant at or after the grace's end with no write to
	// wake it. Until the fake first moves, the loop's timer stands at the grid's first instant: a
	// wake the loop takes then arms no earlier one.
	fake.AwaitArmedAt(t, "the loop's first pass", loopStart.Add(loopTick))
	graceAt := gridInstant(loopStart, loopTick, graceEnds)
	RunSummaryLoopTo(t, fake, passes, graceAt.Add(-time.Nanosecond))
	if got := gaugeReads(t, met, gauge); got != 0 {
		t.Fatalf("the gauge reads %d after the loop's pass before the grace ended at %d, want 0 held", got, graceEnds)
	}
	RunSummaryLoopAt(t, fake, passes, graceAt, "the loop's pass at the first instant past the grace")
	if got := gaugeReads(t, met, gauge); got != 1 {
		t.Fatalf("the gauge reads %d after the loop's pass at the first tick after the grace ended at %d, want 1 held", got, graceEnds)
	}
	if got := pub.count(); got != 0 {
		t.Fatalf("the claimed record published %d settlements, want none", got)
	}
}

// With nothing changed and nothing falling due, the loop runs no pass: not on its ticks, and not
// when a Rewatch replays every record at the revision the cache holds. A change wakes it again.
// Every pass sets the held gauge, so a value the test writes there survives only while no pass
// runs. The loop runs on a fake clock the test moves a tick at a time, first once the loop has
// taken the wake attaching it sent, and a pass runs only once a move reaches an instant the loop
// armed, or overtakes one it was arming on a wake, whose arm then fires at once (clock.Timer's
// ResetAt): after each move the gauge is read once the loop is parked, its timer armed, and after a
// move that reached an instant the loop armed, once that pass has set it. The expiry sweep the loop
// starts (keepExpiry) runs on the same clock, and its next read, an expirySweep on, is armed beside
// the loop's timer throughout, so the loop is parked once two timers are armed.
func TestTheSummaryLoopSleepsWhileNothingChanges(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	now := time.Date(2026, 9, 25, 12, 0, 0, 0, time.UTC)
	fake := clocktest.New(now)
	store := openStore(t, conn, WithClock(fake))
	const (
		debounce = time.Hour
		tick     = 10 * time.Millisecond
		gauge    = "envoy_ci_legacy_records_held"
		noPass   = -1
	)
	settled := func(st *State) { st.SettledEmitted = true; st.EmittedCount = 1 }
	putHeadGatedRecord(t, store, head{"example-org", "example-repo", "60", "5e7713000000000000000000000000000000beef"}, now.Add(-time.Minute).UnixMilli(), settled)
	putHeadGatedRecord(t, store, head{"example-org", "example-repo", "61", "5e7714000000000000000000000000000000beef"}, now.Add(-2*time.Minute).UnixMilli(), settled)
	waiting := head{"example-org", "example-repo", "62", "3a171e000000000000000000000000000000beef"}
	putHeadGatedRecord(t, store, waiting, now.UnixMilli(), nil)
	putHeadGatedRecord(t, store, head{"example-org", "example-repo", "63", "3a171f000000000000000000000000000000beef"}, now.UnixMilli(), nil)

	met := metrics.New()
	held := met.NewGauge(gauge, "held")
	held.Set(noPass)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	StartSummaryLoop(ctx, store, &recPub{}, debounce, tick, held, logging.New("test"))
	waitGauge := func(want int64, what string) {
		t.Helper()
		testwait.Until(t, fmt.Sprintf("%s: the gauge to read %d", what, want), func() (int64, bool) {
			got := gaugeReads(t, met, gauge)
			return got, got == want
		})
	}
	// The loop's grid runs from where the fake stands; its first pass is at the grid's first instant.
	fake.AwaitArmedAt(t, "the loop's first pass", now.Add(tick))
	fake.AwaitArmedAt(t, "the expiry sweep's next read of the MaxAge", now.Add(expirySweep))
	// Attaching the loop sent it a wake. A loop that took it only after its first pass, as one does
	// when its goroutine is held between arming its timer and its first select while the fake
	// moves, arms the next instant on it: a pass with nothing changed, which quiet would find. Once
	// the loop has taken it, with the fake where the loop started, it arms nothing on it.
	testwait.Until(t, "the loop to take the wake attaching it sent", func() (int, bool) {
		waiting := len(store.changedWake)
		return waiting, waiting == 0
	})
	fake.Set(now.Add(tick))
	waitGauge(0, "the first pass")

	held.Set(noPass)
	// The first pass ends by arming the loop's timer for the waiting records' debounce.
	fake.AwaitArmed(t, "the loop's next pass, after its first, beside the expiry sweep's", 2)
	// quiet moves the fake 50 ticks, one at a time, each while the loop is parked, its timer armed,
	// and reads the gauge after each; then it reads the change feed, where a change the loop had
	// not armed for by the last move still waits, and the gauge once more, once the loop is parked.
	// A loop that a change wakes as a move overtakes the instant it reads for its arm arms that
	// instant behind the fake, which fires the arm at once (clock.Timer's ResetAt), and runs a pass
	// no move reached (RunSummaryLoopTo), with its old timer armed until that arm: a pass that has
	// not taken the change by the read of the change feed is found there, and one that has, has set
	// the gauge by the time its loop is parked again.
	quiet := func(what string) {
		t.Helper()
		for range 50 {
			target := fake.Now().Add(tick)
			armed, _ := fake.SetWhen(func(time.Time, []time.Time) (time.Time, bool) { return target, true })
			if len(armed) > 0 && !armed[0].After(target) {
				// The move reached the instant the loop armed, so a pass runs: the read below is
				// made once it has set the gauge.
				testwait.Until(t, fmt.Sprintf("the pass the move to %v fired to set the gauge", target.Sub(now)), func() (int64, bool) {
					got := gaugeReads(t, met, gauge)
					return got, got != noPass
				})
			}
			// A pass no move reached leaves the loop's timer unarmed until it ends: the read below
			// is made once the loop is parked, its timer armed.
			fake.AwaitArmed(t, fmt.Sprintf("the loop parked, its timer armed, after the move to %v", target.Sub(now)), 2)
			if got := gaugeReads(t, met, gauge); got != noPass {
				t.Fatalf("a pass ran (gauge %d) %s", got, what)
			}
		}
		store.mu.RLock()
		changed := len(store.changed)
		store.mu.RUnlock()
		if changed != 0 {
			t.Fatalf("the change feed holds %d records %s, each of which wakes a pass", changed, what)
		}
		fake.AwaitArmed(t, "the loop parked, its timer armed, after the change feed was read", 2)
		if got := gaugeReads(t, met, gauge); got != noPass {
			t.Fatalf("a pass ran (gauge %d) %s", got, what)
		}
	}
	quiet("during 50 ticks with nothing changed")

	if err := store.Rewatch(context.Background(), conn); err != nil {
		t.Fatalf("rewatch: %v", err)
	}
	// The new watcher delivers every record before a key written after it started; a retired head
	// record is never cached, so it changes nothing for the loop. Once its revision is applied, the
	// replay has been.
	marker := head{"example-org", "example-repo", "64", "ead000000000000000000000000000000000beef"}.key()
	revision, err := store.watcher.KV().WatchHandle().Put(testnats.Context(t), marker, []byte(`{"kind":"`+retiredHeadKind+`"}`))
	if err != nil {
		t.Fatalf("store the marker: %v", err)
	}
	testwait.Until(t, fmt.Sprintf("the rewatched cache to apply the marker at revision %d", revision), func() (uint64, bool) {
		store.mu.RLock()
		fence := store.cache.FenceFor(store.watcher.Epoch(), marker)
		store.mu.RUnlock()
		return fence, fence == revision
	})
	quiet("after a Rewatch replayed the records unchanged")

	setLastEventAt(t, store, waiting.owner, waiting.repo, waiting.number, waiting.sha, fake.Now().UnixMilli())
	// The change wakes the loop for the next instant of its grid; the fake stands on one.
	next := fake.Now().Add(tick)
	fake.AwaitArmedAt(t, "the loop's pass after one record changed", next)
	fake.Set(next)
	waitGauge(0, "the pass after one record changed")
}

// A settlement whose publication fails is retried at the next tick, not at once: each attempt
// writes the record (its claim, then its release), and a loop that ran a pass for each such change
// would retry as fast as the store writes. The loop runs on a fake clock the test moves a tick at a
// time, each once the loop has armed it.
func TestAFailingPublisherIsRetriedOncePerTick(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := standingFake()
	start := fake.Now()
	store := openStore(t, conn, WithClock(fake))
	// NATS fails every publication while it is unreachable.
	pub := &failingPub{err: errors.New("nats unavailable")}
	const (
		tick = 50 * time.Millisecond
		// ticks is how many ticks of the loop's grid the fake is moved through.
		ticks  = 5
		owner  = "example-org"
		repo   = "example-repo"
		number = "42"
		sha    = "abcdef1234567890abcdef1234567890abcdef12"
	)
	if err := recordCheck(store, owner, repo, number, sha, "build", "822", "https://example.test/822", "completed", "success", "2026-09-07T03:00:00Z"); err != nil {
		t.Fatalf("record the terminal check: %v", err)
	}
	waitCacheChecks(t, store, owner, repo, number, sha, 1)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	StartSummaryLoop(ctx, store, pub, 0, tick, metrics.New().NewGauge("held", ""), logging.New("test"))
	// The loop's grid runs from start, where the fake stands. The loop arms each instant once the
	// pass before it has ended, and the instant after the last move once the pass that move fired
	// has.
	for k := 1; k <= ticks+1; k++ {
		at := start.Add(time.Duration(k) * tick)
		fake.AwaitArmedAt(t, fmt.Sprintf("the loop's grid instant %d", k), at)
		if k <= ticks {
			fake.Set(at)
		}
	}
	attempts, elapsed := pub.count(), fake.Now().Sub(start)
	cancel()

	// Passes run only at the ticks after the loop started, one attempt each at most: the fake
	// reached ticks of them.
	if attempts > ticks {
		t.Fatalf("%d publication attempts in %v, want at most %d, one a tick", attempts, elapsed, ticks)
	}
	if attempts < 2 {
		t.Fatalf("%d publication attempts in %v, want the failed settlement retried", attempts, elapsed)
	}
}

// A CI bucket deleted and created again holds none of the old bucket's records, and the store
// empties its cache for it, so the loop forgets what it knew of the old records too. The pass after
// the recreate counts as held only the new bucket's record, not the two the old bucket's pass held
// back, and keeps no queued deadline for the old bucket's waiting record: its queue is empty.
func TestARecreatedBucketForgetsTheOldBucketsRecords(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	store := openStore(t, conn)
	pub := &recPub{}
	logger := logging.New("test")
	// Long enough that the waiting record is not due at the moment both passes run at.
	const debounce = time.Hour
	z := testSummarizer(store, debounce)
	stamped := func(st *State) { st.Schema = recordSchema }
	// now is the one moment the records are stamped from and both passes run at, so no reading of
	// a clock between them moves what a pass finds.
	now := time.Now().UnixMilli()
	past := now - (debounce + handoverGrace + time.Minute).Milliseconds()
	putHeadGatedRecord(t, store, head{"example-org", "example-repo", "70", "01d070000000000000000000000000000000beef"}, past, nil)
	putHeadGatedRecord(t, store, head{"example-org", "example-repo", "71", "01d071000000000000000000000000000000beef"}, past, nil)
	queuedAt := now
	putHeadGatedRecord(t, store, head{"example-org", "example-repo", "72", "9e0e72000000000000000000000000000000beef"}, queuedAt, stamped)

	held, next, queued := z.pass(t.Context(), pub, logger, now)
	if held != 2 {
		t.Fatalf("the pass over the old bucket held back %d records, want 2", held)
	}
	if due := queuedAt + debounce.Milliseconds(); !queued || next != due {
		t.Fatalf("the pass over the old bucket left next %d queued %v, want the waiting record queued at %d", next, queued, due)
	}
	if got := pub.count(); got != 0 {
		t.Fatalf("the pass over the old bucket published %d settlements, want none", got)
	}

	// The bucket is deleted through the jetstream package, whose call takes the test's deadline as
	// its context. testnats.RecreateKeyValue takes nats.go's older context, whose CreateKeyValue
	// takes none, so that context waits as long as testnats.MaxWait says rather than nats.go's
	// five seconds.
	if err := store.watcher.KV().Streams().DeleteKeyValue(testnats.Context(t), bus.CIStateBucket); err != nil {
		t.Fatalf("delete the bucket: %v", err)
	}
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	// The config openStore opens the bucket with.
	testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: bus.CIStateBucket, Replicas: 1, Storage: natsgo.FileStorage, TTL: time.Hour})
	if err := store.Rewatch(context.Background(), conn); err != nil {
		t.Fatalf("rewatch: %v", err)
	}
	fresh := head{"example-org", "example-repo", "73", "f2e573000000000000000000000000000000beef"}
	putHeadGatedRecord(t, store, fresh, past, nil)
	if cached := store.List(); len(cached) != 1 {
		t.Fatalf("the cache after the recreate holds %d records, want only the new bucket's %s", len(cached), fresh.key())
	}

	held, next, queued = z.pass(t.Context(), pub, logger, now)
	if held != 1 {
		t.Fatalf("the pass over the recreated bucket held back %d records, want 1, the new bucket's", held)
	}
	if queued {
		t.Fatalf("the pass over the recreated bucket left a deadline queued at %d, want an empty queue", next)
	}
	if got := pub.count(); got != 0 {
		t.Fatalf("the pass over the recreated bucket published %d settlements, want none", got)
	}
}
