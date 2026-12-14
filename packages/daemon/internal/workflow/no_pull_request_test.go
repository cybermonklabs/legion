package workflow

import (
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The step of a move into the merge of the task that merges, over the walk's state and the
// snapshot of its issue's pull request: where the issue has a pull request record the move goes
// into merging, and where it has none the task is done where it stands and the issue enters
// verifying, on the line of the retro beside the merge from the last step and on the line before
// it from the retro. The implementer's move on needs its open pull request, so it has no move with
// none, and a task that does not merge is done at its last step either way. Verifying's close is
// read at the merge whatever place the task stays at. The control: StoredTableOf with no split of
// the move into merging (intoMerge), under which the sign-off of `acceptance:owner` with none moves
// into merging.
func TestTheMoveIntoTheMergeWithNoPullRequestEntersVerifying(t *testing.T) {
	t.Parallel()
	acceptance := []record.PlanStep{{Task: "a", Position: 1, Role: "acceptance", AgentKey: "owner", Type: plan.BuiltinRoles()["acceptance"].Type}}
	implementer := []record.PlanStep{{Task: "a", Position: 1, Role: "implementer", Type: plan.TypeImplementation}}
	walk := func(steps []record.PlanStep, merges, besideMerge bool, state record.TaskState, place record.TaskPlace) Walk {
		w := Walk{Stored: true, Task: "a", Steps: steps, Merges: merges, State: state, Place: place}
		w.walkLine(besideMerge)
		return w
	}
	retro, merge := record.TaskPlace{Kind: record.PlaceRetro}, record.TaskPlace{Kind: record.PlaceMerge}
	none, open := Snapshot{}, Snapshot{HasPullRequest: true, HasOpenOrMergedPR: true}
	verifyingRow := func(from phase.Phase, trigger TriggerKind, here record.TaskPlace) Row {
		return Row{From: from, Trigger: trigger, To: phase.Verifying, FromPlace: here, ToPlace: here, Effects: []EffectKind{EffectNotice}}
	}
	for _, tc := range []struct {
		name     string
		w        Walk
		from     phase.Phase
		trigger  TriggerKind
		snapshot Snapshot
		want     *Row
	}{
		{name: "the owner's sign-off with no pull request", w: walk(acceptance, true, true, record.TaskRunning, stepPlace(1)),
			from: phase.Accepting, trigger: TriggerSignOff, snapshot: none, want: new(verifyingRow(phase.Accepting, TriggerSignOff, stepPlace(1)))},
		{name: "the owner's sign-off with a pull request", w: walk(acceptance, true, true, record.TaskRunning, stepPlace(1)),
			from: phase.Accepting, trigger: TriggerSignOff, snapshot: open,
			want: &Row{From: phase.Accepting, Trigger: TriggerSignOff, To: phase.Merging, FromPlace: stepPlace(1), ToPlace: merge, Effects: effectsInto(phase.Merging)}},
		{name: "the sign-off with no pull request on the line of the retro before the merge", w: walk(acceptance, true, false, record.TaskRunning, stepPlace(1)),
			from: phase.Accepting, trigger: TriggerSignOff, snapshot: none,
			want: &Row{From: phase.Accepting, Trigger: TriggerSignOff, To: phase.Retro, FromPlace: stepPlace(1), ToPlace: retro, Effects: effectsInto(phase.Retro)}},
		{name: "the retro's end with no pull request on the line of the retro before the merge", w: walk(acceptance, true, false, record.TaskRunning, retro),
			from: phase.Retro, trigger: TriggerRetroCompleted, snapshot: none, want: new(verifyingRow(phase.Retro, TriggerRetroCompleted, retro))},
		{name: "the retro's end with a pull request on the line of the retro before the merge", w: walk(acceptance, true, false, record.TaskRunning, retro),
			from: phase.Retro, trigger: TriggerRetroCompleted, snapshot: open,
			want: &Row{From: phase.Retro, Trigger: TriggerRetroCompleted, To: phase.Merging, FromPlace: retro, ToPlace: merge, Effects: effectsInto(phase.Merging)}},
		{name: "the implementer's completion with no pull request", w: walk(implementer, true, true, record.TaskRunning, stepPlace(1)),
			from: phase.Implementing, trigger: TriggerImplementationReady, snapshot: none},
		{name: "the implementer's completion on its open pull request", w: walk(implementer, true, true, record.TaskRunning, stepPlace(1)),
			from: phase.Implementing, trigger: TriggerImplementationReady, snapshot: open,
			want: &Row{From: phase.Implementing, Trigger: TriggerImplementationReady, To: phase.Merging, FromPlace: stepPlace(1), ToPlace: merge, Effects: effectsInto(phase.Merging)}},
		{name: "the sign-off of a task that does not merge", w: walk(acceptance, false, true, record.TaskRunning, stepPlace(1)),
			from: phase.Accepting, trigger: TriggerSignOff, snapshot: none,
			want: &Row{From: phase.Accepting, Trigger: TriggerSignOff, To: phase.Done, FromPlace: stepPlace(1), ToPlace: stepPlace(1), Effects: []EffectKind{EffectNotice}}},
		{name: "the close of a task done with no pull request", w: walk(acceptance, true, true, record.TaskDone, stepPlace(1)),
			from: phase.Verifying, trigger: TriggerChecksPassed, snapshot: none,
			want: &Row{From: phase.Verifying, Trigger: TriggerChecksPassed, To: phase.Done, FromPlace: merge, ToPlace: merge, Effects: []EffectKind{EffectSuspend, EffectNotice, EffectCloseTree}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row, ok := tc.w.row(tc.from, tc.trigger, record.TaskPlace{}, tc.snapshot)
			if tc.want == nil {
				if ok {
					t.Fatalf("the row = %+v, want none", row)
				}
				return
			}
			row.Guard = nil
			if !ok || !reflect.DeepEqual(row, *tc.want) {
				t.Fatalf("the row = %+v (found %t), want %+v", row, ok, *tc.want)
			}
			if got := row.closesUnmerged(); got != (tc.want.To == phase.Verifying && tc.from != phase.Verifying) {
				t.Fatalf("closesUnmerged of %+v = %t", row, got)
			}
		})
	}
}

// A root whose code all lands in its children gives the plan `acceptance:owner` and has no pull
// request. Its owner's acceptance starts with none, and the owner's sign-off, taken while its child
// waits in verifying (record.WorkBeneath), makes its task done with no merger started and nothing
// merged, and gives the run's retro to the owner beside the wait: the root enters verifying, where
// its close waits for that child (record.OpenBeneath) and for its checks. A read that finds its
// check passing while the child is in the workflow holds it there, and so does one that finds the
// check with no result once the child is done; the read that finds it passing closes the root, with
// no production check opened. Its controls: the base's plan validator, which refuses the plan, and
// a table with no row of the move with no pull request, under which the sign-off moves the root
// into merging and starts its merger.
func TestARootWhoseWorkLandsInItsChildrenClosesWithNoPullRequest(t *testing.T) {
	t.Parallel()
	if refusals := plan.Refusals(plan.Plan{Tasks: []plan.Task{{ID: "a", Steps: []plan.Step{{Role: "acceptance", Key: "owner"}}}}}, record.BuiltinDeployment); len(refusals) != 0 {
		t.Fatalf("register_plan refuses `acceptance:owner` with no implementer: %+v", refusals)
	}
	for _, tc := range []struct {
		name string
		pool func(*testing.T) *pgxpool.Pool
	}{{"a run of no task attestation", migratedPool}, {"a run of task attestation", attestationPool}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rootClosesWithNoPullRequest(t, tc.pool(t))
		})
	}
}

