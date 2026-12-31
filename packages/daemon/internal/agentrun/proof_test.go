package agentrun_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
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
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
)

func (v *viewer) statesOf(message string) (states []string) {
	v.r.t.Helper()
	synctest.Wait()
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, line := range v.states {
		if state, found := strings.CutPrefix(line, message+" is "); found {
			states = append(states, state)
		}
	}
	return states
}

func (v *viewer) wantStates(message string, want ...string) {
	v.r.t.Helper()
	if got := v.statesOf(message); !slices.Equal(got, want) {
		v.r.t.Fatalf("the client heard the states %q of %s, want %q; the prompts were %q", got, message, want, v.r.prompts())
	}
}

func (v *viewer) promptOf(message string, texts ...string) string {
	v.r.t.Helper()
	return v.sendOf(acp.AgentMethodSessionPrompt, message, texts...)
}

func (v *viewer) sendOf(method, message string, texts ...string) string {
	v.r.t.Helper()
	params := written(v, message, "", nil)
	var blocks []acp.ContentBlock
	for _, text := range texts {
		blocks = append(blocks, acp.TextBlock(text))
	}
	params["prompt"] = blocks
	v.asked++
	v.send(map[string]any{"id": v.asked, "method": method, "params": params})
	return fmt.Sprint(v.asked)
}

// A person stops a turn, or it ends, and the program wrote only the second of two messages with the same words.
func TestARowProvesOnlyTheMessageWhoseIDItHas(t *testing.T) {
	for name, stops := range map[string]bool{"a person stops the turn": true, "the turn ends": false} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := steered(t)
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if turn.Text() != "Do it." {
						return agentruntest.Outcome{}
					}
					first, second := <-turn.Steers(), <-turn.Steers()
					turn.Forget(first)
					turn.ShowSteered(second)
					if stops {
						return turn.Hold()
					}
					return agentruntest.Outcome{}
				}
				a, b := r.viewAs(ana, "write"), r.viewAs(ben, "write")
				turn := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn
				began := time.Now().UnixMilli()
				a.steer("m-81", "Continue.", legionacp.OutcomeInjected)
				pass(time.Second)
				b.steer("m-82", "Continue.", legionacp.OutcomeInjected)
				pass(10 * time.Second)
				want := []string{message("m-82", "Continue.", ben, began+1000)}
				if stops {
					a.stop(turn)
					pass(time.Hour)
					a.wantStates("m-81", "dropped")
					wantPrompts(t, r, "Do it.")
				} else {
					pass(time.Hour)
					a.wantStates("m-81", "saved")
					wantPrompts(t, r, "Do it.", "Continue.")
					want = append(want, message("m-81", "Continue.", ana, began))
				}
				a.wantStates("m-82", "saved")
				r.dies()
				wantLines(t, r.view("watch").messages()[1:], want...)
			})
		})
	}
}

// The adapter of an image that nobody changed keeps no ID, so the launcher could not see that the program has a message.
func TestNothingGoesToAnAdapterThatKeepsNoID(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			return turn.Hold()
		}
		r.launch()
		r.turn("m-1", "Do it.").next()
		r.crash()
		before := len(r.agent.Requests())
		r.agent.Unchanged = true
		r.launch()
		if err := r.over(); !errors.Is(err, agentrun.ErrNoMessageID) || !strings.Contains(err.Error(), "agentruntest 1: ") {
			t.Fatalf("the runner returned %v, want ErrNoMessageID with the name and the version of the adapter", err)
		}
		if got := r.agent.Requests()[before:]; len(got) != 1 || got[0].Method != acp.AgentMethodInitialize {
			t.Fatalf("the launcher owes the interrupted work, and the adapter got %+v, want only initialize", got)
		}
	})
}

// Each try has an ID of its own, and the row of any of them proves the message.
func TestTheRowOfAnEarlierTryProvesTheMessage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		lost := ""
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			switch turn.Text() {
			case "Do it.":
				turn.Show()
				lost = <-turn.Steers()
			case "Use main.":
				turn.ShowSteered(lost)
				return turn.Hold()
			}
			return agentruntest.Outcome{}
		}
		v := r.viewAs(ana, "write")
		turn := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn
		v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		pass(time.Minute)
		wantPrompts(t, r, "Do it.", "Use main.")
		v.wantStates("m-81", "saved")
		if own := r.running(); own == "" || own == turn {
			t.Fatalf("the turn %q runs, want the one of the second try, so this test shows nothing", own)
		}
		var sent []string
		for _, request := range r.agent.Requests() {
			var params struct {
				Meta map[string]any `json:"_meta"`
			}
			if err := json.Unmarshal(request.Params, &params); err != nil {
				t.Fatal(err)
			}
			if id, _ := params.Meta[legionacp.KeyMessageID].(string); id != "" {
				sent = append(sent, id)
			}
		}
		if slices.Sort(sent); len(sent) != 3 || len(slices.Compact(sent)) != 3 {
			t.Fatalf("a prompt and two tries of a message went in under the IDs %q, want three different ones", sent)
		}
	})
}

func TestAMessageIsSavedOnlyWhenItsRowIsOnTheDisk(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			turn.ShowSteered(<-turn.Steers())
			return turn.Hold()
		}
		claims := filepath.Join(r.dir, "writers.jsonl")
		if err := errors.Join(os.RemoveAll(claims), os.Mkdir(claims, 0o700)); err != nil {
			t.Fatal(err)
		}
		v := r.viewAs(ana, "write")
		r.turn("m-1", "Do it.")
		pass(time.Second)
		v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		pass(time.Minute)
		wantShown(t, r, "Use main.", 1)
		v.wantStates("m-81")
		if err := os.Remove(claims); err != nil {
			t.Fatal(err)
		}
		pass(time.Minute)
		v.wantStates("m-81", "saved")
	})
}

