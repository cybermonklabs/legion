package agentrun_test

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
)

const ana, ben = "person:ana@example.com", "person:ben@example.com"

const free, held = "promptRequired noRunningTurn", "promptRequired stopped"

func stateOf(t *testing.T, params json.RawMessage) string {
	t.Helper()
	var line struct {
		Update struct {
			Kind    string `json:"sessionUpdate"`
			Message string `json:"messageId"`
			State   string `json:"state"`
			Content struct {
				Text string `json:"text"`
			} `json:"content"`
			Meta struct {
				Actor string   `json:"dev.theorem.legion/actingFor"`
				Went  []string `json:"dev.theorem.legion/deliveryIds"`
			} `json:"_meta"`
		} `json:"update"`
	}
	if err := json.Unmarshal(params, &line); err != nil {
		return ""
	}
	switch update := line.Update; update.Kind {
	case "user_message_chunk":
		return fmt.Sprintf("%s: %s, by %s", update.Message, update.Content.Text, update.Meta.Actor)
	case legionacp.UpdateMessageState:
		return update.Message + " is " + update.State
	case legionacp.UpdateSessionRewound:
		return strings.Join(update.Meta.Went, ", ") + " went"
	default:
		return ""
	}
}

func (v *viewer) saw(want ...string) {
	v.r.t.Helper()
	synctest.Wait()
	v.mu.Lock()
	defer v.mu.Unlock()
	got := slices.DeleteFunc(slices.Clone(v.states), func(text string) bool {
		return strings.HasPrefix(text, "answer ") && !slices.Contains(want, text)
	})
	if !slices.Equal(got, want) {
		v.r.t.Fatalf("the client saw\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func written(v *viewer, message, text string, meta map[string]any) map[string]any {
	with := map[string]any{legionacp.KeyDeliveryID: message}
	for key, value := range meta {
		with[key] = value
	}
	return map[string]any{"sessionId": v.r.opened, "prompt": []acp.ContentBlock{acp.TextBlock(text)}, "_meta": with}
}

func (v *viewer) steer(message, text, want string) {
	v.r.t.Helper()
	var got legionacp.SteeringResult
	v.call(&got, legionacp.MethodSteering, written(v, message, text, nil))
	if outcome := strings.TrimSpace(got.Outcome + " " + got.Reason); outcome != want {
		v.r.t.Fatalf("the message %s got the outcome %q, want %q", message, outcome, want)
	}
}

func (v *viewer) prompt(message, text string) string {
	v.r.t.Helper()
	v.asked++
	v.send(map[string]any{"id": v.asked, "method": acp.AgentMethodSessionPrompt, "params": written(v, message, text, nil)})
	return fmt.Sprint(v.asked)
}

func (v *viewer) sends(messages ...string) {
	v.r.t.Helper()
	for _, message := range messages {
		v.prompt(message, "Do "+message+".")
		pass(time.Second)
	}
}

func (v *viewer) ended(asked, want string) {
	v.r.t.Helper()
	synctest.Wait()
	v.mu.Lock()
	defer v.mu.Unlock()
	if got := string(v.answers[asked]); got != want {
		v.r.t.Fatalf("the prompt got the answer %q (%v), want %q", got, v.refused[asked], want)
	}
}

// waits checks that a prompt has no answer yet, and holds that the hub refused it because of a stop.
func (v *viewer) waits(asked string) {
	v.r.t.Helper()
	synctest.Wait()
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.answers[asked] != nil || v.refused[asked] != nil {
		v.r.t.Fatalf("the prompt got the answer %s (%v), want none yet", v.answers[asked], v.refused[asked])
	}
}

func (v *viewer) holds(asked string) {
	v.r.t.Helper()
	synctest.Wait()
	v.mu.Lock()
	defer v.mu.Unlock()
	if refusal := v.refused[asked]; refusal == nil || refusal.Code != -32600 || !strings.Contains(fmt.Sprint(refusal.Data), legionacp.ReasonStopped) {
		v.r.t.Fatalf("the prompt got the answer %s (%v), want that it is held", v.answers[asked], refusal)
	}
}

func steered(t *testing.T) *rig {
	t.Helper()
	r := newRig(t)
	r.agent.Steering, r.agent.Unshown = true, true
	r.launch()
	return r
}

func TestAMessageDuringATurnGoesIntoItOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		read, got := make(chan struct{}), 0
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			for {
				select {
				case text := <-turn.Steers():
					got++
					turn.Until(read)
					turn.ShowSteered(text)
				case <-turn.Done():
					return agentruntest.Outcome{Stop: acp.StopReasonCancelled}
				}
			}
		}
		writer, watcher := r.viewAs(ana, "write"), r.view("watch")
		r.turn("m-1", "Do it.").next()
		pass(time.Second)
		writer.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		writer.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		pass(time.Minute)
		seen := []string{"m-1: Do it., by ", "m-1 is saved", "m-81: Use main., by " + ana}
		watcher.saw(seen...)
		close(read)
		pass(time.Minute)
		watcher.saw(append(seen, "m-81 is saved")...)
		writer.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		watcher.saw(append(seen, "m-81 is saved", "m-81 is saved")...)
		if got != 1 {
			t.Fatalf("the program got the message %d times", got)
		}
	})
}

func TestAMessageWaitsForTheTurnOfAProgramWithoutSteering(t *testing.T) {
	const promptRequired, ended = `{"outcome":"promptRequired","reason":"noRunningTurn"}`, `{"stopReason":"end_turn"}`
	waits := func(v *viewer) string {
		v.asked++
		v.send(map[string]any{"id": v.asked, "method": legionacp.MethodSteering, "params": written(v, "m-81", "Use main.", nil)})
		return fmt.Sprint(v.asked)
	}
	for name, tc := range map[string]struct {
		ends agentruntest.Outcome
		then func(r *rig, v *viewer, turn string)
	}{
		"which ends": {then: func(r *rig, v *viewer, _ string) {
			asked := waits(v)
			pass(30 * time.Minute)
			v.ended(asked, "")
			pass(31 * time.Minute)
			v.ended(asked, promptRequired)
			v.ended(v.prompt("m-81", "Use main."), ended)
			v.saw("m-1: Do it., by ", "m-1 is saved", "answer "+asked, "m-81: Use main., by "+ana, "m-81 is saved", "answer "+fmt.Sprint(v.asked))
			wantPrompts(r.t, r, "Do it.", "Use main.")
		}},
		"which a person stops": {then: func(r *rig, v *viewer, turn string) {
			asked := waits(v)
			pass(30 * time.Minute)
			v.stop(turn)
			pass(time.Hour)
			v.ended(asked, `{"outcome":"promptRequired","reason":"stopped"}`)
			v.saw("m-1: Do it., by ", "m-1 is saved", "m-81 is dropped", "answer "+asked)
			wantPrompts(r.t, r, "Do it.")
		}},
		"which fails, as each new try does": {
			ends: agentruntest.Overloaded(),
			then: func(r *rig, v *viewer, _ string) {
				var answer json.RawMessage
				for range 10 {
					asked := waits(v)
					pass(65 * time.Minute)
					v.ended(asked, promptRequired)
					asked = v.prompt("m-81", "Use main.")
					pass(time.Minute)
					if answer = v.answers[asked]; answer != nil {
						break
					}
				}
				if string(answer) != ended {
					r.t.Fatalf("the message got the answer %q", answer)
				}
				pass(2 * time.Hour)
				wantPrompts(r.t, r, "Do it.", "new try", "new try", "new try", "Use main.")
			},
		},
		"while its client leaves and comes again": {then: func(r *rig, v *viewer, _ string) {
			waits(v)
			pass(10 * time.Minute)
			_ = v.conn.Close()
			pass(10 * time.Minute)
			again := r.viewAs(ana, "write")
			asked := waits(again)
			pass(30 * time.Minute)
			again.ended(asked, "")
			pass(11 * time.Minute)
			again.ended(asked, promptRequired)
			again.ended(again.prompt("m-81", "Use main."), ended)
			again.steer("m-81", "Use main.", legionacp.OutcomeInjected)
			pass(time.Hour)
			wantPrompts(r.t, r, "Do it.", "Use main.")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if turn.Text() == "Use main." {
						return agentruntest.Outcome{}
					}
					select {
					case <-time.After(time.Hour):
						return tc.ends
					case <-turn.Done():
						return agentruntest.Outcome{Stop: acp.StopReasonCancelled}
					}
				}
				r.launch()
				v := r.viewAs(ana, "write")
				turn := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn
				pass(time.Second)
				tc.then(r, v, turn)
			})
		})
	}
}

func TestAMessageWithoutATurnStartsOneAndAnswersAtItsEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		finish := make(chan struct{})
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			turn.Until(finish)
			return agentruntest.Outcome{}
		}
		first, second := r.viewAs(ana, "write"), r.viewAs(ben, "write")
		first.steer("m-81", "Use main.", free)
		asked := first.prompt("m-81", "Use main.")
		pass(time.Second)
		first.ended(asked, "")
		runs := r.daemon.last().Turn
		busy := second.prompt("m-82", "Stop that.")
		pass(time.Second)
		var data struct{ Reason, Turn string }
		if refused := second.refused[busy]; refused == nil || json.Unmarshal(refused.Data, &data) != nil || refused.Code != -32600 || data.Reason != "session_busy" || data.Turn != runs {
			t.Fatalf("a second prompt got the error %+v, want session_busy with the turn %s", refused, runs)
		}
		again := second.prompt("m-81", "Use main.")
		close(finish)
		pass(time.Second)
		first.ended(asked, `{"stopReason":"end_turn"}`)
		second.ended(again, `{"stopReason":"end_turn"}`)
		wantPrompts(t, r, "Use main.")
		second.saw("m-81: Use main., by "+ana, "m-81 is saved", "m-81 is saved")
	})
}

func TestARepeatedPromptGetsTheEndOfTheTurnThatTookIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			return turn.Hold()
		}
		v := r.viewAs(ana, "write")
		asked := v.prompt("m-81", "Use main.")
		pass(time.Second)
		v.wantStates("m-81", "saved")
		again := v.prompt("m-81", "Use main.")
		pass(time.Second)
		v.ended(again, "")
		v.stop(r.daemon.last().Turn)
		pass(time.Second)
		v.ended(asked, `{"stopReason":"cancelled"}`)
		v.ended(again, `{"stopReason":"cancelled"}`)
		v.ended(v.prompt("m-81", "Use main."), `{"stopReason":"cancelled"}`)
		r.dies()
		v = r.viewAs(ana, "write")
		v.ended(v.prompt("m-81", "Use main."), `{"stopReason":"cancelled"}`)
		wantPrompts(t, r, "Use main.")
	})
}

func TestTwoClientsSendTheSameMessageAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		got := 0
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			for {
				select {
				case text := <-turn.Steers():
					got++
					turn.ShowSteered(text)
				case <-turn.Done():
					return agentruntest.Outcome{Stop: acp.StopReasonCancelled}
				}
			}
		}
		first, second := r.viewAs(ana, "write"), r.viewAs(ben, "write")
		r.turn("m-1", "Do it.").next()
		pass(time.Second)
		for _, v := range []*viewer{first, second} {
			v.asked++
			v.write(map[string]any{"id": v.asked, "method": legionacp.MethodSteering, "params": written(v, "m-81", "Use main.", nil)})
		}
		pass(time.Second)
		for _, v := range []*viewer{first, second} {
			v.ended(fmt.Sprint(v.asked), `{"outcome":"injected"}`)
		}
		if got != 1 {
			t.Fatalf("the program got the message %d times", got)
		}
	})
}

