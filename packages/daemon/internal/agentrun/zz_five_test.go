package agentrun_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
)

// counting counts how often the runner looks into the conversation.
type counting struct {
	agentrun.Program
	looks *atomic.Int64
}

func (p counting) Shows(conversation string, sought agentrun.Sought) ([]agentrun.Place, error) {
	p.looks.Add(1)
	return p.Program.Shows(conversation, sought)
}

func scriptedFor(t *testing.T, silent bool) (*rig, *script, *atomic.Int64) {
	t.Helper()
	r, s := scripted(t)
	s.silent = silent
	inner, looks := r.wrap, new(atomic.Int64)
	r.wrap = func(program agentrun.Program) agentrun.Program { return counting{inner(program), looks} }
	r.agent.Steering, r.agent.Unshown = true, true
	return r, s, looks
}

var programs = map[string]bool{"names its prompts": false, "silent": true}

func (r *rig) writersOf(text string) (lines []string) {
	r.t.Helper()
	for _, line := range r.view("watch").messages() {
		if strings.Contains(line, text) {
			lines = append(lines, line)
		}
	}
	return lines
}

// 1. The message's own turn fails for good, and for a while nobody can read the conversation. The client does
// what the contract says: after a failed turn it does not send the message again.
func TestFiveOwnTurnFailsWhileNobodyCanRead(t *testing.T) {
	overflow := agentruntest.Overloaded()
	overflow.Status, overflow.Terminal = 400, "prompt_too_long"
	ends := map[string]agentruntest.Outcome{"overloaded": agentruntest.Overloaded(), "full context": overflow}
	type window struct{ from, long time.Duration }
	for program, silent := range programs {
		for end, outcome := range ends {
			for _, way := range []string{"prompt", "steered", "last of three tries"} {
				for _, away := range []window{{0, 0}, {0, time.Second}, {1400 * time.Millisecond, 400 * time.Millisecond}, {0, 3 * time.Second}, {0, time.Minute}} {
					t.Run(fmt.Sprintf("%s, %s, %s, away from %v for %v", program, end, way, away.from, away.long), func(t *testing.T) {
						synctest.Test(t, func(t *testing.T) {
							r, s, _ := scriptedFor(t, silent)
							r.settings.NewTries = 0
							if way == "last of three tries" {
								r.settings.NewTries = 2
							}
							fails, opened := true, 0
							r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
								switch {
								case turn.Text() == "Do it.":
									turn.Show()
									<-turn.Steers()
									return agentruntest.Outcome{}
								case (turn.Text() == "Use main." || strings.HasPrefix(turn.Text(), "A turn of yours failed")) && fails:
									if opened++; away.long > 0 {
										mine := opened
										open := func(shut bool) func() {
											return func() {
												if mine == opened {
													s.unread.Store(shut)
												}
											}
										}
										time.AfterFunc(away.from, open(true))
										time.AfterFunc(away.from+away.long, open(false))
										if away.from == 0 {
											s.unread.Store(true)
										}
									}
									return outcome
								}
								return turn.Reply("Done.")
							}
							r.launch()
							r.turn("m-0", "Begin.").next()
							pass(time.Minute)
							v := r.viewAs(ana, "write")
							asked := ""
							if way == "steered" {
								r.turn("m-1", "Do it.").next()
								v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
							} else {
								asked = v.prompt("m-81", "Use main.")
							}
							pass(time.Hour)
							fails = false
							r.turn("m-2", "Go on.").next()
							pass(47 * time.Hour)
							states, rows := v.statesOf("m-81"), r.rows("Use main.")
							heard := "only injected"
							if asked != "" {
								heard = v.answer(asked)
							}
							t.Logf("FIVE1 client heard %s; states %q; rows %d; prompts %q", heard, states, rows, short(r.prompts()))
							if len(states) == 0 && rows == 0 {
								t.Errorf("LOST: two days later m-81 is not in the conversation, and it has no state")
								t.Logf("FIVE1 a repeat against the contract gets %s; states %q; rows %d", v.offer("m-81", "Use main.", time.Minute), v.statesOf("m-81"), r.rows("Use main."))
								if r.rows("Use main.") == 0 {
									r.dies()
									v = r.viewAs(ana, "write")
									t.Logf("FIVE1 after a restart a repeat gets %s; states %q; rows %d", v.offer("m-81", "Use main.", time.Minute), v.statesOf("m-81"), r.rows("Use main."))
								}
							}
						})
					})
				}
			}
		}
	}
}

