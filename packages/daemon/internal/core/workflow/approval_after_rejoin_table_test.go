package workflow

import (
	"reflect"
	"slices"
	"testing"
)

// The rejoin enters its step, so it clears the step's round as an entry does, but for the completion's
// time and verdict, which only the settle's rejoin of a waiting task reads. The copy's
// Faults/ApprovalAfterRejoin.lean holds the same states.
//
// beforeRejoin is the copy's beforeRejoin: a implements and passed again at a1 after the review returned it;
// c reviews a and implements nothing, and waits for its attestation at its reviewer's place, its join of a
// current at a1; its reviewer's row is completed at c1 (record c-review) and holds the maintainer's request
// for changes at c1, with which the review returned a. linked adds a linked pull request whose decision the
// maintainer requested changes on.
func beforeRejoin(linked bool) State {
	impl := LineStep{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true, Type: TypeImplementation}
	review := LineStep{Phase: Reviewing, Role: Reviewer, Claim: "v", Attests: true, Type: TypeReview}
	s := State{
		Issue: "L-7", Tree: "L-1", Generation: 3, Owner: "L-1/architect", Attests: true, MovedAt: 100,
		PullRequest: PullRequest{State: PullRequestOpen, Head: "c1", Repo: "o/r", Number: 12, Task: "c", MergeState: MergeStateClean},
		Tasks: []Task{
			{ID: "a", Line: []LineStep{impl}, At: 1, State: TaskPassed, Pass: 1, PassedHead: "a1", JoinedHead: "a1",
				JoinedInputs: []Input{{Key: "head:a", Head: "a1"}}, PullState: PullRequestOpen, PullHead: "a1"},
			{ID: "c", Line: []LineStep{review}, At: 1, State: TaskRunning, Needs: []string{"a"}, Wait: WaitAttestation,
				JoinedHead: "c1", JoinedInputs: []Input{{Key: "a", Head: "a1"}}, JoinAttempt: 1, PullState: PullRequestOpen, PullHead: "c1"},
		},
		Runs: []Run{{Task: "a", Place: 1, Role: Implementer, Claim: "i", Entry: 2, Given: true},
			{Task: "c", Place: 1, Role: Reviewer, Claim: "v", Entry: 1, Given: true}},
		Rows: []Row{{Task: "c", Place: 1, Role: Reviewer, Claim: "v", Commit: "c1", Summary: "review", Record: "c-review",
			Version: 1, Report: `{"review":1}`, Session: "s-rev", Completed: 50,
			Decision: ReviewDecision{State: DecisionChangesRequested, Head: "c1", Body: "fix a", Person: true}}},
		Evidence: []Attestation{{Task: "a", Attester: "c", Position: 1, Entry: 1, Attempt: 1, SourceHead: "a1",
			ReadHead: "c1", Verdict: VerdictFail, Report: "c-review"}},
	}
	if linked {
		s.Linked = []PullRequest{{State: PullRequestOpen, Head: "l1", Repo: "o/l", Number: 3,
			Decision: ReviewDecision{State: DecisionChangesRequested, Head: "l1", Person: true}}}
	}
	return s
}

// rejoined is the settle of beforeRejoin: c's work stands and requested changes, so it is joined again.
func rejoined(t *testing.T, linked bool) State {
	t.Helper()
	s, effects := Step(beforeRejoin(linked), NewSettle(200))
	if c := s.Tasks[1]; c.Wait != WaitJoin || c.JoinAttempt != 2 || c.Pass != 1 || len(effects) == 0 || effects[len(effects)-1].Kind != EffectJoin {
		t.Fatalf("setup: the settle left c = %+v with %v; want it joined again at attempt 2", c, kindsOf(effects))
	}
	return s
}

func kindsOf(effects []Effect) []EffectKind {
	var kinds []EffectKind
	for _, e := range effects {
		kinds = append(kinds, e.Kind)
	}
	return kinds
}

// TestTheRejoinClearsItsStepsRound: the row of c's reviewer as the rejoin leaves it holds its claim and, of its
// report, only the completion's time and verdict; no decision; and a reviewer's rejoin drops each linked pull
// request's decision, as a reviewer's start does.
func TestTheRejoinClearsItsStepsRound(t *testing.T) {
	t.Parallel()
	s := rejoined(t, true)
	want := Row{Task: "c", Place: 1, Role: Reviewer, Claim: "v", Completed: 50}
	if row, _ := rowOf(s.Rows, "c", 1, Reviewer); !reflect.DeepEqual(row, want) {
		t.Errorf("c's reviewer's row after the rejoin = %+v, want %+v", row, want)
	}
	if d := s.Linked[0].Decision; !reflect.DeepEqual(d, ReviewDecision{}) {
		t.Errorf("the linked pull request's decision after the rejoin = %+v, want none", d)
	}
}

