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

// A parent of one task held in accepting by its open Dispatch child, at a cap of one, gives the slot
// it kept through its approval back for that wait, so its released child takes the only slot as
// ordinary new work; once the child is done the parent takes a slot again through the line, still
// in accepting, and its sign-off is taken there. Without the release the two wait on each other:
// the child for the parent's slot, and the parent's sign-off for the child.
//
// The readings, in order:
//   - After the approval the parent stands in accepting on the slot it held in reviewing, and the
//     root that never started holds none.
//   - With the child released, the sign-off is refused naming it, and the parent stays in accepting
//     on that slot.
//   - One ordinary pass leaves the parent in accepting, gives its slot back for its wait on the
//     child (record.Issue.ReleasedForWaitAt), and starts the child's planning on the only slot as a
//     new grant. The cap counts one holder.
//   - A root ranked above the parent's tree joins the line and holds no slot while the cap is full.
//   - The child's done gives the parent the freed slot as a new grant ahead of both roots that never
//     started, its mark cleared, and the sign-off then moves it to its retro, whose start is marked
//     for that slot and listed.
func TestAParentHeldInAcceptingGivesItsSlotToItsChildAndSignsOffOnceTheChildLeaves(t *testing.T) {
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
	// The parent's run holds no task attestations, so its sign-off goes to its retro at once: the
	// child's first phase would otherwise write the parent's run with them (MarkRunStarted), and its
	// sign-off would wait for an attestation barrier this fixture records nothing of.
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().MarkRunStarted(t.Context(), tx, parent, 1, parent, keptAdmittedAt, false); err != nil {
			t.Fatalf("record the run of %s: %v", parent, err)
		}
	})
	seedWaiting(t, pool, never, "Z")

	approve(t, pool, admission, parent)
	assertSlots(t, pool, []record.Slot{kept})
	heldWithNoSlot(t, pool, never)

	putIssue(t, pool, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: child, Tree: parent, Parent: record.ParentOf(parent), Phase: phase.Admitted, Generation: 1,
		Status: "todo", DispatchStatus: "todo", Rank: "B1", LastDispatchSeq: 2})
	seedMirrorChild(t, pool, child, "todo", parent)

	by, generation, entry := rootArchitectsRead(t, pool, parent)
	signOff, err := intake.ApplyFact(context.Background(), countedFixturePool(pool), "api", "sign-off",
		intake.SignOff{Issue: parent, By: by, Generation: generation, Entry: entry}, admission.engine)
	if err != nil {
		t.Fatalf("apply the sign-off of %s: %v", parent, err)
	}
	if signOff.Refusal == nil || signOff.Refusal.Code != "SIGNOFF_CHILD_IN_WORKFLOW" || !strings.Contains(signOff.Refusal.Message, child) {
		t.Fatalf("the sign-off of %s with %s released beneath it = %+v, want SIGNOFF_CHILD_IN_WORKFLOW naming %s", parent, child, signOff.Refusal, child)
	}
	standsIn(t, pool, parent, phase.Accepting, "a refused sign-off moves nothing")
	assertSlots(t, pool, []record.Slot{kept})
	// The read a release's own pass asks for, which the mirror write above runs no pass for: a
	// decision that does not rank the child would start the root ranked behind it first.
	seedFixtureRank(t, pool, admission)

	spPass(t, pool, admission)
	if got := issue(t, pool, parent); got.Phase != phase.Accepting || got.ChildrenWait != nil || got.ReleasedForWaitAt == nil {
		t.Fatalf("%s after the pass = phase %s, wait %+v, released for a wait at %v; want accepting, no wait on its children, its slot given back for the wait",
			parent, got.Phase, got.ChildrenWait, got.ReleasedForWaitAt)
	}
	if got := pnSlotted(t, pool); !slices.Equal(got, []string{child}) {
		t.Fatalf("slots = %v, want %s's alone: the parent gives its slot back for its wait, and the child takes it before %s", got, child, never)
	}
	keptAdmittedNow(t, pool, child)
	if held := holdersNow(t, pool); held.Capped != 1 || held.P0 != 0 {
		t.Fatalf("the holders the cap counts = %+v, want one below P0", held)
	}
	standsIn(t, pool, child, phase.Planning, "the pass starts the released child's first phase on the slot")

	seedWaiting(t, pool, above, "A")
	spPass(t, pool, admission)
	if got := pnSlotted(t, pool); !slices.Equal(got, []string{child}) {
		t.Fatalf("slots = %v, want %s's alone: the cap is full, and neither %s nor %s takes one", got, child, above, never)
	}

	pwApplied(t, pool, admission, "dispatch", "child-done", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 3,
		Type: "issue.updated", Status: "done", Title: child, Parent: parent, Rank: "B1"})
	spPass(t, pool, admission)
	standsIn(t, pool, child, phase.Done, "a person's done takes the child out of the workflow")
	if got := issue(t, pool, parent); got.Phase != phase.Accepting || got.ReleasedForWaitAt != nil {
		t.Fatalf("%s after its child is done = phase %s, released for a wait at %v; want accepting with no mark of a release", parent, got.Phase, got.ReleasedForWaitAt)
	}
	if got := pnSlotted(t, pool); !slices.Equal(got, []string{parent}) {
		t.Fatalf("slots = %v, want %s's alone: the parent's work came back, so it stands ahead of %s and %s", got, parent, above, never)
	}
	keptAdmittedNow(t, pool, parent)

	signOffForKeptSlot(t, pool, admission, parent)
	standsIn(t, pool, parent, phase.Retro, "the sign-off of a parent whose child has left accepts it")
	retro, marked := keptWorkerStart(t, pool, parent, claim.RoleImplementer)
	if !marked || !keptDue(t, pool, parent, retro) {
		t.Fatalf("the retro's start %d of %s is marked %t, want it marked and listed on the slot %s holds", retro, parent, marked, parent)
	}
	if got := pnSlotted(t, pool); !slices.Equal(got, []string{parent}) {
		t.Fatalf("slots = %v, want %s's alone after its sign-off", got, parent)
	}
}
