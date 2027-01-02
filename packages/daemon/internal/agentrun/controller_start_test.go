package agentrun_test

import (
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const (
	controllerStart = shimwire.ControllerStartMessage
	completed       = launcherwire.EndReasonCompleted
	interrupted     = launcherwire.EndReasonInterrupted
)

func controllerRig(t *testing.T) *rig {
	t.Helper()
	r := newRig(t)
	r.settings.Agent = agentrun.Agent{Role: "controller"}
	r.settings.RoleType = "controller"
	return r
}

// registered gives the daemon's word that the controller's session of this run is registered.
func (r *rig) registered() {
	r.t.Helper()
	if err := r.daemon.orders().ControllerStart(r.t.Context(), r.opened); err != nil {
		r.t.Fatalf("the word that the controller is registered: %v", err)
	}
	synctest.Wait()
}

// relaunch starts the launcher again in the same generation: the key of its run stays the same.
func (r *rig) relaunch() {
	r.t.Helper()
	r.runs--
	r.launch()
}

func TestTheControllerGetsItsStartOnlyAfterTheDaemonSaysItIsRegistered(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := controllerRig(t)
		r.launch()
		pass(time.Hour)
		wantPrompts(t, r)
		if err := r.daemon.orders().ControllerStart(t.Context(), "another conversation"); !errors.Is(err, agentrun.ErrStale) {
			t.Fatalf("the word for another conversation got %v, want ErrStale", err)
		}
		pass(time.Hour)
		wantPrompts(t, r)

		r.registered()
		pass(time.Minute)
		wantPrompts(t, r, controllerStart)
		if prompt := r.prompts()[0]; prompt != controllerStart {
			t.Fatalf("the first prompt is %q, want the start and nothing else", prompt)
		}
		// The daemon counts a turn as work when its end is not Unasked and not a compaction, as it counts each other
		// turn of the launcher's own. The start asks the model to read the live state, so it is work.
		if ends := r.daemon.ends(); len(ends) != 1 || !ends[0].Work() || ends[0].Compaction {
			t.Fatalf("the daemon got the ends %+v, want the one of the start, as work", ends)
		}
		r.registered()
		pass(time.Hour)
		wantPrompts(t, r, controllerStart)
	})
}

func TestTheAgentOfAnotherRoleGetsNoStart(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.launch()
		r.registered()
		pass(time.Hour)
		wantPrompts(t, r)
	})
}

// Each generation gets its start: a second one in the same conversation, as after a SIGTERM and a new launch, and one in
// a new conversation.
func TestTheControllerGetsItsStartInEachGeneration(t *testing.T) {
	t.Parallel()
	for name, anew := range map[string]bool{"in the same conversation": false, "in a new conversation": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := controllerRig(t)
				r.launch()
				r.registered()
				pass(time.Minute)
				first := r.opened
				if err := r.end(); err != nil {
					t.Fatal(err)
				}
				if anew {
					r.opened = ""
				}
				r.launch()
				pass(time.Hour)
				wantPrompts(t, r, controllerStart)
				r.registered()
				pass(time.Minute)
				wantPrompts(t, r, controllerStart, controllerStart)
				if (r.opened != first) != anew {
					t.Fatalf("the second generation has the conversation %s, and the first had %s, want a new one: %t", r.opened, first, anew)
				}
				want := 2
				if anew {
					want = 1
				}
				if shown := r.agent.Shown(r.opened); len(shown) != want || strings.Count(strings.Join(shown, "\n"), controllerStart) != want {
					t.Fatalf("conversation %s shows %q, want the start %d times", r.opened, shown, want)
				}
				wantReasons(t, r, completed, completed)
			})
		})
	}
}

// After a cut the generation owes the interrupted work, and its controller is not registered yet. The work waits for the
// word, and then one turn holds the start and the work.
func TestTheStartOfAGenerationAfterACutComesInTheTurnThatGoesOnWithTheWork(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := controllerRig(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if turn.Text() == "Do it." {
				return turn.Hold()
			}
			return agentruntest.Outcome{}
		}
		r.launch()
		r.registered()
		pass(time.Minute)
		r.turn("m1", "Do it.").next()
		r.crash()
		r.launch()
		pass(time.Hour)
		wantPrompts(t, r, controllerStart, "Do it.")
		r.registered()
		pass(time.Hour)
		wantPrompts(t, r, controllerStart, "Do it.", controllerStart)
		if last := r.prompts()[2]; !strings.Contains(last, "was interrupted") || strings.Count(last, controllerStart) != 1 {
			t.Fatalf("the first turn of the second generation has the prompt %q, want the start once and the interrupted work", last)
		}
		wantReasons(t, r, completed, interrupted, completed)
	})
}

// A restarted daemon gives the word again. The launcher's journal has the start of the generation, so no second one
// comes, also after the launcher itself starts again in the generation. The control is the next generation, which gets
// its start.
func TestTheSameWordAgainGivesNoSecondStartInItsGeneration(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := controllerRig(t)
		r.launch()
		r.registered()
		pass(time.Minute)
		if err := r.end(); err != nil {
			t.Fatal(err)
		}
		r.relaunch()
		r.registered()
		pass(time.Hour)
		wantPrompts(t, r, controllerStart)

		if err := r.end(); err != nil {
			t.Fatal(err)
		}
		r.launch()
		r.registered()
		pass(time.Minute)
		wantPrompts(t, r, controllerStart, controllerStart)
	})
}

// The word can come while the daemon has closed turn admission. The start then waits for the open, and the journal
// keeps it owed, so the launcher that starts again in the generation gives it without a word.
func TestAStartThatWaitsForTurnAdmissionStaysOwed(t *testing.T) {
	t.Parallel()
	for name, then := range map[string]func(r *rig){
		"until the open": func(r *rig) { r.daemon.orders().OpenAdmission() },
		"also when the launcher starts again before it": func(r *rig) {
			if err := r.end(); err != nil {
				r.t.Fatal(err)
			}
			r.relaunch()
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := controllerRig(t)
				r.launch()
				if status := r.daemon.orders().CloseAdmission(); !status.Closed {
					t.Fatalf("the admission is %+v after the close", status)
				}
				r.registered()
				pass(time.Hour)
				wantPrompts(t, r)
				if status := r.daemon.orders().AdmissionStatus(); !status.ResultWaiting {
					t.Fatalf("the admission is %+v with the start owed, want the start to count as waiting", status)
				}
				then(r)
				pass(time.Minute)
				wantPrompts(t, r, controllerStart)
			})
		})
	}
}

// The launcher dies in the start turn after the model saw the start. The launcher that starts again in the generation
// goes on with the work, and does not give the start again.
func TestAStartThatTheModelSawIsNotGivenAgainInItsGeneration(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := controllerRig(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if turn.Text() == controllerStart {
				return turn.Hold()
			}
			return agentruntest.Outcome{}
		}
		r.launch()
		r.registered()
		pass(time.Minute)
		wantPrompts(t, r, controllerStart)
		r.runs--
		r.dies()
		r.registered()
		pass(time.Hour)
		wantPrompts(t, r, controllerStart, "was interrupted")
		if last := r.prompts()[1]; strings.Contains(last, controllerStart) {
			t.Fatalf("the turn after the launcher died has the prompt %q, want no second start", last)
		}
	})
}
