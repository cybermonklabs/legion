package workflow

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// INFRA-6532, the two engine-path contracts the Lean copy's progress proof reads (Fact.lean's
// EngineWrite.engineMove, and that a reviewed task attests an input). A request for changes at an
// attester's first join leaves the attester X, which implements nothing, waiting for its
// attestation with no joined head (the progress proof's first-join case). The copy assumes that no
// transition moves such a task but the review handler's, and that
// the handler's task attests an input at its place. These tests hold Go to both on that state.

// unjoinedAttester is an attesting plan of two tasks: A implements; X implements nothing, needs A,
// and its line is a review step, which attests, then the owner's acceptance. A passes, X waits for
// its first join with no joined head, and a maintainer's request for changes of X's pull request at
// A's head sends A back and leaves X waiting for its attestation, still with no joined head. first is
// the answer of the join X waited on before the request for changes, its input A at A's head a1.
type unjoinedAttester struct {
	f     *attestationFixture
	key   string
	x     record.PlanTask
	first intake.TaskJoined
}

// unjoinedBeforeReview is the unjoined attester's fixture up to the request for changes, X waiting
// for its first join, and the request for changes it would apply.
func unjoinedBeforeReview(t *testing.T) (unjoinedAttester, intake.PullRequestReview) {
	t.Helper()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "x", steps: []string{"reviewer", "acceptance:owner"}, agents: []claim.Agent{"rev-x", "owner"}, needs: []string{"a"}, state: record.TaskWaiting})
	key := f.issue.Key
	f.clearJoinedHead("x")
	mustTake(t, "A's implementation", f.complete("a", claim.RoleImplementer, "impl-a", "", "a-report"))
	a1 := tasksOf(t, f.pool, f.engine, key)["a"].PassedHead
	pullX, ok := f.pulls["x"]
	if !ok {
		t.Fatalf("setup: the fixture holds no pull request of X; it holds %v", f.pulls)
	}
	pullX.HeadSHA = a1
	seedPR(t, f.pool, pullX)
	f.pulls["x"] = pullX
	before := tasksOf(t, f.pool, f.engine, key)["x"]
	if a1 == "" || before.State != record.TaskRunning || before.Place != stepPlace(1) || before.StepWait != record.StepWaitJoin ||
		before.JoinedHead != "" {
		t.Fatalf("setup: X before the review = state %s, place %+v, wait %q, joined head %q; want it running at %+v, waiting for its first join with no joined head",
			before.State, before.Place, before.StepWait, before.JoinedHead, stepPlace(1))
	}
	first := intake.TaskJoined{Issue: key, Generation: f.issue.Generation, Task: "x", Branch: before.BranchOf(key), Needs: before.Needs,
		Attempt: before.JoinAttempt, Head: "head-x", Inputs: map[string]string{"a": a1}, SourceHeads: map[string]string{"a": a1}}
	review := intake.PullRequestReview{Repo: pullX.Repo, Number: pullX.Number, ID: 1, SubmittedAt: stepClock.Add(time.Hour),
		State: "changes_requested", CommitID: a1, HeadSHA: a1, Author: "maintainer", AuthorCanWrite: true, Body: "A fails."}
	return unjoinedAttester{f: f, key: key, x: before, first: first}, review
}

func newUnjoinedAttester(t *testing.T) unjoinedAttester {
	t.Helper()
	u, review := unjoinedBeforeReview(t)
	mustTake(t, "the request for changes", applyFactsRaw(t, u.f.pool, u.f.engine)("review-x", review))
	x := tasksOf(t, u.f.pool, u.f.engine, u.key)["x"]
	if x.State != record.TaskRunning || x.Place != stepPlace(1) || x.StepWait != record.StepWaitAttestation || x.JoinedHead != "" {
		t.Fatalf("setup: X after the request for changes = state %s, place %+v, wait %q, joined head %q; want it running at %+v, waiting for its attestation with no joined head",
			x.State, x.Place, x.StepWait, x.JoinedHead, stepPlace(1))
	}
	u.x = x
	return u
}

