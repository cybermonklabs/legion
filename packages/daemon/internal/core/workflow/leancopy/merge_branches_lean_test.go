//go:build leancopy

package leancopy_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/core/workflow/leancopy"
)

func TestMergedJoinedBranchesAgreeWithLean(t *testing.T) {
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
	pull := func(head string) workflow.PullRequest {
		return workflow.PullRequest{State: workflow.PullRequestOpen, Head: head, Repo: genRepo, Number: 42, Task: "a"}
	}
	start := func(at int64, line ...workflow.LineStep) workflow.State {
		return workflow.State{Issue: genIssue, Tree: genTree, Owner: genOwner, Generation: 3, LastEffect: 10,
			PullRequest: pull("h2"),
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
		events: []workflow.Event{workflow.NewPullRequest(200, workflow.PullRequestEvent{Task: "a", PullRequest: pull("h2")})},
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
	busy := caseAt(2, false)
	busy.Tasks[0].Line[2].Agent = "lead"
	busy.Tasks[0].Line[3].Agent, busy.Tasks[0].Line[3].Together = "shared", true
	busy.RunningAgentsKnown = true
	busy.RunningAgents = []workflow.AgentOccupant{{Task: "b", Place: 4, Agent: "shared", ClaimAgent: genClaim(workflow.Reviewer)}}
	former := workflow.Owed{Effect: 1, Task: "a", Place: 4, Role: workflow.Tester, Claim: "LEG-7/former-tester", Entry: 1}
	outside := workflow.Owed{Effect: 2, Task: "a", Place: 5, Role: workflow.Reviewer, Claim: genClaim(workflow.Reviewer), Entry: 1}
	busy.Owed, busy.LastEffect = []workflow.Owed{former, outside}, 2
	implReport := caseReport("implementation-1", workflow.Implementer, 1, workflow.VerdictPass, "implemented", caseImplBody)
	cases = append(cases, stepCase{name: "busy_joined_place_withdraws_an_owe_from_an_old_role", start: busy,
		events: []workflow.Event{workflow.NewReport(200, implReport)},
		check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
			s := states[0]
			mooted := slices.ContainsFunc(effects[0], func(f workflow.Effect) bool {
				return f.Kind == workflow.EffectMoot && f.Moot.Episode == int64(former.Effect) && f.Moot.By == core.EntrySuperseded
			})
			if !mooted || !slices.Contains(s.Owed, outside) || len(s.AgentWaiters) != 1 ||
				s.AgentWaiters[0].Task != "a" || s.AgentWaiters[0].Place != 4 {
				t.Fatalf("busy place did not withdraw its old-role owe before waiting: owes %+v, waits %+v, effects %+v", s.Owed, s.AgentWaiters, effects[0])
			}
		}})

	for _, taken := range []bool{false, true} {
		s := start(1, step(workflow.Tester, workflow.Testing, false), step(workflow.Reviewer, workflow.Reviewing, true))
		s.RunningAgentsKnown = true
		claim := genClaim(workflow.Reviewer)
		s.AgentWaiters = []workflow.AgentWaiter{{Task: "a", Place: 2, Role: workflow.Reviewer, Claim: claim,
			ClaimAgent: claim, Episode: 10, Generation: 3,
			Start: workflow.Owe{Task: "a", Place: 2, Role: workflow.Reviewer, Phase: workflow.Reviewing, Claim: claim}}}
		name := "available_member_with_no_taken_report_starts"
		if taken {
			name = "available_member_with_taken_report_withdraws_its_wait"
			s.Tasks[0].GroupTaken = []int64{2}
		}
		cases = append(cases, stepCase{name: name, start: s, events: []workflow.Event{workflow.NewAgentAvailable(200, 3)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				mooted := slices.ContainsFunc(effects[0], func(f workflow.Effect) bool {
					return f.Kind == workflow.EffectMoot && f.Moot.Episode == 10 && f.Moot.By == core.EntrySuperseded
				})
				started := slices.ContainsFunc(effects[0], func(f workflow.Effect) bool { return f.Kind == workflow.EffectOweTask && f.Owe.Place == 2 })
				if len(states[0].AgentWaiters) != 0 || mooted != taken || started == taken {
					t.Fatalf("agent available with a taken report %t: wait %+v, effects %+v", taken, states[0].AgentWaiters, effects[0])
				}
			}})
	}
	for _, state := range []workflow.TaskState{workflow.TaskRunning, workflow.TaskPassed} {
		s := start(1, impl, step(workflow.Tester, workflow.Testing, false))
		s.Tasks[0].State, s.Tasks[0].Wait = state, workflow.WaitJoin
		s.Rows = []workflow.Row{{Task: "a", Place: 1, Role: impl.Role, Claim: impl.Claim, Commit: "h2", Completed: 1}}
		cases = append(cases, stepCase{name: "own_matching_pull_request_" + string(state), start: s,
			events: []workflow.Event{workflow.NewPullRequest(300, workflow.PullRequestEvent{Task: "a", Tells: true, PullRequest: pull("h2")})},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				if state == workflow.TaskPassed {
					if states[0].Tasks[0].At != 1 || len(effects[0]) != 0 {
						t.Fatalf("the passed task advanced: %+v, effects %+v", states[0].Tasks[0], effects[0])
					}
				} else if states[0].Tasks[0].At != 2 || !slices.ContainsFunc(effects[0], func(e workflow.Effect) bool {
					return e.Kind == workflow.EffectOweTask && e.Owe.Place == 2
				}) {
					t.Fatalf("the running task did not advance and owe its tester: task %+v, effects %+v", states[0].Tasks[0], effects[0])
				}
			}})
	}
	for _, tc := range []struct {
		name     string
		phase    workflow.Phase
		together bool
	}{
		{name: "joined_acceptance_retires_retained_starts", phase: workflow.Accepting, together: true},
		{name: "serial_acceptance_keeps_unrelated_starts", phase: workflow.Accepting},
		{name: "joined_worker_replaces_retained_starts", phase: workflow.Testing, together: true},
	} {
		const tail, place = "tail", 2
		s := start(1, step(workflow.Tester, workflow.Testing, false), step(tail, tc.phase, tc.together))
		s.LastEffect, s.RunningAgentsKnown = 2, true
		s.Tasks[0].GroupTaken = []int64{1, place}
		tailClaim := genClaim(tail)
		s.Rows = []workflow.Row{
			{Task: "a", Place: 1, Role: workflow.Tester, Claim: genClaim(workflow.Tester), Commit: "h2", Completed: 1},
			{Task: "a", Place: place, Role: tail, Claim: tailClaim, Commit: "old", Completed: 1},
		}
		old := workflow.Owed{Task: "a", Place: place, Role: tail, Claim: tailClaim, Effect: 2, Entry: 1}
		s.Owed = []workflow.Owed{old}
		s.AgentWaiters = []workflow.AgentWaiter{{Task: "a", Place: place, Role: tail, Claim: tailClaim, Agent: tail, ClaimAgent: tailClaim,
			Generation: s.Generation, Since: 1, Episode: 1,
			Start: workflow.Owe{Task: "a", Place: place, Role: tail, Claim: tailClaim, Phase: tc.phase}}}
		cases = append(cases, stepCase{name: tc.name, start: s,
			events: []workflow.Event{workflow.NewPullRequest(300, workflow.PullRequestEvent{Task: "a", PullRequest: pull("h2")})},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				after := states[0]
				if !tc.together {
					if len(effects[0]) != 0 || !slices.Contains(after.Owed, old) || len(after.AgentWaiters) != 1 {
						t.Fatalf("serial control changed retained starts: %+v %+v", after.Owed, effects[0])
					}
					return
				}
				mooted := 0
				for _, e := range effects[0] {
					if e.Kind == workflow.EffectMoot && e.Moot.By == core.EntrySuperseded && (e.Moot.Episode == 1 || e.Moot.Episode == 2) {
						mooted++
					}
				}
				owner := slices.ContainsFunc(effects[0], func(e workflow.Effect) bool {
					return e.Kind == workflow.EffectNotice && e.Notice.Kind == workflow.NoticeOwnerStepStart && e.Notice.Place == place
				})
				if mooted != 2 || len(after.AgentWaiters) != 0 || slices.Contains(after.Owed, old) ||
					(tc.phase == workflow.Accepting && (len(after.Owed) != 0 || !owner)) ||
					(tc.phase == workflow.Testing && (len(after.Owed) != 1 || owner)) {
					t.Fatalf("retained starts were not replaced as required: owes %+v, effects %+v", after.Owed, effects[0])
				}
			}})
	}
	retry := s6Witness(3)
	retry.Runs = retry.Runs[:2]
	retry.RunningAgentsKnown = true
	retry.Tasks[0].Line[3].Together = true
	cases = append(cases, stepCase{
		name: "fresh_retry_enters_both_joined_members", start: retry,
		events: []workflow.Event{workflow.NewRetry(200, workflow.Retry{Task: "a", Role: workflow.Tester, Claim: "t", Fresh: true})},
		check: func(t *testing.T, _ []workflow.State, effects [][]workflow.Effect) {
			var places []int64
			for _, e := range effects[0] {
				if e.Kind == workflow.EffectOweTask && e.Owe.Fresh && e.Owe.Entry == 1 {
					places = append(places, e.Owe.Place)
				}
			}
			if !slices.Equal(places, []int64{3, 4}) {
				t.Fatalf("fresh joined retry did not owe both new workers: %+v", effects[0])
			}
		},
	})

	back := s6Witness(4)
	back.Tasks[0].Line[3].Together = true
	back.OpenRuns = []workflow.OpenRun{{Task: "a", Place: 4, Role: workflow.Reviewer, Claim: "v", Entry: 1, Generation: 3}}
	back.Rows = []workflow.Row{{Task: "a", Place: 4, Role: workflow.Reviewer, Claim: "v"}}
	cases = append(cases, stepCase{
		name: "backward_ends_the_named_run_before_joined_reentry", start: back,
		events: []workflow.Event{workflow.NewBackward(200, workflow.Backward{Task: "a", Role: workflow.Reviewer,
			To: workflow.Testing, ReturnTo: 3, Reason: "run the test again", By: "v", Entry: 1})},
		check: func(t *testing.T, _ []workflow.State, effects [][]workflow.Effect) {
			end := slices.IndexFunc(effects[0], func(e workflow.Effect) bool {
				return e.Kind == workflow.EffectEndStep && e.Step.Task == "a" && e.Step.Place == 4 &&
					e.Step.Entry == 1 && e.Step.Generation == 3 && e.Step.Result == workflow.ResultFailed
			})
			start := slices.IndexFunc(effects[0], func(e workflow.Effect) bool {
				return e.Kind == workflow.EffectOweTask && e.Owe.Place == 3
			})
			if end < 0 || start <= end {
				t.Fatalf("the named failed run did not end before the new start: %+v", effects[0])
			}
		},
	})

	for _, waiting := range []bool{false, true} {
		s := back
		s.Tasks = slices.Clone(back.Tasks)
		s.Tasks[0].At = 3
		name := "loss_reowes_the_free_joined_suffix"
		if waiting {
			name = "loss_keeps_the_joined_suffixs_owned_wait"
			s.AgentWaiters = []workflow.AgentWaiter{{Task: "a", Place: 4, Role: workflow.Reviewer,
				Claim: "v", ClaimAgent: "v", Generation: 3, Episode: 1,
				Start: workflow.Owe{Task: "a", Place: 4, Role: workflow.Reviewer, Claim: "v", Phase: workflow.Reviewing}}}
			s.LastEffect = 1
		}
		cases = append(cases, stepCase{
			name: name, start: s,
			events: []workflow.Event{workflow.NewWorkerLost(200, workflow.WorkerLost{Claim: "v", Role: workflow.Reviewer, Limit: 3})},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				if waiting {
					if len(effects[0]) != 0 || len(states[0].LostWorkers) != 0 {
						t.Fatalf("loss restarted a held member: %+v", effects[0])
					}
					return
				}
				wantKinds(t, "loss of the unreported suffix", effects[0], workflow.EffectOweEntry, workflow.EffectOpen)
				if e := effects[0][0].Owe; e.Place != 4 || e.Entry != 1 || e.Claim != "v" {
					t.Fatalf("loss re-owed the wrong member: %+v", e)
				}
			},
		})
	}
	for _, tc := range []struct {
		name                            string
		ownerLeads, testerFirst, pushes bool
	}{
		{name: "joined_owner_signs_before_the_tester"},
		{name: "joined_owner_signs_after_the_tester", ownerLeads: true, testerFirst: true},
		{name: "joined_owner_signs_again_on_the_new_head", pushes: true},
	} {
		tester := step(workflow.Tester, workflow.Testing, tc.ownerLeads)
		owner := step(workflow.Architect, workflow.Accepting, !tc.ownerLeads)
		owner.Owner = true
		members := []workflow.LineStep{tester, owner}
		testerPlace, ownerPlace := int64(2), int64(3)
		if tc.ownerLeads {
			members[0], members[1] = members[1], members[0]
			testerPlace, ownerPlace = ownerPlace, testerPlace
		}
		s := start(2, impl, members[0], members[1], step(workflow.Merger, workflow.Merging, false))
		s.Runs = []workflow.Run{caseRun("a", testerPlace, tester.Role, 1), caseRun("a", ownerPlace, owner.Role, 0)}
		report := caseReport("same-head-test", tester.Role, 1, workflow.VerdictPass, "passed", "{}")
		events := []workflow.Event{workflow.NewSignOff(200, "a"), workflow.NewReport(300, report)}
		first := ownerPlace
		if tc.testerFirst {
			first = testerPlace
			events = []workflow.Event{workflow.NewReport(200, report), workflow.NewSignOff(300, "a")}
		}
		if tc.pushes {
			report.Commit = "h3"
			events = []workflow.Event{events[0],
				workflow.NewPullRequest(250, workflow.PullRequestEvent{Task: "a", PullRequest: pull("h3")}),
				workflow.NewReport(300, report), workflow.NewSignOff(400, "a")}
		}
		cases = append(cases, stepCase{
			name: tc.name, start: s, events: events,
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				if got := states[0].Tasks[0]; got.At != 2 || !slices.Equal(got.GroupTaken, []int64{first}) {
					t.Fatalf("first report moved the group or took the wrong place: %+v, effects %+v", got, effects[0])
				}
				if tc.pushes {
					if got := states[2].Tasks[0]; got.At != 2 || !slices.Equal(got.GroupTaken, []int64{testerPlace}) {
						t.Fatalf("the old sign-off stood on the new head: %+v, effects %+v", got, effects[2])
					}
					if !slices.ContainsFunc(effects[2], func(e workflow.Effect) bool {
						return e.Kind == workflow.EffectNotice && e.Notice.Kind == workflow.NoticeOwnerStepStart && e.Notice.Place == ownerPlace
					}) {
						t.Fatalf("the new head did not request another sign-off: %+v", effects[2])
					}
				}
				last := len(states) - 1
				if got := states[last].Tasks[0]; got.At != 4 || len(got.GroupTaken) != 0 {
					t.Fatalf("matching reports did not move the group as one: %+v, effects %+v", got, effects[last])
				}
				if !slices.ContainsFunc(effects[last], func(e workflow.Effect) bool {
					o := e.Owe
					return e.Kind == workflow.EffectOweTask && o.Place == 4 && o.Accepted == 2 &&
						len(o.GroupReports) == 2 && o.GroupReports[0].Place == 2 && o.GroupReports[1].Place == 3 &&
						o.GroupReports[0].Head == report.Commit && o.GroupReports[1].Head == report.Commit
				}) {
					t.Fatalf("the merger's start did not name the carried member and both reports: %+v", effects[last])
				}
			},
		})
	}
	return cases
}

