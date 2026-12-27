//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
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

func holdKey(t *testing.T, c *contextClient) string {
	t.Helper()
	key, err := native.ContextHoldKey(c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func putContextHold(t *testing.T, r *rig, c *contextClient, value listenerwire.CatchupContextHold, revision uint64) uint64 {
	t.Helper()
	return putContextHoldFor(t, r, c, value, revision, catchup.ContextHoldTTL)
}

func putContextHoldFor(t *testing.T, r *rig, c *contextClient, value listenerwire.CatchupContextHold, revision uint64, ttl time.Duration) uint64 {
	t.Helper()
	subject, err := native.ContextHoldKeySubject(c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	seq, err := (&bus.Client{Conn: r.operator}).PublishIfLastSubjectSequence(testnats.Context(t), catchuptest.ContextRecordsStream, bus.SubjectWrite{Subject: subject, Data: encode(t, value), Header: map[string][]string{"Nats-TTL": {ttl.String()}}}, "", revision)
	if err != nil {
		t.Fatal(err)
	}
	return seq
}

type holdTimes struct {
	ttl, renewal, attempt, readAgain, bound time.Duration
}

func (h holdTimes) configure(c *catchup.Config) {
	catchup.SetHoldTimes(c, h.ttl, h.renewal)
	catchup.SetCollectionAttemptTimes(c, h.attempt, h.readAgain, h.bound)
}

var heldTimes = holdTimes{ttl: 6 * time.Second, renewal: 4 * time.Second, attempt: 8 * time.Second, readAgain: 14 * time.Second, bound: 22 * time.Second}

func awaitContextHeld(t *testing.T, r *rig, c *contextClient) bus.SubjectMessage {
	t.Helper()
	return testwait.Until(t, "the collector's hold to stand", func() (bus.SubjectMessage, bool) {
		msg, held := collectionKey(t, r, holdKey(t, c))
		return msg, held && len(msg.Header["KV-Operation"]) == 0
	})
}

func holdRefusal(t *testing.T, refusal *native.ContextRefusal, retry time.Duration) {
	t.Helper()
	if want := uint64(retry.Milliseconds()); refusal == nil || refusal.Refused != native.ContextRefusalUnavailable || refusal.RetryAfterMs != want {
		t.Fatalf("held change answered %+v, want unavailable with retry_after_ms %d", refusal, want)
	}
}

func TestARefusedCollectionRecordTakesTheHoldAndLandsWithinTheAttempt(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	var armed atomic.Bool
	var tries atomic.Int64
	var c *contextClient
	entered, release := make(chan struct{}), make(chan struct{})
	let := sync.OnceFunc(func() { close(release) })
	t.Cleanup(let)
	seam := &guardSeam{}
	a := r.start("a", 0, replicaConfig{now: clock.now, hooks: catchup.Hooks{
		GuardWriting: seam.guardWriting,
		CollectionRecordWriting: func(ctx context.Context, _ string) error {
			if !armed.Load() {
				return nil
			}
			switch tries.Add(1) {
			case 1:
				c.followed(gammaTopic)
			case 2:
				close(entered)
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-release:
				}
			}
			return nil
		},
	}})
	c = r.contextOf(1, rigSession, 0)
	c.registered()
	c.followed(alphaTopic)
	c.unfollowed(alphaTopic)
	clock.advance(73 * time.Hour)
	pass := collectionAttempt(t, passCollector(a), c.ctx)
	armed.Store(true)
	done := make(chan error, 1)
	go func() { done <- pass.Collect(testnats.Context(t)) }()
	testwait.Receive(t, "the held re-run", entered)
	msg := awaitContextHeld(t, r, c)
	value, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHold](msg.Data)
	if err != nil || len(msg.Data) != 47 || value.Replica == "" || value.Attempt == "" || headerValueOf(msg.Header, "Nats-TTL") != "30s" {
		t.Fatalf("hold = %+v, %v", msg, err)
	}
	_, guards := seam.readsOf("hold-first", msg.Subject)
	if guards != 1 {
		t.Errorf("first hold put passed through the guard %d times, want one", guards)
	}
	before := len(a.pinnedSubjects(t))
	_, refusal := c.followAs(newChangeID(), betaTopic)
	holdRefusal(t, refusal, catchup.ContextHoldRenewEvery)
	for _, subject := range a.pinnedSubjects(t)[before:] {
		if strings.HasPrefix(subject, "$KV."+native.ContextRecordsBucket+".") {
			t.Errorf("held follow wrote %s", subject)
		}
	}
	if n := counter(t, a.service, `envoy_catchup_unavailable_answers_total{reason="context_held"}`); n != 1 {
		t.Errorf("context_held = %d, want one", n)
	}
	if result, refusal := c.retireAs(newChangeID()); result == nil || refusal != nil {
		t.Fatalf("retirement under a hold = %+v, %+v", result, refusal)
	}
	let()
	if err := testwait.Receive(t, "the held collection to finish", done); err != nil {
		t.Fatal(err)
	}
	collectionDeleted(t, r, holdKey(t, c), "30s")
	holdsCounted(t, a.service, "landed")
	if n := counter(t, a.service, "envoy_catchup_context_hold_seconds_count"); n != 1 {
		t.Errorf("hold histogram observations = %d, want one", n)
	}
}

func TestAContextCollectedWithNoContentionTakesNoHold(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	holdsCounted(t, a.service, "")
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	c.retired()
	clock.advance(73 * time.Hour)
	before := len(a.pinnedSubjects(t))
	collectionPass(t, passCollector(a))
	if _, held := collectionKey(t, r, holdKey(t, c)); held {
		t.Fatal("uncontended collection wrote a hold")
	}
	for _, subject := range a.pinnedSubjects(t)[before:] {
		if strings.HasSuffix(subject, ".hold") {
			t.Errorf("uncontended collection published %s", subject)
		}
	}
	holdsCounted(t, a.service, "")
}

func TestARetirementIsNeverHeld(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	putContextHold(t, r, c, listenerwire.CatchupContextHold{Replica: "1111111111111111", Attempt: "2222222222222222"}, 0)
	result, refusal := c.retireAs(newChangeID())
	if result == nil || refusal != nil {
		t.Fatalf("retirement = %+v, %+v, want its commit", result, refusal)
	}
}

func TestARefusedRenewalEndsTheHeldAttempt(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	var armed atomic.Bool
	a := r.start("a", 0, replicaConfig{now: clock.now, hooks: catchup.Hooks{CollectionRecordWriting: func(context.Context, string) error {
		if armed.Load() {
			return bus.ErrSubjectInFlight
		}
		return nil
	}}})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	c.followed(alphaTopic)
	c.unfollowed(alphaTopic)
	clock.advance(73 * time.Hour)
	pass := collectionAttempt(t, passCollector(a), c.ctx)
	armed.Store(true)
	done := make(chan error, 1)
	go func() { done <- pass.Collect(testnats.Context(t)) }()
	held := awaitContextHeld(t, r, c)
	replacement := listenerwire.CatchupContextHold{Replica: "3333333333333333", Attempt: "4444444444444444"}
	putContextHold(t, r, c, replacement, held.Sequence)
	if err := testwait.Receive(t, "the attempt to end after its refused renewal", done); !errors.Is(err, bus.ErrWrongLastSequence) {
		t.Fatalf("replaced hold's attempt = %v, want its renewal's revision refusal", err)
	}
	got := collectionPresent(t, r, holdKey(t, c))
	if value, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHold](got.Data); err != nil || value != replacement {
		t.Fatalf("replacement hold = %s, %v; want %+v", got.Data, err, replacement)
	}
	holdsCounted(t, a.service, "hold_lost")
}

