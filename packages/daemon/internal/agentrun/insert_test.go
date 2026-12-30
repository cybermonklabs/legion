package agentrun_test

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
)

// jobs is a program that says that a background job ended where the scripted agent sends an update
// with _meta.job, as package codex says it for Codex.
type jobs struct{ agentrun.Program }

func (p jobs) Update(update acpclient.Update) agentrun.Signal {
	var line struct {
		Update struct {
			Meta struct {
				Job *struct {
					ID    string `json:"id"`
					Text  string `json:"text"`
					Quiet bool   `json:"quiet"`
				} `json:"job"`
			} `json:"_meta"`
		} `json:"update"`
	}
	if json.Unmarshal(update.Raw, &line) == nil && line.Update.Meta.Job != nil {
		job := line.Update.Meta.Job
		return agentrun.Signal{Ended: []agentrun.Job{{ID: job.ID, Blocks: []acp.ContentBlock{acp.TextBlock(job.Text)}, Quiet: job.Quiet}}}
	}
	return p.Program.Update(update)
}

func (r *rig) jobEnds(id, text string) {
	r.agent.Send(map[string]any{"sessionUpdate": "session_info_update", "_meta": map[string]any{"job": map[string]any{"id": id, "text": text}}})
	synctest.Wait()
}

func withJobs(t *testing.T) *rig {
	t.Helper()
	r := newRig(t)
	r.wrap = func(program agentrun.Program) agentrun.Program { return jobs{program} }
	return r
}

const result = "The background command `sleep 30; echo BGW7A3F` ended after your turn, with exit code 0. Its output:\n\nBGW7A3F"

// The stop of a turn also ends the subagents of Codex, and Codex does not tell the model.
func TestAQuietJobStartsNoTurnAndGoesBeforeTheNextPrompt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const quiet = "The stop ended your background subagent."
		r := withJobs(t)
		r.settings.NewTries = 0
		r.launch()
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if strings.HasSuffix(turn.Text(), "Fail.") {
				turn.Show()
				return agentruntest.Overloaded()
			}
			return turn.Reply("Done.")
		}
		v := r.view("watch")
		r.agent.Send(map[string]any{"sessionUpdate": "session_info_update", "_meta": map[string]any{
			"job": map[string]any{"id": "job:child", "text": quiet, "quiet": true},
		}})
		pass(time.Hour)
		wantPrompts(t, r)
		for i, text := range []string{"/status", "Fail.", "Go on.", "And on."} {
			r.turn("m-"+strconv.Itoa(i), text).next()
			pass(time.Second)
		}
		want := []string{"/status", quiet + "\nFail.", quiet + "\nGo on.", "And on."}
		if got := r.prompts(); !slices.Equal(got, want) {
			t.Fatalf("the prompts are %q, want %q", got, want)
		}
		v.mu.Lock()
		defer v.mu.Unlock()
		if !slices.Contains(v.lines, "in from legion: "+quiet) {
			t.Errorf("the client does not see what the agent was told: %q", v.lines)
		}
	})
}

func TestAJobThatEndsWhileTheAgentIsIdleStartsATurnWithItsResult(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := withJobs(t)
		r.launch()
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Reply("BGW7A3F") }
		v := r.view("watch")
		r.jobEnds("job:call_1", result)
		pass(time.Second)
		wantPrompts(t, r, "BGW7A3F")
		if got := r.prompts()[0]; got != result {
			t.Fatalf("the prompt is %q, want the job's result %q", got, result)
		}
		wantReasons(t, r, launcherwire.EndReasonCompleted)
		turn := r.daemon.ends()[0].Turn
		v.wants("session_info_update", `begins `+turn+` for "job:call_1"`, "in from legion: "+result, "out: BGW7A3F", "ends "+turn+" with end_turn")
	})
}

func TestAJobThatEndsInATurnGoesIntoIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := withJobs(t)
		r.agent.Steering = true
		r.launch()
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			select {
			case steered := <-turn.Steers():
				time.Sleep(time.Second)
				turn.Say("got " + steered[len(steered)-7:])
			case <-turn.Done():
				return agentruntest.Outcome{Stop: acp.StopReasonCancelled}
			}
			return agentruntest.Outcome{}
		}
		v := r.view("watch")
		turn := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn
		r.jobEnds("job:call_1", result)
		pass(time.Minute)
		wantPrompts(t, r, "Do it.")
		wantReasons(t, r, launcherwire.EndReasonCompleted)
		v.wants(`begins `+turn+` for "m-1"`, "in: Do it.", "session_info_update", "in from legion: "+result, "out: got BGW7A3F", "ends "+turn+" with end_turn")
	})
}

