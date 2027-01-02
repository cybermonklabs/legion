package agentrun_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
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

const rewound = `{"rewound":true}`

func (v *viewer) reads(params json.RawMessage) {
	var line struct {
		Update struct {
			Cursor string `json:"cursorId"`
			Meta   struct {
				Message string `json:"dev.theorem.legion/deliveryId"`
			} `json:"_meta"`
		} `json:"update"`
		Meta struct {
			Line int64 `json:"dev.theorem.legion/line"`
		} `json:"_meta"`
	}
	if err := json.Unmarshal(params, &line); err != nil {
		return
	}
	v.head = max(v.head, line.Meta.Line)
	if line.Update.Meta.Message != "" {
		v.cursors[line.Update.Meta.Message] = line.Update.Cursor
	}
}

func (v *viewer) takesBack(message string) string {
	v.r.t.Helper()
	v.mu.Lock()
	head := v.head
	v.mu.Unlock()
	return v.takesBackAfter(message, head)
}

func (v *viewer) takesBackAfter(message string, head int64) string {
	v.r.t.Helper()
	v.send(v.takeBack(message, head))
	return fmt.Sprint(v.asked)
}

func (v *viewer) takeBack(message string, head int64) map[string]any {
	v.r.t.Helper()
	v.mu.Lock()
	cursor := v.cursors[message]
	v.mu.Unlock()
	if cursor == "" {
		v.r.t.Fatalf("no cursor came for %s", message)
	}
	v.asked++
	return map[string]any{"id": v.asked, "method": legionacp.MethodRewind, "params": map[string]any{
		"sessionId": v.r.opened, "cursorId": cursor, "_meta": map[string]any{legionacp.KeyHeadSeq: head},
	}}
}

func (v *viewer) gets(asked, want string) {
	v.r.t.Helper()
	synctest.Wait()
	v.mu.Lock()
	defer v.mu.Unlock()
	got := string(v.answers[asked])
	if refusal := v.refused[asked]; refusal != nil {
		got = fmt.Sprintf("%d %s", refusal.Code, refusal.Data)
	}
	if got != want && (!strings.HasPrefix(want, "-") || !strings.HasPrefix(got, want)) {
		v.r.t.Fatalf("the client got %q, want %q", got, want)
	}
}

func (v *viewer) isTakenBack(messages ...string) {
	v.r.t.Helper()
	for _, message := range messages {
		v.gets(v.steers(message, "Again."), `-32600 {"reason":"taken_back"}`)
		v.gets(v.prompt(message, "Again."), `-32600 {"reason":"taken_back"}`)
	}
}

func (v *viewer) steers(message, text string) string {
	v.r.t.Helper()
	v.asked++
	v.send(map[string]any{"id": v.asked, "method": legionacp.MethodSteering, "params": written(v, message, text, nil)})
	return fmt.Sprint(v.asked)
}

func rewindable(t *testing.T) *rig {
	t.Helper()
	r := rewinding(t)
	r.launch()
	return r
}

func rewinding(t *testing.T) *rig {
	t.Helper()
	r := newRig(t)
	r.agent.Steering, r.agent.Unshown = true, true
	r.agent.Rewinds = func(string) (string, *acp.RequestError) { return "", nil }
	return r
}

func holdsOn(message string) func(*agentruntest.Turn) agentruntest.Outcome {
	return func(turn *agentruntest.Turn) agentruntest.Outcome {
		if !strings.Contains(turn.Text(), message) {
			return turn.Reply("OK")
		}
		turn.Show()
		return turn.Hold()
	}
}

func TestAMessageIsTakenBackWithAllThatCameAfterIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := rewindable(t)
		writer, watcher := r.viewAs(ana, "write"), r.view("watch")
		writer.sends("m-1", "m-2", "m-3")
		if writer.cursors["m-1"] != "" {
			t.Fatal("the first message has a cursor, which it has with no real program")
		}
		writer.gets(writer.takesBack("m-2"), rewound)
		taken := r.got(legionacp.MethodRewind)
		if len(taken) != 1 || !strings.Contains(string(taken[0].Params), writer.cursors["m-2"]) || cancels(r) != 0 {
			t.Fatalf("the program got %s and %d stops, want the cursor of m-2 and no stop", taken, cancels(r))
		}
		if got := watcher.lines[len(watcher.lines)-1]; got != ana+" took back all from line 8 on" {
			t.Fatalf("the others got %q", got)
		}
		writer.gets(writer.takesBack("m-2"), "-32602")
		writer.gets(writer.takesBack("m-3"), "-32602")
		writer.isTakenBack("m-2", "m-3")
		writer.steer("m-1", "Do m-1.", legionacp.OutcomeInjected)
		pass(time.Hour)
		r.crash()
		r.launch()
		writer = r.viewAs(ana, "write")
		if got := writer.earlier(); slices.ContainsFunc(got, func(line string) bool { return strings.Contains(line, "m-2") || strings.Contains(line, "m-3") }) {
			t.Errorf("after a new start the lines are %q", got)
		}
		writer.isTakenBack("m-2", "m-3")
		pass(time.Hour)
		writer.sends("m-4")
		wantPrompts(t, r, "Do m-1.", "Do m-2.", "Do m-3.", "Do m-4.")
		writer.gets(writer.takesBack("m-4"), rewound)
	})
}

func TestWhoTakesAMessageBackHearsWhatWentBeforeTheAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := rewindable(t)
		writer := r.viewAs(ana, "write")
		writer.sends("m-1", "m-2", "m-3")
		asked := writer.takesBack("m-2")
		writer.gets(asked, rewound)
		writer.saw("m-1: Do m-1., by "+ana, "m-1 is saved", "m-2: Do m-2., by "+ana, "m-2 is saved", "m-3: Do m-3., by "+ana, "m-3 is saved",
			"m-2, m-3 went", "answer "+asked)
	})
}

// leaves is a program that keeps messages, and the conversation of which shows none of them when gone is true.
type leaves struct {
	keeps
	gone *atomic.Bool
}