// TestPostCutRetainedKeysAgreeWithLean takes the held-key cases from the native
// retained_key_handoff_test.go and checks the executable copy on the same events.
func TestPostCutRetainedKeysAgreeWithLean(t *testing.T) {
	t.Parallel()
	requireLean(t)
	const obsoleteRole = "former-reviewer"
	for _, wait := range []string{workflow.WaitAttestation, workflow.WaitVerifying} {
		for _, tc := range []struct {
			name       string
			headClaim  string
			oweRole    string
			taken      bool
			starts     []int64
			withdrawal string
			kind       string
		}{
			{name: "obsolete head claim", headClaim: "former-claim", starts: []int64{1, 2}, withdrawal: "L-7/a/1/tester/agent-wait", kind: "start"},
			{name: "matching head claim", headClaim: "t", starts: []int64{2}},
			{name: "obsolete sibling role", oweRole: obsoleteRole, starts: []int64{1, 2}, withdrawal: "L-7/a/2/former-reviewer/1", kind: workflow.ObligationStep},
			{name: "matching sibling role", oweRole: workflow.Reviewer, starts: []int64{1, 2}, withdrawal: "L-7/a/2/reviewer/1", kind: workflow.ObligationStep},
			{name: "already taken sibling", taken: true},
		} {
			t.Run(wait+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				s := workflow.State{Issue: "L-7", Generation: 3, LastEffect: 5, RunningAgentsKnown: true,
					Tasks: []workflow.Task{{ID: "a", At: 1, State: workflow.TaskRunning, Wait: wait,
						Line: []workflow.LineStep{
							{Role: workflow.Tester, Phase: workflow.Testing, Claim: "t", Agent: "x"},
							{Role: workflow.Reviewer, Phase: workflow.Reviewing, Claim: "r", Agent: "y", Together: true},
						}}}}
				if tc.headClaim != "" {
					s.AgentWaiters = []workflow.AgentWaiter{{Generation: 3, Task: "a", Place: 1,
						Role: workflow.Tester, Claim: tc.headClaim, Agent: "x", ClaimAgent: tc.headClaim,
						Since: 199, Episode: 5, Start: workflow.Owe{Task: "a", Place: 1, Role: workflow.Tester,
							Phase: workflow.Testing, Claim: tc.headClaim}}}
				}
				if tc.oweRole != "" {
					s.Owed = []workflow.Owed{{Task: "a", Place: 2, Role: tc.oweRole, Claim: "r", Entry: 1, Effect: 5}}
				}
				if tc.taken {
					s.Tasks[0].GroupTaken = []int64{2}
					s.Owed = []workflow.Owed{{Task: "a", Place: 1, Role: workflow.Planner, Claim: "p", Entry: 7, Effect: 4}}
				}
				events := []workflow.Event{workflow.NewAwaitAgent(200,
					workflow.Owe{Task: "a", Place: 1, Role: workflow.Tester, Phase: workflow.Testing, Claim: "t"})}
				states, effects := goAnswers(s, events)
				var starts []int64
				var withdrawn []core.Moot
				for _, e := range effects[0] {
					switch e.Kind {
					case workflow.EffectOweTask:
						starts = append(starts, e.Owe.Place)
					case workflow.EffectMoot:
						withdrawn = append(withdrawn, e.Moot)
					}
				}
				var want []core.Moot
				if tc.withdrawal != "" {
					want = []core.Moot{{Kind: tc.kind, Subject: tc.withdrawal, Episode: 5, By: core.EntrySuperseded}}
				}
				if !slices.Equal(starts, tc.starts) || !slices.Equal(withdrawn, want) ||
					(len(want) != 0 && effects[0][0].Kind != workflow.EffectMoot) {
					t.Fatalf("native hand-off starts %v, moots %v, state %+v; want starts %v, moots %v", starts, withdrawn, states[0], tc.starts, want)
				}
				if diff, err := compareWithLean(leancopy.Copy, goWorkflow, s, events, nil); err != nil || diff != nil {
					t.Fatalf("retained-key hand-off differs between Go and Lean: %v %v", diff, err)
				}
			})
		}
	}
}

