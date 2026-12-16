package workflow

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

const (
	cCoder    = "LEG-7/coder"
	cFixer    = "LEG-7/fixer"
	cOutliner = "LEG-7/outliner"
)

// TestNoDeadEnd walks the cases where a failed step once stopped its task. No step ends in a stop:
// a failed step with no step of the type implementation before it runs again itself, a counted
// return; a failure of an attesting step that no return can take back records a defect of the issue
// and the task goes on.
func TestNoDeadEnd(t *testing.T) {
	t.Parallel()
	for _, c := range noDeadEndSequences() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := c.start
			for i, st := range c.steps {
				given := clone(s)
				got, effects := Step(s, st.event)
				if !reflect.DeepEqual(s, given) {
					t.Fatalf("event %d (%s) changed the state Step was given; this case catches: %s", i+1, st.event.Kind, c.control)
				}
				if !reflect.DeepEqual(got, st.state) {
					t.Errorf("after event %d (%s) the state is\n%s\nwant\n%s\nthis case catches: %s", i+1, st.event.Kind, encoded(got), encoded(st.state), c.control)
				}
				if !reflect.DeepEqual(effects, st.effects) {
					t.Errorf("event %d (%s) emitted\n%s\nwant\n%s\nthis case catches: %s", i+1, st.event.Kind, encoded(effects), encoded(st.effects), c.control)
				}
				s = st.state
			}
		})
	}
}

// An attester's failure that names only done inputs has no decided behaviour yet, so this test is
// skipped and nothing in the core was changed for it (Main, 2026-12-16, after CHECK's corrected
// copy: head-failed-lean a70c6d37, Step.lean:302 and :316-324). Today the Go waits: returnAttested
// (attest.go:693) claims the failure because it failed an input, holds the task in its attestation
// wait and returns nothing, since a done input is no passed input (attest.go:714); the same step's
// settle then rejoins the attester (rejoinAttester), so it runs again from its first attesting
// place. The copy says the same. The two candidate behaviours Main chooses between are: the
// failure falls to returnPlace, so the attester's own step runs again at once, which is what the
// case below states; or the wait stays as it is and a prompt rule carries the rest. Run it with
// -run to see what the core does today.
func TestAnAttestersFailureOfDoneInputsOnly(t *testing.T) {
	t.Parallel()
	t.Skip("Main has not ruled on what a failure of done inputs alone does (INFRA-3570, 2026-12-16)")
	failA := cReport(func(r *Report) { cFail(r); r.FailedTasks = []string{"a"} })
	start := doneInputs()
	want := with(doneInputs(), func(s *State) {
		s.Applied = []Applied{{Key: "c-fail", Report: failBody}}
		s.Rows = []Row{{Task: "c", Place: 1, Role: Tester, Claim: cTester}}
		s.MovedAt = 200
		s.Evidence = []Attestation{evidenceOfC("a", "a1", VerdictFail), evidenceOfC("b", "b1", VerdictPass)}
		s.Tasks[2].JoinedHead, s.Tasks[2].JoinedInputs = "c1", bothInputs
		s.Tasks[2].Pass, s.Tasks[2].Rounds = 1, 1
		s.Runs = append(s.Runs, Run{Task: "c", Place: 1, Role: Tester, Claim: cTester, Entry: 2, MovedBack: true, Given: true})
		s.Owed = []Owed{{Effect: 1, Claim: cTester, Task: "c", Place: 1, Role: Tester, Entry: 2}}
		s.LastEffect = 4
	})
	got, effects := Step(start, NewReport(200, failA))
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the state is\n%s\nwant\n%s", encoded(got), encoded(want))
	}
	if n := len(effects); n != 4 {
		t.Errorf("the failure emitted %d effects, want the 4 of a return to its own place", n)
	}
}

// firstStep is task b of LEG-7 whose first step, before its implementer, runs as step with role on
// claim, of the type typ ("" for none).
func firstStep(role, claim, typ string) State {
	return with(auditing(), func(s *State) {
		s.Tasks[0].Line[0] = LineStep{Phase: StepPhase, Role: role, Claim: claim, Implements: typ == TypeImplementation, Type: typ}
		s.Runs = []Run{{Task: "b", Place: 1, Role: role, Claim: claim, Entry: 1, Given: true}}
	})
}