// The settle reads a kept completion on a reviewer's row alone: a tester's row with a completion and no
// Commit or Record is no kept completion, so the settle does not rejoin its task. The copy's
// Witnesses/GateUnreadable.lean readable_close_reads holds the same state (m, a merge task at its test,
// waiting at its merge's gate, its tester's row completed with a pass and no report): the settle asks the
// read of m's head and leaves it waiting there. A Go whose unreported reads any role's row joins m again.
func TestAnUnreportedTesterRowIsNotRejoined(t *testing.T) {
	t.Parallel()
	test := LineStep{Phase: Testing, Role: Tester, Claim: "t"}
	merge := LineStep{Phase: Merging, Role: Merger, Claim: "m"}
	s := State{Attests: true, Generation: 3, RunningAgentsKnown: true,
		Tasks: []Task{{ID: "m", Line: []LineStep{test, merge}, At: 1, State: TaskRunning, Wait: WaitAttestation}},
		Rows:  []Row{{Task: "m", Place: 1, Role: Tester, Completed: 5, Verdict: VerdictPass}},
		Runs:  []Run{{Task: "m", Place: 1, Role: Tester, Claim: "t", Entry: 1, Given: true, Phase: Testing}}}
	out, effects := Step(s, NewSettle(300))
	if m := out.Tasks[0]; m.Wait == WaitJoin || m.JoinAttempt != 0 || slices.Contains(kindsOf(effects), EffectJoin) {
		t.Errorf("the settle of m left it wait %q, attempt %d (%v); want it not joined again: a tester's row is no kept completion",
			m.Wait, m.JoinAttempt, kindsOf(effects))
	}
}

