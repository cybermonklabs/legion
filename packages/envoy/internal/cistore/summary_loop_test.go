package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

var verdictNames = map[verdict]string{verdictIdle: "idle", verdictWait: "wait", verdictHeld: "held", verdictStuck: "stuck", verdictAttempt: "attempt"}

type predicates struct{ due, claimFresh, heldBack, stuck bool }

func heldBack(st State, now int64, debounce time.Duration) bool {
	return !st.SettledEmitted && SettlementReady(st) && legacyBacklog(cachedOf(st, 0, ""), now, debounce)
}

func stuck(st State, now int64) bool {
	return !st.SettledEmitted && !SettlementReady(st) && now-st.LastEventAt >= heldAfter.Milliseconds()
}

func predicatesAt(st State, now int64, debounce time.Duration) predicates {
	row := cachedOf(st, 0, "")
	return predicates{due(row, now, debounce), claimFresh(row, now, debounce), heldBack(st, now, debounce), stuck(st, now)}
}

// If this test fails because it is brittle, delete it.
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
				"9001": {ID: "9001", AppID: "15368", Status: "completed", Conclusion: "success", ObservedAt: "2026-09-25T10:00:00Z", LatestRuns: countedNoRuns},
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
			reason, _ := schedule(cachedOf(tc.state, 0, ""), tc.now, debounce)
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
		want     []verdict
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
			far := last + 10*grace
			row := cachedOf(tc.st, 0, "")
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

func (p *SummaryPasses) Count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.ended
}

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

func RunSummaryLoopAt(t testing.TB, fake *clocktest.Fake, passes *SummaryPasses, at time.Time, what string) {
	t.Helper()
	RunSummaryLoopTo(t, fake, passes, at)
	if now := fake.Now(); !now.Equal(at) {
		t.Fatalf("%s, at %s, never ran: the loop armed nothing there, and the fake stands at %s", what, at.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano))
	}
}

func gridInstant(start time.Time, tick time.Duration, at int64) time.Time {
	k := (time.UnixMilli(at).Sub(start) + tick - 1) / tick
	return start.Add(k * tick)
}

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
	loopDebounce = 5 * time.Second
	loopTick     = time.Second
)

var loopStart = time.Date(2026, 9, 7, 3, 0, 0, 0, time.UTC)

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

	fake.AwaitArmedAt(t, "the loop's first pass", loopStart.Add(loopTick))
	RunSummaryLoopTo(t, fake, passes, dueAt.Add(-time.Nanosecond))
	if got := pub.count(); got != 0 {
		t.Fatalf("the record published %d settlements before its debounce ran out at %d, want none", got, due)
	}
	RunSummaryLoopAt(t, fake, passes, dueAt, "the loop's pass at the first instant past the record's debounce")
	if got := pub.count(); got != 1 {
		t.Fatalf("the record falling due published %d settlements on the first tick at or after its debounce ran out at %d, want 1", got, due)
	}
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

// If this test fails because it is brittle, delete it.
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
	testwait.Receive(t, "the first loop to begin publishing", inPass)
	cancel()
	// A loop that let go of the store before its pass returned could close done late, past any
	// span, so the row reads the state that says it, the store's change feed, once the span has
	// given such a loop the time to let go.
	testwait.Quiet(t, "the channel the first loop closes once it is done", done, 200*time.Millisecond,
		"a loop that lets go of the store before its pass returns does so on no step the row can wait for, and synctest.Wait does not reach a loop on a real NATS connection")
	store.mu.RLock()
	attached := store.feedAttached
	store.mu.RUnlock()
	if !attached {
		t.Fatal("the first loop let go of the store's change feed while its pass was still publishing")
	}
	close(release)
	testwait.Receive(t, "the first loop to report itself done after its pass returned", done)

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

