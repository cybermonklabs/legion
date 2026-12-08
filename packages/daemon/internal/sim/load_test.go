package sim

import (
	"fmt"
	"math"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/signals"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// Seven flights produce 17 tokens in each full minute at rate 17/7. The
// floating-point product can fall just below 17, but the integer count is 17
// and equality binds. The eighth issue arrives at 10:15 under a cap of eight.
func providerLoadFixture(t *testing.T, finish string) window.Window {
	t.Helper()
	var issues []*window.Issue
	for number := 1; number <= 7; number++ {
		issues = append(issues, fixtureIssue(t, fmt.Sprintf("ACME-%d", number), "10:00",
			work(t, phase.Planning, "10:00", finish)))
	}
	issues = append(issues, fixtureIssue(t, "ACME-8", "10:15", work(t, phase.Planning, "10:15", "11:15")))
	w := fixtureWindow(t, 8, issues...)
	w.From, w.To, w.TickInterval = at(t, "10:00"), at(t, "13:00"), 0
	w.Signals.Recorded = recordedSpans(t, signals.Provider)
	addProviderLimits(&w, at(t, "09:59"), w.To, 17)
	return w
}

func addProviderLimits(w *window.Window, from, to time.Time, limit int64) {
	for minute := from; minute.Before(to); minute = minute.Add(time.Minute) {
		w.Signals.Provider = append(w.Signals.Provider, window.ProviderMinute{Minute: minute, Limit: &limit})
	}
}

func TestModeledProviderUsesCompleteMinutesAndExactLimitsWithoutTicks(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, finish, limit, start string
	}{
		// At 10:30 the previous whole minute still has 17 tokens. The first
		// empty minute, 10:30, is read at 10:31, not at the finish itself.
		{"exact equality", "10:30", "1", "10:31"},
		// The seven flights last 24 seconds into minute 10:30, producing
		// 6.8 tokens, rounded to 7. This still exceeds 0.4 * 17, so the
		// empty minute 10:31 releases at 10:32. Dropping the known partial
		// minute would release at 10:31.
		{"a partial minute remains binding", "10:30:24", "0.4", "10:32"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := providerLoadFixture(t, row.finish)
			opts := Options{Admission: "main+cap=8+signals=ceiling+limit.provider=" + row.limit,
				Merge: "recorded", Priority: "rank", Seed: 1, Load: &LoadModel{Tokens: 17.0 / 7}}
			got := runFixture(t, w, opts).Issues["ACME-8"]
			if !got.FirstStart.Equal(at(t, row.start)) || !got.Done.Equal(at(t, row.start).Add(time.Hour)) {
				t.Errorf("the held issue ran as %s; want start %s and one hour of work", showIssue(got), row.start)
			}
			// Replay sees zero recorded tokens, not fitted exposure.
			opts.Load = nil
			if replay := runFixture(t, w, opts).Issues["ACME-8"].FirstStart; !replay.Equal(at(t, "10:15")) {
				t.Errorf("replay started at %s; want recorded zero tokens to admit at 10:15", clock(replay))
			}
		})
	}
}

func TestModeledSignalsWithMissingCoverageOrProviderLimitsDoNotHoldStarts(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"coverage", "limit", "minute", "kills coverage"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			w := providerLoadFixture(t, "10:30")
			model := LoadModel{Tokens: 17.0 / 7}
			admission := "main+cap=8+signals=ceiling+limit.provider=1"
			switch kind {
			case "coverage":
				w.Signals.Recorded = nil
			case "limit":
				for i := range w.Signals.Provider {
					w.Signals.Provider[i].Limit = nil
				}
			case "minute":
				w.Signals.Provider = nil
			case "kills coverage":
				admission = "main+cap=8+signals=ceiling+limit.kills=1"
				model = LoadModel{Kills: 360}
			}
			got := runFixture(t, w, Options{Admission: admission, Merge: "recorded", Priority: "rank", Seed: 1, Load: &model})
			if started := got.Issues["ACME-8"].FirstStart; !started.Equal(at(t, "10:15")) {
				t.Errorf("with missing %s the issue starts at %s; want 10:15", kind, clock(started))
			}
		})
	}
}

