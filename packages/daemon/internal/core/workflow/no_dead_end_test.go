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

// A failed step that attests its own task, with no step of the type implementation before it,
// returns nothing (R24), and the task goes on (R7): where the plan attests, task a's reviewer at its
// first step, before its implementer, requests changes, and its tester twin fails. a goes to step
// 2, entered not moved back with the fail's report and reason, its implementer's task owed there,
// no pass counted, and the failed run ends failed, returning nowhere; nothing is owed to the
// failed step's role again. The control is TestNoDeadEnd's "a review's request for changes with no
// step of the type implementation before the reviewer runs the review again", where the plan
// attests nothing. The fault it catches is returnWork without its goesOn branch, under which a
// stands at step 1 with Pass 1 and the reviewer's task owed again, moved back.
func TestAFailedStepThatAttestsItsOwnTaskWithNoImplementationBeforeItGoesOn(t *testing.T) {
	t.Parallel()
	testingFirst := with(atTesting(), func(s *State) {
		s.Tasks[0].Line = []LineStep{
			{Phase: Testing, Role: Tester, Claim: cTester, Type: TypeTesting},
			{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true},
		}
		s.Tasks[0].At = 1
		s.Runs = []Run{run(1, Tester, cTester, 1)}
		s.Rows = nil
	})
	testerFails := testerReport(func(r *Report) {
		r.Key, r.Verdict, r.Summary, r.Body = "tester-fail", VerdictFail, "tests fail", failBody
	})
	for _, c := range []struct {
		name   string
		start  State
		report Report
		role   string
		want   Handoff
		reason string
	}{
		{name: "a reviewer's request for changes", start: reviewingFirst(), report: reviewerReport(), role: Reviewer,
			want: reviewHandoff(), reason: "fix it"},
		{name: "a tester's fail", start: testingFirst, report: testerFails, role: Tester,
			want: testHandoff(VerdictFail, "tests fail", failBody)},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			start := with(c.start, func(s *State) { s.Attests, s.Tasks[0].Line[0].Attests = true, true })
			got, effects := Step(start, NewReport(200, c.report))
			if a := got.Tasks[0]; a.At != 2 || a.Pass != 0 || a.Wait != "" || a.State != TaskRunning {
				t.Fatalf("task a after its %s's fail = at %d, pass %d, wait %q, %s; want it running at step 2 with no pass counted",
					c.role, a.At, a.Pass, a.Wait, a.State)
			}
			var owes, ends []Effect
			for _, e := range effects {
				switch e.Kind {
				case EffectOweTask:
					owes = append(owes, e)
				case EffectEndStep:
					ends = append(ends, e)
				}
			}
			if len(owes) != 1 || owes[0].Owe.Role != Implementer || owes[0].Owe.Place != 2 || owes[0].Owe.Entry != 1 || owes[0].Owe.MovedBack ||
				!reflect.DeepEqual(owes[0].Owe.Report, c.want) || owes[0].Owe.Reason != c.reason {
				t.Fatalf("the %s's fail owed %s, want the implementer's one task at step 2, entry 1, not moved back, carrying %+v and reason %q",
					c.role, encoded(owes), c.want, c.reason)
			}
			if len(ends) != 1 || ends[0].Step.Role != c.role || ends[0].Step.Place != 1 || ends[0].Step.Result != ResultFailed || ends[0].Step.ReturnedTo != 0 {
				t.Fatalf("the %s's fail ended %s, want its run of step 1 ended failed, returning nowhere", c.role, encoded(ends))
			}
		})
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
// given, moved back, owed by effect owed, its Pass raised, last the last effect.
func againAt1(start State, key, role, claim string, owed, last core.EffectID) State {
	return with(start, func(s *State) {
		s.Applied = []Applied{{Key: key}}
		s.Rows = []Row{{Task: "b", Place: 1, Role: role, Claim: claim}}
		s.MovedAt = 200
		s.Tasks[0].Pass = 1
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
			name:    "a failed fix that names no step, with no step of the type implementation before it, returns to itself, a counted return",
			control: "a fix's failure looks for a step before it and stops its task; or the return is not counted",
			start:   fixing(),
			steps: []step{{NewReport(200, fixFails), againAt1(fixing(), "coder-fail", "coder", cCoder, 1, 4),
				append(againAt1Owed("coder", cCoder, "fix fails", 1), againAt1End(4, "coder", cCoder))}},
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
			name: "a failed first step with no type runs again itself, and another report of the ended run is refused as stale",
			control: "the auditor's failure stops its task; or the step does not run again; " +
				"or a report of the run the failure ended is taken as current",
			start: auditing(),
			steps: []step{
				{NewReport(200, auditorReport(VerdictFail)), againAt1(auditing(), "auditor-fail", "auditor", cAuditor, 1, 4),
					append(againAt1Owed("auditor", cAuditor, "audited", 1), againAt1End(4, "auditor", cAuditor))},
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
			name:    "a review's request for changes with no step of the type implementation before the reviewer runs the review again",
			control: "the rejected round stops its task; or the review does not run again",
			start:   reviewingFirst(),
			steps: []step{{NewReport(200, reviewerReport()), with(reviewingFirst(), func(s *State) {
				s.Applied = []Applied{{Key: "reviewer", Report: reviewBody}}
				s.Rows = []Row{{Task: "a", Place: 1, Role: Reviewer, Claim: cReviewer}}
				s.MovedAt = 200
				s.Tasks[0].Pass = 1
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
				s.Tasks[2].Pass = 1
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
				s.Tasks[2].Pass = 1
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
