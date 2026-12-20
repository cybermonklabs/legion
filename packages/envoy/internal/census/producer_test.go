package census

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
)

// memoryStore keeps the clock and state as the bucket would, refusing a state write whose clock
// revision is not the current one. No write deletes a record.
type memoryStore struct {
	clock    clockEntry
	marks    map[string]storedMark
	writes   map[string]int
	age      time.Duration
	refuse   bool
	putError error
	afterPut func()
	// clockFails answers the next clock write with an error; clockLands says that write still
	// landed, its answer lost.
	clockFails, clockLands bool
}

func (s *memoryStore) readClock(context.Context) (clockEntry, error) { return s.clock, nil }

func (s *memoryStore) writeClock(_ context.Context, expected uint64, record clockRecord) (clockEntry, error) {
	if expected != s.clock.Revision {
		return clockEntry{}, errFenced
	}
	if s.clockFails {
		s.clockFails = false
		if s.clockLands {
			s.clock = clockEntry{Record: record, Stored: time.Now(), Revision: s.clock.Revision + 1}
		}
		return clockEntry{}, errors.New("the clock write's answer was lost")
	}
	s.clock = clockEntry{Record: record, Stored: time.Now(), Revision: s.clock.Revision + 1}
	return s.clock, nil
}
func (s *memoryStore) load(context.Context) (map[string]storedMark, error) {
	out := make(map[string]storedMark, len(s.marks))
	for key, mark := range s.marks {
		out[key] = mark
	}
	return out, nil
}

func (s *memoryStore) put(_ context.Context, revision uint64, key string, record absenceRecord) error {
	if revision != s.clock.Revision {
		return errFenced
	}
	if s.refuse {
		return errStoreBound
	}
	if s.putError != nil {
		return s.putError
	}
	s.marks[key] = storedMark{Record: record, Written: time.Now()}
	s.writes[key]++
	if s.afterPut != nil {
		s.afterPut()
	}
	return nil
}

func (s *memoryStore) maxAge() time.Duration { return s.age }

type memorySource struct {
	observation continuity
	known       sessions
}

func (s *memorySource) observe(context.Context) (continuity, error) { return s.observation, nil }
func (s *memorySource) visit(yield func(string, session.Registration, time.Time)) {
	s.known.visit(yield)
}
func (s *memorySource) writesSince(start int64, machine func(string)) bool {
	older := false
	for _, row := range s.known {
		if row.updated != 0 && row.updated >= start/int64(time.Millisecond) {
			machine(row.machine)
			older = older || row.updated != row.writtenAt
		}
	}
	return older
}
func (*memorySource) liveWindow() time.Duration { return 5 * time.Minute }

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

var machines = []string{"envoy-hub", "gke"}

func newMemoryProducer(t *testing.T) (*Producer, *memoryStore, *memorySource, *metrics.Registry) {
	t.Helper()
	met := metrics.New()
	p := New(met, quietLog(), Config{Enabled: true, Machines: machines})
	store := &memoryStore{marks: make(map[string]storedMark), writes: make(map[string]int)}
	source := &memorySource{observation: continuity{Sessions: 1, Known: 1, CaughtUp: true}, known: sessions{"quiet": {}}}
	p.store, p.source = store, source
	return p, store, source, met
}

func scrape(met *metrics.Registry) string {
	recorder := httptest.NewRecorder()
	met.Handler().ServeHTTP(recorder, httptest.NewRequest("GET", "/metrics", nil))
	return recorder.Body.String()
}

// steps steps p n times, each after the bubble's clock moves by every. synctest.Sleep moves the
// bubble's clock and then waits until every other goroutine of the bubble is blocked; that wait
// panics outside a bubble, so a call outside synctest.Test fails.
func steps(p *Producer, n int, every time.Duration) {
	for range n {
		synctest.Sleep(every)
		p.step(context.Background())
	}
}

