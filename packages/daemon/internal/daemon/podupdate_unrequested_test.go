package daemon

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	olderDraining = "image legion-worker:v22.16.2, now legion-worker:v22.17.0"
	olderBreaking = runtime.BreakingDrift + "account default, now legion-worker"
)

func inOlderRound(role podUpdateRole, reasons string) podUpdateRole {
	role.round, role.reasons = podUpdateRound, reasons
	return role
}

func (r *podUpdateRig) walk() {
	r.t.Helper()
	claims, err := r.sup.LiveClaims(r.ctx)
	if err != nil {
		r.t.Fatalf("read the live claims for the walk: %v", err)
	}
	r.s.reconcilePodUpdates(r.ctx, claims)
	r.settleAll()
}

func (r *podUpdateRig) wantLeftAlone(what string) {
	r.t.Helper()
	r.wantNoRound(what)
	if byIssue, atLaunch := r.issueReplacements(), r.rt.CallsOf("ReplaceRoundPodAtLaunch"); len(byIssue)+len(atLaunch) > 0 {
		r.t.Errorf("%s: the pod was replaced by issue %d times and at a launch %d times, want never", what, len(byIssue), len(atLaunch))
	}
}

func TestNoDifferenceOfARunningPodOpensARound(t *testing.T) {
	t.Parallel()
	for _, declared := range runtime.DriftDeclarations() {
		t.Run(string(declared.Kind), func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
			rig.driftsBy(runtime.DriftReason{Kind: declared.Kind, Text: string(declared.Kind) + " held, now handed"})
			for range 5 {
				rig.walk()
				rig.clock.advance(time.Minute)
			}
			rig.wantLeftAlone("five walks over a pod that differs by its " + string(declared.Kind))
		})
	}
}

func TestARoundThatNoRequestOpenedEndsAndItsPodStays(t *testing.T) {
	t.Parallel()
	for name, reasons := range map[string]string{"over drift that drains": olderDraining, "over drift that breaks the pod": olderBreaking} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			answered := inOlderRound(readyWorker(claim.RoleImplementer), reasons)
			answered.signalled = true
			unasked := inOlderRound(readyWorker(claim.RoleTester), reasons)
			unasked.unasked = true
			rig := newPodUpdateRig(t, answered, unasked)
			rig.clockAt(podUpdateBound.Add(time.Minute))
			rig.handle(claim.RoleImplementer, supervise.RequestDeliver{Claim: rig.tokens[claim.RoleImplementer], ID: "outbox:7",
				Task: "push work 2", Phase: phase.Implementing, Generation: 1})
			if sent := rig.prompts()[claim.RoleImplementer]; sent != 0 {
				t.Fatalf("the implementer got %d prompts before its round ended, want its task held: this case needs the hold", sent)
			}
			rig.walk()
			rig.wantLeftAlone("the first walk, past the bound of an older daemon's round")
			if sent := rig.prompts()[claim.RoleImplementer]; sent != 1 {
				t.Fatalf("the implementer got %d prompts once its round ended, want the task the round held back", sent)
			}
		})
	}
}

func TestAnAskOfARoundThatNoRequestOpenedIsNotSent(t *testing.T) {
	t.Parallel()
	member := readyWorker(claim.RoleImplementer)
	member.round, member.unasked = podUpdateRound, true
	rig := newPodUpdateRig(t, member)
	rig.tick()
	rows := rig.rows("update_ask")
	if len(rows) != 1 {
		t.Fatalf("the requested round queued %d asks, want one: this case needs a queued ask", len(rows))
	}
	if _, err := rig.pool.Exec(rig.ctx, "update claims set update_reasons = $1", olderBreaking); err != nil {
		t.Fatalf("make the round an older daemon's: %v", err)
	}
	next := rig.restart()
	next.runAsk(rows[0])
	if sent := next.deliveredTo(claim.RoleImplementer); sent != 0 {
		t.Fatalf("the ask of an older daemon's round reached the implementer %d times, want never", sent)
	}
}

func TestALaunchReplacesNoPodUnderARoundThatNoRequestOpened(t *testing.T) {
	t.Parallel()
	const role = claim.RoleTester
	rig := newPodUpdateRig(t, inOlderRound(releasedUnasked(role), olderBreaking))
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rig.clockAt(podUpdateBound.Add(time.Minute))
	rig.intoRoundPod(role)
	loc, err := rig.rt.Resume(rig.ctx, nil, runtime.SpawnSpec{Claim: rig.tokens[role], Issue: podUpdateIssue, Repository: ghrepo.MustParse(podUpdateRepo)})
	if err != nil || loc.Sandbox == nil || loc.Sandbox.PodUID != podUpdatePod {
		t.Fatalf("a launch before the first walk = %+v, %v; want it in the pod %s it stands in", loc, err, podUpdatePod)
	}
	rig.settleAll()
	rig.wantLeftAlone("the launch, which read the older daemon's round")
}

