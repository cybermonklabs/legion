package daemon

import (
	"net/http"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A first architect start can outlive a linger. The branch row queued at re-admission is newer
// than the waiting start, so older-row ordering alone cannot hold the start behind that row.
func TestAWaitingChildArchitectStartWaitsForTheReadmissionsBranch(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	token := mustClaimToken(t, doorChild, claim.RoleArchitect)
	startTheRequestedChange(rig)
	parkTheRoot(rig)
	var startID int64
	if err := rig.pool.QueryRow(rig.ctx, `select id from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'role' = 'architect'`, doorChild).Scan(&startID); err != nil {
		t.Fatalf("find the architect start that waited through the linger: %v", err)
	}

	// GitHub fails every create of a ref from now on, as an outage does, so the branch row retries.
	gh := newBranchGitHub(t, nil, func() (int, string) { return http.StatusBadGateway, `{"message":"bad gateway"}` })
	rig.runner.githubAPI = gh.url
	reopenTheRoot(rig)
	wantLingerChildPlanning(rig)
	reportDesign(t, rig.pool, doorRoot, rig.handlers...)

	branchRows := func() int {
		var n int
		if err := rig.pool.QueryRow(rig.ctx, `select count(*) from outbox where issue = $1 and kind = 'issue_branch' and id > $2`, doorChild, startID).Scan(&n); err != nil {
			t.Fatalf("count the branch rows of %s: %v", doorChild, err)
		}
		return n
	}
	if branchRows() == 0 {
		t.Fatal("the re-admission queued no child branch row newer than the waiting architect start")
	}
	attempts := func() int {
		var n int
		if err := rig.pool.QueryRow(rig.ctx, `select coalesce(max(attempts), -1) from outbox where issue = $1 and kind = 'supervise'
			and payload->>'op' = 'start' and payload->>'role' = 'architect'`, doorChild).Scan(&n); err != nil {
			t.Fatalf("read the attempts of the child's architect start: %v", err)
		}
		return n
	}
	before := attempts()
	testwait.Eventually(t, "another attempt of the waiting start of the child's architect once its tree runs again", func() bool {
		rig.drain()
		now := attempts()
		return now == -1 || now > before
	})
	if after, newer := attempts(), branchRows(); after <= before || newer == 0 {
		t.Fatalf("the architect start moved from %d to %d attempts, with %d newer branch rows remaining; want it still waiting after a retry",
			before, after, newer)
	}
	if _, found := rig.sup.Machine(token); found {
		t.Fatalf("the child's architect claim was created while the re-admission's branch row of %s still waits (GitHub created %d refs)",
			doorChild, len(gh.created()))
	}
}
