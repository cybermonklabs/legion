package daemon

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/pods"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/sandbox"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

// The update rounds over the pods a project's pause holds (decision 12 of dispatch://INFRA-3759,
// dispatch://INFRA-4109 with the project pause carried): no round opens over a pod a hold keeps, a
// round over it waits and its bound moves by the held time, a round over a pod the pause's hold
// stands on while the pod is unused reads every head of its disk, the pause keeps the pod for each
// role it still owes a launch, and each last word on a replacement reads the holds again under the
// pod's launch turn.

// Decision 12 of dispatch://INFRA-3759: no update round opens over a pod a project's pause holds,
// however its configuration drifted; once the hold ends, the next sweep opens the round.
func TestPodUpdateOpensNoRoundOverAPodAPauseHolds(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.drifts(podUpdateDrift)
	pause := openLegionPause(t, rig.pool, podUpdateStart)
	holdLegionPod(t, rig.st, pause, podUpdateIssue, podUpdateStart)

	rig.tick()
	rig.tick()
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		if round := rig.claimOf(role).UpdateRound; round != "" {
			t.Fatalf("the %s records round %q over a pod the pause holds, want none", role, round)
		}
	}
	if lines := loggedLines(t, rig.logs.String(), "supervise: a project's pause holds this drifted issue's pod; no update round opens over it until the hold ends"); len(lines) == 0 {
		t.Fatal("the sweep did not say why it opened no round")
	}

	endLegionPause(t, rig.pool, pause, podUpdateStart.Add(time.Minute))
	if _, err := rig.st.EndPausePodHold(rig.ctx, "LEGION", podUpdateIssue, store.PausePodHoldReady, podUpdateStart.Add(time.Minute)); err != nil {
		t.Fatalf("end the pod's hold: %v", err)
	}
	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.awaitRound(claim.RoleTester, podUpdateRound)
}

// Decision 12 of dispatch://INFRA-3759: a round over a pod a project's pause holds waits as an
// operator's suspension does, past its bound and telling nobody, and its bound moves by the time
// the pod was held. A hold of ten minutes from five minutes into the round keeps the pod at the
// bound, a minute short of the moved bound the roles still have, and the moved bound replaces it.
func TestPodUpdateRoundWaitsOverAPodAPauseHoldsAndItsBoundMovesByTheHeldTime(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.awaitRound(claim.RoleTester, podUpdateRound)

	heldAt := podUpdateStart.Add(5 * time.Minute)
	pause := openLegionPause(t, rig.pool, heldAt)
	holdLegionPod(t, rig.st, pause, podUpdateIssue, heldAt)
	rig.clockAt(podUpdateBound)
	rig.tick()
	rig.tick()
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("at the bound the pod a pause holds was replaced %d times, want none", len(calls))
	}
	if lines := loggedLines(t, rig.logs.String(), "supervise: a project's pause holds the pod of this update round; the replacement waits for the hold to end"); len(lines) == 0 {
		t.Fatal("the sweep did not say the round waits for the pause's hold")
	}
	if notices := rig.notices(); len(notices) != 0 {
		t.Fatalf("the controller was told %+v of a round a pause holds", notices)
	}

	endedAt := heldAt.Add(10 * time.Minute)
	endLegionPause(t, rig.pool, pause, endedAt)
	if _, err := rig.st.EndPausePodHold(rig.ctx, "LEGION", podUpdateIssue, store.PausePodHoldReady, endedAt); err != nil {
		t.Fatalf("end the pod's hold: %v", err)
	}
	rig.clockAt(podUpdateBound.Add(9 * time.Minute))
	rig.tick()
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("a minute before the bound the held ten minutes moved, the pod was replaced %d times, want none", len(calls))
	}

	rig.clockAt(podUpdateBound.Add(10 * time.Minute))
	rig.awaitReplacement(1, "at the bound the held ten minutes moved")
	if notices := rig.notices(); len(notices) != 0 {
		t.Fatalf("the controller was told %+v of a round the moved bound ended", notices)
	}
}

// An update round already open over a pod whose one role, the architect, a project's pause
// stopped reads nothing while the pause stands. Once the pause has ended, the store reads the pod
// its hold still stands on as unused, so the hold keeps nothing from the round (podHolds.held), and
// the sweep drives the round on: it reads every head of the disk through the pod's launcher, a
// clean read replaces the pod by issue, and a read that finds work or fails keeps the pod and ends
// the round. No role is started, and no notice wakes the stopped architect.
func TestAPostPauseUpdateRoundReadsAnArchitectOnlyPodBeforeItReplacesIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		dirty  bool
		unread bool
	}{
		{name: "the disk is clean"},
		{name: "an unpushed head keeps the disk", dirty: true},
		{name: "the complete read failed", unread: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, readyWorker(claim.RoleArchitect))
			rig.drifts(podUpdateDrift)
			rig.tick()
			rig.awaitRound(claim.RoleArchitect, podUpdateRound)
			pause := openLegionPause(t, rig.pool, rig.clock.Now())
			holdLegionPod(t, rig.st, pause, podUpdateIssue, rig.clock.Now())
			rig.suspendBy(claim.RoleArchitect, supervise.SuspendedByReleased)
			rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
			rig.clock.advance(2 * podUpdateGrace)
			rig.tick()
			if got := len(rig.rt.CallsOf("PodWorkspaceWork")); got != 0 {
				t.Fatalf("made %d disk reads while the project was paused, want none", got)
			}
			endLegionPause(t, rig.pool, pause, rig.clock.Now())
			if tc.dirty {
				rig.rt.ScriptWorkspaceWork(podUpdateIssue, runtime.WorkspaceWork{Head: passedOverHead, Commits: []string{passedOverHead}, Count: 1})
			}
			if tc.unread {
				rig.rt.FailWorkspaceWork(podUpdateIssue, errors.New("the old launcher cannot prove every head on the disk"))
			}
			rig.awaitSwept(claim.RoleArchitect, "the post-pause round to read its disk and end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
			if got := len(rig.rt.CallsOf("PodWorkspaceWork")); got == 0 {
				t.Fatal("the round ended without a workspace read")
			}
			for _, call := range rig.rt.CallsOf("PodWorkspaceWork") {
				if !call.AllHeads {
					t.Fatal("the post-pause round requested only the ordinary workspace read")
				}
			}
			want := 1
			if tc.dirty || tc.unread {
				want = 0
			}
			if got := len(rig.rt.CallsOf("ReplaceIssuePod")); got != want {
				t.Fatalf("replaced the issue pod %d times, want %d", got, want)
			}
			if got := len(rig.rt.CallsOf("Resume")) + len(rig.rt.CallsOf("Spawn")); got != 0 {
				t.Fatalf("the round started %d role processes, want none", got)
			}
			if got := len(rig.rows(record.OutboxKindNotice)); got != 0 {
				t.Fatalf("queued %d notices, want none to wake the stopped architect", got)
			}
			if (tc.dirty || tc.unread) && !strings.Contains(rig.logs.String(), "post_pause_round_keep") {
				t.Fatalf("no post-pause disk-retention reason in the log: %s", rig.logs.String())
			}
		})
	}
}

