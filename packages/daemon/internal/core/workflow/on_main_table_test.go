package workflow

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

// "On main" is one per-task fact, R7's two ways at once (onMain). A task whose own pull request is
// open, whose last passed head the loader found on the issue's base branch (PassedHeadOnMain), stands
// as every rule of merged work reads it. Each case runs with the fact and again without it, the
// control: the case and its control differ in that field alone. The copy is Cores/Workflow (onMain,
// Types.lean's passedHeadOnMain). Each case runs a third time with the fact clear and the task's
// observation that its work was on main (WasOnMain) alone: only the return rule reads it
// (neverReturns), so a case of that rule (returnRule) answers as with the fact, and every other
// case as its control.

// onMainFact sets, or clears, the fact on each task of s named in ids.
func onMainFact(s State, on bool, ids ...string) State {
	s.Tasks = slices.Clone(s.Tasks)
	for i := range s.Tasks {
		if slices.Contains(ids, s.Tasks[i].ID) {
			s.Tasks[i].PassedHeadOnMain = on
		}
	}
	return s
}

// wasOnMain is s with the fact clear and the observation that its work was on main set on each
// task of s named in ids.
func wasOnMain(s State, ids ...string) State {
	s = onMainFact(s, false, ids...)
	for i := range s.Tasks {
		if slices.Contains(ids, s.Tasks[i].ID) {
			s.Tasks[i].WasOnMain = true
		}
	}
	return s
}

