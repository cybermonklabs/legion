package agentrun_test

import (
	"fmt"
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

func (v *viewer) answer(asked string) string {
	synctest.Wait()
	v.mu.Lock()
	defer v.mu.Unlock()
	if refused := v.refused[asked]; refused != nil {
		return fmt.Sprintf("error %d %s", refused.Code, refused.Data)
	}
	return string(v.answers[asked])
}

// offer sends the message as the contract says: as steering, and as a prompt after noRunningTurn.
func (v *viewer) offer(id, text string, wait time.Duration) string {
	v.r.t.Helper()
	asked := v.asks(id, text)
	pass(wait)
	got := v.answer(asked)
	if strings.Contains(got, legionacp.ReasonNoRunningTurn) {
		asked = v.prompt(id, text)
		pass(wait)
		got += " then " + v.answer(asked)
	}
	return got
}

func (r *rig) having(text string) (n int) {
	for _, prompt := range r.prompts() {
		if strings.Contains(prompt, text) {
			n++
		}
	}
	return n
}

func short(texts []string) (cut []string) {
	for _, text := range texts {
		cut = append(cut, fmt.Sprintf("%.70q", text))
	}
	return cut
}

// W1. Two people send the same words into one turn. The launcher dies before its next look at the conversation.
// After the restart each client sends its message again, in either order.
func TestTwoWriterAfterADeathAndRepeats(t *testing.T) {
	for name, tc := range map[string]struct {
		rows  int
		order []string
	}{
		"both read, ben asks first":     {2, []string{ben, ana}},
		"both read, ana asks first":     {2, []string{ana, ben}},
		"only ana's read, ben is first": {1, []string{ben, ana}},
		"only ana's read, ana is first": {1, []string{ana, ben}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := steered(t)
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					if turn.Text() != "Do it." {
						return turn.Reply("Fine.")
					}
					turn.Show()
					first, second := <-turn.Steers(), <-turn.Steers()
					time.Sleep(1800 * time.Millisecond)
					turn.ShowSteered(first)
					time.Sleep(time.Millisecond)
					if tc.rows == 2 {
						turn.ShowSteered(second)
					}
					return turn.Hold()
				}
				ids := map[string]string{ana: "m-81", ben: "m-82"}
				a, b := r.viewAs(ana, "write"), r.viewAs(ben, "write")
				r.turn("m-1", "Do it.").next()
				pass(time.Second)
				a.steer("m-81", "Yes.", legionacp.OutcomeInjected)
				time.Sleep(20 * time.Millisecond)
				b.steer("m-82", "Yes.", legionacp.OutcomeInjected)
				pass(2 * time.Second)
				t.Logf("before the death: %q", a.said())
				r.diesNow()
				pass(time.Minute)
				for _, who := range tc.order {
					v := r.viewAs(who, "write")
					t.Logf("%s sends %s again: %s; %q", who, ids[who], v.offer(ids[who], "Yes.", time.Minute), v.said())
				}
				r.diesNow()
				var rows []string
				for _, line := range r.view("watch").messages() {
					if strings.Contains(line, "Yes.") {
						rows = append(rows, line)
					}
				}
				t.Logf("rows after the second restart (ana's words first):\n%s", strings.Join(rows, "\n"))
				if len(rows) != 2 {
					t.Fatalf("rows %q", rows)
				}
				if strings.Contains(rows[0], ben) || strings.Contains(rows[1], ana) && tc.rows == 2 {
					t.Errorf("a row has the wrong writer")
				}
			})
		})
	}
}

