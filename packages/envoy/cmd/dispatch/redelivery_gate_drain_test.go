package main

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/redeliver"
	"github.com/sjawhar/envoy/internal/testwait"
)

// staleGateRead is the bucket as a listener whose read of one key is slow sees it: its first read
// of key from the stream's leader (bus.KeyValue.NewestFromLeader, which the sweep reads the gate
// and the hold with) reads the bucket, closes read, and answers what it read only once release
// closes, so its answer can come after a write that changed the key.
type staleGateRead struct {
	natsgo.KeyValue
	leader  bus.KeyValue
	key     string
	once    sync.Once
	read    chan struct{}
	release chan struct{}
}

func (s *staleGateRead) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	entry, err := s.leader.NewestFromLeader(ctx, key)
	if key != s.key {
		return entry, err
	}
	first := false
	s.once.Do(func() { first = true })
	if first {
		close(s.read)
		<-s.release
	}
	return entry, err
}

// slowListing is GitHub answering each listing request delay after it was sent.
type slowListing struct {
	redeliver.GitHub
	delay time.Duration
}

func (s slowListing) DeliveryPage(ctx context.Context, status githubapp.DeliveryStatus, link string) (githubapp.DeliveryPage, error) {
	time.Sleep(s.delay)
	return s.GitHub.DeliveryPage(ctx, status, link)
}

// A hand-back waits out a request the listener sent on a read of the gate that began before the
// close and answered after it. The gate is open until 35 s after it was written, on the real clock
// the listener judges it by. The listener's sweep reads it, and its read answers the open gate only
// 5 s after the hand-back's close has landed, so the listener, which still has 30 s of gate left,
// more than the 25 s it needs, sends its listing then. GitHub answers it a second inside
// githubapp.RequestTimeout with a limit of ten minutes, about 24 s after the close, and the listener
// strikes its hold. The hand-back must carry that hold into the GitHub rate limits the earlier
// sweep reads and keep the earlier sweep's passes fenced to its end: no earlier pass may resume
// before the reset. A hand-back that drains a fixed 22 s from its close carries the hold before
// the strike, lowers the fence to now, and the earlier sweep resumes inside the limit.
func TestAHandBackOutlastsARequestSentOnAGateReadBeforeTheClose(t *testing.T) {
	t.Parallel()
	h := newHandoff(t, "")
	session, _ := leaseSessionOf(t, h)
	epoch, err := fence(t.Context(), session, gateFenceBoundary)
	if err != nil {
		t.Fatalf("fence: %v", err)
	}
	opened := time.Now()
	until := opened.Add(35 * time.Second)
	if _, err := redeliver.WriteGate(h.state, h.hook, redeliver.GateState{Until: until, Holder: "test", Epoch: epoch}, 0); err != nil {
		t.Fatalf("open the gate: %v", err)
	}
	h.webhook.Limit(http.MethodGet, http.StatusTooManyRequests, http.Header{"Retry-After": {"600"}})
	stale := &staleGateRead{KeyValue: h.state.Legacy(), leader: h.state, key: "gate", read: make(chan struct{}), release: make(chan struct{})}
	listener := &redeliver.Sweeper{
		GitHub: slowListing{GitHub: h.listener.GitHub, delay: githubapp.RequestTimeout - time.Second},
		Hook:   h.hook, Clock: clock.Real(), Gate: true,
		Logger: slog.New(slog.NewTextHandler(t.Output(), nil)),
		Open: func(context.Context) (bus.KeyValue, error) {
			return bus.NewKeyValue(stale, h.state.WatchHandle(), h.state.Streams()), nil
		},
	}
	swept := make(chan error, 1)
	go func() {
		_, err := listener.Sweep(context.Background())
		swept <- err
	}()
	select {
	case <-stale.read:
	case <-time.After(time.Minute):
		t.Fatal("the listener's sweep read no gate within a minute")
	}
	type handed struct {
		report handedBack
		err    error
	}
	done := make(chan handed, 1)
	go func() {
		report, err := handBackEarlierSweep(context.Background(), session, h.carry, "test", epoch, time.Sleep)
		done <- handed{report, err}
	}()
	testwait.Until(t, "the hand-back to close the gate", func() (redeliver.GateState, bool) {
		gate, _, err := redeliver.ReadGate(h.state, h.hook)
		return gate, err == nil && gate.Until.IsZero()
	})
	closed := time.Now()
	time.Sleep(5 * time.Second)
	close(stale.release)
	if err := <-swept; err != nil {
		t.Fatalf("the listener's sweep: %v", err)
	}
	if listings := h.webhook.Listings(); listings != 1 {
		t.Fatalf("the listener sent %d listings, want the one it started on the gate it read before the close: its check of that gate %s after the close held it", listings, time.Since(closed))
	}
	hold := h.bucketHold()
	if !hold.Until.After(closed.Add(9 * time.Minute)) {
		t.Fatalf("the listener's hold ends %s, want GitHub's ten minutes after its answer, about %s", hold.Until.Format(time.RFC3339Nano), closed.Add(10*time.Minute).Format(time.RFC3339))
	}
	result := <-done
	if result.err != nil {
		t.Fatalf("hand back: %v", result.err)
	}
	t.Logf("gate written %s open until %s; closed %s; the listener's listing struck its hold until %s; the hand-back carried %s and lowered the fence to %s",
		opened.UTC().Format(time.RFC3339Nano), until.UTC().Format(time.RFC3339Nano), closed.UTC().Format(time.RFC3339Nano),
		hold.Until.UTC().Format(time.RFC3339Nano), result.report.hold.Until.UTC().Format(time.RFC3339Nano), result.report.fence.UTC().Format(time.RFC3339Nano))
	// Postgres keeps the ledger's until to the microsecond; the hold, struck on the real clock, has
	// nanoseconds.
	if limit, found := h.earlierDispatchHeld(); !found || limit.Until.Before(hold.Until.Truncate(time.Microsecond)) {
		t.Errorf("after the hand-back the earlier sweep reads %+v (found %v), want a limit to the listener's hold until %s: it resumes inside GitHub's limit",
			limit, found, hold.Until.Format(time.RFC3339Nano))
	}
	if result.report.fence.Before(hold.Until) {
		t.Errorf("the hand-back lowered the fence to %s, before the listener's hold ends %s", result.report.fence.Format(time.RFC3339Nano), hold.Until.Format(time.RFC3339Nano))
	}
	if served, err := duty.PeriodServed(t.Context(), h.pool, earlierSweepLease, hold.Until.Add(-earlierSweepPeriod), earlierSweepPeriod); err != nil || !served {
		t.Errorf("a tick of the earlier sweep a period before the listener's hold ends is served %v, %v, want true: its pass would run inside GitHub's limit", served, err)
	}
}