// fixing is task b whose first step is a fix: the deployment's coder, a step of the type
// implementation, with no step of that type before it.
func fixing() State { return firstStep("coder", cCoder, TypeImplementation) }

// planning is task b whose first step is the deployment's outliner, a step of the type planning.
func planning() State { return firstStep("outliner", cOutliner, TypePlanning) }

// failsAt1 is role's failure on claim of task b's step 1 at h2, under key, naming no step to return to.
func failsAt1(key, role, claim, summary string) Report {
	return Report{Key: key, Claim: claim, Role: role, Task: "b", Generation: 3, Serving: 3, Entry: 1,
		Commit: "h2", Verdict: VerdictFail, Summary: summary}
}

// againAt1 is start once role's failure at 200, under key, ran task b's step 1 again: its entry 2
// given, moved back, owed by effect owed, the return counted, last the last effect.
func againAt1(start State, key, role, claim string, owed, last core.EffectID) State {
	return with(start, func(s *State) {
		s.Applied = []Applied{{Key: key}}
		s.Rows = []Row{{Task: "b", Place: 1, Role: role, Claim: claim}}
		s.MovedAt = 200
		s.Tasks[0].Pass, s.Tasks[0].Rounds = 1, 1
		s.Runs = append(s.Runs, Run{Task: "b", Place: 1, Role: role, Claim: claim, Entry: 2, MovedBack: true, Given: true})
		s.Owed = append(s.Owed, Owed{Effect: owed, Claim: claim, Task: "b", Place: 1, Role: role, Entry: 2})
		s.LastEffect = last
	})
}

// againAt1Owed is the run of task b's step 1 again from effect id: role's task of entry 2 owed on
// claim with its open, carrying the failure, and the owner told the step finished.
func againAt1Owed(role, claim, summary string, id core.EffectID) []Effect {
	return []Effect{
		{ID: id, Kind: EffectOweTask, Owe: Owe{Claim: claim, Role: role, Task: "b", Place: 1, Phase: StepPhase, Entry: 2, MovedBack: true,
			Report: Handoff{Role: role, Head: "h2", Verdict: VerdictFail, Summary: summary}}},
		openStep(id+1, fmt.Sprintf("LEG-7/b/1/%s/2", role), int64(id)),
		finished(id+2, "b", 1, role, StepPhase, summary, VerdictFail),
	}
}

// againAt1End is the end of role's run of task b's step 1, entry 1, failed, returning to step 1.
func againAt1End(id core.EffectID, role, claim string) Effect {
	return stepEnd(id, StepRecord{Task: "b", Place: 1, Role: role, Claim: claim, Entry: 1, Result: ResultFailed, ReturnedTo: 1, Commit: "h2"})
}

// capTells is what a counted return of task b that reaches review_round_cap=1 posts and tells from
// effect id: the cap's message, the owner told pr-blocked, and role's agent on claim prompted, the
// prompt naming who revises the plan (remedy).
func capTells(id core.EffectID, role, claim, remedy string) []Effect {
	message := "Issue reached review_round_cap=1: 1 rounds counted, 0 conflict rounds not counted. " +
		"Legion prompted the " + role + " of task b to revise the plan and finish it together on Envoy, in place of another review round."
	return []Effect{
		{ID: id, Kind: EffectPost, Message: Message{Body: message + " Task: b."}},
		{ID: id + 1, Kind: EffectNotice, Notice: Notice{To: owner, Kind: NoticePullRequestBlocked, Task: "b", Place: 1,
			Why: "task b: " + message + " " + stalledWorkWords}},
		{ID: id + 2, Kind: EffectTell, Tell: Tell{Claim: claim, Role: role, Task: "b",
			Why: "Task b of LEG-7 reached review_round_cap=1 with 1 counted review rounds. Legion prompts each agent of the task's planning, implementation, testing and review steps: " +
				"the " + role + " at `notifications.role." + claim + "`. " + remedy + " This prompt moves no phase and holds no step."}},
	}
}

