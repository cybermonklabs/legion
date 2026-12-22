package workflow

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// readyChild stands waitRig's child at at with the owner's plan of two tasks: a (implementer,
// reviewer), done at its review, and x (implementer), which needs a and waits at no act, so its
// needs are done. At verifying the child stands where GitHub's merge left it (mergeChild), its
// close waiting on its checks; at admitted its tree's gate is open.
func readyChild(t *testing.T, at phase.Phase) *waitRig {
	t.Helper()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Implementing, "in_progress")
	if at == phase.Verifying {
		rig.seedChild(waitChild, phase.Merging, "retro")
	} else {
		rig.seedChild(waitChild, at, "todo")
	}
	approvedGate(t, rig, waitChild)
	if at == phase.Verifying {
		rig.mergeChild()
	}
	if child := rig.issue(waitChild); child.Phase != at {
		t.Fatalf("setup: %s stands in %s, want %s", waitChild, child.Phase, at)
	}
	v := record.PlanVersion{Issue: waitChild, Generation: waitGeneration, Version: 1, ArtifactID: planArtifact, Source: record.PlanSourceOwner,
		GivenBy: claim.Token(treeRoleToken(t, waitRoot, claim.RoleArchitect)), GivenAt: rig.now}
	tasks := []record.PlanTask{
		{Issue: waitChild, Generation: waitGeneration, Task: "a", PlanVersion: 1, BlockText: "Fix the widget.", State: record.TaskDone,
			Place: stepPlace(2)},
		{Issue: waitChild, Generation: waitGeneration, Task: "x", PlanVersion: 1, BlockText: "Do x.", Needs: []string{"a"}, State: record.TaskWaiting},
	}
	steps := []record.PlanStep{
		{Issue: waitChild, Generation: waitGeneration, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
		{Issue: waitChild, Generation: waitGeneration, Task: "a", Position: 2, Role: "reviewer", Type: "review"},
		{Issue: waitChild, Generation: waitGeneration, Task: "x", Position: 1, Role: "implementer", Type: "implementation"},
	}
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		if err := record.NewStore().DeletePlan(t.Context(), tx, waitChild, waitGeneration); err != nil {
			return err
		}
		return record.NewStore().PutPlan(t.Context(), tx, v, tasks, steps)
	})
	return rig
}

// xStarts is how far x of the rig's child went toward a start: where it stands, the worker starts
// queued for it and the joins of its needs queued (task_branch rows).
type xStarts struct {
	task   record.PlanTask
	starts int
	joins  int
}

func xStartsOf(t *testing.T, rig *waitRig) xStarts {
	t.Helper()
	got := xStarts{task: tasksOf(t, rig.pool, rig.engine, waitChild)["x"]}
	for _, start := range superviseRowsOf(t, rig.pool, waitChild, "start") {
		if start.PlanTask == "x" {
			got.starts++
		}
	}
	for _, row := range joinRowsOf(t, rig.pool, waitChild) {
		if row == fmt.Sprintf("x at %d", waitGeneration) {
			got.joins++
		}
	}
	return got
}

// unstarted says whether x stands as a task that never started: waiting at no act, with no start
// and no join of it queued.
func (x xStarts) unstarted() bool {
	return x.task.State == record.TaskWaiting && !x.task.Place.Started() && x.starts == 0 && x.joins == 0
}