// unmoved fails the test unless X stands as the request for changes left it.
func (u unjoinedAttester) unmoved(t *testing.T, after string) {
	t.Helper()
	x := tasksOf(t, u.f.pool, u.f.engine, u.key)["x"]
	if x.State != u.x.State || x.Place != u.x.Place || x.StepWait != u.x.StepWait || x.JoinedHead != u.x.JoinedHead ||
		!maps.Equal(x.JoinedInputs, u.x.JoinedInputs) {
		t.Errorf("X after %s = state %s, place %+v, wait %q, joined head %q, inputs %v; want it as the request for changes left it: state %s, place %+v, wait %q, joined head %q, inputs %v",
			after, x.State, x.Place, x.StepWait, x.JoinedHead, x.JoinedInputs, u.x.State, u.x.Place, u.x.StepWait, u.x.JoinedHead, u.x.JoinedInputs)
	}
}

// Fact.lean's EngineWrite.engineMove contract: no transition moves a task that implements nothing and
// waits for its attestation with no joined head, but the review handler's. Of the transition's other
// triggers, the owner's sign-off takes only a task at accepting and the backward move serves only an
// earlier place: X stands at its first step, a review, so both are refused and X stays. The merged
// handler takes a merge only for a task that awaits it (pullrequest.go:1135, and closeMerged's, :1511)
// and of any other task only tells the architect (pullrequest.go:1139-1146); the table holds no move
// on a merge from a review step either (transition, engine_transition.go:81-88). So the merge of X's
// pull request leaves X, and the test requires the architect told of it, which shows the merge took
// that branch. The answer of the join X waited on before the request for changes ends only a step
// that waits for that join (taskJoined, task_copy.go:86-92), so it changes nothing of X, which waits
// for its attestation. Its control: the same answer before the request for changes ends X's join. The
// transition's other callers cannot reach X: the gate's opening moves an issue with no plan rows
// (noPlanScope, engine_phase_start.go:436), and a join step's end moves a task of a join group
// (join.go:396, :432), which X's plan holds none of.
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
		if refusalCode(result) != "TASK_NOT_AT_PHASE" {
			t.Errorf("the sign-off of X, at its review = %+v (refusal %+v); want it refused TASK_NOT_AT_PHASE: X stands at no acceptance",
				result, result.Refusal)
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
		if refusalCode(result) != "BACKWARD_REFUSED" || !strings.Contains(result.Refusal.Message, "no backward row of") {
			t.Errorf("the move back of X from its first step = %+v; want BACKWARD_REFUSED for want of a backward row: X has no earlier place", result.Refusal)
		}
		u.unmoved(t, "the move back")
	})
	t.Run("the merge of its pull request", func(t *testing.T) {
		t.Parallel()
		u := newUnjoinedAttester(t)
		pullX := u.f.pulls["x"]
		result := applyFactsRaw(t, u.f.pool, u.f.engine)("merged-x", intake.PullRequestMerged{Repo: pullX.Repo, Number: pullX.Number,
			MergeSHA: "merge-x", HeadSHA: pullX.HeadSHA, MergedAt: stepClock.Add(2 * time.Hour)})
		t.Logf("the merge of X's pull request #%d: %+v", pullX.Number, result)
		if merged := pullRequestsOf(t, u.f.pool, u.key)[pullX.Number]; merged.State != record.PullRequestMerged {
			t.Fatalf("UNKNOWN: X's pull request #%d after the merge = %+v; want it recorded merged, the merge the take reads", pullX.Number, merged)
		}
		u.unmoved(t, "the merge of its pull request")
		if told := noticesOfKind(t, u.f.pool, u.key, "pr-merged"); !slices.ContainsFunc(told, func(n record.Notice) bool {
			return strings.Contains(n.Reason, `its task "x"`)
		}) {
			t.Errorf("UNKNOWN: the merge of X's pull request told the architect %+v; want the notice that it merged while X was not merging, the merged handler's branch for a task that awaits no merge", told)
		}
	})
	t.Run("the answer of the join it waited on", func(t *testing.T) {
		t.Parallel()
		u := newUnjoinedAttester(t)
		// The answer reaches the wait's clause of taskJoined only where the request for changes left
		// X's join attempt as it was.
		if u.first.Attempt == 0 || u.x.JoinAttempt != u.first.Attempt {
			t.Fatalf("UNKNOWN: X waited on join attempt %d and holds attempt %d after the request for changes; want the same attempt, its first join's",
				u.first.Attempt, u.x.JoinAttempt)
		}
		result := applyFactsRaw(t, u.f.pool, u.f.engine)("joined-x", u.first)
		t.Logf("the answer of X's join of attempt %d: %+v", u.first.Attempt, result)
		u.unmoved(t, "the answer of its first join")
	})
	t.Run("control: the answer before the request for changes ends its join", func(t *testing.T) {
		t.Parallel()
		u, _ := unjoinedBeforeReview(t)
		mustTake(t, "the answer of X's first join", applyFactsRaw(t, u.f.pool, u.f.engine)("joined-x", u.first))
		x := tasksOf(t, u.f.pool, u.f.engine, u.key)["x"]
		if x.StepWait == record.StepWaitJoin || x.JoinedHead != u.first.Head || !maps.Equal(x.JoinedInputs, u.first.Inputs) {
			t.Errorf("control: X after the answer of its first join = wait %q, joined head %q, inputs %v; want its join ended at %s with inputs %v",
				x.StepWait, x.JoinedHead, x.JoinedInputs, u.first.Head, u.first.Inputs)
		}
	})
}

