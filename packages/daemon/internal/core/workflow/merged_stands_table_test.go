package workflow

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// No failure can send work back once its own pull request merged to main.

func msImplStep(claim string) LineStep {
	return LineStep{Phase: Implementing, Role: Implementer, Claim: claim, Implements: true, Type: TypeImplementation}
}

var (
	msReviewStep = LineStep{Phase: Reviewing, Role: Reviewer, Claim: "v", Attests: true, Type: TypeReview}
	msTestStep   = LineStep{Phase: Testing, Role: Tester, Claim: "t", Attests: true, Type: TypeTesting}
	msMergeStep  = LineStep{Phase: Merging, Role: Merger, Claim: "merger"}
	msRetroStep  = LineStep{Phase: Retro, Role: Implementer, Claim: "i"}

	msLinkedRejected = PullRequest{State: PullRequestOpen, Head: "l1", Repo: "o/r", Number: 13, MergeState: MergeStateClean,
		Decision: ReviewDecision{State: DecisionChangesRequested, Head: "l1", Body: "L: fix this"}}
)

// msATask: a passed at a1, a read of a1 that compared the inputs a needs now (none) standing.
func msATask(pull string) Task {
	return Task{ID: "a", Line: []LineStep{msImplStep("i")}, At: 1, State: TaskPassed, PassedHead: "a1", JoinedHead: "a1",
		JoinedInputs: []Input{{Key: "head:a", Head: "a1"}}, ReadComparedKnown: true, PullState: pull, PullHead: "a1"}
}

func msCIntegration() Task {
	return Task{ID: "c", Line: []LineStep{msReviewStep, msMergeStep}, At: 1, State: TaskRunning, Needs: []string{"a"},
		JoinedHead: "c1", JoinedInputs: []Input{{Key: "a", Head: "a1"}}, JoinAttempt: 1, PullState: PullRequestOpen, PullHead: "c1"}
}

func msOwnPull(state, task, head string) PullRequest {
	return PullRequest{State: state, Head: head, Repo: "o/r", Number: 12, Task: task, MergeState: MergeStateClean}
}

func msDecision(state, head string) ReviewDecision {
	return ReviewDecision{State: state, Head: head, Body: "review body"}
}

func msBase() State {
	return State{Issue: "L-7", Tree: "L-1", Generation: 3, Owner: "L-1/architect", Attests: true, MovedAt: 100}
}

func msIntegration(aPull string, d ReviewDecision, linked []PullRequest) State {
	s := msBase()
	s.PullRequest = msOwnPull(PullRequestOpen, "c", "c1")
	s.Tasks = []Task{msATask(aPull), msCIntegration()}
	s.Runs = []Run{{Task: "a", Place: 1, Role: Implementer, Claim: "i", Entry: 1, Given: true},
		{Task: "c", Place: 1, Role: Reviewer, Claim: "v", Entry: 1, Given: true}}
	s.Rows = []Row{{Task: "c", Place: 1, Role: Reviewer, Decision: d}}
	s.Linked = linked
	return s
}

func msReviewerReport(task, commit, key, verdict string) Report {
	return Report{Key: key, Claim: "v", Role: Reviewer, Task: task, Generation: 3, Serving: 3, Entry: 1, Commit: commit,
		Verdict: verdict, Summary: "review", Body: `{"review":1}`, Record: "rec-rev", Version: 1, Session: "s-rev"}
}

func msImplementing(pull string, line []LineStep, place int64, role, claim string, d ReviewDecision, linked []PullRequest,
	attests bool) State {
	s := msBase()
	s.Attests = attests
	s.PullRequest = msOwnPull(pull, "m", "m1")
	s.Tasks = []Task{{ID: "m", Line: line, At: 2, State: TaskRunning, PassedHead: "m1", JoinedHead: "m1",
		JoinedInputs: []Input{{Key: "head:m", Head: "m1"}}, ReadComparedKnown: true, PullState: pull, PullHead: "m1"}}
	s.Runs = []Run{{Task: "m", Place: 1, Role: Implementer, Claim: "i", Entry: 1, Given: true},
		{Task: "m", Place: place, Role: role, Claim: claim, Entry: 1, Given: true}}
	s.Rows = []Row{{Task: "m", Place: 1, Role: Implementer, Commit: "m1", Completed: 50},
		{Task: "m", Place: place, Role: role, Decision: d}}
	s.Linked = linked
	return s
}

func msTesterReport(task, commit string, failed []string) Report {
	return Report{Key: "test-1", Claim: "t", Role: Tester, Task: task, Generation: 3, Serving: 3, Entry: 1, Commit: commit,
		Verdict: VerdictFail, Summary: "tests fail", Body: `{"test":1}`, Record: "rec-test", Version: 1,
		Session: "s-test", FailedTasks: failed}
}

// msCaseALate: row 8 (a) with c already waiting for attestation, a's failure at c1 kept: the late path.
func msCaseALate() State {
	s := msIntegration(PullRequestMerged, msDecision(DecisionChangesRequested, "c1"), nil)
	c := msCIntegration()
	c.Wait = WaitAttestation
	s.Tasks = []Task{msATask(PullRequestMerged), c}
	s.Evidence = []Attestation{{Task: "a", Attester: "c", Position: 1, Entry: 1, Attempt: 1, SourceHead: "a1", ReadHead: "c1",
		Verdict: VerdictFail}}
	return s
}

