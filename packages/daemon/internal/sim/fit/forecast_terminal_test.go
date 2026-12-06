package fit

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// Terminal facts after the held-out window starts are outcomes, not forecast inputs. The
// same fitted work must give the same forecast whether that future record closes, parks or
// censors its last segment, including a Dispatch-only close after a park.
func checkForecastTerminalDispositions(t *testing.T) {
	t.Helper()
	models, seeds := fitted(t), []uint64{1, 2, 3}
	base := fixture(t, "three", "2001-03-07", 10)
	was := forecasts(forecastOf(t, base, models, seeds))
	for _, kind := range []string{"done", "parked", "censored", "implementation_ready", "external close"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			held := fixture(t, "three", "2001-03-07", 10)
			for _, key := range []string{"ACME-1", "ACME-2", "ACME-3"} {
				issue := held.W.Issues[key]
				last := &issue.Timeline.Segments[len(issue.Timeline.Segments)-1]
				end := last.End
				issue.Timeline.Leaves = nil
				switch kind {
				case "done":
					issue.Timeline.Moves = append(issue.Timeline.Moves, window.PhaseMove{
						At: end, From: last.Phase, To: string(phase.Done), Trigger: "pull_request_merged",
					})
				case "parked", "external close":
					issue.Timeline.Leaves = []window.Leave{{At: end, Status: "backlog"}}
					issue.Status = append(issue.Status, window.StatusAt{At: end, Status: "backlog"})
					if kind == "external close" {
						issue.Status = append(issue.Status, window.StatusAt{At: end.Add(time.Hour), Status: "done"})
					}
				case "censored":
					last.End, last.EndedBy, last.Outcome = time.Time{}, "open", ""
				case "implementation_ready":
					last.Outcome = "implementation_ready"
				}
			}
			if got := forecasts(forecastOf(t, held, models, seeds)); !reflect.DeepEqual(got, was) {
				for _, name := range sortedNames(was) {
					if got[name] != was[name] {
						t.Errorf("%s forecast %v with held-out %s, want %v", name, got[name], kind, was[name])
					}
				}
			}
		})
	}
}
