package workflow

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// heldParentChild is a child of LEGION-208 in the workflow beneath it.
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

// A merger's move back out of merging into the retro starts the retro at once while a child of
// the parent still works: no hold and no wait on the children stands before a retro. The child
// stays beneath its parent; the move does not end it.
func TestAMergerMovesItsTaskBackToRetroWhileAChildIsOpen(t *testing.T) {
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
	if issue := issueOf(t, pool, engine, root.Key); issue.Hold != nil || issue.ChildrenWait != nil {
		t.Fatalf("the parent after the move back holds %+v and waits %+v, want neither", issue.Hold, issue.ChildrenWait)
	}
	if starts := phaseStartsOf(supervisesSince(t, pool, root.Key, mark), phase.Retro); len(starts) != 1 || !strings.Contains(starts[0].Task, "the retro missed a finding") {
		t.Fatalf("retro after the move back = %+v, want one start with the reason for the move", starts)
	}
	if child := issueOf(t, pool, engine, heldParentChild); child.Phase != phase.Implementing || child.Parent == nil || *child.Parent != root.Key {
		t.Fatalf("child after the move back = %+v, want implementing beneath its parent", child)
	}
}
