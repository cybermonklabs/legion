package daemon

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

type orderPause struct{ id atomic.Int64 }

func (p *orderPause) Paused() (int64, bool) {
	id := p.id.Load()
	return id, id != 0
}

type roundPodEnd int

const (
	endBySweep roundPodEnd = iota
	endThroughAProcess
	endPodGone
	endRecreated
	endRecreatedRefusing
	endAtALaunch
	endByIssue
)

func (e roundPodEnd) String() string {
	return [...]string{
		"the sweep replaces the pod through a waiting claim",
		"the sweep replaces the pod through the tester's process",
		"the pod goes on its own",
		"the pod is recreated with the exchange identity",
		"the pod is recreated without it and refuses the retry again",
		"a launch replaces the pod",
		"the sweep replaces the pod by issue",
	}[e]
}

type memberKind int

const (
	answeredInPod memberKind = iota
	unansweredInPod
	lostSessionInPod
	neverInPod
	registeredElsewhere
	freshElsewhere
	restartRegistered
	restartUnknown
	restartEmpty
	pausedNeverRun
	releasedOnce
	releasedChain
	releasedKeptVolume
	wokenRefused
	wokenIntoPod
	daemonTakeoverRefused
	daemonTakeoverIntoPod
	releasedLostSession
	neverRunSuspended
	daemonTakeoverPodWent
	wokenParked
	wokenReplacesThePod
	daemonStoppedRefused
	daemonStoppedHeld
	releasedKeptLaterPod
	daemonStoppedKeptVolume
	firstOfVolumeElsewhere
	daemonTakeoverKeptHeld
	daemonSuspendedWokenKept
)

func (k memberKind) String() string {
	return [...]string{
		"an agent of it registered in the pod and it answered",
		"an agent of it registered in the pod and it did not answer",
		"an agent of it registered in the pod, then it lost its session and was refused with none",
		"it was refused for the pod with no session and never registered there",
		"it was refused for the pod with no session, then registered in the pod in its place",
		"an agent of it registered in the pod, then it started fresh in the pod in its place",
		"after a restart over a stored claim whose registered agent runs in the pod, read as unknown",
		"after a restart over a stored claim that shows an abandoned session",
		"after a restart over a stored claim that shows no session",
		"it was refused for the pod with no session, stopped by a pause, and refused again after a resume",
		"an idle release suspended it in an earlier pod, and the pod is not of a kept volume",
		"an idle release suspended it in an earlier pod, and it stayed suspended through a second release",
		"an idle release suspended it in an earlier pod of the kept volume the pod mounts",
		"an idle release suspended it, and its wake was refused for the pod before its agent registered",
		"an idle release suspended it, and its wake came up in the pod before its agent registered",
		"an idle release suspended it, the daemon took it over, and its resume was refused for the pod before its agent registered",
		"an idle release suspended it, the daemon took it over, and its resume came up in the pod before its agent registered",
		"an idle release suspended it in an earlier pod, and its session was forgotten during the round",
		"it was refused for the pod with no session, never registered, and the daemon suspended it",
		"an idle release suspended it, the daemon took it over, and the pod went or was recreated before the daemon's resume",
		"an idle release suspended it, and the wake pacing parked its wake's launch before any pod",
		"an idle release suspended it, and its wake's own launch replaced the pod",
		"the daemon suspended it before an idle release of its pod, and its resume by rule was refused for the pod",
		"the daemon suspended it before an idle release of its pod, and it was never resumed",
		"an idle release suspended it in an earlier pod of the kept volume the pod mounts, a pod of that volume came between them, and the round's end deletes the volume",
		"the daemon suspended it after its agent ran in an earlier pod of the kept volume the pod mounts, with no release, and the round's end deletes the volume",
		"it was refused for the first pod of a kept volume with no session, then registered in the next pod of that volume",
		"an idle release suspended it in an earlier pod of the kept volume the pod mounts, the daemon took it over, and it stayed suspended",
		"an idle release suspended it in an earlier pod of the kept volume the pod mounts, its wake was refused for the pod before its agent registered, and the daemon suspended it before its launch reached any pod",
	}[k]
}

func (k memberKind) suspended() bool {
	switch k {
	case releasedOnce, releasedChain, releasedKeptVolume, wokenRefused, wokenIntoPod,
		daemonTakeoverRefused, daemonTakeoverIntoPod,
		releasedLostSession, neverRunSuspended, daemonTakeoverPodWent,
		wokenParked, wokenReplacesThePod, daemonStoppedRefused, daemonStoppedHeld,
		releasedKeptLaterPod, daemonStoppedKeptVolume, daemonTakeoverKeptHeld,
		daemonSuspendedWokenKept:
		return true
	}
	return false
}

func (k memberKind) passedOver() bool {
	switch k {
	case releasedOnce, releasedChain, releasedKeptVolume, releasedLostSession, neverRunSuspended,
		releasedKeptLaterPod, daemonStoppedKeptVolume:
		return true
	}
	return false
}

func (k memberKind) keptVolume() bool {
	switch k {
	case releasedKeptVolume, releasedKeptLaterPod, daemonStoppedKeptVolume, firstOfVolumeElsewhere,
		daemonTakeoverKeptHeld, daemonSuspendedWokenKept:
		return true
	}
	return false
}

func (k memberKind) losesKeptVolume() bool {
	switch k {
	case releasedKeptLaterPod, daemonStoppedKeptVolume:
		return true
	}
	return false
}

func (k memberKind) takenOver() bool {
	switch k {
	case daemonTakeoverRefused, daemonTakeoverIntoPod, daemonTakeoverPodWent, daemonTakeoverKeptHeld:
		return true
	}
	return false
}

func (k memberKind) stoppedBeforeRelease() bool {
	switch k {
	case daemonStoppedRefused, daemonStoppedHeld:
		return true
	}
	return false
}

func (k memberKind) suspendsWoken() bool {
	return k == daemonSuspendedWokenKept
}

func (k memberKind) woken() memberKind {
	switch k {
	case daemonTakeoverRefused, daemonStoppedRefused:
		return wokenRefused
	case daemonTakeoverIntoPod:
		return wokenIntoPod
	}
	return k
}

