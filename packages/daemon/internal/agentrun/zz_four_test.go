package agentrun_test

import (
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
)

// Two messages that the model did not read. How much earlier the first one went in, and how long before the end of
// the turn the second one came.
func TestFourOrderOfUnreadMessages(t *testing.T) {
	for _, gap := range []time.Duration{100 * time.Millisecond, time.Second, 5 * time.Second, time.Minute} {
		line, wrong := "", 0
		for _, before := range []time.Duration{0, 50 * time.Millisecond, 200 * time.Millisecond, 500 * time.Millisecond, time.Second, 1500 * time.Millisecond, 2 * time.Second, 3 * time.Second, 5 * time.Second, 10 * time.Second, 30 * time.Second} {
			reversed := 0
			for shift := time.Duration(0); shift < 2*time.Second; shift += 97 * time.Millisecond {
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
					pass(gap + shift)
					v.steer("m-82", "Second.", legionacp.OutcomeInjected)
					pass(before)
					close(finish)
					pass(time.Minute)
					switch got := strings.Join(r.prompts(), " "); got {
					case "Do it. Second. First.":
						reversed++
					case "Do it. First. Second.":
					default:
						t.Errorf("the prompts are %q", got)
					}
				})
			}
			wrong += reversed
			line += fmt.Sprintf(" %v:%d", before, reversed)
		}
		t.Logf("the first one %v or more before the second one; the second one so long before the end, and how many of 21 are in the wrong order:%s", gap, line)
		if wrong > 0 {
			t.Fail()
		}
	}
}

// Two people send the same words, the model reads both, and one of the two is saved when the launcher dies.
func TestFourTheSecondOfTwoAfterADeath(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if turn.Text() != "Do it." {
				return agentruntest.Outcome{}
			}
			one, two := <-turn.Steers(), <-turn.Steers()
			turn.ShowSteered(one)
			time.Sleep(time.Millisecond)
			turn.ShowSteered(two)
			return turn.Hold()
		}
		a, b := r.viewAs(ana, "write"), r.viewAs(ben, "write")
		r.turn("m-1", "Do it.").next()
		pass(time.Second)
		a.steer("m-81", "Yes.", legionacp.OutcomeInjected)
		time.Sleep(50 * time.Millisecond)
		b.steer("m-82", "Yes.", legionacp.OutcomeInjected)
		for range 200 {
			time.Sleep(5 * time.Millisecond)
			if strings.Contains(r.claims(), `"m-8`) {
				break
			}
		}
		t.Logf("at the death:\n%s", r.claims())
		r.diesNow()
		pass(5 * time.Second)
		t.Logf("ana: %s", r.viewAs(ana, "write").offer("m-81", "Yes.", time.Minute))
		t.Logf("ben: %s", r.viewAs(ben, "write").offer("m-82", "Yes.", time.Minute))
		r.diesNow()
		var rows []string
		for _, line := range r.view("watch").messages() {
			if strings.Contains(line, "Yes.") {
				rows = append(rows, line)
			}
		}
		t.Logf("%s\n%s", strings.Join(rows, "\n"), r.claims())
		if len(rows) != 2 || strings.Contains(rows[0], ben) || strings.Contains(rows[1], ana) {
			t.Errorf("a row has the wrong writer")
		}
	})
}

// A message that nobody read, a restart, and the same words from before it. The old words are no proof.
func TestFourOldWordsAfterARestart(t *testing.T) {
	for _, own := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			r := steered(t)
			well := func(turn *agentruntest.Turn) agentruntest.Outcome {
				turn.Show()
				return agentruntest.Outcome{}
			}
			r.agent.Play = well
			r.turn("m-0", "Continue.").next()
			pass(time.Hour)
			v := r.viewAs(ana, "write")
			if own {
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Hold() } // It dies before its row.
				v.prompt("m-81", "Continue.")
			} else {
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					return turn.Hold()
				}
				r.turn("m-1", "Hold.").next()
				pass(time.Second)
				v.steer("m-81", "Continue.", legionacp.OutcomeInjected)
			}
			pass(50 * time.Millisecond)
			r.agent.Play = well
			r.diesNow()
			pass(time.Minute)
			v = r.viewAs(ana, "write")
			got := v.offer("m-81", "Continue.", time.Minute)
			pass(time.Hour)
			t.Logf("own turn %v: %s; %d rows; %q", own, got, r.rows("Continue."), v.said())
			if n := r.rows("Continue."); n != 2 {
				t.Errorf("own turn %v: the conversation has the words %d times, want 2", own, n)
			}
		})
	}
}
