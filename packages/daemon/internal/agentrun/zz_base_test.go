package agentrun_test

import (
	"strings"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
)

// What a refused report does without any message of a client, on the base and on the head.
func TestBaseRefusalAfterAStop(t *testing.T) {
	for name, late := range map[string]bool{"the refusal comes in the turn": false, "the refusal comes after the stop": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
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
				turn := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn
				pass(time.Minute)
				r.stopTurn(turn)
				pass(time.Minute)
				before := len(r.prompts())
				r.daemon.dispatchAway(false)
				pass(time.Hour)
				t.Logf("BASE prompts: %d before Dispatch answered, %d an hour later", before, len(r.prompts()))
			})
		})
	}
}

func TestBaseRefusalWhenEachTurnFails(t *testing.T) {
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
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					if !fails {
						turn.Show()
						if turn.Text() == "Do it." {
							r.save(report())
						}
						return agentruntest.Outcome{}
					}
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
				told := 0
				for _, prompt := range r.prompts() {
					if strings.Contains(prompt, "the task was replaced") {
						told++
					}
				}
				t.Logf("BASE prompts: %d before the refusal, %d in the hour after it, %d in the next hour; %d of them tell of the refusal",
					before, first-before, len(r.prompts())-first, told)
			})
		})
	}
}
