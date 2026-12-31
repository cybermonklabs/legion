package agentrun_test

import (
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
)

func TestMsgReview4FirstWriterSurvivesUnprovenRestart(t *testing.T) {
	for _, first := range []string{ana, ""} {
		t.Run(fmt.Sprintf("first=%q", first), func(t *testing.T) {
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
				r.viewAs(first, "write").steer("unproven-id", "Use main.", legionacp.OutcomeInjected)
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
				t.Logf("first=%q replayed messages:\n%s", first, lines)
				if !strings.Contains(lines, fmt.Sprintf("%q: Use main. by %q", "unproven-id", first)) {
					t.Fatal("the first writer was not retained")
				}
			})
		})
	}
}

func TestMsgReview4FailedOwnTurnWaitsForReadableConversation(t *testing.T) {
	for _, silent := range []bool{false, true} {
		t.Run(fmt.Sprintf("silent=%t", silent), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r, s := scripted(t)
				s.silent = silent
				r.agent.Steering, r.agent.Unshown, r.settings.NewTries = true, true, 0
				r.agent.Play = func(*agentruntest.Turn) agentruntest.Outcome {
					s.unread.Store(true)
					return agentruntest.Overloaded()
				}
				r.launch()
				v := r.viewAs(ana, "write")
				v.ended(v.prompt("failed-id", "Keep the message."), `{"stopReason":"_failed"}`)
				pass(time.Minute)
				v.wantStates("failed-id")
				if got := agentrun.Held(r.daemon.orders()); got != 1 {
					t.Fatalf("unreadable conversation retains %d messages, want 1", got)
				}
				asked := v.prompt("failed-id", "Keep the message.")
				pass(20 * time.Second)
				v.mu.Lock()
				answer, refusal := v.answers[asked], v.refused[asked]
				v.mu.Unlock()
				if len(answer) != 0 || refusal != nil {
					t.Fatalf("repeat ended before a readable look: %s (%v)", answer, refusal)
				}
				s.unread.Store(false)
				pass(time.Minute)
				v.wantReason(asked, legionacp.ReasonStopped)
				v.wantStates("failed-id", "dropped", "dropped")
				t.Logf("silent=%t: retained while unreadable, then dropped after recovery", silent)
				wantPrompts(t, r, "Keep the message.")
			})
		})
	}
}

func TestMsgReview4StoppedSlashTextIsNotSaved(t *testing.T) {
	for _, text := range []string{"Repair the app.", "/srv/app is broken. Repair it."} {
		t.Run(text, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := steered(t)
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					if turn.Text() == text {
						return turn.Hold()
					}
					return turn.Reply("Done.")
				}
				v := r.viewAs(ana, "write")
				asked := v.prompt("slash-id", text)
				pass(50 * time.Millisecond)
				v.stop(r.running())
				v.ended(asked, `{"stopReason":"cancelled"}`)
				pass(time.Minute)
				v.wantStates("slash-id", "dropped")
				v.steer("slash-id", text, held)
				wantPrompts(t, r, text)
				wantShown(t, r, text, 0)
				r.turn("next", "Next turn.").next()
				pass(time.Minute)
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Reply("Done.") }
				v.steer("slash-id", text, free)
				v.ended(v.prompt("slash-id", text), `{"stopReason":"end_turn"}`)
				pass(time.Minute)
				wantShown(t, r, text, 1)
				t.Logf("stopped %q remained dropped and was delivered after a later successful turn", text)
			})
		})
	}
}