func TestOnMainTable(t *testing.T) {
	t.Parallel()
	implTest := []LineStep{msImplStep("i"), msTestStep}
	for _, c := range []struct {
		name string
		// start is the state with every own pull request open; the fact is set on the tasks of on.
		start State
		on    []string
		event Event
		// want is the dump with the fact, control the dump without it; returnRule says the case is
		// of the return rule, which alone reads WasOnMain.
		want       []string
		control    []string
		returnRule bool
	}{
		// Row 7: an attester fails a done input whose work a person merged to main.
		{name: "a_failure_naming_only_work_on_main_is_refused", returnRule: true,
			start: msNoFailed(PullRequestOpen, PullRequestOpen), on: []string{"a", "c"},
			event: NewReport(200, msTReport()),
			want: []string{"task a: at=1 state=done wait= pass=0 pull=open joinAttempt=0",
				"task c: at=1 state=done wait= pass=0 pull=open joinAttempt=0",
				"task t: at=1 state=running wait= pass=0 pull=open joinAttempt=1",
				"evidence a<-t pass", "evidence c<-t pass",
				"effect refuse 409 FAILED_INPUTS_ON_MAIN"},
			control: []string{"task a: at=1 state=done wait= pass=0 pull=open joinAttempt=0",
				"task c: at=1 state=done wait= pass=0 pull=open joinAttempt=0",
				"task t: at=1 state=running wait= pass=1 pull=open joinAttempt=1",
				"evidence a<-t pass", "evidence c<-t pass",
				"effect owe_task task=t place=1", "effect open", "effect notice",
				"effect end_step task=t result=failed returnedTo=1"}},
		// Sites 2a and 3: a task's own tester fails it where its work is on main. The failure sends
		// back only m's current head, so it reads onMain alone (CHECK 2026-12-22 17:10Z: a task's own
		// failing report at its new head concerns new work, not work on main), and WasOnMain alone
		// returns m as the control does (TestAnOwnFailureAtTheNewHeadOfATaskWhoseWorkWasOnMainReturnsIt
		// on a plan that does not attest).
		{name: "an_own_testers_failure_of_work_on_main_is_refused",
			start: msImplementing(PullRequestOpen, implTest, 2, Tester, "t", ReviewDecision{}, nil, true), on: []string{"m"},
			event: NewReport(200, msTesterReport("m", "m1", nil)),
			want: []string{"task m: at=2 state=running wait= pass=0 pull=open joinAttempt=0",
				"effect refuse 409 FAILED_INPUTS_ON_MAIN"},
			control: []string{"task m: at=1 state=running wait= pass=1 pull=open joinAttempt=0",
				"evidence m<-m fail",
				"effect owe_task task=m place=1", "effect open", "effect notice",
				"effect end_step task=m result=failed returnedTo=1"}},
		// Row 8: a linked request for changes that names only work on main writes no fail and tells
		// the reviewer once.
		{name: "a_linked_rejection_of_work_on_main_tells_the_reviewer", returnRule: true,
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
		// Site 1, the settle's stale join, reads no on-main fact: it rejoins an attester on main as main
		// does (merged_stands_table's site1 cases).
		// Site 5, a passed task's own pull request event before its line's end, reads no on-main fact
		// either: a passed task holds no completion, on main or not (the review of
		// cybermonklabs/legion#11055, F1), as merged_stands_table's site5_passed_open_moves_nothing and
		// site5_control_running_open state.
		// The merge's gate of a task whose read lacks an input: on main it opens, and the move into the
		// merge takes no merge, since the task's own pull request is open (takesMergeAtMove), so its
		// merger's start is owed as usual (the copy's OnMainProbe trace).
		{name: "the_merge_gate_of_a_task_on_main_opens",
			start: mergedGateAt(mergedGateLacking, PullRequestOpen, false, mergedGatePull(PullRequestOpen, false)),
			on:    []string{"m"},
			event: NewSettle(300),
			want: []string{"task a: at=1 state=done wait= pass=0 pull= joinAttempt=0",
				"task m: at=2 state=running wait= pass=0 pull=open joinAttempt=0",
				"effect owe_task task=m place=2", "effect open", "effect notice",
				"effect end_step task=m result=passed returnedTo=0"},
			control: []string{"task a: at=1 state=done wait= pass=0 pull= joinAttempt=0",
				"task m: at=1 state=running wait= pass=1 pull=open joinAttempt=0",
				"effect owe_task task=m place=1", "effect open"}},
		// The settle's Reviewing hold: x implements and waits for attestation at its review, approved at
		// another head than its own pull request's; on main its wait is not held for the review. The settle's
		// next pass finds x passed and asks the ancestry read of its head (finishAttested). Off main the
		// approval waits, and the settle asks whether only merges of main lead from its head to the pull
		// request's (read_forward).
		{name: "the_reviewing_hold_of_a_task_on_main_is_not_held",
			start: msWaitingOpen("x", []LineStep{msImplStep("i"), msReviewStep}, 2, "x2",
				Row{Task: "x", Place: 2, Role: Reviewer, Claim: "v", Commit: "x1", Completed: 250, Decision: msDecision(DecisionApproved, "x1")}),
			on: []string{"x"}, event: NewSettle(300),
			want: []string{"task x: at=2 state=passed wait= pass=0 pull=open joinAttempt=0", "effect notice",
				"effect end_step task=x result=passed returnedTo=0", "effect read_attestations"},
			control: []string{"task x: at=2 state=running wait=attestation pass=0 pull=open joinAttempt=0", "effect read_forward"}},
		// returnsLacking: c passed, and its read of its own head lacks its input a. The return reconciles
		// c's current head, which is not on main, so it reads onMain alone (CHECK 2026-12-22 16:48Z: a
		// send-back asks whether the head it sends back is on main), and WasOnMain alone returns c as
		// the control does, as it returns m from its merge's gate in the case above.
		{name: "a_passed_task_on_main_whose_read_lacks_an_input_is_not_returned",
			start: ownHeadReadPlan(ownHeadLacking, PullRequestOpen), on: []string{"c"}, event: NewSettle(100),
			want: []string{"task a: at=1 state=done wait= pass=0 pull= joinAttempt=0",
				"task c: at=1 state=passed wait= pass=0 pull=open joinAttempt=0"},
			control: []string{"task a: at=1 state=done wait= pass=0 pull= joinAttempt=0",
				"task c: at=1 state=running wait= pass=1 pull=open joinAttempt=0", "effect owe_task task=c place=1", "effect open"}},
		// rejoinsUnread: t attests, passed, with no run whose read could be asked. The rejoin runs t's
		// attesting step again and t implements nothing, so no work of t goes back: it is not of the
		// return rule, and WasOnMain alone rejoins t as the control does.
		{name: "a_passed_attester_on_main_with_no_run_is_not_rejoined",
			start: unreadAttester(false), on: []string{"t"}, event: NewSettle(100),
			want: []string{"task a: at=1 state=done wait= pass=0 pull= joinAttempt=0",
				"task t: at=1 state=passed wait= pass=0 pull= joinAttempt=0"},
			control: []string{"task a: at=1 state=done wait= pass=0 pull= joinAttempt=0",
				"task t: at=1 state=running wait=join pass=1 pull= joinAttempt=1", "effect join task=t attempt=1"}},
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
			want := c.control
			if c.returnRule {
				want = c.want
			}
			got, effects = Step(wasOnMain(c.start, c.on...), c.event)
			if dump := mergedStandsDump(got, effects); !slices.Equal(dump, want) {
				t.Errorf("with WasOnMain alone (return rule %t) the step answered\n  %s\nwant\n  %s", c.returnRule, strings.Join(dump, "\n  "), strings.Join(want, "\n  "))
			}
		})
	}
}