// No task starts while an issue's change verifies, and afterVersion, which starts the tasks a
// version made ready (startReady), is one caller that must hold it. The child stands in verifying
// after its merge (readyChild): a done at its review, x waiting at no act with its needs done. The
// owner's version 2 changes only x's text. It is taken and written, and x stays waiting at no act,
// with no start and no join of it queued; the child stays in verifying. The control: the same plan
// with the child at its work (implementing), where version 2 starts x at its first step and asks
// its join.
//
// The fault it catches is the start of x by the version while the child verifies: x running at its
// first step at the generation whose work merged, its join asked, and the child back in
// implementing.
func TestATextOnlyVersionInVerifyingStartsNoWaitingTask(t *testing.T) {
	t.Parallel()
	textOnly := func(t *testing.T, rig *waitRig) (intake.Result, xStarts, record.Issue) {
		t.Helper()
		x := givenTask(t, "Do x well.", "implementer")
		x.ID, x.Needs = "x", []string{"a"}
		result := rig.fact(ownersPlan(t, waitChild, waitGeneration, 2, givenTask(t, "Fix the widget.", "implementer", "reviewer"), x))
		return result, xStartsOf(t, rig), rig.issue(waitChild)
	}
	t.Run("in verifying", func(t *testing.T) {
		t.Parallel()
		rig := readyChild(t, phase.Verifying)
		if before := xStartsOf(t, rig); !before.unstarted() {
			t.Fatalf("setup: x = %s at %+v with %d starts and %d joins; want it waiting at no act, nothing queued",
				before.task.State, before.task.Place, before.starts, before.joins)
		}
		result, got, after := textOnly(t, rig)
		t.Logf("after version 2: refusal %+v; %s in %s at generation %d; x %s at %+v waiting %q text %q; starts %d, joins %d",
			result.Refusal, waitChild, after.Phase, after.Generation, got.task.State, got.task.Place, got.task.StepWait, got.task.BlockText,
			got.starts, got.joins)
		if result.Refusal != nil {
			t.Fatalf("UNKNOWN: version 2 was refused: %+v", result.Refusal)
		}
		if got.task.BlockText != "Do x well." {
			t.Fatalf("UNKNOWN: x's text after version 2 = %q; want the version's text, so the version was written", got.task.BlockText)
		}
		if !got.unstarted() || after.Phase != phase.Verifying || after.Generation != waitGeneration {
			t.Errorf("after a text-only version over the child in verifying, %s stands in %s at generation %d and x = %s at %+v waiting %q with %d starts and %d joins; want the child still verifying and x waiting at no act, nothing queued",
				waitChild, after.Phase, after.Generation, got.task.State, got.task.Place, got.task.StepWait, got.starts, got.joins)
		}
	})
	t.Run("control: at work the version starts x", func(t *testing.T) {
		t.Parallel()
		rig := readyChild(t, phase.Implementing)
		result, got, after := textOnly(t, rig)
		t.Logf("after version 2 at work: refusal %+v; %s in %s; x %s at %+v waiting %q; starts %d, joins %d",
			result.Refusal, waitChild, after.Phase, got.task.State, got.task.Place, got.task.StepWait, got.starts, got.joins)
		if result.Refusal != nil || got.task.State != record.TaskRunning || got.task.Place != stepPlace(1) || got.joins != 1 {
			t.Fatalf("control: version 2 over the child at work = %+v; x = %s at %+v with %d joins; want it taken and x started at its first step, its join asked",
				result.Refusal, got.task.State, got.task.Place, got.joins)
		}
	})
}

// No task starts while a task of its issue verifies, whichever caller asks for the ready starts:
// StartReady, the door the workflow core calls after its move of a task past its last step, runs
// the same startReady as transition's start after a move to done and the gate's opening, so the
// guard in startReady holds each of them. The child stands in verifying after its merge
// (readyChild): a done, x waiting at no act with its needs done. StartReady after a's last step
// leaves x waiting at no act, with no start and no join of it queued, and the child in verifying.
// The control: the same plan with the child at its work (implementing), where StartReady starts x
// at its first step and asks its join.
//
// The fault it catches is a start that reads no verifying: x running at its first step at the
// generation whose work merged, its join asked, and the child back in implementing.
func TestNoTaskStartsWhileATaskVerifies(t *testing.T) {
	t.Parallel()
	for _, at := range []phase.Phase{phase.Verifying, phase.Implementing} {
		t.Run(fmt.Sprint(at), func(t *testing.T) {
			t.Parallel()
			rig := readyChild(t, at)
			issue := rig.issue(waitChild)
			if err := store.TransactScoped(rig.engine.OpenFact(pg.InClass(t.Context(), pg.ClassFacts)), testpg.ForProject(rig.pool),
				"start ready tasks in the child", treelock.Exclusive(),
				func(ctx context.Context, tx pgx.Tx) error {
					if err := rig.engine.StartReady(ctx, tx, issue, "a", claim.RoleReviewer); err != nil {
						return err
					}
					return rig.engine.SettleFact(ctx, tx)
				}); err != nil {
				t.Fatal(err)
			}
			got, after := xStartsOf(t, rig), rig.issue(waitChild)
			t.Logf("after StartReady in %s: %s in %s; x %s at %+v; starts %d, joins %d", at, waitChild, after.Phase, got.task.State,
				got.task.Place, got.starts, got.joins)
			if at == phase.Verifying {
				if !got.unstarted() || after.Phase != phase.Verifying {
					t.Errorf("StartReady over the child in verifying left it in %s and x = %s at %+v with %d starts and %d joins; want the child verifying and x waiting at no act, nothing queued",
						after.Phase, got.task.State, got.task.Place, got.starts, got.joins)
				}
				return
			}
			if got.task.State != record.TaskRunning || got.task.Place != stepPlace(1) || got.joins != 1 {
				t.Fatalf("control: StartReady over the child at work left x = %s at %+v with %d joins; want x started at its first step, its join asked",
					got.task.State, got.task.Place, got.joins)
			}
		})
	}
}

