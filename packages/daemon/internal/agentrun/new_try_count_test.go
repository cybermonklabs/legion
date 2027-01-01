package agentrun_test

import (
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun/agentruntest"
	"github.com/cybermonklabs/legion/packages/envoy/launcherwire"
)

// TestNewTriesKeepTheirCountAndTheirLongerWaitsAcrossRestartsAndAnAbsentDaemon fails every turn with a
// model error, ends the launcher before each new try and starts it again, and keeps the daemon away
// for the first two tries. The new tries go on while the daemon is away, the count of failed tries
// that the journal saved comes back with each new launcher and with the daemon, each wait is longer
// than the one before, and the tries end at the limit.
func TestNewTriesKeepTheirCountAndTheirLongerWaitsAcrossRestartsAndAnAbsentDaemon(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			return agentruntest.Overloaded()
		}
		r.daemon.set(func(d *daemon) { d.down = true })
		r.launch()
		r.turn("m1", "Do it.").next()
		synctest.Wait()
		awayTries, began := 0, time.Now()
		for restart := 1; restart <= r.settings.NewTries; restart++ {
			if err := r.end(); err != nil {
				t.Fatalf("restart %d: the launcher ended with %v", restart, err)
			}
			if restart == 3 {
				awayTries = len(r.prompts()) - 1
				r.daemon.set(func(d *daemon) { d.down = false })
			}
			r.launch()
			for tried := len(r.prompts()); len(r.prompts()) == tried; pass(100 * time.Millisecond) {
				if time.Since(began) > time.Hour {
					t.Fatalf("restart %d: no new try came in an hour, after the prompts %q", restart, r.prompts())
				}
			}
		}
		pass(2 * time.Hour)
		if awayTries != 2 {
			t.Fatalf("the launcher made %d new tries while the daemon was away, want 2", awayTries)
		}
		if got, want := len(r.prompts()), 1+r.settings.NewTries; got != want {
			t.Fatalf("the program got %d prompts over %d launchers, want %d: the count of failed tries started over", got, r.runs, want)
		}
		ends := r.daemon.ends()
		if len(ends) != 1+r.settings.NewTries {
			t.Fatalf("the daemon got the ends %+v, want the %d failed tries", ends, 1+r.settings.NewTries)
		}
		var runs []string
		var waits []time.Duration
		for i, end := range ends {
			if end.Reason != launcherwire.EndReasonFailed || end.Error.Code != "529" {
				t.Fatalf("end %d is %+v, want a turn failed with the code 529", i+1, end)
			}
			runs = append(runs, end.Run)
			if i < r.settings.NewTries {
				waits = append(waits, end.NextTry.Sub(end.At))
			}
		}
		if distinct := slices.Compact(slices.Clone(runs)); len(distinct) != len(runs) {
			t.Fatalf("the tries ran in the launchers %q, want each in a launcher of its own", runs)
		}
		for i, wait := range waits {
			if wait <= 0 || i > 0 && wait <= waits[i-1] {
				t.Fatalf("the waits before the new tries are %v, want each longer than the one before", waits)
			}
		}
		if last := len(waits) - 1; waits[last] < 2*waits[0] {
			t.Fatalf("the waits before the new tries are %v, want the last at least twice the first", waits)
		}
		if last := ends[len(ends)-1]; !last.NextTry.IsZero() {
			t.Fatalf("the last end names a new try at %s after %d tries, and none comes", last.NextTry, len(ends))
		}
	})
}

// TestANewTryThatSavedAReportOrAWaitBeforeItsOwnErrorGetsNoTurnAfterIt fails the first turn with a model
// error, lets the new try save a report or a wait and then fail with a model error too, and finds no
// third turn: the work of the new try would be done again.
func TestANewTryThatSavedAReportOrAWaitBeforeItsOwnErrorGetsNoTurnAfterIt(t *testing.T) {
	t.Parallel()
	for name, saved := range map[string]func() launcherwire.SavedRequest{
		"a report": func() launcherwire.SavedRequest { return report() },
		"a wait":   func() launcherwire.SavedRequest { return wait() },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				runs, key := 0, ""
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if runs++; runs == 2 {
						key = r.save(saved())
					}
					return agentruntest.Overloaded()
				}
				r.launch()
				r.turn("m1", "Do it.").next()
				pass(2 * time.Hour)
				wantPrompts(t, r, "Do it.", "API Error: 529 Overloaded")
				ends := r.daemon.ends()
				if len(ends) != 2 || ends[0].NextTry.IsZero() || len(ends[0].Saved) != 0 {
					t.Fatalf("the daemon got the ends %+v, want first a failed turn with a new try and nothing saved", ends)
				}
				if second := ends[1]; second.Reason != launcherwire.EndReasonFailed || !second.NextTry.IsZero() ||
					len(second.Saved) != 1 || second.Saved[0] != key {
					t.Fatalf("the new try ended as %+v, want a failure that holds %s and names no new try", second, key)
				}
			})
		})
	}
}
