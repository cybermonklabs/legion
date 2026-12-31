package agentrun_test

import (
	"fmt"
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

func TestMsgReviewRefusedIDStaysRefused(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprint(restart), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.wrap = func(p agentrun.Program) agentrun.Program { return withholds{p} }
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Reply("Done.") }
				r.launch()
				vseed := r.viewAs(ana, "write")
				vseed.ended(vseed.prompt("refusal-seed", "Seed."), `{"stopReason":"end_turn"}`)
				pass(time.Second)
				v := r.viewAs(ana, "write")
				first := v.sendOf(acp.AgentMethodSessionPrompt, "refused-id", "/plan do this")
				if refusal := v.refused[first]; refusal == nil || refusal.Code != -32600 {
					t.Fatalf("control: withheld command was not refused: %v", refusal)
				}
				v.wantStates("refused-id", "refused")
				if restart {
					r.dies()
					v = r.viewAs(ana, "write")
				}
				next := v.sendOf(acp.AgentMethodSessionPrompt, "refused-id", "Now do it.")
				pass(time.Minute)
				t.Logf("restart=%v prompts=%q states=%q answer=%s refusal=%v", restart, r.prompts(), v.statesOf("refused-id"), v.answers[next], v.refused[next])
				if refusal := v.refused[next]; refusal == nil || refusal.Code != -32600 || !strings.Contains(string(refusal.Data), "plan_mode") {
					t.Fatalf("a refused delivery ID was admitted with changed text")
				}
				wantPrompts(t, r, "Seed.")
			})
		})
	}
}

func TestMsgReviewFirstWriterSurvivesUnprovenRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			select {
			case <-turn.Steers():
			case <-turn.Done():
			}
			return turn.Hold()
		}
		r.turn("seed", "Seed.").next()
		pass(time.Second)
		r.viewAs(ana, "write").steer("unproven-id", "Use main.", legionacp.OutcomeInjected)
		pass(time.Second)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Reply("Done.") }
		r.dies()
		pass(time.Minute)
		v := r.viewAs(ben, "write")
		v.steer("unproven-id", "Use main.", free)
		v.ended(v.prompt("unproven-id", "Use main."), `{"stopReason":"end_turn"}`)
		pass(time.Minute)
		r.dies()
		lines := strings.Join(r.view("watch").messages(), "\n")
		t.Logf("replayed messages:\n%s", lines)
		if strings.Contains(lines, fmt.Sprintf("%q: Use main. by %q", "unproven-id", ben)) {
			t.Fatalf("the repeat replaced the first writer with the second client")
		}
		if !strings.Contains(lines, fmt.Sprintf("%q: Use main. by %q", "unproven-id", ana)) {
			t.Fatalf("the original writer was not retained")
		}
	})
}

func TestMsgReviewStoppedMessageSurvivesOwnRefusal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		r.settings.NewTries = 0
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if turn.Text() == "Seed." {
				<-turn.Steers()
				return turn.Hold()
			}
			return agentruntest.Outcome{}
		}
		v := r.viewAs(ana, "write")
		running := r.turn("seed", "Seed.").next().(launcherwire.TurnStarted).Turn
		v.steer("held-id", "Use main.", legionacp.OutcomeInjected)
		v.stop(running)
		pass(time.Minute)
		v.wantStates("held-id", "dropped")
		v.steer("held-id", "Use main.", held)
		wantPrompts(t, r, "Seed.")
	})
}

func TestMsgReviewUnreadSavedMessageSurvivesRestart(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprint(restart), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r, s := scripted(t)
				r.agent.Steering, r.agent.Unshown, s.silent = true, true, true
				s.unseen.Store(true)
				finish := make(chan struct{})
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if turn.Text() == "Seed." {
						turn.ShowSteered(<-turn.Steers())
						<-finish
					}
					return agentruntest.Outcome{}
				}
				r.launch()
				r.turn("seed", "Seed.").next()
				v := r.viewAs(ana, "write")
				v.steer("unread-id", "Read the log.", legionacp.OutcomeInjected)
				pass(200 * time.Millisecond)
				v.wantStates("unread-id", "saved")
				close(finish)
				synctest.Wait()
				if restart {
					r.dies()
				}
				pass(time.Minute)
				r.viewAs(ana, "write").steer("unread-id", "Read the log.", legionacp.OutcomeInjected)
				t.Logf("restart=%v prompts=%q", restart, r.prompts())
				if got := r.prompts(); len(got) != 2 || !strings.Contains(got[1], "at the very end of your turn") {
					t.Fatalf("a saved message with no later model request got no continuation turn")
				}
			})
		})
	}
}

func TestMsgReviewSavedWaitsForDelayedDiskRow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Unshown = true
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			time.AfterFunc(20*time.Second, turn.Show)
			turn.Say("Done.")
			return agentruntest.Outcome{}
		}
		r.launch()
		v := r.viewAs(ana, "write")
		v.ended(v.prompt("late-id", "Keep this fact."), `{"stopReason":"end_turn"}`)
		pass(5 * time.Second)
		wantShown(t, r, "Keep this fact.", 0)
		early := v.statesOf("late-id")
		t.Logf("before the row exists: states=%q shown=%q", early, r.agent.Shown(r.opened))
		pass(20 * time.Second)
		wantShown(t, r, "Keep this fact.", 1)
		v.wantStates("late-id", "saved")
		if len(early) != 0 {
			t.Fatalf("saved was published before an ordinary message had a row on disk")
		}
	})
}
