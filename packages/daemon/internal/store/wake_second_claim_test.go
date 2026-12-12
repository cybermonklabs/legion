package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A start that names no claim is the role's own, so it is read by the role's own claim alone, not by
// a second claim of the role (startNamesClaim). Two claims of one issue can hold one role
// (record.WorkerClaim): a numbered agent `…-implementer-2` beside the implementer's own claim. A
// start of the implementer at its run that names no claim is queued for the own claim and not the
// numbered agent's. The reads are each other's control: the own claim's finds it, the numbered
// agent's does not, and the architect's — whose own token is its own role's — does not either, since
// the match is by the start's own role, not the queried one; a match that read `token = own` alone
// would see the implementer's no-claim start as the architect's.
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

// A delivery wake reads the role it wakes from its caller, not from the claim's token: a numbered
// agent's token (`…-implementer-2`) names no role in its slot (claim.Token.Slot). The wake of a
// released numbered agent is taken with the role the caller passes, which the wake's own reads need
// (its role's own token). The control is the token's slot, which names no role, so a read of the
// role from it would refuse the wake.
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

// readWorkerClaimFromPhases wires st so the backstop's cancel and the wake read a role's step worker
// from the Postgres phases rows, as the daemon wires it (store.ReadWorkerClaimWith,
// record.ReadWorkerClaim): the store cannot read the rule itself (store.WorkerClaimReader).
func readWorkerClaimFromPhases(st *Store) {
	st.ReadWorkerClaimWith(func(ctx context.Context, tx pgx.Tx, project, issue string, role claim.Role) (claim.Token, error) {
		return record.ReadWorkerClaim(ctx, record.NewStore(), tx, project, issue, role)
	})
}

// The role's one backstop belongs to the claim that works its step (OwnsBackstop), so the
// claim-keyed take-over cancels it only where the named claim is that worker (CancelPodBackstopsOf).
// Two claims of one issue can hold one role: the implementer's step is worked by a numbered agent
// `…-implementer-2`, its phases row names it, beside the role's own claim. A take-over that names
// the role's own claim keeps the backstop; one that names the numbered agent drops it. The two
// take-overs are each other's control.
func TestTheClaimKeyedTakeOverCancelsTheBackstopOfTheStepsWorkerAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	openRunningTree(t, st)
	readWorkerClaimFromPhases(st)
	own := rootToken(claim.RoleImplementer)
	numbered := secondAgentClaimToken(t, claim.RoleImplementer)
	// The implementer's step is worked by the numbered agent: its phases row now names that claim.
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: rootIssue, Role: claim.RoleImplementer,
			Claim: numbered, StepTask: "a", StepPlace: 1, Entry: 1})
	}); err != nil {
		t.Fatalf("seed the implementer's step for the numbered agent: %v", err)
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
		t.Fatalf("the backstop is gone after a take-over by the role's own claim, want it kept: the worker is the numbered agent")
	}
	// A take-over that names the numbered agent, the step's worker, drops it.
	if err := st.CancelPodBackstopsOf(ctx, "legion", rootIssue, numbered); err != nil {
		t.Fatalf("cancel by the numbered agent: %v", err)
	}
	if open() != 0 {
		t.Fatalf("the backstop stands after a take-over by the numbered agent, want it dropped: it works the step")
	}
}

// A wake cancels the role's one backstop only where the woken claim is the step's worker
// (OwnsBackstop, TakePodWake). The implementer's step is worked by a numbered agent
// `…-implementer-2`, the backstop's claim; the role's own claim is a second released claim of the
// role. A wake of the role's own claim leaves the numbered agent's backstop, and a wake of the
// numbered agent, the step's worker, drops it. The two wakes are each other's control: the dropped
// role-keyed cancel would drop the backstop on the wake of either.
func TestAWakeOfTheRolesOwnClaimLeavesTheStepWorkersBackstop(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	openRunningTree(t, st)
	readWorkerClaimFromPhases(st)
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
	// The implementer's step is worked by the numbered agent: its phases row now names that claim.
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: rootIssue, Role: claim.RoleImplementer,
			Claim: numbered, StepTask: "a", StepPlace: 1, Entry: 1})
	}); err != nil {
		t.Fatalf("seed the implementer's step for the numbered agent: %v", err)
	}
	at := time.Now().UTC()
	if err := st.ArmPodBackstop(ctx, PodWakeBackstop{Project: "legion", Issue: rootIssue,
		Role: claim.RoleImplementer, ArmedAt: at, DueAt: at}); err != nil {
		t.Fatalf("arm the backstop: %v", err)
	}
	open := func() int {
		t.Helper()
		due, err := st.DuePodBackstops(ctx, "legion", time.Now().UTC().Add(time.Hour))
		if err != nil {
			t.Fatalf("read the due backstops: %v", err)
		}
		return len(due)
	}
	// A wake of the role's own claim, not the step's worker, leaves the backstop.
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		taken, err := records.TakePodWake(ctx, tx, rootIssue, claim.RoleImplementer, own, pods.WakeBackstop, time.Now().UTC(), 0)
		if err != nil || !taken {
			t.Fatalf("take the wake of the own claim = %t, %v; want it taken", taken, err)
		}
		return nil
	}); err != nil {
		t.Fatalf("wake the own claim: %v", err)
	}
	if open() != 1 {
		t.Fatalf("a wake of the role's own claim dropped the implementer backstop, want it kept: the worker is the numbered agent")
	}
	// A wake of the numbered agent, the step's worker, drops it.
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		taken, err := records.TakePodWake(ctx, tx, rootIssue, claim.RoleImplementer, numbered, pods.WakeBackstop, time.Now().UTC(), 0)
		if err != nil || !taken {
			t.Fatalf("take the wake of the numbered agent = %t, %v; want it taken", taken, err)
		}
		return nil
	}); err != nil {
		t.Fatalf("wake the numbered agent: %v", err)
	}
	if open() != 0 {
		t.Fatalf("a wake of the numbered agent left the implementer backstop, want it dropped: it works the step")
	}
}

