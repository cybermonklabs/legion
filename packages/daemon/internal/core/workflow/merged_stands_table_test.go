package workflow

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// The rules of work on main: a current failure that names merged work stands, the issue records a
// defect of that work, and where the failure names only merged work its step goes on as after a pass
// (row 7, as R7 restates it); a rejection that returns nothing tells the reviewer once (row 8); no
// step changes a task whose own pull request merged to main except to close it (sites 1-5); an
// implementer's completion that no pull request lets move is refused (site (i)). Each case not marked
// "Go only" or "R7" is the state and event of the same label in the Lean copy's trace Row78.lean (a
// scratch file outside this tree), and want is the trace's output for it (Row78.out) line for line, in
// mergedStandsDump's form (the trace's dump). A case marked "Go only" has no trace, and one marked
// "R7" is a traced state whose failure of merged work stands (doc.go, "To take a failure of work on
// main"), which the trace predates: the want of each is the rule's.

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

func msReviewerReport(task, commit, key string) Report {
	return Report{Key: key, Claim: "v", Role: Reviewer, Task: task, Generation: 3, Serving: 3, Entry: 1, Commit: commit,
		Summary: "review", Body: `{"review":1}`, Record: "rec-rev", Version: 1, Session: "s-rev"}
}

// msVerdict is r with the verdict verdict, which a reviewer sends since LEGION's ruling of 2026-12-20
// 12:42:04Z (api's handoff route).
func msVerdict(r Report, verdict string) Report {
	r.Verdict = verdict
	return r
}

