package workflow

import (
	"slices"
	"testing"
)

func TestReviewAndAttestationEnterRetroOrMerge(t *testing.T) {
	t.Parallel()

	mergeAfterReview := atReviewing(DecisionApproved, "h2")
	mergeAfterReview.Tasks[0].Line = slices.Delete(mergeAfterReview.Tasks[0].Line, 4, 5)

	retroAfterAttestation := mergedGateAt(mergedGateHolding, PullRequestOpen, mergedGatePull(PullRequestOpen))
	retroAfterAttestation.Tasks[1].Line = slices.Insert(retroAfterAttestation.Tasks[1].Line, 2,
		LineStep{Phase: Retro, Role: Implementer, Claim: "impl-m", Agent: "writer"})

	for _, tc := range []struct {
		name    string
		start   State
		event   Event
		want    Owe
		subject string
	}{
		{
			name: "review_enters_merge", start: mergeAfterReview, event: NewReport(200, reviewerReport()),
			want: Owe{Claim: cMerger, Role: Merger, Task: "a", Place: 5, Phase: Merging, Entry: 1}, subject: "LEG-7/a/5/merger/1",
		},
		{
			name: "attestation_enters_retro", start: retroAfterAttestation, event: NewSettle(200),
			want: Owe{Claim: "impl-m", Role: Implementer, Task: "m", Place: 3, Phase: Retro, Entry: 2}, subject: "L-1/m/3/implementer/2",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next, effects := Step(tc.start, tc.event)
			requireCoreHoldsStart(t, next, effects, tc.want, tc.subject)
		})
	}
}

func TestRetroWaitsForItsOwnReviewApproval(t *testing.T) {
	t.Parallel()
	approved := atReviewing(DecisionApproved, "h2")
	event := NewReport(200, reviewerReport())
	want := Owe{Claim: cImplementer, Role: Implementer, Task: "a", Place: 5, Phase: Retro, Entry: 2}
	const subject = "LEG-7/a/5/implementer/2"

	t.Run("approved", func(t *testing.T) {
		next, effects := Step(approved, event)
		requireCoreHoldsStart(t, next, effects, want, subject)
	})
	t.Run("without_own_approval", func(t *testing.T) {
		start := with(approved, func(s *State) { s.Rows[3].Decision = ReviewDecision{} })
		next, effects := Step(start, event)
		row := rowAt(next.Rows, "a", 4, Reviewer)
		round := slices.ContainsFunc(effects, func(e Effect) bool {
			return e.Kind == EffectRound && e.Owe.Task == "a" && e.Owe.Place == 4 && e.Owe.Role == Reviewer && e.Owe.Entry == 1
		})
		if next.Tasks[0].At != 4 || next.Tasks[0].State != TaskRunning || row.Completed != 200 || row.Record != "rec-review" || !round {
			t.Fatalf("want the report recorded and its own review round still waiting; got task %s at %d, report %q at %d, effects %s",
				next.Tasks[0].State, next.Tasks[0].At, row.Record, row.Completed, encoded(effects))
		}
		if starts := coreHoldsStarts(effects); len(starts) != 0 {
			t.Fatalf("want no start without this task's own approval; got %s", encoded(starts))
		}
	})
}

func TestAReviewOfAPinnedInputEndsAnOlderNonAttestingTasksReview(t *testing.T) {
	t.Parallel()
	review := LineStep{Phase: Reviewing, Role: Reviewer, Claim: cReviewer, Attests: true}
	for _, tc := range []struct {
		name, commit string
		want         TaskState
	}{
		{name: "the pinned commit", commit: "a1", want: TaskDone},
		{name: "a different commit", commit: "a2", want: TaskRunning},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := State{Issue: "LEG-7", Generation: 3, Tasks: []Task{
				{ID: "a", State: TaskDone, PassedHead: "a1"},
				{ID: "b", State: TaskRunning, Line: []LineStep{review}, At: 1, Needs: []string{"a"},
					JoinedInputs: []Input{{Key: "a", Head: "a1"}}},
			}, Runs: []Run{{Task: "b", Place: 1, Role: Reviewer, Claim: cReviewer, Entry: 1, Given: true}}}
			next, effects := Step(start, NewReport(200, Report{Key: "input-review", Claim: cReviewer, Role: Reviewer,
				Task: "b", Generation: 3, Serving: 3, Entry: 1, Commit: tc.commit, Summary: "Review input",
				Body: `{"head":"` + tc.commit + `"}`, Record: "rec-review", Version: 1}))
			if got := next.Tasks[1].State; got != tc.want {
				t.Fatalf("task b after reviewing %s is %s, want %s. Effects: %s", tc.commit, got, tc.want, encoded(effects))
			}
		})
	}
}