// If this test fails because it is brittle, delete it.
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
	if armed, ended := fake.Armed(), passes.Count(); ended != 1 || len(armed) != 1 || !armed[0].Equal(next) {
		t.Fatalf("after the pass past its instant %d passes ended and timers are armed at %v; want one pass, and the loop's timer at the next instant, %s",
			ended, armed, next.Format(time.RFC3339Nano))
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
	cachedAsStored(t, store, h)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	StartSummaryLoop(ctx, store, pub, loopDebounce, loopTick, metrics.New().NewGauge("held", ""), logging.New("test"))

	fake.AwaitArmedAt(t, "the loop's first pass", loopStart.Add(loopTick))
	reclaimAt := gridInstant(loopStart, loopTick, stale)
	RunSummaryLoopTo(t, fake, passes, reclaimAt.Add(-time.Nanosecond))
	if got := pub.count(); got != 0 {
		t.Fatalf("the record published %d settlements while its claim was fresh until %d, want none", got, stale)
	}
	RunSummaryLoopAt(t, fake, passes, reclaimAt, "the loop's pass at the first instant past the claim's staleness")
	settleAt := reclaimAt.Add(loopTick)
	cachedAsStored(t, store, h)
	RunSummaryLoopAt(t, fake, passes, settleAt, "the loop's look at the record after the reclaim")
	if got := pub.count(); got != 1 {
		t.Fatalf("the record behind a dead replica's claim published %d settlements by the second tick at or after its claim went stale at %d, want 1", got, stale)
	}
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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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
	fake.AwaitArmedAt(t, "the loop's first pass", now.Add(tick))
	testwait.Until(t, "the loop to take the wake attaching it sent", func() (int, bool) {
		waiting := len(store.changedWake)
		return waiting, waiting == 0
	})
	fake.Set(now.Add(tick))
	waitGauge(0, "the first pass")

	held.Set(noPass)
	fake.AwaitArmed(t, "the loop's next pass, after its first", 1)
	quiet := func(what string) {
		t.Helper()
		for range 50 {
			target := fake.Now().Add(tick)
			armed, _ := fake.SetWhen(func(time.Time, []time.Time) (time.Time, bool) { return target, true })
			if len(armed) > 0 && !armed[0].After(target) {
				testwait.Until(t, fmt.Sprintf("the pass the move to %v fired to set the gauge", target.Sub(now)), func() (int64, bool) {
					got := gaugeReads(t, met, gauge)
					return got, got != noPass
				})
			}
			fake.AwaitArmed(t, fmt.Sprintf("the loop parked, its timer armed, after the move to %v", target.Sub(now)), 1)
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
		fake.AwaitArmed(t, "the loop parked, its timer armed, after the change feed was read", 1)
		if got := gaugeReads(t, met, gauge); got != noPass {
			t.Fatalf("a pass ran (gauge %d) %s", got, what)
		}
	}
	quiet("during 50 ticks with nothing changed")

	if err := store.Rewatch(context.Background(), conn); err != nil {
		t.Fatalf("rewatch: %v", err)
	}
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
	next := fake.Now().Add(tick)
	fake.AwaitArmedAt(t, "the loop's pass after one record changed", next)
	fake.Set(next)
	waitGauge(0, "the pass after one record changed")
}

// If this test fails because it is brittle, delete it.
func TestAFailingPublisherIsRetriedOncePerTick(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := standingFake()
	start := fake.Now()
	store := openStore(t, conn, WithClock(fake))
	pub := &failingPub{err: errors.New("nats unavailable")}
	const (
		tick   = 50 * time.Millisecond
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
	for k := 1; k <= ticks+1; k++ {
		at := start.Add(time.Duration(k) * tick)
		fake.AwaitArmedAt(t, fmt.Sprintf("the loop's grid instant %d", k), at)
		if k <= ticks {
			fake.Set(at)
		}
	}
	attempts, elapsed := pub.count(), fake.Now().Sub(start)
	cancel()

	if attempts > ticks {
		t.Fatalf("%d publication attempts in %v, want at most %d, one a tick", attempts, elapsed, ticks)
	}
	if attempts < 2 {
		t.Fatalf("%d publication attempts in %v, want the failed settlement retried", attempts, elapsed)
	}
}

func TestARecreatedBucketForgetsTheOldBucketsRecords(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	store := openStore(t, conn)
	pub := &recPub{}
	logger := logging.New("test")
	const debounce = time.Hour
	z := testSummarizer(store, debounce)
	stamped := func(st *State) { st.Schema = recordSchema }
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

	if err := store.watcher.KV().Streams().DeleteKeyValue(testnats.Context(t), bus.CIStateBucket); err != nil {
		t.Fatalf("delete the bucket: %v", err)
	}
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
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

func TestIncompleteAliasReadDebtTracksOnlyItsHeadAndKeepsItsBackoff(t *testing.T) {
	r, fake := newHeldRigOnFake(t)
	h := head{"example-org", "example-repo", "64", "5e1d000000000000000000000000000000000064"}
	r.record(h.check("test", 102, "completed", "success", "2026-11-19T15:59:00Z"))
	complete := cachedAsStored(t, r.store, h)
	r.pass(complete.LastEventAt + heldDebounce.Milliseconds())
	awaitRowAtStored(t, r.store, h)
	complete = getState(t, r.store, h.owner, h.repo, h.number, h.sha)
	if !complete.SettledEmitted || !complete.RunsWhole || r.pub.count() != 1 {
		t.Fatalf("initial marked head did not settle with a complete census: %+v", complete)
	}
	put := func(alias head, whole, overflow bool) {
		t.Helper()
		state := complete
		state.Owner, state.Repo, state.Number = alias.owner, alias.repo, alias.number
		state.Webhook, state.WebhookAt = false, 0
		state.RunsWhole, state.Overflowed = whole, overflow
		raw, err := json.Marshal(state)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.store.watcher.KV().WatchHandle().Put(testnats.Context(t), alias.key(), raw); err != nil {
			t.Fatal(err)
		}
		awaitRowAtStored(t, r.store, alias)
	}
	none := func(why string) {
		t.Helper()
		writer := &Writer{store: r.store}
		if reads, err := writer.ReadRequests(t.Context()); err != nil || len(reads) != 0 {
			t.Fatalf("%s: incomplete aliases generated unexpected read requests: %+v, %v", why, reads, err)
		}
	}
	answer := func(why string) {
		t.Helper()
		writer := &Writer{store: r.store}
		reads, err := writer.ReadRequests(t.Context())
		if err != nil || len(reads) != 1 || reads[0].Head != complete.head() {
			t.Fatalf("%s: want one read owned by the marked head, got %+v, %v", why, reads, err)
		}
		if err := writer.DoneReading(t.Context(), reads[0].Head, reads[0].Revision); err != nil {
			t.Fatal(err)
		}
	}
	otherPull := head{"Example-Org", "Example-Repo", "65", h.sha}
	overflowed := head{"eXample-org", "example-repo", h.number, h.sha}
	first := head{"Example-Org", "Example-Repo", h.number, h.sha}
	last := head{"EXAMPLE-ORG", "EXAMPLE-REPO", h.number, h.sha}
	put(otherPull, false, false)
	put(overflowed, false, true)
	bound := complete.LastEventAt + heldBound.Milliseconds()
	fake.Set(time.UnixMilli(bound))
	r.pass(bound)
	r.pass(bound + heldDebounce.Milliseconds())
	awaitRowAtStored(t, r.store, h)
	none("another pull request and an overflowed alias")
	incomplete := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
	if sum := latestSettlements(t, r.pub)[h.owner+"/"+h.repo]; !incomplete.SettledEmitted || incomplete.Generation == complete.Generation || !reflect.DeepEqual(sum.RunCounts, &RunCounts{Unresolved: 1}) {
		t.Fatalf("beside an alias that stopped taking runs the head's settlement counts %+v, want its run unresolved; record %+v", sum.RunCounts, incomplete)
	}
	put(first, false, false)
	put(last, false, false)
	bound = incomplete.LastEventAt + heldBound.Milliseconds()
	r.pass(bound)
	answer("inserting incomplete unmarked aliases beside an idle marked head")
	put(first, true, false)
	r.pass(bound + (5 * time.Minute).Milliseconds())
	none("partial alias recovery before the read backoff")
	again := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
	again.WebhookAt++
	raw, err := json.Marshal(again)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.watcher.KV().WatchHandle().Put(testnats.Context(t), h.key(), raw); err != nil {
		t.Fatal(err)
	}
	awaitRowAtStored(t, r.store, h)
	r.pass(bound + (10 * time.Minute).Milliseconds())
	none("a metadata-only write before the unchanged read backoff")
	r.pass(bound + (20 * time.Minute).Milliseconds() - 1)
	none("one millisecond before the remaining alias's next read")
	r.pass(bound + (20 * time.Minute).Milliseconds())
	answer("the remaining alias at the original twenty-minute backoff")
	if err := r.store.watcher.KV().WatchHandle().Delete(testnats.Context(t), last.key()); err != nil {
		t.Fatal(err)
	}
	waitCacheStateMissing(t, r.store, last.owner, last.repo, last.number, last.sha)
	published := r.pub.count()
	r.pass(bound + (21 * time.Minute).Milliseconds())
	awaitRowAtStored(t, r.store, h)
	r.pass(bound + (100 * time.Minute).Milliseconds())
	answer("the marked head, whose own list lacks what the removed alias may have held")
	if err := r.store.watcher.KV().WatchHandle().Delete(testnats.Context(t), overflowed.key()); err != nil {
		t.Fatal(err)
	}
	waitCacheStateMissing(t, r.store, overflowed.owner, overflowed.repo, overflowed.number, overflowed.sha)
	r.pass(bound + (101 * time.Minute).Milliseconds())
	awaitRowAtStored(t, r.store, h)
	if got := r.pub.count(); got != published {
		t.Fatalf("the loss of its other records published %d more settlements, want none: the head is as incomplete as it said", got-published)
	}
	if _, err := (&Writer{store: r.store}).RecordHeadRuns(t.Context(), complete.head(), HeadListing{Runs: []contracts.CIObservation{h.check("test", 102, "completed", "success", "2026-11-19T15:59:00Z")}}); err != nil {
		t.Fatal(err)
	}
	awaitRowAtStored(t, r.store, h)
	fake.Set(time.UnixMilli(bound + (103 * time.Minute).Milliseconds()))
	r.pass(bound + (103 * time.Minute).Milliseconds())
	awaitRowAtStored(t, r.store, h)
	r.pass(bound + (104 * time.Minute).Milliseconds())
	after := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
	sum := latestSettlements(t, r.pub)[h.owner+"/"+h.repo]
	if after.Generation <= incomplete.Generation || after.Hash() != complete.Hash() || !after.SettledEmitted ||
		!reflect.DeepEqual(sum.RunCounts, &RunCounts{Passed: 1}) {
		t.Fatalf("GitHub's whole listing settled the head as %+v after %d more settlements: before %+v, after %+v", sum.RunCounts, r.pub.count()-published, incomplete, after)
	}
}