// The late review (tellLateReview) tells the worker of an input's last implementation step that the
// review failed the work it took back, so it tells no input whose work no return takes back
// (neverReturns, CHECK's ruling of 2026-12-22 16:13Z): one on main, or one whose work was on main by
// a fact that has since fallen (WasOnMain alone), which no failure returned. c's late review fails a,
// its own pull request open, and b, returned and running again: b is told in each case, and a only
// where its work was never on main, the control.
//
// The fault it catches: the tell reading only today's on-main facts, so a's worker hears of a return
// that never happened.
func TestALateReviewTellsNoInputWhoseWorkWasOnMain(t *testing.T) {
	t.Parallel()
	report := msReviewerReport("c", "c1", "rev-1")
	report.FailedTasks = []string{"a", "b"}
	for _, c := range []struct {
		name      string
		fact, was bool
		told      []string
	}{
		{name: "on main", fact: true, told: []string{"b"}},
		{name: "WasOnMain alone", was: true, told: []string{"b"}},
		{name: "never on main", told: []string{"a", "b"}},
	} {
		start := msLateTwo()
		changeTask(t, &start, "a", func(a *Task) { a.PullState, a.PassedHeadOnMain, a.WasOnMain = PullRequestOpen, c.fact, c.was })
		_, effects := Step(start, NewReport(200, report))
		var told []string
		for _, e := range effects {
			if e.Kind == EffectLateReview {
				told = append(told, e.Late.Task)
			}
		}
		if !slices.Equal(told, c.told) {
			t.Errorf("%s: the late review told the workers of %v, want %v; effects %v", c.name, told, c.told, effectKinds(effects))
		}
	}
}

// A rejection at the new head of a task whose work was on main returns the task as today (CHECK
// 2026-12-22 16:48Z: a rejection of a new head not on main returns; only a rejection of the head
// that was on main never returns). m stands at its review on a plan that does not attest, its own
// pull request open at m1, its reviewer's report at m1 approved and the linked pull request #13
// requesting changes. With the on-main fact (m1 on main) the rejection returns nothing and tells
// the reviewer the failure is main's (rejectedAttestation and rejectionTell); with WasOnMain alone
// m1 is the new head, not on main, and m returns to its implementation step as the control, never
// on main, does.
//
// The fault it catches: the review readers reading WasOnMain, so a rejection of the new head is
// told as main's and m waits at its review with nothing returned.
func TestARejectionAtTheNewHeadOfATaskWhoseWorkWasOnMainReturnsIt(t *testing.T) {
	t.Parallel()
	line := []LineStep{msImplStep("i"), msReviewStep, msMergeStep}
	for _, c := range []struct {
		name      string
		fact, was bool
	}{
		{name: "on main", fact: true},
		{name: "WasOnMain alone", was: true},
		{name: "never on main"},
	} {
		start := msImplementing(PullRequestOpen, line, 2, Reviewer, "v", msDecision(DecisionApproved, "m1"), []PullRequest{msLinkedRejected}, false)
		changeTask(t, &start, "m", func(m *Task) { m.PassedHeadOnMain, m.WasOnMain = c.fact, c.was })
		got, effects := Step(start, NewReport(200, msReviewerReport("m", "m1", "rev-1")))
		m := taskIn(t, got, "m")
		toldMain := slices.ContainsFunc(got.Told, func(told Told) bool { return told.Kind == ToldFailureOnMain })
		if c.fact && (m.At != 2 || m.Pass != 0 || !toldMain) {
			t.Errorf("%s: m is at %d with Pass %d, told failure on main %t, effects %v; want it at its review, Pass 0, told",
				c.name, m.At, m.Pass, toldMain, effectKinds(effects))
		}
		if !c.fact && (m.At != 1 || m.Pass != 1 || toldMain) {
			t.Errorf("%s: m is at %d with Pass %d, told failure on main %t, effects %v; want it returned to 1, Pass 1, nothing told",
				c.name, m.At, m.Pass, toldMain, effectKinds(effects))
		}
	}
}