func TestAMessageHasItsWriterWhenItsRowComesAfterItsTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			time.AfterFunc(time.Second, turn.Show)
			return agentruntest.Outcome{}
		}
		v := r.viewAs(ana, "write")
		at := time.Now().UnixMilli()
		v.prompt("m-81", "Use main.")
		pass(time.Minute)
		v.wantStates("m-81", "saved")
		r.dies()
		wantLines(t, r.view("watch").messages(), message("m-81", "Use main.", ana, at))
	})
}

func TestTheWriterOfEqualMessagesIsRightOrAbsentWheneverTheLauncherDies(t *testing.T) {
	for _, gap := range []time.Duration{0, 20 * time.Millisecond, 150 * time.Millisecond} {
		for later := time.Duration(0); later <= 400*time.Millisecond; later += 40 * time.Millisecond {
			synctest.Test(t, func(t *testing.T) {
				r := steered(t)
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					if turn.Text() != "Do it." {
						return turn.Reply("Fine.")
					}
					turn.Show()
					turn.ShowSteered(<-turn.Steers())
					second := <-turn.Steers()
					time.Sleep(time.Millisecond)
					turn.ShowSteered(second)
					return turn.Hold()
				}
				a, b := r.viewAs(ana, "write"), r.viewAs(ben, "write")
				r.turn("m-1", "Do it.").next()
				pass(time.Second)
				a.steer("m-81", "Yes.", legionacp.OutcomeInjected)
				time.Sleep(gap)
				b.steer("m-82", "Yes.", legionacp.OutcomeInjected)
				pass(time.Millisecond + later)
				r.dies()
				rows := slices.DeleteFunc(r.view("watch").messages(), func(line string) bool { return !strings.Contains(line, "Yes.") })
				if len(rows) != 2 || strings.Contains(rows[0], ben) || strings.Contains(rows[0], "m-82") || strings.Contains(rows[1], ana) || strings.Contains(rows[1], "m-81") {
					t.Fatalf("ben wrote %v after ana, the launcher died %v later, and the messages are %q", gap, later, rows)
				}
				if gap > 100*time.Millisecond && later > 200*time.Millisecond && (!strings.Contains(rows[0], ana) || !strings.Contains(rows[1], ben)) {
					t.Fatalf("the first message was saved before the second one came, and the messages are %q", rows)
				}
			})
		}
	}
}

func TestAMessageKeepsItsWriterUntilItIsSaved(t *testing.T) {
	for name, play := range map[string]func(t *testing.T, r *rig, first string){
		"over a new try": func(t *testing.T, r *rig, first string) {
			r.agent.Refuse = refusesOnce()
			v := r.viewAs(first, "write")
			v.ended(v.prompt("m-81", "Do it."), `{"stopReason":"_failed"}`)
			pass(time.Hour)
			wantPrompts(t, r, "Do it.", "Do it.")
			v.wantStates("m-81", "saved")
		},
		"over a turn that did not read it": func(t *testing.T, r *rig, first string) {
			r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
				if turn.Text() == "Go on." {
					turn.Show()
					<-turn.Steers()
					return agentruntest.Outcome{}
				}
				return turn.Reply("Done.")
			}
			r.turn("m-1", "Go on.").next()
			r.viewAs(first, "write").steer("m-81", "Do it.", legionacp.OutcomeInjected)
			pass(time.Hour)
			wantPrompts(t, r, "Go on.", "Do it.")
		},
		"when another client repeats it and nothing has it": func(t *testing.T, r *rig, first string) {
			r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
				if turn.Text() == "Go on." {
					turn.Show()
					<-turn.Steers()
					return turn.Hold()
				}
				return turn.Reply("Done.")
			}
			r.turn("m-1", "Go on.").next()
			pass(time.Second)
			r.viewAs(first, "write").steer("m-81", "Do it.", legionacp.OutcomeInjected)
			r.dies()
			pass(time.Minute)
			v := r.viewAs(ben, "write")
			v.steer("m-81", "Do it.", "promptRequired noRunningTurn")
			v.ended(v.prompt("m-81", "Do it."), `{"stopReason":"end_turn"}`)
			pass(time.Minute)
		},
		"when another client repeats it": func(t *testing.T, r *rig, first string) {
			r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
				if turn.Text() != "Go on." {
					return turn.Reply("Fine.")
				}
				turn.Show()
				text := <-turn.Steers()
				time.Sleep(10 * time.Millisecond)
				turn.ShowSteered(text)
				return turn.Hold()
			}
			r.turn("m-1", "Go on.").next()
			pass(time.Second)
			r.viewAs(first, "write").steer("m-81", "Do it.", legionacp.OutcomeInjected)
			pass(20 * time.Millisecond)
			r.dies()
			pass(time.Minute)
			r.viewAs(ben, "write").steer("m-81", "Do it.", legionacp.OutcomeInjected)
			pass(time.Minute)
		},
	} {
		for _, first := range []string{ana, ""} {
			t.Run(fmt.Sprintf("%s, first %q", name, first), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					r := steered(t)
					r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Reply("Done.") }
					play(t, r, first)
					wantShown(t, r, "Do it.", 1)
					r.dies()
					if got := strings.Join(r.view("watch").messages(), "\n"); !strings.Contains(got, fmt.Sprintf("%q: Do it. by %q", "m-81", first)) {
						t.Fatalf("after a restart the messages are\n%s\nwant m-81 by %q", got, first)
					}
				})
			})
		}
	}
}