// W2. The program does not say whether it took ana's message, and it did. Ben sends the same words into the turn.
func TestTwoWriterWhenAnAnswerWasNotKnown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Steering = true
		n := 0
		r.agent.Steered = func(string) string {
			if n++; n == 1 {
				return "queuedForLater"
			}
			return legionacp.OutcomeInjected
		}
		r.launch()
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if turn.Text() != "Do it." {
				return agentruntest.Outcome{}
			}
			first, second := <-turn.Steers(), <-turn.Steers()
			time.Sleep(time.Second)
			turn.Write(first)
			time.Sleep(time.Millisecond)
			turn.Write(second)
			time.Sleep(time.Minute)
			return agentruntest.Outcome{}
		}
		a, b := r.viewAs(ana, "write"), r.viewAs(ben, "write")
		r.turn("m-1", "Do it.").next()
		pass(time.Second)
		t.Logf("ana's message gets %s", a.answer(a.asks("m-81", "Yes.")))
		b.steer("m-82", "Yes.", legionacp.OutcomeInjected)
		pass(5 * time.Minute)
		t.Logf("ana sends it again: %s", a.offer("m-81", "Yes.", time.Minute))
		r.diesNow()
		var rows []string
		for _, line := range r.view("watch").messages() {
			if strings.Contains(line, "Yes.") {
				rows = append(rows, line)
			}
		}
		t.Logf("rows (ana's first):\n%s\nstates %q", strings.Join(rows, "\n"), a.said())
		if len(rows) != 2 || strings.Contains(rows[0], ben) || strings.Contains(rows[1], ana) {
			t.Errorf("a row has the wrong writer")
		}
	})
}

// U1. A person stops a prompt before its row is there, and nobody can read the conversation for a minute.
func TestTwoStoppedPromptWhileNobodyCanRead(t *testing.T) {
	for name, silent := range map[string]bool{"a program that names its prompts": false, "one that does not": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r, s := scripted(t)
				s.silent = silent
				r.agent.Steering, r.agent.Unshown = true, true
				r.launch()
				well := false
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					if turn.Text() == "Do it." && !well {
						return turn.Hold()
					}
					return turn.Reply("Done.")
				}
				r.turn("m-0", "Begin.").next()
				pass(time.Minute)
				v := r.viewAs(ana, "write")
				asked := v.prompt("m-81", "Do it.")
				pass(50 * time.Millisecond)
				s.unread.Store(true)
				v.stop(r.running())
				pass(time.Minute)
				s.unread.Store(false)
				pass(time.Minute)
				well = true
				t.Logf("the prompt got %s; states %q", v.answer(asked), v.statesOf("m-81"))
				t.Logf("a repeat while the stop holds: %s", v.offer("m-81", "Do it.", time.Minute))
				r.turn("m-1", "Go on.").next()
				pass(time.Minute)
				t.Logf("a repeat after a turn that ended well: %s", v.offer("m-81", "Do it.", time.Minute))
				pass(48 * time.Hour)
				t.Logf("a repeat two days later: %s", v.offer("m-81", "Do it.", time.Minute))
				t.Logf("states %q, rows %d, prompts %q", v.statesOf("m-81"), r.rows("Do it."), short(r.prompts()))
				if len(v.statesOf("m-81")) == 0 || r.rows("Do it.") != 1 {
					t.Errorf("m-81 has the states %q and %d rows, after three repeats and two days with a conversation that can be read", v.statesOf("m-81"), r.rows("Do it."))
				}
			})
		})
	}
}

// U2. The own turn of a message fails for good, and nobody can read the conversation for a minute. By the contract
// its client sends it never again after a failed turn.
func TestTwoFailedTurnWhileNobodyCanRead(t *testing.T) {
	for name, silent := range map[string]bool{"a program that names its prompts": false, "one that does not": true} {
		for _, away := range []time.Duration{0, 2 * time.Second, 5 * time.Second, time.Minute} {
			t.Run(fmt.Sprintf("%s, away for %v", name, away), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					r, s := scripted(t)
					s.silent = silent
					r.settings.NewTries = 0
					r.agent.Steering, r.agent.Unshown = true, true
					fails := true
					r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
						if turn.Text() == "Use main." && fails {
							return agentruntest.Overloaded()
						}
						return turn.Reply("Done.")
					}
					r.launch()
					r.turn("m-0", "Begin.").next()
					pass(time.Minute)
					v := r.viewAs(ana, "write")
					time.AfterFunc(2*time.Second, func() { s.unread.Store(away > 0) })
					time.AfterFunc(2*time.Second+away, func() { s.unread.Store(false) })
					asked := v.prompt("m-81", "Use main.")
					pass(24 * time.Hour)
					fails = false
					r.turn("m-2", "Go on.").next()
					pass(24 * time.Hour)
					states := v.statesOf("m-81")
					t.Logf("the prompt got %s; states %q; prompts %q", v.answer(asked), states, short(r.prompts()))
					if len(states) == 0 {
						t.Errorf("m-81 has no state after two days, and its client may not ask")
					}
				})
			})
		}
	}
}

