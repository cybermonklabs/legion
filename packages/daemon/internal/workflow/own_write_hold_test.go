package workflow

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// The daemon's own write of a backlog holds what it reaches only where a person asked for it (R36):
// the operator's backlog through the API carries the person, so it is the person's stop; an
// architect's own backlog carries no person and is an internal park, which holds nothing.
func TestTheDaemonsOwnBacklogHoldsOnlyWhereAPersonAskedForIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		requester claim.Role
		person    string
		stoppedBy string
	}{
		{name: "a person's backlog through the daemon's own write", requester: record.RequesterPerson, person: "an-operator", stoppedBy: xprojRoot},
		{name: "control: an architect's own backlog", requester: claim.RoleArchitect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			root := liveRootOf(t, pool, xprojRoot, 0)
			seedWorkingClaim(t, pool, xprojRoot, xprojRoot)
			seq := root.LastDispatchSeq + 1
			applyFacts(t, pool, readsAfter(3*time.Minute))("own-backlog", intake.DispatchIssue{Key: xprojRoot, Seq: seq, Type: "issue.updated",
				Status: "backlog", Title: root.Title, Rank: root.Rank, ResolvedRepo: root.Repo, HandedOver: true, StatusChanged: true,
				DaemonActor: true, Requester: tc.requester, PersonActor: tc.person, StatusMoveSeq: seq})
			if got := issueRecord(t, pool, xprojRoot); got.StoppedBy != tc.stoppedBy || record.InWorkflow(*got) {
				t.Fatalf("%s after the daemon's own backlog asked by %s (person %q) stands %s/%s, stopped by %q; want it out of the workflow, stopped by %q",
					xprojRoot, tc.requester, tc.person, got.Phase, got.Status, got.StoppedBy, tc.stoppedBy)
			}
		})
	}
}
