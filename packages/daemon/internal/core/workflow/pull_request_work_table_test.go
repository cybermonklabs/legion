package workflow

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

func existingPullReview(own bool, decision string) State {
	s := msBase()
	s.PullRequest = msOwnPull(PullRequestOpen, "m", "m1")
	s.Tasks = []Task{{ID: "m", PullRequestWork: own, At: 1, State: TaskRunning, PassedHead: "m1",
		PullState: PullRequestOpen, PullHead: "m1", PullRepo: "o/r", PullNumber: 12,
		Line: []LineStep{msReviewStep, {Phase: Accepting, Role: Architect, Owner: true}, msMergeStep}}}
	s.Runs = []Run{{Task: "m", Place: 1, Role: Reviewer, Claim: "v", Entry: 1, Given: true}}
	s.Rows = []Row{{Task: "m", Place: 1, Role: Reviewer, Decision: msDecision(decision, "m1")}}
	return s
}

func TestPullRequestWorkReviewTable(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, decision, result, verdict string
		work                            bool
		place, pass                     int64
	}{
		{name: "approval attests the pull request", decision: DecisionApproved, work: true, place: 2, result: ResultPassed, verdict: VerdictPass},
		{name: "rejection moves on without a pass", decision: DecisionChangesRequested, work: true, place: 2, result: ResultFailed, verdict: VerdictFail},
		{name: "control approval without own work", decision: DecisionApproved, place: 2, result: ResultPassed},
		{name: "control rejection reruns the step", decision: DecisionChangesRequested, place: 1, pass: 1, result: ResultFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := existingPullReview(tc.work, tc.decision)
			got, effects := Step(start, NewReport(200, msReviewerReport("m", "m1", "review")))
			if task := got.Tasks[0]; task.At != tc.place || task.Pass != tc.pass || task.Wait != "" {
				t.Errorf("task stands at %d, pass %d, wait %q; want %d, %d, no wait", task.At, task.Pass, task.Wait, tc.place, tc.pass)
			}
			var want []Attestation
			if tc.verdict != "" {
				want = []Attestation{{Task: "m", Attester: "m", Position: 1, Entry: 1, SourceHead: "m1", ReadHead: "m1", Verdict: tc.verdict, Report: "rec-rev"}}
			}
			if !reflect.DeepEqual(got.Evidence, want) {
				t.Errorf("evidence = %+v; want %+v", got.Evidence, want)
			}
			checkPullRequestWorkEffects(t, effects)
			if !slices.ContainsFunc(effects, func(e Effect) bool {
				return e.Kind == EffectEndStep && e.Step.Place == 1 && e.Step.Result == tc.result && e.Step.Record == "rec-rev" &&
					(e.Step.ReturnedTo == 0 && tc.pass == 0 || e.Step.ReturnedTo == 1 && tc.pass == 1)
			}) {
				t.Errorf("effects = %+v; want the review ended %s with its report", effects, tc.result)
			}
		})
	}
}

func TestPullRequestWorkRejectsAnOldReport(t *testing.T) {
	t.Parallel()
	got, effects := Step(existingPullReview(true, DecisionApproved), NewReport(200, msReviewerReport("m", "old-head", "review")))
	if got.Tasks[0].At != 1 || len(got.Evidence) != 0 || len(effects) != 1 || effects[0].Kind != EffectRefuse || effects[0].Refuse.Code != "ATTESTATION_OLD_HEAD" {
		t.Fatalf("review of an old head left evidence %+v and effects %+v; want ATTESTATION_OLD_HEAD and no move", got.Evidence, effects)
	}
}

func TestPullRequestWorkReviewDecisionAfterReport(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		decision, want string
	}{
		{DecisionApproved, VerdictPass},
		{DecisionChangesRequested, VerdictFail},
	} {
		t.Run(tc.decision, func(t *testing.T) {
			start := existingPullReview(true, "")
			start.Tasks[0].Line = []LineStep{msReviewStep, msTestStep, msMergeStep}
			before, _ := Step(start, NewReport(200, msReviewerReport("m", "m1", "review")))
			if before.Tasks[0].At != 1 {
				t.Fatalf("review moved before a decision: %+v", before.Tasks[0])
			}
			before.Rows[0].Decision = msDecision(tc.decision, "m1")
			got, effects := Step(before, NewPullRequest(201, PullRequestEvent{Task: "m", PullRequest: before.PullRequest}))
			checkPullRequestWorkEffects(t, effects)
			if got.Tasks[0].At != 2 || len(got.Evidence) != 1 || got.Evidence[0].Verdict != tc.want || got.Evidence[0].SourceHead != "m1" {
				t.Errorf("decision left the task at %d with evidence %+v; want testing and %s at m1", got.Tasks[0].At, got.Evidence, tc.want)
			}
			if !slices.ContainsFunc(effects, func(e Effect) bool {
				return e.Kind == EffectOweTask && e.Owe.Role == Tester && e.Owe.Report.Record == "rec-rev" &&
					e.Owe.Report.Body == `{"review":1}`
			}) {
				t.Errorf("effects = %+v; want the tester owed the saved review and its record", effects)
			}
		})
	}
}

