package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/blockers"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

// TestAStopWalkJudgesAnIntermediateByTheNewerMirrorAlone is the workflow walk of review round 4c
// walk, blocker 7. The intermediate is done here and done in Dispatch at its 1, with an open issue
// beneath it. A person reopens it to icebox at its 2, and the controller's re-read records that in
// the blockers mirror before the intermediate's own worker applies its 2. The root's backlog then
// walks. The newer mirror says the intermediate is open, so the stop reaches it; the same newer
// observation says it is parked (ruling h: done here and shown icebox is inactive), so the walk
// passes it unmarked and with no receipt, and stops the open issue beneath. The control is a newer
// mirror that shows the intermediate back at work: the walk claims and marks it.
func TestAStopWalkJudgesAnIntermediateByTheNewerMirrorAlone(t *testing.T) {
	t.Parallel()
	const root, middle, beneath = "LEGION-450", "LEGION-451", "LEGION-452"
	for _, tc := range []struct {
		name  string
		shown string
		held  bool
	}{
		{name: "the mirror shows the intermediate reopened to icebox", shown: "icebox"},
		{name: "control: the mirror shows the intermediate back at work", shown: "in_progress", held: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := migratedPool(t)
			engine := readsAfter(3 * time.Minute)
			records := record.NewStore()
			rootIssue := liveRootOf(t, pool, root, 0)
			seedAt(t, pool, record.Issue{Key: middle, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
				Tree: root, Parent: record.ParentOf(root), Project: "LEGION", Title: middle, Phase: phase.Done,
				Generation: 1, Status: record.DoneStatus, DispatchStatus: record.DoneStatus, Rank: "V", LastDispatchSeq: 1}, phase.Done)
			seedAt(t, pool, record.Issue{Key: beneath, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
				Tree: root, Parent: record.ParentOf(middle), Project: "LEGION", Title: beneath, Phase: phase.Implementing,
				Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "W", LastDispatchSeq: 1}, phase.Implementing)
			seedWorkingClaim(t, pool, beneath, root)

			tick := intake.ControllerTick{Observed: []intake.IssueStatus{{Key: middle, Project: "LEGION", Status: tc.shown, Seq: 2, Parent: root}}}
			if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "controller", "tick-rereads", tick,
				blockers.NewMirror(records, "LEGION")); err != nil {
				t.Fatalf("the controller's re-read of %s: %v", middle, err)
			}
			var mirrored []record.DispatchIssueRow
			seedRecord(t, pool, func(tx pgx.Tx) (err error) {
				mirrored, err = records.DispatchIssuesOf(ctx, tx, []string{middle})
				return err
			})
			if len(mirrored) != 1 || mirrored[0].Status != tc.shown || mirrored[0].Seq != 2 {
				t.Fatalf("premise: the mirror of %s after the controller's re-read is %+v; want %s at 2", middle, mirrored, tc.shown)
			}
			if got := issueRecord(t, pool, middle); got.Status != record.DoneStatus || got.DispatchStatus != record.DoneStatus || got.LastDispatchSeq != 1 {
				t.Fatalf("premise: the record of %s after the re-read stands at %s, Dispatch's %s at %d; want done, done at 1",
					middle, got.Status, got.DispatchStatus, got.LastDispatchSeq)
			}

			mustTake(t, "the person's backlog of the root", applyFacts(t, pool, engine)("root-backlog", intake.DispatchIssue{
				Key: root, Seq: rootIssue.LastDispatchSeq + 1, Type: "issue.updated", Status: "backlog",
				Title: rootIssue.Title, Rank: rootIssue.Rank, ResolvedRepo: rootIssue.Repo, HandedOver: rootIssue.HandedOver,
				StatusChanged: true, PersonActor: "alice",
			}))

			receipt := func(key string) int64 {
				t.Helper()
				var seen map[string]record.StopSeen
				seedRecord(t, pool, func(tx pgx.Tx) (err error) {
					seen, err = records.StopsSeen(ctx, tx, key)
					return err
				})
				return seen[root].BySeq
			}
			if z := issueRecord(t, pool, beneath); z.StoppedBy != root || record.InWorkflow(*z) {
				t.Fatalf("%s beneath %s after the backlog of %s stands at %s/%s, stopped by %q; want it stopped by %s",
					beneath, middle, root, z.Phase, z.Status, z.StoppedBy, root)
			}
			got := issueRecord(t, pool, middle)
			if tc.held {
				if got.StoppedBy != root || receipt(middle) != 2 {
					t.Fatalf("control: %s, done here and %s in the newer mirror, after the backlog of %s is stopped by %q with receipt %d; want it held by %s at 2",
						middle, tc.shown, root, got.StoppedBy, receipt(middle), root)
				}
				return
			}
			if got.StoppedBy != "" || receipt(middle) != 0 || got.Status != record.DoneStatus {
				t.Fatalf("%s, done here and icebox in the newer mirror, after the backlog of %s stands at %s, stopped by %q with receipt %d; want it left done, unmarked, no receipt",
					middle, root, got.Status, got.StoppedBy, receipt(middle))
			}
		})
	}
}
