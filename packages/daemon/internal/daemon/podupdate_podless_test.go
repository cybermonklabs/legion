package daemon

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const podlessKeptLine = "supervise: the pod of this update round is kept now the sweep has reached its replacement by issue; nothing was replaced and the round stays open"

func podlessMember(role claim.Role, state supervise.ClaimState, by supervise.SuspendSource, answered bool) podUpdateRole {
	member := suspendedRole(role, by)
	member.state = state
	member.round, member.reasons, member.signalled = podUpdateRound, podUpdateDrift, answered
	return member
}

func answeredThenSuspended(role claim.Role) podUpdateRole {
	return podlessMember(role, supervise.StateSuspended, supervise.SuspendedByDaemon, true)
}

func (r *podUpdateRig) issueReplacements() []fake.Call {
	return r.rt.CallsOf("ReplaceIssuePod")
}

func (r *podUpdateRig) byIssueAsks() []fake.Call {
	var asked []fake.Call
	for _, call := range r.rt.Calls() {
		switch call.Method {
		case "ReplaceIssuePod", "ReplaceIssuePodNotDue", "ReplaceIssuePodNoPod":
			asked = append(asked, call)
		}
	}
	return asked
}

func (r *podUpdateRig) awaitIssueReplacement(what string) fake.Call {
	r.t.Helper()
	testwait.Eventually(r.t, "a replacement by issue of the pod "+what, func() bool {
		if len(r.issueReplacements()) > 0 {
			return true
		}
		r.tick()
		return len(r.issueReplacements()) > 0
	})
	calls := r.issueReplacements()
	if len(calls) != 1 {
		r.t.Fatalf("the pod was replaced by issue %d times %s, want once", len(calls), what)
	}
	return calls[0]
}

func wantPodlessEnd(t *testing.T, rig *podUpdateRig, bounded bool, lost []claim.Role, answered ...claim.Role) {
	t.Helper()
	wantRoundPodEnd(t, rig, "byIssue", bounded, lost, answered...)
}

func wantRoundPodEnd(t *testing.T, rig *podUpdateRig, by string, bounded bool, lost []claim.Role, answered ...claim.Role) {
	t.Helper()
	lines := loggedLines(t, rig.logs.String(), podUpdateReplacedLine)
	if len(lines) != 1 {
		t.Fatalf("the replacement was logged %d times, want once: %+v", len(lines), lines)
	}
	line := lines[0]
	if line[by] != true || line["round"] != podUpdateRound || line["pod"] != podUpdatePod || line["atTheBound"] != bounded {
		t.Errorf("the replacement's line is %+v, want round %s of pod %s replaced with %s, atTheBound=%t", line, podUpdateRound, podUpdatePod, by, bounded)
	}
	if line["workspaceRead"] != "found no work" || line["workspaceReadBy"] != "launcher" {
		t.Errorf("the replacement's line names the read %+v, want the pod's launcher's read that found no work", line)
	}
	wantField(t, line, "unansweredMembers", lost...)
	members, _ := line["unansweredMembers"].([]any)
	for _, role := range answered {
		if slices.Contains(members, any(holdName(t, role))) {
			t.Errorf("the replacement's line names the %s, which answered the round, as a member that had not: %+v", role, line)
		}
	}
	if bound := loggedLines(t, rig.logs.String(), podUpdateBoundLine); bounded != (len(bound) == 1) || len(bound) > 1 {
		t.Errorf("the replacement was logged at the bound %d times, want the bound's line %t: %+v", len(bound), bounded, bound)
	}
	if messages, told := rig.messages(), rig.architectNotices(record.WorkspaceTakenNotice); len(messages) != 0 || len(told) != 0 {
		t.Fatalf("the issue was written %q and the architect told %+v, want nothing: the read before the replacement found nothing", messages, told)
	}
}