func (l leaves) Shows(conversation string, sent []string) (agentrun.Shown, error) {
	if l.gone.Load() {
		return agentrun.Shown{}, nil
	}
	return l.keeps.Shows(conversation, sent)
}

// If this regresses, a message leaves the conversation and its writer still reads that the agent has it.
func TestAMessageThatWaitedForThePromptGoesWithIt(t *testing.T) {
	for name, tc := range map[string]struct {
		gone  bool
		waits time.Duration
	}{
		"its row is behind the prompt":                              {gone: true, waits: time.Minute},
		"its row is behind the prompt, and nobody saw it there yet": {gone: true},
		"its row is before the prompt":                              {waits: time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := rewinding(t)
				r.agent.Keeps = true
				r.settings.NewTries = 0
				var gone atomic.Bool
				r.wrap = func(program agentrun.Program) agentrun.Program { return leaves{keeps{program}, &gone} }
				r.agent.Rewinds = func(string) (string, *acp.RequestError) {
					gone.Store(tc.gone)
					return "", nil
				}
				var waiting string
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					switch turn.Text() {
					case "Do m-2.":
						turn.Show()
						waiting = <-turn.Steers()
						return turn.Hold()
					case "Do m-3.":
						turn.Show()
						turn.ShowSteered(waiting)
						return agentruntest.Outcome{}
					}
					return turn.Reply("OK")
				}
				r.launch()
				writer := r.viewAs(ana, "write")
				writer.sends("m-1", "m-2")
				writer.steer("m-81", "Use main.", legionacp.OutcomeInjected)
				writer.stop(r.running())
				pass(time.Minute)
				writer.wantStates("m-81", "waiting")
				writer.prompt("m-3", "Do m-3.")
				pass(tc.waits)
				asked := writer.takesBack("m-3")
				pass(time.Second)
				writer.gets(asked, rewound)
				writer.wantStates("m-81", "waiting", "saved")
				went := "m-3 went"
				if tc.gone {
					went = "m-81, m-3 went"
					writer.isTakenBack("m-81")
				} else {
					writer.steer("m-81", "Use main.", legionacp.OutcomeInjected)
				}
				writer.isTakenBack("m-3")
				if !slices.Contains(writer.states, went) {
					t.Errorf("the client saw %q, want %q", writer.states, went)
				}
				pass(time.Hour)
				wantPrompts(t, r, "Do m-1.", "Do m-2.", "Do m-3.")
			})
		})
	}
}

func TestAnUnreadMessageThatWasTakenBackGetsNoTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, s := scripted(t)
		s.unseen.Store(true)
		r.agent.Steering, r.agent.Unshown = true, true
		r.agent.Rewinds = func(string) (string, *acp.RequestError) { return "", nil }
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if turn.Text() != "Do m-2." {
				return turn.Reply("OK")
			}
			turn.Show()
			turn.ShowSteered(<-turn.Steers())
			time.Sleep(10 * time.Second)
			return agentruntest.Outcome{}
		}
		r.launch()
		writer := r.viewAs(ana, "write")
		writer.sends("m-1", "m-2")
		writer.steer("m-3", "Do m-3.", legionacp.OutcomeInjected)
		pass(10500 * time.Millisecond)
		if turn := r.running(); turn != "" {
			t.Fatalf("the turn %s still runs, so this shows nothing", turn)
		}
		writer.gets(writer.takesBack("m-2"), rewound)
		pass(time.Hour)
		r.crash()
		r.launch()
		pass(time.Hour)
		wantPrompts(t, r, "Do m-1.", "Do m-2.")
	})
}

func TestAnUnreadMessageGetsItsTurnAfterATakeBackThatFailed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, s := scripted(t)
		s.unseen.Store(true)
		r.agent.Steering, r.agent.Unshown = true, true
		r.agent.Rewinds = func(string) (string, *acp.RequestError) {
			time.Sleep(30 * time.Second)
			return "notFound", nil
		}
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if turn.Text() != "Do m-2." {
				return turn.Reply("OK")
			}
			turn.Show()
			turn.ShowSteered(<-turn.Steers())
			time.Sleep(10 * time.Second)
			return agentruntest.Outcome{}
		}
		r.launch()
		writer := r.viewAs(ana, "write")
		writer.sends("m-1", "m-2")
		writer.steer("m-3", "Do m-3.", legionacp.OutcomeInjected)
		pass(10500 * time.Millisecond)
		asked := writer.takesBack("m-2")
		pass(29 * time.Second)
		wantPrompts(t, r, "Do m-1.", "Do m-2.")
		pass(time.Minute)
		writer.gets(asked, `{"rewound":false,"reason":"not_found"}`)
		wantPrompts(t, r, "Do m-1.", "Do m-2.", "you have not read yet")
	})
}

func TestTakingAMessageBackStopsTheTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := rewindable(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			outcome := holdsOn("m-2")(turn)
			if outcome.Stop != "" {
				time.Sleep(8 * time.Second)
				outcome.Then = (*agentruntest.Turn).Hold
			}
			return outcome
		}
		r.agent.Rewinds = func(string) (string, *acp.RequestError) {
			time.Sleep(4 * time.Second)
			return "", nil
		}
		writer, watcher := r.viewAs(ana, "write"), r.view("watch")
		writer.sends("m-1", "m-2")
		writer.steer("m-3", "Do m-3.", legionacp.OutcomeInjected)
		asked := writer.takesBack("m-2")
		pass(time.Minute)
		writer.gets(asked, rewound)
		if len(r.daemon.ends()) != 3 {
			t.Fatalf("the turns ended with %+v, want the one of m-1, of m-2 and the program's own", r.daemon.ends())
		}
		turns := r.daemon.ends()
		watcher.wants(
			`begins `+turns[0].Turn+` for "m-1"`, "in from "+ana+": Do m-1.", "out: OK", "ends "+turns[0].Turn+" with end_turn",
			`begins `+turns[1].Turn+` for "m-2"`, "in from "+ana+": Do m-2.", "in from "+ana+": Do m-3.", "ends "+turns[1].Turn+" with cancelled",
			`begins `+turns[2].Turn+` for ""`, "ends "+turns[2].Turn+" with cancelled",
			ana+" took back all from line 8 on",
		)
		writer.isTakenBack("m-2", "m-3")
		pass(time.Hour)
		r.crash()
		r.launch()
		pass(time.Hour)
		watcher.saw("m-1: Do m-1., by "+ana, "m-1 is saved", "m-2: Do m-2., by "+ana, "m-2 is saved", "m-3: Do m-3., by "+ana, "m-2, m-3 went")
		wantPrompts(t, r, "Do m-1.", "Do m-2.")
	})
}