// msStaleJoin: site 1, integration task i (state iState, own pull request pull) whose join holds a's
// earlier head a1, a passed at a2.
func msStaleJoin(iState TaskState, pull string) State {
	s := msBase()
	s.PullRequest = msOwnPull(PullRequestOpen, "a", "a2")
	s.Tasks = []Task{
		{ID: "a", Line: []LineStep{msImplStep("i")}, At: 1, State: TaskPassed, PassedHead: "a2", JoinedHead: "a2",
			JoinedInputs: []Input{{Key: "head:a", Head: "a2"}}, ReadComparedKnown: true, PullState: PullRequestOpen, PullHead: "a2"},
		{ID: "i", Line: []LineStep{msTestStep}, At: 1, State: iState, Needs: []string{"a"}, PassedHead: "i1", JoinedHead: "i1",
			JoinedInputs: []Input{{Key: "a", Head: "a1"}}, JoinAttempt: 1, PullState: pull, PullHead: "i1"}}
	s.Runs = []Run{{Task: "a", Place: 1, Role: Implementer, Claim: "i", Entry: 2, Given: true},
		{Task: "i", Place: 1, Role: Tester, Claim: "t", Entry: 1, Given: true}}
	return s
}

func msDoneInput(id, claim, head, pull string) Task {
	return Task{ID: id, Line: []LineStep{msImplStep(claim)}, At: 1, State: TaskDone, PassedHead: head, JoinedHead: head,
		JoinedInputs: []Input{{Key: "head:" + id, Head: head}}, ReadComparedKnown: true, PullState: pull}
}

func msLaterPass(input, attester string, position int64, head, readHead string) Attestation {
	return Attestation{Task: input, Attester: attester, Position: position, Entry: 1, Attempt: 2, Verdict: VerdictPass,
		SourceHead: head, ReadHead: readHead}
}

// msNoFailed: sites 2a and 2b, t tests a and c, whose evidence of t's step is of a later attempt.
func msNoFailed(tPull, aPull string) State {
	s := msBase()
	s.PullRequest = msOwnPull(PullRequestOpen, "t", "t1")
	s.Tasks = []Task{msDoneInput("a", "ia", "a1", aPull), msDoneInput("c", "ic", "c1", aPull),
		{ID: "t", Line: []LineStep{msTestStep}, At: 1, State: TaskRunning, Needs: []string{"a", "c"}, JoinedHead: "t0",
			JoinedInputs: []Input{{Key: "a", Head: "a0"}, {Key: "c", Head: "c0"}}, JoinAttempt: 1, PullState: tPull, PullHead: "t1"}}
	s.Runs = []Run{{Task: "a", Place: 1, Role: Implementer, Claim: "ia", Entry: 1, Given: true},
		{Task: "c", Place: 1, Role: Implementer, Claim: "ic", Entry: 1, Given: true},
		{Task: "t", Place: 1, Role: Tester, Claim: "t", Entry: 1, Given: true}}
	s.Evidence = []Attestation{msLaterPass("a", "t", 1, "a1", "t1"), msLaterPass("c", "t", 1, "c1", "t1")}
	return s
}

func msTReport() Report {
	r := msTesterReport("t", "t1", []string{"a", "c"})
	r.Read = AttestationRead{Task: "t", Position: 1, Entry: 1, Attempt: 1, Head: "t1",
		Inputs: []Input{{Key: "a", Head: "a1"}, {Key: "c", Head: "c1"}}}
	return r
}

// msPassedAt: site 5, b passed at place 1 of line, its own pull request in state pull.
func msPassedAt(pull string, line []LineStep) State {
	s := msBase()
	s.PullRequest = msOwnPull(pull, "b", "b1")
	s.OpenChildren = []OpenChild{{Key: "LEG-9", Status: "todo"}}
	s.Tasks = []Task{{ID: "b", Line: line, At: 1, State: TaskPassed, PassedHead: "b1", JoinedHead: "b1", PullState: pull,
		PullHead: "b1"}}
	s.Runs = []Run{{Task: "b", Place: 1, Role: Implementer, Claim: "i", Entry: 1, Given: true}}
	s.Rows = []Row{{Task: "b", Place: 1, Role: Implementer, Claim: "i", Commit: "b1", Completed: 50}}
	return s
}

// msPullEvent is a pull request event of b's own pull request, the one s holds, which the core reads
// as b's own (State.OwnsPullRequest).
func msPullEvent(s State) Event {
	return NewPullRequest(200, PullRequestEvent{Task: "b", PullRequest: s.PullRequest})
}

