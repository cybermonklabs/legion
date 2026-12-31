package agentrun_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
)

func (v *viewer) said() []string {
	synctest.Wait()
	v.mu.Lock()
	defer v.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(v.states), func(s string) bool { return strings.HasPrefix(s, "answer ") })
}

func (v *viewer) count(line string) (n int) {
	for _, s := range v.said() {
		if s == line {
			n++
		}
	}
	return n
}

// Two messages with the same words go into one turn, and the model reads only the first.
func TestJudgeEqualMessagesOneRead(t *testing.T) {
	for name, stop := range map[string]bool{"the turn ends": false, "a person stops": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := steered(t)
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if turn.Text() != "Do it." {
						return agentruntest.Outcome{}
					}
					turn.ShowSteered(<-turn.Steers())
					<-turn.Steers() // It never reads this one.
					if stop {
						return turn.Hold()
					}
					return agentruntest.Outcome{}
				}
				a, b := r.viewAs(ana, "write"), r.viewAs(ben, "write")
				turn := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn
				pass(time.Second)
				a.steer("m-81", "Continue.", legionacp.OutcomeInjected)
				pass(10 * time.Second)
				b.steer("m-82", "Continue.", legionacp.OutcomeInjected)
				if stop {
					a.stop(turn)
				}
				pass(time.Hour)
				rows := 0
				data, _ := os.ReadFile(filepath.Join(r.agent.ConfigDir, "projects", "-scripted", r.opened+".jsonl"))
				rows = strings.Count(string(data), "Continue.")
				t.Logf("prompts %q; the conversation holds the words %d times; the client saw:\n%s", r.prompts(), rows, strings.Join(a.said(), "\n"))
				if saved := a.count("m-81 is saved") + a.count("m-82 is saved"); saved > rows {
					t.Errorf("%d messages are saved, and the conversation holds %d", saved, rows)
				}
			})
		})
	}
}

func TestJudgeEqualMessagesTogetherOneRead(t *testing.T) {
	for name, stop := range map[string]bool{"the turn ends": false, "a person stops": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := steered(t)
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if turn.Text() != "Do it." {
						return agentruntest.Outcome{}
					}
					first := <-turn.Steers()
					time.Sleep(2 * time.Second) // The next request to the model takes one message.
					turn.ShowSteered(first)
					<-turn.Steers()
					if stop {
						return turn.Hold()
					}
					return agentruntest.Outcome{}
				}
				a, b := r.viewAs(ana, "write"), r.viewAs(ben, "write")
				turn := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn
				pass(time.Second)
				a.steer("m-81", "Continue.", legionacp.OutcomeInjected)
				pass(time.Second)
				b.steer("m-82", "Continue.", legionacp.OutcomeInjected)
				pass(10 * time.Second)
				if stop {
					a.stop(turn)
				}
				pass(time.Hour)
				data, _ := os.ReadFile(filepath.Join(r.agent.ConfigDir, "projects", "-scripted", r.opened+".jsonl"))
				rows := strings.Count(string(data), "Continue.")
				t.Logf("prompts %q; rows %d; saw:\n%s", r.prompts(), rows, strings.Join(a.said(), "\n"))
				if saved := a.count("m-81 is saved") + a.count("m-82 is saved"); saved > rows {
					t.Errorf("%d messages are saved, and the conversation holds %d", saved, rows)
				}
			})
		})
	}
}

