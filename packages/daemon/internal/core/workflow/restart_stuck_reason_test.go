package workflow

import (
	"slices"
	"testing"
)

// srOwed is the owe_entry among effects, false where none.
func srOwed(effects []Effect) (Owe, bool) {
	i := slices.IndexFunc(effects, func(f Effect) bool { return f.Kind == EffectOweEntry })
	if i < 0 {
		return Owe{}, false
	}
	return effects[i].Owe, true
}

// Each restart of the reviewer of a stuck round owes its entry again told why the round stands
// stuck (restartWhy, StuckReason), as the engine's retry of a held stuck round tells it: the re-owe
// after its worker was lost, which since S6 holds nothing, and the retry of its step, whose own
// reason comes first. Task a's round reads only its linked o/r#9, which no review decided, once the
// reviewer reported, so it stands stuck. Before the fix both owes carried only the retry's reason
// ("" for a lost worker), so the reviewer came back told nothing of what its round lacks (#11857's
// run at 3a928e75, TestARetryOfALinkedOnlyStuckRoundTellsTheReviewerWhy). The control is the same
// state with the link gone, whose round the reviewer's approval of h2 decides: no stuck words.
func TestARestartedReviewerOfAStuckRoundIsToldWhy(t *testing.T) {
	t.Parallel()
	start := with(reviewing(approved("h2"), pull(nil)), func(s *State) {
		s.Linked = []PullRequest{{State: PullRequestOpen, Head: "l1", Repo: "o/r", Number: 9}}
	})
	stuck, _ := Step(start, NewReport(200, reviewerReport()))
	decided := with(stuck, func(s *State) { s.Linked = nil })
	why := StuckReason(stuck, "a", 300)
	if why == "" || StuckReason(decided, "a", 300) != "" {
		t.Fatalf("premise: the round with the undecided link reads stuck %q, and without it %q; want a reason, then none",
			why, StuckReason(decided, "a", 300))
	}
	for _, c := range []struct {
		name  string
		s     State
		event Event
		want  string
	}{
		{"the reviewer's worker lost", stuck, NewWorkerLost(300, WorkerLost{Claim: cReviewer, Role: Reviewer}), why},
		{"a retry of the reviewer's step", stuck, NewRetry(300, Retry{Role: Reviewer, Reason: "retry held phase"}), "retry held phase: " + why},
		{"control: the reviewer's worker lost, its round decided", decided, NewWorkerLost(300, WorkerLost{Claim: cReviewer, Role: Reviewer}), ""},
		{"control: a retry of the reviewer's step, its round decided", decided, NewRetry(300, Retry{Role: Reviewer, Reason: "retry held phase"}),
			"retry held phase"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			_, effects := Step(c.s, c.event)
			owe, owed := srOwed(effects)
			if !owed || owe.Role != Reviewer || owe.Reason != c.want {
				t.Fatalf("owed %v the reviewer's entry %+v, effects %v; want it owed told %q", owed, owe, effectKinds(effects), c.want)
			}
		})
	}
}

// A restart reads the round of the task its judge restarts, which the loader reads the pull request
// and links of into the state (RestartTask, workflowcore's Load): the task of the lost claim's run,
// the task a retry is of. The controls read no task: a lost claim with no run, and an event that
// restarts nothing.
func TestARestartNamesTheTaskItRestarts(t *testing.T) {
	t.Parallel()
	s := reviewing(approved("h2"), pull(nil))
	for _, c := range []struct {
		name  string
		event Event
		task  string
		ok    bool
	}{
		{"the reviewer's worker lost", NewWorkerLost(300, WorkerLost{Claim: cReviewer, Role: Reviewer}), "a", true},
		{"a retry of the reviewer's step", NewRetry(300, Retry{Role: Reviewer, Reason: "retry held phase"}), "a", true},
		{"control: a lost claim with no run", NewWorkerLost(300, WorkerLost{Claim: "LEG-7/nobody", Role: Reviewer}), "", false},
		{"control: a report", NewReport(300, reviewerReport()), "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if task, ok := RestartTask(s, c.event); task != c.task || ok != c.ok {
				t.Fatalf("RestartTask = %q, %v; want %q, %v", task, ok, c.task, c.ok)
			}
		})
	}
}