// rootVerifyingBesideTester is the rig's root whose own pull request merged
// (walkedMergeBesideTasks, mergeOwnPullRequest), so m verifies, with a passed and t, a passed
// tester of a, waiting for the verifying; with addsX, version 3 also adds x, which needs m and waits
// at no act, as a version written while the root verifies leaves it. The workflow core's final move
// counts only done tasks (R24), so a and t stand done for the merge, which is then the issue's last,
// and are stood passed again through the record once the root verifies: the passed tasks the tests
// stop and hold. It answers the rig and the run's generation.
func rootVerifyingBesideTester(t *testing.T, addsX bool) (*waitRig, uint64) {
	t.Helper()
	rig, _, gen := walkedMergeBesideTasks(t, []planTask{
		{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		{id: "t", steps: []string{"tester"}, agents: []claim.Agent{"test-t"}, needs: []string{"a"}, state: record.TaskDone, place: stepPlace(1)},
	}, []string{"t"})
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		ctx, store := t.Context(), record.NewStore()
		if err := store.SetJoinedHeads(ctx, tx, waitRoot, gen, "t", "head-t", map[string]string{"a": "head-a"}); err != nil {
			return err
		}
		return store.PutAttestation(ctx, tx, record.Attestation{Issue: waitRoot, Generation: gen, Task: "a", Attester: "t",
			Position: 1, Entry: 1, SourceHead: "head-a", ReadHead: "head-t", Verdict: "pass"})
	})
	mergeOwnPullRequest(rig)
	standPassed(t, rig, gen, "a", "t")
	if addsX {
		seedRecord(t, rig.pool, func(tx pgx.Tx) error { return putVersionAddingSink(t, tx, gen) })
	}
	if root := rig.issue(waitRoot); root.Phase != phase.Verifying || root.OwnState != record.IssueVerifying || root.Generation != gen {
		t.Fatalf("setup: after the merge of m's own pull request %s stands in %s with own state %q at generation %d; want verifying at %d",
			waitRoot, root.Phase, root.OwnState, root.Generation, gen)
	}
	return rig, gen
}

// standPassed stands each of tasks of the rig's root passed at gen through the record, as a task that
// passed its steps and waits for the verifying of its issue stands: the fixtures' passed tasks beside
// a verifying merge, which the merge, the issue's last, found done.
func standPassed(t *testing.T, rig *waitRig, gen uint64, tasks ...string) {
	t.Helper()
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `update plan_tasks set state = 'passed' where issue = $1 and generation = $2 and task = any($3)`,
			waitRoot, int64(gen), tasks)
		return err
	})
}

