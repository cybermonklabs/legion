//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestAPassSetsAsideAContextAnotherPassHoldsThenCollectsItOnceTheHolderFinishes(t *testing.T) {
	setAsideRun(t, "holder_finishes")
}

func TestAPassSetsAsideAContextAnotherPassHoldsThenCountsAHoldStillStandingOverdue(t *testing.T) {
	setAsideRun(t, "holder_holds")
}

func TestAPassSetsAsideAContextAnotherPassHoldsThenLeavesItToANewHolder(t *testing.T) {
	setAsideRun(t, "new_holder")
}

// setAsideRun runs the hold's times of heldTimes beside a landing_wait of the renewal period, 4 s,
// a request_time of 7 s, between the hold's TTL and T_a, and a drain limit of 7.5 s, between
// request_time and T_a, as production's 10 s, 30 s, 40 s, 45 s and 120 s stand; the stored read's
// wait bound of 3 s is the most New takes beside them, and the run makes no stored read.
func setAsideRun(t *testing.T, shape string) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	configure := func(c *catchup.Config) {
		heldTimes.configure(c)
		c.Settings.LandingWait, c.Settings.RequestTime, c.Settings.DrainLimit = heldTimes.renewal, 7*time.Second, 7500*time.Millisecond
		catchup.SetStoredReadWaitBound(c, 3*time.Second)
		catchup.SetDrainPastRequestTime(c, 500*time.Millisecond)
	}
	a := r.start("a", 0, replicaConfig{now: clock.now, configure: configure})
	var refuse atomic.Bool
	aside := make(chan time.Time, 1)
	b := r.start("b", 2, replicaConfig{now: clock.now, configure: configure, hooks: catchup.Hooks{
		CollectionRecordWriting: func(context.Context, string) error {
			if refuse.Swap(false) {
				return bus.ErrSubjectInFlight
			}
			return nil
		},
		ContextSetAside: func(context.Context, string, string) { aside <- time.Now() },
	}})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	c.followed(alphaTopic)
	c.unfollowed(alphaTopic)
	clock.advance(73 * time.Hour)
	pass := collectionAttempt(t, passCollector(b), c.ctx)
	value := listenerwire.CatchupContextHold{Replica: "aaaaaaaaaaaaaaaa", Attempt: "1111111111111111"}
	var revision atomic.Uint64
	revision.Store(putContextHoldFor(t, r, c, value, 0, heldTimes.ttl))
	stop := make(chan struct{})
	ended := make(chan struct{})
	var closeStop sync.Once
	t.Cleanup(func() { closeStop.Do(func() { close(stop) }); <-ended })
	go func() {
		defer close(ended)
		ticker := time.NewTicker(heldTimes.renewal)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				if shape == "holder_finishes" {
					return
				}
				if shape == "new_holder" {
					value.Attempt = "2222222222222222"
				}
				revision.Store(putContextHoldFor(t, r, c, value, revision.Load(), heldTimes.ttl))
			}
		}
	}()
	refuse.Store(true)
	before := len(b.pinnedSubjects(t))
	done := make(chan error, 1)
	go func() { done <- pass.Collect(testnats.Context(t)) }()
	at := testwait.Receive(t, "B to set A's context aside", aside)
	err := testwait.Receive(t, "B's scheduled second read", done)
	if elapsed := time.Since(at); elapsed < heldTimes.readAgain || elapsed > heldTimes.bound {
		t.Errorf("set-aside attempt ended after %s, want its %s second read within %s", elapsed, heldTimes.readAgain, heldTimes.bound)
	}
	if shape == "holder_finishes" && err != nil {
		t.Fatal(err)
	}
	if shape != "holder_finishes" && err == nil {
		t.Fatal("B collected a context while another pass held it")
	}
	wantOverdue := int64(0)
	if shape == "holder_holds" {
		wantOverdue = 1
	}
	if got := counter(t, b.service, catchup.ContextHoldOverdueSeries); got != wantOverdue {
		t.Errorf("overdue holds = %d, want %d", got, wantOverdue)
	}
	if shape != "holder_finishes" {
		for _, subject := range b.pinnedSubjects(t)[before:] {
			if strings.HasSuffix(subject, ".hold") {
				t.Errorf("B wrote another pass's hold on %s", subject)
			}
		}
	}
	_ = a
}

