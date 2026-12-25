//go:build natslive

package catchup_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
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
	var enabled atomic.Bool
	a := r.start("a", 0, replicaConfig{now: clock.now, configure: hold.configure, hooks: catchup.Hooks{CollectionRecordWriting: func(context.Context, string) error {
		if enabled.Load() {
			return bus.ErrSubjectInFlight
		}
		return nil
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
	first := awaitContextHeld(t, r, c)
	testwait.Until(t, "the hold's first renewal", func() (bus.SubjectMessage, bool) {
		msg, held := collectionKey(t, r, holdKey(t, c))
		return msg, held && msg.Sequence > first.Sequence && len(msg.Header["KV-Operation"]) == 0
	})
	refuseOnce.Store(true)
	otherDone := make(chan error, 1)
	go func() { otherDone <- other.Collect(testnats.Context(t)) }()
	setAside := testwait.Receive(t, "B to set A's held context aside", aside)
	current := collectionPresent(t, r, holdKey(t, c))
	renewal := testwait.Until(t, "A's next renewal", func() (bus.SubjectMessage, bool) {
		msg, held := collectionKey(t, r, holdKey(t, c))
		return msg, held && msg.Sequence > current.Sequence && len(msg.Header["KV-Operation"]) == 0
	})
	pinned := catchup.PinnedClientForTest(a.service)
	pinned.Close()
	testwait.Receive(t, "the killed holder's attempt", done)
	testwait.Until(t, "the killed holder's last renewal to expire", func() (bool, bool) {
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
