package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const limitDrift = "the pod image, now ghcr.io/cybermonklabs/legion/worker:v11"

func limitIssue(n int, key string) fleetIssue {
	return fleetIssue{
		key: key, phase: phase.Implementing,
		pod:   fmt.Sprintf("%08d-7a92-4c1f-8d35-2f6b9c0ad417", n),
		roles: []claim.Role{claim.RoleArchitect},
	}
}

func newLimitRig(t *testing.T, keys ...string) *fleetRig {
	t.Helper()
	issues := make([]fleetIssue, 0, len(keys))
	for i, key := range keys {
		issues = append(issues, limitIssue(i+1, key))
	}
	rig := newFleetRig(t, issues...)
	for _, key := range keys {
		rig.drifts(key, limitDrift)
	}
	return rig
}

func (r *fleetRig) openRounds() []string {
	r.t.Helper()
	open := map[string]bool{}
	for key := range r.tokens {
		if r.claimOf(key.issue, key.role).UpdateRound == r.round(key.issue) {
			open[key.issue] = true
		}
	}
	return slices.Sorted(maps.Keys(open))
}

func (r *fleetRig) awaitRounds(what string, want ...string) {
	r.t.Helper()
	slices.Sort(want)
	testwait.Eventually(r.t, fmt.Sprintf("the issues in a round to be %v after %s", want, what), func() bool {
		return slices.Equal(r.openRounds(), want)
	})
}

func (r *fleetRig) awaitRoundEnded(issue string) {
	r.t.Helper()
	testwait.Eventually(r.t, "the round of "+issue+" to end on every claim of it", func() bool {
		return !slices.Contains(r.openRounds(), issue)
	})
}

func (r *fleetRig) sweepUntilRounds(what string, want ...string) {
	r.t.Helper()
	slices.Sort(want)
	landing := true
	testwait.Eventually(r.t, fmt.Sprintf("the issues in a round to be %v after %s", want, what), func() bool {
		if slices.Equal(r.openRounds(), want) {
			return true
		}
		if landing {
			landing = false
			return false
		}
		r.tick()
		return slices.Equal(r.openRounds(), want)
	})
}

func (r *fleetRig) sweepUntilReplaced(issue string) {
	r.t.Helper()
	replaced := func() bool { return len(r.replacementsOf(r.pods[issue])) > 0 }
	landing := true
	testwait.Eventually(r.t, "the pod of "+issue+" to be replaced", func() bool {
		if replaced() {
			return true
		}
		if landing {
			landing = false
			return false
		}
		r.tick()
		return replaced()
	})
}

func (r *fleetRig) answer(issue string) {
	r.t.Helper()
	for _, role := range r.rolesOf(issue) {
		r.sent(issue, role)
		r.signal(issue, role, "head-"+string(role))
	}
}

func (r *fleetRig) rolesOf(issue string) []claim.Role {
	var roles []claim.Role
	for key := range r.tokens {
		if key.issue == issue {
			roles = append(roles, key.role)
		}
	}
	slices.Sort(roles)
	return roles
}

func (r *fleetRig) replacedOnce(issues ...string) {
	r.t.Helper()
	for _, issue := range issues {
		if calls := r.replacementsOf(r.pods[issue]); len(calls) != 1 {
			r.t.Errorf("the pod of %s was replaced %d times, want once", issue, len(calls))
		}
	}
}

func (r *fleetRig) wantPodUpdateRecord(what string, want api.PodUpdateRounds) {
	r.t.Helper()
	if got := r.recordAsServed(r.s.podUpdateRoundsView()); got != r.recordAsServed(want) {
		r.t.Errorf("the record after %s is %s, want %s", what, got, r.recordAsServed(want))
	}
}

func (r *fleetRig) recordAsServed(rounds api.PodUpdateRounds) string {
	r.t.Helper()
	served, err := json.Marshal(rounds)
	if err != nil {
		r.t.Fatalf("encode the sweep's record: %v", err)
	}
	return string(served)
}

