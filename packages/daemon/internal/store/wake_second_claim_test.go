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

func TestAStartThatNamesNoClaimIsReadByTheRolesOwnClaimAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	openRunningTree(t, st)
	records := podRecords(t, st)
	own := rootToken(claim.RoleImplementer)
	numbered := secondAgentClaimToken(t, claim.RoleImplementer)
	if _, err := st.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('supervise', $1, $2::jsonb, 0, now(), '')`, rootIssue,
		`{"op":"start","tree":"LEGION-208","role":"implementer","generation":1}`); err != nil {
		t.Fatalf("queue the start: %v", err)
	}
	inTx(t, st, func(tx pgx.Tx) error {
		queued, err := records.StartQueued(ctx, tx, rootIssue, own, 1)
		if err != nil || !queued {
			t.Fatalf("a start of the own claim queued = %t, %v; want it found", queued, err)
		}
		queued, err = records.StartQueued(ctx, tx, rootIssue, numbered, 1)
		if err != nil || queued {
			t.Fatalf("a start of the numbered agent queued = %t, %v; want none: a start that names no claim is the role's own", queued, err)
		}
		queued, err = records.StartQueued(ctx, tx, rootIssue, rootToken(claim.RoleArchitect), 1)
		if err != nil || queued {
			t.Fatalf("a start of the architect queued = %t, %v; want none: a no-claim start of the implementer is no start of the architect", queued, err)
		}
		return nil
	})
}

func TestADeliveryWakeOfANumberedAgentReadsTheRoleFromItsCaller(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	openRunningTree(t, st)
	numbered := secondAgentClaimToken(t, claim.RoleImplementer)
	if slot, _ := numbered.Slot(); claim.Role(slot) == claim.RoleImplementer {
		t.Fatalf("the numbered agent token %s has the slot %q, want one that is not the role implementer: the case's premise", numbered, slot)
	}
	if err := st.PutClaim(ctx, supervise.Claim{Token: numbered, Project: "legion", Tree: rootIssue, Issue: rootIssue,
		Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1, State: supervise.StateSuspended,
		SuspendedBy: supervise.SuspendedByReleased}); err != nil {
		t.Fatalf("seed the released numbered agent: %v", err)
	}
	wake, err := st.TakeDeliveryWake(ctx, "legion", rootIssue, numbered, claim.RoleImplementer, 1, time.Now().UTC(), 0)
	if err != nil || !wake.Taken {
		t.Fatalf("the delivery wake of the numbered agent = %+v, %v; want it taken with the role from the caller", wake, err)
	}
}

func TestTheClaimKeyedTakeOverCancelsTheBackstopOfTheStepsWorkerAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	openRunningTree(t, st)
	own := rootToken(claim.RoleImplementer)
	numbered := secondAgentClaimToken(t, claim.RoleImplementer)
	at := time.Now().UTC()
	if err := st.ArmPodBackstop(ctx, PodWakeBackstop{Project: "legion", Issue: rootIssue, Claim: numbered,
		Role: claim.RoleImplementer, ArmedAt: at, DueAt: at}); err != nil {
		t.Fatalf("arm the numbered agent's backstop: %v", err)
	}
	open := func() int {
		t.Helper()
		due, err := st.DuePodBackstops(ctx, "legion", time.Now().UTC().Add(time.Hour))
		if err != nil {
			t.Fatalf("read the due backstops: %v", err)
		}
		return len(due)
	}
	if err := st.CancelPodBackstopsOf(ctx, "legion", rootIssue, own); err != nil {
		t.Fatalf("cancel by the own claim: %v", err)
	}
	if open() != 1 {
		t.Fatalf("the backstop is gone after a take-over by the role's own claim, want it kept: it is the numbered agent's")
	}
	if err := st.CancelPodBackstopsOf(ctx, "legion", rootIssue, numbered); err != nil {
		t.Fatalf("cancel by the numbered agent: %v", err)
	}
	if open() != 0 {
		t.Fatalf("the backstop stands after a take-over by the numbered agent, want it dropped: it is that claim's")
	}
}

func TestAWakeOfTheRolesOwnClaimLeavesTheStepWorkersBackstop(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	openRunningTree(t, st)
	records := podRecords(t, st)
	own := rootToken(claim.RoleImplementer)
	numbered := secondAgentClaimToken(t, claim.RoleImplementer)
	for _, token := range []claim.Token{own, numbered} {
		if err := st.PutClaim(ctx, supervise.Claim{Token: token, Project: "legion", Tree: rootIssue, Issue: rootIssue,
			Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1, State: supervise.StateSuspended,
			SuspendedBy: supervise.SuspendedByReleased}); err != nil {
			t.Fatalf("seed the released claim %s: %v", token, err)
		}
	}
	at := time.Now().UTC()
	if err := st.ArmPodBackstop(ctx, PodWakeBackstop{Project: "legion", Issue: rootIssue, Claim: numbered,
		Role: claim.RoleImplementer, ArmedAt: at, DueAt: at}); err != nil {
		t.Fatalf("arm the numbered agent's backstop: %v", err)
	}
	open := func() int {
		t.Helper()
		due, err := st.DuePodBackstops(ctx, "legion", time.Now().UTC().Add(time.Hour))
		if err != nil {
			t.Fatalf("read the due backstops: %v", err)
		}
		return len(due)
	}
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		taken, err := records.TakePodWake(ctx, tx, rootIssue, own, claim.RoleImplementer, pods.WakeBackstop, time.Now().UTC(), 0)
		if err != nil || !taken {
			t.Fatalf("take the wake of the own claim = %t, %v; want it taken", taken, err)
		}
		return nil
	}); err != nil {
		t.Fatalf("wake the own claim: %v", err)
	}
	if open() != 1 {
		t.Fatalf("a wake of the role's own claim dropped the numbered agent's backstop, want it kept")
	}
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		taken, err := records.TakePodWake(ctx, tx, rootIssue, numbered, claim.RoleImplementer, pods.WakeBackstop, time.Now().UTC(), 0)
		if err != nil || !taken {
			t.Fatalf("take the wake of the numbered agent = %t, %v; want it taken", taken, err)
		}
		return nil
	}); err != nil {
		t.Fatalf("wake the numbered agent: %v", err)
	}
	if open() != 0 {
		t.Fatalf("a wake of the numbered agent left its backstop, want it dropped")
	}
}

func TestAGonePodsCloseOfOneClaimsResumeLeavesTheOthers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	openRunningTree(t, st)
	records := podRecords(t, st)
	own := rootToken(claim.RoleImplementer)
	numbered := secondAgentClaimToken(t, claim.RoleImplementer)
	for _, token := range []claim.Token{own, numbered} {
		if err := st.PutClaim(ctx, supervise.Claim{Token: token, Project: "legion", Tree: rootIssue, Issue: rootIssue,
			Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1, State: supervise.StateSuspended,
			SuspendedBy: supervise.SuspendedByReleased}); err != nil {
			t.Fatalf("seed the released claim %s: %v", token, err)
		}
		if taken, err := st.TakePodWake(ctx, "legion", rootIssue, token, claim.RoleImplementer, pods.WakeBackstop, time.Now().UTC(), 0); err != nil || !taken {
			t.Fatalf("take the wake of %s = %t, %v; want it taken", token, taken, err)
		}
	}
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
	if _, _, found, err := st.OpenPodResume(ctx, "legion", rootIssue, numbered); err != nil || !found {
		t.Fatalf("the numbered agent's open resume after the own claim's close = %t, %v; want it still open", found, err)
	}
}
