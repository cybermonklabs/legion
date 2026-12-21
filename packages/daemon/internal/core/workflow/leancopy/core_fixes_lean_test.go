//go:build leancopy

package leancopy_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/core/workflow/leancopy"
)

// retroLine is a task line whose retro runs on the implementer's agent, as in the busy-retro
// tests (busy_reentry_hold_test.go, busy_entry_told_record_test.go).
func retroLine() []workflow.LineStep {
	return []workflow.LineStep{
		{Phase: workflow.Planning, Role: workflow.Planner, Claim: "LEG-7/planner"},
		{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "LEG-7/implementer", Implements: true},
		{Phase: workflow.Testing, Role: workflow.Tester, Claim: "LEG-7/tester"},
		{Phase: workflow.Retro, Role: workflow.Implementer, Claim: "LEG-7/implementer"},
		{Phase: workflow.Merging, Role: workflow.Merger, Claim: "LEG-7/merger"},
	}
}

// retroState is task a at testing, its retro next on the implementer's agent, which task m holds
// while busy; told is a's record of retro holds already told.
func retroState(busy bool, told []string) workflow.State {
	other := workflow.TaskDone
	if busy {
		other = workflow.TaskRunning
	}
	return workflow.State{
		Issue: "LEG-7", Tree: "LEG-1", Generation: 3, Owner: "LEG-1/architect",
		PullRequest: workflow.PullRequest{State: workflow.PullRequestOpen, Head: "h2"}, MovedAt: 100,
		Tasks: []workflow.Task{
			{ID: "a", Line: retroLine(), At: 3, State: workflow.TaskRunning, RetroHeldTold: told},
			{ID: "m", At: 1, State: other, Line: []workflow.LineStep{
				{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "LEG-7/implementer", Implements: true}}},
		},
		Runs: []workflow.Run{
			{Task: "a", Place: 1, Role: workflow.Planner, Claim: "LEG-7/planner", Entry: 1, Given: true},
			{Task: "a", Place: 2, Role: workflow.Implementer, Claim: "LEG-7/implementer", Entry: 1, Given: true},
			{Task: "a", Place: 3, Role: workflow.Tester, Claim: "LEG-7/tester", Entry: 1, Given: true},
		},
		Rows: []workflow.Row{
			{Task: "a", Place: 1, Role: workflow.Planner, Claim: "LEG-7/planner", Commit: "h0", Record: "rec-plan",
				Version: 1, Report: `{"head":"h0"}`, Session: "s-planner", Completed: 50},
			{Task: "a", Place: 2, Role: workflow.Implementer, Claim: "LEG-7/implementer", Commit: "h2",
				Record: "rec-impl", Version: 1, Report: `{"head":"h2"}`, Session: "s-impl", Completed: 100},
		},
	}
}

func testerPass() workflow.Report {
	return workflow.Report{Key: "tester-pass", Claim: "LEG-7/tester", Role: workflow.Tester, Task: "a",
		Generation: 3, Serving: 3, Entry: 1, Commit: "h2", Verdict: workflow.VerdictPass, Summary: "tests pass",
		Body: `{"head":"h2","verdict":"pass"}`, Record: "rec-test", Version: 1,
		Session: "s-tester"}
}

