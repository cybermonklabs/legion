package workflow

import (
	"bytes"
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// heldParentChild is the child of LEGION-208 that its parent's hold before its retro waits for.
const heldParentChild = "LEGION-209"

// heldParentReason is the reason of the retro-held notice LEGION-208 gets while heldParentChild is
// in the workflow beneath it: it ends with the daemon's sentence on a status not taken yet and its
// rules for ending a child, as the pr-merged notice does. retroHeldStarts is the sentence every
// retro-held notice ends its own words with.
const heldParentReason = "LEGION-208 passed its last step, and Legion holds it before its retro while these issues beneath it are still in the workflow: LEGION-209. " +
	"A parent is accepted only once no issue beneath it is still in the workflow and not in verifying. Run each one to done, or end it. " + retroHeldStarts + " " +
	record.StatusNotTakenYet + " " + record.EndChildRule

func TestTheEngineRetroHeldNoticeUsesTheRetroWorkRole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		steps []record.PlanStep
		want  claim.Role
	}{
		{"multiple roles", []record.PlanStep{
			{Role: "implementer", Type: "implementation"},
			{Role: "coder", Type: "implementation"},
			{Role: "reviewer", Type: "review"},
		}, "coder"},
		{"no implementation step", []record.PlanStep{{Role: "reviewer", Type: "review"}}, claim.RoleImplementer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			held := acceptanceHold{code: signOffChildInWorkflow, names: heldParentChild}
			got := retroHeldNotice("LEGION-208", held, false, phase.Merging, tc.steps)
			if got.Kind != "retro-held" || got.Role != tc.want || got.Phase != phase.Retro {
				t.Fatalf("retro-held notice = %+v, want role %q in retro", got, tc.want)
			}
		})
	}
}

// approveReview settles LEGION-208's review round as approved (approvesReviewOf).
func approveReview(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
	t.Helper()
	approvesReviewOf(t, pool, engine, "LEGION-208")
}

// retroStarts is the count of starts of the latest run step_starts holds for the retro of key,
// and how many runs of the retro it holds, whatever task they are kept under: one row for each run.
func retroStarts(t *testing.T, pool *pgxpool.Pool, key string) (starts int64, rows int) {
	t.Helper()
	if err := pool.QueryRow(t.Context(), `select coalesce(max(starts), 0), count(*) from step_starts where issue = $1 and kind = 'retro'`, key).Scan(&starts, &rows); err != nil {
		t.Fatalf("read the retro's starts of %s: %v", key, err)
	}
	return starts, rows
}

// startsIn is the starts of role key's outbox holds of phase p.
func startsIn(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role, p phase.Phase) []record.SuperviseRequest {
	t.Helper()
	var in []record.SuperviseRequest
	for _, start := range roleStartsOf(t, pool, key, role) {
		if start.Phase == p {
			in = append(in, start)
		}
	}
	return in
}

// childLeavesDone is a person's done on heldParentChild in Dispatch, which takes it out of the
// workflow (leave).
func childLeavesDone(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
	t.Helper()
	fact := intake.DispatchIssue{Key: heldParentChild, ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.updated", Status: "done",
		Title: heldParentChild, Parent: "LEGION-208", Rank: "V"}
	if result := applyFacts(t, pool, engine)("child-done", fact); result.Refusal != nil {
		t.Fatalf("the done of %s was refused: %+v", heldParentChild, result.Refusal)
	}
}

// lastStepEnd is the result the newest end of role's step in key's step records names.
func lastStepEnd(t *testing.T, pool *pgxpool.Pool, key, role string) string {
	t.Helper()
	result := ""
	for _, write := range stepWrites(t, pool, key) {
		if write.Role == role && write.EndedAt != nil && write.Result != nil {
			result = *write.Result
		}
	}
	return result
}

// Releasing the hold before a retro restores a live approval binding's slot debt. The slot rule
// must read the released standing, not the copied children hold that kept no slot. With no binding,
// the same release starts the retro without asking admission for a slot.
func TestAReleasedRetroOwesOnlyItsBoundSlot(t *testing.T) {
	t.Parallel()
	for _, bound := range []bool{true, false} {
		name := "unbound"
		if bound {
			name = "bound"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := stepEngine(nil)
			root := stepRoot(t, pool, phase.Held)
			seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
			root.Hold = &record.Hold{From: phase.Retro, Reason: record.HoldForChildren}
			seedAt(t, pool, root, phase.Held)
			if bound {
				seedRecord(t, pool, func(tx pgx.Tx) error {
					return record.NewStore().BindSlot(t.Context(), tx, root.Key, record.SlotBinding{
						Tree: root.Tree, Generation: root.Generation, Task: "a", PullRequest: 42,
						ReviewEntry: 1, Head: "head", ApprovedAt: stepClock,
					})
				})
			}
			onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
				moved, err := engine.StartHeldRetro(ctx, tx, issue)
				if err == nil && !moved {
					t.Fatal("the released parent did not start its retro")
				}
				return err
			})
			released := issueOf(t, pool, engine, root.Key)
			if released.Phase != phase.Retro || released.Hold != nil {
				t.Fatalf("the released parent stands at %s with hold %+v, want retro without a hold", released.Phase, released.Hold)
			}
			if binding := released.LiveSlotBinding(); (binding != nil && binding.Owed) != bound {
				t.Fatalf("the released parent's binding = %+v, want slot owed %t", binding, bound)
			}
			starts := startsIn(t, pool, root.Key, claim.RoleImplementer, phase.Retro)
			if len(starts) != 1 || starts[0].NeedsSlot != bound {
				t.Fatalf("the released retro's starts = %+v, want one start with needsSlot %t", starts, bound)
			}
		})
	}
}

