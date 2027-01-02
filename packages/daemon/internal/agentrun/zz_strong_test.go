package agentrun_test

import (
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
)

func TestStrongStopKeepsALostMessage(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ lost, going bool }{
		"a new message in the turn":             {},
		"a new message on its way into it":      {going: true},
		"a lost message in the turn":            {lost: true},
		"a lost message that is on its way now": {lost: true, going: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				texts := []string{"Use main."}
				if !tc.lost {
					texts = nil
				}
				r, _ := onTheWay(t, keepsAll, func(*agentruntest.Turn, string) {}, texts...)
				play := r.agent.Play
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					if turn.Text() != "Go on." && turn.Text() != "And on." {
						return play(turn)
					}
					turn.Show()
					turn.ShowAnswer()
					time.Sleep(time.Minute)
					if turn.Text() == "And on." {
						readsIt(turn, "Use main.")
					}
					return agentruntest.Outcome{}
				}
				var hangs atomic.Bool
				goesOn, now := make(chan struct{}), make(chan struct{})
				close(now)
				r.agent.Hang = func() <-chan struct{} {
					if hangs.Load() {
						return goesOn
					}
					return now
				}
				r.dies()
				v := r.viewAs(ana, "write")
				hangs.Store(tc.going)
				if !tc.lost {
					v.asks("m-81", "Use main.")
				}
				pass(3 * time.Second)
				v.stop(r.running())
				pass(time.Second)
				close(goesOn)
				pass(time.Hour)
				given := r.given("Use main.")
				v.wantStates("m-81", "waiting")
				wantPrompts(t, r, "Do it.", "was interrupted")
				r.turn("m-2", "Go on.").next()
				pass(time.Hour)
				r.wantGiven("after the next prompt", "Use main.", given)
				r.turn("m-3", "And on.").next()
				pass(time.Hour)
				r.wantGiven("after the one after that", "Use main.", given)
				wantPrompts(t, r, "Do it.", "was interrupted", "Go on.", "What came in at the very end of your turn", "And on.")
				wantShown(t, r, "Use main.", 1)
			})
		})
	}
}
