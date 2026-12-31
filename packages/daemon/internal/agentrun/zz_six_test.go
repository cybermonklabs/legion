package agentrun_test

import (
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
)

// held6 is a run in which m-81 "Use main." lost its turn while nobody can read the conversation.
type held6 struct {
	*rig
	s    *script
	v    *viewer
	next chan struct{}
	turn chan string // how each turn "Next." ends: well, failed
}

func lose(t *testing.T, silent bool, kind string) (*held6, func() int64) {
	t.Helper()
	r, s, looks := scriptedFor(t, silent)
	r.settings.NewTries = 0
	h := &held6{rig: r, s: s, next: make(chan struct{}, 100), turn: make(chan string, 100)}
	first := kind != "steered and stopped" // else the first prompt with these words is the repeat
	r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
		switch text := turn.Text(); {
		case text == "Do it.":
			turn.Show()
			return turn.Hold()
		case text == "Fail.":
			turn.Show()
			select {
			case <-h.next:
				overflow := agentruntest.Overloaded()
				overflow.Status, overflow.Terminal = 400, "prompt_too_long"
				return overflow
			case <-turn.Done():
				return agentruntest.Outcome{Stop: acp.StopReasonCancelled}
			}
		case text == "Use main." && first:
			first = false
			if kind == "own turn failed" {
				time.Sleep(200 * time.Millisecond)
				return agentruntest.Overloaded()
			}
			return turn.Hold()
		case text == "Next.":
			turn.Show()
			for {
				select {
				case steered := <-turn.Steers():
					time.Sleep(50 * time.Millisecond)
					turn.ShowSteered(steered)
				case <-h.next:
					if <-h.turn == "failed" {
						return agentruntest.Overloaded()
					}
					return agentruntest.Outcome{}
				case <-turn.Done():
					return agentruntest.Outcome{Stop: acp.StopReasonCancelled}
				}
			}
		}
		return turn.Reply("Done.")
	}
	r.launch()
	r.turn("m-0", "Begin.").next()
	pass(time.Minute)
	h.v = r.viewAs(ana, "write")
	if kind == "steered and stopped" {
		r.turn("m-1", "Do it.").next()
		h.v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
	} else {
		h.v.prompt("m-81", "Use main.")
	}
	pass(100 * time.Millisecond)
	s.unread.Store(true)
	if kind != "own turn failed" {
		h.v.stop(r.running())
	}
	pass(time.Minute)
	if states := h.v.statesOf("m-81"); len(states) > 0 {
		t.Errorf("m-81 has the states %q while nobody can read", states)
	}
	return h, looks.Load
}

func (h *held6) ends(how string) {
	h.turn <- how
	h.next <- struct{}{}
	pass(time.Minute)
}

// follow is a client that keeps the contract, until the message is saved.
func (h *held6) follow(t *testing.T, v *viewer, id, text string) {
	t.Helper()
	for i := range 6 {
		states := v.statesOf(id)
		if len(states) > 0 && states[len(states)-1] == "saved" {
			return
		}
		h.rig.turn(fmt.Sprintf("x-%s-%d", id, i), "Go on.")
		pass(time.Minute)
		t.Logf("SIX the client sends %s again: %s", id, v.offer(id, text, time.Minute))
	}
}

// settled is follow, and after a stop also a restart of the launcher, which the limit "a stop while the launcher
// cannot read" allows. After it the conversation must have the message exactly once.
func (h *held6) settled(t *testing.T, v *viewer, kind string) {
	t.Helper()
	saved := func() bool { return slices.Contains(v.statesOf("m-81"), "saved") }
	h.follow(t, v, "m-81", "Use main.")
	if !saved() && kind != "own turn failed" {
		t.Logf("SIX LIMIT: %s, only a restart helps", kind)
		h.diesNow()
		pass(time.Minute)
		v = h.viewAs(ana, "write")
		h.follow(t, v, "m-81", "Use main.")
	}
	if rows := h.rows("Use main."); rows != 1 || !saved() {
		t.Errorf("the conversation has the message %d times, states %q", rows, v.statesOf("m-81"))
	}
}

var kinds6 = []string{"own prompt stopped", "steered and stopped", "own turn failed"}