// The cap on open rounds is a cap on how much of the fleet is held waiting at once: an issue in a
// round has every worker of it told to do the steps of its update message (supervise.UpdateTask)
// and start nothing new, so a fleet-wide drift with no cap stops every worker of every issue at
// the first sweep. Under the cap the issues that fit go first — in the order of their keys, which
// is the order the sweep walks them in, and which is a fleet's keys as strings rather than as
// numbers — and an issue waits until one of them has finished and freed its slot. Nothing is lost
// by waiting: every pod of the fleet is replaced in the end, each after its own workers have
// pushed.
func TestPodUpdateMaxOpenRounds(t *testing.T) {
	t.Parallel()
	keys := []string{"LEGION-2", "LEGION-10", "LEGION-1000", "LEGION-30", "LEGION-4"}
	rig := newLimitRig(t, keys...)
	rig.s.cfg.PodUpdateMaxOpenRounds = new(2)

	rig.tick()
	rig.awaitRounds("the first sweep under a cap of two open rounds", "LEGION-10", "LEGION-1000")

	rig.tick()
	rig.tick()
	rig.awaitRounds("two more sweeps with both slots held", "LEGION-10", "LEGION-1000")
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("ReplacePod called %d times before a worker answered anything", len(calls))
	}

	for _, step := range []struct {
		answered string
		then     []string
	}{
		{answered: "LEGION-10", then: []string{"LEGION-1000", "LEGION-2"}},
		{answered: "LEGION-1000", then: []string{"LEGION-2", "LEGION-30"}},
		{answered: "LEGION-2", then: []string{"LEGION-30", "LEGION-4"}},
		{answered: "LEGION-30", then: []string{"LEGION-4"}},
		{answered: "LEGION-4"},
	} {
		rig.answer(step.answered)
		rig.sweepUntilReplaced(step.answered)
		rig.awaitRoundEnded(step.answered)
		rig.drifts(step.answered)
		rig.sweepUntilRounds("the pod of "+step.answered+" was replaced and its slot freed", step.then...)
	}

	rig.replacedOnce(keys...)
}

// The slots are counted from the claims, so a daemon that boots into a fleet already in rounds
// counts the rounds it finds rather than the ones it opened itself. Counted from its own memory
// — which a boot empties — it would read the whole project as idle and open the cap again over
// a fleet that is already at it, which is the one thing the cap is there to stop. And a round it
// did not open is still none of its business to end: a worker told to do the steps of its update
// message (supervise.UpdateTask) is waited for, boot or no boot.
func TestPodUpdateMaxOpenRoundsRestart(t *testing.T) {
	t.Parallel()
	keys := []string{"LEGION-1", "LEGION-2", "LEGION-3", "LEGION-4"}
	rig := newLimitRig(t, keys...)
	rig.drifts("LEGION-4")

	rig.tick()
	rig.awaitRounds("the first daemon's sweep under no cap", "LEGION-1", "LEGION-2", "LEGION-3")

	next := rig.restart()
	next.s.cfg.PodUpdateMaxOpenRounds = new(2)
	for _, key := range keys {
		next.drifts(key, limitDrift)
	}

	next.tick()
	next.tick()
	next.awaitRounds("two sweeps of a daemon that booted into three open rounds", "LEGION-1", "LEGION-2", "LEGION-3")
	if calls := next.replacements(); len(calls) != 0 {
		t.Fatalf("ReplacePod called %d times before a worker answered: the cap ends no round it finds open", len(calls))
	}

	next.answer("LEGION-1")
	next.sweepUntilReplaced("LEGION-1")
	next.awaitRoundEnded("LEGION-1")
	next.drifts("LEGION-1")
	next.sweepUntilRounds("the first of the three was replaced, which leaves two slots held", "LEGION-2", "LEGION-3")

	next.answer("LEGION-2")
	next.sweepUntilReplaced("LEGION-2")
	next.awaitRoundEnded("LEGION-2")
	next.drifts("LEGION-2")
	next.sweepUntilRounds("the second was replaced, which leaves fewer than two", "LEGION-3", "LEGION-4")
}

// A slot is a pod being carried, not a row in a table. An issue whose claims record no pod has
// nothing for its round to replace and nothing the round holds up — the round waits for a claim
// to run in a pod again — so holding a slot for it would spend the project's capacity on an
// issue the sweep can decide nothing of. The other way round, an issue waiting for a slot is
// asked afresh when it gets one: a pod whose drift has gone away in the meantime, because an
// operator rolled the template back, is a pod no round need stop any worker for.
func TestPodUpdateMaxOpenRoundsPodless(t *testing.T) {
	t.Parallel()
	rig := newLimitRig(t, "LEGION-1", "LEGION-2", "LEGION-3")
	rig.s.cfg.PodUpdateMaxOpenRounds = new(1)

	rig.tick()
	rig.awaitRounds("the first sweep under a cap of one", "LEGION-1")

	rig.podless("LEGION-1")
	rig.tick()
	rig.awaitRounds("the sweep that read the round's own issue recording no pod", "LEGION-1", "LEGION-2")

	rig.drifts("LEGION-3")
	rig.answer("LEGION-2")
	rig.sweepUntilReplaced("LEGION-2")
	rig.awaitRoundEnded("LEGION-2")
	rig.drifts("LEGION-2")
	for range 3 {
		rig.tick()
	}
	rig.awaitRounds("three sweeps with a free slot and nothing left that has drifted", "LEGION-1")
}

