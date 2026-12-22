//go:build linux

package daemon

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type gatedAdmission struct {
	supervise.Store
	token   claim.Token
	entered chan struct{}
	gate    chan struct{}
	calls   atomic.Int64
}

func (s *gatedAdmission) AdmitClaim(ctx context.Context, c supervise.Claim) (supervise.Claim, error) {
	if c.Token == s.token {
		if s.calls.Add(1) == 1 {
			close(s.entered)
		}
		select {
		case <-s.gate:
		case <-ctx.Done():
			return supervise.Claim{}, ctx.Err()
		}
	}
	return s.Store.AdmitClaim(ctx, c)
}

type createdMachine struct {
	machine *supervise.Machine
	release func()
	created bool
	err     error
}

func createInGoroutine(ctx context.Context, s *supervisor, c supervise.Claim) <-chan createdMachine {
	done := make(chan createdMachine, 1)
	go func() {
		m, release, created, err := s.Create(ctx, c)
		done <- createdMachine{m, release, created, err}
	}()
	return done
}

// requireUnrelatedCreateAndLookup fails the test unless a Create of a claim of another issue, and
// a lookup of existing, a claim of the held Create's issue, each finish while the held Create
// waits.
func requireUnrelatedCreateAndLookup(t *testing.T, r *issueRig, existing claim.Token) {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		issue := "LEGION-211"
		token, err := claim.NewToken(r.project, issue, claim.RoleTester)
		if err != nil {
			done <- err
			return
		}
		_, release, created, err := r.sup.Create(r.ctx, supervise.Claim{Token: token, Project: r.project, Tree: issue, Issue: issue, Role: claim.RoleTester, State: supervise.StateQueued})
		if err != nil {
			done <- err
			return
		}
		defer release()
		if !created {
			done <- errors.New("unrelated claim was not created")
			return
		}
		if _, found := r.sup.Machine(existing); !found {
			done <- fmt.Errorf("the supervisor holds no machine of %s", existing)
			return
		}
		done <- nil
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("an unrelated Create or a lookup of another claim of the issue waited for the held Create")
	}
}

func createExistingForLockTest(t *testing.T, r *issueRig) claim.Token {
	t.Helper()
	token := mustClaimToken(t, "LEGION-209", claim.RoleArchitect)
	_, release, created, err := r.sup.Create(r.ctx, supervise.Claim{Token: token, Project: r.project, Tree: "LEGION-209", Issue: "LEGION-209", Role: claim.RoleArchitect, State: supervise.StateQueued})
	if err != nil || !created || release == nil {
		t.Fatalf("create existing claim: created=%t err=%v", created, err)
	}
	release()
	return token
}

func TestACreateThatWaitsOnTheStoreHoldsNoOtherClaim(t *testing.T) {
	t.Parallel()
	r := newIssueRig(t)
	existing := createExistingForLockTest(t, r)
	token := mustClaimToken(t, "LEGION-209", claim.RoleTester)
	c := supervise.Claim{Token: token, Project: r.project, Tree: "LEGION-209", Issue: "LEGION-209", Role: claim.RoleTester, State: supervise.StateQueued}
	gate := &gatedAdmission{Store: r.sup.deps.Store, token: token, entered: make(chan struct{}), gate: make(chan struct{})}
	r.sup.deps.Store = gate
	var closeGate sync.Once
	t.Cleanup(func() { closeGate.Do(func() { close(gate.gate) }) })
	first := createInGoroutine(r.ctx, r.sup, c)
	select {
	case <-gate.entered:
	case <-time.After(time.Second):
		t.Fatal("the first Create did not reach admission")
	}
	requireUnrelatedCreateAndLookup(t, r, existing)
	waiting, cancel := context.WithTimeout(r.ctx, 200*time.Millisecond)
	defer cancel()
	_, release, created, err := r.sup.Create(waiting, c)
	if release != nil {
		release()
	}
	if !errors.Is(err, context.DeadlineExceeded) || created {
		t.Fatalf("second Create while the first is held: created=%t err=%v", created, err)
	}
	if got := gate.calls.Load(); got != 1 {
		t.Fatalf("the same token entered admission %d times while held, want one", got)
	}
	second := createInGoroutine(r.ctx, r.sup, c)
	closeGate.Do(func() { close(gate.gate) })
	a := testwait.Receive(t, "the first Create", first)
	b := testwait.Receive(t, "the second Create", second)
	if a.release != nil {
		defer a.release()
	}
	if b.release != nil {
		defer b.release()
	}
	if a.err != nil || b.err != nil || !a.created || b.created || a.machine == nil || a.machine != b.machine {
		t.Fatalf("first Create: %+v; second Create: %+v; want one new shared machine", a, b)
	}
	if got := gate.calls.Load(); got != 1 {
		t.Fatalf("the same token entered admission %d times, want one", got)
	}
	again, releaseAgain, createdAgain, err := r.sup.Create(r.ctx, c)
	if releaseAgain != nil {
		defer releaseAgain()
	}
	if err != nil || createdAgain || again != a.machine || gate.calls.Load() != 1 {
		t.Fatalf("Create of supervised claim: machine=%p created=%t calls=%d err=%v", again, createdAgain, gate.calls.Load(), err)
	}
}

func TestACreateOfASupervisedClaimDoesNotReadOrWriteTheStore(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	trace := &claimsTrace{}
	st := tracedStore(t, cfg.PostgresDSN, trace)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	token := mustClaimToken(t, "LEGION-209", claim.RoleTester)
	c := supervise.Claim{Token: token, Project: r.project, Tree: "LEGION-209", Issue: "LEGION-209", Role: claim.RoleTester, State: supervise.StateQueued}
	if err := st.PutClaim(r.ctx, c); err != nil {
		t.Fatal(err)
	}
	existing, release, found, err := r.sup.MachineOf(r.ctx, token)
	if err != nil || !found || release == nil {
		t.Fatalf("load stored claim: found=%t err=%v", found, err)
	}
	defer release()
	mark := trace.mark()
	again, releaseAgain, created, err := r.sup.Create(r.ctx, c)
	if releaseAgain != nil {
		defer releaseAgain()
	}
	if err != nil || created || again != existing {
		t.Fatalf("Create of supervised claim: machine=%p want %p, created=%t err=%v", again, existing, created, err)
	}
	if sent := trace.since(mark); len(sent) != 0 {
		t.Fatalf("Create of supervised claim sent %d database statements: %+v", len(sent), sent)
	}
}