func TestModeledLoadKeepsOnlyPreWindowSignalState(t *testing.T) {
	t.Parallel()
	t.Run("only earlier kills seed the rolling count", func(t *testing.T) {
		t.Parallel()
		w := fixtureWindow(t, 1, fixtureIssue(t, "ACME-1", "08:10", work(t, phase.Planning, "08:10", "09:10")))
		w.TickInterval = 0
		w.Signals.Recorded = recordedSpans(t, signals.Kills)
		w.Signals.Kills = []window.GuardKill{{At: at(t, "07:45")}, {At: w.From}, {At: at(t, "08:15")}}
		opts := Options{Admission: "main+cap=1+signals=ceiling+limit.kills=1", Merge: "recorded", Priority: "rank", Seed: 1,
			Load: &LoadModel{}}
		if started := runFixture(t, w, opts).Issues["ACME-1"].FirstStart; !started.Equal(at(t, "08:45")) {
			t.Errorf("zero-rate modeled start is %s; want 08:45, one hour after the only pre-window kill", clock(started))
		}
		opts.Load = nil
		if started := runFixture(t, w, opts).Issues["ACME-1"].FirstStart; !started.Equal(at(t, "09:15")) {
			t.Errorf("recorded replay starts at %s; want 09:15 after all recorded kills expire", clock(started))
		}
	})
	t.Run("a straddling minute combines recorded prefix and simulated suffix flight", func(t *testing.T) {
		t.Parallel()
		one := fixtureIssue(t, "ACME-1", "07:00", work(t, phase.Planning, "07:00", "08:00:45"))
		two := fixtureIssue(t, "ACME-2", "08:01", work(t, phase.Planning, "08:01", "09:01"))
		w := fixtureWindow(t, 2, one, two)
		w.From, w.To, w.TickInterval = at(t, "08:00:30"), at(t, "10:00"), 0
		w.Signals.Recorded = map[string][]window.Span{signals.Provider: {{From: at(t, "07:00"), To: w.To}}}
		addProviderLimits(&w, at(t, "07:59"), w.To, 100)
		// Zero held-out tokens cannot supply the 30-second prefix. Fitted
		// rate 100 times (30 recorded + 15 simulated) seconds gives 75.
		r, err := prepare(w, Options{Admission: "main+cap=2+signals=ceiling+limit.provider=0.75",
			Merge: "recorded", Priority: "rank", Seed: 1, Load: &LoadModel{Tokens: 100}})
		if err != nil {
			t.Fatal(err)
		}
		r.loop()
		if got := signals.ProviderAt(r.signals.series, at(t, "08:01")); !got.Recorded || got.Value != 0.75 {
			t.Errorf("straddling-minute reading is %+v; want recorded 0.75 from 75 fitted tokens", got)
		}
		if started := r.issues[two.Key].firstStart; !started.Equal(at(t, "08:02")) {
			t.Errorf("the prefix-held issue starts at %s; want 08:02 after the empty minute 08:01", clock(started))
		}
	})
	t.Run("a whole earlier minute keeps recorded tokens", func(t *testing.T) {
		t.Parallel()
		w := fixtureWindow(t, 1, fixtureIssue(t, "ACME-1", "08:00:45", work(t, phase.Planning, "08:00:45", "09:00:45")))
		w.From, w.TickInterval = at(t, "08:00:30"), 0
		w.Signals.Recorded = map[string][]window.Span{signals.Provider: {{From: at(t, "07:00"), To: w.To}}}
		addProviderLimits(&w, at(t, "07:59"), w.To, 100)
		w.Signals.Provider[0].Uncached = 100
		got := runFixture(t, w, Options{Admission: "main+cap=1+signals=ceiling+limit.provider=1",
			Merge: "recorded", Priority: "rank", Seed: 1, Load: &LoadModel{}})
		if started := got.Issues["ACME-1"].FirstStart; !started.Equal(at(t, "08:01")) {
			t.Errorf("initial recorded-minute start is %s; want 08:01, when the modeled zero minute replaces it", clock(started))
		}
	})
}

// Exposure is 2 * 10 minutes + 0 * 10 + 4 * 15 + 1 * 25 = 105
// issue-minutes, or 1.75 issue-hours. Neither a no-flight interval nor a change
// of count restarts the pending exponential threshold.
func advanceLoadHistory(t *testing.T, seed uint64, rate float64) *loadRun {
	t.Helper()
	l := newLoadRun(LoadModel{Kills: rate}, at(t, "10:00"), nil, newDraws(seed).of(DrawKill))
	l.advance(at(t, "10:10"), 2)
	l.advance(at(t, "10:20"), 0)
	l.advance(at(t, "10:35"), 4)
	l.advance(at(t, "11:00"), 1)
	return l
}