// A task's own failing report at its new head returns it as today (CHECK 2026-12-22 17:10Z: a
// task's own failing report at its new head concerns new work, not work on main). m stands at its
// testing step on a plan that does not attest, its own pull request open at m1, and its tester fails
// it at m1. With the on-main fact (m1 on main) the failure is refused as main's (ownOnMainFailure)
// and m stays at testing; with WasOnMain alone m1 is the new head, not on main, and m returns to its
// implementation step as the control, never on main, does. TestOnMainTable's
// an_own_testers_failure_of_work_on_main_is_refused is the same failure on a plan that attests.
//
// The fault it catches: ownOnMainFailure reading WasOnMain, so the own failure of the new head is
// refused as main's and m waits at testing with nothing returned.
func TestAnOwnFailureAtTheNewHeadOfATaskWhoseWorkWasOnMainReturnsIt(t *testing.T) {
	t.Parallel()
	line := []LineStep{msImplStep("i"), msTestStep}
	for _, c := range []struct {
		name      string
		fact, was bool
	}{
		{name: "on main", fact: true},
		{name: "WasOnMain alone", was: true},
		{name: "never on main"},
	} {
		start := msImplementing(PullRequestOpen, line, 2, Tester, "t", ReviewDecision{}, nil, false)
		changeTask(t, &start, "m", func(m *Task) { m.PassedHeadOnMain, m.WasOnMain = c.fact, c.was })
		got, effects := Step(start, NewReport(200, msTesterReport("m", "m1", nil)))
		m := taskIn(t, got, "m")
		refused := slices.ContainsFunc(effects, func(f Effect) bool {
			return f.Kind == EffectRefuse && f.Refuse.Code == "FAILED_INPUTS_ON_MAIN"
		})
		if c.fact && (m.At != 2 || m.Pass != 0 || !refused) {
			t.Errorf("%s: m is at %d with Pass %d, refused as main's %t, effects %v; want it at its testing step, Pass 0, refused",
				c.name, m.At, m.Pass, refused, effectKinds(effects))
		}
		if !c.fact && (m.At != 1 || m.Pass != 1 || refused) {
			t.Errorf("%s: m is at %d with Pass %d, refused as main's %t, effects %v; want it returned to 1, Pass 1, nothing refused",
				c.name, m.At, m.Pass, refused, effectKinds(effects))
		}
	}
}

// msWaitingOpen is msWaitingAt with the task's own pull request open at pullHead.
func msWaitingOpen(id string, line []LineStep, at int64, pullHead string, row Row) State {
	s := msWaitingAt(id, line, at, pullHead, row)
	s.PullRequest.State = PullRequestOpen
	s.Tasks[0].PullState = PullRequestOpen
	return s
}

func TestAnUnansweredForwardReadIsAskedOncePerSettle(t *testing.T) {
	t.Parallel()
	start := State{
		Attests: true,
		Tasks: []Task{
			{ID: "a", Line: []LineStep{msImplStep("i")}, At: 1, State: TaskPassed,
				PassedHead: "h1", JoinedHead: "h1", JoinedInputs: []Input{{Key: "head:a", Head: "h1"}},
				ReadComparedKnown: true, PullState: PullRequestOpen, PullHead: "h2"},
			{ID: "b", Line: []LineStep{msImplStep("i")}, At: 1, State: TaskPassed,
				PassedHead: "hb", JoinedHead: "hb"},
		},
		Runs: []Run{{Task: "b", Place: 1, Role: Implementer, Claim: "i", Entry: 1, Given: true}},
	}
	manual := &stepping{s: start, at: 5}
	manual.settlePass()
	if len(manual.effects) != 1 || manual.effects[0].Kind != EffectReadInputs || manual.effects[0].Inputs.Task != "b" {
		t.Fatalf("first pass effects = %+v, want one ancestry read of b", manual.effects)
	}
	quietState, quietEffects := manual.s, slices.Clone(manual.effects)
	manual.settlePass()
	if !reflect.DeepEqual(manual.s, quietState) || !reflect.DeepEqual(manual.effects, quietEffects) {
		t.Fatalf("the pass after b's ancestry read was not quiet: state %+v, effects %+v", manual.s, manual.effects)
	}
	repeated := &stepping{s: start, at: 5}
	repeated.settleAttestations()
	if !reflect.DeepEqual(repeated.s, manual.s) || !reflect.DeepEqual(repeated.effects, manual.effects) {
		t.Fatalf("the repeated settle = %+v, effects %+v; want the first pass and its quiet successor", repeated.s, repeated.effects)
	}
	want := ReadForward{Task: "a", From: "h1", To: "h2"}
	repeated.returnLacking()
	forwardReads := func(effects []Effect) []ReadForward {
		var reads []ReadForward
		for _, effect := range effects {
			if effect.Kind == EffectReadForward {
				reads = append(reads, effect.Forward)
			}
		}
		return reads
	}
	if got := forwardReads(repeated.effects); !slices.Equal(got, []ReadForward{want}) {
		t.Fatalf("the last pass asked %+v, want one forward read %+v", got, want)
	}
	state, effects := repeated.s, slices.Clone(repeated.effects)
	repeated.returnLacking()
	if !reflect.DeepEqual(repeated.s, state) || !reflect.DeepEqual(repeated.effects, effects) {
		t.Fatalf("the last pass repeated a read within one step: effects %+v", repeated.effects)
	}
	after, first := Step(start, NewSettle(5))
	_, second := Step(after, NewSettle(5))
	if got := forwardReads(first); !slices.Equal(got, []ReadForward{want}) {
		t.Fatalf("first settle asked %+v, want one forward read %+v", got, want)
	}
	if got := forwardReads(second); !slices.Equal(got, []ReadForward{want}) {
		t.Fatalf("a separate settle asked %+v, want one forward read %+v while unanswered", got, want)
	}
	inputReads := 0
	for _, effect := range second {
		if effect.Kind == EffectReadInputs && effect.Inputs.Task == "b" {
			inputReads++
		}
	}
	if inputReads != 1 {
		t.Fatalf("a separate settle asked %d ancestry reads of b, want one while unanswered", inputReads)
	}
}