func TestFailedStepWithoutReturnRunsAgain(t *testing.T) {
	t.Parallel()
	start := with(atTesting(), func(s *State) {
		s.Tasks[0].Line = []LineStep{{Phase: Testing, Role: Tester, Claim: cTester}, {Phase: Reviewing, Role: Reviewer, Claim: cReviewer}}
		s.Tasks[0].At = 1
		s.Runs = []Run{run(1, Tester, cTester, 1)}
		s.Rows = nil
	})
	next, effects := Step(start, NewReport(200, failedTestReport()))
	requireCoreHoldsStart(t, next, effects, Owe{Claim: cTester, Role: Tester, Task: "a", Place: 1, Phase: Testing, Entry: 2}, "LEG-7/a/1/tester/2")
	requireOneFailedReturn(t, next, effects, 1, 1)
}

func TestFailedStepReturnsToItsImplementationStep(t *testing.T) {
	t.Parallel()
	next, effects := Step(atTesting(), NewReport(200, failedTestReport()))
	requireCoreHoldsStart(t, next, effects, Owe{Claim: cImplementer, Role: Implementer, Task: "a", Place: 2, Phase: Implementing, Entry: 2},
		"LEG-7/a/2/implementer/2")
	requireOneFailedReturn(t, next, effects, 3, 2)
}

func failedTestReport() Report {
	return testerReport(func(r *Report) {
		r.Key, r.Verdict, r.Summary, r.Body = "tester-fail", VerdictFail, "tests fail", failBody
	})
}

func requireOneFailedReturn(t *testing.T, next State, effects []Effect, place, returnedTo int64) {
	t.Helper()
	ended := 0
	for _, e := range effects {
		switch {
		case e.Kind == EffectEndStep:
			if s := e.Step; s.Task != "a" || s.Place != place || s.Role != Tester || s.Entry != 1 || s.Result != ResultFailed || s.ReturnedTo != returnedTo {
				t.Fatalf("the fail ended %+v; want the tester's run of entry 1 at place %d ended failed, returning to place %d", s, place, returnedTo)
			}
			ended++
		case e.Kind == EffectNotice && e.Notice.Kind != NoticePhaseFinished:
			t.Fatalf("the fail told %+v; want the phase-finished notice alone, and no stop", e.Notice)
		}
	}
	if ended != 1 {
		t.Fatalf("the fail ended %d runs; want the tester's one: %s", ended, encoded(effects))
	}
	if task := next.Tasks[0]; task.State != TaskRunning || task.Pass != 1 {
		t.Fatalf("the task after the fail = %s with %d returns; want it running with one return", task.State, task.Pass)
	}
}

func coreHoldsStarts(effects []Effect) []Effect {
	var starts []Effect
	for _, e := range effects {
		switch e.Kind {
		case EffectOweTask, EffectOweEntry, EffectAwaitAgent:
			starts = append(starts, e)
		}
	}
	return starts
}

func requireCoreHoldsStart(t *testing.T, next State, effects []Effect, want Owe, subject string) {
	t.Helper()
	starts := coreHoldsStarts(effects)
	if len(starts) != 1 {
		t.Fatalf("want one owe_task for %s, got %d start effects: %s", subject, len(starts), encoded(effects))
	}
	start := starts[0]
	got := start.Owe
	if start.Kind != EffectOweTask || got.Task != want.Task || got.Place != want.Place || got.Role != want.Role ||
		got.Claim != want.Claim || got.Phase != want.Phase || got.Entry != want.Entry {
		t.Fatalf("want owe_task for %s (claim %q, phase %s); got %s", subject, want.Claim, want.Phase, encoded(starts))
	}
	open := 0
	for _, e := range effects {
		if e.Kind != EffectOpen || e.Open.Kind != ObligationStep {
			continue
		}
		if e.Open.Subject != subject || e.Open.Episode != int64(start.ID) {
			t.Fatalf("want step obligation for %s linked to owe_task %d; got %s", subject, start.ID, encoded(e))
		}
		open++
	}
	if open != 1 {
		t.Fatalf("want one open step obligation for %s linked to owe_task %d; got %d: %s", subject, start.ID, open, encoded(effects))
	}
	if task, ok := taskOf(next.Tasks, want.Task); !ok || task.State != TaskRunning || task.At != want.Place || task.Wait != "" {
		t.Fatalf("want %s running at place %d with no wait; got state %s, place %d, wait %q (task found: %t)",
			want.Task, want.Place, task.State, task.At, task.Wait, ok)
	}
}
