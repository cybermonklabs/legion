package workflow

import (
	"bytes"
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// heldParentChild is the child of LEGION-208 that its parent's hold before its retro waits for.
const heldParentChild = "LEGION-209"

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

func assertTerminalChildrenWait(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, start phase.Phase, place record.TaskPlace, children ...string) *record.ChildrenWait {
	t.Helper()
	issue := issueOf(t, pool, engine, key)
	task := taskOf(t, pool, engine, key)
	wait := issue.ChildrenWait
	if issue.Phase != phase.AwaitingChildren || issue.Hold != nil || record.Accepted(issue) ||
		wait == nil || wait.Owner != task.ID || wait.Start != start || !slices.Equal(wait.Children, children) || wait.Task == "" {
		t.Fatalf("%s stands in %s with hold %+v and wait %+v, want unaccepted in awaiting_children with task %s's %s start for %v",
			key, issue.Phase, issue.Hold, wait, task.Task, start, children)
	}
	if task.State != record.TaskRunning || task.HoldReason != "" || task.Place != place {
		t.Fatalf("task %s of %s is %s (hold reason %q) at %+v, want running at %+v", task.Task, key, task.State, task.HoldReason, task.Place, place)
	}
	return wait
}

// These engine fixtures use an admission stub. Apply the real reconciliation in its own transaction.
// released says the wait ended: ReconcileChildrenWait answers whether it wrote, and it also writes
// when it adds a child filed during the wait to the wait it keeps (KeepWaitChildren), so the
// release is read from the record after the reconciliation commits.
func reconcileTerminalChildrenWait(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) (released bool) {
	t.Helper()
	waited := false
	onStored(t, pool, engine, key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		if issue.ChildrenWait == nil {
			return nil
		}
		waited = true
		open, err := engine.ChildrenOpen(ctx, tx, issue)
		if err != nil {
			return err
		}
		_, err = engine.ReconcileChildrenWait(ctx, tx, issue, open)
		return err
	})
	return waited && issueOf(t, pool, engine, key).ChildrenWait == nil
}