// dispatch://INFRA-4109 R1 and R2 with the project pause carried (task t11 of its plan): a role a
// project's pause stopped is the pause's, not R1's, while the pause still owes that role a launch
// (podHolds.owes). The pause stopped the tester, suspended released, held the pod, and held the
// tester's launch. Its resume ended the hold a minute before the round opened, because the
// implementer was live (recordPause). The tester's held start then ran, and the wake pacing parked
// its launch until ten minutes past the round's own bound (parkPauseHeldLaunch): the tester is
// launching, and it records no process. The daemon writes that let-out (writeLetOut).
//
// The round asks the implementer, which answers, and the round waits for the tester while its
// launch is parked. The pod is not replaced at the opening, or a minute past the bound the grace
// alone sets: the hold moved that bound on to the let-out (heldUntil, roundClock.roundBound).
// Nothing asks the tester while its launch is parked, so the round writes no update-ask row for
// it: a publish to a role with no holder wakes it. At the let-out the wake pacing runs the launch.
// The tester comes up in the round's pod, which the implementer's process keeps live
// (roundPodEndsAtLaunch). The round asks the tester once it is ready, and the tester answers. The
// pod is then replaced once, before the moved bound, and the replacement's line names no claim
// the round did not wait for.
//
// A bound that the hold does not move replaces the pod a minute past the bound the grace alone
// sets, while the tester's launch is still parked, and the test fails there.
func TestPodUpdateRoundWaitsForARoleThePauseStoppedUntilTheLetOutOfItsHeldLaunch(t *testing.T) {
	t.Parallel()
	const stopped = claim.RoleTester
	letOut := podUpdateBound.Add(10 * time.Minute)
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{wakePace: pacedUntil(letOut)},
		readyWorker(claim.RoleImplementer), suspendedRole(stopped, supervise.SuspendedByReleased))
	rig.drifts(podUpdateDrift)
	rig.recordPause(store.PausePodHoldResumed, stopped)
	rig.parkPauseHeldLaunch(stopped, letOut)
	rig.writeLetOut(stopped, letOut)

	rig.tick()
	rig.awaitAsked(claim.RoleImplementer, podUpdateRound)
	rig.awaitRound(stopped, podUpdateRound)
	rig.signal(claim.RoleImplementer, "a1b2c3d")
	rig.settleAll()
	for _, at := range []time.Time{podUpdateStart, podUpdateBound.Add(time.Minute)} {
		rig.clockAt(at)
		rig.tick()
		rig.tick()
		if calls := rig.replacements(); len(calls) != 0 {
			t.Fatalf("at %s, before the let-out %s, the pod was replaced %d times while the %s the pause stopped had not answered",
				at, letOut, len(calls), stopped)
		}
		if notices := rig.notices(); len(notices) != 0 {
			t.Fatalf("at %s, before the moved bound, the controller was told %+v", at, notices)
		}
		if c := rig.claimOf(stopped); c.State != supervise.StateLaunching || c.Locator != nil {
			t.Fatalf("at %s the %s is %s recording %+v, want its launch still parked with no process", at, stopped, c.State, c.Locator)
		}
	}
	if n := rig.askedOf(stopped); n != 0 {
		t.Fatalf("the round wrote %d update-ask rows for the %s while its launch was parked, want none: a publish to a role with no holder wakes it", n, stopped)
	}

	rig.intoRoundPod(stopped)
	rig.runParkedLaunch(stopped, podUpdateStart, letOut)
	rig.launchedIntoRoundPod(stopped)
	rig.registerInto(stopped, podUpdatePod)
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("the pod was replaced %d times before the %s answered", len(calls), stopped)
	}
	rig.awaitAsked(stopped, podUpdateRound)
	rig.signal(stopped, "e4f5a6b")
	rig.awaitReplacement(1, fmt.Sprintf("once the %s answered", stopped))
	lines := loggedLines(t, rig.logs.String(), podUpdateReplacedLine)
	if len(lines) != 1 {
		t.Fatalf("the replacement was logged %d times, want once: %+v", len(lines), lines)
	}
	if lines[0]["atTheBound"] != false {
		t.Errorf("the replacement's line says atTheBound=%v, want false: the %s answered before the moved bound", lines[0]["atTheBound"], stopped)
	}
	wantField(t, lines[0], "notWaitedFor")
	if n := rig.askedOf(stopped); n != 1 {
		t.Fatalf("the round wrote %d update-ask rows for the %s, want the one once it was ready", n, stopped)
	}
}

// launchKeptLine is what the launch hook logs where it keeps the pod of a round for a launch
// (keepAtLaunch), with the reason it keeps it.
const launchKeptLine = "supervise: a launch goes into the pod of an update round that keeps its pod"

// launchKeptBecause is each reason the launch hook logged for keeping the round's pod for role's
// launch (launchKeptLine), oldest first.
func (r *podUpdateRig) launchKeptBecause(role claim.Role) []string {
	r.t.Helper()
	var reasons []string
	for _, line := range loggedLines(r.t, r.logs.String(), launchKeptLine) {
		if line["claim"] == string(r.tokens[role]) {
			reasons = append(reasons, fmt.Sprint(line["reason"]))
		}
	}
	return reasons
}

// wantLaunchKeptForOwed holds the launch hook to one reason for keeping the round's pod for role's
// launch (launchKeptBecause): a project's pause owes the owed role a launch (roundPodEnds).
func (r *podUpdateRig) wantLaunchKeptForOwed(role, owed claim.Role) {
	r.t.Helper()
	if reasons := r.launchKeptBecause(role); len(reasons) != 1 || !strings.Contains(reasons[0], fmt.Sprintf("owes the %s a launch", owed)) {
		r.t.Fatalf("the launch of the %s kept the pod because %q, want once because the pause owes the %s a launch", role, reasons, owed)
	}
}

// dispatch://INFRA-4109 R1 with the project pause carried, as its architect set the rule in
// review round 3: the round keeps the pod while the pause still owes a launch to any role it
// stopped on the pod, read for each role from the store (store.PausePodHold.Owed, podHolds.owes),
// never from the latest let-out of all the roles. The pause stopped the reviewer and the
// implementer, suspended released, and held the launch of each. Its resume ended the hold a minute
// before the round opened (recordPause). The tester answered the round, and the daemon then
// suspended it. The wake pacing lets each launch out at the moment it reserves it.
//
// The reviewer's held start runs first, and the pacing lets its launch out at once, after the
// hold's end. The reviewer comes up in the round's pod, the round asks it, and it answers. The
// daemon then suspends it, so no process runs in the pod. The implementer's held start has not run
// yet: it is still suspended released, and the pause still owes it a launch. So the round does not
// pass over the implementer, and it waits for it. The pod is not replaced through the reviewer's
// process once the reviewer has answered, and it is not replaced by issue once no process runs in
// it. Then, in the first case, the tester's launch keeps the pod for the implementer's work, and
// the hook's reason names the implementer. In the second case, the implementer's held launch runs
// five minutes into the round, as a start row that failed and backed off runs. It comes up in the
// round's pod with one launch, and the round replaces the pod once the implementer has answered.
//
// Where the keep is read from the latest let-out of the pause, the reviewer's let-out ends the
// keep of both roles. The round then passes over the implementer, and it replaces the pod through
// the reviewer's process once the reviewer has answered, before the implementer's launch.
func TestPodUpdateRoundKeepsThePodForEachRoleThePauseStillOwesALaunch(t *testing.T) {
	t.Parallel()
	const first, second = claim.RoleReviewer, pauseStoppedRole
	waitsFor := fmt.Sprintf("the held launch of the %s", second)
	// firstRanSecondWaits is a rig of its own, taken to the moment where first's held launch has
	// run and first has answered and has been suspended, and second's held start has not run.
	firstRanSecondWaits := func(t *testing.T) *podUpdateRig {
		t.Helper()
		rig := newPodUpdateRigWith(t, podUpdateRigOptions{wakePace: lettingOutAtOnce},
			releasedUnasked(first), releasedUnasked(second), answeredThenSuspended(claim.RoleTester))
		rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
		rig.stampsResumes()
		rig.recordPause(store.PausePodHoldResumed, first, second)

		// The daemon writes the let-out on a goroutine of its own when the pacer lets the launch
		// out (projectPause.wakeLetOut), so the write can land on either side of the launch.
		rig.intoRoundPod(first)
		rig.heldStart(first)
		rig.writeLetOut(first, podUpdateStart)
		rig.launchedIntoRoundPod(first)
		rig.registerInto(first, podUpdatePod)
		rig.awaitResumeReady(first)
		rig.awaitAsked(first, podUpdateRound)
		rig.signal(first, "a1b2c3d")
		rig.wantPodKept(waitsFor)

		rig.handle(first, supervise.RequestSuspend{Claim: rig.tokens[first], Reason: "its phase ended", By: supervise.SuspendedByDaemon})
		rig.awaitClaim(first, "the daemon's suspension to let its process go", func(c supervise.Claim) bool {
			return c.State == supervise.StateSuspended && c.Locator == nil
		})
		rig.wantPodKept(waitsFor)
		if c := rig.claimOf(second); c.State != supervise.StateSuspended || c.SuspendedBy != supervise.SuspendedByReleased ||
			c.UpdateRound != podUpdateRound {
			t.Fatalf("the %s is %s by %q in round %q, want it suspended released in the open round", second, c.State, c.SuspendedBy, c.UpdateRound)
		}
		return rig
	}

	t.Run("a sibling's launch keeps the pod", func(t *testing.T) {
		const sibling = claim.RoleTester
		rig := firstRanSecondWaits(t)
		rig.intoRoundPod(sibling)
		rig.handle(sibling, supervise.RequestResume{Claim: rig.tokens[sibling], By: supervise.SuspendedByOperator})
		rig.launchedIntoRoundPod(sibling)
		rig.wantLaunchKeptForOwed(sibling, second)
		rig.registerInto(sibling, podUpdatePod)
		rig.wantPodKept(waitsFor)
	})

	t.Run("the held launch comes up in the round's pod", func(t *testing.T) {
		rig := firstRanSecondWaits(t)
		rig.clockAt(podUpdateStart.Add(5 * time.Minute))
		rig.intoRoundPod(second)
		rig.heldStart(second)
		rig.writeLetOut(second, rig.clock.Now())
		rig.launchedIntoRoundPod(second)
		rig.registerInto(second, podUpdatePod)
		rig.awaitAsked(second, podUpdateRound)
		rig.signal(second, "e4f5a6b")
		rig.awaitReplacement(1, fmt.Sprintf("once the %s answered", second))
		lines := loggedLines(t, rig.logs.String(), podUpdateReplacedLine)
		if len(lines) != 1 {
			t.Fatalf("the replacement was logged %d times, want once: %+v", len(lines), lines)
		}
		if lines[0]["atTheBound"] != false {
			t.Errorf("the replacement's line says atTheBound=%v, want false: the %s answered before the bound", lines[0]["atTheBound"], second)
		}
		wantField(t, lines[0], "notWaitedFor")
		if asked := rig.byIssueAsks(); len(asked) != 0 {
			t.Errorf("the runtime was asked to replace the pod by issue %+v, want the replacement through the %s's process", asked, second)
		}
	})
}