// T1. The program keeps an unread message, and the next turn reads it. The launcher dies before its next look.
func TestTwoRowInALaterTurnAndADeath(t *testing.T) {
	for name, own := range map[string]bool{"a person's turn": false, "a turn of the program itself": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := steered(t)
				kept := ""
				later := func(turn *agentruntest.Turn) agentruntest.Outcome {
					time.Sleep(10 * time.Millisecond)
					turn.ShowSteered(kept)
					return turn.Hold()
				}
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					switch turn.Text() {
					case "Do it.":
						turn.Show()
						kept = <-turn.Steers()
						if own {
							return agentruntest.Outcome{Then: later}
						}
						return agentruntest.Outcome{}
					case "Go on.":
						turn.Show()
						return later(turn)
					default:
						return turn.Reply("Fine.")
					}
				}
				v := r.viewAs(ana, "write")
				r.turn("m-1", "Do it.").next()
				pass(time.Second)
				v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
				if !own {
					v.prompt("m-82", "Go on.")
				}
				pass(50 * time.Millisecond)
				t.Logf("before the death: rows %d, states %q", r.rows("Use main."), v.said())
				r.diesNow()
				pass(time.Minute)
				v = r.viewAs(ana, "write")
				t.Logf("its client asks again: %s", v.offer("m-81", "Use main.", time.Minute))
				pass(time.Hour)
				t.Logf("states %q, prompts %q", v.statesOf("m-81"), short(r.prompts()))
				if n := r.rows("Use main."); n != 1 {
					t.Errorf("the conversation has the message %d times", n)
				}
			})
		})
	}
}

// T2. The launcher dies after the model read a message and before its look. The client is away for eight days, and
// the launcher starts once more in that time.
func TestTwoRepeatAfterEightDaysWithoutAProof(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if turn.Text() != "Do it." {
				return turn.Reply("Fine.")
			}
			turn.Show()
			text := <-turn.Steers()
			time.Sleep(10 * time.Millisecond)
			turn.ShowSteered(text)
			return turn.Hold()
		}
		v := r.viewAs(ana, "write")
		r.turn("m-1", "Do it.").next()
		pass(time.Second)
		v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		pass(50 * time.Millisecond)
		r.diesNow()
		pass(8 * 24 * time.Hour)
		r.diesNow()
		pass(time.Minute)
		v = r.viewAs(ana, "write")
		t.Logf("eight days later: %s", v.offer("m-81", "Use main.", time.Minute))
		if n := r.rows("Use main."); n != 1 {
			t.Errorf("the conversation has the message %d times", n)
		}
	})
}

// C1. A message, and a job's result, are written at the very end of a turn, with no request after them. The
// launcher dies a second later.
func TestTwoUnreadAtTheVeryEndAndADeath(t *testing.T) {
	for name, job := range map[string]bool{"a message": false, "a job's result": true} {
		for _, dies := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, the launcher dies %v", name, dies), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					r, s := scripted(t)
					s.unseen.Store(true)
					r.agent.Steering, r.agent.Unshown = true, true
					r.launch()
					r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
						if turn.Text() != "Do it." {
							s.unseen.Store(false)
							return turn.Reply("Done.")
						}
						turn.Show()
						turn.ShowSteered(<-turn.Steers())
						return agentruntest.Outcome{}
					}
					v := r.viewAs(ana, "write")
					r.turn("m-1", "Do it.").next()
					pass(time.Second)
					if job {
						r.jobEnds("job:call_1", result)
					} else {
						v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
					}
					pass(time.Second)
					t.Logf("states %q", v.said())
					if dies {
						r.diesNow()
						v = r.viewAs(ana, "write")
						if !job {
							t.Logf("its client asks again: %s", v.offer("m-81", "Use main.", time.Second))
						}
					}
					pass(24 * time.Hour)
					t.Logf("prompts %q", short(r.prompts()))
					if len(r.prompts()) < 2 {
						t.Errorf("nothing makes the agent read it: the model had no request after it for a day")
					}
				})
			})
		}
	}
}

