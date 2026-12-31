package api

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

// Dispatch's verified close can pass while a child's done has not reached the daemon's record, so
// the child's old run is still live when its root closes done. The root's leave queues the end of
// each member's session, and until that row runs, the old run could mint a grant. claimGrant refuses
// one for a member whose root closed done and lingers, and for a member whose own record has left
// the workflow. The control: a member of a running tree gets its grant.
func TestAChildsOldRunGetsNoGrantOnceItsRootClosedDoneOrItLeftTheWorkflow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		key     string
		set     string
		refused bool
	}{
		{name: "its root closed done and lingers", key: statusRoot,
			set: "phase = 'done', status = 'done', dispatch_status = 'done', linger_until = $2", refused: true},
		{name: "its own record left the workflow", key: statusChild,
			set: "phase = 'done', status = 'done', dispatch_status = 'done', moved_at = $2", refused: true},
		{name: "control: its tree runs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, _, _ := statusHarness(t)
			planner := newLiveClaimIn(t, h, statusRoot, statusChild, claim.RolePlanner)
			planner.grant(t)
			if tc.set != "" {
				setIssueColumns(t, h, tc.key, tc.set, time.Now().Add(time.Hour))
			}
			minted := h.request(http.MethodPost, "/legion/v1/grants", GrantRequest{
				SessionID: planner.session, Secret: planner.secret, Tree: planner.tree, Issue: planner.issue,
			}, nil)
			if !tc.refused {
				if minted.Code != http.StatusOK {
					t.Fatalf("the grant of %s's planner = %d %s, want 200: its work goes on", statusChild, minted.Code, minted.Body)
				}
				return
			}
			if message := refused(t, minted, http.StatusForbidden, "INVALID_SESSION_SECRET"); !strings.Contains(message, statusChild) {
				t.Fatalf("the refused grant says %q, want it naming %s", message, statusChild)
			}
		})
	}
}
