package daemon

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

const imageDrift = "image legion-worker:v22.16.2, now legion-worker:v22.17.0"

func (r *podUpdateRig) answerRoundOver(reasons []runtime.DriftReason, answering ...claim.Role) {
	r.t.Helper()
	r.driftsBy(reasons...)
	r.tick()
	r.answerAskedRound(answering...)
}

func (r *podUpdateRig) answerAskedRound(answering ...claim.Role) {
	r.t.Helper()
	for _, role := range answering {
		r.awaitInRound(role, podUpdateRound)
	}
	for _, role := range answering {
		r.signal(role, "a1b2c3d")
	}
	r.settleAll()
}

func TestOnlyAReasonThatOpensOnTheMarkMakesARoundBreakItsPod(t *testing.T) {
	t.Parallel()
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester}
	image := runtime.DriftReason{Kind: runtime.DriftImage, Text: imageDrift}
	account := runtime.DriftReason{Kind: runtime.DriftAccount, Text: podUpdateAccountDrift}
	for _, tc := range []struct {
		name    string
		reasons []runtime.DriftReason
		breaks  bool
	}{
		{name: "account", reasons: []runtime.DriftReason{account}, breaks: true},
		{name: "image and account", reasons: []runtime.DriftReason{image, account}, breaks: true},
		{name: "exchange identity", reasons: []runtime.DriftReason{{
			Kind: runtime.DriftExchangeIdentity, Text: strings.TrimPrefix(podUpdateExchangeDrift, runtime.BreakingDrift)}}, breaks: true},
		{name: "image value containing the marker", reasons: []runtime.DriftReason{{
			Kind: runtime.DriftImage, Text: "image legion-worker:" + runtime.BreakingDrift + "v22.16.2, now legion-worker:v22.17.0"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
			if !tc.breaks {
				rig.driftsBy(tc.reasons...)
				rig.sweepsSettled(roundSweeps)
				rig.wantNoRound("over image drift containing the marker in its value")
				return
			}
			rig.answerRoundOver(tc.reasons, roles...)
			if reasons := rig.claimOf(claim.RoleImplementer).UpdateReasons; !strings.HasPrefix(reasons, runtime.BreakingDrift) {
				t.Fatalf("round reasons = %q, want the breaking marker first", reasons)
			}
			rig.awaitReplacement(1, "of a round over breaking drift")
			rig.wantRoundEnded()
		})
	}
}

func TestAnOpenRoundKeepsItsOriginalReasonsWhenTheAccountDrifts(t *testing.T) {
	t.Parallel()
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester}
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	newPodUpdateRoute(t, rig.s, rig.sup, quietLogger()).answered(podUpdateIssue, requestedRound)
	for _, role := range roles {
		rig.awaitInRound(role, podUpdateRound)
	}
	rig.driftsBy(runtime.DriftReason{Kind: runtime.DriftImage, Text: imageDrift}, breaking(podUpdateAccountDrift)[0])
	rig.answerAskedRound(roles...)
	rig.awaitReplacement(1, "under the original request")
	rig.wantRoundEnded()
	lines := loggedLines(t, rig.logs.String(), podUpdateReplacedLine)
	if len(lines) != 1 || lines[0]["reasons"] != requestedPodUpdateReasons {
		t.Fatalf("settled replacement = %+v, want the original request's reasons", lines)
	}
}