var mergedCaseRules = leanlink.NewTheorems("../../lean", "Cores.Workflow.CaseRules", "Workflow.CaseRules.scopeTask_memberView_named")

func TestLean_CaseRules_scopeTask_memberView_named(t *testing.T) {
	mergedCaseRules.Check(t, "Workflow.CaseRules.scopeTask_memberView_named")
}

var takenMemberWait = leanlink.NewTheorems("../../lean", "Cores.Workflow.JoinRules",
	"Workflow.JoinRules.TakenMemberWait.serial_control", "Workflow.JoinRules.TakenMemberWait.taken_refutes",
	"Workflow.JoinRules.TakenMemberWait.untaken_control")

func TestLean_TakenMemberWait_serial_control(t *testing.T) {
	takenMemberWait.Check(t, "Workflow.JoinRules.TakenMemberWait.serial_control")
}

func TestLean_TakenMemberWait_taken_refutes(t *testing.T) {
	takenMemberWait.Check(t, "Workflow.JoinRules.TakenMemberWait.taken_refutes")
}

func TestLean_TakenMemberWait_untaken_control(t *testing.T) {
	takenMemberWait.Check(t, "Workflow.JoinRules.TakenMemberWait.untaken_control")
}

var retirementCauses = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.GroupEntryRetirement",
	"Workflow.Witnesses.GroupEntryRetirement.AwaitCause.duplicate_await_control",
	"Workflow.Witnesses.GroupEntryRetirement.AwaitCause.synthetic_return",
	"Workflow.Witnesses.GroupEntryRetirement.Budget.named_runs_exhaust_old_bound",
	"Workflow.Witnesses.GroupEntryRetirement.Budget.no_old_runs_control",
	"Workflow.Witnesses.GroupEntryRetirement.BusyMootCause.different_role_witness",
	"Workflow.Witnesses.GroupEntryRetirement.BusyMootCause.same_role_and_serial_control")

