package daemon

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// After the resume, a hold that a claim recording the pod still needs refuses a controller's round:
// here both claims of the held pod are live, so each records the pod and may run, and the request
// is refused POD_HELD_BY_PAUSE and posts and charges nothing. TestTheControllerOpensARoundOverAnUnusedPostPausePod
// makes the same request over a held pod that nothing needs any more.
func TestPodUpdateTheControllerAsksForOverAPodAPauseHoldsIsRefusedAndPostsNothing(t *testing.T) {
	t.Parallel()
	var paused atomic.Bool
	paused.Store(true)
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{paused: func() (int64, bool) { return 1, paused.Load() }},
		readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	route := newPodUpdateRoute(t, rig.s, rig.sup, quietLogger())
	refusal := route.refused(podUpdateIssue, http.StatusConflict, "POD_HELD_BY_PAUSE")
	if !strings.Contains(refusal, "no update round opens while the project is paused") {
		t.Errorf("the refusal says %q, want it to name the active project pause", refusal)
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

	paused.Store(false)
	route.answered(podUpdateIssue, requestedRound)
}

func TestAQueuedClaimWithAPauseHeldDeliveryHasNoPodForARequestedRound(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, queuedRole(claim.RoleArchitect))
	architect := rig.tokens[claim.RoleArchitect]
	pause := openLegionPause(t, rig.pool, podUpdateStart.Add(-time.Hour))
	if _, err := rig.pool.Exec(rig.ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, held_by_pause)
		values ('role_message', $1, $2, 1, now() + interval '1 hour', 'holder_lapsed: gone', $3)`,
		podUpdateIssue, `{"role":"`+string(architect)+`","body":"the checks settled"}`, pause); err != nil {
		t.Fatalf("queue the role message the pause held: %v", err)
	}
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	endLegionPause(t, rig.pool, pause, podUpdateStart.Add(-time.Minute))

	route := newPodUpdateRoute(t, rig.s, rig.sup, quietLogger())
	route.refused(podUpdateIssue, http.StatusNotFound, "NO_POD")
	if c := rig.claimOf(claim.RoleArchitect); c.UpdateRound != "" {
		t.Errorf("the architect records round %q after the refused request, want none", c.UpdateRound)
	}
	if opened, inFlight := charged(rig.s); !opened.IsZero() || len(inFlight) != 0 {
		t.Errorf("the refused request charged an opening at %v, in flight %v, want nothing charged", opened, inFlight)
	}
}