// rootBesideTesterAddingLostX is walkedMergeBesideTasks' root with a and t, a tester of a, both done
// (attested), whose version 3 adds x, waiting at no act, with one step of the checker, a role the
// rig's deployment does not define (lostChecker's reading of it). With merged, m's own pull request
// merged first, the issue's last merge, so the root's close waits in verifying; without it the root
// stands at its merge, at work. It answers the rig and the run's generation.
func rootBesideTesterAddingLostX(t *testing.T, merged bool) (*waitRig, uint64) {
	t.Helper()
	rig, _, gen := walkedMergeBesideTasks(t, []planTask{
		{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		{id: "t", steps: []string{"tester"}, agents: []claim.Agent{"test-t"}, needs: []string{"a"}, state: record.TaskDone, place: stepPlace(1)},
	}, []string{"t"})
	if merged {
		mergeOwnPullRequest(rig)
	}
	seedRecord(t, rig.pool, func(tx pgx.Tx) error { return putVersionAddingLostSink(t, tx, gen) })
	root := rig.issue(waitRoot)
	if merged != (root.OwnState == record.IssueVerifying) {
		t.Fatalf("setup: %s stands in %s with own state %q; want its own state verifying %t", waitRoot, root.Phase, root.OwnState, merged)
	}
	if x := tasksOf(t, rig.pool, rig.engine, waitRoot)["x"]; x.State != record.TaskWaiting || x.Place.Started() {
		t.Fatalf("setup: x = %s at %+v, want waiting at no act", x.State, x.Place)
	}
	return rig, gen
}

// putVersionAddingLostSink writes version 3 of the root's plan at gen as putVersionAddingSink does,
// except that x's one step names the checker, a role version 3 defines on a model no deployment of
// these tests lists, so the boot's stop of lost roles reaches x (Walk.lostStep): since roles come
// only from the plan, a role the plan does not define is no lost role.
func putVersionAddingLostSink(t *testing.T, tx pgx.Tx, gen uint64) error {
	t.Helper()
	ctx, store := t.Context(), record.NewStore()
	stored, err := store.Plan(ctx, tx, waitRoot, gen)
	if err != nil {
		return err
	}
	version := stored.Version
	version.Version = 3
	var rows []record.PlanTask
	var steps []record.PlanStep
	for _, task := range stored.Tasks {
		task.PlanVersion = version.Version
		rows = append(rows, task)
		steps = append(steps, stored.Steps[task.Task]...)
	}
	rows = append(rows, record.PlanTask{Issue: waitRoot, Generation: gen, Task: "x", PlanVersion: version.Version, BlockText: "Do x.",
		Needs: []string{"m"}, State: record.TaskWaiting})
	steps = append(steps, record.PlanStep{Issue: waitRoot, Generation: gen, Task: "x", Position: 1, Role: "checker",
		Type: plan.TypeTesting, Agent: "check-x"})
	if err := store.PutPlan(ctx, tx, version, rows, steps); err != nil {
		return err
	}
	roles := make([]record.PlanRole, 0, len(stored.Roles)+1)
	for _, role := range stored.Roles {
		role.PlanVersion = version.Version
		roles = append(roles, role)
	}
	roles = append(roles, record.PlanRole{Issue: waitRoot, Generation: gen, Role: "checker", PlanVersion: version.Version,
		Type: plan.TypeTesting, Model: "unlisted-model"})
	return store.PutPlanRoles(ctx, tx, waitRoot, gen, version.Version, roles)
}

// The daemon's boot stops no task while a task of its issue verifies. The root's own pull request
// merged, so m verifies, and its version 3 added x, waiting at no act, whose one step names a role
// the deployment does not define (rootBesideTesterAddingLostX). The boot's stop of lost roles
// (stopLostRoles) passes x over: x waits as it stood, and the root stands in verifying with its own
// state verifying. The control: the same plan on a root at its merge, whose close does not wait,
// where the boot stops x at its lost step.
//
// The fault it catches is the boot's stop taken over the verifying root: x stopped holds the root in
// held with its own state verifying, where the close's read, the judge of a next change and a todo
// all move nothing, and no version ends the stop.
func TestABootStopsNoTaskWhileATaskVerifies(t *testing.T) {
	t.Parallel()
	for _, merged := range []bool{true, false} {
		name := "its merged work verifies"
		if !merged {
			name = "control: the root is at its merge"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig, gen := rootBesideTesterAddingLostX(t, merged)
			factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
				return rig.engine.stopLostRoles(ctx, tx)
			})
			after, x := rig.issue(waitRoot), tasksOf(t, rig.pool, rig.engine, waitRoot)["x"]
			t.Logf("after the boot's stop of lost roles: %s in %s, own state %q, generation %d; x %s at %+v (%q)", waitRoot, after.Phase,
				after.OwnState, after.Generation, x.State, x.Place, x.StoppedReason)
			if !merged {
				if x.State != record.TaskStopped {
					t.Fatalf("control: x after the boot = %s at %+v, want stopped at its lost step", x.State, x.Place)
				}
				return
			}
			if x.State != record.TaskWaiting || x.Place.Started() || after.Phase != phase.Verifying ||
				after.OwnState != record.IssueVerifying || after.Generation != gen {
				t.Errorf("the boot's stop over the verifying root left x %s at %+v and %s in %s with own state %q at generation %d; want x waiting at no act and the root verifying at %d",
					x.State, x.Place, waitRoot, after.Phase, after.OwnState, after.Generation, gen)
			}
		})
	}
}

// startsOfRootTask counts the starts queued for task of the rig's root (the supervise rows of kind
// start).
func startsOfRootTask(t *testing.T, rig *waitRig, task string) int {
	t.Helper()
	n := 0
	for _, start := range superviseRowsOf(t, rig.pool, waitRoot, "start") {
		if start.PlanTask == task {
			n++
		}
	}
	return n
}

// rootTodo is a person's move of the rig's root, as the record holds it in issue, to todo.
func rootTodo(issue record.Issue) intake.DispatchIssue {
	return intake.DispatchIssue{Key: issue.Key, ResolvedRepo: issue.Repo, Seq: issue.LastDispatchSeq + 1, Type: "issue.updated", Status: "todo",
		Title: issue.Title, Rank: issue.Rank}
}

