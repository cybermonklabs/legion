package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// While a pause of the project is in force, a pause stop whose record the store did not take,
// which the claim's machine owes it (supervise.ClaimView.OwedStops), holds the pod of the role it
// stopped in every check of an update round that reads the pause's holds (podPauseHolds,
// owedStopHolds), whichever pause the stop was for. In each case the stop's transaction fails as
// the store failed it in the reproduction, with a connection failure (owedPauseStop), so the
// machine owes the stop and the store holds no hold of the pod, unless the case says otherwise.
// Each case counts the reads of the pod's workspace and the deletions of the pod the runtime made,
// over a disk that holds nothing origin lacks.

// owedPauseStop is a project pause's stop transaction (projectPause.stopped) over a rig's store
// that fails while it is armed as the server failed the stop's commit in the reproduction: with a
// connection failure (brokenConnection, SQLSTATE 08006), which the machine reads as a write it
// owes (supervise.SortClaimWriteFailure). So the machine publishes the claim stopped and owes the
// stop (supervise.Machine.OwedPauseStops), and the store holds neither the stop's row nor the hold
// of the pod. Disarmed, it is the real transaction, which the machine's next decision makes as its
// repair (supervise's putStops). pauses is set once the rig it writes through is built, before any
// stop is asked.
type owedPauseStop struct {
	pauses *projectPause
	armed  atomic.Bool
}

// stopped is the transaction as the rig's machines are handed it (podUpdateRigOptions.pauseStopped).
func (o *owedPauseStop) stopped(ctx context.Context, c supervise.Claim, stop supervise.PauseStop) error {
	if o.armed.Load() {
		return brokenConnection()
	}
	return o.pauses.stopped(ctx, c, stop)
}

// newOwedStopRig is a pod update rig whose machines read the project's pause flag (orderPause)
// and write a pause's stop through an owedPauseStop, armed, so each stop is owed until the test
// disarms it. The runtime answers the issue's pod there (ScriptIssuePod), so a sweep that finds no
// role process in the pod reads a pod the pause holds rather than one that went.
func newOwedStopRig(t *testing.T, opts podUpdateRigOptions, roles ...podUpdateRole) (*podUpdateRig, *orderPause, *owedPauseStop) {
	t.Helper()
	flag, stop := &orderPause{}, &owedPauseStop{}
	stop.armed.Store(true)
	opts.paused, opts.pauseStopped = flag.Paused, stop.stopped
	rig := newPodUpdateRigWith(t, opts, roles...)
	pods, err := rig.st.PodRecordsOf("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	stop.pauses = &projectPause{store: rig.st, records: projectRecords{Store: rig.records, project: "LEGION"}, pods: pods,
		project: "LEGION", token: podUpdateProject, now: rig.clock.Now, log: quietLogger(), workflow: &workflowRuntime{}}
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	return rig, flag, stop
}

// pauseLegion opens a pause of LEGION at the rig's clock, as the operator's pause writes its row
// (insertLegionPause), raises flag to it, and answers its id. It answers an error rather than
// failing the test, so a hook on a machine's goroutine may call it.
func (r *podUpdateRig) pauseLegion(flag *orderPause) (int64, error) {
	id, err := insertLegionPause(r.pool, r.clock.Now())
	if err != nil {
		return 0, fmt.Errorf("pause LEGION: %w", err)
	}
	flag.id.Store(id)
	return id, nil
}

// mustPause is pauseLegion on the test's goroutine.
func (r *podUpdateRig) mustPause(flag *orderPause) int64 {
	r.t.Helper()
	pause, err := r.pauseLegion(flag)
	if err != nil {
		r.t.Fatal(err)
	}
	return pause
}

// resumeLegion ends pause at the rig's clock, as the operator's resume ends it (endLegionPause),
// and drops flag.
func (r *podUpdateRig) resumeLegion(flag *orderPause, pause int64) {
	r.t.Helper()
	endLegionPause(r.t, r.pool, pause, r.clock.Now())
	flag.id.Store(0)
}

// stopForPause has pause's stop reach m's claim, token, as the pause's `pause_stop` row asks it
// (RequestSuspend with the pause, by released), on ctx, and answers what the decision answered:
// the stop transaction's own failure where it is armed.
func stopForPause(ctx context.Context, m *supervise.Machine, token claim.Token, pause int64) error {
	return m.Handle(ctx, supervise.RequestSuspend{Claim: token, By: supervise.SuspendedByReleased, Pause: pause,
		Reason: "the project is paused"})
}

// stopOwed has pause stop role (stopForPause) on the test's goroutine, and holds the stop to being
// owed (wantStopOwed).
func (r *podUpdateRig) stopOwed(role claim.Role, pause int64) {
	r.t.Helper()
	err := stopForPause(r.ctx, r.machineOf(role), r.tokens[role], pause)
	if err == nil {
		r.t.Fatalf("the pause's stop of the %s answered nil, want the failure of its transaction", role)
	}
	r.wantStopOwed(role, pause)
}

