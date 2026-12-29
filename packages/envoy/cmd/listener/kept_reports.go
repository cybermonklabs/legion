package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	reportRetry    = 250 * time.Millisecond
	reportRetryCap = 15 * time.Second
)

const (
	keptReportsMax     = 10_000
	keptReportBytesMax = 32 << 20
	keptReportOverhead = 1 << 10
)

const (
	reportKindDelivery = "delivery_exception"
	reportKindRefusal  = "refusal_exception"
)

const (
	reportDroppedFull    = "full"
	reportDroppedRefused = "refused"
	reportDroppedStopped = "stopped"
)

const reportKeptLine = "listener report kept: NATS has not taken it yet, and it is tried until NATS does"

const reportsDroppedMetric = "envoy_listener_reports_dropped_total"

func newReportsDroppedCounter(met *metrics.Registry) *metrics.Counter {
	counter := met.NewCounter(reportsDroppedMetric,
		"The listener's own reports that it gave up before NATS took them, by kind and cause: full (no room to keep it), refused (NATS refused it for good), or stopped (the listener ended first)")
	for _, kind := range []string{reportKindDelivery, reportKindRefusal, wakeKindRole, wakeKindAgent, wakeKindReady} {
		for _, cause := range []string{reportDroppedFull, reportDroppedRefused, reportDroppedStopped} {
			counter.Declare([2]string{"kind", kind}, [2]string{"cause", cause})
		}
	}
	return counter
}

type listenerReport struct {
	kind      string
	topic     string
	key       string
	attrs     []slog.Attr
	logger    *logging.Logger
	lostLine  string
	lostLevel slog.Level
	bytes     int
	core      bool
	send      func(ctx context.Context) error
	sent      func(tries int)
	lost      func()

	tries int
	err   error
	turn  uint64
	kept  bool
	over  bool
}

func reportBytes(item contracts.Envelope, retained ...string) int {
	bytes := keptReportOverhead
	if raw, err := json.Marshal(item); err == nil {
		bytes += len(raw)
	}
	for _, text := range retained {
		bytes += len(text)
	}
	return bytes
}

type reportKeeper struct {
	clock     clock.Clock
	dropped   *metrics.Counter
	most      int
	mostBytes int
	lifetime  context.Context
	end       context.CancelFunc
	stopping  chan struct{}
	unsent    inflight
	beforeEnd func()

	mu       sync.Mutex
	reports  map[*listenerReport]struct{}
	kept     int
	bytes    int
	turns    uint64
	retrying bool
	ended    bool
}

func newReportKeeper(clk clock.Clock, dropped *metrics.Counter) *reportKeeper {
	lifetime, end := context.WithCancel(context.Background())
	return &reportKeeper{
		clock:     clk,
		dropped:   dropped,
		most:      keptReportsMax,
		mostBytes: keptReportBytesMax,
		lifetime:  lifetime,
		end:       end,
		stopping:  make(chan struct{}),
		reports:   map[*listenerReport]struct{}{},
	}
}

func (k *reportKeeper) send(ctx context.Context, report *listenerReport) (waits bool) {
	k.open(report)
	return k.try(ctx, report)
}

func (k *reportKeeper) start(ctx context.Context, report *listenerReport, after func()) {
	k.open(report)
	go func() {
		defer after()
		k.try(ctx, report)
	}()
}

func (k *reportKeeper) open(report *listenerReport) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.unsent.Add()
	if !k.ended {
		k.reports[report] = struct{}{}
	}
}

func (k *reportKeeper) keep(report *listenerReport, untried error) {
	k.open(report)
	k.settle(report, 0, untried)
}

func (k *reportKeeper) try(ctx context.Context, report *listenerReport) (waits bool) {
	return k.settle(report, 1, report.send(ctx))
}