// 2. A message of a person that begins with a slash and is no command.
func TestFiveWordsThatBeginWithASlash(t *testing.T) {
	for program, silent := range programs {
		for _, text := range []string{"/srv/app is broken, repair it.", "Repair /srv/app."} {
			for _, end := range []string{"stopped", "failed for good", "failed once", "well"} {
				t.Run(fmt.Sprintf("%s, %q, %s", program, text, end), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						r, _, _ := scriptedFor(t, silent)
						if end == "failed for good" {
							r.settings.NewTries = 0
						}
						first := true
						r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
							if turn.Text() == text && first {
								first = false
								switch end {
								case "stopped":
									return turn.Hold()
								case "well":
									return agentruntest.Outcome{}
								}
								return agentruntest.Overloaded()
							}
							return turn.Reply("Done.")
						}
						r.launch()
						r.turn("m-0", "Begin.").next()
						pass(time.Minute)
						v := r.viewAs(ana, "write")
						asked := v.prompt("m-81", text)
						pass(50 * time.Millisecond)
						if end == "stopped" {
							v.stop(r.running())
						}
						pass(time.Hour)
						states, rows := v.statesOf("m-81"), r.rows(text)
						t.Logf("FIVE2 client heard %s; states %q; rows %d; prompts %q", v.answer(asked), states, rows, short(r.prompts()))
						if end != "well" && slices.Contains(states, "saved") && rows == 0 {
							t.Errorf("LOST: m-81 is saved, its turn did not end well, and the conversation does not have it")
						}
					})
				})
			}
		}
	}
}

