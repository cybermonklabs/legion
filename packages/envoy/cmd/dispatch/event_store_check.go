package main

import (
	"context"
	"maps"
	"strconv"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/metrics"
)

// The worker's check of the event store's copies (telemetry.StoreCheck). It runs in a goroutine of
// its own beside the migrations and the projects' passes, and nothing waits for it: it takes no
// migration key, and neither telemetry.Run nor a pass reads what it does. Each phase is bounded,
// and shutdown's cancel ends it. It writes no log line; its counts go to /metrics alone.
const (
	storeCheckPhaseTimeout = 3 * time.Minute
	storeCheckRewriteEvery = time.Minute
	storeCheckRewriteFor   = time.Hour
)

// The done phase reads at once after the first pass of the projects has written, and copy 1 gets
// the last version and visibility rows by replication, which is a moment behind under load; a
// project can also change between Dispatch's read and a copy's. So while any item shows a
// difference, the phase reads every copy again, each time with a new read of Dispatch's
// visibility, every 15 seconds (several times a replication delay that is well under a second
// when healthy, and few enough reads that the fixed statements are no load) for at most 3 minutes
// (a copy still behind then is behind by more than a delay, and the phase's result stays bounded).
// It publishes the last reading.
const (
	storeCheckDoneAgainEvery = 15 * time.Second
	storeCheckDoneAgainFor   = 3 * time.Minute
)

// The store check's metrics (internal/dispatch/telemetry/REFERENCE.md, "The worker's check of the
// store's copies").
const (
	storeCheckOutcomeMetric     = "envoy_dispatch_event_store_check_outcome"
	storeCheckDifferencesMetric = "envoy_dispatch_event_store_check_differences"
	storeCheckCoverageMetric    = "envoy_dispatch_event_store_check_coverage"
	storeCheckMeasureMetric     = "envoy_dispatch_event_store_check_measure"
	storeCheckCodeMetric        = "envoy_dispatch_event_store_check_error_code"
	storeCheckDurationMetric    = "envoy_dispatch_event_store_check_duration_seconds"
	storeCheckCompletedMetric   = "envoy_dispatch_event_store_check_completed_timestamp_seconds"
	storeCheckControlMetric     = "envoy_dispatch_event_store_check_control"
)

// storeCheckSignals are the two moments the done phase waits for: the migrations all applied
// (telemetry.Run answered true) and the first successful pass of the projects after that. Each is a
// channel closed once; a nil *storeCheckSignals takes no mark.
type storeCheckSignals struct {
	migrated, booted         chan struct{}
	migratedOnce, bootedOnce sync.Once
}

func newStoreCheckSignals() *storeCheckSignals {
	return &storeCheckSignals{migrated: make(chan struct{}), booted: make(chan struct{})}
}

func (s *storeCheckSignals) markMigrated() {
	if s != nil {
		s.migratedOnce.Do(func() { close(s.migrated) })
	}
}

func (s *storeCheckSignals) markBooted() {
	if s != nil {
		s.bootedOnce.Do(func() { close(s.booted) })
	}
}

// storeCheckPhases is what a store check runs, so that a test can give it phases of its own.
type storeCheckPhases interface {
	Boot(ctx context.Context) telemetry.CheckResult
	Done(ctx context.Context, snapshot []telemetry.Visibility, snapshotErr error) telemetry.CheckResult
	Rewrite(ctx context.Context, copies ...int) telemetry.CheckResult
}

type storeCheckRun struct {
	check    storeCheckPhases
	gauges   *storeCheckGauges
	snapshot func(context.Context) ([]telemetry.Visibility, error)
	signals  *storeCheckSignals

	phaseTimeout, rewriteEvery, rewriteFor, doneAgainEvery, doneAgainFor time.Duration

	// rewriteBound makes the rewrite phase's bounded context (context.WithDeadline), so that a test can
	// give it a bound that passes at a moment of the test's choosing.
	rewriteBound func(context.Context, time.Time) (context.Context, context.CancelFunc)
}

func newStoreCheckRun(check storeCheckPhases, gauges *storeCheckGauges, snapshot func(context.Context) ([]telemetry.Visibility, error), signals *storeCheckSignals) *storeCheckRun {
	return &storeCheckRun{check: check, gauges: gauges, snapshot: snapshot, signals: signals,
		phaseTimeout: storeCheckPhaseTimeout, rewriteEvery: storeCheckRewriteEvery, rewriteFor: storeCheckRewriteFor,
		doneAgainEvery: storeCheckDoneAgainEvery, doneAgainFor: storeCheckDoneAgainFor, rewriteBound: context.WithDeadline}
}

