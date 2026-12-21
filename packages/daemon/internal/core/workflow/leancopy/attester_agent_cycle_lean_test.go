//go:build leancopy

package leancopy_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/core/workflow/leancopy"
)

// attesterCycle is the agent/input cycle (INFRA-6532): u went back to its implementation step and
// its start waits for agent k on a wait the core owns; w tests u on agent k in an open run of
// generation 3. Where shared is false u's step runs as another agent.
func attesterCycle(shared bool) workflow.State {
	agent := "other"
	if shared {
		agent = "k"
	}
	return workflow.State{
		Issue: "L-7", Generation: 3, Owner: "L-1/architect", Attests: true, RunningAgentsKnown: true, LastEffect: 9,
		Tasks: []workflow.Task{
			{ID: "u", State: workflow.TaskRunning, At: 1, Wait: workflow.WaitAgent, Pass: 1, PassedHead: "u0",
				Line: []workflow.LineStep{{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "cu", Agent: agent, Implements: true}}},
			{ID: "w", State: workflow.TaskRunning, At: 1, Needs: []string{"u"}, JoinAttempt: 1,
				JoinedHead: "w0", JoinedInputs: []workflow.Input{{Key: "u", Head: "u0"}},
				Line: []workflow.LineStep{{Phase: workflow.Testing, Role: workflow.Tester, Claim: "cw", Agent: "k", Attests: true}}},
		},
		AgentWaiters: []workflow.AgentWaiter{{Generation: 3, Task: "u", Place: 1, Role: workflow.Implementer, Claim: "cu",
			Agent: agent, ClaimAgent: "cu", Since: 100, Episode: 7,
			Start: workflow.Owe{Claim: "cu", Role: workflow.Implementer, Task: "u", Place: 1, Phase: workflow.Implementing}}},
		RunningAgents: []workflow.AgentOccupant{{Task: "w", Place: 1, Agent: "k", ClaimAgent: "cw"}},
		OpenRuns:      []workflow.OpenRun{{Generation: 3, Task: "w", Place: 1, Role: workflow.Tester, Claim: "cw", Entry: 2}},
		Owed:          []workflow.Owed{{Effect: 5, Claim: "cw", Task: "w", Place: 1, Role: workflow.Tester, Entry: 2}},
	}
}

// reloadedRunning is s as the next event's load reads it: the record's running steps hold only a
// task that runs or is held at a step of its line and waits for nothing.
func reloadedRunning(s workflow.State) workflow.State {
	var running []workflow.AgentOccupant
	for _, o := range s.RunningAgents {
		i := slices.IndexFunc(s.Tasks, func(t workflow.Task) bool { return t.ID == o.Task })
		if i < 0 {
			continue
		}
		t := s.Tasks[i]
		if (t.State == workflow.TaskRunning || t.State == workflow.TaskHeld) && t.Wait == "" && t.At >= 1 && t.At <= int64(len(t.Line)) {
			running = append(running, o)
		}
	}
	s.RunningAgents = running
	return s
}

// The copy releases the agent a returned input waits for as Go does (Go's settle.go
// releaseBlockingAttesters, the copy's Step.lean of the same name): the settle, a second settle, and
// the agents' release on the next load, in the cycle, on another agent, where the settle's own
// return pass makes the cycle, and where w also has an older generation's run at its place, which
// the first run end ends before the release makes w's current run over (the run end after the
// release still ends that one). The plant is the settle before the release, which reads no held
// start: the copy answers otherwise in the cycle alone, and the same as the plant on another agent.
func TestStepAgreesWithLean_AttesterAgentCycle(t *testing.T) {
	requireLean(t)
	returned := attesterCycle(true)
	returned.Tasks[0].State, returned.Tasks[0].Wait = workflow.TaskPassed, ""
	returned.AgentWaiters = nil
	older := attesterCycle(true)
	older.OpenRuns = append([]workflow.OpenRun{{Generation: 2, Task: "w", Place: 1, Role: workflow.Tester, Claim: "cw", Entry: 1}},
		older.OpenRuns...)
	for _, tc := range []struct {
		name    string
		start   workflow.State
		release bool
	}{
		{name: "shared", start: attesterCycle(true), release: true},
		{name: "separate", start: attesterCycle(false)},
		{name: "own return", start: returned, release: true},
		{name: "older run", start: older, release: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := tc.start
			settled, effects := workflow.Step(s, workflow.NewSettle(200))
			joined := slices.ContainsFunc(effects, func(f workflow.Effect) bool {
				return f.Kind == workflow.EffectJoin && f.Join.Task == "w"
			})
			ended := slices.ContainsFunc(effects, func(f workflow.Effect) bool {
				return f.Kind == workflow.EffectEndStep && f.Step.Task == "w" && f.Step.Result == workflow.ResultStopped &&
					f.Step.Generation == 3
			})
			if joined != tc.release || ended != tc.release {
				t.Fatalf("release=%t: w=%+v effects=%+v", tc.release, settled.Tasks[1], effects)
			}
			events := []workflow.Event{workflow.NewSettle(200), workflow.NewSettle(300)}
			if d, err := compareWithLean(leancopy.Copy, goWorkflow, s, events, nil); err != nil || d != nil {
				t.Fatalf("Go and the copy disagree on the settles: %v %v", d, err)
			}
			again, _ := workflow.Step(settled, workflow.NewSettle(300))
			avail := []workflow.Event{workflow.NewAgentAvailable(400, 3), workflow.NewAgentAvailable(500, 3)}
			if d, err := compareWithLean(leancopy.Copy, goWorkflow, reloadedRunning(again), avail, nil); err != nil || d != nil {
				t.Fatalf("Go and the copy disagree on the agents' release: %v %v", d, err)
			}
			// The plant: the settle before the release, which reads no held start.
			old := func(s workflow.State, e workflow.Event) (workflow.State, []workflow.Effect) {
				if e.Kind != workflow.EventSettle {
					return workflow.Step(s, e)
				}
				saved := s.AgentWaiters
				s.AgentWaiters = nil
				next, effects := workflow.Step(s, e)
				if len(saved) != 0 {
					next.AgentWaiters = saved
				}
				return next, effects
			}
			if tc.name == "own return" {
				return
			}
			d, err := compareWithLean(leancopy.Copy, old, s, events[:1], nil)
			if err != nil || (d != nil) != tc.release {
				t.Fatalf("the settle before the release, release=%t: difference=%v error=%v", tc.release, d, err)
			}
		})
	}
}