func TestPullRequestWorkNeverRestartsACarriedJoin(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		work bool
		join bool
	}{
		{name: "existing pull request", work: true},
		{name: "control ordinary task", join: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := existingPullReview(tc.work, "")
			s.Tasks[0].Wait, s.Tasks[0].JoinUnqueued = WaitJoin, true
			_, effects := Step(s, NewSettle(201))
			joined := slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectJoin && e.Join.Carried })
			if joined != tc.join {
				t.Errorf("settle joined = %t; want %t", joined, tc.join)
			}
		})
	}
}

func TestPullRequestWorkTestFailureCarriesTheReportForward(t *testing.T) {
	t.Parallel()
	s := existingPullReview(true, "")
	s.Tasks[0].Line = append([]LineStep{msTestStep}, s.Tasks[0].Line...)
	s.Runs = []Run{{Task: "m", Place: 1, Role: Tester, Claim: "t", Entry: 1, Given: true}}
	s.Rows = nil
	got, effects := Step(s, NewReport(200, msTesterReport("m", "m1", nil)))
	checkPullRequestWorkEffects(t, effects)
	if task := got.Tasks[0]; task.At != 2 || task.Pass != 0 || task.Wait != "" {
		t.Errorf("task stands at %d, pass %d, wait %q; want reviewer at 2, pass 0, no wait", task.At, task.Pass, task.Wait)
	}
	if len(got.Evidence) != 1 || got.Evidence[0].Verdict != VerdictFail || got.Evidence[0].SourceHead != "m1" {
		t.Errorf("evidence = %+v; want the tester's fail at m1 alone", got.Evidence)
	}
	if !slices.ContainsFunc(effects, func(e Effect) bool {
		return e.Kind == EffectOweTask && e.Owe.Role == Reviewer && e.Owe.Report.Body == `{"test":1}` && e.Owe.Report.Verdict == VerdictFail && !e.Owe.MovedBack
	}) {
		t.Errorf("effects = %+v; want the reviewer owed the tester's failure report on a forward move", effects)
	}
}