// msLateTwo: Go only. c reviews a and b; its request for changes at c1 failed both (evidence of entry 1,
// attempt 1) and returned b, whose implementer runs it again on entry 2, while a, whose own pull
// request merged, stayed passed; c waits for attestation.
func msLateTwo() State {
	s := msBase()
	s.PullRequest = msOwnPull(PullRequestOpen, "c", "c1")
	b := Task{ID: "b", Line: []LineStep{msImplStep("ib")}, At: 1, State: TaskRunning, Pass: 1, PassedHead: "b1",
		JoinedHead: "b1", JoinedInputs: []Input{{Key: "head:b", Head: "b1"}}, ReadComparedKnown: true, PullState: PullRequestOpen,
		PullHead: "b1"}
	c := msCIntegration()
	c.Needs, c.JoinedInputs, c.Wait = []string{"a", "b"}, []Input{{Key: "a", Head: "a1"}, {Key: "b", Head: "b1"}}, WaitAttestation
	s.Tasks = []Task{msATask(PullRequestMerged), b, c}
	s.Runs = []Run{{Task: "a", Place: 1, Role: Implementer, Claim: "i", Entry: 1, Given: true},
		{Task: "b", Place: 1, Role: Implementer, Claim: "ib", Entry: 1, Given: true},
		{Task: "b", Place: 1, Role: Implementer, Claim: "ib", Entry: 2, MovedBack: true, Given: true},
		{Task: "c", Place: 1, Role: Reviewer, Claim: "v", Entry: 1, Given: true}}
	s.Rows = []Row{{Task: "c", Place: 1, Role: Reviewer, Decision: msDecision(DecisionChangesRequested, "c1")}}
	s.Evidence = []Attestation{
		{Task: "a", Attester: "c", Position: 1, Entry: 1, Attempt: 1, SourceHead: "a1", ReadHead: "c1", Verdict: VerdictFail},
		{Task: "b", Attester: "c", Position: 1, Entry: 1, Attempt: 1, SourceHead: "b1", ReadHead: "c1", Verdict: VerdictFail}}
	return s
}

// msImplementer: site (i), Go only. m implements at 1 and tests at 2; the state's pull request is pull,
// and m's own PullState is pullState.
func msImplementer(pull PullRequest, pullState string) State {
	s := msBase()
	s.PullRequest = pull
	s.Tasks = []Task{{ID: "m", Line: []LineStep{msImplStep("i"), msTestStep}, At: 1, State: TaskRunning,
		PullState: pullState, PullHead: "m1"}}
	s.Runs = []Run{{Task: "m", Place: 1, Role: Implementer, Claim: "i", Entry: 1, Given: true}}
	return s
}

func msImplementerReport() Report {
	return Report{Key: "impl-1", Claim: "i", Role: Implementer, Task: "m", Generation: 3, Serving: 3, Entry: 1, Commit: "m1",
		Summary: "implemented", Body: `{"implement":1}`, Record: "rec-impl", Version: 1, Session: "s-impl"}
}

// msWaitingAt: site 1's second and third clauses, Go only. Task id, its line, waits for attestation at
// place at, its own pull request merged at head pullHead, and row is the completed row of its step there.
// The run of that step read the task's own pull request, the one a review's approval binds (the
// settle binds the pull request its run names, and a run that names none binds nothing).
func msWaitingAt(id string, line []LineStep, at int64, pullHead string, row Row) State {
	s := msBase()
	s.PullRequest = msOwnPull(PullRequestMerged, id, pullHead)
	s.Tasks = []Task{{ID: id, Line: line, At: at, State: TaskRunning, Wait: WaitAttestation, PassedHead: "x1", JoinedHead: "x1",
		PullState: PullRequestMerged, PullHead: pullHead}}
	s.Runs = []Run{{Task: id, Place: at, Role: row.Role, Claim: row.Claim, Entry: 1, Given: true, PullRequest: s.PullRequest.Number}}
	s.Rows = []Row{row}
	return s
}

func msWaitingReview(line []LineStep) State {
	s := msWaitingAt("x", line, 2, "x2", Row{Task: "x", Place: 2, Role: Reviewer, Claim: "v",
		Commit: "x1", Verdict: VerdictPass, Report: "review body", Record: "rec-review", Version: 1, Completed: 250,
		Decision: ReviewDecision{State: DecisionApproved, Head: "x1", Entry: 1, Body: "review body"}})
	s.Runs[0].PullRequest = s.PullRequest.Number
	return s
}