// dispatch://INFRA-4109 review round 5: a daemon restart while the wake pacing parks the launch
// that a project's pause held does not let the sweep replace the pod that the pause kept. The
// members are those of pauseKeepsThePod: the implementer, which the pause stopped and the round
// never asked, and the tester, which answered and which the daemon then suspended. The
// implementer's held start runs, and the pacing parks its launch (parkPauseHeldLaunch), so the
// store holds the claim launching with no process. The daemon stops, and the next daemon boots
// over the same store. Its restore puts the claim back to launch_uncertain, as it does every
// launch with no process recorded (supervisor.restore). Its orphan reconciliation fails, so it does
// not launch the claim again (reconcileBootOrphans). The sweeps before the bound keep the pod. The
// next reconciliation succeeds, and the daemon releases the launch to queued, the first of the two
// steps of its relaunch (releaseUnfinishedClaim, launchUnfinished). The sweeps still keep the pod.
// The second step, the spawn, waits in the wake pacing until the let-out. At the let-out the launch
// comes up in the round's pod with one launch, and the hook's reason names the launch that the
// pause owes.
//
// Where the keep is read of a launching claim alone (review round 4), the claim restored
// launch_uncertain is no launch the pause owes, and the first sweep after the restart replaces the
// pod by issue.
func TestAPodlessRoundKeepsThePodForAHeldLaunchThatARestartLeftUncertain(t *testing.T) {
	t.Parallel()
	const stopped = pauseStoppedRole
	pauseKeepsThePod(t, func(t *testing.T, rig *podUpdateRig) {
		rig.parkPauseHeldLaunch(stopped, pauseLetOut)
		restartedAt := podUpdateStart.Add(time.Minute)
		rig.clockAt(restartedAt)
		next := rig.restart()
		next.s.log = rig.log
		next.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
		next.rt.FailReconcileOrphans(errors.New("the Sandbox list timed out"))
		if next.s.reconcileBootOrphans(next.ctx) {
			t.Fatal("the boot's orphan reconciliation passed, want it failed as the runtime failed it")
		}
		if c := next.claimOf(stopped); c.State != supervise.StateLaunchUncertain || c.Locator != nil {
			t.Fatalf("the %s after the restart is %s recording %+v, want launch_uncertain with no process", stopped, c.State, c.Locator)
		}
		next.wantPodKept(fmt.Sprintf("the launch of the %s that the restart left uncertain", stopped))

		next.rt.FailReconcileOrphans(nil)
		if !next.s.reconcileBootOrphans(next.ctx) {
			t.Fatal("the next orphan reconciliation failed, want it passed")
		}
		m, _ := next.sup.Machine(next.tokens[stopped])
		if released, err := m.ReleaseUncertainLaunch(next.ctx); err != nil || !released {
			t.Fatalf("release the %s's uncertain launch = %t, %v; want it released to queued", stopped, released, err)
		}
		if c := next.claimOf(stopped); c.State != supervise.StateQueued || c.Locator != nil {
			t.Fatalf("the %s after its release is %s recording %+v, want queued with no process", stopped, c.State, c.Locator)
		}
		next.wantPodKept(fmt.Sprintf("the launch of the %s that the restart released", stopped))

		next.intoRoundPod(stopped)
		next.handle(stopped, supervise.RequestSpawn{Claim: next.tokens[stopped]})
		next.wantLaunchParked(stopped, pauseLetOut)
		next.runParkedLaunch(stopped, restartedAt, pauseLetOut)
		next.launchedIntoRoundPod(stopped)
		next.wantLaunchKeptForOwed(stopped, stopped)
	})
}

// dispatch://INFRA-4109 review round 5: the launch that a project's pause still owes keeps the pod
// that the pause kept where the launch forgets the role's session. The members are those of
// pauseKeepsThePod, with the wake pacing off: the implementer, which the pause stopped and the
// round never asked, and the tester, which answered and which the daemon then suspended. The
// implementer's held start runs. No session store holds its recorded session any more, so the
// launch forgets the session and spawns a fresh agent in the same try, charged nothing
// (supervise's startFresh). The runtime refuses that spawn, which is a charged launch failure,
// and the next try of the same launch spawns again into the round's pod. That try writes the
// claim with no session, so the round's sets do not read it (roundAsks). The launch hook reads it
// as the launch that the pause owes all the same (roundPodEnds over the whole group,
// podHolds.owes): the launch keeps the pod and comes up in it, and the hook's reason names the
// implementer.
//
// Where the keep is read only of the claims the round waits for (review round 4), the hook reads
// no launch of the pause, and the launch replaces the pod that the pause kept as the round's own
// replacement.
func TestALaunchUnderARoundKeepsThePodWhereTheLaunchAPauseOwesForgetsItsSession(t *testing.T) {
	t.Parallel()
	const stopped = pauseStoppedRole
	rig := newPodUpdateRig(t, releasedUnasked(stopped), answeredThenSuspended(claim.RoleTester))
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rig.recordPause(store.PausePodHoldResumed, stopped)
	token := rig.tokens[stopped]
	rig.scriptForgottenSession(stopped, nil)
	rig.rt.ScriptSpawn(fake.SpawnResult{Locator: *podUpdateLocator(token, podUpdateIssue, podUpdatePod)})
	conn := fake.NewConn()
	rig.conns.Register(token, conn)
	rig.workers[stopped] = conn

	rig.heldStart(stopped)
	c := rig.awaitClaim(stopped, "its launch to record its process", func(c supervise.Claim) bool { return c.Locator != nil })
	if pod := podOf(c.Locator); pod != podUpdatePod {
		t.Fatalf("the %s was launched into pod %q, want the round's own pod %s, which the pause kept; the hook kept the pod because %q",
			stopped, pod, podUpdatePod, rig.launchKeptBecause(stopped))
	}
	if replaced := rig.rt.CallsOf("ReplaceRoundPodAtLaunch"); len(replaced) != 0 {
		t.Fatalf("a launch replaced the round's pod %+v, which the pause kept", replaced)
	}
	if c.Session != "" || c.Budgets.LaunchFailures != 1 {
		t.Fatalf("the %s records session %q after %d launch failures, want its session forgotten and the one refused spawn charged",
			stopped, c.Session, c.Budgets.LaunchFailures)
	}
	var methods []string
	for _, launch := range rig.launchesOf(stopped) {
		methods = append(methods, launch.Method)
	}
	if strings.Join(methods, " ") != "Resume Spawn Spawn" {
		t.Fatalf("the %s was launched by %v, want the resume of its lost session, the refused fresh spawn and the spawn that came up", stopped, methods)
	}
	rig.wantLaunchKeptForOwed(stopped, stopped)
}