func TestAMessageThatAClientSteeredIsNotBusyForTheDaemon(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		reads := make(chan struct{})
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			text := <-turn.Steers()
			turn.Until(reads)
			turn.ShowSteered(text)
			return turn.Hold()
		}
		v := r.viewAs(ana, "write")
		r.turn("m-1", "Do it.").next()
		pass(time.Second)
		v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		asked := r.turn("m-81", "Use main.")
		pass(time.Second)
		close(reads)
		if started, ok := asked.next().(launcherwire.TurnStarted); !ok || started.Turn != r.running() {
			t.Errorf("the daemon heard %+v of a message that is in the turn, want that it started with the turn %s", started, r.running())
		}
		wantPrompts(t, r, "Do it.")
	})
}

func TestAPersonsMessageStartsATurnAfterTheLastNewTry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.settings.NewTries = 0
		r.launch()
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if turn.Text() == "Fail." {
				turn.Show()
				return agentruntest.Overloaded()
			}
			return turn.Reply("Done.")
		}
		r.turn("m-1", "Fail.").next()
		pass(time.Hour)
		v := r.viewAs(ana, "write")
		asked := v.prompt("m-81", "Go on.")
		pass(time.Second)
		v.ended(asked, `{"stopReason":"end_turn"}`)
		wantPrompts(t, r, "Fail.", "Go on.")
	})
}

func TestAStopDropsAMessageThatTheModelDidNotRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			for {
				select {
				case text := <-turn.Steers():
					if turn.Text() == "Go on." {
						turn.ShowSteered(text)
						return agentruntest.Outcome{}
					}
				case <-turn.Done():
					return agentruntest.Outcome{Stop: acp.StopReasonCancelled}
				}
			}
		}
		v := r.viewAs(ana, "write")
		turn := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn
		pass(time.Second)
		v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		v.stop(turn)
		pass(10 * time.Second)
		seen := []string{"m-1: Do it., by ", "m-1 is saved", "m-81: Use main., by " + ana, "m-81 is dropped"}
		v.saw(seen...)
		v.steer("m-81", "Use main.", held)
		seen = append(seen, "m-81 is dropped", "answer "+fmt.Sprint(v.asked))
		v.saw(seen...)
		wantPrompts(t, r, "Do it.")
		v.steer("m-82", "Look.", free)
		r.turn("m-2", "Go on.").next()
		pass(time.Second)
		v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		pass(10 * time.Second)
		v.saw(append(seen, "m-2: Go on., by ", "m-2 is saved", "m-81: Use main., by "+ana, "m-81 is saved")...)
	})
}

// Claude Code needs a moment between the start of a turn and its first request to the model, and a client sends the message
// that a stop holds again as soon as a turn starts. The test program answers /usage itself, and here does not name it as a
// command, so that turn ends without a request.
func TestADroppedMessageWaitsForTheNextTurnToAskTheModel(t *testing.T) {
	for name, tc := range map[string]struct {
		next, answer string
		sees         []string
	}{
		"and goes into it": {
			"Go on.", `{"outcome":"injected"}`,
			[]string{"m-2: Go on., by ", "m-81: Use main., by " + ana, "m-81 is saved", "m-2 is saved"},
		},
		"and is held when it asks nothing": {
			"/usage", `{"outcome":"promptRequired","reason":"stopped"}`,
			[]string{"m-2: /usage, by ", "m-2 is saved", "m-81 is dropped"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.agent.Steering, r.agent.Unshown, r.agent.Local = true, true, []string{"usage"}
				r.agent.Before = func(prompt string) {
					if prompt == "Go on." {
						time.Sleep(time.Second)
					}
				}
				r.launch()
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if turn.Text() == "Go on." {
						turn.ShowSteered(<-turn.Steers())
					}
					return turn.Hold()
				}
				v := r.viewAs(ana, "write")
				turn := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn
				pass(time.Second)
				v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
				v.stop(turn)
				pass(10 * time.Second)
				seen := []string{"m-1: Do it., by ", "m-1 is saved", "m-81: Use main., by " + ana, "m-81 is dropped"}
				v.saw(seen...)
				next := r.turn("m-2", tc.next)
				pass(100 * time.Millisecond)
				running := r.running()
				if running == "" {
					t.Fatal("the next turn does not run")
				}
				again := v.asks("m-81", "Use main.")
				pass(100 * time.Millisecond)
				v.ended(again, "")
				pass(10 * time.Second)
				v.ended(again, tc.answer)
				v.saw(append(seen, tc.sees...)...)
				if started, ok := next.next().(launcherwire.TurnStarted); !ok || started.Turn != running {
					t.Errorf("the daemon heard %+v of the next message, want that it started with the turn %s", started, running)
				}
				wantPrompts(t, r, "Do it.", tc.next)
			})
		})
	}
}

func TestADroppedMessageIsHeldUntilATurnEndsWell(t *testing.T) {
	stopped := func(r *rig, v *viewer) {
		turn := r.turn("m-2", "Wait.").next().(launcherwire.TurnStarted).Turn
		pass(time.Second)
		v.stop(turn)
	}
	for name, tc := range map[string]struct {
		between func(*rig, *viewer)
		want    string
		says    []string
	}{
		"when the client was away":            {func(*rig, *viewer) {}, held, []string{"m-81 is dropped"}},
		"when the launcher began again":       {func(r *rig, _ *viewer) { r.dies() }, held, []string{"m-81 is dropped"}},
		"when the next turn is stopped too":   {stopped, held, []string{"m-81 is dropped"}},
		"when the next turn fails":            {func(r *rig, _ *viewer) { r.turn("m-2", "Fail.").next() }, held, []string{"m-81 is dropped"}},
		"but not after a turn that ends well": {func(r *rig, _ *viewer) { r.turn("m-2", "Go on.").next() }, free, nil},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.agent.Steering, r.agent.Unshown = true, true
				r.settings.NewTries = 0
				r.launch()
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					switch turn.Text() {
					case "Fail.":
						return agentruntest.Overloaded()
					case "Go on.":
						return agentruntest.Outcome{}
					default:
						return turn.Hold()
					}
				}
				first := r.viewAs(ana, "write")
				turn := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn
				pass(time.Second)
				first.steer("m-81", "Use main.", legionacp.OutcomeInjected)
				first.stop(turn)
				pass(10 * time.Second)
				tc.between(r, first)
				pass(10 * time.Second)

				again := r.viewAs(ana, "write")
				again.steer("m-81", "Use main.", tc.want)
				again.saw(tc.says...)
				if tc.want != held {
					return
				}
				asked := again.prompt("m-81", "Use main.")
				pass(time.Second)
				if refused := again.refused[asked]; refused == nil || refused.Code != -32600 || !strings.Contains(fmt.Sprint(refused.Data), legionacp.ReasonStopped) {
					t.Errorf("a prompt with the message that the stop holds got the error %+v, want %s", refused, legionacp.ReasonStopped)
				}
				again.saw("m-81 is dropped", "m-81 is dropped")
			})
		})
	}
}

// A command that asks the model nothing is no work, so a message that the stop holds does not go into it: Claude Code
// would run that message after the command. The command runs for half a second of the test program (localTime), so
// the test asks for it without waiting for the answer, and steers while it runs. The client that steers came before
// the command, so it sees the command too.
func TestADroppedMessageIsHeldWhileACommandThatAsksNothingRuns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Steering, r.agent.Unshown = true, true
		r.agent.Commands, r.agent.Local = []string{"usage"}, []string{"usage"}
		r.launch()
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			return turn.Hold()
		}
		first := r.viewAs(ana, "write")
		turn := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn
		pass(time.Second)
		first.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		first.stop(turn)
		pass(10 * time.Second)
		again := r.viewAs(ana, "write")
		usage := r.turn("m-2", "/usage")
		pass(100 * time.Millisecond)
		if r.running() == "" {
			t.Fatal("/usage does not run")
		}
		again.steer("m-81", "Use main.", held)
		again.saw("m-2: /usage, by ", "m-81 is dropped")
		if r.running() == "" {
			t.Fatal("/usage ended before the message came")
		}
		if _, started := usage.next().(launcherwire.TurnStarted); !started {
			t.Fatal("/usage got no turn")
		}
	})
}

func TestARepeatRightAfterAStopWaitsUntilItIsCertain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			return turn.Hold()
		}
		v := r.viewAs(ana, "write")
		turn := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn
		pass(time.Second)
		v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		v.stop(turn)
		pass(10 * time.Millisecond)
		v.asked++
		again := fmt.Sprint(v.asked)
		v.write(map[string]any{"id": v.asked, "method": legionacp.MethodSteering, "params": written(v, "m-81", "Use main.", nil)})
		seen := []string{"m-1: Do it., by ", "m-1 is saved", "m-81: Use main., by " + ana}
		pass(10 * time.Millisecond)
		v.saw(seen...)
		pass(10 * time.Second)
		v.ended(again, `{"outcome":"promptRequired","reason":"stopped"}`)
		v.saw(append(seen, "m-81 is dropped", "m-81 is dropped")...)
	})
}

func TestAStopSaysNothingOfAMessageWhenTheConversationCannotBeRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Steering, r.agent.Unshown = true, true
		var broken atomic.Bool
		r.wrap = func(program agentrun.Program) agentrun.Program { return unreadable{program, &broken} }
		r.launch()
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			return turn.Hold()
		}
		v := r.viewAs(ana, "write")
		turn := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn
		pass(time.Second)
		broken.Store(true)
		v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		v.stop(turn)
		pass(time.Minute)
		seen := []string{"m-1: Do it., by ", "m-1 is saved", "m-81: Use main., by " + ana}
		v.saw(seen...)
		asked := v.prompt("m-81", "Use main.")
		pass(time.Second)
		if refused := v.refused[asked]; refused == nil || refused.Code != -32603 {
			t.Fatalf("a repeat got the answer %q (%v), want an internal error", v.answers[asked], refused)
		}
		v.saw(seen...)
		broken.Store(false)
		v.steer("m-81", "Use main.", held)
		v.saw(append(seen, "m-81 is dropped")...)
		wantPrompts(t, r, "Do it.")
	})
}

type keeps struct{ agentrun.Program }

func (keeps) Keeps() bool { return true }

const longWork = 5 * time.Minute