// mergedStandsDump is the trace's dump (Row78.lean dump): each task, each attestation, each told
// mark, and each effect of the last step.
func mergedStandsDump(s State, effects []Effect) []string {
	var lines []string
	for _, t := range s.Tasks {
		lines = append(lines, fmt.Sprintf("task %s: at=%d state=%s wait=%s pass=%d pull=%s joinAttempt=%d",
			t.ID, t.At, t.State, t.Wait, t.Pass, t.PullState, t.JoinAttempt))
	}
	for _, a := range s.Evidence {
		lines = append(lines, fmt.Sprintf("evidence %s<-%s %s", a.Task, a.Attester, a.Verdict))
	}
	for _, m := range s.Told {
		lines = append(lines, fmt.Sprintf("told %s %s", m.Kind, m.Key))
	}
	for _, e := range effects {
		var line string
		switch e.Kind {
		case EffectRefuse:
			line = fmt.Sprintf("refuse %d %s", e.Refuse.Status, e.Refuse.Code)
		case EffectBindApproval:
			line = fmt.Sprintf("bind_approval task=%s head=%s entry=%d pull=%d", e.Bind.Task, e.Bind.Head, e.Bind.Entry, e.Bind.PullRequest)
		case EffectOweTask:
			line = fmt.Sprintf("owe_task task=%s place=%d", e.Owe.Task, e.Owe.Place)
		case EffectEndStep:
			line = fmt.Sprintf("end_step task=%s result=%s returnedTo=%d", e.Step.Task, e.Step.Result, e.Step.ReturnedTo)
		case EffectRoleMessage:
			line = fmt.Sprintf("role_message to=%s role=%s", e.Message.To, e.Message.Role)
		case EffectNotice:
			line = string(e.Kind)
			if n := e.Notice; n.Kind == NoticeReviewFailureOnMain && n.ReviewFailure != nil {
				pull := n.ReviewFailure.Pull
				line = fmt.Sprintf("notice kind=%s to=%s task=%s place=%d pull=%s#%d head=%s failed=%v",
					n.Kind, n.To, n.Task, n.Place, pull.Repo, pull.Number, pull.Head, n.ReviewFailure.FailedTasks)
			}
		case EffectJoin:
			line = fmt.Sprintf("join task=%s attempt=%d", e.Join.Task, e.Join.Attempt)
		case EffectOpen:
			line = string(e.Kind)
			if e.Open.Kind == "round" {
				line = fmt.Sprintf("open round subject=%s", e.Open.Subject)
			}
		case EffectClose:
			line = string(e.Kind)
			if e.Close.Kind == "round" {
				line = fmt.Sprintf("close round subject=%s outcome=%s", e.Close.Subject, e.Close.Outcome)
			}
		default:
			line = string(e.Kind)
		}
		lines = append(lines, "effect "+line)
	}
	return lines
}

// msRefusedUnchanged checks that the step refused with words and recorded nothing: the state is the
// start but for the effect id the refusal minted.
func msRefusedUnchanged(words string) func(t *testing.T, start, got State, effects []Effect) {
	return func(t *testing.T, start, got State, effects []Effect) {
		t.Helper()
		if len(effects) != 1 || effects[0].Kind != EffectRefuse || effects[0].Refuse.Words != words {
			t.Errorf("the step emitted %+v, want one refusal with the words %q", effects, words)
		}
		want := start
		want.LastEffect++
		if !reflect.DeepEqual(got, want) {
			t.Errorf("the refusal recorded something: the state is\n%+v\nwant\n%+v", got, want)
		}
	}
}

func msAnswersTheEarlierRound(t *testing.T, start, got State, effects []Effect) {
	t.Helper()
	var opened, closed int64
	for _, e := range effects {
		switch e.Kind {
		case EffectOpen:
			opened = e.Open.Episode
		case EffectClose:
			closed = e.Close.Episode
		}
	}
	if held := start.Tasks[1].Round; held == 0 || closed != held || opened == 0 || opened == held || got.Tasks[1].Round != opened {
		t.Errorf("the completion closed episode %d and opened %d, and the task holds %d; want the episode it held, %d, closed and the one it opened held",
			closed, opened, got.Tasks[1].Round, held)
	}
}

const (
	msOwnOnMainWords = "task m's own pull request is merged to main, so its work is already on main: the failure is main's, and no return can take that work back. Pass this step (a reviewer approves the pull request first, since a review that requests changes fails the step), and tell the architect what fails on main. Nothing was recorded."
	msBindX          = "effect bind_approval task=x head=x1 entry=1 pull=12"
)

const msInputFailureOnMain = "effect notice kind=review-failure-on-main to=L-1/architect task=c place=1 pull=o/r#12 head=c1 failed=[a]"