// The owner's stop of a task while a task of its issue verifies is refused, and writes nothing. The
// root's own pull request merged, so m verifies (rootVerifyingBesideTester). In "a passed task" the
// owner stops t, whose work ran; in "a version's waiting task" the owner stops x, which version 3
// added. Each stop is refused with words that say the merged work verifies; the root still stands
// in verifying at its generation, the task stands as it stood, and nothing starts. The controls: the
// owner's stop of a task of a root at work is taken and holds the root (stoppedAtTesting), and a
// todo on that root starts the task again at step 1.
//
// The fault it catches is the stop taken while m verifies. It holds the root with its own state
// verifying, a phase in which the close never runs: the close's read of passing checks after the
// merger's hour leaves it held, a todo on it starts nothing (releaseHeldRoot), and no version but
// one that adds a task moves it.
func TestAStopWhileATaskVerifiesIsRefused(t *testing.T) {
	t.Parallel()
	for _, stopped := range []string{"t", "x"} {
		name := "a passed task"
		if stopped == "x" {
			name = "a version's waiting task"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig, gen := rootVerifyingBesideTester(t, stopped == "x")
			stood := tasksOf(t, rig.pool, rig.engine, waitRoot)[stopped]
			before := startsOfRootTask(t, rig, stopped)
			result := rig.fact(ownersStop(t, rig.issue(waitRoot), stopped))
			if result.Refusal == nil {
				held := rig.issue(waitRoot)
				rig.now = rig.now.Add(2 * time.Hour)
				rig.readAt(waitRoot, gen, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
				read := rig.issue(waitRoot)
				rig.fact(rootTodo(read))
				after := rig.issue(waitRoot)
				task := tasksOf(t, rig.pool, rig.engine, waitRoot)[stopped]
				t.Fatalf("the owner's stop of %s while m verifies was taken: %s stood %s with own state %q; the passing checks read after the merger's hour left it %s; a todo then left it %s, with %s %s at %+v and %d starts of it. Want the stop refused, writing nothing",
					stopped, waitRoot, held.Phase, held.OwnState, read.Phase, after.Phase, stopped, task.State, task.Place, startsOfRootTask(t, rig, stopped)-before)
			}
			after := rig.issue(waitRoot)
			task := tasksOf(t, rig.pool, rig.engine, waitRoot)[stopped]
			t.Logf("refusal %+v; %s in %s, own state %q, generation %d; %s %s at %+v", result.Refusal, waitRoot, after.Phase, after.OwnState,
				after.Generation, stopped, task.State, task.Place)
			if result.Refusal.Code != "MERGED_WORK_VERIFIES" || !strings.Contains(result.Refusal.Message, "verifies") {
				t.Errorf("the refusal is %s: %q, want MERGED_WORK_VERIFIES, with words that say the merged work verifies", result.Refusal.Code, result.Refusal.Message)
			}
			if after.Phase != phase.Verifying || after.OwnState != record.IssueVerifying || after.Generation != gen || task.State != stood.State ||
				task.Place != stood.Place || startsOfRootTask(t, rig, stopped) != before {
				t.Errorf("after the refused stop %s stands in %s with own state %q at generation %d and %s is %s at %+v with %d starts; want verifying at %d and %s %s at %+v, nothing started",
					waitRoot, after.Phase, after.OwnState, after.Generation, stopped, task.State, task.Place, startsOfRootTask(t, rig, stopped)-before, gen,
					stopped, stood.State, stood.Place)
			}
		})
	}
	t.Run("control: a stop on a root at work is taken", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stoppedAtTesting(t, pool, engine)
		if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskStopped {
			t.Fatalf("control: task a after the owner's stop at work is %s, want stopped", task.State)
		}
	})
	t.Run("control: a todo on a root at work starts its stopped task", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stoppedAtTesting(t, pool, engine)
		if result := applyFacts(t, pool, engine)("todo", personsTodo(root.Key)); result.Refusal != nil {
			t.Fatalf("the todo was refused: %+v", result.Refusal)
		}
		if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskRunning || task.Place != stepPlace(1) {
			t.Fatalf("control: task a after the todo is %s at %+v, want running at step 1", task.State, task.Place)
		}
	})
}