func TestAHeldAttemptEndsAtTa(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	var armed atomic.Bool
	var last atomic.Int64
	a := r.start("a", 0, replicaConfig{now: clock.now, configure: heldTimes.configure, hooks: catchup.Hooks{CollectionRecordWriting: func(context.Context, string) error {
		if armed.Load() {
			last.Store(time.Now().UnixNano())
			return bus.ErrSubjectInFlight
		}
		return nil
	}}})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	c.followed(alphaTopic)
	c.unfollowed(alphaTopic)
	clock.advance(73 * time.Hour)
	pass := collectionAttempt(t, passCollector(a), c.ctx)
	armed.Store(true)
	began := time.Now()
	done := make(chan error, 1)
	go func() { done <- pass.Collect(testnats.Context(t)) }()
	if err := testwait.Receive(t, "T_a to end the held attempt", done); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("held attempt ended with %v, want its deadline", err)
	}
	if elapsed := time.Since(began); elapsed < heldTimes.attempt || elapsed > heldTimes.attempt+5*time.Second {
		t.Errorf("held attempt lasted %s, want %s plus its final delete", elapsed, heldTimes.attempt)
	}
	if time.Unix(0, last.Load()).Sub(began) > heldTimes.attempt+time.Second {
		t.Error("collection sent a try past T_a")
	}
	holdsCounted(t, a.service, "timed_out")
	collectionDeleted(t, r, holdKey(t, c), heldTimes.ttl.String())
	armed.Store(false)
	collectionPass(t, passCollector(a))
}