// R1. A person stops the turn that saved a report. Dispatch refuses the report after the stop.
func TestTwoRefusalAfterAStop(t *testing.T) {
	for name, late := range map[string]bool{"the refusal comes in the turn": false, "the refusal comes after the stop": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.agent.Steering, r.agent.Unshown = true, true
				r.daemon.refusal = replaced
				r.daemon.dispatchAway(late)
				r.launch()
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if turn.Text() == "Do it." {
						r.save(report())
						return turn.Hold()
					}
					return agentruntest.Outcome{}
				}
				v := r.viewAs(ana, "write")
				turn := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn
				pass(time.Second)
				v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
				pass(time.Minute)
				v.stop(turn)
				pass(time.Minute)
				before := len(r.prompts())
				t.Logf("a minute after the stop: prompts %q, states %q", short(r.prompts()), v.said())
				r.daemon.dispatchAway(false)
				pass(time.Hour)
				t.Logf("an hour later: prompts %q, states %q", short(r.prompts()), v.said())
				t.Logf("m-81 again: %s", v.offer("m-81", "Use main.", time.Minute))
				if len(r.prompts()) > 1 {
					t.Errorf("the launcher started a turn by itself after a person's stop (%d before Dispatch answered)", before)
				}
			})
		})
	}
}

// R2. The refusal waits for the end of a long turn. A person stops that turn, the launcher starts anew, and a
// person's next turn fails.
func TestTwoRefusalOverAStopARestartAndAFailedTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Steering, r.agent.Unshown = true, true
		r.settings.NewTries = 0
		r.daemon.dispatchAway(true)
		r.daemon.refusal = replaced
		r.launch()
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			switch turn.Text() {
			case "Do it.":
				r.save(report())
			case "The long one.":
				return turn.Hold()
			case "Fail.":
				return agentruntest.Overloaded()
			}
			return agentruntest.Outcome{}
		}
		r.turn("m-1", "Do it.").next()
		pass(time.Second)
		v := r.viewAs(ana, "write")
		turn := r.turn("m-2", "The long one.").next().(launcherwire.TurnStarted).Turn
		r.daemon.dispatchAway(false)
		pass(time.Hour)
		v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		pass(time.Second)
		v.stop(turn)
		pass(time.Hour)
		wantPrompts(t, r, "Do it.", "The long one.")
		v.wantStates("m-81", "dropped")
		r.diesNow()
		pass(time.Hour)
		wantPrompts(t, r, "Do it.", "The long one.")
		v = r.viewAs(ana, "write")
		t.Logf("after the restart m-81 gets %s", v.offer("m-81", "Use main.", time.Second))
		r.turn("m-3", "Fail.").next()
		pass(time.Hour)
		t.Logf("after a failed turn: prompts %q, m-81 gets %s", short(r.prompts()), v.offer("m-81", "Use main.", time.Second))
		byItself := len(r.prompts()) - 3
		r.turn("m-4", "Go on.").next()
		pass(time.Hour)
		t.Logf("after a turn that ended well: m-81 gets %s", v.offer("m-81", "Use main.", time.Minute))
		pass(time.Hour)
		t.Logf("at the end: prompts %q, states %q", short(r.prompts()), v.said())
		if n, m := r.having("the task was replaced"), r.rows("Use main."); n != 1 || m != 1 {
			t.Errorf("the agent heard %d times of its refused report and %d times of m-81", n, m)
		}
		if byItself > 0 {
			t.Errorf("%d turns started by themselves while the stop still held", byItself)
		}
	})
}