func TestPodUpdateEndsTheRoundForEachPodAndMemberOrder(t *testing.T) {
	t.Parallel()
	implementer := holdName(t, claim.RoleImplementer)
	launching, ready := implementer+" (launching)", implementer+" (ready)"
	seeds := &podUpdateSeeds{owner: t}
	for _, row := range []struct {
		end   roundPodEnd
		kind  memberKind
		named string
	}{
		{endBySweep, answeredInPod, ""},
		{endBySweep, unansweredInPod, launching},
		{endBySweep, lostSessionInPod, launching},
		{endBySweep, neverInPod, ""},
		{endThroughAProcess, answeredInPod, ""},
		{endThroughAProcess, unansweredInPod, launching},
		{endThroughAProcess, lostSessionInPod, launching},
		{endThroughAProcess, neverInPod, ""},
		{endPodGone, answeredInPod, ""},
		{endPodGone, unansweredInPod, ready},
		{endPodGone, lostSessionInPod, launching},
		{endPodGone, neverInPod, ""},
		{endRecreated, answeredInPod, ""},
		{endRecreated, unansweredInPod, ready},
		{endRecreated, lostSessionInPod, launching},
		{endRecreated, neverInPod, ""},
		{endRecreated, registeredElsewhere, ""},
		{endRecreated, freshElsewhere, launching},
		{endRecreatedRefusing, answeredInPod, ""},
		{endRecreatedRefusing, unansweredInPod, launching},
		{endRecreatedRefusing, lostSessionInPod, launching},
		{endRecreatedRefusing, neverInPod, ""},
		{endAtALaunch, answeredInPod, ""},
		{endAtALaunch, unansweredInPod, launching},
		{endAtALaunch, lostSessionInPod, launching},
		{endAtALaunch, neverInPod, ""},
		{endAtALaunch, registeredElsewhere, ""},
		{endAtALaunch, freshElsewhere, launching},
		{endBySweep, restartRegistered, launching},
		{endBySweep, restartUnknown, launching},
		{endRecreated, restartUnknown, launching},
		{endRecreated, restartEmpty, ""},
		{endBySweep, releasedOnce, ""},
		{endThroughAProcess, releasedOnce, ""},
		{endPodGone, releasedOnce, ""},
		{endRecreated, releasedOnce, ""},
		{endRecreatedRefusing, releasedOnce, ""},
		{endAtALaunch, releasedOnce, ""},
		{endThroughAProcess, releasedChain, ""},
		{endPodGone, releasedChain, ""},
		{endThroughAProcess, releasedKeptVolume, ""},
		{endPodGone, releasedKeptVolume, ""},
		{endBySweep, wokenRefused, ""},
		{endThroughAProcess, wokenRefused, ""},
		{endPodGone, wokenRefused, ""},
		{endRecreated, wokenRefused, ""},
		{endRecreatedRefusing, wokenRefused, ""},
		{endAtALaunch, wokenRefused, ""},
		{endPodGone, wokenIntoPod, ""},
		{endRecreated, wokenIntoPod, ""},
		{endRecreatedRefusing, wokenIntoPod, ""},
		{endBySweep, daemonTakeoverRefused, ""},
		{endThroughAProcess, daemonTakeoverRefused, ""},
		{endPodGone, daemonTakeoverRefused, ""},
		{endRecreated, daemonTakeoverRefused, ""},
		{endRecreatedRefusing, daemonTakeoverRefused, ""},
		{endAtALaunch, daemonTakeoverRefused, ""},
		{endPodGone, daemonTakeoverIntoPod, ""},
		{endRecreated, daemonTakeoverIntoPod, ""},
		{endRecreatedRefusing, daemonTakeoverIntoPod, ""},
		{endPodGone, daemonTakeoverPodWent, ""},
		{endRecreated, daemonTakeoverPodWent, ""},
		{endRecreatedRefusing, daemonTakeoverPodWent, ""},
		{endByIssue, wokenParked, ""},
		{endAtALaunch, wokenReplacesThePod, ""},
		{endBySweep, daemonStoppedRefused, ""},
		{endThroughAProcess, daemonStoppedRefused, ""},
		{endPodGone, daemonStoppedRefused, ""},
		{endRecreated, daemonStoppedRefused, ""},
		{endRecreatedRefusing, daemonStoppedRefused, ""},
		{endAtALaunch, daemonStoppedRefused, ""},
		{endPodGone, daemonStoppedHeld, ""},
		{endRecreated, daemonStoppedHeld, ""},
		{endRecreatedRefusing, daemonStoppedHeld, ""},
		{endPodGone, releasedLostSession, ""},
		{endRecreated, releasedLostSession, ""},
		{endBySweep, neverRunSuspended, ""},
		{endThroughAProcess, neverRunSuspended, ""},
		{endPodGone, neverRunSuspended, ""},
		{endRecreated, neverRunSuspended, ""},
		{endRecreatedRefusing, neverRunSuspended, ""},
		{endAtALaunch, neverRunSuspended, ""},
		{endBySweep, pausedNeverRun, ""},
		{endThroughAProcess, pausedNeverRun, ""},
		{endPodGone, pausedNeverRun, ""},
		{endRecreated, pausedNeverRun, ""},
		{endRecreatedRefusing, pausedNeverRun, ""},
		{endAtALaunch, pausedNeverRun, ""},
		{endThroughAProcess, releasedKeptLaterPod, ""},
		{endPodGone, releasedKeptLaterPod, ""},
		{endThroughAProcess, daemonStoppedKeptVolume, ""},
		{endPodGone, daemonStoppedKeptVolume, ""},
		{endRecreated, firstOfVolumeElsewhere, ""},
		{endAtALaunch, firstOfVolumeElsewhere, ""},
	} {
		t.Run(row.end.String()+": "+row.kind.String(), func(t *testing.T) {
			rig := orderedTo(t, seeds, row.end, row.kind)
			wantRoundEnd(t, rig, row.end, row.kind, row.named)
		})
	}
}

type podUpdateSeeds struct {
	owner    *testing.T
	fixtures []podUpdateSeed
}

type podUpdateSeed struct {
	root   record.Issue
	claims []supervise.Claim
	clone  func(testing.TB) string
}