// A request for changes after the rejoin, then a held approval: a maintainer requests changes again before
// c's join ends, which returns a and puts c in its attestation wait over its join wait (the engine's
// rejectedAttestation and returnAttested, written here as the record they leave); then a maintainer approves
// c1 (held by the engine while c waits); then a passes again at a1. c's row holds only the completion the
// rejoin kept, so no report on this join: the settle joins c again, whatever the person decided, and the held
// approval stays on the row (rejoinedRow). Its reviewer then reports on the new join, and the approval decides
// the round on that report: c passes. The control is the rejoin on a request for changes: with the second
// request for changes as c's decision, the settle joins c again on the kept completion, the request for
// changes cleared. The other control is the head check: the held approval decides only at the head it
// approved. Where c's new join moves its pull request's head to c2, the reviewer's report at c2 meets an
// approval of c1, which approves nothing (approvalStands, review.go; the settle's gate reads Decision.Head ==
// PullHead, attest.go): c stays at its reviewer, waiting for a new decision.
func TestAPersonsApprovalAfterTheRejoinWaitsForTheReviewersReport(t *testing.T) {
	t.Parallel()
	approval := ReviewDecision{State: DecisionApproved, Head: "c1", Body: "ok", Person: true}
	for _, tc := range []struct {
		name     string
		decision ReviewDecision
		held     ReviewDecision
		moved    bool
	}{
		{name: "a person's approval on the report before the rejoin", decision: approval, held: approval},
		{name: "control: the join moves c's head, and the held approval of c1 decides nothing", decision: approval,
			held: approval, moved: true},
		{name: "control: (2a), a request for changes after the rejoin joins c again",
			decision: ReviewDecision{State: DecisionChangesRequested, Head: "c1", Body: "again", Person: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := rejoined(t, false)
			s.Tasks[0].State, s.Tasks[0].Pass = TaskRunning, 2
			s.Tasks[1].Wait = WaitAttestation
			row, _ := rowOf(s.Rows, "c", 1, Reviewer)
			row.Decision = tc.decision
			s.Rows = putRow(s.Rows, row)
			s.Evidence = putAttestation(s.Evidence, Attestation{Task: "a", Attester: "c", Position: 1, Entry: 1, Attempt: 2,
				SourceHead: "a1", ReadHead: "c1", Verdict: VerdictFail})
			s.Tasks[0].State = TaskPassed
			out, effects := Step(s, NewSettle(300))
			c := out.Tasks[1]
			end, _ := rowOf(out.Rows, "c", 1, Reviewer)
			t.Logf("after a passed again: effects %v; a = %+v; c = state %s, place %d, wait %q, pass %d, join attempt %d, joined head %q, joined inputs %v; c's reviewer's row: commit %q, record %q, completed %d, verdict %q, decision %+v; owed %v; held starts %v",
				kindsOf(effects), out.Tasks[0], c.State, c.At, c.Wait, c.Pass, c.JoinAttempt, c.JoinedHead, c.JoinedInputs, end.Commit,
				end.Record, end.Completed, end.Verdict, end.Decision, out.Owed, out.AgentWaiters)
			if c.Wait != WaitJoin || c.JoinAttempt != 3 || c.State != TaskRunning || c.At != 1 ||
				len(effects) == 0 || effects[len(effects)-1].Kind != EffectJoin {
				t.Fatalf("after a passed again, c = %+v (%v); want it joined again at attempt 3", c, kindsOf(effects))
			}
			want := Row{Task: "c", Place: 1, Role: Reviewer, Claim: "v", Completed: 50, Decision: tc.held}
			if !reflect.DeepEqual(end, want) {
				t.Errorf("c's reviewer's row after the rejoin = %+v, want %+v", end, want)
			}
			if tc.held.State == "" {
				return
			}
			// The join ends and c's reviewer, started on the new join (entry 2), reports at the head the join left:
			// the held approval decides the round on that report where it approved that head, and nothing where the
			// join moved it.
			head := "c1"
			if tc.moved {
				head = "c2"
				out.PullRequest.Head, out.Tasks[1].PullHead, out.Tasks[1].JoinedHead = head, head, head
			}
			out.Tasks[1].Wait = ""
			out.Runs = putRun(out.Runs, Run{Task: "c", Place: 1, Role: Reviewer, Claim: "v", Entry: 2, MovedBack: true, Given: true})
			report := Report{Key: "c-review-2", Claim: "v", Role: Reviewer, Task: "c", Generation: 3, Serving: 3, Entry: 2,
				Commit: head, Summary: "review", Body: `{"review":2}`, Record: "c-review-2", Version: 2, Session: "s-rev"}
			passed, effects := Step(out, NewReport(400, report))
			c = passed.Tasks[1]
			end, _ = rowOf(passed.Rows, "c", 1, Reviewer)
			t.Logf("after c's reviewer's report at %s: effects %v; c = state %s, place %d, wait %q, passed head %q; c's reviewer's row: commit %q, decision %+v",
				head, kindsOf(effects), c.State, c.At, c.Wait, c.PassedHead, end.Commit, end.Decision)
			if tc.moved {
				if c.State != TaskRunning || c.At != 1 || c.Wait != "" {
					t.Errorf("after c's reviewer's report at the moved head c2, c = state %s, place %d, wait %q (%v); want it running at its reviewer: the held approval of c1 approves nothing at c2",
						c.State, c.At, c.Wait, kindsOf(effects))
				}
				return
			}
			if c.State != TaskPassed || c.PassedHead != "c1" {
				t.Errorf("after c's reviewer's report on the new join, c = state %s, place %d, wait %q, passed head %q (%v); want it passed at c1 on the held approval",
					c.State, c.At, c.Wait, c.PassedHead, kindsOf(effects))
			}
		})
	}
}