// byIssueNotDueLine is the line of a replacement by issue that the daemon's last word refused
// under the pod's launch turn (issueReplacementDue). Its reason field is that refusal, which names
// what keeps the pod.
const byIssueNotDueLine = "supervise: this update round's replacement by issue was no longer due when its pod's launch turn came; nothing was replaced and the round stays open"

// underLaunchTurn has the next replacement that hold stops under the pod's launch turn (fake's
// HoldReplacePod or HoldReplaceIssuePod) run act there. The hook clears itself before act runs,
// so the sweeps after that replacement find the runtime as it left it. It sweeps until that
// replacement has run act, and so has asked its last word. what names that event in the wait's
// failure.
//
// The sweep posts to the members before checking whether it can replace the
// pod. Wait for those decisions before checking the reason that keeps the pod:
// a pending decision is itself a reason to refuse replacement. These decisions
// do not need the launch turn that the hook holds.
func (r *podUpdateRig) underLaunchTurn(hold func(func()), what string, act func()) {
	r.t.Helper()
	ran := false
	hold(func() {
		hold(nil)
		act()
		for role := range r.tokens {
			r.awaitPosted(role)
		}
		ran = true
	})
	testwait.Eventually(r.t, what, func() bool {
		r.tick()
		return ran
	})
}

// takeHeldWakeUnderLaunchTurn has the next replacement that hold stops under the pod's launch turn
// take a wake of role there, held by pause (underLaunchTurn), as the outbox takes the delivery of
// a row that pause held (store.Store.TakePodWake, outbox's wakeForDelivery). The wake opens a
// resume of pause for role (store.PodRecords.PauseOfWake).
func (r *podUpdateRig) takeHeldWakeUnderLaunchTurn(hold func(func()), role claim.Role, pause int64) {
	r.t.Helper()
	r.underLaunchTurn(hold, fmt.Sprintf("a replacement to take the wake of the %s under the pod's launch turn", role), func() {
		taken, err := r.st.TakePodWake(r.ctx, podUpdateProject, podUpdateIssue, r.tokens[role], role, pods.WakeDelivery, r.clock.Now(), pause)
		if err != nil || !taken {
			r.t.Fatalf("take the wake of the %s that the pause held = %t, %v; want it taken", role, taken, err)
		}
	})
}

// holdPodUnderLaunchTurn has the next replacement that hold stops under the pod's launch turn
// find a project's pause that holds the issue's pod (underLaunchTurn): a pause of LEGION opens
// there, and it holds the pod at the rig's clock, as recordPause records a pause and its hold
// (openLegionPause, holdLegionPod). The pause's hold of the pod stays after that replacement.
func (r *podUpdateRig) holdPodUnderLaunchTurn(hold func(func())) {
	r.t.Helper()
	r.underLaunchTurn(hold, "a replacement to find the pod held by a pause under the pod's launch turn", func() {
		pause := openLegionPause(r.t, r.pool, r.clock.Now())
		holdLegionPod(r.t, r.st, pause, podUpdateIssue, r.clock.Now())
	})
}

// wantRefusedUnderTurn holds the daemon's log to one refusal of a replacement under the pod's
// launch turn: line is logged once, and the reason field of that line holds reason.
func (r *podUpdateRig) wantRefusedUnderTurn(line, reason string) {
	r.t.Helper()
	refusals := loggedMessages(r.t, r.logs.String(), line)
	if len(refusals) != 1 {
		r.t.Fatalf("the refusal under the pod's launch turn was logged %d times, want once: %+v", len(refusals), refusals)
	}
	if got := fmt.Sprint(refusals[0]["reason"]); !strings.Contains(got, reason) {
		r.t.Errorf("the refusal's reason is %q, want it to hold %q", got, reason)
	}
}

// dispatch://INFRA-4109 review round 5: the last word on a replacement through a process reads
// the project pause's holds again under the pod's launch turn (replacementDue). A project's pause
// held the pod and stopped no role. Its resume ended the hold a minute before the round opened
// (recordPause). So when the sweep reads the holds, the pause owes no role a launch. An idle
// release suspended the reviewer, so the round passes over it (R1). The implementer answers, the
// read of the workspace finds no work, and the sweep goes to the replacement. While the runtime
// waits for the pod's launch turn, the outbox takes the delivery of a row that the pause held for
// the reviewer. That wake opens a resume of the pause for the reviewer
// (store.PodRecords.PauseOfWake). The pause now owes the reviewer a launch, so the round no
// longer passes over the reviewer (podHolds.owes). The last word refuses the replacement because
// the reviewer has not answered, and the next sweeps keep the pod.
//
// Where the last word reads the holds read before the pod's launch turn, the round still passes
// over the reviewer, and the replacement deletes the pod that the pause keeps for the reviewer's
// work.
func TestPodUpdateReplacementReadsThePauseHoldsAgainUnderTheLaunchTurn(t *testing.T) {
	t.Parallel()
	const woken = claim.RoleReviewer
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), suspendedRole(woken, supervise.SuspendedByReleased))
	rig.rt.ScriptWorkspaceWork(podUpdateIssue, runtime.WorkspaceWork{Head: passedOverHead})
	rig.drifts(podUpdateDrift)
	pause := rig.recordPause(store.PausePodHoldResumed)

	rig.tick()
	rig.awaitAsked(claim.RoleImplementer, podUpdateRound)
	rig.awaitRound(woken, podUpdateRound)
	rig.signal(claim.RoleImplementer, "a1b2c3d")
	rig.settleAll()
	rig.takeHeldWakeUnderLaunchTurn(rig.rt.HoldReplacePod, woken, pause)

	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("the pod was replaced %d times, want none: the pause owes the %s a launch", len(calls), woken)
	}
	rig.wantRefusedUnderTurn(backgroundNotDueLine, fmt.Sprintf("%s has not answered it, or its machine was deciding something", woken))
	rig.wantPodKept(fmt.Sprintf("the answer of the %s", woken))
}

// dispatch://INFRA-4109 review round 5: the last word on a replacement by issue reads the project
// pause's holds again under the pod's launch turn (issueReplacementDue). The members are those of
// pauseKeepsThePod, with the wake pacing off: the implementer, which an idle release suspended
// before the round's ask reached it, and the tester, which answered and which the daemon then
// suspended. No process runs in the pod. A project's pause held the pod and stopped no role. Its
// resume ended the hold a minute before the round opened (recordPause). So when the sweep reads
// the holds, the pause owes no role a launch, nothing holds the pod, and the sweep goes to the
// replacement by issue. While the runtime waits for the pod's launch turn, the outbox takes the
// delivery of a row that the pause held for the implementer. That wake opens a resume of the pause
// for the implementer (store.PodRecords.PauseOfWake). The pause now owes the implementer a launch,
// so it keeps the pod for the implementer's work (roundPodEnds, podHolds.owes). The last word
// refuses the replacement and names that launch, and the next sweeps ask for no replacement by
// issue.
//
// Where the last word reads the holds read before the pod's launch turn, nothing holds the pod, and
// the replacement by issue deletes the pod that the pause keeps for the implementer's work.
func TestTheByIssueReplacementReadsThePauseHoldsAgainUnderTheLaunchTurn(t *testing.T) {
	t.Parallel()
	const woken = pauseStoppedRole
	rig := newPodUpdateRig(t, releasedUnasked(woken), answeredThenSuspended(claim.RoleTester))
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	pause := rig.recordPause(store.PausePodHoldResumed)

	rig.takeHeldWakeUnderLaunchTurn(rig.rt.HoldReplaceIssuePod, woken, pause)

	if calls := rig.issueReplacements(); len(calls) != 0 {
		t.Fatalf("the pod was replaced by issue %d times, want none: the pause owes the %s a launch", len(calls), woken)
	}
	rig.wantRefusedUnderTurn(byIssueNotDueLine, fmt.Sprintf("owes the %s a launch", woken))
	rig.tick()
	rig.tick()
	rig.settleAll()
	if asked := rig.byIssueAsks(); len(asked) != 1 || asked[0].Method != "ReplaceIssuePodNotDue" {
		t.Fatalf("the runtime was asked to replace the pod by issue %+v, want only the call the last word refused", asked)
	}
	if replaced := rig.rt.CallsOf("ReplaceRoundPodAtLaunch"); len(replaced) != 0 {
		t.Fatalf("a launch replaced the round's pod %+v, which the pause keeps", replaced)
	}
}