func TestATakeBackOfAMessageThatMayNotBeInStopsNoOtherTurn(t *testing.T) {
	for name, completes := range map[string]bool{"its turn was stopped": false, "its turn completed": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := rewindable(t)
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					switch {
					case turn.Text() != "Do m-2.":
						return holdsOn("m-3")(turn)
					case completes:
						time.AfterFunc(499*time.Millisecond, turn.Show)
						return agentruntest.Outcome{}.WithoutRow()
					default:
						return turn.Hold().WithoutRow()
					}
				}
				writer, other := r.viewAs(ana, "write"), r.viewAs(ben, "write")
				writer.sends("m-1")
				writer.prompt("m-2", "Do m-2.")
				if !completes {
					writer.stop(r.running())
				}
				other.prompt("m-3", "Do m-3.")
				pass(500 * time.Millisecond)
				works := r.running()
				if works == "" {
					t.Fatal("the turn of m-3 does not run, so this shows nothing")
				}
				if completes {
					writer.gets(writer.takesBack("m-2"), rewound)
					return
				}
				writer.gets(writer.takesBack("m-2"), `{"rewound":false,"reason":"busy"}`)
				pass(time.Minute)
				writer.wantStates("m-2", "dropped")
				writer.gets(writer.takesBack("m-2"), "-32602")
				if running := r.running(); running != works {
					t.Errorf("the turn %q runs, want the one of m-3 still", running)
				}
			})
		})
	}
}

func TestTheAnswerBeforeAMessageThatWentInAgainStaysInView(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := rewindable(t)
		writer, watcher := r.viewAs(ana, "write"), r.view("watch")
		var answer int64
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if turn.Text() != "Do m-2." {
				return turn.Reply("OK")
			}
			turn.Show()
			<-turn.Steers()
			turn.Say("The answer to m-2.")
			time.Sleep(time.Second)
			watcher.mu.Lock()
			answer = watcher.head
			watcher.mu.Unlock()
			return agentruntest.Outcome{}
		}
		writer.sends("m-1")
		writer.prompt("m-2", "Do m-2.")
		writer.steer("m-3", "Do m-3.", legionacp.OutcomeInjected)
		pass(time.Minute)
		wantPrompts(t, r, "Do m-1.", "Do m-2.", "Do m-3.")
		writer.gets(writer.takesBack("m-3"), rewound)
		var from int64
		if _, err := fmt.Sscanf(watcher.lines[len(watcher.lines)-1], ana+" took back all from line %d on", &from); err != nil || from <= answer {
			t.Errorf("the others hide all from line %d on (%v), and the answer that stays is line %d", from, err, answer)
		}
	})
}

func TestWhatTakesNothingBackStopsNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := rewindable(t)
		r.agent.Play = holdsOn("m-3")
		writer, other := r.viewAs(ana, "write"), r.viewAs(ben, "write")
		writer.sends("m-1", "m-2", "m-3")
		head := writer.head
		other.steer("m-4", "Do m-4.", legionacp.OutcomeInjected)
		writer.gets(writer.takesBackAfter("m-2", head), `{"rewound":false,"reason":"newer_message"}`)
		writer.cursors["m-0"] = "before:nothing"
		writer.gets(writer.takesBack("m-0"), "-32602")
		if r.running() == "" || cancels(r) != 0 || len(r.got(legionacp.MethodRewind)) != 0 {
			t.Fatalf("the turn %q runs, and the program got %d stops and %s", r.running(), cancels(r), r.got(legionacp.MethodRewind))
		}
		asked := other.takesBack("m-2")
		pass(time.Second)
		other.gets(asked, rewound)
		writer.isTakenBack("m-3", "m-4")
	})
}

func TestWhatTheProgramAnswersInPlaceOfTakingBack(t *testing.T) {
	busy := func(times int) func(string) (string, *acp.RequestError) {
		return func(string) (string, *acp.RequestError) {
			if times--; times >= 0 {
				return "busy", nil
			}
			return "", nil
		}
	}
	for name, tc := range map[string]struct {
		rewinds func(string) (string, *acp.RequestError)
		want    string
	}{
		"a job runs":           {func(string) (string, *acp.RequestError) { return "backgroundWork", nil }, `{"rewound":false,"reason":"background_work"}`},
		"a reason of its own":  {func(string) (string, *acp.RequestError) { return "beforeCompaction", nil }, `{"rewound":false,"reason":"before_compaction"}`},
		"it works for a while": {busy(3), rewound},
		"it works on":          {busy(1000), `{"rewound":false,"reason":"busy"}`},
		"an error": {func(string) (string, *acp.RequestError) {
			return "", &acp.RequestError{Code: -32603, Data: json.RawMessage(`"no"`)}
		}, `-32603 "no"`},
		"an unknown cursor": {func(string) (string, *acp.RequestError) {
			return "", &acp.RequestError{Code: -32602, Data: json.RawMessage(`"no"`)}
		}, `-32602 "no"`},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := rewindable(t)
				r.agent.Rewinds = tc.rewinds
				writer := r.viewAs(ana, "write")
				writer.sends("m-1", "m-2")
				asked := writer.takesBack("m-2")
				pass(15 * time.Second)
				writer.gets(asked, tc.want)
				if tc.want != rewound {
					writer.steer("m-2", "Do m-2.", legionacp.OutcomeInjected)
				}
				r.dies()
				writer = r.viewAs(ana, "write")
				if tc.want != rewound {
					writer.steer("m-2", "Do m-2.", legionacp.OutcomeInjected)
				} else {
					writer.isTakenBack("m-2")
				}
				writer.sends("m-3")
				wantPrompts(t, r, "Do m-1.", "Do m-2.", "Do m-3.")
			})
		})
	}
}

