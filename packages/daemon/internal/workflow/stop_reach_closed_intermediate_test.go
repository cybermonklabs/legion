package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// TestTheLocalStopPassesAClosedIntermediate measures what the LOCAL traversal reaches when an open
// issue sits beneath a CLOSED intermediate in the same project: root X stopped by a person's backlog
// move, its child Y closed, and Y's child Z open and running as a tree of its own. Dispatch's
// fan-out counts Z as covered by X's own daemon and sends it no notice
// (TestTheCrossProjectWalkReachesWhatTheLocalStopReaches), so this local reach is the only stop Z
// gets; the two halves must agree about one tree.
//
// RootsBeneath (record/store.go rootsBeneathSQL) recurses through every issue of the project by its
// parent link and filters nothing on status, phase or closure, and stopTreesBeneath then skips only
// a root of the stopped tree itself, one out of the workflow, or one that lingers. So Z is reached.
//
// The control is the same tree with Y open: Z must be reached there too, or a red closed case could
// mean the instrument cannot see a reach at all.
func TestTheLocalStopPassesAClosedIntermediate(t *testing.T) {
	t.Parallel()
	const root, middle, beneath = "LEGION-208", "LEGION-209", "LEGION-300"
	for _, tc := range []struct {
		name         string
		middleClosed bool
	}{
		{name: "the intermediate is closed", middleClosed: true},
		{name: "control: the intermediate is open", middleClosed: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := readsAfter(3 * time.Minute)
			rootIssue := liveRootOf(t, pool, root, 0)
			middleIssue := record.Issue{Key: middle, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
				Tree: root, Parent: record.ParentOf(root), Project: "LEGION", Title: middle, Phase: phase.Implementing,
				Generation: 1, Status: "in_progress", Rank: "V", LastDispatchSeq: 1}
			if tc.middleClosed {
				middleIssue.Phase, middleIssue.Status = phase.Done, record.DoneStatus
			}
			seedAt(t, pool, middleIssue, middleIssue.Phase)
			seedAt(t, pool, record.Issue{Key: beneath, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
				Tree: beneath, Parent: record.ParentOf(middle), Project: "LEGION", Title: beneath, Phase: phase.Implementing,
				Generation: 1, Status: "in_progress", Rank: "W", LastDispatchSeq: 1}, phase.Implementing)
			seedWorkingClaim(t, pool, beneath, beneath)

			got := issueRecord(t, pool, middle)
			if closed := got.Status == record.DoneStatus; closed != tc.middleClosed {
				t.Fatalf("premise: %s stands %s/%s, want closed %t", middle, got.Phase, got.Status, tc.middleClosed)
			}
			if z := issueRecord(t, pool, beneath); !record.InWorkflow(*z) || z.StoppedBy != "" || z.Tree != beneath {
				t.Fatalf("premise: %s stands %s/%s in tree %s stopped by %q, want it running as a tree of its own with no stop",
					beneath, z.Phase, z.Status, z.Tree, z.StoppedBy)
			}

			apply := applyFacts(t, pool, engine)
			mustTake(t, "the person's Dispatch backlog move", apply("root-backlog", intake.DispatchIssue{
				Key: root, Seq: rootIssue.LastDispatchSeq + 1, Type: "issue.updated", Status: "backlog",
				Title: rootIssue.Title, Rank: rootIssue.Rank, ResolvedRepo: rootIssue.Repo, HandedOver: rootIssue.HandedOver,
				StatusChanged: true, PersonActor: "alice",
			}))

			z := issueRecord(t, pool, beneath)
			reached := z.StoppedBy == root && !record.InWorkflow(*z)
			t.Logf("MEASURED (%s): after the backlog of %s, %s stands %s/%s, stopped by %q — reached %t",
				tc.name, root, beneath, z.Phase, z.Status, z.StoppedBy, reached)
			if !reached {
				t.Errorf("%s: the local stop of %s did not reach %s beneath %s", tc.name, root, beneath, middle)
			}
		})
	}
}