// dispatch://INFRA-4109 review round 6: each last word on a replacement reads whether a project's
// pause holds the pod from the holds it reads again under the pod's launch turn
// (clockWithHoldsNow, roundClock.held). It makes no other read of the hold. A hold that stands on
// the pod refuses the replacement whatever the clock says (decision 12 of dispatch://INFRA-3759).
// In each case no pause holds the pod when the sweep reads the holds, nor when the replacement
// reads them again after the claims (replacePodForRound, replaceIssuePodForRound), so the sweep
// goes to the replacement and the replacement to the runtime. While the runtime waits for the
// pod's launch turn, a project's pause opens and holds the pod (holdPodUnderLaunchTurn). Only the
// last word can see that hold.
func TestTheLastWordRefusesAReplacementWhileAPauseHoldsThePod(t *testing.T) {
	t.Parallel()
	// The last word on a replacement through a process (replacementDue). The implementer is the
	// round's one member. It answers, and the round is complete. The last word refuses the
	// replacement and names the pause's hold. The next sweeps read the hold too, and they keep the
	// pod.
	//
	// Where the last word does not read the hold, the replacement deletes the pod that the pause
	// holds.
	t.Run("through a process", func(t *testing.T) {
		rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
		rig.drifts(podUpdateDrift)

		rig.tick()
		rig.awaitAsked(claim.RoleImplementer, podUpdateRound)
		rig.signal(claim.RoleImplementer, "a1b2c3d")
		rig.settleAll()
		rig.holdPodUnderLaunchTurn(rig.rt.HoldReplacePod)

		if calls := rig.replacements(); len(calls) != 0 {
			t.Fatalf("the pod was replaced %d times, want none: a project's pause holds it", len(calls))
		}
		rig.wantRefusedUnderTurn(backgroundNotDueLine, "a project's pause holds the pod")
		rig.wantPodKept("the end of the pause's hold")
	})

	// The last word on a replacement by issue (issueReplacementDue), which reads the hold among
	// what keeps the pod (issuePodKept, roundPodEnds). The members are those of pauseKeepsThePod,
	// and the pause stopped neither of them: the implementer, which an idle release suspended
	// before the round's ask reached it, and the tester, which answered and which the daemon then
	// suspended. No process runs in the pod and nothing holds it, so the sweep goes to the
	// replacement by issue. The last word refuses the replacement and names the pause's hold, and
	// the next sweeps ask for no replacement by issue.
	//
	// Where the last word does not read the hold, the replacement by issue deletes the pod that the
	// pause holds.
	t.Run("by issue", func(t *testing.T) {
		rig := newPodUpdateRig(t, releasedUnasked(claim.RoleImplementer), answeredThenSuspended(claim.RoleTester))
		rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)

		rig.holdPodUnderLaunchTurn(rig.rt.HoldReplaceIssuePod)

		if calls := rig.issueReplacements(); len(calls) != 0 {
			t.Fatalf("the pod was replaced by issue %d times, want none: a project's pause holds it", len(calls))
		}
		rig.wantRefusedUnderTurn(byIssueNotDueLine, "a project's pause holds the pod")
		rig.tick()
		rig.tick()
		rig.settleAll()
		if asked := rig.byIssueAsks(); len(asked) != 1 || asked[0].Method != "ReplaceIssuePodNotDue" {
			t.Fatalf("the runtime was asked to replace the pod by issue %+v, want only the call the last word refused", asked)
		}
		if replaced := rig.rt.CallsOf("ReplaceRoundPodAtLaunch"); len(replaced) != 0 {
			t.Fatalf("a launch replaced the round's pod %+v, which the pause holds", replaced)
		}
	})
}

// holdPodAfterTheSweepsRead has a project's pause hold the issue's pod right after the next read of
// the pause's holds returns from the store (supervision.afterPauseHoldsRead): the read the next
// sweep's walk makes before it reads the claims (walkPodUpdates). A pause of LEGION opens there,
// and it holds the pod at the rig's clock, as holdPodUnderLaunchTurn lands one under the launch
// turn. The seam clears itself before the hold is written, so every later read of the holds, the
// replacement's own among them, finds the hold standing. The sweep runs on the test's goroutine,
// and no launch reads the holds in the cases that set it, so the walk's read is the one it follows.
func (r *podUpdateRig) holdPodAfterTheSweepsRead() {
	r.t.Helper()
	r.s.afterPauseHoldsRead = func() {
		r.s.afterPauseHoldsRead = nil
		pause := openLegionPause(r.t, r.pool, r.clock.Now())
		holdLegionPod(r.t, r.st, pause, podUpdateIssue, r.clock.Now())
	}
}

// In each case the walk goes to the replacement, and a project's pause opens and holds the pod
// right after the walk's read of the holds (holdPodAfterTheSweepsRead). The replacement's own read
// of the holds finds that hold, and the replacement gives itself up before it reads anything of
// the pod: it says the pause holds the pod, no read of the workspace is made, the runtime is asked
// for no replacement, and the next sweeps keep the pod.
//
// Where the replacement reads the holds the walk read, it reads the workspace of the pod the pause
// holds, and asks the runtime for the replacement, which only the last word refuses.
func TestAReplacementReadsThePauseHoldsAgainAfterItsReadOfTheClaims(t *testing.T) {
	t.Parallel()
	// The replacement by issue (replaceIssuePodForRound), which reads the hold among what keeps the
	// pod (issuePodKept, roundPodEnds). The members are those of the by-issue case above: the
	// implementer, which an idle release suspended before the round's ask reached it, and the
	// tester, which answered and which the daemon then suspended, so no process runs in the pod.
	// The round records its reasons as this daemon records a drift that breaks the pod
	// (recordedReasons), so the walk's first reading of the round writes nothing again
	// (podlessBootReading) and posts nothing to the members: no machine is in a decision when the
	// replacement reads the claims (sweepSettled), and only the pause's hold can keep the pod there.
	t.Run("by issue", func(t *testing.T) {
		members := []podUpdateRole{releasedUnasked(claim.RoleImplementer), answeredThenSuspended(claim.RoleTester)}
		for i := range members {
			members[i].reasons = recordedReasons(podUpdateDrift)
		}
		rig := newPodUpdateRig(t, members...)
		rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)

		rig.holdPodAfterTheSweepsRead()
		rig.sweepSettled()

		if reads := rig.workspaceReads(); reads != 0 {
			t.Errorf("the pod's workspace was read %d times, want none: a project's pause holds the pod", reads)
		}
		if asked := rig.byIssueAsks(); len(asked) != 0 {
			t.Errorf("the runtime was asked to replace the pod by issue %+v, want no ask: a project's pause holds the pod", asked)
		}
		if kept := loggedMessages(t, rig.logs.String(), podlessKeptLine); len(kept) != 1 ||
			!strings.Contains(fmt.Sprint(kept[0]["reason"]), "a project's pause holds the pod") {
			t.Errorf("the replacement by issue logged %+v, want one line that a project's pause holds the pod", kept)
		}
		rig.wantPodKept("the end of the pause's hold")
		if reads := rig.workspaceReads(); reads != 0 {
			t.Fatalf("the pod's workspace was read %d times by the next sweeps, want none: a project's pause holds the pod", reads)
		}
	})

	// The replacement through a process (replacePodForRound), which reads the hold among the
	// readings that hold a replacement back (readReplacement's waitsForPause). The implementer is
	// the round's one member. It answers, and the round is complete when the walk reads it.
	t.Run("through a process", func(t *testing.T) {
		rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
		rig.drifts(podUpdateDrift)
		rig.tick()
		rig.awaitAsked(claim.RoleImplementer, podUpdateRound)
		rig.signal(claim.RoleImplementer, "a1b2c3d")

		rig.holdPodAfterTheSweepsRead()
		rig.sweepSettled()

		if reads := rig.workspaceReads(); reads != 0 {
			t.Errorf("the pod's workspace was read %d times, want none: a project's pause holds the pod", reads)
		}
		if asked := append(rig.replacements(), rig.notDue()...); len(asked) != 0 {
			t.Errorf("the runtime was asked to replace the pod %+v, want no ask: a project's pause holds the pod", asked)
		}
		const heldLine = "supervise: a project's pause holds this update round's pod now the sweep has reached its replacement; nothing was replaced and the round stays open"
		if kept := loggedMessages(t, rig.logs.String(), heldLine); len(kept) != 1 {
			t.Errorf("the replacement through a process logged %+v, want one line that a project's pause holds the pod", kept)
		}
		rig.wantPodKept("the end of the pause's hold")
		if reads := rig.workspaceReads(); reads != 0 {
			t.Fatalf("the pod's workspace was read %d times by the next sweeps, want none: a project's pause holds the pod", reads)
		}
	})
}