func (k *reportKeeper) settle(report *listenerReport, tries int, err error) (waits bool) {
	k.mu.Lock()
	if report.over {
		k.mu.Unlock()
		return false
	}
	report.tries += tries
	report.err = err
	cause := ""
	switch {
	case err == nil:
	case forwardRefused(err):
		cause = reportDroppedRefused
	case k.ended:
		cause = reportDroppedStopped
	case !report.kept && (k.kept >= k.most || k.bytes+report.bytes > k.mostBytes):
		cause = reportDroppedFull
	default:
		waits = true
	}
	first := waits && !report.kept
	if waits {
		k.keepLocked(report)
	} else {
		k.closeLocked(report)
		defer k.unsent.Done()
	}
	k.mu.Unlock()
	switch {
	case first:
		report.logger.Warn(reportKeptLine, report.named(slog.String("error", err.Error()))...)
	case cause != "":
		k.drop(report, cause, err)
	case err == nil && report.sent != nil:
		report.sent(report.tries)
	}
	return waits
}

func (k *reportKeeper) keepLocked(report *listenerReport) {
	k.turns++
	report.turn = k.turns
	if report.kept {
		return
	}
	report.kept = true
	k.kept++
	k.bytes += report.bytes
	if !k.retrying {
		k.retrying = true
		go k.retry()
	}
}

func (k *reportKeeper) closeLocked(report *listenerReport) {
	report.over = true
	if report.kept {
		k.kept--
		k.bytes -= report.bytes
	}
	delete(k.reports, report)
}

func (k *reportKeeper) retry() {
	wait, stopping := reportRetry, k.stopping
	for {
		timer := k.clock.NewTimer(wait)
		select {
		case <-timer.C():
			wait = min(2*wait, reportRetryCap)
		case <-stopping:
			timer.Stop()
			wait, stopping = reportRetry, nil
		case <-k.lifetime.Done():
			timer.Stop()
			return
		}
		if !k.pass() {
			return
		}
	}
}

func (k *reportKeeper) pass() (more bool) {
	down := map[bool]bool{}
	for _, report := range k.inTurn(func(report *listenerReport) bool { return report.kept }) {
		if k.lifetime.Err() != nil {
			return false
		}
		if !down[report.core] {
			down[report.core] = k.try(k.lifetime, report)
		}
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.retrying = k.kept > 0
	return k.retrying
}

func (k *reportKeeper) inTurn(which func(*listenerReport) bool) []*listenerReport {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.inTurnLocked(which)
}

func (k *reportKeeper) inTurnLocked(which func(*listenerReport) bool) []*listenerReport {
	found := make([]*listenerReport, 0, len(k.reports))
	for report := range k.reports {
		if which(report) {
			found = append(found, report)
		}
	}
	slices.SortFunc(found, func(a, b *listenerReport) int { return cmp.Compare(a.turn, b.turn) })
	return found
}

func (k *reportKeeper) waits(report *listenerReport) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return !report.over
}

var errFirstTryUnended = errors.New("the first try had no answer yet")

func (k *reportKeeper) stop(ctx context.Context) {
	if k == nil {
		return
	}
	close(k.stopping)
	waited := k.unsent.wait(ctx)
	if k.beforeEnd != nil {
		k.beforeEnd()
	}
	k.mu.Lock()
	for waited && !k.unsent.none() {
		k.mu.Unlock()
		waited = k.unsent.wait(ctx)
		k.mu.Lock()
	}
	k.ended = true
	left := k.inTurnLocked(func(*listenerReport) bool { return true })
	for _, report := range left {
		if report.err == nil {
			report.err = errFirstTryUnended
		}
		k.closeLocked(report)
	}
	k.mu.Unlock()
	k.end()
	for _, report := range left {
		k.drop(report, reportDroppedStopped, report.err)
		k.unsent.Done()
	}
}

func (k *reportKeeper) await(ctx context.Context) bool {
	return k == nil || k.unsent.wait(ctx)
}

func (k *reportKeeper) drop(report *listenerReport, cause string, err error) {
	k.dropped.Inc([2]string{"kind", report.kind}, [2]string{"cause", cause})
	level := report.lostLevel
	if cause == reportDroppedFull {
		level = slog.LevelError
	}
	report.logger.LogEvent(level, report.lostLine, report.named(slog.String("cause", cause),
		slog.Int("attempts", report.tries), slog.String("error", err.Error()))...)
	if report.lost != nil {
		report.lost()
	}
}

func (r *listenerReport) named(more ...slog.Attr) []slog.Attr {
	return slices.Concat([]slog.Attr{slog.String("kind", r.kind), slog.String("report_topic", r.topic), slog.String("dedupe_key", r.key)}, r.attrs, more)
}
