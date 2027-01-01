package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// TestALabelRemovalOfARootDispatchShowsDoneMarksOnlyTheOpenIssuesBeneathIt: a person removes the
// label of a root. A label removal leaves the status Dispatch shows as it is, and R36's receipt rule
// excludes an issue Dispatch shows done, so a root Dispatch shows done takes no claim and no mark of
// its own stop, while the stop still marks the open child beneath it. The control: the same removal
// of a root Dispatch shows in progress marks the root itself and the child.
func TestALabelRemovalOfARootDispatchShowsDoneMarksOnlyTheOpenIssuesBeneathIt(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-230", "LEGION-231"
	for _, tc := range []struct {
		name   string
		shown  string
		marked bool
	}{
		{name: "a root Dispatch shows done", shown: record.DoneStatus},
		{name: "control: a root Dispatch shows in progress", shown: "in_progress", marked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := readsAfter(3 * time.Minute)
			liveRootOf(t, pool, root, 0)
			seedWorkingClaim(t, pool, root, root)
			parent := root
			seedAt(t, pool, record.Issue{Key: child, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
				Tree: root, Parent: &parent, Project: "LEGION", Title: child, Phase: phase.Implementing, Generation: 1,
				Status: "in_progress", Rank: "V", LastDispatchSeq: 1}, phase.Implementing)
			seedWorkingClaim(t, pool, child, root)
			if _, err := pool.Exec(t.Context(), `update issues set dispatch_status = $2 where key = $1`, root, tc.shown); err != nil {
				t.Fatalf("seed the status Dispatch shows for %s: %v", root, err)
			}

			onStored(t, pool, engine, root, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
				return engine.leaveHolding(ctx, tx, issue, labelRemovedLeave, "a person", true, 5, record.StopActorUnnamed)
			})

			want := ""
			if tc.marked {
				want = root
			}
			var fenced bool
			if err := pool.QueryRow(t.Context(), `select exists (select 1 from issue_stops_seen where issue = $1 and by_key = $1)`,
				root).Scan(&fenced); err != nil {
				t.Fatal(err)
			}
			if got := issueRecord(t, pool, root).StoppedBy; got != want || !tc.marked && fenced {
				t.Errorf("%s, shown %s in Dispatch, after a person removed its label is stopped by %q, its own stop claimed %t; want stopped by %q",
					root, tc.shown, got, fenced, want)
			}
			if got := issueRecord(t, pool, child).StoppedBy; got != root {
				t.Errorf("the open child %s after the label removal of %s, shown %s, is stopped by %q, want %s", child, root, tc.shown, got, root)
			}
		})
	}
}
