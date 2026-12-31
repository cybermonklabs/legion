package agentrun_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
)

func (r *rig) rows(text string) int {
	data, _ := os.ReadFile(filepath.Join(r.agent.ConfigDir, "projects", "-scripted", r.opened+".jsonl"))
	return strings.Count(string(data), text)
}

// The program keeps an unread message, and the next turn reads it at its very end. The row comes one second
// after that end, as in the author's TestAMessageThatAppearsSoonAfterItsTurnGetsNoTurn.
func TestMoreARowSoonAfterASecondTurn(t *testing.T) {
	for _, long := range []time.Duration{time.Second, 2 * time.Second, 2500 * time.Millisecond, 2800 * time.Millisecond, 20 * time.Second} {
		t.Run(long.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := steered(t)
				kept := ""
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					switch turn.Text() {
					case "Do it.":
						kept = <-turn.Steers()
					case "Go on.":
						time.Sleep(long)
						time.AfterFunc(time.Second, func() { turn.ShowSteered(kept) })
					}
					return agentruntest.Outcome{}
				}
				v := r.viewAs(ana, "write")
				r.turn("m-1", "Do it.").next()
				pass(time.Second)
				v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
				pass(100 * time.Millisecond)
				v.prompt("m-82", "Go on.")
				pass(time.Hour)
				if n := r.rows("Use main."); n != 1 {
					t.Errorf("the conversation holds the message %d times; prompts %q; saw\n%s", n, r.prompts(), strings.Join(v.said(), "\n"))
				}
			})
		})
	}
}

func TestMoreRepeatAfterEightDays(t *testing.T) {
	for name, dies := range map[string]bool{"the same run": false, "after a restart": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := steered(t)
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Reply("Done.") }
				v := r.viewAs(ana, "write")
				v.ended(v.prompt("m-81", "Do it."), `{"stopReason":"end_turn"}`)
				pass(8 * 24 * time.Hour)
				v.prompt("m-82", "Go on.")
				pass(time.Minute)
				if dies {
					r.dies()
					v = r.viewAs(ana, "write")
				}
				asked := v.asks("m-81", "Do it.")
				pass(7 * 24 * time.Hour)
				v.mu.Lock()
				answer, refusal := string(v.answers[asked]), v.refused[asked]
				v.mu.Unlock()
				if answer == "" && refusal == nil {
					t.Errorf("a repeat has no answer after a week")
				}
				if strings.Contains(answer, "noRunningTurn") {
					v.prompt("m-81", "Do it.")
					pass(time.Minute)
				}
				if n := r.rows("Do it."); n != 1 {
					t.Errorf("the answer was %s, and the conversation holds the message %d times", answer, n)
				}
			})
		})
	}
}

// Another client repeats the ID of a message that went in and was not proven when the launcher died.
func TestMoreWriterOfARepeatByAnother(t *testing.T) {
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
		a := r.viewAs(ana, "write")
		r.turn("m-1", "Do it.").next()
		pass(time.Second)
		a.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		pass(20 * time.Millisecond)
		r.dies()
		pass(time.Minute)
		b := r.viewAs(ben, "write")
		b.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		pass(time.Minute)
		r.dies()
		t.Logf("ana wrote it, ben repeated its ID: %s", strings.Join(r.view("watch").messages(), "\n"))
	})
}

func TestMoreTheEndWithinItsBound(t *testing.T) {
	for name, tc := range map[string]struct{ away, deaf bool }{
		"nothing wrong": {}, "the disk is away": {away: true}, "a client reads nothing": {deaf: true}, "both": {true, true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := steered(t)
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					turn.Say("Working.")
					<-turn.Done()
					time.Sleep(3 * time.Second)
					return agentruntest.Outcome{Stop: acp.StopReasonCancelled}
				}
				v := r.viewAs(ana, "write")
				asked := v.prompt("m-81", "Do it.")
				pass(time.Second)
				v.steer("m-82", "And this.", legionacp.OutcomeInjected)
				if tc.deaf {
					conn := r.clients.dial()
					_, _ = conn.Write([]byte(`{"jsonrpc":"2.0","id":1,"method":"session/attach","params":{"_meta":{"dev.theorem.legion/access":"write"}}}` + "\n"))
					_, _ = conn.Write([]byte(`{"jsonrpc":"2.0","id":2,"method":"session/history","params":{}}` + "\n"))
				}
				if tc.away {
					defer r.journalAway()()
				}
				waiting := v.asks("m-83", "And that.")
				began := time.Now()
				err := r.end()
				synctest.Wait()
				v.mu.Lock()
				defer v.mu.Unlock()
				t.Logf("the end took %v (%v); m-81 got %s %v; m-83 got %s %v; the last line %q; closed %v", time.Since(began), err,
					v.answers[asked], v.refused[asked], v.answers[waiting], v.refused[waiting], v.lines[len(v.lines)-1], v.closed)
				if took := time.Since(began); took > 15*time.Second {
					t.Errorf("the end took %v", took)
				}
			})
		})
	}
}