// The rejoined reviewer's report: c's join ends and its reviewer starts on the new join (entry 2); the
// reviewer then completes at c1. With no new decision, the round is undecided: the maintainer's request for
// changes from before the rejoin must not reject it again and send a back. The control is the reviewer's own
// approval of c1 before its completion, which passes c.
func TestTheRejoinedReviewersReportIsNotRejectedByTheDecisionBeforeTheRejoin(t *testing.T) {
	t.Parallel()
	report := Report{Key: "c-review-2", Claim: "v", Role: Reviewer, Task: "c", Generation: 3, Serving: 3, Entry: 2,
		Commit: "c1", Summary: "review", Body: `{"review":2}`, Record: "c-review-2", Version: 2, Session: "s-rev"}
	for _, tc := range []struct {
		name   string
		own    bool
		passes bool
	}{
		{name: "the reviewer's completion with no new decision"},
		{name: "control: the reviewer's own approval, then its completion", own: true, passes: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := rejoined(t, false)
			s.Tasks[1].Wait = ""
			s.Runs = putRun(s.Runs, Run{Task: "c", Place: 1, Role: Reviewer, Claim: "v", Entry: 2, MovedBack: true, Given: true})
			if tc.own {
				row, _ := rowOf(s.Rows, "c", 1, Reviewer)
				row.Decision = ReviewDecision{State: DecisionApproved, Head: "c1", Body: "lgtm"}
				s.Rows = putRow(s.Rows, row)
			}
			out, effects := Step(s, NewReport(300, report))
			a, c := out.Tasks[0], out.Tasks[1]
			if a.State != TaskPassed || a.Pass != 1 {
				t.Errorf("after c's reviewer's report on the new join, a = state %s, pass %d (%v); want it passed at pass 1: the request for changes before the rejoin rejected the new round",
					a.State, a.Pass, kindsOf(effects))
			}
			if tc.passes {
				if c.State != TaskPassed {
					t.Errorf("after the reviewer's own approval and report, c = state %s, wait %q; want it passed", c.State, c.Wait)
				}
				return
			}
			if c.State != TaskRunning || c.At != 1 || c.Wait != "" {
				t.Errorf("after the reviewer's completion with no new decision, c = state %s, place %d, wait %q; want it running at its reviewer, the round undecided",
					c.State, c.At, c.Wait)
			}
		})
	}
}

func TestStaleEvidenceRejoinsAttester(t *testing.T) {
	t.Parallel()
	review := LineStep{Phase: Reviewing, Role: Reviewer, Claim: "v", Attests: true, Type: TypeReview}
	merge := LineStep{Phase: Merging, Role: Merger, Claim: "merger"}
	for _, tc := range []struct {
		name         string
		source       string
		verdict      string
		missing      bool
		inputMain    bool
		attesterMain bool
		staleJoin    bool
		rejected     bool
		passed       bool
		wantRejoin   bool
	}{
		{name: "failed at current head", source: "a1", verdict: VerdictFail, wantRejoin: true},
		{name: "failed input on main", source: "a1", verdict: VerdictFail, inputMain: true, wantRejoin: true},
		{name: "missing evidence", missing: true, wantRejoin: true},
		{name: "old source head", source: "a0", verdict: VerdictPass, wantRejoin: true},
		{name: "passed attester", source: "a1", verdict: VerdictFail, passed: true, wantRejoin: true},
		{name: "waiting attester on main", source: "a1", verdict: VerdictFail, attesterMain: true, wantRejoin: true},
		{name: "passed attester on main", source: "a1", verdict: VerdictFail, passed: true, attesterMain: true, wantRejoin: true},
		{name: "stale join is not a return", source: "a1", verdict: VerdictPass, passed: true, staleJoin: true, wantRejoin: true},
		{name: "rejected row is not a return", source: "a1", verdict: VerdictPass, rejected: true, wantRejoin: true},
		{name: "current pass at gate", source: "a1", verdict: VerdictPass},
		{name: "current pass on main", source: "a1", verdict: VerdictPass, inputMain: true},
		{name: "current pass of passed attester", source: "a1", verdict: VerdictPass, passed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := beforeRejoin(false)
			s.RunningAgentsKnown = true
			s.Tasks[1].Line = []LineStep{review, merge}
			s.Tasks[1].JoinedInputs = []Input{{Key: "a", Head: "a1"}, {Key: "head:c", Head: "c1"}}
			s.Rows[0].Decision = ReviewDecision{State: DecisionApproved, Head: "c1"}
			if tc.inputMain {
				s.Tasks[0].PullState = PullRequestMerged
			}
			if tc.attesterMain {
				s.Tasks[1].PullState = PullRequestMerged
			}
			if tc.staleJoin {
				s.Tasks[1].JoinedInputs[0].Head = "a0"
			}
			if tc.rejected {
				s.Rows[0].Decision.State = DecisionChangesRequested
			}
			if tc.passed {
				s.Tasks[1].Line = []LineStep{review}
				s.Tasks[1].State, s.Tasks[1].Wait = TaskPassed, ""
			}
			s.Evidence = nil
			if !tc.missing {
				s.Evidence = []Attestation{{Task: "a", Attester: "c", Position: 1, Entry: 1, Attempt: 1,
					SourceHead: tc.source, ReadHead: "c1", Verdict: tc.verdict, Report: "c-review"}}
			}
			got, effects := Step(s, NewSettle(300))
			c := got.Tasks[1]
			joins := 0
			for _, effect := range effects {
				if effect.Kind == EffectJoin && effect.Join.Task == "c" && effect.Join.Attempt == 2 {
					joins++
				}
				if effect.Kind == EffectEndStep && effect.Step.Task == "c" &&
					effect.Step.Result == ResultFailed && effect.Step.ReturnedTo != 0 {
					t.Errorf("settle returned c rather than rejoining it: %+v", effect.Step)
				}
			}
			if tc.wantRejoin {
				if c.State != TaskRunning || c.Wait != WaitJoin || c.At != 1 || c.JoinAttempt != 2 ||
					c.Pass != s.Tasks[1].Pass+1 || joins != 1 {
					t.Errorf("c = %+v, joins at attempt 2 = %d; want rejoin at place 1, pass raised once", c, joins)
				}
			} else if c.Wait == WaitJoin || c.JoinAttempt != 1 || joins != 0 {
				t.Errorf("current evidence rejoined c: %+v; effects %+v", c, effects)
			}
		})
	}
}

