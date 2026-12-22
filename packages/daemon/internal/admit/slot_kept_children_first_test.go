package admit

import (
	"context"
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
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// keptWorkerStart is the id of key's one start of role's phase worker — the supervise start that
// names a phase and carries that phase's task (workflow.StartOrOwe) — and whether that start is
// marked for the issue's admission slot. It fails unless key holds exactly one such start of role.
func keptWorkerStart(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role) (int64, bool) {
	t.Helper()
	var ids []int64
	var marks []bool
	inTx(t, pool, func(tx pgx.Tx) {
		rows, err := tx.Query(context.Background(), `select id, coalesce(payload->>'needsSlot', '') = 'true' from outbox
			where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = $2
			and payload ? 'task' and payload ? 'phase' order by id`, key, string(role))
		if err != nil {
			t.Fatalf("list the %s's starts of %s: %v", role, key, err)
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			var marked bool
			if err := rows.Scan(&id, &marked); err != nil {
				t.Fatalf("scan a start of %s: %v", key, err)
			}
			ids, marks = append(ids, id), append(marks, marked)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the starts of %s: %v", key, err)
		}
	})
	if len(ids) != 1 {
		t.Fatalf("the %s's phase-worker starts of %s = %v, want one", role, key, ids)
	}
	return ids[0], marks[0]
}

// keptDue says whether the lifecycle lane's listing of key at fixedNow holds row id: record.Store's
// DueRows read in a read-only transaction of its own, as the lane lists its rows (daemon's
// outbox.listDue).
func keptDue(t *testing.T, pool *pgxpool.Pool, key string, id int64) bool {
	t.Helper()
	due := false
	if err := store.TransactWith(context.Background(), pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := record.NewStore().DueRows(ctx, tx, testProject, key, []record.OutboxKind{record.OutboxKindSupervise}, fixedNow)
		if err != nil {
			return err
		}
		for _, row := range rows {
			due = due || row.ID == id
		}
		return nil
	}); err != nil {
		t.Fatalf("list what a lane may run for %s: %v", key, err)
	}
	return due
}

// keptClaim is a lane's claim of row id at fixedNow, made in a transaction of its own as the lane
// makes it (daemon's outbox.runRow): the row it leased, and whether the claim was its.
func keptClaim(t *testing.T, pool *pgxpool.Pool, id int64) (record.OutboxRow, bool) {
	t.Helper()
	var row record.OutboxRow
	var claimed bool
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		row, claimed, err = record.NewStore().ClaimRow(ctx, tx, id, fixedNow, time.Minute)
		return err
	}); err != nil {
		t.Fatalf("claim outbox row %d: %v", id, err)
	}
	return row, claimed
}

// keptClaimsStartOf fails unless a lane's claim of row id is its and leases role's start into at,
// and then finishes the row under that lease, as the lane does once it has delivered the task.
func keptClaimsStartOf(t *testing.T, pool *pgxpool.Pool, id int64, role claim.Role, at phase.Phase) {
	t.Helper()
	row, claimed := keptClaim(t, pool, id)
	if !claimed || row.ID != id {
		t.Fatalf("the lane's claim of row %d = %+v, claimed %t; want it claimed", id, row, claimed)
	}
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		t.Fatalf("decode the claimed row %d: %v", id, err)
	}
	if start, ok := payload.(record.SuperviseRequest); !ok || start.Op != "start" || start.Role != role || start.Phase != at || !start.NeedsSlot {
		t.Fatalf("the claimed row %d = %+v, want the %s's start of %s, marked for the issue's slot", id, payload, role, at)
	}
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().FinishOutbox(ctx, tx, id, row.LeaseToken)
	}); err != nil {
		t.Fatalf("finish outbox row %d under its lease: %v", id, err)
	}
}

// keptAdmittedNow fails unless key holds a slot granted at fixedNow, the clock of this test's
// passes: a slot an ordinary promotion of this test gave it, not one it carried from before.
func keptAdmittedNow(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	for _, slot := range slots(t, pool) {
		if slot.Issue == key {
			if !slot.AdmittedAt.Equal(fixedNow) {
				t.Fatalf("the slot of %s = %#v, want one granted at %v", key, slot, fixedNow)
			}
			return
		}
	}
	t.Fatalf("slots = %#v, want %s holding one", slots(t, pool), key)
}