func TestEmptyLineStillAsksForForwardRead(t *testing.T) {
	t.Parallel()
	start := State{
		Attests: true,
		Tasks: []Task{{ID: "empty", State: TaskPassed, JoinedHead: "h1",
			PullState: PullRequestOpen, PullHead: "h2"}},
	}
	_, effects := Step(start, NewSettle(5))
	want := ReadForward{Task: "empty", From: "h1", To: "h2"}
	var reads []ReadForward
	for _, effect := range effects {
		if effect.Kind == EffectReadForward {
			reads = append(reads, effect.Forward)
		}
	}
	if !slices.Equal(reads, []ReadForward{want}) {
		t.Fatalf("empty-line task asked %+v, want one forward read %+v", reads, want)
	}
}

func TestLastPassDoesNotAskANewForwardReadOnItsSecondRun(t *testing.T) {
	t.Parallel()
	start := State{
		Attests: true,
		Tasks: []Task{
			{ID: "x", Line: []LineStep{msImplStep("i")}, At: 1, State: TaskPassed,
				PassedHead: "hx1", JoinedHead: "hx1", JoinedInputs: []Input{{Key: "head:x", Head: "hx1"}},
				ReadComparedKnown: true, PullState: PullRequestOpen, PullHead: "hx2",
				Forward: Forward{From: "hx1", To: "hx2"}},
			{ID: "a", State: TaskDone, Needs: []string{"x"}, PassedHead: "ha", JoinedHead: "ha"},
			{ID: "empty", State: TaskPassed, Needs: []string{"a"}, JoinedHead: "h1",
				PullState: PullRequestOpen, PullHead: "h2"},
		},
	}
	st := &stepping{s: start, at: 5}
	st.returnLacking()
	if st.s.Tasks[0].State != TaskRunning {
		t.Fatalf("the first pass left x %s, want it returned to running", st.s.Tasks[0].State)
	}
	before, effects := st.s, slices.Clone(st.effects)
	st.returnLacking()
	if !reflect.DeepEqual(st.s, before) || !reflect.DeepEqual(st.effects, effects) {
		t.Fatalf("the second last pass changed state or effects: before %+v, after %+v", effects, st.effects)
	}
}

func forwardReadVerifyingTask() Task {
	return Task{
		ID: "v", Line: []LineStep{msImplStep("v-impl"), msMergeStep}, At: 2, State: TaskVerifying,
		PassedHead: "v1", JoinedHead: "v1", PullState: PullRequestMerged, PullHead: "v1",
	}
}

func TestEmptyLineAsksForwardWhileVerifyingHoldsRejoin(t *testing.T) {
	t.Parallel()
	p := Task{ID: "p", State: TaskPassed, PassedHead: "h1", JoinedHead: "h1",
		PullState: PullRequestOpen, PullHead: "h2"}
	rejoin := Task{ID: "t", Line: []LineStep{msTestStep}, At: 1, State: TaskPassed,
		PassedHead: "h1", JoinedHead: "h1", PullState: PullRequestOpen, PullHead: "h2"}
	v := forwardReadVerifyingTask()
	start := State{Attests: true, LastEffect: 11, Tasks: []Task{p, rejoin, v}}
	if !rejoinsUnread(start, p) || !rejoinsUnread(start, rejoin) {
		t.Fatal("fixture: both passed tasks must be unreadable rejoin candidates")
	}

	got, effects := Step(start, NewSettle(5))
	wantEffects := []Effect{{ID: 12, Kind: EffectReadForward, Forward: ReadForward{Task: "p", From: "h1", To: "h2"}}}
	if !reflect.DeepEqual(effects, wantEffects) || got.LastEffect != 12 {
		t.Fatalf("first settle effects = %+v, last effect = %d; want %+v, last effect 12", effects, got.LastEffect, wantEffects)
	}
	wantRejoin := rejoin
	wantRejoin.Wait = WaitVerifying
	if !reflect.DeepEqual(got.Tasks, []Task{p, wantRejoin, v}) {
		t.Fatalf("first settle tasks = %+v; want p unchanged, t waiting for verifying, and v unchanged", got.Tasks)
	}

	again, effects := Step(got, NewSettle(6))
	wantEffects = []Effect{{ID: 13, Kind: EffectReadForward, Forward: ReadForward{Task: "p", From: "h1", To: "h2"}}}
	if !reflect.DeepEqual(effects, wantEffects) || again.LastEffect != 13 {
		t.Fatalf("second settle effects = %+v, last effect = %d; want %+v, last effect 13", effects, again.LastEffect, wantEffects)
	}
	if !reflect.DeepEqual(again.Tasks, []Task{p, wantRejoin, v}) {
		t.Fatalf("second settle tasks = %+v; want p unchanged, t waiting for verifying, and v unchanged", again.Tasks)
	}
}

