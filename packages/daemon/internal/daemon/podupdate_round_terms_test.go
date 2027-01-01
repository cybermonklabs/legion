package daemon

import (
	"encoding/json"
	"testing"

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