// R3. The model fails each turn. How often does the launcher start the turn that tells of a refused report?
func TestTwoRefusalWhenEachTurnFails(t *testing.T) {
	overflow := agentruntest.Overloaded()
	overflow.Status, overflow.Terminal = 400, "prompt_too_long"
	for name, tc := range map[string]struct {
		refuse *acp.RequestError
		fails  agentruntest.Outcome
		row    bool
	}{
		"before the program takes the prompt": {refuse: agentruntest.Overloaded().Error},
		"without a row":                       {fails: agentruntest.Overloaded()},
		"with a row":                          {fails: agentruntest.Overloaded(), row: true},
		"a full context, without a row":       {fails: overflow},
		"a full context, with a row":          {fails: overflow, row: true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.agent.Steering, r.agent.Unshown = true, true
				r.settings.NewTries = 3
				r.daemon.refusal = replaced
				r.daemon.dispatchAway(true)
				fails := false
				r.agent.Refuse = func(string) *acp.RequestError {
					if fails {
						return tc.refuse
					}
					return nil
				}
				var at []string
				began := time.Now()
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					if !fails {
						turn.Show()
						if turn.Text() == "Do it." {
							r.save(report())
						}
						return agentruntest.Outcome{}
					}
					at = append(at, time.Since(began).Round(time.Second).String())
					if tc.row {
						turn.Show()
					}
					return tc.fails
				}
				r.launch()
				r.turn("m-1", "Do it.").next()
				pass(time.Minute)
				fails = true
				r.turn("m-2", "And now this.")
				pass(time.Minute)
				before := len(r.prompts())
				r.daemon.dispatchAway(false)
				pass(time.Hour)
				first := len(r.prompts())
				pass(time.Hour)
				t.Logf("prompts: %d before the refusal, %d in the hour after it, %d in the next hour; %d of them tell of the refusal; they came at %v",
					before, first-before, len(r.prompts())-first, r.having("the task was replaced"), at)
				if n := len(r.prompts()) - first; n > 0 {
					t.Errorf("the launcher still starts %d turns an hour that fail, and has 3 new tries", n)
				}
			})
		})
	}
}

// R4. A refusal and an unread message at the end of one turn, and a message that waits for a new try.
func TestTwoRefusalAndAMessage(t *testing.T) {
	for name, fails := range map[string]int{"the message was not read": 0, "the turn of the message fails twice": 2} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.agent.Steering, r.agent.Unshown = true, true
				r.daemon.refusal = replaced
				r.daemon.dispatchAway(true)
				left := fails
				r.agent.Refuse = func(prompt string) *acp.RequestError {
					if prompt == "Use main." && left > 0 {
						left--
						return agentruntest.Overloaded().Error
					}
					return nil
				}
				r.launch()
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if turn.Text() == "Do it." {
						r.save(report())
						<-turn.Steers()
					}
					time.Sleep(time.Second)
					return agentruntest.Outcome{}
				}
				v := r.viewAs(ana, "write")
				r.turn("m-1", "Do it.").next()
				pass(time.Second)
				v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
				pass(3500 * time.Millisecond)
				r.daemon.dispatchAway(false)
				pass(2 * time.Hour)
				t.Logf("prompts %q, states %q", short(r.prompts()), v.said())
				if n, m := r.having("the task was replaced"), r.rows("Use main."); n != 1 || m != 1 {
					t.Errorf("the agent heard %d times of its refused report and %d times of m-81", n, m)
				}
				v.wantStates("m-81", "saved")
				r.diesNow()
				for _, line := range r.view("watch").messages() {
					t.Logf("%.120s", strings.ReplaceAll(line, "\n", " "))
					if strings.Contains(line, "Use main.") && !strings.Contains(line, ana) || strings.Contains(line, "refused") && !strings.Contains(line, `by "legion"`) {
						t.Errorf("the wrong writer: %s", line)
					}
				}
			})
		})
	}
}

