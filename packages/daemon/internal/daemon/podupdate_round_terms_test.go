package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	termsOnRecord = runtime.BreakingDrift + "account default, now legion-worker"
	termsRestated = runtime.BreakingDrift + "account default, now legion-worker-restated"
)

func onRecord(role podUpdateRole) podUpdateRole {
	role.round, role.reasons = podUpdateRound, termsOnRecord
	return role
}

func (r *podUpdateRig) restated() {
	r.t.Helper()
	r.s.podUpdateBootMu.Lock()
	defer r.s.podUpdateBootMu.Unlock()
	r.s.podUpdateRestated = map[string]string{podUpdateRound: termsRestated}
}

// The round's ask states the terms the round is decided by.
func TestARoundsAskStatesTheRestatedTerms(t *testing.T) {
	t.Parallel()
	unasked := func(role claim.Role) podUpdateRole {
		member := onRecord(readyWorker(role))
		member.unasked = true
		return member
	}
	rig := newPodUpdateRig(t, unasked(claim.RoleImplementer), unasked(claim.RoleTester))
	rig.restated()
	rig.tick()
	rig.awaitAsked(claim.RoleImplementer, podUpdateRound)
	rig.awaitAsked(claim.RoleTester, podUpdateRound)
	asks := rig.asks()
	if len(asks) == 0 {
		t.Fatal("the sweep queued no ask, so this case proves nothing")
	}
	for _, ask := range asks {
		if want := supervise.UpdateTask(podUpdateRound, termsRestated, podUpdateStart.Add(podUpdateGrace)); ask.Text != want {
			t.Errorf("the ask to the %s says:\n%s\nwant the restated terms:\n%s", ask.Role, ask.Text, want)
		}
	}
}

// The notice of a round past its bound over a pod the sweep cannot read, by claim, states the terms
// the round is decided by.
func TestTheUnreadPodNoticeStatesTheRestatedTerms(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, onRecord(readyWorker(claim.RoleImplementer)), onRecord(readyWorker(claim.RoleTester)))
	rig.restated()
	rig.rt.FailPodDrift(errRoundRead)
	rig.clockAt(podUpdateBound.Add(time.Minute))
	rig.sweepsSettled(2)
	notices := rig.notices()
	if len(notices) != 1 || notices[0].Update == nil {
		t.Fatalf("past the bound the controller was told %+v, want one update-stalled notice", notices)
	}
	if got := notices[0].Update.Reasons; got != termsRestated {
		t.Errorf("the notice names reasons %q, want the restated terms %q", got, termsRestated)
	}
}

// The late-round notice of a round whose claims record no pod, held by an operator's suspension,
// states the terms the round is decided by.
func TestThePodlessLateRoundNoticeStatesTheRestatedTerms(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, onRecord(podlessMember(claim.RoleImplementer, supervise.StateSuspended, supervise.SuspendedByOperator, false)))
	rig.restated()
	rig.clockAt(podUpdateBound.Add(time.Minute))
	rig.sweepsSettled(2)
	notices := rig.notices()
	if len(notices) != 1 || notices[0].Update == nil {
		t.Fatalf("past the bound the controller was told %+v, want one update-stalled notice", notices)
	}
	if got := notices[0].Update.Reasons; got != termsRestated {
		t.Errorf("the notice names reasons %q, want the restated terms %q", got, termsRestated)
	}
}

// The message on the issue when its pod went before its round was over states the terms the round
// is decided by.
func TestThePodWentMessageStatesTheRestatedTerms(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, onRecord(readyWorker(claim.RoleImplementer)), onRecord(readyWorker(claim.RoleTester)))
	rig.restated()
	rig.signal(claim.RoleTester, "a1b2c3d")
	rig.tickBackIn(podUpdateReplacementPod)
	messages := rig.messages()
	if len(messages) != 1 {
		t.Fatalf("the issue was written on %d times, want once for the pod that went", len(messages))
	}
	if want := "The reasons were: " + termsRestated + "."; !strings.Contains(messages[0], want) {
		t.Errorf("the message on the issue does not say %q:\n%s", want, messages[0])
	}
}

// The notice of what a launch's own replacement of the round's pod took, written when the sweep
// ends the round as that replacement, states the terms the round is decided by.
func TestTheNoticeOfALaunchsReplacementStatesTheRestatedTerms(t *testing.T) {
	t.Parallel()
	const launching = claim.RoleTester
	rig := newPodUpdateRig(t, onRecord(releasedUnasked(launching)), onRecord(answeredThenSuspended(claim.RoleImplementer)))
	rig.restated()
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundUnpushed)
	rig.intoRoundPod(launching)
	rig.handle(launching, rig.lookStart(launching))
	rig.awaitClaim(launching, "its launch to record its process", func(c supervise.Claim) bool { return c.Locator != nil })
	if replaced := rig.rt.CallsOf("ReplaceRoundPodAtLaunch"); len(replaced) != 1 {
		t.Fatalf("the launch replaced the round's pod %d times, want once: the round breaks the pod", len(replaced))
	}
	rig.sweepsSettled(2)
	told := rig.architectNotices(record.WorkspaceTakenNotice)
	if len(told) != 1 {
		t.Fatalf("the architect was told %+v, want one workspace-taken notice", told)
	}
	if want := "The reasons were: " + termsRestated + "."; !strings.Contains(told[0].Reason, want) {
		t.Errorf("the notice does not say %q:\n%s", want, told[0].Reason)
	}
}

// The controller's request over a round already open answers the terms the round is decided by.
func TestTheReplacePodAnswerOverAnOpenRoundStatesTheRestatedTerms(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, onRecord(readyWorker(claim.RoleImplementer)), onRecord(readyWorker(claim.RoleTester)))
	rig.restated()
	route := newPodUpdateRoute(t, rig.s, rig.sup, quietLogger())
	route.answered(podUpdateIssue, api.PodUpdateResponse{Round: podUpdateRound, Reasons: termsRestated})
}