// owedStopWrong is what is wrong with role's stop for pause being owed, nil where nothing is:
// role's machine owes that one stop, naming the round's pod, and the store holds no hold of the
// issue's pod that stands. It answers rather than fails, so a hook on a machine's goroutine may
// ask it.
func (r *podUpdateRig) owedStopWrong(role claim.Role, pause int64) error {
	m, ok := r.sup.Machine(r.tokens[role])
	if !ok {
		return fmt.Errorf("the %s is not supervised", role)
	}
	if owed := m.OwedPauseStops(); len(owed) != 1 || owed[0].Pause != pause || owed[0].PodUID != podUpdatePod || owed[0].At.IsZero() {
		return fmt.Errorf("the %s's machine owes the stops %+v, want the one stop of pause %d in pod %s, with its moment", role, owed, pause, podUpdatePod)
	}
	if held, err := r.standingHolds(); err != nil || held != 0 {
		return fmt.Errorf("the store holds %d holds of the pod that stand (%v), want none: the stop's record did not land", held, err)
	}
	return nil
}

// wantStopOwed fails the test where owedStopWrong finds something wrong: a case whose stop the
// store took, or that the machine does not owe, proves nothing of the hold an owed stop makes.
func (r *podUpdateRig) wantStopOwed(role claim.Role, pause int64) {
	r.t.Helper()
	if err := r.owedStopWrong(role, pause); err != nil {
		r.t.Fatal(err)
	}
}

// standingHolds is how many holds of the issue's pod stand in the store (project_pause_pod_holds).
func (r *podUpdateRig) standingHolds() (int, error) {
	var held int
	err := r.pool.QueryRow(context.Background(), `select count(*) from project_pause_pod_holds
		where issue = $1 and ended_at is null`, podUpdateIssue).Scan(&held)
	return held, err
}

// repairOwed drives a decision of role's machine that writes nothing of its own, as owedWriteRig's
// nudge does: a prompt result naming a delivery the claim does not hold. The repair of an owed
// write at the head of every decision still runs (supervise's repair), which makes the owed stop's
// transaction again. What the decision answers is the dropped event's, which this does not read.
func (r *podUpdateRig) repairOwed(role claim.Role) {
	r.t.Helper()
	_ = r.machineOf(role).Handle(r.ctx, supervise.StreamPromptResult{Claim: r.tokens[role], DeliveryID: "no delivery of this claim", AgentInvoked: true})
}

// parkLaunch launches role, a claim seeded queued with no session, and the rig's wake pacing parks
// the launch (pacedUntil): the claim is launching with no process recorded and in no decision, the
// one processless claim a pause's stop stops at once (supervise's holdSuspendUntilReady). The
// rig's boot restored the claim launch_uncertain, as a boot restores every launch with no process
// recorded, so its launch is released to queued first and then spawned, the two steps of the
// daemon's relaunch of such a launch (releaseUnfinishedClaim, launchUnfinished).
func (r *podUpdateRig) parkLaunch(role claim.Role) {
	r.t.Helper()
	m := r.machineOf(role)
	if m.View().State == supervise.StateLaunchUncertain {
		if released, err := m.ReleaseUncertainLaunch(r.ctx); err != nil || !released {
			r.t.Fatalf("release the %s's uncertain launch = %t, %v; want it released to queued", role, released, err)
		}
	}
	r.handle(role, supervise.RequestSpawn{Claim: r.tokens[role]})
	if view := m.View(); view.State != supervise.StateLaunching || view.Locator != nil || view.WakeWaiting == nil {
		r.t.Fatalf("the %s is %s recording %+v with wake %+v, want its launch parked with no process", role, view.State, view.Locator, view.WakeWaiting)
	}
}

// readScopes is each read of the pod's workspace the runtime was asked for, in order: "through" a
// role's process (WorkspaceWork, named by the slot of the claim it reads through), or by the pod's
// launcher (PodWorkspaceWork), of every head of the disk or the ordinary read.
func (r *podUpdateRig) readScopes() []string {
	var scopes []string
	for _, call := range r.rt.Calls() {
		switch {
		case call.Method == "WorkspaceWork":
			agent, _ := call.Token.Slot()
			scopes = append(scopes, "through the "+string(agent))
		case call.Method == "PodWorkspaceWork" && call.AllHeads:
			scopes = append(scopes, "launcher, every head")
		case call.Method == "PodWorkspaceWork":
			scopes = append(scopes, "launcher, ordinary")
		}
	}
	return scopes
}

// podDeletions is the method of every deletion of the pod the runtime made, in order: a
// replacement through a process (ReplacePod), one by issue (ReplaceIssuePod), and a launch's
// replacement of the round's pod (ReplaceRoundPodAtLaunch). A call a last word refused deletes
// nothing and is not one.
func (r *podUpdateRig) podDeletions() []string {
	var made []string
	for _, call := range r.rt.Calls() {
		switch call.Method {
		case "ReplacePod", "ReplaceIssuePod", "ReplaceRoundPodAtLaunch":
			made = append(made, call.Method)
		}
	}
	return made
}

// wantPodHeld sweeps three times, letting each sweep's posts land before the next, and holds the
// runtime to the reads of the pod's workspace in reads, in order, and to no deletion of the pod:
// what a pause's hold leaves an update round. why says what holds the pod.
func (r *podUpdateRig) wantPodHeld(why string, reads ...string) {
	r.t.Helper()
	for range 3 {
		r.settleAll()
		r.tick()
	}
	r.settleAll()
	if got := r.readScopes(); !slices.Equal(got, reads) {
		r.t.Errorf("the pod's workspace was read %q, want %q: %s", got, reads, why)
	}
	if made := r.podDeletions(); len(made) != 0 {
		r.t.Fatalf("the runtime deleted the pod by %q, want no deletion: %s", made, why)
	}
}