func TestAMessageThatTheProgramNeverWroteDownIsTakenBack(t *testing.T) {
	for name, tc := range map[string]struct {
		later []string
		want  string
	}{
		"the last one":     {nil, rewound},
		"one with a later": {[]string{"m-3"}, "-32602"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var log logged
				r := rewinding(t)
				r.settings.Log = slog.New(slog.NewTextHandler(&log, nil))
				r.launch()
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					if strings.Contains(turn.Text(), "m-2") {
						return turn.Hold().WithoutRow()
					}
					return turn.Reply("OK")
				}
				r.agent.Rewinds = func(string) (string, *acp.RequestError) {
					time.Sleep(4 * time.Second)
					return "", nil
				}
				writer := r.viewAs(ana, "write")
				writer.sends("m-1")
				writer.prompt("m-2", "Do m-2.")
				if len(tc.later) > 0 {
					writer.stop(r.running())
				}
				for _, message := range tc.later {
					writer.prompt(message, "Do "+message+".")
				}
				asked := writer.takesBack("m-2")
				pass(time.Hour)
				writer.gets(asked, tc.want)
				if tc.want == rewound {
					writer.saw("m-1: Do m-1., by "+ana, "m-1 is saved", "m-2: Do m-2., by "+ana, "m-2 went")
					writer.isTakenBack("m-2")
					if strings.Contains(log.String(), "the conversation does not show it") {
						t.Errorf("the launcher still looks for a message that was taken back:\n%s", log.String())
					}
				} else {
					writer.steer("m-3", "Do m-3.", legionacp.OutcomeInjected)
				}
			})
		})
	}
}

func TestTheWordsOfAMessageThatWasTakenBackGoInAgainAsANewOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := rewindable(t)
		held := false
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if turn.Text() == "Do it." && !held {
				held = true
				return turn.Hold().WithoutRow()
			}
			return turn.Reply("OK")
		}
		writer, other := r.viewAs(ana, "write"), r.viewAs(ben, "write")
		writer.sends("m-1")
		writer.prompt("m-2", "Do it.")
		asked := writer.takesBack("m-2")
		pass(time.Minute)
		writer.gets(asked, rewound)
		again := other.prompt("m-3", "Do it.")
		pass(time.Minute)
		other.gets(again, `{"stopReason":"end_turn"}`)
		writer.saw("m-1: Do m-1., by "+ana, "m-1 is saved", "m-2: Do it., by "+ana, "m-2 went", "m-3: Do it., by "+ben, "m-3 is saved")
	})
}

func TestAMessageThatTheProgramWritesDownAfterItsStop(t *testing.T) {
	for name, tc := range map[string]struct {
		refusal *acp.RequestError
		want    string
	}{
		"is taken back": {nil, rewound},
		"is not taken back when the program cannot": {&acp.RequestError{Code: -32602, Data: json.RawMessage(`"no"`)}, `-32602 "no"`},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := rewindable(t)
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					if !strings.Contains(turn.Text(), "m-2") {
						return turn.Reply("OK")
					}
					outcome := turn.Hold()
					time.AfterFunc(950*time.Millisecond, turn.Show)
					return outcome.WithoutRow()
				}
				r.agent.Rewinds = func(string) (string, *acp.RequestError) { return "", tc.refusal }
				writer := r.viewAs(ana, "write")
				writer.sends("m-1")
				writer.prompt("m-2", "Do m-2.")
				asked := writer.takesBack("m-2")
				pass(time.Hour)
				writer.gets(asked, tc.want)
				saw, shown := []string{"m-1: Do m-1., by " + ana, "m-1 is saved", "m-2: Do m-2., by " + ana}, []string{"Do m-1."}
				if tc.want == rewound {
					saw = append(saw, "m-2 went")
					writer.isTakenBack("m-2")
				} else {
					writer.steer("m-2", "Do m-2.", legionacp.OutcomeInjected)
					saw, shown = append(saw, "m-2 is saved"), append(shown, "Do m-2.")
				}
				if got := r.agent.Shown(r.opened); !slices.Equal(got, shown) {
					t.Errorf("the conversation shows %q, want %q", got, shown)
				}
				writer.mu.Lock()
				defer writer.mu.Unlock()
				states := slices.DeleteFunc(slices.Clone(writer.states), func(text string) bool { return strings.HasPrefix(text, "answer ") })
				if got := slices.Compact(states); !slices.Equal(got, saw) {
					t.Errorf("the client saw %q, want %q", got, saw)
				}
			})
		})
	}
}

func TestATakeBackWaitsForAMessageThatIsOnItsWayIn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := rewindable(t)
		r.agent.Play = holdsOn("m-2")
		goes := make(chan struct{})
		r.agent.Steered = func(string) string {
			<-goes
			return legionacp.OutcomeInjected
		}
		writer := r.viewAs(ana, "write")
		writer.sends("m-1", "m-2")
		steered, asked := writer.steers("m-3", "Do m-3."), writer.takesBack("m-2")
		pass(time.Minute)
		if cancels(r) != 0 || len(r.got(legionacp.MethodRewind)) != 0 {
			t.Fatalf("while m-3 is on its way in the program got %d stops and %s", cancels(r), r.got(legionacp.MethodRewind))
		}
		close(goes)
		pass(time.Minute)
		writer.gets(steered, `{"outcome":"injected"}`)
		writer.gets(asked, rewound)
		writer.isTakenBack("m-2", "m-3")
	})
}