// A parent whose plan has no acceptance step passes its last step while an issue beneath it is in
// the workflow. A parent is accepted only once no issue beneath it has work still to happen
// (record.WorkBeneath), so Legion holds it before its retro: issues.phase held, from retro for
// its children, its task held at the retro's place for its children, with no slot and no retro
// started, its owner told once in a retro-held notice naming the child. The child's leave is the
// last one, so the hold ends, the parent stands in retro, its Dispatch status is written retro,
// and the implementer starts the retro once, at a raised entry, with the task the approval would
// have started it with; a task held with the parent, as the upgrade to the release that holds a
// task leaves it, runs again at its retro. The control is the same parent with no child, which
// moves into its retro at the approval with no hold. The twin is an issue with no plan rows, which
// walks today's line: its approval takes it to accepting, and the child's leave changes nothing of
// it.
func TestAParentWithNoAcceptanceIsHeldBeforeItsRetro(t *testing.T) {
	t.Parallel()
	// parent is LEGION-208 walking `implementer reviewer`, standing in reviewing at step 2, with
	// heldParentChild in implementing beneath it where child is true.
	parent := func(t *testing.T, child bool) (*pgxpool.Pool, *Engine, *bytes.Buffer) {
		t.Helper()
		pool := migratedPool(t)
		engine, logged := loggedEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
		if child {
			stepChild(t, pool, heldParentChild, phase.Implementing, nil)
		}
		move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		walksTodaysLine(t, pool, root.Key, root.Generation)
		move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
		assertWalksAt(t, pool, engine, root.Key, phase.Reviewing, record.TaskPlace{Kind: record.PlaceStep, Position: 2})
		return pool, engine, logged
	}

	// The control: with no issue beneath it, the approval starts the retro, as it would with no
	// hold to write. Its start's task is the task the release below must start the retro with.
	pool, engine, _ := parent(t, false)
	approveReview(t, pool, engine)
	assertWalksAt(t, pool, engine, "LEGION-208", phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
	controlStarts := startsIn(t, pool, "LEGION-208", claim.RoleImplementer, phase.Retro)
	if len(controlStarts) != 1 {
		t.Fatalf("the control's approval wrote %d starts of the retro, want one", len(controlStarts))
	}
	if starts, rows := retroStarts(t, pool, "LEGION-208"); starts != 1 || rows != 1 {
		t.Fatalf("the control's retro counts %d starts in %d rows, want one start", starts, rows)
	}
	if notices := noticesOf(t, pool, "LEGION-208", "retro-held"); len(notices) != 0 {
		t.Fatalf("the control told %+v, want no retro-held notice", notices)
	}

	t.Run("the approval holds the parent before its retro, and the child's leave starts it", func(t *testing.T) {
		pool, engine, logged := parent(t, true)
		implementerEntry := entryOf(t, pool, "LEGION-208", claim.RoleImplementer).Entry.Entry
		statuses := statusWrites(t, pool, "LEGION-208")

		approveReview(t, pool, engine)

		held := issueOf(t, pool, engine, "LEGION-208")
		if held.Phase != phase.Held || !reflect.DeepEqual(held.Hold, &record.Hold{From: phase.Retro, Reason: record.HoldForChildren, Since: new(stepClock)}) {
			t.Fatalf("LEGION-208 after the approval stands in %s with hold %+v, want held from retro for its children since %s", held.Phase, held.Hold, stepClock)
		}
		if task := taskOf(t, pool, engine, "LEGION-208"); task.State != record.TaskHeld || task.HoldReason != record.HoldForChildren ||
			task.Place != (record.TaskPlace{Kind: record.PlaceRetro}) {
			t.Fatalf("task a after the approval is %s (hold reason %q) at %+v, want held at its retro for its children", task.State, task.HoldReason, task.Place)
		}
		if record.KeepsSlot(held) {
			t.Fatal("the held parent keeps a slot, want none: its retro holds none, and its child may need the slot")
		}
		if got := startsIn(t, pool, "LEGION-208", claim.RoleImplementer, phase.Retro); len(got) != 0 {
			t.Fatalf("the approval wrote the retro's starts %+v, want none", got)
		}
		if entry := entryOf(t, pool, "LEGION-208", claim.RoleImplementer).Entry.Entry; entry != implementerEntry {
			t.Fatalf("the implementer's entry after the approval is %d, want %d: no retro started", entry, implementerEntry)
		}
		if starts, rows := retroStarts(t, pool, "LEGION-208"); rows != 0 {
			t.Fatalf("the approval counted %d starts of the retro, want none", starts)
		}
		if result := lastStepEnd(t, pool, "LEGION-208", "reviewer"); result != "passed" {
			t.Fatalf("the reviewer's step ended %q, want passed: the step passed, and the hold stands after it", result)
		}
		if got := statusWrites(t, pool, "LEGION-208"); len(got) != len(statuses) {
			t.Fatalf("the approval queued the status writes %+v, want none: a hold has no status", got[len(statuses):])
		}
		want := []record.Notice{{Kind: "retro-held", Role: claim.RoleImplementer, Phase: phase.Retro, Reason: heldParentReason}}
		if got := noticesOf(t, pool, "LEGION-208", "retro-held"); !reflect.DeepEqual(got, want) {
			t.Fatalf("the retro-held notices = %+v, want %+v", got, want)
		}
		if line := logged.String(); strings.Count(line, "workflow: a parent is held before its retro") != 1 || !strings.Contains(line, "hold="+signOffChildInWorkflow) || !strings.Contains(line, heldParentChild) {
			t.Fatalf("the log of the approval = %q, want one line of the hold naming %s", line, heldParentChild)
		}
		statuses = statusWrites(t, pool, "LEGION-208")

		childLeavesDone(t, pool, engine)

		assertWalksAt(t, pool, engine, "LEGION-208", phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
		released := issueOf(t, pool, engine, "LEGION-208")
		if released.Status != "retro" {
			t.Fatalf("LEGION-208 after the release has status %q, want retro", released.Status)
		}
		starts := startsIn(t, pool, "LEGION-208", claim.RoleImplementer, phase.Retro)
		if len(starts) != 1 {
			t.Fatalf("the release wrote %d starts of the retro, want one", len(starts))
		}
		if starts[0].Entry != implementerEntry+1 || starts[0].ResendEntry {
			t.Fatalf("the retro's start is at entry %d (resend %v), want a raised entry %d", starts[0].Entry, starts[0].ResendEntry, implementerEntry+1)
		}
		if starts[0].Task != controlStarts[0].Task {
			t.Fatalf("the retro's task = %q, want the task the approval starts it with: %q", starts[0].Task, controlStarts[0].Task)
		}
		if count, rows := retroStarts(t, pool, "LEGION-208"); count != 1 || rows != 1 {
			t.Fatalf("the release counted %d starts of the retro in %d rows, want one start", count, rows)
		}
		if got, want := statusWrites(t, pool, "LEGION-208")[len(statuses):], []record.StatusWrite{record.OrdinaryStatusWrite("retro", "needs_review", "")}; !reflect.DeepEqual(got, want) {
			t.Fatalf("the release queued the status writes %+v, want %+v: the retro's, over the review's Dispatch shows", got, want)
		}
		if got := noticesOf(t, pool, "LEGION-208", "retro-held"); len(got) != 1 {
			t.Fatalf("the release told %d more retro-held notices, want none", len(got)-1)
		}
		if line := logged.String(); !strings.Contains(line, "act=children_done") {
			t.Fatalf("the log of the release = %q, want the act children_done", line)
		}
	})

	// A child released and not started yet stands at admitted. The held parent is no accepted
	// ancestor of it (record.Accepted), so nothing holds it there and the hold waits for it: read
	// as accepted, the parent would keep it at admitted until the parent closed, leave it out of the
	// wait, and start its retro without it.
	t.Run("a child at admitted beneath the held parent is not held under it, and the hold waits for it", func(t *testing.T) {
		pool, engine, _ := parent(t, false)
		stepChild(t, pool, heldParentChild, phase.Admitted, nil)

		approveReview(t, pool, engine)

		if held := issueOf(t, pool, engine, "LEGION-208"); !record.HeldForChildren(held) {
			t.Fatalf("LEGION-208 after the approval stands in %s with hold %+v, want held from retro for its children", held.Phase, held.Hold)
		}
		if ancestor := record.AcceptedAncestor(*issueRecord(t, pool, heldParentChild), treeByKey(t, pool, "LEGION-208")); ancestor != "" {
			t.Fatalf("the accepted ancestor of %s = %q, want none: nothing of the held parent is accepted", heldParentChild, ancestor)
		}
		if got := noticesOf(t, pool, "LEGION-208", "retro-held"); len(got) != 1 || got[0].Reason != heldParentReason {
			t.Fatalf("the retro-held notices = %+v, want the one naming %s", got, heldParentChild)
		}
		childLeavesDone(t, pool, engine)
		assertWalksAt(t, pool, engine, "LEGION-208", phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
	})

	// The task of a parent held for its children at the upgrade to the release that holds a task
	// where it stands stands held with it (store migration 20261204000100_task_held). The child's
	// leave starts the retro and writes that task running again at its retro, so its step reads as
	// no held one.
	t.Run("a task held with its parent runs again when the child's leave starts the retro", func(t *testing.T) {
		pool, engine, _ := parent(t, true)
		approveReview(t, pool, engine)
		holdTask(t, pool, engine, "LEGION-208", record.HoldForChildren)

		childLeavesDone(t, pool, engine)

		assertWalksAt(t, pool, engine, "LEGION-208", phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
		assertNoHeldStep(t, pool, engine, "LEGION-208", 1)
	})

	// An issue with no plan rows walks today's line, the default plan the upgrade gives it (seedAt),
	// whose review approval goes to accepting with an issue beneath it in the workflow, as today;
	// the child's leave starts nothing of it.
	t.Run("an issue with no plan rows goes to accepting, and the child's leave starts nothing", func(t *testing.T) {
		pool := migratedPool(t)
		engine, logged := loggedEngine()
		seedAt(t, pool, stepRoot(t, pool, phase.Reviewing), phase.Reviewing)
		stepChild(t, pool, heldParentChild, phase.Implementing, nil)

		approveReview(t, pool, engine)

		if got := issueOf(t, pool, engine, "LEGION-208"); got.Phase != phase.Accepting || got.Hold != nil {
			t.Fatalf("LEGION-208 after the approval stands in %s with hold %+v, want accepting with none", got.Phase, got.Hold)
		}
		childLeavesDone(t, pool, engine)
		if got := issueOf(t, pool, engine, "LEGION-208"); got.Phase != phase.Accepting || got.Hold != nil {
			t.Fatalf("LEGION-208 after the child's leave stands in %s with hold %+v, want accepting still", got.Phase, got.Hold)
		}
		if got := startsIn(t, pool, "LEGION-208", claim.RoleImplementer, phase.Retro); len(got) != 0 {
			t.Fatalf("the child's leave wrote the retro's starts %+v, want none", got)
		}
		if notices := noticesOf(t, pool, "LEGION-208", "retro-held"); len(notices) != 0 {
			t.Fatalf("an issue with no plan rows was told %+v, want no retro-held notice", notices)
		}
		if line := logged.String(); strings.Contains(line, "children_done") || strings.Contains(line, "held before its retro") {
			t.Fatalf("the log = %q, want no hold and no release of one", line)
		}
	})
}

// A parent whose plan has no acceptance step moves back out of merging into its retro, at its
// merger's request, while an issue beneath it is in the workflow: Legion holds it before its retro
// as the pass of its last step would (transition, holdBeforeRetro), and its owner's notice names
// the move that entered the hold, a move back out of merging, and not a pass of its last step. A
// later read of the same run words its notice by the same move: the child's leave leaves a Dispatch
// child it never released holding the parent, and the settle tells that hold as a move back too.
func TestAParentMovedBackOutOfMergingIsToldTheMoveThatHeldIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, _ := loggedEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	walksTodaysLine(t, pool, root.Key, root.Generation)
	move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	approveReview(t, pool, engine)
	move(t, pool, engine, root.Key, TriggerRetroCompleted, record.TaskPlace{}, record.PhaseRow{})
	assertWalksAt(t, pool, engine, root.Key, phase.Merging, record.TaskPlace{Kind: record.PlaceMerge})
	stepChild(t, pool, heldParentChild, phase.Implementing, nil)

	if result := applyFacts(t, pool, engine)("merger-moves-back", intake.BackwardMove{Issue: root.Key, Requester: claim.RoleMerger, To: phase.Retro,
		Reason: "the retro missed a finding"}); result.Refusal != nil {
		t.Fatalf("the merger's move back was refused: %+v", result.Refusal)
	}

	if held := issueOf(t, pool, engine, root.Key); !record.HeldForChildren(held) {
		t.Fatalf("LEGION-208 after the merger's move back stands in %s with hold %+v, want held from retro for its children", held.Phase, held.Hold)
	}
	const movedBack = "LEGION-208 moved back from merging, and Legion holds it before its retro while "
	beneath := record.Notice{Kind: "retro-held", Role: claim.RoleImplementer, Phase: phase.Retro, Reason: movedBack +
		"these issues beneath it are still in the workflow: LEGION-209. " +
		"A parent is accepted only once no issue beneath it is still in the workflow and not in verifying. Run each one to done, or end it. " + retroHeldStarts + " " +
		record.StatusNotTakenYet + " " + record.EndChildRule}
	if got := noticesOf(t, pool, root.Key, "retro-held"); !reflect.DeepEqual(got, []record.Notice{beneath}) {
		t.Fatalf("the retro-held notices after the move back = %+v, want %+v", got, []record.Notice{beneath})
	}

	seedMirrorChild(t, pool, heldParentNeverReleased, "backlog", root.Key)
	childLeavesDone(t, pool, engine)

	if held := issueOf(t, pool, engine, root.Key); !record.HeldForChildren(held) {
		t.Fatalf("LEGION-208 after its child's leave stands in %s with hold %+v, want held for %s", held.Phase, held.Hold, heldParentNeverReleased)
	}
	open := record.Notice{Kind: "retro-held", Role: claim.RoleImplementer, Phase: phase.Retro, Reason: movedBack +
		"these Dispatch children of it are open: LEGION-211 (backlog). " +
		"A parent is accepted after its children, a child that runs as a tree of its own included: run each one to done, releasing one that was never released. " +
		"A child of another project is not yours to release or end: it runs as the top of a tree of its own, in its own project, " +
		"once it has the legion label, and its own architect or a person moves it. " +
		"A child that runs as a tree of its own is moved by its own architect or a person. " + retroHeldStarts + " " +
		record.StatusNotTakenYet + " " + record.EndChildRule}
	if got := noticesOf(t, pool, root.Key, "retro-held"); !reflect.DeepEqual(got, []record.Notice{beneath, open}) {
		t.Fatalf("the retro-held notices after the child's leave = %+v, want %+v", got, []record.Notice{beneath, open})
	}
}

// A parent whose plan holds the owner's sign-off before another step passes the sign-off with no
// issue beneath it in the workflow, and a child enters the workflow beneath it after that. No
// sign-off is left to refuse the parent while the child runs, and a parent is accepted after the
// work beneath it, so the pass of its last step, the reviewer's approval, holds it before its retro:
// issues.phase held, from retro for its children, its task held at the retro's place for its
// children, no retro started, and its owner told once in a retro-held notice naming the child. The
// child's leave
// starts the retro, told the review the reviewer passed. The control changes one thing, the child:
// the same plan with no issue beneath the parent, whose approval moves it into its retro with no
// hold. The known pass is a plan whose sign-off is its last step, which the sign-off moves into its
// retro with no hold.
func TestAParentWhoseSignOffIsNotItsLastStepIsHeldBeforeItsRetro(t *testing.T) {
	t.Parallel()
	t.Run("the approval after the sign-off holds the parent before its retro, and the child's leave starts it", func(t *testing.T) {
		pool := migratedPool(t)
		engine, logged := loggedEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "acceptance:owner", "reviewer")
		move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		walksTodaysLine(t, pool, root.Key, root.Generation)
		reportsHandoff(t, pool, engine, root.Key, claim.RoleImplementer, 3)
		move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
		if result := signsOff(t, pool, engine, root.Key); result.Refusal != nil {
			t.Fatalf("the sign-off was refused: %+v", result.Refusal)
		}
		assertWalksAt(t, pool, engine, root.Key, phase.Reviewing, record.TaskPlace{Kind: record.PlaceStep, Position: 3})
		stepChild(t, pool, heldParentChild, phase.Implementing, nil)

		approveReview(t, pool, engine)

		held := issueOf(t, pool, engine, root.Key)
		if held.Phase != phase.Held || !reflect.DeepEqual(held.Hold, &record.Hold{From: phase.Retro, Reason: record.HoldForChildren, Since: new(stepClock)}) {
			t.Fatalf("%s after the approval stands in %s with hold %+v, want held from retro for its children since %s", root.Key, held.Phase, held.Hold, stepClock)
		}
		if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskHeld || task.HoldReason != record.HoldForChildren ||
			task.Place != (record.TaskPlace{Kind: record.PlaceRetro}) {
			t.Fatalf("task a after the approval is %s (hold reason %q) at %+v, want held at its retro for its children", task.State, task.HoldReason, task.Place)
		}
		if got := startsIn(t, pool, root.Key, claim.RoleImplementer, phase.Retro); len(got) != 0 {
			t.Fatalf("the approval wrote the retro's starts %+v, want none", got)
		}
		want := []record.Notice{{Kind: "retro-held", Role: claim.RoleImplementer, Phase: phase.Retro, Reason: heldParentReason}}
		if got := noticesOf(t, pool, root.Key, "retro-held"); !reflect.DeepEqual(got, want) {
			t.Fatalf("the retro-held notices = %+v, want %+v", got, want)
		}
		if line := logged.String(); strings.Count(line, "workflow: a parent is held before its retro") != 1 || !strings.Contains(line, "hold="+signOffChildInWorkflow) || !strings.Contains(line, heldParentChild) {
			t.Fatalf("the log of the approval = %q, want one line of the hold naming %s", line, heldParentChild)
		}

		childLeavesDone(t, pool, engine)

		assertWalksAt(t, pool, engine, root.Key, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
		starts := startsIn(t, pool, root.Key, claim.RoleImplementer, phase.Retro)
		if len(starts) != 1 {
			t.Fatalf("the release wrote %d starts of the retro, want one", len(starts))
		}
		if !strings.Contains(starts[0].Task, "Handoff: review version 1") || strings.Contains(starts[0].Task, "Handoff: implement") {
			t.Fatalf("the retro's start = %+v, want it told Handoff: review version 1 and no Handoff: implement", starts[0])
		}
		if got := noticesOf(t, pool, root.Key, "retro-held"); len(got) != 1 {
			t.Fatalf("the release told %d more retro-held notices, want none", len(got)-1)
		}
		if line := logged.String(); !strings.Contains(line, "act=children_done") {
			t.Fatalf("the log of the release = %q, want the act children_done", line)
		}
	})

	t.Run("control: the same plan with no child beneath moves into its retro at the approval with no hold", func(t *testing.T) {
		pool := migratedPool(t)
		engine, logged := loggedEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "acceptance:owner", "reviewer")
		move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		walksTodaysLine(t, pool, root.Key, root.Generation)
		reportsHandoff(t, pool, engine, root.Key, claim.RoleImplementer, 3)
		move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
		if result := signsOff(t, pool, engine, root.Key); result.Refusal != nil {
			t.Fatalf("the sign-off was refused: %+v", result.Refusal)
		}
		assertWalksAt(t, pool, engine, root.Key, phase.Reviewing, record.TaskPlace{Kind: record.PlaceStep, Position: 3})

		approveReview(t, pool, engine)

		assertWalksAt(t, pool, engine, root.Key, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
		if got := startsIn(t, pool, root.Key, claim.RoleImplementer, phase.Retro); len(got) != 1 {
			t.Fatalf("the approval wrote %d starts of the retro, want one", len(got))
		}
		if notices := noticesOf(t, pool, root.Key, "retro-held"); len(notices) != 0 {
			t.Fatalf("the approval told %+v, want no retro-held notice", notices)
		}
		if line := logged.String(); strings.Contains(line, "held before its retro") {
			t.Fatalf("the log = %q, want no hold", line)
		}
	})

	t.Run("the known pass: a sign-off that is the last step moves the parent into its retro with no hold", func(t *testing.T) {
		pool := migratedPool(t)
		engine, logged := loggedEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer", "acceptance:owner")
		move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		walksTodaysLine(t, pool, root.Key, root.Generation)
		move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
		approveReview(t, pool, engine)
		assertWalksAt(t, pool, engine, root.Key, phase.Accepting, record.TaskPlace{Kind: record.PlaceStep, Position: 3})

		if result := signsOff(t, pool, engine, root.Key); result.Refusal != nil {
			t.Fatalf("the sign-off was refused: %+v", result.Refusal)
		}

		assertWalksAt(t, pool, engine, root.Key, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
		if got := startsIn(t, pool, root.Key, claim.RoleImplementer, phase.Retro); len(got) != 1 {
			t.Fatalf("the sign-off wrote %d starts of the retro, want one", len(got))
		}
		if notices := noticesOf(t, pool, root.Key, "retro-held"); len(notices) != 0 {
			t.Fatalf("the sign-off told %+v, want no retro-held notice", notices)
		}
		if line := logged.String(); strings.Contains(line, "held before its retro") {
			t.Fatalf("the log = %q, want no hold", line)
		}
	})
}

// A parent whose last step is of a role the deployment defines, `implementer checker`, passes it
// while a child is in the workflow beneath it and is held before its retro. The child's leave starts
// the implementer's retro once, with the report of the checker's step, the role of the task's last
// step, as the pass into the retro would have given it: its commit and its verdict, under the
// checker's own name, not the tester's.
func TestAHeldRetroAfterADeploymentStepGetsItsReport(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Step)
	stepChild(t, pool, heldParentChild, phase.Implementing, nil)
	seedStepsAt(t, pool, root.Key, root.Generation, 2, map[string]string{"checker": "testing"}, "implementer", "checker")
	const sha = "0123456789abcdef0123456789abcdef01234567"
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: "checker", Claim: "checker-claim", HandoffCommit: sha, Verdict: "pass",
		StepTask: "a", StepPlace: 2})

	move(t, pool, engine, root.Key, TriggerStepPassed, record.TaskPlace{}, record.PhaseRow{})
	if held := issueOf(t, pool, engine, root.Key); held.Phase != phase.Held || held.Hold == nil || held.Hold.Reason != record.HoldForChildren {
		t.Fatalf("%s after the checker's pass stands in %s with hold %+v, want held before its retro for its children", root.Key, held.Phase, held.Hold)
	}

	childLeavesDone(t, pool, engine)

	starts := startsIn(t, pool, root.Key, claim.RoleImplementer, phase.Retro)
	if len(starts) != 1 {
		t.Fatalf("the release wrote %d starts of the retro, want one", len(starts))
	}
	for _, says := range []string{" Handoff commit: " + sha + ".", " Step 2 (checker) reported: pass."} {
		if !strings.Contains(starts[0].Task, says) {
			t.Fatalf("the retro's task = %q, want it to say %q", starts[0].Task, says)
		}
	}
	if strings.Contains(starts[0].Task, testerVerdictLabel) {
		t.Fatalf("the retro's task = %q, want no %s: the report is the checker's", starts[0].Task, testerVerdictLabel)
	}
}

// The reviewer's own report can land after its approval moved a parent with no acceptance step
// into its hold before the retro. It is the first report of the run the approval ended, so it is
// taken as such a report is wherever else the issue stands (the workflow core's leftItsPhase): on the reviewer's own
// row and on its ended step's record, moving nothing, and the parent stays held for its child.
// The control is the same reviewer's second report, of a run whose report already stands, which
// is refused HANDOFF_NOT_CURRENT_PHASE as it is in every other phase. Before, a parent held for
// its children stood where no role works, and the first report was refused too, so its handoff
// never reached the step's record.
func TestAReviewersReportAfterItsApprovalHeldAParentForItsChildrenIsTaken(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, _ := loggedEngine()
	root := stepRoot(t, pool, phase.Admitted)
	rootPR := recordedPR(t, pool, root.Key)
	rootPR.HeadSHA = headOne
	seedPR(t, pool, rootPR)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
	stepChild(t, pool, heldParentChild, phase.Implementing, nil)
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
	// The review event approves the round before the reviewer reports: its row has no report yet.
	task := taskOf(t, pool, engine, root.Key)
	run := taskRoleRun(t, pool, engine, root.Key, task.Task, claim.RoleReviewer)
	pr := recordedPR(t, pool, root.Key)
	applyRefusingNothing(t, pool, engine,
		intake.PullRequestMergeability{Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA,
			Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean, HeadChecks: record.HeadChecksConcluded},
		intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number, ID: run.Ref.Starts(), State: "approved",
			CommitID: pr.HeadSHA, HeadSHA: pr.HeadSHA, Author: engine.cfg.ReviewAppLogin, SubmittedAt: engine.now(),
			Body: "approved", Submitted: submittedAt(reviewClaim, pr.HeadSHA, run.Entry.Entry)})
	finishRetroWalkAncestry(t, pool, engine, root.Key, task.Task)
	if held := issueOf(t, pool, engine, root.Key); !record.HeldForChildren(held) {
		t.Fatalf("%s after the approval stands in %s with hold %+v, want held from retro for its children", root.Key, held.Phase, held.Hold)
	}
	report := intake.HandoffComplete{Generation: 1, Issue: root.Key, Role: claim.RoleReviewer, Claim: reviewClaim, Summary: "approved",
		Commit: "c0ffee", HandoffRecord: "review-late", HandoffVersion: 1}

	if result := complete(t, pool, engine, "the reviewer's report", report); result.Refusal != nil {
		t.Fatalf("the reviewer's report after its approval held %s was refused %+v, want it taken", root.Key, result.Refusal)
	}
	if row := roleRowOf(t, pool, engine, root.Key, claim.RoleReviewer); !row.Completed() || row.HandoffRecord != "review-late" {
		t.Fatalf("the reviewer's row = %+v, want its report recorded, naming review-late", row)
	}
	writes := stepWrites(t, pool, root.Key)
	if last := writes[len(writes)-1]; last.Role != "reviewer" || last.Report == nil || *last.Report != "review-late" {
		t.Fatalf("the last step record write = %+v, want the reviewer's ended step reporting review-late", last)
	}
	if held := issueOf(t, pool, engine, root.Key); !record.HeldForChildren(held) {
		t.Fatalf("%s after the reviewer's report stands in %s with hold %+v, want it still held from retro for its children", root.Key, held.Phase, held.Hold)
	}

	again := report
	again.HandoffRecord = "review-again"
	want := &intake.Refusal{Status: 409, Code: "HANDOFF_NOT_CURRENT_PHASE",
		Message: fmt.Sprintf("the reviewer does not run phase held of %s; this completion changed nothing", root.Key)}
	if result := complete(t, pool, engine, "the reviewer's second report", again); !reflect.DeepEqual(result.Refusal, want) {
		t.Fatalf("the reviewer's second report = %+v, want %+v", result.Refusal, want)
	}
}