// wantOwedStopLogged holds the daemon's log to one line of why the round waits for role's owed
// stop of pause (owedStopHoldsLine), naming the issue, the claim, the pause and the pod.
func (r *podUpdateRig) wantOwedStopLogged(role claim.Role, pause int64) {
	r.t.Helper()
	lines := loggedMessages(r.t, r.logs.String(), owedStopHoldsLine)
	if len(lines) != 1 {
		r.t.Fatalf("the owed stop's line was logged %d times, want once: %+v", len(lines), lines)
	}
	line := lines[0]
	if line["issue"] != podUpdateIssue || line["claim"] != string(r.tokens[role]) || line["pause"] != float64(pause) || line["pod"] != podUpdatePod {
		r.t.Errorf("the owed stop's line is %+v, want issue %s, claim %s, pause %d and pod %s", line, podUpdateIssue, r.tokens[role], pause, podUpdatePod)
	}
}

// (a) The implementer is the round's one member, asked, in the pod. A pause stops it and its stop
// is owed, so no role process remains in the pod and the store holds no hold of it. The store's
// row of the claim still records the process, since the stop's write did not land, so each sweep
// reads the pod's drift through it and then finds no process in the pod through the claim's
// machine (roundWithNoProcessInItsPod), where the owed stop holds the pod: no read of the
// workspace by issue and no replacement by issue. The daemon says once why the round waits, naming
// the issue, the claim, the pause and the pod (owedStopHoldsLine).
//
// Where the holds count no owed stop, the first sweep reads the workspace through the pod's
// launcher and replaces the pod by issue while the project is paused, as the reproduction did.
func TestAnOwedPauseStopHoldsAPodNoRoleProcessIsLeftIn(t *testing.T) {
	t.Parallel()
	const stopped = claim.RoleImplementer
	rig, flag, _ := newOwedStopRig(t, podUpdateRigOptions{}, readyWorker(stopped))
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitAsked(stopped, podUpdateRound)
	rig.settleAll()

	pause := rig.mustPause(flag)
	rig.stopOwed(stopped, pause)
	rig.wantPodHeld("the pause's stop of the implementer is owed while the pause is in force")
	rig.wantOwedStopLogged(stopped, pause)
	const waitsLine = "supervise: no claim of this update round records a process in its pod, and a project's pause holds the pod; the round waits for the hold to end"
	if lines := loggedMessages(t, rig.logs.String(), waitsLine); len(lines) == 0 {
		t.Error("the sweep did not say that a project's pause holds the round's pod")
	}
}

// (b) The implementer and the tester are the round's members in the pod, both asked, and the
// tester has answered. A pause stops the implementer and its stop is owed, while the tester's
// process is still live in the pod. The round would be replaced through the tester's process, and
// the owed stop holds it (readReplacement's waitsForPause): no read through that process and no
// replacement.
//
// Where the holds count no owed stop, the sweep reads the workspace through the tester's process,
// passes over the implementer the pause stopped, and replaces the pod while the project is paused.
func TestAnOwedPauseStopHoldsAPodAnotherRoleStillRunsIn(t *testing.T) {
	t.Parallel()
	const stopped, running = claim.RoleImplementer, claim.RoleTester
	rig, flag, _ := newOwedStopRig(t, podUpdateRigOptions{}, readyWorker(stopped), readyWorker(running))
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitAsked(stopped, podUpdateRound)
	rig.awaitAsked(running, podUpdateRound)
	rig.signal(running, "a1b2c3d")
	rig.settleAll()

	pause := rig.mustPause(flag)
	rig.stopOwed(stopped, pause)
	if c := rig.claimOf(running); podOf(c.Locator) != podUpdatePod {
		t.Fatalf("the %s records %+v, want its process live in the round's pod", running, c.Locator)
	}
	rig.wantPodHeld("the pause's stop of the implementer is owed while the pause is in force")
	rig.wantOwedStopLogged(stopped, pause)
	const waitsLine = "supervise: a project's pause holds the pod of this update round; the replacement waits for the hold to end"
	if lines := loggedMessages(t, rig.logs.String(), waitsLine); len(lines) == 0 {
		t.Error("the sweep did not say that a project's pause holds the round's pod")
	}
}

