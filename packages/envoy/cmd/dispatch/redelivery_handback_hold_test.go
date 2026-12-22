package main

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/redeliver"
)

// listenerHoldBehind is the bucket as a copy a write behind answers a direct read of the hold: it
// holds no hold yet, while the stream's leader, which a stream message get reaches, holds every
// write.
type listenerHoldBehind struct{ natsgo.KeyValue }

func (b listenerHoldBehind) Get(key string) (natsgo.KeyValueEntry, error) {
	if key == "hold" {
		return nil, natsgo.ErrKeyNotFound
	}
	return b.KeyValue.Get(key)
}

// listenerHoldUnread is listenerHoldBehind whose stream leader does not answer a read of the hold
// either: every read where always is set, else the first (failed): no read of the hold can tell
// what it holds.
type listenerHoldUnread struct {
	listenerHoldBehind
	leader bus.KeyValue
	always bool
	failed *atomic.Bool
}

func (u listenerHoldUnread) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	if key == "hold" && (u.always || u.failed.CompareAndSwap(false, true)) {
		return nil, errors.New("the stream's leader did not answer")
	}
	return u.leader.NewestFromLeader(ctx, key)
}

// heldHandBack is a hand-back's setup over h: the earlier sweep's lease taken and its passes
// fenced, the gate open for an hour, and the listener's sweep met by GitHub's limit of ten minutes
// on its listing, which strikes the listener's hold. It answers the session, the epoch and the
// hold struck.
func heldHandBack(t *testing.T, h *handoff) (leaseSession, int64, redeliver.Hold) {
	t.Helper()
	session, _ := leaseSessionOf(t, h)
	epoch, err := fence(t.Context(), session, gateFenceBoundary)
	if err != nil {
		t.Fatalf("fence: %v", err)
	}
	if _, err := writeGate(t.Context(), h.state, h.hook, redeliver.GateState{Until: time.Now().Add(time.Hour), Holder: "test", Epoch: epoch}); err != nil {
		t.Fatalf("open the gate: %v", err)
	}
	h.webhook.Limit(http.MethodGet, http.StatusTooManyRequests, http.Header{"Retry-After": {"600"}})
	if _, listings, _ := h.sweep(); listings != 1 {
		t.Fatalf("the listener's sweep sent %d listings, want the one GitHub limited", listings)
	}
	h.webhook.Limit(http.MethodGet, 0, nil)
	hold := h.bucketHold()
	if hold.Until.Before(time.Now().Add(9 * time.Minute)) {
		t.Fatalf("the listener's hold ends %s, want about ten minutes on", hold.Until.Format(time.RFC3339))
	}
	return session, epoch, hold
}

// A hand-back reads the listener's hold from the bucket stream's leader, which holds every write,
// not with a direct get, which a copy a write behind may answer: a copy that does not hold the
// listener's strike yet must not let the hand-back lower the fence inside GitHub's limit. Here a
// direct read of the hold finds none while the leader holds ten minutes; the hand-back carries
// those ten minutes into the GitHub rate limits the earlier sweep reads and lowers the fence to
// their end, so an earlier pass a period before it is still served.
func TestAHandBackReadsTheListenersHoldFromTheStreamsLeader(t *testing.T) {
	t.Parallel()
	h := newHandoff(t, "")
	session, epoch, hold := heldHandBack(t, h)
	behind := *h.carry
	behind.open = func(context.Context) (bus.KeyValue, error) {
		return bus.NewKeyValue(listenerHoldBehind{h.state.Legacy()}, h.state.WatchHandle(), h.state.Streams()), nil
	}
	report, err := handBackEarlierSweep(t.Context(), session, &behind, "test", epoch, func(time.Duration) {})
	if err != nil {
		t.Fatalf("hand back: %v", err)
	}
	until := hold.Until.Truncate(time.Microsecond)
	if report.fence.Before(until) {
		t.Fatalf("the hand-back lowered the fence to %s, inside the listener's hold until %s, which a copy a write behind did not hold yet",
			report.fence.Format(time.RFC3339Nano), hold.Until.Format(time.RFC3339Nano))
	}
	if limit, found := h.earlierDispatchHeld(); !found || limit.Until.Before(until) {
		t.Fatalf("after the hand-back the earlier sweep reads %+v (found %v), want the listener's hold until %s", limit, found, hold.Until.Format(time.RFC3339Nano))
	}
	if served, err := duty.PeriodServed(t.Context(), h.pool, earlierSweepLease, hold.Until.Add(-earlierSweepPeriod), earlierSweepPeriod); err != nil || !served {
		t.Fatalf("a tick of the earlier sweep a period before the hold ends is served %v, %v, want true", served, err)
	}
}

