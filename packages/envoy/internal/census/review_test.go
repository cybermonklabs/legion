package census

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

func TestAFirstRegistrationFromAnotherMachineKeepsTheWindowIncomplete(t *testing.T) {
	for _, takeover := range []bool{false, true} {
		t.Run(map[bool]string{false: "owner", true: "takeover"}[takeover], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p, store, source, met := newMemoryProducer(t)
				p.step(t.Context())
				time.Sleep(time.Second)
				written := time.Now().UnixMilli()
				source.known["third"] = knownSession{token: token("b"), machine: "laptop", updated: written, writtenAt: written, knownWritten: time.Now()}
				if takeover {
					met = metrics.New()
					p = New(met, quietLog(), Config{Enabled: true, Machines: machines})
					p.store, p.source = store, source
					p.step(t.Context())
					steps(p, takeoverTicks+1, Tick)
				}
				steps(p, int(Window/stepEvery(Tick))+1, stepEvery(Tick))
				body := scrape(met)
				if !strings.Contains(body, "envoy_absence_census_unexpected_machine 1\n") || !strings.Contains(body, "envoy_absence_census_complete 0\n") {
					t.Fatalf("a one-time registration through a third machine was lost:\n%s", body)
				}
			})
		})
	}
}

func TestMachineFactsPrecedeStateWritesAndSurviveAnOwnerStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		first, store, source, _ := newMemoryProducer(t)
		first.step(t.Context())
		time.Sleep(time.Second)
		written := time.Now().UnixMilli()
		source.known["third"] = knownSession{token: token("a"), machine: "laptop", updated: written, writtenAt: written, knownWritten: time.Now()}
		store.afterPut = func() {
			if !store.clock.Record.Unexpected {
				t.Fatal("a session state was written before its machine fact reached the clock")
			}
		}
		for range 2 {
			steps(first, 1, stepEvery(Tick))
			if _, stored := store.marks[sessionKey("third")]; stored {
				break
			}
		}
		if _, stored := store.marks[sessionKey("third")]; !stored {
			t.Fatal("the first owner never settled the session state")
		}
		store.afterPut = nil
		freshSource := &memorySource{observation: source.observation, known: sessions{"quiet": {}, "third": {knownWritten: source.known["third"].knownWritten}}}
		met := metrics.New()
		second := New(met, quietLog(), Config{Enabled: true, Machines: machines})
		second.store, second.source = store, freshSource
		second.step(t.Context())
		steps(second, takeoverTicks+1, Tick)
		steps(second, int(Window/stepEvery(Tick))+1, stepEvery(Tick))
		if body := scrape(met); !strings.Contains(body, "envoy_absence_census_unexpected_machine 1\n") || !strings.Contains(body, "envoy_absence_census_complete 0\n") {
			t.Fatalf("an owner stop lost the persisted machine fact:\n%s", body)
		}
	})
}

func TestAnUncertainWritePausesWithoutCountingABoundRefusal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, store, source, met := newMemoryProducer(t)
		p.step(t.Context())
		source.known["active"] = knownSession{token: token("a")}
		store.putError = context.DeadlineExceeded
		steps(p, 2, stepEvery(Tick))
		if observed, _, _ := store.clock.totals(); observed != uint64(stepEvery(Tick)) {
			t.Fatalf("an uncertain state write credited another interval: %s", time.Duration(observed))
		}
		if body := scrape(met); !strings.Contains(body, "envoy_absence_census_write_refused_total 0\n") {
			t.Fatalf("an uncertain write was counted as a bound refusal:\n%s", body)
		}
		store.putError = nil
		store.clockFails = true
		steps(p, 1, stepEvery(Tick))
		if body := scrape(met); !strings.Contains(body, "envoy_absence_census_write_refused_total 0\n") {
			t.Fatalf("an uncertain clock write was counted as a bound refusal:\n%s", body)
		}
	})
}

func TestAnUnsettledPassNeverRelabelsAPreviousCapture(t *testing.T) {
	for _, failure := range []string{"observation", "state write", "window restart"} {
		t.Run(failure, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p, store, source, _ := newMemoryProducer(t)
				p.step(t.Context())
				before, present := p.current()
				if !present {
					t.Fatal("the first pass published no capture")
				}
				switch failure {
				case "observation":
					source.observation.CaughtUp = false
				case "state write":
					source.known["new"] = knownSession{token: token("a")}
					store.putError = context.DeadlineExceeded
				case "window restart":
					p.startAgain(causeClockReplaced)
					source.known["new"] = knownSession{token: token("b")}
					store.putError = context.DeadlineExceeded
				}
				steps(p, 1, stepEvery(Tick))
				if after, present := p.current(); present {
					if after.capture != before.capture || after.start != before.start || after.absent != before.absent || after.known != before.known || after.observed != before.observed || after.paused != before.paused || after.complete {
						t.Fatalf("an unsettled pass mixed captures: before %+v, after %+v", before, after)
					}
				}
				time.Sleep(Tick)
				if _, present := p.current(); present {
					t.Fatal("a stalled owner kept the old capture past its freshness limit")
				}
			})
		})
	}
}

func TestATakeoverKeepsMachineFactsOnlyFromTheCurrentWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, store, source, _ := newMemoryProducer(t)
		p.step(t.Context())
		time.Sleep(time.Second)
		written := time.Now().UnixMilli()
		source.known["third"] = knownSession{token: token("a"), machine: "laptop", updated: written, writtenAt: written}
		p.step(t.Context())
		if !store.clock.Record.Unexpected {
			t.Fatal("the first window did not record its unexpected machine")
		}
		time.Sleep((takeoverTicks + 1) * Tick)
		start := time.Now()
		store.clock = clockEntry{Record: clockRecord{Version: 1, Owner: token("f"), Start: start.UnixNano(), Cause: causeOlderBuild}, Stored: start, Revision: store.clock.Revision + 1}
		p.step(t.Context())
		steps(p, takeoverTicks+1, Tick)
		if store.clock.Record.Owner != p.owner || store.clock.Record.Unexpected {
			t.Fatalf("a takeover carried an earlier window's machine facts into %+v", store.clock.Record)
		}
	})
}