// run runs the boot phase at once; once the migrations have applied, the rewrite phase; and once the
// first pass of the projects after them has succeeded, the done phase, with one read of Dispatch's
// visibility for every copy. It returns when ctx ends or every phase has run.
func (r *storeCheckRun) run(ctx context.Context) {
	r.gauges.publish(telemetry.CheckPhaseBoot, r.phase(ctx, r.check.Boot))
	select {
	case <-ctx.Done():
		return
	case <-r.signals.migrated:
	}
	var rewrite sync.WaitGroup
	defer rewrite.Wait()
	rewrite.Go(func() { r.rewrite(ctx) })
	select {
	case <-ctx.Done():
		return
	case <-r.signals.booted:
	}
	if result, ok := r.done(ctx); ok {
		r.gauges.publish(telemetry.CheckPhaseDone, result)
	}
}

// done reads the done phase, again every doneAgainEvery while an item shows a difference, for at
// most doneAgainFor, each time with a new read of Dispatch's visibility, and answers the last
// reading; false where ctx ended first.
func (r *storeCheckRun) done(ctx context.Context) (telemetry.CheckResult, bool) {
	end := time.Now().Add(r.doneAgainFor)
	for {
		result := r.phase(ctx, func(ctx context.Context) telemetry.CheckResult {
			snapshot, err := r.snapshot(ctx)
			return r.check.Done(ctx, snapshot, err)
		})
		if ctx.Err() != nil {
			return result, false
		}
		next := time.Now().Add(r.doneAgainEvery)
		if !telemetry.Differs(result) || next.After(end) {
			return result, true
		}
		select {
		case <-ctx.Done():
			return result, false
		case <-time.After(time.Until(next)):
		}
	}
}

func (r *storeCheckRun) phase(ctx context.Context, read func(context.Context) telemetry.CheckResult) telemetry.CheckResult {
	phaseCtx, cancel := context.WithTimeout(ctx, r.phaseTimeout)
	defer cancel()
	return read(phaseCtx)
}

// rewrite reads the rewrite while it is open on a copy: at most once a minute and for at most an
// hour. Each copy ends on its own: once a reading of it finds its rewrite done, absent or failed, or
// has a read of it refused or not answered, the phase does not read that copy again and publishes
// what it last read of it. A rewrite still open at the end, on a copy still watched, is unknown.
// What it has published it does not write again: /metrics may be reading it.
func (r *storeCheckRun) rewrite(ctx context.Context) {
	end := time.Now().Add(r.rewriteFor)
	bounded, cancel := r.rewriteBound(ctx, end)
	defer cancel()
	var previous telemetry.CheckResult
	var watched []int
	for {
		began := time.Now()
		read := r.phase(bounded, func(ctx context.Context) telemetry.CheckResult { return r.check.Rewrite(ctx, watched...) })
		if ctx.Err() != nil {
			return
		}
		// The copies this reading read with no read refused: at the bound, a read cut short is a
		// rewrite still open, and a refused copy stays stale.
		var unrefused []int
		for ordinal, each := range read.Copies {
			refused := false
			for _, got := range each.Items {
				refused = refused || got.Code != 0
			}
			if each.Items != nil && !refused {
				unrefused = append(unrefused, ordinal)
			}
		}
		// Which copies to read again follows this reading alone: a refused or unanswered read is no
		// open change, so that copy ends rather than be asked again; what is published keeps the last
		// counts of each copy, in a map of this result's own.
		watched = telemetry.RewriteWatched(read)
		for ordinal := range read.Copies {
			if read.Copies[ordinal].Items == nil && ordinal < len(previous.Copies) {
				read.Copies[ordinal] = previous.Copies[ordinal]
				read.Copies[ordinal].Items = maps.Clone(previous.Copies[ordinal].Items)
			}
		}
		result := telemetry.Carry(previous, read)
		next := began.Add(r.rewriteEvery)
		last := !next.Before(end)
		// The round looks at the bound once: a bound that passed between two looks would publish an
		// open reading as if there were time left and then stop, so an open rewrite would not end
		// unknown. A bound that passes after this look ends the next round.
		timedOut := bounded.Err() != nil
		switch {
		case timedOut:
			result = telemetry.TimedOut(result, unrefused)
		case last:
			result = telemetry.TimedOut(result, watched)
		}
		r.gauges.publish(telemetry.CheckPhaseRewrite, result)
		if len(watched) == 0 || last || timedOut {
			return
		}
		previous = result
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Until(next)):
		}
	}
}