// J. A job's result and a message go into one turn at the same time. The turn ends, a person stops it, or the
// launcher or the program dies, and the model read both, one or none.
func TestTwoJobAndMessageAtOnce(t *testing.T) {
	outcomes := map[string]int{}
	for _, between := range []string{"end", "stop", "launcher", "program"} {
		for _, reads := range []string{"none", "job", "message", "both"} {
			for _, jobFirst := range []bool{true, false} {
				for _, later := range []time.Duration{0, 50 * time.Millisecond, 3 * time.Second} {
					name := fmt.Sprintf("%s, reads %s, job first %v, after %v", between, reads, jobFirst, later)
					t.Run(name, func(t *testing.T) {
						synctest.Test(t, func(t *testing.T) {
							r := withJobs(t)
							r.agent.Steering, r.agent.Unshown = true, true
							finish := make(chan struct{})
							r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
								turn.Show()
								if turn.Text() != "Do it." {
									time.Sleep(time.Second)
									return agentruntest.Outcome{}
								}
								for range 2 {
									text := <-turn.Steers()
									if job := text == result; reads == "both" || job && reads == "job" || !job && reads == "message" {
										turn.ShowSteered(text)
									}
								}
								turn.Until(finish)
								select {
								case <-turn.Done():
									return agentruntest.Outcome{Stop: acp.StopReasonCancelled}
								default:
									return agentruntest.Outcome{}
								}
							}
							r.launch()
							r.turn("m-0", "Begin.").next()
							pass(time.Minute)
							v := r.viewAs(ana, "write")
							turn := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn
							pass(time.Second)
							if jobFirst {
								r.jobEnds("job:call_1", result)
							}
							v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
							if !jobFirst {
								r.jobEnds("job:call_1", result)
							}
							pass(later)
							switch between {
							case "end":
								close(finish)
							case "stop":
								v.stop(turn)
							case "launcher":
								r.diesNow()
							case "program":
								r.crash()
								r.launch()
							}
							if between == "launcher" || between == "program" {
								v = r.viewAs(ana, "write")
								t.Logf("again: %s", v.offer("m-81", "Use main.", time.Minute))
							}
							pass(time.Minute)
							states := v.statesOf("m-81")
							t.Logf("a minute later: prompts %q, states %q", short(r.prompts()), v.said())
							if between == "stop" && reads != "both" && reads != "message" && (r.having("Use main.") > 0 || !slices.Equal(states, []string{"dropped"})) {
								t.Errorf("after the stop m-81 has the states %q, and %d prompts have it", states, r.having("Use main."))
							}
							for i := range 3 {
								if r.rows("Use main.") > 0 {
									break
								}
								t.Logf("again: %s", v.offer("m-81", "Use main.", time.Minute))
								r.turn(fmt.Sprint("d-", i), "Go on.").next()
								pass(time.Minute)
							}
							pass(time.Hour)
							states = v.statesOf("m-81")
							results, lost := strings.Count(strings.Join(r.agent.Shown(r.opened), "\x00"), result), r.having("may not have reached you")+r.having("may still run")
							outcomes[fmt.Sprintf("%s: %d results, %d lost", between, results, lost)]++
							if n := r.rows("Use main."); n != 1 || len(states) == 0 || states[len(states)-1] != "saved" || slices.Contains(states[slices.Index(states, "saved"):], "dropped") {
								t.Errorf("m-81 has %d rows and the states %q", n, states)
							}
							if results > 1 || results+lost == 0 || (between == "end" || between == "stop") && results != 1 {
								t.Errorf("the conversation has the result %d times, and %d times that it can be lost", results, lost)
							}
							wantHeld(t, r)
							r.diesNow()
							for _, line := range r.view("watch").messages() {
								if strings.Contains(line, "Use main.") && !strings.Contains(line, ana) || strings.Contains(line, "BGW7A3F") && !strings.Contains(line, `by "legion"`) {
									t.Logf("NOWRITER %s: %.100s", name, line)
									if strings.Contains(line, "Use main.") && strings.Contains(line, "legion") || strings.Contains(line, "BGW7A3F") && strings.Contains(line, ana) {
										t.Errorf("the wrong writer: %s", line)
									}
								}
							}
						})
					})
				}
			}
		}
	}
	t.Logf("%v", outcomes)
}