// A message that the last turn did not read, and then a person's prompt with the same words.
func TestJudgeUnreadMessageAndALaterPromptWithTheSameWords(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if turn.Text() == "Do it." {
				<-turn.Steers()
			}
			return agentruntest.Outcome{}
		}
		a, b := r.viewAs(ana, "write"), r.viewAs(ben, "write")
		r.turn("m-1", "Do it.").next()
		pass(time.Second)
		a.steer("m-81", "Continue.", legionacp.OutcomeInjected)
		pass(50 * time.Millisecond)
		b.prompt("m-82", "Continue.")
		pass(time.Hour)
		data, _ := os.ReadFile(filepath.Join(r.agent.ConfigDir, "projects", "-scripted", r.opened+".jsonl"))
		rows := strings.Count(string(data), "Continue.")
		t.Logf("prompts %q; rows %d; saw:\n%s", r.prompts(), rows, strings.Join(a.said(), "\n"))
		if saved := a.count("m-81 is saved") + a.count("m-82 is saved"); saved > rows {
			t.Errorf("%d messages are saved, and the conversation holds %d", saved, rows)
		}
	})
}

// A message whose words are the last block of another message.
func TestJudgeWordsAtTheEndOfAnotherMessage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if turn.Text() == "Do it." {
				turn.Show()
				<-turn.Steers()
				return turn.Hold()
			}
			turn.Show()
			return agentruntest.Outcome{}
		}
		a := r.viewAs(ana, "write")
		turn := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn
		pass(time.Second)
		a.steer("m-81", "Yes.", legionacp.OutcomeInjected)
		a.stop(turn)
		pass(10 * time.Millisecond)
		params := written(a, "m-82", "", nil)
		params["prompt"] = []acp.ContentBlock{acp.TextBlock("Do you still want this?"), acp.TextBlock("Yes.")}
		a.asked++
		a.send(map[string]any{"id": a.asked, "method": acp.AgentMethodSessionPrompt, "params": params})
		pass(time.Minute)
		t.Logf("prompts %q; saw:\n%s", r.prompts(), strings.Join(a.said(), "\n"))
		if a.count("m-81 is saved") > 0 {
			t.Errorf("m-81 is saved, and only the end of another message has its words")
		}
	})
}

// Two people send the same words, each in a row of its own, and the launcher dies at each moment.
func TestJudgeWriterOfEqualMessagesWhenTheLauncherDies(t *testing.T) {
	for _, gap := range []time.Duration{0, 20 * time.Millisecond, 150 * time.Millisecond} {
		for later := time.Duration(0); later <= 500*time.Millisecond; later += 10 * time.Millisecond {
			t.Run(fmt.Sprintf("%v %v", gap, later), func(t *testing.T) {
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
					time.Sleep(time.Millisecond)
					pass(later)
					r.dies()
					var rows []string
					for _, line := range r.view("watch").messages() {
						if strings.Contains(line, "Yes.") {
							rows = append(rows, line)
						}
					}
					if len(rows) != 2 {
						t.Fatalf("rows %q", rows)
					}
					if strings.Contains(rows[0], ben) || strings.Contains(rows[1], ana) {
						t.Errorf("gap %v, dies %v later: the rows are (ana's first, ben's second)\n%s", gap, later, strings.Join(rows, "\n"))
					}
				})
			})
		}
	}
}

// A message whose turn fails before the program takes it gets a new try. Who wrote it, after a restart?
func TestJudgeWriterAfterANewTry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		r.agent.Refuse = refusesOnce()
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Reply("Done.") }
		v := r.viewAs(ana, "write")
		v.ended(v.prompt("m-81", "Do it."), `{"stopReason":"_failed"}`)
		pass(time.Hour)
		t.Logf("prompts %q; saw:\n%s", r.prompts(), strings.Join(v.said(), "\n"))
		r.dies()
		got := r.view("watch").messages()
		if len(got) == 0 || !strings.Contains(got[0], ana) {
			t.Errorf("after a restart the message is %q, want that %s wrote it", got, ana)
		}
	})
}

