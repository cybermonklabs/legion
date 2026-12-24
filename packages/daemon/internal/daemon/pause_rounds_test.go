package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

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

const launchKeptLine = "supervise: a launch goes into the pod of an update round that keeps its pod"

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

func (r *podUpdateRig) wantLaunchKeptForOwed(role, owed claim.Role) {
	r.t.Helper()
	if reasons := r.launchKeptBecause(role); len(reasons) != 1 || !strings.Contains(reasons[0], fmt.Sprintf("owes the %s a launch", holdName(r.t, owed))) {
		r.t.Fatalf("the launch of the %s kept the pod because %q, want once because the pause owes the %s a launch", role, reasons, owed)
	}
}

func TestPodUpdateRoundKeepsThePodForEachRoleThePauseStillOwesALaunch(t *testing.T) {
	t.Parallel()
	const first, second = claim.RoleReviewer, pauseStoppedRole
	waitsFor := fmt.Sprintf("the held launch of the %s", second)
	firstRanSecondWaits := func(t *testing.T) *podUpdateRig {
		t.Helper()
		rig := newPodUpdateRigWith(t, podUpdateRigOptions{wakePace: lettingOutAtOnce},
			releasedUnasked(first), releasedUnasked(second), answeredThenSuspended(claim.RoleTester))
		rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
		rig.stampsResumes()
		rig.recordPause(store.PausePodHoldResumed, first, second)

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

const byIssueNotDueLine = "supervise: this update round's replacement by issue was no longer due when its pod's launch turn came; nothing was replaced and the round stays open"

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

func (r *podUpdateRig) takeHeldWakeUnderLaunchTurn(hold func(func()), role claim.Role, pause int64) {
	r.t.Helper()
	r.underLaunchTurn(hold, fmt.Sprintf("a replacement to take the wake of the %s under the pod's launch turn", role), func() {
		taken, err := r.st.TakePodWake(r.ctx, podUpdateProject, podUpdateIssue, r.tokens[role], role, pods.WakeDelivery, r.clock.Now(), pause)
		if err != nil || !taken {
			r.t.Fatalf("take the wake of the %s that the pause held = %t, %v; want it taken", role, taken, err)
		}
	})
}

func (r *podUpdateRig) holdPodUnderLaunchTurn(hold func(func())) {
	r.t.Helper()
	r.underLaunchTurn(hold, "a replacement to find the pod held by a pause under the pod's launch turn", func() {
		pause := openLegionPause(r.t, r.pool, r.clock.Now())
		holdLegionPod(r.t, r.st, pause, podUpdateIssue, r.clock.Now())
	})
}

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
	rig.wantRefusedUnderTurn(backgroundNotDueLine, fmt.Sprintf("%s has not answered it, or its machine was deciding something", holdName(t, woken)))
	rig.wantPodKept(fmt.Sprintf("the answer of the %s", woken))
}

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
	rig.wantRefusedUnderTurn(byIssueNotDueLine, fmt.Sprintf("owes the %s a launch", holdName(t, woken)))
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

func TestTheLastWordRefusesAReplacementWhileAPauseHoldsThePod(t *testing.T) {
	t.Parallel()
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

func (r *podUpdateRig) holdPodAfterTheSweepsRead() {
	r.t.Helper()
	r.s.afterPauseHoldsRead = func() {
		r.s.afterPauseHoldsRead = nil
		pause := openLegionPause(r.t, r.pool, r.clock.Now())
		holdLegionPod(r.t, r.st, pause, podUpdateIssue, r.clock.Now())
	}
}

func TestAReplacementReadsThePauseHoldsAgainAfterItsReadOfTheClaims(t *testing.T) {
	t.Parallel()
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

type heldPauseStop struct {
	pauses          *projectPause
	inside, release chan struct{}
	entered         sync.Once
}

func (h *heldPauseStop) stopped(ctx context.Context, c supervise.Claim, stop supervise.PauseStop) error {
	h.entered.Do(func() { close(h.inside) })
	<-h.release
	return h.pauses.stopped(context.WithoutCancel(ctx), c, stop)
}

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
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitAsked(stopped, podUpdateRound)
	rig.settleAll()
	rig.clockAt(podUpdateBound)

	pause := openLegionPause(t, rig.pool, rig.clock.Now())
	flag.id.Store(pause)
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
	gaveUp := loggedMessages(t, rig.logs.String(), gaveUpLine)
	if len(gaveUp) != 1 {
		t.Fatalf("the replacement through a process logged %+v, want one line naming the deciding %s", gaveUp, stopped)
	}
	wantField(t, gaveUp[0], "deciding", stopped)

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

func TestAPodlessRoundIsNotKeptForAPauseResumeWhoseRoleCameUp(t *testing.T) {
	t.Parallel()
	const stopped, idle = pauseStoppedRole, claim.RoleReviewer
	members := []claim.Role{stopped, idle, claim.RoleTester}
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