// Retirement does not settle a pause stop whose transaction still fails. The same stop holds
// the pod during the pause and covers it after the resume, whether the remaining round member
// runs in the pod or has already been suspended. A landed stop has the same protection through
// the store; retiring without a pause stop leaves the ordinary replacement unchanged.
func TestARetiredClaimsOwedPauseStopHoldsAndCoversTheRoundsPod(t *testing.T) {
	t.Parallel()
	const stopped, member = claim.RoleReviewer, claim.RoleTester
	for _, byIssue := range []bool{true, false} {
		route, deletion, ordinary := "through a process", "ReplacePod", "through the tester"
		if byIssue {
			route, deletion, ordinary = "by issue", "ReplaceIssuePod", "launcher, ordinary"
		}
		for _, outcome := range []string{"owed", "landed", "no stop"} {
			t.Run(route+", "+outcome, func(t *testing.T) {
				t.Parallel()
				disk := newPodDisk()
				rig, flag, stop := newOwedStopRig(t, podUpdateRigOptions{pod: podFacts{disk: disk}},
					readyWorker(stopped), readyWorker(member))
				disk.holdUnbookmarked(podUpdatePod, stoppedPodCommit)
				rig.driftsBy(floorDrift(t))
				rig.tick()
				rig.awaitAsked(stopped, podUpdateRound)
				rig.awaitAsked(member, podUpdateRound)
				rig.signal(member, "a1b2c3d")
				rig.settleAll()
				if byIssue {
					rig.handle(member, supervise.RequestSuspend{Claim: rig.tokens[member], By: supervise.SuspendedByDaemon})
				}

				pause := rig.mustPause(flag)
				switch outcome {
				case "owed":
					rig.stopOwed(stopped, pause)
				case "landed":
					stop.armed.Store(false)
					rig.handle(stopped, supervise.RequestSuspend{Claim: rig.tokens[stopped], By: supervise.SuspendedByReleased, Pause: pause})
				}
				// The retirement itself can owe its write too; the published state and owed stop,
				// not whether that decision's write landed, are the facts this case exercises. A
				// retired machine whose writes landed is evicted once it is quiescent
				// (supervisor.evictLocked), so the pin keeps it for the reads of its claim and its
				// owed stops.
				retired, release, found, err := rig.sup.MachineOf(rig.ctx, rig.tokens[stopped])
				if err != nil || !found {
					t.Fatalf("pin the %s's machine: found %v, %v", stopped, found, err)
				}
				_ = retired.Handle(rig.ctx, supervise.RequestStop{Claim: rig.tokens[stopped], By: supervise.SuspendedByOperator})
				if c := retired.Claim(); c.State != supervise.StateRetired {
					t.Fatalf("the stopped claim is %s, want retired", c.State)
				}
				if outcome == "owed" {
					rig.wantStopOwed(stopped, pause)
					if rows := rig.stopRowPods(); len(rows) != 0 {
						t.Fatalf("the store holds stop rows %q, want none while the stop is owed", rows)
					}
				} else if owed := retired.OwedPauseStops(); len(owed) != 0 {
					t.Fatalf("the retired claim owes %+v, want no stop for %s", owed, outcome)
				}
				release()
				if outcome != "no stop" {
					rig.wantPodHeld("the retired claim's pause stop still holds the pod while paused")
					if outcome == "owed" {
						rig.wantOwedStopLogged(stopped, pause)
					}
				}

				rig.resumeLegion(flag, pause)
				stop.pauses.endLiveHolds(rig.ctx, store.Pause{ID: pause, Project: "LEGION"})
				rig.awaitSwept(member, "the round to end after the resume", func(c supervise.Claim) bool { return c.UpdateRound == "" })
				if outcome != "no stop" {
					rig.wantStoppedPodKept("found work", "launcher, every head")
					if outcome == "owed" {
						rig.wantStopOwed(stopped, pause)
					}
				} else {
					if reads := rig.readScopes(); !slices.Equal(reads, []string{ordinary}) {
						t.Errorf("the pod's workspace was read %q, want the ordinary read %q without a pause stop", reads, ordinary)
					}
					if made := rig.podDeletions(); !slices.Equal(made, []string{deletion}) {
						t.Errorf("the runtime deleted the pod by %q, want one %s without a pause stop", made, deletion)
					}
				}
			})
		}
	}
}

// (c) The stop becomes owed after a replacement read the holds, the walk's and its own after its
// read of the claims, and before its last word: while the runtime waits for the pod's launch turn,
// a pause opens and stops a role, and its stop is owed. The last word reads the holds again under
// the turn (clockWithHoldsNow), counts the owed stop, and refuses the replacement, and the pod
// stays. The read of the workspace the replacement made before its call was made before the stop,
// and the next sweeps read the pod no more.
//
// Where the last words count no owed stop, each replacement deletes the pod the owed stop holds.
func TestTheLastWordRefusesAReplacementOverAPauseStopOwedUnderTheLaunchTurn(t *testing.T) {
	t.Parallel()
	// The replacement by issue (issueReplacementDue). The members are the implementer, which an
	// idle release suspended before the round's ask reached it, and the tester, which answered and
	// which the daemon then suspended: no process runs in the pod. The reviewer's launch is parked by
	// the wake pacing with no process (parkLaunch), so it holds nothing of the round, and it is the
	// role the pause stops under the turn.
	t.Run("by issue", func(t *testing.T) {
		const parked = claim.RoleReviewer
		rig, flag, _ := newOwedStopRig(t, podUpdateRigOptions{wakePace: pacedUntil(podUpdateStart.Add(4 * time.Hour))},
			releasedUnasked(claim.RoleImplementer), answeredThenSuspended(claim.RoleTester),
			podUpdateRole{role: parked, state: supervise.StateQueued})
		rig.parkLaunch(parked)

		rig.underLaunchTurn(rig.rt.HoldReplaceIssuePod, "a replacement by issue to find the reviewer's stop owed under the pod's launch turn", func() {
			pause := rig.mustPause(flag)
			rig.stopOwed(parked, pause)
		})

		if made := rig.podDeletions(); len(made) != 0 {
			t.Fatalf("the runtime deleted the pod by %q, want the last word under the launch turn to refuse it: the reviewer's stop is owed", made)
		}
		rig.wantRefusedUnderTurn(byIssueNotDueLine, "a project's pause holds the pod")
		rig.wantPodHeld("the reviewer's stop is owed while the pause is in force", "launcher, ordinary")
		if asked := rig.byIssueAsks(); len(asked) != 1 || asked[0].Method != "ReplaceIssuePodNotDue" {
			t.Fatalf("the runtime was asked to replace the pod by issue %+v, want only the call the last word refused", asked)
		}
	})

	// The replacement through a process (replacementDue). The implementer is the round's one
	// member, in the pod, and it answers, so the round is complete. The pause stops the implementer
	// itself under the turn, so its process goes before the deletion would have taken it.
	t.Run("through a process", func(t *testing.T) {
		const stopped = claim.RoleImplementer
		rig, flag, _ := newOwedStopRig(t, podUpdateRigOptions{}, readyWorker(stopped))
		rig.drifts(podUpdateDrift)
		rig.tick()
		rig.awaitAsked(stopped, podUpdateRound)
		rig.signal(stopped, "a1b2c3d")
		rig.settleAll()

		rig.underLaunchTurn(rig.rt.HoldReplacePod, "a replacement through a process to find the implementer's stop owed under the pod's launch turn", func() {
			pause := rig.mustPause(flag)
			rig.stopOwed(stopped, pause)
		})

		if made := rig.podDeletions(); len(made) != 0 {
			t.Fatalf("the runtime deleted the pod by %q, want the last word under the launch turn to refuse it: the implementer's stop is owed", made)
		}
		rig.wantRefusedUnderTurn(backgroundNotDueLine, "a project's pause holds the pod")
		rig.wantPodHeld("the implementer's stop is owed while the pause is in force", "through the "+string(stopped))
		if asked := append(rig.replacements(), rig.notDue()...); len(asked) != 1 || asked[0].Method != "ReplacePodNotDue" {
			t.Fatalf("the runtime was asked to replace the pod %+v, want only the call the last word refused", asked)
		}
	})
}

