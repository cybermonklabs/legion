package daemon

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestSupervisorEvictsEachCleanRetirement(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	other := testwait.Receive(t, "the Create on the pinned retired claim", created)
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

func TestConcurrentCreateAndLookupShareOnePinnedRetiredMachine(t *testing.T) {
	t.Parallel()
	db := newObservedRig(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = db.claims, db.claims
	ctx := context.Background()
	token, err := claim.NewToken(r.project, "LEGION-883", claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	stored := supervise.Claim{Token: token, Project: r.project, Tree: "LEGION-883", Issue: "LEGION-883", Role: claim.RoleTester,
		State: supervise.StateRetired, Session: "kept", SessionFile: "/sessions/kept.jsonl", Failure: "kept failure", FailureCause: supervise.CauseDied}
	if err := db.claims.PutClaim(ctx, stored); err != nil {
		t.Fatal(err)
	}
	type result struct {
		machine *supervise.Machine
		release func()
		err     error
		found   bool
		create  bool
	}
	const workers = 20
	start := make(chan struct{})
	results := make(chan result, workers)
	for i := range workers {
		go func(create bool) {
			<-start
			if create {
				m, release, created, err := r.sup.Create(ctx, supervise.Claim{Token: token, Project: r.project, Tree: stored.Tree,
					Issue: stored.Issue, Role: stored.Role, State: supervise.StateQueued}, "")
				results <- result{m, release, err, !created, true}
				return
			}
			m, release, found, err := r.sup.MachineOf(ctx, token)
			results <- result{m, release, err, found, false}
		}(i%2 == 0)
	}
	close(start)
	var machine *supervise.Machine
	var releases []func()
	var heldCreate func()
	for range workers {
		got := testwait.Receive(t, "a concurrent Create or lookup", results)
		if got.release != nil {
			if got.create && heldCreate == nil {
				heldCreate = got.release
			} else {
				releases = append(releases, got.release)
			}
			defer got.release()
		}
		if got.err != nil || !got.found || got.machine == nil || got.release == nil {
			t.Errorf("concurrent lookup returned machine=%v found=%t err=%v", got.machine, got.found, got.err)
			continue
		}
		if machine == nil {
			machine = got.machine
		} else if machine != got.machine {
			t.Errorf("concurrent lookups returned distinct machines: %p and %p", machine, got.machine)
		}
	}
	if machine == nil || heldCreate == nil || len(releases) != workers-1 {
		t.Fatal("not every lookup acquired a machine and a pin")
	}
	for _, release := range releases {
		release()
	}
	if got := r.sup.count(); got != 1 {
		t.Errorf("the last pin held %d machines, want one", got)
	}
	if got := machine.Claim(); got.Session != stored.Session || got.SessionFile != stored.SessionFile || got.Failure != stored.Failure {
		t.Errorf("the stored session or failure changed: %+v", got)
	}
	heldCreate()
	if got := r.sup.count(); got != 0 {
		t.Errorf("the released retired claim retained %d machines", got)
	}
}