func TestATakeBackWaitsForATurnThatIsStarting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := rewindable(t)
		ends := make(chan struct{})
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if !strings.Contains(turn.Text(), "m-2") {
				return turn.Reply("OK")
			}
			turn.Show()
			<-ends
			return agentruntest.Outcome{Stop: acp.StopReasonCancelled}
		}
		writer, other := r.viewAs(ana, "write"), r.viewAs(ben, "write")
		writer.sends("m-1", "m-2")
		r.host.stops = make(chan struct{})
		release := sync.OnceFunc(func() { close(r.host.stops) })
		defer release()
		writer.stop(r.running())
		close(ends)
		pass(time.Second)
		head := writer.head
		other.asked++
		other.write(map[string]any{"id": other.asked, "method": acp.AgentMethodSessionPrompt, "params": written(other, "m-3", "Do m-3.", nil)})
		for !promptWaits(t) {
			runtime.Gosched()
		}
		writer.write(writer.takeBack("m-2", head))
		for !waitsIn(t, "holdTurns", "select") && !waitsIn(t, "stopTurns", "select") {
			runtime.Gosched()
		}
		release()
		pass(time.Minute)
		writer.gets(fmt.Sprint(writer.asked), `{"rewound":false,"reason":"newer_message"}`)
		other.gets(fmt.Sprint(other.asked), `{"stopReason":"end_turn"}`)
		wantPrompts(t, r, "Do m-1.", "Do m-2.", "Do m-3.")
	})
}

func TestAMessageDoesNotGoIntoATurnThatATakeBackStops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := rewindable(t)
		goes := make(chan struct{})
		r.agent.Rewinds = func(string) (string, *acp.RequestError) {
			<-goes
			return "", nil
		}
		writer, other := r.viewAs(ana, "write"), r.viewAs(ben, "write")
		writer.sends("m-1", "m-2")
		asked := writer.takesBack("m-2")
		ended := make(chan struct{})
		go func() {
			defer close(ended)
			r.agent.Work((*agentruntest.Turn).Hold)
		}()
		pass(time.Second)
		if r.running() == "" {
			t.Fatal("the turn that the program began does not run")
		}
		steered := other.steers("m-3", "Do m-3.")
		close(goes)
		<-ended
		pass(time.Second)
		writer.gets(asked, rewound)
		other.gets(steered, `{"outcome":"promptRequired","reason":"noRunningTurn"}`)
		if got := r.got(legionacp.MethodSteering); len(got) != 0 {
			t.Fatalf("m-3 went to the program before the end of the take-back: %s", got)
		}
	})
}

func TestAMessageThatTheEndedTurnDidNotReadIsTakenBackToo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var log logged
		r := rewinding(t)
		r.settings.Log = slog.New(slog.NewTextHandler(&log, nil))
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if !strings.Contains(turn.Text(), "m-2") {
				return turn.Reply("OK")
			}
			turn.Show()
			<-turn.Steers()
			return agentruntest.Outcome{}
		}
		r.launch()
		writer := r.viewAs(ana, "write")
		writer.sends("m-1", "m-2")
		writer.steer("m-3", "Do m-3.", legionacp.OutcomeInjected)
		writer.gets(writer.takesBack("m-2"), rewound)
		writer.isTakenBack("m-2", "m-3")
		pass(time.Hour)
		wantPrompts(t, r, "Do m-1.", "Do m-2.")
		if strings.Contains(log.String(), "did not start") {
			t.Fatalf("the launcher tries to start a turn for a message that was taken back:\n%s", log.String())
		}
	})
}

func TestAFailedTurnThatWasTakenBackGetsNoNewTry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := rewindable(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if strings.Contains(turn.Text(), "m-2") {
				turn.Show()
				return agentruntest.Overloaded()
			}
			return turn.Reply("OK")
		}
		writer := r.viewAs(ana, "write")
		writer.sends("m-1", "m-2")
		writer.gets(writer.takesBack("m-2"), rewound)
		pass(time.Hour)
		wantPrompts(t, r, "Do m-1.", "Do m-2.")
		writer.sends("m-3")
		r.crash()
		r.launch()
		pass(time.Hour)
		wantPrompts(t, r, "Do m-1.", "Do m-2.", "Do m-3.")
	})
}

func TestTheAgentReadsOfACommandAgainWhenThatWasTakenBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := rewindable(t)
		r.host.shell = prints("On branch main\n", nil)
		writer := r.viewAs(ana, "write")
		writer.sends("m-1")
		writer.asksShell("m-2", "git status")
		writer.sends("m-3", "m-4")
		writer.gets(writer.takesBack("m-3"), rewound)
		r.crash()
		r.launch()
		writer = r.viewAs(ana, "write")
		writer.sends("m-5", "m-6")
		r.crash()
		r.launch()
		r.viewAs(ana, "write").sends("m-7")
		var told []bool
		for _, prompt := range r.prompts() {
			told = append(told, strings.Contains(prompt, "On branch main"))
		}
		if want := []bool{false, true, false, true, false, false}; !slices.Equal(told, want) {
			t.Fatalf("the prompts that tell of the command are %v, want %v", told, want)
		}
		if ran := r.host.ran("/bin/bash"); len(ran) != 1 {
			t.Fatalf("the command ran %d times", len(ran))
		}
	})
}

func TestAMessageOfTheSavedConversationIsTakenBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := rewindable(t)
		r.viewAs(ana, "write").sends("m-1", "m-2", "m-3")
		if err := r.end(); err != nil {
			t.Fatal(err)
		}
		r.launch()
		writer := r.viewAs(ana, "write")
		writer.earlier()
		writer.gets(writer.takesBack("m-3"), rewound)
		writer.gets(writer.takesBack("m-2"), rewound)
		writer.isTakenBack("m-2", "m-3")
		pass(time.Hour)
		wantPrompts(t, r, "Do m-1.", "Do m-2.", "Do m-3.")
	})
}