func TestPullRequestWorkMergeGateTable(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, head, source, verdict string
		work, run, unread           bool
		testSource                  string
		forward                     Forward
		history                     []Forward
		place, pass                 int64
		wait, owed, readFrom        string
	}{
		{name: "signed off and passed at the current head", work: true, run: true, head: "m1", source: "m1", verdict: VerdictPass, place: 3, owed: Merger},
		{name: "failed review after sign-off", work: true, run: true, head: "m1", source: "m1", verdict: VerdictFail, place: 1, pass: 1, owed: Reviewer},
		{name: "unknown pair reads once and holds the gate", work: true, run: true, head: "m2", source: "m1", verdict: VerdictPass,
			testSource: "m1", place: 3, wait: WaitAttestation, readFrom: "m1"},
		{name: "base merges keep both passes and acceptance", work: true, run: true, head: "m2", source: "m1", verdict: VerdictPass,
			testSource: "m1", forward: Forward{From: "m1", To: "m2", Carries: true}, place: 4, owed: Merger},
		{name: "a positive answer does not prove a different source", work: true, run: true, head: "m3", source: "m1", verdict: VerdictPass,
			testSource: "m2", forward: Forward{From: "m1", To: "m3", Carries: true}, place: 3, wait: WaitAttestation, readFrom: "m2"},
		{name: "two decided source heads keep all passes and acceptance", work: true, run: true, head: "m3", source: "m1", verdict: VerdictPass,
			testSource: "m2", forward: Forward{From: "m2", To: "m3", Carries: true},
			history: []Forward{{From: "m1", To: "m3", Carries: true}}, place: 4, owed: Merger},
		{name: "an earlier rejected pair stays rejected", work: true, run: true, head: "m3", source: "m1", verdict: VerdictPass,
			testSource: "m2", forward: Forward{From: "m2", To: "m3", Carries: true},
			history: []Forward{{From: "m1", To: "m3"}}, place: 1, pass: 1, owed: Reviewer},
		{name: "another head needs a new read of the original pass", work: true, run: true, head: "m3", source: "m1", verdict: VerdictPass,
			testSource: "m3", forward: Forward{From: "m1", To: "m2", Carries: true}, place: 3, wait: WaitAttestation, readFrom: "m1"},
		{name: "a rejected pair returns to the first stale attester", work: true, run: true, head: "m2", source: "m1", verdict: VerdictPass,
			testSource: "m1", forward: Forward{From: "m1", To: "m2"}, place: 1, pass: 1, owed: Reviewer},
		{name: "a carried pair cannot supply a missing read head", work: true, run: true, unread: true, head: "m2", source: "m1", verdict: VerdictPass,
			forward: Forward{From: "m1", To: "m2", Carries: true}, place: 1, pass: 1, owed: Reviewer},
		{name: "missing pass and no current acceptance run", work: true, head: "m1", place: 1, pass: 1, owed: Reviewer},
		{name: "control unread integration task rejoins", head: "m1", place: 1, pass: 1, wait: WaitJoin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := existingPullReview(tc.work, DecisionApproved)
			gate := int64(2)
			if tc.testSource != "" {
				gate++
				s.Tasks[0].Line = append([]LineStep{msReviewStep, msTestStep}, s.Tasks[0].Line[1:]...)
				s.Runs = append(s.Runs, Run{Task: "m", Place: 2, Role: Tester, Claim: "t", Entry: 1, Given: true})
			}
			s.Tasks[0].At, s.Tasks[0].Wait = gate, WaitAttestation
			s.Tasks[0].PullHead, s.Tasks[0].PassedHead, s.Tasks[0].Forward = tc.head, tc.head, tc.forward
			s.Tasks[0].ForwardHistory = tc.history
			if !tc.work {
				s.Tasks[0].JoinedHead = "m1"
			}
			s.PullRequest.Head = tc.head
			s.Rows[0].Commit, s.Rows[0].Report, s.Rows[0].Record = "m1", `{"review":1}`, "rec-rev"
			s.Rows = append(s.Rows, Row{Task: "m", Place: gate, Role: Architect, Completed: 201})
			if tc.run {
				s.Runs = append(s.Runs, Run{Task: "m", Place: gate, Role: Architect})
			}
			if tc.verdict != "" {
				s.Evidence = []Attestation{{Task: "m", Attester: "m", Position: 1, Entry: 1,
					SourceHead: tc.source, ReadHead: tc.source, Verdict: tc.verdict, Report: "rec-rev"}}
				if tc.unread {
					s.Evidence[0].ReadHead = ""
				}
			}
			if tc.testSource != "" {
				s.Evidence = append(s.Evidence, Attestation{Task: "m", Attester: "m", Position: 2, Entry: 1,
					SourceHead: tc.testSource, ReadHead: tc.testSource, Verdict: VerdictPass, Report: "rec-test"})
			}
			got, effects := Step(s, NewSettle(202))
			if task := got.Tasks[0]; task.At != tc.place || task.Pass != tc.pass || task.Wait != tc.wait || task.PassedHead != tc.head {
				t.Errorf("task stands at %d, pass %d, wait %q, head %q; want %d, %d, %q, %q", task.At, task.Pass, task.Wait, task.PassedHead,
					tc.place, tc.pass, tc.wait, tc.head)
			}
			if !tc.work {
				if !slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectJoin && e.Join.Task == "m" }) {
					t.Errorf("effects = %+v; want the ordinary integration task rejoined", effects)
				}
				return
			}
			checkPullRequestWorkEffects(t, effects)
			if !reflect.DeepEqual(got.Evidence, s.Evidence) {
				t.Errorf("evidence = %+v; want to keep the attesters' original reports %+v", got.Evidence, s.Evidence)
			}
			var reads []ReadForward
			var starts []Owe
			for _, e := range effects {
				switch e.Kind {
				case EffectReadForward:
					reads = append(reads, e.Forward)
				case EffectOweTask, EffectAwaitAgent:
					starts = append(starts, e.Owe)
				}
			}
			var wantReads []ReadForward
			if tc.readFrom != "" {
				wantReads = []ReadForward{{Task: "m", From: tc.readFrom, To: tc.head}}
			}
			if !reflect.DeepEqual(reads, wantReads) {
				t.Errorf("forward reads = %+v; want %+v", reads, wantReads)
			}
			if tc.owed == "" {
				if len(starts) != 0 {
					t.Errorf("starts = %+v; want none while the gate waits", starts)
				}
			} else if len(starts) != 1 || starts[0].Role != tc.owed || starts[0].Place != tc.place ||
				starts[0].MovedBack != (tc.owed == Reviewer) ||
				(tc.owed == Reviewer && (starts[0].Entry != 2 || starts[0].Report.Body != `{"review":1}` || starts[0].Report.Record != "rec-rev")) {
				t.Errorf("starts = %+v; want only %s at place %d", starts, tc.owed, tc.place)
			}
		})
	}
}