func TestUnreadableImplementerWaitsForVerifyingThenReturnsUnread(t *testing.T) {
	t.Parallel()
	x := Task{ID: "x", Line: []LineStep{msImplStep("x-impl")}, At: 1, State: TaskPassed,
		PassedHead: "h1", JoinedHead: "h1", PullState: PullRequestOpen, PullHead: "h2"}
	v := forwardReadVerifyingTask()
	start := State{Generation: 3, Attests: true, LastEffect: 20, Tasks: []Task{x, v}}

	held, effects := Step(start, NewSettle(5))
	wantHeld := x
	wantHeld.Wait = WaitVerifying
	if !reflect.DeepEqual(held.Tasks, []Task{wantHeld, v}) || len(effects) != 0 || held.LastEffect != 20 {
		t.Fatalf("while v verifies: tasks = %+v, effects = %+v, last effect = %d; want x held and no effects",
			held.Tasks, effects, held.LastEffect)
	}

	held.Tasks = slices.Clone(held.Tasks)
	held.Tasks[1].State = TaskDone
	released, effects := Step(held, NewSettle(6))
	if x := released.Tasks[0]; x.State != TaskRunning || x.At != 1 || x.Pass != 1 || x.Wait != "" {
		t.Errorf("after verifying ends x = %+v; want running at implementation, pass 1, not waiting", x)
	}
	if kinds := effectKindsOf(effects); !slices.Equal(kinds, []EffectKind{EffectOweTask, EffectOpen}) {
		t.Fatalf("after verifying ends effects = %+v; want only owe_task and open", effects)
	}
	wantFailure := FailedInput{Task: "x", Place: 1, Input: "x", Head: "h1", Unread: true}
	if owe := effects[0].Owe; owe.Task != "x" || owe.Place != 1 || !owe.MovedBack || !reflect.DeepEqual(owe.Failed, wantFailure) {
		t.Errorf("returned start = %+v; want x moved back with failed input %+v", owe, wantFailure)
	}
	if effects[0].ID != 21 || effects[1].ID != 22 || released.LastEffect != 22 {
		t.Errorf("after verifying ends effects = %+v, last effect = %d; want IDs 21 and 22, last effect 22", effects, released.LastEffect)
	}
}

