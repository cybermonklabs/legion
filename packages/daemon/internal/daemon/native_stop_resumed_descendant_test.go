package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// TestAStopWalkLeavesADescendantOnItsOwnProvenRunToItsOwnNotice is rule (b) of R4 on the native
// route. A root's own stop (the controller's backlog at the root's 2) walks its open children. One
// child's current run began on its own proven move (ReadmittedSeq on its own log); the walk leaves
// it out, it takes the stop only from its own issue.stopped notice, judged on its own log against
// that readmission, and the walk wakes its read at once (R45: within 10 s while connected; the rig
// clock does not move). The other open child is marked by the walk, the control that the walk
// reaches open children at all.
//   - after: the child's run began at 3 and the notice of the stop is its 4: the notice stops it, once,
//     whether it is delayed past the walk, missed (only the woken read finds it in the child's log),
//     or delivered twice;
//   - before: the notice is the child's 4 and its run began at 5, on a move after the notice: the
//     notice, delayed, missed or delivered twice, leaves that run alone.
func TestAStopWalkLeavesADescendantOnItsOwnProvenRunToItsOwnNotice(t *testing.T) {
	t.Parallel()
	const root, resumed, open = "LEGION-400", "LEGION-401", "LEGION-402"
	person, controller := dispatch.Actor{Kind: "user", ID: "smoke"}, dispatch.Actor{Kind: "session", ID: "ses-controller"}
	for _, order := range []struct {
		name              string
		readmit, recorded int64 // the child's proven move and its applied sequence
		stops             bool
	}{
		{name: "a stop after the child's proven resume", readmit: 3, recorded: 3, stops: true},
		{name: "inverse: a stop before the child's proven resume", readmit: 5, recorded: 5},
	} {
		for _, delivery := range []string{"delayed", "missed", "replayed"} {
			t.Run(order.name+"/"+delivery, func(t *testing.T) {
				t.Parallel()
				ctx := t.Context()
				pool, records := isolatedOutboxPool(t), record.NewStore()
				under := root
				putOutboxIssue(t, pool, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
					Project: "LEGION", Tree: root, Title: root, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
					DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true})
				putOutboxIssue(t, pool, records, record.Issue{Key: resumed, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
					Project: "LEGION", Tree: root, Parent: &under, Title: resumed, Phase: phase.Implementing, Generation: 2, Status: "in_progress",
					DispatchStatus: "in_progress", Rank: "V", LastDispatchSeq: order.recorded, ReadmittedGeneration: 2, ReadmittedSeq: order.readmit})
				putOutboxIssue(t, pool, records, record.Issue{Key: open, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
					Project: "LEGION", Tree: root, Parent: &under, Title: open, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
					DispatchStatus: "in_progress", Rank: "W", LastDispatchSeq: 1})
				worker := mustClaimToken(t, resumed, claim.RoleImplementer)
				if _, err := pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
					state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
					values ($1, 'legion', $2, $3, $4, 2, 'ses-resumed', '/sessions/resumed.jsonl', 'idle', 0, 0, 0, 0)`,
					string(worker), root, resumed, string(claim.RoleImplementer)); err != nil {
					t.Fatalf("seed the implementer claim of %s's run: %v", resumed, err)
				}
				ends := func() (rows int64) {
					t.Helper()
					if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise'
						and payload->>'op' = 'end_session'`, resumed).Scan(&rows); err != nil {
						t.Fatal(err)
					}
					return rows
				}
				receipt := func() int64 {
					t.Helper()
					seen, err := store.ReadOnly(ctx, pool, "read the receipts of "+resumed, func(ctx context.Context, tx pgx.Tx) (map[string]record.StopSeen, error) {
						return records.StopsSeen(ctx, tx, resumed)
					})
					if err != nil {
						t.Fatal(err)
					}
					return seen[root].BySeq
				}
				backlog := nativeStatusMove(root, 2, controller, "backlog", map[string]any{"status_role": string(claim.RoleController), "rank": "U"})
				notice := issueEvent(resumed, 4, intake.StopReachedEventType, person, map[string]any{"by": root, "by_seq": 2, "cause": "backlog"})
				events := map[int64]json.RawMessage{1002: backlog, 1004: notice}
				revision := int64(4)
				if order.readmit > 4 {
					events[1005] = nativeStatusMove(resumed, 5, person, "todo", map[string]any{"parent": root, "rank": "V"})
					revision = 5
				}
				board := &perIssueBoard{
					nativeStopBoard: &nativeStopBoard{events: events, children: map[string][]dispatch.IssueSummary{root: {
						{Key: resumed, Status: "in_progress", Parent: &under}, {Key: open, Status: "in_progress", Parent: &under}}}},
					snapshots: map[string]*dispatch.WorkflowSnapshot{
						root: {Issue: root, Project: "LEGION", Open: true, Labeled: true, Status: "backlog", Revision: 2},
						resumed: {Issue: resumed, Project: "LEGION", Open: true, Status: "in_progress", Revision: revision,
							Parent: &dispatch.WorkflowTaskReference{Issue: root, TaskKey: "default/resumed"}},
					},
				}
				engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
				engine.UseTaskSynchronize()
				queue := nativeStopQueue(t, pool, records, board, engine)
				queue.client = perIssueSnapshots{board: board}
				frozen := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
				queue.work.now = func() time.Time { return frozen }
				before := ends()

				if err := queue.reconcile(ctx, nativeLifecycleHint(root, 2)); err != nil {
					t.Fatalf("the worker's read of the controller's backlog of %s at 2: %v", root, err)
				}
				if got := readIssue(t, pool, open).StoppedBy; got != root {
					t.Fatalf("control: the open child %s after %s's stop is stopped by %q, want %s", open, root, got, root)
				}
				if got := readIssue(t, pool, resumed); got.StoppedBy != "" || ends() != before {
					t.Fatalf("%s, whose run began on its own proven move at %d, after the walk of %s's stop is stopped by %q with end rows %d (were %d); want it left to its own notice",
						resumed, order.readmit, root, got.StoppedBy, ends(), before)
				}
				if !queuedRead(queue, resumed) || !queue.work.now().Equal(frozen) {
					t.Fatalf("the walk of %s's stop left %s out and queued no read of it at once (rig clock at %s); R45 bounds that read at 10 s",
						root, resumed, queue.work.now().Sub(frozen))
				}

				// The child's own read, as a fresh worker that the walk's wake runs.
				child := nativeStopQueue(t, pool, records, board, engine)
				child.client = perIssueSnapshots{board: board}
				deliver := intake.IssueHint{Issue: resumed, Kind: intake.StopReachedEventType, Event: 1004, Revision: 4}
				reads := []intake.IssueHint{deliver}
				switch delivery {
				case "missed":
					reads = []intake.IssueHint{{Issue: resumed, Reload: true}}
				case "replayed":
					reads = []intake.IssueHint{deliver, deliver}
				}
				var once int64
				for i, read := range reads {
					if err := child.reconcile(ctx, read); err != nil {
						t.Fatalf("the read %d of %s (%s notice): %v", i+1, resumed, delivery, err)
					}
					if i == 0 {
						once = ends()
					}
				}
				got := readIssue(t, pool, resumed)
				if !order.stops {
					if got.StoppedBy != "" || !record.InWorkflow(*got) || got.Generation != 2 || ends() != before || receipt() != 0 {
						t.Fatalf("%s, whose run began at 5, after the %s notice of %s's stop at its 4 stands at %s/%s, generation %d, stopped by %q, end rows %d (were %d), receipt %d; want that run kept",
							resumed, delivery, root, got.Phase, got.Status, got.Generation, got.StoppedBy, ends(), before, receipt())
					}
					return
				}
				if got.StoppedBy != root || record.InWorkflow(*got) || receipt() != 2 || once == before || ends() != once {
					t.Fatalf("%s, whose run began at 3, after the %s notice of %s's stop at its 4 stands at %s/%s, stopped by %q, receipt %d, end rows %d after the first read, %d now (were %d); want it stopped once by %s at 2",
						resumed, delivery, root, got.Phase, got.Status, got.StoppedBy, receipt(), once, ends(), before, root)
				}
			})
		}
	}
}
