// Package metricstest observes production metric registries in daemon tests.
package metricstest

import (
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/metrics"
)

// LockObserver counts the ends of holds for one label alongside its real series.
type LockObserver struct {
	*metrics.Registry
	label string
	holds atomic.Int64
}

func NewLockObserver(project, label string) *LockObserver {
	return &LockObserver{Registry: metrics.New(project, metrics.BuildInfo{}, metrics.Sets{}), label: label}
}

func (o *LockObserver) LockHeld(label string, held time.Duration) {
	if label == o.label {
		o.holds.Add(1)
	}
	o.Registry.LockHeld(label, held)
}

type LockSample struct {
	Wait, Hold      float64 // seconds
	Takes, Refusals float64
	Ended           int64
}

func (o *LockObserver) Sample(t testing.TB) LockSample {
	t.Helper()
	w := httptest.NewRecorder()
	o.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	body := w.Body.String()
	labels := `{lock=` + strconv.Quote(o.label) + `,project=` + strconv.Quote(o.Project()) + `} `
	read := func(family string) float64 {
		for line := range strings.SplitSeq(body, "\n") {
			if value, ok := strings.CutPrefix(line, family+labels); ok {
				n, err := strconv.ParseFloat(value, 64)
				if err != nil {
					t.Fatalf("parse %s sample for %s: %v", family, o.label, err)
				}
				return n
			}
		}
		t.Fatalf("missing %s sample for %s", family, o.label)
		return 0
	}
	return LockSample{
		Wait: read("legion_lock_wait_seconds_total"), Hold: read("legion_lock_hold_seconds_total"),
		Takes: read("legion_lock_takes_total"), Refusals: read("legion_lock_refusals_total"), Ended: o.holds.Load(),
	}
}

// AssertBlockedGrowth measures the counter twice while the same blocker holds
// the lock. It leaves one more interval unsampled for acquisition to record.
func (o *LockObserver) AssertBlockedGrowth(t testing.TB, delay time.Duration, blocked func() bool, takes float64, ended int64) LockSample {
	t.Helper()
	if !blocked() {
		t.Fatalf("%s: the waiter was not blocked at the first sample", o.label)
	}
	o.SampleLockWaits()
	first := o.AssertCounts(t, takes, ended)
	time.Sleep(delay)
	if !blocked() {
		t.Fatalf("%s: the waiter stopped blocking before release", o.label)
	}
	o.SampleLockWaits()
	second := o.AssertCounts(t, takes, ended)
	if second.Wait-first.Wait < delay.Seconds() || second.Hold != first.Hold {
		t.Fatalf("%s while blocked: wait grew from %g to %g seconds, hold from %g to %g; want at least %s of wait and no new hold", o.label, first.Wait, second.Wait, first.Hold, second.Hold, delay)
	}
	time.Sleep(delay)
	if !blocked() {
		t.Fatalf("%s: the waiter stopped blocking after the last sample", o.label)
	}
	return second
}

// AssertWaitOnTake checks the unsampled interval without sampling again.
func (o *LockObserver) AssertWaitOnTake(t testing.TB, before LockSample, delay time.Duration, takes float64, ended int64) LockSample {
	t.Helper()
	open := o.AssertCounts(t, takes, ended)
	if open.Wait-before.Wait < delay.Seconds() {
		t.Fatalf("%s at acquisition: wait grew from %g to %g seconds after the last sample, want at least %s of growth", o.label, before.Wait, open.Wait, delay)
	}
	return open
}

func (o *LockObserver) AssertCounts(t testing.TB, takes float64, ended int64) LockSample {
	t.Helper()
	sample := o.Sample(t)
	if sample.Takes != takes || sample.Ended != ended {
		t.Fatalf("%s: takes=%g ended holds=%d, want %g takes and %d ended holds", o.label, sample.Takes, sample.Ended, takes, ended)
	}
	return sample
}