// kept is a run of a program that keeps an unread message and gives it to the model late in the turn with the text
// "Go on.". While broken is true, the conversation cannot be read.
func kept(t *testing.T, end func(*agentruntest.Turn) agentruntest.Outcome) (r *rig, broken *atomic.Bool) {
	t.Helper()
	r, broken = newRig(t), new(atomic.Bool)
	r.agent.Steering, r.agent.Unshown, r.agent.Keeps, r.agent.Commands = true, true, true, []string{"compact", "usage"}
	r.settings.NewTries = 0
	r.wrap = func(program agentrun.Program) agentrun.Program { return keeps{unreadable{program, broken}} }
	r.launch()
	unread := make(chan string, 1)
	r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
		turn.Show()
		if turn.Text() == "Go on." {
			time.Sleep(longWork)
			turn.ShowSteered(<-unread)
			return turn.Hold()
		}
		select {
		case text := <-turn.Steers():
			unread <- text
			return end(turn)
		case <-turn.Done():
			return agentruntest.Outcome{Stop: acp.StopReasonCancelled}
		}
	}
	return r, broken
}

func TestAStopHoldsAMessageThatTheProgramKeepsUntilTheNextPrompt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, _ := kept(t, (*agentruntest.Turn).Hold)
		v := r.viewAs(ana, "write")
		turn := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn
		pass(time.Second)
		v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		v.stop(turn)
		v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		pass(10 * time.Minute)
		seen := []string{"m-1: Do it., by ", "m-1 is saved", "m-81: Use main., by " + ana, "m-81 is waiting"}
		v.saw(seen...)
		v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		v.prompt("m-81", "Use main.")
		pass(10 * time.Minute)
		seen = append(seen, "m-81 is waiting", "m-81 is waiting")
		v.saw(seen...)
		wantPrompts(t, r, "Do it.")

		r.turn("m-2", "Go on.").next()
		pass(longWork + 3*time.Second)
		seen = append(seen, "m-2: Go on., by ", "m-2 is saved", "m-81 is saved")
		v.saw(seen...)
		v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		v.saw(append(seen, "m-81 is saved")...)
		wantPrompts(t, r, "Do it.", "Go on.")
	})
}

const keptPointing = "at the very end of your turn, right before or right after this message"

// keeper is a run of a program that takes messages at the very end of a turn, after its last request to the model, and
// keeps them. So are the turn with the text "Do it." and each turn that the program starts itself, which end with outcome
// after that many messages. Each other turn gives the model what the program has kept, right behind its prompt, as Oh My
// Pi 19 does. died forgets that, as the death of the program does.
func keeper(t *testing.T, outcome agentruntest.Outcome, messages int) (r *rig, died func()) {
	t.Helper()
	r = newRig(t)
	r.agent.Steering, r.agent.Unshown, r.agent.Keeps, r.agent.Commands = true, true, true, []string{"usage"}
	r.settings.NewTries = 0
	r.wrap = func(program agentrun.Program) agentrun.Program { return keeps{program} }
	r.launch()
	var queue []string
	r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
		if turn.Prompt != nil && turn.Text() != "Do it." {
			turn.Show()
			for _, text := range queue {
				turn.ShowSteered(text)
			}
			queue = nil
			time.Sleep(time.Second)
			return agentruntest.Outcome{}
		}
		if turn.Prompt != nil {
			turn.Show()
		}
		for range messages {
			select {
			case text := <-turn.Steers():
				queue = append(queue, text)
			case <-turn.Done():
				return agentruntest.Outcome{Stop: acp.StopReasonCancelled}
			}
		}
		return outcome
	}
	return r, func() { queue = nil }
}

func promptedTurn(r *rig) { r.turn("m-1", "Do it.").next() }

func ownTurn(r *rig) {
	go r.agent.Work(r.agent.Play)
	synctest.Wait()
}

// No turn runs after the one that the message went into, so the launcher starts one. Its prompt has none of the words of
// the message: the program gives them to the model, and the agent would read them twice.
func TestAMessageThatTheProgramKeepsReachesTheModelOnceAfterTheTurn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		begins   func(*rig)
		outcome  agentruntest.Outcome
		messages []string
		prompts  []string
	}{
		"a turn of the launcher":                {promptedTurn, agentruntest.Outcome{}, []string{"Use main."}, []string{"Do it."}},
		"a turn of the launcher that fails":     {promptedTurn, agentruntest.Overloaded(), []string{"Use main."}, []string{"Do it."}},
		"a turn of the launcher, two messages":  {promptedTurn, agentruntest.Outcome{}, []string{"Use main.", "Use it now."}, []string{"Do it."}},
		"a turn that the program starts itself": {ownTurn, agentruntest.Outcome{}, []string{"Use main."}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r, _ := keeper(t, tc.outcome, len(tc.messages))
				v := r.viewAs(ana, "write")
				tc.begins(r)
				for i, text := range tc.messages {
					v.steer(fmt.Sprintf("m-8%d", i), text, legionacp.OutcomeInjected)
				}
				pass(time.Second)
				wantPrompts(t, r, tc.prompts...)
				pass(10 * time.Minute)
				want := append(tc.prompts, keptPointing)
				wantPrompts(t, r, want...)
				wantMarks(t, r)
				for i, text := range tc.messages {
					id := fmt.Sprintf("m-8%d", i)
					wantShown(t, r, text, 1)
					v.wantStates(id, "waiting", "saved")
					v.steer(id, text, legionacp.OutcomeInjected)
					for _, prompt := range r.prompts() {
						if strings.Contains(prompt, text) {
							t.Errorf("the prompt %q has the words of the message %q, which the program gives to the model itself", prompt, text)
						}
					}
				}
				r.turn("m-2", "And now?").next()
				pass(10 * time.Minute)
				wantPrompts(t, r, append(want, "And now?")...)
				for _, text := range tc.messages {
					wantShown(t, r, text, 1)
				}
			})
		})
	}
}

func TestAMessageThatTheProgramTookInAtTheLastMomentDoesNotReachTheModelTwice(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		ends   func(turn *agentruntest.Turn, text string) agentruntest.Outcome
		points bool
		states []string
	}{
		"the last request had it": {func(turn *agentruntest.Turn, text string) agentruntest.Outcome {
			turn.ShowSteered(text)
			return agentruntest.Outcome{}
		}, false, []string{"saved"}},
		"no request had it": {func(_ *agentruntest.Turn, text string) agentruntest.Outcome {
			return agentruntest.Outcome{Late: []string{text}}
		}, true, []string{"saved"}},
		"the last request had it, and its row comes after the launcher said that it waits": {func(turn *agentruntest.Turn, text string) agentruntest.Outcome {
			time.AfterFunc(4*time.Second, func() {
				turn.ShowSteered(text)
				turn.ShowAnswer()
			})
			return agentruntest.Outcome{}
		}, false, []string{"waiting", "saved"}},
	} {
		for kind, begins := range map[string]func(*rig){"a turn of the launcher": promptedTurn, "a turn that the program starts itself": ownTurn} {
			t.Run(kind+", "+name, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					r, _ := keeper(t, agentruntest.Outcome{}, 0)
					next := r.agent.Play
					r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
						if turn.Prompt != nil && turn.Text() != "Do it." {
							return next(turn)
						}
						if turn.Prompt != nil {
							turn.Show()
						}
						return tc.ends(turn, <-turn.Steers())
					}
					v := r.viewAs(ana, "write")
					begins(r)
					v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
					pass(time.Hour)
					var want []string
					if kind == "a turn of the launcher" {
						want = append(want, "Do it.")
					}
					if tc.points {
						want = append(want, keptPointing)
					}
					wantPrompts(t, r, want...)
					wantShown(t, r, "Use main.", 1)
					v.wantStates("m-81", tc.states...)
					wantMarks(t, r)
				})
			})
		}
	}
}

func TestAStopHoldsTheTurnForAMessageThatTheProgramKeeps(t *testing.T) {
	t.Parallel()
	for name, begins := range map[string]func(*rig){"a turn of the launcher": promptedTurn, "a turn that the program starts itself": ownTurn} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r, _ := keeper(t, agentruntest.Outcome{}, 2)
				v := r.viewAs(ana, "write")
				begins(r)
				v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
				before := r.prompts()
				v.stop(r.running())
				pass(time.Hour)
				wantPrompts(t, r, before...)
				v.wantStates("m-81", "waiting")
				r.turn("m-2", "Go on.").next()
				pass(time.Hour)
				wantPrompts(t, r, append(before, "Go on.")...)
				wantShown(t, r, "Use main.", 1)
				v.wantStates("m-81", "waiting", "saved")
				wantMarks(t, r)
			})
		})
	}
}

func TestTheTurnForAMessageThatTheProgramKeepsWaitsForTheGateToOpen(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, _ := keeper(t, agentruntest.Outcome{}, 1)
		v := r.viewAs(ana, "write")
		promptedTurn(r)
		v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		pass(time.Second)
		closeAdmission(t, r)
		pass(time.Hour)
		wantPrompts(t, r, "Do it.")
		openAdmission(t, r)
		pass(time.Minute)
		wantPrompts(t, r, "Do it.", keptPointing)
		wantShown(t, r, "Use main.", 1)
		v.wantStates("m-81", "waiting", "saved")
	})
}

func (r *rig) prompted(text string) (times int) {
	for _, prompt := range r.prompts() {
		if prompt == text {
			times++
		}
	}
	return times
}

func TestAMessageThatDiedWithTheProgramGetsATurnWithItsWords(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		lived    time.Duration
		messages []string
		shown    int
		repeats  bool
		start    time.Duration
		prompts  []string
	}{
		"before the launcher looked":                {lived: 100 * time.Millisecond, messages: []string{"Use main."}, prompts: []string{"Use main."}},
		"while the message waits":                   {lived: 3 * time.Second, messages: []string{"Use main."}, prompts: []string{"Use main."}},
		"two messages":                              {lived: 3 * time.Second, messages: []string{"Use main.", "Use it now."}, prompts: []string{"Use main.", "Use it now."}},
		"two messages, and a slow start":            {lived: 3 * time.Second, messages: []string{"Use main.", "Use it now."}, start: 10 * time.Second, prompts: []string{"Use main.", "Use it now."}},
		"two messages, the conversation has one":    {lived: 3 * time.Second, messages: []string{"Use main.", "Use it now."}, shown: 1, prompts: []string{"Use it now."}},
		"the conversation has it":                   {lived: 3 * time.Second, messages: []string{"Use main."}, shown: 1, prompts: []string{keptPointing}},
		"two messages, and their sender repeats":    {lived: 3 * time.Second, messages: []string{"Use main.", "Use it now."}, repeats: true, prompts: []string{"Use main.", "Use it now."}},
		"before the look, and their sender repeats": {lived: 100 * time.Millisecond, messages: []string{"Use main."}, repeats: true, prompts: []string{"Use main."}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r, died := keeper(t, agentruntest.Outcome{}, len(tc.messages))
				play, first := r.agent.Play, make(chan *agentruntest.Turn, 1)
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					if turn.Text() == "Do it." {
						first <- turn
					}
					return play(turn)
				}
				v := r.viewAs(ana, "write")
				promptedTurn(r)
				for i, text := range tc.messages {
					v.steer(fmt.Sprintf("m-8%d", i), text, legionacp.OutcomeInjected)
					pass(time.Millisecond)
				}
				pass(tc.lived)
				turn := <-first
				for _, text := range tc.messages[:tc.shown] {
					turn.ShowSteered(text)
				}
				died()
				if tc.start > 0 {
					ready := make(chan struct{})
					time.AfterFunc(tc.start, func() { close(ready) })
					r.agent.Hang = func() <-chan struct{} { return ready }
				}
				r.dies()
				pass(tc.start)
				v = r.viewAs(ana, "write")
				if tc.repeats {
					for i, text := range tc.messages {
						v.steer(fmt.Sprintf("m-8%d", i), text, legionacp.OutcomeInjected)
					}
				}
				pass(time.Hour)
				want := append([]string{"Do it."}, tc.prompts...)
				wantPrompts(t, r, want...)
				for i, text := range tc.messages {
					wantShown(t, r, text, 1)
					v.steer(fmt.Sprintf("m-8%d", i), text, legionacp.OutcomeInjected)
				}
				wantMarks(t, r)
				r.dies()
				pass(time.Hour)
				wantPrompts(t, r, want...)
			})
		})
	}
}