// A hand-back that cannot read the listener's hold, from the stream's leader or at all, keeps the
// fence up: it answers an error and lowers nothing, so no earlier pass runs, however long the
// listener's hold. Here a direct read finds no hold, and the leader answers no read of it, or not
// the first, which the settle of what the hold owes makes (redeliver.SettleOwed).
func TestAHandBackThatCannotReadTheHoldKeepsTheFenceUp(t *testing.T) {
	t.Parallel()
	for _, always := range []bool{true, false} {
		t.Run("every read unanswered "+strconv.FormatBool(always), func(t *testing.T) {
			t.Parallel()
			h := newHandoff(t, "")
			session, epoch, _ := heldHandBack(t, h)
			var failed atomic.Bool
			unread := *h.carry
			unread.open = func(context.Context) (bus.KeyValue, error) {
				return bus.NewKeyValue(listenerHoldUnread{listenerHoldBehind{h.state.Legacy()}, h.state, always, &failed}, h.state.WatchHandle(), h.state.Streams()), nil
			}
			report, err := handBackEarlierSweep(t.Context(), session, &unread, "test", epoch, func(time.Duration) {})
			if err == nil {
				t.Fatalf("the hand-back that could not read the hold answered no error and lowered the fence to %s", report.fence.Format(time.RFC3339Nano))
			}
			if served, err := duty.PeriodServed(t.Context(), h.pool, earlierSweepLease, time.Now().Add(time.Hour), earlierSweepPeriod); err != nil || !served {
				t.Fatalf("after the failed hand-back a tick an hour on is served %v, %v, want the fence up", served, err)
			}
		})
	}
}

// answeredRedeliver is the listener's GitHub that marks answered once a redelivery request has
// been answered.
type answeredRedeliver struct {
	redeliver.GitHub
	answered *atomic.Bool
}

func (a answeredRedeliver) Redeliver(ctx context.Context, deliveryID int64) error {
	err := a.GitHub.Redeliver(ctx, deliveryID)
	a.answered.Store(true)
	return err
}

// holdRefusedLegacy and holdRefusedStream are the bucket refusing every write of the hold once
// answered is set, through either handle.
type holdRefusedLegacy struct {
	natsgo.KeyValue
	answered *atomic.Bool
}

func (r holdRefusedLegacy) Create(key string, value []byte) (uint64, error) {
	if key == "hold" && r.answered.Load() {
		return 0, errors.New("the bucket refused the strike")
	}
	return r.KeyValue.Create(key, value)
}

func (r holdRefusedLegacy) Update(key string, value []byte, last uint64) (uint64, error) {
	if key == "hold" && r.answered.Load() {
		return 0, errors.New("the bucket refused the strike")
	}
	return r.KeyValue.Update(key, value, last)
}

type holdRefusedStream struct {
	jetstream.KeyValue
	answered *atomic.Bool
}

func (r holdRefusedStream) Create(ctx context.Context, key string, value []byte, opts ...jetstream.KVCreateOpt) (uint64, error) {
	if key == "hold" && r.answered.Load() {
		return 0, errors.New("the bucket refused the strike")
	}
	return r.KeyValue.Create(ctx, key, value, opts...)
}

func (r holdRefusedStream) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	if key == "hold" && r.answered.Load() {
		return 0, errors.New("the bucket refused the strike")
	}
	return r.KeyValue.Update(ctx, key, value, revision)
}

// A redelivery request GitHub answers with a limit, whose strike the bucket refuses, still holds
// the earlier sweep after a hand-back: the request left durable evidence before it was sent, which
// the hand-back carries as a strike. Here GitHub limits the listener's redelivery request for ten
// minutes and every write of the hold after that answer fails, so the listener records no limit;
// the hand-back then lowers the fence no earlier than a minute after the request, the shortest hold
// a strike sets, so no earlier pass runs at once inside the limit.
func TestAStrikeTheBucketRefusedStillHoldsTheEarlierSweepAfterAHandBack(t *testing.T) {
	t.Parallel()
	h := newHandoff(t, "")
	session, _ := leaseSessionOf(t, h)
	epoch, err := fence(t.Context(), session, gateFenceBoundary)
	if err != nil {
		t.Fatalf("fence: %v", err)
	}
	if _, err := writeGate(t.Context(), h.state, h.hook, redeliver.GateState{Until: time.Now().Add(time.Hour), Holder: "test", Epoch: epoch}); err != nil {
		t.Fatalf("open the gate: %v", err)
	}
	var answered atomic.Bool
	h.listener.GitHub = answeredRedeliver{GitHub: h.listener.GitHub, answered: &answered}
	h.listener.Open = func(context.Context) (bus.KeyValue, error) {
		return bus.NewKeyValue(holdRefusedLegacy{h.state.Legacy(), &answered}, holdRefusedStream{h.state.WatchHandle(), &answered}, h.state.Streams()), nil
	}
	h.webhook.Limit(http.MethodPost, http.StatusTooManyRequests, http.Header{"Retry-After": {"600"}})
	requested := h.clock.Now()
	if _, err := h.listener.Sweep(t.Context()); err != nil {
		t.Fatalf("the listener's sweep: %v", err)
	}
	if got := h.webhook.Requests(); len(got) != 1 || !answered.Load() {
		t.Fatalf("the listener sent the redelivery requests %v (answered %v), want the one GitHub limited", got, answered.Load())
	}
	report, err := handBackEarlierSweep(t.Context(), session, h.carry, "test", epoch, func(time.Duration) {})
	if err != nil {
		t.Fatalf("hand back: %v", err)
	}
	least := requested.Add(time.Minute - time.Second)
	if report.fence.Before(least) {
		t.Fatalf("the hand-back lowered the fence to %s, before a minute after the request at %s whose limit the bucket refused: the earlier sweep runs inside GitHub's limit",
			report.fence.Format(time.RFC3339Nano), requested.Format(time.RFC3339Nano))
	}
	if served, err := duty.PeriodServed(t.Context(), h.pool, earlierSweepLease, requested.Add(30*time.Second), earlierSweepPeriod); err != nil || !served {
		t.Fatalf("a tick of the earlier sweep half a minute after the limited request is served %v, %v, want true", served, err)
	}
}
