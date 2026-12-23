package workflow

import (
	"reflect"
	"testing"
)

// A request for changes at an attester's first join (LEGION 2026-12-19 11:30:16Z). x implements
// nothing and waits for its first join, with no run of its reviewer yet, when a maintainer requests changes
// on its pull request at a's head: a goes back to its implementation and x's attestation wait replaces its
// join wait, with no joined head (the engine's rejectedAttestation and returnAttested, written here as the
// record they leave). Once a passes again, no report of x's own can ever make its work stand, since its
// reviewer's start was the one held behind the join, so the settle joins x again. The copy's
// FirstJoinRules.lean holds the same states (fjState), and Faults/FirstJoinStalls.lean the settle without
// the rule, which leaves x waiting for its attestation for good.
//
// firstJoinSentBack is that state with a in aState and x's joined head joined: a implements and passed at
// a1; x needs a, reviews (attesting) then accepts, and waits for its attestation at its review, join
// attempt 1; x's reviewer's row holds the maintainer's request for changes at a1 and no completion; x's
// fail evidence of a is at entry 0.
func firstJoinSentBack(aState TaskState, joined string) State {
	impl := LineStep{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true, Type: TypeImplementation}
	review := LineStep{Phase: Reviewing, Role: Reviewer, Claim: "v", Attests: true, Type: TypeReview}
	accept := LineStep{Phase: Accepting, Role: Architect, Claim: "L-1/architect", Type: "acceptance", Owner: true}
	return State{
		Issue: "L-7", Tree: "L-1", Generation: 2, Owner: "L-1/architect", Attests: true,
		PullRequest: PullRequest{State: PullRequestOpen, Head: "a1", Repo: "o/r", Number: 9, Task: "x"},
		Tasks: []Task{
			{ID: "a", Line: []LineStep{impl}, At: 1, State: aState, Pass: 1, PassedHead: "a1", JoinedHead: "a1",
				JoinedInputs: []Input{{Key: "head:a", Head: "a1"}}, PullState: PullRequestOpen, PullHead: "a1"},
			{ID: "x", Line: []LineStep{review, accept}, At: 1, State: TaskRunning, Wait: WaitAttestation,
				Needs: []string{"a"}, AttestationTargets: []string{"a"}, JoinedHead: joined, JoinAttempt: 1, PullState: PullRequestOpen, PullHead: "a1"},
		},
		Rows: []Row{{Task: "x", Place: 1, Role: Reviewer,
			Decision: ReviewDecision{State: DecisionChangesRequested, Head: "a1", Body: "a is wrong", Person: true}}},
		Evidence: []Attestation{{Task: "a", Attester: "x", Position: 1, Attempt: 1, SourceHead: "a1", ReadHead: "a1",
			Verdict: VerdictFail}},
		Runs: []Run{{Task: "a", Place: 1, Role: Implementer, Claim: "i", Entry: 1, Given: true},
			{Task: "a", Place: 1, Role: Implementer, Claim: "i", Entry: 2, Given: true}},
	}
}

// joinsOf is each join effects asks for task.
func joinsOf(effects []Effect, task string) []Join {
	var joins []Join
	for _, e := range effects {
		if e.Kind == EffectJoin && e.Join.Task == task {
			joins = append(joins, e.Join)
		}
	}
	return joins
}