// 3. Ordinary messages: no stop, no death. How long after its row does each get its state, and who wrote it?
func TestFiveOrdinaryMessages(t *testing.T) {
	const step = 20 * time.Millisecond
	var worst, checked = time.Duration(0), 0
	for program, silent := range programs {
		for _, count := range []int{1, 2, 7} {
			for _, before := range []time.Duration{0, 130 * time.Millisecond, 2500 * time.Millisecond, 7 * time.Minute} {
				for _, row := range []time.Duration{0, 1100 * time.Millisecond, 4 * time.Second, 3 * time.Minute} {
					t.Run(fmt.Sprintf("%s, %d messages, %v into the turn, rows after %v", program, count, before, row), func(t *testing.T) {
						synctest.Test(t, func(t *testing.T) {
							r, _, _ := scriptedFor(t, silent)
							var lock sync.Mutex
							rowAt := map[string]time.Time{}
							wrote := func(text string) { lock.Lock(); defer lock.Unlock(); rowAt[text] = time.Now() }
							r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
								switch text := turn.Text(); {
								case text == "Do it.":
									turn.Show()
									for range count {
										steered := <-turn.Steers()
										time.Sleep(row / time.Duration(count))
										turn.ShowSteered(steered)
										wrote(steered)
									}
									time.Sleep(3 * time.Second)
								case strings.HasPrefix(text, "Prompt"):
									time.Sleep(row)
									turn.Show()
									wrote(text)
									time.Sleep(min(before, 20*time.Second))
								default:
									return turn.Reply("Done.")
								}
								turn.Say("Done.")
								return agentruntest.Outcome{}
							}
							r.launch()
							people := []*viewer{r.viewAs(ana, "write"), r.viewAs(ben, "write")}
							names := []string{ana, ben}
							texts, writers := map[string]string{}, map[string]string{}
							savedAt := map[string]time.Time{}
							watch := func() {
								for range int(10 * time.Minute / step) {
									pass(step)
									missing := false
									for id := range texts {
										if savedAt[id].IsZero() && len(people[0].statesOf(id)) > 0 {
											savedAt[id] = time.Now()
										}
										missing = missing || savedAt[id].IsZero()
									}
									if !missing {
										return
									}
								}
							}
							r.turn("m-1", "Do it.").next()
							pass(before)
							for i := range count {
								id := fmt.Sprintf("m-%d", 80+i)
								texts[id], writers[id] = fmt.Sprintf("Steered %d.", i), names[i%2]
								people[i%2].steer(id, texts[id], legionacp.OutcomeInjected)
							}
							watch()
							pass(time.Minute)
							for i := range count {
								id := fmt.Sprintf("p-%d", 80+i)
								texts[id], writers[id] = fmt.Sprintf("Prompt %d.", i), names[i%2]
								people[i%2].prompt(id, texts[id])
								watch()
								pass(time.Minute)
							}
							for id, text := range texts {
								states := people[1].statesOf(id)
								if !slices.Equal(states, []string{"saved"}) {
									t.Errorf("%s has the states %q", id, states)
									continue
								}
								delay := savedAt[id].Sub(rowAt[text])
								checked++
								worst = max(worst, delay)
								if delay > 2*time.Second+step {
									t.Errorf("%s was saved %v after its row", id, delay)
								}
							}
							r.dies()
							lines := r.view("watch").messages()
							for id, text := range texts {
								n := 0
								for _, line := range lines {
									if strings.Contains(line, text) {
										n++
										if !strings.Contains(line, fmt.Sprintf("%q: %s by %q", id, text, writers[id])) {
											t.Errorf("%s was written by %s, and after a restart its line is %s", id, writers[id], line)
										}
									}
								}
								if n != 1 {
									t.Errorf("%s has %d lines after a restart", id, n)
								}
							}
						})
					})
				}
			}
		}
	}
	t.Logf("FIVE3 %d messages checked, the longest time from the row to saved is %v", checked, worst)
}

