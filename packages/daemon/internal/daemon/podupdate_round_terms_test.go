package daemon

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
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

func TestTheUnreadPodNoticeStatesTheRestatedTerms(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, onRecord(readyWorker(claim.RoleImplementer)), onRecord(readyWorker(claim.RoleTester)))
	rig.restated()
	rig.rt.FailPodDrift(errors.New("the runtime did not answer for this pod"))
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

func TestAPodDisappearanceRecordsTheRestatedTerms(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, onRecord(readyWorker(claim.RoleImplementer)), onRecord(readyWorker(claim.RoleTester)))
	rig.restated()
	rig.signal(claim.RoleTester, "a1b2c3d")
	rig.tickBackIn(podUpdateReplacementPod)
	ended := loggedLines(t, rig.logs.String(), podWentOverLine)
	if len(ended) != 1 || ended[0]["reasons"] != termsRestated {
		t.Fatalf("round ends = %+v, want one with restated reasons %q", ended, termsRestated)
	}
}

func TestAReplacementAtLaunchPersistsTheRestatedTerms(t *testing.T) {
	t.Parallel()
	const launching = claim.RoleTester
	rig := newPodUpdateRig(t, onRecord(releasedUnasked(launching)), onRecord(answeredThenSuspended(claim.RoleImplementer)))
	rig.restated()
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rig.intoRoundPod(launching)
	rig.handle(launching, rig.lookStart(launching))
	rig.awaitClaim(launching, "its launch to record its process", func(c supervise.Claim) bool { return c.Locator != nil })
	if replaced := rig.rt.CallsOf("ReplaceRoundPodAtLaunch"); len(replaced) != 1 {
		t.Fatalf("the launch replaced the round's pod %d times, want once: the round breaks the pod", len(replaced))
	}
	rows, err := rig.st.PodReplacements(rig.ctx, podUpdateProject)
	if err != nil || len(rows) != 1 {
		t.Fatalf("pending replacements = %+v, %v, want one", rows, err)
	}
	var rec replacementRecord
	if err := json.Unmarshal(rows[0].Record, &rec); err != nil || rec.Reasons != termsRestated {
		t.Fatalf("replacement record = %+v, %v, want the restated terms %q", rec, err, termsRestated)
	}
}

func TestTheReplacePodAnswerOverAnOpenRoundStatesTheRestatedTerms(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, onRecord(readyWorker(claim.RoleImplementer)), onRecord(readyWorker(claim.RoleTester)))
	rig.restated()
	route := newPodUpdateRoute(t, rig.s, rig.sup, quietLogger())
	route.answered(podUpdateIssue, api.PodUpdateResponse{Round: podUpdateRound, Reasons: termsRestated})
}
