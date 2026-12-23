package daemon

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	roundChangeHead = "5b7d9f1a3c5e7a9b1d3f5a7c9e1b3d5f7a9c1e3b"
	roundHeldTask   = "outbox:41"
	roundSweeps     = 3
)

var (
	roundUnpushed = runtime.WorkspaceWork{Head: passedOverHead, Commits: []string{passedOverCommit}, Count: 1}
	roundClean    = runtime.WorkspaceWork{Head: passedOverHead}
	roundChanged  = runtime.WorkspaceWork{Head: roundChangeHead, Changed: true}
	errRoundRead  = errors.New("no process of the pod reads a workspace")
)

func (r *podUpdateRig) workspaceReads() int {
	return len(r.rt.CallsOf("WorkspaceWork")) + len(r.rt.CallsOf("PodWorkspaceWork"))
}

func (r *podUpdateRig) architectNotices(kind record.NoticeKind) []record.Notice {
	r.t.Helper()
	var notices []record.Notice
	for _, row := range r.rows(record.OutboxKindNotice) {
		var notice record.Notice
		if err := json.Unmarshal(row.Payload, &notice); err != nil {
			r.t.Fatalf("decode notice %d: %v", row.ID, err)
		}
		if notice.Kind == kind && notice.Role == claim.RoleArchitect {
			notices = append(notices, notice)
		}
	}
	return notices
}

func (r *podUpdateRig) roleMessagesTo(role claim.Role) []string {
	r.t.Helper()
	var bodies []string
	for _, row := range r.rows(record.OutboxKindRoleMessage) {
		var message record.RoleMessage
		if err := json.Unmarshal(row.Payload, &message); err != nil {
			r.t.Fatalf("decode role message %d: %v", row.ID, err)
		}
		if message.Role == string(r.tokens[role]) {
			bodies = append(bodies, message.Body)
		}
	}
	return bodies
}

func (r *podUpdateRig) keptReason() (string, string) {
	r.t.Helper()
	var reason, pod string
	err := r.pool.QueryRow(r.ctx, "select reason, pod_uid from idle_release_declines where issue = $1", podUpdateIssue).Scan(&reason, &pod)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		r.t.Fatalf("read the decline row of %s: %v", podUpdateIssue, err)
	}
	return reason, pod
}

func (r *podUpdateRig) answerRound(drift string, answering ...claim.Role) {
	r.t.Helper()
	r.answerRoundOver(breaking(drift), answering...)
}

func (r *podUpdateRig) answerControllersRound(answering ...claim.Role) {
	r.t.Helper()
	newPodUpdateRoute(r.t, r.s, r.sup, quietLogger()).answered(podUpdateIssue, requestedRound)
	r.answerAskedRound(answering...)
}

func controllers(role podUpdateRole) podUpdateRole {
	role.reasons = requestedPodUpdateReasons
	return role
}

func (r *podUpdateRig) roundEndsKept(what string, members ...claim.Role) {
	r.t.Helper()
	for _, role := range members {
		r.awaitSwept(role, "the round to end "+what, func(c supervise.Claim) bool { return c.UpdateRound == "" })
	}
	if calls := r.replacements(); len(calls) != 0 {
		r.t.Fatalf("the pod was replaced through a process %+v %s, want no replacement", calls, what)
	}
	if asked := r.byIssueAsks(); len(asked) != 0 {
		r.t.Fatalf("the pod was replaced by issue %+v %s, want no replacement", asked, what)
	}
}

func (r *podUpdateRig) noRoundOver(what string, roles ...claim.Role) {
	r.t.Helper()
	asks := len(r.rows(record.OutboxKindUpdateAsk))
	for range roundSweeps {
		r.tick()
	}
	r.settleAll()
	for _, role := range roles {
		if c := r.claimOf(role); c.UpdateRound != "" {
			r.t.Fatalf("the %s records round %q %s, want no round over the kept pod", role, c.UpdateRound, what)
		}
	}
	if after := len(r.rows(record.OutboxKindUpdateAsk)); after != asks {
		r.t.Fatalf("the sweeps queued %d update asks %s, want none", after-asks, what)
	}
	if calls := r.replacements(); len(calls) != 0 {
		r.t.Fatalf("the pod was replaced %+v %s, want no replacement", calls, what)
	}
}

