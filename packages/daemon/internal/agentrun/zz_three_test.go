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
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
)

func (r *rig) claims() string {
	data, _ := os.ReadFile(filepath.Join(r.dir, "writers.jsonl"))
	return string(data)
}

// The beginning of seed 5 of the random test, with real equal words: a prompt "Continue.", a steered "Continue." that
// nobody read, and a steered message of two parts whose last one says "Continue." too.
func TestThreeAPartOfAnotherMessage(t *testing.T) {
	for _, silent := range []bool{true, false} {
		for _, away := range []bool{true, false} {
			t.Run(fmt.Sprintf("silent %v, unreadable %v", silent, away), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					r, s := scripted(t)
					s.silent = silent
					r.agent.Steering, r.agent.Unshown = true, true
					r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
						time.Sleep(100 * time.Millisecond)
						turn.Show()
						if turn.Text() == "Continue." {
							time.Sleep(600 * time.Millisecond)
						} else {
							time.Sleep(5 * time.Second)
						}
						return agentruntest.Outcome{}
					}
					r.launch()
					r.turn("m-first", "Start.").next()
					pass(time.Minute)
					v, w := r.viewAs(ana, "write"), r.viewAs(ben, "write")
					v.prompt("m-0", "Continue.")
					time.Sleep(time.Millisecond)
					w.steer("m-1", "Continue.", legionacp.OutcomeInjected)
					time.Sleep(400 * time.Millisecond)
					params := written(v, "m-2", "", nil)
					params["prompt"] = []acp.ContentBlock{acp.TextBlock("Do you still want this?\n"), acp.TextBlock("Continue.")}
					var got legionacp.SteeringResult
					v.call(&got, legionacp.MethodSteering, params)
					if away {
						time.AfterFunc(4*time.Second, func() { s.unread.Store(true) })
						time.AfterFunc(8*time.Second, func() { s.unread.Store(false) })
					}
					for range 14 {
						pass(time.Second)
						t.Logf("%d prompts, rows %d, states %q", len(r.prompts()), r.rows("Continue."), v.said())
					}
					pass(time.Minute)
					t.Logf("%q\nstates %q\n%s", r.prompts(), v.said(), r.claims())
					if n := r.rows("Continue."); n != 3 || v.count("m-1 is saved") != 1 || v.count("m-2 is saved") != 1 {
						t.Errorf("three messages end in Continue., the conversation has %d of them, and all are saved", n)
					}
				})
			})
		}
	}
}

// Two messages go into the turn, the second one right before its end, and the model reads neither. The contract:
// they get their turns in the order in which they went in.
func TestThreeOrderOfUnreadMessages(t *testing.T) {
	wrong := 0
	for before := time.Duration(0); before <= 1600*time.Millisecond; before += 50 * time.Millisecond {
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
			pass(before)
			v.steer("m-82", "Second.", legionacp.OutcomeInjected)
			close(finish)
			pass(time.Minute)
			if got := strings.Join(r.prompts(), " "); got != "Do it. First. Second." {
				wrong++
				t.Logf("%v between them: the prompts are %q", before, got)
			}
		})
	}
	if wrong > 0 {
		t.Errorf("%d of 33 times the later message got its turn first", wrong)
	}
}

// How often does a death of the launcher, or of the program, give a row the wrong writer? Two people send the same
// word into one turn, the model reads both at its next request, and then each client sends its message again.
func TestThreeWriterAtEachMomentOfADeath(t *testing.T) {
	for _, how := range []string{"launcher", "program"} {
		for _, first := range []string{ana, ben} {
			outcomes := map[string]int{}
			for _, gap := range []time.Duration{0, 20 * time.Millisecond, 150 * time.Millisecond, time.Second} {
				for at := time.Duration(0); at <= 2500*time.Millisecond; at += 50 * time.Millisecond {
					synctest.Test(t, func(t *testing.T) {
						r := steered(t)
						r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
							turn.Show()
							if turn.Text() != "Do it." {
								return turn.Reply("Fine.")
							}
							one, two := <-turn.Steers(), <-turn.Steers()
							time.Sleep(300 * time.Millisecond)
							turn.ShowSteered(one)
							time.Sleep(time.Millisecond)
							turn.ShowSteered(two)
							return turn.Hold()
						}
						a, b := r.viewAs(ana, "write"), r.viewAs(ben, "write")
						r.turn("m-1", "Do it.").next()
						pass(time.Second)
						a.steer("m-81", "Yes.", legionacp.OutcomeInjected)
						time.Sleep(gap)
						b.steer("m-82", "Yes.", legionacp.OutcomeInjected)
						pass(at)
						if how == "launcher" {
							r.diesNow()
						} else {
							r.crash()
							r.launch()
						}
						pass(5 * time.Second)
						ids := map[string]string{ana: "m-81", ben: "m-82"}
						for _, who := range []string{first, map[string]string{ana: ben, ben: ana}[first]} {
							r.viewAs(who, "write").offer(ids[who], "Yes.", 20*time.Second)
						}
						pass(time.Minute)
						r.diesNow()
						var rows []string
						for _, line := range r.view("watch").messages() {
							if strings.Contains(line, "Yes.") {
								rows = append(rows, line)
							}
						}
						state := fmt.Sprintf("%d rows, right or absent", len(rows))
						if len(rows) == 0 || strings.Contains(rows[0], ben) && r.rows("Yes.") == 2 && at >= 301*time.Millisecond {
							state = fmt.Sprintf("%d rows, WRONG: %s", len(rows), ben)
							outcomes[fmt.Sprintf("wrong with the gap %v", gap)]++
						}
						outcomes[state]++
					})
				}
			}
			t.Logf("the %s dies, %s asks first: %v", how, first, outcomes)
			for state := range outcomes {
				if strings.Contains(state, "WRONG") {
					t.Fail()
				}
			}
		}
	}
}
