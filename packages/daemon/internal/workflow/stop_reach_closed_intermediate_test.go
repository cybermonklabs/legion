package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// TestTheLocalStopPassesAClosedIntermediate measures what the LOCAL traversal reaches when an open
// issue sits beneath a CLOSED intermediate in the same project: root X stopped, its child Y closed,
// and Y's child Z open and running as a tree of its own. It is a measurement for the owner, set
// beside the cross-project walk, which does NOT pass a closed issue: the two halves should not
// disagree about one tree, and this case is what shows whether they do.
//
// The reading predicts: RootsBeneath (record/store.go rootsBeneathSQL) recurses through every issue
// of the project by its parent link and filters nothing on status, phase or closure at any level,
// and stopTreesBeneath then skips only a root of the stopped tree itself, one out of the workflow,
// or one that lingers. So Z should be reached. The run decides.
//
// The control is the same tree with Y open: Z must be reached there, or the instrument cannot see
// a reach at all.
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
			liveRootOf(t, pool, root, 0)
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

			onStored(t, pool, engine, root, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
				return engine.leave(ctx, tx, issue, "backlog", "a person")
			})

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
