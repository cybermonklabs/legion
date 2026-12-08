package fit

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/signals"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// Both training windows contain a thirty-minute answer. The held-out ask opens at
// 08:30, so its modeled close is 09:00, exactly when the ordinary issue arrives.
// With no ticks or later facts, a leaked recorded close at 19:00 holds that issue
// forever, whereas a leaked close at 08:45 lets it start. Neither recorded answer
// may change the forecast: the issue starts at 09:00 and finishes at 10:00 or 10:20
// according to the fitted planning segment, with no admission-line wait.
func TestAForecastIgnoresHeldOutApprovalAnswersAndStates(t *testing.T) {
	t.Parallel()
	const day = "2001-03-07"
	models := fitted(t)
	held := fixture(t, "three", day, 10)
	one := issueOf(t, day, "ACME-1", "09:00", "09:00",
		seg{in: phase.Planning, minutes: 60, outcome: "planner_completed"})
	one.Timeline.Entries = []window.Entry{{At: at(t, day, "09:00"), Tree: one.Key, Generation: 1}}
	one.Timeline.Leaves = []window.Leave{{At: at(t, day, "10:00"), Status: "done"}}
	one.Gates = []window.GateEvent{{At: at(t, day, "09:00"), Kind: "registered", Artifact: "art-1", Step: "spec", Version: 1, Open: true}}
	one.Asks = []window.Ask{{ID: "approval-ask", Kind: "approval", Artifact: "art-1", AskedOf: "person-1",
		Opened: at(t, day, "08:30"), Answered: at(t, day, "19:00"), State: "answered"}}
	held.W.Issues = map[string]*window.Issue{one.Key: one}
	held.W.Repositories = nil
	held.W.TickInterval = 0
	held.W.DefaultAssignee = "person-1"
	held.W.Parts[0].Rule = "main+signals=ceiling+limit.approvals=1"
	held.W.Signals = window.SignalSeries{
		Recorded: map[string][]window.Span{signals.Approvals: {{From: held.W.From, To: held.W.To}}},
		Asks: []window.SignalAsk{{ID: "approval-ask", Issue: one.Key, Kind: "approval", AskedOf: "person-1",
			Opened: one.Asks[0].Opened, Answered: one.Asks[0].Answered, State: "answered"}},
	}
	seeds := []uint64{1, 2, 3}
	before := forecasts(forecastOf(t, held, models, seeds))
	if done := before["done"]; done != 1 {
		t.Errorf("forecast completed %v issues; want 1 after the modeled close at 09:00", done)
	}
	if waited := before["lineWait.firstStart.medianMinutes"]; waited != 0 {
		t.Errorf("forecast admission wait is %v minutes; want 0 at the modeled close", waited)
	}

	one.Asks[0].Answered, one.Asks[0].State = at(t, day, "08:45"), "resolved"
	held.W.Signals.Asks[0].Answered, held.W.Signals.Asks[0].State = one.Asks[0].Answered, "resolved"
	after := forecasts(forecastOf(t, held, models, seeds))
	if !reflect.DeepEqual(before, after) {
		t.Error("the forecast changed after only held-out approval answers/states changed")
		for _, name := range sortedNames(before) {
			if now, found := after[name]; !found {
				t.Errorf("%s forecast of %v is gone after only held-out approval answers/states changed", name, before[name])
			} else if before[name] != now {
				t.Errorf("%s forecast changed from %v to %v after only held-out approval answers/states changed", name, before[name], now)
			}
		}
		for _, name := range sortedNames(after) {
			if _, found := before[name]; !found {
				t.Errorf("%s forecast of %v appeared after only held-out approval answers/states changed", name, after[name])
			}
		}
	}
}