// The round the rig opens at its start, over the pod the issue's Sandbox still holds, with every
// member's process gone from it. Where nothing holds the pod, the sweep replaces it by issue: once
// before the bound, where every member answered or the round passes it over, or where the only
// member the ask reached that has not answered was suspended by the daemon after the ask; and once
// past the bound, whatever the members answered. Each replacement ends the round on every member,
// is logged as the round's own, and writes one message on the issue that names each member that
// had not answered and says that no process could read the workspace.
//
// The pod is kept, and no replacement by issue is asked for, where something holds it: an
// operator's suspension of a member, before and past the bound, which past the bound is told to
// the controller once; before the bound, a member the round waits for that holds an ask it has
// not answered, since its process went while it held the ask; a project pause's hold on the pod,
// past the bound too; and, before the bound, a member a project's pause stopped that the round
// never asked, while the pause still keeps the pod after its hold ended: before its held start
// runs, and while the wake pacing parks its launch.
func TestAPodlessRoundIsReplacedByIssueOnceNothingHoldsIt(t *testing.T) {
	t.Parallel()
	var (
		heldAsk      = podlessMember(claim.RoleImplementer, supervise.StateLaunchUncertain, "", false)
		operatorHeld = podlessMember(claim.RoleImplementer, supervise.StateSuspended, supervise.SuspendedByOperator, false)
	)
	for _, tc := range []struct {
		name              string
		roles             []podUpdateRole
		at                time.Time
		pause             bool
		replaced, bounded bool
		lost, answered    []claim.Role
		told              bool
	}{
		{
			name: "before the bound with every member answered or passed over",
			roles: []podUpdateRole{answeredThenSuspended(claim.RoleTester),
				podlessMember(claim.RoleReviewer, supervise.StateSuspended, supervise.SuspendedByReleased, false)},
			at: podUpdateStart, replaced: true,
			lost: []claim.Role{claim.RoleReviewer}, answered: []claim.Role{claim.RoleTester},
		},
		{
			name:  "past the bound",
			roles: []podUpdateRole{heldAsk, answeredThenSuspended(claim.RoleTester)},
			at:    podUpdateBound, replaced: true, bounded: true,
			lost: []claim.Role{claim.RoleImplementer}, answered: []claim.Role{claim.RoleTester},
		},
		{
			name:  "not before the bound while a member the round waits for holds an unanswered ask",
			roles: []podUpdateRole{heldAsk, answeredThenSuspended(claim.RoleTester)},
			at:    podUpdateBound.Add(-time.Minute),
		},
		{
			name:  "not while an operator holds a member, before the bound",
			roles: []podUpdateRole{operatorHeld, answeredThenSuspended(claim.RoleTester)},
			at:    podUpdateStart,
		},
		{
			name:  "not while an operator holds a member, past the bound",
			roles: []podUpdateRole{operatorHeld, answeredThenSuspended(claim.RoleTester)},
			at:    podUpdateBound.Add(time.Hour), told: true,
		},
		{
			name: "a member suspended after its ask holds nothing",
			roles: []podUpdateRole{podlessMember(claim.RoleImplementer, supervise.StateSuspended, supervise.SuspendedByDaemon, false),
				answeredThenSuspended(claim.RoleTester)},
			at: podUpdateStart, replaced: true,
			lost: []claim.Role{claim.RoleImplementer}, answered: []claim.Role{claim.RoleTester},
		},
		{
			name: "not while the project's pause holds the pod",
			roles: []podUpdateRole{podlessMember(claim.RoleImplementer, supervise.StateSuspended, supervise.SuspendedByReleased, false),
				answeredThenSuspended(claim.RoleTester)},
			at: podUpdateBound.Add(time.Hour), pause: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newPodUpdateRig(t, tc.roles...)
			rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
			if tc.pause {
				heldAt := podUpdateBound.Add(30 * time.Minute)
				holdLegionPod(t, rig.st, openLegionPause(t, rig.pool, heldAt), podUpdateIssue, heldAt)
			}
			rig.clockAt(tc.at)

			if !tc.replaced {
				for range 3 {
					rig.tick()
				}
				rig.settleAll()
				if asked := rig.byIssueAsks(); len(asked) != 0 {
					t.Fatalf("the runtime was asked to replace the pod by issue %+v, want never while something holds it", asked)
				}
				for _, role := range tc.roles {
					if c := rig.claimOf(role.role); c.UpdateRound != podUpdateRound {
						t.Errorf("the %s is in round %q, want the round kept open over its pod", role.role, c.UpdateRound)
					}
				}
				if messages := rig.messages(); len(messages) != 0 {
					t.Errorf("the issue was written %q of a pod that is kept", messages)
				}
				notices := rig.notices()
				switch {
				case tc.told && (len(notices) != 1 || !strings.Contains(notices[0].Reason, "An operator suspended")):
					t.Errorf("the controller was told %+v, want once of the operator's suspension that holds the round past its bound", notices)
				case !tc.told && len(notices) != 0:
					t.Errorf("the controller was told %+v, want nothing", notices)
				}
				return
			}

			replaced := rig.awaitIssueReplacement(tc.name)
			if replaced.Issue != podUpdateIssue || replaced.PodUID != podUpdatePod {
				t.Errorf("the pod was replaced by issue as %+v, want issue %s and the round's pod %s", replaced, podUpdateIssue, podUpdatePod)
			}
			for _, role := range tc.roles {
				rig.awaitClaim(role.role, "its round to end with the replacement by issue", func(c supervise.Claim) bool { return c.UpdateRound == "" })
			}
			wantPodlessEnd(t, rig, tc.bounded, tc.lost, tc.answered...)
			if calls := rig.replacements(); len(calls) != 0 {
				t.Errorf("ReplacePod called %+v, want no replacement through a process: none runs in the pod", calls)
			}
			if notices := rig.notices(); len(notices) != 0 {
				t.Errorf("the controller was told %+v of a round its replacement by issue ended", notices)
			}

			rig.tick()
			rig.tick()
			if calls := rig.issueReplacements(); len(calls) != 1 {
				t.Errorf("the pod was replaced by issue %d times after two more sweeps, want the one", len(calls))
			}
			if messages, told := rig.messages(), rig.architectNotices(record.WorkspaceTakenNotice); len(messages) != 0 || len(told) != 0 {
				t.Errorf("the issue was written %q and the architect told %+v after two more sweeps, want nothing", messages, told)
			}
		})
	}

	t.Run("not while the project's pause keeps the pod for a member it stopped", func(t *testing.T) {
		pauseKeepsThePod(t, func(t *testing.T, rig *podUpdateRig) {
			rig.wantPodKept(fmt.Sprintf("the held start of the %s", pauseStoppedRole))
			rig.parkedLaunchKeepsThePod(pauseStoppedRole, pauseLetOut)
			if c := rig.claimOf(pauseStoppedRole); c.UpdateRound != podUpdateRound {
				t.Fatalf("the %s is in round %q, want the round kept open over its pod", pauseStoppedRole, c.UpdateRound)
			}

			rig.intoRoundPod(pauseStoppedRole)
			rig.runParkedLaunch(pauseStoppedRole, podUpdateStart, pauseLetOut)
			rig.launchedIntoRoundPod(pauseStoppedRole)
			rig.registerInto(pauseStoppedRole, podUpdatePod)
			rig.awaitAsked(pauseStoppedRole, podUpdateRound)
			rig.signal(pauseStoppedRole, "a1b2c3d")
			rig.awaitReplacement(1, fmt.Sprintf("once the %s answered", pauseStoppedRole))
			lines := loggedLines(t, rig.logs.String(), podUpdateReplacedLine)
			if len(lines) != 1 {
				t.Fatalf("the replacement was logged %d times, want once: %+v", len(lines), lines)
			}
			if lines[0]["atTheBound"] != false {
				t.Errorf("the replacement's line says atTheBound=%v, want false: the %s answered before the bound", lines[0]["atTheBound"], pauseStoppedRole)
			}
			wantField(t, lines[0], "notWaitedFor")
			if asked := rig.byIssueAsks(); len(asked) != 0 {
				t.Errorf("the runtime was asked to replace the pod by issue %+v, want the replacement through the %s's process", asked, pauseStoppedRole)
			}
		})
	})
}