func TestModeledKillsAreSeededAndRetainExposureAcrossFlightChanges(t *testing.T) {
	t.Parallel()
	first, again, other := advanceLoadHistory(t, 1, 12), advanceLoadHistory(t, 1, 12), advanceLoadHistory(t, 5, 12)
	if !slices.EqualFunc(first.kills, again.kills, time.Time.Equal) {
		t.Errorf("the same seed and flight history give different kill moments: %v and %v", first.kills, again.kills)
	}
	if slices.EqualFunc(first.kills, other.kills, time.Time.Equal) {
		t.Errorf("fixed distinct seeds 1 and 5 give identical kill moments: %v", first.kills)
	}
	l := newLoadRun(LoadModel{Kills: 1}, at(t, "10:00"), nil, newDraws(1).of(DrawKill))
	// A threshold at 1.5 issue-hours is reached after one issue-hour in
	// 10:00-10:30, no exposure in 10:30-11:00, and half an issue-hour in
	// 11:00-11:15. The exact boundary kill tests retained residual exposure.
	l.next = 1.5 * float64(time.Hour)
	l.advance(at(t, "10:30"), 2)
	l.advance(at(t, "11:00"), 0)
	if len(l.kills) != 0 {
		t.Fatalf("a kill preceded its exposure threshold: %v", l.kills)
	}
	l.advance(at(t, "11:15"), 2)
	if len(l.kills) != 1 || !l.kills[0].Equal(at(t, "11:15")) {
		t.Errorf("retained threshold gives %v; want one kill at 11:15", l.kills)
	}
}

func TestModeledKillCountsMatchFittedExposureOverOneHundredSeeds(t *testing.T) {
	t.Parallel()
	const expected = 12 * 1.75
	total := 0
	for seed := uint64(1); seed <= 100; seed++ {
		total += len(advanceLoadHistory(t, seed, 12).kills)
	}
	// These are fixed seeds, not a flaky sampled seed set. Five Poisson
	// standard errors of the 100-seed mean allow ordinary count variation
	// while rejecting a clock that uses wall time or ignores the flight count.
	mean, tolerance := float64(total)/100, 5*math.Sqrt(expected/100)
	if math.Abs(mean-expected) > tolerance {
		t.Errorf("100-seed mean count is %v; want %v within %v (five standard errors)", mean, expected, tolerance)
	}
	if zero := advanceLoadHistory(t, 1, 0); len(zero.kills) != 0 {
		t.Errorf("zero rate generated %v", zero.kills)
	}
	idle := newLoadRun(LoadModel{Kills: 3600}, at(t, "10:00"), nil, newDraws(1).of(DrawKill))
	idle.advance(at(t, "12:00"), 0)
	if len(idle.kills) != 0 {
		t.Errorf("no flight generated %v", idle.kills)
	}
}

func TestGeneratedKillsHoldAndReleaseAdmissionWithoutTicks(t *testing.T) {
	t.Parallel()
	one := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Planning, "10:00", "10:00:01"))
	two := fixtureIssue(t, "ACME-2", "10:30", work(t, phase.Planning, "10:30", "10:30:01"))
	w := fixtureWindow(t, 2, one, two)
	w.From, w.TickInterval = at(t, "10:00"), 0
	// All first-flight kills occur outside coverage. They must still count
	// once coverage begins, because the fitted rate uses all flight hours.
	w.Signals.Recorded = map[string][]window.Span{signals.Kills: {{From: at(t, "10:30"), To: w.To}}}
	r, err := prepare(w, Options{Admission: "main+cap=2+signals=ceiling+limit.kills=1",
		Merge: "recorded", Priority: "rank", Seed: 1, Load: &LoadModel{Kills: 3600000}})
	if err != nil {
		t.Fatal(err)
	}
	r.loop()
	var firstFlight []time.Time
	for _, kill := range r.signals.kills {
		if kill.Before(at(t, "10:30")) {
			firstFlight = append(firstFlight, kill)
		}
	}
	if len(firstFlight) == 0 {
		t.Fatal("a thousand expected kills in the first second produced none")
	}
	last := firstFlight[len(firstFlight)-1]
	want := last.Add(time.Hour)
	if started := r.issues[two.Key].firstStart; !started.Equal(want) || !started.After(at(t, "11:00")) || started.After(at(t, "11:00:01")) {
		t.Errorf("generated kills release at %s; want the last first-flight kill plus one hour, %s", started, want)
	}
	coverage := coverageOf(w.Signals.Recorded[signals.Kills])
	if before := signals.KillsAt(coverage, firstFlight, want.Add(-time.Nanosecond)); before.Value != 1 || !before.Recorded {
		t.Errorf("just before the last kill expires the reading is %+v; want one recorded kill", before)
	}
	if expired := signals.KillsAt(coverage, firstFlight, want); expired.Value != 0 || !expired.Recorded {
		t.Errorf("at the last kill's hour boundary the reading is %+v; want recorded zero", expired)
	}
}

