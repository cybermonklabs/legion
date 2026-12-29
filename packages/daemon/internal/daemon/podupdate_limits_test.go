package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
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

func TestPodUpdateCancelsARestoredRoundWhenScopedSelectionIsRemoved(t *testing.T) {
	t.Parallel()
	const selected, waiting = "LEGION-501", "LEGION-502"
	const role = claim.RoleArchitect
	rig := newLimitRig(t, selected, waiting)
	rig.s.cfg.PodUpdateMaxOpenRounds = new(1)
	keepPodUpdateCodexAdmission(t, rig.s, selected)
	setPodUpdateCodexIssues(t, rig.s, selected)

	rig.tick()
	rig.awaitRounds("the sweep while the scoped issue was still selected", selected)
	route := newPodUpdateRoute(t, rig.s, rig.sup, quietLogger())
	route.refused(waiting, http.StatusConflict, "POD_UPDATE_LIMITED")
	rig.answer(selected)

	next := rig.restart()
	setPodUpdateCodexIssues(t, next.s)
	next.rt.ScriptIssuePod(selected, next.pods[selected])
	next.drifts(selected, limitDrift)
	next.drifts(waiting, limitDrift)
	if c := next.claimOf(selected, role); c.UpdateRound != next.round(selected) || c.UpdateSignalledAt == nil || podOf(c.Locator) != next.pods[selected] {
		t.Fatalf("after restart %s records round %q, answered %t, pod %q; want the answered round %q over %s",
			selected, c.UpdateRound, c.UpdateSignalledAt != nil, podOf(c.Locator), next.round(selected), next.pods[selected])
	}

	next.tick()
	drain := func(issue string) {
		done := make(chan struct{})
		next.sup.drained(next.token(issue, role), done)
		testwait.ReceiveWithin(t, 10*time.Second, "the sweep's decisions for "+issue, "the supervisor's inbox must drain", done)
	}
	drain(selected)
	if got := next.storedRound(selected); len(got) != 1 || got[role] != "" {
		t.Errorf("after removing %s from codex_issues, its stored rounds = %v, want the existing %s claim with no round",
			selected, got, role)
	}
	if c := next.claimOf(selected, role); podOf(c.Locator) != next.pods[selected] {
		t.Errorf("after cancellation %s records pod %q, want original pod %s", selected, podOf(c.Locator), next.pods[selected])
	}

	next.tick()
	drain(waiting)
	if got := next.storedRound(waiting); got[role] != next.round(waiting) {
		t.Errorf("after the cancellation %s's stored rounds = %v, want %s under max_open_rounds=1; sweep = %+v",
			waiting, got, next.round(waiting), next.s.podUpdateRoundsView())
	}
	if process, issue := next.rt.CallsOf("ReplacePod"), next.rt.CallsOf("ReplaceIssuePod"); len(process)+len(issue) != 0 {
		t.Errorf("the sweeps replaced pods by process %v or issue %v, want no replacement", process, issue)
	}
}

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