// The sweep's replacement by issue keeps the pod while a claim of the issue is in a decision
// (issuePodKept). A launch into the pod lets the pod's launch turn go before it writes its
// locator, so for that moment no claim records a process in the pod although one is starting
// there, and a replacement made then would cut that process's first turn. The claim the daemon
// suspended before the round's ask reached it is resumed, and its launch is held inside the
// runtime (fake's HoldResume): the sweep then replaces nothing, and says why. Once the launch
// runs, it reads the round itself (roundPodEndsAtLaunch): nothing holds the pod, so the launch
// replaces it as the round's own replacement and comes up in the pod in its place
// (dispatch://INFRA-4109 R7), the sweep ends the round as that replacement, and still nothing
// replaces the pod by issue.
func TestTheByIssueReplacementWaitsForAMachineInADecision(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, podUpdateRole{role: claim.RoleImplementer, state: supervise.StateSuspended, session: true,
		contract: api.DaemonAPIVersion(), suspendedBy: supervise.SuspendedByDaemon, round: podUpdateRound, reasons: podUpdateDrift, unasked: true})
	rig.drifts(podUpdateDrift)
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)

	token := rig.tokens[claim.RoleImplementer]
	holding, let := rig.holdNextResume(claim.RoleImplementer, podUpdatePod)
	rig.sup.post(token, supervise.RequestResume{Claim: token, By: supervise.SuspendedByOperator})
	select {
	case <-holding:
	case <-time.After(10 * time.Second):
		t.Fatal("the implementer's launch did not reach Resume")
	}

	rig.tick()
	if asked := rig.byIssueAsks(); len(asked) != 0 {
		t.Fatalf("the runtime was asked to replace the pod by issue %+v while a launch into it was in a decision, want nothing", asked)
	}
	kept := loggedLines(t, rig.logs.String(), podlessKeptLine)
	if len(kept) != 1 {
		t.Fatalf("the sweep logged the pod kept %+v, want once", kept)
	}
	if reason, _ := kept[0]["reason"].(string); !strings.Contains(reason, "in a decision") {
		t.Fatalf("the sweep logged the pod kept because %q, want the machine in a decision named", reason)
	}
	if round := rig.storedRound(claim.RoleImplementer); round != podUpdateRound {
		t.Fatalf("the implementer's stored round is %q, want the round open", round)
	}

	let()
	c := rig.awaitClaim(claim.RoleImplementer, "its launch to record its process", func(c supervise.Claim) bool { return c.Locator != nil })
	pod := podOf(c.Locator)
	if pod == podUpdatePod {
		t.Fatalf("the implementer was launched into the round's pod %s, which nothing holds, want the pod in its place", pod)
	}
	rig.registerInto(claim.RoleImplementer, pod)
	rig.awaitSwept(claim.RoleImplementer, "its round to end as the launch's replacement", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	rig.tick()
	if asked := rig.byIssueAsks(); len(asked) != 0 {
		t.Fatalf("the runtime was asked to replace the pod by issue %+v once the launch ran, want nothing", asked)
	}
	if replaced := rig.rt.CallsOf("ReplaceRoundPodAtLaunch"); len(replaced) != 1 || replaced[0].PodUID != podUpdatePod {
		t.Fatalf("the launch replaced %+v, want the round's pod %s once", replaced, podUpdatePod)
	}
}

func TestPodUpdateKeepReasonsNameTheSiblingClaim(t *testing.T) {
	t.Parallel()
	const role = claim.RoleImplementer
	for _, tc := range []struct {
		name   string
		inPod  bool
		reason string
	}{
		{"the sibling records a process", true, "the claim %s records a process in the pod"},
		{"the sibling is deciding a kept launch", false, "the launch of the %s into the pod is in a decision"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			caller := podUpdateRole{role: role, state: supervise.StateQueued, round: podUpdateRound, reasons: podUpdateDrift, unasked: true}
			sibling := podlessMember(role, supervise.StateSuspended, supervise.SuspendedByDaemon, false)
			sibling.agent = claim.RoleTester
			if tc.inPod {
				sibling.state, sibling.suspendedBy, sibling.inPod = supervise.StateReady, "", true
			}
			rig := newPodUpdateRig(t, caller, sibling)
			rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
			callerToken := mustClaimToken(t, podUpdateIssue, role)
			siblingToken := mustClaimToken(t, podUpdateIssue, sibling.agent)
			label := string(role) + " " + string(siblingToken)

			if tc.inPod {
				err := issuePodKept(rig.snapshot(), podUpdateRound, roundClock{now: podUpdateStart})
				want := fmt.Sprintf("%s: the claim %s records a process in the pod or its launch waits on it", errReplacementNotDue, label)
				if err == nil || err.Error() != want {
					t.Errorf("replacement by issue refusal = %v, want %q", err, want)
				}
			} else {
				rig.s.launchRecord(podUpdateIssue, podUpdateRound, func(at *launchRound) { at.kept[siblingToken] = true })
				reached, release := rig.holdNextResume(role, podUpdatePod)
				defer release()
				rig.sup.post(siblingToken, supervise.RequestResume{Claim: siblingToken, By: supervise.SuspendedByOperator})
				testwait.Receive(t, "the sibling's kept launch to reach the runtime", reached)
			}

			if replaced, err := rig.s.roundPodEndsAtLaunch(rig.ctx, callerToken, podUpdatePod); err != nil || replaced {
				t.Fatalf("the caller's launch replaced the pod = %t, err = %v; want it kept", replaced, err)
			}
			lines := slices.DeleteFunc(loggedLines(t, rig.logs.String(), launchKeptLine), func(line map[string]any) bool {
				return line["claim"] != string(callerToken)
			})
			if want := fmt.Sprintf(tc.reason, label); len(lines) != 1 || lines[0]["reason"] != want {
				t.Errorf("keep logs for caller %s = %+v, want one with sibling reason %q", callerToken, lines, want)
			}
		})
	}
}

func releasedUnasked(role claim.Role) podUpdateRole {
	member := podlessMember(role, supervise.StateSuspended, supervise.SuspendedByReleased, false)
	member.unasked = true
	return member
}

const pauseStoppedRole = claim.RoleImplementer

var pauseLetOut = podUpdateStart.Add(10 * time.Minute)

func pacedUntil(letOut time.Time) func(supervise.Clock) supervise.WakePace {
	return func(clock supervise.Clock) supervise.WakePace { return parkedFor(clock, letOut.Sub(clock.Now())) }
}

func heldLaunchLetOut(role claim.Role) string {
	return fmt.Sprintf("the let-out of the %s's held launch", role)
}