// 4. The first writer stays, also when it has no name.
func TestFiveFirstWriter(t *testing.T) {
	const text = "Use main."
	plays := map[string]func(t *testing.T, r *rig, first, second string){
		"repeated in the same turn": func(t *testing.T, r *rig, first, second string) {
			r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
				turn.Show()
				got := <-turn.Steers()
				time.Sleep(5 * time.Second)
				turn.ShowSteered(got)
				time.Sleep(5 * time.Second)
				return agentruntest.Outcome{}
			}
			r.turn("m-1", "Do it.").next()
			r.viewAs(first, "write").steer("m-81", text, legionacp.OutcomeInjected)
			r.viewAs(second, "write").steer("m-81", text, legionacp.OutcomeInjected)
			pass(time.Minute)
		},
		"the launcher dies, and the conversation does not have it": func(t *testing.T, r *rig, first, second string) {
			r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
				if turn.Text() == "Do it." {
					turn.Show()
					return turn.Hold()
				}
				return turn.Reply("Done.")
			}
			r.turn("m-1", "Do it.").next()
			r.viewAs(first, "write").steer("m-81", text, legionacp.OutcomeInjected)
			r.diesNow()
			pass(time.Minute)
			t.Logf("the second one gets %s", r.viewAs(second, "write").offer("m-81", text, time.Minute))
		},
		"the launcher dies, and the conversation has it": func(t *testing.T, r *rig, first, second string) {
			r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
				if turn.Text() == "Do it." {
					turn.Show()
					got := <-turn.Steers()
					time.Sleep(20 * time.Millisecond)
					turn.ShowSteered(got)
					return turn.Hold()
				}
				return turn.Reply("Done.")
			}
			r.turn("m-1", "Do it.").next()
			r.viewAs(first, "write").steer("m-81", text, legionacp.OutcomeInjected)
			pass(30 * time.Millisecond)
			r.diesNow()
			pass(time.Minute)
			t.Logf("the second one gets %s", r.viewAs(second, "write").offer("m-81", text, time.Minute))
		},
		"its turn fails once": func(t *testing.T, r *rig, first, second string) {
			r.agent.Refuse = refusesOnce()
			r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Reply("Done.") }
			r.viewAs(first, "write").prompt("m-81", text)
			pass(100 * time.Millisecond)
			t.Logf("the second one gets %s", r.viewAs(second, "write").offer("m-81", text, time.Minute))
			pass(time.Hour)
		},
		"dropped after a stop, then sent by the second": func(t *testing.T, r *rig, first, second string) {
			r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
				turn.Show()
				if turn.Text() == "Do it." {
					return turn.Hold()
				}
				turn.ShowSteered(<-turn.Steers())
				time.Sleep(5 * time.Second)
				return agentruntest.Outcome{}
			}
			r.turn("m-1", "Do it.").next()
			v := r.viewAs(first, "write")
			v.steer("m-81", text, legionacp.OutcomeInjected)
			v.stop(r.running())
			pass(time.Minute)
			v.wantStates("m-81", "dropped")
			r.turn("m-2", "Go on.").next()
			r.viewAs(second, "write").steer("m-81", text, legionacp.OutcomeInjected)
			pass(time.Minute)
		},
		"the program dies in its turn": func(t *testing.T, r *rig, first, second string) {
			r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Hold() }
			r.viewAs(first, "write").prompt("m-81", text)
			pass(time.Second)
			r.crash()
			r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Reply("Done.") }
			r.launch()
			pass(time.Minute)
			t.Logf("the second one gets %s", r.viewAs(second, "write").offer("m-81", text, time.Minute))
			pass(time.Minute)
		},
		"its turn ends well, and the row comes a second later": func(t *testing.T, r *rig, first, second string) {
			r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
				time.AfterFunc(time.Second, turn.Show)
				return agentruntest.Outcome{}
			}
			r.viewAs(first, "write").prompt("m-81", text)
			pass(100 * time.Millisecond)
			t.Logf("the second one gets %s", r.viewAs(second, "write").offer("m-81", text, time.Minute))
		},
	}
	for name, play := range plays {
		for program, silent := range programs {
			for _, people := range [][2]string{{"", ben}, {"agent:leg-9", ben}, {ana, ben}, {ana, ""}} {
				t.Run(fmt.Sprintf("%s, %s, first %q, then %q", name, program, people[0], people[1]), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						r, _, _ := scriptedFor(t, silent)
						r.launch()
						r.turn("m-0", "Begin.").next()
						pass(time.Minute)
						play(t, r, people[0], people[1])
						wantShown(t, r, text, 1)
						r.dies()
						lines := r.writersOf(text)
						if len(lines) != 1 || !strings.Contains(lines[0], fmt.Sprintf("%q: %s by %q", "m-81", text, people[0])) {
							t.Errorf("after a restart the lines are %q, want one of m-81 by %q", lines, people[0])
						}
					})
				})
			}
		}
	}
}