func TestTheHeadDeleteIgnoresAStandingHoldKey(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	c.retired()
	clock.advance(73 * time.Hour)
	putContextHold(t, r, c, listenerwire.CatchupContextHold{Replica: "1111111111111111", Attempt: "2222222222222222"}, 0)
	collectionPass(t, passCollector(a))
	head, _ := native.ContextHeadKey(c.sid, c.ctx)
	collectionDeleted(t, r, head, "72h")
}

// holdOutcomes is every outcome a held attempt counts.
var holdOutcomes = []string{"landed", "timed_out", "connection_ended", "hold_lost", "failed", "cancelled"}

// servedSamples is each sample the service's /metrics serves, its value by its name and labels.
func servedSamples(t *testing.T, service *catchup.Service) map[string]string {
	t.Helper()
	recorder := httptest.NewRecorder()
	service.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	samples := map[string]string{}
	for line := range strings.Lines(recorder.Body.String()) {
		if name, value, found := strings.Cut(strings.TrimSpace(line), " "); found && !strings.HasPrefix(name, "#") {
			samples[name] = value
		}
	}
	return samples
}

// holdsCounted fails t unless the service serves every outcome of its held attempts, outcome at 1
// and each other at 0; an empty outcome wants each at 0.
func holdsCounted(t *testing.T, service *catchup.Service, outcome string) {
	t.Helper()
	samples := servedSamples(t, service)
	for _, each := range holdOutcomes {
		want := "0"
		if each == outcome {
			want = "1"
		}
		name := catchup.ContextHoldsSeries + `{outcome="` + each + `"}`
		if got, served := samples[name]; !served || got != want {
			t.Errorf("%s reads %q (served %t), want %s", name, got, served, want)
		}
	}
}

// unfollowedContext is a context of the rig's session whose topic text the collection deletes,
// once the clock has moved past the text's 72 hours.
func unfollowedContext(r *rig, clock *collectionClock) *contextClient {
	r.t.Helper()
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	c.followed(alphaTopic)
	c.unfollowed(alphaTopic)
	clock.advance(73 * time.Hour)
	return c
}