func pauseKeepsThePod(t *testing.T, check func(t *testing.T, rig *podUpdateRig)) {
	t.Helper()
	for _, end := range []store.PausePodHoldEnd{store.PausePodHoldResumed, store.PausePodHoldReady} {
		t.Run(string(end), func(t *testing.T) {
			rig := newPodUpdateRigWith(t, podUpdateRigOptions{wakePace: pacedUntil(pauseLetOut)},
				releasedUnasked(pauseStoppedRole), answeredThenSuspended(claim.RoleTester))
			rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
			rig.recordPause(end, pauseStoppedRole)
			check(t, rig)
		})
	}
}

func (r *podUpdateRig) recordPause(end store.PausePodHoldEnd, stopped ...claim.Role) int64 {
	r.t.Helper()
	heldAt, resumedAt := podUpdateStart.Add(-20*time.Minute), podUpdateStart.Add(-time.Minute)
	pause := openLegionPause(r.t, r.pool, heldAt)
	holdLegionPod(r.t, r.st, pause, podUpdateIssue, heldAt)
	for _, role := range stopped {
		recordPodWake(r.t, r.st, store.PodResume{Project: podUpdateProject, Issue: podUpdateIssue, Role: string(role),
			Claim: string(r.tokens[role]), Kind: pods.WakePause, At: heldAt, Pause: pause})
	}
	if _, err := r.st.Resume(r.ctx, store.ResumeRequest{Project: "LEGION",
		By: store.PauseActor{Kind: store.PauseByOperator}, At: resumedAt}); err != nil {
		r.t.Fatalf("resume LEGION: %v", err)
	}
	if ended, err := r.st.EndPausePodHold(r.ctx, "LEGION", podUpdateIssue, end, resumedAt); err != nil || !ended {
		r.t.Fatalf("end the pod's hold for the reason %s = %t, %v; want the hold ended", end, ended, err)
	}
	return pause
}

func (r *podUpdateRig) heldStart(role claim.Role) {
	r.t.Helper()
	r.handle(role, r.heldStartRequest(role))
}

func (r *podUpdateRig) heldStartRequest(role claim.Role) supervise.RequestRuleResume {
	return supervise.RequestRuleResume{Claim: r.tokens[role], Reason: "a wake for the launch the project's pause held"}
}

func (r *podUpdateRig) writeLetOut(role claim.Role, letOut time.Time) {
	r.t.Helper()
	if moved, err := r.st.SetResumeClock(r.ctx, podUpdateProject, podUpdateIssue, r.tokens[role], letOut); err != nil || !moved {
		r.t.Fatalf("write the let-out of the %s's launch = %t, %v; want the clock of its open resume moved", role, moved, err)
	}
}

func (r *podUpdateRig) wantLaunchParked(role claim.Role, letOut time.Time) {
	r.t.Helper()
	m, _ := r.sup.Machine(r.tokens[role])
	view := m.View()
	parked := view.WakeWaiting
	if parked == nil || parked.Kind != supervise.WakeLaunch || !parked.At.Equal(letOut) ||
		view.State != supervise.StateLaunching || view.Locator != nil || len(r.launchesOf(role)) != 0 {
		r.t.Fatalf("the %s is %s recording %+v with wake %+v after %d launches, want it launching with no process under the launch the pacing parked until %s",
			role, view.State, view.Locator, parked, len(r.launchesOf(role)), letOut)
	}
}

func (r *podUpdateRig) runParkedLaunch(role claim.Role, parkedAt, letOut time.Time) {
	r.t.Helper()
	before := len(r.rt.CallsOf("Resume")) + len(r.rt.CallsOf("Spawn"))
	ownBefore := len(r.launchesOf(role))
	r.clockAt(letOut)
	if fired := r.clock.fire(letOut.Sub(parkedAt)); fired == 0 {
		r.t.Fatalf("the wake pacing ran no timer at the %s's turn", role)
	}
	launched := len(r.rt.CallsOf("Resume")) + len(r.rt.CallsOf("Spawn")) - before
	own := len(r.launchesOf(role)) - ownBefore
	if launched != 1 || own != 1 {
		r.t.Fatalf("the wake pacing made %d launches at its turn, %d of them the %s's, want the %s's one", launched, own, role, role)
	}
}

func (r *podUpdateRig) parkPauseHeldLaunch(role claim.Role, letOut time.Time) {
	r.t.Helper()
	r.heldStart(role)
	r.wantLaunchParked(role, letOut)
}

func (r *podUpdateRig) parkedLaunchKeepsThePod(role claim.Role, letOut time.Time) {
	r.t.Helper()
	r.parkPauseHeldLaunch(role, letOut)
	r.wantPodKept(heldLaunchLetOut(role))
	r.clockAt(letOut.Add(-time.Minute))
	r.wantPodKept(heldLaunchLetOut(role))
}

func (r *podUpdateRig) stampsResumes() {
	w := &workflowRuntime{pool: r.pool, projectID: podUpdateProject, dispatchProject: "LEGION", idleStore: r.st, log: r.log, now: r.clock.Now}
	r.sup.OnDurableState(w.podResume)
}

func (r *podUpdateRig) awaitResumeReady(role claim.Role) {
	r.t.Helper()
	testwait.Eventually(r.t, fmt.Sprintf("the ready of the %s stamped on its open resume", role), func() bool {
		id, _, open, err := r.st.OpenPodResume(r.ctx, podUpdateProject, podUpdateIssue, r.tokens[role])
		if err != nil || !open {
			r.t.Fatalf("read the open resume of the %s = %t, %v; want the resume of its held wake open", role, open, err)
		}
		ready, err := r.st.PodResumeReadyAt(r.ctx, id)
		if err != nil {
			r.t.Fatalf("read the ready stamp of the %s's resume: %v", role, err)
		}
		return !ready.IsZero()
	})
}

func (r *podUpdateRig) lookStart(role claim.Role) supervise.RequestRuleResume {
	return supervise.RequestRuleResume{Claim: r.tokens[role],
		Reason: fmt.Sprintf("start row 1 of %s (production check look 1)", podUpdateIssue)}
}

func (r *podUpdateRig) intoRoundPod(role claim.Role) {
	r.t.Helper()
	r.intoPod(role, podUpdatePod)
}