// A round over a pod its claims no longer record is a round over a pod that is gone, and it is
// carrying nothing: the walk ends it at the very sweep that reads it (reconcileIssuePodUpdate).
// So the count of the slots at the top of the sweep leaves it out, and an issue waiting for the
// one slot opens in that same sweep. The waiting issue is walked before the dead round's own, so
// nothing the walk does to the dead round can be what freed the slot: the slots are counted once,
// before the walk, and no end in the walk gives one back. The opening is read off the waiting
// issue's claim recording its round: the sweep asks the round's roles only at a tick after the
// one that opened it, once the claims record the round (askRound).
func TestPodUpdateADeadRoundHoldsNoSlot(t *testing.T) {
	t.Parallel()
	const waiting, waitingPod = "LEGION-483", "7d2b5e90-1c4a-4e36-b8f7-03a9c6d1e5b8"
	rig := newPodUpdateRig(t,
		podUpdateRole{role: claim.RoleImplementer, state: supervise.StateReady, session: true, contract: api.DaemonAPIVersion(),
			pod: podUpdateReplacementPod, round: podUpdateRound, reasons: podUpdateDrift, signalled: true, left: podUpdateRound},
		podUpdateRole{role: claim.RoleTester, state: supervise.StateReady, session: true, contract: api.DaemonAPIVersion(),
			pod: podUpdateReplacementPod},
	)
	rig.drifts(podUpdateDrift)
	rig.s.cfg.PodUpdateMaxOpenRounds = new(1)
	token := rig.driftingIssue(waiting, waitingPod)

	rig.tick()

	testwait.Eventually(t, waiting+" to hold the round over its own pod after the one sweep", func() bool {
		return rig.machineClaim(token).UpdateRound == supervise.PodRound(waitingPod)
	})
	rounds := rig.s.podUpdateRoundsView()
	if !slices.Equal(rounds.InRound, []string{waiting}) || len(rounds.WaitingOnMaxOpenRounds) != 0 {
		t.Errorf("the sweep recorded in a round %v and waiting on the open-round limit %v, want %s alone in a round and nothing waiting",
			rounds.InRound, rounds.WaitingOnMaxOpenRounds, waiting)
	}
	rig.awaitClaim(claim.RoleImplementer, "the round over the pod that went to end at the same sweep",
		func(c supervise.Claim) bool { return c.UpdateRound == "" })
}

// Which group holds a slot, read over each shape a sweep can find (holdsOpenRound). A round is
// carried where a claim holds the round over the pod the claims record, wherever that claim
// sorts, and where the claims record two pods with a round open, which is a replacement in
// flight. A round over a pod no claim records holds none, nor does a round no claim records any
// pod for, nor a group in no round.
func TestPodUpdateHoldsASlotOnlyForARoundItsClaimsCarry(t *testing.T) {
	t.Parallel()
	recording := func(role claim.Role, pod, round string) supervise.Claim {
		token := mustClaimToken(t, podUpdateIssue, role)
		c := supervise.Claim{Token: token, Issue: podUpdateIssue, Role: role, UpdateRound: round}
		if pod != "" {
			c.Locator = podUpdateLocator(token, podUpdateIssue, pod)
		}
		return c
	}
	dead, live := podUpdateRound, supervise.PodRound(podUpdateReplacementPod)
	for name, tc := range map[string]struct {
		group []supervise.Claim
		holds bool
	}{
		"a round over the pod the claims record": {group: []supervise.Claim{
			recording(claim.RoleImplementer, podUpdatePod, podUpdateRound),
			recording(claim.RoleTester, podUpdatePod, ""),
		}, holds: true},
		"a round over a pod no claim records": {group: []supervise.Claim{
			recording(claim.RoleImplementer, podUpdateReplacementPod, dead),
			recording(claim.RoleTester, podUpdateReplacementPod, ""),
		}},
		"the dead round on the first claim and the live one on the next": {group: []supervise.Claim{
			recording(claim.RoleImplementer, podUpdateReplacementPod, dead),
			recording(claim.RoleTester, podUpdateReplacementPod, live),
		}, holds: true},
		"two pods with a round open, a replacement in flight": {group: []supervise.Claim{
			recording(claim.RoleImplementer, podUpdateReplacementPod, dead),
			recording(claim.RoleTester, podUpdatePod, ""),
		}, holds: true},
		"a round no claim records a pod for": {group: []supervise.Claim{
			recording(claim.RoleImplementer, "", podUpdateRound),
		}},
		"no round": {group: []supervise.Claim{
			recording(claim.RoleImplementer, podUpdatePod, ""),
		}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := holdsOpenRound(tc.group); got != tc.holds {
				t.Errorf("holdsOpenRound = %t, want %t", got, tc.holds)
			}
		})
	}
}