// rootClosesWithNoPullRequest is TestARootWhoseWorkLandsInItsChildrenClosesWithNoPullRequest on
// pool.
func rootClosesWithNoPullRequest(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	engine := stepEngine(nil)
	root := stepRoot(t, pool, phase.Admitted)
	dropPullRequest(t, pool, root.Key)
	seedStepsPlan(t, pool, root.Key, root.Generation, "acceptance:owner")
	stepChild(t, pool, heldParentChild, phase.Verifying, nil)
	firstStep(t, pool, engine, root.Key)
	assertWalksAt(t, pool, engine, root.Key, phase.Accepting, stepPlace(1))

	mustTake(t, "the owner's sign-off", applyFacts(t, pool, engine)("sign-off", rootsSignOff(t, pool, engine, root.Key)))
	issueStandsIn(t, pool, root.Key, phase.Verifying)
	if task := planStandingOf(t, pool, engine, root.Key, root.Generation).task(t); task.State != record.TaskDone || task.Place != stepPlace(1) {
		t.Fatalf("the task after the sign-off = %+v, want it done at its acceptance", task)
	}
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleMerger); len(starts) != 0 {
		t.Fatalf("the sign-off started the merger: %+v", starts)
	}
	if merge := issueRecord(t, pool, root.Key).Merge; merge.Merged() {
		t.Fatalf("the root records the merge %+v, want none", merge)
	}
	if starts := retroStartsOf(supervisesSince(t, pool, root.Key, 0)); len(starts) != 1 || starts[0].RetroRun != root.Generation {
		t.Fatalf("the retro's starts after the sign-off = %+v, want one of run %d", starts, root.Generation)
	}

	read := func(id string, after time.Duration, checks ...dispatch.CheckBlock) {
		answer := answerOf(root.Key, nil, checks...)
		mustTake(t, id, applyFacts(t, pool, engine)(id, intake.CloseChecksRead{Issue: root.Key, Generation: root.Generation, ReadAt: stepClock.Add(after), Answer: &answer}))
	}
	read("read-passing-with-the-child-open", time.Second, passing("c-goal", ""))
	issueStandsIn(t, pool, root.Key, phase.Verifying)
	read("read-with-no-result", 2*time.Second, noResult("c-goal", ""))
	childLeavesDone(t, pool, engine)
	issueStandsIn(t, pool, root.Key, phase.Verifying)
	read("read-passing", 3*time.Second, passing("c-goal", ""))
	issueStandsIn(t, pool, root.Key, phase.Done)
	if check := productionCheck(t, pool, root.Key); check != nil {
		t.Fatalf("the root with no pull request opened the production check %+v", check)
	}
}

// dropPullRequest removes key's pull request record (after cybermonklabs/legion#6285's helper of
// the same name).
func dropPullRequest(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), "delete from pull_requests where issue = $1", key); err != nil {
		t.Fatalf("delete the pull request of %s: %v", key, err)
	}
}
