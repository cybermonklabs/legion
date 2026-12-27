package daemon

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/wait"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	olderDraining = "image legion-worker:v22.16.2, now legion-worker:v22.17.0"
	olderBreaking = runtime.BreakingDrift + "account default, now legion-worker"
)

func inOlderRound(role podUpdateRole, reasons string) podUpdateRole {
	role.round, role.reasons, role.older = podUpdateRound, reasons, true
	return role
}

func (r *podUpdateRig) wantLeftAlone(what string) {
	r.t.Helper()
	r.wantNoRound(what)
	if byIssue, atLaunch := r.issueReplacements(), r.rt.CallsOf("ReplaceRoundPodAtLaunch"); len(byIssue)+len(atLaunch) > 0 {
		r.t.Errorf("%s: the pod was replaced by issue %d times and at a launch %d times, want never", what, len(byIssue), len(atLaunch))
	}
}

func TestNoDifferenceOfAPodOpensARoundWhileNoRoleWaitsForIt(t *testing.T) {
	t.Parallel()
	for _, declared := range runtime.DriftDeclarations() {
		t.Run(string(declared.Kind), func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
			rig.driftsBy(driftOf(declared.Kind))
			for range 5 {
				rig.walk()
				rig.clock.advance(time.Minute)
			}
			rig.wantLeftAlone("five sweeps over a pod that differs by its " + string(declared.Kind))
		})
	}
}

func TestALaunchRefusedForItsPodOpensTheRound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		kind  runtime.DriftKind
		opens bool
	}{
		{name: "another session store", kind: runtime.DriftSessionStore, opens: true},
		{name: "no exchange identity", kind: runtime.DriftExchangeIdentity, opens: true},
		{name: "Codex, over another account", kind: runtime.DriftAccount, opens: true},
		{name: "Codex, over another image", kind: runtime.DriftImage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
			refusals := rig.refuseLaunches()
			rig.driftsBy(driftOf(tc.kind))
			rig.walk()
			rig.wantLeftAlone("a sweep before the tester's launch was refused")

			rig.goneRefused(refusals, claim.RoleTester, podUpdatePod, false)
			rig.walk()
			if !tc.opens {
				rig.wantLeftAlone("a sweep after the tester's launch was refused, over a drift that opens no round")
				return
			}
			c := rig.claimOf(claim.RoleImplementer)
			if want := runtime.DriftReasons{driftOf(tc.kind)}.String() + awaitedRoundMark; c.UpdateRound != podUpdateRound || c.UpdateReasons != want {
				t.Errorf("the implementer records round %q for %q, want the round %s for %q", c.UpdateRound, c.UpdateReasons, podUpdateRound, want)
			}
		})
	}
}

func TestAnOlderRoundThatNoRoleWaitsForEndsAndItsPodStays(t *testing.T) {
	t.Parallel()
	for name, reasons := range map[string]string{"over a drift that drains": olderDraining, "over a drift that breaks the pod": olderBreaking, "with no reasons": ""} {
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
			rig.wantLeftAlone("the first sweep, past the bound of an older round")
			if sent := rig.prompts()[claim.RoleImplementer]; sent != 1 {
				t.Fatalf("the implementer got %d prompts once its round ended, want the task the round held back", sent)
			}
		})
	}
}

func TestAnOlderRoundOverAPodNoClaimRecordsEnds(t *testing.T) {
	t.Parallel()
	member := answeredThenSuspended(claim.RoleImplementer)
	rig := newPodUpdateRig(t, inOlderRound(member, olderBreaking))
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rig.walk()
	rig.wantLeftAlone("the first sweep over an older round whose every role had answered")
}

func TestTheAskOfAnOlderRoundWaitsForTheSweepThatDecidesTheRound(t *testing.T) {
	t.Parallel()
	member := readyWorker(claim.RoleImplementer)
	member.round, member.reasons, member.unasked = podUpdateRound, podUpdateDrift, true
	rig := newPodUpdateRig(t, member)
	rig.walk()
	rows := rig.rows(record.OutboxKindUpdateAsk)
	if len(rows) != 1 {
		t.Fatalf("the open round queued %d asks, want one: this case needs a queued ask", len(rows))
	}
	rig.sup.stop()
	if _, err := rig.pool.Exec(rig.ctx, "update claims set update_reasons = $1", olderBreaking); err != nil {
		t.Fatalf("make the round an older one: %v", err)
	}
	next := rig.restart()
	if err := next.lane.execute(next.ctx, rows[0]); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("the ask of an older round answered %v before the first sweep, want it to wait", err)
	}
	next.walk()
	if err := next.lane.execute(next.ctx, rows[0]); err != nil {
		t.Fatalf("the ask answered %v once the sweep had ended its round, want it finished", err)
	}
	if sent := next.deliveredTo(claim.RoleImplementer); sent != 0 {
		t.Fatalf("the ask of an older round reached the implementer %d times, want never", sent)
	}
}