// A todo on a root held for a task stopped while a task of the root verifies starts nothing. The
// root's own pull request merged, so m verifies (rootVerifyingBesideTester), and its task t or x
// stands stopped as the release before this one took the owner's stop then (stopAsTheReleaseBefore):
// rows such a release left, since this one refuses the stop (TestAStopWhileATaskVerifiesIsRefused).
// The person's todo leaves the stopped task stopped, the root's own state verifying at its
// generation, and writes the status the record keeps back over the todo with why. The workflow
// core's StartReady door, run as a later fact runs it, then starts nothing. The controls, a todo on
// a root at work that starts its stopped task, are TestAStopWhileATaskVerifiesIsRefused's.
//
// The faults it catches: the release that restarts t at its first step (startAtFirstStep), which
// moves the root to implementing at the generation whose work merged; and the release that puts x
// back into its wait at no act (waitForFirstStep), which writes the root's own state free of
// verifying, so the door then starts x at that generation.
func TestATodoOnARootStoppedWhileATaskVerifiesStartsNothing(t *testing.T) {
	t.Parallel()
	for _, stopped := range []string{"t", "x"} {
		name := "a passed task"
		if stopped == "x" {
			name = "a version's waiting task"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig, gen := rootVerifyingBesideTester(t, stopped == "x")
			stopAsTheReleaseBefore(t, rig, stopped)
			held := rig.issue(waitRoot)
			if held.Phase != phase.Held || held.OwnState != record.IssueVerifying || held.Generation != gen {
				t.Fatalf("setup: after the stop of %s, %s stands in %s with own state %q at generation %d; want held, verifying, at %d",
					stopped, waitRoot, held.Phase, held.OwnState, held.Generation, gen)
			}
			before, writes := startsOfRootTask(t, rig, stopped), len(statusWrites(t, rig.pool, waitRoot))
			if result := rig.fact(rootTodo(held)); result.Refusal != nil {
				t.Fatalf("UNKNOWN: the todo was refused: %+v", result.Refusal)
			}
			released := rig.issue(waitRoot)
			if err := store.TransactScoped(rig.engine.OpenFact(pg.InClass(t.Context(), pg.ClassFacts)), testpg.ForProject(rig.pool),
				"start ready tasks after the root's release", treelock.Exclusive(),
				func(ctx context.Context, tx pgx.Tx) error {
					if err := rig.engine.StartReady(ctx, tx, released, "a", claim.RoleImplementer); err != nil {
						return err
					}
					return rig.engine.SettleFact(ctx, tx)
				}); err != nil {
				t.Fatal(err)
			}
			after := rig.issue(waitRoot)
			task := tasksOf(t, rig.pool, rig.engine, waitRoot)[stopped]
			queued := statusWrites(t, rig.pool, waitRoot)[writes:]
			t.Logf("after the todo and the door: %s in %s, own state %q, generation %d; %s %s at %+v; starts %d; status writes %+v", waitRoot,
				after.Phase, after.OwnState, after.Generation, stopped, task.State, task.Place, startsOfRootTask(t, rig, stopped)-before, queued)
			if task.State != record.TaskStopped || after.OwnState != record.IssueVerifying || after.Generation != gen || startsOfRootTask(t, rig, stopped) != before {
				t.Errorf("a todo on %s held for %s's stop while m verifies left %s %s at %+v, own state %q at generation %d, with %d starts of it; want %s still stopped, verifying at %d, nothing started",
					waitRoot, stopped, stopped, task.State, task.Place, after.OwnState, after.Generation, startsOfRootTask(t, rig, stopped)-before, stopped, gen)
			}
			why := fmt.Sprintf("task %s of %s stays stopped: the merged work of %s verifies, and no task of it starts at the generation whose work merged",
				stopped, waitRoot, waitRoot)
			want := record.OrdinaryStatusWrite(held.Status, "todo", why)
			if len(queued) != 1 || queued[0] != want {
				t.Errorf("the todo queued the status writes %+v, want the one %+v", queued, want)
			}
		})
	}
}

// stopAsTheReleaseBefore stops task of the rig's root as the release before this one took the
// owner's stop of a task while a task of the root verified: through stopTask, the stop taskStopped
// makes, with no refusal of the verifying.
func stopAsTheReleaseBefore(t *testing.T, rig *waitRig, task string) {
	t.Helper()
	issue := rig.issue(waitRoot)
	factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
		s, err := rig.engine.scopeOf(ctx, tx, issue, task)
		if err != nil {
			return err
		}
		why := fmt.Sprintf("task %s of %s was stopped by its owner", task, issue.Key)
		refusal, err := rig.engine.stopTask(ctx, tx, s, why, why, stepStopped, false)
		if err == nil && refusal != nil {
			return fmt.Errorf("the stop of %s was refused: %s", task, refusal.Message)
		}
		return err
	})
}

// endedChildChange stands the rig's child, in a tree that runs, where a next change that opened no
// pull request ended (endChange): the child merged and verifies; a reported defect opens a change
// at changeGeneration, past the merger's hour; the owner gives it a plan of one task a (implementer,
// reviewer), whose first step starts; the defect is withdrawn, and a fresh read of the checks ends
// the change. a is done where it stood, its passed head empty, and the child stands in verifying
// at changeGeneration with no change open.
func endedChildChange(t *testing.T) *waitRig {
	t.Helper()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Implementing, "in_progress")
	rig.seedChild(waitChild, phase.Merging, "retro")
	approvedGate(t, rig, waitChild)
	rig.mergeChild()
	defect := rig.seedDefect(waitChild, "The page is blank after a save.")
	rig.now = waitMergedAt.Add(2 * time.Hour)
	rig.read(waitChild, answerOf(waitChild, nil, passing("c-child", waitChildMerge)))
	rig.started(waitChild, changeGeneration, 1)
	mustTake(t, "the change's plan", rig.fact(ownersPlan(t, waitChild, changeGeneration, 1, givenTask(t, "Fix the widget.", "implementer", "reviewer"))))
	firstStep(t, rig.pool, rig.engine, waitChild)
	rig.ranOut(waitChild, "close_read")
	rig.readAt(waitChild, changeGeneration, answerOf(waitChild, nil, passing("c-child", waitLaterMerge)))
	rig.withdraw(waitChild, defect, "same as the merged fix")
	if reads := issueOutboxOf(t, rig.pool, waitChild, "close_read"); len(reads) == 1 && !reads[0].nextAt.After(rig.now) {
		rig.ranOut(waitChild, "close_read")
		rig.readAt(waitChild, changeGeneration, answerOf(waitChild, nil, passing("c-child", waitChildMerge)))
	}
	ended := rig.issue(waitChild)
	a := tasksOf(t, rig.pool, rig.engine, waitChild)["a"]
	if ended.Phase != phase.Verifying || ended.NextChange != 0 || ended.Generation != changeGeneration || a.State != record.TaskDone ||
		a.PassedHead != "" {
		t.Fatalf("setup: the child's change did not end as endChange ends it: %s in %s at generation %d with change %d open, a %s at passed head %q",
			waitChild, ended.Phase, ended.Generation, ended.NextChange, a.State, a.PassedHead)
	}
	return rig
}

