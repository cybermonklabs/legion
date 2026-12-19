package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// INFRA-6532, the two engine-path contracts the Lean copy's JoinedHeadKept reads (Fact.lean's
// EngineWrite.engineMove and AttestsAnInput, ProgressProof 2026-12-19). A request for changes at an
// attester's first join leaves the attester X, which implements nothing, waiting for its
// attestation with no joined head (ProgressJoinedHead.lean's fj_moves; ClassifyJoinWait's case
// (iii)). The copy assumes that no transition moves such a task but the review handler's, and that
// the handler's task attests an input at its place. These tests hold Go to both on that state.

// unjoinedAttester is an attesting plan of two tasks: A implements; X implements nothing, needs A,
// and its line is a review step, which attests, then the owner's acceptance. A passes, X waits for
// its first join with no joined head, and a maintainer's request for changes of X's pull request at
// A's head sends A back and leaves X waiting for its attestation, still with no joined head.
type unjoinedAttester struct {
	f   *attestationFixture
	key string
	x   record.PlanTask
}

func newUnjoinedAttester(t *testing.T) unjoinedAttester {
	t.Helper()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "x", steps: []string{"reviewer", "acceptance:owner"}, agents: []claim.Agent{"rev-x", "owner"}, needs: []string{"a"}, state: record.TaskWaiting})
	key := f.issue.Key
	// No path writes a joined head before a first join; newAttestationFixture writes one for every task.
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		return record.NewStore().SetJoinedHeads(t.Context(), tx, key, 1, "x", "", nil)
	})
	mustTake(t, "A's implementation", f.complete("a", claim.RoleImplementer, "impl-a", "", "a-report"))
	a1 := tasksOf(t, f.pool, f.engine, key)["a"].PassedHead
	pullX := f.pulls["x"]
	pullX.HeadSHA = a1
	seedPR(t, f.pool, pullX)
	before := tasksOf(t, f.pool, f.engine, key)["x"]
	if a1 == "" || before.State != record.TaskRunning || before.Place != stepPlace(1) || before.StepWait != record.StepWaitJoin ||
		before.JoinedHead != "" {
		t.Fatalf("setup: X before the review = state %s, place %+v, wait %q, joined head %q; want it running at %+v, waiting for its first join with no joined head",
			before.State, before.Place, before.StepWait, before.JoinedHead, stepPlace(1))
	}
	review := intake.PullRequestReview{Repo: pullX.Repo, Number: pullX.Number, ID: 1, SubmittedAt: stepClock.Add(time.Hour),
		State: "changes_requested", CommitID: a1, HeadSHA: a1, Author: "maintainer", AuthorCanWrite: true, Body: "A fails."}
	bootBefore(t, f.pool, f.engine)
	if _, err := intake.ApplyFact(context.Background(), countedFixturePool(f.pool), "api", "review-x", review, f.engine, admissionStub{}); err != nil {
		t.Fatalf("the request for changes: %v", err)
	}
	x := tasksOf(t, f.pool, f.engine, key)["x"]
	if x.State != record.TaskRunning || x.Place != stepPlace(1) || x.StepWait != record.StepWaitAttestation || x.JoinedHead != "" {
		t.Fatalf("setup: X after the request for changes = state %s, place %+v, wait %q, joined head %q; want it running at %+v, waiting for its attestation with no joined head",
			x.State, x.Place, x.StepWait, x.JoinedHead, stepPlace(1))
	}
	return unjoinedAttester{f: f, key: key, x: x}
}

// unmoved fails the test unless X stands as the request for changes left it.
func (u unjoinedAttester) unmoved(t *testing.T, after string) {
	t.Helper()
	x := tasksOf(t, u.f.pool, u.f.engine, u.key)["x"]
	if x.State != u.x.State || x.Place != u.x.Place || x.StepWait != u.x.StepWait || x.JoinedHead != u.x.JoinedHead {
		t.Errorf("X after %s = state %s, place %+v, wait %q, joined head %q; want it as the request for changes left it: state %s, place %+v, wait %q, joined head %q",
			after, x.State, x.Place, x.StepWait, x.JoinedHead, u.x.State, u.x.Place, u.x.StepWait, u.x.JoinedHead)
	}
}