// What the launcher keeps in memory of messages that are saved.
func TestMoreMemory(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Reply("Done.") }
		v := r.viewAs(ana, "write")
		for i := range 20 {
			params := written(v, fmt.Sprintf("m-%d", i), "", nil)
			params["prompt"] = []acp.ContentBlock{acp.TextBlock(fmt.Sprintf("%d%s", i, strings.Repeat("x", 1<<16)))}
			v.asked++
			v.send(map[string]any{"id": v.asked, "method": acp.AgentMethodSessionPrompt, "params": params})
			pass(time.Minute)
		}
		pass(24 * time.Hour)
		saved := 0
		for i := range 20 {
			saved += v.count(fmt.Sprintf("m-%d is saved", i))
		}
		n, size := agentrun.HeldMessages(r.daemon.orders())
		t.Logf("%d messages of 64 KiB are saved for a day; the runner still holds %d messages with %d KiB of text", saved, n, size>>10)
	})
}

// A message is dropped, goes into the next turn, and that turn is stopped too, before the model reads it.
func TestMoreDroppedTwice(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			return turn.Hold()
		}
		v := r.viewAs(ana, "write")
		for i := range 3 {
			turn := r.turn(fmt.Sprintf("m-%d", i), fmt.Sprintf("Do %d.", i)).next().(launcherwire.TurnStarted).Turn
			pass(time.Second)
			v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
			v.stop(turn)
			pass(time.Minute)
			v.steer("m-81", "Use main.", held)
		}
		if n := v.count("m-81: Use main., by " + ana); n != 3 {
			t.Errorf("the line came %d times", n)
		}
		wantPrompts(t, r, "Do 0.", "Do 1.", "Do 2.")
	})
}

// A stop names the turn, and a message comes at each moment around it. It is saved, or dropped, or its client
// is told to start a turn, and it is never twice in the conversation.
func TestMoreMessageAroundAStop(t *testing.T) {
	outcomes := map[string]int{}
	for at := -5 * time.Millisecond; at <= 5*time.Millisecond; at += time.Millisecond {
		for _, reads := range []bool{true, false} {
			synctest.Test(t, func(t *testing.T) {
				r := steered(t)
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					for {
						select {
						case text := <-turn.Steers():
							if reads {
								time.Sleep(2 * time.Millisecond)
								turn.ShowSteered(text)
							}
						case <-turn.Done():
							time.Sleep(3 * time.Millisecond)
							return agentruntest.Outcome{Stop: acp.StopReasonCancelled}
						}
					}
				}
				v, other := r.viewAs(ana, "write"), r.viewAs(ben, "write")
				turn := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn
				pass(time.Second)
				go func() {
					time.Sleep(10*time.Millisecond + at)
					quietly(other, map[string]any{"jsonrpc": "2.0", "method": acp.AgentMethodSessionCancel, "params": map[string]any{
						"sessionId": r.opened, "_meta": map[string]any{legionacp.KeyTurn: turn}}})
				}()
				time.Sleep(10 * time.Millisecond)
				v.asked++
				quietly(v, map[string]any{"jsonrpc": "2.0", "id": v.asked, "method": legionacp.MethodSteering, "params": written(v, "m-81", "Use main.", nil)})
				pass(time.Minute)
				v.mu.Lock()
				answer := string(v.answers[fmt.Sprint(v.asked)])
				v.mu.Unlock()
				state := fmt.Sprintf("%s saved %d dropped %d rows %d", answer, v.count("m-81 is saved"), v.count("m-81 is dropped"), r.rows("Use main."))
				outcomes[state]++
				if v.count("m-81 is saved") != r.rows("Use main.") {
					t.Errorf("at %v: %s", at, state)
				}
				wantPrompts(t, r, "Do it.")
			})
		}
	}
	t.Logf("%v", outcomes)
}

