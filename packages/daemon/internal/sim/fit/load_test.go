package fit

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/signals"
	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// The fitted planning pool contains one hour. ACME-1 starts at 09:00 and leaves
// at 10:00. At 100 tokens per issue-minute, every complete minute of its flight
// meets the project's limit of 100. ACME-2 arrives at 09:30 and waits through
// 10:00, whose provider reading is still the minute 09:59. The empty minute
// 10:00 releases it at 10:01, without ticks. The first-start waits are 0 and 31
// minutes, so their nearest-rank 90th percentile is 31. At rate 50, neither
// signal binds at 09:30 and that percentile is zero.
//
// This regression uses only production symbols present before load admission
// was connected. Both the forecast means and their rate response are tested,
// not whether an Options pointer was passed.
func TestAForecastUsesFittedLoadInsteadOfHeldOutTokensAndKills(t *testing.T) {
	t.Parallel()
	const day = "2001-03-07"
	models := fitted(t)
	models.Segments = []Segments{{Phase: phase.Planning, Outcomes: []Outcome{{
		Outcome: "planner_completed", Lengths: []sim.Duration{sim.Duration(time.Hour)},
	}}}}
	models.SendBacks = nil
	models.Load.Tokens, models.Load.Kills = 100, 0
	held := fixture(t, "three", day, 0)
	one := issueOf(t, day, "ACME-1", "09:00", "09:00", seg{in: phase.Planning, minutes: 60})
	two := issueOf(t, day, "ACME-2", "09:30", "09:30", seg{in: phase.Planning, minutes: 60})
	one.Timeline.Leaves = []window.Leave{{At: at(t, day, "10:00"), Status: "done"}}
	two.Timeline.Leaves = []window.Leave{{At: at(t, day, "10:30"), Status: "done"}}
	held.W.Issues = map[string]*window.Issue{one.Key: one, two.Key: two}
	held.W.Repositories = nil
	held.W.TickInterval = 0
	held.W.Parts[0].Rule = "main+cap=2+signals=ceiling+limit.provider=1+limit.kills=1"
	limit := int64(100)
	held.W.Signals = window.SignalSeries{Recorded: map[string][]window.Span{
		signals.Provider: {{From: held.W.From, To: held.W.To}},
		signals.Kills:    {{From: held.W.From, To: held.W.To}},
	}}
	for minute := held.W.From; minute.Before(held.W.To); minute = minute.Add(time.Minute) {
		held.W.Signals.Provider = append(held.W.Signals.Provider, window.ProviderMinute{Minute: minute, Limit: &limit})
	}
	seeds := []uint64{1, 2, 3}
	before := forecasts(forecastOf(t, held, models, seeds))
	if got := before["lineWait.firstStart.p90Minutes"]; got != 31 {
		t.Errorf("forecast first-start p90 is %v minutes; want 31, released at 10:01", got)
	}
	for i := range held.W.Signals.Provider {
		held.W.Signals.Provider[i].Uncached = 10000
	}
	held.W.Signals.Kills = []window.GuardKill{{At: at(t, day, "09:20")}, {At: at(t, day, "10:15")}}
	after := forecasts(forecastOf(t, held, models, seeds))
	if !reflect.DeepEqual(before, after) {
		t.Errorf("forecast means changed after only held-out token counts and kill moments changed:\nbefore %v\nafter %v", before, after)
	}
	models.Load.Tokens = 50
	if got := forecasts(forecastOf(t, held, models, seeds))["lineWait.firstStart.p90Minutes"]; got != 0 {
		t.Errorf("at 50 fitted tokens per issue-minute, first-start p90 is %v; want 0", got)
	}
	// At zero token rate and a high kill rate, the first flight generates kills
	// throughout 09:00-10:00. Its last kill expires between 10:59 and 11:00,
	// so the second issue's wait is between 89 and 90 minutes. No held-out kill
	// can account for this range: their expiries are 10:20 and 11:15.
	models.Load.Tokens, models.Load.Kills = 0, 3600
	if got := forecasts(forecastOf(t, held, models, seeds))["lineWait.firstStart.p90Minutes"]; got <= 89 || got > 90 {
		t.Errorf("at 3600 fitted kills per issue-hour, first-start p90 is %v; want (89, 90]", got)
	}
}

func TestAConflictRoundMissNamesTheMergeForwardBias(t *testing.T) {
	t.Parallel()
	// A 100%% miss in conflict rounds must attribute the new, numbered bias,
	// rather than treating a failed forward merge as an extra backward round.
	misses := largestOf([]Row{{Measure: "loops[conflict].rounds", Recorded: 8, Mean: 0,
		Relative: 1, RecordedRelative: 1}}, Options{})
	if len(misses) != 1 || !slices.Contains(misses[0].Assumptions, 35) {
		t.Errorf("conflict-round miss is %+v; want assumption 35 among its attributions", misses)
	}
}