func (r *podUpdateRig) turn(role claim.Role, during func()) {
	r.t.Helper()
	r.clock.advance(time.Minute)
	r.envoyTurn(role)
	if during != nil {
		during()
	}
	r.handle(role, supervise.StreamTurnEnd{Claim: r.tokens[role]})
}

// An update round over a pod whose workspace holds one commit that origin does not hold, in a
// round that does not break the pod (the controller's), replaces nothing. Each case is one of the
// round's replacements, and each control is the same round over a workspace that holds nothing
// origin lacks, which replaces the pod at its sweep.
func TestAnUpdateRoundKeepsAPodWhoseDiskHoldsUnpushedWork(t *testing.T) {
	t.Parallel()

	t.Run("through a process", func(t *testing.T) {
		t.Parallel()
		parked := podUpdateRole{role: claim.RoleImplementer, state: supervise.StateSuspended, contract: api.DaemonAPIVersion(),
			suspendedBy: supervise.SuspendedByReleased}
		failed := podUpdateRole{role: claim.RoleTester, state: supervise.StateFailed, session: true, contract: api.DaemonAPIVersion()}
		rig := newPodUpdateRigWith(t, podUpdateRigOptions{wakePace: pacedUntil(podUpdateBound.Add(time.Hour))},
			readyWorker(claim.RoleArchitect), readyWorker(claim.RoleReviewer), failed, parked)
		rig.heldStart(claim.RoleImplementer)
		rig.wantLaunchParked(claim.RoleImplementer, podUpdateBound.Add(time.Hour))
		rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundUnpushed)
		live := []claim.Role{claim.RoleArchitect, claim.RoleReviewer}

		rig.answerControllersRound(live...)
		rig.handle(claim.RoleArchitect, supervise.RequestDeliver{Claim: rig.tokens[claim.RoleArchitect], ID: roundHeldTask,
			Task: "Carry the design on.", Generation: 1})
		rig.settle(claim.RoleArchitect)
		if sent := promptsOf(rig.workers[claim.RoleArchitect], roundHeldTask); len(sent) != 0 {
			t.Fatalf("the architect was sent %+v while it stood answered in the round, want the task held", sent)
		}

		rig.roundEndsKept("over a workspace that holds an unpushed commit", live...)
		if reads := rig.workspaceReads(); reads != 1 {
			t.Fatalf("the round read the workspace %d times, want once before its replacement", reads)
		}
		rig.settle(claim.RoleArchitect)
		if sent := promptsOf(rig.workers[claim.RoleArchitect], roundHeldTask); len(sent) == 0 {
			t.Fatalf("the architect was sent %+v once the round ended, want the task the round held", rig.workers[claim.RoleArchitect].Prompts())
		}
		if reason, pod := rig.keptReason(); reason != pods.DeclineUnpushedWork || pod != podUpdatePod {
			t.Fatalf("the decline row reads %q of pod %q, want unpushed_work of the round's pod %s", reason, pod, podUpdatePod)
		}
		told := rig.architectNotices(record.WorkspaceKeptNotice)
		if len(told) != 1 || !strings.Contains(told[0].Reason, passedOverCommit) || !strings.Contains(told[0].Reason, string(supervise.StateFailed)) {
			t.Fatalf("the architect was told %+v, want one workspace-kept notice naming the commit %s and the failed tester", told, passedOverCommit)
		}
		if messages := rig.roleMessagesTo(claim.RoleImplementer); len(messages) != 0 {
			t.Fatalf("the implementer was told %q, want nothing: it runs no process in the pod", messages)
		}

		rig.clock.advance(time.Minute)
		rig.envoyTurn(claim.RoleArchitect)
		rig.endTurn(claim.RoleArchitect, roundHeldTask)
		rig.noRoundOver("after the held task's turn, with the commit still unpushed", live...)
		if told := rig.architectNotices(record.WorkspaceKeptNotice); len(told) != 1 {
			t.Fatalf("the architect was told %d times, want once", len(told))
		}

		rig.turn(claim.RoleArchitect, func() { rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundClean) })
		rig.answerControllersRound(live...)
		rig.awaitReplacement(1, "once the commit was pushed and the next round answered")
	})

	t.Run("past the bound over a turn", func(t *testing.T) {
		t.Parallel()
		rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
		rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundChanged)
		newPodUpdateRoute(t, rig.s, rig.sup, quietLogger()).answered(podUpdateIssue, requestedRound)
		rig.tick()
		rig.awaitAsked(claim.RoleImplementer, podUpdateRound)
		rig.awaitAsked(claim.RoleTester, podUpdateRound)
		rig.signal(claim.RoleTester, "a1b2c3d")
		rig.envoyTurn(claim.RoleImplementer)
		rig.clockAt(podUpdateBound)

		rig.roundEndsKept("at the bound over a turn whose working copy holds a change", claim.RoleImplementer, claim.RoleTester)
		if c := rig.claimOf(claim.RoleImplementer); c.State != supervise.StateWorking || podOf(c.Locator) != podUpdatePod {
			t.Fatalf("the implementer is %s in pod %q, want its turn running on in pod %s", c.State, podOf(c.Locator), podUpdatePod)
		}
		told := rig.roleMessagesTo(claim.RoleImplementer)
		if len(told) != 1 || !strings.Contains(told[0], roundChangeHead) {
			t.Fatalf("the implementer was told %q, want one message naming the change on %s", told, roundChangeHead)
		}
		rig.noRoundOver("while the turn runs on", claim.RoleImplementer, claim.RoleTester)
		if told := rig.roleMessagesTo(claim.RoleImplementer); len(told) != 1 {
			t.Fatalf("the implementer was told %d times, want once", len(told))
		}
		if notices := rig.architectNotices(record.WorkspaceKeptNotice); len(notices) != 0 {
			t.Fatalf("the architect was told %+v, want nothing: the open phase's worker is live", notices)
		}
	})

	t.Run("by issue", func(t *testing.T) {
		t.Parallel()
		rig := newPodUpdateRig(t, controllers(answeredThenSuspended(claim.RoleTester)),
			controllers(podlessMember(claim.RoleReviewer, supervise.StateSuspended, supervise.SuspendedByReleased, false)))
		rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
		rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundUnpushed)

		rig.roundEndsKept("by issue over a workspace that holds an unpushed commit", claim.RoleTester, claim.RoleReviewer)
		if reads := rig.rt.CallsOf("PodWorkspaceWork"); len(reads) != 1 || reads[0].Issue != podUpdateIssue {
			t.Fatalf("the pod's launcher was asked to read %+v, want the issue's workspace once", reads)
		}
		told := rig.architectNotices(record.WorkspaceKeptNotice)
		if len(told) != 1 || !strings.Contains(told[0].Reason, passedOverCommit) {
			t.Fatalf("the architect was told %+v, want one workspace-kept notice naming the commit %s", told, passedOverCommit)
		}
		for range roundSweeps {
			rig.tick()
		}
		if asked := rig.byIssueAsks(); len(asked) != 0 {
			t.Fatalf("the pod was replaced by issue %+v after the round ended, want it kept", asked)
		}
	})

	t.Run("at the launch", func(t *testing.T) {
		t.Parallel()
		const launching = claim.RoleTester
		rig := newPodUpdateRig(t, controllers(releasedUnasked(launching)), controllers(answeredThenSuspended(claim.RoleImplementer)),
			controllers(podlessMember(claim.RoleReviewer, supervise.StateSuspended, supervise.SuspendedByReleased, false)))
		rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
		rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundUnpushed)

		rig.intoRoundPod(launching)
		rig.handle(launching, rig.lookStart(launching))
		c := rig.awaitClaim(launching, "its launch to record its process", func(c supervise.Claim) bool { return c.Locator != nil })
		if pod := podOf(c.Locator); pod != podUpdatePod {
			t.Fatalf("the %s was launched into pod %q, want the round's pod %s, which its launch keeps", launching, pod, podUpdatePod)
		}
		if replaced := rig.rt.CallsOf("ReplaceRoundPodAtLaunch"); len(replaced) != 0 {
			t.Fatalf("the launch replaced the round's pod %+v, want it kept", replaced)
		}
		if launches := rig.launchesOf(launching); len(launches) != 1 {
			t.Fatalf("the %s was launched %d times, want once", launching, len(launches))
		}
		if reads := rig.rt.CallsOf("PodWorkspaceWork"); len(reads) != 1 {
			t.Fatalf("the pod's launcher was asked to read %d times, want once before the launch decided", len(reads))
		}
		rig.roundEndsKept("at the launch over a workspace that holds an unpushed commit", launching, claim.RoleImplementer, claim.RoleReviewer)
		told := rig.architectNotices(record.WorkspaceKeptNotice)
		if len(told) != 1 || !strings.Contains(told[0].Reason, passedOverCommit) {
			t.Fatalf("the architect was told %+v, want one workspace-kept notice naming the commit %s", told, passedOverCommit)
		}
	})

	t.Run("a read that cannot be made", func(t *testing.T) {
		t.Parallel()
		rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
		rig.rt.FailWorkspaceWork(podUpdateIssue, errRoundRead)
		rig.answerControllersRound(claim.RoleImplementer, claim.RoleTester)

		rig.roundEndsKept("over a read that cannot be made", claim.RoleImplementer, claim.RoleTester)
		if reason, pod := rig.keptReason(); reason != pods.DeclineWorkspaceUnread || pod != podUpdatePod {
			t.Fatalf("the decline row reads %q of pod %q, want workspace_unread of the round's pod %s", reason, pod, podUpdatePod)
		}
		rig.noRoundOver("while the read cannot be made", claim.RoleImplementer, claim.RoleTester)

		rig.rt.FailWorkspaceWork(podUpdateIssue, nil)
		rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundClean)
		rig.turn(claim.RoleTester, nil)
		rig.answerControllersRound(claim.RoleImplementer, claim.RoleTester)
		rig.awaitReplacement(1, "once the read could be made and found nothing")
	})

	t.Run("a turn after the read", func(t *testing.T) {
		t.Parallel()
		rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
		rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundClean)
		rig.drifts(podUpdateDrift)
		rig.tick()
		rig.awaitAsked(claim.RoleImplementer, podUpdateRound)
		rig.awaitAsked(claim.RoleTester, podUpdateRound)
		rig.signal(claim.RoleTester, "a1b2c3d")
		rig.settleAll()
		rig.clockAt(podUpdateBound)
		var turned bool
		rig.rt.HoldReplacePod(func() {
			if turned {
				return
			}
			turned = true
			rig.clock.advance(time.Second)
			rig.envoyTurn(claim.RoleTester)
		})

		rig.tick()
		if !turned {
			t.Fatal("the sweep past the bound asked for no replacement, so this case proves nothing")
		}
		if calls := rig.replacements(); len(calls) != 0 {
			t.Fatalf("the pod was replaced %+v over a turn that started after the read, want the last word to refuse", calls)
		}
		if refused := rig.notDue(); len(refused) != 1 {
			t.Fatalf("the last word refused %d replacements, want the one", len(refused))
		}
	})

	t.Run("a kept volume past the bound over a turn", func(t *testing.T) {
		t.Parallel()
		rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
		rig.rt.ScriptKeptVolume(podUpdateIssue, podUpdateStart.Add(-time.Hour))
		rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundChanged)
		newPodUpdateRoute(t, rig.s, rig.sup, quietLogger()).answered(podUpdateIssue, requestedRound)
		rig.tick()
		rig.awaitAsked(claim.RoleImplementer, podUpdateRound)
		rig.awaitAsked(claim.RoleTester, podUpdateRound)
		rig.signal(claim.RoleTester, "a1b2c3d")
		rig.envoyTurn(claim.RoleImplementer)
		rig.clockAt(podUpdateBound)

		rig.roundEndsKept("at the bound over a turn whose working copy holds a change, on a kept volume", claim.RoleImplementer, claim.RoleTester)
		if c := rig.claimOf(claim.RoleImplementer); c.State != supervise.StateWorking || podOf(c.Locator) != podUpdatePod {
			t.Fatalf("the implementer is %s in pod %q, want its turn running on in pod %s", c.State, podOf(c.Locator), podUpdatePod)
		}
		if reason, pod := rig.keptReason(); reason != pods.DeclineUnpushedWork || pod != podUpdatePod {
			t.Fatalf("the decline row reads %q of pod %q, want unpushed_work of the round's pod %s", reason, pod, podUpdatePod)
		}
		told := rig.roleMessagesTo(claim.RoleImplementer)
		if len(told) != 1 || !strings.Contains(told[0], roundChangeHead) {
			t.Fatalf("the implementer was told %q, want one message naming the change on %s", told, roundChangeHead)
		}
		rig.noRoundOver("while the turn runs on over the kept volume", claim.RoleImplementer, claim.RoleTester)
		if taken := rig.architectNotices(record.WorkspaceTakenNotice); len(taken) != 0 {
			t.Fatalf("the architect was told %+v, want no workspace-taken notice: nothing was replaced", taken)
		}
	})

	t.Run("control through a process", func(t *testing.T) {
		t.Parallel()
		rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
		rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundClean)
		rig.answerControllersRound(claim.RoleImplementer, claim.RoleTester)
		rig.awaitReplacement(1, "over a clean workspace")
	})
	t.Run("control by issue", func(t *testing.T) {
		t.Parallel()
		rig := newPodUpdateRig(t, controllers(answeredThenSuspended(claim.RoleTester)),
			controllers(podlessMember(claim.RoleReviewer, supervise.StateSuspended, supervise.SuspendedByReleased, false)))
		rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
		rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundClean)
		rig.awaitIssueReplacement("over a clean workspace")
	})
	t.Run("control at the launch", func(t *testing.T) {
		t.Parallel()
		const launching = claim.RoleTester
		rig := newPodUpdateRig(t, controllers(releasedUnasked(launching)), controllers(answeredThenSuspended(claim.RoleImplementer)))
		rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
		rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundClean)
		rig.intoRoundPod(launching)
		rig.handle(launching, rig.lookStart(launching))
		c := rig.awaitClaim(launching, "its launch to record its process", func(c supervise.Claim) bool { return c.Locator != nil })
		if replaced := rig.rt.CallsOf("ReplaceRoundPodAtLaunch"); len(replaced) != 1 || podOf(c.Locator) == podUpdatePod {
			t.Fatalf("the launch replaced the round's pod %d times and came up in %q, want one replacement and a new pod", len(replaced), podOf(c.Locator))
		}
	})
}