func TestDoneAttesterStaleEvidenceRerun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		source     string
		onMain     bool
		outOfFlow  bool
		verifying  bool
		wantRejoin bool
	}{
		{name: "stale", source: "h0", wantRejoin: true},
		{name: "current evidence", source: "h1"},
		{name: "own pull request merged", source: "h0", onMain: true, wantRejoin: true},
		{name: "out of workflow", source: "h0", outOfFlow: true},
		{name: "another task verifying", source: "h0", verifying: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := State{Attests: true, RunningAgentsKnown: true, OutOfWorkflow: tc.outOfFlow,
				Tasks: []Task{
					{ID: "a", Line: []LineStep{{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true}},
						At: 1, State: TaskPassed, PassedHead: "h1", JoinedHead: "h1",
						JoinedInputs: []Input{{Key: "head:a", Head: "h1"}}, ReadComparedKnown: true},
					{ID: "b", Line: []LineStep{{Phase: Testing, Role: Tester, Claim: "t", Attests: true}},
						At: 1, State: TaskDone, Needs: []string{"a"}, PassedHead: "hb", JoinedHead: "hb",
						JoinedInputs: []Input{{Key: "a", Head: "h0"}}},
				},
				Runs: []Run{{Task: "a", Place: 1, Role: Implementer, Claim: "i", Entry: 1, Given: true}},
				Evidence: []Attestation{{Task: "a", Attester: "b", Position: 1, SourceHead: tc.source,
					ReadHead: "r0", Verdict: VerdictPass}}}
			if tc.onMain {
				s.Tasks[1].PullState, s.Tasks[1].PullHead = PullRequestMerged, "hb"
			}
			if tc.verifying {
				s.Tasks = append(s.Tasks, Task{ID: "v", State: TaskVerifying})
			}
			got, effects := Step(s, NewSettle(300))
			b, joins := got.Tasks[1], 0
			for _, effect := range effects {
				if effect.Kind == EffectJoin && effect.Join.Task == "b" {
					joins++
				}
			}
			if tc.wantRejoin {
				if b.State != TaskRunning || b.Wait != WaitJoin || b.At != 1 || b.Pass != 1 ||
					b.JoinAttempt != 1 || joins != 1 {
					t.Errorf("b = %+v, joins = %d; want rerun at place 1, attempt 1", b, joins)
				}
				if tc.onMain && (b.PullState != PullRequestMerged || b.PassedHead != "hb") {
					t.Errorf("rerun lost merged work: %+v", b)
				}
				if got.Tasks[0].State != TaskPassed {
					t.Errorf("a = %+v; want passed until the rerun covers it", got.Tasks[0])
				}
			} else if b.State != TaskDone || b.Pass != 0 || b.JoinAttempt != 0 || joins != 0 {
				t.Errorf("b = %+v, joins = %d; want done without rerun", b, joins)
			}
		})
	}
}

