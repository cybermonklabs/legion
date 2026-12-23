package workflow

import (
	"slices"
	"strings"
	"testing"
)

// A current failure that names a task whose work is already on main (onMain) stands (R7): the step
// takes the report as it is, its evidence names each task it failed, and the issue records a defect
// for each such task, which its next change carries; no return takes that work back. Where every
// task the failure names is on main, the failure holds no task: the step's own task goes on as after
// a pass. A failure that also names a task not on main returns that task as before. Each case runs
// with the on-main fact set on the tasks of on, and again without it, the control: the two differ in
// that field alone. The copy is Cores/Workflow (MergedNeverBack's MergedFailureStands).

// mfAttester is msNoFailed with no evidence of t's step yet: t tests a and c, which are done.
func mfAttester() State {
	s := msNoFailed(PullRequestOpen, PullRequestOpen)
	s.Evidence = nil
	return s
}

// mfHeld is t waiting for attestation at its tester, its line merging after it: its tester failed a,
// whose work is on main where the fact is set, and t's own read stands. u, which t does not read,
// is done where uDone holds, else running. marked says the failing row carries the mark the loader
// reads from the defect the failure recorded (entry 1, join attempt 1): unmarked, it is a failure
// that recorded none, as an older failure returned before its input merged.
func mfHeld(uDone, marked bool) State {
	s := msBase()
	s.PullRequest = msOwnPull(PullRequestOpen, "t", "t1")
	u := Task{ID: "u", Line: []LineStep{msImplStep("iu")}, At: 1, State: TaskRunning}
	if uDone {
		u = msDoneInput("u", "iu", "u1", "")
	}
	s.Tasks = []Task{msDoneInput("a", "ia", "a1", PullRequestOpen), u,
		{ID: "t", Line: []LineStep{msTestStep, msMergeStep}, At: 1, State: TaskRunning, Wait: WaitAttestation, Needs: []string{"a"},
			PassedHead: "t1", JoinedHead: "t1", JoinedInputs: []Input{{Key: "a", Head: "a1"}, {Key: "head:t", Head: "t1"}},
			ReadComparedKnown: true, ReadCompared: []Input{{Key: "a", Head: "a1"}}, JoinAttempt: 1, PullState: PullRequestOpen,
			PullHead: "t1"}}
	s.Runs = []Run{{Task: "a", Place: 1, Role: Implementer, Claim: "ia", Entry: 1, Given: true},
		{Task: "u", Place: 1, Role: Implementer, Claim: "iu", Entry: 1, Given: true},
		{Task: "t", Place: 1, Role: Tester, Claim: "t", Entry: 1, Given: true}}
	s.Rows = []Row{{Task: "t", Place: 1, Role: Tester, Claim: "t", Commit: "t1", Verdict: VerdictFail, Summary: "tests fail",
		Record: "rec-test", Completed: 200, FailedTasks: []string{"a"}}}
	if marked {
		s.Rows[0].MainFailureRecorded, s.Rows[0].MainFailureEntry, s.Rows[0].MainFailureAttempt = true, 1, 1
	}
	s.Evidence = []Attestation{{Task: "a", Attester: "t", Position: 1, Entry: 1, Attempt: 1, SourceHead: "a1", ReadHead: "t1",
		Verdict: VerdictFail, Report: "rec-test"}}
	return s
}

func ptrTo[T any](v T) *T { return &v }