func TestAMessageOfATurnThatDiedGetsItsTurnAfterTheNewTry(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, died := keeper(t, agentruntest.Outcome{}, 2)
		v := r.viewAs(ana, "write")
		promptedTurn(r)
		v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		pass(3 * time.Second)
		died()
		r.dies()
		pass(time.Hour)
		if prompts := r.prompts(); len(prompts) != 3 || prompts[2] != "Use main." {
			t.Fatalf("the program got the prompts %q, want the turn that was cut off, its new try and then the words of the message", prompts)
		}
		wantShown(t, r, "Use main.", 1)
	})
}

func (r *rig) given(text string) (times int) {
	for _, request := range r.agent.Requests() {
		if request.Text() == text {
			times++
		}
	}
	return times
}

func (r *rig) wantGiven(when, text string, want int) {
	r.t.Helper()
	synctest.Wait()
	if got := r.given(text); got != want {
		r.t.Fatalf("%s the program got %q %d times, want %d; the prompts were %q", when, text, got, want, r.prompts())
	}
}

func readsIt(turn *agentruntest.Turn, text string) {
	turn.ShowSteered(text)
	turn.ShowAnswer()
}

func worksOn(turn *agentruntest.Turn, reads func(turn *agentruntest.Turn, text string)) agentruntest.Outcome {
	for works := time.After(longWork); ; {
		select {
		case text := <-turn.Steers():
			reads(turn, text)
		case <-works:
			return agentruntest.Outcome{}
		case <-turn.Done():
			return agentruntest.Outcome{Stop: acp.StopReasonCancelled}
		}
	}
}

func onTheWay(t *testing.T, program func(agentrun.Program) agentrun.Program, reads func(turn *agentruntest.Turn, text string), texts ...string) (r *rig, turns chan *agentruntest.Turn) {
	t.Helper()
	r, turns = newRig(t), make(chan *agentruntest.Turn, 20)
	r.agent.Steering, r.agent.Unshown, r.agent.Keeps, r.wrap = true, true, program != nil, program
	r.launch()
	r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
		turns <- turn
		turn.Show()
		if turn.Text() == "Do it." {
			return turn.Hold()
		}
		return worksOn(turn, reads)
	}
	v := r.viewAs(ana, "write")
	promptedTurn(r)
	for i, text := range texts {
		v.steer(fmt.Sprintf("m-8%d", i+1), text, legionacp.OutcomeInjected)
		pass(time.Millisecond)
	}
	return r, turns
}

func keepsAll(program agentrun.Program) agentrun.Program { return keeps{program} }

func TestAMessageOfATurnThatDiedGoesIntoTheOneThatGoesOn(t *testing.T) {
	t.Parallel()
	programDies := func(r *rig) { r.crash(); r.launch() }
	for name, tc := range map[string]struct {
		program func(agentrun.Program) agentrun.Program
		dies    func(*rig)
		repeats bool
	}{
		"the launcher died":                                     {keepsAll, (*rig).dies, false},
		"only the program died":                                 {keepsAll, programDies, false},
		"the launcher died, and the sender repeats it":          {keepsAll, (*rig).dies, true},
		"only the program died, and the sender repeats it":      {keepsAll, programDies, true},
		"the launcher died, and only the sender has its words":  {nil, (*rig).dies, true},
		"only the program died, and the sender alone has words": {nil, programDies, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r, _ := onTheWay(t, tc.program, readsIt, "Use main.")
				tc.dies(r)
				v := r.viewAs(ana, "write")
				if tc.repeats {
					v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
				}
				pass(time.Minute)
				wantShown(t, r, "Use main.", 1)
				wantPrompts(t, r, "Do it.", "was interrupted")
				v.saw("m-81: Use main., by "+ana, "m-81 is saved")
				v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
				pass(time.Hour)
				r.wantGiven("in all", "Use main.", 2)
				wantShown(t, r, "Use main.", 1)
				wantPrompts(t, r, "Do it.", "was interrupted")
				wantMarks(t, r)
			})
		})
	}
}

func TestARepeatGoesIntoTheTurnThatGoesOnWithANewDisk(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, _ := onTheWay(t, keepsAll, readsIt, "Use main.")
		r.crash()
		pass(time.Second)
		if err := errors.Join(os.RemoveAll(r.settings.Journal), os.RemoveAll(r.settings.Saved)); err != nil {
			t.Fatal(err)
		}
		r.settings.NewWorkspace, r.settings.CutTurn = time.Now().UTC(), true
		r.launch()
		pass(time.Second)
		v := r.viewAs(ana, "write")
		v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		pass(time.Minute)
		r.wantGiven("in the turn that goes on", "Use main.", 2)
		wantShown(t, r, "Use main.", 1)
		pass(time.Hour)
		r.wantGiven("in all", "Use main.", 2)
		wantPrompts(t, r, "Do it.", "was interrupted")
		v.wantStates("m-81", "saved")
	})
}

func TestAMessageThatTheConversationShowsSoonAfterTheRestartGoesInOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, turns := onTheWay(t, keepsAll, readsIt, "Use main.")
		r.dies()
		v := r.viewAs(ana, "write")
		v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		pass(time.Second)
		r.wantGiven("while the launcher still looks", "Use main.", 1)
		(<-turns).ShowSteered("Use main.")
		pass(time.Hour)
		r.wantGiven("in all", "Use main.", 1)
		wantShown(t, r, "Use main.", 1)
		v.wantStates("m-81", "saved")
	})
}

func TestTheNextLostMessageGoesInWhenTheConversationShowsTheOneBefore(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, _ := onTheWay(t, keepsAll, func(turn *agentruntest.Turn, text string) {
			time.Sleep(time.Minute)
			readsIt(turn, text)
		}, "Use main.", "Use it now.")
		r.dies()
		v := r.viewAs(ana, "write")
		pass(30 * time.Second)
		r.wantGiven("before the model read the first one", "Use main.", 2)
		r.wantGiven("before the model read the first one", "Use it now.", 1)
		pass(longWork / 2)
		r.wantGiven("after the model read the first one", "Use it now.", 2)
		wantPrompts(t, r, "Do it.", "was interrupted")
		pass(time.Hour)
		for i, text := range []string{"Use main.", "Use it now."} {
			r.wantGiven("in all", text, 2)
			wantShown(t, r, text, 1)
			v.wantStates(fmt.Sprintf("m-8%d", i+1), "saved")
		}
	})
}

func TestOfTwoLostMessagesOnlyTheOneThatEndsTheProgramIsRefused(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const ends, harmless = "Use main.", "Use it now."
		r, _ := onTheWay(t, keepsAll, func(turn *agentruntest.Turn, text string) {
			if text == ends {
				turn.Hold()
				return
			}
			readsIt(turn, text)
		}, ends, harmless)
		play := r.agent.Play
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if turn.Text() == ends {
				return turn.Hold()
			}
			return play(turn)
		}
		r.dies()
		pass(time.Minute)
		r.wantGiven("in the turn that goes on", ends, 2)
		r.wantGiven("in the turn that goes on", harmless, 1)
		r.dies()
		pass(time.Minute)
		r.wantGiven("in the turn after two deaths", ends, 2)
		r.wantGiven("in the turn after two deaths", harmless, 1)
		pass(longWork)
		r.wantGiven("in a turn of its own", ends, 3)
		r.wantGiven("in the turn of the other one", harmless, 1)
		r.dies()
		v := r.viewAs(ana, "write")
		pass(time.Hour)
		r.dies()
		pass(time.Hour)
		r.wantGiven("in all", ends, 3)
		r.wantGiven("in all", harmless, 2)
		wantShown(t, r, ends, 0)
		wantShown(t, r, harmless, 1)
		v.wantStates("m-81", "refused")
		v.wantStates("m-82", "saved")
	})
}

func (r *rig) editMessage(id string, change map[string]any) {
	r.t.Helper()
	file := filepath.Join(r.settings.Journal, "state.json")
	data, err := os.ReadFile(file)
	var state, known, message map[string]json.RawMessage
	err = errors.Join(err, json.Unmarshal(data, &state), json.Unmarshal(state["messages"], &known), json.Unmarshal(known[id], &message))
	if err != nil || message == nil {
		r.t.Fatalf("the journal has no message %s (%v)", id, err)
	}
	set := func(in map[string]json.RawMessage, key string, value any) {
		raw, err := json.Marshal(value)
		if err != nil {
			r.t.Fatal(err)
		}
		in[key] = raw
	}
	for key, value := range change {
		set(message, key, value)
	}
	set(known, id, message)
	set(state, "messages", known)
	if data, err = json.Marshal(state); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(file, data, 0o600); err != nil {
		r.t.Fatal(err)
	}
}

func TestAMessageThatDiedTwiceUnderTheReleaseBeforeGetsATurnOfItsOwn(t *testing.T) {
	t.Parallel()
	for name, saved := range map[string]map[string]any{
		"in two turns of its own":                      {"lost": 2},
		"in a turn that ran, and in one of its own":    {"lost": 1, "alone": true},
		"in two turns that ran, of which it says once": {"lost": 0, "alone": true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r, _ := onTheWay(t, keepsAll, readsIt, "Use main.")
				r.crash()
				r.editMessage("m-81", saved)
				r.launch()
				v := r.viewAs(ana, "write")
				pass(longWork - time.Minute)
				r.wantGiven("in the turn that goes on", "Use main.", 1)
				pass(time.Hour)
				r.wantGiven("in all", "Use main.", 2)
				wantPrompts(t, r, "Do it.", "was interrupted", "Use main.")
				wantShown(t, r, "Use main.", 1)
				v.wantStates("m-81", "saved")
			})
		})
	}
}

type unasked struct {
	agentrun.Program
	asks *atomic.Bool
}

func (u unasked) Extension(method string, params json.RawMessage) agentrun.Signal {
	signal := u.Program.Extension(method, params)
	signal.Asked = signal.Asked && u.asks.Load()
	return signal
}