func TestKillDrawsLeaveEveryExistingDrawStreamUnchanged(t *testing.T) {
	t.Parallel()
	without, with := newDraws(17), newDraws(17)
	l := newLoadRun(LoadModel{Kills: 120}, at(t, "10:00"), nil, with.of(DrawKill))
	l.advance(at(t, "12:00"), 4)
	// Exercise the real kill clock, then compare repeated draws from every
	// pre-existing stream with the same seed that made no kill draws.
	for _, kind := range []DrawKind{DrawAdmission, DrawMerge, DrawConflict, DrawScenario, DrawLoop, DrawSegment, DrawSendBack, DrawStay, DrawAnswer} {
		for range 8 {
			if got, want := with.of(kind).Uint64(), without.of(kind).Uint64(); got != want {
				t.Errorf("kill draws moved the %s stream: got %d, want %d", kind, got, want)
			}
		}
	}
}

func TestModeledFlightIsNotSlotOwnership(t *testing.T) {
	t.Parallel()
	w := linkWaitFixture(t)
	w.Signals.Recorded = recordedSpans(t, signals.Provider)
	addProviderLimits(&w, w.From, w.To, 10000)
	r, err := prepare(w, Options{Admission: "main+cap=1+signals=ceiling+limit.provider=1",
		Merge: "recorded", Priority: "rank", Seed: 1, Load: &LoadModel{Tokens: 10}})
	if err != nil {
		t.Fatal(err)
	}
	r.loop()
	// ACME-1 releases its slot from 11:00 to 13:00 but keeps flying through
	// its link wait. ACME-3 also flies from 11:00 to 12:00. Thus minute
	// 11:29 consumes 20 tokens, not the ten of its one slot holder.
	if got := signals.ProviderAt(r.signals.series, at(t, "11:30")); !got.Recorded || got.Value != 20.0/10000 {
		t.Errorf("released-but-flying reading is %+v; want 20 / 10000", got)
	}
}

func TestOnlyModeledLoadNamesItsAssumption(t *testing.T) {
	t.Parallel()
	w := providerLoadFixture(t, "10:30")
	opts := Options{Admission: "main+cap=8", Merge: "recorded", Priority: "rank", Seeds: []uint64{1}}
	replay, err := RunSeeds(w, opts)
	if err != nil {
		t.Fatal(err)
	}
	opts.Load = &LoadModel{}
	modeled, err := RunSeeds(w, opts)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(replay.Assumptions, 16) || !slices.Contains(modeled.Assumptions, 16) {
		t.Errorf("load assumption selection: replay %v, modeled %v", replay.Assumptions, modeled.Assumptions)
	}
	if !reflect.DeepEqual(replay.Issues, modeled.Issues) {
		t.Error("adding a zero-rate load model to a signal-free rule moved its work")
	}
}

func TestModeledProviderReleasesBeyondItsLastAvailableMinuteWithoutTicks(t *testing.T) {
	t.Parallel()
	w := fixtureWindow(t, 1, fixtureIssue(t, "ACME-1", "08:00:30", work(t, phase.Planning, "08:00:30", "09:00:30")))
	w.TickInterval = 0
	w.Signals.Recorded = map[string][]window.Span{signals.Provider: {{From: at(t, "07:00"), To: w.To}}}
	limit := int64(100)
	w.Signals.Provider = []window.ProviderMinute{{Minute: at(t, "07:59"), Uncached: 100, Limit: &limit}}
	got := runFixture(t, w, Options{Admission: "main+cap=1+signals=ceiling+limit.provider=1",
		Merge: "recorded", Priority: "rank", Seed: 1, Load: &LoadModel{}})
	// The initial 07:59 minute binds at the 08:00:30 arrival. At 08:01,
	// ProviderAt reads missing minute 08:00, so admission must release even
	// though the final recorded minute's own start is already in the past.
	if started := got.Issues["ACME-1"].FirstStart; !started.Equal(at(t, "08:01")) {
		t.Errorf("the last available minute holds until %s; want release at 08:01", clock(started))
	}
}