func TestMergedFailureTable(t *testing.T) {
	t.Parallel()
	implTest := []LineStep{msImplStep("i"), msTestStep}
	implReview := []LineStep{msImplStep("i"), msReviewStep}
	for _, c := range []struct {
		name  string
		start State
		on    []string
		event Event
		// want is the dump with the fact, control the dump without it, or, where controlStart is
		// set, the dump of controlStart with the fact.
		want         []string
		control      []string
		controlStart *State
	}{
		// Astra's F3: t's tester fails a and c, both on main. The failure stands in t's evidence, a defect
		// is recorded for each, and t goes on as after a pass (here past its one step: passed, its own
		// head's read asked). The control returns both inputs.
		{name: "an_attesters_failure_naming_only_work_on_main_stands",
			start: mfAttester(), on: []string{"a", "c"}, event: NewReport(200, msTReport()),
			want: []string{"task a: at=1 state=done wait= pass=0 pull=open joinAttempt=0",
				"task c: at=1 state=done wait= pass=0 pull=open joinAttempt=0",
				"task t: at=1 state=passed wait= pass=0 pull=open joinAttempt=1",
				"evidence a<-t fail", "evidence c<-t fail",
				"effect record_defect", "effect record_defect", "effect notice",
				"effect end_step task=t result=failed returnedTo=0", "effect read_attestations"},
			control: []string{"task a: at=1 state=running wait= pass=1 pull=open joinAttempt=0",
				"task c: at=1 state=running wait= pass=1 pull=open joinAttempt=0",
				"task t: at=1 state=running wait=attestation pass=0 pull=open joinAttempt=1",
				"evidence a<-t fail", "evidence c<-t fail",
				"effect owe_task task=a place=1", "effect open", "effect owe_task task=c place=1", "effect open",
				"effect end_step task=t result=failed returnedTo=0"}},
		// The same failure where a's work is on main and c's is not: a's defect is recorded and a stays;
		// c returns, and t waits for it, as a failure of work not on main always did.
		{name: "a_failure_naming_work_on_main_and_work_not_on_main_returns_the_latter",
			start: mfAttester(), on: []string{"a"}, event: NewReport(200, msTReport()),
			want: []string{"task a: at=1 state=done wait= pass=0 pull=open joinAttempt=0",
				"task c: at=1 state=running wait= pass=1 pull=open joinAttempt=0",
				"task t: at=1 state=running wait=attestation pass=0 pull=open joinAttempt=1",
				"evidence a<-t fail", "evidence c<-t fail",
				"effect record_defect", "effect owe_task task=c place=1", "effect open",
				"effect end_step task=t result=failed returnedTo=0"},
			control: []string{"task a: at=1 state=running wait= pass=1 pull=open joinAttempt=0",
				"task c: at=1 state=running wait= pass=1 pull=open joinAttempt=0",
				"task t: at=1 state=running wait=attestation pass=0 pull=open joinAttempt=1",
				"evidence a<-t fail", "evidence c<-t fail",
				"effect owe_task task=a place=1", "effect open", "effect owe_task task=c place=1", "effect open",
				"effect end_step task=t result=failed returnedTo=0"}},
		// Astra's F3 for a task's own work: m's own tester fails m, whose work is on main. The failure
		// stands, m's defect is recorded, and m goes past its tester: passed, standing on main, since
		// its own tester's fail keeps it from done. The control returns m to its implementer.
		{name: "an_own_testers_failure_of_work_on_main_stands",
			start: msImplementing(PullRequestOpen, implTest, 2, Tester, "t", ReviewDecision{}, nil, true), on: []string{"m"},
			event: NewReport(200, msTesterReport("m", "m1", nil)),
			want: []string{"task m: at=2 state=passed wait= pass=0 pull=open joinAttempt=0",
				"evidence m<-m fail",
				"effect record_defect", "effect notice", "effect end_step task=m result=failed returnedTo=0"},
			control: []string{"task m: at=1 state=running wait= pass=1 pull=open joinAttempt=0",
				"evidence m<-m fail",
				"effect owe_task task=m place=1", "effect open", "effect notice",
				"effect end_step task=m result=failed returnedTo=1"}},
		// The same on a plan that does not attest: the tester's step names m itself.
		{name: "an_own_testers_failure_of_work_on_main_stands_without_attestation",
			start: msImplementing(PullRequestOpen, implTest, 2, Tester, "t", ReviewDecision{}, nil, false), on: []string{"m"},
			event: NewReport(200, msTesterReport("m", "m1", nil)),
			want: []string{"task m: at=2 state=done wait= pass=0 pull=open joinAttempt=0",
				"effect record_defect", "effect notice", "effect end_step task=m result=failed returnedTo=0"},
			control: []string{"task m: at=1 state=running wait= pass=1 pull=open joinAttempt=0",
				"effect owe_task task=m place=1", "effect open", "effect notice",
				"effect end_step task=m result=failed returnedTo=1"}},
		// m's own reviewer requests changes of m, whose work is on main: the request stands, m's defect
		// is recorded and m goes on; the control returns m.
		{name: "an_own_reviewers_request_for_changes_of_work_on_main_stands",
			start: msImplementing(PullRequestOpen, implReview, 2, Reviewer, "v", msDecision(DecisionChangesRequested, "m1"), nil, true),
			on:    []string{"m"}, event: NewReport(200, msReviewerReport("m", "m1", "rev-1")),
			want: []string{"task m: at=2 state=passed wait= pass=0 pull=open joinAttempt=0",
				"evidence m<-m fail",
				"effect record_defect", "effect notice", "effect end_step task=m result=failed returnedTo=0"},
			control: []string{"task m: at=1 state=running wait= pass=1 pull=open joinAttempt=0",
				"evidence m<-m fail",
				"effect owe_task task=m place=1", "effect open", "effect notice",
				"effect end_step task=m result=failed returnedTo=1"}},
		// t's failure of a, on main, recorded its defect and stands while u keeps t's merge gate shut: t
		// waits for attestation, and the settle does not join t again for that failure. The control is
		// the same fail with no recorded defect (the late-report case): the fact alone decides nothing,
		// and t is joined again.
		{name: "a_held_attester_whose_failure_named_only_work_on_main_is_not_joined_again",
			start: mfHeld(false, true), controlStart: ptrTo(mfHeld(false, false)), on: []string{"a"}, event: NewSettle(300),
			want: []string{"task a: at=1 state=done wait= pass=0 pull=open joinAttempt=0",
				"task u: at=1 state=running wait= pass=0 pull= joinAttempt=0",
				"task t: at=1 state=running wait=attestation pass=0 pull=open joinAttempt=1",
				"evidence a<-t fail"},
			control: []string{"task a: at=1 state=done wait= pass=0 pull=open joinAttempt=0",
				"task u: at=1 state=running wait= pass=0 pull= joinAttempt=0",
				"task t: at=1 state=running wait=join pass=1 pull=open joinAttempt=2",
				"evidence a<-t fail", "effect join task=t attempt=2"}},
		// Once u is done, t's gate opens: a's recorded fail holds no task, so t moves into its merge and
		// its merger is owed; t's tester's run, which failed, ends failed (the fail stands, R7), as no
		// end was emitted while the gate held t. The unmarked control joins t again.
		{name: "a_held_attesters_gate_opens_over_a_failure_of_work_on_main",
			start: mfHeld(true, true), controlStart: ptrTo(mfHeld(true, false)), on: []string{"a"}, event: NewSettle(300),
			want: []string{"task a: at=1 state=done wait= pass=0 pull=open joinAttempt=0",
				"task u: at=1 state=done wait= pass=0 pull= joinAttempt=0",
				"task t: at=2 state=running wait= pass=0 pull=open joinAttempt=1",
				"evidence a<-t fail",
				"effect owe_task task=t place=2", "effect open", "effect notice",
				"effect end_step task=t result=failed returnedTo=0"},
			control: []string{"task a: at=1 state=done wait= pass=0 pull=open joinAttempt=0",
				"task u: at=1 state=done wait= pass=0 pull= joinAttempt=0",
				"task t: at=1 state=running wait=join pass=1 pull=open joinAttempt=2",
				"evidence a<-t fail", "effect join task=t attempt=2"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, effects := Step(onMainFact(c.start, true, c.on...), c.event)
			if dump := mergedStandsDump(got, effects); !slices.Equal(dump, c.want) {
				t.Errorf("with the fact the step answered\n  %s\nwant\n  %s", strings.Join(dump, "\n  "), strings.Join(c.want, "\n  "))
			}
			control := onMainFact(c.start, false, c.on...)
			if c.controlStart != nil {
				control = onMainFact(*c.controlStart, true, c.on...)
			}
			got, effects = Step(control, c.event)
			if dump := mergedStandsDump(got, effects); !slices.Equal(dump, c.control) {
				t.Errorf("the control answered\n  %s\nwant\n  %s", strings.Join(dump, "\n  "), strings.Join(c.control, "\n  "))
			}
		})
	}
}

func TestReloadedMergedFailureDoesNotRejoinItsAttester(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, role, report, summary string
		phase                       Phase
	}{
		{"trailing whitespace", Tester, "rec-test", "tests fail\n", Testing},
		{"plan role writes no handoff", "critic", "", "tests fail", StepPhase},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := onMainFact(mfHeld(true, false), true, "a")
			s.Tasks[2].Line = slices.Clone(s.Tasks[2].Line)
			s.Tasks[2].Line[0].Role, s.Tasks[2].Line[0].Phase = tc.role, tc.phase
			s.Runs[2].Role = tc.role
			row := &s.Rows[0]
			row.Role, row.Record, row.Summary = tc.role, tc.report, tc.summary
			s.Evidence[0].Report = tc.report
			row.FailedTasks = nil
			RestoreMergedFailure(&s, row, map[int64][]string{1: {"a"}})
			got, effects := Step(s, NewSettle(300))
			task := taskIn(t, got, "t")
			if task.At != 2 || task.Wait != "" || task.JoinAttempt != 1 || len(joinsOf(effects, "t")) != 0 {
				t.Fatalf("reloaded failure left t at %+v with effects %v; want the merge without a rejoin", task, effectKinds(effects))
			}
		})
	}
}