// The copy holds three busy-agent and attestation rules of the core:
// a busy retro's re-entry holds for a child that opened while it waited; a retro started after its
// agent frees starts with its told record emptied; a failing report on a task waiting for
// attestation ends the wait. Each case runs Go and the copy over the same events from the same
// state and compares the whole state and effects after each event.
func TestCoreFixesAgreeWithLean(t *testing.T) {
	requireLean(t)
	type run struct {
		start  workflow.State
		events []workflow.Event
		// between, where not nil, changes the state Go reaches after the first event, and the second
		// run starts there.
		between func(*workflow.State)
		check   func(t *testing.T, s workflow.State, effects []workflow.Effect)
	}
	owesRetro := func(effects []workflow.Effect) bool {
		for _, f := range effects {
			if f.Kind == workflow.EffectOweTask && f.Owe.Task == "a" && f.Owe.Place == 4 {
				return true
			}
		}
		return false
	}
	returnLine := []workflow.LineStep{
		{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "i", Implements: true},
		{Phase: workflow.Testing, Role: workflow.Tester, Claim: "t"},
	}
	returning := workflow.State{
		Issue: "L-7", Tree: "L-1", Generation: 3, Owner: "L-1/architect", Attests: true,
		PullRequest: workflow.PullRequest{State: workflow.PullRequestOpen, Head: "h2"},
		Tasks:       []workflow.Task{{ID: "a", Line: returnLine, At: 2, State: workflow.TaskRunning, Wait: workflow.WaitAttestation}},
		Runs: []workflow.Run{
			{Task: "a", Place: 1, Role: workflow.Implementer, Claim: "i", Entry: 1, Given: true},
			{Task: "a", Place: 2, Role: workflow.Tester, Claim: "t", Entry: 1, Given: true},
		},
	}
	failing := workflow.Report{Key: "tester-1", Claim: "t", Role: workflow.Tester, Task: "a", Generation: 3, Serving: 3,
		Entry: 1, Commit: "h2", Verdict: workflow.VerdictFail, Body: "{}",
		Record: "rec", Version: 1, Session: "s"}
	cases := map[string]run{
		"busy_retro_reentry_holds_for_open_child": {
			start:  retroState(true, nil),
			events: []workflow.Event{workflow.NewReport(200, testerPass()), workflow.NewAgentAvailable(300, 3)},
			between: func(s *workflow.State) {
				s.OpenChildren = []workflow.OpenChild{{Key: "LEG-9", Status: "todo"}}
				s.Tasks[1].State = workflow.TaskDone
			},
			check: func(t *testing.T, s workflow.State, effects []workflow.Effect) {
				wait := s.ChildrenWait
				saved := slices.ContainsFunc(effects, func(f workflow.Effect) bool {
					return f.Kind == workflow.EffectAwaitChildren && f.Owe.Task == "a" && f.Owe.Place == 4 && f.Owe.Phase == workflow.Retro
				})
				if owesRetro(effects) || s.Tasks[0].State != workflow.TaskAwaitingChildren || !saved ||
					wait.Owner != "a" || wait.Start != workflow.Retro || !slices.Equal(wait.Children, []string{"LEG-9"}) {
					t.Fatalf("task a = %+v, wait %+v, effects %+v: want its retro saved for LEG-9 and no retro owed", s.Tasks[0], wait, effects)
				}
			},
		},
		"busy_retro_start_empties_told_record": {
			start:   retroState(true, []string{"SIGNOFF_CHILD_OPEN"}),
			events:  []workflow.Event{workflow.NewReport(200, testerPass()), workflow.NewAgentAvailable(300, 3)},
			between: func(s *workflow.State) { s.Tasks[1].State = workflow.TaskDone },
			check: func(t *testing.T, s workflow.State, effects []workflow.Effect) {
				if !owesRetro(effects) || len(s.Tasks[0].RetroHeldTold) != 0 {
					t.Fatalf("task a = %+v, effects %+v: want the retro owed with no holds told", s.Tasks[0], effects)
				}
			},
		},
		"return_while_waiting_ends_the_wait": {
			start:  returning,
			events: []workflow.Event{workflow.NewReport(200, failing)},
			check: func(t *testing.T, s workflow.State, _ []workflow.Effect) {
				if s.Tasks[0].At != 1 || s.Tasks[0].Wait != "" {
					t.Fatalf("task a = %+v: want it at the return place with no wait", s.Tasks[0])
				}
			},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			first := c.events[:1]
			d, err := compareWithLean(leancopy.Copy, goWorkflow, c.start, first, nil)
			if err != nil {
				t.Fatal(err)
			}
			if d != nil {
				t.Fatal(d)
			}
			states, effects := goAnswers(c.start, first)
			s, last := states[0], effects[0]
			if c.between != nil {
				c.between(&s)
				rest := c.events[1:]
				if d, err := compareWithLean(leancopy.Copy, goWorkflow, s, rest, nil); err != nil {
					t.Fatal(err)
				} else if d != nil {
					t.Fatal(d)
				}
				states, effects = goAnswers(s, rest)
				s, last = states[len(states)-1], effects[len(effects)-1]
			}
			c.check(t, s, last)
		})
	}
}