// The same for a message that went into a turn unread, whose own turn then fails before the program takes it.
func TestJudgeUnreadMessageWhoseOwnTurnFails(t *testing.T) {
	for _, tries := range []int{0, 3, 6} {
		t.Run(fmt.Sprint(tries), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.agent.Steering, r.agent.Unshown = true, true
				r.settings.NewTries = tries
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
				pass(time.Second)
				v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
				pass(24 * time.Hour)
				r.agent.Refuse = nil
				r.turn("m-2", "Go on.").next()
				pass(24 * time.Hour)
				t.Logf("%d new tries; prompts %q; saw:\n%s", tries, r.prompts(), strings.Join(v.said(), "\n"))
				if v.count("m-81 is saved")+v.count("m-81 is dropped") == 0 {
					t.Errorf("m-81 has no state after two days, and its client heard only that it is injected")
				}
			})
		})
	}
}

func TestJudgeCommandThatWaitsAndAStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := commanded(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			return turn.Hold()
		}
		v := r.viewAs(ana, "write")
		turn := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn
		pass(time.Second)
		v.steer("m-81", "/compact", "promptRequired command")
		v.stop(turn)
		pass(time.Second)
		var got legionacp.SteeringResult
		v.call(&got, legionacp.MethodSteering, written(v, "m-81", "/compact", nil))
		t.Logf("after the stop the command gets %s %s", got.Outcome, got.Reason)
	})
}

func TestJudgeCommandThatFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := commanded(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if turn.Text() == "/compact" {
				return agentruntest.Overloaded()
			}
			return turn.Reply("Done.")
		}
		v := r.viewAs(ana, "write")
		v.ended(v.prompt("m-81", "/compact"), `{"stopReason":"_failed"}`)
		pass(time.Hour)
		t.Logf("prompts after a failed /compact of an idle agent: %q", r.prompts())
	})
}

func TestJudgeRepeatAfterEightDays(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Reply("Done.") }
		v := r.viewAs(ana, "write")
		v.ended(v.prompt("m-81", "Do it."), `{"stopReason":"end_turn"}`)
		pass(8 * 24 * time.Hour)
		v.prompt("m-82", "Go on.")
		pass(time.Minute)
		var got legionacp.SteeringResult
		v.call(&got, legionacp.MethodSteering, written(v, "m-81", "Do it.", nil))
		t.Logf("eight days later a repeat gets %s %s; saw\n%s", got.Outcome, got.Reason, strings.Join(v.said(), "\n"))
	})
}

func TestJudgeSubagentCommands(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := commanded(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			return turn.Hold()
		}
		v := r.viewAs(ana, "write")
		r.turn("m-1", "Do it.").next()
		pass(time.Second)
		r.agent.SendFrom("a-subagent", map[string]any{"sessionUpdate": "available_commands_update", "availableCommands": []any{}})
		pass(time.Second)
		var got legionacp.SteeringResult
		v.call(&got, legionacp.MethodSteering, written(v, "m-81", "/compact", nil))
		t.Logf("after a subagent named its commands, /compact gets %q %q", got.Outcome, got.Reason)
	})
}

func TestJudgeBrokenLineOfWriters(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Reply("Done.") }
		v := r.viewAs(ana, "write")
		v.prompt("m-81", "One.")
		pass(time.Minute)
		file, err := os.OpenFile(filepath.Join(r.dir, "writers.jsonl"), os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = file.WriteString(`{"message":"half a li`)
		_ = file.Close()
		v.prompt("m-82", "Two.")
		pass(time.Minute)
		v.prompt("m-83", "Three.")
		pass(time.Minute)
		r.dies()
		t.Logf("after half a line:\n%s", strings.Join(r.view("watch").messages(), "\n"))
	})
}

func TestJudgeOpenPromptAtTheEndOfTheSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			return turn.Hold()
		}
		v := r.viewAs(ana, "write")
		asked := v.prompt("m-81", "Do it.")
		pass(time.Second)
		began := time.Now()
		if err := r.end(); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		v.mu.Lock()
		defer v.mu.Unlock()
		t.Logf("the end took %v; the prompt got %s %v; lines\n%s", time.Since(began), v.answers[asked], v.refused[asked], strings.Join(v.lines, "\n"))
	})
}

var _ = fmt.Sprint