func (s *podUpdateSeeds) open(t *testing.T, root record.Issue, claims []supervise.Claim) *store.Store {
	t.Helper()
	testdb.RequireUnderBazel(t)
	for _, fixture := range s.fixtures {
		if reflect.DeepEqual(fixture.root, root) && reflect.DeepEqual(fixture.claims, claims) {
			return openPodUpdateStore(t, fixture.clone(t))
		}
	}
	var seeded []string
	clone := testpg.SeededCloner(t, s.owner, "legion_pod_update", func(dsn string) {
		st, err := testpg.OpenStore(t.Context(), dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		seedWorkflowTreeIn(t, st, podUpdateProject, root, claims...)
		seeded = podUpdateSeedRows(t, st.Pool())
	})
	st := openPodUpdateStore(t, clone(t))
	if _, err := st.Pool().Exec(t.Context(), "select setval('outbox_id_seq', 42)"); err != nil {
		t.Fatalf("plant the clone's changed sequence: %v", err)
	}
	if restored := podUpdateSeedRows(t, st.Pool()); !slices.Equal(restored, seeded) {
		t.Fatal("the pod update clone does not carry its seed's rows and sequences")
	}
	s.fixtures = append(s.fixtures, podUpdateSeed{root: root, claims: slices.Clone(claims), clone: clone})
	return st
}

func openPodUpdateStore(t *testing.T, dsn string) *store.Store {
	t.Helper()
	st, err := testpg.OpenStore(t.Context(), dsn)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	return st
}

func podUpdateSeedRows(t *testing.T, pool *store.Pool) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select c.relname, c.relkind = 'S'
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = current_schema() and c.relkind in ('r', 'S') order by c.relname`)
	if err != nil {
		t.Fatal(err)
	}
	type relation struct {
		name     string
		sequence bool
	}
	relations, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (relation, error) {
		var r relation
		err := row.Scan(&r.name, &r.sequence)
		return r, err
	})
	if err != nil || len(relations) == 0 {
		t.Fatalf("read the pod update seed's relations: count=%d err=%v", len(relations), err)
	}
	reads := make([]string, 0, len(relations))
	for i, r := range relations {
		name := pgx.Identifier{r.name}.Sanitize()
		value := "coalesce(jsonb_agg(to_jsonb(r) order by to_jsonb(r)), '[]')"
		if r.sequence {
			value = "jsonb_build_array(last_value, is_called)"
		}
		reads = append(reads, fmt.Sprintf("select %d, %s::text from %s r", i, value, name))
	}
	query := "select value from (" + strings.Join(reads, " union all ") + ") as state(position, value) order by position"
	results, err := pool.Query(t.Context(), query)
	if err != nil {
		t.Fatal(err)
	}
	state, err := pgx.CollectRows(results, pgx.RowTo[string])
	if err != nil || len(state) != len(relations) {
		t.Fatalf("read the pod update seed's rows: got %d relations, want %d: %v", len(state), len(relations), err)
	}
	return state
}

var orderDrifts = []string{roundBreakingDrift, podUpdateExchangeDrift}

func orderedTo(t *testing.T, seeds *podUpdateSeeds, end roundPodEnd, kind memberKind) *podUpdateRig {
	t.Helper()
	switch {
	case kind.suspended():
		return suspendedToWithSeeds(t, seeds, end, kind)
	case kind == firstOfVolumeElsewhere:
		return firstOfVolumeTo(t, seeds, end)
	}
	implementer, tester := claim.RoleImplementer, claim.RoleTester
	roles := []podUpdateRole{{role: implementer, state: supervise.StateQueued}}
	if end == endThroughAProcess {
		roles = append(roles, readyWorker(tester))
	}
	opts := podUpdateRigOptions{seeds: seeds}
	pause := &orderPause{}
	if kind == pausedNeverRun {
		opts.paused = pause.Paused
	}
	rig := newPodUpdateRigWith(t, opts, roles...)
	rig.drifts(orderDrifts...)
	refusals := rig.refuseLaunches()

	switch kind {
	case lostSessionInPod:
		rig.startInPod(implementer, podUpdatePod)
		rig.loseSessionRefused(refusals, implementer, podUpdatePod)
	case neverInPod, registeredElsewhere, restartEmpty:
		refusals.refuse(implementer, podUpdatePod)
		rig.refusedFirstLaunch(implementer)
	case pausedNeverRun:
		refusals.refuse(implementer, podUpdatePod)
		rig.refusedFirstLaunch(implementer)
		pause.id.Store(7)
		rig.retryLaunch()
		testwait.Eventually(t, "the pause's gate to stop the implementer", func() bool {
			rig.clock.fire(0)
			c := rig.claimOf(implementer)
			return c.State == supervise.StateQueued
		})
		pause.id.Store(0)
		if err := rig.machineOf(implementer).Handle(rig.ctx, supervise.RequestSpawn{Claim: rig.tokens[implementer]}); !errors.Is(err, runtime.ErrAwaitingPodRound) {
			t.Fatalf("the implementer's resume after the pause answered %v, want its launch refused for the pod's round", err)
		}
		if c := rig.claimOf(implementer); c.Session != "" || c.Locator != nil || podOf(c.AwaitsPod) != podUpdatePod {
			t.Fatalf("the resumed implementer has session %q and process %+v, waiting on %+v; want no session, no process and the wait on pod %s",
				c.Session, c.Locator, c.AwaitsPod, podUpdatePod)
		}
	case restartUnknown:
		rig.startInPod(implementer, podUpdatePod)
		rig.endSession(implementer)
		refusals.refuse(implementer, podUpdatePod)
		if err := rig.machineOf(implementer).Handle(rig.ctx, supervise.RequestFreshSession{Claim: rig.tokens[implementer],
			By: supervise.AskedByOperator}); !errors.Is(err, runtime.ErrAwaitingPodRound) {
			t.Fatalf("the implementer's fresh session answered %v, want its launch refused for the pod's round", err)
		}
		rig, refusals = rig.restarted()
		refusals.refuse(implementer, podUpdatePod)
		rig.resumedRefused(implementer)
	default:
		rig.startInPod(implementer, podUpdatePod)
	}

	rig.tick()
	rig.awaitRound(implementer, podUpdateRound)
	if end == endThroughAProcess {
		rig.awaitAsked(tester, podUpdateRound)
	}
	if kind == answeredInPod {
		rig.awaitAsked(implementer, podUpdateRound)
		rig.signal(implementer, "c0ffee")
	}

	switch kind {
	case restartRegistered:
		rig, refusals = rig.restarted()
		rig.loseSessionRefused(refusals, implementer, podUpdatePod)
	case restartEmpty:
		if err := rig.machineOf(implementer).Handle(rig.ctx, supervise.RequestEnd{Claim: rig.tokens[implementer]}); err != nil &&
			!errors.Is(err, supervise.ErrInTurn) {
			t.Fatalf("end the waiting implementer's session: %v", err)
		} else if err != nil {
			rig.retryLaunch()
		}
		rig.awaitClaim(implementer, "the end to leave it queued", func(c supervise.Claim) bool {
			return c.State == supervise.StateQueued && c.AwaitsPod == nil
		})
		rig, refusals = rig.restarted()
		refusals.refuse(implementer, podUpdatePod)
		rig.resumedRefused(implementer)
	}

	waitsWithItsSession := kind == answeredInPod || kind == unansweredInPod
	switch end {
	case endBySweep, endThroughAProcess:
		if waitsWithItsSession {
			rig.goneRefused(refusals, implementer, podUpdatePod, false)
		}
		if end == endThroughAProcess {
			rig.signal(tester, "c0ffee")
		}
		rig.awaitReplacement(1, "by the sweep")
		rig.awaitClaim(implementer, "the round's end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
		rig.settleAll()
		return rig
	case endPodGone:
		rig.podGone()
	case endRecreated:
		switch kind {
		case answeredInPod, unansweredInPod:
			rig.displacedInto(implementer, podUpdateReplacementPod)
		case freshElsewhere:
			rig.startsFreshInto(implementer, podUpdateReplacementPod, true)
		default:
			pod := rig.retriesInto(refusals, implementer, podUpdateReplacementPod)
			if kind == registeredElsewhere || kind == restartEmpty {
				rig.registerInto(implementer, pod)
			}
		}
		rig.rt.ScriptPodDrift(rig.tokens[implementer])
	case endRecreatedRefusing:
		if waitsWithItsSession {
			rig.goneRefused(refusals, implementer, podUpdateReplacementPod, true)
		} else {
			refusals.refuse(implementer, podUpdateReplacementPod)
			rig.retryLaunch()
			rig.awaitClaim(implementer, "its retry refused for the pod in P's place", func(c supervise.Claim) bool {
				return podOf(c.AwaitsPod) == podUpdateReplacementPod
			})
		}
		rig.rt.ScriptPodDrift(rig.tokens[implementer])
	case endAtALaunch:
		if waitsWithItsSession {
			rig.goneRefused(refusals, implementer, podUpdatePod, false)
		}
		var pod string
		if kind == freshElsewhere {
			pod = rig.startsFreshInto(implementer, podUpdatePod, false)
		} else {
			pod = rig.retriesInto(refusals, implementer, podUpdatePod)
		}
		rig.wantReplacedAtLaunch(implementer, pod)
		if kind == registeredElsewhere {
			rig.registerInto(implementer, pod)
		}
	}
	rig.awaitSwept(implementer, "its round to end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	rig.settleAll()
	return rig
}

func firstOfVolumeTo(t *testing.T, seeds *podUpdateSeeds, end roundPodEnd) *podUpdateRig {
	t.Helper()
	implementer, tester := claim.RoleImplementer, claim.RoleTester
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{seeds: seeds}, podUpdateRole{role: implementer, state: supervise.StateQueued},
		podUpdateRole{role: tester, state: supervise.StateQueued})
	rig.drifts(orderDrifts...)
	refusals := rig.refuseLaunches()
	rig.ownsKeptVolume(roundPodMadeAt)
	rig.startInPod(tester, podUpdatePod)
	refusals.refuse(implementer, podUpdatePod)
	rig.refusedFirstLaunch(implementer)

	rig.tick()
	rig.awaitRound(implementer, podUpdateRound)
	rig.awaitAsked(tester, podUpdateRound)
	rig.signal(tester, "c0ffee")
	switch end {
	case endRecreated:
		rig.displacedInto(tester, podUpdateReplacementPod)
		rig.rt.ScriptPodDrift(rig.tokens[tester])
		pod := rig.retriesInto(refusals, implementer, podUpdateReplacementPod)
		rig.registerInto(implementer, pod)
		rig.rt.ScriptPodDrift(rig.tokens[implementer])
	case endAtALaunch:
		rig.endSession(tester)
		pod := rig.retriesInto(refusals, implementer, podUpdatePod)
		rig.wantReplacedAtLaunch(implementer, pod)
		rig.registerInto(implementer, pod)
	default:
		t.Fatalf("end %s is not one this order brings about", end)
	}
	rig.awaitSwept(implementer, "its round to end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	rig.settleAll()
	return rig
}

func (r *podUpdateRig) wantReplacedAtLaunch(role claim.Role, pod string) {
	r.t.Helper()
	if pod == podUpdatePod {
		r.t.Fatalf("the %s's launch came up in the round's pod %s, want the pod the launch built in its place", role, pod)
	}
	if atLaunch := r.rt.CallsOf("ReplaceRoundPodAtLaunch"); len(atLaunch) != 1 || atLaunch[0].Spec.Claim != r.tokens[role] {
		r.t.Fatalf("the round's pod was replaced at a launch %+v, want once, by the %s's", atLaunch, role)
	}
}

func wantRoundEnd(t *testing.T, rig *podUpdateRig, end roundPodEnd, kind memberKind, named string) {
	t.Helper()
	implementer := claim.RoleImplementer
	kept := kind.keptVolume() && !kind.losesKeptVolume()
	var namedRoles []claim.Role
	if named != "" {
		namedRoles = []claim.Role{implementer}
	}
	confirmedReplacement := end == endBySweep || end == endThroughAProcess || end == endAtALaunch || end == endByIssue
	if confirmedReplacement {
		if messages := rig.messages(); len(messages) != 0 {
			t.Errorf("the issue received an unexpected departure report after a confirmed replacement: %q", messages)
		}
	}
	replaced := loggedLines(t, rig.logs.String(), podUpdateReplacedLine)
	switch end {
	case endBySweep, endThroughAProcess:
		through := implementer
		if end == endThroughAProcess || kind.passedOver() {
			through = claim.RoleTester
		}
		if calls := rig.replacements(); len(calls) != 1 || calls[0].Pod.Claim != rig.tokens[through] || podOf(calls[0].Pod.Locator) != podUpdatePod {
			t.Fatalf("ReplacePod was asked %+v, want once, through the %s in pod %s", calls, through, podUpdatePod)
		}
		if len(replaced) != 1 || replaced[0]["atTheBound"] != false {
			t.Fatalf("the replacement was logged %+v, want one line that no bound made", replaced)
		}
		line := replaced[0]
		if kind.passedOver() {
			wantField(t, line, "notWaitedFor", namedRoles...)
			wantField(t, line, "waitingOnThePodNotWaitedFor")
		} else {
			wantField(t, line, "notWaitedFor")
			wantField(t, line, "waitingOnThePodNotWaitedFor", namedRoles...)
		}
		wantRetainedVolume(t, line, kept)
		return
	case endAtALaunch, endByIssue:
		by := "atLaunch"
		if end == endByIssue {
			by = "byIssue"
			if calls := rig.issueReplacements(); len(calls) != 1 || calls[0].PodUID != podUpdatePod {
				t.Fatalf("the pod was replaced by issue %+v, want once, pod %s", calls, podUpdatePod)
			}
		}
		if calls := rig.replacements(); len(calls) != 0 {
			t.Errorf("ReplacePod called %+v, want the %s replacement alone", calls, by)
		}
		if len(replaced) != 1 || replaced[0][by] != true {
			t.Fatalf("the replacement was logged %+v, want one line of a replacement with %s", replaced, by)
		}
		wantField(t, replaced[0], "unansweredMembers", namedRoles...)
		wantRetainedVolume(t, replaced[0], kept)
		return
	default:
		if calls := rig.replacements(); len(calls) != 0 || len(replaced) != 0 {
			t.Errorf("ReplacePod called %+v and logged %+v, want no replacement: the round's pod went on its own", calls, replaced)
		}
		over := podWentOverLine
		if end == endPodGone {
			over = podNotThereOverLine
		}
		ended := rig.wantRoundGone(over, podUpdateRound, podUpdatePod, namedRoles...)
		wantRetainedVolume(t, ended, kept)
	}
}

func wantRetainedVolume(t *testing.T, line map[string]any, kept bool) {
	t.Helper()
	if value, logged := line["keptVolume"]; (value == true) != kept || logged != kept {
		t.Errorf("keptVolume = %v (present: %t), want true only if a retained volume existed: %t", value, logged, kept)
	}
}

type launchRefusals struct {
	mu      sync.Mutex
	tokens  map[claim.Role]claim.Token
	pods    map[claim.Token]string
	resumes map[claim.Token]bool
}

func (f *launchRefusals) refuse(role claim.Role, pod string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pods[f.tokens[role]] = pod
}

func (f *launchRefusals) refusing(token claim.Token, method string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if method == "Resume" && f.resumes[token] {
		delete(f.resumes, token)
		return ""
	}
	return f.pods[token]
}

func (r *podUpdateRig) refuseLaunches() *launchRefusals {
	refusals := &launchRefusals{tokens: r.tokens, pods: map[claim.Token]string{}, resumes: map[claim.Token]bool{}}
	hook := func(method string) func(context.Context) error {
		return func(context.Context) error {
			calls := r.rt.CallsOf(method)
			spec := calls[len(calls)-1].Spec
			if pod := refusals.refusing(spec.Claim, method); pod != "" {
				return awaitingRound(spec.Claim, pod, spec.Generation)
			}
			return nil
		}
	}
	r.rt.OnSpawn, r.rt.OnResume = hook("Spawn"), hook("Resume")
	return refusals
}

func (r *podUpdateRig) restarted() (*podUpdateRig, *launchRefusals) {
	r.t.Helper()
	next := r.restart()
	next.s.log = r.log
	next.drifts(orderDrifts...)
	return next, next.refuseLaunches()
}

func (r *podUpdateRig) machineOf(role claim.Role) *supervise.Machine {
	r.t.Helper()
	m, ok := r.sup.Machine(r.tokens[role])
	if !ok {
		r.t.Fatalf("the %s is not supervised", role)
	}
	return m
}

func (r *podUpdateRig) goneRefused(refusals *launchRefusals, role claim.Role, pod string, displaced bool) {
	r.t.Helper()
	ended := r.claimOf(role).Locator
	if ended == nil {
		r.t.Fatalf("the %s records no process to end", role)
	}
	refusals.refuse(role, pod)
	err := r.machineOf(role).Handle(r.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *ended, Kind: runtime.Gone, At: r.clock.Now(), Displaced: displaced,
	}})
	if !errors.Is(err, runtime.ErrAwaitingPodRound) {
		r.t.Fatalf("the %s's relaunch answered %v, want the runtime's wait for its pod's round", role, err)
	}
	if c := r.claimOf(role); c.Session == "" || c.Locator != nil || podOf(c.AwaitsPod) != pod {
		r.t.Fatalf("the refused %s has session %q and process %+v, waiting on %+v; want its session kept, no process, and the wait on pod %s",
			role, c.Session, c.Locator, c.AwaitsPod, pod)
	}
}

func (r *podUpdateRig) loseSessionRefused(refusals *launchRefusals, role claim.Role, pod string) {
	r.t.Helper()
	token := r.tokens[role]
	ended := r.claimOf(role).Locator
	if ended == nil {
		r.t.Fatalf("the %s records no process to end", role)
	}
	refusals.refuse(role, pod)
	refusals.mu.Lock()
	refusals.resumes[token] = true
	refusals.mu.Unlock()
	r.rt.ScriptResume(fake.SpawnResult{Err: fmt.Errorf("resume %s: %w: the session table holds no such session", token, runtime.ErrSessionFileMissing)})
	err := r.machineOf(role).Handle(r.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *ended, Kind: runtime.Gone, At: r.clock.Now(),
	}})
	if !errors.Is(err, runtime.ErrAwaitingPodRound) {
		r.t.Fatalf("the %s's relaunch answered %v, want its fresh spawn refused for the pod's round", role, err)
	}
	if c := r.claimOf(role); c.Session != "" || c.Abandoned.Session == "" || c.Locator != nil || podOf(c.AwaitsPod) != pod {
		r.t.Fatalf("the %s has session %q, abandoned %q, process %+v, waiting on %+v; want its session forgotten, no process and the wait on pod %s",
			role, c.Session, c.Abandoned.Session, c.Locator, c.AwaitsPod, pod)
	}
}

func (r *podUpdateRig) startsFreshInto(role claim.Role, pod string, displaced bool) string {
	r.t.Helper()
	token := r.tokens[role]
	ended := r.claimOf(role).Locator
	if ended == nil {
		r.t.Fatalf("the %s records no process to end", role)
	}
	conn := fake.NewConn()
	r.conns.Register(token, conn)
	r.workers[role] = conn
	r.rt.ScriptResume(fake.SpawnResult{Err: fmt.Errorf("resume %s: %w: the session table holds no such session", token, runtime.ErrSessionFileMissing)})
	r.rt.ScriptSpawn(fake.SpawnResult{Locator: *podUpdateLocator(token, podUpdateIssue, pod)})
	r.handle(role, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *ended, Kind: runtime.Gone, At: r.clock.Now(), Displaced: displaced,
	}})
	c := r.claimOf(role)
	if c.Session != "" || c.Locator == nil || podOf(c.Locator) == podUpdatePod {
		r.t.Fatalf("the %s started fresh has session %q and process %+v, want no session and a process in a pod other than %s",
			role, c.Session, c.Locator, podUpdatePod)
	}
	return podOf(c.Locator)
}

func (r *podUpdateRig) retriesInto(refusals *launchRefusals, role claim.Role, pod string) string {
	r.t.Helper()
	token := r.tokens[role]
	conn := fake.NewConn()
	r.conns.Register(token, conn)
	r.workers[role] = conn
	launch := fake.SpawnResult{Locator: *podUpdateLocator(token, podUpdateIssue, pod)}
	if r.claimOf(role).Session != "" {
		r.rt.ScriptResume(launch)
	} else {
		r.rt.ScriptSpawn(launch)
	}
	refusals.refuse(role, "")
	r.retryLaunch()
	c := r.awaitClaim(role, "its retry to record a process", func(c supervise.Claim) bool { return c.Locator != nil })
	return podOf(c.Locator)
}

func (r *podUpdateRig) resumedRefused(role claim.Role) {
	r.t.Helper()
	m := r.machineOf(role)
	if r.claimOf(role).UnfinishedLaunch() {
		if _, err := m.ReleaseUnfinishedLaunch(r.ctx); err != nil {
			r.t.Fatalf("release the %s's unfinished launch: %v", role, err)
		}
	}
	if err := m.Handle(r.ctx, supervise.RequestSpawn{Claim: r.tokens[role], Exempt: true}); !errors.Is(err, runtime.ErrAwaitingPodRound) {
		r.t.Fatalf("the resume of the %s answered %v, want its launch refused for the pod's round", role, err)
	}
	if c := r.claimOf(role); c.Locator != nil || c.AwaitsPod == nil {
		r.t.Fatalf("the resumed %s records process %+v, waiting on %+v; want no process and a wait on a pod", role, c.Locator, c.AwaitsPod)
	}
}

const (
	releasedPod = "2b6d9e14-7c30-4a85-b1f6-0e9a3c5d7f28"
	chainedPod  = "6e1f3a8c-9d24-4b07-a5c3-8f2e0b4d6a19"
)

var (
	keptVolumeMadeAt = podUpdateStart.Add(-2 * time.Hour)
	roundPodMadeAt   = podUpdateStart.Add(-10 * time.Minute)
)

var parkedWakeLetOut = podUpdateStart.Add(10 * time.Minute)

type parkingPace struct {
	clock   supervise.Clock
	limiter *wakepace.Limiter
	spread  atomic.Int64
}

const parkingBurst = 64

func (p *parkingPace) pace(clock supervise.Clock) supervise.WakePace {
	p.clock = clock
	p.limiter = wakepace.New(1, parkingBurst, func(time.Duration) time.Duration { return time.Duration(p.spread.Load()) })
	pace := wakePaceOf(p.limiter, clock)
	pace.Rate, pace.Burst = 1, parkingBurst
	return pace
}

func (p *parkingPace) park() {
	now := p.clock.Now()
	first := p.limiter.Reserve(now)
	for !first.After(now) {
		first = p.limiter.Reserve(now)
	}
	p.spread.Store(int64(parkedWakeLetOut.Sub(first.Add(p.limiter.Interval()))))
}

func suspendedTo(t *testing.T, end roundPodEnd, kind memberKind) *podUpdateRig {
	t.Helper()
	return suspendedToWithSeeds(t, nil, end, kind)
}

func suspendedToWithSeeds(t *testing.T, seeds *podUpdateSeeds, end roundPodEnd, kind memberKind) *podUpdateRig {
	t.Helper()
	implementer, tester := claim.RoleImplementer, claim.RoleTester
	opts := podUpdateRigOptions{seeds: seeds}
	pacing := &parkingPace{}
	if kind == wokenParked {
		opts.wakePace = pacing.pace
	}
	rig := newPodUpdateRigWith(t, opts, podUpdateRole{role: implementer, state: supervise.StateQueued}, podUpdateRole{role: tester, state: supervise.StateQueued})
	refusals := rig.refuseLaunches()

	if kind.keptVolume() {
		rig.ownsKeptVolume(keptVolumeMadeAt)
	}
	switch kind {
	case neverRunSuspended:
		rig.startInPod(tester, podUpdatePod)
		refusals.refuse(implementer, podUpdatePod)
		rig.refusedFirstLaunch(implementer)
	case daemonStoppedKeptVolume:
		rig.startInPod(implementer, releasedPod)
		rig.startInPod(tester, releasedPod)
		rig.endSession(implementer)
		rig.displacedInto(tester, podUpdatePod)
	default:
		rig.startInPod(implementer, releasedPod)
		rig.startInPod(tester, releasedPod)
		released := []claim.Role{implementer, tester}
		if kind.stoppedBeforeRelease() {
			rig.endSession(implementer)
			released = []claim.Role{tester}
		}
		rig.releases(releasedPod, released...)
		switch kind {
		case releasedChain:
			rig.wakesInto(tester, chainedPod)
			rig.releases(chainedPod, tester)
			rig.wakesInto(tester, podUpdatePod)
		case releasedKeptLaterPod:
			rig.wakesInto(tester, chainedPod)
			rig.displacedInto(tester, podUpdatePod)
		default:
			rig.wakesInto(tester, podUpdatePod)
		}
	}
	if kind.losesKeptVolume() {
		rig.keptVolumeReplaced()
	}
	if end == endByIssue {
		rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	}
	rig.drifts(orderDrifts...)

	rig.tick()
	rig.awaitRound(implementer, podUpdateRound)
	rig.awaitAsked(tester, podUpdateRound)
	if c := rig.claimOf(implementer); kind != neverRunSuspended && (c.State != supervise.StateQueued || c.UpdateTaskedAt != nil) {
		t.Fatalf("the implementer is %s, asked at %v; want it queued and never asked: the round asks no claim whose session ended",
			c.State, c.UpdateTaskedAt)
	}
	if kind.takenOver() {
		rig.endSession(implementer)
		if c := rig.claimOf(implementer); c.State != supervise.StateQueued || c.Session == "" ||
			len(c.RegisteredPods.Pods) != 1 || c.RegisteredPods.Pods[0] != releasedPod {
			t.Fatalf("the implementer is %s with session %q and set %+v; want it queued, with its session and the set of releasedPod alone",
				c.State, c.Session, c.RegisteredPods)
		}
	}
	switch kind.woken() {
	case neverRunSuspended:
		if err := rig.machineOf(implementer).Handle(rig.ctx, supervise.RequestEnd{Claim: rig.tokens[implementer]}); err != nil &&
			!errors.Is(err, supervise.ErrInTurn) {
			t.Fatalf("end the waiting implementer's session: %v", err)
		} else if err != nil {
			rig.retryLaunch()
		}
		c := rig.awaitClaim(implementer, "the end to leave it queued", func(c supervise.Claim) bool {
			return c.State == supervise.StateQueued && c.AwaitsPod == nil
		})
		if !c.PassedOverByRound() || c.Session != "" || len(c.RegisteredPods.Pods) != 0 || c.RegisteredPods.Unknown {
			t.Fatalf("the queued implementer is %s with session %q and set %+v; want it passed over, with no session and a known, empty set",
				c.State, c.Session, c.RegisteredPods)
		}
	case releasedLostSession:
		refusals.refuse(implementer, podUpdatePod)
		if err := rig.machineOf(implementer).Handle(rig.ctx, supervise.RequestFreshSession{Claim: rig.tokens[implementer],
			By: supervise.AskedByOperator}); !errors.Is(err, runtime.ErrAwaitingPodRound) {
			t.Fatalf("the implementer's fresh session answered %v, want its launch refused for the pod's round", err)
		}
		if c := rig.claimOf(implementer); c.Session != "" || c.UpdateRound != podUpdateRound || len(c.RegisteredPods.Pods) != 1 || c.RegisteredPods.Unknown {
			t.Fatalf("the implementer is %s with session %q in round %q and set %+v; want it in the round, with no session and the set it registered P0 in",
				c.State, c.Session, c.UpdateRound, c.RegisteredPods)
		}
	case wokenRefused, daemonSuspendedWokenKept:
		refusals.refuse(implementer, podUpdatePod)
		if err := rig.machineOf(implementer).Handle(rig.ctx, rig.wakeFor(implementer)); !errors.Is(err, runtime.ErrAwaitingPodRound) {
			t.Fatalf("the implementer's resume answered %v, want its launch refused for the pod's round", err)
		}
		if c := rig.claimOf(implementer); c.Session == "" || c.Locator != nil || podOf(c.AwaitsPod) != podUpdatePod {
			t.Fatalf("the resumed implementer has session %q and process %+v, waiting on %+v; want its session kept, no process, and the wait on pod %s",
				c.Session, c.Locator, c.AwaitsPod, podUpdatePod)
		}
	case wokenIntoPod:
		rig.intoPod(implementer, podUpdatePod)
		rig.handle(implementer, rig.wakeFor(implementer))
		if c := rig.claimOf(implementer); c.State != supervise.StateLaunching || podOf(c.Locator) != podUpdatePod {
			t.Fatalf("the resumed implementer is %s at %+v, want it launching in pod %s, its agent not registered", c.State, c.Locator, podUpdatePod)
		}
	case wokenParked:
		pacing.park()
		rig.intoPod(implementer, podUpdatePod)
		launched := len(rig.launchesOf(implementer))
		rig.handle(implementer, rig.wakeFor(implementer))
		view := rig.machineOf(implementer).View()
		if parked := view.WakeWaiting; parked == nil || parked.Kind != supervise.WakeLaunch || !parked.At.Equal(parkedWakeLetOut) ||
			view.State != supervise.StateLaunching || view.Locator != nil || view.AwaitsPod != nil ||
			len(view.RegisteredPods.Pods) != 1 || len(rig.launchesOf(implementer)) != launched {
			t.Fatalf("the woken implementer is %s at %+v waiting on %+v with wake %+v and set %+v after %d launches more; want it launching under the launch the pacing parked until %s, with no process, no pod waited on, the set the P0 it registered in and no launch made",
				view.State, view.Locator, view.AwaitsPod, parked, view.RegisteredPods, len(rig.launchesOf(implementer))-launched, parkedWakeLetOut)
		}
	}
	if kind.suspendsWoken() {
		if err := rig.machineOf(implementer).Handle(rig.ctx, supervise.RequestEnd{Claim: rig.tokens[implementer]}); err != nil &&
			!errors.Is(err, supervise.ErrInTurn) {
			t.Fatalf("end the woken implementer's session: %v", err)
		} else if err != nil {
			rig.retryLaunch()
		}
		c := rig.awaitClaim(implementer, "its end before any pod", func(c supervise.Claim) bool {
			return c.State == supervise.StateQueued && c.Locator == nil && c.AwaitsPod == nil
		})
		if c.Session == "" || len(c.RegisteredPods.Pods) != 1 || c.RegisteredPods.Pods[0] != releasedPod {
			t.Fatalf("the queued implementer has session %q and set %+v; want its session and the set of releasedPod alone",
				c.Session, c.RegisteredPods)
		}
		rig.settleAll()
	}
	rig.signal(tester, "c0ffee")

	switch end {
	case endThroughAProcess:
		rig.awaitReplacement(1, "by the sweep")
		rig.awaitClaim(implementer, "the round's end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
		rig.settleAll()
		return rig
	case endByIssue:
		rig.endSession(tester)
		rig.awaitIssueReplacement("while the woken launch waits for its turn")
		rig.runParkedLaunch(implementer, podUpdateStart, parkedWakeLetOut)
	case endBySweep, endAtALaunch:
		through := implementer
		if kind.passedOver() {
			through = tester
			rig.goneRefused(refusals, tester, podUpdatePod, false)
		} else {
			rig.endSession(tester)
		}
		if end == endBySweep {
			rig.awaitReplacement(1, "by the sweep")
			rig.awaitClaim(implementer, "the round's end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
			rig.settleAll()
			return rig
		}
		var pod string
		if kind == wokenReplacesThePod {
			rig.intoPod(implementer, podUpdatePod)
			rig.handle(implementer, rig.wakeFor(implementer))
			pod = podOf(rig.awaitClaim(implementer, "its wake's launch to record its process", func(c supervise.Claim) bool { return c.Locator != nil }).Locator)
		} else {
			pod = rig.retriesInto(refusals, through, podUpdatePod)
		}
		rig.wantReplacedAtLaunch(through, pod)
	case endPodGone:
		rig.podGone()
	case endRecreated:
		rig.displacedInto(tester, podUpdateReplacementPod)
		switch kind.woken() {
		case wokenRefused, releasedLostSession:
			if pod := rig.retriesInto(refusals, implementer, podUpdateReplacementPod); pod != podUpdateReplacementPod {
				t.Fatalf("the implementer's retry came up in pod %s, want the pod in P's place, %s", pod, podUpdateReplacementPod)
			}
		case wokenIntoPod:
			rig.relaunchedUnregistered(implementer, podUpdateReplacementPod)
		case daemonTakeoverPodWent:
			rig.intoPod(implementer, podUpdateReplacementPod)
			rig.handle(implementer, rig.wakeFor(implementer))
			rig.awaitClaim(implementer, "its resume into the pod in P's place", func(c supervise.Claim) bool {
				return podOf(c.Locator) == podUpdateReplacementPod
			})
		}
		rig.rt.ScriptPodDrift(rig.tokens[implementer])
		rig.rt.ScriptPodDrift(rig.tokens[tester])
	case endRecreatedRefusing:
		rig.goneRefused(refusals, tester, podUpdateReplacementPod, true)
		switch kind.woken() {
		case wokenRefused:
			refusals.refuse(implementer, podUpdateReplacementPod)
			rig.retryLaunch()
			rig.awaitClaim(implementer, "its retry refused for the pod in P's place", func(c supervise.Claim) bool {
				return podOf(c.AwaitsPod) == podUpdateReplacementPod
			})
		case wokenIntoPod:
			rig.goneRefused(refusals, implementer, podUpdateReplacementPod, true)
		case daemonTakeoverPodWent:
			refusals.refuse(implementer, podUpdateReplacementPod)
			if err := rig.machineOf(implementer).Handle(rig.ctx, rig.wakeFor(implementer)); !errors.Is(err, runtime.ErrAwaitingPodRound) {
				t.Fatalf("the implementer's resume answered %v, want its launch refused for the pod in P's place", err)
			}
			if c := rig.claimOf(implementer); podOf(c.AwaitsPod) != podUpdateReplacementPod {
				t.Fatalf("the resumed implementer waits on %+v, want the pod in P's place, %s", c.AwaitsPod, podUpdateReplacementPod)
			}
		}
		rig.rt.ScriptPodDrift(rig.tokens[implementer])
		rig.rt.ScriptPodDrift(rig.tokens[tester])
	}
	rig.awaitSwept(implementer, "its round to end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	rig.settleAll()
	return rig
}

func (r *podUpdateRig) releases(pod string, roles ...claim.Role) {
	r.t.Helper()
	for _, role := range roles {
		if ran := podOf(r.claimOf(role).Locator); ran != pod {
			r.t.Fatalf("the %s runs in pod %s, want it in pod %s, the pod the release takes", role, ran, pod)
		}
		r.endSession(role)
	}
}

func (r *podUpdateRig) wakesInto(role claim.Role, pod string) {
	r.t.Helper()
	r.intoPod(role, pod)
	r.handle(role, r.wakeFor(role))
	r.registerInto(role, pod)
}

func (r *podUpdateRig) ownsKeptVolume(made time.Time) {
	r.rt.ScriptKeptVolume(podUpdateIssue, made)
}

func (r *podUpdateRig) keptVolumeReplaced() {
	r.rt.ScriptKeptVolume(podUpdateIssue, time.Time{})
}

func (r *podUpdateRig) wakeFor(role claim.Role) supervise.RequestSpawn {
	return supervise.RequestSpawn{Claim: r.tokens[role]}
}

func (r *podUpdateRig) relaunchedUnregistered(role claim.Role, pod string) {
	r.t.Helper()
	ended := r.claimOf(role).Locator
	if ended == nil {
		r.t.Fatalf("the %s records no process to end with its pod", role)
	}
	r.intoPod(role, pod)
	r.handle(role, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *ended, Kind: runtime.Gone, At: r.clock.Now(), Displaced: true,
	}})
	r.awaitClaim(role, "its relaunch into the pod in P's place", func(c supervise.Claim) bool { return podOf(c.Locator) == pod })
}