func TestAMessageWhoseOwnTurnFailsForGoodIsDropped(t *testing.T) {
	for _, tries := range []int{0, 3} {
		t.Run(fmt.Sprint(tries), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.agent.Steering, r.agent.Unshown, r.settings.NewTries = true, true, tries
				r.launch()
				r.agent.Refuse = func(prompt string) *acp.RequestError {
					if prompt == "Use main." {
						return agentruntest.Overloaded().Error
					}
					return nil
				}
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if turn.Text() == "Do it." {
						<-turn.Steers()
					}
					return agentruntest.Outcome{}
				}
				v := r.viewAs(ana, "write")
				r.turn("m-1", "Do it.").next()
				v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
				pass(time.Second)
				if tries > 0 {
					v.wantStates("m-81")
				}
				pass(2 * time.Hour)
				v.wantStates("m-81", "dropped")
				v.steer("m-81", "Use main.", held)
				r.agent.Refuse = nil
				r.turn("m-2", "Go on.").next()
				pass(time.Minute)
				v.steer("m-81", "Use main.", free)
				v.ended(v.prompt("m-81", "Use main."), `{"stopReason":"end_turn"}`)
				v.wantStates("m-81", "dropped", "dropped", "saved")
			})
		})
	}
}

func TestAClientThatOffersItsMessageAgainAndAgainStartsNoTurnsBesideTheNewTries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Steering, r.agent.Unshown, r.settings.NewTries = true, true, 3
		var tries []time.Time
		r.agent.Refuse = func(prompt string) *acp.RequestError {
			if prompt != "Use main." {
				return nil
			}
			tries = append(tries, time.Now())
			return agentruntest.Overloaded().Error
		}
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Reply("Done.") }
		r.launch()
		v := r.viewAs(ana, "write")
		offers := func(times int) {
			for range times {
				asked := v.asks("m-81", "Use main.")
				pass(10 * time.Second)
				v.mu.Lock()
				answer := string(v.answers[asked])
				v.mu.Unlock()
				if strings.Contains(answer, legionacp.ReasonNoRunningTurn) {
					v.prompt("m-81", "Use main.")
				}
			}
		}
		offers(360)
		if len(tries) != 4 || len(r.daemon.ends()) != 4 {
			t.Fatalf("a client offered its message for an hour, and the program got it at %v, with %d ends, want 4 of each", tries, len(r.daemon.ends()))
		}
		for i, least := range []time.Duration{2500 * time.Millisecond, 5 * time.Second, 10 * time.Second} {
			if pause := tries[i+1].Sub(tries[i]); pause < least {
				t.Errorf("the pause before new try %d is %v, want %v or more", i+1, pause, least)
			}
		}
		if got := slices.Compact(v.statesOf("m-81")); !slices.Equal(got, []string{"dropped"}) {
			t.Fatalf("the message has the states %q, want dropped", got)
		}

		r.agent.Refuse = nil
		r.turn("m-2", "Go on.").next()
		offers(6)
		if got := slices.Compact(v.statesOf("m-81")); !slices.Equal(got, []string{"dropped", "saved"}) {
			t.Fatalf("after a turn that ended well the message has the states %q, want dropped and saved", got)
		}
		wantShown(t, r, "Use main.", 1)
	})
}

func TestANewTryThatAnotherTurnReplacesStillBringsTheMessage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Steering, r.agent.Unshown, r.settings.NewTries = true, true, 3
		r.launch()
		r.agent.Refuse = refusesOnce()
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Reply("Done.") }
		v := r.viewAs(ana, "write")
		v.ended(v.prompt("m-81", "Do it."), `{"stopReason":"_failed"}`)
		v.ended(v.prompt("m-82", "Go on."), `{"stopReason":"end_turn"}`)
		pass(time.Hour)
		wantPrompts(t, r, "Do it.", "Go on.", "Do it.")
		v.wantStates("m-81", "saved")
	})
}

func TestAMessageWhoseOwnTurnFailsIsLetGoOnlyAfterALookThatCouldRead(t *testing.T) {
	for name, silent := range map[string]bool{"a program that names its prompts": false, "one that does not": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r, s := scripted(t)
				s.silent = silent
				r.agent.Steering, r.agent.Unshown, r.settings.NewTries = true, true, 0
				r.launch()
				r.agent.Play = func(*agentruntest.Turn) agentruntest.Outcome {
					s.unread.Store(true)
					return agentruntest.Overloaded()
				}
				v := r.viewAs(ana, "write")
				v.ended(v.prompt("m-81", "Do it."), `{"stopReason":"_failed"}`)
				pass(time.Minute)
				v.wantStates("m-81")
				s.unread.Store(false)
				pass(time.Minute)
				v.wantStates("m-81", "dropped")
			})
		})
	}
}

func TestAStoppedPromptWithoutARowIsDropped(t *testing.T) {
	for _, text := range []string{"Do it.", "/srv/app is broken. Repair it."} {
		for name, silent := range map[string]bool{"a program that names its prompts": false, "one that does not": true} {
			t.Run(fmt.Sprintf("%q, %s", text, name), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					r, s := scripted(t)
					s.silent = silent
					r.agent.Steering, r.agent.Unshown = true, true
					r.launch()
					r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
						if turn.Text() == text {
							return turn.Hold()
						}
						return turn.Reply("Done.")
					}
					v := r.viewAs(ana, "write")
					asked := v.prompt("m-81", text)
					pass(50 * time.Millisecond)
					v.stop(r.running())
					v.ended(asked, `{"stopReason":"cancelled"}`)
					pass(time.Minute)
					v.wantStates("m-81", "dropped")
					v.steer("m-81", text, held)
					r.turn("m-1", "Go on.").next()
					pass(time.Minute)
					v.steer("m-81", text, free)
					r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Reply("Done.") }
					v.ended(v.prompt("m-81", text), `{"stopReason":"end_turn"}`)
					v.wantStates("m-81", "dropped", "dropped", "saved")
					wantShown(t, r, text, 1)
				})
			})
		}
	}
}