// storeCheckGauges holds the last result of each phase for /metrics. A phase not run in this process
// reports every item missing.
type storeCheckGauges struct {
	mu      sync.Mutex
	copies  int
	results map[string]telemetry.CheckResult
}

// registerStoreCheckGauges registers the store check's gauges; with no registry it answers nil, and
// runEventStore then runs no check.
func registerStoreCheckGauges(registry *metrics.Registry, copies int) *storeCheckGauges {
	if registry == nil {
		return nil
	}
	gauges := &storeCheckGauges{copies: max(copies, 1), results: map[string]telemetry.CheckResult{}}
	registry.NewGaugeGroupFunc([]metrics.GaugeFamily{
		{Name: storeCheckOutcomeMetric, Help: "The outcome of each item of the worker's check of each copy of the event store, one-hot over state (missing, partial, unavailable, unknown, stale, fail, pass)."},
		{Name: storeCheckDifferencesMetric, Help: "How many differences of each kind the worker's check of the event store counted in each item of each copy."},
		{Name: storeCheckCoverageMetric, Help: "The share of each item's reads, 0 to 1, that the worker's check of the event store completed on each copy."},
		{Name: storeCheckMeasureMetric, Help: "Each measure the worker's check of the event store read beside its counts: replication queue age and delay in seconds, the rewrite's parts to do."},
		{Name: storeCheckCodeMetric, Help: "The ClickHouse exception code of the first refused read of each item of the worker's check of the event store, 0 for none."},
		{Name: storeCheckDurationMetric, Help: "How long the last run of each phase of the worker's check of the event store read each copy, in seconds."},
		{Name: storeCheckCompletedMetric, Help: "When the last run of each phase of the worker's check of the event store ended on each copy, in Unix seconds; 0 before its first."},
		{Name: storeCheckControlMetric, Help: "1 where the done phase's visibility control held: Dispatch's snapshot and each copy read hold projects, and at least one matched on each; else 0."},
	}, gauges.samples)
	return gauges
}

func (g *storeCheckGauges) publish(phase string, result telemetry.CheckResult) {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.results[phase] = result
}

func (g *storeCheckGauges) samples() [][]metrics.GaugeSample {
	g.mu.Lock()
	defer g.mu.Unlock()
	families := make([][]metrics.GaugeSample, 8)
	sample := func(family int, value float64, labels ...[2]string) {
		families[family] = append(families[family], metrics.GaugeSample{Labels: labels, FloatValue: value})
	}
	for _, phase := range telemetry.CheckPhases {
		result, ran := g.results[phase]
		for ordinal := range g.copies {
			copyLabel := strconv.Itoa(ordinal)
			var copyResult telemetry.CheckCopy
			if ran && ordinal < len(result.Copies) {
				copyResult = result.Copies[ordinal]
			}
			for _, item := range telemetry.CheckCopyItems(phase, ordinal, g.copies) {
				got, ok := copyResult.Items[item]
				if !ok {
					got = telemetry.CheckItem{State: telemetry.CheckMissing}
				}
				base := [][2]string{{"phase", phase}, {"copy", copyLabel}, {"item", item}}
				for _, state := range telemetry.CheckStates {
					value := 0.0
					if got.State == state {
						value = 1
					}
					sample(0, value, append(base, [2]string{"state", state})...)
				}
				for _, kind := range telemetry.CheckItemKinds[item] {
					sample(1, got.Differences[kind], append(base, [2]string{"kind", kind})...)
				}
				sample(2, got.Coverage, base...)
				for _, measure := range telemetry.CheckItemMeasures[item] {
					sample(3, got.Measures[measure], append(base, [2]string{"measure", measure})...)
				}
				sample(4, float64(got.Code), base...)
			}
			completed := 0.0
			if !copyResult.Completed.IsZero() {
				completed = float64(copyResult.Completed.UnixMilli()) / 1000
			}
			sample(5, copyResult.Duration.Seconds(), [2]string{"phase", phase}, [2]string{"copy", copyLabel})
			sample(6, completed, [2]string{"phase", phase}, [2]string{"copy", copyLabel})
		}
		control := 0.0
		if ran && result.Control {
			control = 1
		}
		sample(7, control, [2]string{"phase", phase})
	}
	return families
}