func TestWriteRefusalPausesClockAndKeepsReportIncomplete(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, store, source, met := newMemoryProducer(t)
		source.known = sessions{"active": {token: token("a")}}
		store.refuse = true
		p.step(t.Context())
		steps(p, 1, stepEvery(Tick))
		if observed, _, _ := store.clock.totals(); observed != 0 {
			t.Fatal("an unresolved state write credited clock")
		}
		body := scrape(met)
		if strings.Contains(body, "envoy_absence_census_complete 1\n") || !strings.Contains(body, "envoy_absence_census_write_refused_total 2\n") {
			t.Fatalf("refused-write metrics:\n%s", body)
		}
		store.refuse = false
		steps(p, 1, stepEvery(Tick))
		if len(store.marks) != 1 {
			t.Fatal("recovery dropped the unsettled state write")
		}
		steps(p, 1, stepEvery(Tick))
		if observed, _, _ := store.clock.totals(); observed != uint64(stepEvery(Tick)) {
			t.Fatalf("observed %s after recovery, want one settled interval", time.Duration(observed))
		}
	})
}

func TestFollowingGapAndRecoveryDoNotCreditTheOutage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, store, source, _ := newMemoryProducer(t)
		p.step(t.Context())
		steps(p, 1, stepEvery(Tick))
		before, _, _ := store.clock.totals()
		if before != uint64(stepEvery(Tick)) {
			t.Fatalf("a continuous interval credited %s", time.Duration(before))
		}
		source.observation.Sessions++
		steps(p, 1, stepEvery(Tick))
		if after, _, _ := store.clock.totals(); after != before {
			t.Fatal("a disconnect and reconnect between samples credited clock")
		}
		source.observation.CaughtUp = false
		steps(p, 1, stepEvery(Tick))
		source.observation.CaughtUp = true
		steps(p, 1, stepEvery(Tick))
		if after, _, _ := store.clock.totals(); after != before {
			t.Fatal("the stale grace or the recovery interval credited clock")
		}
	})
}

// A takeover after an outage longer than two hours keeps every absent session in the count and
// credits none of the outage.
func TestATakeoverAfterALongOutageKeepsEveryAbsenceAndAddsNoTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		first, store, source, _ := newMemoryProducer(t)
		source.known = sessions{"left": {token: token("a")}, "never registered": {}}
		first.step(t.Context())
		steps(first, 20, stepEvery(Tick))
		observedBefore, _, _ := store.clock.totals()
		time.Sleep(2*time.Hour + time.Minute)
		secondMetrics := metrics.New()
		second := New(secondMetrics, quietLog(), Config{Enabled: true, Machines: machines})
		second.store, second.source = store, source
		second.step(t.Context())
		steps(second, takeoverTicks+1, Tick)
		observed, _, _ := store.clock.totals()
		if observed > observedBefore+uint64(Tick) {
			t.Fatalf("the outage credited %s", time.Duration(observed-observedBefore))
		}
		body := scrape(secondMetrics)
		if !strings.Contains(body, "envoy_absence_census_owner 1\n") || !strings.Contains(body, "envoy_absence_census_absent_sessions 2\n") {
			t.Fatalf("after the takeover:\n%s", body)
		}
	})
}

// An owner that stops writing, with nothing refusing it, stops exporting within one tick.
func TestADeposedOwnerNeverRefusedStopsExportingWithinOneTick(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, _, _, met := newMemoryProducer(t)
		p.step(t.Context())
		if body := scrape(met); !strings.Contains(body, "envoy_absence_census_owner 1\n") {
			t.Fatalf("the owner does not export:\n%s", body)
		}
		time.Sleep(Tick)
		body := scrape(met)
		if !strings.Contains(body, "envoy_absence_census_owner 0\n") || strings.Contains(body, "\nenvoy_absence_census_known_sessions ") {
			t.Fatalf("a stalled owner still exports a tick after its last write:\n%s", body)
		}
	})
}

