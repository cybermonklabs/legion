package admit

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// forceStartOf applies a person's authorized Force start of key, prepared from its own request at
// the issue's last Dispatch sequence, and fails the test if admission refuses it. A tree's root
// carries the legion label; a member carries none.
func forceStartOf(t *testing.T, pool *pgxpool.Pool, a *Admission, key string) {
	t.Helper()
	a.UseForceStart(true)
	target := issue(t, pool, key)
	var labels []string
	if target.Tree == key {
		labels = []string{"legion"}
	}
	seq := target.LastDispatchSeq
	d := &forceDispatch{request: dispatch.ForceStartRequest{RequestID: uuid.NewString(), Project: testProject, Issue: key, LastSeq: seq,
		Labels: labels, Actor: dispatch.ForceStartActor{Kind: "user", ID: "owner@example.test", Proven: true}, CredentialKind: "cookie",
		Scopes: []string{"force-start"}, CreatedAt: fixedNow.Add(-time.Second), Deadline: fixedNow.Add(time.Minute)}}
	fact, err := intake.PrepareForceStart(t.Context(), pool, a.store, d, testProject, intake.ForceStart{Issue: key, RequestID: d.request.RequestID, RequestSeq: seq})
	if err != nil {
		t.Fatalf("prepare the Force start of %s: %v", key, err)
	}
	if result := applyForce(t, pool, a, "force-"+key, fact); result.Refusal != nil {
		t.Fatalf("the Force start of %s was refused: %s %s", key, result.Refusal.Code, result.Refusal.Message)
	}
}

// A person who force-starts a root that came back from backlog starts the tree's first run, so the
// members its re-admission left mid-phase and reopened at done come back with it, in the same
// transaction that clears the root's mark, as the ceiling's own promotion of that root brings them
// back. A later pass that opens the root's gate finds the members' starts standing. The control
// promotes the same root through the ceiling.
func TestForceStartOfAReadmittedRootBringsItsMembersBack(t *testing.T) {
	t.Parallel()
	for _, forced := range []bool{false, true} {
		t.Run(map[bool]string{false: "promotion", true: "force-start"}[forced], func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			admission, lines := readmittedAdmission(t, 1)
			readmittedTree(t, pool, admission, false)
			if forced {
				forceStartOf(t, pool, admission, rmRoot)
			} else {
				promoteRoot(t, pool, admission)
			}
			if root := issue(t, pool, rmRoot); root.MembersOwed {
				t.Fatalf("%s still owes its members their return after its start", rmRoot)
			}
			if got, want := memberStarts(t, pool, rmImplementing), []memberStart{{role: claim.RoleImplementer, withTask: true, needsSlot: true}}; !reflect.DeepEqual(got, want) {
				t.Fatalf("the starts of the implementing %s after the root's start = %+v, want %+v", rmImplementing, got, want)
			}
			registerApprovedSpec(t, pool, admission, "root-gate")
			applyFact(t, pool, admission, "later-tick-1", intake.ControllerTick{})
			applyFact(t, pool, admission, "later-tick-2", intake.ControllerTick{})
			assertMembersBack(t, pool, admission, lines)
		})
	}
}

// A root another tree handed over carrying implementing is a new run at its new generation: it
// holds no permit and no row, and the ceiling holds it. A person's Force start starts it outside
// the ceiling on a row of its own and the permit the request grants.
func TestForceStartStartsACarriedRootTheCeilingHolds(t *testing.T) {
	t.Parallel()
	pool, a, d := forceRig(t, false)
	carriedRoot(t, pool, forceTarget, phase.Implementing, "Z")
	tick(t, pool, a, "tick-before")
	if got := issue(t, pool, forceTarget); got.RunPermit != nil || holdsSlot(t, pool, forceTarget) {
		t.Fatalf("the carried root before Force start = permit %+v, row %t; want a new run with neither", got.RunPermit, holdsSlot(t, pool, forceTarget))
	}
	result := applyForce(t, pool, a, "carried", prepareForce(t, pool, a, d))
	if result.Refusal != nil {
		t.Fatalf("a new run the ceiling holds was refused Force start: %s %s", result.Refusal.Code, result.Refusal.Message)
	}
	got := issue(t, pool, forceTarget)
	if !holdsSlot(t, pool, forceTarget) || got.RunPermit == nil || got.RunPermit.Source != record.RunPermitForce {
		t.Fatalf("the force-started carried root = row %t, permit %+v; want a row and the Force start's permit", holdsSlot(t, pool, forceTarget), got.RunPermit)
	}
	if !holdsSlot(t, pool, forceHolder) {
		t.Fatalf("Force start took %s's row; the slots are %#v", forceHolder, slots(t, pool))
	}
}

// A member that a re-admitted tree's first run brought back owes its phase start and waits for a
// row while the ceiling is full: its run does not continue, so the ceiling holds it. A person's
// Force start gives it a row outside the ceiling, with the request's permit, and its owed start is
// claimable on that row once the tree's design gate stands open at the root's new generation.
func TestForceStartStartsAReadmittedMemberWaitingAtAFullCeiling(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission, _ := readmittedAdmission(t, 1)
	readmittedTree(t, pool, admission, false)
	promoteRoot(t, pool, admission)
	registerApprovedSpec(t, pool, admission, "root-gate")
	applyFact(t, pool, admission, "tick-before", intake.ControllerTick{})
	if record.Continues(issue(t, pool, rmImplementing)) || holdsSlot(t, pool, rmImplementing) ||
		!slices.Contains(waitingLine(t, pool, testProject, nil), rmImplementing) {
		t.Fatalf("the returned %s before Force start = continues %t, row %t, line %v; want a run the full ceiling holds in the line",
			rmImplementing, record.Continues(issue(t, pool, rmImplementing)), holdsSlot(t, pool, rmImplementing), waitingLine(t, pool, testProject, nil))
	}
	forceStartOf(t, pool, admission, rmImplementing)
	got := issue(t, pool, rmImplementing)
	if !holdsSlot(t, pool, rmImplementing) || got.RunPermit == nil || got.RunPermit.Source != record.RunPermitForce {
		t.Fatalf("the force-started %s = row %t, permit %+v; want a row and the Force start's permit", rmImplementing, holdsSlot(t, pool, rmImplementing), got.RunPermit)
	}
	if !holdsSlot(t, pool, rmRoot) {
		t.Fatalf("Force start took %s's row; the slots are %#v", rmRoot, slots(t, pool))
	}
	// The branch rows' lane finishes them once GitHub holds the branches; a start queued behind
	// one is held by it until then, whatever row it holds. The root has one for each generation.
	inTx(t, pool, func(tx pgx.Tx) {
		if _, err := tx.Exec(t.Context(), `delete from outbox where kind = 'issue_branch' and issue = any($1)`, []string{rmRoot, rmImplementing}); err != nil {
			t.Fatalf("finish the branch rows: %v", err)
		}
	})
	onItsSlot(t, pool, rmImplementing, claim.RoleImplementer, "the returned member's start is claimable on the row Force start gave it")
}