func TestAMessageWakeOfTheRolesOwnClaimLeavesTheStepWorkersBackstop(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	openRunningTree(t, st)
	readWorkerClaimFromPhases(st)
	own := rootToken(claim.RoleImplementer)
	numbered := secondAgentClaimToken(t, claim.RoleImplementer)
	for _, token := range []claim.Token{own, numbered} {
		if err := st.PutClaim(ctx, supervise.Claim{Token: token, Project: "legion", Tree: rootIssue, Issue: rootIssue,
			Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1, State: supervise.StateSuspended,
			SuspendedBy: supervise.SuspendedByReleased}); err != nil {
			t.Fatalf("seed the released claim %s: %v", token, err)
		}
	}
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: rootIssue, Role: claim.RoleImplementer,
			Claim: numbered, StepTask: "a", StepPlace: 1, Entry: 1})
	}); err != nil {
		t.Fatalf("seed the implementer's step for the numbered agent: %v", err)
	}
	at := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	if err := st.ArmPodBackstop(ctx, PodWakeBackstop{Project: "legion", Issue: rootIssue,
		Role: claim.RoleImplementer, ArmedAt: at, DueAt: at.Add(time.Hour)}); err != nil {
		t.Fatalf("arm the worker's backstop: %v", err)
	}
	open := func() []PodWakeBackstop {
		t.Helper()
		due, err := st.DuePodBackstops(ctx, "legion", at.Add(time.Hour))
		if err != nil {
			t.Fatalf("read the open backstops: %v", err)
		}
		return due
	}
	before := open()
	if len(before) != 1 {
		t.Fatalf("the worker has %d backstops before the message wake, want one", len(before))
	}
	armed := before[0]

	if may, err := st.MayWakeReleasedMessage(ctx, "legion", rootIssue, own, claim.RoleImplementer, 1); err != nil || !may {
		t.Fatalf("a message may wake the own claim = %t, %v; want true", may, err)
	}
	kept := open()
	if len(kept) != 1 || kept[0].ID != armed.ID || kept[0].Release != armed.Release ||
		!kept[0].ArmedAt.Equal(armed.ArmedAt) || !kept[0].DueAt.Equal(armed.DueAt) {
		t.Fatalf("the own claim's message wake left backstops %+v, want the worker's unchanged row %+v", kept, armed)
	}

	if may, err := st.MayWakeReleasedMessage(ctx, "legion", rootIssue, numbered, claim.RoleImplementer, 1); err != nil || !may {
		t.Fatalf("a message may wake the numbered worker = %t, %v; want true", may, err)
	}
	var left int
	if err := st.Pool().QueryRow(ctx, `select count(*) from pod_wake_backstops
		where project = $1 and issue = $2 and role = $3`,
		"legion", rootIssue, string(claim.RoleImplementer)).Scan(&left); err != nil {
		t.Fatalf("read the backstops after the worker's message wake: %v", err)
	}
	if left != 0 {
		t.Fatalf("the worker's message wake left %d backstops, want none", left)
	}
}

// ClosePodGoneResume closes the open resume of the one claim it names, not of its role, so a close
// for one claim of a role leaves a second claim's resume open (keyed by claim, not role). Two claims
// of one issue can hold one role (record.WorkerClaim): the implementer's own claim and a numbered
// agent `…-implementer-2`, each released and each with a resume of its own. A pod-gone close of the
// own claim's resume closes it and leaves the numbered agent's; a close by role would close both.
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
	if _, _, found, err := st.OpenPodResume(ctx, "legion", rootIssue, numbered); err != nil || !found {
		t.Fatalf("the numbered agent's open resume after the own claim's close = %t, %v; want it still open", found, err)
	}
}