// heldPauseStop is a project pause's stop transaction (projectPause.stopped) over a rig's store,
// held at its door: its first call waits there, before it writes anything, until release is
// closed, and inside is closed once it waits. pauses is set once the rig it writes through is
// built, before any stop is asked.
type heldPauseStop struct {
	pauses          *projectPause
	inside, release chan struct{}
	entered         sync.Once
}

// stopped is the transaction as the rig's machines are handed it (podUpdateRigOptions.pauseStopped).
// It writes without the claim-write bound the machine gives it, since the wait at the door is the
// test's own and can outlast that bound on a loaded machine.
func (h *heldPauseStop) stopped(ctx context.Context, c supervise.Claim, stop supervise.PauseStop) error {
	h.entered.Do(func() { close(h.inside) })
	<-h.release
	return h.pauses.stopped(context.WithoutCancel(ctx), c, stop)
}

// A pause's stop of an idle role stops the role's process first and writes the claim and the
// pod's hold after, in the stop transaction (supervise's suspendNow, supervise.Deps.PauseStopped),
// and the claim's machine is deciding all that time. The implementer is the round's one member:
// the round's ask reached it, it has not answered, and the round's bound has come. A project's
// pause opens, and its stop of the implementer waits at the door of the stop transaction
// (heldPauseStop) while a sweep reads the round. The claim still shows the implementer's process
// in the pod, its machine is deciding, and the store holds no hold of the pod. Past the bound no
// answer holds the replacement through that process, and the deciding claim gives it up while
// the project is paused: the replacement says so, no read of the workspace is made, and the
// runtime is asked for no replacement. Once the stop's transaction has committed the pod's hold,
// the next sweeps keep the pod for the pause.
//
// Where the bound steps over the deciding claim, the replacement reads the workspace through the
// process the pause is stopping, and asks the runtime to replace the pod the pause then holds.
func TestAReplacementPastItsBoundGivesUpForAPauseStopInFlight(t *testing.T) {
	t.Parallel()
	const stopped = claim.RoleImplementer
	flag := &orderPause{}
	stop := &heldPauseStop{inside: make(chan struct{}), release: make(chan struct{})}
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{paused: flag.Paused, pauseStopped: stop.stopped}, readyWorker(stopped))
	pods, err := rig.st.PodRecordsOf("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	stop.pauses = &projectPause{store: rig.st, records: projectRecords{Store: rig.records, project: "LEGION"}, pods: pods,
		project: "LEGION", token: podUpdateProject, now: rig.clock.Now, log: quietLogger(), workflow: &workflowRuntime{}}
	// The runtime answers the issue's pod there, so once the stop has let the implementer's process
	// go, the next sweeps read a pod the pause holds rather than one that went.
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitAsked(stopped, podUpdateRound)
	rig.settleAll()
	rig.clockAt(podUpdateBound)

	pause := openLegionPause(t, rig.pool, rig.clock.Now())
	flag.id.Store(pause)
	// The stop is released at the cleanup too, ahead of the supervisor's stop, which waits for the
	// held decision.
	release := sync.OnceFunc(func() { close(stop.release) })
	t.Cleanup(release)
	decided := make(chan error, 1)
	go func() {
		decided <- rig.machineOf(stopped).Handle(rig.worker(), supervise.RequestSuspend{Claim: rig.tokens[stopped],
			By: supervise.SuspendedByReleased, Pause: pause, Reason: "the project is paused"})
	}()
	testwait.Receive(t, "the pause's stop of the implementer to wait at the door of its transaction", stop.inside)
	rig.tick()

	if reads := rig.workspaceReads(); reads != 0 {
		t.Errorf("the pod's workspace was read %d times, want none: the pause's stop of the implementer is in flight", reads)
	}
	if asked := append(rig.replacements(), rig.notDue()...); len(asked) != 0 {
		t.Errorf("the runtime was asked to replace the pod %+v, want no ask: the pause's stop of the implementer is in flight", asked)
	}
	const gaveUpLine = "supervise: a claim of this issue was in a decision of its machine while the project is paused, which can be the pause's stop with the pod's hold not written yet, now the sweep has reached this update round's replacement; nothing was replaced and the round stays open"
	if gaveUp := loggedMessages(t, rig.logs.String(), gaveUpLine); len(gaveUp) != 1 || fmt.Sprint(gaveUp[0]["deciding"]) != fmt.Sprint([]string{string(stopped)}) {
		t.Errorf("the replacement through a process logged %+v, want one line naming the deciding %s", gaveUp, stopped)
	}

	release()
	if err := testwait.Receive(t, "the pause's stop of the implementer to end", decided); err != nil {
		t.Fatalf("the pause's stop of the implementer: %v", err)
	}
	if end := podHoldEnd(t, rig.pool, podUpdateIssue); end != "" {
		t.Fatalf("the pause's hold of the pod ended as %q, want it standing once the stop committed", end)
	}
	rig.wantPodKept("the end of the pause's hold")
	if reads := rig.workspaceReads(); reads != 0 {
		t.Fatalf("the pod's workspace was read %d times by the next sweeps, want none: a project's pause holds the pod", reads)
	}
}