func assertTerminalWaitNotice(t *testing.T, pool *pgxpool.Pool, key string, from phase.Phase, fragments ...string) {
	t.Helper()
	notices := noticesOf(t, pool, key, AwaitingChildrenNoticeKind)
	if len(notices) != 1 || notices[0].Role != claim.RoleArchitect || notices[0].Phase != from {
		t.Fatalf("awaiting-children notices = %+v, want one to the architect from %s", notices, from)
	}
	if legacy := noticesOf(t, pool, key, "retro-held"); len(legacy) != 0 {
		t.Fatalf("the new wait also queued obsolete retro-held notices: %+v", legacy)
	}
	for _, fragment := range fragments {
		if !strings.Contains(notices[0].Reason, fragment) {
			t.Fatalf("the awaiting-children notice %q does not name %q", notices[0].Reason, fragment)
		}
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
			root := stepRoot(t, pool, phase.Admitted)
			startDefaultTerminalReview(t, pool, engine, root.Key, true)
			seedMirrorChild(t, pool, heldParentNeverReleased, "backlog", root.Key)
			approveReview(t, pool, engine)
			assertTerminalChildrenWait(t, pool, engine, root.Key, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro}, heldParentNeverReleased)
			// The approval bound the slot itself (the main slot rule binds past a review, and owes
			// it at once). The bound case keeps a binding whose slot is not owed yet; the unbound
			// case is an approval under the earlier slot rule, which left no binding.
			seedRecord(t, pool, func(tx pgx.Tx) error {
				records := record.NewStore()
				if !bound {
					return records.ClearSlotBinding(t.Context(), tx, root.Key)
				}
				return records.BindSlot(t.Context(), tx, root.Key, record.SlotBinding{
					Tree: root.Tree, Generation: root.Generation, Task: "default", PullRequest: 42,
					ReviewEntry: 1, Head: "head", ApprovedAt: stepClock,
				})
			})
			if reconcileTerminalChildrenWait(t, pool, engine, root.Key) {
				t.Fatalf("the retro started while %s was still open", heldParentNeverReleased)
			}
			mirrorChild(t, pool, heldParentNeverReleased, root.Key, "done", 2)
			if !reconcileTerminalChildrenWait(t, pool, engine, root.Key) {
				t.Fatal("the child's close did not release the saved retro")
			}
			released := issueOf(t, pool, engine, root.Key)
			if released.Phase != phase.Retro || released.ChildrenWait != nil {
				t.Fatalf("the parent stands at %s with wait %+v, want retro without a wait", released.Phase, released.ChildrenWait)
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

// A default task that passes its last step while a child still has work saves its retro start.
// When the child leaves, admission starts the same work once on a new entry. The same review with
// no child starts it immediately. A different plan with acceptance still requires sign-off.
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
		useDefaultPlanSource(t, pool, root.Key, root.Generation)
		move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		walksTodaysLine(t, pool, root.Key, root.Generation)
		move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
		assertWalksAt(t, pool, engine, root.Key, phase.Reviewing, record.TaskPlace{Kind: record.PlaceStep, Position: 2})
		if child {
			stepChild(t, pool, heldParentChild, phase.Implementing, nil)
		}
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
	if notices := noticesOf(t, pool, "LEGION-208", AwaitingChildrenNoticeKind); len(notices) != 0 {
		t.Fatalf("the control told %+v, want no awaiting-children notice", notices)
	}

	t.Run("the approval holds the parent before its retro, and the child's leave starts it", func(t *testing.T) {
		pool, engine, logged := parent(t, true)
		implementerEntry := entryOf(t, pool, "LEGION-208", claim.RoleImplementer).Entry.Entry
		statuses := statusWrites(t, pool, "LEGION-208")
		mark := lastOutboxID(t, pool)

		approveReview(t, pool, engine)

		wait := assertTerminalChildrenWait(t, pool, engine, "LEGION-208", phase.Retro, record.TaskPlace{Kind: record.PlaceRetro}, heldParentChild)
		held := issueOf(t, pool, engine, "LEGION-208")
		if !wait.Since.Equal(stepClock) || held.ChildrenWaitedAt != nil {
			t.Fatalf("the retro wait began at %s with report fence %v, want %s and no fence", wait.Since, held.ChildrenWaitedAt, stepClock)
		}
		if record.KeepsSlot(issueOf(t, pool, engine, "LEGION-208")) {
			t.Fatal("the waiting parent keeps a slot, want none so its child can use one")
		}
		if got := startsIn(t, pool, "LEGION-208", claim.RoleImplementer, phase.Retro); len(got) != 0 {
			t.Fatalf("the approval wrote the retro's starts %+v, want none", got)
		}
		for _, row := range supervisesSince(t, pool, "LEGION-208", mark) {
			switch row.Op {
			case "step_stop", "suspend", "release", "retire_task":
				t.Fatalf("the terminal wait queued a worker stop: %+v", row)
			}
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
		if got, want := statusWrites(t, pool, "LEGION-208")[len(statuses):], []record.StatusWrite{record.OrdinaryStatusWrite("in_progress", "needs_review", "")}; !reflect.DeepEqual(got, want) {
			t.Fatalf("the approval queued the status writes %+v, want %+v for awaiting_children", got, want)
		}
		assertTerminalWaitNotice(t, pool, "LEGION-208", phase.Reviewing, "holding the start of retro: a review approved the head", heldParentChild)
		if line := logged.String(); strings.Count(line, "workflow: a parent waits on its open children") != 1 || !strings.Contains(line, "holds=retro") || !strings.Contains(line, heldParentChild) {
			t.Fatalf("the log of the approval = %q, want one retro wait naming %s", line, heldParentChild)
		}
		statuses = statusWrites(t, pool, "LEGION-208")
		if reconcileTerminalChildrenWait(t, pool, engine, "LEGION-208") {
			t.Fatal("reconciliation released the retro while its child was open")
		}

		childLeavesDone(t, pool, engine)
		if !reconcileTerminalChildrenWait(t, pool, engine, "LEGION-208") {
			t.Fatal("reconciliation did not release the retro after its child left")
		}
		if reconcileTerminalChildrenWait(t, pool, engine, "LEGION-208") {
			t.Fatal("a second reconciliation released the same retro")
		}

		assertWalksAt(t, pool, engine, "LEGION-208", phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
		released := issueOf(t, pool, engine, "LEGION-208")
		if released.Status != "retro" || released.ChildrenWait != nil || !record.Accepted(released) {
			t.Fatalf("LEGION-208 after the release has status %q and wait %+v, want accepted in retro with no wait", released.Status, released.ChildrenWait)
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
		if got, want := statusWrites(t, pool, "LEGION-208")[len(statuses):], []record.StatusWrite{record.OrdinaryStatusWrite("retro", "in_progress", "")}; !reflect.DeepEqual(got, want) {
			t.Fatalf("the release queued the status writes %+v, want %+v: retro after awaiting_children", got, want)
		}
		assertTerminalWaitNotice(t, pool, "LEGION-208", phase.Reviewing, "holding the start of retro", heldParentChild)
		if line := logged.String(); !strings.Contains(line, "act=children_done") {
			t.Fatalf("the log of the release = %q, want the act children_done", line)
		}
	})

	t.Run("an admitted child keeps its native terminal input", func(t *testing.T) {
		pool, engine, _ := parent(t, false)
		stepChild(t, pool, heldParentChild, phase.Admitted, nil)

		approveReview(t, pool, engine)

		assertTerminalChildrenWait(t, pool, engine, "LEGION-208", phase.Retro, record.TaskPlace{Kind: record.PlaceRetro}, heldParentChild)
		if ancestor := record.AcceptedAncestor(*issueRecord(t, pool, heldParentChild), treeByKey(t, pool, "LEGION-208")); ancestor != "" {
			t.Fatalf("the accepted ancestor of %s = %q, want none: nothing of the held parent is accepted", heldParentChild, ancestor)
		}
		assertTerminalWaitNotice(t, pool, "LEGION-208", phase.Reviewing, "holding the start of retro", heldParentChild)
		if reconcileTerminalChildrenWait(t, pool, engine, "LEGION-208") {
			t.Fatal("reconciliation released the retro while its admitted child was open")
		}
		if child := issueOf(t, pool, engine, heldParentChild); child.Phase != phase.Admitted || child.Parent == nil || *child.Parent != "LEGION-208" {
			t.Fatalf("child after reconcile = %+v, want admitted beneath its parent", child)
		}
		childLeavesDone(t, pool, engine)
		if !reconcileTerminalChildrenWait(t, pool, engine, "LEGION-208") {
			t.Fatal("the admitted child's leave did not release the saved retro")
		}
		assertWalksAt(t, pool, engine, "LEGION-208", phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
	})

	// The shipped default line still reaches acceptance after review when a child is recorded
	// beneath it but Dispatch's mirror shows no open child. The child's leave starts no retro.
	t.Run("the default line reaches acceptance and the child's leave starts nothing", func(t *testing.T) {
		pool := migratedPool(t)
		engine, logged := loggedEngine()
		seedAt(t, pool, stepRoot(t, pool, phase.Reviewing), phase.Reviewing)
		stepChild(t, pool, heldParentChild, phase.Implementing, nil)

		approveReview(t, pool, engine)

		if got := issueOf(t, pool, engine, "LEGION-208"); got.Phase != phase.Accepting || got.Hold != nil || got.ChildrenWait != nil {
			t.Fatalf("LEGION-208 after the approval stands in %s with hold %+v and wait %+v, want accepting without a wait", got.Phase, got.Hold, got.ChildrenWait)
		}
		childLeavesDone(t, pool, engine)
		if got := issueOf(t, pool, engine, "LEGION-208"); got.Phase != phase.Accepting || got.Hold != nil || got.ChildrenWait != nil {
			t.Fatalf("LEGION-208 after the child's leave stands in %s with hold %+v and wait %+v, want accepting still", got.Phase, got.Hold, got.ChildrenWait)
		}
		if got := startsIn(t, pool, "LEGION-208", claim.RoleImplementer, phase.Retro); len(got) != 0 {
			t.Fatalf("the child's leave wrote the retro's starts %+v, want none", got)
		}
		if notices := noticesOf(t, pool, "LEGION-208", AwaitingChildrenNoticeKind); len(notices) != 0 {
			t.Fatalf("the default line was told %+v, want no awaiting-children notice", notices)
		}
		if line := logged.String(); strings.Contains(line, "children_done") || strings.Contains(line, "waits on its open children") {
			t.Fatalf("the log = %q, want no wait and no release of one", line)
		}
	})
}

// A move back from merging saves the default task's retro start with the merger's reason.
// Closing the first child cannot release it while a second child is still open.
func TestAParentMovedBackOutOfMergingIsToldTheMoveThatHeldIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, _ := loggedEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
	useDefaultPlanSource(t, pool, root.Key, root.Generation)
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

	place := record.TaskPlace{Kind: record.PlaceRetro}
	wait := assertTerminalChildrenWait(t, pool, engine, root.Key, phase.Retro, place, heldParentChild)
	const movedBack = "moved back to retro by the merger: the retro missed a finding"
	if !strings.Contains(wait.Reason, movedBack) {
		t.Fatalf("the saved reason %q does not name %q", wait.Reason, movedBack)
	}
	assertTerminalWaitNotice(t, pool, root.Key, phase.Merging, "holding the start of retro: "+movedBack, heldParentChild)

	seedMirrorChild(t, pool, heldParentNeverReleased, "backlog", root.Key)
	childLeavesDone(t, pool, engine)

	if reconcileTerminalChildrenWait(t, pool, engine, root.Key) {
		t.Fatalf("the retro started while %s was still open", heldParentNeverReleased)
	}
	after := issueOf(t, pool, engine, root.Key)
	if after.Phase != phase.AwaitingChildren || !sameChildrenWait(after.ChildrenWait, wait) {
		t.Fatalf("after its first child left the parent stands in %s with wait %+v, want the original retro start %+v", after.Phase, after.ChildrenWait, wait)
	}
	assertTerminalWaitNotice(t, pool, root.Key, phase.Merging, "holding the start of retro: "+movedBack, heldParentChild)

	mark := lastOutboxID(t, pool)
	closeIssue(t, pool, engine, heldParentNeverReleased, root.Key, "done", 2)
	if !reconcileTerminalChildrenWait(t, pool, engine, root.Key) {
		t.Fatal("the last child's leave did not release the saved retro")
	}
	assertWalksAt(t, pool, engine, root.Key, phase.Retro, place)
	if starts := phaseStartsOf(supervisesSince(t, pool, root.Key, mark), phase.Retro); len(starts) != 1 {
		t.Fatalf("the last child's leave queued %+v, want one new retro start", starts)
	}
}

// The recurring retro of an explicit owner task can start after a merger's move back
// while a child still works. The child stays in that tree; the move does not end it.
func TestAMergerMovesItsExplicitTaskBackToRetroWhileAChildIsOpen(t *testing.T) {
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
	mark := lastOutboxID(t, pool)

	if result := applyFacts(t, pool, engine)("merger-moves-back", intake.BackwardMove{Issue: root.Key, Requester: claim.RoleMerger, To: phase.Retro,
		Reason: "the retro missed a finding"}); result.Refusal != nil {
		t.Fatalf("the merger's move back was refused: %+v", result.Refusal)
	}

	assertWalksAt(t, pool, engine, root.Key, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
	if issue := issueOf(t, pool, engine, root.Key); issue.ChildrenWait != nil {
		t.Fatalf("the explicit task acquired an unbound child: %+v", issue.ChildrenWait)
	}
	if starts := phaseStartsOf(supervisesSince(t, pool, root.Key, mark), phase.Retro); len(starts) != 1 || !strings.Contains(starts[0].Task, "the retro missed a finding") {
		t.Fatalf("retro after the move back = %+v, want one start with the reason for the move", starts)
	}
	if child := issueOf(t, pool, engine, heldParentChild); child.Phase != phase.Implementing || child.Parent == nil || *child.Parent != root.Key {
		t.Fatalf("child after the move back = %+v, want implementing beneath its parent", child)
	}
}

// A default task still waits at its retro when a child opens after sign-off. An owner plan with
// an unbound child does not wait, whether sign-off is before its last step or is the last step.
func TestAParentWhoseSignOffIsNotItsLastStepIsHeldBeforeItsRetro(t *testing.T) {
	t.Parallel()
	t.Run("the approval after the sign-off holds the parent before its retro, and the child's leave starts it", func(t *testing.T) {
		pool := migratedPool(t)
		engine, logged := loggedEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "acceptance:owner", "reviewer")
		useDefaultPlanSource(t, pool, root.Key, root.Generation)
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

		wait := assertTerminalChildrenWait(t, pool, engine, root.Key, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro}, heldParentChild)
		if !wait.Since.Equal(stepClock) {
			t.Fatalf("the retro wait began at %s, want %s", wait.Since, stepClock)
		}
		if got := startsIn(t, pool, root.Key, claim.RoleImplementer, phase.Retro); len(got) != 0 {
			t.Fatalf("the approval wrote the retro's starts %+v, want none", got)
		}
		assertTerminalWaitNotice(t, pool, root.Key, phase.Reviewing, "holding the start of retro", heldParentChild)
		if line := logged.String(); strings.Count(line, "workflow: a parent waits on its open children") != 1 || !strings.Contains(line, heldParentChild) {
			t.Fatalf("the log of the approval = %q, want one wait naming %s", line, heldParentChild)
		}
		if reconcileTerminalChildrenWait(t, pool, engine, root.Key) {
			t.Fatal("reconciliation released the retro while its child was open")
		}

		childLeavesDone(t, pool, engine)
		if !reconcileTerminalChildrenWait(t, pool, engine, root.Key) {
			t.Fatal("the child's leave did not release the saved retro")
		}

		assertWalksAt(t, pool, engine, root.Key, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
		starts := startsIn(t, pool, root.Key, claim.RoleImplementer, phase.Retro)
		if len(starts) != 1 {
			t.Fatalf("the release wrote %d starts of the retro, want one", len(starts))
		}
		if !strings.Contains(starts[0].Task, "Handoff: review version 1") || strings.Contains(starts[0].Task, "Handoff: implement") {
			t.Fatalf("the retro's start = %+v, want it told Handoff: review version 1 and no Handoff: implement", starts[0])
		}
		assertTerminalWaitNotice(t, pool, root.Key, phase.Reviewing, "holding the start of retro", heldParentChild)
		if issue := issueOf(t, pool, engine, root.Key); issue.ChildrenWait != nil || !record.Accepted(issue) {
			t.Fatalf("after release %s has wait %+v, want accepted without a wait", root.Key, issue.ChildrenWait)
		}
		if line := logged.String(); !strings.Contains(line, "act=children_done") {
			t.Fatalf("the log of the release = %q, want the act children_done", line)
		}
	})

	t.Run("control: the same plan with no child beneath moves into its retro at the approval with no hold", func(t *testing.T) {
		pool := migratedPool(t)
		engine := engineRunningByDefault(t, "implementer", "acceptance:owner", "reviewer")
		root := stepRoot(t, pool, phase.Admitted)
		firstStep(t, pool, engine, root.Key)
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
		if notices := noticesOf(t, pool, root.Key, AwaitingChildrenNoticeKind); len(notices) != 0 {
			t.Fatalf("the approval told %+v, want no child-wait notice", notices)
		}
	})

	for _, tc := range []struct {
		name  string
		child bool
	}{
		{name: "control: no child"},
		{name: "an explicit plan signs off and starts its retro without waiting for an unbound child", child: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine, logged := loggedEngine()
			root := stepRoot(t, pool, phase.Admitted)
			seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "acceptance:owner", "reviewer")
			move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			walksTodaysLine(t, pool, root.Key, root.Generation)
			reportsHandoff(t, pool, engine, root.Key, claim.RoleImplementer, 3)
			move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
			if tc.child {
				stepChild(t, pool, heldParentChild, phase.Implementing, nil)
				seedMirrorChild(t, pool, heldParentNeverReleased, "backlog", root.Key)
			}
			if result := signsOff(t, pool, engine, root.Key); result.Refusal != nil {
				t.Fatalf("the sign-off was refused: %+v", result.Refusal)
			}
			assertWalksAt(t, pool, engine, root.Key, phase.Reviewing, record.TaskPlace{Kind: record.PlaceStep, Position: 3})

			approveReview(t, pool, engine)

			assertWalksAt(t, pool, engine, root.Key, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
			starts := startsIn(t, pool, root.Key, claim.RoleImplementer, phase.Retro)
			if len(starts) != 1 || !strings.Contains(starts[0].Task, "Handoff: review version 1") || strings.Contains(starts[0].Task, "Handoff: implement") {
				t.Fatalf("the approval queued %+v, want one retro carrying only the review report", starts)
			}
			if issue := issueOf(t, pool, engine, root.Key); issue.ChildrenWait != nil || !record.Accepted(issue) {
				t.Fatalf("after the approval %s has wait %+v, want accepted without a wait", root.Key, issue.ChildrenWait)
			}
			if notices := noticesOf(t, pool, root.Key, AwaitingChildrenNoticeKind); len(notices) != 0 {
				t.Fatalf("the approval told %+v, want no awaiting-children notice", notices)
			}
			if line := logged.String(); strings.Contains(line, "held before its retro") || strings.Contains(line, "waits on its open children") {
				t.Fatalf("the log = %q, want no hold or wait", line)
			}
		})
	}

	t.Run("an explicit plan's final sign-off starts the retro while an unbound child is open", func(t *testing.T) {
		pool := migratedPool(t)
		engine, logged := loggedEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer", "acceptance:owner")
		move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		walksTodaysLine(t, pool, root.Key, root.Generation)
		move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
		approveReview(t, pool, engine)
		assertWalksAt(t, pool, engine, root.Key, phase.Accepting, record.TaskPlace{Kind: record.PlaceStep, Position: 3})
		seedMirrorChild(t, pool, heldParentNeverReleased, "backlog", root.Key)

		if result := signsOff(t, pool, engine, root.Key); result.Refusal != nil {
			t.Fatalf("the sign-off was refused: %+v", result.Refusal)
		}

		assertWalksAt(t, pool, engine, root.Key, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
		if got := startsIn(t, pool, root.Key, claim.RoleImplementer, phase.Retro); len(got) != 1 {
			t.Fatalf("the sign-off wrote %d starts of the retro, want one", len(got))
		}
		if issue := issueOf(t, pool, engine, root.Key); issue.ChildrenWait != nil || !record.Accepted(issue) {
			t.Fatalf("after sign-off %s has wait %+v, want accepted without a wait", root.Key, issue.ChildrenWait)
		}
		if notices := noticesOf(t, pool, root.Key, AwaitingChildrenNoticeKind); len(notices) != 0 {
			t.Fatalf("the sign-off told %+v, want no awaiting-children notice", notices)
		}
		if line := logged.String(); strings.Contains(line, "held before its retro") || strings.Contains(line, "waits on its open children") {
			t.Fatalf("the log = %q, want no hold or wait", line)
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
	engine := withDeployment(engineRunningByDefault(t, "implementer", "checker"))
	root := stepRoot(t, pool, phase.Admitted)
	firstStep(t, pool, engine, root.Key)
	walksTodaysLine(t, pool, root.Key, root.Generation)
	stepReports(t, pool, engine, root.Key, claim.RoleImplementer, "built", "impl-1")
	assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(2))
	stepChild(t, pool, heldParentChild, phase.Implementing, nil)
	const sha = "0123456789abcdef0123456789abcdef01234567"
	run := roleEntryOf(t, pool, engine, root.Key, "checker")
	if run.Entry.Entry == 0 || run.Claim == "" {
		t.Fatalf("premise: no checker run: %+v", run)
	}

	mustTake(t, "the final check", complete(t, pool, engine, "checker-passed", intake.HandoffComplete{
		Issue: root.Key, Generation: root.Generation, Role: "checker", Claim: run.Claim,
		Commit: sha, Verdict: "pass", Summary: "All clear.", HandoffRecord: "checker-report", HandoffVersion: 1,
	}))
	assertTerminalChildrenWait(t, pool, engine, root.Key, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro}, heldParentChild)
	if reconcileTerminalChildrenWait(t, pool, engine, root.Key) {
		t.Fatal("reconciliation released the retro while its child was open")
	}

	childLeavesDone(t, pool, engine)
	if !reconcileTerminalChildrenWait(t, pool, engine, root.Key) {
		t.Fatal("the child's leave did not release the saved retro")
	}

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

// Approval can end the review before its report arrives. A terminal child wait defers the
// retro, but the reviewer's first report still belongs to its ended step. A second report
// must not replace it or move the wait.
func TestAReviewersReportAfterItsApprovalHeldAParentForItsChildrenIsTaken(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, _ := loggedEngine()
	root := stepRoot(t, pool, phase.Admitted)
	rootPR := recordedPR(t, pool, root.Key)
	rootPR.HeadSHA = headOne
	seedPR(t, pool, rootPR)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
	useDefaultPlanSource(t, pool, root.Key, root.Generation)
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	walksTodaysLine(t, pool, root.Key, root.Generation)
	move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	stepChild(t, pool, heldParentChild, phase.Implementing, nil)
	seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
	// The review event approves the round before the reviewer reports: its row has no report yet.
	task := taskOf(t, pool, engine, root.Key)
	run := taskRoleRun(t, pool, engine, root.Key, task.Task, claim.RoleReviewer)
	engine.cfg.Clock = func() time.Time { return run.StartedAt.Add(time.Second) }
	pr := recordedPR(t, pool, root.Key)
	applyRefusingNothing(t, pool, engine,
		intake.PullRequestMergeability{Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA,
			Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean, HeadChecks: record.HeadChecksConcluded},
		intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number, ID: run.Ref.Starts(), State: "approved",
			CommitID: pr.HeadSHA, HeadSHA: pr.HeadSHA, Author: engine.cfg.ReviewAppLogin, SubmittedAt: engine.now(),
			Body: "approved", Submitted: submittedAt(reviewClaim, pr.HeadSHA, run.Entry.Entry)})
	finishRetroWalkAncestry(t, pool, engine, root.Key, task.Task)
	wait := assertTerminalChildrenWait(t, pool, engine, root.Key, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro}, heldParentChild)
	if !wait.Since.After(run.StartedAt) {
		t.Fatalf("the wait began at %s, want it after the review started at %s", wait.Since, run.StartedAt)
	}
	if reconcileTerminalChildrenWait(t, pool, engine, root.Key) {
		t.Fatal("reconciliation released the retro while its child was open")
	}
	report := intake.HandoffComplete{Generation: run.Ref.Generation(), Issue: root.Key, Task: task.Task, Role: claim.RoleReviewer, Claim: reviewClaim,
		Entry: run.Entry.Entry, Summary: "approved",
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
	after := assertTerminalChildrenWait(t, pool, engine, root.Key, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro}, heldParentChild)
	if !sameChildrenWait(after, wait) {
		t.Fatalf("the first late report changed the saved retro from %+v to %+v", wait, after)
	}

	again := report
	again.HandoffRecord = "review-again"
	want := &intake.Refusal{Status: 409, Code: "HANDOFF_NOT_CURRENT_PHASE",
		Message: fmt.Sprintf("the reviewer does not run phase awaiting_children of %s; this completion changed nothing", root.Key)}
	if result := complete(t, pool, engine, "the reviewer's second report", again); !reflect.DeepEqual(result.Refusal, want) {
		t.Fatalf("the reviewer's second report = %+v, want %+v", result.Refusal, want)
	}
	if row := roleRowOf(t, pool, engine, root.Key, claim.RoleReviewer); row.HandoffRecord != report.HandoffRecord {
		t.Fatalf("the refused report replaced the first handoff: %+v", row)
	}
	childLeavesDone(t, pool, engine)
	if !reconcileTerminalChildrenWait(t, pool, engine, root.Key) {
		t.Fatal("the child's leave did not release the saved retro")
	}
	if starts := startsIn(t, pool, root.Key, claim.RoleImplementer, phase.Retro); len(starts) != 1 || !strings.Contains(starts[0].Task, report.Commit) {
		t.Fatalf("released retro starts = %+v, want the one carrying the late reviewer's commit %q", starts, report.Commit)
	}
}

// checkerParent passes the last step of a default task, either on the serial retro line or
// the line that runs the retro beside the merge.
func checkerParent(t *testing.T, child, todaysLine bool) (*pgxpool.Pool, *Engine) {
	t.Helper()
	pool := migratedPool(t)
	engine := deploymentEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "checker")
	useDefaultPlanSource(t, pool, root.Key, root.Generation)
	if _, err := pool.Exec(t.Context(), "update plan_steps set type = 'testing' where issue = $1 and task = 'a' and position = 2", root.Key); err != nil {
		t.Fatalf("store the type of the checker: %v", err)
	}
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	if todaysLine {
		walksTodaysLine(t, pool, root.Key, root.Generation)
	}
	stepReports(t, pool, engine, root.Key, claim.RoleImplementer, "built", "impl-1")
	assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(2))
	if child {
		stepChild(t, pool, heldParentChild, phase.Implementing, nil)
	}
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
	assertTerminalChildrenWait(t, pool, engine, "LEGION-208", phase.Retro, record.TaskPlace{Kind: record.PlaceRetro}, heldParentChild)
	if reconcileTerminalChildrenWait(t, pool, engine, "LEGION-208") {
		t.Fatal("reconciliation released the retro while its child was open")
	}
	childLeavesDone(t, pool, engine)
	if !reconcileTerminalChildrenWait(t, pool, engine, "LEGION-208") {
		t.Fatal("the child's leave did not release the saved retro")
	}
	assertWalksAt(t, pool, engine, "LEGION-208", phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
	starts := startsIn(t, pool, "LEGION-208", claim.RoleImplementer, phase.Retro)
	if len(starts) != 1 || !strings.Contains(starts[0].Task, says) {
		t.Fatalf("the held retro's starts = %+v, want one whose task says %q", starts, says)
	}
	if starts[0].Task != control[0].Task {
		t.Fatalf("the held retro's task = %q, want the task the pass into the retro starts it with: %q", starts[0].Task, control[0].Task)
	}
}

// On the line that runs the retro beside the merge, the same wait saves the merge start.
// Release starts both workers: the merger gets the checker's report and the retro gets the
// task's steps without the report, exactly as in the run with no child.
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
	assertTerminalChildrenWait(t, pool, engine, "LEGION-208", phase.Merging, record.TaskPlace{Kind: record.PlaceMerge}, heldParentChild)
	if reconcileTerminalChildrenWait(t, pool, engine, "LEGION-208") {
		t.Fatal("reconciliation started the merge while the child was open")
	}
	if supervises := supervisesSince(t, pool, "LEGION-208", 0); len(phaseStartsOf(supervises, phase.Merging)) != 0 || len(retroStartsOf(supervises)) != 0 {
		t.Fatalf("the hold wrote the supervise rows %+v, want no start of the merger and none of the retro", supervises)
	}
	childLeavesDone(t, pool, engine)
	if !reconcileTerminalChildrenWait(t, pool, engine, "LEGION-208") {
		t.Fatal("the child's leave did not release the saved merge")
	}
	assertWalksAt(t, pool, engine, "LEGION-208", phase.Merging, record.TaskPlace{Kind: record.PlaceMerge})
	merger, retro := started(t, pool, "the held parent's release")
	if merger.Task != controlMerger.Task {
		t.Fatalf("the held merger's task = %q, want the task the pass into merging starts it with: %q", merger.Task, controlMerger.Task)
	}
	if retro.Task != controlRetro.Task {
		t.Fatalf("the held parent's retro's task = %q, want the task the pass into merging gives it: %q", retro.Task, controlRetro.Task)
	}
}