// Two clients send one ID at the same moment, in each pair of forms, with and without a turn, and one of
// them, the launcher or the program dies right after.
func TestMoreTwoClientsOneID(t *testing.T) {
	outcomes := map[string]int{}
	for _, busy := range []bool{true, false} {
		for _, methods := range [][2]string{{legionacp.MethodSteering, legionacp.MethodSteering}, {acp.AgentMethodSessionPrompt, acp.AgentMethodSessionPrompt}, {legionacp.MethodSteering, acp.AgentMethodSessionPrompt}} {
			for _, dies := range []string{"nobody", "client", "launcher", "program"} {
				for _, after := range []time.Duration{0, time.Millisecond, 50 * time.Millisecond, 300 * time.Millisecond} {
					name := fmt.Sprintf("busy %v %s %s %s dies after %v", busy, filepath.Base(methods[0]), filepath.Base(methods[1]), dies, after)
					t.Run(name, func(t *testing.T) {
						synctest.Test(t, func(t *testing.T) {
							r := steered(t)
							r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
								turn.Show()
								end := time.After(5 * time.Second)
								for {
									select {
									case text := <-turn.Steers():
										time.Sleep(100 * time.Millisecond)
										turn.ShowSteered(text)
									case <-turn.Done():
										return agentruntest.Outcome{Stop: acp.StopReasonCancelled}
									case <-end:
										return agentruntest.Outcome{}
									}
								}
							}
							r.turn("m-0", "Start.").next()
							pass(time.Minute)
							if busy {
								r.turn("m-1", "Do it.").next()
								pass(time.Second)
							}
							a, b := r.viewAs(ana, "write"), r.viewAs(ana, "write")
							for i, v := range []*viewer{a, b} {
								v.asked++
								go quietly(v, map[string]any{"jsonrpc": "2.0", "id": v.asked, "method": methods[i], "params": written(v, "m-81", "Use main.", nil)})
							}
							time.Sleep(after)
							switch dies {
							case "client":
								_ = a.conn.Close()
							case "launcher":
								r.diesNow()
							case "program":
								r.crash()
								r.launch()
							}
							pass(time.Minute)
							v := r.viewAs(ana, "write")
							for range 6 { // A client that has no state asks again.
								if r.rows("Use main.") > 0 {
									break
								}
								v.asked++
								v.send(map[string]any{"id": v.asked, "method": legionacp.MethodSteering, "params": written(v, "m-81", "Use main.", nil)})
								pass(20 * time.Second)
								v.mu.Lock()
								answer := string(v.answers[fmt.Sprint(v.asked)])
								v.mu.Unlock()
								if strings.Contains(answer, "noRunningTurn") {
									v.prompt("m-81", "Use main.")
									pass(20 * time.Second)
								}
							}
							pass(time.Hour)
							n := r.rows("Use main.")
							outcomes[fmt.Sprintf("%s: %d", dies, n)]++
							if n != 1 {
								t.Errorf("the conversation holds the message %d times; prompts %q", n, r.prompts())
							}
						})
					})
				}
			}
		}
	}
	t.Logf("%v", outcomes)
}

// A person stops a prompt right after the program named it and before its row is there. The conversation can
// be read all the time.
func TestMoreStoppedPromptWithoutARow(t *testing.T) {
	for name, silent := range map[string]bool{"a program that names its prompts, as Claude Code": false, "one that does not, as Codex": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r, s := scripted(t)
				s.silent = silent
				r.agent.Steering, r.agent.Unshown = true, true
				r.launch()
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					if turn.Text() == "Do it." {
						<-turn.Done()
						return agentruntest.Outcome{Stop: acp.StopReasonCancelled}
					}
					turn.Show()
					return agentruntest.Outcome{}
				}
				r.turn("m-0", "Start.").next()
				pass(time.Minute)
				v := r.viewAs(ana, "write")
				first := v.prompt("m-81", "Do it.")
				pass(50 * time.Millisecond)
				v.stop(r.running())
				pass(time.Minute)
				ask := func(when string) {
					v.asked++
					v.send(map[string]any{"id": v.asked, "method": legionacp.MethodSteering, "params": written(v, "m-81", "Do it.", nil)})
					pass(time.Minute)
					v.mu.Lock()
					defer v.mu.Unlock()
					id := fmt.Sprint(v.asked)
					t.Logf("%s: the repeat gets %s %v", when, v.answers[id], v.refused[id])
				}
				v.mu.Lock()
				t.Logf("the prompt got %s; states %q", v.answers[fmt.Sprint(first)], v.states)
				v.mu.Unlock()
				ask("while the stop holds")
				r.turn("m-1", "Go on.").next()
				pass(time.Hour)
				ask("after a turn that ended well")
				pass(48 * time.Hour)
				ask("two days later")
				states := v.said()
				t.Logf("states %q", states)
				if v.count("m-81 is saved")+v.count("m-81 is dropped") == 0 {
					t.Errorf("m-81 has no state after two days")
				}
				r.dies()
				v = r.viewAs(ana, "write")
				ask("after a restart of the launcher")
			})
		})
	}
}