// An opening is an ask that reached a worker. An issue no agent has run for has nobody to ask,
// so the sweep posts it nothing and its claims record no round: charged a slot and an opening all
// the same, such an issue would take the one opening of every sweep for ever — it can never
// record the round that would free it — and every issue behind it would wait on a round that
// never opened.
func TestPodUpdateMaxOpenRoundsChargesOnlyAnAskThatReachedAWorker(t *testing.T) {
	t.Parallel()
	workerless := "LEGION-1"
	keys := []string{workerless, "LEGION-2", "LEGION-3", "LEGION-4", "LEGION-5"}
	issues := make([]fleetIssue, 0, len(keys))
	for i, key := range keys {
		issue := limitIssue(i+1, key)
		if key == workerless {
			issue.unregistered = issue.roles
		}
		issues = append(issues, issue)
	}
	rig := newFleetRig(t, issues...)
	for _, key := range keys {
		rig.drifts(key, limitDrift)
	}
	rig.s.cfg.PodUpdateMaxOpenRounds = new(1)

	for _, key := range keys[1:] {
		rig.tick()
		rig.awaitRounds("the sweep whose one opening went to "+key, key)
		rig.answer(key)
		rig.sweepUntilReplaced(key)
		rig.drifts(key)
		rig.awaitRounds("the round of " + key + " ended with its pod")
	}

	if got := rig.claimOf(workerless, claim.RoleArchitect).UpdateRound; got != "" {
		t.Errorf("the issue with no worker records round %q, want none: nothing was asked of it", got)
	}
	if calls := rig.replacementsOf(rig.pods[workerless]); len(calls) != 0 {
		t.Errorf("the pod of the issue with no worker was replaced %d times, want never: no round was ever opened over it", len(calls))
	}
	rig.replacedOnce(keys[1:]...)
}

// An opening is charged for an ask that can reach a claim whose machine records it, and a failed
// claim is not one: it is posted like every other claim with a session and its machine ignores
// the post (supervise's table). An issue whose only claim with a session has failed therefore
// records no round however often it is asked, while another claim of it — one launching for the
// first time — records the pod, which is what keeps the sweep reading the issue as one whose
// round this daemon opened and whose claims have not recorded it yet. Charged an opening, it
// would hold its own slot for ever: at a cap of one, every other drifted issue of the fleet
// would wait for the daemon to restart.
func TestPodUpdateMaxOpenRoundsChargesNoOpeningPostedOnlyToAFailedClaim(t *testing.T) {
	t.Parallel()
	unreachable := "LEGION-1"
	keys := []string{unreachable, "LEGION-2", "LEGION-3"}
	issues := make([]fleetIssue, 0, len(keys))
	for i, key := range keys {
		issue := limitIssue(i+1, key)
		if key == unreachable {
			issue.roles = []claim.Role{claim.RoleArchitect, claim.RoleImplementer}
			issue.failed = []claim.Role{claim.RoleArchitect}
			issue.unregistered = []claim.Role{claim.RoleImplementer}
		}
		issues = append(issues, issue)
	}
	rig := newFleetRig(t, issues...)
	for _, key := range keys {
		rig.drifts(key, limitDrift)
	}
	rig.s.cfg.PodUpdateMaxOpenRounds = new(1)

	rig.tick()
	rig.wantPodUpdateRecord("the first sweep", api.PodUpdateRounds{
		Swept: true, MaxOpenRounds: new(1),
		InRound:                []string{"LEGION-2"},
		WaitingOnMaxOpenRounds: []string{"LEGION-3"},
	})
	rig.awaitRounds("the first sweep under a cap of one, walked from the issue no round can reach", "LEGION-2")

	rig.answer("LEGION-2")
	rig.sweepUntilReplaced("LEGION-2")
	rig.awaitRoundEnded("LEGION-2")
	rig.drifts("LEGION-2")
	rig.sweepUntilRounds("the pod of LEGION-2 was replaced and its slot freed", "LEGION-3")

	if got := rig.claimOf(unreachable, claim.RoleArchitect).UpdateRound; got != "" {
		t.Errorf("the failed architect records round %q, want none: no machine of a failed claim takes the round's post", got)
	}
	if calls := rig.replacementsOf(rig.pods[unreachable]); len(calls) != 0 {
		t.Errorf("the pod of the issue no round can reach was replaced %d times, want never: no round was ever opened over it", len(calls))
	}
	rig.replacedOnce("LEGION-2")
}