// (d) A launch into the round's pod with no process in it reads the round over (roundPodEnds) and
// has the pod's launcher read the workspace. While that read runs, a pause opens and stops another
// claim of the issue, the reviewer, whose launch the wake pacing parked with no process
// (parkLaunch). The launch reads the claims and the holds again after its read and before it
// records the replacement (launchReadAgain): the stop holds the pod, so the launch keeps it, says
// why, and records no replacement, and the next sweeps read and delete nothing. That holds with the
// stop owed, and with its record landed, which opens the store's own hold of the pod.
//
// Where the launch reads the holds only before its read, it records the replacement and has the
// runtime replace the pod the pause holds.
func TestALaunchUnderARoundReadsThePauseHoldsAgainAfterItsWorkspaceRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		landed bool
	}{
		{name: "the stop is owed"},
		{name: "the stop's record landed", landed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const launched, parked = claim.RoleTester, claim.RoleReviewer
			rig, flag, stop := newOwedStopRig(t, podUpdateRigOptions{wakePace: pacedUntil(podUpdateStart.Add(4 * time.Hour))},
				answeredThenSuspended(launched), podUpdateRole{role: parked, state: supervise.StateQueued})
			stop.armed.Store(!tc.landed)
			rig.parkLaunch(parked)

			// The hook runs on the launching machine's goroutine, inside its decision and under the
			// pod's launch turn, so it fails nothing itself: it hands what it found to the test.
			m, token, ctx := rig.machineOf(parked), rig.tokens[parked], rig.worker()
			stopped := make(chan error, 1)
			rig.rt.OnWorkspaceWork(func() {
				rig.rt.OnWorkspaceWork(nil)
				pause, err := rig.pauseLegion(flag)
				if err == nil {
					err = stopForPause(ctx, m, token, pause)
					if tc.landed && err != nil {
						err = fmt.Errorf("the pause's stop of the %s, whose record lands: %w", parked, err)
					} else if !tc.landed {
						err = rig.owedStopWrong(parked, pause)
					}
				}
				stopped <- err
			})
			rig.intoRoundPod(launched)
			rig.handle(launched, supervise.RequestResume{Claim: rig.tokens[launched], By: supervise.SuspendedByOperator})
			if err := testwait.Receive(t, "the pause's stop of the reviewer inside the launch's read of the workspace", stopped); err != nil {
				t.Fatal(err)
			}
			if tc.landed {
				if held, err := rig.standingHolds(); err != nil || held != 1 {
					t.Fatalf("the store holds %d holds of the pod that stand (%v), want the one the stop's record opened", held, err)
				}
			}
			testwait.Eventually(t, "the launch of the tester to answer the round over the pod", func() bool {
				return len(rig.launchKeptBecause(launched)) > 0 || len(rig.rt.CallsOf("ReplaceRoundPodAtLaunch")) > 0
			})

			recorded, err := rig.st.PodReplacements(rig.ctx, podUpdateProject)
			if err != nil {
				t.Fatal(err)
			}
			if made := rig.podDeletions(); len(recorded) != 0 || len(made) != 0 {
				t.Fatalf("the launch recorded %d replacements and the runtime deleted the pod by %q, want neither: the pause's stop holds the pod", len(recorded), made)
			}
			if reasons := rig.launchKeptBecause(launched); len(reasons) != 1 ||
				!strings.Contains(reasons[0], "read again after the read of the pod's workspace: a project's pause holds the pod") {
				t.Errorf("the launch kept the pod because %q, want once because a project's pause holds the pod at its reading after the read", reasons)
			}
			if launches := rig.launchesOf(launched); len(launches) != 1 {
				t.Errorf("the %s was launched %d times, want once", launched, len(launches))
			}
			rig.wantPodHeld("the pause's stop of the reviewer holds the pod", "launcher, ordinary")
		})
	}
}

