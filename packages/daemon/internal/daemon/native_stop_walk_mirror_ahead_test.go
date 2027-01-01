package daemon

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/blockers"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

// TestANativeStopWalkJudgesAnIntermediateByTheNewerMirrorAlone is the mirror-ahead arm of the
// native source walk of TestAStopReachesAnOpenIssueBeneathAClosedOneAndLeavesTheClosedOneUnmarked
// (review round 4c walk, blocker 7). The intermediate is done here and done in Dispatch at its 1,
// with a running issue beneath it. A person reopens it to icebox at its 2; the controller's re-read
// records that through the production mirror handler, and the intermediate's 2 is withheld from the
// native worker until the root's stop settles. The root's own backlog at its 2 then goes through the
// native worker. The newer mirror says the intermediate is open and, by the same observation,
// parked (ruling h: done here and shown icebox is inactive), so the walk passes it with no claim and
// no hold, and stops the running issue beneath as usual. The control is a newer mirror that shows the
// intermediate back at work: the walk claims and holds it.
func TestANativeStopWalkJudgesAnIntermediateByTheNewerMirrorAlone(t *testing.T) {
	t.Parallel()
	const root, mid, leaf = "LEGION-440", "LEGION-441", "LEGION-442"
	person := dispatch.Actor{Kind: "user", ID: "smoke"}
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
			ctx := t.Context()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			under, between := root, mid
			putOutboxIssue(t, pool, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: root, Title: root, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
				DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true})
			putOutboxIssue(t, pool, records, record.Issue{Key: mid, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: root, Parent: &under, Title: mid, Phase: phase.Done, Generation: 1, Status: record.DoneStatus,
				DispatchStatus: record.DoneStatus, Rank: "V", LastDispatchSeq: 1})
			putOutboxIssue(t, pool, records, record.Issue{Key: leaf, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: root, Parent: &between, Title: leaf, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
				DispatchStatus: "in_progress", Rank: "W", LastDispatchSeq: 1})
			worker := mustClaimToken(t, leaf, claim.RoleImplementer)
			if _, err := pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
				state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
				values ($1, 'legion', $2, $3, $4, 1, 'ses-leaf', '/sessions/leaf.jsonl', 'idle', 0, 0, 0, 0)`,
				string(worker), root, leaf, string(claim.RoleImplementer)); err != nil {
				t.Fatalf("seed the implementer claim of %s: %v", leaf, err)
			}

			applyFact(t, pool, "controller", "tick-rereads", intake.ControllerTick{Observed: []intake.IssueStatus{
				{Key: mid, Project: "LEGION", Status: tc.shown, Seq: 2, Parent: root}}}, blockers.NewMirror(records, "LEGION"))
			mirrored, err := store.ReadOnly(ctx, pool, "read the mirror of "+mid, func(ctx context.Context, tx pgx.Tx) ([]record.DispatchIssueRow, error) {
				return records.DispatchIssuesOf(ctx, tx, []string{mid})
			})
			if err != nil {
				t.Fatal(err)
			}
			if len(mirrored) != 1 || mirrored[0].Status != tc.shown || mirrored[0].Seq != 2 {
				t.Fatalf("premise: the mirror of %s after the controller's re-read is %+v; want %s at 2", mid, mirrored, tc.shown)
			}
			if got := readIssue(t, pool, mid); got.Status != record.DoneStatus || got.DispatchStatus != record.DoneStatus || got.LastDispatchSeq != 1 {
				t.Fatalf("premise: the record of %s after the re-read stands at %s, Dispatch's %s at %d; want done, done at 1, its 2 not applied",
					mid, got.Status, got.DispatchStatus, got.LastDispatchSeq)
			}

			ends := func(key string) (rows int64) {
				t.Helper()
				if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise'
					and payload->>'op' = 'end_session'`, key).Scan(&rows); err != nil {
					t.Fatal(err)
				}
				return rows
			}
			receipt := func(key string) int64 {
				t.Helper()
				seen, err := store.ReadOnly(ctx, pool, "read the receipts of "+key, func(ctx context.Context, tx pgx.Tx) (map[string]record.StopSeen, error) {
					return records.StopsSeen(ctx, tx, key)
				})
				if err != nil {
					t.Fatal(err)
				}
				return seen[root].BySeq
			}
			board := &perIssueBoard{
				nativeStopBoard: &nativeStopBoard{
					events: map[int64]json.RawMessage{1002: nativeStatusMove(root, 2, person, "backlog", map[string]any{"rank": "U"})},
					children: map[string][]dispatch.IssueSummary{
						root: {{Key: mid, Status: tc.shown, Parent: &under}},
						mid:  {{Key: leaf, Status: "in_progress", Parent: &between}},
					},
				},
				snapshots: map[string]*dispatch.WorkflowSnapshot{
					root: {Issue: root, Project: "LEGION", Open: true, Labeled: true, Status: "backlog", Revision: 2},
				},
			}
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
			queue := nativeStopQueue(t, pool, records, board, engine)
			queue.client = perIssueSnapshots{board: board}

			if err := queue.reconcile(ctx, nativeLifecycleHint(root, 2)); err != nil {
				t.Fatalf("the worker's read of the person's backlog of %s at 2: %v", root, err)
			}
			if got := readIssue(t, pool, root).StoppedBy; got != root {
				t.Fatalf("premise: the person's backlog left %s stopped by %q, want its own stop", root, got)
			}
			if below := readIssue(t, pool, leaf); below.StoppedBy != root || record.InWorkflow(*below) || receipt(leaf) != 2 || ends(leaf) == 0 {
				t.Fatalf("%s beneath %s after the backlog of %s stands at %s/%s, stopped by %q with receipt %d and %d end rows; want it stopped by %s at 2, its implementer ended",
					leaf, mid, root, below.Phase, below.Status, below.StoppedBy, receipt(leaf), ends(leaf), root)
			}
			got := readIssue(t, pool, mid)
			if tc.held {
				if got.StoppedBy != root || receipt(mid) != 2 {
					t.Fatalf("control: %s, done here and %s in the newer mirror, after the backlog of %s is stopped by %q with receipt %d; want it held by %s at 2",
						mid, tc.shown, root, got.StoppedBy, receipt(mid), root)
				}
				return
			}
			if got.StoppedBy != "" || receipt(mid) != 0 || got.Status != record.DoneStatus || got.Phase != phase.Done {
				t.Fatalf("%s, done here and icebox in the newer mirror, after the backlog of %s stands at %s/%s, stopped by %q with receipt %d; want it left done, no claim, no hold",
					mid, root, got.Phase, got.Status, got.StoppedBy, receipt(mid))
			}

			notice := intake.StopReached{Issue: mid, By: "OTHER-1", Seq: 3, BySeq: 9, Cause: record.StopBacklog}
			if err := queue.applyStopNotice(ctx, 2003, notice); err != nil {
				t.Fatalf("deliver the notice of %s at 3: %v", mid, err)
			}
			id := intake.DispatchEventID(2003)
			taken, err := intake.Applied(ctx, pool, "dispatch", []string{id})
			if err != nil {
				t.Fatalf("read the processing receipt of the notice of %s at 3: %v", mid, err)
			}
			if !taken[id] {
				t.Fatalf("the notice of %s at 3 was left unprocessed; want it settled because the newer mirror shows a parked intermediate", mid)
			}
		})
	}
}