// closeTree stands the rig's tree as not live: its root done and its lifecycle gone, so a request
// for new work on the child is kept for the judge of its close (RequestInPlace).
func closeTree(t *testing.T, rig *waitRig) {
	t.Helper()
	seedIssue(t, rig.pool, record.Issue{Key: waitRoot, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot, Project: "LEGION",
		Title: "root", Phase: phase.Done, Generation: waitGeneration, Status: "done", DispatchStatus: "done", Rank: "U", LastDispatchSeq: 1})
	execSQL(t, rig.pool, "delete from tree_lifecycles where tree = $1", waitRoot)
}

// While an issue verifies after a next change that ended with no pull request, its verifying stands
// over the change's task, and no version starts a task in it, whatever task the version makes the
// plan's sink. The child's change ended (endedChildChange), and its tree then stops running (its
// root done, the tree closed), so a request for new work on the child is kept for the judge of its
// close. The owner's version 2 keeps a and adds x, which needs a: it is taken, its request kept, and
// x waits at no act. Version 3 changes only x's text: it is taken and written, and x still waits at
// no act, with no start and no join of it queued; the child stays in verifying at changeGeneration.
//
// The fault it catches is a verifying read only from the plan's sink: once version 2 made x the
// sink, no task of the ended change reads as verifying (a has no merged pull request and stands at
// its step, not its merge), and version 3 starts x at the generation whose change ended.
func TestAVersionOverAKeptRequestAfterAnEndedChangeStartsNothing(t *testing.T) {
	t.Parallel()
	rig := endedChildChange(t)
	closeTree(t, rig)
	x := givenTask(t, "Do x.", "implementer")
	x.ID, x.Needs = "x", []string{"a"}
	kept := rig.fact(ownersPlan(t, waitChild, changeGeneration, 2, givenTask(t, "Fix the widget.", "implementer", "reviewer"), x))
	requests := rig.requests(waitChild)
	waiting, _ := planOf(t, rig, waitChild, changeGeneration).TaskOf("x")
	if kept.Refusal != nil || len(requests) != 1 || requests[0].carriedBy != 0 || waiting.State != record.TaskWaiting {
		t.Fatalf("version 2 over the ended change in a tree that is not live = %+v, requests %+v, x %s; want it taken, its request kept and x waiting",
			kept.Refusal, requests, waiting.State)
	}
	x = givenTask(t, "Do x well.", "implementer")
	x.ID, x.Needs = "x", []string{"a"}
	result := rig.fact(ownersPlan(t, waitChild, changeGeneration, 3, givenTask(t, "Fix the widget.", "implementer", "reviewer"), x))
	after := rig.issue(waitChild)
	got, _ := planOf(t, rig, waitChild, changeGeneration).TaskOf("x")
	joins, starts := joinsAndStartsOn(t, rig, waitChild, "x")
	t.Logf("after version 3: refusal %+v; %s in %s at generation %d, change %d; x %s at %+v with text %q; joins %d, starts %d",
		result.Refusal, waitChild, after.Phase, after.Generation, after.NextChange, got.State, got.Place, got.BlockText, len(joins), starts)
	if result.Refusal != nil || got.BlockText != "Do x well." {
		t.Fatalf("UNKNOWN: version 3 = %+v with x's text %q; want it taken and written", result.Refusal, got.BlockText)
	}
	if after.Phase != phase.Verifying || after.Generation != changeGeneration || got.State != record.TaskWaiting || got.Place.Started() ||
		len(joins) > 0 || starts > 0 {
		t.Errorf("version 3 over the kept request left %s in %s at generation %d and x %s at %+v with %d joins and %d starts; want the child verifying and x waiting at no act, nothing started",
			waitChild, after.Phase, after.Generation, got.State, got.Place, len(joins), starts)
	}
}

