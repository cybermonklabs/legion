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
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

var ksBlockers = []string{"LEGION-750", "LEGION-751"}

func ksParkedTree(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	root := mnwIssue(mnwRoot, mnwRoot, nil, phase.Done, "backlog", 1)
	root.LingerUntil = new(fixedNow.Add(-time.Hour))
	putIssue(t, pool, root)
	mnwSnapshot(t, pool, mnwRoot)
	mnwGate(t, pool, mnwRoot)
	seedLifecycle(t, pool, mnwRoot)
	if err := store.TransactScoped(context.Background(), testpg.ForProject(pool), "the parked tree's cleanup", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		reserved, err := treelifecycle.ReserveCleanup(ctx, tx, "legion", mnwRoot, treelifecycle.AuthorityWorkflow)
		if err != nil {
			return fmt.Errorf("reserve the cleanup of %s's tree: %w", mnwRoot, err)
		}
		if err := treelifecycle.ConfirmCleanup(ctx, tx, "legion", mnwRoot, reserved.Epoch); err != nil {
			return fmt.Errorf("confirm the cleanup of %s's tree: %w", mnwRoot, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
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

func ksTree(t *testing.T, pool *pgxpool.Pool, admission *Admission) (live, lingers bool) {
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
		lingers = root.Lingers()
	})
	return live, lingers
}

func ksTick(t *testing.T, pool *pgxpool.Pool, admission *Admission, id string) {
	t.Helper()
	if _, err := applyRankedFact(t, context.Background(), pool, "controller", id, intake.ControllerTick{},
		Handlers(record.NewStore(), testProject, admission.engine, admission)...); err != nil {
		t.Fatalf("ApplyFact %s: %v", id, err)
	}
}

func ksOutboxMark(t *testing.T, pool *pgxpool.Pool) int64 {
	t.Helper()
	var mark int64
	if err := pool.QueryRow(context.Background(), `select coalesce(max(id), 0) from outbox`).Scan(&mark); err != nil {
		t.Fatalf("read the newest outbox row: %v", err)
	}
	return mark
}

type ksStart struct {
	issue string
	start record.SuperviseRequest
}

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
	live, lingers := ksTree(t, pool, admission)
	slot := holdsSlot(t, pool, mnwChild)
	starts := ksStarts(t, pool, mark)
	t.Logf("%s: %s in %s (%s, own state %s) at generation %d, change %d; requests %+v; tree live %t, lingers %t; slot %t, starts %v",
		when, mnwChild, got.Phase, got.Status, got.OwnState, got.Generation, got.NextChange, requests, live, lingers, slot, ksDescribe(starts))
	if got.Generation != 2 || got.NextChange != 2 || got.Tree != mnwRoot {
		t.Fatalf("%s: %s = generation %d with change %d in tree %s, want its next change open at generation 2 in %s", when, mnwChild,
			got.Generation, got.NextChange, got.Tree, mnwRoot)
	}
	if len(requests) != 1 || requests[0].role != claim.RoleController || requests[0].carriedBy != 2 {
		t.Fatalf("%s: the requests of %s = %+v, want the controller's carried by generation 2", when, mnwChild, requests)
	}
	if live || lingers {
		t.Fatalf("%s: the tree of %s is live %t, lingers %t; want it neither", when, mnwRoot, live, lingers)
	}
	if got.Phase != phase.Admitted || slot || len(starts) != 0 {
		t.Fatalf("%s: %s stands in %s and holds a slot %t, and the outbox holds starts %v; want it at admitted with no slot and no "+
			"start on its tree while the tree is not live", when, mnwChild, got.Phase, slot, ksDescribe(starts))
	}
}

// The controller's tick starts a kept request's change on a child in verifying while the child's
// tree is not live and its root does not linger; no agent starts on that tree while it is not
// live, and the child's phase worker starts only on the child's slot. After the person takes the
// label off the root that waits for its slot, the blockers close and free both slots; nothing up to
// here queues a start on the root or the child. The tick's judge (workflow's judgeEachOnChecks,
// startChangeIfDue and StartNextChange) opens generation 2 carrying the request and leaves the
// child at admitted. The same tick's admission pass, and the pass of the next tick, give it no slot
// and queue no start on the root or the child, although a slot is free, since a first phase is
// offered only in a tree that runs (record.Waiting). The control reads the same things: the label
// comes back, the tree is live, the root's promotion queues a start on the root, and by the next
// tick the child holds a slot, has started its first phase (the tree's design gate stands
// approved), and the outbox holds the start of that phase's worker, waiting for the slot
// (record.SuperviseRequest.NeedsSlot).
func TestAKeptChildChangeTheTickStartsInATreeThatIsNotLiveRunsNoAgentOutsideASlot(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 2)
	for _, blocker := range ksBlockers {
		seedSlotted(t, pool, blocker, "A")
	}
	ksParkedTree(t, pool, admission)
	if live, lingers := ksTree(t, pool, admission); live || !lingers {
		t.Fatalf("the parked tree of %s is live %t, lingers %t; want it lingering and not live", mnwRoot, live, lingers)
	}
	mark := ksOutboxMark(t, pool)

	keep := mnwMove(mnwChild, mnwRoot, "todo", mnwSeq+1, "controller")
	keep.HandedOver = false
	mnwMoves(t, pool, admission, keep)
	if requests := mnwRequests(t, pool, mnwChild); len(requests) != 1 || requests[0].role != claim.RoleController || requests[0].carriedBy != 0 {
		t.Fatalf("the requests of %s after the controller's todo = %+v, want its one request kept, carried by no change", mnwChild, requests)
	}
	ksTick(t, pool, admission, "ks-tick-0")
	if got, requests := issue(t, pool, mnwChild), mnwRequests(t, pool, mnwChild); got.Phase != phase.Verifying || got.Generation != 1 ||
		got.NextChange != 0 || len(requests) != 1 || requests[0].carriedBy != 0 {
		t.Fatalf("%s after a tick while its root lingers = %s at generation %d with change %d, requests %+v; want it kept in verifying "+
			"at generation 1, its request carried by no change", mnwChild, got.Phase, got.Generation, got.NextChange, requests)
	}

	unlabelled := mnwMove(mnwRoot, "", "todo", mnwSeq+2, "person")
	unlabelled.HandedOver = false
	mnwMoves(t, pool, admission, mnwMove(mnwRoot, "", "todo", mnwSeq+1, "person"), unlabelled)
	for i, blocker := range ksBlockers {
		mnwMoves(t, pool, admission, mnwMove(blocker, "", "done", int64(i+1), "person"))
	}
	root := issue(t, pool, mnwRoot)
	live, lingers := ksTree(t, pool, admission)
	t.Logf("before the tick: %s at generation %d, change %d, labelled %t, slot %t; tree live %t, lingers %t; slots %+v", mnwRoot,
		root.Generation, root.NextChange, root.HandedOver, holdsSlot(t, pool, mnwRoot), live, lingers, slots(t, pool))
	if root.Generation != 2 || root.NextChange != 2 || root.HandedOver || live || lingers || len(slots(t, pool)) != 0 {
		t.Fatalf("%s before the tick = generation %d, change %d, labelled %t; tree live %t, lingers %t; slots %+v; want its next change "+
			"waiting unlabelled, its tree neither live nor lingering, and both slots free", mnwRoot, root.Generation, root.NextChange,
			root.HandedOver, live, lingers, slots(t, pool))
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
	live, lingers = ksTree(t, pool, admission)
	slot := holdsSlot(t, pool, mnwChild)
	starts := ksStarts(t, pool, mark)
	t.Logf("after the label comes back and the next tick: %s in %s (%s) at generation %d, change %d; tree live %t, lingers %t; slot %t, starts %v",
		mnwChild, got.Phase, got.Status, got.Generation, got.NextChange, live, lingers, slot, ksDescribe(starts))
	worker := slices.ContainsFunc(starts, func(s ksStart) bool {
		return s.issue == mnwChild && s.start.Phase == got.Phase && s.start.Task != "" && s.start.NeedsSlot
	})
	stray := slices.ContainsFunc(starts, func(s ksStart) bool {
		return s.issue == mnwChild && s.start.Role != claim.RoleArchitect && (s.start.Task == "" || !s.start.NeedsSlot)
	})
	rootStart := slices.ContainsFunc(starts, func(s ksStart) bool { return s.issue == mnwRoot })
	if !live || lingers || !rootStart {
		t.Fatalf("the tree of %s once its label is back is live %t, lingers %t, with starts %v; want it live, its promotion's start on %s "+
			"among the starts read", mnwRoot, live, lingers, ksDescribe(starts), mnwRoot)
	}
	if got.Generation != 2 || got.Phase == phase.Admitted || !slot || !worker || stray {
		t.Fatalf("%s once its tree runs = %s at generation %d, holding a slot %t, starts %v; want its first phase started on a slot, its "+
			"worker's start waiting for that slot, and no other start but an architect's", mnwChild, got.Phase, got.Generation, slot,
			ksDescribe(starts))
	}
}