func TestAMessageThatCameWithTheReportOfACommandIsTakenBackAfterANewStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := rewindable(t)
		r.host.shell = prints("On branch main\n", nil)
		writer := r.viewAs(ana, "write")
		writer.sends("m-1")
		writer.asksShell("m-2", "git status")
		writer.sends("m-3")
		r.dies()
		writer = r.viewAs(ana, "write")
		if shown := strings.Join(writer.earlier(), "\n"); !strings.Contains(shown, "On branch main") {
			t.Fatalf("after the new start the clients have %q, want the report before m-3", shown)
		}
		writer.gets(writer.takesBack("m-3"), rewound)
		writer.isTakenBack("m-3")
		writer.sends("m-4")
		if prompts := r.prompts(); !strings.Contains(prompts[len(prompts)-1], "On branch main") {
			t.Fatalf("the prompts are %q, want the report also in the last one", prompts)
		}
	})
}

func TestAMessageThatTheDeadLauncherDidNotFindIsNamedWhenItGoes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := rewindable(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if turn.Text() != "Do m-2." {
				return turn.Reply("OK")
			}
			turn.Show()
			steered := <-turn.Steers()
			time.Sleep(50 * time.Millisecond)
			turn.ShowSteered(steered)
			return turn.Hold()
		}
		writer, other := r.viewAs(ana, "write"), r.viewAs(ben, "write")
		writer.sends("m-1")
		writer.prompt("m-2", "Do m-2.")
		other.steer("m-3", "Do m-3.", legionacp.OutcomeInjected)
		pass(60 * time.Millisecond)
		other.wantStates("m-3")
		r.dies()
		writer, other = r.viewAs(ana, "write"), r.viewAs(ben, "write")
		if got, want := other.earlier(), "in from "+ben+": Do m-3."; !slices.Contains(got, want) {
			t.Errorf("after the new start the clients have %q, want %q", got, want)
		}
		writer.earlier()
		pass(time.Minute)
		other.wantStates("m-3")
		writer.gets(writer.takesBack("m-2"), rewound)
		other.isTakenBack("m-3")
	})
}

func TestTheEndOfAJobThatWasTakenBackDoesNotComeAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := withJobs(t)
		r.agent.Steering, r.agent.Unshown = true, true
		r.agent.Rewinds = func(string) (string, *acp.RequestError) { return "", nil }
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if !strings.Contains(turn.Text(), "m-2") {
				return turn.Reply("OK")
			}
			turn.Show()
			job := <-turn.Steers()
			time.Sleep(1600 * time.Millisecond)
			turn.Write(job)
			return turn.Hold()
		}
		r.launch()
		writer := r.viewAs(ana, "write")
		writer.sends("m-1", "m-2")
		r.jobEnds("job-1", "The job is done.")
		pass(1700 * time.Millisecond)
		asked := writer.takesBack("m-2")
		pass(time.Hour)
		writer.gets(asked, rewound)
		writer.saw("m-1: Do m-1., by "+ana, "m-1 is saved", "m-2: Do m-2., by "+ana, "m-2 is saved", "job-1: The job is done., by "+legionacp.ActorLegion, "m-2, job-1 went")
		wantPrompts(t, r, "Do m-1.", "Do m-2.")
	})
}

func TestTheEndOfAJobDuringATakeBackComesWithTheNextPrompt(t *testing.T) {
	const unknown = "This background job of yours ended, and you may not have its result: command `job-1`"
	for name, c := range map[string]struct {
		dies, restarts bool
		want           string
	}{
		"the program answers":                 {want: "The job is done."},
		"the program ends after the answer":   {restarts: true, want: unknown},
		"the launcher dies before the answer": {dies: true, want: unknown},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := withJobs(t)
				r.agent.Steering, r.agent.Unshown = true, true
				r.agent.Rewinds = func(string) (string, *acp.RequestError) {
					time.Sleep(2 * time.Second)
					return "", nil
				}
				r.launch()
				writer := r.viewAs(ana, "write")
				writer.sends("m-1", "m-2")
				asked := writer.takesBack("m-2")
				r.jobEnds("job-1", "The job is done.")
				if c.dies {
					r.dies()
				} else {
					pass(time.Hour)
					writer.gets(asked, rewound)
				}
				if c.restarts {
					r.crash()
					r.launch()
				}
				pass(time.Hour)
				wantPrompts(t, r, "Do m-1.", "Do m-2.")
				r.viewAs(ana, "write").sends("m-3", "m-4")
				wantPrompts(t, r, "Do m-1.", "Do m-2.", c.want, "Do m-4.")
				if prompts := r.prompts(); !strings.Contains(prompts[2], "Do m-3.") || strings.Contains(prompts[3], "job") {
					t.Errorf("the prompts after the take-back are %q, want the end of the job once, before the next message", prompts[2:])
				}
				wantHeld(t, r)
			})
		})
	}
}