// dispatch://INFRA-4109 R1 and R7 with the project pause carried, as its architect set the rule
// in review round 3: an open resume of the pause whose role has come up keeps nothing. The pause
// stopped the implementer, suspended released, and held its launch. Its resume ended the hold a
// minute before podUpdateStart, because the tester was live (recordPause). The wake pacing is off.
// The reviewer was released by an idle release before the pause.
//
// The implementer's held start runs, and its launch comes up in the issue's pod. Its ready is
// stamped on its resume as the daemon stamps it (stampsResumes). The daemon then suspends it
// before its first turn, as a root's exit does, and its resume stays open. The implementer has run
// in the pod since the pause stopped it, so the pause owes it nothing more
// (store.PausePodHold.Owed), and the hold, which ended before any round opened, is not read at
// all. Five minutes later the pod's configuration drifts, and the sweep opens a round over the pod.
// The round is posted to each claim with a session, and it asks the tester alone: it passes over
// the implementer and the reviewer, which the daemon suspended (R1), so neither holds an ask of
// the round. The tester answers, and the daemon then suspends it, so no process runs in the pod.
//
// Nothing holds the pod. In the first case, the sweep replaces it by issue before the bound. In
// the other two cases, a launch into the pod comes first, before any sweep: the reviewer's, or the
// implementer's own, which its open resume of the pause does not make a launch the pause still
// owes (store.PausePodHold.Owed, podHolds.owes). The pause keeps the pod for neither. Each launch
// replaces the pod as the round's own replacement and starts its role in the pod in its place, so
// the role is launched once (R7).
//
// Where the open resume is read as owed whatever its ready, the implementer's own launch is read
// as the launch the pause held, so it goes into the round's pod, which the round replaces later
// under its first turn. Where the keep is read from the latest let-out of the pause (review round
// 2), the pause keeps the pod for the reviewer too: the sweep replaces nothing before the bound,
// and the reviewer's launch goes into the round's pod.
func TestAPodlessRoundIsNotKeptForAPauseResumeWhoseRoleCameUp(t *testing.T) {
	t.Parallel()
	const stopped, idle = pauseStoppedRole, claim.RoleReviewer
	members := []claim.Role{stopped, idle, claim.RoleTester}
	// cameUpThenARoundOpened is a rig of its own, taken to the moment where the daemon has
	// suspended stopped after it came up, with its resume open, and a round that opened later has
	// no role process in its pod.
	cameUpThenARoundOpened := func(t *testing.T) *podUpdateRig {
		t.Helper()
		rig := newPodUpdateRig(t, suspendedRole(stopped, supervise.SuspendedByReleased),
			suspendedRole(idle, supervise.SuspendedByReleased), readyWorker(claim.RoleTester))
		rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
		rig.stampsResumes()
		rig.recordPause(store.PausePodHoldResumed, stopped)

		rig.intoPod(stopped, podUpdatePod)
		rig.heldStart(stopped)
		rig.awaitClaim(stopped, "its held launch to record its process", func(c supervise.Claim) bool { return c.Locator != nil })
		rig.registerInto(stopped, podUpdatePod)
		rig.awaitResumeReady(stopped)
		rig.handle(stopped, supervise.RequestSuspend{Claim: rig.tokens[stopped], Reason: "the root of its tree exited", By: supervise.SuspendedByDaemon})
		rig.awaitClaim(stopped, "the daemon's suspension to let its process go", func(c supervise.Claim) bool {
			return c.State == supervise.StateSuspended && c.Locator == nil
		})
		if _, _, open, err := rig.st.OpenPodResume(rig.ctx, podUpdateProject, podUpdateIssue, rig.tokens[stopped]); err != nil || !open {
			t.Fatalf("the %s's resume is open = %t, %v; want it open: no first turn stamped it and nothing closed it", stopped, open, err)
		}

		rig.clockAt(podUpdateStart.Add(5 * time.Minute))
		rig.drifts(podUpdateDrift)
		rig.awaitAsked(claim.RoleTester, podUpdateRound)
		for _, role := range []claim.Role{stopped, idle} {
			if c := rig.awaitRound(role, podUpdateRound); c.UpdateTaskedAt != nil {
				t.Fatalf("the %s was asked at %v, want no ask: the round passes over it", role, c.UpdateTaskedAt)
			}
		}
		rig.signal(claim.RoleTester, "a1b2c3d")
		rig.handle(claim.RoleTester, supervise.RequestSuspend{Claim: rig.tokens[claim.RoleTester], Reason: "its phase ended", By: supervise.SuspendedByDaemon})
		rig.awaitClaim(claim.RoleTester, "the daemon's suspension to let its process go", func(c supervise.Claim) bool {
			return c.State == supervise.StateSuspended && c.Locator == nil
		})
		return rig
	}
	// launchReplacesThePod launches role into the pod by a start row, before any sweep, and holds
	// that launch to replacing the pod as the round's own replacement (R7): role comes up in the pod
	// in its place with one launch, the next sweeps end the round as that replacement, and nothing
	// replaces the pod by issue.
	launchReplacesThePod := func(t *testing.T, rig *podUpdateRig, role claim.Role) {
		t.Helper()
		before := len(rig.launchesOf(role))
		rig.intoRoundPod(role)
		rig.handle(role, rig.lookStart(role))
		c := rig.awaitClaim(role, "its launch to record its process", func(c supervise.Claim) bool { return c.Locator != nil })
		pod := podOf(c.Locator)
		if pod == podUpdatePod {
			t.Fatalf("the %s was launched into the round's pod %s, which the round replaces later under its first turn (R7), want the pod in its place; the hook kept the pod because %q",
				role, pod, rig.launchKeptBecause(role))
		}
		if replaced := rig.rt.CallsOf("ReplaceRoundPodAtLaunch"); len(replaced) != 1 || replaced[0].PodUID != podUpdatePod {
			t.Fatalf("the launch replaced %+v, want the round's pod %s once", replaced, podUpdatePod)
		}
		rig.registerInto(role, pod)
		for _, member := range members {
			rig.awaitSwept(member, "its round to end as the launch's replacement", func(c supervise.Claim) bool { return c.UpdateRound == "" })
		}
		wantRoundPodEnd(t, rig, "atLaunch", false, []claim.Role{stopped, idle}, claim.RoleTester)
		if launches := len(rig.launchesOf(role)) - before; launches != 1 {
			t.Errorf("the %s was launched %d times under the round, want once", role, launches)
		}
		if asked := rig.byIssueAsks(); len(asked) != 0 {
			t.Errorf("the runtime was asked to replace the pod by issue %+v, want the launch's replacement alone", asked)
		}
	}

	t.Run("the sweep replaces the pod by issue", func(t *testing.T) {
		rig := cameUpThenARoundOpened(t)
		replaced := rig.awaitIssueReplacement("once nothing holds it")
		if replaced.Issue != podUpdateIssue || replaced.PodUID != podUpdatePod {
			t.Errorf("the pod was replaced by issue as %+v, want issue %s and the round's pod %s", replaced, podUpdateIssue, podUpdatePod)
		}
		for _, role := range members {
			rig.awaitClaim(role, "its round to end with the replacement by issue", func(c supervise.Claim) bool { return c.UpdateRound == "" })
		}
		wantPodlessEnd(t, rig, false, []claim.Role{stopped, idle}, claim.RoleTester)
	})

	t.Run("a launch of another role replaces the pod", func(t *testing.T) {
		launchReplacesThePod(t, cameUpThenARoundOpened(t), idle)
	})

	t.Run("the launch of the role that came up replaces the pod", func(t *testing.T) {
		launchReplacesThePod(t, cameUpThenARoundOpened(t), stopped)
	})
}

// A queued reviewer message survives the replacement of the pod that cannot deliver it.
// An ended pause must not block that round when the reviewer has no process in the old pod.
// The replacement still requires a clean read of every head.
func TestAPostPauseRoundReplacesABelowFloorPodThatOnlyAHeldReviewerMessageWaitsOn(t *testing.T) {
	t.Parallel()
	t.Run("merge-forward", func(t *testing.T) {
		t.Parallel()
		testPostPauseReviewerRound(t, false)
	})
	t.Run("conflict notice", func(t *testing.T) {
		t.Parallel()
		testPostPauseReviewerRound(t, true)
	})
}