func TestAPromptThatTheModelAnsweredIsSavedWithoutARow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		var log bytes.Buffer
		r.settings.Log = slog.New(slog.NewTextHandler(&log, nil))
		r.agent.Steering, r.agent.Unshown = true, true
		r.launch()
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Say("Done.")
			return agentruntest.Outcome{}
		}
		v := r.viewAs(ana, "write")
		v.ended(v.prompt("m-81", "Do it."), `{"stopReason":"end_turn"}`)
		pass(time.Minute)
		v.wantStates("m-81", "saved")
		v.steer("m-81", "Do it.", legionacp.OutcomeInjected)
		wantPrompts(t, r, "Do it.")
		if !strings.Contains(log.String(), "the conversation does not show it") {
			t.Fatalf("the log says nothing of a prompt that the conversation lacks:\n%s", log.String())
		}
		if held := agentrun.Held(r.daemon.orders()); held != 0 {
			t.Fatalf("the runner still looks for %d messages, want none", held)
		}
	})
}

func TestARepeatAfterEightDaysGoesInNoMore(t *testing.T) {
	for name, dies := range map[string]bool{"in the same run": false, "after a restart": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := commandedBy(t, answersAtOnce)
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					if turn.Text() == "/compact" {
						return agentruntest.Outcome{}
					}
					return turn.Reply("Done.")
				}
				v := r.viewAs(ana, "write")
				v.ended(v.prompt("m-80", "/compact"), `{"stopReason":"end_turn"}`)
				v.ended(v.prompt("m-81", "Do it."), `{"stopReason":"end_turn"}`)
				pass(8 * 24 * time.Hour)
				v.ended(v.prompt("m-82", "Go on."), `{"stopReason":"end_turn"}`)
				pass(time.Minute)
				if dies {
					r.dies()
					v = r.viewAs(ana, "write")
				}
				v.steer("m-80", "/compact", legionacp.OutcomeInjected)
				v.steer("m-81", "Do it.", legionacp.OutcomeInjected)
				v.ended(v.prompt("m-81", "Do it."), `{"stopReason":"end_turn"}`)
				wantPrompts(t, r, "/compact", "Do it.", "Go on.")
			})
		})
	}
}

func TestASavedMessageLeavesTheMemory(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			time.Sleep(2 * time.Second)
			turn.Show()
			turn.ShowSteered(<-turn.Steers())
			return agentruntest.Outcome{}
		}
		v := r.viewAs(ana, "write")
		v.prompt("m-81", "Do it.")
		pass(time.Second)
		if held := agentrun.Held(r.daemon.orders()); held != 1 {
			t.Fatalf("the conversation does not show the prompt yet, and the runner holds %d messages, so this test shows nothing", held)
		}
		v.steer("m-82", "Use main.", legionacp.OutcomeInjected)
		pass(time.Minute)
		if held := agentrun.Held(r.daemon.orders()); held != 0 {
			t.Fatalf("each message is saved, and the runner still holds %d", held)
		}
	})
}

func TestARowSoonAfterALaterTurnIsWaitedFor(t *testing.T) {
	for _, long := range []time.Duration{time.Second, 20 * time.Second} {
		synctest.Test(t, func(t *testing.T) {
			r := steered(t)
			unread := ""
			r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
				turn.Show()
				switch turn.Text() {
				case "Do it.":
					unread = <-turn.Steers()
				case "Go on.":
					time.Sleep(long)
					time.AfterFunc(time.Second, func() { turn.ShowSteered(unread) })
				}
				return agentruntest.Outcome{}
			}
			v := r.viewAs(ana, "write")
			r.turn("m-1", "Do it.").next()
			v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
			pass(100 * time.Millisecond)
			v.prompt("m-82", "Go on.")
			pass(time.Hour)
			wantPrompts(t, r, "Do it.", "Go on.", "What came in before this message, at the very end of your turn")
			wantShown(t, r, "Use main.", 1)
			v.wantStates("m-81", "saved")
		})
	}
}

func TestNoMessageGoesInThatTheJournalDoesNotHave(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			turn.ShowSteered(<-turn.Steers())
			return agentruntest.Outcome{}
		}
		v := r.viewAs(ana, "write")
		r.turn("m-1", "Do it.").next()
		pass(time.Second)
		back := r.journalAway()
		asked := v.asks("m-81", "Use main.")
		pass(time.Minute)
		if refused := v.refused[asked]; refused == nil {
			t.Fatalf("the journal is away, and the message got the answer %s", v.answers[asked])
		}
		back()
		wantShown(t, r, "Use main.", 0)
		v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		pass(time.Minute)
		wantShown(t, r, "Use main.", 1)
		v.wantStates("m-81", "saved")
	})
}

func TestAnUnreadMessageGetsNoTurnWhileNobodyCanReadTheConversation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, s := scripted(t)
		r.agent.Steering, r.agent.Unshown = true, true
		r.launch()
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			turn.ShowSteered(<-turn.Steers())
			return agentruntest.Outcome{}
		}
		v := r.viewAs(ana, "write")
		r.turn("m-1", "Do it.").next()
		pass(time.Second)
		s.unread.Store(true)
		v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		pass(time.Minute)
		s.unread.Store(false)
		pass(time.Hour)
		wantPrompts(t, r, "Do it.")
		v.wantStates("m-81", "saved")
	})
}

