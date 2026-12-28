package daemon

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// TestAPersonsOwnWriteParkThatDispatchCommittedBeforeTheRestartStillHolds: a person asked the daemon
// to move the root to backlog. The daemon recorded the write's asker (own_write_askers names the
// person) and Dispatch committed the write as the daemon's own move at the root's 8, but the daemon
// restarted before it applied it. The event names only the daemon's session. On the native route
// the issue worker must recover the person from the durable asker and hold the root: stopped by
// itself, with its stop's receipt at 8. The control is the same move whose asker names no person
// (the architect's write): it stops nothing.
func TestAPersonsOwnWriteParkThatDispatchCommittedBeforeTheRestartStillHolds(t *testing.T) {
	t.Parallel()
	const root = "LEGION-208"
	for _, tc := range []struct {
		name  string
		asker record.OwnWriteAsker
		holds bool
	}{
		{name: "a person asked for the backlog", holds: true,
			asker: record.OwnWriteAsker{Issue: root, ReadingSeq: 7, Status: "backlog", Person: "smoke", Operation: "legion:set_status:" + root + ":person"}},
		{name: "control: the architect's backlog, whose asker names no person",
			asker: record.OwnWriteAsker{Issue: root, ReadingSeq: 7, Status: "backlog", Requester: claim.RoleArchitect, Operation: "legion:set_status:" + root + ":architect"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
			engine.UseTaskSynchronize()
			admission := admit.New(records, engine, 2, "LEGION", quietLogger())
			putOutboxIssue(t, pool, records, record.Issue{Key: root, Tree: root, Project: "LEGION", Title: root,
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Implementing,
				Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "A", HandedOver: true, LastDispatchSeq: 7})
			recordOwnWriteIn(t, pool, tc.asker)
			board := &nativeRowBoard{nativeStopBoard: &nativeStopBoard{events: map[int64]json.RawMessage{
				1008: nativeStatusMove(root, 8, dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(root)}, "backlog", nil),
			}}, row: dispatch.Issue{Key: root, Project: "LEGION", Title: root, Status: "backlog", HandedOver: true, LastSeq: 8}}
			queue := nativeStopQueue(t, pool, records, board, admit.Handlers(records, "LEGION", engine, admission)...)
			snapshot := dispatch.WorkflowSnapshot{Issue: root, Project: "LEGION", Open: true, Labeled: true, Status: "backlog", Revision: 8}
			if _, err := queue.applyLifecycle(ctx, snapshot, nativeLifecycleHint(root, 8)); err != nil {
				t.Fatalf("the daemon's own backlog of %s at 8, read after the restart: %v", root, err)
			}
			got := readIssue(t, pool, root)
			var receipt int64
			seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, _ *record.Postgres) error {
				err := tx.QueryRow(ctx, `select coalesce(max(by_seq), 0) from issue_stops_seen where issue = $1 and by_key = $1`, root).Scan(&receipt)
				return err
			})
			if tc.holds && (got.StoppedBy != root || receipt != 8) {
				t.Fatalf("%s after the daemon's own backlog at 8 that a person asked for = stopped by %q, receipt at %d; want it stopped by itself with its receipt at 8",
					root, got.StoppedBy, receipt)
			}
			if !tc.holds && got.StoppedBy != "" {
				t.Fatalf("%s after the architect's backlog at 8 = stopped by %q; want no stop", root, got.StoppedBy)
			}
		})
	}
}