// noPlannerPrompt is the remedy a cap's prompt names for a task with no planning step, whose one
// prompted agent is role.
func noPlannerPrompt(role string) string {
	return "The task has no planner step, so the architect, who writes its plan, takes the planner's part. " +
		"The architect writes a revised plan that applies its choice of remedy and answers every finding. " +
		"Then the " + role + " finishes it on Envoy, in place of another review round."
}

// refixing is task b with two fixes before its implementer: the coder at step 1 passed, and the
// fixer, a second step of the type implementation, runs step 2.
func refixing() State {
	return with(fixing(), func(s *State) {
		s.Tasks[0].Line = []LineStep{
			{Phase: StepPhase, Role: "coder", Claim: cCoder, Implements: true, Type: TypeImplementation},
			{Phase: StepPhase, Role: "fixer", Claim: cFixer, Implements: true, Type: TypeImplementation},
			{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true},
		}
		s.Tasks[0].At = 2
		s.Runs = append(s.Runs, Run{Task: "b", Place: 2, Role: "fixer", Claim: cFixer, Entry: 1, Given: true})
		s.Rows = []Row{{Task: "b", Place: 1, Role: "coder", Claim: cCoder, Commit: "h1", Verdict: VerdictPass, Summary: "coded", Completed: 100}}
	})
}

// unattested is attesting on a run that does not attest: task c, which implements nothing, runs an
// attesting step whose run attests no input.
func unattested() State {
	return with(attesting(), func(s *State) { s.Attests = false })
}

// unattesting is attesting with task c's step one that attests nothing, and c's join current.
func unattesting() State {
	return with(attesting(), func(s *State) {
		s.Tasks[2].Line[0].Attests = false
		s.Tasks[2].JoinedHead, s.Tasks[2].JoinedInputs = "c1", bothInputs
	})
}

// doneInputs is attesting with both of task c's inputs done.
func doneInputs() State {
	return with(attesting(), func(s *State) { s.Tasks[0].State, s.Tasks[1].State = TaskDone, TaskDone })
}

// reviewingFirst is task a of LEG-7 whose first step is the reviewer's, before its implementer: the
// reviewer's row holds a request for changes of head h2.
func reviewingFirst() State {
	return with(atTesting(), func(s *State) {
		s.Tasks[0].Line = []LineStep{
			{Phase: Reviewing, Role: Reviewer, Claim: cReviewer, Type: TypeReview},
			{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true},
		}
		s.Tasks[0].At = 1
		s.Runs = []Run{run(1, Reviewer, cReviewer, 1)}
		s.Rows = []Row{{Task: "a", Place: 1, Role: Reviewer, Decision: ReviewDecision{State: DecisionChangesRequested, Head: "h2", Body: "fix it"}}}
		s.PullRequest.Repo, s.PullRequest.Number, s.PullRequest.MergeState = "o/r", 7, MergeStateClean
	})
}