// TestTheSettleJoinsAgainAnAttesterSentBackAtItsFirstJoin: the settle joins x again once a passed again, at
// its reviewer and the next attempt, with a pass counted, and the maintainer's request for changes from
// before the join no longer on x's reviewer's row, so it cannot reject the report of the new join. The join
// is carried: x's step never started, so the start its first join kept on its row stands for the new join.
// The controls are the rule's bounds: with a joined head x waited after a join of its own; with a run of x
// at its review its step ran, so this is no first join; and with a back at its implementation x's join is
// not ready. In each the settle leaves x waiting for its attestation. While another task verifies, nothing
// re-attests (#11141): the settle holds x for that verifying and asks no join, and once that task is done
// the next settle joins x again, carried, naming no From or Reason.
func TestTheSettleJoinsAgainAnAttesterSentBackAtItsFirstJoin(t *testing.T) {
	t.Parallel()
	t.Run("x is joined again once a passes again", func(t *testing.T) {
		t.Parallel()
		out, effects := Step(firstJoinSentBack(TaskPassed, ""), NewSettle(300))
		x := out.Tasks[1]
		if x.State != TaskRunning || x.At != 1 || x.Wait != WaitJoin || x.JoinAttempt != 2 || x.Pass != 1 {
			t.Errorf("the settle left x %s at %d waiting %q, attempt %d, Pass %d; want it running at 1, waiting for its "+
				"join at attempt 2, Pass 1", x.State, x.At, x.Wait, x.JoinAttempt, x.Pass)
		}
		want := []Join{{Task: "x", Attempt: 2, Role: Reviewer, Place: 1, Phase: Reviewing, Carried: true}}
		if joins := joinsOf(effects, "x"); !reflect.DeepEqual(joins, want) {
			t.Errorf("the settle asked x's joins %+v (%v); want %+v", joins, kindsOf(effects), want)
		}
		if row, _ := rowOf(out.Rows, "x", 1, Reviewer); !reflect.DeepEqual(row.Decision, ReviewDecision{}) {
			t.Errorf("x's reviewer's row after the rejoin holds the decision %+v; want none", row.Decision)
		}
	})
	t.Run("a joined head keeps x waiting for its attestation", func(t *testing.T) {
		t.Parallel()
		out, effects := Step(firstJoinSentBack(TaskPassed, "x0"), NewSettle(300))
		if x := out.Tasks[1]; x.Wait != WaitAttestation || x.JoinAttempt != 1 || x.Pass != 0 || len(joinsOf(effects, "x")) != 0 {
			t.Errorf("the settle left x waiting %q, attempt %d, Pass %d (%v); want it still waiting for its attestation "+
				"at attempt 1, Pass 0, no join", x.Wait, x.JoinAttempt, x.Pass, kindsOf(effects))
		}
	})
	t.Run("a run of x at its review keeps x waiting for its attestation", func(t *testing.T) {
		t.Parallel()
		s := firstJoinSentBack(TaskPassed, "")
		s.Runs = append(s.Runs, Run{Task: "x", Place: 1, Role: Reviewer, Claim: "v", Entry: 1, Given: true})
		out, effects := Step(s, NewSettle(300))
		if x := out.Tasks[1]; x.Wait != WaitAttestation || x.JoinAttempt != 1 || x.Pass != 0 || len(joinsOf(effects, "x")) != 0 {
			t.Errorf("the settle left x waiting %q, attempt %d, Pass %d (%v); want it still waiting for its attestation "+
				"at attempt 1, Pass 0, no join", x.Wait, x.JoinAttempt, x.Pass, kindsOf(effects))
		}
	})
	t.Run("x waits while a is back at its implementation", func(t *testing.T) {
		t.Parallel()
		out, effects := Step(firstJoinSentBack(TaskRunning, ""), NewSettle(300))
		if x := out.Tasks[1]; x.Wait != WaitAttestation || x.JoinAttempt != 1 || x.Pass != 0 || len(joinsOf(effects, "x")) != 0 {
			t.Errorf("the settle left x waiting %q, attempt %d, Pass %d (%v); want it still waiting for its attestation "+
				"at attempt 1, Pass 0, no join", x.Wait, x.JoinAttempt, x.Pass, kindsOf(effects))
		}
	})
	t.Run("x is held while another task verifies, and joined again, carried, once it is done", func(t *testing.T) {
		t.Parallel()
		impl := LineStep{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true, Type: TypeImplementation}
		s := firstJoinSentBack(TaskPassed, "")
		s.Tasks = append(s.Tasks, Task{ID: "v", Line: []LineStep{impl}, At: 1, State: TaskVerifying})
		held, effects := Step(s, NewSettle(300))
		if x := held.Tasks[1]; x.State != TaskRunning || x.Wait != WaitVerifying || x.JoinAttempt != 1 || x.Pass != 0 {
			t.Errorf("while v verifies the settle left x %s waiting %q, attempt %d, Pass %d; want it running, waiting "+
				"for the verifying at attempt 1, Pass 0", x.State, x.Wait, x.JoinAttempt, x.Pass)
		}
		for _, e := range effects {
			if e.Kind == EffectJoin {
				t.Errorf("while v verifies the settle asked a join of %s (%v); want none", e.Join.Task, kindsOf(effects))
			}
		}
		held.Tasks[2].State = TaskDone
		out, effects := Step(held, NewSettle(400))
		x := out.Tasks[1]
		if x.State != TaskRunning || x.At != 1 || x.Wait != WaitJoin || x.JoinAttempt != 2 || x.Pass != 1 {
			t.Errorf("once v is done the settle left x %s at %d waiting %q, attempt %d, Pass %d; want it running at 1, "+
				"waiting for its join at attempt 2, Pass 1", x.State, x.At, x.Wait, x.JoinAttempt, x.Pass)
		}
		want := []Join{{Task: "x", Attempt: 2, Role: Reviewer, Place: 1, Phase: Reviewing, Carried: true}}
		if joins := joinsOf(effects, "x"); !reflect.DeepEqual(joins, want) {
			t.Errorf("once v is done the settle asked x's joins %+v (%v); want %+v", joins, kindsOf(effects), want)
		}
	})
}
