package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/credentialform"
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
	keptReportOverhead = 3 << 9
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

	tries   int
	failure string
	turn    uint64
	kept    bool
	over    bool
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

const keptFailureBytes = 256

func keptFailure(err error) string {
	text, _ := credentialform.Mask(err.Error())
	if len(text) <= keptFailureBytes {
		return strings.Clone(text)
	}
	const cut = "…"
	half := (keptFailureBytes - len(cut)) / 2
	return strings.ToValidUTF8(text[:half]+cut+text[len(text)-half:], "")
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
	raising   inflight
	beforeEnd func()

	mu       sync.Mutex
	reports  map[*listenerReport]struct{}
	kept     int
	bytes    int
	turns    uint64
	retrying bool
	ended    bool
	terminal bool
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
	return k.open(report, firstTryUnended) && k.try(ctx, report)
}

func (k *reportKeeper) start(ctx context.Context, report *listenerReport, after func()) {
	if !k.open(report, firstTryUnended) {
		after()
		return
	}
	go func() {
		defer after()
		k.try(ctx, report)
	}()
}

func (k *reportKeeper) open(report *listenerReport, untried string) bool {
	k.mu.Lock()
	terminal := k.terminal
	if terminal {
		k.endLocked(report, reportDroppedStopped, untried)
	} else {
		k.unsent.Add()
		k.reports[report] = struct{}{}
	}
	k.mu.Unlock()
	if terminal {
		report.forget()
	}
	return !terminal
}

func (k *reportKeeper) keep(report *listenerReport, untried error) {
	if k.open(report, untried.Error()) {
		k.settle(report, 0, untried)
	}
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
		report.failure = keptFailure(err)
		k.keepLocked(report)
	} else {
		failure := ""
		if err != nil {
			failure = err.Error()
		}
		k.endLocked(report, cause, failure)
		defer k.unsent.Done()
	}
	k.mu.Unlock()
	switch {
	case first:
		report.logger.Warn(reportKeptLine, report.named(slog.String("error", err.Error()))...)
	case cause != "":
		report.forget()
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

func (k *reportKeeper) endLocked(report *listenerReport, cause, failure string) {
	report.over = true
	if report.kept {
		k.kept--
		k.bytes -= report.bytes
	}
	delete(k.reports, report)
	if cause == "" {
		return
	}
	k.dropped.Inc([2]string{"kind", report.kind}, [2]string{"cause", cause})
	level := report.lostLevel
	if cause != reportDroppedStopped {
		level = slog.LevelError
	}
	report.logger.LogEvent(level, report.lostLine, report.named(slog.String("cause", cause),
		slog.Int("attempts", report.tries), slog.String("error", failure))...)
}

func (k *reportKeeper) endAllLocked() []*listenerReport {
	left := k.inTurnLocked(func(*listenerReport) bool { return true })
	for _, report := range left {
		k.endLocked(report, reportDroppedStopped, cmp.Or(report.failure, firstTryUnended))
	}
	return left
}

func (k *reportKeeper) release(ended []*listenerReport) {
	k.end()
	for _, report := range ended {
		report.forget()
		k.unsent.Done()
	}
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
	reports := k.inTurn(func(report *listenerReport) bool { return report.kept })
	for i, report := range reports {
		reports[i] = nil
		if k.lifetime.Err() != nil {
			return false
		}
		if down[report.core] {
			continue
		}
		// A wake that waits for the list of private projects, or for its session's entry, says nothing of
		// NATS, which ends the pass.
		err := report.send(k.lifetime)
		down[report.core] = k.settle(report, 1, err) && !errors.Is(err, errPrivateProjectsUnknown) && !errors.Is(err, errWakeProjectUnread)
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

const firstTryUnended = "the first try had no answer yet"

func (k *reportKeeper) leaving() bool {
	select {
	case <-k.stopping:
		return true
	default:
		return false
	}
}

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
	left := k.endAllLocked()
	k.mu.Unlock()
	k.release(left)
}

func (k *reportKeeper) terminate() {
	if k == nil {
		return
	}
	k.mu.Lock()
	left := k.terminateLocked()
	k.mu.Unlock()
	k.release(left)
}

func (k *reportKeeper) terminateLocked() []*listenerReport {
	k.ended, k.terminal = true, true
	return k.endAllLocked()
}

func (k *reportKeeper) seal() {
	k.mu.Lock()
	k.terminateLocked()
}

func (k *reportKeeper) leave(code int) {
	k.seal()
	exitListener(code)
}

func (k *reportKeeper) await(ctx context.Context, forwards *roleForwarder) bool {
	if k == nil {
		return true
	}
	k.raising.CloseAdmission()
	done := k.raising.wait(ctx) && forwards.wait(ctx) && k.unsent.wait(ctx)
	k.terminate()
	return done
}

func (r *listenerReport) forget() {
	if r.lost != nil {
		r.lost()
	}
}

func (r *listenerReport) named(more ...slog.Attr) []slog.Attr {
	return slices.Concat([]slog.Attr{slog.String("kind", r.kind), slog.String("report_topic", r.topic), slog.String("dedupe_key", r.key)}, r.attrs, more)
}