// Before any hold, a fresh replica serves each outcome of its held attempts, its overdue holds and
// each _bucket and _count series of the hold histogram at 0, so the first count or observation of
// each is a rise.
func TestAFreshProcessExportsEveryHoldSeriesAtZero(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	samples := servedSamples(t, a.service)
	names := []string{catchup.ContextHoldOverdueSeries, catchup.ContextHoldSecondsSeries + "_count"}
	for _, outcome := range holdOutcomes {
		names = append(names, catchup.ContextHoldsSeries+`{outcome="`+outcome+`"}`)
	}
	for _, le := range []string{"0.01", "0.1", "1", "10", "30", "60", "120", "150", "270", "+Inf"} {
		names = append(names, catchup.ContextHoldSecondsSeries+`_bucket{le="`+le+`"}`)
	}
	for _, name := range names {
		if got, served := samples[name]; !served || got != "0" {
			t.Errorf("a fresh replica serves %s as %q (served %t), want 0", name, got, served)
		}
	}
}

// A read of the held attempt that fails for no connection's end counts the attempt failed. The
// attempt deletes its hold once and writes none of the context's keys, and the next pass collects
// the context. The try whose refused record takes the hold is no held attempt: its store again of
// the authority part, which the moved clock makes older than the refresh age, comes before the hold.
func TestANonConnectionReadErrorInAHeldAttemptCountsFailed(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	var armed, fault atomic.Bool
	var tries, deletes atomic.Int64
	a := r.start("a", 0, replicaConfig{now: clock.now, hooks: catchup.Hooks{
		CollectionRecordWriting: func(context.Context, string) error {
			if armed.Load() && tries.Add(1) == 1 {
				fault.Store(true)
				return bus.ErrSubjectInFlight
			}
			return nil
		},
		ConditionalWrite: func(_ context.Context, kind, _ string, _ uint64) error {
			if kind == "hold-delete" {
				deletes.Add(1)
			}
			return nil
		},
	}})
	c := unfollowedContext(r, clock)
	head := catchuptest.HeadKey(t, c.sid, c.ctx)
	refused := errors.New("the leader refused the head read for the test")
	answerPinnedReads(t, a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Subject == head && fault.CompareAndSwap(true, false) {
			return bus.SubjectMessage{}, refused
		}
		return leader()
	})
	pass := collectionAttempt(t, passCollector(a), c.ctx)
	headBefore := r.writer.Head(c.sid, c.ctx).Revision
	text := collectionPresent(t, r, collectionTopic(t, c.ctx, alphaTopic))
	before := len(a.pinnedSubjects(t))
	armed.Store(true)
	if err := pass.Collect(testnats.Context(t)); !errors.Is(err, refused) {
		t.Fatalf("held attempt = %v, want its head read's refusal", err)
	}
	holdsCounted(t, a.service, "failed")
	if n := deletes.Load(); n != 1 {
		t.Errorf("the failed attempt tried %d hold deletes, want one", n)
	}
	collectionDeleted(t, r, holdKey(t, c), "30s")
	if got := r.writer.Head(c.sid, c.ctx).Revision; got != headBefore {
		t.Errorf("the failed attempt moved the head from %d to %d", headBefore, got)
	}
	if got := collectionPresent(t, r, collectionTopic(t, c.ctx, alphaTopic)); got.Sequence != text.Sequence {
		t.Errorf("the failed attempt moved the topic text from %d to %d", text.Sequence, got.Sequence)
	}
	written := a.pinnedSubjects(t)[before:]
	hold := slices.IndexFunc(written, func(subject string) bool { return strings.HasSuffix(subject, ".hold") })
	if hold < 0 {
		t.Fatalf("the refused try put no hold: its pinned connection published %v", written)
	}
	for _, subject := range written[hold:] {
		if strings.HasPrefix(subject, "$KV."+native.ContextRecordsBucket+".") && !strings.HasSuffix(subject, ".hold") {
			t.Errorf("the failed attempt wrote %s", subject)
		}
	}
	armed.Store(false)
	collectionPass(t, passCollector(a))
	collectionDeleted(t, r, collectionTopic(t, c.ctx, alphaTopic), "72h")
}