// A registry write in the window by a build that does not stamp written_at starts the window
// again, and says why.
func TestARollbackInsideTheWindowRestartsIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, store, source, met := newMemoryProducer(t)
		p.step(t.Context())
		steps(p, 10, stepEvery(Tick))
		firstStart := store.clock.Record.Start
		if firstStart == 0 {
			_, _, firstStart = store.clock.totals()
		}
		written := time.Now().UnixMilli()
		source.known = sessions{"quiet": {token: token("a"), updated: written, writtenAt: written - 90_000}}
		steps(p, 2, stepEvery(Tick))
		observed, _, start := store.clock.totals()
		if start == firstStart || observed > uint64(stepEvery(Tick)) {
			t.Fatalf("the window did not start again: start %d (was %d), observed %s", start, firstStart, time.Duration(observed))
		}
		if body := scrape(met); !strings.Contains(body, `envoy_absence_census_window_start_cause{cause="older_build_write"} 1`) {
			t.Fatalf("the restart's cause is not reported:\n%s", body)
		}
	})
}

// A clock its owner did not write last, as a restore of the bucket leaves, starts the window again.
func TestAReplacedClockRestartsTheWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, store, _, met := newMemoryProducer(t)
		p.step(t.Context())
		steps(p, 5, stepEvery(Tick))
		restored := store.clock
		steps(p, 5, stepEvery(Tick))
		_, _, before := store.clock.totals()
		restored.Revision = store.clock.Revision + 1
		store.clock = restored
		steps(p, 1, stepEvery(Tick))
		observed, _, start := store.clock.totals()
		if start == before || observed != 0 {
			t.Fatalf("a restored clock did not start the window again: start %d (was %d), observed %s", start, before, time.Duration(observed))
		}
		if body := scrape(met); !strings.Contains(body, `envoy_absence_census_window_start_cause{cause="clock_replaced"} 1`) {
			t.Fatalf("the restart's cause is not reported:\n%s", body)
		}
	})
}

// A restore of a snapshot taken before the owner's process restarted puts back a clock in a
// former process's name. The live owner reads it within its lease, before any contender could
// have taken the clock over, so it starts the window again rather than taking the restored
// window over once the lease has passed.
func TestARestoredClockOfAnEarlierOwnerProcessRestartsTheWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		first, store, source, _ := newMemoryProducer(t)
		first.step(t.Context())
		steps(first, 5, stepEvery(Tick))
		snapshot := store.clock
		_, _, restoredStart := snapshot.totals()
		secondMetrics := metrics.New()
		second := New(secondMetrics, quietLog(), Config{Enabled: true, Machines: machines})
		second.store, second.source = store, source
		second.step(t.Context())
		steps(second, takeoverTicks+1, Tick)
		steps(second, 3, stepEvery(Tick))
		if _, _, start := store.clock.totals(); store.clock.Record.Owner != second.owner || start != restoredStart {
			t.Fatal("the restarted process did not take the window over")
		}
		snapshot.Revision = store.clock.Revision + 1
		store.clock = snapshot
		steps(second, takeoverTicks+1, Tick)
		if _, _, start := store.clock.totals(); store.clock.Record.Owner != second.owner || start == restoredStart {
			t.Fatalf("after the restore the clock is owned by %s from window start %d; the restored window started at %d", store.clock.Record.Owner, start, restoredStart)
		}
		if body := scrape(secondMetrics); !strings.Contains(body, `envoy_absence_census_window_start_cause{cause="clock_replaced"} 1`) {
			t.Fatalf("the restart's cause is not reported:\n%s", body)
		}
	})
}