// 5. The look for a message without a row ends, nothing goes in twice, and a late row gets its writer.
func TestFiveLookEnds(t *testing.T) {
	for program, silent := range programs {
		for _, way := range []string{"prompt", "steered", "daemon"} {
			for _, row := range []time.Duration{-1, 0, 300 * time.Millisecond, 1200 * time.Millisecond, 5 * time.Second, 5 * time.Minute} {
				for _, away := range []time.Duration{0, 30 * time.Second} {
					t.Run(fmt.Sprintf("%s, %s, row %v after the end, unreadable for %v", program, way, row, away), func(t *testing.T) {
						synctest.Test(t, func(t *testing.T) {
							r, s, looks := scriptedFor(t, silent)
							r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
								if turn.Text() != "Use main." {
									turn.Show()
									if turn.Text() == "Do it." {
										<-turn.Steers()
									}
									return agentruntest.Outcome{}
								}
								if away > 0 {
									s.unread.Store(true)
									time.AfterFunc(away, func() { s.unread.Store(false) })
								}
								if row >= 0 {
									time.AfterFunc(row, turn.Show)
								}
								return agentruntest.Outcome{}
							}
							r.launch()
							r.turn("m-0", "Begin.").next()
							pass(time.Minute)
							v := r.viewAs(ana, "write")
							switch way {
							case "prompt":
								v.ended(v.prompt("m-81", "Use main."), `{"stopReason":"end_turn"}`)
							case "steered":
								r.turn("m-1", "Do it.").next()
								v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
							case "daemon":
								r.turn("m-81", "Use main.")
							}
							pass(time.Hour)
							before := looks.Load()
							pass(24 * time.Hour)
							after, held := looks.Load()-before, agentrun.Held(r.daemon.orders())
							states, n := v.statesOf("m-81"), r.having("Use main.")
							r.dies()
							lines := r.writersOf("Use main.")
							t.Logf("FIVE5 looks in the second to the 25th hour %d, held %d, states %q, prompts with it %d, lines after a restart %q", after, held, states, n, lines)
							if way == "daemon" {
								if row < 0 && len(states) > 0 {
									t.Errorf("an order of the daemon without a row has the states %q", states)
								}
								return
							}
							if after > 0 || held > 0 {
								t.Errorf("the launcher still looks: %d looks, %d messages", after, held)
							}
							if !slices.Equal(states, []string{"saved"}) || n != 1 {
								t.Errorf("states %q, and the program got it %d times", states, n)
							}
							for _, line := range lines {
								if !strings.Contains(line, ana) {
									t.Logf("FIVE5 no writer: %s", line)
									if row < 1400*time.Millisecond {
										t.Errorf("a row that came before the last look has no writer: %s", line)
									}
								}
							}
						})
					})
				}
			}
		}
	}
}

// 6. The good end proves the message. Then the launcher dies before it saw the row.
func TestFiveDeathSoonAfterAGoodEnd(t *testing.T) {
	n, without := 0, 0
	for program, silent := range programs {
		for _, long := range []time.Duration{0, 50 * time.Millisecond, 500 * time.Millisecond, 4 * time.Second} {
			for _, late := range []time.Duration{0, 20 * time.Millisecond, 150 * time.Millisecond, time.Second, 3 * time.Second} {
				t.Run(fmt.Sprintf("%s, a turn of %v, death %v after its end", program, long, late), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						r, _, _ := scriptedFor(t, silent)
						end := make(chan struct{})
						r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
							if turn.Text() != "Use main." {
								return turn.Reply("Done.")
							}
							time.Sleep(long)
							turn.Show()
							time.Sleep(10 * time.Millisecond)
							close(end)
							return agentruntest.Outcome{}
						}
						r.launch()
						v := r.viewAs(ana, "write")
						v.prompt("m-81", "Use main.")
						<-end
						pass(late)
						states := v.statesOf("m-81")
						r.diesNow()
						v = r.viewAs(ana, "write")
						lines := r.writersOf("Use main.")
						answer := v.offer("m-81", "Use main.", time.Minute)
						n++
						if len(lines) != 1 || !strings.Contains(lines[0], ana) {
							without++
							t.Logf("FIVE6 states before the death %q, lines after it %q", states, lines)
						}
						pass(24 * time.Hour)
						if got := r.having("Use main."); got != 1 || !slices.Contains(v.statesOf("m-81"), "saved") {
							t.Errorf("the program got it %d times, the repeat got %s, and the states are %q", got, answer, v.statesOf("m-81"))
						}
					})
				})
			}
		}
	}
	t.Logf("FIVE6 %d deaths, after %d of them the line of the message has no writer", n, without)
}