func TestPullRequestWorkTerminalReviewSettlesAtTheMergeGate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, wait, owed string
		forward          Forward
		history          []Forward
		reads            []ReadForward
		place, pass      int64
	}{
		{name: "no answer asks only for the earliest unclear pass", place: 2, wait: WaitAttestation,
			reads: []ReadForward{{Task: "m", From: "m1", To: "m3"}}},
		{name: "a negative answer restarts the reviewer", place: 2, pass: 1, owed: Reviewer,
			forward: Forward{From: "m2", To: "m3"}, history: []Forward{{From: "m1", To: "m3", Carries: true}}},
		{name: "two positive answers start the merger without another review", place: 3, owed: Merger,
			forward: Forward{From: "m2", To: "m3", Carries: true}, history: []Forward{{From: "m1", To: "m3", Carries: true}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := existingPullReview(true, DecisionApproved)
			m := &s.Tasks[0]
			m.Line, m.At, m.Needs = []LineStep{msTestStep, msReviewStep, msMergeStep}, 2, []string{"a"}
			m.PullHead, m.PassedHead = "m2", "m2"
			m.Forward = Forward{From: "m1", To: "m2", Carries: true}
			s.PullRequest.Head = "m2"
			s.Runs[0].Place = 2
			s.Rows[0].Place, s.Rows[0].Decision.Head = 2, "m2"
			s.Evidence = []Attestation{{Task: "m", Attester: "m", Position: 1, Entry: 1, SourceHead: "m1",
				ReadHead: "m1", Verdict: VerdictPass, Report: "rec-test"}}
			// The need has passed its steps, but its own head has not yet been read.
			s.Tasks = append(s.Tasks, Task{ID: "a", At: 1, State: TaskPassed, Line: []LineStep{msImplStep("a-impl")},
				PassedHead: "a1", JoinedHead: "a1"})

			held, effects := Step(s, NewReport(200, msReviewerReport("m", "m2", "review")))
			review := rowAt(held.Rows, "m", 2, Reviewer)
			pass, _ := evidenceOf(held.Evidence, "m", "m", 2)
			if !WaitsAtMergeGate(held.Tasks[0]) || held.Tasks[0].Pass != 0 || review.Completed == 0 ||
				pass.Verdict != VerdictPass || pass.SourceHead != "m2" {
				t.Fatalf("review did not leave a pass waiting at the gate: task %+v, row %+v, pass %+v, effects %v",
					held.Tasks[0], review, pass, kindsOf(effects))
			}

			// The next load sees the need done, and the imported pull request at a new head.
			held.Tasks[1].State = TaskDone
			held.Tasks[0].PullHead, held.Tasks[0].PassedHead, held.PullRequest.Head = "m3", "m3", "m3"
			held.Tasks[0].Forward, held.Tasks[0].ForwardHistory = tc.forward, tc.history
			got, effects := Step(held, NewSettle(201))
			if task := got.Tasks[0]; task.At != tc.place || task.Pass != tc.pass || task.Wait != tc.wait {
				t.Errorf("after settle: place %d, pass %d, wait %q; want %d, %d, %q",
					task.At, task.Pass, task.Wait, tc.place, tc.pass, tc.wait)
			}
			checkPullRequestWorkEffects(t, effects)
			var reads []ReadForward
			var starts []Owe
			for _, e := range effects {
				switch e.Kind {
				case EffectReadForward:
					reads = append(reads, e.Forward)
				case EffectOweTask, EffectAwaitAgent:
					starts = append(starts, e.Owe)
				}
			}
			if !reflect.DeepEqual(reads, tc.reads) {
				t.Errorf("forward reads = %+v; want %+v", reads, tc.reads)
			}
			if tc.owed == "" {
				if len(starts) != 0 {
					t.Errorf("starts = %+v; want none while the gate waits", starts)
				}
			} else if len(starts) != 1 || starts[0].Role != tc.owed || starts[0].MovedBack != (tc.pass != 0) {
				t.Errorf("starts = %+v; want only %s", starts, tc.owed)
			} else if starts[0].Report.Record != "rec-rev" || starts[0].Report.Body != `{"review":1}` {
				t.Errorf("start carries %+v; want the saved review and its record", starts[0].Report)
			}
			if !reflect.DeepEqual(got.Evidence, held.Evidence) {
				t.Errorf("the gate rewrote recorded evidence: got %+v, want %+v", got.Evidence, held.Evidence)
			}
		})
	}
}