// F. The own turn of a message fails, and its client asks again every ten seconds for an hour.
func TestTwoOwnTurnFailsWhileItsClientAsks(t *testing.T) {
	for _, kind := range []string{"refused", "without a row", "with a row"} {
		for _, silent := range []bool{false, true} {
			for _, tries := range []int{0, 1, 3} {
				for _, unread := range []bool{false, true} {
					name := fmt.Sprintf("%s, silent %v, %d tries, unread before %v", kind, silent, tries, unread)
					t.Run(name, func(t *testing.T) {
						synctest.Test(t, func(t *testing.T) {
							r, s := scripted(t)
							s.silent = silent
							r.settings.NewTries = tries
							r.agent.Steering, r.agent.Unshown = true, true
							fails := true
							r.agent.Refuse = func(prompt string) *acp.RequestError {
								if fails && kind == "refused" && prompt != "Do it." {
									return agentruntest.Overloaded().Error
								}
								return nil
							}
							var at []string
							r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
								if turn.Text() == "Do it." {
									turn.Show()
									if unread {
										<-turn.Steers()
									}
									return agentruntest.Outcome{}
								}
								if !fails {
									turn.Show()
									return agentruntest.Outcome{}
								}
								if kind == "with a row" {
									turn.Show()
								}
								return agentruntest.Overloaded()
							}
							r.launch()
							r.turn("m-1", "Do it.").next()
							v := r.viewAs(ana, "write")
							if unread {
								v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
							} else {
								pass(time.Minute)
								v.prompt("m-81", "Use main.")
							}
							began := time.Now()
							seen := 1
							for range 360 {
								asked := v.asks("m-81", "Use main.")
								pass(10 * time.Second)
								if strings.Contains(v.answer(asked), legionacp.ReasonNoRunningTurn) {
									v.prompt("m-81", "Use main.")
								}
								for _, prompt := range r.prompts()[seen:] {
									seen++
									at = append(at, fmt.Sprintf("%v %.12s", time.Since(began).Round(time.Second), prompt))
								}
							}
							states := slices.Compact(v.statesOf("m-81"))
							own, all := r.having("Use main."), len(r.prompts())-1
							t.Logf("in the bad hour: %d turns, %d with the message, states %q, at %v", all, own, states, at)
							want := []string{"dropped"}
							if kind == "with a row" {
								want = []string{"saved"}
							}
							if !slices.Equal(states, want) {
								t.Errorf("after the bad hour the states are %q, want %q", states, want)
							}
							if all > tries+2 || own > tries+1 {
								t.Errorf("%d turns in the bad hour, %d with the message, and the launcher has %d new tries", all, own, tries)
							}
							fails = false
							r.turn("m-2", "Go on.").next()
							for range 12 {
								v.offer("m-81", "Use main.", 5*time.Second)
							}
							pass(time.Hour)
							states = slices.Compact(v.statesOf("m-81"))
							if n := r.rows("Use main."); n != 1 || len(states) == 0 || states[len(states)-1] != "saved" || len(states) > 2 {
								t.Errorf("at the end m-81 has %d rows and the states %q; prompts %q", n, states, short(r.prompts()))
							}
						})
					})
				}
			}
		}
	}
}

// Q. A person's stop ends a subagent, and the launcher says so before the next prompt, which a client sends.
func TestTwoQuietJobBeforeAClientsPrompt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := withJobs(t)
		r.agent.Steering, r.agent.Unshown = true, true
		r.launch()
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			return agentruntest.Outcome{}
		}
		r.stoppedTurn()
		pass(time.Minute)
		v := r.viewAs(ana, "write")
		t.Logf("the prompt gets %s", v.offer("m-81", "Look.", time.Minute))
		t.Logf("prompts %q, states %q", r.prompts(), v.said())
		v.wantStates("m-81", "saved")
		wantHeld(t, r)
		r.diesNow()
		for _, line := range r.view("watch").messages() {
			t.Logf("%s", line)
			if strings.Contains(line, "Look.") && !strings.Contains(line, ana) || strings.Contains(line, "subagent One") && strings.Contains(line, ana) {
				t.Errorf("the wrong writer, or none: %s", line)
			}
		}
	})
}