func TestLean_Retirement_duplicate_await_control(t *testing.T) {
	retirementCauses.Check(t, "Workflow.Witnesses.GroupEntryRetirement.AwaitCause.duplicate_await_control")
}

func TestLean_Retirement_synthetic_return(t *testing.T) {
	retirementCauses.Check(t, "Workflow.Witnesses.GroupEntryRetirement.AwaitCause.synthetic_return")
}

func TestLean_Retirement_named_runs_exhaust_old_bound(t *testing.T) {
	retirementCauses.Check(t, "Workflow.Witnesses.GroupEntryRetirement.Budget.named_runs_exhaust_old_bound")
}

func TestLean_Retirement_no_old_runs_control(t *testing.T) {
	retirementCauses.Check(t, "Workflow.Witnesses.GroupEntryRetirement.Budget.no_old_runs_control")
}

func TestLean_Retirement_different_role_witness(t *testing.T) {
	retirementCauses.Check(t, "Workflow.Witnesses.GroupEntryRetirement.BusyMootCause.different_role_witness")
}

func TestLean_Retirement_same_role_and_serial_control(t *testing.T) {
	retirementCauses.Check(t, "Workflow.Witnesses.GroupEntryRetirement.BusyMootCause.same_role_and_serial_control")
}

var settleKeptPrior = leanlink.NewTheorems("../../lean", "Cores.Workflow.Witnesses.SettleKept",
	"Workflow.Witnesses.SettleKept.prior_entry", "Workflow.Witnesses.SettleKept.prior_settle")

func TestLean_SettleKept_prior_entry(t *testing.T) {
	settleKeptPrior.Check(t, "Workflow.Witnesses.SettleKept.prior_entry")
}

func TestLean_SettleKept_prior_settle(t *testing.T) {
	settleKeptPrior.Check(t, "Workflow.Witnesses.SettleKept.prior_settle")
}