// An opening still in flight is one round, not two. The post that carries a round to a machine
// is asynchronous and a machine in a relaunch takes minutes to take it, so the sweep after an
// opening reads the claims of that issue recording no round at all. Read there as a new opening,
// the issue is either held behind the slot it is itself holding — and the operator's line then
// names an issue in a round as one waiting for a slot — or opened again and charged a second
// slot, which leaves another drifted issue waiting for a slot nothing is using.
//
// The lever is the state the defect is about. The issue's architect is held inside a Resume, as
// a relaunch into a pod being built holds it: its machine's lock is held for the whole of the
// sweeps below, so the round posted to it waits in its inbox and no sleep is needed to say so. A
// relaunching claim records no locator (supervise's letGo), so the pod the sweep reads is the
// one the issue's implementer records — a process that has started whose agent has not
// registered yet, which the round posts nothing to — and no claim of the issue can record the
// round until that relaunch ends.
func TestPodUpdateMaxOpenRoundsChargesNoSecondSlotForAnOpeningStillInFlight(t *testing.T) {
	t.Parallel()
	inFlight, second := "LEGION-1", "LEGION-2"
	relaunching := limitIssue(1, inFlight)
	relaunching.roles = []claim.Role{claim.RoleArchitect, claim.RoleImplementer}
	relaunching.unregistered = []claim.Role{claim.RoleImplementer}
	rig := newFleetRig(t, relaunching, limitIssue(2, second))
	for _, key := range []string{inFlight, second} {
		rig.drifts(key, limitDrift)
	}
	rig.s.cfg.PodUpdateMaxOpenRounds = new(2)
	rig.s.cfg.PodUpdateRoundsPerMinute = new(1)

	architect := rig.token(inFlight, claim.RoleArchitect)
	died := *rig.claimOf(inFlight, claim.RoleArchitect).Locator
	rig.rt.ScriptResume(fake.SpawnResult{Locator: *podUpdateLocator(architect, inFlight, rig.pods[inFlight])})
	entered, release := make(chan struct{}), make(chan struct{})
	releaseMachine := sync.OnceFunc(func() { close(release) })
	rig.rt.HoldResume(func() {
		rig.rt.HoldResume(nil)
		close(entered)
		<-release
	})
	defer releaseMachine()
	relaunch := pg.Worker(rig.ctx, pg.ClassSupervise)
	go func() {
		m, _ := rig.sup.Machine(architect)
		_ = m.Handle(relaunch, supervise.RuntimeObservation{
			Observation: runtime.Observation{Locator: died, Kind: runtime.Gone, Detail: "the process ended"},
		})
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the architect's machine never reached the Resume this test holds it in")
	}

	rig.tick()
	rig.wantPodUpdateRecord("the sweep that opened the round of the relaunching issue", api.PodUpdateRounds{
		Swept: true, MaxOpenRounds: new(2), RoundsPerMinute: new(1),
		InRound:                  []string{inFlight},
		WaitingOnRoundsPerMinute: []string{second},
	})

	rig.clock.advance(time.Minute)
	rig.tick()
	rig.wantPodUpdateRecord("the sweep after the opening, with its post still in flight", api.PodUpdateRounds{
		Swept: true, MaxOpenRounds: new(2), RoundsPerMinute: new(1),
		InRound: []string{inFlight, second},
	})
	rig.awaitRound(second, claim.RoleArchitect)

	rig.clock.advance(time.Minute)
	rig.tick()
	rig.wantPodUpdateRecord("the sweep with both of the cap's slots held", api.PodUpdateRounds{
		Swept: true, MaxOpenRounds: new(2), RoundsPerMinute: new(1),
		InRound: []string{inFlight, second},
	})

	releaseMachine()
	rig.awaitRounds("the relaunch ended and the held machine took the round it was posted", inFlight, second)

	rig.clock.advance(time.Minute)
	rig.tick()
	rig.wantPodUpdateRecord("the sweep after the opening landed on its claim", api.PodUpdateRounds{
		Swept: true, MaxOpenRounds: new(2), RoundsPerMinute: new(1),
		InRound: []string{inFlight, second},
	})
}

const limitChangedPod = "00000009-7a92-4c1f-8d35-2f6b9c0ad417"

