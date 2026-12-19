package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A next change of a closed issue whose work merged opens, and the owner gives it a plan of one
// task a (implementer, reviewer), which merges; a stands in implementing. The change's last reported
// defect is withdrawn and a fresh read of the checks passes, so the change ends with no pull request
// of its own (endChange): a is done where it stood, its passed head empty, and the issue stands in
// verifying with no change open. The owner then gives a version that keeps a and adds x, which needs
// a (x is the version's new sink). That version must start no work on the ended change: it is
// refused, or x stays waiting with no join and no start. The fault it catches is a task started
// after its issue's tasks ended, whose join reads its need's empty head (ProgressProof's FactNext,
// infra-6532/progress-b's scratch/FactNext/AfterEndTasks.md, section D).
func TestAVersionAfterANextChangeEndedStartsNoTask(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	mergedRoot(t, rig)
	defect := rig.seedDefect(waitRoot, "The page is blank after a save.")
	rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	rig.started(waitRoot, changeGeneration, 1)
	changeInImplementing(t, rig)
	rig.ranOut(waitRoot, "close_read")
	rig.readOfAnotherMerge()
	rig.withdraw(waitRoot, defect, "same as the merged fix")
	if reads := issueOutboxOf(t, rig.pool, waitRoot, "close_read"); len(reads) == 1 && !reads[0].nextAt.After(rig.now) {
		rig.ranOut(waitRoot, "close_read")
		rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	}
	ended := rig.issue(waitRoot)
	a := tasksOf(t, rig.pool, rig.engine, waitRoot)["a"]
	t.Logf("after the change ended: %s stands in %s with status %s at generation %d, change %d open; a = state %s, place %+v, passed head %q",
		waitRoot, ended.Phase, ended.Status, ended.Generation, ended.NextChange, a.State, a.Place, a.PassedHead)
	if ended.Phase != phase.Verifying || ended.NextChange != 0 || ended.Generation != changeGeneration || a.State != record.TaskDone {
		t.Fatalf("the change did not end as endChange ends it: %s in %s at generation %d with change %d open, a %s",
			waitRoot, ended.Phase, ended.Generation, ended.NextChange, a.State)
	}
	joinsBefore := len(issueOutboxOf(t, rig.pool, waitRoot, string(record.OutboxKindTaskBranch)))

	x := givenTask(t, "Do x.", "implementer")
	x.ID, x.Needs = "x", []string{"a"}
	result := rig.fact(ownersPlan(t, waitRoot, changeGeneration, 2, givenTask(t, "Fix the widget.", "implementer", "reviewer"), x))
	after := rig.issue(waitRoot)
	got, held := tasksOf(t, rig.pool, rig.engine, waitRoot)["x"]
	var joins []record.TaskBranch
	for _, row := range issueOutboxOf(t, rig.pool, waitRoot, string(record.OutboxKindTaskBranch))[joinsBefore:] {
		payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: row.id, Kind: record.OutboxKindTaskBranch, Issue: waitRoot, Payload: row.payload})
		if err != nil {
			t.Fatal(err)
		}
		if join := payload.(record.TaskBranch); join.Task == "x" {
			joins = append(joins, join)
			t.Logf("x's join queued: %+v", join)
		}
	}
	starts := 0
	for _, start := range superviseRowsOf(t, rig.pool, waitRoot, "start") {
		if start.PlanTask == "x" {
			starts++
		}
	}
	t.Logf("after the version: refusal %+v (unspent %t); %s in %s with status %s; x held %t = state %s, place %+v, wait %q; joins of x %d, starts of x %d",
		result.Refusal, result.Unspent, waitRoot, after.Phase, after.Status, held, got.State, got.Place, got.StepWait, len(joins), starts)
	if result.Refusal == nil && held && (got.State != record.TaskWaiting || len(joins) > 0 || starts > 0) {
		t.Fatalf("a version over the ended change started x (state %s, place %+v, wait %q) with %d joins and %d starts: x's join reads a's head %q",
			got.State, got.Place, got.StepWait, len(joins), starts, a.PassedHead)
	}
}
