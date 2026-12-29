package api

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

func awaitHorizonTick(t *testing.T, horizonClock *clocktest.Fake, start, at time.Time) {
	t.Helper()
	horizonClock.Set(at)
	next := start.Add((at.Sub(start)/horizonObserveEvery + 1) * horizonObserveEvery)
	horizonClock.AwaitArmedAt(t, "the horizon's next observation, armed once the one before "+at.Format(time.TimeOnly)+" returned", next)
}

// The horizon's lag is the age of its oldest observation not yet proven, which an event write
// older than that observation holds: the server observes its horizon every horizonObserveEvery,
// so with an event insert held open and a later event committed, the observation at the first
// tick waits, and 11 s later on the horizon's clock the gauge reads 11, past 10. Once the insert
// commits, the next tick's observation proves it and the gauge reads 0, with no reader of the
// event log observing, and it stays 0 on the idle process at the ticks after.
func TestHorizonLagRisesWhileAnOlderWriterHoldsAndClears(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	horizonClock := clocktest.New(start)
	registry := metrics.New()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{metrics: registry, horizonClock: horizonClock})
	served.background().StartHorizonObserver()
	lag := func() int64 {
		t.Helper()
		read, ok := gaugeOf(t, registry, horizonLagSeconds, "")
		if !ok {
			t.Fatalf("the scrape holds no %s sample", horizonLagSeconds)
		}
		return read
	}
	horizonClock.AwaitArmedAt(t, "the horizon's first observation", start.Add(horizonObserveEvery))
	issue := createPlainIssue(t, handler, "TEST")
	if read := lag(); read != 0 {
		t.Fatalf("before any observation the lag reads %d, want 0", read)
	}

	_, release := holdEventInsert(t, database)
	renameIssue(t, handler, issue, "Renamed while an older event insert is open")
	held := start.Add(horizonObserveEvery)
	awaitHorizonTick(t, horizonClock, start, held)
	awaitHorizonTick(t, horizonClock, start, held.Add(11*time.Second))
	if read := lag(); read <= 10 {
		t.Fatalf("11 s after the observation an open event insert held, the lag reads %d, want more than 10", read)
	}

	release()
	next := held.Add(11*time.Second + horizonObserveEvery)
	awaitHorizonTick(t, horizonClock, start, next)
	if read := lag(); read != 0 {
		t.Fatalf("at the first observation after the insert committed the lag reads %d, want 0", read)
	}
	for tick := range 2 {
		awaitHorizonTick(t, horizonClock, start, next.Add(time.Duration(tick+1)*horizonObserveEvery))
		if read := lag(); read != 0 {
			t.Fatalf("at idle observation %d the lag reads %d, want 0", tick+1, read)
		}
	}
}