func TestPullRequestWorkWithoutAttestersMergesAfterAcceptance(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		retro bool
	}{
		{name: "retro before merge", retro: true},
		{name: "retro beside merge"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := existingPullReview(true, "")
			line := []LineStep{{Phase: Accepting, Role: Architect, Owner: true}}
			if tc.retro {
				line = append(line, msRetroStep)
			}
			s.Tasks[0].Line, s.Tasks[0].Wait, s.Tasks[0].OwnersRetro = append(line, msMergeStep), WaitAttestation, true
			s.OwnArchitect = "owner"
			s.Runs = []Run{{Task: "m", Place: 1, Role: Architect}}
			s.Rows = []Row{{Task: "m", Place: 1, Role: Architect, Completed: 201}}
			got, effects := Step(s, NewSettle(202))
			if tc.retro {
				checkPullRequestWorkEffects(t, effects)
				if got.Tasks[0].At != 2 || !slices.ContainsFunc(effects, func(e Effect) bool {
					return e.Kind == EffectOweTask && e.Owe.Phase == Retro && e.Owe.Claim == "owner"
				}) {
					t.Fatalf("the signed-off task did not enter the owner's retro: task %+v; effects %v", got.Tasks[0], kindsOf(effects))
				}
				got, effects = Step(got, NewReport(203, Report{Key: "retro", Role: Implementer, Claim: "owner",
					Task: "m", Generation: 3, Serving: 3, Entry: 1, Commit: "m1"}))
			}
			checkPullRequestWorkEffects(t, effects)
			if task := got.Tasks[0]; task.At != int64(len(task.Line)) || task.Pass != 0 || task.Wait != "" || len(got.Evidence) != 0 {
				t.Errorf("task %+v, evidence %+v; want merge without a return or any attestation", task, got.Evidence)
			}
			if !slices.ContainsFunc(effects, func(e Effect) bool {
				return e.Kind == EffectOweTask && e.Owe.Role == Merger && !e.Owe.MovedBack
			}) {
				t.Errorf("effects %v; want the merger owed", kindsOf(effects))
			}
		})
	}
}

func TestPullRequestWorkNeedsDoNotGateAttestation(t *testing.T) {
	t.Parallel()
	s := existingPullReview(true, DecisionApproved)
	s.Tasks[0].Needs = []string{"a"}
	s.Tasks = append([]Task{{ID: "a", State: TaskDone, At: 1, Line: []LineStep{{Phase: Planning, Role: Planner}}}}, s.Tasks...)
	reviewed, effects := Step(s, NewReport(200, msReviewerReport("m", "m1", "review")))
	checkPullRequestWorkEffects(t, effects)
	if reviewed.Tasks[1].At != 2 {
		t.Fatalf("review left the task at %d; want acceptance", reviewed.Tasks[1].At)
	}
	reviewed.Tasks[1].Wait = WaitAttestation
	reviewed.Rows = append(reviewed.Rows, Row{Task: "m", Place: 2, Role: Architect, Completed: 201})
	got, effects := Step(reviewed, NewSettle(202))
	checkPullRequestWorkEffects(t, effects)
	if got.Tasks[1].At != 3 || got.Tasks[1].Wait != "" || !slices.ContainsFunc(effects, func(e Effect) bool {
		return e.Kind == EffectOweTask && e.Owe.Role == Merger
	}) {
		t.Errorf("after sign-off, task %+v and effects %v; want the merger owed", got.Tasks[1], kindsOf(effects))
	}
	want := []Attestation{{Task: "m", Attester: "m", Position: 1, Entry: 1, SourceHead: "m1", ReadHead: "m1", Verdict: VerdictPass, Report: "rec-rev"}}
	if !reflect.DeepEqual(got.Evidence, want) {
		t.Errorf("evidence %+v; want only the pull request's own pass %+v", got.Evidence, want)
	}
	if slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectReadInputs }) {
		t.Errorf("effects %v; the pull request's gate should not read joined inputs", kindsOf(effects))
	}
}

