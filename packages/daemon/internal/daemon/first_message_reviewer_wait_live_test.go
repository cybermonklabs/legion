//go:build e2e

package daemon

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
)

func firstMessageAssertNoTaskLaunch(t *testing.T, r *rig, client *dispatch.HTTPClient, issue string, worker claim.Token) {
	t.Helper()
	assertNoFirstMessageClaim(t, r, worker)
	for _, pane := range r.rt.startedPanes() {
		if pane.spec.Claim == worker {
			t.Fatalf("the reviewer of %s started pid %d before work was ready, want none", issue, pane.pid)
		}
	}
	snapshot, err := client.WorkflowSnapshot(t.Context(), issue)
	if err != nil {
		t.Fatalf("read %s's workflow before the review can launch: %v", issue, err)
	}
	for _, attempt := range snapshot.Attempts {
		if attempt.Definition.Role == string(claim.RoleReviewer) && len(attempt.Launches) != 0 {
			t.Fatalf("Dispatch confirmed review of %s before its work was ready: %+v", issue, attempt.Launches)
		}
	}
}