func TestModeledLoadTracksReopenStoppedWorkAndZeroLengthFlight(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"reopen", "stopped work", "zero length"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			var w window.Window
			admission := "main+cap=2+signals=ceiling+limit.provider=1"
			readings := map[string]int64{}
			switch kind {
			case "reopen":
				one := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Planning, "10:00", "11:00"),
					work(t, phase.Implementing, "13:00", "14:00"))
				one.Status = append(one.Status, window.StatusAt{At: at(t, "11:00"), Status: "done"},
					window.StatusAt{At: at(t, "13:00"), Status: "todo"})
				one.Timeline.Entries = []window.Entry{{At: at(t, "10:00"), Tree: one.Key, Generation: 1},
					{At: at(t, "13:00"), Tree: one.Key, Generation: 2, Reopen: true}}
				one.Timeline.Leaves = []window.Leave{{At: at(t, "11:00"), Status: "done"}, {At: at(t, "14:00"), Status: "done"}}
				w = fixtureWindow(t, 2, one)
				readings = map[string]int64{"10:30": 10, "12:00": 0, "13:30": 10, "14:01": 0}
			case "stopped work":
				// waitFixture stops planning at 10:30 and resumes at 11:30,
				// finishing implementing at 13:00. Stopping leaves flight
				// at one, and restarting must not count a second flight.
				w = waitFixture(t)
				admission = "test-cap+cap=2+stops=yes"
				readings = map[string]int64{"11:00": 10, "12:00": 10, "13:01": 0}
			case "zero length":
				w = fixtureWindow(t, 2,
					fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Planning, "10:00", "10:00")),
					fixtureIssue(t, "ACME-2", "10:00:30", work(t, phase.Planning, "10:00:30", "10:01:30")))
				// Only the second flight consumes time: thirty seconds in
				// each of minutes 10:00 and 10:01, five tokens each.
				readings = map[string]int64{"10:01": 5, "10:02": 5, "10:03": 0}
			}
			w.Signals.Recorded = recordedSpans(t, signals.Provider)
			addProviderLimits(&w, w.From, w.To, 10000)
			r, err := prepare(w, Options{Admission: admission, Merge: "recorded", Priority: "rank", Seed: 1,
				Load: &LoadModel{Tokens: 10}})
			if err != nil {
				t.Fatal(err)
			}
			r.loop()
			for when, tokens := range readings {
				if got := signals.ProviderAt(r.signals.series, at(t, when)); !got.Recorded || got.Value != float64(tokens)/10000 {
					t.Errorf("%s at %s reads %+v; want %d / 10000", kind, when, got, tokens)
				}
			}
			if r.flying != 0 {
				t.Errorf("%s leaves %d flights after all work finished; want zero", kind, r.flying)
			}
		})
	}
}

func TestModeledFlightContinuesThroughProjectPausesAndDaemonDownSpans(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"pause", "down"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			w := fixtureWindow(t, 1, fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Planning, "10:00", "12:00")))
			w.TickInterval = 0
			if kind == "pause" {
				w.Pauses = projectPause(t, "10:30", "11:30")
			} else {
				daemonDown(t, &w, "10:30", "11:30")
			}
			w.Signals.Recorded = recordedSpans(t, signals.Provider)
			addProviderLimits(&w, w.From, w.To, 10000)
			r, err := prepare(w, Options{Admission: "main+cap=1+signals=ceiling+limit.provider=1",
				Merge: "recorded", Priority: "rank", Seed: 1, Load: &LoadModel{Tokens: 10}})
			if err != nil {
				t.Fatal(err)
			}
			r.loop()
			// Minute 10:59 is wholly inside the admission hold, but the
			// one ongoing flight still consumes ten tokens.
			if got := signals.ProviderAt(r.signals.series, at(t, "11:00")); !got.Recorded || got.Value != 10.0/10000 {
				t.Errorf("%s stopped the load clock: reading %+v; want 10 / 10000", kind, got)
			}
		})
	}
}

