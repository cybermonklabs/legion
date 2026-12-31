package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

// TestAStopWalkWakesAProvenRunBeneathAnUnrecordedIntermediate is review round 4c walk blocker 3 on
// the native route. Root R's own stop (the controller's backlog at R:2) walks Dispatch's children:
// R's same-project, unlabelled child I, I's child X, and X's child Y. X is recorded as a tree of its
// own beneath I; its current run began on its own proven move (ReadmittedSeq on its own log). Y is
// in X's tree, running since its first admission. X's notice of the stop is stored in Dispatch and
// never delivered on the bus; Y's is stored too.
//   - The walk leaves X out (R4) and must wake X's read at once: the drained queue reads X's log
//     after its cursor, and X's own notice at X:4 holds X and ends its claim (R45: within 10 s while
//     connected; the rig clock does not move).
//   - The walk marks Y, and its own transaction must end Y's flow run and its claim: X's tree is
//     reached through the walk though X itself is spared.
//
// The positive control records I as an open child of R. The inverse control is a notice older than
// X's run (the run began on a todo at X:5, after the notice at X:4): X keeps its run.
func TestAStopWalkWakesAProvenRunBeneathAnUnrecordedIntermediate(t *testing.T) {
	t.Parallel()
	const root, middle, resumed, member = "LEGION-430", "LEGION-431", "LEGION-432", "LEGION-433"
	person, controller := dispatch.Actor{Kind: "user", ID: "smoke"}, dispatch.Actor{Kind: "session", ID: "ses-controller"}
	for _, shape := range []struct {
		name           string
		middleRecorded bool
	}{
		{name: "the intermediate is not recorded"},
		{name: "control: the intermediate is recorded and open", middleRecorded: true},
	} {
		for _, order := range []struct {
			name              string
			readmit, recorded int64
			stops             bool
		}{
			{name: "a stop after the proven resume", readmit: 3, recorded: 3, stops: true},
			{name: "inverse: a stop before the proven resume", readmit: 5, recorded: 5},
		} {
			t.Run(shape.name+"/"+order.name, func(t *testing.T) {
				t.Parallel()
				ctx := t.Context()
				pool, records := isolatedOutboxPool(t), record.NewStore()
				rootKey, middleKey, resumedKey := root, middle, resumed
				putOutboxIssue(t, pool, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
					Project: "LEGION", Tree: root, Title: root, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
					DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true})
				if shape.middleRecorded {
					putOutboxIssue(t, pool, records, record.Issue{Key: middle, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
						Project: "LEGION", Tree: root, Parent: &rootKey, Title: middle, Phase: phase.Implementing, Generation: 1,
						Status: "in_progress", DispatchStatus: "in_progress", Rank: "V", LastDispatchSeq: 1})
				}
				putOutboxIssue(t, pool, records, record.Issue{Key: resumed, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
					Project: "LEGION", Tree: resumed, Parent: &middleKey, Title: resumed, Phase: phase.Implementing, Generation: 2,
					Status: "in_progress", DispatchStatus: "in_progress", Rank: "W", LastDispatchSeq: order.recorded,
					ReadmittedGeneration: 2, ReadmittedSeq: order.readmit})
				putOutboxIssue(t, pool, records, record.Issue{Key: member, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
					Project: "LEGION", Tree: resumed, Parent: &resumedKey, Title: member, Phase: phase.Implementing, Generation: 1,
					Status: "in_progress", DispatchStatus: "in_progress", Rank: "X", LastDispatchSeq: 1})
				if recorded := readIssue(t, pool, middle) != nil; recorded != shape.middleRecorded {
					t.Fatalf("premise: %s is recorded %t, want %t", middle, recorded, shape.middleRecorded)
				}
				for _, seed := range []struct {
					key        string
					generation int
				}{{resumed, 2}, {member, 1}} {
					token := mustClaimToken(t, seed.key, claim.RoleImplementer)
					if _, err := pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
						state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
						values ($1, 'legion', $2, $3, $4, $5, $6, $7, 'idle', 0, 0, 0, 0)`,
						string(token), resumed, seed.key, string(claim.RoleImplementer), seed.generation,
						"ses-"+seed.key, "/sessions/"+seed.key+".jsonl"); err != nil {
						t.Fatalf("seed the implementer claim of %s: %v", seed.key, err)
					}
				}
				var flow int64
				if err := pool.QueryRow(ctx, `insert into flow_runs (project, issue, began_at, began_by) values ('LEGION', $1, now(), 'admission')
					returning id`, member).Scan(&flow); err != nil {
					t.Fatalf("seed the flow run of %s: %v", member, err)
				}
				ends := func(key string) (rows int64) {
					t.Helper()
					if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise'
						and payload->>'op' = 'end_session'`, key).Scan(&rows); err != nil {
						t.Fatal(err)
					}
					return rows
				}
				flowEnded := func() (ended bool) {
					t.Helper()
					if err := pool.QueryRow(ctx, `select ended_at is not null from flow_runs where id = $1`, flow).Scan(&ended); err != nil {
						t.Fatal(err)
					}
					return ended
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
				backlog := nativeStatusMove(root, 2, controller, "backlog", map[string]any{"status_role": string(claim.RoleController), "rank": "U"})
				events := map[int64]json.RawMessage{
					1002: backlog,
					1004: issueEvent(resumed, 4, intake.StopReachedEventType, person, map[string]any{"by": root, "by_seq": 2, "cause": "backlog"}),
					1012: issueEvent(member, 2, intake.StopReachedEventType, person, map[string]any{"by": root, "by_seq": 2, "cause": "backlog"}),
				}
				revision := int64(4)
				if order.readmit > 4 {
					events[1005] = nativeStatusMove(resumed, 5, person, "todo", map[string]any{"parent": middle, "rank": "W"})
					revision = 5
				}
				board := &perIssueBoard{
					nativeStopBoard: &nativeStopBoard{events: events, children: map[string][]dispatch.IssueSummary{
						root:    {{Key: middle, Status: "in_progress", Parent: &rootKey}},
						middle:  {{Key: resumed, Status: "in_progress", Parent: &middleKey}},
						resumed: {{Key: member, Status: "in_progress", Parent: &resumedKey}},
					}},
					snapshots: map[string]*dispatch.WorkflowSnapshot{
						root:   {Issue: root, Project: "LEGION", Open: true, Labeled: true, Status: "backlog", Revision: 2},
						middle: {Issue: middle, Project: "LEGION", Open: true, Status: "in_progress", Revision: 1},
						resumed: {Issue: resumed, Project: "LEGION", Open: true, Status: "in_progress", Revision: revision,
							Parent: &dispatch.WorkflowTaskReference{Issue: middle, TaskKey: "default/resumed"}},
						member: {Issue: member, Project: "LEGION", Open: true, Status: "in_progress", Revision: 2,
							Parent: &dispatch.WorkflowTaskReference{Issue: resumed, TaskKey: "default/member"}},
					},
				}
				engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
				queue := nativeStopQueue(t, pool, records, board, engine)
				queue.client = perIssueSnapshots{board: board}
				gate := make(chan struct{})
				queue.ready = gate
				frozen := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
				queue.work.now = func() time.Time { return frozen }

				if err := queue.reconcile(ctx, nativeLifecycleHint(root, 2)); err != nil {
					t.Fatalf("the worker's read of the controller's backlog of %s at 2: %v", root, err)
				}
				if got := readIssue(t, pool, resumed); got.StoppedBy != "" || ends(resumed) != 0 {
					t.Fatalf("%s, whose run began on its own proven move at %d, after the walk of %s's stop is stopped by %q with end rows %d; want it left to its own notice",
						resumed, order.readmit, root, got.StoppedBy, ends(resumed))
				}
				if got := readIssue(t, pool, member); got.StoppedBy != root || !flowEnded() || ends(member) == 0 {
					t.Errorf("arm 2: %s, first admitted in %s's tree, after the walk of %s's stop is stopped by %q, flow run ended %t, end rows %d; "+
						"want the walk's own apply to hold it and end its flow run and its claim",
						member, resumed, root, got.StoppedBy, flowEnded(), ends(member))
				}

				close(gate)
				testwait.Eventually(t, "the issue worker runs every read the stop of "+root+" woke", func() bool {
					queue.mu.Lock()
					defer queue.mu.Unlock()
					return len(queue.issues) == 0
				})
				queue.mu.Lock()
				owed := len(queue.retryReads)
				queue.mu.Unlock()
				if owed != 0 {
					t.Fatalf("fixture: the drained queue owes %d reads after a failed reconcile", owed)
				}
				if elapsed := queue.work.now().Sub(frozen); elapsed >= 10*time.Second {
					t.Fatalf("the rig clock moved %s; R45 bounds the stop of %s at 10 s", elapsed, resumed)
				}
				got := readIssue(t, pool, resumed)
				if !order.stops {
					if got.StoppedBy != "" || !record.InWorkflow(*got) || got.Generation != 2 || ends(resumed) != 0 || receipt(resumed) != 0 {
						t.Errorf("%s, whose run began at 5, after the drained queue stands at %s/%s, generation %d, stopped by %q, end rows %d, receipt %d; want that run kept",
							resumed, got.Phase, got.Status, got.Generation, got.StoppedBy, ends(resumed), receipt(resumed))
					}
				} else if got.StoppedBy != root || record.InWorkflow(*got) || receipt(resumed) != 2 || ends(resumed) == 0 {
					t.Errorf("%s, whose run began at 3, after the drained queue stands at %s/%s, stopped by %q, receipt %d, end rows %d; "+
						"want its own notice at 4, found by its woken read, to hold it and end its claim",
						resumed, got.Phase, got.Status, got.StoppedBy, receipt(resumed), ends(resumed))
				}
				if got := readIssue(t, pool, member); got.StoppedBy != root || record.InWorkflow(*got) || !flowEnded() {
					t.Errorf("arm 2: %s after the drained queue stands at %s/%s, stopped by %q, flow run ended %t; want it held with its flow run ended",
						member, got.Phase, got.Status, got.StoppedBy, flowEnded())
				}
			})
		}
	}
}