func podChangedUnderAnOpening(t *testing.T, changed, second string) *fleetRig {
	t.Helper()
	posted := limitIssue(1, changed)
	posted.roles = []claim.Role{claim.RoleArchitect, claim.RoleImplementer}
	posted.unregistered = []claim.Role{claim.RoleImplementer}
	rig := newFleetRig(t, posted, limitIssue(2, second))
	for _, key := range []string{changed, second} {
		rig.drifts(key, limitDrift)
	}
	rig.s.cfg.PodUpdateMaxOpenRounds = new(1)

	architect := rig.token(changed, claim.RoleArchitect)
	died := *rig.claimOf(changed, claim.RoleArchitect).Locator
	rig.rt.ScriptResume(fake.SpawnResult{Err: errors.New("the pod this process ran in is going")})
	entered, release := make(chan struct{}), make(chan struct{})
	releaseMachine := sync.OnceFunc(func() { close(release) })
	rig.rt.HoldResume(func() {
		rig.rt.HoldResume(nil)
		close(entered)
		<-release
	})
	defer releaseMachine()
	relaunch := pg.Worker(rig.ctx, pg.ClassSupervise)
	go func() {
		m, _ := rig.sup.Machine(architect)
		_ = m.Handle(relaunch, supervise.RuntimeObservation{
			Observation: runtime.Observation{Locator: died, Kind: runtime.Gone, Detail: "the process ended"},
		})
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the architect's machine never reached the Resume this test holds it in")
	}

	rig.tick()
	rig.wantPodUpdateRecord("the sweep that opened the round over the pod that then changed", api.PodUpdateRounds{
		Swept: true, MaxOpenRounds: new(1),
		InRound:                []string{changed},
		WaitingOnMaxOpenRounds: []string{second},
	})

	releaseMachine()
	testwait.Eventually(t, "the architect of "+changed+" to fail with the round's post unrecorded", func() bool {
		c := rig.claimOf(changed, claim.RoleArchitect)
		return c.State == supervise.StateFailed && c.UpdateRound == ""
	})

	implementer := rig.token(changed, claim.RoleImplementer)
	left := *rig.claimOf(changed, claim.RoleImplementer).Locator
	rig.rt.ScriptSpawn(fake.SpawnResult{Locator: *podUpdateLocator(implementer, changed, limitChangedPod)})
	m, ok := rig.sup.Machine(implementer)
	if !ok {
		t.Fatalf("the implementer of %s is not supervised", changed)
	}
	if err := m.Handle(rig.ctx, supervise.RuntimeObservation{
		Observation: runtime.Observation{Locator: left, Kind: runtime.Gone, Detail: "the process ended with its pod"},
	}); err != nil {
		t.Fatalf("relaunch the implementer of %s into the pod that replaced its own: %v", changed, err)
	}
	if got := podOf(rig.claimOf(changed, claim.RoleImplementer).Locator); got != limitChangedPod {
		t.Fatalf("the implementer of %s records the pod %q, want the pod %s that replaced the round's own", changed, got, limitChangedPod)
	}
	return rig
}

// The slot of an opening whose pod changed under it comes back, where the pod in its place has
// drifted from nothing. The sweep's walk never reaches such an issue — a pod that has drifted
// from nothing with no round open over it is decided nothing — so the openings' own record is
// the only thing that can free the slot, and the round it names can never be recorded by any
// claim: the one claim it was posted to failed before its machine took the post, and the pod it
// is over is gone. Kept on the reading that a claim of the issue records a pod, the entry holds
// the slot for ever, and at a cap of one every other drifted issue of the project waits for the
// daemon to restart.
func TestPodUpdateMaxOpenRoundsFreesTheSlotOfAnOpeningWhosePodChangedToAnUndriftedOne(t *testing.T) {
	t.Parallel()
	changed, second := "LEGION-1", "LEGION-2"
	rig := podChangedUnderAnOpening(t, changed, second)
	rig.drifts(changed)

	rig.tick()

	rig.wantPodUpdateRecord("the sweep after the pod under this daemon's own opening changed", api.PodUpdateRounds{
		Swept: true, MaxOpenRounds: new(1),
		InRound: []string{second},
	})
	rig.awaitRounds("the slot of the opening whose pod changed came back", second)
	if got := rig.claimOf(changed, claim.RoleArchitect).UpdateRound; got != "" {
		t.Errorf("the failed architect of %s records round %q, want none: no machine of a failed claim takes the round's post", changed, got)
	}
}

// The same slot comes back where the pod in its place is drifted too, which is the harder half
// of the reading: the issue is an opening again at the next sweep, over the pod its claims
// record now, and the entry the openings still hold names the round over the pod that went. Read
// as a slot held, that entry holds the issue's own opening back — the issue waits behind a slot
// nothing but its own stale entry is using, which no later sweep can overwrite — and the issue
// behind it waits with it.
func TestPodUpdateMaxOpenRoundsFreesTheSlotOfAnOpeningWhosePodChangedToADriftedOne(t *testing.T) {
	t.Parallel()
	changed, second := "LEGION-1", "LEGION-2"
	rig := podChangedUnderAnOpening(t, changed, second)

	rig.tick()

	rig.wantPodUpdateRecord("the sweep after the pod under this daemon's own opening changed and drifted too", api.PodUpdateRounds{
		Swept: true, MaxOpenRounds: new(1),
		InRound: []string{second},
	})
	rig.awaitRounds("the slot of the opening whose pod changed came back", second)
	if calls := rig.replacementsOf(limitChangedPod); len(calls) != 0 {
		t.Errorf("the pod that replaced the round's own was replaced %d times, want never: no round was ever opened over it that a claim could record", len(calls))
	}
}