// 7. Three turns of its own that nobody survived, then refused with program_died, and stays so.
func TestFiveProgramDies(t *testing.T) {
	for program, silent := range programs {
		for _, who := range []string{"the program", "the launcher"} {
			for _, last := range []string{"without a row", "with a row in the third turn", "unreadable at the fourth try"} {
				t.Run(fmt.Sprintf("%s, %s dies, %s", program, who, last), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						r, s, _ := scriptedFor(t, silent)
						turns := 0
						r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
							if turn.Text() != "Use main." {
								return turn.Reply("Done.")
							}
							if turns++; turns == 3 && last == "with a row in the third turn" {
								turn.Show()
							}
							return turn.Hold()
						}
						r.launch()
						r.turn("m-0", "Begin.").next()
						pass(time.Minute)
						var got []string
						for try := range 3 {
							v := r.viewAs(ana, "write")
							asked := v.asks("m-81", "Use main.")
							pass(time.Minute)
							got = append(got, v.answer(asked))
							v.prompt("m-81", "Use main.")
							pass(3 * time.Second)
							if try == 2 && last == "with a row in the third turn" {
								v.wantStates("m-81", "saved")
							}
							if who == "the program" {
								r.crash()
								r.launch()
							} else {
								r.diesNow()
							}
							pass(time.Minute)
						}
						for round := range 2 {
							v, other := r.viewAs(ana, "write"), r.view("watch")
							if last == "unreadable at the fourth try" {
								s.unread.Store(true)
								asked := v.asks("m-81", "Use main.")
								pass(time.Minute)
								got = append(got, "unreadable: "+v.answer(asked))
								s.unread.Store(false)
							}
							a := v.asks("m-81", "Use main.")
							pass(time.Minute)
							b := v.prompt("m-81", "Use main.")
							pass(time.Minute)
							got = append(got, v.answer(a), v.answer(b), fmt.Sprintf("others heard %q", other.statesOf("m-81")))
							if last != "with a row in the third turn" && (!strings.Contains(v.answer(a), "program_died") || !strings.Contains(v.answer(b), "program_died") || !slices.Contains(other.statesOf("m-81"), "refused")) {
								t.Errorf("round %d: the answers are %s and %s, and others heard %q", round, v.answer(a), v.answer(b), other.statesOf("m-81"))
							}
							v.ended(v.prompt(fmt.Sprintf("m-9%d", round), "Another one."), `{"stopReason":"end_turn"}`)
							pass(time.Minute)
							v.wantStates(fmt.Sprintf("m-9%d", round), "saved")
							r.diesNow()
							pass(time.Minute)
						}
						t.Logf("FIVE7 %d turns; %q", turns, got)
						if turns != 3 {
							t.Errorf("the message got %d turns of its own, want 3", turns)
						}
					})
				})
			}
		}
	}
}

