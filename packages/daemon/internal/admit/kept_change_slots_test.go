package admit

import (
	"context"
	"fmt"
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
	putIssue(t, pool, root)
	mnwSnapshot(t, pool, mnwRoot)
	mnwGate(t, pool, mnwRoot)
	seedLifecycle(t, pool, mnwRoot)
	// Reserve cleanup as the daemon does, but leave it pending until the test confirms it.
	if err := store.TransactScoped(t.Context(), testpg.ForProject(pool), "reserve the parked tree's cleanup", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := treelifecycle.ReserveCleanup(ctx, tx, "legion", mnwRoot, treelifecycle.AuthorityWorkflow)
		if err != nil {
			return fmt.Errorf("reserve the cleanup of %s's tree: %w", mnwRoot, err)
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
		ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: mnwMerged.Base, MergeCommit: mnwMerged.SHA}},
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

func TestAKeptChildChangeTheTickStartsInATreeThatIsNotLiveRunsNoAgentOutsideASlot(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 2)
	ksParkedTree(t, pool, admission)
	if ksTree(t, pool, admission) {
		t.Fatalf("the parked tree of %s is live, want it stopped", mnwRoot)
	}
	epoch := mnwLifecycle(t, pool).Epoch
	mark := ksOutboxMark(t, pool)
	request := mnwMove(mnwChild, mnwRoot, "todo", mnwSeq+1, "controller")
	request.HandedOver = false
	mnwMoves(t, pool, admission, request)
	ksTick(t, pool, admission, "ks-tick-during-cleanup")

	if got := issue(t, pool, mnwChild); got.Phase != phase.Verifying || got.Generation != 1 {
		t.Fatalf("%s during cleanup = %s at generation %d, want verifying at generation 1", mnwChild, got.Phase, got.Generation)
	}
	if requests := mnwRequests(t, pool, mnwChild); len(requests) != 1 || requests[0].role != claim.RoleController || requests[0].carriedBy != 0 {
		t.Fatalf("requests of %s during cleanup = %+v, want one uncarried controller request", mnwChild, requests)
	}
	if starts := ksStarts(t, pool, mark); holdsSlot(t, pool, mnwChild) || len(starts) != 0 {
		t.Fatalf("%s during cleanup holds a slot or has queued starts %v; want neither", mnwChild, ksDescribe(starts))
	}

	for _, blocker := range ksBlockers {
		seedSlotted(t, pool, blocker, "A")
	}
	mnwConfirmCleanup(t, pool, admission, epoch)
	ksTick(t, pool, admission, "ks-tick-no-slot")
	if got := mnwStarted(t, pool, mnwChild, 2, mnwRoot, new(mnwRoot), claim.RoleController); got.Phase != phase.Admitted {
		t.Fatalf("%s after cleanup stands in %s, want it admitted until a slot frees", mnwChild, got.Phase)
	}
	if !ksTree(t, pool, admission) {
		t.Fatalf("the tree did not reopen for %s after cleanup", mnwChild)
	}
	if starts := ksStarts(t, pool, mark); holdsSlot(t, pool, mnwChild) || len(starts) != 0 {
		t.Fatalf("%s after cleanup holds a slot or has queued starts %v while the cap is full; want neither", mnwChild, ksDescribe(starts))
	}

	mnwMoves(t, pool, admission, mnwMove(ksBlockers[0], "", "done", 1, "person"))
	ksTick(t, pool, admission, "ks-tick-free-slot")
	got := issue(t, pool, mnwChild)
	starts := ksStarts(t, pool, mark)
	worker := false
	for _, s := range starts {
		if s.issue != mnwChild {
			t.Fatalf("a child request queued a start on the parked root: %v", ksDescribe(starts))
		}
		if s.start.Role != claim.RoleArchitect {
			if s.start.Phase != got.Phase || s.start.Task == "" || !s.start.NeedsSlot {
				t.Fatalf("a child worker start was not fenced by its slot: %v", ksDescribe(starts))
			}
			worker = true
		}
	}
	if got.Generation != 2 || got.Phase == phase.Admitted || !holdsSlot(t, pool, mnwChild) || !worker {
		t.Fatalf("%s with a slot free = %s at generation %d, slots %v, starts %v; want the next change to start on a slot",
			mnwChild, got.Phase, got.Generation, slots(t, pool), ksDescribe(starts))
	}
}