func TestALostMessageGoesOnlyIntoWorkThatAskedTheModel(t *testing.T) {
	t.Parallel()
	for name, hold := range map[string]func(r *rig, turns chan *agentruntest.Turn) (release func()){
		"the turn has not asked the model": func(r *rig, turns chan *agentruntest.Turn) func() {
			var asks atomic.Bool
			r.wrap = func(program agentrun.Program) agentrun.Program { return keeps{unasked{program, &asks}} }
			r.dies()
			turn := <-turns
			return func() {
				asks.Store(true)
				turn.Request()
			}
		},
		"the program works by itself": func(r *rig, _ chan *agentruntest.Turn) func() {
			finish := make(chan struct{})
			r.worksFirst(finish)
			works := r.wrap
			r.wrap = func(program agentrun.Program) agentrun.Program { return keeps{works(program)} }
			r.dies()
			return func() { close(finish) }
		},
		"turn admission is closed": func(r *rig, _ chan *agentruntest.Turn) func() {
			r.dies()
			closeAdmission(r.t, r)
			return func() {
				if got := r.daemon.orders().AdmissionStatus(); got.InputSinceClose {
					r.t.Errorf("the runner says %+v, want that the lost message is no new input", got)
				}
				openAdmission(r.t, r)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r, turns := onTheWay(t, keepsAll, readsIt, "Use main.")
				<-turns
				release := hold(r, turns)
				pass(time.Minute)
				r.wantGiven("before", "Use main.", 1)
				release()
				pass(time.Minute)
				r.wantGiven("after", "Use main.", 2)
				wantPrompts(t, r, "Do it.", "was interrupted")
				wantShown(t, r, "Use main.", 1)
			})
		})
	}
}

func TestALostMessageThatTheRunningTurnDoesNotTakeGetsATurnOfItsOwn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		outcome string
		ends    bool
		given   int
	}{
		"the program says that no turn runs":                  {outcome: legionacp.OutcomePromptRequired, given: 8},
		"the program says so, and the turn ends then":         {outcome: legionacp.OutcomePromptRequired, ends: true, given: 3},
		"the program does not take it":                        {outcome: "failed", given: 3},
		"the program gives an answer that nobody understands": {outcome: "perhaps", given: 3},
		"the program takes no message during a turn":          {given: 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r, _ := onTheWay(t, keepsAll, func(*agentruntest.Turn, string) {}, "Use main.")
				ends, play := make(chan struct{}), r.agent.Play
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					if !tc.ends || turn.Text() == "Use main." {
						return play(turn)
					}
					turn.Show()
					turn.Until(ends)
					return agentruntest.Outcome{}
				}
				if r.agent.Steering = tc.outcome != ""; r.agent.Steering {
					r.agent.Steered = func(string) string {
						if tc.ends {
							close(ends)
							time.Sleep(10 * time.Millisecond)
						}
						return tc.outcome
					}
				}
				r.dies()
				v := r.viewAs(ana, "write")
				pass(time.Minute)
				if !tc.ends {
					r.wantGiven("in the turn that goes on", "Use main.", tc.given-1)
				}
				pass(time.Hour)
				r.wantGiven("in all", "Use main.", tc.given)
				wantPrompts(t, r, "Do it.", "was interrupted", "Use main.")
				wantShown(t, r, "Use main.", 1)
				v.wantStates("m-81", "saved")
			})
		})
	}
}

type silent struct{ agentrun.Program }

func (silent) Asks() bool { return false }

func keepsInSilence(program agentrun.Program) agentrun.Program { return silent{keeps{program}} }

func TestAMessageThatComesBeforeTheProgramBeganTheTurnGoesIntoIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		lost  bool
		early int
	}{
		"a lost message, once too early":       {true, 1},
		"a lost message, five times too early": {true, 5},
		"a new message, once too early":        {false, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var tries atomic.Int32
				texts, want := []string{"Use main."}, tc.early+2
				if !tc.lost {
					texts, want = nil, tc.early+1
				}
				r, _ := onTheWay(t, keepsInSilence, func(turn *agentruntest.Turn, text string) {
					if int(tries.Load()) > tc.early {
						readsIt(turn, text)
					}
				}, texts...)
				r.agent.Steered = func(string) string {
					if int(tries.Add(1)) > tc.early {
						return legionacp.OutcomeInjected
					}
					return legionacp.OutcomePromptRequired
				}
				r.dies()
				v := r.viewAs(ana, "write")
				if !tc.lost {
					v.asks("m-81", "Use main.")
				}
				pass(time.Minute)
				r.wantGiven("in the turn that goes on", "Use main.", want)
				wantShown(t, r, "Use main.", 1)
				pass(time.Hour)
				r.wantGiven("in all", "Use main.", want)
				wantPrompts(t, r, "Do it.", "was interrupted")
				wantShown(t, r, "Use main.", 1)
				v.wantStates("m-81", "saved")
			})
		})
	}
}

func TestALostMessageThatAStopMeetsOnItsWayWaitsForTheNextPrompt(t *testing.T) {
	t.Parallel()
	for name, works := range map[string]bool{"no turn follows": false, "a turn of the program follows": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r, _ := onTheWay(t, keepsInSilence, func(*agentruntest.Turn, string) {}, "Use main.")
				stopped := make(chan struct{})
				r.agent.Steered = func(string) string {
					<-stopped
					return legionacp.OutcomePromptRequired
				}
				r.dies()
				v := r.viewAs(ana, "write")
				pass(10 * time.Second)
				r.wantGiven("before the stop", "Use main.", 2)
				v.stop(r.running())
				pass(time.Second)
				close(stopped)
				if works {
					pass(100 * time.Millisecond)
					r.agent.Work(func(turn *agentruntest.Turn) agentruntest.Outcome {
						return worksOn(turn, func(*agentruntest.Turn, string) {})
					})
				}
				pass(time.Hour)
				r.wantGiven("after the stop", "Use main.", 2)
				v.wantStates("m-81", "waiting")
				r.turn("m-2", "Go on.").next()
				pass(time.Hour)
				r.wantGiven("in all", "Use main.", 3)
				wantPrompts(t, r, "Do it.", "was interrupted", "Go on.", "Use main.")
				wantShown(t, r, "Use main.", 1)
				v.wantStates("m-81", "waiting", "saved")
			})
		})
	}
}

func TestATryThatTheProgramRefusesIsNoDeathOfTheMessage(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var takes atomic.Bool
		r, _ := onTheWay(t, keepsAll, func(turn *agentruntest.Turn, text string) {
			if takes.Load() {
				readsIt(turn, text)
			}
		}, "Use main.")
		r.agent.Steered = func(string) string {
			if takes.Load() {
				return legionacp.OutcomeInjected
			}
			return "failed"
		}
		for want := 2; want <= 3; want++ {
			r.dies()
			pass(time.Minute)
			r.wantGiven("in a turn that does not take it", "Use main.", want)
		}
		takes.Store(true)
		r.dies()
		v := r.viewAs(ana, "write")
		pass(time.Minute)
		r.wantGiven("in the turn that takes it", "Use main.", 4)
		wantShown(t, r, "Use main.", 1)
		pass(time.Hour)
		r.wantGiven("in all", "Use main.", 4)
		wantPrompts(t, r, "Do it.", "was interrupted", "was interrupted", "was interrupted")
		v.wantStates("m-81", "saved")
	})
}

func TestARepeatWhileALostMessageIsOnItsWayBringsNoSecondOne(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		outcome string
		given   int
		prompts []string
	}{
		"the program takes it":         {legionacp.OutcomeInjected, 2, []string{"Do it.", "was interrupted"}},
		"the program does not take it": {"failed", 3, []string{"Do it.", "was interrupted", "Use main."}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r, _ := onTheWay(t, keepsAll, func(turn *agentruntest.Turn, text string) {
					if tc.outcome == legionacp.OutcomeInjected {
						readsIt(turn, text)
					}
				}, "Use main.")
				answer := make(chan struct{})
				r.agent.Steered = func(string) string {
					<-answer
					return tc.outcome
				}
				r.dies()
				v := r.viewAs(ana, "write")
				pass(10 * time.Second)
				r.wantGiven("before the repeat", "Use main.", 2)
				asked := v.asks("m-81", "Use main.")
				pass(10 * time.Second)
				v.waits(asked)
				close(answer)
				pass(time.Hour)
				v.ended(asked, `{"outcome":"injected"}`)
				r.wantGiven("in all", "Use main.", tc.given)
				wantShown(t, r, "Use main.", 1)
				wantPrompts(t, r, tc.prompts...)
			})
		})
	}
}

func TestACommandWaitsForALostMessageThatIsOnItsWay(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, _ := onTheWay(t, keepsAll, func(*agentruntest.Turn, string) {}, "Use main.")
		ends, answer, play := make(chan struct{}), make(chan struct{}), r.agent.Play
		r.agent.Commands = []string{"usage"}
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if turn.Text() == "Use main." {
				return play(turn)
			}
			turn.Show()
			<-ends
			return agentruntest.Outcome{}
		}
		r.agent.Steered = func(string) string {
			<-answer
			return legionacp.OutcomePromptRequired
		}
		r.dies()
		v := r.viewAs(ana, "write")
		pass(10 * time.Second)
		r.wantGiven("before the turn ended", "Use main.", 2)
		close(ends)
		pass(time.Second)
		asked := v.asks("m-82", "/usage")
		pass(2 * time.Second)
		v.waits(asked)
		close(answer)
		pass(time.Minute)
		v.ended(asked, `{"outcome":"promptRequired","reason":"command"}`)
		wantPrompts(t, r, "Do it.", "was interrupted", "Use main.")
	})
}

func TestALostMessageThatGetsNoAnswerGetsATurnOfItsOwn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, _ := onTheWay(t, keepsAll, func(*agentruntest.Turn, string) {}, "Use main.", "Use it now.")
		never := make(chan struct{})
		defer close(never)
		r.agent.Steered = func(string) string {
			<-never
			return legionacp.OutcomeInjected
		}
		r.dies()
		v := r.viewAs(ana, "write")
		pass(longWork - time.Minute)
		r.wantGiven("in the turn that goes on", "Use main.", 2)
		pass(longWork)
		wantPrompts(t, r, "Do it.", "was interrupted", "Use main.")
		pass(time.Hour)
		wantPrompts(t, r, "Do it.", "was interrupted", "Use main.", "Use it now.")
		for i, text := range []string{"Use main.", "Use it now."} {
			r.wantGiven("in all", text, 3)
			wantShown(t, r, text, 1)
			v.wantStates(fmt.Sprintf("m-8%d", i+1), "saved")
		}
	})
}

func TestTheEndOfTheProgramIsNoDeathOfAMessageThatComesDueThen(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, _ := onTheWay(t, keepsAll, readsIt, "Use main.")
		ends := make(chan struct{})
		r.host.last = ends
		r.dies()
		pass(100 * time.Millisecond)
		r.stop()
		pass(10 * time.Second)
		close(ends)
		if err := r.over(); err != nil {
			t.Fatal(err)
		}
		r.host.last = nil
		r.launch()
		pass(time.Minute)
		r.wantGiven("in the next run", "Use main.", 2)
		wantShown(t, r, "Use main.", 1)
		wantPrompts(t, r, "Do it.", "was interrupted", "was interrupted")
	})
}

func passUntil(t *testing.T, step time.Duration, holds func() bool) {
	t.Helper()
	for range 10_000 {
		if holds() {
			return
		}
		pass(step)
	}
	t.Fatal("what the test waits for did not come")
}

