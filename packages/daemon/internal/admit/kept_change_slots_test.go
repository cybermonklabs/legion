package admit

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// ksBlockers hold the admission's two slots (quiet(t, 2)) while the root's todo applies, so the
// root waits in the line rather than being promoted at once.
var ksBlockers = []string{"LEGION-750", "LEGION-751"}

// An unanswered check keeps the child in verifying until the tick can act on its request.
func ksParkedTree(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	root := mnwIssue(mnwRoot, mnwRoot, nil, phase.Done, "backlog", 1)
	putIssue(t, pool, root)
	mnwSnapshot(t, pool, mnwRoot)
	mnwGate(t, pool, mnwRoot)
	seedLifecycle(t, pool, mnwRoot)
	inTx(t, pool, func(tx pgx.Tx) {
		reserved, err := treelifecycle.ReserveCleanup(context.Background(), tx, "legion", mnwRoot, treelifecycle.AuthorityWorkflow)
		if err != nil {
			t.Fatalf("reserve the cleanup of %s's tree: %v", mnwRoot, err)
		}
		if err := treelifecycle.ConfirmCleanup(context.Background(), tx, "legion", mnwRoot, reserved.Epoch); err != nil {
			t.Fatalf("confirm the cleanup of %s's tree: %v", mnwRoot, err)
		}
	})
	putClaimRow(t, pool, mnwRoot, mnwRoot, "", claim.RoleArchitect, 1, "retired")
	child := mnwIssue(mnwChild, mnwRoot, new(mnwRoot), phase.Verifying, "testing", 1)
	child.HandedOver = false
	putIssue(t, pool, child)
	putClaimRow(t, pool, mnwRoot, mnwChild, "", claim.RoleArchitect, 1, "retired")
	putClaimRow(t, pool, mnwRoot, mnwChild, "", claim.RoleReviewer, 1, "retired")
	mnwSnapshot(t, pool, mnwChild)
	seedOwnersPlan(t, pool, mnwChild, mnwRoot, 1, record.PlanTask{State: record.TaskDone, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}})
	rcRead(t, pool, admission, mnwChild, 1, -time.Hour, dispatch.CheckBlock{BlockID: "c-after", ArtifactID: "verification-" + mnwChild,
		When:         dispatch.CheckAfterMerge,
		ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: mnwMerged.SHA}},
		PassStands:   dispatch.PassStands{Answer: dispatch.PassStandsNo, Reason: dispatch.PassStandsReasonNoResult}})
	if got := issue(t, pool, mnwChild); got.Phase != phase.Verifying || got.Generation != 1 || got.NextChange != 0 {
		t.Fatalf("%s after the read of its checks = %s at generation %d with change %d, want it waiting in verifying at generation 1",
			mnwChild, got.Phase, got.Generation, got.NextChange)
	}
}

func ksTree(t *testing.T, pool *pgxpool.Pool, admission *Admission) (live bool) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		store := record.NewStore()
		root, err := store.Issue(context.Background(), tx, mnwRoot)
		if err != nil || root == nil {
			t.Fatalf("read %s: %v (%v)", mnwRoot, root, err)
		}
		if live, err = record.TreeLive(context.Background(), store, tx, *root, admission.engine.GatedSteps()); err != nil {
			t.Fatalf("read whether the tree of %s is live: %v", mnwRoot, err)
		}
	})
	return live
}

// ksTick is the controller's tick through the daemon's whole chain (Handlers): the workflow's
// status repair, whose judge of each issue in verifying (workflow's judgeEachOnChecks) reaches
// startChangeIfDue, and then admission's pass, which promotes from the waiting line.
func ksTick(t *testing.T, pool *pgxpool.Pool, admission *Admission, id string) {
	t.Helper()
	if _, err := applyRankedFact(t, context.Background(), pool, "controller", id, intake.ControllerTick{},
		Handlers(record.NewStore(), testProject, admission.engine, admission)...); err != nil {
		t.Fatalf("ApplyFact %s: %v", id, err)
	}
}

// ksOutboxMark is the newest outbox row's id, 0 for an empty outbox: ksStarts reads the rows after it.
func ksOutboxMark(t *testing.T, pool *pgxpool.Pool) int64 {
	t.Helper()
	var mark int64
	if err := pool.QueryRow(context.Background(), `select coalesce(max(id), 0) from outbox`).Scan(&mark); err != nil {
		t.Fatalf("read the newest outbox row: %v", err)
	}
	return mark
}

