package workflow

import (
	"slices"
	"strings"
	"testing"
)

func mfAttester() State {
	s := msNoFailed(PullRequestOpen, PullRequestOpen)
	s.Evidence = nil
	return s
}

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

// Keep t's failure intact: the independent pass comes from a different check.
func mfHeldWithIndependentPass(marked bool) State {
	s := withRecordedPass(mfHeld(true, marked), "check-a", Input{Key: "a", Head: "a1"})
	held := Input{Key: "attestation:a:check-a:1", Head: "head-check-a"}
	t := &s.Tasks[2]
	t.JoinedInputs = []Input{{Key: "a", Head: "a1"}, held, {Key: "head:t", Head: "t1"}}
	t.ReadCompared = []Input{{Key: "a", Head: "a1"}, held}
	return s
}

func ptrTo[T any](v T) *T { return &v }

func TestMergedFailureTable(t *testing.T) {
	t.Parallel()
	implTest := []LineStep{msImplStep("i"), msTestStep}
	implReview := []LineStep{msImplStep("i"), msReviewStep}
	for _, c := range []struct {
		name         string
		start        State
		on           []string
		event        Event
		want         []string
		control      []string
		controlStart *State
	}{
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
		{name: "an_own_testers_failure_of_work_on_main_stands_without_attestation",
			start: msImplementing(PullRequestOpen, implTest, 2, Tester, "t", ReviewDecision{}, nil, false), on: []string{"m"},
			event: NewReport(200, msTesterReport("m", "m1", nil)),
			want: []string{"task m: at=2 state=done wait= pass=0 pull=open joinAttempt=0",
				"effect record_defect", "effect notice", "effect end_step task=m result=failed returnedTo=0"},
			control: []string{"task m: at=1 state=running wait= pass=1 pull=open joinAttempt=0",
				"effect owe_task task=m place=1", "effect open", "effect notice",
				"effect end_step task=m result=failed returnedTo=1"}},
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
		{name: "a_held_attester_whose_failure_named_only_work_on_main_is_not_joined_again",
			start: mfHeld(false, true), controlStart: ptrTo(mfHeld(false, false)), on: []string{"a"}, event: NewSettle(300),
			want: []string{"task a: at=1 state=done wait= pass=0 pull=open joinAttempt=0",
				"task u: at=1 state=running wait= pass=0 pull= joinAttempt=0",
				"task t: at=1 state=running wait=attestation pass=0 pull=open joinAttempt=1",
				"evidence a<-t fail"},
			control: []string{"task a: at=1 state=done wait= pass=0 pull=open joinAttempt=0",
				"task u: at=1 state=running wait= pass=0 pull= joinAttempt=0",
				"task t: at=1 state=running wait= pass=1 pull=open joinAttempt=2",
				"evidence a<-t fail", "effect start_carried_task task=t"}},
		{name: "a_held_attesters_gate_opens_over_a_failure_of_work_on_main",
			start: mfHeldWithIndependentPass(true), controlStart: ptrTo(mfHeldWithIndependentPass(false)), on: []string{"a"}, event: NewSettle(300),
			want: []string{"task a: at=1 state=done wait= pass=0 pull=open joinAttempt=0",
				"task u: at=1 state=done wait= pass=0 pull= joinAttempt=0",
				"task t: at=2 state=running wait= pass=0 pull=open joinAttempt=1",
				"task check-a: at=1 state=done wait= pass=0 pull= joinAttempt=0", "evidence a<-t fail", "evidence a<-check-a pass",
				"effect owe_task task=t place=2", "effect open", "effect notice",
				"effect end_step task=t result=failed returnedTo=0"},
			control: []string{"task a: at=1 state=done wait= pass=0 pull=open joinAttempt=0",
				"task u: at=1 state=done wait= pass=0 pull= joinAttempt=0",
				"task t: at=1 state=running wait= pass=1 pull=open joinAttempt=2",
				"task check-a: at=1 state=done wait= pass=0 pull= joinAttempt=0",
				"evidence a<-t fail", "evidence a<-check-a pass", "effect start_carried_task task=t"}},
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
			s := onMainFact(mfHeldWithIndependentPass(false), true, "a")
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
			if task.At != 2 || task.Wait != "" || task.JoinAttempt != 1 || slices.ContainsFunc(effects, func(e Effect) bool {
				return e.Kind == EffectStartCarriedTask && e.CarriedTask == "t"
			}) {
				t.Fatalf("reloaded failure left t at %+v with effects %v; want the merge without a rejoin", task, effectKinds(effects))
			}
		})
	}
}