func TestNoNewTryGoesInWhenTheTurnTakesNoInputAnyMore(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ holds, releases func(r *rig, v *viewer) }{
		"a person stopped the turn": {
			func(r *rig, v *viewer) { v.stop(r.running()) },
			func(r *rig, _ *viewer) { r.turn("m-2", "Go on.").next() },
		},
		"turn admission closed": {
			func(r *rig, _ *viewer) { closeAdmission(r.t, r) },
			func(r *rig, _ *viewer) { openAdmission(r.t, r) },
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r, _ := onTheWay(t, keepsInSilence, func(*agentruntest.Turn, string) {}, "Use main.")
				play := r.agent.Play
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					if strings.Contains(turn.Text(), "was interrupted") {
						outcome := play(turn)
						if outcome.Stop == acp.StopReasonCancelled {
							time.Sleep(10 * time.Second)
						}
						return outcome
					}
					return play(turn)
				}
				r.agent.Steered = func(string) string { return legionacp.OutcomePromptRequired }
				r.dies()
				v := r.viewAs(ana, "write")
				passUntil(t, 10*time.Millisecond, func() bool { return r.given("Use main.") == 4 })
				tc.holds(r, v)
				pass(time.Minute)
				r.wantGiven("after three tries", "Use main.", 4)
				tc.releases(r, v)
				pass(time.Hour)
				r.wantGiven("in all", "Use main.", 5)
				wantShown(t, r, "Use main.", 1)
			})
		})
	}
}

func TestAStopKeepsALostMessageInTheProgramAsItKeepsANewOne(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ lost, going bool }{
		"a new message in the turn":             {},
		"a new message on its way into it":      {going: true},
		"a lost message in the turn":            {lost: true},
		"a lost message that is on its way now": {lost: true, going: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				texts := []string{"Use main."}
				if !tc.lost {
					texts = nil
				}
				r, _ := onTheWay(t, keepsAll, func(*agentruntest.Turn, string) {}, texts...)
				play := r.agent.Play
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					if turn.Text() != "Go on." {
						return play(turn)
					}
					turn.Show()
					time.Sleep(time.Minute)
					readsIt(turn, "Use main.")
					return agentruntest.Outcome{}
				}
				var hangs atomic.Bool
				goesOn, now := make(chan struct{}), make(chan struct{})
				close(now)
				r.agent.Hang = func() <-chan struct{} {
					if hangs.Load() {
						return goesOn
					}
					return now
				}
				r.dies()
				v := r.viewAs(ana, "write")
				hangs.Store(tc.going)
				if !tc.lost {
					v.asks("m-81", "Use main.")
				}
				pass(3 * time.Second)
				v.stop(r.running())
				pass(time.Second)
				close(goesOn)
				pass(time.Hour)
				given := r.given("Use main.")
				v.wantStates("m-81", "waiting")
				wantPrompts(t, r, "Do it.", "was interrupted")
				r.turn("m-2", "Go on.").next()
				pass(time.Hour)
				r.wantGiven("after the next prompt", "Use main.", given)
				wantPrompts(t, r, "Do it.", "was interrupted", "Go on.")
				wantShown(t, r, "Use main.", 1)
				v.saw("m-81: Use main., by "+ana, "m-81 is waiting", "m-2: Go on., by ", "m-2 is saved", "m-81 is saved")
			})
		})
	}
}

func TestALostMessageThatAStopHoldsWaitsForTheEndOfTheNextTurn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, _ := onTheWay(t, keepsAll, readsIt, "Use main.")
		v := r.viewAs(ana, "write")
		v.stop(r.running())
		pass(10 * time.Second)
		r.dies()
		pass(time.Hour)
		r.turn("m-2", "Go on.").next()
		pass(longWork - time.Minute)
		r.wantGiven("in the next turn", "Use main.", 1)
		pass(time.Hour)
		r.wantGiven("in all", "Use main.", 2)
		wantPrompts(t, r, "Do it.", "Go on.", "Use main.")
		wantShown(t, r, "Use main.", 1)
	})
}

func TestAfterAStopAMessageThatDiedWithTheProgramWaitsForTheNextPrompt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		lived time.Duration
		fails bool
	}{
		"before the launcher looked":                       {lived: 100 * time.Millisecond},
		"while the message waits":                          {lived: 10 * time.Second},
		"while the message waits, and the next turn fails": {lived: 10 * time.Second, fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r, died := keeper(t, agentruntest.Outcome{}, 2)
				play := r.agent.Play
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					outcome := play(turn)
					if tc.fails && turn.Text() == "Go on." {
						return agentruntest.Overloaded()
					}
					return outcome
				}
				v := r.viewAs(ana, "write")
				promptedTurn(r)
				v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
				v.stop(r.running())
				pass(tc.lived)
				died()
				r.dies()
				v = r.viewAs(ana, "write")
				pass(time.Hour)
				wantPrompts(t, r, "Do it.")
				v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
				v.wantStates("m-81", "waiting", "waiting")
				r.turn("m-2", "Go on.").next()
				pass(time.Hour)
				wantPrompts(t, r, "Do it.", "Go on.", "Use main.")
				wantShown(t, r, "Use main.", 1)
				v.wantStates("m-81", "waiting", "waiting", "saved")
				wantMarks(t, r)
			})
		})
	}
}

func TestAMessageThatDiedWithTheProgramWaitsForTheGateToOpen(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, died := keeper(t, agentruntest.Outcome{}, 1)
		v := r.viewAs(ana, "write")
		promptedTurn(r)
		v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		pass(3 * time.Second)
		died()
		r.dies()
		closeAdmission(t, r)
		pass(time.Hour)
		wantPrompts(t, r, "Do it.")
		openAdmission(t, r)
		pass(time.Minute)
		wantPrompts(t, r, "Do it.", "Use main.")
		wantShown(t, r, "Use main.", 1)
	})
}

func TestTheWordsOfAMessageOutliveTwoDeathsOfTheirTurn(t *testing.T) {
	t.Parallel()
	for deaths, want := range map[int]struct {
		shown  int
		states []string
	}{1: {1, []string{"saved"}}, 2: {1, []string{"saved"}}, 3: {0, []string{"refused"}}} {
		t.Run(fmt.Sprint(deaths), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r, died := keeper(t, agentruntest.Outcome{}, 1)
				play := r.agent.Play
				v := r.viewAs(ana, "write")
				promptedTurn(r)
				v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
				pass(3 * time.Second)
				died()
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					if turn.Text() == "Use main." {
						return turn.Hold()
					}
					return play(turn)
				}
				r.dies()
				for range deaths - 1 {
					pass(time.Hour)
					r.dies()
				}
				pass(time.Hour)
				if got := r.prompted("Use main."); got != deaths {
					t.Fatalf("the program got the words %d times, want %d: %q", got, deaths, r.prompts())
				}
				r.agent.Play = play
				r.dies()
				v = r.viewAs(ana, "write")
				pass(time.Hour)
				wantShown(t, r, "Use main.", want.shown)
				v.wantStates("m-81", want.states...)
				r.dies()
				pass(time.Hour)
				if got := r.prompted("Use main."); got != deaths+want.shown {
					t.Fatalf("the program got the words %d times, want %d: %q", got, deaths+want.shown, r.prompts())
				}
			})
		})
	}
}

func TestAStopOfTheTurnWithTheWordsOfAMessageDropsThem(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		state string
		shown int
	}{
		"the conversation does not show them": {"dropped", 0},
		"the conversation shows them":         {"saved", 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r, died := keeper(t, agentruntest.Outcome{}, 1)
				play := r.agent.Play
				v := r.viewAs(ana, "write")
				promptedTurn(r)
				v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
				pass(3 * time.Second)
				died()
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					if turn.Text() != "Use main." {
						return play(turn)
					}
					if tc.shown > 0 {
						turn.Show()
					}
					return turn.Hold().WithoutRow()
				}
				r.dies()
				v = r.viewAs(ana, "write")
				pass(time.Minute)
				v.stop(r.running())
				pass(time.Minute)
				v.wantStates("m-81", tc.state)
				r.dies()
				pass(time.Hour)
				wantPrompts(t, r, "Do it.", "Use main.")
				r.turn("m-2", "Go on.").next()
				pass(time.Hour)
				wantPrompts(t, r, "Do it.", "Use main.", "Go on.")
				wantShown(t, r, "Use main.", tc.shown)
			})
		})
	}
}

func TestAMessageThatTheProgramKeepsGetsOneTurnOnly(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		points func(turn *agentruntest.Turn) agentruntest.Outcome
		states []string
		marks  []string
	}{
		"the program does not give it to the model": {func(*agentruntest.Turn) agentruntest.Outcome { return agentruntest.Outcome{} }, []string{"waiting"}, []string{"m-81"}},
		"the turn fails for good": {func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.ShowSteered("Use main.")
			return agentruntest.Overloaded()
		}, []string{"waiting", "saved"}, []string{"m-81"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r, _ := keeper(t, agentruntest.Outcome{}, 1)
				first := r.agent.Play
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					if turn.Text() == "Do it." {
						return first(turn)
					}
					return tc.points(turn)
				}
				v := r.viewAs(ana, "write")
				promptedTurn(r)
				v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
				pass(5 * time.Hour)
				wantPrompts(t, r, "Do it.", keptPointing)
				v.wantStates("m-81", tc.states...)
				wantMarks(t, r, tc.marks...)
			})
		})
	}
}

func TestACommandWaitsForTheTurnOfAMessageThatTheProgramKeeps(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, _ := keeper(t, agentruntest.Outcome{}, 1)
		v := r.viewAs(ana, "write")
		promptedTurn(r)
		v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		pass(3 * time.Second)
		v.wantStates("m-81", "waiting")
		asked := v.asks("m-82", "/usage")
		v.waits(asked)
		wantPrompts(t, r, "Do it.")
		pass(10 * time.Second)
		v.ended(asked, `{"outcome":"promptRequired","reason":"command"}`)
		wantPrompts(t, r, "Do it.", keptPointing)
		wantShown(t, r, "Use main.", 1)
	})
}

func TestARepeatInTheNextTurnAfterAStopThatWasNotCertainGoesInOnce(t *testing.T) {
	for name, had := range map[string]bool{"the conversation has the first copy": true, "the conversation does not have it": false} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.agent.Steering, r.agent.Unshown = true, true
				var broken atomic.Bool
				r.wrap = func(program agentrun.Program) agentrun.Program { return unreadable{program, &broken} }
				r.launch()
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if had == (turn.Text() == "Do it.") {
						turn.ShowSteered(<-turn.Steers())
					}
					return turn.Hold()
				}
				v := r.viewAs(ana, "write")
				turn := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn
				pass(time.Second)
				broken.Store(true)
				v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
				v.stop(turn)
				pass(time.Minute)
				v.wantStates("m-81")
				broken.Store(false)
				r.turn("m-2", "Go on.").next()
				pass(time.Second)
				v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
				pass(time.Minute)
				wantPrompts(t, r, "Do it.", "Go on.")
				wantShown(t, r, "Use main.", 1)
				v.wantStates("m-81", "saved")
			})
		})
	}
}