// A default task gives its slot to a released child when its review completes and the next start
// waits on that child. Both the child's first start and the parent's returned start take their
// slots through the admission line.
func TestAMirroredChildTakesItsParentsOnlySlotAndTheParentComesBackInLine(t *testing.T) {
	t.Parallel()
	const (
		parent = "LEGION-600"
		child  = "LEGION-601"
		above  = "LEGION-680"
		never  = "LEGION-690"
	)
	pool := migratedPool(t)
	admission := pwAdmission(t, 1)
	kept := reviewedRoot(t, pool, parent, 0)
	seedWaiting(t, pool, never, "Z")

	assertSlots(t, pool, []record.Slot{kept})

	putIssue(t, pool, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: child, Tree: parent, Parent: record.ParentOf(parent), Phase: phase.Admitted, Generation: 1,
		Status: "todo", DispatchStatus: "todo", Rank: "B1", LastDispatchSeq: 2})
	seedMirrorChild(t, pool, child, "todo", parent)

	// Rank the child before the approval's admission pass can grant the slot.
	// Without that rank, the pass would start the root ranked behind it first.
	seedFixtureRank(t, pool, admission)

	pwApplied(t, pool, admission, "github", "approval-"+parent, pwReview("APPROVED", "the change is right"))
	heldParent := issue(t, pool, parent)
	if heldParent.Phase != phase.AwaitingChildren || heldParent.ChildrenWait == nil || heldParent.ChildrenWait.Start != phase.Accepting ||
		!slices.Contains(heldParent.ChildrenWait.Children, child) {
		t.Fatalf("%s after approval = phase %s, wait %+v; want its new acceptance held for %s", parent, heldParent.Phase, heldParent.ChildrenWait, child)
	}
	if got := pnSlotted(t, pool); !slices.Equal(got, []string{child}) {
		t.Fatalf("slots = %v, want %s's alone: the parent's wait gives its slot up, and the child takes it before %s", got, child, never)
	}
	keptAdmittedNow(t, pool, child)
	if held := holdersNow(t, pool); held.Capped != 1 || held.P0 != 0 {
		t.Fatalf("the holders the cap counts = %+v, want one below P0", held)
	}
	if claimableStart(t, pool, parent) {
		t.Fatalf("the starts of %s = %+v, want none claimable while it waits on its child", parent, startsOf(t, pool, parent))
	}
	standsIn(t, pool, child, phase.Planning, "the pass starts the released child's first phase on the slot")
	planner, marked := keptWorkerStart(t, pool, child, claim.RolePlanner)
	if !marked {
		t.Fatalf("the planner's start of %s is not marked for its slot, want it marked: planning keeps one", child)
	}
	if keptDue(t, pool, child, planner) {
		t.Fatalf("the lane lists the planner's start %d of %s while its branch row stands, want it held behind that row", planner, child)
	}
	if _, claimed := keptClaim(t, pool, planner); claimed {
		t.Fatalf("the lane claimed the planner's start %d of %s while its branch row stands, want no claim", planner, child)
	}
	runBranchRows(t, pool, child)
	if !keptDue(t, pool, child, planner) {
		t.Fatalf("the lane does not list the planner's start %d of %s once its branch row is finished, want it listed on the slot %s holds", planner, child, child)
	}
	keptClaimsStartOf(t, pool, planner, claim.RolePlanner, phase.Planning)

	seedWaiting(t, pool, above, "A")
	spPass(t, pool, admission)
	if got := pnSlotted(t, pool); !slices.Equal(got, []string{child}) {
		t.Fatalf("slots = %v, want %s's alone: the cap is full, and neither %s nor %s takes one", got, child, above, never)
	}

	pwApplied(t, pool, admission, "dispatch", "child-done", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 3,
		Type: "issue.updated", Status: "done", Title: child, Parent: parent, Rank: "B1"})
	spPass(t, pool, admission)
	standsIn(t, pool, child, phase.Done, "a person's done takes the child out of the workflow")
	back := issue(t, pool, parent)
	if back.Phase != phase.Testing || back.ChildrenWait != nil {
		t.Fatalf("%s after its child is done = phase %s, wait %+v; want testing, the return of a held acceptance, with no wait", parent, back.Phase, back.ChildrenWait)
	}
	if run := entryRun(t, pool, parent, claim.RoleTester); run.Entry.Entry != 1 || !run.Entry.MovedBack || run.Entry.From != phase.AwaitingChildren {
		t.Fatalf("the tester's run of %s = %+v, want entry 1 raised as a move back out of awaiting_children", parent, run.Entry)
	}
	if got := pnSlotted(t, pool); !slices.Equal(got, []string{above}) {
		t.Fatalf("slots = %v, want %s's alone: the decision read before the return ranks it and not %s", got, above, parent)
	}
	if waiting := lineKeys(spLine(t, pool)); !slices.Equal(waiting, []string{parent, never}) {
		t.Fatalf("the waiting line = %v, want %s, which came back, ahead of %s", waiting, parent, never)
	}

	pwApplied(t, pool, admission, "dispatch", "above-done", intake.DispatchIssue{Key: above, ResolvedRepo: "acme/widgets", Seq: 2,
		Type: "issue.updated", Status: "done", Title: above, Rank: "A"})
	spPass(t, pool, admission)
	if got := pnSlotted(t, pool); !slices.Equal(got, []string{parent}) {
		t.Fatalf("slots = %v, want %s's alone: the returned parent stands ahead of %s", got, parent, never)
	}
	keptAdmittedNow(t, pool, parent)
	if held := holdersNow(t, pool); held.Capped != 1 || held.P0 != 0 {
		t.Fatalf("the holders the cap counts = %+v, want one below P0", held)
	}
	tester, marked := keptWorkerStart(t, pool, parent, claim.RoleTester)
	if !marked || !keptDue(t, pool, parent, tester) {
		t.Fatalf("the tester's start %d of %s is marked %t, want it marked and listed on the slot %s holds", tester, parent, marked, parent)
	}
	keptClaimsStartOf(t, pool, tester, claim.RoleTester, phase.Testing)
	if waiting := lineKeys(spLine(t, pool)); !slices.Equal(waiting, []string{never}) {
		t.Fatalf("the waiting line = %v, want %s, the root that never started", waiting, never)
	}
}