// INFRA-6532, the progress proof's premise that the task the review handler reviews, where it
// implements nothing on a plan that attests, attests an input at its place. This plan's shape: X's
// review step attests (record.AttestingStep) and X needs A, which implements, so X's attested inputs at
// its place hold A. A need through a task that implements nothing is followed to its implementers, as
// record's TestAttestationInputsFollowNonImplementingChainsAndExcludeAcceptance holds. (A task with no
// implementer and no needs is a plan registration refuses, plan/validate_steps.go's noImplementer.)
func TestReviewedTaskWithNoImplementerAttestsAnInput(t *testing.T) {
	t.Parallel()
	u := newUnjoinedAttester(t)
	var stored *record.StoredPlan
	seedRecord(t, u.f.pool, func(tx pgx.Tx) (err error) {
		stored, err = record.NewStore().Plan(t.Context(), tx, u.key, u.f.issue.Generation)
		return err
	})
	if stored == nil {
		t.Fatalf("setup: %s has no plan at generation %d", u.key, u.f.issue.Generation)
	}
	if stored.Implements("x") {
		t.Fatal("setup: X implements, want a task with no implementer")
	}
	step, ok := record.StepAt(stored.Steps["x"], u.x.Place)
	if !ok || !record.AttestingStep(step) {
		t.Fatalf("X's step at %+v = %+v (found %t); want a review step that attests", u.x.Place, step, ok)
	}
	inputs := stored.AttestedInputs("x", u.x.Place.Position)
	t.Logf("X's attested inputs at %+v: %v", u.x.Place, inputs)
	if !slices.Equal(inputs, []string{"a"}) {
		t.Errorf("X's attested inputs at its review = %v; want A alone, the implementing task it reads", inputs)
	}
	// Control: the same reading answers empty where X stands at no attesting step: its acceptance, which
	// record.AttestingStep excludes.
	accept, ok := record.StepAt(stored.Steps["x"], stepPlace(2))
	if empty := stored.AttestedInputs("x", 2); !ok || record.AttestingStep(accept) || len(empty) != 0 {
		t.Errorf("control: X's acceptance %+v (found %t) attests %t with inputs %v; want a step that attests nothing",
			accept, ok, record.AttestingStep(accept), empty)
	}
}