func (r *podUpdateRig) intoPod(role claim.Role, pod string) {
	r.t.Helper()
	token := r.tokens[role]
	conn := fake.NewConn()
	r.conns.Register(token, conn)
	r.workers[role] = conn
	r.rt.ScriptResume(fake.SpawnResult{Locator: *podUpdateLocator(token, podUpdateIssue, pod)})
}

func (r *podUpdateRig) holdNextResume(role claim.Role, pod string) (reached <-chan struct{}, release func()) {
	r.t.Helper()
	r.intoPod(role, pod)
	holding, held := make(chan struct{}), make(chan struct{})
	var once sync.Once
	release = func() { once.Do(func() { close(held) }) }
	r.t.Cleanup(release)
	r.rt.HoldResume(func() {
		r.rt.HoldResume(nil)
		close(holding)
		<-held
	})
	return holding, release
}

func (r *podUpdateRig) launchesOf(role claim.Role) []fake.Call {
	var launches []fake.Call
	for _, call := range r.rt.Calls() {
		if (call.Method == "Resume" || call.Method == "Spawn") && call.Spec.Claim == r.tokens[role] {
			launches = append(launches, call)
		}
	}
	return launches
}

func (r *podUpdateRig) launchAtOnce(first, second claim.Role) {
	r.t.Helper()
	r.intoRoundPod(second)
	holding, let := r.holdNextResume(first, podUpdatePod)
	r.sup.post(r.tokens[first], r.lookStart(first))
	select {
	case <-holding:
	case <-time.After(10 * time.Second):
		r.t.Fatalf("the %s's launch did not reach Resume", first)
	}
	if m, ok := r.sup.Machine(r.tokens[first]); !ok || m.Deciding() == nil {
		r.t.Fatalf("the %s's machine is not in its launch's decision while that launch is held", first)
	}
	r.handle(second, r.lookStart(second))
	let()
}

// A claim launched under a round with no process in its pod, which the round's ask never reached
// and where no member holds an ask it has not answered, is launched once, into a pod no round
// covers (dispatch://INFRA-4109 R7). On 2026-11-19 INFRA's daemon resumed INFRA-4455's tester for a
// production check look, the wake pacing ran its launch past the round's bound into the round's
// pod, and the round replaced that pod 18 s into the tester's first turn, so the tester was
// launched a second time. The round is read when the launch runs: where nothing holds the pod, the
// launch replaces it as the round's own replacement before it starts the role (the Sandbox
// runtime's RoundPodEnds hook, roundPodEndsAtLaunch), or the sweep has already replaced it by
// issue, and the launch builds a new pod.
//
// Each case is a row of the state table of the plan: resumed and launched before the bound;
// resumed and launched past it; resumed before the bound and launched by the wake pacing after it,
// with the sweep between them; the same, where a member's ask keeps the pod before the bound and
// no sweep runs between the bound and the launch, so the launch alone reads the bound; two
// launches at once, where the first replaces the pod and the second finds the new pod and keeps
// it; and two launches at once of members that had answered before the daemon suspended them
// (row 8b). In row 8b, one launch waits for the pod's launch turn in its decision while the other
// launch reads the round. The reading launch reads the waiting one unmasked, as a member that
// answered, so it replaces the pod, and the waiting launch finds the new pod. In each case, every
// launch is one launch into a pod other than the round's, no replacement after it ends its first
// turn, and every claim records no round at the end. The issue is written one message, naming the
// members that had not answered, or nothing where every member had answered.
func TestALaunchUnderARoundWithNoProcessIsLaunchedOnce(t *testing.T) {
	t.Parallel()
	const launching = claim.RoleTester
	var (
		releasedAfterItsAsk = podlessMember(claim.RoleReviewer, supervise.StateSuspended, supervise.SuspendedByReleased, false)
		heldAsk             = podlessMember(claim.RoleImplementer, supervise.StateLaunchUncertain, "", false)
	)
	launchTurn := podUpdateBound.Add(time.Minute)
	pastTheBound := pacedUntil(launchTurn)
	for _, tc := range []struct {
		name             string
		members          []podUpdateRole
		resumeAt         time.Time
		pace             func(supervise.Clock) supervise.WakePace
		alongside        claim.Role
		launchedAnswered bool
		byIssue          bool
		bounded          bool
		lost, answered   []claim.Role
	}{
		{
			name:     "before the bound",
			members:  []podUpdateRole{answeredThenSuspended(claim.RoleImplementer), releasedAfterItsAsk},
			resumeAt: podUpdateStart,
			lost:     []claim.Role{claim.RoleReviewer, launching}, answered: []claim.Role{claim.RoleImplementer},
		},
		{
			name:     "past the bound",
			members:  []podUpdateRole{heldAsk},
			resumeAt: podUpdateBound.Add(time.Minute), bounded: true,
			lost: []claim.Role{claim.RoleImplementer, launching},
		},
		{
			name:     "resumed before the bound and launched by the wake pacing after it",
			members:  []podUpdateRole{answeredThenSuspended(claim.RoleImplementer)},
			resumeAt: podUpdateStart, pace: pastTheBound, byIssue: true,
			lost: []claim.Role{launching}, answered: []claim.Role{claim.RoleImplementer},
		},
		{
			name:     "the bound is read when the launch runs",
			members:  []podUpdateRole{heldAsk},
			resumeAt: podUpdateStart, pace: pastTheBound, bounded: true,
			lost: []claim.Role{claim.RoleImplementer, launching},
		},
		{
			name:     "two launches at once",
			members:  []podUpdateRole{answeredThenSuspended(claim.RoleImplementer)},
			resumeAt: podUpdateStart, alongside: claim.RoleReviewer,
			lost: []claim.Role{claim.RoleReviewer, launching}, answered: []claim.Role{claim.RoleImplementer},
		},
		{
			name:     "two answered launches at once",
			resumeAt: podUpdateStart, alongside: claim.RoleReviewer, launchedAnswered: true,
			answered: []claim.Role{launching, claim.RoleReviewer},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			launcher := releasedUnasked
			if tc.launchedAnswered {
				launcher = answeredThenSuspended
			}
			roles := append([]podUpdateRole{launcher(launching)}, tc.members...)
			launched := []claim.Role{launching}
			if tc.alongside != "" {
				roles = append(roles, launcher(tc.alongside))
				launched = append(launched, tc.alongside)
			}
			rig := newPodUpdateRigWith(t, podUpdateRigOptions{wakePace: tc.pace}, roles...)
			rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
			rig.clockAt(tc.resumeAt)

			if tc.alongside != "" {
				rig.launchAtOnce(launching, tc.alongside)
			} else {
				rig.intoRoundPod(launching)
				rig.handle(launching, rig.lookStart(launching))
			}
			if tc.pace != nil {
				rig.wantLaunchParked(launching, launchTurn)
				if tc.byIssue {
					rig.awaitIssueReplacement("while the launch waits for its turn")
				} else {
					rig.tick()
					rig.settleAll()
					if asked := rig.byIssueAsks(); len(asked) != 0 {
						t.Fatalf("the runtime was asked to replace the pod by issue %+v before the bound while a member holds its ask, want nothing", asked)
					}
				}
				rig.runParkedLaunch(launching, tc.resumeAt, launchTurn)
			}
			byIssue := len(rig.issueReplacements())

			var pods []string
			for _, role := range launched {
				c := rig.awaitClaim(role, "its launch to record its process", func(c supervise.Claim) bool { return c.Locator != nil })
				if pod := podOf(c.Locator); pod == "" || pod == podUpdatePod {
					t.Fatalf("the %s was launched into pod %q, want a pod other than the round's %s", role, pod, podUpdatePod)
				}
				pods = append(pods, podOf(c.Locator))
			}
			if len(pods) == 2 && pods[0] != pods[1] {
				t.Fatalf("the two launches came up in pods %v, want both in the one pod that replaced the round's", pods)
			}
			for _, role := range roles {
				rig.awaitSwept(role.role, "its round to end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
			}
			rig.tick()
			rig.tick()
			rig.settleAll()

			by := "atLaunch"
			if tc.byIssue {
				by = "byIssue"
			}
			wantRoundPodEnd(t, rig, by, tc.bounded, tc.lost, tc.answered...)
			if lines := loggedLines(t, rig.logs.String(), "supervise: the pod of an open update round is gone"); len(lines) != 0 {
				t.Errorf("the sweep ended the round as a pod that went without it %+v, want the replacement the round made", lines)
			}
			atLaunch := rig.rt.CallsOf("ReplaceRoundPodAtLaunch")
			if want := map[bool]int{true: 0, false: 1}[tc.byIssue]; len(atLaunch) != want {
				t.Errorf("a launch replaced the round's pod %d times %+v, want %d", len(atLaunch), atLaunch, want)
			}
			if calls := rig.replacements(); len(calls) != 0 {
				t.Errorf("ReplacePod called %+v, want no replacement through a process", calls)
			}
			if after := len(rig.issueReplacements()); after != byIssue {
				t.Errorf("the pod was replaced by issue %d times after the launch, want none: it would end the launch's first turn", after-byIssue)
			}
			for i, role := range launched {
				if launches := rig.launchesOf(role); len(launches) != 1 {
					t.Errorf("the %s was launched %d times, want once", role, len(launches))
				}
				if c := rig.claimOf(role); podOf(c.Locator) != pods[i] {
					t.Errorf("the %s records pod %q after the round's end, want the pod %s it was launched into", role, podOf(c.Locator), pods[i])
				}
			}
			if notices := rig.notices(); len(notices) != 0 {
				t.Errorf("the controller was told %+v of a round the replacement ended", notices)
			}
		})
	}
}