func TestNoCommandStartsWhileTheProgramKeepsAMessage(t *testing.T) {
	for name, text := range map[string]string{"a compaction": "/compact keep the plan", "another command": "/usage"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r, broken := kept(t, (*agentruntest.Turn).Hold)
				v := r.viewAs(ana, "write")
				turn := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn
				pass(time.Second)
				v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
				v.stop(turn)
				broken.Store(true)
				asked := v.prompt("m-82", text)
				if got := <-r.compact(); !errors.Is(got.err, agentrun.ErrBusy) || !strings.Contains(got.err.Error(), "a message waits") {
					t.Fatalf("the controller's order was answered %+v, want busy with the message that waits", got)
				}
				pass(time.Minute)
				v.waits(asked)
				broken.Store(false)
				pass(time.Minute)
				v.holds(asked)
				v.steer("m-82", text, held)
				v.holds(v.prompt("m-82", text))
				pass(10 * time.Minute)
				wantPrompts(t, r, "Do it.")

				r.turn("m-2", "Go on.").next()
				pass(longWork + 3*time.Second)
				v.steer("m-82", text, "promptRequired command")
				v.stop(r.running())
				v.steer("m-82", text, free)
				v.prompt("m-82", text)
				pass(time.Second)
				wantPrompts(t, r, "Do it.", "Go on.", text)
				wantShown(t, r, "Use main.", 1)
			})
		})
	}
}

func TestACommandWaitsUntilItIsKnownThatTheModelReadTheLastMessage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, broken := kept(t, func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.ShowSteered("Use main.")
			return agentruntest.Outcome{}
		})
		v := r.viewAs(ana, "write")
		r.turn("m-1", "Do it.").next()
		pass(time.Second)
		broken.Store(true)
		v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		asked := v.prompt("m-82", "/usage")
		pass(time.Minute)
		v.waits(asked)
		wantPrompts(t, r, "Do it.")
		broken.Store(false)
		pass(time.Minute)
		wantPrompts(t, r, "Do it.", "/usage")
	})
}

func TestNothingIsSaidOfAKeptMessageWhileTheConversationCannotBeRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, broken := kept(t, (*agentruntest.Turn).Hold)
		v := r.viewAs(ana, "write")
		turn := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn
		pass(time.Second)
		broken.Store(true)
		v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		v.stop(turn)
		pass(time.Minute)
		v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		seen := []string{"m-1: Do it., by ", "m-1 is saved", "m-81: Use main., by " + ana}
		v.saw(seen...)
		broken.Store(false)
		pass(time.Minute)
		v.saw(append(seen, "m-81 is waiting")...)
		wantPrompts(t, r, "Do it.")
	})
}

func TestNoTurnStartsByItselfAfterAFullContextOrARefusal(t *testing.T) {
	overflow := agentruntest.Overloaded()
	overflow.Status, overflow.Terminal = 400, "prompt_too_long"
	for name, tc := range map[string]struct {
		outcome agentruntest.Outcome
		ends    string
		starts  bool
	}{
		"a full context": {overflow, "_failed", false},
		"a refusal":      {agentruntest.Outcome{Stop: acp.StopReasonRefusal}, "refusal", false},
		"another error":  {agentruntest.Overloaded(), "_failed", true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.agent.Steering, r.agent.Unshown = true, true
				r.settings.NewTries = 0
				r.launch()
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					if turn.Text() != "Do it." {
						return tc.outcome.WithoutRow()
					}
					turn.Show()
					<-turn.Steers()
					return tc.outcome
				}
				v := r.viewAs(ana, "write")
				r.turn("m-1", "Do it.").next()
				pass(time.Second)
				v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
				pass(time.Hour)
				want := []string{"Do it."}
				if tc.starts {
					want = append(want, "Use main.")
				}
				wantPrompts(t, r, want...)
				v.saw("m-1: Do it., by ", "m-1 is saved", "m-81: Use main., by "+ana, "m-81 is dropped")

				asked := v.prompt("m-82", "And this.")
				pass(time.Hour)
				v.ended(asked, `{"stopReason":"`+tc.ends+`"}`)
				wantPrompts(t, r, append(want, "And this.")...)
			})
		})
	}
}

func TestADroppedMessageStaysSoWhenTheNextTurnDoesNotTakeIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.settings.NewTries = 0
		r.launch()
		fail := make(chan struct{})
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if turn.Text() == "Do it." {
				return turn.Hold()
			}
			<-fail
			return agentruntest.Overloaded()
		}
		v := r.viewAs(ana, "write")
		turn := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn
		pass(time.Second)
		asked := v.asks("m-81", "Use main.")
		pass(time.Second)
		v.stop(turn)
		pass(10 * time.Second)
		v.ended(asked, `{"outcome":"promptRequired","reason":"stopped"}`)
		r.turn("m-2", "Go on.").next()
		pass(time.Second)
		asked = v.asks("m-81", "Use main.")
		pass(time.Second)
		v.ended(asked, "")
		close(fail)
		pass(10 * time.Second)
		v.ended(asked, `{"outcome":"promptRequired","reason":"stopped"}`)
		wantPrompts(t, r, "Do it.", "Go on.")
	})
}

func TestAStopHoldsAMessageUntilATurnEndsWell(t *testing.T) {
	for name, taken := range map[string]bool{"a turn fails": false, "a turn that took the message fails": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.agent.Steering, r.agent.Unshown = true, true
				r.settings.NewTries = 0
				r.launch()
				ends := make(chan agentruntest.Outcome)
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if turn.Text() == "Do it." {
						return turn.Hold()
					}
					return <-ends
				}
				v := r.viewAs(ana, "write")
				turn := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn
				pass(time.Second)
				v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
				v.stop(turn)
				pass(10 * time.Second)

				r.turn("m-2", "Go on.").next()
				pass(time.Second)
				if taken {
					v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
				}
				ends <- agentruntest.Overloaded()
				pass(time.Hour)
				v.steer("m-81", "Use main.", held)
				wantPrompts(t, r, "Do it.", "Go on.")

				r.turn("m-3", "Once more.").next()
				pass(time.Second)
				ends <- agentruntest.Outcome{}
				pass(time.Minute)
				v.steer("m-81", "Use main.", free)
				wantPrompts(t, r, "Do it.", "Go on.", "Once more.")
			})
		})
	}
}

func TestNoNewTryStartsAfterTheModelRefusedATurnOfTheProgram(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		r.agent.Refuse = refusesOnce()
		v := r.viewAs(ana, "write")
		v.ended(v.prompt("m-81", "Do it."), `{"stopReason":"_failed"}`)
		r.agent.Work(func(*agentruntest.Turn) agentruntest.Outcome {
			return agentruntest.Outcome{Stop: acp.StopReasonRefusal}
		})
		pass(time.Hour)
		v.steer("m-81", "Do it.", held)
		wantPrompts(t, r, "Do it.")
	})
}

func TestAPromptWithADroppedMessageStartsATurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if turn.Text() == "Do it." {
				turn.Show()
				return turn.Hold()
			}
			return turn.Reply("Done.")
		}
		v := r.viewAs(ana, "write")
		turn := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn
		pass(time.Second)
		v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		v.stop(turn)
		pass(10 * time.Second)
		r.turn("m-2", "Go on.").next()
		pass(10 * time.Second)
		v.steer("m-81", "Use main.", free)
		v.ended(v.prompt("m-81", "Use main."), `{"stopReason":"end_turn"}`)
		wantPrompts(t, r, "Do it.", "Go on.", "Use main.")
		v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		wantPrompts(t, r, "Do it.", "Go on.", "Use main.")
	})
}

func TestAMessageThatATurnDidNotReadGetsATurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if turn.Text() == "Do it." {
				<-turn.Steers()
			}
			return agentruntest.Outcome{}
		}
		v := r.viewAs(ana, "write")
		r.turn("m-1", "Do it.").next()
		pass(time.Second)
		v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		pass(time.Minute)
		wantPrompts(t, r, "Do it.", "Use main.")
		v.saw("m-1: Do it., by ", "m-1 is saved", "m-81: Use main., by "+ana, "m-81 is saved")
	})
}

func TestEachMessageThatATurnDidNotReadGetsItsTurnAtTheEndOfTheOneBefore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		var idle []time.Duration
		ended := time.Now()
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			idle = append(idle, time.Since(ended))
			turn.Show()
			if turn.Text() == "Do it." {
				<-turn.Steers()
				<-turn.Steers()
				<-turn.Steers()
			}
			time.Sleep(10*time.Minute + 3*time.Second)
			ended = time.Now()
			return agentruntest.Outcome{}
		}
		v := r.viewAs(ana, "write")
		r.turn("m-1", "Do it.").next()
		pass(time.Second)
		for _, id := range []string{"m-81", "m-82", "m-83"} {
			v.steer(id, "Use "+id+".", legionacp.OutcomeInjected)
		}
		pass(time.Hour)
		if len(idle) != 4 || slices.Max(idle) > 2*time.Second {
			t.Errorf("the agent waited %v before its turns, want 4 turns and never more than 2 seconds", idle)
		}
	})
}

func TestAMessageThatAppearsSoonAfterItsTurnGetsNoTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			text := <-turn.Steers()
			time.AfterFunc(time.Second, func() {
				turn.ShowSteered(text)
				turn.ShowAnswer()
			})
			return agentruntest.Outcome{}
		}
		v := r.viewAs(ana, "write")
		r.turn("m-1", "Do it.").next()
		pass(time.Second)
		v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		pass(time.Hour)
		wantPrompts(t, r, "Do it.")
		v.saw("m-1: Do it., by ", "m-1 is saved", "m-81: Use main., by "+ana, "m-81 is saved")
	})
}

func (v *viewer) asks(message, text string) string {
	v.r.t.Helper()
	v.asked++
	v.send(map[string]any{"id": v.asked, "method": legionacp.MethodSteering, "params": written(v, message, text, nil)})
	return fmt.Sprint(v.asked)
}

func TestARepeatWaitsUntilTheProgramHasTheMessage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		var hangs atomic.Bool
		goesOn, now := make(chan struct{}), make(chan struct{})
		close(now)
		r.agent.Hang = func() <-chan struct{} {
			if hangs.Load() {
				return goesOn
			}
			return now
		}
		r.agent.Steering, r.agent.Unshown = true, true
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			return turn.Hold()
		}
		r.launch()
		v := r.viewAs(ana, "write")
		r.turn("m-1", "Do it.").next()
		pass(time.Second)
		hangs.Store(true)
		first := v.asks("m-81", "Use main.")
		pass(time.Second)
		second := v.asks("m-81", "Use main.")
		pass(time.Second)
		v.ended(first, "")
		v.ended(second, "")
		close(goesOn)
		pass(time.Second)
		v.ended(first, `{"outcome":"injected"}`)
		v.ended(second, `{"outcome":"injected"}`)
	})
}