// 8. What a turn did not take goes in again only as a prompt, unless a person stopped that turn.
func TestFiveOnlyAsAPrompt(t *testing.T) {
	for program, silent := range programs {
		for _, end := range []string{"well", "death", "stopped", "failed"} {
			t.Run(program+", "+end, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					r, _, _ := scriptedFor(t, silent)
					next := make(chan struct{})
					r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
						if turn.Prompt == nil || turn.Text() == "Use main." || strings.Contains(turn.Text(), "interrupted") {
							return turn.Reply("Done.")
						}
						turn.Show()
						if turn.Text() == "Do it." {
							if end == "well" || end == "failed" {
								<-turn.Steers()
								if end == "failed" {
									return agentruntest.Overloaded()
								}
								return agentruntest.Outcome{}
							}
							return turn.Hold()
						}
						for {
							select {
							case text := <-turn.Steers():
								turn.ShowSteered(text)
							case <-next:
								return agentruntest.Outcome{}
							case <-turn.Done():
								return agentruntest.Outcome{Stop: acp.StopReasonCancelled}
							}
						}
					}
					if end == "failed" {
						r.settings.NewTries = 0
					}
					r.launch()
					r.turn("m-1", "Do it.").next()
					v := r.viewAs(ana, "write")
					v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
					if end == "stopped" {
						v.stop(r.running())
						pass(time.Minute)
					}
					r.diesNow()
					pass(time.Minute)
					r.turn("m-2", "Wait.").next()
					pass(time.Second)
					v = r.viewAs(ana, "write")
					asked := v.asks("m-81", "Use main.")
					pass(5 * time.Second)
					first := v.answer(asked)
					close(next)
					pass(time.Minute)
					second := ""
					if strings.Contains(first, "promptRequired") {
						second = v.offer("m-81", "Use main.", time.Minute)
					}
					pass(time.Minute)
					t.Logf("FIVE8 in the next turn %s; after it %s; states %q; rows %d; prompts %q", first, second, v.statesOf("m-81"), r.rows("Use main."), short(r.prompts()))
					if want := map[bool]string{true: `"injected"`, false: `"reason":"command"`}[end == "stopped"]; end != "death" && !strings.Contains(first, want) {
						t.Errorf("in the next turn the message gets %s, want %s", first, want)
					}
					if r.rows("Use main.") != 1 || !slices.Contains(v.statesOf("m-81"), "saved") {
						t.Errorf("the conversation has it %d times, states %q", r.rows("Use main."), v.statesOf("m-81"))
					}
				})
			})
		}
	}
}

// 9. A client that only watches.
func TestFiveWatchOnly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, _, _ := scriptedFor(t, false)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome { turn.Show(); return turn.Hold() }
		r.launch()
		r.turn("m-1", "Do it.").next()
		v := r.view("watch")
		for _, asked := range []string{v.asks("m-81", "Use main."), v.prompt("m-82", "Use main.")} {
			pass(time.Second)
			if got := v.answer(asked); !strings.Contains(got, "error -32005 ") || !strings.Contains(got, `"reason":"watch_only"`) {
				t.Errorf("a client that watches gets %s", got)
			}
		}
		running := r.running()
		v.stop(running)
		pass(time.Minute)
		if r.running() != running || running == "" {
			t.Errorf("the stop of a client that watches ended the turn")
		}
	})
}

