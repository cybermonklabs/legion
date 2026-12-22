//go:build leancopy

package leancopy_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/core/workflow/leancopy"
)

func TestStageTwoJoinedBranchesAgreeWithLean(t *testing.T) {
	t.Parallel()
	requireLean(t)
	for _, tc := range joinedBranchCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			states, effects := goAnswers(tc.start, tc.events)
			tc.check(t, states, effects)
			if diff, err := compareWithLean(leancopy.Copy, goWorkflow, tc.start, tc.events, nil); err != nil || diff != nil {
				t.Fatalf("joined branch differs from Lean: %v %v", diff, err)
			}
		})
	}
}

func joinedBranchCases() []stepCase {
	step := func(role string, phase workflow.Phase, together bool) workflow.LineStep {
		return workflow.LineStep{Role: role, Phase: phase, Claim: genClaim(role), Together: together}
	}
	start := func(at int64, line ...workflow.LineStep) workflow.State {
		return workflow.State{Issue: genIssue, Tree: genTree, Owner: genOwner, Generation: 3, LastEffect: 10,
			PullRequest: workflow.PullRequest{State: workflow.PullRequestOpen, Head: "h2", Task: "a"},
			Tasks:       []workflow.Task{{ID: "a", At: at, Line: line, State: workflow.TaskRunning}}}
	}
	impl := step(workflow.Implementer, workflow.Implementing, false)
	impl.Implements = true
	const builder, critic = "builder", "critic"
	own := start(2, impl, step(builder, workflow.Implementing, false), step(workflow.Tester, workflow.Testing, true))
	own.Runs = []workflow.Run{caseRun("a", 1, workflow.Implementer, 1), caseRun("a", 2, builder, 2), caseRun("a", 3, workflow.Tester, 1)}
	own.Rows = []workflow.Row{
		{Task: "a", Place: 1, Role: workflow.Implementer, Claim: impl.Claim, Completed: 100, Commit: "h1"},
		{Task: "a", Place: 2, Role: builder, Claim: genClaim(builder), Completed: 120, Commit: "h2"},
	}
	cases := []stepCase{{
		name: "pull_request_reads_its_joined_members_own_row", start: own,
		events: []workflow.Event{workflow.NewPullRequest(200, workflow.PullRequestEvent{Task: "a", Own: true, PullRequest: own.PullRequest})},
		check: func(t *testing.T, s []workflow.State, e [][]workflow.Effect) {
			if got := s[0].Tasks[0]; got.At != 2 || !slices.Equal(got.GroupTaken, []int64{2}) {
				t.Fatalf("the pull request did not take the builder's held completion: task %+v, effects %+v", got, e[0])
			}
		},
	}}

	for _, old := range []bool{false, true} {
		s := start(1, step(workflow.Planner, workflow.Planning, false), impl, step(workflow.Tester, workflow.Testing, true))
		s.Runs = []workflow.Run{caseRun("a", 1, workflow.Planner, 1)}
		s.Owed = []workflow.Owed{{Effect: 4, Task: "a", Place: 2, Role: impl.Role, Claim: impl.Claim, Entry: 1}}
		name := "entry_with_no_old_run_control"
		if old {
			name = "entry_retires_the_old_destination_run"
			s.OpenRuns = []workflow.OpenRun{{Task: "a", Place: 2, Role: impl.Role, Claim: impl.Claim, Entry: 1, Generation: 3}}
		}
		report := caseReport("planner-1", workflow.Planner, 1, workflow.VerdictPass, "planned", "{}")
		cases = append(cases, stepCase{name: name, start: s, events: []workflow.Event{workflow.NewReport(200, report)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				ended := slices.ContainsFunc(effects[0], func(e workflow.Effect) bool {
					return e.Kind == workflow.EffectEndStep && e.Step.Place == 2 && e.Step.Generation == 3 && e.Step.Result == workflow.ResultStopped
				})
				mooted := slices.ContainsFunc(effects[0], func(e workflow.Effect) bool {
					return e.Kind == workflow.EffectMoot && e.Moot.Episode == 4 && e.Moot.By == core.RunEnd
				})
				if states[0].Tasks[0].At != 2 || ended != old || mooted != old {
					t.Fatalf("entry with old run %t: ended %t, mooted %t, task at %d; effects %+v", old, ended, mooted, states[0].Tasks[0].At, effects[0])
				}
			}})
	}

	r := start(1, step(workflow.Tester, workflow.Testing, false), step(critic, workflow.StepPhase, true))
	r.Runs = []workflow.Run{caseRun("a", 1, workflow.Tester, 1), caseRun("a", 2, critic, 1)}
	r.Tasks[0].GroupTaken = []int64{1}
	r.Rows = []workflow.Row{{Task: "a", Place: 1, Role: workflow.Tester, Claim: genClaim(workflow.Tester),
		Commit: "h2", Verdict: workflow.VerdictPass, Completed: 100}}
	for _, run := range r.Runs {
		r.OpenRuns = append(r.OpenRuns, workflow.OpenRun{Task: run.Task, Place: run.Place, Role: run.Role, Claim: run.Claim, Entry: run.Entry, Generation: 3})
	}
	fail := caseReport("critic-1", critic, 1, workflow.VerdictFail, "failed", "")
	fail.ReturnTo = 1
	cases = append(cases, stepCase{name: "return_names_the_failed_run_before_group_entry", start: r,
		events: []workflow.Event{workflow.NewReport(300, fail)},
		check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
			ends, failed, starts := 0, -1, -1
			for i, e := range effects[0] {
				if e.Kind == workflow.EffectEndStep && e.Step.Role == critic && e.Step.Entry == 1 {
					ends++
					if e.Step.Generation == 3 && e.Step.Claim == genClaim(critic) && e.Step.Result == workflow.ResultFailed {
						failed = i
					}
				}
				if e.Kind == workflow.EffectOweTask && e.Owe.Place == 1 {
					starts = i
				}
			}
			if a := states[0].Tasks[0]; a.At != 1 || a.Pass != 1 || ends != 1 || failed < 0 || starts <= failed {
				t.Fatalf("return did not end the failed run once before re-entry: task %+v, effects %+v", a, effects[0])
			}
		}})

	seeds := stepCases()
	behind := seeds[slices.IndexFunc(seeds, func(c stepCase) bool { return c.name == "stale_entry_resent_without_open" })]
	behind.start.Tasks[0].Line[3].Together = true
	behind.start.Owed = nil
	for _, tc := range []struct {
		name           string
		waitGeneration int64
		backed, reowes bool
	}{
		{name: "stale_reowe_backed_and_free", backed: true, reowes: true},
		{name: "stale_reowe_backed_old_wait", backed: true, waitGeneration: 2, reowes: true},
		{name: "stale_reowe_live_wait", waitGeneration: 3},
		{name: "stale_reowe_no_recorded_claim"},
	} {
		s := behind.start
		s.RunningAgentsKnown = true
		if tc.backed {
			s.RunningAgents = []workflow.AgentOccupant{{Task: "a", Place: 3, Agent: "tester", ClaimAgent: genClaim(workflow.Tester)}}
		}
		start := workflow.Owe{Task: "a", Place: 3, Role: workflow.Tester, Claim: genClaim(workflow.Tester), Phase: workflow.Testing, Entry: 2}
		if tc.waitGeneration != 0 {
			s.AgentWaiters = []workflow.AgentWaiter{{Generation: tc.waitGeneration, Task: start.Task, Place: start.Place,
				Role: start.Role, Claim: start.Claim, ClaimAgent: start.Claim, Since: 150, Episode: 1, Start: start}}
		}
		cases = append(cases, stepCase{name: tc.name, start: s, events: behind.events,
			check: func(t *testing.T, _ []workflow.State, effects [][]workflow.Effect) {
				owes := slices.ContainsFunc(effects[0], func(e workflow.Effect) bool { return e.Kind == workflow.EffectOweEntry })
				refused := slices.ContainsFunc(effects[0], func(e workflow.Effect) bool {
					return e.Kind == workflow.EffectRefuse && e.Refuse.Code == "HANDOFF_STALE_ENTRY"
				})
				if owes != tc.reowes || !refused {
					t.Fatalf("stale joined report with backed claim %t and wait generation %d took the wrong branch: %+v", tc.backed, tc.waitGeneration, effects[0])
				}
			}})
	}
	return cases
}