// A. A repeat while nobody can read: when does it get which answer, and is anything lost?
func TestSixRepeatWhileNobodyCanRead(t *testing.T) {
	for program, silent := range programs {
		for _, kind := range kinds6 {
			for _, method := range []string{"steer", "prompt"} {
				for _, when := range []string{"idle", "in the next turn", "after a next turn that ended well"} {
					t.Run(fmt.Sprintf("%s, %s, %s, %s", program, kind, method, when), func(t *testing.T) {
						synctest.Test(t, func(t *testing.T) {
							h, _ := lose(t, silent, kind)
							if when != "idle" {
								h.rig.turn("m-5", "Next.")
								pass(time.Minute)
							}
							if when == "after a next turn that ended well" {
								h.ends("well")
							}
							var asked string
							if method == "steer" {
								asked = h.v.asks("m-81", "Use main.")
							} else {
								asked = h.v.prompt("m-81", "Use main.")
							}
							pass(time.Minute)
							early := h.v.answer(asked)
							other := h.v.asks("m-90", "Another one.")
							pass(time.Second)
							if h.v.answer(other) == "" {
								t.Errorf("another message on the same connection gets no answer while the repeat waits")
							}
							before := len(h.prompts())
							h.s.unread.Store(false)
							waited := time.Duration(0)
							for ; waited < time.Minute && (h.v.answer(asked) == "" || len(h.v.statesOf("m-81")) == 0); waited += 100 * time.Millisecond {
								pass(100 * time.Millisecond)
							}
							t.Logf("SIXA while nobody can read: %q; %v after that: %q, states %q; prompts since then %q", early, waited, h.v.answer(asked), h.v.statesOf("m-81"), short(h.prompts()[before:]))
							if h.v.answer(asked) == "" {
								t.Errorf("the repeat has no answer a minute after the conversation can be read")
							}
							if kind != "own turn failed" && when == "idle" && len(h.prompts()) > before {
								t.Errorf("a turn started over a person's stop: %q", h.prompts()[before:])
							}
							if when == "in the next turn" {
								h.ends("well")
							}
							h.settled(t, h.v, kind)
							pass(time.Hour)
							if n := agentrun.Held(h.daemon.orders()); n != 0 {
								t.Errorf("the runner still holds %d messages", n)
							}
						})
					})
				}
			}
		}
	}
}

// B. Envoy's program has one connection for all messages. Many of its repeats wait.
func TestSixManyRepeatsOnOneConnection(t *testing.T) {
	for _, c := range []struct {
		count int
		how   string
	}{{10, "failed"}, {63, "failed"}, {70, "failed"}, {70, "stopped"}} {
		count := c.count
		t.Run(fmt.Sprintf("%d, %s", count, c.how), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h, _ := lose(t, true, "steered and stopped")
				h.s.unread.Store(false)
				pass(time.Minute)
				envoy := h.viewAs("", "write")
				h.rig.turn("m-6", "Fail.")
				pass(time.Second)
				for i := range count {
					envoy.steer(fmt.Sprintf("e-%d", i), fmt.Sprintf("Number %d.", i), legionacp.OutcomeInjected)
				}
				h.s.unread.Store(true)
				if c.how == "stopped" {
					h.v.stop(h.running())
				} else {
					h.next <- struct{}{}
				}
				pass(time.Minute)
				h.rig.turn("m-7", "Next.")
				pass(time.Second)
				for i := range count {
					envoy.asked++
					quietly(envoy, map[string]any{"jsonrpc": "2.0", "id": envoy.asked, "method": legionacp.MethodSteering, "params": written(envoy, fmt.Sprintf("e-%d", i), fmt.Sprintf("Number %d.", i), nil)})
				}
				envoy.asked++
				fresh := fmt.Sprint(envoy.asked)
				go quietly(envoy, map[string]any{"jsonrpc": "2.0", "id": envoy.asked, "method": legionacp.MethodSteering, "params": written(envoy, "e-new", "A new one.", nil)})
				pass(time.Minute)
				waiting := 0
				for i := range count {
					if envoy.answer(fmt.Sprint(envoy.asked-1-i)) == "" {
						waiting++
					}
				}
				t.Logf("SIXB %d repeats have no answer", waiting)
				early := envoy.answer(fresh)
				other := h.v.asks("m-90", "Of another client.")
				pass(time.Second)
				t.Logf("SIXB %d repeats after a turn that "+c.how+"; a new message on their connection gets %q within a minute; one of another client gets %q", count, early, h.v.answer(other))
				if h.v.answer(other) == "" {
					t.Errorf("another client gets no answer")
				}
				h.s.unread.Store(false)
				pass(time.Minute)
				if envoy.answer(fresh) == "" {
					t.Errorf("the new message has no answer a minute after the conversation can be read")
				}
				h.ends("well")
				h.rig.turn("m-8", "Next.")
				pass(time.Second)
				for i := range count {
					if again := h.v.offer(fmt.Sprintf("e-%d", i), fmt.Sprintf("Number %d.", i), time.Second); i == 0 {
						t.Logf("SIXB sent once more: %s", again)
					}
				}
				h.ends("well")
				for i := range count {
					if h.rows(fmt.Sprintf("Number %d.", i)) != 1 {
						t.Errorf("e-%d is in the conversation %d times, states %q", i, h.rows(fmt.Sprintf("Number %d.", i)), envoy.statesOf(fmt.Sprintf("e-%d", i)))
					}
				}
			})
		})
	}
}