// Fact.lean's EngineWrite.runStarted contract: when the run's start is written, no task holds joined
// inputs where it holds no joined head. The join writes the inputs with the joined head (SetJoinedHeads,
// task_copy.go:116), and no join is answered before the move that starts the run. The test also reads,
// at each reading, startRun's witness (EngineWrite.startRun): a run is of a task that stands at the
// run's place, running and waiting for nothing. A task's step runs only once its join is answered, and
// the start clears the step's wait just before it inserts the run (startWith, effects_starts.go:156-164),
// so of a task with needs that check also reads the joined head its join's answer wrote (joinLanded).
// Each case reads the tasks twice: at the run's start, as the member's
// first step leaves them before any join it asked is answered (firstStepRaw), and once each such join
// is answered (joinsEnd), so a write at the start that a later join writes over is read too. A member's
// one task joins nothing. In the second case the member's run attests, a is done at head-a, and x needs
// a: the first step starts x waiting for its join with no joined head and no run, and the join lands
// with a's head as its input and starts x's step, so the join's write and x's run are what the second
// reading sees.
func TestARunStartsWithNoJoinedInputs(t *testing.T) {
	t.Parallel()
	const child = "LEGION-209"
	unjoined := func(task record.PlanTask) bool { return task.JoinedHead == "" && len(task.JoinedInputs) != 0 }
	// started stands the member at its first step and fails the test where a task holds joined inputs
	// with no joined head, or a run while it has not started, waits for its join or holds no answer of
	// it, at the run's start and once the joins it asked are answered, answering the run's generation and
	// its tasks as each reading found them.
	started := func(t *testing.T, r *retroRig) (generation uint64, atStart, joined map[string]record.PlanTask) {
		t.Helper()
		firstStepRaw(t, r.pool, r.engine, child)
		generation = issueOf(t, r.pool, r.engine, child).Generation
		if _, found := runRetroOf(t, r.pool, child, generation); !found {
			t.Fatalf("setup: %s run %d has no run_retros row after its first step; want the run's start written", child, generation)
		}
		read := func(when string) map[string]record.PlanTask {
			t.Helper()
			tasks := tasksOf(t, r.pool, r.engine, child)
			if len(tasks) == 0 {
				t.Fatalf("UNKNOWN: read no task of %s run %d %s", child, generation, when)
			}
			for id, task := range tasks {
				if unjoined(task) {
					t.Errorf("%s task %s holds joined inputs %v with no joined head; want no input where no head is joined",
						when, id, task.JoinedInputs)
				}
				if _, rows := runsOfTask(t, r.pool, child, generation, id); rows > 0 &&
					(!task.Place.Started() || task.StepWait == record.StepWaitJoin || !joinLanded(task)) {
					t.Errorf("%s task %s (%s at %+v waiting %q, joined head %q) has %d runs; want none: no run is of a task that has not started, waits for its join or holds no answer of it",
						when, id, task.State, task.Place, task.StepWait, task.JoinedHead, rows)
				}
			}
			return tasks
		}
		atStart = read("at the run's start")
		joinsEnd(t, r.pool, r.engine, child)
		return generation, atStart, read("once the run's joins are answered")
	}
	t.Run("a member's one task", func(t *testing.T) {
		t.Parallel()
		r := newRetroRig(t)
		r.root(t, phase.Implementing)
		r.member(t, child, "LEGION-208", phase.Admitted, 43)
		generation, atStart, tasks := started(t, r)
		var someTask string
		for id := range tasks {
			someTask = id
		}
		// Control of the run clause: the run's start wrote a run of the member's one task, which has
		// started, so the clause read a run where one stands.
		if _, rows := runsOfTask(t, r.pool, child, generation, someTask); rows == 0 || !atStart[someTask].Place.Started() {
			t.Errorf("control: task %s at the run's start = %s at %+v with %d runs; want it started with its run", someTask,
				atStart[someTask].State, atStart[someTask].Place, rows)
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
		generation := issueOf(t, r.pool, r.engine, child).Generation
		seedRecord(t, r.pool, func(tx pgx.Tx) error {
			return record.NewStore().DeletePlan(t.Context(), tx, child, generation)
		})
		seedTasks(t, r.pool, child, generation,
			planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
			planTask{id: "x", steps: []string{"implementer"}, agents: []claim.Agent{"impl-x"}, needs: []string{"a"}, state: record.TaskWaiting})
		generation, atStart, joined := started(t, r)
		// Control: the first reading is of the run's start, before x's join is answered: x waits for it
		// with no joined head and no run. The join then landed, writing x's head and its input, and x's
		// step started, so the second reading read a join's write and a run of x.
		if x := atStart["x"]; x.StepWait != record.StepWaitJoin || x.JoinedHead != "" {
			t.Errorf("control: x at the run's start = waiting %q with joined head %q; want it waiting for its join with none", x.StepWait, x.JoinedHead)
		}
		if x := joined["x"]; x.JoinedHead == "" || x.JoinedInputs["a"] != "head-a" {
			t.Errorf("control: x after its join = joined head %q, inputs %v; want a joined head and a at head-a", x.JoinedHead, x.JoinedInputs)
		}
		if _, rows := runsOfTask(t, r.pool, child, generation, "x"); rows == 0 {
			t.Errorf("control: x after its join has no run; want its step's run, so the run clause read a run of a task with needs")
		}
	})
}