func TestHalfALineTakesNoOtherWriter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Reply("Done.") }
		v := r.viewAs(ana, "write")
		file, err := os.OpenFile(filepath.Join(r.dir, "writers.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.WriteString(`{"delivery":"half a li`); err != nil {
			t.Fatal(err)
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
		at := time.Now().UnixMilli()
		v.prompt("m-81", "Do it.")
		pass(time.Minute)
		r.dies()
		wantLines(t, r.view("watch").messages(), message("m-81", "Do it.", ana, at))
	})
}

func TestTheCommandsOfASubagentAreNotTheAgents(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := commanded(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			return turn.Hold()
		}
		v := r.viewAs(ana, "write")
		r.turn("m-1", "Do it.").next()
		r.agent.SendFrom("a-subagent", map[string]any{"sessionUpdate": "available_commands_update", "availableCommands": []any{}})
		pass(time.Second)
		v.steer("m-81", "/compact", "promptRequired command")
	})
}

func TestAFailedCompactionOfAClientGetsNoNewTry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := commanded(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if turn.Text() == "/compact" {
				turn.Compaction("in_progress")
				turn.Compaction("failed")
			}
			return agentruntest.Outcome{}
		}
		v := r.viewAs(ana, "write")
		v.ended(v.prompt("m-81", "/compact"), `{"stopReason":"_failed"}`)
		pass(time.Hour)
		wantPrompts(t, r, "/compact")
		v.wantStates("m-81", "saved")
	})
}

func TestAMessageOfATurnThatNeverWentOutIsDroppedAfterItsEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		v := r.viewAs(ana, "write")
		turn := agentrun.StoppedBeforeItsPrompt(t, r.daemon.orders(), "m-81", ana, []acp.ContentBlock{acp.TextBlock("Do it.")})
		pass(time.Second)
		if want := []string{legionacp.UpdateTurnStarted, "turn_complete", legionacp.UpdateMessageState}; !slices.Equal(v.kinds, want) {
			t.Fatalf("a person stopped the turn %s before its prompt went out, and the client got the lines %q, want %q", turn, v.kinds, want)
		}
		v.wantStates("m-81", "dropped")
		wantPrompts(t, r)
	})
}

func TestASteeredMessageThatTheModelDidNotReadGetsATurn(t *testing.T) {
	t.Parallel()
	const reads = "What came in before this message, at the very end of your turn"
	for name, tc := range map[string]struct {
		ends    agentruntest.Outcome
		next    string
		stopped bool
		want    []string
	}{
		"the turn ends well":                       {want: []string{"Do it.", reads}},
		"the turn fails, and the new try reads it": {ends: agentruntest.Overloaded(), want: []string{"Do it.", "This is a new try."}},
		"another turn begins and reads it":         {next: "Go on.", want: []string{"Do it.", "Go on."}},
		"a person stopped the turn":                {ends: agentruntest.Outcome{Stop: acp.StopReasonCancelled}, stopped: true, want: []string{"Do it."}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r, s := scripted(t)
				s.unseen.Store(true)
				r.agent.Steering, r.agent.Unshown = true, true
				r.launch()
				finish := make(chan struct{})
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if turn.Text() != "Do it." {
						return agentruntest.Outcome{}
					}
					turn.ShowSteered(<-turn.Steers())
					turn.Until(finish)
					return tc.ends
				}
				v := r.viewAs(ana, "write")
				r.turn("m-1", "Do it.").next()
				v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
				pass(time.Minute)
				v.wantStates("m-81", "saved")
				wantPrompts(t, r, "Do it.")
				if tc.stopped {
					v.stop(r.running())
				}
				close(finish)
				synctest.Wait()
				if tc.next != "" {
					v.ended(v.prompt("m-83", tc.next), `{"stopReason":"end_turn"}`)
				}
				pass(time.Hour)
				wantPrompts(t, r, tc.want...)
				v.wantStates("m-81", "saved")
			})
		})
	}
}

// The next turn begins before the launcher has found a message from the very end of the last one.
func TestAMessageFoundOnlyInTheNextTurnGetsATurnUnlessThatOneReadIt(t *testing.T) {
	t.Parallel()
	const reads = "What came in before this message, at the very end of your turn"
	for name, tc := range map[string]struct {
		takes time.Duration
		reads bool
		want  []string
	}{
		"it fails at once":                        {want: []string{"Do it.", "Go on.", reads}},
		"it fails after a while":                  {takes: time.Minute, want: []string{"Do it.", "Go on.", reads}},
		"it reads the message":                    {reads: true, want: []string{"Do it.", "Go on."}},
		"it reads the message only after a while": {takes: time.Minute, reads: true, want: []string{"Do it.", "Go on."}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r, s := scripted(t)
				s.unseen.Store(!tc.reads)
				r.agent.Steering, r.agent.Unshown, r.settings.NewTries = true, true, 0
				r.launch()
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					switch turn.Text() {
					case "Do it.":
						text := <-turn.Steers()
						time.Sleep(10 * time.Millisecond)
						turn.ShowSteered(text)
					case "Go on.":
						time.Sleep(tc.takes)
						if !tc.reads {
							return agentruntest.Overloaded()
						}
						turn.ShowAnswer()
					}
					return agentruntest.Outcome{}
				}
				v := r.viewAs(ana, "write")
				r.turn("m-1", "Do it.").next()
				v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
				pass(20 * time.Millisecond)
				v.wantStates("m-81")
				v.prompt("m-83", "Go on.")
				pass(time.Hour)
				v.wantStates("m-81", "saved")
				wantPrompts(t, r, tc.want...)
				wantShown(t, r, "Use main.", 1)
			})
		})
	}
}

func TestNobodyLooksForAMessageThatTheRunningTurnReads(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, s := scripted(t)
		var looks atomic.Int64
		s.looks = func() { looks.Add(1) }
		s.unseen.Store(true)
		r.agent.Steering, r.agent.Unshown = true, true
		r.launch()
		finish := make(chan struct{})
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if turn.Text() != "Do it." {
				return turn.Hold()
			}
			turn.ShowSteered(<-turn.Steers())
			turn.Until(finish)
			return agentruntest.Outcome{}
		}
		v := r.viewAs(ana, "write")
		r.turn("m-1", "Do it.").next()
		v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		pass(time.Minute)
		v.wantStates("m-81", "saved")
		close(finish)
		synctest.Wait()
		v.prompt("m-83", "Go on.")
		pass(10 * time.Second)
		before := looks.Load()
		pass(time.Hour)
		if more := looks.Load() - before; before == 0 || more > 0 {
			t.Errorf("the launcher looked %d times, and %d times more in the hour of a turn that has the message", before, more)
		}
		wantPrompts(t, r, "Do it.", "Go on.")
	})
}

func afterRestart(t *testing.T, r *rig) *viewer {
	t.Helper()
	r.dies()
	pass(time.Minute)
	return r.viewAs(ana, "write")
}

func promptsWith(r *rig, text string) (times int) {
	for _, prompt := range r.prompts() {
		if strings.Contains(prompt, text) {
			times++
		}
	}
	return times
}

func TestTheGoodEndOfItsOwnTurnProvesAMessage(t *testing.T) {
	for name, restart := range map[string]func(r *rig) error{
		"the launcher dies": func(r *rig) error { r.dies(); return nil },
		"a new pod":         func(r *rig) error { err := r.end(); r.launch(); return err },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := steered(t)
				r.agent.Play = func(*agentruntest.Turn) agentruntest.Outcome { return agentruntest.Outcome{} }
				v := r.viewAs(ana, "write")
				v.ended(v.prompt("m-81", "Use main."), `{"stopReason":"end_turn"}`)
				v.wantStates("m-81", "saved")
				for range 2 {
					if err := restart(r); err != nil {
						t.Fatal(err)
					}
					v = r.viewAs(ana, "write")
					v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
					pass(time.Hour)
					v.wantStates("m-81", "saved")
				}
				wantPrompts(t, r, "Use main.")
			})
		})
	}
}

func TestAMessageThatATurnDidNotTakeGoesInOnlyAsAPrompt(t *testing.T) {
	for name, dies := range map[string]bool{"the turn ended well": false, "the program died in it": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := steered(t)
				finish := make(chan struct{})
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					switch turn.Text() {
					case "Do it.":
						turn.Show()
						<-turn.Steers()
						if dies {
							return turn.Hold()
						}
					case "Use main.":
					default:
						turn.Show()
						turn.Until(finish)
					}
					return agentruntest.Outcome{}
				}
				v := r.viewAs(ana, "write")
				r.turn("m-1", "Do it.").next()
				pass(time.Second)
				v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
				r.dies()
				if !dies {
					r.turn("m-2", "Go on.")
				}
				pass(time.Second)
				v = r.viewAs(ana, "write")
				v.steer("m-81", "Use main.", "promptRequired command")
				close(finish)
				pass(time.Minute)
				v.steer("m-81", "Use main.", "promptRequired noRunningTurn")
				v.ended(v.prompt("m-81", "Use main."), `{"stopReason":"end_turn"}`)
				v = afterRestart(t, r)
				v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
				v.wantStates("m-81", "saved")
				if times := promptsWith(r, "Use main."); times != 1 {
					t.Errorf("the message was a prompt %d times, want once: %q", times, r.prompts())
				}
			})
		})
	}
}

func TestAMessageWhoseTurnsTheProgramDoesNotSurviveIsRefused(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if turn.Text() == "Use main." {
				return turn.Hold()
			}
			turn.Show()
			return agentruntest.Outcome{}
		}
		r.turn("m-1", "Do it.").next()
		pass(time.Minute)
		v := r.viewAs(ana, "write")
		for range 3 {
			v.steer("m-81", "Use main.", "promptRequired noRunningTurn")
			v.prompt("m-81", "Use main.")
			pass(time.Second)
			v = afterRestart(t, r)
		}
		for range 2 {
			v.wantReason(v.asks("m-81", "Use main."), "program_died")
			v.wantReason(v.prompt("m-81", "Use main."), "program_died")
			v.wantStates("m-81", "refused", "refused")
			v = afterRestart(t, r)
		}
		if times := promptsWith(r, "Use main."); times != 3 {
			t.Errorf("the message started %d turns, want 3: %q", times, r.prompts())
		}
		v.ended(v.prompt("m-82", "Go on."), `{"stopReason":"end_turn"}`)
	})
}

func TestAMessageAfterAReportGetsOneTurnWhenItsTurnEndsBadly(t *testing.T) {
	t.Parallel()
	overflow := agentruntest.Overloaded()
	overflow.Status, overflow.Terminal = 400, "prompt_too_long"
	const reads = "What came in before this message, at the very end of your turn"
	for name, tc := range map[string]struct {
		ends  agentruntest.Outcome
		by    func(r *rig, v *viewer)
		later []string
	}{
		"the request to the model fails for good": {ends: agentruntest.Overloaded(), later: []string{reads}},
		"the program dies":                        {by: func(r *rig, _ *viewer) { r.dies() }, later: []string{reads}},
		"the conversation is too long":            {ends: overflow},
		"the model refuses":                       {ends: agentruntest.Outcome{Stop: acp.StopReasonRefusal}},
		"a person stops the turn":                 {ends: agentruntest.Outcome{Stop: acp.StopReasonCancelled}, by: func(r *rig, v *viewer) { v.stop(r.running()) }},
		"a person stops it, and the program dies": {by: func(r *rig, v *viewer) {
			v.stop(r.running())
			pass(time.Second)
			r.dies()
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := steered(t)
				finish := make(chan struct{})
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if turn.Text() != "Do it." {
						return agentruntest.Outcome{}
					}
					r.save(report())
					turn.ShowSteered(<-turn.Steers())
					turn.Until(finish)
					return tc.ends
				}
				v := r.viewAs(ana, "write")
				r.turn("m-1", "Do it.").next()
				pass(time.Second)
				v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
				pass(time.Minute)
				v.wantStates("m-81", "saved")
				if tc.by != nil {
					tc.by(r, v)
				}
				close(finish)
				pass(time.Hour)
				wantPrompts(t, r, append([]string{"Do it."}, tc.later...)...)
			})
		})
	}
}

func TestASavedMessageThatNobodyReadWaitsForTheNextTry(t *testing.T) {
	t.Parallel()
	for name, dies := range map[string]bool{"the launcher lives": false, "the launcher dies while the next try is due": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.agent.Steering, r.agent.Unshown = true, true
				r.wrap = func(program agentrun.Program) agentrun.Program {
					return meddles{program, func() {}, func() {}, func(ending *journal.Ending) {
						if ending.Reason == launcherwire.EndReasonFailed {
							ending.Error.RetryAt = time.Now().Add(time.Hour)
						}
					}}
				}
				r.launch()
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					if turn.Text() != "Do it." {
						return turn.Reply("Done.")
					}
					turn.Show()
					turn.ShowSteered(<-turn.Steers())
					time.Sleep(time.Second)
					return agentruntest.Overloaded()
				}
				v := r.viewAs(ana, "write")
				r.turn("m-1", "Do it.").next()
				pass(time.Second)
				v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
				pass(5 * time.Minute)
				v.wantStates("m-81", "saved")
				if dies {
					r.dies()
				}
				pass(54 * time.Minute)
				wantPrompts(t, r, "Do it.")
				pass(time.Hour)
				wantPrompts(t, r, "Do it.", "This is a new try.")
			})
		})
	}
}

// A person or the daemon compacts the conversation while the launcher still waits for the model to read a message. What
// the compaction asks the model is no answer, and the message gets its turn after it, unless a person stopped a turn.
func TestAnUnreadMessageGetsItsTurnAfterACompaction(t *testing.T) {
	t.Parallel()
	const reads = "What came in before this message, at the very end of your turn"
	person := func(_ *rig, v *viewer) { v.prompt("m-82", "/compact") }
	dies := func(at time.Duration) func(r *rig, v *viewer) {
		return func(r *rig, v *viewer) {
			person(r, v)
			pass(at)
			r.dies()
		}
	}
	for name, tc := range map[string]struct {
		ends     agentruntest.Outcome
		stops    bool
		read     bool
		compacts func(r *rig, v *viewer)
		takes    time.Duration
		later    []string
	}{
		"of a person":     {compacts: person, later: []string{"/compact", reads}},
		"of the daemon":   {compacts: func(r *rig, _ *viewer) { r.compact() }, later: []string{"/compact", reads}},
		"after a failure": {ends: agentruntest.Overloaded(), compacts: person, later: []string{"/compact", reads}},
		"that takes long": {compacts: person, takes: time.Minute, later: []string{"/compact", reads}},
		"two of them": {compacts: func(r *rig, v *viewer) {
			person(r, v)
			pass(time.Second)
			r.compact()
		}, later: []string{"/compact", "/compact", reads}},
		"the launcher dies in it":    {compacts: dies(time.Second), takes: time.Minute, later: []string{"/compact", reads}},
		"the launcher dies after it": {compacts: dies(time.Second), later: []string{"/compact", reads}},
		"a person stops it": {compacts: func(r *rig, v *viewer) {
			person(r, v)
			pass(time.Second)
			v.stop(r.running())
		}, takes: time.Minute, later: []string{"/compact"}},
		"after a person's stop":               {stops: true, compacts: person, later: []string{"/compact"}},
		"the model read it right before":      {read: true, compacts: person, later: []string{"/compact"}},
		"the model read it before a long one": {read: true, compacts: person, takes: time.Minute, later: []string{"/compact"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r, s := scripted(t)
				r.agent.Steering, r.agent.Unshown, r.settings.NewTries = true, true, 0
				r.launch()
				s.unseen.Store(true)
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					switch {
					case strings.HasPrefix(turn.Text(), "/compact"):
						return s.compacts(turn, tc.takes)
					case turn.Text() != "Do it.":
						turn.Show()
						return agentruntest.Outcome{}
					}
					turn.Show()
					turn.ShowSteered(<-turn.Steers())
					if tc.stops {
						return turn.Hold()
					}
					return tc.ends
				}
				v := r.viewAs(ana, "write")
				r.turn("m-1", "Do it.").next()
				pass(time.Second)
				v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
				pass(time.Second)
				v.wantStates("m-81", "saved")
				if tc.stops {
					v.stop(r.running())
					pass(time.Second)
				}
				wantPrompts(t, r, "Do it.")
				s.unseen.Store(!tc.read)
				tc.compacts(r, v)
				pass(time.Hour)
				wantPrompts(t, r, append([]string{"Do it."}, tc.later...)...)
				wantShown(t, r, "Use main.", 1)
			})
		})
	}
}

// The compaction begins at each moment of the launcher's wait, between two looks or during one, and at each one after.
func TestACompactionAtAnyMomentLeavesAnUnreadMessageItsTurn(t *testing.T) {
	t.Parallel()
	const reads = "What came in before this message, at the very end of your turn"
	for _, during := range []bool{false, true} {
		for at := time.Duration(0); at <= 5*time.Second; at += 100 * time.Millisecond {
			t.Run(fmt.Sprintf("after %s, during a look %t", at, during), func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					r, s := scripted(t)
					var due atomic.Bool
					compact := func() {
						orders, conversation := r.daemon.orders(), r.opened
						go func() { _, _ = orders.Compact(context.Background(), conversation, keep) }()
					}
					s.looks = func() {
						if due.CompareAndSwap(true, false) {
							compact()
							time.Sleep(10 * time.Millisecond)
						}
					}
					s.unseen.Store(true)
					r.agent.Steering, r.agent.Unshown = true, true
					r.launch()
					r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
						if strings.HasPrefix(turn.Text(), "/compact") {
							return s.compacts(turn, time.Minute)
						}
						turn.Show()
						if turn.Text() == "Do it." {
							turn.ShowSteered(<-turn.Steers())
						}
						return agentruntest.Outcome{}
					}
					v := r.viewAs(ana, "write")
					r.turn("m-1", "Do it.").next()
					pass(time.Second)
					v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
					pass(at)
					if during {
						due.Store(true)
					} else {
						compact()
					}
					pass(time.Hour)
					got := 0
					for _, prompt := range r.prompts() {
						if strings.HasPrefix(prompt, reads) {
							got++
						}
					}
					if got != 1 {
						t.Errorf("the message got %d turns, want 1: %q", got, r.prompts())
					}
				})
			})
		}
	}
}

func TestOnlyAnUnreadMessageGetsATurnAfterARestart(t *testing.T) {
	for name, tc := range map[string]struct {
		read bool
		want []string
	}{
		"unread": {want: []string{"Do it.", "you have not read yet"}},
		"read":   {read: true, want: []string{"Do it."}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r, s := scripted(t)
				r.agent.Steering, r.agent.Unshown = true, true
				r.launch()
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if turn.Text() == "Do it." {
						turn.ShowSteered(<-turn.Steers())
						time.Sleep(time.Second)
					}
					return agentruntest.Outcome{}
				}
				s.unseen.Store(!tc.read)
				v := r.viewAs(ana, "write")
				r.turn("m-1", "Do it.").next()
				pass(time.Second)
				v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
				pass(4 * time.Second)
				v.wantStates("m-81", "saved")
				s.unseen.Store(true)
				r.dies()
				pass(time.Hour)
				wantPrompts(t, r, tc.want...)
			})
		})
	}
}

func TestAProofThatIsHalfSavedIsCompletedAfterADeath(t *testing.T) {
	for name, tc := range map[string]struct {
		read bool
		want []string
	}{
		"unread": {want: []string{"Do it.", "you have not read yet"}},
		"read":   {read: true, want: []string{"Do it."}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r, s := scripted(t)
				r.agent.Steering, r.agent.Unshown = true, true
				r.launch()
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if turn.Text() == "Do it." {
						turn.ShowSteered(<-turn.Steers())
					}
					return agentruntest.Outcome{}
				}
				s.unseen.Store(!tc.read)
				v := r.viewAs(ana, "write")
				r.turn("m-1", "Do it.").next()
				pass(time.Second)
				s.unread.Store(true)
				v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
				pass(time.Second)
				before := filepath.Join(t.TempDir(), "journal")
				if err := os.CopyFS(before, os.DirFS(r.settings.Journal)); err != nil {
					t.Fatal(err)
				}
				s.unread.Store(false)
				pass(2 * time.Second)
				v.wantStates("m-81", "saved")
				wantPrompts(t, r, "Do it.")
				// The launcher died when it had saved the writer of the message, and not yet the proof.
				if err := errors.Join(r.end(), os.RemoveAll(r.settings.Journal), os.CopyFS(r.settings.Journal, os.DirFS(before))); err != nil {
					t.Fatal(err)
				}
				r.launch()
				pass(time.Hour)
				wantPrompts(t, r, tc.want...)
				wantShown(t, r, "Use main.", 1)
			})
		})
	}
}

func TestAMessageThatALaterTurnReadGoesInOnceOverARestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		kept := ""
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			switch turn.Text() {
			case "Do it.":
				kept = <-turn.Steers()
			case "Go on.":
				time.Sleep(10 * time.Millisecond)
				turn.ShowSteered(kept)
				return turn.Hold()
			}
			return agentruntest.Outcome{}
		}
		v := r.viewAs(ana, "write")
		r.turn("m-1", "Do it.").next()
		pass(time.Second)
		v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		v.prompt("m-82", "Go on.")
		pass(50 * time.Millisecond)
		v = afterRestart(t, r)
		v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		pass(time.Hour)
		wantShown(t, r, "Use main.", 1)
		v.wantStates("m-81", "saved")
	})
}

func TestEqualMessagesKeepTheirWritersWhenTheLauncherDiesBeforeItsLook(t *testing.T) {
	ids := map[string]string{ana: "m-81", ben: "m-82"}
	for name, order := range map[string][]string{"the first one asks first": {ana, ben}, "the second one asks first": {ben, ana}} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := steered(t)
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if turn.Text() != "Do it." {
						return agentruntest.Outcome{}
					}
					first, second := <-turn.Steers(), <-turn.Steers()
					time.Sleep(1800 * time.Millisecond)
					turn.ShowSteered(first)
					time.Sleep(time.Millisecond)
					turn.ShowSteered(second)
					return turn.Hold()
				}
				r.turn("m-1", "Do it.").next()
				pass(time.Second)
				for _, person := range []string{ana, ben} {
					r.viewAs(person, "write").steer(ids[person], "Yes.", legionacp.OutcomeInjected)
				}
				pass(2 * time.Second)
				r.dies()
				pass(time.Minute)
				for _, person := range order {
					v := r.viewAs(person, "write")
					v.steer(ids[person], "Yes.", legionacp.OutcomeInjected)
					v.wantStates(ids[person], "saved")
				}
				wantShown(t, r, "Yes.", 2)
				r.dies()
				lines := r.view("watch").messages()
				if len(lines) < 3 || !strings.HasPrefix(lines[1], `"m-81": Yes. by "`+ana) || !strings.HasPrefix(lines[2], `"m-82": Yes. by "`+ben) {
					t.Errorf("after the restarts the messages are %q, want m-81 by ana and then m-82 by ben", lines)
				}
			})
		})
	}
}

func TestUnreadMessagesGetTheirTurnsInTheirOrder(t *testing.T) {
	for _, between := range []time.Duration{0, 50 * time.Millisecond, 400 * time.Millisecond, 1600 * time.Millisecond} {
		t.Run(between.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := steered(t)
				finish := make(chan struct{})
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if turn.Text() == "Do it." {
						turn.Until(finish)
					}
					return agentruntest.Outcome{}
				}
				v := r.viewAs(ana, "write")
				r.turn("m-1", "Do it.").next()
				pass(time.Second)
				v.steer("m-81", "First.", legionacp.OutcomeInjected)
				pass(between)
				v.steer("m-82", "Second.", legionacp.OutcomeInjected)
				close(finish)
				pass(time.Minute)
				wantPrompts(t, r, "Do it.", "First.", "Second.")
			})
		})
	}
}
