package daemon

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// issueRowPhase is the phase an issues row a test writes at status stands at: done for a status
// that takes the issue out of the workflow for good (record.LeftWorkflowForGood), implementing for
// any other.
func issueRowPhase(status string) string {
	if record.LeftWorkflowForGood(status) {
		return "done"
	}
	return "implementing"
}

// putIssueRow writes the issues row of key, an issue of tree under the Dispatch project project,
// at status: in the workflow ("in_progress"), or out of it for good (done, triage or icebox), which
// marks each queued claim of key over (the store's issues_status_moves_claims_over). A claim of an
// issue the store holds no row of is never over.
func putIssueRow(t testing.TB, pool *store.Pool, project, tree, key, status string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, $2, $3, $1, $4, 1, $5, 'm', 1)`, key, tree, project, issueRowPhase(status), status); err != nil {
		t.Fatalf("write the issue %s at %s: %v", key, status, err)
	}
}

// moveIssueRow moves the issues row of key to status, as putIssueRow writes one. The store's
// trigger moves the over mark of each queued claim of key in the same statement, and a machine of
// such a claim learns the mark from the answer of its own next claim write (supervise.Store):
// nothing here tells it.
func moveIssueRow(t testing.TB, pool *store.Pool, key, status string) {
	t.Helper()
	tag, err := pool.Exec(context.Background(), `update issues set status = $2, phase = $3 where key = $1`, key, status, issueRowPhase(status))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("move the issue %s to %s: %d rows, %v", key, status, tag.RowsAffected(), err)
	}
}

// A claim the operator stops after its issue is done is queued and over, and its machine leaves
// the supervisor as its last pin is released: 100 times over, a claim created queued on an issue
// in the workflow, its issue then done, stopped while its creation's pin is held and then released
// leaves no machine and no inbox, and the machine the creation returned answers ErrEvicted. The
// stop's own write answers the over mark its row was left with (supervise.Store.PutClaim).
func TestSupervisorEvictsEachCleanOverClaim(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	st := openClaimsStore(t, pool)
	r := newIssueRig(t)
	onTheClaimsStore(r.sup, st, false)
	const tree = "LEGION-998"
	if _, err := st.OpenTreeLifecycle(r.ctx, r.project, tree, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	for i := range 100 {
		issue := fmt.Sprintf("LEGION-%d", 10000+i)
		putIssueRow(t, pool, "LEGION", tree, issue, "in_progress")
		token, err := claim.NewToken(r.project, issue, claim.RoleTester)
		if err != nil {
			t.Fatal(err)
		}
		m, release, created, err := r.sup.Create(r.ctx, supervise.Claim{Token: token, Project: r.project, Tree: tree, Issue: issue, Role: claim.RoleTester, State: supervise.StateQueued}, "")
		if err != nil || !created {
			t.Fatalf("create %s: created=%t err=%v", token, created, err)
		}
		if c := m.Claim(); supervise.ClaimOver(&c) {
			t.Fatalf("UNKNOWN: %s is over as created, on an issue in the workflow, so its stop cannot show what makes it over", token)
		}
		moveIssueRow(t, pool, issue, record.DoneStatus)
		if err := m.Handle(r.ctx, supervise.RequestStop{Claim: token, By: supervise.AskedByOperator}); err != nil {
			t.Fatal(err)
		}
		release()
		if got := r.sup.count(); got != 0 {
			t.Fatalf("after the stop of over claim %d the supervisor retains %d machines", i, got)
		}
		if _, ok := r.sup.supervisedMember(token); ok {
			t.Fatalf("over token %s still has an inbox", token)
		}
		if err := m.Handle(r.ctx, supervise.RequestStop{Claim: token, By: supervise.AskedByOperator}); !errors.Is(err, supervise.ErrEvicted) {
			t.Fatalf("stale machine returned %v, want ErrEvicted", err)
		}
	}
}

func TestMachineOfReturnsAnOverClaimWithoutRememberingIt(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	st := openClaimsStore(t, pool)
	r := newIssueRig(t)
	onTheClaimsStore(r.sup, st, false)
	ctx := context.Background()
	token, err := claim.NewToken(r.project, "LEGION-881", claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	putIssueRow(t, pool, "LEGION", "LEGION-881", "LEGION-881", "in_progress")
	putOverClaim(t, st, pool, supervise.Claim{Token: token, Project: r.project, Tree: "LEGION-881", Issue: "LEGION-881", Role: claim.RoleTester,
		Session: "session-kept", SessionFile: "/sessions/kept.jsonl", Failure: "kept failure", FailureCause: supervise.CauseDied})
	m, release, found, err := r.sup.MachineOf(ctx, token)
	if err != nil || !found || m == nil || release == nil {
		t.Fatalf("MachineOf: machine=%v found=%t err=%v", m, found, err)
	}
	if got := m.Claim(); !supervise.ClaimOver(&got) {
		t.Errorf("state = %s, over = %t, want queued and over", got.State, got.Over)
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
		t.Fatalf("Create on a pinned over claim: machine=%p want %p, created=%t err=%v", other.machine, m, other.created, other.err)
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
		t.Error("the released over lookup retained an inbox")
	}
	_, _, found, err = r.sup.MachineOf(ctx, "legion-legion-legion-882-tester")
	if err != nil || found {
		t.Errorf("missing claim: found=%t err=%v", found, err)
	}
}

func TestConcurrentCreateAndLookupShareOnePinnedOverMachine(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	st := openClaimsStore(t, pool)
	r := newIssueRig(t)
	onTheClaimsStore(r.sup, st, false)
	ctx := context.Background()
	token, err := claim.NewToken(r.project, "LEGION-883", claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	putIssueRow(t, pool, "LEGION", "LEGION-883", "LEGION-883", "in_progress")
	stored := putOverClaim(t, st, pool, supervise.Claim{Token: token, Project: r.project, Tree: "LEGION-883", Issue: "LEGION-883", Role: claim.RoleTester,
		Session: "kept", SessionFile: "/sessions/kept.jsonl", Failure: "kept failure", FailureCause: supervise.CauseDied})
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
		got := <-results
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
		t.Errorf("the released over claim retained %d machines", got)
	}
}