// Probes for the faults that the author's tests do not find.
func TestProbeWriterOfAnUnreadMessage(t *testing.T) {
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
		pass(time.Hour)
		wantPrompts(t, r, "Do it.", "Use main.")
		r.dies()
		if got := strings.Join(r.view("watch").messages(), "\n"); !strings.Contains(got, `"m-81": Use main. by "`+ana) {
			t.Errorf("after a restart: %s", got)
		}
	})
}

func TestProbeUnreadableConversation(t *testing.T) {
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
		v := r.viewAs(ana, "write")
		r.turn("m-1", "Do it.").next()
		pass(time.Second)
		s.unread.Store(true)
		v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		pass(time.Minute)
		s.unread.Store(false)
		pass(time.Hour)
		if n := r.rows("Use main."); n != 1 || v.count("m-81 is saved") != 1 {
			t.Errorf("rows %d, prompts %q, states %q", n, r.prompts(), v.said())
		}
	})
}

// The program keeps an unread message over a turn that begins after the looks, and reads it at the very end of
// that turn. Its row comes one second later.
func TestProbeLooksAfterALaterTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		kept := ""
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			switch turn.Text() {
			case "Do it.":
				kept = <-turn.Steers()
			case "Go on.":
				time.Sleep(20 * time.Second)
				time.AfterFunc(time.Second, func() { turn.ShowSteered(kept) })
			}
			return agentruntest.Outcome{}
		}
		v := r.viewAs(ana, "write")
		r.turn("m-1", "Do it.").next()
		pass(time.Second)
		v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		pass(100 * time.Millisecond)
		v.prompt("m-82", "Go on.")
		pass(time.Hour)
		if n := r.rows("Use main."); n != 1 {
			t.Errorf("rows %d, prompts %q", n, r.prompts())
		}
	})
}

// The number of requests that the program gets for one message around the start and the end of a turn.
func TestProbeSteerAroundATurn(t *testing.T) {
	most := 0
	for at := time.Duration(0); at < 20*time.Millisecond; at += time.Millisecond {
		synctest.Test(t, func(t *testing.T) {
			r := steered(t)
			r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
				turn.Show()
				time.Sleep(10 * time.Millisecond)
				return agentruntest.Outcome{}
			}
			v := r.viewAs(ana, "write")
			r.turn("m-1", "Do it.")
			time.Sleep(at)
			v.asked++
			quietly(v, map[string]any{"jsonrpc": "2.0", "id": v.asked, "method": legionacp.MethodSteering, "params": written(v, "m-81", "Use main.", nil)})
			pass(time.Hour)
			n := 0
			for _, request := range r.agent.Requests() {
				if request.Method == legionacp.MethodSteering {
					n++
				}
			}
			most = max(most, n)
			v.mu.Lock()
			if v.answers[fmt.Sprint(v.asked)] == nil {
				t.Errorf("at %v no answer", at)
			}
			v.mu.Unlock()
		})
	}
	t.Logf("at most %d requests for one message", most)
	if most > 1 {
		t.Errorf("the program got %d requests for one message", most)
	}
}

// The journal cannot save. A message must not reach the program then, because a repeat would go in again.
func TestProbeSteerWithoutTheJournal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			for {
				select {
				case text := <-turn.Steers():
					turn.ShowSteered(text)
				case <-turn.Done():
					return agentruntest.Outcome{Stop: acp.StopReasonCancelled}
				}
			}
		}
		v := r.viewAs(ana, "write")
		r.turn("m-1", "Do it.").next()
		pass(time.Second)
		back := r.journalAway()
		asked := v.asks("m-81", "Use main.")
		pass(time.Minute)
		if n := r.rows("Use main."); n != 0 {
			t.Errorf("the program has the message, and the journal does not")
		}
		v.mu.Lock()
		t.Logf("the answer without a journal: %s %v", v.answers[asked], v.refused[asked])
		v.mu.Unlock()
		back()
		v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		pass(time.Minute)
		if n := r.rows("Use main."); n != 1 {
			t.Errorf("rows %d", n)
		}
	})
}

// A message went in and was not proven when the launcher died. Its own client asks again, and the launcher
// finds it in the conversation.
func TestProbeWriterOfARepeat(t *testing.T) {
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
		a := r.viewAs(ana, "write")
		r.turn("m-1", "Do it.").next()
		pass(time.Second)
		a.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		pass(20 * time.Millisecond)
		r.dies()
		pass(time.Minute)
		a = r.viewAs(ana, "write")
		a.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		pass(time.Minute)
		if n := r.rows("Use main."); n != 1 {
			t.Errorf("rows %d", n)
		}
		r.dies()
		if got := strings.Join(r.view("watch").messages(), "\n"); !strings.Contains(got, `"m-81": Use main. by "`+ana) {
			t.Errorf("after a restart: %s", got)
		}
	})
}