func TestPullRequestWorkRetryReplacesOwedStart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		own  bool
	}{{"existing pull request", true}, {"ordinary task", false}} {
		t.Run(tc.name, func(t *testing.T) {
			s := existingPullReview(tc.own, "")
			s.Tasks[0].At, s.Tasks[0].State = 2, TaskPassed
			s.Tasks[0].Line = []LineStep{msTestStep, msReviewStep}
			s.Runs = []Run{
				{Task: "m", Place: 1, Role: Tester, Claim: "t", Entry: 1, Given: true},
				{Task: "m", Place: 2, Role: Reviewer, Claim: "v", Entry: 1, Given: true},
			}
			s.Rows = nil
			old := Owed{Effect: 7, Task: "m", Place: 1, Role: Tester, Claim: "t", Entry: 1}
			s.Owed, s.LastEffect = []Owed{old}, old.Effect

			got, effects := Step(s, NewSettle(202))
			moot, owe := -1, -1
			for i, e := range effects {
				switch {
				case e.Kind == EffectMoot && e.Moot.Episode == int64(old.Effect) && e.Moot.By == core.EntrySuperseded:
					moot = i
				case e.Kind == EffectOweTask && e.Owe.Task == old.Task && e.Owe.Place == old.Place &&
					e.Owe.Role == old.Role && e.Owe.Entry > old.Entry && e.Owe.MovedBack:
					owe = i
				}
			}
			kept := slices.Contains(got.Owed, old)
			t.Logf("place=%d pass=%d moot-index=%d replacement-index=%d old-owed=%t effects=%v",
				got.Tasks[0].At, got.Tasks[0].Pass, moot, owe, kept, kindsOf(effects))
			if tc.own {
				if moot < 0 || owe <= moot || kept || got.Tasks[0].At != 1 || got.Tasks[0].Pass != 1 {
					t.Fatalf("retry must supersede the old testing start and owe its replacement: %+v", effects)
				}
			} else if moot >= 0 || owe >= 0 || !kept || got.Tasks[0].At != 2 {
				t.Fatalf("ordinary task must keep its prior testing start without a retry: %+v", effects)
			}
		})
	}
}

func TestPullRequestMergeReturnKeepsTheMergerAtItsPlace(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		attester bool
		want     EffectKind
	}{
		{name: "the reviewer who read the pull request", attester: true, want: EffectTell},
		{name: "the owner when only acceptance is planned", want: EffectNotice},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := existingPullReview(true, DecisionApproved)
			s.Owner = "owning-architect"
			if !tc.attester {
				s.Tasks[0].Line = s.Tasks[0].Line[1:]
				s.Runs = nil
			} else {
				s.Runs[0].Claim = "reviewer-who-read-the-head"
			}
			at := int64(len(s.Tasks[0].Line))
			s.Tasks[0].At = at
			s.Runs = append(s.Runs, Run{Task: "m", Place: at, Role: Merger, Claim: "merger", Entry: 2, Given: true})
			got, effects := Step(s, NewBackward(203, Backward{Task: "m", Role: Merger, By: "merger",
				Entry: 2, To: Implementing, Reason: "Merge conflict in x.txt"}))
			if !reflect.DeepEqual(got.Tasks, s.Tasks) || !reflect.DeepEqual(got.Runs, s.Runs) || !reflect.DeepEqual(got.Rows, s.Rows) {
				t.Fatalf("return changed the task, its runs or its rows: %+v, %+v, %+v", got.Tasks, got.Runs, got.Rows)
			}
			if len(effects) != 2 || effects[0].Kind != EffectPost || effects[1].Kind != tc.want {
				t.Fatalf("return effects = %+v, want the cause posted and %s", effects, tc.want)
			}
			if tc.attester {
				if message := effects[1].Tell; message.Claim != "reviewer-who-read-the-head" || message.Role != Reviewer {
					t.Errorf("return told %+v, want to wake the reviewer of the pull request", message)
				}
			} else if notice := effects[1].Notice; notice.To != "owning-architect" || notice.Kind != "merge-returned" {
				t.Errorf("return sent %+v, want the owner's merge-returned notice", notice)
			}
		})
	}
}

func checkPullRequestWorkEffects(t *testing.T, effects []Effect) {
	t.Helper()
	for _, e := range effects {
		if e.Kind == EffectJoin {
			t.Errorf("step queued a join of %q", e.Join.Task)
		}
	}
}