// The launcher owes the agent some words that come only with its next prompt: that its workspace is new, and which jobs
// died with its program.
func TestATakeBackLosesNoNoteOfTheLauncher(t *testing.T) {
	const died = "This background job of yours ran when your program ended, so its result is not known: job sleep 9"
	for name, c := range map[string]struct {
		first string
		note  string
		lose  func(r *rig)
	}{
		"the workspace is new": {note: "Your workspace was made anew at ", lose: func(r *rig) {
			if err := errors.Join(r.end(), os.RemoveAll(r.settings.Journal), os.RemoveAll(r.settings.Saved)); err != nil {
				r.t.Fatal(err)
			}
			r.settings.NewWorkspace = time.Now()
		}},
		"a job died with the program": {first: "These background jobs of yours still ran then.", note: died, lose: func(r *rig) {
			r.jobsRun("sleep 9")
			synctest.Wait()
			r.crash()
		}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := withJobs(t)
				r.agent.Steering, r.agent.Unshown = true, true
				r.agent.Rewinds = func(string) (string, *acp.RequestError) { return "", nil }
				r.launch()
				r.viewAs(ana, "write").sends("m-1", "m-2")
				c.lose(r)
				r.launch()
				pass(time.Minute)
				want := []string{"Do m-1.", "Do m-2."}
				if c.first != "" {
					want = append(want, c.first)
				}
				writer := r.viewAs(ana, "write")
				writer.earlier()
				writer.gets(writer.takesBack("m-2"), rewound)
				pass(time.Minute)
				wantPrompts(t, r, want...)
				for _, message := range []string{"m-3", "m-4"} { // The second one comes after the first one is taken back.
					writer.sends(message)
					want = append(want, c.note)
					wantPrompts(t, r, want...)
					if last := r.prompts()[len(want)-1]; strings.Count(last, c.note) != 1 || !strings.Contains(last, "Do "+message+".") {
						t.Fatalf("the prompt of %s is %q, want the note once and the message", message, last)
					}
					if message == "m-3" {
						writer.gets(writer.takesBack(message), rewound)
						pass(time.Minute)
					}
				}
				if err := r.end(); err != nil {
					t.Fatal(err)
				}
				r.launch()
				pass(time.Minute)
				r.viewAs(ana, "write").sends("m-5")
				wantPrompts(t, r, append(want, "Do m-5.")...)
				if last := r.prompts()[len(want)]; strings.Contains(last, c.note) {
					t.Errorf("the note comes again after the agent read it: %q", last)
				}
			})
		})
	}
}

// After a new start the clients know only the last of two notes that went in with one prompt.
func TestEachNoteOfAPromptComesAgainAfterANewStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := withJobs(t)
		r.agent.Steering, r.agent.Unshown = true, true
		r.agent.Rewinds = func(string) (string, *acp.RequestError) { return "", nil }
		r.launch()
		r.viewAs(ana, "write").sends("m-1", "m-2")
		r.jobsRun("sleep 8", "sleep 9")
		synctest.Wait()
		r.crash()
		r.launch()
		pass(time.Minute)
		writer := r.viewAs(ana, "write")
		writer.earlier()
		writer.gets(writer.takesBack("m-2"), rewound)
		for _, message := range []string{"m-3", "m-4"} {
			pass(time.Minute)
			writer.sends(message)
			prompts := r.prompts()
			for _, want := range []string{"is not known: job sleep 8", "is not known: job sleep 9", "Do " + message + "."} {
				if last := prompts[len(prompts)-1]; strings.Count(last, want) != 1 {
					t.Fatalf("the prompt of %s is %q, want %q in it once", message, last, want)
				}
			}
			if message == "m-4" {
				break
			}
			if err := r.end(); err != nil {
				t.Fatal(err)
			}
			r.launch()
			writer = r.viewAs(ana, "write")
			writer.earlier()
			writer.gets(writer.takesBack(message), rewound)
		}
	})
}

func TestAJobThatEndsWhileAdmissionIsClosedHoldsNoTakeBackUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := withJobs(t)
		r.agent.Steering, r.agent.Unshown = true, true
		r.agent.Rewinds = func(string) (string, *acp.RequestError) { return "", nil }
		r.agent.Play = holdsOn("m-2")
		r.launch()
		writer := r.viewAs(ana, "write")
		writer.sends("m-1", "m-2")
		closeAdmission(t, r)
		r.jobEnds("job-1", "The job is done.")
		pass(time.Minute)
		openAdmission(t, r)
		asked := writer.takesBack("m-2")
		pass(time.Minute)
		writer.gets(asked, rewound)
	})
}

func TestAResultThatTheProgramStillHasStaysHeldAfterALaterTakeBack(t *testing.T) {
	for name, told := range map[string]bool{"the program ends first": false, "the program tells it later": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const hint = "Your background subagent One ended."
				r, s := scripted(t)
				s.untold.Store(hint)
				r.agent.Steering, r.agent.Unshown = true, true
				r.agent.Rewinds = func(string) (string, *acp.RequestError) { return "", nil }
				r.launch()
				writer := r.viewAs(ana, "write")
				writer.sends("m-1")
				r.sendJob(map[string]any{"id": "job:One", "name": "subagent One", "untold": true})
				pass(time.Minute)
				writer.sends("m-2")
				writer.gets(writer.takesBack("m-2"), rewound)
				pass(time.Minute)
				wantHeld(t, r, "job:One")
				want := []string{"Do m-1.", hint, "Do m-2.", "subagent One"}
				if told {
					s.untold.Store("")
					writer.sends("m-3")
					pass(time.Minute)
					wantHeld(t, r)
					want[3] = "Do m-3."
				}
				r.crash()
				r.launch()
				pass(time.Hour)
				wantPrompts(t, r, want...)
			})
		})
	}
}

func TestNoTurnStartsUntilTheOutcomeOfATakeBackIsSaved(t *testing.T) {
	for name, tc := range map[string]struct{ file, reason, want string }{
		"it went":                               {"journal", "", rewound},
		"it stayed":                             {"journal", "notFound", `{"rewound":false,"reason":"not_found"}`},
		"it went, and it told of a command too": {"shell.jsonl", "", rewound},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := rewindable(t)
				r.host.shell = prints("On branch main\n", nil)
				closed, open := os.FileMode(0o500), os.FileMode(0o700)
				file := r.settings.Journal
				if tc.file != "journal" {
					file, closed, open = filepath.Join(r.dir, tc.file), 0o400, 0o600
				}
				t.Cleanup(func() { _ = os.Chmod(file, open) })
				r.agent.Rewinds = func(string) (string, *acp.RequestError) {
					if err := os.Chmod(file, closed); err != nil {
						t.Error(err)
					}
					return tc.reason, nil
				}
				writer, other := r.viewAs(ana, "write"), r.viewAs(ben, "write")
				writer.sends("m-1")
				writer.asksShell("m-2", "git status")
				writer.sends("m-3")
				if os.Geteuid() == 0 {
					t.Skip("root writes each file, so no save can fail here")
				}
				asked := writer.takesBack("m-3")
				again := writer.steers("m-3", "Do m-3.")
				next := other.prompt("m-4", "Do m-4.")
				pass(20 * time.Second)
				wantPrompts(t, r, "Do m-1.", "Do m-3.")
				writer.gets(asked, "")
				writer.gets(again, "")
				if err := os.Chmod(file, open); err != nil {
					t.Fatal(err)
				}
				pass(time.Minute)
				writer.gets(asked, tc.want)
				other.gets(next, `{"stopReason":"end_turn"}`)
				last := "Do m-4."
				if tc.want == rewound {
					last = "On branch main"
					writer.gets(again, `-32600 {"reason":"taken_back"}`)
				} else {
					writer.gets(again, `{"outcome":"injected"}`)
				}
				wantPrompts(t, r, "Do m-1.", "Do m-3.", last)
				r.crash()
				r.launch()
				if writer = r.viewAs(ana, "write"); tc.want == rewound {
					writer.isTakenBack("m-3")
				} else {
					writer.steer("m-3", "Do m-3.", legionacp.OutcomeInjected)
				}
			})
		})
	}
}

