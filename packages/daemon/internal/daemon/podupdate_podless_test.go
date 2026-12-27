package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const podlessKeptLine = "supervise: the pod of this update round is kept now the sweep has reached its replacement by issue; nothing was replaced and the round stays open"

func podlessMember(role claim.Role, state supervise.ClaimState, answered bool) podUpdateRole {
	member := queuedRole(role)
	member.state = state
	member.round, member.reasons, member.signalled = podUpdateRound, podUpdateDrift, answered
	return member
}

func answeredThenSuspended(role claim.Role) podUpdateRole {
	return podlessMember(role, supervise.StateQueued, true)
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

func TestAPodlessRoundIsReplacedByIssueOnceNothingHoldsIt(t *testing.T) {
	t.Parallel()
	heldAsk := podlessMember(claim.RoleImplementer, supervise.StateLaunching, false)
	for _, tc := range []struct {
		name              string
		roles             []podUpdateRole
		at                time.Time
		replaced, bounded bool
		lost, answered    []claim.Role
	}{
		{
			name: "before the bound with every member answered or passed over",
			roles: []podUpdateRole{answeredThenSuspended(claim.RoleTester),
				podlessMember(claim.RoleReviewer, supervise.StateQueued, false)},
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
			name: "a member suspended after its ask holds nothing",
			roles: []podUpdateRole{podlessMember(claim.RoleImplementer, supervise.StateQueued, false),
				answeredThenSuspended(claim.RoleTester)},
			at: podUpdateStart, replaced: true,
			lost: []claim.Role{claim.RoleImplementer}, answered: []claim.Role{claim.RoleTester},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newPodUpdateRig(t, tc.roles...)
			rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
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
				if notices := rig.notices(); len(notices) != 0 {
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
}

func TestTheByIssueReplacementWaitsForAMachineInADecision(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, podUpdateRole{role: claim.RoleImplementer, state: supervise.StateQueued, session: true,
		contract: api.DaemonAPIVersion(), round: podUpdateRound, reasons: podUpdateDrift, unasked: true})
	rig.drifts(podUpdateDrift)
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)

	token := rig.tokens[claim.RoleImplementer]
	holding, let := rig.holdNextResume(claim.RoleImplementer, podUpdatePod)
	rig.sup.post(token, supervise.RequestSpawn{Claim: token, Exempt: true})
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
	decided, ops := rig.decisions(), rig.operations()
	if len(decided) != 1 || decided[0]["atLaunch"] != true || decided[0]["pod"] != podUpdatePod || decided[0]["decidedAt"] == nil ||
		decided[0]["effectiveBound"] != podUpdateBound.Format(time.RFC3339Nano) {
		t.Fatalf("the launch's decision was logged as %+v, want one line of a launch over pod %s with the round's bound %s", decided, podUpdatePod, podUpdateBound)
	}
	if len(ops) != 1 || ops[0]["atLaunch"] != true || ops[0]["outcome"] != "completed" || ops[0]["operation"] == "" ||
		ops[0]["startedAt"] != decided[0]["decidedAt"] || ops[0]["seconds"] == nil {
		t.Fatalf("the launch's replacement was logged as %+v, want one completed operation timed from its decision", ops)
	}
}

func replacementOver(by roundReplacer) podReplacement {
	return podReplacement{issue: podUpdateIssue, round: podUpdateRound, pod: podUpdatePod, reasons: recordedReasons(podUpdateDrift), by: by}
}

func TestPastTheBoundABusyMachineDelaysNoReplacementByIssue(t *testing.T) {
	t.Parallel()
	const role = claim.RoleImplementer
	rig := newPodUpdateRig(t, podlessMember(role, supervise.StateQueued, false), answeredThenSuspended(claim.RoleTester))
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rig.settleAll()
	rig.clockAt(podUpdateBound)
	c := rig.claimOf(role)
	m, _ := rig.sup.Machine(c.Token)
	locks := holdClaimRows(t, rig.pool.Config(), c.Token)
	letGo := sync.OnceFunc(func() {
		for _, lock := range locks {
			_ = lock.tx.Rollback(context.Background())
		}
	})
	answered, replaced := make(chan error, 1), make(chan struct{})
	go func() {
		answered <- m.Handle(pg.Worker(rig.ctx, pg.ClassSupervise), supervise.PodUpdateSignalled{Claim: c.Token, Generation: c.Generation, Session: c.Session, Round: podUpdateRound, Head: "a1b2c3d"})
	}()
	testwait.Eventually(t, "the implementer's machine to stay in the write of its answer", func() bool { return m.Deciding() != nil })
	go func() {
		defer close(replaced)
		rig.s.makePodReplacement(pg.Worker(rig.ctx, pg.ClassSupervise), replacementOver(viaIssue))
	}()
	t.Cleanup(func() { letGo(); <-replaced })
	testwait.Eventually(t, "the pod to be replaced by issue while that machine stays busy", func() bool { return len(rig.issueReplacements()) == 1 })
	if m.Deciding() == nil {
		t.Fatal("the implementer's machine ended its decision before the replacement: the premise of this test")
	}
	if lines := rig.decisions(); len(lines) != 1 || lines[0]["effectiveBound"] != podUpdateBound.Format(time.RFC3339Nano) {
		t.Fatalf("the round's decisions = %+v, want one at its bound %s", lines, podUpdateBound)
	}
	letGo()
	testwait.Receive(t, "the implementer's answer to end", answered)
}

func TestPastTheBoundALaunchInADecisionIsNotReplacedUnderItsRole(t *testing.T) {
	t.Parallel()
	const role = claim.RoleImplementer
	rig := newPodUpdateRig(t, podUpdateRole{role: role, state: supervise.StateQueued, session: true,
		contract: api.DaemonAPIVersion(), round: podUpdateRound, reasons: podUpdateDrift, unasked: true})
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rig.settleAll()
	rig.clockAt(podUpdateBound)
	holding, let := rig.holdNextResume(role, podUpdatePod)
	rig.sup.post(rig.tokens[role], rig.lookStart(role))
	testwait.Receive(t, "the implementer's launch to reach the runtime", holding)

	rig.s.makePodReplacement(rig.ctx, replacementOver(viaIssue))
	if lines := rig.decisions(); len(lines) != 1 {
		t.Fatalf("the round's decisions = %+v, want one: a busy machine holds no decision past the bound", lines)
	}
	if calls := rig.issueReplacements(); len(calls) != 0 {
		t.Fatalf("the pod was replaced by issue %+v under a launch into it, want the replacement refused", calls)
	}
	ops := rig.operations()
	if len(ops) != 1 || ops[0]["outcome"] != "refused" || !strings.Contains(fmt.Sprint(ops[0]["error"]), "is in a decision") {
		t.Fatalf("the replacement's operation = %+v, want one refused because the launch is in a decision", ops)
	}
	let()
}

func TestAReplacementWhoseRouteChangedAsksForAWalk(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		role podUpdateRole
		by   roundReplacer
	}{
		{"the last process in the pod ended", podlessMember(claim.RoleImplementer, supervise.StateQueued, false), viaProcess},
		{"a process started in the pod", onRecord(readyWorker(claim.RoleImplementer)), viaIssue},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pause := &orderPause{}
			rig := newPodUpdateRigWith(t, podUpdateRigOptions{paused: pause.Paused}, tc.role)
			rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
			rig.settleAll()
			rig.clockAt(podUpdateBound)
			pause.id.Store(1)
			if rig.s.makePodReplacement(rig.ctx, replacementOver(tc.by)) {
				t.Fatal("the operation asked for a walk while the project is paused, which would walk without a pause")
			}
			pause.id.Store(0)
			if !rig.s.makePodReplacement(rig.ctx, replacementOver(tc.by)) {
				t.Fatal("the operation left the round to the next periodic walk, want a walk at once, which takes the other route")
			}
			if lines := rig.decisions(); len(lines) != 0 {
				t.Fatalf("the operation decided on a route that no longer holds: %+v", lines)
			}
		})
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
			sibling := podlessMember(role, supervise.StateQueued, false)
			sibling.agent = claim.RoleTester
			if tc.inPod {
				sibling.state, sibling.inPod = supervise.StateReady, true
			}
			rig := newPodUpdateRig(t, caller, sibling)
			rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
			callerToken := mustClaimToken(t, podUpdateIssue, role)
			siblingToken := mustClaimToken(t, podUpdateIssue, sibling.agent)
			label := string(role) + " " + string(siblingToken)

			if tc.inPod {
				err := rig.s.issuePodKept(rig.snapshot(), podUpdateRound, roundClock{now: podUpdateStart})
				want := fmt.Sprintf("%s: the claim %s records a process in the pod or its launch waits on it", errReplacementNotDue, label)
				if err == nil || err.Error() != want {
					t.Errorf("replacement by issue refusal = %v, want %q", err, want)
				}
			} else {
				rig.s.launchRecord(podUpdateIssue, podUpdateRound, func(at *launchRound) { at.kept[siblingToken] = true })
				reached, release := rig.holdNextResume(role, podUpdatePod)
				defer release()
				rig.sup.post(siblingToken, supervise.RequestSpawn{Claim: siblingToken, Exempt: true})
				testwait.Receive(t, "the sibling's kept launch to reach the runtime", reached)
			}

			if replaced, err := rig.s.roundPodEndsAtLaunch(rig.ctx, callerToken, podUpdatePod, roundTestRepository); err != nil || replaced {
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
	member := podlessMember(role, supervise.StateQueued, false)
	member.unasked = true
	return member
}

func pacedUntil(letOut time.Time) func(supervise.Clock) supervise.WakePace {
	return func(clock supervise.Clock) supervise.WakePace { return parkedFor(clock, letOut.Sub(clock.Now())) }
}

func (r *podUpdateRig) heldStart(role claim.Role) {
	r.t.Helper()
	r.handle(role, supervise.RequestSpawn{Claim: r.tokens[role]})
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
	r.clockAt(letOut)
	if fired := r.clock.fire(letOut.Sub(parkedAt)); fired != 1 {
		r.t.Fatalf("the wake pacing ran %d launches at its turn, want the %s's one", fired, role)
	}
}

func (r *podUpdateRig) lookStart(role claim.Role) supervise.RequestSpawn {
	return supervise.RequestSpawn{Claim: r.tokens[role]}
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

func TestALaunchUnderARoundWithNoProcessIsLaunchedOnce(t *testing.T) {
	t.Parallel()
	const launching = claim.RoleTester
	var (
		releasedAfterItsAsk = podlessMember(claim.RoleReviewer, supervise.StateQueued, false)
		heldAsk             = podlessMember(claim.RoleImplementer, supervise.StateLaunching, false)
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
			podlessMember(holder, supervise.StateLaunching, false))
		rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)

		rig.intoRoundPod(launching)
		rig.handle(launching, rig.lookStart(launching))
		rig.launchedIntoRoundPod(launching)
		rig.registerInto(launching, podUpdatePod)
		rig.awaitAsked(launching, podUpdateRound)
		rig.wantPodKept("the answers")

		if m, ok := rig.sup.Machine(rig.tokens[holder]); !ok {
			t.Fatalf("the %s is not supervised", holder)
		} else if _, err := m.ReleaseUnfinishedLaunch(rig.ctx); err != nil {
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

		conn := fake.NewConn()
		rig.conns.Register(token, conn)
		rig.workers[holder] = conn
		rig.rt.ScriptSpawn(fake.SpawnResult{Locator: *podUpdateLocator(token, podUpdateIssue, podUpdatePod)})
		rig.handle(holder, supervise.RequestFreshSession{Claim: token, By: supervise.AskedByOperator})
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

}