// (e) A pause stops the implementer, the round's one member, and its stop is owed. The pause ends,
// the claim's next decision makes the owed write again and the store fails it again, and a second
// pause opens. The second pause stops nothing of the implementer, which is suspended already, so
// the one stop the machine owes is the first pause's. While the second pause is in force, that stop
// holds the pod: no read of the workspace and no replacement. The line of why the round waits is
// written once, under the first pause.
//
// Where the holds count only the stops of the pause in force, the first sweep under the second
// pause reads the workspace and replaces the pod by issue.
func TestAPauseStopOwedThroughItsResumeHoldsThePodUnderTheNextPause(t *testing.T) {
	t.Parallel()
	const stopped = claim.RoleImplementer
	rig, flag, _ := newOwedStopRig(t, podUpdateRigOptions{}, readyWorker(stopped))
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitAsked(stopped, podUpdateRound)
	rig.settleAll()

	first := rig.mustPause(flag)
	rig.stopOwed(stopped, first)
	rig.wantPodHeld("the pause's stop of the implementer is owed while that pause is in force")

	rig.clock.advance(time.Minute)
	rig.resumeLegion(flag, first)
	rig.repairOwed(stopped)
	rig.wantStopOwed(stopped, first)
	rig.clock.advance(time.Minute)
	second := rig.mustPause(flag)

	rig.wantPodHeld(fmt.Sprintf("the stop of pause %d is owed while pause %d is in force", first, second))
	rig.wantStopOwed(stopped, first)
	rig.wantOwedStopLogged(stopped, first)
}

// (f) A pause stops the implementer, the round's one member, and its stop is owed, which holds the
// pod. The store then takes writes again, and the claim's next decision makes the owed write: the
// stop's record lands and opens the store's hold of the pod, and the machine owes nothing. That
// hold keeps the round waiting while the pause is in force, and the line of the owed stop
// (owedStopHoldsLine), written at the first read that counted the stop, is not written again.
// After the resume no claim of the pod is live, and the round goes on: the pod's launcher reads
// every head of the disk, finds nothing that origin lacks, and the pod is replaced by issue.
func TestAnOwedPauseStopThatLandsLeavesThePodToTheStoresHold(t *testing.T) {
	t.Parallel()
	const stopped = claim.RoleImplementer
	rig, flag, stop := newOwedStopRig(t, podUpdateRigOptions{}, readyWorker(stopped))
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitAsked(stopped, podUpdateRound)
	rig.settleAll()

	pause := rig.mustPause(flag)
	rig.stopOwed(stopped, pause)
	rig.wantPodHeld("the pause's stop of the implementer is owed while the pause is in force")

	stop.armed.Store(false)
	rig.repairOwed(stopped)
	if owed := rig.machineOf(stopped).OwedPauseStops(); len(owed) != 0 {
		t.Fatalf("the %s's machine owes %+v after its repair landed, want nothing", stopped, owed)
	}
	if held, err := rig.standingHolds(); err != nil || held != 1 {
		t.Fatalf("the store holds %d holds of the pod that stand (%v), want the one the landed stop opened", held, err)
	}
	rig.wantPodHeld("the store's hold of the pod holds it while the pause is in force")
	rig.wantOwedStopLogged(stopped, pause)

	rig.clock.advance(time.Minute)
	rig.resumeLegion(flag, pause)
	rig.awaitSwept(stopped, "the post-pause round to read its disk and end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	if reads := rig.readScopes(); len(reads) == 0 || slices.ContainsFunc(reads, func(scope string) bool { return scope != "launcher, every head" }) {
		t.Fatalf("the pod's workspace was read %q, want only the launcher's read of every head", reads)
	}
	if made := rig.podDeletions(); len(made) != 1 || made[0] != "ReplaceIssuePod" {
		t.Fatalf("the runtime deleted the pod by %q, want one replacement by issue after the resume", made)
	}
}

// (g) Two reads of the pause's holds overlap, as the sweep, the controller's request and the
// launches' hook can on goroutines of their own. The first reads the claims' machines while a
// pause is in force and before the pause's stop of the implementer is owed. Before it counts the
// stops it read (supervision.afterMachinesRead), the stop becomes owed, and a second read counts
// the stop and logs it (owedStopHoldsLine). The first read then forgets no stop that the
// implementer's machine, as it publishes now, still owes, although its own reading of the machines
// found none, so a third read finds the stop logged, and the line is written once across the three.
//
// Where a read forgets each logged stop its own reading of the machines did not find, the first
// read forgets the stop the second logged, and the third logs it again.
func TestAReadOfTheMachinesMadeBeforeAStopWasOwedForgetsNoStopALaterReadLogged(t *testing.T) {
	t.Parallel()
	const stopped = claim.RoleImplementer
	rig, flag, _ := newOwedStopRig(t, podUpdateRigOptions{}, readyWorker(stopped))
	pause := rig.mustPause(flag)
	claims, err := rig.sup.EveryClaimOfProject(rig.ctx)
	if err != nil {
		t.Fatal(err)
	}
	readHolds := func() {
		t.Helper()
		if _, err := rig.s.podPauseHolds(rig.ctx, "", claims, rig.clock.Now()); err != nil {
			t.Fatalf("read the pause's holds: %v", err)
		}
	}
	overlapped := false
	rig.s.afterMachinesRead = func() {
		rig.s.afterMachinesRead = nil
		if owed := rig.machineOf(stopped).OwedPauseStops(); len(owed) != 0 {
			t.Fatalf("the %s's machine owes %+v at the first read of the machines, want nothing yet", stopped, owed)
		}
		rig.stopOwed(stopped, pause)
		readHolds()
		rig.wantOwedStopLogged(stopped, pause)
		overlapped = true
	}
	readHolds()
	if !overlapped {
		t.Fatal("no second read of the pause's holds ran between the first's read of the machines and its count of their stops")
	}
	readHolds()
	rig.wantStopOwed(stopped, pause)
	rig.wantOwedStopLogged(stopped, pause)
}