func TestNobodyLooksForTheEndOfAJobThatWasTakenBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, s := scripted(t)
		var looks atomic.Int64
		s.looks = func() { looks.Add(1) }
		r.agent.Steering, r.agent.Unshown = true, true
		r.agent.Steered = func(string) string { return legionacp.OutcomeStartedNewTurn }
		r.agent.Rewinds = func(string) (string, *acp.RequestError) { return "", nil }
		r.agent.Play = holdsOn("m-2")
		r.launch()
		writer := r.viewAs(ana, "write")
		writer.sends("m-1", "m-2")
		r.jobEnds("job-1", "The job is done.")
		pass(time.Minute)
		looked := looks.Load()
		pass(time.Minute)
		if looks.Load() == looked {
			t.Fatal("the runner does not look for the end of the job, so this shows nothing")
		}
		asked := writer.takesBack("m-2")
		pass(time.Minute)
		writer.gets(asked, rewound)
		looked = looks.Load()
		pass(time.Hour)
		if again := looks.Load() - looked; again != 0 {
			t.Errorf("the runner looked into the conversation %d times for what was taken back", again)
		}
		wantPrompts(t, r, "Do m-1.", "Do m-2.")
	})
}

func TestALauncherThatDiesDuringATakeBackLeavesTheMessageTakenBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := rewindable(t)
		r.host.shell = prints("On branch main\n", nil)
		goes := make(chan struct{})
		r.agent.Rewinds = func(string) (string, *acp.RequestError) {
			<-goes
			return "", nil
		}
		writer := r.viewAs(ana, "write")
		writer.sends("m-1")
		writer.asksShell("m-2", "git status")
		writer.sends("m-3", "m-4")
		writer.takesBack("m-3")
		time.AfterFunc(time.Second, func() { close(goes) })
		r.dies()
		writer = r.viewAs(ana, "write")
		writer.isTakenBack("m-3", "m-4")
		pass(time.Hour)
		writer.sends("m-5")
		wantPrompts(t, r, "Do m-1.", "Do m-3.", "Do m-4.", "On branch main")
	})
}

func TestAProgramThatDoesNotAnswerATakeBackIsEnded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := rewindable(t)
		r.agent.Rewinds = func(string) (string, *acp.RequestError) {
			time.Sleep(2 * time.Minute)
			return "", nil
		}
		writer := r.viewAs(ana, "write")
		writer.sends("m-1", "m-2")
		asked := writer.takesBack("m-2")
		pass(59 * time.Second)
		if len(r.ended) != 0 {
			t.Fatal("the program had less than a minute to answer")
		}
		if err := r.over(); !errors.Is(err, agentrun.ErrProgramEnded) {
			t.Fatalf("the runner returned %v, want ErrProgramEnded", err)
		}
		writer.gets(asked, `-32603 {"reason":"session_ended"}`)
		r.launch()
		writer = r.viewAs(ana, "write")
		writer.isTakenBack("m-2")
		pass(time.Hour)
		writer.sends("m-3")
		wantPrompts(t, r, "Do m-1.", "Do m-2.", "Do m-3.")
	})
}

func TestNothingElseGoesInWhileAMessageIsTakenBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := rewindable(t)
		goes := make(chan struct{})
		r.agent.Rewinds = func(string) (string, *acp.RequestError) {
			<-goes
			return "", nil
		}
		writer, other := r.viewAs(ana, "write"), r.viewAs(ben, "write")
		writer.sends("m-1", "m-2")
		first, second := writer.takesBack("m-2"), writer.takesBack("m-2")
		asked := other.prompt("m-3", "Do m-3.")
		if _, err := r.daemon.orders().Compact(t.Context(), r.opened, ""); !errors.Is(err, agentrun.ErrBusy) {
			t.Errorf("a compaction got %v, want ErrBusy", err)
		}
		pass(50 * time.Second)
		wantPrompts(t, r, "Do m-1.", "Do m-2.")
		close(goes)
		writer.gets(first, rewound)
		writer.gets(second, "-32602")
		pass(time.Second)
		other.gets(asked, `{"stopReason":"end_turn"}`)
		wantPrompts(t, r, "Do m-1.", "Do m-2.", "Do m-3.")
	})
}

func TestTheAgentEndsWhileAMessageIsTakenBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := rewindable(t)
		goes := make(chan struct{})
		r.agent.Rewinds = func(string) (string, *acp.RequestError) {
			<-goes
			return "", nil
		}
		writer := r.viewAs(ana, "write")
		writer.sends("m-1", "m-2")
		asked := writer.takesBack("m-2")
		time.AfterFunc(time.Second, func() { close(goes) })
		if err := r.end(); err != nil {
			t.Fatal(err)
		}
		writer.gets(asked, `-32603 {"reason":"session_ended"}`)
		wantReasons(t, r, launcherwire.EndReasonCompleted, launcherwire.EndReasonCompleted)
	})
}
