package workflow

import (
	"slices"
	"strings"
	"testing"
)

func onMainFact(s State, on bool, ids ...string) State {
	s.Tasks = slices.Clone(s.Tasks)
	for i := range s.Tasks {
		if slices.Contains(ids, s.Tasks[i].ID) {
			s.Tasks[i].PassedHeadOnMain = on
		}
	}
	return s
}

func TestOnMainTable(t *testing.T) {
	t.Parallel()
	implTest := []LineStep{msImplStep("i"), msTestStep}
	for _, c := range []struct {
		name    string
		start   State
		on      []string
		event   Event
		want    []string
		control []string
	}{
		{name: "a_failure_naming_only_work_on_main_stands",
			start: msNoFailed(PullRequestOpen, PullRequestOpen), on: []string{"a", "c"},
			event: NewReport(200, msTReport()),
			want: []string{"task a: at=1 state=done wait= pass=0 pull=open joinAttempt=0",
				"task c: at=1 state=done wait= pass=0 pull=open joinAttempt=0",
				"task t: at=1 state=done wait= pass=0 pull=open joinAttempt=1",
				"evidence a<-t pass", "evidence c<-t pass",
				"effect record_defect", "effect record_defect", "effect notice",
				"effect end_step task=t result=failed returnedTo=0"},
			control: []string{"task a: at=1 state=done wait= pass=0 pull=open joinAttempt=0",
				"task c: at=1 state=done wait= pass=0 pull=open joinAttempt=0",
				"task t: at=1 state=running wait= pass=1 pull=open joinAttempt=1",
				"evidence a<-t pass", "evidence c<-t pass",
				"effect owe_task task=t place=1", "effect open", "effect notice",
				"effect end_step task=t result=failed returnedTo=1"}},
		{name: "an_own_testers_failure_of_work_on_main_stands",
			start: msImplementing(PullRequestOpen, implTest, 2, Tester, "t", ReviewDecision{}, nil, true), on: []string{"m"},
			event: NewReport(200, msTesterReport("m", "m1", nil)),
			want: []string{"task m: at=2 state=passed wait= pass=0 pull=open joinAttempt=0", "evidence m<-m fail",
				"effect record_defect", "effect notice", "effect end_step task=m result=failed returnedTo=0"},
			control: []string{"task m: at=1 state=running wait= pass=1 pull=open joinAttempt=0",
				"evidence m<-m fail",
				"effect owe_task task=m place=1", "effect open", "effect notice",
				"effect end_step task=m result=failed returnedTo=1"}},
		{name: "a_linked_rejection_of_work_on_main_tells_the_reviewer",
			start: msIntegration(PullRequestOpen, msDecision(DecisionApproved, "c1"), []PullRequest{msLinkedRejected}),
			on:    []string{"a"},
			event: NewReport(200, msReviewerReport("c", "c1", "rev-1")),
			want: []string{"task a: at=1 state=passed wait= pass=0 pull=open joinAttempt=0",
				"task c: at=1 state=running wait= pass=0 pull=open joinAttempt=1",
				"evidence a<-c read",
				"told attestation-failure-on-main L-7:3:c:1:1:o/r#13:l1",
				"effect " + msFailureOnMainA,
				"effect round to=v task=c place=1 entry=1"},
			control: []string{"task a: at=1 state=running wait= pass=1 pull=open joinAttempt=0",
				"task c: at=1 state=running wait=attestation pass=0 pull=open joinAttempt=1",
				"evidence a<-c fail",
				"effect owe_task task=a place=1", "effect open", "effect end_step task=c result=failed returnedTo=0"}},
		{name: "the_merge_gate_of_a_task_on_main_opens",
			start: mergedGateAt(nil, PullRequestOpen, mergedGatePull(PullRequestOpen)),
			on:    []string{"m"},
			event: NewSettle(300),
			want: []string{"task a: at=1 state=done wait= pass=0 pull= joinAttempt=0",
				"task m: at=2 state=running wait= pass=0 pull=open joinAttempt=0",
				"effect owe_task task=m place=2", "effect open", "effect notice",
				"effect end_step task=m result=passed returnedTo=0"},
			control: []string{"task a: at=1 state=done wait= pass=0 pull= joinAttempt=0",
				"task m: at=1 state=running wait= pass=1 pull=open joinAttempt=0",
				"effect owe_task task=m place=1", "effect open"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, effects := Step(onMainFact(c.start, true, c.on...), c.event)
			if dump := mergedStandsDump(got, effects); !slices.Equal(dump, c.want) {
				t.Errorf("with the fact the step answered\n  %s\nwant\n  %s", strings.Join(dump, "\n  "), strings.Join(c.want, "\n  "))
			}
			if c.control == nil {
				return
			}
			got, effects = Step(onMainFact(c.start, false, c.on...), c.event)
			if dump := mergedStandsDump(got, effects); !slices.Equal(dump, c.control) {
				t.Errorf("the control (no fact) answered\n  %s\nwant\n  %s", strings.Join(dump, "\n  "), strings.Join(c.control, "\n  "))
			}
		})
	}
}

func msWaitingOpen(id string, line []LineStep, at int64, pullHead string, row Row) State {
	s := msWaitingAt(id, line, at, pullHead, row)
	s.PullRequest.State = PullRequestOpen
	s.Tasks[0].PullState = PullRequestOpen
	return s
}
