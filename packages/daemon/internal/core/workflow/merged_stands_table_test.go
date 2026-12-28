package workflow

import (
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
)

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

func msATask(pull string) Task {
	return Task{ID: "a", Line: []LineStep{msImplStep("i")}, At: 1, State: TaskPassed, PassedHead: "a1", JoinedHead: "a1",
		JoinedInputs: []Input{{Key: "head:a", Head: "a1"}}, PullState: pull, PullHead: "a1"}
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

func msImplementing(pull string, line []LineStep, place int64, role, claim string, d ReviewDecision, linked []PullRequest,
	attests bool) State {
	s := msBase()
	s.Attests = attests
	s.PullRequest = msOwnPull(pull, "m", "m1")
	s.Tasks = []Task{{ID: "m", Line: line, At: 2, State: TaskRunning, PassedHead: "m1", JoinedHead: "m1",
		JoinedInputs: []Input{{Key: "head:m", Head: "m1"}}, PullState: pull, PullHead: "m1"}}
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

func msCaseALate() State {
	s := msIntegration(PullRequestMerged, msDecision(DecisionChangesRequested, "c1"), nil)
	c := msCIntegration()
	c.Wait = WaitAttestation
	s.Tasks = []Task{msATask(PullRequestMerged), c}
	s.Evidence = []Attestation{{Task: "a", Attester: "c", Position: 1, Entry: 1, Attempt: 1, SourceHead: "a1", ReadHead: "c1",
		Verdict: VerdictFail}}
	return s
}

func msStaleJoin(iState TaskState, pull string) State {
	s := msBase()
	s.PullRequest = msOwnPull(PullRequestOpen, "a", "a2")
	s.Tasks = []Task{
		{ID: "a", Line: []LineStep{msImplStep("i")}, At: 1, State: TaskPassed, PassedHead: "a2", JoinedHead: "a2",
			JoinedInputs: []Input{{Key: "head:a", Head: "a2"}}, PullState: PullRequestOpen, PullHead: "a2"},
		{ID: "i", Line: []LineStep{msTestStep}, At: 1, State: iState, Needs: []string{"a"}, PassedHead: "i1", JoinedHead: "i1",
			JoinedInputs: []Input{{Key: "a", Head: "a1"}}, JoinAttempt: 1, PullState: pull, PullHead: "i1"}}
	s.Runs = []Run{{Task: "a", Place: 1, Role: Implementer, Claim: "i", Entry: 2, Given: true},
		{Task: "i", Place: 1, Role: Tester, Claim: "t", Entry: 1, Given: true}}
	return s
}

func msDoneInput(id, claim, head, pull string) Task {
	return Task{ID: id, Line: []LineStep{msImplStep(claim)}, At: 1, State: TaskDone, PassedHead: head, JoinedHead: head,
		JoinedInputs: []Input{{Key: "head:" + id, Head: head}}, PullState: pull}
}

func msLaterPass(input, attester string, position int64, head, readHead string) Attestation {
	return Attestation{Task: input, Attester: attester, Position: position, Entry: 1, Attempt: 2, Verdict: VerdictPass,
		SourceHead: head, ReadHead: readHead}
}

func msNoFailed(tPull, aPull string) State {
	s := msBase()
	s.PullRequest = msOwnPull(PullRequestOpen, "t", "t1")
	s.Tasks = []Task{msDoneInput("a", "ia", "a1", aPull), msDoneInput("c", "ic", "c1", aPull),
		{ID: "t", Line: []LineStep{msTestStep}, At: 1, State: TaskRunning, Needs: []string{"a", "c"}, JoinedHead: "t0",
			JoinedInputs: []Input{{Key: "a", Head: "a1"}, {Key: "c", Head: "c1"}}, JoinAttempt: 1, PullState: tPull, PullHead: "t1"}}
	s.Runs = []Run{{Task: "a", Place: 1, Role: Implementer, Claim: "ia", Entry: 1, Given: true},
		{Task: "c", Place: 1, Role: Implementer, Claim: "ic", Entry: 1, Given: true},
		{Task: "t", Place: 1, Role: Tester, Claim: "t", Entry: 1, Given: true}}
	s.Evidence = []Attestation{msLaterPass("a", "t", 1, "a1", "t1"), msLaterPass("c", "t", 1, "c1", "t1")}
	return s
}

func msTReport() Report {
	r := msTesterReport("t", "t1", []string{"a", "c"})
	return r
}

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
	return NewPullRequest(200, PullRequestEvent{Task: "b", PullRequest: s.PullRequest})
}

func msLateTwo() State {
	s := msBase()
	s.PullRequest = msOwnPull(PullRequestOpen, "c", "c1")
	b := Task{ID: "b", Line: []LineStep{msImplStep("ib")}, At: 1, State: TaskRunning, Pass: 1, PassedHead: "b1",
		JoinedHead: "b1", JoinedInputs: []Input{{Key: "head:b", Head: "b1"}}, PullState: PullRequestOpen,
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

func msWaitingAt(id string, line []LineStep, at int64, pullHead string, row Row) State {
	s := msBase()
	s.PullRequest = msOwnPull(PullRequestMerged, id, pullHead)
	s.Tasks = []Task{{ID: id, Line: line, At: at, State: TaskRunning, Wait: WaitAttestation, PassedHead: "x1", JoinedHead: "x1",
		PullState: PullRequestMerged, PullHead: pullHead, PullRepo: s.PullRequest.Repo, PullNumber: s.PullRequest.Number}}
	s.Runs = []Run{{Task: id, Place: at, Role: row.Role, Claim: row.Claim, Entry: 1, Given: true}}
	s.Rows = []Row{row}
	return s
}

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
		case EffectStartCarriedTask:
			line = fmt.Sprintf("start_carried_task task=%s", e.CarriedTask)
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

func msDefects(want ...Defect) func(t *testing.T, start, got State, effects []Effect) {
	return func(t *testing.T, _, _ State, effects []Effect) {
		t.Helper()
		if defects := recordedDefects(effects); !reflect.DeepEqual(defects, want) {
			t.Errorf("the step recorded the defects %+v, want %+v", defects, want)
		}
	}
}

// msNamedHead reads the head a refusal of a completion at another head than the merged one names.
var msNamedHead = regexp.MustCompile(`complete again with a report whose head is ([0-9a-z]+)\.`)

// msFollowsNamedRoute checks the refusal of an implementer's completion at another head than its task's merged pull
// request: the refusal is the words given and records nothing, it names no stop_task and no plan version without the
// task, which register_plan refuses for a task with implementation work, and it names the merged head. It then follows
// the refusal. A completion at another head than the named one is refused again, and a completion at the named head
// moves the task to the step after it, whose run carries that head.
func msFollowsNamedRoute(words string, followed []string) func(t *testing.T, start, got State, effects []Effect) {
	return func(t *testing.T, start, got State, effects []Effect) {
		t.Helper()
		msRefusedUnchanged(words)(t, start, got, effects)
		if len(effects) != 1 || effects[0].Kind != EffectRefuse {
			t.Fatalf("the step emitted %+v, want one refusal", effects)
		}
		refusal := effects[0].Refuse
		if refusal.Status != 409 || refusal.Code != "HANDOFF_NO_PULL_REQUEST" {
			t.Errorf("the refusal is %d %s, want 409 HANDOFF_NO_PULL_REQUEST", refusal.Status, refusal.Code)
		}
		for _, forbidden := range []string{"stop_task", "in its place"} {
			if strings.Contains(refusal.Words, forbidden) {
				t.Errorf("the refusal directs to the plan edit register_plan refuses for a task with implementation work (%q): %s", forbidden, refusal.Words)
			}
		}
		if !strings.Contains(refusal.Words, "keeps task m in the plan") {
			t.Errorf("the refusal does not keep task m in the plan: %s", refusal.Words)
		}
		named := msNamedHead.FindStringSubmatch(refusal.Words)
		if named == nil || named[1] != start.PullRequest.Head {
			t.Fatalf("the refusal names the head %v, want the merged head %s: %s", named, start.PullRequest.Head, refusal.Words)
		}
		other := msImplementerReport()
		other.Key, other.Commit = "impl-other", "m2"
		again, otherEffects := Step(got, NewReport(205, other))
		if dump := mergedStandsDump(again, otherEffects); !slices.Equal(dump, []string{
			"task m: at=1 state=running wait= pass=0 pull= joinAttempt=0", "effect refuse 409 HANDOFF_NO_PULL_REQUEST"}) {
			t.Errorf("the completion at m2, a head the refusal does not name, answered\n  %s\nwant the same refusal", strings.Join(dump, "\n  "))
		}
		next := msImplementerReport()
		next.Key, next.Commit = "impl-named", named[1]
		moved, movedEffects := Step(again, NewReport(210, next))
		if dump := mergedStandsDump(moved, movedEffects); !slices.Equal(dump, followed) {
			t.Errorf("the completion at the named head %s answered\n  %s\nwant\n  %s", named[1], strings.Join(dump, "\n  "), strings.Join(followed, "\n  "))
		}
		var ended, owed bool
		for _, e := range movedEffects {
			switch e.Kind {
			case EffectEndStep:
				ended = e.Step.Task == "m" && e.Step.Place == 1 && e.Step.Role == Implementer && e.Step.Result == ResultPassed && e.Step.Commit == named[1]
			case EffectOweTask:
				owed = e.Owe.Task == "m" && e.Owe.Place == 2 && e.Owe.Role == Tester && e.Owe.Report.Head == named[1]
			}
		}
		if !ended || !owed {
			t.Errorf("the completion at %s emitted %+v, want step 1 of task m ended passed at %s and step 2 owed with that head", named[1], movedEffects, named[1])
		}
		if row, ok := rowOf(moved.Rows, "m", 1, Implementer); !ok || row.Commit != named[1] || row.Completed != 210 {
			t.Errorf("the implementer's row of task m is %+v (found %t), want the completion at %s at 210", row, ok, named[1])
		}
	}
}

const (
	msFailureOnMainA  = "role_message to=v body=A review of o/r#13 at head l1 requested changes in task c's step, and every task that step fails, [a], counts as merged, so no return can take that work back. Nothing was sent back. Complete this step with its failure, naming those tasks: Legion records a defect of the issue for each, which the issue's next change carries, and the step goes on as after a pass."
	msFailureOnMainM  = "role_message to=v body=A review of o/r#13 at head l1 requested changes in task m's step, and every task that step fails, [m], counts as merged, so no return can take that work back. Nothing was sent back. Complete this step: Legion records a defect of the issue, which the issue's next change carries, and the step goes on as after a pass. Send no failed_tasks unless this step reads another task's work and that work failed."
	msLinkedUndecided = "role_message to=v body=A review of o/r#13 at head l1 requested changes in task c's step, and task c's own pull request holds no review decision of this round, so the request names no task that step fails. Nothing was recorded. Review task c's own pull request: approve it, or request changes there and name the tasks that fail."
	msMergedOtherHead = "pull request o/r#12 of task m is merged at head m0, not at this completion's commit m1, so this completion cannot move the task; nothing was recorded. " +
		"That merge is task m's work, and only a completion at m0 moves the task: complete again with a report whose head is m0. " +
		"If m0 lacks work of yours, tell your architect what it lacks: it keeps task m in the plan and gives a later plan version that adds a task for that work."
)

func msReportKept(task string, place int64, role, commit, record string) func(t *testing.T, start, got State, effects []Effect) {
	return func(t *testing.T, _, got State, effects []Effect) {
		t.Helper()
		if row := rowAt(got.Rows, task, place, role); row.Commit != commit || row.Record != record {
			t.Errorf("the kept row of task %s is %+v, want the report's commit %s and record %s", task, row, commit, record)
		}
		if last := effects[len(effects)-1]; last.Kind != EffectRefuse || !strings.Contains(last.Refuse.Words, commit) {
			t.Errorf("the last effect is %+v, want a refusal naming the completion's commit %s", last, commit)
		}
	}
}

func TestMergedStandsTable(t *testing.T) {
	t.Parallel()
	implTest := []LineStep{msImplStep("i"), msTestStep}
	implReview := []LineStep{msImplStep("i"), msReviewStep}
	implReviewMerge := []LineStep{msImplStep("i"), msReviewStep, msMergeStep}
	approvedM1 := msDecision(DecisionApproved, "m1")
	linked := []PullRequest{msLinkedRejected}
	b1 := msIntegration(PullRequestMerged, msDecision(DecisionApproved, "c1"), linked)
	b1After, _ := Step(b1, NewReport(200, msReviewerReport("c", "c1", "rev-1")))
	for _, c := range []struct {
		name  string
		start State
		event Event
		want  []string
		also  func(t *testing.T, start, got State, effects []Effect)
	}{
		{name: "row7_c1_own_tester_merged",
			start: msImplementing(PullRequestMerged, implTest, 2, Tester, "t", ReviewDecision{}, nil, true),
			event: NewReport(200, msTesterReport("m", "m1", nil)),
			want: []string{"task m: at=2 state=passed wait= pass=0 pull=merged joinAttempt=0", "evidence m<-m fail",
				"effect record_defect", "effect notice", "effect end_step task=m result=failed returnedTo=0"},
			also: msDefects(Defect{Task: "m", Role: Tester, Head: "m1", Why: "Step 2 (tester) of task m of L-7 failed task m, " +
				"whose work is already on main, so no return can take it back. Its report (record rec-test): tests fail"})},
		{name: "row7_c2_own_reviewer_merged",
			start: msImplementing(PullRequestMerged, implReview, 2, Reviewer, "v", msDecision(DecisionChangesRequested, "m1"), nil, true),
			event: NewReport(200, msReviewerReport("m", "m1", "rev-1")),
			want: []string{"task m: at=2 state=passed wait= pass=0 pull=merged joinAttempt=0", "evidence m<-m fail",
				"effect record_defect", "effect notice", "effect end_step task=m result=failed returnedTo=0"},
			also: msDefects(Defect{Task: "m", Role: Reviewer, Head: "m1", Why: "Step 2 (reviewer) of task m of L-7 failed task m, " +
				"whose work is already on main, so no return can take it back. Its report (record rec-rev): review"})},
		{name: "row8_a_own_rejection_a_merged",
			start: msIntegration(PullRequestMerged, msDecision(DecisionChangesRequested, "c1"), nil),
			event: NewReport(200, msReviewerReport("c", "c1", "rev-1")),
			want: []string{"task a: at=1 state=passed wait= pass=0 pull=merged joinAttempt=0",
				"task c: at=2 state=running wait= pass=0 pull=open joinAttempt=1", "evidence a<-c fail",
				"effect record_defect", "effect owe_task task=c place=2", "effect open", "effect notice",
				"effect end_step task=c result=failed returnedTo=0"},
			also: msDefects(Defect{Task: "a", Role: Reviewer, Head: "c1", Why: "Step 1 (reviewer) of task c of L-7 failed task a, " +
				"whose work is already on main, so no return can take it back. Its report (record rec-rev): review"})},
		{name: "row8_a_late_path", start: msCaseALate(), event: NewReport(200, msReviewerReport("c", "c1", "rev-1")),
			want: []string{"task a: at=1 state=passed wait= pass=0 pull=merged joinAttempt=0",
				"task c: at=1 state=running wait= pass=1 pull=open joinAttempt=2", "evidence a<-c fail",
				"effect report_step", "effect start_carried_task task=c"}},
		{name: "row8_b1_linked_a_merged", start: b1, event: NewReport(200, msReviewerReport("c", "c1", "rev-1")),
			want: []string{"task a: at=1 state=passed wait= pass=0 pull=merged joinAttempt=0",
				"task c: at=1 state=running wait= pass=0 pull=open joinAttempt=1", "evidence a<-c read",
				"told attestation-failure-on-main L-7:3:c:1:1:o/r#13:l1", "effect " + msFailureOnMainA, msRoundC}},
		{name: "row8_b1_linked_a_merged_second_completion", start: b1After,
			event: NewReport(210, msReviewerReport("c", "c1", "rev-2")),
			want: []string{"task a: at=1 state=passed wait= pass=0 pull=merged joinAttempt=0",
				"task c: at=1 state=running wait= pass=0 pull=open joinAttempt=1", "evidence a<-c read",
				"told attestation-failure-on-main L-7:3:c:1:1:o/r#13:l1", msRoundC}},
		{name: "row8_b1pp_linked_own_undecided", start: msIntegration(PullRequestMerged, ReviewDecision{}, linked),
			event: NewReport(200, msReviewerReport("c", "c1", "rev-1")),
			want: []string{"task a: at=1 state=passed wait= pass=0 pull=merged joinAttempt=0",
				"task c: at=1 state=running wait= pass=0 pull=open joinAttempt=1", "evidence a<-c read",
				"told linked-rejection-undecided L-7:3:c:1:1:o/r#13:l1", "effect " + msLinkedUndecided, msRoundC}},
		{name: "site4_b2_implementing_merged_linked",
			start: msImplementing(PullRequestMerged, implReviewMerge, 2, Reviewer, "v", approvedM1, linked, true),
			event: NewReport(200, msReviewerReport("m", "m1", "rev-1")),
			want: []string{"task m: at=2 state=running wait= pass=0 pull=merged joinAttempt=0", "evidence m<-m read",
				"told attestation-failure-on-main L-7:3:m:1:0:o/r#13:l1", "effect " + msFailureOnMainM, msRoundM}},
		{name: "site4_b2_control_open",
			start: msImplementing(PullRequestOpen, implReviewMerge, 2, Reviewer, "v", approvedM1, linked, true),
			event: NewReport(200, msReviewerReport("m", "m1", "rev-1")),
			want: []string{"task m: at=1 state=running wait= pass=1 pull=open joinAttempt=0", "evidence m<-m read",
				"effect owe_task task=m place=1", "effect open", "effect notice", "effect end_step task=m result=failed returnedTo=1"}},
		{name: "site1_stale_join_passed_merged", start: msStaleJoin(TaskPassed, PullRequestMerged), event: NewSettle(300),
			want: []string{"task a: at=1 state=passed wait= pass=0 pull=open joinAttempt=0",
				"task i: at=1 state=running wait= pass=1 pull=merged joinAttempt=2", "effect start_carried_task task=i"}},
		{name: "site1_stale_join_running_merged", start: msStaleJoin(TaskRunning, PullRequestMerged), event: NewSettle(300),
			want: []string{"task a: at=1 state=passed wait= pass=0 pull=open joinAttempt=0",
				"task i: at=1 state=running wait= pass=1 pull=merged joinAttempt=2", "effect start_carried_task task=i"}},
		{name: "site1_control_passed_open", start: msStaleJoin(TaskPassed, PullRequestOpen), event: NewSettle(300),
			want: []string{"task a: at=1 state=passed wait= pass=0 pull=open joinAttempt=0",
				"task i: at=1 state=running wait= pass=1 pull=open joinAttempt=2", "effect start_carried_task task=i"}},
		{name: "site1_go_only_waiting_rejoin_merged",
			start: msWaitingAt("x", []LineStep{msTestStep}, 1, "x1",
				Row{Task: "x", Place: 1, Role: Tester, Claim: "t", Commit: "x1", Verdict: VerdictFail, Completed: 250}),
			event: NewSettle(300),
			want:  []string{"task x: at=1 state=running wait= pass=1 pull=merged joinAttempt=1", "effect start_carried_task task=x"}},
		{name: "site1_go_only_waiting_failed_control_open",
			start: msWaitingOpen("x", []LineStep{msTestStep}, 1, "x1",
				Row{Task: "x", Place: 1, Role: Tester, Claim: "t", Commit: "x1", Verdict: VerdictFail, Completed: 250}),
			event: NewSettle(300),
			want:  []string{"task x: at=1 state=running wait= pass=1 pull=open joinAttempt=1", "effect start_carried_task task=x"}},
		{name: "site1_go_only_review_hold_merged",
			start: msWaitingAt("x", []LineStep{msImplStep("i"), msReviewStep}, 2, "x2",
				Row{Task: "x", Place: 2, Role: Reviewer, Claim: "v", Commit: "x1", Completed: 250, Decision: msDecision(DecisionApproved, "x1")}),
			event: NewSettle(300),
			want: []string{"task x: at=2 state=passed wait= pass=0 pull=merged joinAttempt=0", "effect notice",
				"effect end_step task=x result=passed returnedTo=0"}},
		{name: "site1_go_only_review_hold_merged_merges",
			start: msWaitingAt("x", []LineStep{msImplStep("i"), msReviewStep, msMergeStep}, 2, "x2",
				Row{Task: "x", Place: 2, Role: Reviewer, Claim: "v", Commit: "x1", Completed: 250, Decision: msDecision(DecisionApproved, "x1")}),
			event: NewSettle(300),
			want: []string{"task x: at=3 state=verifying wait= pass=0 pull=merged joinAttempt=0",
				"effect notice", "effect take_merge", "effect end_step task=x result=passed returnedTo=0"}},
		{name: "site2a_t_merged", start: msNoFailed(PullRequestMerged, ""), event: NewReport(200, msTReport()),
			want: []string{"task a: at=1 state=done wait= pass=0 pull= joinAttempt=0",
				"task c: at=1 state=done wait= pass=0 pull= joinAttempt=0",
				"task t: at=1 state=done wait= pass=0 pull=merged joinAttempt=1", "evidence a<-t pass", "evidence c<-t pass",
				"effect record_defect", "effect notice", "effect end_step task=t result=failed returnedTo=0"},
			also: msDefects(Defect{Task: "t", Role: Tester, Head: "t1", Why: "Step 1 (tester) of task t of L-7 failed task t, " +
				"whose work is already on main, so no return can take it back. Its report (record rec-test): tests fail"})},
		{name: "site2b_inputs_merged", start: msNoFailed(PullRequestOpen, PullRequestMerged), event: NewReport(200, msTReport()),
			want: []string{"task a: at=1 state=done wait= pass=0 pull=merged joinAttempt=0",
				"task c: at=1 state=done wait= pass=0 pull=merged joinAttempt=0",
				"task t: at=1 state=done wait= pass=0 pull=open joinAttempt=1", "evidence a<-t pass", "evidence c<-t pass",
				"effect record_defect", "effect record_defect", "effect notice", "effect end_step task=t result=failed returnedTo=0"},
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
		{name: "site3_attests_false_merged",
			start: msImplementing(PullRequestMerged, implTest, 2, Tester, "t", ReviewDecision{}, nil, false),
			event: NewReport(200, msTesterReport("m", "m1", nil)),
			want: []string{"task m: at=2 state=done wait= pass=0 pull=merged joinAttempt=0",
				"effect record_defect", "effect notice", "effect end_step task=m result=failed returnedTo=0"},
			also: msDefects(Defect{Task: "m", Role: Tester, Head: "m1", Why: "Step 2 (tester) of task m of L-7 failed task m, " +
				"whose work is already on main, so no return can take it back. Its report (record rec-test): tests fail"})},
		{name: "site3_attests_false_merged_no_commit",
			start: msImplementing(PullRequestMerged, implTest, 2, Tester, "t", ReviewDecision{}, nil, false),
			event: NewReport(200, msTesterReport("m", "", nil)),
			want: []string{"task m: at=2 state=done wait= pass=0 pull=merged joinAttempt=0",
				"effect record_defect", "effect notice", "effect end_step task=m result=failed returnedTo=0"},
			also: msDefects(Defect{Task: "m", Role: Tester, Head: "m1", Why: "Step 2 (tester) of task m of L-7 failed task m, " +
				"whose work is already on main, so no return can take it back. Its report (record rec-test): tests fail"})},
		{name: "site3_attests_false_merged_named_commit_control",
			start: msImplementing(PullRequestMerged, implTest, 2, Tester, "t", ReviewDecision{}, nil, false),
			event: NewReport(200, msTesterReport("m", "m2", nil)),
			want: []string{"task m: at=2 state=done wait= pass=0 pull=merged joinAttempt=0",
				"effect record_defect", "effect notice", "effect end_step task=m result=failed returnedTo=0"},
			also: msDefects(Defect{Task: "m", Role: Tester, Head: "m2", Why: "Step 2 (tester) of task m of L-7 failed task m, " +
				"whose work is already on main, so no return can take it back. Its report (record rec-test): tests fail"})},
		{name: "site3_control_attests_false_open",
			start: msImplementing(PullRequestOpen, implTest, 2, Tester, "t", ReviewDecision{}, nil, false),
			event: NewReport(200, msTesterReport("m", "m1", nil)),
			want: []string{"task m: at=1 state=running wait= pass=1 pull=open joinAttempt=0",
				"effect owe_task task=m place=1", "effect open", "effect notice", "effect end_step task=m result=failed returnedTo=1"}},
		{name: "site3_attests_false_merged_linked",
			start: msImplementing(PullRequestMerged, implReviewMerge, 2, Reviewer, "v", approvedM1, linked, false),
			event: NewReport(200, msReviewerReport("m", "m1", "rev-1")),
			want: []string{"task m: at=2 state=running wait= pass=0 pull=merged joinAttempt=0",
				"told attestation-failure-on-main L-7:3:m:1:0:o/r#13:l1", "effect " + msFailureOnMainM, msRoundM}},
		{name: "site5_passed_not_at_end_merged", start: msPassedAt(PullRequestMerged, []LineStep{msImplStep("i"), msRetroStep}),
			event: msPullEvent(msPassedAt(PullRequestMerged, nil)),
			want:  []string{"task b: at=1 state=passed wait= pass=0 pull=merged joinAttempt=0"}},
		{name: "site5_passed_open_moves_nothing", start: msPassedAt(PullRequestOpen, []LineStep{msImplStep("i"), msRetroStep}),
			event: msPullEvent(msPassedAt(PullRequestOpen, nil)),
			want:  []string{"task b: at=1 state=passed wait= pass=0 pull=open joinAttempt=0"}},
		{name: "site5_control_running_open", start: with(msPassedAt(PullRequestOpen, []LineStep{msImplStep("i"), msRetroStep}), func(s *State) {
			s.Tasks[0].State = TaskRunning
		}),
			event: msPullEvent(msPassedAt(PullRequestOpen, nil)),
			want: []string{"task b: at=2 state=running wait= pass=0 pull=open joinAttempt=0",
				"effect owe_task task=b place=2", "effect open", "effect notice", "effect end_step task=b result=passed returnedTo=0"}},
		{name: "site5_go_only_passed_at_end_merged", start: msPassedAt(PullRequestMerged, []LineStep{msImplStep("i")}),
			event: msPullEvent(msPassedAt(PullRequestMerged, nil)),
			want:  []string{"task b: at=1 state=passed wait= pass=0 pull=merged joinAttempt=0"}},
		{name: "late_review_go_only_skips_merged_input", start: msLateTwo(),
			event: NewReport(200, func() Report {
				r := msReviewerReport("c", "c1", "rev-1")
				r.FailedTasks = []string{"a", "b"}
				return r
			}()),
			want: []string{"task a: at=1 state=passed wait= pass=0 pull=merged joinAttempt=0",
				"task b: at=1 state=running wait= pass=1 pull=open joinAttempt=0",
				"task c: at=1 state=running wait=attestation pass=0 pull=open joinAttempt=1", "evidence a<-c fail",
				"evidence b<-c fail", "effect record_defect", "effect late_review to=ib task=b", "effect report_step"},
			also: msDefects(Defect{Task: "a", Role: Reviewer, Head: "c1", Why: "Step 1 (reviewer) of task c of L-7 failed task a, " +
				"whose work is already on main, so no return can take it back. Its report (record rec-rev): review"})},
		{name: "site_i_go_only_closed_pull_request",
			start: msImplementer(msOwnPull(PullRequestClosed, "m", "m1"), PullRequestClosed),
			event: NewReport(200, msImplementerReport()),
			want: []string{"task m: at=1 state=running wait= pass=0 pull=closed joinAttempt=0",
				"effect refuse 409 HANDOFF_NO_PULL_REQUEST"},
			also: msRefusedUnchanged("pull request o/r#12 of task m is closed without merging, so this completion cannot move the task; nothing was recorded. " +
				"Your architect was told of the close and decides this issue's phase. Open a pull request of the task's branch to its base and complete again.")},
		{name: "site_i_go_only_missing_pull_request_kept_and_refused", start: msImplementer(PullRequest{}, ""),
			event: NewReport(200, msImplementerReport()),
			want: []string{"task m: at=1 state=running wait= pass=0 pull= joinAttempt=0",
				"effect refuse 409 HANDOFF_NO_PULL_REQUEST"},
			also: msReportKept("m", 1, Implementer, "m1", "rec-impl")},
		{name: "site_i_go_only_control_open", start: msImplementer(msOwnPull(PullRequestOpen, "m", "m1"), PullRequestOpen),
			event: NewReport(200, msImplementerReport()),
			want: []string{"task m: at=2 state=running wait= pass=0 pull=open joinAttempt=0",
				"effect owe_task task=m place=2", "effect open", "effect notice", "effect end_step task=m result=passed returnedTo=0"}},
		{name: "site_i_go_only_merged_other_head_refused", start: msImplementer(msOwnPull(PullRequestMerged, "m", "m0"), ""),
			event: NewReport(200, msImplementerReport()),
			want: []string{"task m: at=1 state=running wait= pass=0 pull= joinAttempt=0",
				"effect refuse 409 HANDOFF_NO_PULL_REQUEST"},
			also: msRefusedUnchanged(msMergedOtherHead)},
		{name: "site_i_go_only_merged_other_head_follows_named_route", start: msImplementer(msOwnPull(PullRequestMerged, "m", "m0"), ""),
			event: NewReport(200, msImplementerReport()),
			want: []string{"task m: at=1 state=running wait= pass=0 pull= joinAttempt=0",
				"effect refuse 409 HANDOFF_NO_PULL_REQUEST"},
			also: msFollowsNamedRoute(msMergedOtherHead, []string{"task m: at=2 state=running wait= pass=0 pull= joinAttempt=0",
				"effect owe_task task=m place=2", "effect open", "effect notice", "effect end_step task=m result=passed returnedTo=0"})},
		{name: "site_i_go_only_merged_own_head_applies", start: msImplementer(msOwnPull(PullRequestMerged, "m", "m1"), ""),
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
