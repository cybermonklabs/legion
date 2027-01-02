package agentrun_test

import (
	"fmt"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/agentrun/fromfile"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func unmarked(t *testing.T) *rig {
	t.Helper()
	r := newRig(t)
	r.agent.Unchanged = true
	state := t.TempDir()
	r.wrap = func(agentrun.Program) agentrun.Program {
		program, err := fromfile.Prepare(fromfile.Settings{
			Command:     []string{"/usr/local/bin/helper", "acp"},
			File:        &shimwire.LauncherProgramFile{RoleText: "HELPER_ROLE", Skills: "/skills"},
			Environment: append(slices.Clone(r.settings.Environment), "XDG_STATE_HOME="+state),
			Directory:   r.settings.Directory,
			Socket:      r.settings.Socket,
		})
		if err != nil {
			t.Fatal(err)
		}
		return program
	}
	return r
}

func TestTheWorkOfAProgramWithoutMessageIDsProvesItsMessage(t *testing.T) {
	for name, tc := range map[string]struct {
		first   func(*agentruntest.Turn) agentruntest.Outcome
		runs    bool
		prompts []string
	}{
		"a word, while the turn runs": {func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Say("On it.")
			return turn.Hold()
		}, true, []string{"Do it."}},
		"a tool call, while the turn runs": {func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Call("make")
			return turn.Hold()
		}, true, []string{"Do it."}},
		"the end of a turn without a word": {func(*agentruntest.Turn) agentruntest.Outcome {
			return agentruntest.Outcome{}
		}, false, []string{"Do it."}},
		"not a turn that fails at once, so the message goes in again": {func(*agentruntest.Turn) agentruntest.Outcome {
			return agentruntest.Overloaded()
		}, false, []string{"Do it.", "Do it."}},
		"not an empty word, so the message goes in again": {func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Say("")
			return agentruntest.Overloaded()
		}, false, []string{"Do it.", "Do it."}},
		"a word before the turn fails, so the new try has no message": {func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Say("On it.")
			pass(time.Minute)
			return agentruntest.Overloaded()
		}, false, []string{"Do it.", "new try"}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := unmarked(t)
				turns := 0
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					if turns++; turns == 1 {
						return tc.first(turn)
					}
					turn.Say("Done.")
					return agentruntest.Outcome{}
				}
				r.launch()
				started, ok := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted)
				if !ok || tc.runs && r.running() != started.Turn {
					t.Fatalf("the message got the answer %+v while the turn %q runs, want that it started a turn", started, r.running())
				}
				pass(time.Hour)
				wantPrompts(t, r, tc.prompts...)
			})
		})
	}
}

func TestACommandThatFailsIsNotGivenAgainToAProgramWithoutMessageIDs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := unmarked(t)
		r.agent.Commands = []string{"check"}
		r.agent.Play = func(*agentruntest.Turn) agentruntest.Outcome { return agentruntest.Overloaded() }
		r.launch()
		r.turn("m-1", "/check it")
		pass(time.Hour)
		wantPrompts(t, r, "/check it")
		kept, err := r.readJournal()
		if err != nil {
			t.Fatal(err)
		}
		if state := kept.Message("m-1").State; state != journal.MessageStarted {
			t.Errorf("the journal says %q of the command, want %q: what it did cannot be seen", state, journal.MessageStarted)
		}
	})
}

func TestTheFirstWorkOfAProgramWithoutMessageIDsIsSavedAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := unmarked(t)
		worked := make(chan struct{})
		once := sync.OnceFunc(func() { close(worked) })
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if turn.Text() == "Do it." {
				turn.Call("make")
				once()
				return turn.Hold()
			}
			turn.Say("Done.")
			return agentruntest.Outcome{}
		}
		r.launch()
		r.turn("m-1", "Do it.")
		<-worked
		synctest.Wait()
		r.dies()
		r.turn("m-1", "Do it.")
		pass(time.Hour)
		wantPrompts(t, r, "Do it.", "interrupted")
	})
}

func TestAMessageWaitsForTheTurnOfAProgramWithoutMessageIDs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := unmarked(t)
		r.agent.Steering = true
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Say("On it.")
			if turn.Text() == "Do it." {
				select {
				case text := <-turn.Steers():
					t.Errorf("the message %q went into the turn that ran", text)
				case <-time.After(time.Hour):
				}
			}
			return agentruntest.Outcome{}
		}
		r.launch()
		v := r.viewAs(ana, "write")
		r.turn("m-1", "Do it.").next()
		v.asked++
		asked := fmt.Sprint(v.asked)
		v.send(map[string]any{"id": v.asked, "method": legionacp.MethodSteering, "params": written(v, "m-81", "Use main.", nil)})
		pass(30 * time.Minute)
		v.ended(asked, "")
		pass(31 * time.Minute)
		v.ended(asked, `{"outcome":"promptRequired","reason":"noRunningTurn"}`)
		v.ended(v.prompt("m-81", "Use main."), `{"stopReason":"end_turn"}`)
		wantPrompts(t, r, "Do it.", "Use main.")
	})
}

func TestAProgramWithoutMessageIDsGoesOnAfterItEnded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := unmarked(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Say("On it.")
			if turn.Text() == "Do it." {
				return turn.Hold()
			}
			return agentruntest.Outcome{}
		}
		r.launch()
		r.turn("m-1", "Do it.").next()
		conversation := r.opened
		r.crash()
		r.launch()
		pass(time.Hour)
		if r.opened != conversation {
			t.Errorf("the new run is in the conversation %s, want %s", r.opened, conversation)
		}
		wantPrompts(t, r, "Do it.", "interrupted")
	})
}