func (r *podUpdateRig) launchedIntoRoundPod(role claim.Role) {
	r.t.Helper()
	c := r.awaitClaim(role, "its launch to record its process", func(c supervise.Claim) bool { return c.Locator != nil })
	if pod := podOf(c.Locator); pod != podUpdatePod {
		r.t.Fatalf("the %s was launched into pod %q, want the round's own pod %s, which the round keeps", role, pod, podUpdatePod)
	}
	if launches := r.launchesOf(role); len(launches) != 1 {
		r.t.Fatalf("the %s was launched %d times, want once", role, len(launches))
	}
	if replaced := r.rt.CallsOf("ReplaceRoundPodAtLaunch"); len(replaced) != 0 {
		r.t.Fatalf("a launch replaced the round's pod %+v, which the round keeps", replaced)
	}
}

func (r *podUpdateRig) wantPodKept(waitsFor string) {
	r.t.Helper()
	r.tick()
	r.tick()
	r.settleAll()
	if calls := r.replacements(); len(calls) != 0 {
		r.t.Fatalf("ReplacePod called %+v before %s", calls, waitsFor)
	}
	if asked := r.byIssueAsks(); len(asked) != 0 {
		r.t.Fatalf("the runtime was asked to replace the pod by issue %+v before %s", asked, waitsFor)
	}
	if replaced := r.rt.CallsOf("ReplaceRoundPodAtLaunch"); len(replaced) != 0 {
		r.t.Fatalf("a launch replaced the round's pod %+v before %s", replaced, waitsFor)
	}
}

func (r *podUpdateRig) answersInATurn(role claim.Role) {
	r.t.Helper()
	r.handle(role, supervise.StreamTurnStart{Claim: r.tokens[role]})
	r.signal(role, "a1b2c3d")
}

func (r *podUpdateRig) launchedAgain(role claim.Role) {
	r.t.Helper()
	token := r.tokens[role]
	ended := r.claimOf(role).Locator
	if ended == nil || podOf(ended) != podUpdatePod {
		r.t.Fatalf("the %s records %+v, want a process in the round's pod to end with it", role, ended)
	}
	conn := fake.NewConn()
	r.conns.Register(token, conn)
	r.workers[role] = conn
	r.rt.ScriptResume(fake.SpawnResult{Locator: *podUpdateLocator(token, podUpdateIssue, podUpdateReplacementPod)})
	r.handle(role, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *ended, Kind: runtime.Gone, At: r.clock.Now(), Displaced: true,
	}})
	launches := r.launchesOf(role)
	if len(launches) != 2 {
		r.t.Fatalf("the %s was launched %d times, want twice: once into the kept pod and once after its replacement", role, len(launches))
	}
	if c := r.claimOf(role); podOf(c.Locator) != podUpdateReplacementPod {
		r.t.Fatalf("the %s's second launch came up at %+v, want the pod %s in the replaced one's place", role, c.Locator, podUpdateReplacementPod)
	}
}

