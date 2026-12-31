package agentrun_test

import (
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun/agentruntest"
	"github.com/cybermonklabs/legion/packages/envoy/launcherwire"
)

func TestModelErrorGetsANewTry(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		runs := 0
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if runs++; runs == 1 {
				time.Sleep(3 * time.Minute)
				return agentruntest.Overloaded()
			}
			return agentruntest.Outcome{}
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		pass(3 * time.Minute)
		ends := r.daemon.ends()
		if len(ends) != 1 || ends[0].Reason != launcherwire.EndReasonFailed || ends[0].Error.Code != "529" ||
			ends[0].Error.Retryable == nil || !*ends[0].Error.Retryable || !ends[0].NextTry.After(time.Now()) {
			t.Fatalf("the daemon got the ends %+v, want a failed turn with the code 529 and the time of a new try", ends)
		}
		wantPrompts(t, r, "Do it.")
		pass(10 * time.Second)
		wantReasons(t, r, launcherwire.EndReasonFailed, launcherwire.EndReasonCompleted)
		wantPrompts(t, r, "Do it.", "API Error: 529 Overloaded")
		if strings.Contains(r.prompts()[1], "Do it.") {
			t.Fatalf("the new try repeats the message: %q", r.prompts()[1])
		}
	})
}

func TestNewTriesEndAtTheLimit(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			return agentruntest.Overloaded()
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		pass(2 * time.Hour)
		if got, want := len(r.prompts()), 1+r.settings.NewTries; got != want {
			t.Fatalf("the program got %d prompts, want %d", got, want)
		}
		ends := r.daemon.ends()
		if last := ends[len(ends)-1]; !last.NextTry.IsZero() {
			t.Fatalf("the last end names a new try at %s, and none comes", last.NextTry)
		}
	})
}

func TestMessageDuringTheWaitForANewTryStartsAtOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if turn.Text() == "Do it." {
				return agentruntest.Overloaded()
			}
			return agentruntest.Outcome{}
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		failed := time.Now()
		r.turn("m2", "And this.").next()
		if waited := time.Since(failed); waited > time.Second {
			t.Fatalf("the message waited %s for its turn", waited)
		}
		pass(time.Hour)
		wantPrompts(t, r, "Do it.", "And this.")
	})
}

func TestMessageThatTheProgramRefusedComesAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Refuse = refusesOnce()
		r.launch()
		if _, started := r.turn("m1", "Do it.").next().(launcherwire.TurnStarted); !started {
			t.Fatal("the new try did not start the message")
		}
		wantPrompts(t, r, "Do it.", "Do it.")
	})
}

func TestTurnThatSavedAReportGetsNoNewTry(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		var key string
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			key = r.save(report())
			return agentruntest.Overloaded()
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		pass(2 * time.Hour)
		wantPrompts(t, r, "Do it.")
		ends := r.daemon.ends()
		if len(ends) != 1 || ends[0].Error.Code != "529" || !ends[0].NextTry.IsZero() || len(ends[0].Saved) != 1 || ends[0].Saved[0] != key {
			t.Fatalf("the daemon got the ends %+v, want the error, the report %s and no new try", ends, key)
		}
	})
}

func TestNewTryComesAfterATurnOfTheProgram(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ refused, unshown, fails, restarts bool }{
		"for a message that the conversation shows":     {},
		"for a message that the program took":           {unshown: true},
		"for a message that the program refused":        {refused: true},
		"when that turn fails too":                      {refused: true, fails: true},
		"when that turn fails too, for a taken message": {unshown: true, fails: true},
		"after a restart":                               {restarts: true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				if tc.refused {
					r.agent.Refuse = refusesOnce()
				}
				runs := 0
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					if runs++; runs > 1 || tc.refused {
						return turn.Reply("OK")
					}
					if !tc.unshown {
						turn.Show()
					}
					return agentruntest.Overloaded()
				}
				r.launch()
				r.turn("m1", "Do it.")
				synctest.Wait()
				r.agent.Work(func(*agentruntest.Turn) agentruntest.Outcome {
					if tc.fails {
						return agentruntest.Overloaded()
					}
					return agentruntest.Outcome{}
				})
				synctest.Wait()
				if ends := r.daemon.ends(); len(ends) != 2 || ends[0].Reason != launcherwire.EndReasonFailed || !ends[0].NextTry.After(time.Now()) {
					t.Fatalf("the daemon got the ends %+v, want a failed turn whose new try is still to come, and then the turn of the program", ends)
				}
				wantPrompts(t, r, "Do it.")
				if tc.restarts {
					if err := r.end(); err != nil {
						t.Fatal(err)
					}
					r.launch()
				}
				pass(time.Hour)
				want := "API Error: 529 Overloaded"
				if tc.refused {
					want = "Do it."
				}
				wantPrompts(t, r, "Do it.", want)
			})
		})
	}
}

func TestTurnOfTheProgramThatFailsGetsANewTry(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		r.agent.Work(func(*agentruntest.Turn) agentruntest.Outcome { return agentruntest.Overloaded() })
		pass(time.Hour)
		wantPrompts(t, r, "failed with an error of the model")
	})
}