// ksStart is one supervise start the outbox holds, with the issue it is queued on.
type ksStart struct {
	issue string
	start record.SuperviseRequest
}

// ksStarts is every supervise start queued on mnwRoot or mnwChild after the outbox row mark: the
// rows the outbox runs to launch or wake an agent of an issue, a role's task-less start and an
// architect's start on the root among them (effects leaves the first out). No outbox runs in these
// tests, so a start queued stands.
func ksStarts(t *testing.T, pool *pgxpool.Pool, mark int64) []ksStart {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select id, kind, issue, payload from outbox
		where id > $1 and kind = $2 and issue = any($3) order by id`,
		mark, string(record.OutboxKindSupervise), []string{mnwRoot, mnwChild})
	if err != nil {
		t.Fatalf("read the supervise rows of %s's tree: %v", mnwRoot, err)
	}
	defer rows.Close()
	var got []ksStart
	for rows.Next() {
		var row record.OutboxRow
		if err := rows.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
			t.Fatalf("scan a supervise row of %s's tree: %v", mnwRoot, err)
		}
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			t.Fatalf("decode supervise row %d of %s: %v", row.ID, row.Issue, err)
		}
		if start, ok := payload.(record.SuperviseRequest); ok && start.Op == "start" {
			got = append(got, ksStart{issue: row.Issue, start: start})
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the supervise rows of %s's tree: %v", mnwRoot, err)
	}
	return got
}

// ksDescribe is starts as a log reads them: each start's issue, role, phase and slot mark.
func ksDescribe(starts []ksStart) []string {
	described := make([]string, 0, len(starts))
	for _, s := range starts {
		described = append(described, fmt.Sprintf("%s %s phase %q needsSlot %t", s.issue, s.start.Role, s.start.Phase, s.start.NeedsSlot))
	}
	return described
}

func ksStartedNoAgent(t *testing.T, pool *pgxpool.Pool, admission *Admission, mark int64, when string) {
	t.Helper()
	got := issue(t, pool, mnwChild)
	requests := mnwRequests(t, pool, mnwChild)
	live := ksTree(t, pool, admission)
	slot := holdsSlot(t, pool, mnwChild)
	starts := ksStarts(t, pool, mark)
	t.Logf("%s: %s in %s (%s, own state %s) at generation %d, change %d; requests %+v; tree live %t; slot %t, starts %v",
		when, mnwChild, got.Phase, got.Status, got.OwnState, got.Generation, got.NextChange, requests, live, slot, ksDescribe(starts))
	if got.Generation != 2 || got.NextChange != 2 || got.Tree != mnwRoot {
		t.Fatalf("%s: %s = generation %d with change %d in tree %s, want its next change open at generation 2 in %s", when, mnwChild,
			got.Generation, got.NextChange, got.Tree, mnwRoot)
	}
	if len(requests) != 1 || requests[0].role != claim.RoleController || requests[0].carriedBy != 2 {
		t.Fatalf("%s: the requests of %s = %+v, want the controller's carried by generation 2", when, mnwChild, requests)
	}
	if live {
		t.Fatalf("%s: the tree of %s is live, want it stopped", when, mnwRoot)
	}
	if got.Phase != phase.Admitted || slot || len(starts) != 0 {
		t.Fatalf("%s: %s stands in %s and holds a slot %t, and the outbox holds starts %v; want it at admitted with no slot and no "+
			"start on its tree while the tree is not live", when, mnwChild, got.Phase, slot, ksDescribe(starts))
	}
}

// Free both slots before the tick so a full cap cannot explain why the stopped tree queues no
// worker. The same child must start on a slot after the root gets its label back.
func TestAKeptChildChangeTheTickStartsInATreeThatIsNotLiveRunsNoAgentOutsideASlot(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 2)
	for _, blocker := range ksBlockers {
		seedSlotted(t, pool, blocker, "A")
	}
	ksParkedTree(t, pool, admission)
	if ksTree(t, pool, admission) {
		t.Fatalf("the parked tree of %s is live, want it stopped", mnwRoot)
	}
	mark := ksOutboxMark(t, pool)

	keep := mnwMove(mnwChild, mnwRoot, "todo", mnwSeq+1, "controller")
	keep.HandedOver = false
	mnwMoves(t, pool, admission, keep)
	if requests := mnwRequests(t, pool, mnwChild); len(requests) != 1 || requests[0].role != claim.RoleController || requests[0].carriedBy != 0 {
		t.Fatalf("the requests of %s after the controller's todo = %+v, want its one request kept, carried by no change", mnwChild, requests)
	}
	unlabelled := mnwMove(mnwRoot, "", "todo", mnwSeq+2, "person")
	unlabelled.HandedOver = false
	mnwMoves(t, pool, admission, mnwMove(mnwRoot, "", "todo", mnwSeq+1, "person"), unlabelled)
	for i, blocker := range ksBlockers {
		mnwMoves(t, pool, admission, mnwMove(blocker, "", "done", int64(i+1), "person"))
	}
	root := issue(t, pool, mnwRoot)
	live := ksTree(t, pool, admission)
	t.Logf("before the tick: %s at generation %d, change %d, labelled %t, slot %t; tree live %t; slots %+v", mnwRoot,
		root.Generation, root.NextChange, root.HandedOver, holdsSlot(t, pool, mnwRoot), live, slots(t, pool))
	if root.Generation != 2 || root.NextChange != 2 || root.HandedOver || live || len(slots(t, pool)) != 0 {
		t.Fatalf("%s before the tick = generation %d, change %d, labelled %t; tree live %t; slots %+v; want its next change "+
			"waiting unlabelled, its tree stopped, and both slots free", mnwRoot, root.Generation, root.NextChange,
			root.HandedOver, live, slots(t, pool))
	}
	if got := issue(t, pool, mnwChild); got.Phase != phase.Verifying || got.Generation != 1 {
		t.Fatalf("%s before the tick = %s at generation %d, want it still kept in verifying at generation 1", mnwChild, got.Phase, got.Generation)
	}
	if starts := ksStarts(t, pool, mark); len(starts) != 0 {
		t.Fatalf("starts on the tree of %s before the tick = %v, want none", mnwRoot, ksDescribe(starts))
	}

	ksTick(t, pool, admission, "ks-tick-1")
	ksStartedNoAgent(t, pool, admission, mark, "after the tick that starts the change")
	ksTick(t, pool, admission, "ks-tick-2")
	ksStartedNoAgent(t, pool, admission, mark, "after the next tick")

	mnwMoves(t, pool, admission, mnwMove(mnwRoot, "", "todo", mnwSeq+3, "person"))
	ksTick(t, pool, admission, "ks-tick-3")
	got := issue(t, pool, mnwChild)
	live = ksTree(t, pool, admission)
	slot := holdsSlot(t, pool, mnwChild)
	starts := ksStarts(t, pool, mark)
	t.Logf("after the label comes back and the next tick: %s in %s (%s) at generation %d, change %d; tree live %t; slot %t, starts %v",
		mnwChild, got.Phase, got.Status, got.Generation, got.NextChange, live, slot, ksDescribe(starts))
	worker := slices.ContainsFunc(starts, func(s ksStart) bool {
		return s.issue == mnwChild && s.start.Phase == got.Phase && s.start.Task != "" && s.start.NeedsSlot
	})
	// An architect takes no slot in any tree; every other start on the child is its phase worker's,
	// waiting for the child's slot, and none comes back from a claim the child kept (the member
	// return passes over a member at admitted).
	stray := slices.ContainsFunc(starts, func(s ksStart) bool {
		return s.issue == mnwChild && s.start.Role != claim.RoleArchitect && (s.start.Task == "" || !s.start.NeedsSlot)
	})
	rootStart := slices.ContainsFunc(starts, func(s ksStart) bool { return s.issue == mnwRoot })
	if !live || !rootStart {
		t.Fatalf("the tree of %s once its label is back is live %t, with starts %v; want it live and its promotion to start %s",
			mnwRoot, live, ksDescribe(starts), mnwRoot)
	}
	if got.Generation != 2 || got.Phase == phase.Admitted || !slot || !worker || stray {
		t.Fatalf("%s once its tree runs = %s at generation %d, holding a slot %t, starts %v; want its first phase started on a slot, its "+
			"worker's start waiting for that slot, and no other start but an architect's", mnwChild, got.Phase, got.Generation, slot,
			ksDescribe(starts))
	}
}