// While m, the merge task, verifies, nothing re-attests, also once a version made another task the
// plan's sink. The run attests; m walks to its merge (walkedMergeBesideTasks) beside a, passed, and
// t, a passed tester of a joined at head-a, and a person's merge of m's own pull request takes the
// issue into verifying. The plan then holds version 3, as a version kept while the issue verifies
// writes it: x, waiting at no act, needs m, so x is the plan's sink. a's passed head moves, so t's
// join is stale, and a fact runs the settle. t stays passed, waiting for the verifying, with no join
// asked, and the loader reads m as verifying. The control: the same settle with no version 3 holds
// t the same way.
//
// The fault it catches is a loader that reads the verifying over the plan's sink alone: with x the
// sink, m reads done, no task verifies, and the settle rejoins t while the issue verifies.
func TestAVersionThatMovesTheSinkKeepsTheVerifyingHold(t *testing.T) {
	t.Parallel()
	for _, moved := range []bool{true, false} {
		name := "version 3 makes x the sink"
		if !moved {
			name = "control: no version 3"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// a and t are done for m's merge, the issue's last (the core's final move counts only done
			// tasks, R24), and stand passed again once m verifies.
			rig, _, gen := walkedMergeBesideTasks(t, []planTask{
				{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
				{id: "t", steps: []string{"tester"}, agents: []claim.Agent{"test-t"}, needs: []string{"a"}, state: record.TaskDone, place: stepPlace(1)},
			}, []string{"t"})
			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				ctx, store := t.Context(), record.NewStore()
				if err := store.SetJoinedHeads(ctx, tx, waitRoot, gen, "t", "head-t", map[string]string{"a": "head-a"}); err != nil {
					return err
				}
				return store.PutAttestation(ctx, tx, record.Attestation{Issue: waitRoot, Generation: gen, Task: "a", Attester: "t",
					Position: 1, Entry: 1, SourceHead: "head-a", ReadHead: "head-t", Verdict: "pass"})
			})
			mergeOwnPullRequest(rig)
			standPassed(t, rig, gen, "a", "t")
			if issue := rig.issue(waitRoot); issue.OwnState != record.IssueVerifying {
				t.Fatalf("setup: after the merge of m's own pull request the issue's own state = %q, want verifying", issue.OwnState)
			}
			if moved {
				seedRecord(t, rig.pool, func(tx pgx.Tx) error { return putVersionAddingSink(t, tx, gen) })
			}
			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				return record.NewStore().SetPassedHead(t.Context(), tx, waitRoot, gen, "a", "head-a2")
			})
			settleFact(t, rig)

			stored, loaded := tasksOf(t, rig.pool, rig.engine, waitRoot)["t"], loadedTasks(t, rig)
			t.Logf("after the settle: stored t = %s waiting for %q; loaded m = %s; joins of t %v", stored.State, stored.StepWait, loaded["m"].State,
				joinRowAttempts(t, rig.pool, waitRoot, "t"))
			if loaded["m"].State != coreworkflow.TaskVerifying || stored.State != record.TaskPassed || stored.StepWait != record.StepWaitVerifying ||
				len(joinRowAttempts(t, rig.pool, waitRoot, "t")) != 0 {
				t.Errorf("while the issue verifies m = %s and t = %s waiting for %q, joins %v; want m verifying and t passed, waiting for the verifying, not rejoined",
					loaded["m"].State, stored.State, stored.StepWait, joinRowAttempts(t, rig.pool, waitRoot, "t"))
			}
		})
	}
}

// putVersionAddingSink writes version 3 of the root's plan at gen, as a version kept while the issue
// verifies writes it: every task of the plan in force as it stands, and x, an implementer waiting at
// no act that needs m, so x is the plan's one task no task needs.
func putVersionAddingSink(t *testing.T, tx pgx.Tx, gen uint64) error {
	t.Helper()
	ctx, store := t.Context(), record.NewStore()
	stored, err := store.Plan(ctx, tx, waitRoot, gen)
	if err != nil {
		return err
	}
	version := stored.Version
	version.Version = 3
	var rows []record.PlanTask
	var steps []record.PlanStep
	for _, task := range stored.Tasks {
		task.PlanVersion = version.Version
		rows = append(rows, task)
		steps = append(steps, stored.Steps[task.Task]...)
	}
	rows = append(rows, record.PlanTask{Issue: waitRoot, Generation: gen, Task: "x", PlanVersion: version.Version, BlockText: "Do x.",
		Needs: []string{"m"}, State: record.TaskWaiting})
	role, agentKey, together := stepWord("implementer")
	steps = append(steps, record.PlanStep{Issue: waitRoot, Generation: gen, Task: "x", Position: 1, Role: role, AgentKey: agentKey,
		Type: plan.BuiltinRoles()[role].Type, Agent: "impl-x", Together: together})
	return store.PutPlan(ctx, tx, version, rows, steps)
}