func noDeadEndSequences() []sequence {
	fixFails := failsAt1("coder-fail", "coder", cCoder, "fix fails")
	planFails := failsAt1("outliner-fail", "outliner", cOutliner, "plan fails")
	fixCapped := with(fixing(), func(s *State) { s.RoundCap = 1 })
	planCapped := with(planning(), func(s *State) { s.RoundCap = 1 })
	fixerFails := Report{Key: "fixer-fail", Claim: cFixer, Role: "fixer", Task: "b", Generation: 3, Serving: 3, Entry: 1,
		Commit: "h2", Verdict: VerdictFail, Summary: "fix fails"}
	unattestedFail := cReport(cFail)
	unattestedFail.Read = AttestationRead{}
	auditingOwed := with(auditing(), func(s *State) {
		s.Owed = []Owed{{Effect: 1, Claim: cImplementer, Task: "b", Place: 2, Role: Implementer, Entry: 1}}
		s.LastEffect = 1
	})

	return []sequence{
		{
			name: "a failed first step of the type planning with no step of the type implementation before it runs again itself, a counted return",
			control: "the failure looks for a step of the type implementation before it and stops its task; or the step does not run again; " +
				"or the return is not counted",
			start: planning(),
			steps: []step{{NewReport(200, planFails), againAt1(planning(), "outliner-fail", "outliner", cOutliner, 1, 4),
				append(againAt1Owed("outliner", cOutliner, "plan fails", 1), againAt1End(4, "outliner", cOutliner))}},
		},
		{
			name:    "a failed first step's run again that reaches the round cap tells the owner, as the other counted returns do",
			control: "the run again counts no round, so the cap never tells the owner",
			start:   planCapped,
			steps: []step{{NewReport(200, planFails), with(againAt1(planCapped, "outliner-fail", "outliner", cOutliner, 1, 7), func(s *State) { s.Tasks[0].CapTold = 1 }),
				append(append(againAt1Owed("outliner", cOutliner, "plan fails", 1), capTells(4, "outliner", cOutliner,
					"The architect gives its choice of remedy to the outliner. With it, the outliner writes a revised plan that answers every finding. "+
						"Then the agents of the task's implementation, testing and review steps finish it together on Envoy, in place of another review round.")...),
					againAt1End(7, "outliner", cOutliner))}},
		},
		{
			name:    "a failed fix that names no step, with no step of the type implementation before it, returns to itself, a counted return",
			control: "a fix's failure looks for a step before it and stops its task; or the return is not counted",
			start:   fixing(),
			steps: []step{{NewReport(200, fixFails), againAt1(fixing(), "coder-fail", "coder", cCoder, 1, 4),
				append(againAt1Owed("coder", cCoder, "fix fails", 1), againAt1End(4, "coder", cCoder))}},
		},
		{
			name:    "a failed fix's return to itself that reaches the round cap tells the owner, as the other counted returns do",
			control: "a fix's return to itself counts no round, so the cap never tells the owner",
			start:   fixCapped,
			steps: []step{{NewReport(200, fixFails), with(againAt1(fixCapped, "coder-fail", "coder", cCoder, 1, 7), func(s *State) { s.Tasks[0].CapTold = 1 }),
				append(append(againAt1Owed("coder", cCoder, "fix fails", 1), capTells(4, "coder", cCoder, noPlannerPrompt("coder"))...),
					againAt1End(7, "coder", cCoder))}},
		},
		{
			name:    "a failed fix with a step of the type implementation before it returns there, as any failed step does, and counts no round",
			control: "every failed fix returns to itself",
			start:   refixing(),
			steps: []step{{NewReport(200, fixerFails), with(refixing(), func(s *State) {
				s.Applied = []Applied{{Key: "fixer-fail"}}
				s.Rows = []Row{{Task: "b", Place: 1, Role: "coder", Claim: cCoder},
					{Task: "b", Place: 2, Role: "fixer", Claim: cFixer, Commit: "h2", Verdict: VerdictFail, Summary: "fix fails", Completed: 200}}
				s.MovedAt = 200
				s.Tasks[0].At, s.Tasks[0].Pass = 1, 1
				s.Runs = []Run{{Task: "b", Place: 1, Role: "coder", Claim: cCoder, Entry: 1, Given: true},
					{Task: "b", Place: 1, Role: "coder", Claim: cCoder, Entry: 2, MovedBack: true, Given: true},
					{Task: "b", Place: 2, Role: "fixer", Claim: cFixer, Entry: 1, Given: true}}
				s.Owed = []Owed{{Effect: 1, Claim: cCoder, Task: "b", Place: 1, Role: "coder", Entry: 2}}
				s.LastEffect = 4
			}), []Effect{
				{ID: 1, Kind: EffectOweTask, Owe: Owe{Claim: cCoder, Role: "coder", Task: "b", Place: 1, Phase: StepPhase, Entry: 2, MovedBack: true,
					Report: Handoff{Role: "fixer", Head: "h2", Verdict: VerdictFail, Summary: "fix fails"}}},
				openStep(2, "LEG-7/b/1/coder/2", 1),
				finished(3, "b", 2, "fixer", StepPhase, "fix fails", VerdictFail),
				stepEnd(4, StepRecord{Task: "b", Place: 2, Role: "fixer", Claim: cFixer, Entry: 1, Result: ResultFailed, ReturnedTo: 1, Commit: "h2"}),
			}}},
		},
		{
			name: "a failed first step with no type runs again itself; the same failure sent again changes nothing, and another report of the ended run is refused as stale",
			control: "the auditor's failure stops its task; or the step does not run again; or the retry is taken a second time; " +
				"or a report of the run the failure ended is taken as current",
			start: auditing(),
			steps: []step{
				{NewReport(200, auditorReport(VerdictFail)), againAt1(auditing(), "auditor-fail", "auditor", cAuditor, 1, 4),
					append(againAt1Owed("auditor", cAuditor, "audited", 1), againAt1End(4, "auditor", cAuditor))},
				{NewReport(300, auditorReport(VerdictFail)), againAt1(auditing(), "auditor-fail", "auditor", cAuditor, 1, 4), nil},
				{NewReport(400, func() Report { r := auditorReport(VerdictPass); r.Key = "auditor-late"; return r }()),
					with(againAt1(auditing(), "auditor-fail", "auditor", cAuditor, 1, 4), func(s *State) { s.LastEffect = 6 }), []Effect{
						{ID: 5, Kind: EffectOweEntry, Owe: Owe{Claim: cAuditor, Role: "auditor", Task: "b", Place: 1, Phase: StepPhase, Entry: 2, MovedBack: true, Resent: true}},
						refuse(6, 409, "HANDOFF_STALE_ENTRY", "LEG-7 handed the auditor phase step again: this completion is of entry 1, which is 1 behind the entry 2 the phase is on, "+
							"and this phase ends with no handoff record this role writes, so nothing this completion names says which entry's work it is; nothing was recorded. "+
							"End this turn without completing. The daemon has queued the task of the entry the phase is on to this claim, and it comes as your next prompt. "+
							"That task is work of its own: do what it asks at the head it names and complete it with a report of its own, never this completion's report, commit or verdict"),
					}},
			},
		},
		{
			name:    "a failed step that runs again supersedes only what is owed at its own place, as any return does",
			control: "the run again withdraws the task's owed tasks of other places, as the stop did",
			start:   auditingOwed,
			steps: []step{{NewReport(200, auditorReport(VerdictFail)), againAt1(auditingOwed, "auditor-fail", "auditor", cAuditor, 2, 5),
				append(againAt1Owed("auditor", cAuditor, "audited", 2), againAt1End(5, "auditor", cAuditor))}},
		},
		{
			name:    "a review's request for changes with no step of the type implementation before the reviewer runs the review again, one counted round",
			control: "the rejected round stops its task; or the review does not run again; or the round is counted twice",
			start:   reviewingFirst(),
			steps: []step{{NewReport(200, reviewerReport()), with(reviewingFirst(), func(s *State) {
				s.Applied = []Applied{{Key: "reviewer", Report: reviewBody}}
				s.Rows = []Row{{Task: "a", Place: 1, Role: Reviewer, Claim: cReviewer}}
				s.MovedAt = 200
				s.Tasks[0].Pass, s.Tasks[0].Rounds = 1, 1
				s.Runs = append(s.Runs, Run{Task: "a", Place: 1, Role: Reviewer, Claim: cReviewer, Entry: 2, MovedBack: true, Given: true})
				s.Owed = []Owed{{Effect: 1, Claim: cReviewer, Task: "a", Place: 1, Role: Reviewer, Entry: 2}}
				s.LastEffect = 4
			}), []Effect{
				{ID: 1, Kind: EffectOweTask, Owe: Owe{Claim: cReviewer, Role: Reviewer, Task: "a", Place: 1, Phase: Reviewing, Entry: 2, MovedBack: true,
					Report: reviewHandoff(), Reason: "fix it"}},
				openStep(2, "LEG-7/a/1/reviewer/2", 1),
				finished(3, "a", 1, Reviewer, Reviewing, "reviewed", ""),
				stepEnd(4, StepRecord{Task: "a", Place: 1, Role: Reviewer, Claim: cReviewer, Entry: 1, Result: ResultFailed, ReturnedTo: 1,
					Record: "rec-review", Commit: "h2"}),
			}}},
		},
		{
			name:    "a failed step that attests nothing, in a task that implements nothing, runs again itself and records no defect",
			control: "a step that attests nothing records a defect; or it stops its task; or it does not run again",
			start:   unattesting(),
			steps: []step{{NewReport(200, unattestedFail), with(unattesting(), func(s *State) {
				s.Applied = []Applied{{Key: "c-fail", Report: failBody}}
				s.Rows = []Row{{Task: "c", Place: 1, Role: Tester, Claim: cTester}}
				s.MovedAt = 200
				s.Tasks[0].State, s.Tasks[1].State = TaskDone, TaskDone
				s.Tasks[2].Pass, s.Tasks[2].Rounds = 1, 1
				s.Runs = append(s.Runs, Run{Task: "c", Place: 1, Role: Tester, Claim: cTester, Entry: 2, MovedBack: true, Given: true})
				s.Owed = []Owed{{Effect: 1, Claim: cTester, Task: "c", Place: 1, Role: Tester, Entry: 2}}
				s.LastEffect = 4
			}), []Effect{
				{ID: 1, Kind: EffectOweTask, Owe: Owe{Claim: cTester, Role: Tester, Task: "c", Place: 1, Phase: Testing, Entry: 2, MovedBack: true,
					Report: Handoff{Word: "test", Version: 1, Role: Tester, Session: "s-tester", Head: "c1", Verdict: VerdictFail, Summary: "tests fail", Body: failBody}}},
				openStep(2, "LEG-7/c/1/tester/2", 1),
				finished(3, "c", 1, Tester, Testing, "tests fail", VerdictFail),
				stepEnd(4, StepRecord{Task: "c", Place: 1, Role: Tester, Claim: cTester, Entry: 1, Result: ResultFailed, ReturnedTo: 1, Record: "rec-c", Commit: "c1"}),
			}}},
		},
		{
			name:    "a failed attesting step whose run attests no input, in a task that implements nothing, runs again itself",
			control: "the failure looks for a step of the type implementation and stops its task; or the task waits where it stands, or moves on",
			start:   unattested(),
			steps: []step{{NewReport(200, unattestedFail), with(unattested(), func(s *State) {
				s.Applied = []Applied{{Key: "c-fail", Report: failBody}}
				s.Rows = []Row{{Task: "c", Place: 1, Role: Tester, Claim: cTester}}
				s.MovedAt = 200
				s.Tasks[2].Pass, s.Tasks[2].Rounds = 1, 1
				s.Runs = append(s.Runs, Run{Task: "c", Place: 1, Role: Tester, Claim: cTester, Entry: 2, MovedBack: true, Given: true})
				s.Owed = []Owed{{Effect: 1, Claim: cTester, Task: "c", Place: 1, Role: Tester, Entry: 2}}
				s.LastEffect = 4
			}), []Effect{
				{ID: 1, Kind: EffectOweTask, Owe: Owe{Claim: cTester, Role: Tester, Task: "c", Place: 1, Phase: Testing, Entry: 2, MovedBack: true,
					Report: Handoff{Word: "test", Version: 1, Role: Tester, Session: "s-tester", Head: "c1", Verdict: VerdictFail, Summary: "tests fail", Body: failBody}}},
				openStep(2, "LEG-7/c/1/tester/2", 1),
				finished(3, "c", 1, Tester, Testing, "tests fail", VerdictFail),
				stepEnd(4, StepRecord{Task: "c", Place: 1, Role: Tester, Claim: cTester, Entry: 1, Result: ResultFailed, ReturnedTo: 1, Record: "rec-c", Commit: "c1"}),
			}}},
		},
	}
}