// After a clock write whose answer was lost, the clock the owner reads must be its last
// confirmed write or the write it attempted; any other record starts the window again.
func TestAClockWriteOfUnknownOutcomeAcceptsOnlyItsTwoPossibleRecords(t *testing.T) {
	for _, row := range []struct {
		name        string
		lands       bool
		replace     bool
		wantRestart bool
	}{
		{"the write did not land", false, false, false},
		{"the write landed", true, false, false},
		{"another record stands", false, true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p, store, _, met := newMemoryProducer(t)
				p.step(t.Context())
				steps(p, 3, stepEvery(Tick))
				earlier := store.clock
				steps(p, 3, stepEvery(Tick))
				_, _, before := store.clock.totals()
				store.clockFails, store.clockLands = true, row.lands
				steps(p, 1, stepEvery(Tick))
				if row.replace {
					earlier.Revision = store.clock.Revision + 1
					store.clock = earlier
				}
				steps(p, 1, stepEvery(Tick))
				_, _, after := store.clock.totals()
				restarted := after != before
				if restarted != row.wantRestart {
					t.Fatalf("window restarted %v, want %v (start %d, was %d)", restarted, row.wantRestart, after, before)
				}
				if want := map[bool]string{true: "clock_replaced", false: "first"}[row.wantRestart]; !strings.Contains(scrape(met), `envoy_absence_census_window_start_cause{cause="`+want+`"} 1`) {
					t.Fatalf("the window's cause is not %s:\n%s", want, scrape(met))
				}
			})
		})
	}
}

func TestCompleteRequiresSeventyTwoObservedHoursAndOnlyConfiguredMachines(t *testing.T) {
	for _, row := range []struct {
		machine  string
		complete string
	}{{"gke", "1"}, {"laptop", "0"}} {
		t.Run(row.machine, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p, _, source, met := newMemoryProducer(t)
				source.known = sessions{"s": {token: token("a")}}
				p.step(t.Context())
				written := time.Now().UnixMilli()
				source.known = sessions{"s": {token: token("b"), machine: row.machine, updated: written, writtenAt: written}}
				every := stepEvery(Tick)
				steps(p, int(Window/every)-1, every)
				if body := scrape(met); !strings.Contains(body, "envoy_absence_census_complete 0\n") {
					t.Fatalf("complete before 72 observed hours:\n%s", body)
				}
				steps(p, 2, every)
				body := scrape(met)
				if !strings.Contains(body, "envoy_absence_census_complete "+row.complete+"\n") {
					t.Fatalf("after 72 observed hours with machine %s:\n%s", row.machine, body)
				}
				if row.machine == "gke" && !strings.Contains(body, `envoy_absence_census_registering_machine{machine="gke"} 1`) {
					t.Fatalf("the configured machine is not reported:\n%s", body)
				}
			})
		})
	}
}

func TestStateIsRefreshedBeforeHalfTheBucketAge(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, store, source, _ := newMemoryProducer(t)
		source.known = sessions{"active": {token: token("a")}}
		store.age = 2 * time.Hour
		p.step(t.Context())
		key := sessionKey("active")
		every := stepEvery(Tick)
		// The session is first absent at the first step past the live window, and its absence is
		// written again once half the bucket's age has passed since that write.
		absentAt := int(5*time.Minute/every) + 1
		steps(p, absentAt+int(time.Hour/every)-1, every)
		if store.writes[key] != 2 {
			t.Fatalf("state written %d times before half the bucket age, want its activity and its absence", store.writes[key])
		}
		steps(p, 1, every)
		if store.writes[key] != 3 {
			t.Fatalf("state written %d times at half the bucket age, want a refresh", store.writes[key])
		}
	})
}

func TestADisabledCensusWritesNothingAndExportsNoAggregate(t *testing.T) {
	t.Parallel()
	met := metrics.New()
	p := New(met, quietLog(), Config{})
	store := &memoryStore{}
	p.store = store
	p.Run(t.Context(), nil, nil)
	if store.clock.Revision != 0 || len(store.marks) != 0 {
		t.Fatal("a disabled census wrote to the store")
	}
	body := scrape(met)
	if !strings.Contains(body, "envoy_absence_census_owner 0\n") {
		t.Fatalf("a disabled census's metrics:\n%s", body)
	}
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "envoy_absence_census_") &&
			!strings.HasPrefix(line, "envoy_absence_census_owner ") &&
			!strings.HasPrefix(line, "envoy_absence_census_write_refused_total ") &&
			!strings.HasPrefix(line, "envoy_absence_census_records_refused_total ") {
			t.Fatalf("a disabled census exported an aggregate: %s", line)
		}
	}
}