func TestAJobThatEndsInATurnThatTakesNoMessageWaitsForItsEnd(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := withJobs(t)
		r.launch()
		finish := make(chan struct{})
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if turn.Text() == "Do it." {
				turn.Show()
				turn.Until(finish)
				return agentruntest.Outcome{}
			}
			return turn.Reply("BGW7A3F")
		}
		r.turn("m-1", "Do it.").next()
		r.jobEnds("job:call_1", result)
		pass(time.Minute)
		wantPrompts(t, r, "Do it.")
		close(finish)
		pass(time.Second)
		wantPrompts(t, r, "Do it.", result)
		wantReasons(t, r, launcherwire.EndReasonCompleted, launcherwire.EndReasonCompleted)
	})
}

func TestAJobThatEndsAfterAStopIsNotLost(t *testing.T) {
	t.Parallel()
	for name, during := range map[string]bool{"after the stop": false, "in the turn, before the stop": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := withJobs(t)
				r.launch()
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					if turn.Text() == "Do it." {
						turn.Show()
						return turn.Hold()
					}
					return turn.Reply("BGW7A3F")
				}
				turn := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn
				if during {
					r.jobEnds("job:call_1", result)
				}
				wantStop(t, r.stopTurn(turn).next(), launcherwire.StopOutcomeStopped)
				if !during {
					r.jobEnds("job:call_1", result)
				}
				pass(time.Second)
				wantPrompts(t, r, "Do it.", result)
				wantReasons(t, r, launcherwire.EndReasonStopped, launcherwire.EndReasonCompleted)
			})
		})
	}
}

func TestEachJobGoesInOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := withJobs(t)
		r.launch()
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Reply("BGW7A3F") }
		r.jobEnds("job:call_1", result)
		r.jobEnds("job:call_1", result)
		pass(time.Second)
		r.jobEnds("job:call_1", result)
		pass(time.Second)
		wantPrompts(t, r, result)
		r.dies()
		r.jobEnds("job:call_1", result)
		pass(time.Second)
		wantPrompts(t, r, result)
		r.jobEnds("job:call_2", strings.ReplaceAll(result, "BGW7A3F", "BGW8B4C"))
		pass(time.Second)
		wantPrompts(t, r, result, "BGW8B4C")
	})
}

func TestAJobStartsNoTurnAfterTheLastNewTry(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := withJobs(t)
		r.settings.NewTries = 0
		r.launch()
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if turn.Text() == "Fail." {
				turn.Show()
				return agentruntest.Overloaded()
			}
			return turn.Reply("Done.")
		}
		r.turn("m-1", "Fail.").next()
		pass(time.Second)
		r.jobEnds("job:call_1", result)
		pass(time.Hour)
		wantPrompts(t, r, "Fail.")
		r.turn("m-2", "Go on.").next()
		pass(time.Second)
		wantPrompts(t, r, "Fail.", "Go on.", result)
	})
}

func TestAResultThatTheLauncherHeldWhenItDiedIsToldAsLostOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := withJobs(t)
		r.settings.NewTries = 0
		r.launch()
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if turn.Text() == "Fail." {
				turn.Show()
				return agentruntest.Overloaded()
			}
			return turn.Reply("Done.")
		}
		r.turn("m-1", "Fail.").next()
		pass(time.Second)
		r.jobEnds("job:call_1", result)
		pass(time.Second)
		r.dies()
		pass(time.Second)
		r.turn("m-2", "Go on.").next()
		pass(time.Second)
		wantPrompts(t, r, "Fail.", "Go on.", "call_1")
		if lost := r.prompts()[2]; strings.Contains(lost, "BGW7A3F") {
			t.Errorf("the turn after the restart has the job's result %q, which the launcher did not keep", lost)
		}
		r.dies()
		pass(time.Second)
		r.turn("m-3", "And on.").next()
		pass(time.Second)
		wantPrompts(t, r, "Fail.", "Go on.", "call_1", "And on.")
	})
}

type subagents struct{ agentrun.Program }

func (subagents) Capabilities() acp.ClientCapabilities {
	return acp.ClientCapabilities{Subagents: &acp.SubagentCapabilities{}}
}

func TestTheProgramGetsItsCapabilities(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.wrap = func(program agentrun.Program) agentrun.Program { return subagents{program} }
		r.launch()
		var initialized acp.InitializeRequest
		if err := json.Unmarshal(r.agent.Requests()[0].Params, &initialized); err != nil {
			t.Fatal(err)
		}
		if initialized.ClientCapabilities.Subagents == nil {
			t.Fatalf("the program was told %+v, without the program's capabilities", initialized.ClientCapabilities)
		}
	})
}
