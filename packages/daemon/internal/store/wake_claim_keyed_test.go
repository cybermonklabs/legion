package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A start that names no claim is the role's own, so it is read by the role's own claim alone, not by
// a second claim of the role (startNamesClaim). Two claims of one issue can hold one role
// (record.WorkerClaim): a keyed agent `…-implementer-2` beside the implementer's own claim. A start
// of the implementer at its run that names no claim is queued for the own claim and not the keyed
// agent's. The reads are each other's control: the own claim's finds it, the keyed agent's does
// not, and the architect's — whose own token is its own role's — does not either, since the match
// is by the start's own role, not the queried one; a match that read `token = own` alone would see
// the implementer's no-claim start as the architect's.
func TestAStartThatNamesNoClaimIsReadByTheRolesOwnClaimAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	openRunningTree(t, st)
	records := podRecords(t, st)
	own := claim.Token("legion-legion-legion-208-implementer")
	keyed := claim.Token("legion-legion-legion-208-implementer-2")
	if _, err := st.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('supervise', $1, $2::jsonb, 0, now(), '')`, rootIssue,
		`{"op":"start","tree":"LEGION-208","role":"implementer","generation":1}`); err != nil {
		t.Fatalf("queue the start: %v", err)
	}
	inTx(t, st, func(tx pgx.Tx) error {
		queued, err := records.StartQueued(ctx, tx, rootIssue, own, claim.RoleImplementer, 1)
		if err != nil || !queued {
			t.Fatalf("a start of the own claim queued = %t, %v; want it found", queued, err)
		}
		queued, err = records.StartQueued(ctx, tx, rootIssue, keyed, claim.RoleImplementer, 1)
		if err != nil || queued {
			t.Fatalf("a start of the keyed agent queued = %t, %v; want none: a start that names no claim is the role's own", queued, err)
		}
		queued, err = records.StartQueued(ctx, tx, rootIssue, claim.Token("legion-legion-legion-208-architect"), claim.RoleArchitect, 1)
		if err != nil || queued {
			t.Fatalf("a start of the architect queued = %t, %v; want none: a no-claim start of the implementer is no start of the architect", queued, err)
		}
		return nil
	})
}

// A delivery wake reads the role it wakes from its caller, not from the claim's token: a numbered
// agent's token (`…-implementer-2`) names no role in its slot (claim.Token.Slot). The wake of a
// released keyed agent is taken with the role the caller passes, which the wake's own reads need
// (its role's own token). The control is the token's slot, which names no role, so a read of the
// role from it would refuse the wake.
func TestADeliveryWakeOfANumberedAgentReadsTheRoleFromItsCaller(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	openRunningTree(t, st)
	keyed := claim.Token("legion-legion-legion-208-implementer-2")
	if slot, _ := keyed.Slot(); claim.Role(slot) == claim.RoleImplementer {
		t.Fatalf("the numbered agent token %s has the slot %q, want one that is not the role implementer: the case's premise", keyed, slot)
	}
	if err := st.PutClaim(ctx, supervise.Claim{Token: keyed, Project: "legion", Tree: rootIssue, Issue: rootIssue,
		Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1, State: supervise.StateSuspended,
		SuspendedBy: supervise.SuspendedByReleased}); err != nil {
		t.Fatalf("seed the released keyed agent: %v", err)
	}
	wake, err := st.TakeDeliveryWake(ctx, "legion", rootIssue, keyed, claim.RoleImplementer, 1, time.Now().UTC(), 0)
	if err != nil || !wake.Taken {
		t.Fatalf("the delivery wake of the keyed agent = %+v, %v; want it taken with the role from the caller", wake, err)
	}
}

// The role's one backstop belongs to the claim that works its step (record.WorkerClaim), so the
// claim-keyed take-over cancels it only where the named claim is that worker (CancelPodBackstopsOf).
// Two claims of one issue can hold one role: the implementer's step is worked by a keyed agent
// `…-implementer-2`, its phases row names it, beside the role's own claim. A take-over that names
// the role's own claim keeps the backstop; one that names the keyed agent drops it. The two
// take-overs are each other's control.
func TestTheClaimKeyedTakeOverCancelsTheBackstopOfTheStepsWorkerAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	openRunningTree(t, st)
	own := claim.Token("legion-legion-legion-208-implementer")
	keyed := claim.Token("legion-legion-legion-208-implementer-2")
	// The implementer's step is worked by the keyed agent: its phases row now names that claim.
	if _, err := st.Pool().Exec(ctx, `insert into phases (issue, role, claim, handoff_commit, rounds, verdict, step_task, step_place, entry)
		values ($1, 'implementer', $2, '', 0, '', 'a', 1, 1)`, rootIssue, string(keyed)); err != nil {
		t.Fatalf("seed the implementer's step for the keyed agent: %v", err)
	}
	arm := func() {
		t.Helper()
		at := time.Now().UTC()
		if err := st.ArmPodBackstop(ctx, PodWakeBackstop{Project: "legion", Issue: rootIssue,
			Role: claim.RoleImplementer, ArmedAt: at, DueAt: at}); err != nil {
			t.Fatalf("arm the backstop: %v", err)
		}
	}
	open := func() int {
		t.Helper()
		due, err := st.DuePodBackstops(ctx, "legion", time.Now().UTC().Add(time.Hour))
		if err != nil {
			t.Fatalf("read the due backstops: %v", err)
		}
		return len(due)
	}
	arm()
	// A take-over that names the role's own claim keeps the backstop: the own claim is not the
	// step's worker.
	if err := st.CancelPodBackstopsOf(ctx, "legion", rootIssue, own); err != nil {
		t.Fatalf("cancel by the own claim: %v", err)
	}
	if open() != 1 {
		t.Fatalf("the backstop is gone after a take-over by the role's own claim, want it kept: the worker is the keyed agent")
	}
	// A take-over that names the keyed agent, the step's worker, drops it.
	if err := st.CancelPodBackstopsOf(ctx, "legion", rootIssue, keyed); err != nil {
		t.Fatalf("cancel by the keyed agent: %v", err)
	}
	if open() != 0 {
		t.Fatalf("the backstop stands after a take-over by the keyed agent, want it dropped: it works the step")
	}
}

// ClosePodGoneResume closes the open resume of the one claim it names, not of its role, so a close
// for one claim of a role leaves a second claim's resume open (keyed by claim, not role). Two claims
// of one issue can hold one role (record.WorkerClaim): the implementer's own claim and a keyed agent
// `…-implementer-2`, each released and each with a resume of its own. A pod-gone close of the own
// claim's resume closes it and leaves the keyed agent's; a close by role would close both.
func TestAGonePodsCloseOfOneClaimsResumeLeavesTheOthers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	openRunningTree(t, st)
	records := podRecords(t, st)
	own := claim.Token("legion-legion-legion-208-implementer")
	keyed := claim.Token("legion-legion-legion-208-implementer-2")
	for _, token := range []claim.Token{own, keyed} {
		if err := st.PutClaim(ctx, supervise.Claim{Token: token, Project: "legion", Tree: rootIssue, Issue: rootIssue,
			Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1, State: supervise.StateSuspended,
			SuspendedBy: supervise.SuspendedByReleased}); err != nil {
			t.Fatalf("seed the released claim %s: %v", token, err)
		}
		if taken, err := st.TakePodWake(ctx, "legion", rootIssue, token, claim.RoleImplementer, pods.WakeBackstop, time.Now().UTC(), 0); err != nil || !taken {
			t.Fatalf("take the wake of %s = %t, %v; want it taken", token, taken, err)
		}
	}
	// A release recorded since the wakes: the pod has gone, so the stale resumes are the close's to
	// close.
	if _, err := st.Pool().Exec(ctx, `insert into pod_releases (project, issue, generation, roles, at, bundle_bytes)
		values ('legion', $1, 1, 'implementer', now(), 0)`, rootIssue); err != nil {
		t.Fatalf("record the newer release: %v", err)
	}
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, closed, err := records.ClosePodGoneResume(ctx, tx, rootIssue, own)
		if err != nil {
			return err
		}
		if !closed {
			t.Fatalf("the close of the own claim's resume closed nothing, want it closed")
		}
		return nil
	}); err != nil {
		t.Fatalf("close the own claim's resume: %v", err)
	}
	if _, _, found, err := st.OpenPodResume(ctx, "legion", rootIssue, own); err != nil || found {
		t.Fatalf("the own claim's open resume after its close = %t, %v; want none", found, err)
	}
	if _, _, found, err := st.OpenPodResume(ctx, "legion", rootIssue, keyed); err != nil || !found {
		t.Fatalf("the keyed agent's open resume after the own claim's close = %t, %v; want it still open", found, err)
	}
}