func TestMergeGateHoldsForStaleDoneAttesterBeforeItsJoinIsReady(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		kSource    string
		wantClosed bool
	}{
		{name: "stale done attester", kSource: "a0", wantClosed: true},
		{name: "current evidence control", kSource: "a1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			implA := LineStep{Phase: Implementing, Role: Implementer, Claim: "ia", Implements: true}
			implB := LineStep{Phase: Implementing, Role: Implementer, Claim: "ib", Implements: true}
			cStep := LineStep{Phase: Testing, Role: Tester, Claim: "c", Attests: true}
			kStep := LineStep{Phase: Testing, Role: Tester, Claim: "q", Attests: true}
			mStep := LineStep{Phase: Testing, Role: Tester, Claim: "t", Attests: true}
			merge := LineStep{Phase: Merging, Role: Merger, Claim: "merger"}
			mInputs := []Input{{Key: "a", Head: "a1"}, {Key: "attestation:a:c:1", Head: "hc"}}
			if tc.kSource == "a1" {
				mInputs = append(mInputs, Input{Key: "attestation:a:k:1", Head: "hk"})
			}
			mInputs = append(mInputs, Input{Key: "attestation:b:k:1", Head: "hk"},
				Input{Key: "b", Head: "b1"}, Input{Key: "k", Head: "hk"})
			mJoined := append([]Input(nil), mInputs[:len(mInputs)-1]...)
			mJoined = append(mJoined, Input{Key: "head:m", Head: "hm"}, mInputs[len(mInputs)-1])
			ev := func(task, attester, source, read string) Attestation {
				return Attestation{Task: task, Attester: attester, Position: 1, Entry: 1, Attempt: 1,
					SourceHead: source, ReadHead: read, Verdict: VerdictPass, Report: "rec-" + attester}
			}
			s := State{Issue: "L-7", Tree: "L-1", Generation: 3, Owner: "L-1/architect",
				Attests: true, MovedAt: 100, RunningAgentsKnown: true, LastEffect: 4,
				PullRequest: PullRequest{State: PullRequestOpen, Head: "hm", Repo: "o/r", Number: 12, Task: "m"},
				Tasks: []Task{
					{ID: "a", Line: []LineStep{implA}, At: 1, State: TaskPassed, PassedHead: "a1",
						JoinedHead: "a1", JoinedInputs: []Input{{Key: "head:a", Head: "a1"}},
						ReadComparedKnown: true, PullState: PullRequestMerged, PullHead: "a1"},
					{ID: "b", Line: []LineStep{implB}, At: 1, State: TaskDone, PassedHead: "b1",
						JoinedHead: "b1", JoinedInputs: []Input{{Key: "head:b", Head: "b1"}}, ReadComparedKnown: true},
					{ID: "c", Line: []LineStep{cStep}, At: 1, State: TaskRunning, Wait: WaitAttestation,
						Needs: []string{"a"}, PassedHead: "hc", JoinedHead: "hc",
						JoinedInputs: []Input{{Key: "a", Head: "a1"}, {Key: "head:c", Head: "hc"}},
						ReadCompared: []Input{{Key: "a", Head: "a1"}}, ReadComparedKnown: true,
						PullState: PullRequestMerged, PullHead: "hc"},
					{ID: "k", Line: []LineStep{kStep}, At: 1, State: TaskDone, Needs: []string{"b", "c"},
						PassedHead: "hk", JoinedHead: "hk", JoinAttempt: 1,
						JoinedInputs: []Input{{Key: "a", Head: "a0"}, {Key: "b", Head: "b1"}, {Key: "c", Head: ""}}},
					{ID: "m", Line: []LineStep{mStep, merge}, At: 1, State: TaskRunning, Wait: WaitAttestation,
						Needs: []string{"k"}, JoinedHead: "hm", JoinedInputs: mJoined, ReadCompared: mInputs,
						ReadComparedKnown: true, JoinAttempt: 1, PullState: PullRequestOpen, PullHead: "hm"},
				},
				Runs: []Run{
					{Task: "a", Place: 1, Role: Implementer, Claim: "ia", Entry: 1, Given: true},
					{Task: "b", Place: 1, Role: Implementer, Claim: "ib", Entry: 1, Given: true},
					{Task: "c", Place: 1, Role: Tester, Claim: "c", Entry: 1, Given: true},
					{Task: "k", Place: 1, Role: Tester, Claim: "q", Entry: 1, Given: true},
					{Task: "m", Place: 1, Role: Tester, Claim: "t", Entry: 1, Given: true},
				},
				Rows: []Row{
					{Task: "c", Place: 1, Role: Tester, Claim: "c", Commit: "hc", Completed: 200, Verdict: VerdictPass, Record: "rec-c", Version: 1},
					{Task: "k", Place: 1, Role: Tester, Claim: "q", Commit: "hk", Completed: 150, Verdict: VerdictPass, Record: "rec-k", Version: 1},
					{Task: "m", Place: 1, Role: Tester, Claim: "t", Commit: "hm", Completed: 210, Verdict: VerdictPass, Record: "rec-m", Version: 1},
				},
				Entries: []RoleEntry{{Role: Implementer, Entry: 1}, {Role: Tester, Entry: 1}},
				Evidence: []Attestation{ev("a", "c", "a1", "hc"), ev("a", "k", tc.kSource, "hk"),
					ev("a", "m", "a1", "hm"), ev("b", "k", "b1", "hk"), ev("b", "m", "b1", "hm")},
			}
			if _, ready := joinInputs(s.Tasks, s.Tasks[3]); ready {
				t.Fatal("fixture: k's join must not be ready while c is running")
			}
			got, effects := Step(s, NewSettle(300))
			m, k := got.Tasks[4], got.Tasks[3]
			if tc.wantClosed {
				if m.At != 1 || m.Wait != WaitAttestation {
					t.Errorf("m = %+v; its merge gate opened before k's stale rerun completed; effects %+v", m, effects)
				}
				if k.State != TaskRunning || k.Wait != WaitJoin || k.JoinAttempt != 2 {
					t.Errorf("k = %+v; want the later pass to rerun k after c passes", k)
				}
			} else if m.At != 2 || m.Wait != "" || k.State != TaskDone || k.JoinAttempt != 1 {
				t.Errorf("current-evidence control: m = %+v, k = %+v; want merge and no rerun; effects %+v", m, k, effects)
			}
		})
	}
}