// Fact.lean's EngineWrite.engineMove contract: no transition moves a task that implements nothing and
// waits for its attestation with no joined head, but the review handler's (EngineWrite.reviewHandler).
// Of the transition's other triggers, the owner's sign-off takes only a task at accepting and the
// backward move serves only an earlier place: X stands at its first step, a review, so both are
// refused and X stays. The merge's take moves only a task at its merge, which X is not.
func TestNoTransitionMovesAnUnjoinedTaskWaitingForAttestation(t *testing.T) {
	t.Parallel()
	t.Run("the owner's sign-off", func(t *testing.T) {
		t.Parallel()
		u := newUnjoinedAttester(t)
		var entry record.StepEntry
		seedRecord(t, u.f.pool, func(tx pgx.Tx) (err error) {
			entry, err = u.f.engine.store.OpenStep(t.Context(), tx, u.key, u.f.issue.Generation, "")
			return err
		})
		apply := applyFactsRaw(t, u.f.pool, u.f.engine)
		result := apply("sign-off-x", intake.SignOff{Issue: u.key, By: claim.Token(treeRoleToken(t, u.key, claim.RoleArchitect)),
			Generation: u.f.issue.Generation, Entry: entry, Task: "x"})
		t.Logf("the sign-off of X at the run that stands (%+v): refusal %+v", entry, result.Refusal)
		if result.Refusal == nil {
			t.Errorf("the sign-off of X, at its review = %+v; want it refused: X stands at no acceptance", result)
		}
		u.unmoved(t, "the sign-off")
	})
	t.Run("the reviewer's move back", func(t *testing.T) {
		t.Parallel()
		u := newUnjoinedAttester(t)
		apply := applyFactsRaw(t, u.f.pool, u.f.engine)
		result := apply("back-x", intake.BackwardMove{Issue: u.key, Requester: claim.RoleReviewer, To: phase.Implementing,
			Reason: "the change misses a case", Task: "x"})
		t.Logf("the move back of X: refusal %+v", result.Refusal)
		if refusalCode(result) != "BACKWARD_REFUSED" {
			t.Errorf("the move back of X from its first step = %+v; want BACKWARD_REFUSED: X has no earlier place", result.Refusal)
		}
		u.unmoved(t, "the move back")
	})
}

// Fact.lean's AttestsAnInput contract: the task the review handler reviews, where it implements nothing
// on a plan that attests, attests an input at its place. X's review step attests (record.AttestingStep)
// and X reads A, which implements, so X's attested inputs at its place hold A.
func TestReviewedTaskWithNoImplementerAttestsAnInput(t *testing.T) {
	t.Parallel()
	u := newUnjoinedAttester(t)
	var stored *record.StoredPlan
	seedRecord(t, u.f.pool, func(tx pgx.Tx) (err error) {
		stored, err = record.NewStore().Plan(t.Context(), tx, u.key, u.f.issue.Generation)
		return err
	})
	if stored.Implements("x") {
		t.Fatal("setup: X implements, want a task with no implementer")
	}
	step, ok := record.StepAt(stored.Steps["x"], u.x.Place)
	if !ok || !record.AttestingStep(step) {
		t.Fatalf("X's step at %+v = %+v (found %t); want a review step that attests", u.x.Place, step, ok)
	}
	inputs := stored.AttestedInputs("x", u.x.Place.Position)
	t.Logf("X's attested inputs at %+v: %v", u.x.Place, inputs)
	if len(inputs) == 0 {
		t.Errorf("X's attested inputs at its review are empty; want A, the implementing task it reads")
	}
	// Control: the same reading answers empty where X stands at no attesting step: its acceptance, which
	// record.AttestingStep excludes.
	accept, ok := record.StepAt(stored.Steps["x"], stepPlace(2))
	if empty := stored.AttestedInputs("x", 2); !ok || record.AttestingStep(accept) || len(empty) != 0 {
		t.Errorf("control: X's acceptance %+v (found %t) attests %t with inputs %v; want a step that attests nothing",
			accept, ok, record.AttestingStep(accept), empty)
	}
}