// The pod of a round with no process in it is kept, and a launch goes into it, where the round
// keeps it for a reason dispatch://INFRA-4109 R7 names. Before the bound, a member the round waits
// for holds the round's ask and has not answered it: its process went while it held the ask, so
// its unpushed work may be on the disk. Before the bound too, a project's pause keeps the pod for a
// member it stopped, after the pause's hold has ended, while the wake pacing parks that member's
// held launch until its let-out. At any time, an operator's suspension holds the round
// (dispatch://INFRA-2981 R5), and a project's pause holds the pod (dispatch://INFRA-3759's
// decision 12). This guards against a launch that always replaces the pod first, which would
// delete that work; at the base, where every launch keeps a live issue pod, it may pass.
//
// Each case is a row of the state table of the plan. The launching member holds the ask itself:
// it is launched into the round's pod and asked nothing a second time. Another member holds the
// ask: the launching claim is launched into the round's pod and asked once it is ready. The member
// that holds the ask got a fresh session, which never saw the ask and never answers it, and its
// mark stays, so it is asked nothing a second time and the round keeps the pod until its bound. An
// operator's suspension holds a member, before the bound and past it, and the launching claim is
// asked. A project's pause holds the pod past the bound. A project's pause keeps the pod before
// the bound for a member it stopped and the round never asked: its hold ended, at the resume or at
// a role's ready, and the wake pacing parks that member's held launch until its let-out, which is
// still ahead. The member's own launch at that let-out keeps the pod too. In each, nothing
// replaces the pod before what the round waits for: the answers and the turns, the operator's
// resume, the bound for the fresh session, or, for the pause, the end of its hold or the let-out.
// Each claim launched into the kept pod is then launched a second time, which is what keeping the
// pod costs.
func TestALaunchUnderARoundWithNoProcessKeepsThePodForAMemberThatHoldsItsAsk(t *testing.T) {
	t.Parallel()
	t.Run("the launching member holds the ask", func(t *testing.T) {
		const holder = claim.RoleTester
		rig := newPodUpdateRig(t, podUpdateRole{role: holder, state: supervise.StateReady, session: true, inPod: true,
			contract: api.DaemonAPIVersion(), round: podUpdateRound, reasons: podUpdateDrift})
		rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)

		ended := rig.claimOf(holder).Locator
		rig.intoRoundPod(holder)
		rig.handle(holder, supervise.RuntimeObservation{Observation: runtime.Observation{
			Locator: *ended, Kind: runtime.Gone, At: rig.clock.Now(), Detail: "the process ended",
		}})
		rig.launchedIntoRoundPod(holder)
		rig.registerInto(holder, podUpdatePod)

		rig.wantPodKept("its answer")
		rig.runLane()
		if asked := rig.askedOf(holder); asked != 0 {
			t.Fatalf("the %s was asked %d times more, want no second ask: its session holds the round's ask", holder, asked)
		}
		if c := rig.claimOf(holder); c.UpdateTaskedAt == nil || !c.UpdateTaskedAt.Equal(podUpdateStart) {
			t.Fatalf("the %s's ask mark is %v, want the ask that reached it at %s", holder, c.UpdateTaskedAt, podUpdateStart)
		}

		rig.answersInATurn(holder)
		rig.wantPodKept("its turn ends")
		rig.handle(holder, supervise.StreamTurnEnd{Claim: rig.tokens[holder]})
		rig.awaitReplacement(1, "after its answer and its turn")
		rig.launchedAgain(holder)
	})

	t.Run("another member holds the ask", func(t *testing.T) {
		const launching, holder = claim.RoleTester, claim.RoleImplementer
		rig := newPodUpdateRig(t, releasedUnasked(launching),
			podlessMember(holder, supervise.StateLaunchUncertain, "", false))
		rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)

		rig.intoRoundPod(launching)
		rig.handle(launching, rig.lookStart(launching))
		rig.launchedIntoRoundPod(launching)
		rig.registerInto(launching, podUpdatePod)
		rig.awaitAsked(launching, podUpdateRound)
		rig.wantPodKept("the answers")

		if m, ok := rig.sup.Machine(rig.tokens[holder]); !ok {
			t.Fatalf("the %s is not supervised", holder)
		} else if _, err := m.ReleaseUncertainLaunch(rig.ctx); err != nil {
			t.Fatalf("release the %s's unfinished launch: %v", holder, err)
		}
		rig.intoRoundPod(holder)
		rig.handle(holder, supervise.RequestSpawn{Claim: rig.tokens[holder]})
		rig.launchedIntoRoundPod(holder)
		rig.registerInto(holder, podUpdatePod)
		rig.answersInATurn(launching)
		rig.wantPodKept(fmt.Sprintf("the %s's answer", holder))
		rig.handle(launching, supervise.StreamTurnEnd{Claim: rig.tokens[launching]})
		rig.answersInATurn(holder)
		rig.wantPodKept(fmt.Sprintf("the %s's turn ends", holder))
		rig.handle(holder, supervise.StreamTurnEnd{Claim: rig.tokens[holder]})
		rig.awaitReplacement(1, "after both answers and their turns")
		rig.launchedAgain(launching)
		rig.launchedAgain(holder)
	})

	t.Run("a fresh session never answers", func(t *testing.T) {
		const holder, fresh = claim.RoleTester, "ses_tester_fresh"
		rig := newPodUpdateRig(t, podUpdateRole{role: holder, state: supervise.StateReady, session: true, inPod: true,
			contract: api.DaemonAPIVersion(), round: podUpdateRound, reasons: podUpdateDrift})
		rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
		token := rig.tokens[holder]
		recorded := rig.claimOf(holder).Session

		rig.handle(holder, supervise.RequestSuspend{Claim: token, Reason: "fresh session", By: supervise.SuspendedByOperator, NeverHold: true})
		rig.awaitClaim(holder, "the fresh session's suspension to let its process go",
			func(c supervise.Claim) bool { return c.State == supervise.StateSuspended && c.Locator == nil })
		rig.handle(holder, supervise.RequestForgetSession{Claim: token, Session: recorded, By: supervise.SuspendedByOperator})
		conn := fake.NewConn()
		rig.conns.Register(token, conn)
		rig.workers[holder] = conn
		rig.rt.ScriptSpawn(fake.SpawnResult{Locator: *podUpdateLocator(token, podUpdateIssue, podUpdatePod)})
		rig.handle(holder, supervise.RequestResume{Claim: token, By: supervise.SuspendedByOperator})
		rig.launchedIntoRoundPod(holder)
		generation := rig.claimOf(holder).Generation
		for _, ev := range []supervise.Event{
			supervise.StreamHello{Claim: token, Generation: generation},
			supervise.RequestRegister{Claim: token, Generation: generation, Session: fresh,
				SessionFile: "/sessions/tester-fresh.jsonl", CapabilityHash: []byte(holder), PluginContract: api.DaemonAPIVersion()},
			supervise.RequestReady{Claim: token, Generation: generation, Session: fresh},
		} {
			rig.handle(holder, ev)
		}
		if c := rig.claimOf(holder); c.State != supervise.StateReady || c.Session != fresh || c.UpdateTaskedAt == nil {
			t.Fatalf("the %s after its fresh session is %s in session %q asked at %v, want it ready in its new session with its ask mark",
				holder, c.State, c.Session, c.UpdateTaskedAt)
		}

		rig.wantPodKept("the bound")
		rig.clockAt(podUpdateBound.Add(-time.Minute))
		rig.wantPodKept("the bound")
		rig.runLane()
		if asked := rig.askedOf(holder); asked != 0 {
			t.Fatalf("the %s was asked %d times more, want no second ask: its mark stays across the fresh session", holder, asked)
		}

		rig.clockAt(podUpdateBound)
		rig.awaitReplacement(1, "at the bound")
		if bound := loggedLines(t, rig.logs.String(), podUpdateBoundLine); len(bound) != 1 {
			t.Errorf("the replacement was logged at the bound %d times, want once: %+v", len(bound), bound)
		}
		rig.launchedAgain(holder)
	})

	t.Run("an operator's hold, before and past the bound", func(t *testing.T) {
		const launching, held = claim.RoleTester, claim.RoleImplementer
		for _, tc := range []struct {
			name string
			at   time.Time
		}{
			{name: "before the bound", at: podUpdateStart},
			{name: "past the bound", at: podUpdateBound.Add(time.Hour)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rig := newPodUpdateRig(t, releasedUnasked(launching),
					podlessMember(held, supervise.StateSuspended, supervise.SuspendedByOperator, false))
				rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
				rig.clockAt(tc.at)

				rig.intoRoundPod(launching)
				rig.handle(launching, rig.lookStart(launching))
				rig.launchedIntoRoundPod(launching)
				rig.registerInto(launching, podUpdatePod)
				rig.awaitAsked(launching, podUpdateRound)
				rig.wantPodKept("the operator's resume")

				rig.intoRoundPod(held)
				rig.handle(held, supervise.RequestResume{Claim: rig.tokens[held], By: supervise.SuspendedByOperator})
				if c := rig.awaitClaim(held, "its launch to record its process", func(c supervise.Claim) bool { return c.Locator != nil }); podOf(c.Locator) != podUpdatePod {
					t.Fatalf("the operator's resume launched the %s into pod %q, want the round's pod %s", held, podOf(c.Locator), podUpdatePod)
				}
				rig.registerInto(held, podUpdatePod)
				rig.answersInATurn(launching)
				if tc.at.Before(podUpdateBound) {
					rig.wantPodKept(fmt.Sprintf("the %s's answer", held))
				}
				rig.handle(launching, supervise.StreamTurnEnd{Claim: rig.tokens[launching]})
				rig.answersInATurn(held)
				if tc.at.Before(podUpdateBound) {
					rig.wantPodKept(fmt.Sprintf("the %s's turn ends", held))
				}
				rig.handle(held, supervise.StreamTurnEnd{Claim: rig.tokens[held]})
				rig.awaitReplacement(1, "after the operator's resume, the answers and the turns")
				rig.launchedAgain(launching)
				rig.launchedAgain(held)
			})
		}
	})

	t.Run("the project's pause holds the pod", func(t *testing.T) {
		const launching = claim.RoleTester
		rig := newPodUpdateRig(t, releasedUnasked(launching),
			answeredThenSuspended(claim.RoleImplementer))
		rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
		heldAt := podUpdateBound.Add(30 * time.Minute)
		holdLegionPod(t, rig.st, openLegionPause(t, rig.pool, heldAt), podUpdateIssue, heldAt)
		rig.clockAt(podUpdateBound.Add(time.Hour))

		rig.intoRoundPod(launching)
		rig.handle(launching, rig.lookStart(launching))
		rig.launchedIntoRoundPod(launching)
		rig.registerInto(launching, podUpdatePod)
		rig.wantPodKept("the pause's hold ends")
	})

	t.Run("the project's pause keeps the pod for a member it stopped", func(t *testing.T) {
		const launching = claim.RoleTester
		pauseKeepsThePod(t, func(t *testing.T, rig *podUpdateRig) {
			rig.parkPauseHeldLaunch(pauseStoppedRole, pauseLetOut)
			rig.intoRoundPod(launching)
			rig.handle(launching, supervise.RequestResume{Claim: rig.tokens[launching], By: supervise.SuspendedByOperator})
			rig.launchedIntoRoundPod(launching)
			rig.wantLaunchKeptForOwed(launching, pauseStoppedRole)
			rig.registerInto(launching, podUpdatePod)
			rig.wantPodKept(heldLaunchLetOut(pauseStoppedRole))
		})
	})

	t.Run("the launch a project's pause held keeps the pod the pause kept", func(t *testing.T) {
		pauseKeepsThePod(t, func(t *testing.T, rig *podUpdateRig) {
			rig.parkedLaunchKeepsThePod(pauseStoppedRole, pauseLetOut)

			rig.intoRoundPod(pauseStoppedRole)
			rig.runParkedLaunch(pauseStoppedRole, podUpdateStart, pauseLetOut)
			rig.launchedIntoRoundPod(pauseStoppedRole)
			rig.wantLaunchKeptForOwed(pauseStoppedRole, pauseStoppedRole)
			rig.registerInto(pauseStoppedRole, podUpdatePod)
			rig.wantPodKept(fmt.Sprintf("the %s's answer", pauseStoppedRole))
		})
	})
}