func TestAPromptWaitsForTheInterruptedWorkThatCannotStartYet(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		runs := 0
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if runs++; runs < 3 {
				return turn.Hold()
			}
			return agentruntest.Outcome{}
		}
		r.turn("m-1", "Do it.").next()
		r.crash()
		own := false
		var back func()
		r.daemon.onChange = func(state agentrun.State) {
			own = own || state.Turn != ""
			if own && state.Turn == "" && back == nil {
				back = r.journalAway()
			}
		}
		finish := make(chan struct{})
		r.worksFirst(finish)
		r.launch()
		close(finish)
		pass(time.Second)
		if back == nil {
			t.Fatal("the journal was there all the time, so this test shows nothing")
		}
		v := r.viewAs(ana, "write")
		asked := v.prompt("m-81", "Use main.")
		pass(time.Second)
		v.ended(asked, "")
		back()
		pass(time.Minute)
		if refusal := v.refused[asked]; refusal == nil || !strings.Contains(fmt.Sprint(refusal.Data), "session_busy") {
			t.Fatalf("the prompt got the answer %s and the error %v, want that the session is busy", v.answers[asked], refusal)
		}
		wantPrompts(t, r, "Do it.", "was interrupted")
	})
}

func TestNoMessageGoesIntoATurnThatIsStopped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			<-turn.Done()
			time.Sleep(3 * time.Second)
			return agentruntest.Outcome{Stop: acp.StopReasonCancelled}
		}
		v := r.viewAs(ana, "write")
		turn := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn
		pass(time.Second)
		v.stop(turn)
		pass(time.Second)
		asked := v.asks("m-81", "Use main.")
		pass(time.Second)
		v.ended(asked, "")
		pass(10 * time.Second)
		v.ended(asked, `{"outcome":"promptRequired","reason":"noRunningTurn"}`)
		for _, request := range r.agent.Requests() {
			if request.Method == legionacp.MethodSteering {
				t.Fatalf("the program got the message %s during a turn that was stopped", request.Params)
			}
		}
	})
}

type withholds struct{ agentrun.Program }

func (withholds) Withholds() map[string]string {
	return map[string]string{"plan": legionacp.ReasonPlanMode}
}

func TestMessagesThatClaudeCodeReadsTogetherGetNoTurnOfTheirOwn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		texts := make(chan string, 2)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			texts <- <-turn.Steers()
			texts <- <-turn.Steers()
			return agentruntest.Outcome{}
		}
		v := r.viewAs(ana, "write")
		r.turn("m-1", "Do it.").next()
		pass(time.Second)
		v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		pass(10 * time.Millisecond)
		v.steer("m-82", "Be quick.", legionacp.OutcomeInjected)
		r.agent.Work(func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.ShowSteered(<-texts, <-texts)
			return turn.Reply("Done.")
		})
		pass(time.Hour)
		wantPrompts(t, r, "Do it.")
		v.saw("m-1: Do it., by ", "m-1 is saved", "m-81: Use main., by "+ana, "m-82: Be quick., by "+ana, "m-81 is saved", "m-82 is saved")
	})
}

func (v *viewer) wantReason(asked, want string) {
	v.r.t.Helper()
	synctest.Wait()
	refusal := v.refused[asked]
	var data struct{ Reason string }
	if refusal == nil || refusal.Code != -32600 || json.Unmarshal(refusal.Data, &data) != nil || data.Reason != want {
		v.r.t.Fatalf("the request got %q or the error %+v, want the reason %s", v.answers[asked], refusal, want)
	}
}

func TestAMessageThatIsAWithheldCommandNeverGoesIn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Steering, r.agent.Unshown = true, true
		r.agent.Commands = []string{"plan", "compact"}
		r.wrap = func(program agentrun.Program) agentrun.Program { return withholds{program} }
		r.launch()
		v := r.viewAs(ana, "write")
		if !slices.Equal(v.commands, []string{"compact"}) {
			t.Fatalf("who joins gets the commands %q, want only compact", v.commands)
		}
		var seen []string
		for i, text := range []string{"/plan", "/plan do this", "/Plan\nnow", " / PLAN "} {
			for _, method := range []string{legionacp.MethodSteering, acp.AgentMethodSessionPrompt} {
				id := fmt.Sprintf("m-%d", i)
				v.asked++
				v.send(map[string]any{"id": v.asked, "method": method, "params": written(v, id, text, nil)})
				v.wantReason(fmt.Sprint(v.asked), "plan_mode")
				seen = append(seen, id+" is refused")
			}
		}
		v.saw(seen...)
		for i, text := range []string{"/planned", "/compact", "Use /plan here."} {
			v.ended(v.prompt(fmt.Sprintf("m-1%d", i), text), `{"stopReason":"end_turn"}`)
		}
		wantPrompts(t, r, "/planned", "/compact", "Use /plan here.")
	})
}

func TestAMessageGoesInOnceOverARestart(t *testing.T) {
	for name, tc := range map[string]struct {
		shown bool
		later time.Duration
	}{
		"the conversation shows it":                 {shown: true, later: time.Second},
		"the conversation shows it, not yet proven": {shown: true, later: 20 * time.Millisecond},
		"the conversation does not show it":         {later: time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := steered(t)
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					select {
					case text := <-turn.Steers():
						if tc.shown {
							time.Sleep(10 * time.Millisecond)
							turn.ShowSteered(text)
						}
					case <-turn.Done():
					}
					return turn.Hold()
				}
				v := r.viewAs(ana, "write")
				r.turn("m-1", "Do it.").next()
				pass(time.Second)
				v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Reply("Done.") }
				pass(tc.later)
				r.dies()
				pass(time.Minute)
				v = r.viewAs(ana, "write")
				if tc.shown {
					v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
					v.saw("m-81 is saved")
					return
				}
				v.steer("m-81", "Use main.", free)
				asked := v.prompt("m-81", "Use main.")
				pass(time.Second)
				v.ended(asked, `{"stopReason":"end_turn"}`)
				v.saw("m-81: Use main., by "+ana, "m-81 is saved")
			})
		})
	}
}

func commanded(t *testing.T) *rig {
	t.Helper()
	return commandedBy(t, nil)
}

func commandedBy(t *testing.T, wrap func(agentrun.Program) agentrun.Program) *rig {
	t.Helper()
	r := newRig(t)
	r.wrap = wrap
	r.agent.Steering, r.agent.Unshown = true, true
	r.agent.Commands = []string{"compact"}
	r.launch()
	return r
}

func TestACommandOfTheProgramIsSavedAtTheEndOfItsTurn(t *testing.T) {
	for name, tc := range map[string]struct {
		text string
		play func(*agentruntest.Turn) agentruntest.Outcome
		wrap func(agentrun.Program) agentrun.Program
		stop bool
		want string
	}{
		"also when the program names neither it nor its prompt": {text: "/plan the work", play: func(*agentruntest.Turn) agentruntest.Outcome { return agentruntest.Outcome{} }, want: "end_turn",
			wrap: func(program agentrun.Program) agentrun.Program { return namesNoPrompt{program} }},
		"also when the program does not name it": {text: "/plan the work", play: func(*agentruntest.Turn) agentruntest.Outcome { return agentruntest.Outcome{} }, want: "end_turn"},
		"when it completed":                      {play: func(*agentruntest.Turn) agentruntest.Outcome { return agentruntest.Outcome{} }, want: "end_turn"},
		"when it failed":                         {play: func(*agentruntest.Turn) agentruntest.Outcome { return agentruntest.Overloaded() }, want: "_failed"},
		"when a person stopped it": {play: func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Hold() }, stop: true,
			want: "cancelled"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r, text := commandedBy(t, tc.wrap), cmp.Or(tc.text, "/compact keep the plan")
				r.agent.Play = tc.play
				v := r.viewAs(ana, "write")
				v.steer("m-81", text, free)
				asked := v.prompt("m-81", text)
				if tc.stop {
					pass(time.Second)
					v.saw("m-81: " + text + ", by " + ana)
					v.stop(r.running())
				}
				v.ended(asked, `{"stopReason":"`+tc.want+`"}`)
				if tc.text != "" {
					pass(time.Minute)
				}
				v.saw("m-81: "+text+", by "+ana, "m-81 is saved")
				v.ended(v.prompt("m-81", text), `{"stopReason":"`+tc.want+`"}`)
				r.dies()
				v = r.viewAs(ana, "write")
				v.steer("m-81", text, legionacp.OutcomeInjected)
				v.saw("m-81 is saved")
				if got := r.prompts(); got[0] != text || slices.Contains(got[1:], got[0]) {
					t.Fatalf("the program got the prompts %q, want the command once", got)
				}
			})
		})
	}
}

func TestTheMessageOfATurnIsSavedWhenASteeredOneIsShownFirst(t *testing.T) {
	for name, first := range map[string]string{"a message": "Use main.", "a command": "/compact"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := commanded(t)
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.ShowSteered(<-turn.Steers())
					turn.ShowAnswer()
					time.Sleep(time.Minute)
					if turn.Text() != "/compact" {
						turn.Show()
					}
					return agentruntest.Outcome{}
				}
				v := r.viewAs(ana, "write")
				asked := v.prompt("m-81", first)
				pass(time.Second)
				v.steer("m-82", "Read the log.", legionacp.OutcomeInjected)
				pass(2 * time.Minute)
				v.ended(asked, `{"stopReason":"end_turn"}`)
				v.saw("m-81: "+first+", by "+ana, "m-82: Read the log., by "+ana, "m-82 is saved", "m-81 is saved")
				v.steer("m-81", first, legionacp.OutcomeInjected)
				r.dies()
				if got := strings.Join(r.view("watch").messages(), "\n"); first != "/compact" && !strings.Contains(got, fmt.Sprintf("%q: %s by %q", "m-81", first, ana)) {
					t.Fatalf("after a restart the messages are\n%s\nwant m-81 by %s", got, ana)
				}
			})
		})
	}
}

func TestACommandGoesInAgainWhenTheProgramDiedInItsTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := commanded(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if turn.Text() == "/compact" {
				return turn.Hold()
			}
			return turn.Reply("Done.")
		}
		r.turn("m-1", "Do it.").next()
		pass(time.Second)
		v := r.viewAs(ana, "write")
		v.prompt("m-81", "/compact")
		pass(time.Second)
		r.crash()
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if turn.Text() != "/compact" {
				turn.Show()
			}
			return agentruntest.Outcome{}
		}
		r.launch()
		pass(time.Minute)
		v = r.viewAs(ana, "write")
		v.steer("m-81", "/compact", free)
		v.ended(v.prompt("m-81", "/compact"), `{"stopReason":"end_turn"}`)
		v.saw("m-81: /compact, by "+ana, "m-81 is saved")
	})
}

func TestACommandDoesNotGoIntoATurnThatRuns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := commanded(t)
		finish := make(chan struct{})
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			for {
				select {
				case text := <-turn.Steers():
					turn.ShowSteered(text)
				case <-finish:
					return agentruntest.Outcome{}
				}
			}
		}
		v := r.viewAs(ana, "write")
		r.turn("m-1", "Do it.").next()
		pass(time.Second)
		v.steer("m-81", "/compact", "promptRequired command")
		v.steer("m-82", "/compaction is slow.", legionacp.OutcomeInjected)
		close(finish)
		pass(time.Second)
		v.steer("m-81", "/compact", free)
		wantPrompts(t, r, "Do it.")
		v.saw("m-1: Do it., by ", "m-1 is saved", "m-82: /compaction is slow., by "+ana, "m-82 is saved")
	})
}