// Fact.lean's EngineWrite.runStarted contract on joined inputs: when the run's start is written, no task
// holds joined inputs where it holds no joined head. Only the join writes them, with the joined head
// (SetJoinedHeads, task_copy.go:116), and no join is answered before the move that starts the run, so
// each case reads the tasks as the member's first step leaves them, its run's start written and each
// join it asked answered (firstStep). A member's one task joins nothing. In the second case the
// member's run attests, a is done at head-a, and x needs a: the first step starts x, whose join lands
// with a's head as its input, so the join's write is what the reading sees.
func TestARunStartsWithNoJoinedInputs(t *testing.T) {
	t.Parallel()
	const child = "LEGION-209"
	unjoined := func(task record.PlanTask) bool { return task.JoinedHead == "" && len(task.JoinedInputs) != 0 }
	// started stands the member at its first step and fails the test where a task holds joined inputs
	// with no joined head, answering the run's generation and its tasks.
	started := func(t *testing.T, r *retroRig) (uint64, map[string]record.PlanTask) {
		t.Helper()
		firstStep(t, r.pool, r.engine, child)
		generation := issueRecord(t, r.pool, child).Generation
		if _, found := runRetroOf(t, r.pool, child, generation); !found {
			t.Fatalf("setup: %s run %d has no run_retros row after its first step; want the run's start written", child, generation)
		}
		tasks := tasksOf(t, r.pool, r.engine, child)
		if len(tasks) == 0 {
			t.Fatalf("UNKNOWN: read no task of %s run %d", child, generation)
		}
		for id, task := range tasks {
			if unjoined(task) {
				t.Errorf("at the run's start task %s holds joined inputs %v with no joined head; want no input where no head is joined",
					id, task.JoinedInputs)
			}
		}
		return generation, tasks
	}
	t.Run("a member's one task", func(t *testing.T) {
		t.Parallel()
		r := newRetroRig(t)
		r.root(t, phase.Implementing)
		r.member(t, child, "LEGION-208", phase.Admitted, 43)
		generation, tasks := started(t, r)
		var someTask string
		for id := range tasks {
			someTask = id
		}
		// Control: the reading sees joined inputs held with no joined head where a write leaves them.
		seedRecord(t, r.pool, func(tx pgx.Tx) error {
			return record.NewStore().SetJoinedHeads(t.Context(), tx, child, generation, someTask, "", map[string]string{"x": "h"})
		})
		if task := tasksOf(t, r.pool, r.engine, child)[someTask]; !unjoined(task) {
			t.Errorf("control: task %s after a write of inputs with no head = joined head %q, inputs %v; want inputs with no head",
				someTask, task.JoinedHead, task.JoinedInputs)
		}
	})
	t.Run("a task whose join lands", func(t *testing.T) {
		t.Parallel()
		r := newRetroRig(t)
		r.root(t, phase.Implementing)
		r.member(t, child, "LEGION-208", phase.Admitted, 43)
		execSQL(t, r.pool, "alter table run_retros alter column task_attestations set default true")
		generation := issueRecord(t, r.pool, child).Generation
		seedRecord(t, r.pool, func(tx pgx.Tx) error {
			return record.NewStore().DeletePlan(t.Context(), tx, child, generation)
		})
		seedTasks(t, r.pool, child, generation,
			planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
			planTask{id: "x", steps: []string{"implementer"}, agents: []claim.Agent{"impl-x"}, needs: []string{"a"}, state: record.TaskWaiting})
		_, tasks := started(t, r)
		// Control: the join landed, writing x's head and its input, so the reading above read a join's write.
		if x := tasks["x"]; x.JoinedHead == "" || x.JoinedInputs["a"] != "head-a" {
			t.Errorf("control: x after its join = joined head %q, inputs %v; want a joined head and a at head-a", x.JoinedHead, x.JoinedInputs)
		}
	})
}