type unreadableRowStore struct {
	supervise.Store
	mu      sync.Mutex
	refuses bool
}

func (s *unreadableRowStore) refusing(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refuses = on
}

func (s *unreadableRowStore) refused() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.refuses {
		return nil
	}
	return &pgconn.PgError{Code: "23514", Message: "the row is refused"}
}

func (s *unreadableRowStore) PutClaim(ctx context.Context, c supervise.Claim) (bool, error) {
	if err := s.refused(); err != nil {
		return false, err
	}
	return s.Store.PutClaim(ctx, c)
}

func (s *unreadableRowStore) ReadClaim(ctx context.Context, token claim.Token) (supervise.Claim, bool, error) {
	if err := s.refused(); err != nil {
		return supervise.Claim{}, false, errors.New("the row cannot be read")
	}
	return s.Store.ReadClaim(ctx, token)
}

func TestTheEndOfARoundThatNoRequestOpenedIsRepeatedUntilTheClaimTakesIt(t *testing.T) {
	t.Parallel()
	const role = claim.RoleImplementer
	var rows *unreadableRowStore
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{claimStore: func(st supervise.Store) supervise.Store {
		rows = &unreadableRowStore{Store: st}
		return rows
	}}, inOlderRound(readyWorker(role), olderBreaking))
	rows.refusing(true)
	rig.walk()
	rig.walk()
	if c := rig.claimOf(role); c.UpdateRound != podUpdateRound {
		t.Fatalf("the claim whose row can be neither written nor read records the round %q, want %s: this case needs the end lost", c.UpdateRound, podUpdateRound)
	}
	rows.refusing(false)
	rig.clock.advance(time.Minute)
	if fired := rig.clock.fireKind(supervise.TimerReread); fired != 1 {
		t.Fatalf("%d reads of the row were due, want one", fired)
	}
	rig.settleAll()
	rig.clock.advance(time.Minute)
	rig.walk()
	rig.wantLeftAlone("the walk after the claim's row was read again")
}

func TestAClaimThatComesBackInARoundThatNoRequestOpenedLeavesIt(t *testing.T) {
	t.Parallel()
	const role = claim.RoleImplementer
	rig := newPodUpdateRig(t, inOlderRound(answeredThenSuspended(role), olderBreaking))
	status := func(to string) {
		t.Helper()
		if _, err := rig.pool.Exec(rig.ctx, "update issues set status = $1 where key = $2", to, podUpdateIssue); err != nil {
			t.Fatalf("move the issue to %s: %v", to, err)
		}
	}
	status("done")
	rig.walk()
	if stored := rig.storedRound(role); stored != podUpdateRound {
		t.Fatalf("the claim of a done issue is stored in round %q, want %s: this case needs a claim no walk read", stored, podUpdateRound)
	}
	status("in_progress")
	rig.walk()
	rig.wantLeftAlone("the walk after the issue came back")
	if stored := rig.storedRound(role); stored != "" {
		t.Fatalf("the claim is still stored in round %q, want none", stored)
	}
}

func TestARequestOverARoundThatNoRequestOpenedOpensItsOwn(t *testing.T) {
	t.Parallel()
	const role = claim.RoleImplementer
	rig := newPodUpdateRig(t, inOlderRound(readyWorker(role), olderDraining))
	newPodUpdateRoute(t, rig.s, rig.sup, quietLogger()).answered(podUpdateIssue, requestedRound)
	rig.awaitClaim(role, "the requested round", func(c supervise.Claim) bool {
		return c.UpdateRound == podUpdateRound && c.UpdateReasons == requestedPodUpdateReasons
	})
	rig.walk()
	if c := rig.claimOf(role); c.UpdateRound != podUpdateRound {
		t.Fatalf("the walk after the request left the claim in round %q, want the requested round %s", c.UpdateRound, podUpdateRound)
	}
}

func TestAWalkOverAnOlderReadingOfTheClaimsLeavesARequestedRoundOpen(t *testing.T) {
	t.Parallel()
	const role = claim.RoleImplementer
	rig := newPodUpdateRig(t, inOlderRound(readyWorker(role), olderBreaking))
	older, err := rig.sup.LiveClaims(rig.ctx)
	if err != nil {
		t.Fatal(err)
	}
	newPodUpdateRoute(t, rig.s, rig.sup, quietLogger()).answered(podUpdateIssue, requestedRound)
	rig.awaitClaim(role, "the requested round", func(c supervise.Claim) bool { return c.UpdateReasons == requestedPodUpdateReasons })
	rig.s.reconcilePodUpdates(rig.ctx, older)
	rig.settleAll()
	if c := rig.claimOf(role); c.UpdateRound != podUpdateRound || c.UpdateReasons != requestedPodUpdateReasons {
		t.Fatalf("a walk over claims read before the request left the claim in round %q for %q, want the requested round open", c.UpdateRound, c.UpdateReasons)
	}
}