func TestReadableImplementerAsksForwardWhileAnotherTaskVerifies(t *testing.T) {
	t.Parallel()
	x := Task{ID: "x", Line: []LineStep{msImplStep("x-impl")}, At: 1, State: TaskPassed,
		PassedHead: "h1", JoinedHead: "h1", JoinedInputs: []Input{{Key: "head:x", Head: "h1"}},
		ReadComparedKnown: true, PullState: PullRequestOpen, PullHead: "h2"}
	v := forwardReadVerifyingTask()
	start := State{Generation: 3, Attests: true, LastEffect: 40, Tasks: []Task{x, v},
		Runs: []Run{{Task: "x", Place: 1, Role: Implementer, Claim: "x-impl", Entry: 1, Given: true}}}

	asked, effects := Step(start, NewSettle(5))
	wantEffects := []Effect{{ID: 41, Kind: EffectReadForward, Forward: ReadForward{Task: "x", From: "h1", To: "h2"}}}
	if !reflect.DeepEqual(asked.Tasks, []Task{x, v}) || !reflect.DeepEqual(effects, wantEffects) || asked.LastEffect != 41 {
		t.Fatalf("while v verifies: tasks = %+v, effects = %+v, last effect = %d; want x unchanged and %+v",
			asked.Tasks, effects, asked.LastEffect, wantEffects)
	}

	answered := asked
	answered.Tasks = slices.Clone(asked.Tasks)
	answered.Tasks[0].Forward = Forward{From: "h1", To: "h2"}
	held, effects := Step(answered, NewSettle(6))
	wantHeld := answered.Tasks[0]
	wantHeld.Wait = WaitVerifying
	if !reflect.DeepEqual(held.Tasks, []Task{wantHeld, v}) || len(effects) != 0 || held.LastEffect != 41 {
		t.Fatalf("after a negative forward answer while v verifies: tasks = %+v, effects = %+v; want x held and no effects",
			held.Tasks, effects)
	}

	held.Tasks = slices.Clone(held.Tasks)
	held.Tasks[1].State = TaskDone
	released, effects := Step(held, NewSettle(7))
	if x := released.Tasks[0]; x.State != TaskRunning || x.At != 1 || x.Pass != 1 || x.Wait != "" {
		t.Errorf("after verifying ends x = %+v; want running at implementation, pass 1, not waiting", x)
	}
	if kinds := effectKindsOf(effects); !slices.Equal(kinds, []EffectKind{EffectOweTask, EffectOpen}) {
		t.Fatalf("after verifying ends effects = %+v; want only owe_task and open", effects)
	}
	wantFailure := FailedInput{Task: "x", Place: 1, Input: "x", Head: "h1", Moved: "h2"}
	if owe := effects[0].Owe; owe.Task != "x" || owe.Place != 1 || !owe.MovedBack || !reflect.DeepEqual(owe.Failed, wantFailure) {
		t.Errorf("returned start = %+v; want x moved back with failed input %+v", owe, wantFailure)
	}
	if effects[0].ID != 42 || effects[1].ID != 43 || released.LastEffect != 43 {
		t.Errorf("after verifying ends effects = %+v, last effect = %d; want IDs 42 and 43, last effect 43", effects, released.LastEffect)
	}
}

func TestCurrentRunWithMissingOwnHeadReadAsksBothReadsWhileVerifying(t *testing.T) {
	t.Parallel()
	x := Task{ID: "x", Line: []LineStep{msImplStep("x-impl")}, At: 1, State: TaskPassed,
		PassedHead: "h1", JoinedHead: "h1", PullState: PullRequestOpen, PullHead: "h2"}
	v := forwardReadVerifyingTask()
	start := State{Generation: 3, Attests: true, LastEffect: 50, Tasks: []Task{x, v},
		Runs: []Run{{Task: "x", Place: 1, Role: Implementer, Claim: "x-impl", Entry: 1, Given: true}}}

	got, effects := Step(start, NewSettle(5))
	wantEffects := []Effect{
		{ID: 51, Kind: EffectReadInputs, Inputs: ReadInputs{Task: "x", Position: 1, Entry: 1}},
		{ID: 52, Kind: EffectReadForward, Forward: ReadForward{Task: "x", From: "h1", To: "h2"}},
	}
	if !reflect.DeepEqual(got.Tasks, []Task{x, v}) || !reflect.DeepEqual(effects, wantEffects) || got.LastEffect != 52 {
		t.Fatalf("while v verifies: tasks = %+v, effects = %+v, last effect = %d; want x unchanged and %+v",
			got.Tasks, effects, got.LastEffect, wantEffects)
	}
}

func TestVerifyingEmitsEachUnheldForwardReadInTaskOrder(t *testing.T) {
	t.Parallel()
	p := Task{ID: "p", State: TaskPassed, PassedHead: "h1", JoinedHead: "h1",
		PullState: PullRequestOpen, PullHead: "h2"}
	held := Task{ID: "t", Line: []LineStep{msTestStep}, At: 1, State: TaskPassed,
		PassedHead: "t1", JoinedHead: "t1", PullState: PullRequestOpen, PullHead: "t2"}
	x := Task{ID: "x", Line: []LineStep{msImplStep("x-impl")}, At: 1, State: TaskPassed,
		PassedHead: "x1", JoinedHead: "x1", JoinedInputs: []Input{{Key: "head:x", Head: "x1"}},
		ReadComparedKnown: true, PullState: PullRequestOpen, PullHead: "x2"}
	v := forwardReadVerifyingTask()
	start := State{Generation: 3, Attests: true, LastEffect: 60, Tasks: []Task{p, held, x, v},
		Runs: []Run{{Task: "x", Place: 1, Role: Implementer, Claim: "x-impl", Entry: 1, Given: true}}}

	got, effects := Step(start, NewSettle(5))
	held.Wait = WaitVerifying
	wantEffects := []Effect{
		{ID: 61, Kind: EffectReadForward, Forward: ReadForward{Task: "p", From: "h1", To: "h2"}},
		{ID: 62, Kind: EffectReadForward, Forward: ReadForward{Task: "x", From: "x1", To: "x2"}},
	}
	if !reflect.DeepEqual(got.Tasks, []Task{p, held, x, v}) || !reflect.DeepEqual(effects, wantEffects) || got.LastEffect != 62 {
		t.Fatalf("while v verifies: tasks = %+v, effects = %+v, last effect = %d; want only t held and effects %+v",
			got.Tasks, effects, got.LastEffect, wantEffects)
	}
}