// N. After a stop where the launcher was not certain, the client repeats its message at each moment around the
// next turn, which ends well, fails or is stopped too.
func TestTwoRepeatAfterAnUncertainStop(t *testing.T) {
	outcomes := map[string]int{}
	for _, had := range []bool{true, false} {
		for _, next := range []string{"well", "fail", "stop"} {
			for _, dies := range []bool{false, true} {
				for _, at := range []time.Duration{-time.Millisecond, 0, time.Millisecond, 100 * time.Millisecond, 3 * time.Second, 20 * time.Second} {
					name := fmt.Sprintf("in the conversation %v, the next turn %s, a restart %v, at %v", had, next, dies, at)
					t.Run(name, func(t *testing.T) {
						synctest.Test(t, func(t *testing.T) {
							r, s := scripted(t)
							r.settings.NewTries = 0
							r.agent.Steering, r.agent.Unshown = true, true
							r.launch()
							r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
								turn.Show()
								if turn.Text() == "Do it." {
									text := <-turn.Steers()
									if had {
										turn.ShowSteered(text)
									}
									return turn.Hold()
								}
								if turn.Text() != "Go on." {
									return agentruntest.Outcome{}
								}
								end := time.After(10 * time.Second)
								for {
									select {
									case <-turn.Steers(): // It never reads it.
									case <-turn.Done():
										return agentruntest.Outcome{Stop: acp.StopReasonCancelled}
									case <-end:
										if next == "fail" {
											return agentruntest.Overloaded()
										}
										return agentruntest.Outcome{}
									}
								}
							}
							v := r.viewAs(ana, "write")
							turn := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn
							pass(time.Second)
							s.unread.Store(true)
							v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
							v.stop(turn)
							pass(time.Minute)
							v.wantStates("m-81")
							s.unread.Store(false)
							if dies {
								r.diesNow()
								v = r.viewAs(ana, "write")
							}
							b := r.viewAs(ben, "write")
							var asked string
							repeat := func() { asked = v.asks("m-81", "Use main.") }
							if at < 0 {
								repeat()
							}
							b.prompt("m-82", "Go on.")
							if at >= 0 {
								pass(at)
								repeat()
							}
							pass(time.Second)
							if next == "stop" {
								v.stop(r.running())
							}
							pass(time.Minute)
							first := v.answer(asked)
							states := v.statesOf("m-81")
							rows := r.rows("Use main.")
							t.Logf("the repeat got %s; states %q; rows %d; prompts %q", first, states, rows, short(r.prompts()))
							if len(states) == 0 && !strings.Contains(first, "error") {
								t.Errorf("no state after the repeat")
							}
							for i := range 4 {
								if got := v.statesOf("m-81"); len(got) > 0 && got[len(got)-1] == "saved" {
									break
								}
								got := v.offer("m-81", "Use main.", time.Minute)
								t.Logf("again: %s", got)
								if strings.Contains(got, legionacp.ReasonStopped) {
									r.turn(fmt.Sprint("d-", i), "Well.").next()
									pass(time.Minute)
								}
							}
							pass(time.Hour)
							states = v.statesOf("m-81")
							outcomes[fmt.Sprintf("had %v next %s: %q", had, next, slices.Compact(slices.Clone(states)))]++
							if n := r.rows("Use main."); n != 1 || len(states) == 0 || states[len(states)-1] != "saved" {
								t.Errorf("at the end m-81 has %d rows and the states %q; prompts %q", n, states, short(r.prompts()))
							}
						})
					})
				}
			}
		}
	}
	for outcome, n := range outcomes {
		t.Logf("%d times %s", n, outcome)
	}
}