func TestMergeGateRerunsReadyDoneAttesterFirst(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		source     string
		wantRejoin bool
	}{
		{name: "stale", source: "h0", wantRejoin: true},
		{name: "current", source: "h1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inputs := []Input{{Key: "a", Head: "h1"}, {Key: "attestation:a:b:1", Head: "r0"}, {Key: "b", Head: "hb"}}
			s := State{Attests: true, RunningAgentsKnown: true, MovedAt: 100,
				Tasks: []Task{
					{ID: "m", Line: []LineStep{{Phase: Testing, Role: Tester, Claim: "t"}, {Phase: Merging, Role: Merger, Claim: "merger"}},
						At: 1, State: TaskRunning, Wait: WaitAttestation, Needs: []string{"b"}, JoinedHead: "hm",
						JoinedInputs: []Input{{Key: "a", Head: "h1"}, {Key: "attestation:a:b:1", Head: "r0"},
							{Key: "b", Head: "hb"}, {Key: "head:m", Head: "hm"}},
						ReadCompared: inputs, ReadComparedKnown: true},
					{ID: "a", Line: []LineStep{{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true}},
						At: 1, State: TaskPassed, PassedHead: "h1", JoinedHead: "h1",
						JoinedInputs: []Input{{Key: "head:a", Head: "h1"}}, PullState: PullRequestMerged, PullHead: "h1"},
					{ID: "b", Line: []LineStep{{Phase: Testing, Role: Tester, Claim: "t", Attests: true}},
						At: 1, State: TaskDone, Needs: []string{"a"}, PassedHead: "hb", JoinedHead: "hb",
						JoinedInputs: []Input{{Key: "a", Head: "h0"}}},
				},
				Rows: []Row{{Task: "m", Place: 1, Role: Tester, Claim: "t", Commit: "hm", Completed: 200,
					Verdict: VerdictPass, Record: "rec-m", Version: 1}},
				Evidence: []Attestation{{Task: "a", Attester: "b", Position: 1, SourceHead: tc.source,
					ReadHead: "r0", Verdict: VerdictPass}},
			}
			got, effects := Step(s, NewSettle(300))
			m, b := got.Tasks[0], got.Tasks[2]
			joins := 0
			for _, effect := range effects {
				if effect.Kind == EffectJoin && effect.Join.Task == "b" {
					joins++
				}
			}
			if tc.wantRejoin {
				if b.State != TaskRunning || b.Wait != WaitJoin || b.JoinAttempt != 1 || joins != 1 ||
					m.At != 1 || m.Wait != WaitAttestation {
					t.Errorf("m = %+v, b = %+v, joins = %d; want rerun before gate opens", m, b, joins)
				}
			} else if m.At != 2 || b.State != TaskDone || joins != 0 {
				t.Errorf("m = %+v, b = %+v, joins = %d; want current-evidence gate to open", m, b, joins)
			}
		})
	}
}