func TestALaunchBeforeTheFirstSweepReplacesNoPodUnderAnOlderRound(t *testing.T) {
	t.Parallel()
	const role = claim.RoleTester
	rig := newPodUpdateRig(t, inOlderRound(releasedUnasked(role), olderBreaking))
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rig.clockAt(podUpdateBound.Add(time.Minute))
	rig.intoRoundPod(role)
	loc, err := rig.rt.Resume(rig.ctx, nil, runtime.SpawnSpec{Claim: rig.tokens[role], Issue: podUpdateIssue, Repository: ghrepo.MustParse(podUpdateRepo)})
	if err != nil || loc.Sandbox == nil || loc.Sandbox.PodUID != podUpdatePod {
		t.Fatalf("a launch before the first sweep = %+v, %v; want it in the pod %s it stands in", loc, err, podUpdatePod)
	}
	rig.walk()
	rig.wantLeftAlone("the first sweep after the launch")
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

func TestTheEndOfARoundIsRepeatedUntilTheClaimTakesIt(t *testing.T) {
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
		t.Fatalf("the claim whose row can be neither written nor read records round %q, want %s: this case needs the end lost", c.UpdateRound, podUpdateRound)
	}
	rows.refusing(false)
	rig.clock.advance(time.Minute)
	if fired := rig.clock.fireKind(supervise.TimerReread); fired != 1 {
		t.Fatalf("%d reads of the row were due, want one", fired)
	}
	rig.settleAll()
	rig.clock.advance(time.Minute)
	rig.walk()
	rig.wantLeftAlone("the sweep after the claim's row was read again")
}

func TestAClaimThatComesBackInAnOlderRoundLeavesIt(t *testing.T) {
	t.Parallel()
	const role = claim.RoleImplementer
	rig := newPodUpdateRig(t, inOlderRound(answeredThenSuspended(role), olderBreaking))
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	live := func() {
		t.Helper()
		claims, err := rig.sup.LiveClaims(rig.ctx)
		if err != nil {
			t.Fatalf("read the live claims: %v", err)
		}
		rig.s.reconcilePodUpdates(rig.ctx, claims)
		rig.settleAll()
	}
	status := func(to string) {
		t.Helper()
		if _, err := rig.pool.Exec(rig.ctx, "update issues set status = $1 where key = $2", to, podUpdateIssue); err != nil {
			t.Fatalf("move the issue to %s: %v", to, err)
		}
	}
	status("done")
	live()
	if stored := rig.storedRound(role); stored != podUpdateRound {
		t.Fatalf("the claim of a done issue is stored in round %q, want %s: this case needs a claim the first sweep did not read", stored, podUpdateRound)
	}
	status("in_progress")
	live()
	rig.wantLeftAlone("the sweep after the issue came back")
	if stored := rig.storedRound(role); stored != "" {
		t.Fatalf("the claim is still stored in round %q, want none", stored)
	}
}

func TestARequestOverAnOlderRoundMakesItTheControllers(t *testing.T) {
	t.Parallel()
	const role = claim.RoleImplementer
	rig := newPodUpdateRig(t, inOlderRound(readyWorker(role), olderBreaking))
	older, err := snapshotClaims(rig.ctx, rig.st, rig.sup.project)
	if err != nil {
		t.Fatal(err)
	}
	newPodUpdateRoute(t, rig.s, rig.sup, quietLogger()).answered(podUpdateIssue, api.PodUpdateResponse{Round: podUpdateRound, Reasons: requestedPodUpdateReasons})
	rig.s.reconcilePodUpdates(rig.ctx, older)
	rig.settleAll()
	rig.walk()
	if c := rig.claimOf(role); c.UpdateRound != podUpdateRound || c.UpdateReasons != requestedPodUpdateReasons {
		t.Fatalf("after a sweep over claims read before the request, the claim records round %q for %q, want the round %s for the controller's request",
			c.UpdateRound, c.UpdateReasons, podUpdateRound)
	}
}

func TestASweepOverAnOlderReadingLeavesTheNextRoundOfThePodOpen(t *testing.T) {
	t.Parallel()
	const role = claim.RoleImplementer
	rig := newPodUpdateRig(t, inOlderRound(readyWorker(role), olderBreaking))
	older, err := snapshotClaims(rig.ctx, rig.st, rig.sup.project)
	if err != nil {
		t.Fatal(err)
	}
	rig.walk()
	rig.wantLeftAlone("the sweep that ended the older round")
	rig.clock.advance(time.Minute)
	newPodUpdateRoute(t, rig.s, rig.sup, quietLogger()).answered(podUpdateIssue, requestedRound)
	rig.awaitRound(role, podUpdateRound)
	rig.s.reconcilePodUpdates(rig.ctx, older)
	rig.settleAll()
	rig.walk()
	if c := rig.claimOf(role); c.UpdateRound != podUpdateRound || c.UpdateReasons != requestedPodUpdateReasons {
		t.Fatalf("after a sweep over claims read before the older round ended, the claim records round %q for %q, want the requested round open", c.UpdateRound, c.UpdateReasons)
	}
	if logs := rig.logs.String(); !strings.Contains(logs, olderRoundEndsLine) {
		t.Fatalf("no sweep ended the older round, so this case proves nothing:\n%s", logs)
	}
}