func TestTwoPassesPutOneHold(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	var contended atomic.Bool
	var records atomic.Int64
	atRecord := make(chan struct{}, 2)
	release := make(chan struct{})
	var unblock sync.Once
	open := func() { unblock.Do(func() { close(release) }) }
	t.Cleanup(open)
	refuse := func(ctx context.Context, _ string) error {
		if contended.Load() {
			if records.Add(1) <= 2 {
				atRecord <- struct{}{}
				select {
				case <-release:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return bus.ErrSubjectInFlight
		}
		return nil
	}
	aside := make(chan struct{}, 2)
	hooks := catchup.Hooks{CollectionRecordWriting: refuse, ContextSetAside: func(context.Context, string, string) { aside <- struct{}{} }}
	a := r.start("a", 0, replicaConfig{now: clock.now, hooks: hooks})
	b := r.start("b", 2, replicaConfig{now: clock.now, hooks: hooks})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	c.followed(alphaTopic)
	c.unfollowed(alphaTopic)
	clock.advance(73 * time.Hour)
	first, second := collectionAttempt(t, passCollector(a), c.ctx), collectionAttempt(t, passCollector(b), c.ctx)
	ctx, cancel := context.WithCancel(testnats.Context(t))
	defer cancel()
	contended.Store(true)
	done := make(chan error, 2)
	go func() { done <- first.Collect(ctx) }()
	testwait.Receive(t, "the first pass to finish refreshing its keys", atRecord)
	go func() { done <- second.Collect(ctx) }()
	testwait.Receive(t, "the second pass to reach its collection record", atRecord)
	open()
	testwait.Receive(t, "the losing pass to set the context aside", aside)
	held := awaitContextHeld(t, r, c)
	if headerValueOf(held.Header, "Nats-Expected-Last-Subject-Sequence") != "0" {
		t.Errorf("first hold expected %v, want 0", held.Header)
	}
	if records.Load() < 2 {
		t.Fatal("both passes did not reach their refused record")
	}
	cancel()
	testwait.Receive(t, "first pass to end", done)
	testwait.Receive(t, "second pass to end", done)
}

func TestTwentyHeldAttemptsRunAtOnceWithinTheirBound(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	hold := holdTimes{ttl: 8 * time.Second, renewal: 4 * time.Second, attempt: 15 * time.Second, readAgain: 23 * time.Second, bound: 38 * time.Second}
	const contended = 13 * time.Second
	var enabled atomic.Bool
	var mu sync.Mutex
	starts := make(map[string]time.Time)
	a := r.start("a", 0, replicaConfig{now: clock.now, configure: hold.configure, env: []string{catchup.ContextCapSetting + "=20"}, hooks: catchup.Hooks{CollectionRecordWriting: func(_ context.Context, subject string) error {
		if !enabled.Load() {
			return nil
		}
		mu.Lock()
		first, found := starts[subject]
		if !found {
			first = time.Now()
			starts[subject] = first
		}
		mu.Unlock()
		if time.Since(first) < contended {
			return bus.ErrSubjectInFlight
		}
		return nil
	}}})
	sessions := make([]*contextClient, 0, 20)
	for n := range 20 {
		c := r.contextOf(1, rigSession, n)
		topic := fmt.Sprintf("notifications.test.hold.concurrent.%d", n)
		c.registered()
		c.followed(topic)
		c.unfollowed(topic)
		sessions = append(sessions, c)
	}
	clock.advance(73 * time.Hour)
	enabled.Store(true)
	began := time.Now()
	collectionPass(t, passCollector(a))
	if elapsed := time.Since(began); elapsed >= hold.bound {
		t.Errorf("20 held contexts took %s, want under %s", elapsed, hold.bound)
	}
	mu.Lock()
	if len(starts) != 20 {
		t.Errorf("%d contexts attempted, want 20", len(starts))
	}
	mu.Unlock()
	for _, c := range sessions {
		collectionDeleted(t, r, holdKey(t, c), hold.ttl.String())
	}
	if n := counter(t, a.service, `envoy_catchup_context_holds_total{outcome="landed"}`); n != 20 {
		t.Errorf("landed holds = %d, want 20", n)
	}
}

func TestAHoldOfAKilledReplicaGoesItsTTLAfterItsRenewal(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	hold := holdTimes{ttl: 6 * time.Second, renewal: 4 * time.Second, attempt: 11 * time.Second, readAgain: 17 * time.Second, bound: 28 * time.Second}
	var enabled, park atomic.Bool
	parked, resume := make(chan struct{}, 1), make(chan struct{})
	a := r.start("a", 0, replicaConfig{now: clock.now, configure: hold.configure, hooks: catchup.Hooks{CollectionRecordWriting: func(ctx context.Context, _ string) error {
		if !enabled.Load() {
			return nil
		}
		if park.Swap(false) {
			parked <- struct{}{}
			select {
			case <-resume:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return bus.ErrSubjectInFlight
	}}})
	ahead := &collectionClock{}
	ahead.advance(60 * time.Second)
	var refuseOnce atomic.Bool
	aside := make(chan time.Time, 1)
	b := r.start("b", 2, replicaConfig{now: ahead.now, configure: hold.configure, hooks: catchup.Hooks{
		CollectionRecordWriting: func(context.Context, string) error {
			if refuseOnce.Swap(false) {
				return bus.ErrSubjectInFlight
			}
			return nil
		},
		ContextSetAside: func(context.Context, string, string) { aside <- time.Now() },
	}})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	c.followed(alphaTopic)
	c.unfollowed(alphaTopic)
	clock.advance(73 * time.Hour)
	ahead.advance(73 * time.Hour)
	pass := collectionAttempt(t, passCollector(a), c.ctx)
	other := collectionAttempt(t, passCollector(b), c.ctx)
	enabled.Store(true)
	done := make(chan error, 1)
	go func() { done <- pass.Collect(testnats.Context(t)) }()
	var otherDone chan error
	holdPast := func(fact string, sequence uint64) bus.SubjectMessage {
		t.Helper()
		return testwait.UntilBeforeAnswer(t, fact, "A's attempt", done, func() (bus.SubjectMessage, bool) {
			select {
			case err := <-otherDone:
				t.Fatalf("B's attempt ended before %s: %v", fact, err)
			default:
			}
			msg, held := collectionKey(t, r, holdKey(t, c))
			return msg, held && msg.Sequence > sequence && len(msg.Header["KV-Operation"]) == 0
		})
	}
	first := holdPast("A's hold to stand", 0)
	holdPast("the hold's first renewal", first.Sequence)
	park.Store(true)
	select {
	case <-parked:
	case err := <-done:
		t.Fatalf("A's attempt ended before it waited at its record: %v", err)
	case <-testnats.Context(t).Done():
		t.Fatal("A did not reach its record")
	}
	refuseOnce.Store(true)
	otherDone = make(chan error, 1)
	go func() { otherDone <- other.Collect(testnats.Context(t)) }()
	var setAside time.Time
	select {
	case setAside = <-aside:
	case err := <-otherDone:
		t.Fatalf("B's attempt ended before it set A's held context aside: %v", err)
	case err := <-done:
		t.Fatalf("A's attempt ended before B set its context aside: %v", err)
	case <-testnats.Context(t).Done():
		t.Fatal("B did not set A's held context aside")
	}
	close(resume)
	current := collectionPresent(t, r, holdKey(t, c))
	renewal := holdPast("A's next renewal", current.Sequence)
	pinned := catchup.PinnedClientForTest(a.service)
	pinned.Close()
	testwait.Receive(t, "the killed holder's attempt", done)
	testwait.UntilBeforeAnswer(t, "the killed holder's last renewal to expire", "B's attempt", otherDone, func() (bool, bool) {
		_, held := collectionKey(t, r, holdKey(t, c))
		return held, !held
	})
	if elapsed := time.Since(renewal.Time); elapsed < hold.ttl-time.Second || elapsed > hold.ttl+5*time.Second {
		t.Errorf("hold expired %s after its renewal, want %s", elapsed, hold.ttl)
	}
	if err := testwait.Receive(t, "B's own attempt after its second read", otherDone); err != nil {
		t.Fatalf("B did not land its record after the killed holder's hold expired: %v", err)
	}
	if elapsed := time.Since(setAside); elapsed < hold.readAgain || elapsed > hold.bound {
		t.Errorf("B landed %s after setting the context aside, want after its %s read and within %s", elapsed, hold.readAgain, hold.bound)
	}
	head, _ := native.ContextHeadKey(c.sid, c.ctx)
	if h := r.writer.Head(c.sid, c.ctx); h.Value == nil || h.Value.Collect == nil {
		t.Errorf("head %s after B's attempt = %+v, want B's collection record", head, h)
	}
}

var asideHolder = listenerwire.CatchupContextHold{Replica: "aaaaaaaaaaaaaaaa", Attempt: "1111111111111111"}

// A pass that set a context aside takes no hold on the pinned connection that replaced the one its
// fourth step took for that context: that connection ended during the step's wait, so the step
// ends at its second read, holds nothing on the replacement, and leaves the context to the next
// pass, which collects it.
func TestASetAsideContextWhoseConnectionEndedIsLeftToTheNextPass(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	var refuse atomic.Bool
	aside := make(chan struct{}, 1)
	a := r.start("a", 0, replicaConfig{now: clock.now, configure: heldTimes.configure, hooks: catchup.Hooks{
		CollectionRecordWriting: func(context.Context, string) error {
			if refuse.Swap(false) {
				return bus.ErrSubjectInFlight
			}
			return nil
		},
		ContextSetAside: func(context.Context, string, string) { aside <- struct{}{} },
	}})
	c := unfollowedContext(r, clock)
	collector := passCollector(a)
	pass := collectionAttempt(t, collector, c.ctx)
	putContextHoldFor(t, r, c, asideHolder, 0, heldTimes.ttl)
	refuse.Store(true)
	done := make(chan error, 1)
	go func() { done <- pass.Collect(testnats.Context(t)) }()
	testwait.Receive(t, "the pass to set the held context aside", aside)
	original := catchup.PinnedClientForTest(a.service)
	original.Close()
	testwait.Until(t, "the pinned connection's replacement", func() (*bus.Client, bool) {
		client, err := catchup.PinnedForTest(a.service)
		return client, err == nil && client != original
	})
	before := len(a.pinnedSubjects(t))
	if err := testwait.Receive(t, "the set-aside step at its second read", done); !errors.Is(err, bus.ErrConnectionEnded) {
		t.Fatalf("the set-aside step = %v, want its connection's end", err)
	}
	for _, subject := range a.pinnedSubjects(t)[before:] {
		if strings.HasSuffix(subject, ".hold") {
			t.Errorf("the set-aside step wrote %s on the replacement connection", subject)
		}
	}
	holdsCounted(t, a.service, "")
	collectionPass(t, collector)
	collectionDeleted(t, r, collectionTopic(t, c.ctx, alphaTopic), "72h")
}

// A held attempt that its context's bound ends, after its pass set the context aside and its second
// read found no hold, still sends its hold's delete: the delete has a deadline of its own, so the
// hold goes at the attempt's end and not by its TTL. The next pass collects the context.
func TestAHeldAttemptEndedByItsContextsBoundDeletesItsHold(t *testing.T) {
	times := holdTimes{ttl: 6 * time.Second, renewal: 4 * time.Second, attempt: 8 * time.Second, readAgain: 10 * time.Second, bound: 16 * time.Second}
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	var refuse atomic.Bool
	a := r.start("a", 0, replicaConfig{now: clock.now, configure: times.configure, hooks: catchup.Hooks{CollectionRecordWriting: func(context.Context, string) error {
		if refuse.Load() {
			return bus.ErrSubjectInFlight
		}
		return nil
	}}})
	c := unfollowedContext(r, clock)
	collector := passCollector(a)
	pass := collectionAttempt(t, collector, c.ctx)
	putContextHoldFor(t, r, c, asideHolder, 0, times.ttl)
	refuse.Store(true)
	began := time.Now()
	if err := pass.Collect(testnats.Context(t)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the held attempt = %v, want its context's bound", err)
	}
	if elapsed := time.Since(began); elapsed < times.bound || elapsed >= times.readAgain+times.attempt {
		t.Errorf("the held attempt ended %s after the pass's first try, want its context's %s bound, before its T_a", elapsed, times.bound)
	}
	holdsCounted(t, a.service, "timed_out")
	collectionDeleted(t, r, holdKey(t, c), times.ttl.String())
	refuse.Store(false)
	collectionPass(t, collector)
	collectionDeleted(t, r, collectionTopic(t, c.ctx, alphaTopic), "72h")
}

func TestAHeldAttemptThatLosesItsRefreshDeletesItsHoldAtOnce(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	var refuse, lose atomic.Bool
	var holdSubject, refreshed string
	var hold bus.SubjectMessage
	var stored uint64
	var rivalErr error
	a := r.start("a", 0, replicaConfig{now: clock.now, hooks: catchup.Hooks{
		CollectionRecordWriting: func(context.Context, string) error {
			if refuse.Swap(false) {
				lose.Store(true)
				return bus.ErrSubjectInFlight
			}
			return nil
		},
		ConditionalWrite: func(ctx context.Context, kind, subject string, revision uint64) error {
			if kind != "collect-store-again" || !lose.Swap(false) {
				return nil
			}
			refreshed = subject
			if hold, rivalErr = (&bus.Client{Conn: r.operator}).LastBySubject(ctx, catchuptest.ContextRecordsStream, holdSubject); rivalErr == nil {
				stored, rivalErr = storedAgainBy(r)(ctx, subject, revision)
			}
			return nil
		},
	}})
	c := unfollowedContext(r, clock)
	holdSubject = keyPrefixOf(holdKey(t, c))
	collector := passCollector(a)
	pass := collectionAttempt(t, collector, c.ctx)
	refuse.Store(true)
	err := pass.Collect(testnats.Context(t))
	if refreshed == "" || rivalErr != nil {
		t.Fatalf("the other writer's store of the key %q that the held attempt refreshes: %v", refreshed, rivalErr)
	}
	if len(hold.Header["KV-Operation"]) != 0 {
		t.Fatalf("the hold as the attempt refreshes %s = %+v, want it standing", refreshed, hold)
	}
	if !errors.Is(err, bus.ErrWrongLastSequence) {
		t.Fatalf("the held attempt = %v, want its refused refresh", err)
	}
	marker := collectionDeleted(t, r, holdKey(t, c), catchup.ContextHoldTTL.String())
	if stood := marker.Time.Sub(hold.Time); stood >= catchup.ContextHoldTTL {
		t.Errorf("the hold stood %s, want it deleted as its attempt ended, within its %s TTL", stood, catchup.ContextHoldTTL)
	}
	holdsCounted(t, a.service, "failed")
	if key := collectionPresent(t, r, strings.TrimPrefix(refreshed, keyPrefixOf(""))); key.Sequence != stored {
		t.Errorf("the key %s is at %d, want the other writer's store at %d", refreshed, key.Sequence, stored)
	}
	if h := r.writer.Head(c.sid, c.ctx); h.Value == nil || h.Value.Collect != nil {
		t.Errorf("the head after the lost refresh = %+v, want no collection record", h)
	}
	collectionPass(t, collector)
	collectionDeleted(t, r, collectionTopic(t, c.ctx, alphaTopic), "72h")
}