// msNamed is r naming failed as the tasks it fails.
func msNamed(r Report, failed ...string) Report {
	r.FailedTasks = failed
	return r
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

// msCaseALate: row 8 (a) with c already waiting for attestation, a's failure at c1 kept: the late
// path. a went back for that failure, which raised its count of returns to 1 and left its gap at 0
// (Task.PassGap), and its fail keeps the receipt of that return under that gap
// (Attestation.ReturnedFor), so the request still joins c again (returnedFailure).
func msCaseALate() State {
	s := msIntegration(PullRequestMerged, msDecision(DecisionChangesRequested, "c1"), nil)
	c := msCIntegration()
	c.Wait = WaitAttestation
	a := msATask(PullRequestMerged)
	a.Pass = 1
	s.Tasks = []Task{a, c}
	s.Evidence = []Attestation{{Task: "a", Attester: "c", Position: 1, Entry: 1, Attempt: 1, SourceHead: "a1", ReadHead: "c1",
		Verdict: VerdictFail, ReturnedFor: receiptKey(1, 1, true, 0), ReturnedKnown: true}}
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

func msPullEvent(s State) Event {
	return NewPullRequest(200, PullRequestEvent{Task: "b", PullRequest: s.PullRequest, Own: true})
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
func msWaitingAt(id string, line []LineStep, at int64, pullHead string, row Row) State {
	s := msBase()
	s.PullRequest = msOwnPull(PullRequestMerged, id, pullHead)
	s.Tasks = []Task{{ID: id, Line: line, At: at, State: TaskRunning, Wait: WaitAttestation, PassedHead: "x1", JoinedHead: "x1",
		PullState: PullRequestMerged, PullHead: pullHead}}
	s.Runs = []Run{{Task: id, Place: at, Role: row.Role, Claim: row.Claim, Entry: 1, Given: true}}
	s.Rows = []Row{row}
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
		case EffectOweTask:
			line = fmt.Sprintf("owe_task task=%s place=%d", e.Owe.Task, e.Owe.Place)
		case EffectEndStep:
			line = fmt.Sprintf("end_step task=%s result=%s returnedTo=%d", e.Step.Task, e.Step.Result, e.Step.ReturnedTo)
		case EffectRoleMessage:
			line = fmt.Sprintf("role_message to=%s body=%s", e.Message.To, e.Message.Body)
		case EffectJoin:
			line = fmt.Sprintf("join task=%s attempt=%d", e.Join.Task, e.Join.Attempt)
		case EffectLateReview:
			line = fmt.Sprintf("late_review to=%s task=%s", e.Late.Claim, e.Late.Task)
		case EffectRound:
			line = fmt.Sprintf("round to=%s task=%s place=%d entry=%d", e.Owe.Claim, e.Owe.Task, e.Owe.Place, e.Owe.Entry)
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

// msDefects checks that the step recorded the defects want, in order (recordedDefects).
func msDefects(want ...Defect) func(t *testing.T, start, got State, effects []Effect) {
	return func(t *testing.T, _, _ State, effects []Effect) {
		t.Helper()
		if defects := recordedDefects(effects); !reflect.DeepEqual(defects, want) {
			t.Errorf("the step recorded the defects %+v, want %+v", defects, want)
		}
	}
}

const (
	// msRequestOnMainA and msRequestOnMainC1 are what c's reviewer is told of a request for changes,
	// of the linked o/r#13 at l1 or of c's own pull request at c1, that fails only a, whose work is on
	// main; msRequestOnMainM, what m's reviewer is told of o/r#13's request while m's own work is on
	// main (spec v135, "A review round": no review on GitHub decides the round).
	msRequestOnMainA  = "role_message to=v body=A review of o/r#13 at head l1 requested changes in task c's step, and every task the request fails, [a], is already on main, so no return can take that work back. Nothing was sent back. Complete this step with your verdict: a pass records nothing, and a fail records a defect of the issue for each task it fails, which the issue's next change carries; name the tasks it fails where the step attests more than one."
	msRequestOnMainC1 = "role_message to=v body=A review of task c's pull request at head c1 requested changes in task c's step, and every task the request fails, [a], is already on main, so no return can take that work back. Nothing was sent back. Complete this step with your verdict: a pass records nothing, and a fail records a defect of the issue for each task it fails, which the issue's next change carries; name the tasks it fails where the step attests more than one."
	msRequestOnMainM  = "role_message to=v body=A review of o/r#13 at head l1 requested changes in task m's step. Task m's own work is already on main, and a request for changes on GitHub does not decide this step: the verdict of its completion does. A pass records nothing. A fail records a defect of the issue, which the issue's next change carries. Nothing was sent back."
	msOwnRequestM1    = "role_message to=v body=A review of task m's pull request at head m1 requested changes in task m's step. Task m's own work is already on main, and a request for changes on GitHub does not decide this step: the verdict of its completion does. A pass records nothing. A fail records a defect of the issue, which the issue's next change carries. Nothing was sent back."
	msLinkedUndecided = "role_message to=v body=A review of o/r#13 at head l1 requested changes in task c's step, and task c's own pull request holds no review decision of this round, so the request names no task that step fails. Nothing was recorded. Review task c's own pull request: approve it, or request changes there and name the tasks that fail."
	// msStandsM and msStandsT are what the agent of the failed step is told once its fail stands
	// (tellFailStands): m's tester of m's own work, t's tester of a and c; msToldMTester and msToldT
	// are their told marks, which name the tester (tellOnce), and msToldM is the told mark of m's
	// reviewer at m1, which names no role.
	msStandsM     = "role_message to=t body=The fail of task m's step at head m1 stands, and task m's own work is already on main, so no return can take that work back. Legion recorded a defect of the issue for it, which the issue's next change carries."
	msStandsT     = "role_message to=t body=The fail of task t's step at head t1 stands, and the work of the tasks it fails, [a c], is already on main, so no return can take that work back. Legion recorded a defect of the issue for each, which the issue's next change carries."
	msToldM       = "told attestation-failure-on-main L-7:3:m:1:0:task m's pull request:m1"
	msToldMTester = "told attestation-failure-on-main L-7:3:m:tester:1:0:task m's pull request:m1"
	msToldT       = "told attestation-failure-on-main L-7:3:t:tester:1:1:task t's pull request:t1"
)

func TestMergedStandsTable(t *testing.T) {
	t.Parallel()
	implTest := []LineStep{msImplStep("i"), msTestStep}
	implReview := []LineStep{msImplStep("i"), msReviewStep}
	implReviewMerge := []LineStep{msImplStep("i"), msReviewStep, msMergeStep}
	approvedM1 := msDecision(DecisionApproved, "m1")
	linked := []PullRequest{msLinkedRejected}
	b1 := msIntegration(PullRequestMerged, msDecision(DecisionApproved, "c1"), linked)
	b1After, _ := Step(b1, NewReport(200, msReviewerReport("c", "c1", "rev-1")))
	// m's own pull request merged into another issue's branch, which is no merge of its work (the
	// spec's R24 at v105): the merged-gate port's onMainByOwnPullRequest.
	issueBase := msImplementing(PullRequestMerged, implTest, 2, Tester, "t", ReviewDecision{}, nil, true)
	issueBase.PullRequest.MergedIntoIssueBase, issueBase.Tasks[0].PullMergedIntoIssueBase = true, true
	for _, c := range []struct {
		name  string
		start State
		event Event
		want  []string
		also  func(t *testing.T, start, got State, effects []Effect)
	}{
		// Row 7 (c1), R7: m's own tester fails m, whose own pull request merged. The failure stands: m's
		// defect is recorded, the tester is told once, and m goes past its tester, passed, as its own
		// tester's fail keeps it from done.
		{name: "row7_c1_own_tester_merged",
			start: msImplementing(PullRequestMerged, implTest, 2, Tester, "t", ReviewDecision{}, nil, true),
			event: NewReport(200, msTesterReport("m", "m1", nil)),
			want: []string{"task m: at=2 state=passed wait= pass=0 pull=merged joinAttempt=0", "evidence m<-m fail", msToldMTester,
				"effect record_defect", "effect " + msStandsM, "effect notice", "effect end_step task=m result=failed returnedTo=0"},
			also: msDefects(Defect{Task: "m", Role: Tester, Head: "m1", Why: "Step 2 (tester) of task m of L-7 failed task m, " +
				"whose work is already on main, so no return can take it back. Its report (record rec-test): tests fail"})},
		{name: "row7_c1_control_open",
			start: msImplementing(PullRequestOpen, implTest, 2, Tester, "t", ReviewDecision{}, nil, true),
			event: NewReport(200, msTesterReport("m", "m1", nil)),
			want: []string{"task m: at=1 state=running wait= pass=1 pull=open joinAttempt=0", "evidence m<-m fail",
				"effect owe_task task=m place=1", "effect open", "effect notice", "effect end_step task=m result=failed returnedTo=1"}},
		// The control of row7_c1 the copy traced at s2 (row8-check.md: "m merged into another issue's
		// branch (pullMergedIntoIssueBase): returned, which is correct (R24)"): m returns.
		{name: "row7_c1_control_issue_base", start: issueBase, event: NewReport(200, msTesterReport("m", "m1", nil)),
			want: []string{"task m: at=1 state=running wait= pass=1 pull=merged joinAttempt=0", "evidence m<-m fail",
				"effect owe_task task=m place=1", "effect open", "effect notice", "effect end_step task=m result=failed returnedTo=1"}},
		// Row 7 (c2): m's own reviewer completes, naming nothing and giving no verdict, beside a request
		// for changes on m, whose own pull request merged. The report alone decides a step of work on
		// main (spec v135, "A review round"): the request records nothing and is told the reviewer once;
		// the completion passes, attesting m, which is done.
		{name: "row7_c2_own_reviewer_merged",
			start: msImplementing(PullRequestMerged, implReview, 2, Reviewer, "v", msDecision(DecisionChangesRequested, "m1"), nil, true),
			event: NewReport(200, msReviewerReport("m", "m1", "rev-1")),
			want: []string{"task m: at=2 state=done wait= pass=0 pull=merged joinAttempt=0", "evidence m<-m pass", msToldM,
				"effect " + msOwnRequestM1, "effect notice", "effect end_step task=m result=passed returnedTo=0"},
			also: msDefects()},
		// The same completion with the verdict fail: the fail stands, m's defect is recorded holding the
		// review's report, the reviewer is told once, and m goes past its review.
		{name: "row7_c2_own_reviewer_fail_merged",
			start: msImplementing(PullRequestMerged, implReview, 2, Reviewer, "v", msDecision(DecisionChangesRequested, "m1"), nil, true),
			event: NewReport(200, msVerdict(msReviewerReport("m", "m1", "rev-1"), VerdictFail)),
			want: []string{"task m: at=2 state=passed wait= pass=0 pull=merged joinAttempt=0", "evidence m<-m fail", msToldM,
				"effect record_defect", "effect role_message to=v body=The fail of task m's step at head m1 stands, and task m's own work is already on main, so no return can take that work back. Legion recorded a defect of the issue for it, which the issue's next change carries.",
				"effect notice", "effect end_step task=m result=failed returnedTo=0"},
			also: msDefects(Defect{Task: "m", Role: Reviewer, Head: "m1", Why: "Step 2 (reviewer) of task m of L-7 failed task m, " +
				"whose work is already on main, so no return can take it back. Its report (record rec-rev): review"})},
		// Row 8 (a): c's own request for changes fails a, whose own pull request merged, and c's reviewer
		// completes naming nothing. a's work is on main, so GitHub does not decide c's step and c's report
		// does (LEGION 2026-12-20 18:41Z): the request records no defect and is told c's reviewer once, and
		// c's pass attests a and moves c on, waiting at its merge's gate for the read of its own head.
		{name: "row8_a_own_rejection_a_merged",
			start: msIntegration(PullRequestMerged, msDecision(DecisionChangesRequested, "c1"), nil),
			event: NewReport(200, msReviewerReport("c", "c1", "rev-1")),
			want: []string{"task a: at=1 state=done wait= pass=0 pull=merged joinAttempt=0",
				"task c: at=1 state=running wait=attestation pass=0 pull=open joinAttempt=1", "evidence a<-c pass",
				"told attestation-failure-on-main L-7:3:c:1:1:task c's pull request:c1",
				"effect " + msRequestOnMainC1, "effect read_attestations", "effect end_step task=c result=passed returnedTo=0"},
			also: msDefects()},
		// The same completion naming a: the reviewer's fail of a stands, a's defect is recorded, and c
		// goes on as after a pass, waiting at its merge's gate for the read of its own head.
		{name: "row8_a_own_rejection_a_merged_named",
			start: msIntegration(PullRequestMerged, msDecision(DecisionChangesRequested, "c1"), nil),
			event: NewReport(200, msNamed(msReviewerReport("c", "c1", "rev-1"), "a")),
			want: []string{"task a: at=1 state=passed wait= pass=0 pull=merged joinAttempt=0",
				"task c: at=1 state=running wait=attestation pass=0 pull=open joinAttempt=1", "evidence a<-c fail",
				"told attestation-failure-on-main L-7:3:c:1:1:task c's pull request:c1",
				"effect record_defect", "effect role_message to=v body=The fail of task c's step at head c1 stands, and the work of the tasks it fails, [a], is already on main, so no return can take that work back. Legion recorded a defect of the issue for each, which the issue's next change carries.",
				"effect read_attestations", "effect end_step task=c result=failed returnedTo=0"},
			also: msDefects(Defect{Task: "a", Role: Reviewer, Head: "c1", Why: "Step 1 (reviewer) of task c of L-7 failed task a, " +
				"whose work is already on main, so no return can take it back. Its report (record rec-rev): review"})},
		// The rejection returned a before it merged, raising a's count of returns to 1: that earlier
		// failure still requires a rejoin, and a's fail keeps the receipt of the return it made under
		// that count (returnedFailure).
		{name: "row8_a_late_path", start: msCaseALate(), event: NewReport(200, msReviewerReport("c", "c1", "rev-1")),
			want: []string{"task a: at=1 state=passed wait= pass=1 pull=merged joinAttempt=0",
				"task c: at=1 state=running wait=join pass=1 pull=open joinAttempt=2", "evidence a<-c fail",
				"effect report_step", "effect join task=c attempt=2"}},
		// Row 8 (b1): a linked pull request's rejection fails only a, merged. a's work is on main, so c's
		// report decides (LEGION 2026-12-20 18:41Z): the request is told once, and c's pass attests a,
		// which is done, and moves c on to its merge's gate.
		{name: "row8_b1_linked_a_merged", start: b1, event: NewReport(200, msReviewerReport("c", "c1", "rev-1")),
			want: []string{"task a: at=1 state=done wait= pass=0 pull=merged joinAttempt=0",
				"task c: at=1 state=running wait=attestation pass=0 pull=open joinAttempt=1", "evidence a<-c pass",
				"told attestation-failure-on-main L-7:3:c:1:1:o/r#13:l1", "effect " + msRequestOnMainA,
				"effect read_attestations", "effect end_step task=c result=passed returnedTo=0"}},
		// A second completion of the step c already passed finds c waiting at its gate: it is refused,
		// unspent, and tells nothing again.
		{name: "row8_b1_linked_a_merged_second_completion", start: b1After,
			event: NewReport(210, msReviewerReport("c", "c1", "rev-2")),
			want: []string{"task a: at=1 state=done wait= pass=0 pull=merged joinAttempt=0",
				"task c: at=1 state=running wait=attestation pass=0 pull=open joinAttempt=1", "evidence a<-c pass",
				"told attestation-failure-on-main L-7:3:c:1:1:o/r#13:l1", "effect refuse 409 ATTESTATION_WAITING"}},
		{name: "row8_b1_control_a_open",
			start: msIntegration(PullRequestOpen, msDecision(DecisionApproved, "c1"), linked),
			event: NewReport(200, msReviewerReport("c", "c1", "rev-1")),
			want: []string{"task a: at=1 state=running wait= pass=1 pull=open joinAttempt=0",
				"task c: at=1 state=running wait=attestation pass=0 pull=open joinAttempt=1", "evidence a<-c fail",
				"effect owe_task task=a place=1", "effect open", "effect end_step task=c result=failed returnedTo=0"}},
		// Row 8 (b1''): a linked rejection while c's own row holds no decision. a's work is on main, so c's
		// report decides: the request is told once in the inputs' words (it names no task GitHub could
		// fail, and decides nothing), and c's pass moves it on.
		{name: "row8_b1pp_linked_own_undecided", start: msIntegration(PullRequestMerged, ReviewDecision{}, linked),
			event: NewReport(200, msReviewerReport("c", "c1", "rev-1")),
			want: []string{"task a: at=1 state=done wait= pass=0 pull=merged joinAttempt=0",
				"task c: at=1 state=running wait=attestation pass=0 pull=open joinAttempt=1", "evidence a<-c pass",
				"told attestation-failure-on-main L-7:3:c:1:1:o/r#13:l1", "effect " + msRequestOnMainA,
				"effect read_attestations", "effect end_step task=c result=passed returnedTo=0"}},
		// Row 8 (b2), site 4: a linked request for changes beside m's own approval, m implementing, its
		// own pull request merged. The report alone decides m's step (spec v135, "A review round"): the
		// request is told the reviewer once, and the pass attests m and moves it into its merge, which
		// takes the merge already made.
		{name: "site4_b2_implementing_merged_linked",
			start: msImplementing(PullRequestMerged, implReviewMerge, 2, Reviewer, "v", approvedM1, linked, true),
			event: NewReport(200, msReviewerReport("m", "m1", "rev-1")),
			want: []string{"task m: at=3 state=verifying wait= pass=0 pull=merged joinAttempt=0", "evidence m<-m pass",
				"told attestation-failure-on-main L-7:3:m:1:0:o/r#13:l1", "effect " + msRequestOnMainM, "effect notice",
				"effect take_merge", "effect end_step task=m result=passed returnedTo=0"}},
		{name: "site4_b2_control_open",
			start: msImplementing(PullRequestOpen, implReviewMerge, 2, Reviewer, "v", approvedM1, linked, true),
			event: NewReport(200, msReviewerReport("m", "m1", "rev-1")),
			want: []string{"task m: at=1 state=running wait= pass=1 pull=open joinAttempt=0", "evidence m<-m read",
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
		// The held failure has no recorded defect, so a later merge does not turn it into one.
		{name: "site1_go_only_waiting_rejoin_merged",
			start: msWaitingAt("x", []LineStep{msTestStep}, 1, "x1",
				Row{Task: "x", Place: 1, Role: Tester, Claim: "t", Commit: "x1", Verdict: VerdictFail, Completed: 250}),
			event: NewSettle(300),
			want:  []string{"task x: at=1 state=running wait=join pass=1 pull=merged joinAttempt=1", "effect join task=x attempt=1"}},
		{name: "site1_go_only_waiting_failed_control_open",
			start: msWaitingOpen("x", []LineStep{msTestStep}, 1, "x1",
				Row{Task: "x", Place: 1, Role: Tester, Claim: "t", Commit: "x1", Verdict: VerdictFail, Completed: 250}),
			event: NewSettle(300),
			want:  []string{"task x: at=1 state=running wait=join pass=1 pull=open joinAttempt=1", "effect join task=x attempt=1"}},
		// Go only: site 1's third clause (the copy's Step.lean): x implements and waits for
		// attestation at its review, approved at another head than its merged pull request's: its wait is not
		// held for the review, and it moves on.
		{name: "site1_go_only_review_hold_merged",
			start: msWaitingAt("x", []LineStep{msImplStep("i"), msReviewStep}, 2, "x2",
				Row{Task: "x", Place: 2, Role: Reviewer, Claim: "v", Commit: "x1", Completed: 250, Decision: msDecision(DecisionApproved, "x1")}),
			event: NewSettle(300),
			want: []string{"task x: at=2 state=passed wait= pass=0 pull=merged joinAttempt=0", "effect notice",
				"effect end_step task=x result=passed returnedTo=0"}},
		// Go only: the same for x whose line merges (the copy's Step.lean:479-482 and its mergeAttested,
		// merged-gate item 3): x moves on, its gate opens on its own merge, and its merge takes the merge
		// already made (the state's pull request is x's own, merged to main). No read of x's head is asked
		// at its gate: its work is on main (row 7b of Main9982.lean, mergeAttested).
		{name: "site1_go_only_review_hold_merged_merges",
			start: msWaitingAt("x", []LineStep{msImplStep("i"), msReviewStep, msMergeStep}, 2, "x2",
				Row{Task: "x", Place: 2, Role: Reviewer, Claim: "v", Commit: "x1", Completed: 250, Decision: msDecision(DecisionApproved, "x1")}),
			event: NewSettle(300),
			want: []string{"task x: at=3 state=verifying wait= pass=0 pull=merged joinAttempt=0",
				"effect notice", "effect take_merge", "effect end_step task=x result=passed returnedTo=0"}},
		// Site 2a, R7: t's failure records no failed input, and t's own pull request merged. No input
		// goes back, and t, whose work is on main, never does: its own defect is recorded, its tester is
		// told once, and it goes on past its one step.
		{name: "site2a_t_merged", start: msNoFailed(PullRequestMerged, ""), event: NewReport(200, msTReport()),
			want: []string{"task a: at=1 state=done wait= pass=0 pull= joinAttempt=0",
				"task c: at=1 state=done wait= pass=0 pull= joinAttempt=0",
				"task t: at=1 state=passed wait= pass=0 pull=merged joinAttempt=1", "evidence a<-t pass", "evidence c<-t pass", msToldT,
				"effect record_defect", "effect role_message to=t body=The fail of task t's step at head t1 stands, and task t's own work is already on main, so no return can take that work back. Legion recorded a defect of the issue for it, which the issue's next change carries.",
				"effect notice", "effect end_step task=t result=failed returnedTo=0", "effect read_attestations"},
			also: msDefects(Defect{Task: "t", Role: Tester, Head: "t1", Why: "Step 1 (tester) of task t of L-7 failed task t, " +
				"whose work is already on main, so no return can take it back. Its report (record rec-test): tests fail"})},
		// Site 2b, R7: the failure names a and c, both merged. It stands: a defect of each is recorded,
		// t's tester is told once, and t goes on past its one step.
		{name: "site2b_inputs_merged", start: msNoFailed(PullRequestOpen, PullRequestMerged), event: NewReport(200, msTReport()),
			want: []string{"task a: at=1 state=done wait= pass=0 pull=merged joinAttempt=0",
				"task c: at=1 state=done wait= pass=0 pull=merged joinAttempt=0",
				"task t: at=1 state=passed wait= pass=0 pull=open joinAttempt=1", "evidence a<-t pass", "evidence c<-t pass", msToldT,
				"effect record_defect", "effect record_defect", "effect " + msStandsT, "effect notice",
				"effect end_step task=t result=failed returnedTo=0", "effect read_attestations"},
			also: msDefects(
				Defect{Task: "a", Role: Tester, Head: "t1", Why: "Step 1 (tester) of task t of L-7 failed task a, " +
					"whose work is already on main, so no return can take it back. Its report (record rec-test): tests fail"},
				Defect{Task: "c", Role: Tester, Head: "t1", Why: "Step 1 (tester) of task t of L-7 failed task c, " +
					"whose work is already on main, so no return can take it back. Its report (record rec-test): tests fail"})},
		{name: "site2_control_nothing_merged", start: msNoFailed(PullRequestOpen, ""), event: NewReport(200, msTReport()),
			want: []string{"task a: at=1 state=done wait= pass=0 pull= joinAttempt=0",
				"task c: at=1 state=done wait= pass=0 pull= joinAttempt=0",
				"task t: at=1 state=running wait= pass=1 pull=open joinAttempt=1", "evidence a<-t pass", "evidence c<-t pass",
				"effect owe_task task=t place=1", "effect open", "effect notice", "effect end_step task=t result=failed returnedTo=1"}},
		// Site 3, R7: a plan that does not attest. m's own tester's failure stands: m's defect is
		// recorded, the tester is told once, and m goes past its tester, done.
		{name: "site3_attests_false_merged",
			start: msImplementing(PullRequestMerged, implTest, 2, Tester, "t", ReviewDecision{}, nil, false),
			event: NewReport(200, msTesterReport("m", "m1", nil)),
			want: []string{"task m: at=2 state=done wait= pass=0 pull=merged joinAttempt=0", msToldMTester,
				"effect record_defect", "effect " + msStandsM, "effect notice", "effect end_step task=m result=failed returnedTo=0"},
			also: msDefects(Defect{Task: "m", Role: Tester, Head: "m1", Why: "Step 2 (tester) of task m of L-7 failed task m, " +
				"whose work is already on main, so no return can take it back. Its report (record rec-test): tests fail"})},
		{name: "site3_control_attests_false_open",
			start: msImplementing(PullRequestOpen, implTest, 2, Tester, "t", ReviewDecision{}, nil, false),
			event: NewReport(200, msTesterReport("m", "m1", nil)),
			want: []string{"task m: at=1 state=running wait= pass=1 pull=open joinAttempt=0",
				"effect owe_task task=m place=1", "effect open", "effect notice", "effect end_step task=m result=failed returnedTo=1"}},
		// The same as site 4 on a plan that does not attest: the request is told once, and the pass
		// moves m into its merge, which takes the merge already made.
		{name: "site3_attests_false_merged_linked",
			start: msImplementing(PullRequestMerged, implReviewMerge, 2, Reviewer, "v", approvedM1, linked, false),
			event: NewReport(200, msReviewerReport("m", "m1", "rev-1")),
			want: []string{"task m: at=3 state=verifying wait= pass=0 pull=merged joinAttempt=0",
				"told attestation-failure-on-main L-7:3:m:1:0:o/r#13:l1", "effect " + msRequestOnMainM, "effect notice",
				"effect take_merge", "effect end_step task=m result=passed returnedTo=0"}},
		// Site 5: a passed task's own pull request event, the pull request merged.
		{name: "site5_passed_not_at_end_merged", start: msPassedAt(PullRequestMerged, []LineStep{msImplStep("i"), msRetroStep}),
			event: msPullEvent(msPassedAt(PullRequestMerged, nil)),
			want:  []string{"task b: at=1 state=passed wait= pass=0 pull=merged joinAttempt=0"}},
		{name: "site5_control_open", start: msPassedAt(PullRequestOpen, []LineStep{msImplStep("i"), msRetroStep}),
			event: msPullEvent(msPassedAt(PullRequestOpen, nil)),
			want: []string{"task b: at=2 state=held_for_children wait= pass=0 pull=open joinAttempt=0",
				"effect notice", "effect notice", "effect end_step task=b result=passed returnedTo=0"}},
		// Go only: site 5's guard at a passed task's line's end, which the core makes (step.go moveOn,
		// doneState): the event moves nothing.
		{name: "site5_go_only_passed_at_end_merged", start: msPassedAt(PullRequestMerged, []LineStep{msImplStep("i")}),
			event: msPullEvent(msPassedAt(PullRequestMerged, nil)),
			want:  []string{"task b: at=1 state=passed wait= pass=0 pull=merged joinAttempt=0"}},
		// Go only: the late review tells no input on main by its own pull request (the copy's
		// Attest.lean tellLateReview): a, merged and never returned, is told nothing;
		// b, returned and running again, is told.
		{name: "late_review_go_only_skips_merged_input", start: msLateTwo(),
			event: NewReport(200, func() Report {
				r := msReviewerReport("c", "c1", "rev-1")
				r.FailedTasks = []string{"a", "b"}
				return r
			}()),
			want: []string{"task a: at=1 state=passed wait= pass=0 pull=merged joinAttempt=0",
				"task b: at=1 state=running wait= pass=1 pull=open joinAttempt=0",
				"task c: at=1 state=running wait=attestation pass=0 pull=open joinAttempt=1", "evidence a<-c fail",
				"evidence b<-c fail", "effect late_review to=ib task=b", "effect report_step"}},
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
				"If m0 holds your work, complete again with a report whose head is m0; otherwise your architect decides this issue's phase.")},
		{name: "site_i_go_only_merged_into_issue_branch_own_head_applies", start: msImplementer(msIntoIssue(msOwnPull(PullRequestMerged, "m", "m1")), ""),
			event: NewReport(200, msImplementerReport()),
			want: []string{"task m: at=2 state=running wait= pass=0 pull= joinAttempt=0",
				"effect owe_task task=m place=2", "effect open", "effect notice", "effect end_step task=m result=passed returnedTo=0"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, effects := Step(c.start, c.event)
			if dump := mergedStandsDump(got, effects); !slices.Equal(dump, c.want) {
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