// A round over a drift that breaks the pod keeps roundKeeps's rule: a read that finds no path of
// the pod that can read it is replaced over as any read that could not be made is, with no person's
// confirmation, and the architect is told what the replacement took. No decline is recorded, no
// record of a pod no path can read is written and no notice of one is queued: no role could keep
// working in that pod.
func TestBreakingDriftStillReplacesAnOrdinaryNoReaderPod(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	readsNoReader(rig.rt, podUpdateIssue, podUpdatePod)
	rig.answerRound(podUpdateDrift, claim.RoleImplementer, claim.RoleTester)
	rig.awaitReplacement(1, "over a drift that breaks the pod, whose read found no reader")
	rig.roundEnded(claim.RoleImplementer)
	if reason, pod := rig.keptReason(); reason != "" {
		t.Fatalf("the decline row reads %q of pod %q, want none: the round replaced the pod", reason, pod)
	}
	records, err := rig.st.WorkspaceReleaseRecords(rig.ctx, "legion", podUpdateIssue)
	if err != nil || len(records.Observations) != 0 || len(records.Confirmations) != 0 {
		t.Fatalf("the records of %s = %+v, %v; want no read of a pod no path can read and no confirmation", podUpdateIssue, records, err)
	}
	if rows := len(rig.rows(record.OutboxKindControllerNotice)); rows != 0 {
		t.Fatalf("controller notices queued = %d, want none", rows)
	}
	taken := rig.architectNotices(record.WorkspaceTakenNotice)
	if len(taken) != 1 || !strings.Contains(taken[0].Reason, "No read of the workspace could be made before the replacement") ||
		!strings.Contains(taken[0].Reason, "a drift that breaks the pod") {
		t.Fatalf("the architect was told %+v, want one workspace-taken notice of the breaking round over a read that could not be made", taken)
	}
}
