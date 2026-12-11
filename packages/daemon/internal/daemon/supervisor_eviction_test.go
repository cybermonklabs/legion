package daemon

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestSupervisorEvictsEachCleanRetirement(t *testing.T) {
	r := newIssueRig(t)
	for i := range 100 {
		issue := fmt.Sprintf("LEGION-%d", 10000+i)
		token, err := claim.NewToken(r.project, issue, claim.RoleTester)
		if err != nil {
			t.Fatal(err)
		}
		m, release, created, err := r.sup.Create(r.ctx, supervise.Claim{Token: token, Project: r.project, Tree: issue, Issue: issue, Role: claim.RoleTester, State: supervise.StateQueued}, "")
		if err != nil || !created {
			t.Fatalf("create %s: created=%t err=%v", token, created, err)
		}
		if err := m.Handle(r.ctx, supervise.RequestStop{Claim: token, By: supervise.SuspendedByOperator}); err != nil {
			t.Fatal(err)
		}
		release()
		if got := r.sup.count(); got != 0 {
			t.Fatalf("after retirement %d the supervisor retains %d machines", i, got)
		}
		if _, ok := r.sup.supervisedMember(token); ok {
			t.Fatalf("retired token %s still has an inbox", token)
		}
		if err := m.Handle(r.ctx, supervise.RequestStop{Claim: token, By: supervise.SuspendedByOperator}); !errors.Is(err, supervise.ErrEvicted) {
			t.Fatalf("stale machine returned %v, want ErrEvicted", err)
		}
	}
}

func TestMachineOfReturnsRetiredWithoutRememberingIt(t *testing.T) {
	db := newObservedRig(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = db.claims, db.claims
	ctx := context.Background()
	token, err := claim.NewToken(r.project, "LEGION-881", claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.claims.PutClaim(ctx, supervise.Claim{Token: token, Project: r.project, Tree: "LEGION-881", Issue: "LEGION-881", Role: claim.RoleTester, State: supervise.StateRetired, Session: "session-kept", SessionFile: "/sessions/kept.jsonl", Failure: "kept failure", FailureCause: supervise.CauseDied}); err != nil {
		t.Fatal(err)
	}
	m, release, found, err := r.sup.MachineOf(ctx, token)
	if err != nil || !found || m == nil || release == nil {
		t.Fatalf("MachineOf: machine=%v found=%t err=%v", m, found, err)
	}
	if got := m.Claim().State; got != supervise.StateRetired {
		t.Errorf("state = %s, want retired", got)
	}
	type createdClaim struct {
		machine *supervise.Machine
		release func()
		created bool
		err     error
	}
	created := make(chan createdClaim, 1)
	go func() {
		other, releaseOther, wasCreated, err := r.sup.Create(ctx, supervise.Claim{Token: token, Project: r.project, Tree: "LEGION-881", Issue: "LEGION-881", Role: claim.RoleTester, State: supervise.StateQueued}, "")
		created <- createdClaim{other, releaseOther, wasCreated, err}
	}()
	other := <-created
	if other.err != nil || other.created || other.machine != m || other.release == nil {
		t.Fatalf("Create on a pinned retired claim: machine=%p want %p, created=%t err=%v", other.machine, m, other.created, other.err)
	}
	release()
	if got := r.sup.count(); got != 1 {
		t.Errorf("releasing the lookup while Create holds a pin retained %d machines, want one", got)
	}
	if got := other.machine.Claim(); got.Session != "session-kept" || got.SessionFile != "/sessions/kept.jsonl" || got.Failure != "kept failure" {
		t.Errorf("the pinned stored claim lost its fields: %+v", got)
	}
	other.release()
	if got := r.sup.count(); got != 0 {
		t.Errorf("lookup retained %d machines after both releases, want none", got)
	}
	if _, ok := r.sup.supervisedMember(token); ok {
		t.Error("the released retired lookup retained an inbox")
	}
	_, _, found, err = r.sup.MachineOf(ctx, "legion-legion-legion-882-tester")
	if err != nil || found {
		t.Errorf("missing claim: found=%t err=%v", found, err)
	}
}