// A renewal that fails other than by its revision ends the held attempt, which counts failed.
func TestAPlainRenewalErrorCountsFailed(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	var armed atomic.Bool
	var tries, renewals atomic.Int64
	entered := make(chan struct{})
	failed := errors.New("the renewal's write failed for the test")
	a := r.start("a", 0, replicaConfig{now: clock.now, hooks: catchup.Hooks{
		CollectionRecordWriting: func(ctx context.Context, _ string) error {
			if !armed.Load() {
				return nil
			}
			switch tries.Add(1) {
			case 1:
				return bus.ErrSubjectInFlight
			case 2:
				close(entered)
				<-ctx.Done()
				return ctx.Err()
			}
			return nil
		},
		ConditionalWrite: func(_ context.Context, kind, _ string, _ uint64) error {
			if kind == "hold-renewal" && renewals.Add(1) == 1 {
				return failed
			}
			return nil
		},
	}})
	c := unfollowedContext(r, clock)
	pass := collectionAttempt(t, passCollector(a), c.ctx)
	armed.Store(true)
	done := make(chan error, 1)
	go func() { done <- pass.Collect(testnats.Context(t)) }()
	testwait.Receive(t, "the held attempt's record", entered)
	if err := testwait.Receive(t, "the held attempt its renewal's failure ended", done); !errors.Is(err, failed) {
		t.Fatalf("held attempt = %v, want its renewal's failure", err)
	}
	holdsCounted(t, a.service, "failed")
	collectionDeleted(t, r, holdKey(t, c), "30s")
}

func TestAStopDuringAHeldAttemptCountsCancelled(t *testing.T) {
	t.Run("connection_stands", heldStopConnectionStands)
	t.Run("client_closed_after_the_stop", heldStopClientClosed)
}

