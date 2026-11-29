package daemon

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A hold that still protects live claims refuses a controller's round after the
// resume. An unused post-pause pod can instead enter a round whose complete disk
// read keeps unpushed or unreadable work without starting a role. Here both claims
// remain live, so the request is refused and posts and charges nothing.
func TestPodUpdateTheControllerAsksForOverAPodAPauseHoldsIsRefusedAndPostsNothing(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	route := newPodUpdateRoute(t, rig.s, rig.sup, quietLogger())
	pause := openLegionPause(t, rig.pool, podUpdateStart.Add(-time.Hour))
	holdLegionPod(t, rig.st, pause, podUpdateIssue, podUpdateStart.Add(-time.Hour))
	endLegionPause(t, rig.pool, pause, podUpdateStart.Add(-time.Minute))

	refusal := route.refused(podUpdateIssue, http.StatusConflict, "POD_HELD_BY_PAUSE")
	if !strings.Contains(refusal, "a project's pause still protects pod "+podUpdatePod+" of "+podUpdateIssue) {
		t.Errorf("the refusal says %q, want it to name the pause's hold of pod %s", refusal, podUpdatePod)
	}
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		rig.settle(role)
		if c := rig.claimOf(role); c.UpdateRound != "" {
			t.Errorf("the %s records round %q after the refused request, want none", role, c.UpdateRound)
		}
	}
	if opened, inFlight := charged(rig.s); !opened.IsZero() || len(inFlight) != 0 {
		t.Errorf("the refused request charged an opening at %v, in flight %v, want nothing charged", opened, inFlight)
	}
	if asks := rig.rows(record.OutboxKindUpdateAsk); len(asks) != 0 {
		t.Errorf("the refused request queued %d asks, want none", len(asks))
	}
}

func TestTheControllerOpensARoundOverAnUnusedPostPausePod(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleArchitect))
	pause := openLegionPause(t, rig.pool, podUpdateStart.Add(-time.Hour))
	holdLegionPod(t, rig.st, pause, podUpdateIssue, podUpdateStart.Add(-time.Hour))
	rig.suspendBy(claim.RoleArchitect, supervise.SuspendedByReleased)
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	endLegionPause(t, rig.pool, pause, podUpdateStart.Add(-time.Minute))
	route := newPodUpdateRoute(t, rig.s, rig.sup, quietLogger())
	route.answered(podUpdateIssue, requestedRound)
	rig.awaitRound(claim.RoleArchitect, podUpdateRound)
	rig.awaitSwept(claim.RoleArchitect, "the requested unused pod's round to end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	if calls := rig.rt.CallsOf("ReplaceIssuePod"); len(calls) != 1 {
		t.Fatalf("requested unused pod replacements = %+v, want one", calls)
	}
	if calls := rig.rt.CallsOf("PodWorkspaceWork"); len(calls) != 1 || !calls[0].AllHeads {
		t.Fatalf("requested unused pod disk reads = %+v, want one all-head read", calls)
	}
	if calls := len(rig.rt.CallsOf("Spawn")) + len(rig.rt.CallsOf("Resume")); calls != 0 {
		t.Fatalf("request started %d roles, want none", calls)
	}
}