// Refusing sign-off on the existing entry must not keep a released child from taking the slot
// it needs to finish the parent's wait.
func TestSignOffStillRefusesAnAlreadyAcceptingParentWithAReleasedChild(t *testing.T) {
	t.Parallel()
	const parent, child = "LEGION-600", "LEGION-601"
	pool := migratedPool(t)
	admission := pwAdmission(t, 1)
	kept := reviewedRoot(t, pool, parent, 0)
	approve(t, pool, admission, parent)
	assertSlots(t, pool, []record.Slot{kept})
	putIssue(t, pool, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: child, Tree: parent, Parent: record.ParentOf(parent), Phase: phase.Admitted, Generation: 1,
		Status: "todo", DispatchStatus: "todo", Rank: "B1", LastDispatchSeq: 2})
	seedMirrorChild(t, pool, child, "todo", parent)

	by, generation, entry := rootArchitectsRead(t, pool, parent)
	signOff, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "api", "sign-off",
		intake.SignOff{Issue: parent, By: by, Generation: generation, Entry: entry}, admission.engine)
	if err != nil {
		t.Fatalf("apply the sign-off of %s: %v", parent, err)
	}
	if signOff.Refusal == nil || signOff.Refusal.Code != "SIGNOFF_CHILD_IN_WORKFLOW" || !strings.Contains(signOff.Refusal.Message, child) {
		t.Fatalf("the sign-off of %s with %s released beneath it = %+v, want SIGNOFF_CHILD_IN_WORKFLOW naming %s", parent, child, signOff.Refusal, child)
	}
	standsIn(t, pool, parent, phase.Accepting, "the refused sign-off moves nothing")
	assertSlots(t, pool, []record.Slot{kept})
	spPass(t, pool, admission)
	standsIn(t, pool, parent, phase.Accepting, "the refusal and the next pass leave acceptance in progress")
	assertRowHolders(t, pool, child)
	if mark, after := issue(t, pool, parent).ReleasedForWaitAt, openStepOf(t, pool, parent); mark == nil || after != entry {
		t.Fatalf("parent after the pass has release mark %v and entry %+v; want a release mark and the same entry %+v", mark, after, entry)
	}
}