// While m verifies, c's stale join is not rejoined, and c records why it waits: its wait is the
// verifying (WaitVerifying), so a read of c names its next move. Once the verifying ends (m done,
// the issue closed), the next settle rejoins c, which ends that wait. The copy's
// Witnesses/VerifyingWait.lean holds the same reading of the guard.
func TestStaleJoinRejoinWaitsWhileAnotherTaskVerifies(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		verifying  bool
		wantRejoin bool
	}{
		{name: "another task verifies", verifying: true},
		{name: "no task verifies", wantRejoin: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := beforeRejoin(false)
			s.RunningAgentsKnown = true
			s.Tasks[1].State, s.Tasks[1].Wait = TaskPassed, ""
			s.Tasks[1].PullState = PullRequestMerged
			s.Tasks[1].JoinedInputs = []Input{{Key: "a", Head: "a0"}, {Key: "head:c", Head: "c1"}}
			s.Rows[0].Decision = ReviewDecision{State: DecisionApproved, Head: "c1"}
			s.Evidence = []Attestation{{Task: "a", Attester: "c", Position: 1, Entry: 1, Attempt: 1,
				SourceHead: "a1", ReadHead: "c1", Verdict: VerdictPass}}
			if tc.verifying {
				s.Tasks = append(s.Tasks, Task{ID: "m", Line: []LineStep{{Phase: Merging, Role: Merger}},
					At: 1, State: TaskVerifying})
			}
			got, effects := Step(s, NewSettle(300))
			c, joins := got.Tasks[1], 0
			for _, effect := range effects {
				if effect.Kind == EffectJoin && effect.Join.Task == "c" {
					joins++
				}
			}
			if tc.wantRejoin {
				if c.State != TaskRunning || c.Wait != WaitJoin || c.JoinAttempt != 2 || joins != 1 {
					t.Errorf("c = %+v, joins = %d; want the stale join rerun when nothing verifies", c, joins)
				}
			} else if c.State != TaskPassed || c.Wait != "verifying" || c.JoinAttempt != 1 || joins != 0 {
				t.Errorf("c = %+v, joins = %d; want no stale-join rejoin while m verifies, c waiting for that verifying", c, joins)
			}
			if !tc.verifying {
				return
			}
			got.Tasks[2].State = TaskDone
			after, effects := Step(got, NewSettle(400))
			c, joins = after.Tasks[1], 0
			for _, effect := range effects {
				if effect.Kind == EffectJoin && effect.Join.Task == "c" {
					joins++
				}
			}
			if c.State != TaskRunning || c.Wait != WaitJoin || c.JoinAttempt != 2 || joins != 1 {
				t.Errorf("after m's verifying ended c = %+v, joins = %d; want the stale join rerun, its verifying wait ended", c, joins)
			}
		})
	}
}

func TestWaitingAttesterDoesNotRejoinWhileAnotherTaskVerifies(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{"rejected", "unreported", "stale evidence"} {
		for _, verifying := range []bool{true, false} {
			name := reason + "/nothing verifies"
			if verifying {
				name = reason + "/another task verifies"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				s := beforeRejoin(false)
				s.RunningAgentsKnown = true
				s.Tasks[1].JoinedInputs = []Input{{Key: "a", Head: "a1"}, {Key: "head:c", Head: "c1"}}
				s.Rows[0].Decision = ReviewDecision{State: DecisionApproved, Head: "c1"}
				s.Evidence[0].Verdict = VerdictPass
				switch reason {
				case "rejected":
					s.Rows[0].Decision.State = DecisionChangesRequested
				case "unreported":
					s.Rows[0].Commit, s.Rows[0].Record = "", ""
					s.Rows[0].Decision.Person = true
				case "stale evidence":
					s.Evidence[0].SourceHead = "a0"
				}
				if verifying {
					s.Tasks = append(s.Tasks, Task{ID: "m", Line: []LineStep{{Phase: Merging, Role: Merger}},
						At: 1, State: TaskVerifying})
				}
				got, effects := Step(s, NewSettle(300))
				c, joins := got.Tasks[1], 0
				for _, effect := range effects {
					if effect.Kind == EffectJoin && effect.Join.Task == "c" {
						joins++
					}
				}
				if verifying {
					if c.State != TaskRunning || c.Wait != WaitVerifying || c.JoinAttempt != 1 || joins != 0 {
						t.Errorf("c = %+v, joins = %d; want waiting for m's verifying without rejoin while m verifies", c, joins)
					}
				} else if c.State != TaskRunning || c.Wait != WaitJoin || c.JoinAttempt != 2 || joins != 1 {
					t.Errorf("c = %+v, joins = %d; want rejoin when nothing verifies", c, joins)
				}
			})
		}
	}
}