func (r *fleetRig) askRowsOf(issue string, role claim.Role) []int64 {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select id from outbox where kind = 'update_ask' and issue = $1 and payload->>'role' = $2 order by id`,
		issue, string(role))
	if err != nil {
		r.t.Fatalf("read the update asks of %s's %s: %v", issue, role, err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			r.t.Fatalf("read an update ask of %s's %s: %v", issue, role, err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the update asks of %s's %s: %v", issue, role, err)
	}
	return ids
}

// The per-minute limit is what paces a fleet-wide roll in time rather than in slots: with it, the
// workers of the fleet are asked a few at a minute, so a change lands as a sequence of small
// interruptions rather than one that stops everyone at once. It paces openings and nothing else
// — a round already open is neither ended nor paused nor asked again by it, since a worker told
// to do the steps of its update message (supervise.UpdateTask) and wait must be waited for — and
// every pod of the fleet is replaced in the end.
func TestPodUpdateRoundsPerMinute(t *testing.T) {
	t.Parallel()
	keys := []string{"LEGION-1", "LEGION-2", "LEGION-3", "LEGION-4", "LEGION-5"}
	rig := newLimitRig(t, keys...)
	rig.s.cfg.PodUpdateRoundsPerMinute = new(1)

	asked := map[string]int64{}
	for i := range keys {
		if i > 0 {
			rig.clock.advance(time.Minute)
		}
		rig.tick()
		rig.awaitRounds(fmt.Sprintf("sweep %d at one round a minute", i+1), keys[:i+1]...)
		for _, prev := range keys[:i] {
			rows := rig.askRowsOf(prev, claim.RoleArchitect)
			if len(rows) != 1 {
				t.Fatalf("%s holds the round with %d asks queued a sweep after it opened, want one", prev, len(rows))
			}
			if id, ok := asked[prev]; ok && rows[0] != id {
				t.Errorf("%s was asked in row %d, want the first ask's row %d: the limit asks no open round again", prev, rows[0], id)
			}
			asked[prev] = rows[0]
		}
	}
	rig.clock.advance(time.Minute)
	rig.tick()
	for _, key := range keys {
		rows := rig.askRowsOf(key, claim.RoleArchitect)
		if len(rows) != 1 {
			t.Fatalf("%s holds the round with %d asks queued a sweep after the last opening, want one", key, len(rows))
		}
		if id, ok := asked[key]; ok && rows[0] != id {
			t.Errorf("%s was asked in row %d, want the first ask's row %d: the limit asks no open round again", key, rows[0], id)
		}
	}

	for _, key := range keys {
		if held := rig.claimOf(key, claim.RoleArchitect); held.UpdateRound != rig.round(key) {
			t.Errorf("%s records round %q after the five sweeps, want its own open round: the limit ends none", key, held.UpdateRound)
		}
	}

	for _, key := range keys {
		rig.answer(key)
	}
	for _, key := range keys {
		rig.sweepUntilReplaced(key)
		rig.drifts(key)
	}
	rig.replacedOnce(keys...)

	two := newLimitRig(t, keys...)
	two.s.cfg.PodUpdateRoundsPerMinute = new(2)

	two.tick()
	two.awaitRounds("the first sweep at two rounds a minute", "LEGION-1", "LEGION-2")
}

// The gap the limit holds is shorter than the minute it is written in, because a sweep's own
// arrival wanders: ticks a minute apart reach the sweep a little early and a little late, and a
// gap of exactly a minute would drop every opening of a sweep that arrived early — one round a
// minute would become one every two. A gap short enough to pass that wander is still long
// enough to stop the burst it is there to stop: a sweep that ran long and the tick that follows
// it do not open two minutes' worth of rounds between them.
func TestPodUpdateRoundsPerMinuteJitter(t *testing.T) {
	t.Parallel()
	keys := []string{"LEGION-1", "LEGION-2", "LEGION-3", "LEGION-4", "LEGION-5"}
	rig := newLimitRig(t, keys...)
	rig.s.cfg.PodUpdateRoundsPerMinute = new(1)

	rig.tick()
	rig.awaitRounds("the first sweep of a daemon that has opened nothing", "LEGION-1")

	rig.clock.advance(59500 * time.Millisecond)
	rig.tick()
	rig.awaitRounds("a sweep 59.5 seconds after the last opening", "LEGION-1", "LEGION-2")

	rig.clock.advance(60500 * time.Millisecond)
	rig.tick()
	rig.awaitRounds("a sweep 60.5 seconds after the last opening", "LEGION-1", "LEGION-2", "LEGION-3")

	rig.clock.advance(50500 * time.Millisecond)
	rig.tick()
	rig.awaitRounds("a sweep 50.5 seconds after the last opening", "LEGION-1", "LEGION-2", "LEGION-3", "LEGION-4")

	rig.clock.advance(50 * time.Second)
	rig.tick()
	rig.tick()
	rig.awaitRounds("two sweeps 50 seconds after the last opening", "LEGION-1", "LEGION-2", "LEGION-3", "LEGION-4")
}

// A sweep's openings are dated from the sweep rather than from whatever its replacements took
// afterwards. A replacement waits its pod out, which is minutes, and the sweep makes them after
// it has walked the issues: dated from the end of the call, the openings of a slow sweep would
// be read as made minutes after they were, every sweep behind a slow one would fall inside the
// gap, and the fleet would be paced by how long its pods take to come back rather than by the
// key the operator set. A restarted daemon is at the other end of the same question: it has no
// record of what the daemon before it opened, so its first sweep opens as a first sweep does.
func TestPodUpdateRoundsPerMinuteSlowSweep(t *testing.T) {
	t.Parallel()
	keys := []string{"LEGION-1", "LEGION-2", "LEGION-3", "LEGION-4"}
	rig := newLimitRig(t, keys...)
	rig.s.cfg.PodUpdateRoundsPerMinute = new(1)
	start := rig.clock.Now()

	rig.tick()
	rig.awaitRounds("the first sweep", "LEGION-1")
	rig.answer("LEGION-1")

	rig.rt.HoldReplacePod(func() {
		rig.rt.HoldReplacePod(nil)
		rig.clock.advance(70 * time.Second)
	})
	rig.clock.advance(time.Minute)
	rig.tick()
	rig.sweepUntilReplaced("LEGION-1")
	rig.drifts("LEGION-1")
	if got, want := rig.clock.Now().Sub(start), 130*time.Second; got != want {
		t.Fatalf("the sweep's replacement held the clock for %s, want the minute to the sweep and the pod's seventy seconds, %s", got, want)
	}
	rig.sweepUntilRounds("the slow sweep opened one and held the rest back", "LEGION-2")

	rig.tick()
	rig.awaitRounds("the sweep seventy seconds after the slow sweep's opening", "LEGION-2", "LEGION-3")

	rig.clock.advance(50 * time.Second)
	rig.tick()
	rig.tick()
	rig.awaitRounds("two sweeps fifty seconds after the last opening", "LEGION-2", "LEGION-3")

	next := rig.restart()
	for _, key := range []string{"LEGION-2", "LEGION-3", "LEGION-4"} {
		next.drifts(key, limitDrift)
	}

	next.tick()
	next.awaitRounds("the first sweep of a restarted daemon", "LEGION-2", "LEGION-3", "LEGION-4")
}

// The one line an operator reads for the sweep (`legion claims list`) is this record, and these
// are real sweeps of the fleet writing it. Nothing else holds what it says: an issue in a round
// has that round on its claims, but an issue a limit held back is posted nothing at all and no
// claim of it says a word, so a fleet-wide roll that has stalled and one the limits are pacing
// read exactly alike without it. Each waiting issue is under the limit that held it back at that
// sweep, because that is the one an operator would have to raise to free it: the limits are read
// off the record together with the issues they are holding.
func TestClaimsListPodUpdateLine(t *testing.T) {
	t.Parallel()
	keys := []string{"LEGION-2", "LEGION-10", "LEGION-1000", "LEGION-30", "LEGION-4"}
	rig := newLimitRig(t, keys...)
	rig.s.cfg.PodUpdateMaxOpenRounds = new(2)
	rig.s.cfg.PodUpdateRoundsPerMinute = new(1)

	rig.wantPodUpdateRecord("a daemon whose first sweep has not run", api.PodUpdateRounds{})

	rig.tick()
	rig.awaitRounds("the first sweep at two open rounds and one a minute", "LEGION-10")
	rig.wantPodUpdateRecord("the first sweep", api.PodUpdateRounds{
		Swept: true, MaxOpenRounds: new(2), RoundsPerMinute: new(1),
		InRound:                  []string{"LEGION-10"},
		WaitingOnRoundsPerMinute: []string{"LEGION-1000", "LEGION-2", "LEGION-30", "LEGION-4"},
	})

	rig.clock.advance(time.Minute)
	rig.tick()
	rig.awaitRounds("a second sweep one minute later", "LEGION-10", "LEGION-1000")
	rig.wantPodUpdateRecord("the second sweep", api.PodUpdateRounds{
		Swept: true, MaxOpenRounds: new(2), RoundsPerMinute: new(1),
		InRound:                []string{"LEGION-10", "LEGION-1000"},
		WaitingOnMaxOpenRounds: []string{"LEGION-2", "LEGION-30", "LEGION-4"},
	})

	none := newLimitRig(t, keys...)
	none.tick()
	none.awaitRounds("one sweep under neither limit", keys...)
	none.wantPodUpdateRecord("a sweep of a project that sets neither key", api.PodUpdateRounds{
		Swept: true, InRound: []string{"LEGION-10", "LEGION-1000", "LEGION-2", "LEGION-30", "LEGION-4"},
	})
}