func TestLackingReadWaitsForVerifyingDespiteOldFrameAssumptions(t *testing.T) {
	t.Parallel()
	a := Task{ID: "a", Line: []LineStep{msImplStep("a-impl")}, At: 1, State: TaskDone,
		PassedHead: "head-a", JoinedHead: "head-a", JoinedInputs: []Input{{Key: "head:a", Head: "head-a"}},
		ReadComparedKnown: true}
	c := Task{ID: "c", Line: []LineStep{msImplStep("c-impl")}, At: 1, State: TaskPassed,
		Needs: []string{"a"}, PassedHead: "head-c", JoinedHead: "head-c",
		JoinedInputs: []Input{{Key: "head:c", Head: "head-c"}},
		ReadCompared: []Input{{Key: "a", Head: "head-a"}}, ReadComparedKnown: true,
		PullState: PullRequestOpen, PullHead: "head-c"}
	v := forwardReadVerifyingTask()
	v.JoinedInputs = []Input{{Key: "head:v", Head: "v1"}}
	v.ReadComparedKnown = true
	start := State{Generation: 3, Attests: true, LastEffect: 70, Tasks: []Task{a, c, v},
		Runs: []Run{{Task: "c", Place: 1, Role: Implementer, Claim: "c-impl", Entry: 1, Given: true}}}

	// The old frame assumptions exclude unread returns, rejoins, stale passes and forward reads
	// for every task. Each own-head read stands, so none is unreadable.
	for _, task := range start.Tasks {
		if !readStands(start, task) || unreadable(start, task) {
			t.Fatalf("fixture: %s must have a standing own-head read and not be unreadable", task.ID)
		}
		if rejoinsUnread(start, task) {
			t.Fatalf("fixture: %s must not be an unread rejoin", task.ID)
		}
		if passMoved(start, task) {
			t.Fatalf("fixture: %s must not have a stale pass", task.ID)
		}
		if _, due := forwardWaits(start, task); due {
			t.Fatalf("fixture: %s must not wait for a forward read", task.ID)
		}
	}
	if !aTaskVerifies(start.Tasks) || !readLacksInput(start, c) ||
		!reflect.DeepEqual(lackingInputs(start, c), []Input{{Key: "a", Head: "head-a"}}) {
		t.Fatal("fixture: v must verify while c's standing read lacks a at head-a")
	}

	held, effects := Step(start, NewSettle(5))
	wantHeld := c
	wantHeld.Wait = WaitVerifying
	if !reflect.DeepEqual(held.Tasks, []Task{a, wantHeld, v}) || len(effects) != 0 || held.LastEffect != 70 {
		t.Fatalf("while v verifies: tasks = %+v, effects = %+v, last effect = %d; want c held and no effects",
			held.Tasks, effects, held.LastEffect)
	}

	released := held
	released.Tasks = slices.Clone(held.Tasks)
	released.Tasks[2].State = TaskDone
	control := start
	control.Tasks = slices.Clone(start.Tasks)
	control.Tasks[2].State = TaskDone
	for _, tc := range []struct {
		name  string
		state State
	}{
		{name: "after_release", state: released},
		{name: "never_verifying", state: control},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, effects := Step(tc.state, NewSettle(6))
			if c := got.Tasks[1]; c.State != TaskRunning || c.At != 1 || c.Pass != 1 || c.Wait != "" {
				t.Errorf("c = %+v; want running at implementation, pass 1, not waiting", c)
			}
			if kinds := effectKindsOf(effects); !slices.Equal(kinds, []EffectKind{EffectOweTask, EffectOpen}) {
				t.Fatalf("effects = %+v; want only owe_task and open", effects)
			}
			wantFailure := FailedInput{Task: "c", Place: 1, Input: "c", Head: "head-c",
				Lacking: []Input{{Key: "a", Head: "head-a"}}}
			if owe := effects[0].Owe; owe.Task != "c" || owe.Place != 1 || !owe.MovedBack || !reflect.DeepEqual(owe.Failed, wantFailure) {
				t.Errorf("returned start = %+v; want c moved back with failed input %+v", owe, wantFailure)
			}
			if effects[0].ID != 71 || effects[1].ID != 72 || got.LastEffect != 72 {
				t.Errorf("effects = %+v, last effect = %d; want IDs 71 and 72, last effect 72", effects, got.LastEffect)
			}
		})
	}
}