// The replica's stop ends its own pass's held attempt, which counts cancelled and makes no
// protected write after the stop; the pinned connection stands until collection returns, so the
// hold's delete lands.
func heldStopConnectionStands(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	ready := make(chan struct{})
	begin := sync.OnceFunc(func() { close(ready) })
	t.Cleanup(begin)
	entered := make(chan struct{})
	cid := contextIDOf(t, rigSession, 0)
	head := catchuptest.HeadKey(t, rigSession, cid)
	ckey, err := native.ContextCkey(rigSession, cid)
	if err != nil {
		t.Fatal(err)
	}
	var armed, stopping atomic.Bool
	var tries, after atomic.Int64
	a := r.start("a", 0, replicaConfig{now: clock.now, passEvery: time.Millisecond, hooks: catchup.Hooks{
		PassEntered: func(ctx context.Context) {
			select {
			case <-ready:
			case <-ctx.Done():
			}
		},
		CollectionRecordWriting: func(ctx context.Context, _ string) error {
			if !armed.Load() {
				return nil
			}
			switch tries.Add(1) {
			case 1:
				return bus.ErrSubjectInFlight
			case 2:
				close(entered)
				<-ctx.Done()
				return ctx.Err()
			}
			return nil
		},
		BucketWriting: func(_ context.Context, subject string) {
			if !stopping.Load() || strings.HasSuffix(subject, ".hold") || strings.HasSuffix(subject, ".budget") {
				return
			}
			if subject == head || strings.Contains(subject, ckey) {
				after.Add(1)
			}
		},
	}})
	c := unfollowedContext(r, clock)
	armed.Store(true)
	begin()
	testwait.Receive(t, "the replica's own pass to hold its attempt at the record", entered)
	awaitContextHeld(t, r, c)
	before := len(a.pinnedSubjects(t))
	stopping.Store(true)
	if err := a.service.Stop(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	if n := after.Load(); n != 0 {
		t.Errorf("the held attempt made %d protected writes after the stop began, want none", n)
	}
	for _, subject := range a.pinnedSubjects(t)[before:] {
		if (subject == head || strings.Contains(subject, ckey)) && !strings.HasSuffix(subject, ".hold") && !strings.HasSuffix(subject, ".budget") {
			t.Errorf("the stopped attempt published %s", subject)
		}
	}
	holdsCounted(t, a.service, "cancelled")
	collectionDeleted(t, r, holdKey(t, c), "30s")
}

// A held attempt whose parent ends while its record waits counts cancelled, though its pinned
// client was closed before the record went on: the attempt had ended first.
func heldStopClientClosed(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	var armed atomic.Bool
	var tries atomic.Int64
	entered, release := make(chan struct{}), make(chan struct{})
	let := sync.OnceFunc(func() { close(release) })
	t.Cleanup(let)
	a := r.start("a", 0, replicaConfig{now: clock.now, hooks: catchup.Hooks{CollectionRecordWriting: func(context.Context, string) error {
		if !armed.Load() {
			return nil
		}
		switch tries.Add(1) {
		case 1:
			return bus.ErrSubjectInFlight
		case 2:
			close(entered)
			<-release
		}
		return nil
	}}})
	c := unfollowedContext(r, clock)
	pass := collectionAttempt(t, passCollector(a), c.ctx)
	pinned := catchup.PinnedClientForTest(a.service)
	ctx, cancel := context.WithCancel(testnats.Context(t))
	defer cancel()
	armed.Store(true)
	done := make(chan error, 1)
	go func() { done <- pass.Collect(ctx) }()
	testwait.Receive(t, "the held attempt's record", entered)
	cancel()
	pinned.Close()
	let()
	if err := testwait.Receive(t, "the held attempt after its parent ended", done); !errors.Is(err, context.Canceled) {
		t.Fatalf("held attempt = %v, want its parent's cancellation", err)
	}
	holdsCounted(t, a.service, "cancelled")
}

// The planned end of the pinned connection, at its token's end, ends the held attempt on it, which
// counts cancelled.
func TestAPlannedPinnedEndDuringAHeldAttemptCountsCancelled(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	planned := make(chan struct{})
	notePlanned := sync.OnceFunc(func() { close(planned) })
	var armed atomic.Bool
	var tries atomic.Int64
	entered, release := make(chan struct{}), make(chan struct{})
	let := sync.OnceFunc(func() { close(release) })
	t.Cleanup(let)
	a := r.start("a", 0, replicaConfig{now: clock.now, hooks: catchup.Hooks{
		PinnedRenewBefore: time.Minute,
		PinnedEnded: func(cause string) {
			if cause == "planned" {
				notePlanned()
			}
		},
		CollectionRecordWriting: func(ctx context.Context, _ string) error {
			if !armed.Load() {
				return nil
			}
			switch tries.Add(1) {
			case 1:
				return bus.ErrSubjectInFlight
			case 2:
				close(entered)
				select {
				case <-release:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return nil
		},
	}})
	c := unfollowedContext(r, clock)
	pass := collectionAttempt(t, passCollector(a), c.ctx)
	// The replacement of the closed pinned client presents a token whose end comes 10 seconds after
	// its write, time for the held attempt to start on that connection first.
	original := catchup.PinnedClientForTest(a.service)
	expiry := time.Now().Add(time.Minute + 10*time.Second)
	r.cluster.WriteToken(t, testnats.CatchupToken(t, expiry), expiry)
	original.Close()
	replacement := testwait.Until(t, "the pinned connection that presents the short token", func() (*bus.Client, bool) {
		client, err := catchup.PinnedForTest(a.service)
		return client, err == nil && client != original
	})
	r.cluster.RenewToken(t)
	armed.Store(true)
	done := make(chan error, 1)
	go func() { done <- pass.Collect(testnats.Context(t)) }()
	testwait.Receive(t, "the held attempt's record on the short-lived connection", entered)
	testwait.Receive(t, "the pinned connection's planned end", planned)
	pinnedEnded(t, replacement)
	let()
	if err := testwait.Receive(t, "the held attempt the planned end ended", done); !errors.Is(err, bus.ErrConnectionEnded) {
		t.Fatalf("held attempt = %v, want its connection's end", err)
	}
	holdsCounted(t, a.service, "cancelled")
}

// A renewal refused on its revision after the held attempt's last write counts hold_lost though
// the work returned no error, and the head goes in that pass. Another writer's collection record
// refuses the attempt's own, so the next try finds the head collected and writes nothing; that try
// waits at its head read until a renewal holds the hold's lock, and the renewal is refused once
// the work has returned.
func TestARenewalRefusedAfterTheLastWriteCountsHoldLostAndTheHeadGoes(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	cid := contextIDOf(t, rigSession, 0)
	head := catchuptest.HeadKey(t, rigSession, cid)
	var armed, collected, paused atomic.Bool
	var tries, writes, refusals, writesAtRefusal atomic.Int64
	entered, release, renewing := make(chan struct{}), make(chan struct{}), make(chan struct{})
	let := sync.OnceFunc(func() { close(release) })
	t.Cleanup(let)
	a := r.start("a", 0, replicaConfig{now: clock.now, hooks: catchup.Hooks{
		CollectionRecordWriting: func(ctx context.Context, _ string) error {
			if !armed.Load() {
				return nil
			}
			switch tries.Add(1) {
			case 1:
				return bus.ErrSubjectInFlight
			case 2:
				close(entered)
				select {
				case <-release:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return nil
		},
		BucketWriting: func(_ context.Context, subject string) {
			if armed.Load() && subject == head {
				writes.Add(1)
			}
		},
		ConditionalWrite: func(ctx context.Context, kind, _ string, _ uint64) error {
			if kind != "hold-renewal" || !paused.Load() || refusals.Add(1) != 1 {
				return nil
			}
			writesAtRefusal.Store(writes.Load())
			close(renewing)
			<-ctx.Done()
			return bus.ErrWrongLastSequence
		},
	}})
	r.writer.Landed(rigSession, cid, r.writer.WriteHead(rigSession, cid, listenerwire.CatchupContextCreation{Create: true}, 0))
	clock.advance(73 * time.Hour)
	pass := collectionAttempt(t, passCollector(a), cid)
	answerPinnedReads(t, a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Subject == head && collected.Load() && paused.CompareAndSwap(false, true) {
			select {
			case <-renewing:
			case <-t.Context().Done():
			}
		}
		return leader()
	})
	armed.Store(true)
	done := make(chan error, 1)
	go func() { done <- pass.Collect(testnats.Context(t)) }()
	testwait.Receive(t, "the held attempt's own record", entered)
	current := r.writer.Head(rigSession, cid)
	record := listenerwire.CatchupContextCreation{Create: true, Collect: &listenerwire.CatchupHeadCollect{Keys: 1}}
	r.writer.Landed(rigSession, cid, r.writer.WriteHead(rigSession, cid, record, current.Revision))
	collected.Store(true)
	let()
	if err := testwait.Receive(t, "the held attempt whose renewal was refused after its last write", done); err != nil {
		t.Fatalf("held attempt = %v, want its work's success", err)
	}
	if at, all := writesAtRefusal.Load(), writes.Load(); at != 1 || all != at {
		t.Errorf("the attempt wrote its head %d times before the refused renewal and %d in all, want its one refused record and nothing after", at, all)
	}
	holdsCounted(t, a.service, "hold_lost")
	if err := pass.DeleteHeads(testnats.Context(t)); err != nil {
		t.Fatalf("the pass's fifth step after the lost hold = %v", err)
	}
	key, err := native.ContextHeadKey(rigSession, cid)
	if err != nil {
		t.Fatal(err)
	}
	collectionDeleted(t, r, key, "72h")
}