func TestModeledSignalCoverageAndLimitEdgesWakeHeldStarts(t *testing.T) {
	t.Parallel()
	t.Run("kill coverage ends before the kill expires", func(t *testing.T) {
		t.Parallel()
		w := fixtureWindow(t, 1, fixtureIssue(t, "ACME-1", "08:10", work(t, phase.Planning, "08:10", "09:10")))
		w.TickInterval = 0
		w.Signals.Recorded = map[string][]window.Span{signals.Kills: {{From: w.From, To: at(t, "08:20")}}}
		w.Signals.Kills = []window.GuardKill{{At: at(t, "07:45")}}
		got := runFixture(t, w, Options{Admission: "main+cap=1+signals=ceiling+limit.kills=1",
			Merge: "recorded", Priority: "rank", Seed: 1, Load: &LoadModel{}})
		if started := got.Issues["ACME-1"].FirstStart; !started.Equal(at(t, "08:20")) {
			t.Errorf("coverage-ended kill holds until %s; want 08:20, not the 08:45 expiry", clock(started))
		}
	})
	t.Run("provider project limit is removed", func(t *testing.T) {
		t.Parallel()
		one := fixtureIssue(t, "ACME-1", "07:00", work(t, phase.Planning, "07:00", "10:00"))
		two := fixtureIssue(t, "ACME-2", "08:10", work(t, phase.Planning, "08:10", "09:10"))
		w := fixtureWindow(t, 2, one, two)
		w.TickInterval = 0
		w.Signals.Recorded = recordedSpans(t, signals.Provider)
		addProviderLimits(&w, w.From, w.To, 100)
		for i := range w.Signals.Provider {
			if !w.Signals.Provider[i].Minute.Before(at(t, "08:20")) {
				w.Signals.Provider[i].Limit = nil
			}
		}
		got := runFixture(t, w, Options{Admission: "main+cap=2+signals=ceiling+limit.provider=1",
			Merge: "recorded", Priority: "rank", Seed: 1, Load: &LoadModel{Tokens: 100}})
		// The last limited minute is 08:19, still read at 08:20.
		// Removed-limit minute 08:20 becomes readable only at 08:21.
		if started := got.Issues[two.Key].FirstStart; !started.Equal(at(t, "08:21")) {
			t.Errorf("removed provider limit holds until %s; want 08:21", clock(started))
		}
	})
}

func TestLongModeledExposureKeepsItsFirstSeededKill(t *testing.T) {
	t.Parallel()
	from := at(t, "10:00")
	const flying = 1000
	const rate = 0.001
	// Seed 1's first Exp(1) threshold on the kill stream reaches 1000
	// flights at exactly this nanosecond after rounding upward. Advancing
	// farther must not lose it through multiplication or cumulative overflow.
	want := at(t, "10:43:11.365445335")
	for _, row := range []struct {
		name     string
		interval time.Duration
		advances int
	}{
		{"ordinary interval keeps its seeded moment", time.Hour, 1},
		// 1000 * 200 days = 17,280,000,000,000,000,000 issue-ns,
		// greater than MaxInt64: the interval product itself overflows.
		{"one interval exceeds int64", 200 * 24 * time.Hour, 1},
		// Each product fits int64, but their cumulative sum does not.
		{"cumulative exposure exceeds int64", 100 * 24 * time.Hour, 2},
		// 1000 * 400 days = 34,560,000,000,000,000,000 issue-ns,
		// also greater than MaxUint64. Merely changing signedness fails.
		{"one interval exceeds uint64", 400 * 24 * time.Hour, 1},
		{"cumulative exposure exceeds uint64", 100 * 24 * time.Hour, 4},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			l := newLoadRun(LoadModel{Kills: rate}, from, nil, newDraws(1).of(DrawKill))
			for step := 1; step <= row.advances; step++ {
				l.advance(from.Add(time.Duration(step)*row.interval), flying)
			}
			if len(l.kills) == 0 {
				t.Fatalf("long modeled exposure lost the first seeded kill at %s", want)
			}
			if !l.kills[0].Equal(want) {
				t.Errorf("first long-exposure kill is %s; want exactly %s", l.kills[0], want)
			}
			// For this constant flight count the analytic count is the number
			// of successive seeded thresholds inside the total exposure.
			// Form the reference product in float64, not overflowing integer
			// issue-nanoseconds. Checking the full count also catches a clock
			// that preserves early kills but loses those after a later carry.
			total := float64(row.interval) * float64(row.advances) * flying
			draw := newDraws(1).of(DrawKill)
			count := 0
			for threshold := draw.ExpFloat64() * float64(time.Hour) / rate; threshold <= total; threshold += draw.ExpFloat64() * float64(time.Hour) / rate {
				count++
			}
			if len(l.kills) != count {
				t.Errorf("modeled count is %d; want exactly %d seeded thresholds inside the total exposure", len(l.kills), count)
			}
		})
	}
}