// checkerParent is LEGION-208 walking `implementer checker`, after the checker's pass, with
// heldParentChild in implementing beneath it where child is true, on today's line where todaysLine
// is true (walksTodaysLine) and else on the line of the retro beside the merge. The deployment
// defines the checker: a plan of a role the deployment does not define stops its task at that step
// (stopLostRole).
func checkerParent(t *testing.T, child, todaysLine bool) (*pgxpool.Pool, *Engine) {
	t.Helper()
	pool := migratedPool(t)
	engine := deploymentEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "checker")
	if _, err := pool.Exec(t.Context(), "update plan_steps set type = 'testing' where issue = $1 and task = 'a' and position = 2", root.Key); err != nil {
		t.Fatalf("store the type of the checker: %v", err)
	}
	if child {
		stepChild(t, pool, heldParentChild, phase.Implementing, nil)
	}
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	if todaysLine {
		walksTodaysLine(t, pool, root.Key, root.Generation)
	}
	stepReports(t, pool, engine, root.Key, claim.RoleImplementer, "built", "impl-1")
	assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(2))
	stepVerdict(t, pool, engine, root.Key, "checker", "pass", "All clear.")
	return pool, engine
}

// A parent whose task's last step is a role the deployment defines, `implementer checker`, passes
// that step while an issue beneath it is in the workflow, so Legion holds it before its retro. The
// child's leave starts the retro with the task the pass into the retro would have started it with,
// which names the checker's report by its step and role: ` Step 2 (checker) reported: pass.` and
// its summary, read from the checker's row at step 2. The control is the same parent with no
// child, whose pass moves it into its retro at once.
func TestAHeldRetroNamesTheReportOfADeploymentRolesLastStep(t *testing.T) {
	t.Parallel()
	const says = " Step 2 (checker) reported: pass. All clear."

	pool, engine := checkerParent(t, false, true)
	assertWalksAt(t, pool, engine, "LEGION-208", phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
	control := startsIn(t, pool, "LEGION-208", claim.RoleImplementer, phase.Retro)
	if len(control) != 1 || !strings.Contains(control[0].Task, says) {
		t.Fatalf("the control's retro starts = %+v, want one whose task says %q", control, says)
	}

	pool, engine = checkerParent(t, true, true)
	if held := issueOf(t, pool, engine, "LEGION-208"); !record.HeldForChildren(held) {
		t.Fatalf("LEGION-208 after the checker's pass stands in %s with hold %+v, want held from retro for its children", held.Phase, held.Hold)
	}
	childLeavesDone(t, pool, engine)
	assertWalksAt(t, pool, engine, "LEGION-208", phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
	starts := startsIn(t, pool, "LEGION-208", claim.RoleImplementer, phase.Retro)
	if len(starts) != 1 || !strings.Contains(starts[0].Task, says) {
		t.Fatalf("the held retro's starts = %+v, want one whose task says %q", starts, says)
	}
	if starts[0].Task != control[0].Task {
		t.Fatalf("the held retro's task = %q, want the task the pass into the retro starts it with: %q", starts[0].Task, control[0].Task)
	}
}

// On the line of the retro beside the merge, the same parent, `implementer checker`, passes the
// checker's step while an issue beneath it is in the workflow, so Legion holds it before its merge
// and its retro, from merging for its children, and starts neither. The child's leave moves it into
// merging (StartHeldRetro, through startMove) and starts its merger with the task the pass of the
// last step would have started it with, which names the checker's report by its step and role,
// ` Step 2 (checker) reported: pass.` and its summary, read from the checker's row at step 2, and
// gives the implementer the retro beside it as a task of no phase (RetroRun) with the task the
// pass gives it (retroBesideMergeTask): the task's steps, the checker last, and no step's report,
// which the retro reads from Dispatch (standingPart). The control is the same parent with no
// child, whose pass moves it into merging at once and starts both.
func TestAHeldMergeNamesTheReportOfADeploymentRolesLastStep(t *testing.T) {
	t.Parallel()
	const (
		says  = " Step 2 (checker) reported: pass. All clear."
		steps = " Task: a. Steps: 1 implementer, 2 checker then Legion's merge, with Legion's retro beside it."
	)
	// started is the merger's one start of LEGION-208 and the implementer's one start of its retro,
	// failing the test unless the merger's task names the checker's report and the retro's names
	// the task's steps and no report.
	started := func(t *testing.T, pool *pgxpool.Pool, which string) (merger, retro record.SuperviseRequest) {
		t.Helper()
		supervises := supervisesSince(t, pool, "LEGION-208", 0)
		mergers, retros := phaseStartsOf(supervises, phase.Merging), retroStartsOf(supervises)
		if len(mergers) != 1 || mergers[0].Role != claim.RoleMerger || !strings.Contains(mergers[0].Task, says) {
			t.Fatalf("%s: the starts of the merge = %+v, want the merger's one, whose task says %q", which, mergers, says)
		}
		if len(retros) != 1 || retros[0].Role != claim.RoleImplementer || retros[0].RetroRun != 1 || !strings.Contains(retros[0].Task, steps) ||
			strings.Contains(retros[0].Task, " "+reportedLabel+": ") {
			t.Fatalf("%s: the starts of the retro = %+v, want the implementer's one of run 1, whose task says %q and names no report", which, retros, steps)
		}
		return mergers[0], retros[0]
	}

	pool, engine := checkerParent(t, false, false)
	assertWalksAt(t, pool, engine, "LEGION-208", phase.Merging, record.TaskPlace{Kind: record.PlaceMerge})
	controlMerger, controlRetro := started(t, pool, "the control")

	pool, engine = checkerParent(t, true, false)
	if held := issueOf(t, pool, engine, "LEGION-208"); !record.HeldForChildren(held) || held.Hold.From != phase.Merging {
		t.Fatalf("LEGION-208 after the checker's pass stands in %s with hold %+v, want held from merging for its children", held.Phase, held.Hold)
	}
	if supervises := supervisesSince(t, pool, "LEGION-208", 0); len(phaseStartsOf(supervises, phase.Merging)) != 0 || len(retroStartsOf(supervises)) != 0 {
		t.Fatalf("the hold wrote the supervise rows %+v, want no start of the merger and none of the retro", supervises)
	}
	childLeavesDone(t, pool, engine)
	assertWalksAt(t, pool, engine, "LEGION-208", phase.Merging, record.TaskPlace{Kind: record.PlaceMerge})
	merger, retro := started(t, pool, "the held parent's release")
	if merger.Task != controlMerger.Task {
		t.Fatalf("the held merger's task = %q, want the task the pass into merging starts it with: %q", merger.Task, controlMerger.Task)
	}
	if retro.Task != controlRetro.Task {
		t.Fatalf("the held parent's retro's task = %q, want the task the pass into merging gives it: %q", retro.Task, controlRetro.Task)
	}
}
