package daemon

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

// TestANativeReadOnAnotherBranchStillTakesTheStopNoticeItsCursorPasses gives the native issue worker
// a lifecycle event of an issue while Dispatch's snapshot already covers a later issue.stopped notice
// of another project's stop on it, which the worker never received (R45: the first successful read
// of the issue takes what it missed). The lifecycle branch must not skip the read of the log after
// the record's cursor: the notice stops the run at its own sequence, with the source's receipt.
//   - a running root whose lifecycle event changes no work (a session's move of the root to todo: a
//     session clears only its own stop of a child (R35), so its todo resumes no root, while a
//     session's park would stop the root at its own event (R36)), then the notice;
//   - a running root whose notice comes before its controller's backlog, read at that backlog: the
//     notice is taken before the backlog moves the record's cursor past it;
//   - a child a person parked and moved back to todo, read at that todo, then the notice.
//
// The control: a notice before the child's todo, read at that todo, leaves the run the todo resumes.
func TestANativeReadOnAnotherBranchStillTakesTheStopNoticeItsCursorPasses(t *testing.T) {
	t.Parallel()
	const source, bySeq = "OTHER-1", 14
	person := dispatch.Actor{Kind: "user", ID: "smoke"}
	notice := func(key string, seq int64) json.RawMessage {
		return issueEvent(key, seq, intake.StopReachedEventType, person, map[string]any{"by": source, "by_seq": bySeq, "cause": "backlog"})
	}
	receipt := func(t *testing.T, pool *store.Pool, records *record.Postgres, key string) int64 {
		t.Helper()
		seen, err := store.ReadOnly(t.Context(), pool, "read the receipts of "+key, func(ctx context.Context, tx pgx.Tx) (map[string]record.StopSeen, error) {
			return records.StopsSeen(ctx, tx, key)
		})
		if err != nil {
			t.Fatal(err)
		}
		return seen[source].BySeq
	}

	t.Run("a root's lifecycle event that changes no work", func(t *testing.T) {
		t.Parallel()
		const root = "LEGION-380"
		ctx := t.Context()
		pool, records := isolatedOutboxPool(t), record.NewStore()
		putOutboxIssue(t, pool, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: "LEGION", Tree: root, Title: root, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
			DispatchStatus: "in_progress", Rank: "A", LastDispatchSeq: 1, HandedOver: true})
		worker := mustClaimToken(t, root, claim.RoleImplementer)
		if _, err := pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
			state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, 'legion', $2, $2, $3, 1, 'ses-root', '/sessions/root.jsonl', 'idle', 0, 0, 0, 0)`,
			string(worker), root, string(claim.RoleImplementer)); err != nil {
			t.Fatalf("seed the implementer claim of %s: %v", root, err)
		}
		ends := func() (rows int64) {
			t.Helper()
			if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise'
				and payload->>'op' = 'end_session'`, root).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			return rows
		}
		running := nativeStatusMove(root, 1, person, "in_progress", map[string]any{"changed": []string{"title"}})
		todo := nativeStatusMove(root, 2, dispatch.Actor{Kind: "session", ID: "ses-other"}, "todo", nil)
		snapshot := dispatch.WorkflowSnapshot{Issue: root, Project: "LEGION", Open: true, Labeled: true, Status: "todo", Revision: 3}
		board := &nativeRecoveryBoard{
			nativeStopBoard: &nativeStopBoard{events: map[int64]json.RawMessage{1002: todo, 1003: notice(root, 3)}},
			log:             map[string][]json.RawMessage{root: {running, todo, notice(root, 3)}},
			snapshot:        &snapshot,
		}
		engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
		queue := nativeStopQueue(t, pool, records, board, engine)
		queue.client = nativeRecoverySnapshots{snapshot: &snapshot}
		before := ends()

		if err := queue.reconcile(ctx, nativeLifecycleHint(root, 2)); err != nil {
			t.Fatalf("the worker's read of the session's todo at 2: %v", err)
		}
		if got := readIssue(t, pool, root); got.StoppedBy != source || record.InWorkflow(*got) || receipt(t, pool, records, root) != bySeq || ends() == before {
			t.Fatalf("%s after the read of its lifecycle event at 2, while Dispatch shows %s's notice at 3, stands at %s/%s, stopped by %q, receipt %d, end rows %d (were %d); want it stopped by %s at %d and its session ended",
				root, source, got.Phase, got.Status, got.StoppedBy, receipt(t, pool, records, root), ends(), before, source, bySeq)
		}
	})

	t.Run("a notice before the root's own stop the hint applies", func(t *testing.T) {
		t.Parallel()
		const root = "LEGION-381"
		ctx := t.Context()
		pool, records := isolatedOutboxPool(t), record.NewStore()
		putOutboxIssue(t, pool, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: "LEGION", Tree: root, Title: root, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
			DispatchStatus: "in_progress", Rank: "A", LastDispatchSeq: 1, HandedOver: true})
		running := nativeStatusMove(root, 1, person, "in_progress", map[string]any{"changed": []string{"title"}})
		park := nativeStatusMove(root, 3, dispatch.Actor{Kind: "session", ID: "ses-controller"}, "backlog",
			map[string]any{"status_role": string(claim.RoleController)})
		snapshot := dispatch.WorkflowSnapshot{Issue: root, Project: "LEGION", Open: true, Labeled: true, Status: "backlog", Revision: 3}
		board := &nativeRecoveryBoard{
			nativeStopBoard: &nativeStopBoard{events: map[int64]json.RawMessage{1002: notice(root, 2), 1003: park}},
			log:             map[string][]json.RawMessage{root: {running, notice(root, 2), park}},
			snapshot:        &snapshot,
		}
		engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
		queue := nativeStopQueue(t, pool, records, board, engine)
		queue.client = nativeRecoverySnapshots{snapshot: &snapshot}

		if err := queue.reconcile(ctx, nativeLifecycleHint(root, 3)); err != nil {
			t.Fatalf("the worker's read of the controller's backlog at 3: %v", err)
		}
		if got := readIssue(t, pool, root); got.StoppedBy == "" || receipt(t, pool, records, root) != bySeq {
			t.Fatalf("%s after the read of its controller's backlog at 3, whose log holds %s's notice at 2, stands at %s/%s, stopped by %q, receipt %d; want it held with %s's receipt at %d",
				root, source, got.Phase, got.Status, got.StoppedBy, receipt(t, pool, records, root), source, bySeq)
		}
	})

	t.Run("a child's own todo after a person's park", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		pool, records := isolatedOutboxPool(t), record.NewStore()
		seedNativeParkTree(t, pool, records)
		backlog := nativeParkMove(2, person, "backlog", "")
		board := nativeParkBoard(map[int64]json.RawMessage{1002: backlog, 1003: nativeParkMove(3, person, "todo", ""), 1004: notice(nativeParkChild, 4)})
		engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
		queue := nativeStopQueue(t, pool, records, board, engine)
		if _, err := queue.applyLifecycle(ctx, nativeParkSnapshot("backlog", 2), nativeLifecycleHint(nativeParkChild, 2), queue.work.dispatch.IssueEvent); err != nil {
			t.Fatal(err)
		}
		if got := readIssue(t, pool, nativeParkChild).StoppedBy; got != nativeParkChild {
			t.Fatalf("premise: the person's backlog left %s stopped by %q, want itself", nativeParkChild, got)
		}
		snapshot := nativeParkSnapshot("todo", 4)
		queue.client = nativeRecoverySnapshots{snapshot: &snapshot}

		if err := queue.reconcile(ctx, nativeLifecycleHint(nativeParkChild, 3)); err != nil {
			t.Fatalf("the worker's read of the person's todo at 3: %v", err)
		}
		if got := readIssue(t, pool, nativeParkChild); got.StoppedBy != source || receipt(t, pool, records, nativeParkChild) != bySeq {
			t.Fatalf("%s after the read of its own todo at 3, while Dispatch shows %s's notice at 4, stands at %s/%s, stopped by %q, receipt %d; want it stopped by %s at %d",
				nativeParkChild, source, got.Phase, got.Status, got.StoppedBy, receipt(t, pool, records, nativeParkChild), source, bySeq)
		}
	})

	t.Run("control: a notice before the child's todo leaves the run that todo resumes", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		pool, records := isolatedOutboxPool(t), record.NewStore()
		seedNativeParkTree(t, pool, records)
		backlog := nativeParkMove(2, person, "backlog", "")
		board := nativeParkBoard(map[int64]json.RawMessage{1002: backlog, 1003: notice(nativeParkChild, 3), 1004: nativeParkMove(4, person, "todo", "")})
		engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
		queue := nativeStopQueue(t, pool, records, board, engine)
		if _, err := queue.applyLifecycle(ctx, nativeParkSnapshot("backlog", 2), nativeLifecycleHint(nativeParkChild, 2), queue.work.dispatch.IssueEvent); err != nil {
			t.Fatal(err)
		}
		snapshot := nativeParkSnapshot("todo", 4)
		queue.client = nativeRecoverySnapshots{snapshot: &snapshot}

		if err := queue.reconcile(ctx, nativeLifecycleHint(nativeParkChild, 4)); err != nil {
			t.Fatalf("the worker's read of the person's todo at 4: %v", err)
		}
		if got := readIssue(t, pool, nativeParkChild); got.StoppedBy != "" {
			t.Fatalf("control: %s after the read of its own todo at 4, which follows %s's notice at 3, stands at %s/%s, stopped by %q; want the todo to resume it",
				nativeParkChild, source, got.Phase, got.Status, got.StoppedBy)
		}
	})
}