// 10. Two people send the same words with a picture. The launcher dies before it looked.
func TestFivePicturesAndADeath(t *testing.T) {
	picture := func(data string) []acp.ContentBlock {
		return []acp.ContentBlock{acp.TextBlock("See this."), acp.ImageBlock(data, "image/png")}
	}
	for name, data := range map[string][2]string{"the same picture": {"AAAA", "AAAA"}, "two pictures": {"AAAA", "BBBB"}} {
		for program, silent := range programs {
			for _, order := range []string{"ana asks first", "ben asks first"} {
				t.Run(fmt.Sprintf("%s, %s, %s", name, program, order), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						r, _, _ := scriptedFor(t, silent)
						row := func(data string) {
							found, err := filepath.Glob(filepath.Join(r.agent.ConfigDir, "projects", "*", r.opened+".jsonl"))
							if err != nil || len(found) != 1 {
								t.Errorf("the conversation is in %q (%v)", found, err)
								return
							}
							line, _ := json.Marshal(map[string]any{
								"type": "user", "uuid": uuid.NewString(), "origin": map[string]any{"kind": "human"}, "sessionId": r.opened,
								"timestamp": time.Now().UTC().Format("2006-01-02T15:04:05.000Z"),
								"message": map[string]any{"role": "user", "content": []any{
									map[string]any{"type": "text", "text": "See this."},
									map[string]any{"type": "image", "source": map[string]any{"type": "base64", "data": data, "media_type": "image/png"}},
								}},
							})
							file, err := os.OpenFile(found[0], os.O_APPEND|os.O_WRONLY, 0o600)
							if err != nil {
								t.Error(err)
								return
							}
							_, _ = file.Write(append(line, '\n'))
							_ = file.Close()
						}
						r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
							if turn.Text() != "Do it." {
								return turn.Reply("Done.")
							}
							turn.Show()
							<-turn.Steers()
							<-turn.Steers()
							time.Sleep(30 * time.Millisecond)
							row(data[0])
							time.Sleep(time.Millisecond)
							row(data[1])
							return turn.Hold()
						}
						r.launch()
						send := func(v *viewer, id string, blocks []acp.ContentBlock) string {
							params := written(v, id, "", nil)
							params["prompt"] = blocks
							v.asked++
							v.send(map[string]any{"id": v.asked, "method": legionacp.MethodSteering, "params": params})
							return fmt.Sprint(v.asked)
						}
						r.turn("m-1", "Do it.").next()
						a, b := r.viewAs(ana, "write"), r.viewAs(ben, "write")
						send(a, "m-81", picture(data[0]))
						pass(5 * time.Millisecond)
						send(b, "m-82", picture(data[1]))
						pass(50 * time.Millisecond)
						r.diesNow()
						pass(time.Minute)
						a, b = r.viewAs(ana, "write"), r.viewAs(ben, "write")
						var asked [2]string
						if order == "ana asks first" {
							asked[0] = send(a, "m-81", picture(data[0]))
							pass(time.Second)
							asked[1] = send(b, "m-82", picture(data[1]))
						} else {
							asked[1] = send(b, "m-82", picture(data[1]))
							pass(time.Second)
							asked[0] = send(a, "m-81", picture(data[0]))
						}
						pass(time.Minute)
						r.diesNow()
						lines := r.writersOf("See this.")
						t.Logf("FIVE10 answers %s and %s, lines %q", a.answer(asked[0]), b.answer(asked[1]), lines)
						if len(lines) != 2 || strings.Contains(lines[0], ben) || strings.Contains(lines[1], ana) {
							t.Errorf("a row has the wrong writer: %q", lines)
						}
					})
				})
			}
		}
	}
}

// 11. The turn that a message went into fails, and the new try reads it. How long after its row is it saved?
func TestFiveReadInTheNewTry(t *testing.T) {
	worst := time.Duration(0)
	for program, silent := range programs {
		for _, into := range []time.Duration{0, 3 * time.Second, 12 * time.Second, 47 * time.Second} {
			t.Run(fmt.Sprintf("%s, read %v into the new try", program, into), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					r, _, _ := scriptedFor(t, silent)
					var row time.Time
					text, n := "", 0
					r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
						turn.Show()
						if n++; n == 1 {
							text = <-turn.Steers()
							return agentruntest.Overloaded()
						}
						if n == 2 {
							time.Sleep(into)
							turn.ShowSteered(text)
							row = time.Now()
							time.Sleep(time.Minute)
						}
						return agentruntest.Outcome{}
					}
					r.launch()
					v := r.viewAs(ana, "write")
					r.turn("m-1", "Do it.").next()
					v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
					for range 60 * 60 * 10 {
						if pass(100 * time.Millisecond); len(v.statesOf("m-81")) > 0 {
							break
						}
					}
					delay := time.Since(row)
					worst = max(worst, delay)
					t.Logf("FIVE11 states %q, %v after the row; prompts %q", v.statesOf("m-81"), delay, short(r.prompts()))
					if delay > 2100*time.Millisecond {
						t.Errorf("m-81 was saved %v after its row", delay)
					}
				})
			})
		}
	}
	t.Logf("FIVE11 the longest time is %v", worst)
}