// A read of the pause's holds snapshots an owed stop and waits at afterMachinesRead. Another read
// logs the stop once, its repair lands, and a further read forgets it because the live machine
// owes nothing. When the stale read continues, its snapshot still protects the pod, but must not
// log the repaired stop again (owedStopHoldsLine).
//
// Where noteOwedStops records from the snapshot alone, the stale read restores the forgotten stop
// and writes its line a second time.
func TestAReadOfTheMachinesMadeBeforeAStopsRepairDoesNotLogTheStopAgain(t *testing.T) {
	t.Parallel()
	const stopped = claim.RoleImplementer
	rig, flag, stop := newOwedStopRig(t, podUpdateRigOptions{}, readyWorker(stopped))
	pause := rig.mustPause(flag)
	rig.stopOwed(stopped, pause)
	claims, err := rig.sup.EveryClaimOfProject(rig.ctx)
	if err != nil {
		t.Fatal(err)
	}
	readHolds := func() {
		t.Helper()
		if _, err := rig.s.podPauseHolds(rig.ctx, "", claims, rig.clock.Now()); err != nil {
			t.Fatalf("read the pause's holds: %v", err)
		}
	}
	overlapped := false
	rig.s.afterMachinesRead = func() {
		rig.s.afterMachinesRead = nil
		rig.wantStopOwed(stopped, pause)
		readHolds()
		rig.wantOwedStopLogged(stopped, pause)

		stop.armed.Store(false)
		rig.repairOwed(stopped)
		if owed := rig.machineOf(stopped).OwedPauseStops(); len(owed) != 0 {
			t.Fatalf("the %s's machine owes %+v after its repair landed, want nothing", stopped, owed)
		}
		if held, err := rig.standingHolds(); err != nil || held != 1 {
			t.Fatalf("the store holds %d holds of the pod that stand (%v), want the one the landed stop opened", held, err)
		}
		readHolds()
		rig.wantOwedStopLogged(stopped, pause)
		overlapped = true
	}
	readHolds()
	if !overlapped {
		t.Fatal("no repair and later read of the pause's holds ran between the stale read's snapshot and its count of the stops")
	}
	rig.wantOwedStopLogged(stopped, pause)
	readHolds()
	rig.wantOwedStopLogged(stopped, pause)
}

// A stop still in its transaction is neither owed nor recorded. The process replacement's last
// word must keep the pod for that decision while paused, even after the ordinary round bound.
func TestAProcessReplacementsLastWordKeepsThePodForAPauseStopStillInADecision(t *testing.T) {
	t.Parallel()
	const stopped, running = claim.RoleReviewer, claim.RoleTester
	flag := &orderPause{}
	stop, inside, gate := gatedBrokenStop()
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{paused: flag.Paused, pauseStopped: stop},
		readyWorker(stopped), readyWorker(running))
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitAsked(stopped, podUpdateRound)
	rig.awaitAsked(running, podUpdateRound)
	rig.signal(stopped, "a1b2c3d")
	rig.signal(running, "a1b2c3d")
	rig.settleAll()
	rig.clockAt(podUpdateBound)

	m := rig.machineOf(stopped)
	var decided chan error
	release := sync.OnceFunc(func() {
		close(gate)
		if decided != nil {
			if err := testwait.Receive(t, "the pause's held stop to fail its transaction", decided); err == nil {
				t.Error("the pause's stop answered nil, want the broken connection that leaves it owed")
			}
		}
	})
	t.Cleanup(release)
	ran := false
	rig.rt.HoldReplacePod(func() {
		rig.rt.HoldReplacePod(nil)
		pause := rig.mustPause(flag)
		decided = make(chan error, 1)
		go func() { decided <- stopForPause(rig.worker(), m, rig.tokens[stopped], pause) }()
		testwait.Receive(t, "the pause's stop to wait in its transaction under the launch turn", inside)
		if owed := m.OwedPauseStops(); len(owed) != 0 {
			t.Fatalf("the stop is already owed %+v, want it still in its decision", owed)
		}
		if held, err := rig.standingHolds(); err != nil || held != 0 {
			t.Fatalf("the store holds %d standing pod holds (%v), want none before the stop's transaction answers", held, err)
		}
		ran = true
	})
	testwait.Eventually(t, "the process replacement's last word to read the pause stop in flight", func() bool {
		rig.tick()
		return ran
	})
	if reads := rig.readScopes(); len(reads) != 1 || !strings.HasPrefix(reads[0], "through the ") {
		t.Errorf("the pod's workspace was read %q, want one ordinary read through a process before the pause began", reads)
	}
	if made := rig.podDeletions(); len(made) != 0 {
		t.Fatalf("the runtime deleted the pod by %q, want none while the pause's stop is still in its decision", made)
	}
	rig.wantRefusedUnderTurn(backgroundNotDueLine, "the machine of the reviewer is in a decision")
	release()
}