func TestMergedStandsTable(t *testing.T) {
	t.Parallel()
	implTest := []LineStep{msImplStep("i"), msTestStep}
	implReview := []LineStep{msImplStep("i"), msReviewStep}
	implReviewMerge := []LineStep{msImplStep("i"), msReviewStep, msMergeStep}
	linked := []PullRequest{msLinkedRejected}
	readLinked := func(s State) State {
		return with(s, func(s *State) {
			for i := range s.Runs {
				if s.Runs[i].Role == Reviewer {
					s.Runs[i].LinkedPulls = []PullRead{{Repo: "o/r", Number: 13, Head: "l1"}}
				}
			}
		})
	}
	issueBase := msImplementing(PullRequestMerged, implTest, 2, Tester, "t", ReviewDecision{}, nil, true)
	issueBase.PullRequest.MergedIntoIssueBase, issueBase.Tasks[0].PullMergedIntoIssueBase = true, true
	for _, c := range []struct {
		name  string
		start State
		event Event
		want  []string
		also  func(t *testing.T, start, got State, effects []Effect)
	}{
		// Row 7 (c1): m's own tester fails m, whose own pull request merged.
		{name: "row7_c1_own_tester_merged",
			start: msImplementing(PullRequestMerged, implTest, 2, Tester, "t", ReviewDecision{}, nil, true),
			event: NewReport(200, msTesterReport("m", "m1", nil)),
			want: []string{"task m: at=2 state=running wait= pass=0 pull=merged joinAttempt=0",
				"effect refuse 409 FAILED_INPUTS_ON_MAIN"},
			also: msRefusedUnchanged(msOwnOnMainWords)},
		// The control of row7_c1 the copy traced at s2 (row8-check.md: "m merged into another issue's
		// branch (pullMergedIntoIssueBase): returned, which is correct (R24)"): m returns.
		{name: "row7_c1_control_issue_base", start: issueBase, event: NewReport(200, msTesterReport("m", "m1", nil)),
			want: []string{"task m: at=1 state=running wait= pass=1 pull=merged joinAttempt=0", "evidence m<-m fail",
				"effect owe_task task=m place=1", "effect open", "effect notice", "effect end_step task=m result=failed returnedTo=1"}},
		// Row 7 (c2): m's own reviewer requests changes on m, whose own pull request merged.
		{name: "row7_c2_own_reviewer_merged",
			start: msImplementing(PullRequestMerged, implReview, 2, Reviewer, "v", ReviewDecision{}, nil, true),
			event: NewReport(200, msReviewerReport("m", "m1", "rev-1", VerdictFail)),
			also: func(t *testing.T, _ State, got State, effects []Effect) {
				row := rowAt(got.Rows, "m", 2, Reviewer)
				told := slices.ContainsFunc(effects, func(e Effect) bool {
					return e.Kind == EffectRoleMessage && e.Message.To == "v" && e.Message.Role == Reviewer
				})
				failed := slices.ContainsFunc(effects, func(e Effect) bool {
					return e.Kind == EffectEndStep && e.Step.Task == "m" && e.Step.Place == 2 && e.Step.Result == ResultFailed && e.Step.ReturnedTo == 0
				})
				if got.Tasks[0].At != 2 || got.Tasks[0].State != TaskPassed || got.Tasks[0].Pass != 0 || !failed || !told ||
					row.Decision.State != DecisionChangesRequested || row.Decision.Head != "m1" || refusalOf(effects) != "" {
					t.Errorf("failure of own merged work: task=%+v, row=%+v, effects=%v; want the verdict recorded, no return, and notice to the reviewer",
						got.Tasks[0], row, effectKinds(effects))
				}
			}},
		// Row 8 (a): c's own rejection fails a, whose own pull request merged.
		{name: "row8_a_own_rejection_a_merged",
			start: msIntegration(PullRequestMerged, ReviewDecision{}, nil),
			event: NewReport(200, msReviewerReport("c", "c1", "rev-1", VerdictFail)),
			want: []string{"task a: at=1 state=done wait= pass=0 pull=merged joinAttempt=0",
				"task c: at=1 state=running wait=attestation pass=0 pull=open joinAttempt=1", "evidence a<-c fail",
				"told attestation-failure-on-main L-7:3:c:1:1:task c's pull request:c1", msInputFailureOnMain,
				"effect role_message to=v role=reviewer", "effect read_attestations", "effect end_step task=c result=failed returnedTo=0"}},
		{name: "row8_a_late_completion_cannot_attach_to_an_old_rejection",
			start: msCaseALate(), event: NewReport(200, msReviewerReport("c", "c1", "rev-1", VerdictFail)),
			want: []string{"task a: at=1 state=passed wait= pass=0 pull=merged joinAttempt=0",
				"task c: at=1 state=running wait=attestation pass=0 pull=open joinAttempt=1", "evidence a<-c fail",
				"effect refuse 409 ATTESTATION_WAITING"}},
		{name: "a_completion_cannot_return_linked_work_on_main",
			start: readLinked(msIntegration(PullRequestMerged, ReviewDecision{}, linked)),
			event: NewReport(200, msReviewerReport("c", "c1", "rev-1", VerdictFail)),
			want: []string{"task a: at=1 state=done wait= pass=0 pull=merged joinAttempt=0",
				"task c: at=1 state=running wait=attestation pass=0 pull=open joinAttempt=1", "evidence a<-c fail",
				"told attestation-failure-on-main L-7:3:c:1:1:task c's pull request:c1", msInputFailureOnMain,
				"effect role_message to=v role=reviewer", "effect read_attestations", "effect end_step task=c result=failed returnedTo=0"}},
		{name: "a_completion_answers_the_earlier_round_and_opens_another",
			start: with(msIntegration(PullRequestMerged, ReviewDecision{}, nil), func(s *State) {
				s.PullRequest = PullRequest{}
				s.Tasks[1].Round, s.LastEffect = 5, 5
			}),
			event: NewReport(210, msReviewerReport("c", "c1", "rev-2", VerdictPass)),
			want: []string{"task a: at=1 state=passed wait= pass=0 pull=merged joinAttempt=0",
				"task c: at=1 state=running wait= pass=0 pull=open joinAttempt=1", "evidence a<-c read", msRoundC,
				"effect close round subject=L-7/c/reviewer/round outcome=answered"},
			also: msAnswersTheEarlierRound},
		{name: "row8_linked_rejection_cannot_fail_merged_input_without_a_completion",
			start: with(msIntegration(PullRequestMerged, ReviewDecision{}, linked), func(s *State) {
				s.PullRequest = PullRequest{}
			}),
			event: NewReport(200, msReviewerReport("c", "c1", "rev-1", VerdictPass)),
			want: []string{"task a: at=1 state=passed wait= pass=0 pull=merged joinAttempt=0",
				"task c: at=1 state=running wait= pass=0 pull=open joinAttempt=1", "evidence a<-c read", "effect notice", "effect owe_task task=c place=1", "effect open"}},
		{name: "control_a_completion_can_return_linked_work_not_yet_on_main",
			start: readLinked(msIntegration(PullRequestOpen, ReviewDecision{}, linked)),
			event: NewReport(200, msReviewerReport("c", "c1", "rev-1", VerdictFail)),
			want: []string{"task a: at=1 state=running wait= pass=1 pull=open joinAttempt=0",
				"task c: at=1 state=running wait=attestation pass=0 pull=open joinAttempt=1", "evidence a<-c fail",
				"effect owe_task task=a place=1", "effect open", "effect end_step task=c result=failed returnedTo=0"}},
		{name: "site4_a_linked_rejection_does_not_block_the_merged_task",
			start: readLinked(msImplementing(PullRequestMerged, implReviewMerge, 2, Reviewer, "v", ReviewDecision{}, linked, true)),
			event: NewReport(200, msReviewerReport("m", "m1", "rev-1", VerdictPass)),
			want: []string{"task m: at=3 state=verifying wait= pass=0 pull=merged joinAttempt=0", "evidence m<-m pass",
				"effect bind_approval task=m head=m1 entry=1 pull=12", "effect notice", "effect take_merge",
				"effect end_step task=m result=passed returnedTo=0"}},
		{name: "site4_b2_completion_reports_failure_of_merged_work_without_returning_it",
			start: readLinked(msImplementing(PullRequestMerged, implReviewMerge, 2, Reviewer, "v", ReviewDecision{}, linked, true)),
			event: NewReport(200, msReviewerReport("m", "m1", "rev-1", VerdictFail)),
			want: []string{"task m: at=3 state=verifying wait= pass=0 pull=merged joinAttempt=0",
				"told attestation-failure-on-main L-7:3:m:1:0:task m's pull request:m1",
				"effect notice kind=review-failure-on-main to=L-1/architect task=m place=2 pull=o/r#12 head=m1 failed=[m]",
				"effect role_message to=v role=reviewer",
				"effect notice", "effect take_merge", "effect end_step task=m result=failed returnedTo=0"}},
		{name: "site4_b2_control_open",
			start: msImplementing(PullRequestOpen, implReviewMerge, 2, Reviewer, "v", ReviewDecision{}, linked, true),
			event: NewReport(200, msReviewerReport("m", "m1", "rev-1", VerdictFail)),
			want: []string{"task m: at=1 state=running wait= pass=1 pull=open joinAttempt=0", "evidence m<-m fail",
				"effect owe_task task=m place=1", "effect open", "effect notice", "effect end_step task=m result=failed returnedTo=1"}},
		// Site 1: a stale join rejoins i, whose own pull request merged, as it rejoins one whose pull
		// request is open (the control below), and sends none of its merged work back: i implements
		// nothing, and its pull request stays merged.
		{name: "site1_stale_join_passed_merged", start: msStaleJoin(TaskPassed, PullRequestMerged), event: NewSettle(300),
			want: []string{"task a: at=1 state=passed wait= pass=0 pull=open joinAttempt=0",
				"task i: at=1 state=running wait=join pass=1 pull=merged joinAttempt=2", "effect join task=i attempt=2"}},
		{name: "site1_stale_join_running_merged", start: msStaleJoin(TaskRunning, PullRequestMerged), event: NewSettle(300),
			want: []string{"task a: at=1 state=passed wait= pass=0 pull=open joinAttempt=0",
				"task i: at=1 state=running wait=join pass=1 pull=merged joinAttempt=2", "effect join task=i attempt=2"}},
		{name: "site1_control_passed_open", start: msStaleJoin(TaskPassed, PullRequestOpen), event: NewSettle(300),
			want: []string{"task a: at=1 state=passed wait= pass=0 pull=open joinAttempt=0",
				"task i: at=1 state=running wait=join pass=1 pull=open joinAttempt=2", "effect join task=i attempt=2"}},
		// Go only: site 1's second clause: x implements nothing and waits for attestation at a step whose
		// row failed, its own pull request merged: it is joined again, as at site 1's stale join, its pull
		// request still merged.
		{name: "site1_go_only_waiting_rejoin_merged",
			start: msWaitingAt("x", []LineStep{msTestStep}, 1, "x1",
				Row{Task: "x", Place: 1, Role: Tester, Claim: "t", Commit: "x1", Verdict: VerdictFail, Completed: 250}),
			event: NewSettle(300),
			want:  []string{"task x: at=1 state=running wait=join pass=1 pull=merged joinAttempt=1", "effect join task=x attempt=1"}},
		// Go only: site 1's third clause (the copy's Step.lean): x implements and waits for
		// attestation at its review, approved at another head than its merged pull request's: its wait is not
		// held for the review, and it moves on, binding the approval (msBindX). The settle's next pass finds
		// x passed and asks the ancestry read of its head (finishAttested).
		{name: "site1_go_only_review_hold_merged",
			start: msWaitingReview(implReview),
			event: NewSettle(300),
			want: []string{"task x: at=2 state=passed wait= pass=0 pull=merged joinAttempt=0", msBindX, "effect notice",
				"effect end_step task=x result=passed returnedTo=0", "effect read_attestations"}},
		// Go only: the same for x whose line merges (the copy's Step.lean:479-482 and its mergeAttested,
		// merged-gate item 3): x moves on, its gate opens on its own merge, and its merge takes the merge
		// already made (the state's pull request is x's own, merged to main). No read of x's head is asked
		// at its gate: its work is on main (row 7b of Main9982.lean, mergeAttested).
		{name: "site1_go_only_review_hold_merged_merges",
			start: msWaitingReview(implReviewMerge),
			event: NewSettle(300),
			want: []string{"task x: at=3 state=verifying wait= pass=0 pull=merged joinAttempt=0",
				msBindX, "effect notice", "effect take_merge", "effect end_step task=x result=passed returnedTo=0"}},
		// Site 2a: t's failure records no failed input, and t's own pull request merged.
		{name: "site2a_t_merged", start: msNoFailed(PullRequestMerged, ""), event: NewReport(200, msTReport()),
			want: []string{"task a: at=1 state=done wait= pass=0 pull= joinAttempt=0",
				"task c: at=1 state=done wait= pass=0 pull= joinAttempt=0",
				"task t: at=1 state=running wait= pass=0 pull=merged joinAttempt=1", "evidence a<-t pass", "evidence c<-t pass",
				"effect refuse 409 FAILED_INPUTS_ON_MAIN"}},
		// Site 2b: the failure names a and c, both merged.
		{name: "site2b_inputs_merged", start: msNoFailed(PullRequestOpen, PullRequestMerged), event: NewReport(200, msTReport()),
			want: []string{"task a: at=1 state=done wait= pass=0 pull=merged joinAttempt=0",
				"task c: at=1 state=done wait= pass=0 pull=merged joinAttempt=0",
				"task t: at=1 state=running wait= pass=0 pull=open joinAttempt=1", "evidence a<-t pass", "evidence c<-t pass",
				"effect refuse 409 FAILED_INPUTS_ON_MAIN"}},
		{name: "site2_control_nothing_merged", start: msNoFailed(PullRequestOpen, ""), event: NewReport(200, msTReport()),
			want: []string{"task a: at=1 state=done wait= pass=0 pull= joinAttempt=0",
				"task c: at=1 state=done wait= pass=0 pull= joinAttempt=0",
				"task t: at=1 state=running wait= pass=1 pull=open joinAttempt=1", "evidence a<-t pass", "evidence c<-t pass",
				"effect owe_task task=t place=1", "effect open", "effect notice", "effect end_step task=t result=failed returnedTo=1"}},
		// Site 3: a plan that does not attest.
		{name: "site3_attests_false_merged",
			start: msImplementing(PullRequestMerged, implTest, 2, Tester, "t", ReviewDecision{}, nil, false),
			event: NewReport(200, msTesterReport("m", "m1", nil)),
			want: []string{"task m: at=2 state=running wait= pass=0 pull=merged joinAttempt=0",
				"effect refuse 409 FAILED_INPUTS_ON_MAIN"},
			also: msRefusedUnchanged(msOwnOnMainWords)},
		{name: "site3_control_attests_false_open",
			start: msImplementing(PullRequestOpen, implTest, 2, Tester, "t", ReviewDecision{}, nil, false),
			event: NewReport(200, msTesterReport("m", "m1", nil)),
			want: []string{"task m: at=1 state=running wait= pass=1 pull=open joinAttempt=0",
				"effect owe_task task=m place=1", "effect open", "effect notice", "effect end_step task=m result=failed returnedTo=1"}},
		{name: "site3_attests_false_merged_linked",
			start: readLinked(msImplementing(PullRequestMerged, implReviewMerge, 2, Reviewer, "v", ReviewDecision{}, linked, false)),
			event: NewReport(200, msReviewerReport("m", "m1", "rev-1", VerdictPass)),
			want: []string{"task m: at=3 state=verifying wait= pass=0 pull=merged joinAttempt=0",
				"effect bind_approval task=m head=m1 entry=1 pull=12", "effect notice", "effect take_merge",
				"effect end_step task=m result=passed returnedTo=0"}},
		// Site 5: a passed task's own pull request event, the pull request merged.
		{name: "site5_passed_not_at_end_merged", start: msPassedAt(PullRequestMerged, []LineStep{msImplStep("i"), msRetroStep}),
			event: msPullEvent(msPassedAt(PullRequestMerged, nil)),
			want:  []string{"task b: at=1 state=passed wait= pass=0 pull=merged joinAttempt=0"}},
		// A passed task holds no completion, on main or not (the review of cybermonklabs/legion#11055,
		// F1): its own pull request open at its passed head moves and tells nothing either.
		{name: "site5_passed_open_moves_nothing", start: msPassedAt(PullRequestOpen, []LineStep{msImplStep("i"), msRetroStep}),
			event: msPullEvent(msPassedAt(PullRequestOpen, nil)),
			want:  []string{"task b: at=1 state=passed wait= pass=0 pull=open joinAttempt=0"}},
		// The same event moves a running task to its retro.
		{name: "site5_control_running_open", start: with(msPassedAt(PullRequestOpen, []LineStep{msImplStep("i"), msRetroStep}), func(s *State) {
			s.Tasks[0].State = TaskRunning
		}),
			event: msPullEvent(msPassedAt(PullRequestOpen, nil)),
			want: []string{"task b: at=2 state=held_for_children wait= pass=0 pull=open joinAttempt=0",
				"effect notice", "effect notice", "effect end_step task=b result=passed returnedTo=0"}},
		// Go only: site 5's guard at a passed task's line's end, which the core makes (step.go moveOn,
		// doneState): the event moves nothing.
		{name: "site5_go_only_passed_at_end_merged", start: msPassedAt(PullRequestMerged, []LineStep{msImplStep("i")}),
			event: msPullEvent(msPassedAt(PullRequestMerged, nil)),
			want:  []string{"task b: at=1 state=passed wait= pass=0 pull=merged joinAttempt=0"}},
		{name: "late_completion_cannot_attach_to_a_rejection_of_two_inputs", start: msLateTwo(),
			event: NewReport(200, func() Report {
				r := msReviewerReport("c", "c1", "rev-1", VerdictFail)
				r.FailedTasks = []string{"a", "b"}
				return r
			}()),
			want: []string{"task a: at=1 state=passed wait= pass=0 pull=merged joinAttempt=0",
				"task b: at=1 state=running wait= pass=1 pull=open joinAttempt=0",
				"task c: at=1 state=running wait=attestation pass=0 pull=open joinAttempt=1", "evidence a<-c fail",
				"evidence b<-c fail", "effect refuse 409 ATTESTATION_WAITING"}},
		// Site (i), Go only: an implementer's completion while its own pull request
		// is closed without merging is refused, with its reason, and records nothing; one with no pull request
		// recorded is taken and held, moving nothing.
		{name: "site_i_go_only_closed_pull_request",
			start: msImplementer(msOwnPull(PullRequestClosed, "m", "m1"), PullRequestClosed),
			event: NewReport(200, msImplementerReport()),
			want: []string{"task m: at=1 state=running wait= pass=0 pull=closed joinAttempt=0",
				"effect refuse 409 HANDOFF_NO_PULL_REQUEST"},
			also: msRefusedUnchanged("pull request o/r#12 of task m is closed without merging, so this completion cannot move the task; nothing was recorded. " +
				"Your architect was told of the close and decides this issue's phase. Open a pull request of the task's branch to its base and complete again.")},
		{name: "site_i_go_only_missing_pull_request_held", start: msImplementer(PullRequest{}, ""),
			event: NewReport(200, msImplementerReport()),
			want:  []string{"task m: at=1 state=running wait= pass=0 pull= joinAttempt=0"}},
		{name: "site_i_go_only_control_open", start: msImplementer(msOwnPull(PullRequestOpen, "m", "m1"), PullRequestOpen),
			event: NewReport(200, msImplementerReport()),
			want: []string{"task m: at=2 state=running wait= pass=0 pull=open joinAttempt=0",
				"effect owe_task task=m place=2", "effect open", "effect notice", "effect end_step task=m result=passed returnedTo=0"}},
		// Site (i), Go only: a pull request that can change no more holds no
		// completion. Merged at another head, into any branch, the completion is refused, naming the merged head;
		// at the merged head it applies, whichever branch the pull request merged into.
		{name: "site_i_go_only_merged_other_head_refused", start: msImplementer(msOwnPull(PullRequestMerged, "m", "m0"), ""),
			event: NewReport(200, msImplementerReport()),
			want: []string{"task m: at=1 state=running wait= pass=0 pull= joinAttempt=0",
				"effect refuse 409 HANDOFF_NO_PULL_REQUEST"},
			also: msRefusedUnchanged("pull request o/r#12 of task m is merged at head m0, not at this completion's commit m1, so this completion cannot move the task; nothing was recorded. " +
				"If m0 holds your work, complete again with a report whose head is m0; otherwise tell your architect what m0 lacks: it stops task m with stop_task, then gives a plan version with a new task in its place for that work.")},
		{name: "site_i_go_only_merged_into_issue_branch_own_head_applies", start: msImplementer(msIntoIssue(msOwnPull(PullRequestMerged, "m", "m1")), ""),
			event: NewReport(200, msImplementerReport()),
			want: []string{"task m: at=2 state=running wait= pass=0 pull= joinAttempt=0",
				"effect owe_task task=m place=2", "effect open", "effect notice", "effect end_step task=m result=passed returnedTo=0"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, effects := Step(c.start, c.event)
			if dump := mergedStandsDump(got, effects); c.want != nil && !slices.Equal(dump, c.want) {
				t.Errorf("the step answered\n  %s\nwant\n  %s", strings.Join(dump, "\n  "), strings.Join(c.want, "\n  "))
			}
			if c.also != nil {
				c.also(t, c.start, got, effects)
			}
		})
	}
}

// msIntoIssue is pr merged into another issue's branch.
func msIntoIssue(pr PullRequest) PullRequest {
	pr.MergedIntoIssueBase = true
	return pr
}