// C. The launcher goes on looking for a message whose turn failed. After a stop no turn may start for it by itself, and the look must end.
func TestSixAStopStaysAStop(t *testing.T) {
	for program, silent := range programs {
		for _, kind := range kinds6 {
			for _, away := range []time.Duration{time.Second, 30 * time.Second, time.Hour} {
				for _, between := range []string{"nothing", "well", "failed", "stopped", "stopped, then well"} {
					t.Run(fmt.Sprintf("%s, %s, unreadable for a minute and %v, in between %s", program, kind, away, between), func(t *testing.T) {
						synctest.Test(t, func(t *testing.T) {
							h, looks := lose(t, silent, kind)
							if between != "nothing" {
								h.rig.turn("m-5", "Next.")
								pass(time.Second)
								switch between {
								case "stopped", "stopped, then well":
									h.v.stop(h.running())
									pass(time.Minute)
								default:
									h.ends(between)
								}
								if between == "stopped, then well" {
									h.rig.turn("m-6", "Next.")
									pass(time.Second)
									h.ends("well")
								}
							}
							pass(away)
							before := h.having("Use main.")
							h.s.unread.Store(false)
							pass(time.Hour)
							soon := looks()
							pass(24 * time.Hour)
							later, n := looks()-soon, agentrun.Held(h.daemon.orders())
							states, again := h.v.statesOf("m-81"), h.having("Use main.")-before
							t.Logf("SIXC states %q, turns for it %d, rows %d, looks in the second to the 25th hour %d, held %d", states, again, h.rows("Use main."), later, n)
							if kind != "own turn failed" && again > 0 {
								t.Errorf("a turn started for a message that a person stopped")
							}
							if later > 0 || n > 0 && kind == "own turn failed" {
								t.Errorf("the look goes on: %d looks, %d messages", later, n)
							}
							if len(states) == 0 && kind == "own turn failed" {
								t.Errorf("LOST: no state")
							}
							if again > 1 {
								t.Errorf("it got %d turns", again)
							}
							h.settled(t, h.v, kind)
						})
					})
				}
			}
		}
	}
}

// D. The session ends, the client leaves, or the launcher dies, while a repeat waits.
func TestSixTheEndWhileARepeatWaits(t *testing.T) {
	for program, silent := range programs {
		for _, kind := range kinds6 {
			for _, how := range []string{"the session ends", "the client leaves", "the launcher dies"} {
				t.Run(fmt.Sprintf("%s, %s, %s", program, kind, how), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						h, _ := lose(t, silent, kind)
						asked := h.v.asks("m-81", "Use main.")
						pass(time.Minute)
						waits := h.v.answer(asked)
						from := time.Now()
						switch how {
						case "the session ends":
							if err := h.end(); err != nil {
								t.Errorf("the end: %v", err)
							}
							t.Logf("SIXD waits %q; the end took %v, the answer is %q", waits, time.Since(from), h.v.answer(asked))
							if time.Since(from) > 15*time.Second || h.v.answer(asked) == "" {
								t.Errorf("the end took %v, the answer is %q", time.Since(from), h.v.answer(asked))
							}
							return
						case "the client leaves":
							_ = h.v.conn.Close()
							pass(time.Minute)
						case "the launcher dies":
							_ = h.v.conn.Close()
							h.diesNow()
							pass(time.Minute)
						}
						v := h.viewAs(ana, "write")
						asked = v.asks("m-81", "Use main.")
						pass(time.Minute)
						early := v.answer(asked)
						h.s.unread.Store(false)
						pass(time.Minute)
						t.Logf("SIXD waits %q; on a new connection %q while nobody can read, then %q, states %q", waits, early, v.answer(asked), v.statesOf("m-81"))
						h.settled(t, v, kind)
					})
				})
			}
		}
	}
}

// E. A stopped message is still looked for, and another person sends the same words, which the model reads.
func TestSixEqualWordsAfterAStop(t *testing.T) {
	for program, silent := range programs {
		for _, kind := range kinds6 {
			for _, order := range []string{"ben in the next turn", "ben in a turn of his own"} {
				t.Run(fmt.Sprintf("%s, %s, %s", program, kind, order), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						h, _ := lose(t, silent, kind)
						b := h.viewAs(ben, "write")
						if order == "ben in the next turn" {
							h.rig.turn("m-5", "Next.")
							pass(time.Second)
							t.Logf("SIXE ben gets %s", b.offer("m-82", "Use main.", time.Second))
							h.ends("well")
						} else {
							t.Logf("SIXE ben gets %s", b.offer("m-82", "Use main.", time.Minute))
						}
						h.s.unread.Store(false)
						pass(time.Hour)
						t.Logf("SIXE ana's states %q, ben's %q, rows %d", h.v.statesOf("m-81"), b.statesOf("m-82"), h.rows("Use main."))
						h.follow(t, h.v, "m-81", "Use main.")
						h.follow(t, b, "m-82", "Use main.")
						if rows := h.rows("Use main."); rows != 2 && kind != "own turn failed" {
							t.Logf("SIXE LIMIT: equal words and a stop, %d rows", rows)
						} else if rows != 2 {
							t.Errorf("two people sent the words, and the conversation has them %d times; ana's states %q, ben's %q", h.rows("Use main."), h.v.statesOf("m-81"), b.statesOf("m-82"))
						}
						h.dies()
						t.Logf("SIXE lines %q", h.writersOf("Use main."))
					})
				})
			}
		}
	}
}