// A read of the pause's holds over one issue's claims, as a replacement's last word and the
// controller's request make it (clockWithHoldsNow, requestPodUpdate), answers the stops of that
// issue alone. A pause of LEGION stops the rig's implementer, in P, and the implementer of a second
// issue, in that issue's pod Q, and each stop's transaction fails, so each machine owes its stop.
// An earlier pause's row of the rig's issue names no pod, and the issue's Sandbox holds R when the
// holds are read. The read over the rig's issue's claims answers P, from the owed stop, and R, the
// row bound to the issue's live pod, which it logs once (pauseStopsBoundLine); it answers no stop
// of the second issue, and Q in no stop of the rig's issue. A read over every issue's claims
// answers the second issue's owed stop of Q too, and binds nothing again. A read for the second
// issue over none of its claims, as a last word reads it once every claim of the issue has retired
// (roundGroup leaves retired claims out), answers Q all the same.
//
// Where every owed stop is merged into the answer whichever issues the read is over, the read over
// the rig's issue's claims answers the second issue's stop of Q. Where the read leaves out the
// issue it is for when its claims name none of it, the read for the second issue answers no stop.
func TestAReadOfOneIssuesPauseStopsAnswersNoStopAnotherIssuesMachineOwes(t *testing.T) {
	t.Parallel()
	const stopped = claim.RoleImplementer
	const other, otherPod, livePod = defaultChangeSecondIssue, defaultChangeSecondPod, podUpdateReplacementPod
	rig, flag, _ := newOwedStopRig(t, podUpdateRigOptions{}, readyWorker(stopped))
	otherToken := rig.secondIssue(other, otherPod)
	rig.stoppedInPod(stopped, "")

	pause := rig.mustPause(flag)
	rig.stopOwed(stopped, pause)
	otherMachine, ok := rig.sup.Machine(otherToken)
	if !ok {
		t.Fatalf("the implementer of %s is not supervised", other)
	}
	if err := stopForPause(rig.ctx, otherMachine, otherToken, pause); err == nil {
		t.Fatalf("the pause's stop of the implementer of %s answered nil, want the failure of its transaction", other)
	}
	if owed := otherMachine.OwedPauseStops(); len(owed) != 1 || owed[0].PodUID != otherPod {
		t.Fatalf("the implementer of %s owes the stops %+v, want the one stop in its pod %s", other, owed, otherPod)
	}
	rig.resumeLegion(flag, pause)
	rig.rt.ScriptIssuePod(podUpdateIssue, livePod)

	claims, err := rig.sup.EveryClaimOfProject(rig.ctx)
	if err != nil {
		t.Fatal(err)
	}
	wantOwnStops := func(read string, holds map[string]podPause) {
		t.Helper()
		if stops := holds[podUpdateIssue].stops; !stops.Covers(podUpdatePod) || !stops.Covers(livePod) || stops.Covers(otherPod) || stops.Unbound {
			t.Errorf("%s: the stops say %+v of the rig's issue's pods, want P (%s) from the owed stop and R (%s) from the bound row, and not %s's pod Q (%s)",
				read, stops, podUpdatePod, livePod, other, otherPod)
		}
	}
	holds, err := rig.s.podPauseHolds(rig.ctx, podUpdateIssue, claimsOf(claims, podUpdateIssue), rig.clock.Now())
	if err != nil {
		t.Fatalf("read the pause's holds over the rig's issue's claims: %v", err)
	}
	wantOwnStops("the read over the rig's issue's claims", holds)
	if stops := holds[other].stops; len(stops.Pods) != 0 || stops.Unbound {
		t.Errorf("the read over the rig's issue's claims says %+v of %s's pods, want no stop: the read is not over that issue", stops, other)
	}

	holds, err = rig.s.podPauseHolds(rig.ctx, "", claims, rig.clock.Now())
	if err != nil {
		t.Fatalf("read the pause's holds over every issue's claims: %v", err)
	}
	wantOwnStops("the read over every issue's claims", holds)
	if stops := holds[other].stops; !slices.Equal(stops.Pods, []string{otherPod}) || stops.Unbound {
		t.Errorf("the read over every issue's claims says %+v of %s's pods, want its owed stop of Q (%s) alone", stops, other, otherPod)
	}

	holds, err = rig.s.podPauseHolds(rig.ctx, other, nil, rig.clock.Now())
	if err != nil {
		t.Fatalf("read the pause's holds for %s over none of its claims: %v", other, err)
	}
	if stops := holds[other].stops; !slices.Equal(stops.Pods, []string{otherPod}) || stops.Unbound {
		t.Errorf("the read for %s over none of its claims says %+v of its pods, want its owed stop of Q (%s): the read is for that issue", other, stops, otherPod)
	}
	if pods := rig.stopRowPods(); !slices.Equal(pods, []string{livePod}) {
		t.Errorf("the rig's issue's stop rows name %q, want the one row bound to R (%s)", pods, livePod)
	}
	if bound := loggedMessages(t, rig.logs.String(), pauseStopsBoundLine); len(bound) != 1 || bound[0]["issue"] != podUpdateIssue || bound[0]["pod"] != livePod {
		t.Errorf("the bind of the stop rows was logged %+v, want once, naming the rig's issue and R (%s)", bound, livePod)
	}
}