func testPostPauseReviewerRound(t *testing.T, conflict bool) {
	t.Helper()
	contracts := sandboxContracts()
	below := beforeReviewerClone(t)
	floor, isBelow := contracts.Below(below)
	if !isBelow {
		t.Fatalf("a pod recorded at %s is not below the floor %d, so this test holds nothing", below.Recorded, contracts.Floor)
	}
	reviewer := claim.RoleReviewer
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{reviewerPods: func(rt *fake.Runtime) func(string) (sandbox.PodContract, bool) {
		return func(string) (sandbox.PodContract, bool) {
			if len(rt.CallsOf("ReplacePod")) == 0 {
				return below, true
			}
			return sandbox.PodContract{Pod: podUpdateReplacementPod, Recorded: strconv.Itoa(contracts.Daemon), Present: true}, true
		}
	}}, suspendedRole(reviewer, supervise.SuspendedByReleased))
	token := rig.tokens[reviewer]
	rig.s.cfg.PodUpdateMaxOpenRounds, rig.s.cfg.PodUpdateRoundsPerMinute = new(0), new(0)
	rig.driftsBy(floor)
	rig.refuseUntilReplaced(reviewer)

	// In reviewing, the recorded head can either be waiting for a merge forward or still
	// need attention from the reviewer after GitHub confirms its conflict.
	const head = "c0de"
	var message record.OutboxPayload = record.MergeForwardMessage{
		Role: reviewer, Step: record.MergeForwardHold, Head: head, Base: "main", Phase: phase.Reviewing,
		PullRequest: 42, Why: record.ConflictCheckNotGreen,
	}
	if err := store.Transact(rig.ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := rig.records.Issue(ctx, tx, podUpdateIssue)
		if err != nil {
			return err
		}
		if issue == nil {
			return fmt.Errorf("the record holds no issue %s", podUpdateIssue)
		}
		issue.Phase = phase.Reviewing
		if err := rig.records.PutIssue(ctx, tx, *issue); err != nil {
			return err
		}
		pr := record.PullRequest{State: record.PullRequestOpen, Issue: podUpdateIssue, Repo: podUpdateRepo,
			Number: 42, Branch: "legion/" + podUpdateIssue, HeadSHA: head, HeadUpdatedAt: podUpdateStart.Add(-time.Hour),
			Failing: []string{}, CheckRuns: []record.AttemptRun{}, Base: "main"}
		if conflict {
			pr.ConflictingHead = head
			notice := record.ConflictDelivery{Generation: issue.Generation, Phase: phase.Reviewing,
				Repo: podUpdateRepo, Number: pr.Number, Head: head}
			message = record.RoleMessage{Role: string(token), Body: record.ConflictNotice(&pr), Conflict: &notice}
			if err := rig.records.PutPullRequest(ctx, tx, pr); err != nil {
				return err
			}
			return rig.records.PutConflictNotice(ctx, tx, podUpdateIssue, pr.Number, record.ConflictNoticeState{
				Generation: issue.Generation, Head: head, Phase: phase.Reviewing, Owner: token,
			})
		}
		pr.MergeForward = &record.MergeForward{Head: head, Base: "main", Phase: phase.Reviewing,
			Why: record.ConflictCheckNotGreen, AskedAt: podUpdateStart.Add(-time.Hour)}
		return rig.records.PutPullRequest(ctx, tx, pr)
	}); err != nil {
		t.Fatalf("record the issue in reviewing with a held notice for its head: %v", err)
	}

	heldAt, queuedAt, resumedAt := podUpdateStart.Add(-20*time.Minute), podUpdateStart.Add(-10*time.Minute), podUpdateStart.Add(-time.Minute)
	pause := openLegionPause(t, rig.pool, heldAt)
	holdLegionPod(t, rig.st, pause, podUpdateIssue, heldAt)
	row := mustOutboxRow(t, podUpdateIssue, message, queuedAt)
	enqueueOutbox(t, rig.pool, rig.records, row)
	postgres, ok := rig.records.(*record.Postgres)
	if !ok {
		t.Fatalf("the rig's record store is %T, want the Postgres store the pause service marks held rows through", rig.records)
	}
	var released []record.PauseHeldRow
	if _, err := rig.st.Resume(rig.ctx, store.ResumeRequest{Project: "LEGION", By: store.PauseActor{Kind: store.PauseByOperator}, At: resumedAt,
		MarkHeld: func(ctx context.Context, tx pgx.Tx, held store.Pause) error {
			var err error
			released, err = postgres.MarkPauseHeldRows(ctx, tx, "LEGION", held.ID, resumedAt)
			return err
		}}); err != nil {
		t.Fatalf("resume LEGION: %v", err)
	}
	if len(released) != 1 || released[0].OutboxRow.Kind != row.Kind {
		t.Fatalf("the resume released %+v, want only a %s row", released, row.Kind)
	}
	rowID := released[0].OutboxRow.ID
	stillQueued := func(when string) {
		t.Helper()
		var marked int64
		if err := rig.pool.QueryRow(rig.ctx, `select coalesce(held_by_pause, 0) from outbox where id = $1`, rowID).Scan(&marked); err != nil {
			t.Fatalf("%s: read the reviewer's held row %d: %v", when, rowID, err)
		}
		if marked != pause {
			t.Fatalf("%s: the reviewer's message is marked with pause %d, want %d", when, marked, pause)
		}
	}
	stillQueued("after the resume")

	if c := rig.claimOf(reviewer); c.State != supervise.StateSuspended || c.Locator != nil || c.AwaitsPod != nil {
		t.Fatalf("before delivery the reviewer is %s at %+v waiting on %+v, want it suspended with no separate start",
			c.State, c.Locator, c.AwaitsPod)
	}

	lane := &outbox{pool: rig.pool, records: rig.records, project: podUpdateProject, dispatchProject: "LEGION",
		supervisor: rig.sup, trees: rig.st, notices: rig.listener, log: rig.log, now: rig.clock.Now}
	listed, err := lane.listDue(rig.ctx, podUpdateIssue, []record.OutboxKind{row.Kind}, rig.clock.Now().UTC())
	if err != nil {
		t.Fatalf("list the issue's due %s rows: %v", row.Kind, err)
	}
	if len(listed) != 1 || listed[0].ID != rowID {
		t.Fatalf("the outbox lists %+v as due after the resume, want the reviewer's held hold, row %d", listed, rowID)
	}
	if err := lane.runRow(rig.ctx, listed[0]); err != nil {
		t.Fatalf("run the reviewer's held %s row: %v", row.Kind, err)
	}
	if c := rig.claimOf(reviewer); c.State != supervise.StateLaunching || c.Locator != nil || podOf(c.AwaitsPod) != podUpdatePod {
		t.Fatalf("delivery left the reviewer %s at %+v waiting on %+v, want it launching with no process and waiting on pod %s",
			c.State, c.Locator, c.AwaitsPod, podUpdatePod)
	}
	if !rig.s.reviewerPods.waitsFor(podUpdateIssue, podUpdatePod) {
		t.Fatal("delivery did not record the reviewer waiting for the below-floor pod")
	}
	if attempts, delivered := rig.listener.snapshot(); attempts != 0 || len(delivered) != 0 {
		t.Fatalf("the message was published %d times (%+v) to the reviewer of the pod below the floor, want none", attempts, delivered)
	}
	stillQueued("after its attempt")

	rig.tick()
	rig.awaitPosted(reviewer)
	if c := rig.claimOf(reviewer); c.UpdateRound != podUpdateRound {
		t.Fatalf("after the pause ended, the reviewer still waits for pod %s but records no replacement round: got %q, want %q",
			podUpdatePod, c.UpdateRound, podUpdateRound)
	}
	if failures := loggedLines(t, rig.logs.String(), "outbox row failed"); len(failures) != 0 {
		t.Fatalf("waiting on the contract floor logged an outbox failure: %v", failures)
	}
	// The delivery recorded a launch owed by the pause. It retains the round's grace,
	// but not an unbounded hold on the pod.
	rig.clockAt(podUpdateBound.Add(-time.Minute))
	rig.tick()
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("the pod was replaced %d times before the round's bound, want none", len(calls))
	}
	rig.clockAt(podUpdateBound)
	replaced := rig.awaitReplacement(1, "through the reviewer whose start waits on it, over the ended pause's hold")
	if got := replaced[0].Pod; got.Claim != token || got.Locator == nil || podOf(got.Locator) != podUpdatePod {
		t.Fatalf("ReplacePod was asked %+v, want the waiting reviewer's own locator in pod %s", got, podUpdatePod)
	}
	if calls := rig.rt.CallsOf("PodWorkspaceWork"); len(calls) != 1 || !calls[0].AllHeads {
		t.Fatalf("the held pod's disk was read %+v, want one read of every head through the pod's launcher", calls)
	}
	rig.awaitClaim(reviewer, "the round's end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	if end := podHoldEnd(t, rig.pool, podUpdateIssue); end != string(store.PausePodHoldDeleted) {
		t.Fatalf("the pause's hold of the replaced pod ended %q, want %q", end, string(store.PausePodHoldDeleted))
	}
	stillQueued("after the replacement")
}
