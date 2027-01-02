package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// nativeStopBoard is the Dispatch the native issue worker reads in these tests: the stored events by
// id, the children of each issue, closed ones included, as ListChildren answers without a filter, and
// the current row of each issue it shows.
type nativeStopBoard struct {
	dispatch.Client
	events   map[int64]json.RawMessage
	children map[string][]dispatch.IssueSummary
	rows     map[string]dispatch.Issue
}

func (b *nativeStopBoard) IssueEvent(_ context.Context, _ string, id int64) (json.RawMessage, bool, error) {
	raw, found := b.events[id]
	return raw, found, nil
}

// EventsPage serves the events stored on issue after `after` in sequence order, as Dispatch does, so
// the issue worker's read of a history it missed runs here as in production.
func (b *nativeStopBoard) EventsPage(_ context.Context, issue string, after int64) (dispatch.EventPage, error) {
	return storedEventsPage(issue, after, slices.Collect(maps.Values(b.events)))
}

func (b *nativeStopBoard) ListChildren(_ context.Context, parent string) ([]dispatch.IssueSummary, error) {
	return b.children[parent], nil
}

func (b *nativeStopBoard) IssueRow(_ context.Context, key string) (dispatch.Issue, error) {
	row, found := b.rows[key]
	if !found {
		return dispatch.Issue{}, &dispatch.Error{Status: http.StatusNotFound, Message: "the test board has no row of " + key}
	}
	return row, nil
}

// nativeStopQueue is the native issue worker with taskSynchronize's lifecycle handlers. A read it
// wakes for another issue waits until the test ends, so only the lifecycle under test applies.
func nativeStopQueue(t *testing.T, pool *store.Pool, records record.Store, board dispatch.Client, handlers ...intake.Handler) *taskIssueQueue {
	t.Helper()
	w := &workflowRuntime{pool: pool, dispatch: board, dispatchProject: "LEGION", projectID: "legion", records: records,
		log: quietLogger(), now: time.Now}
	queue, err := newTaskIssueQueue(w, nil, func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	life, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	queue.life, queue.ready, queue.lifecycleHandlers = life, make(chan struct{}), handlers
	return queue
}

func nativeStatusMove(key string, seq int64, actor dispatch.Actor, status string, fields map[string]any) json.RawMessage {
	payload := map[string]any{"key": key, "title": key, "status": status, "rank": "A", "labels": []string{dispatch.LegionLabel},
		"resolved_repo": "acme/widgets", "changed": []string{"status"}}
	for name, value := range fields {
		payload[name] = value
	}
	return issueEvent(key, seq, "issue.updated", actor, payload)
}

func nativeLifecycleHint(key string, seq int64) intake.IssueHint {
	return intake.IssueHint{Issue: key, Kind: "issue.updated", Event: 1000 + seq, Revision: seq, Lifecycle: true}
}

<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
// TestTheNativeRouteClearsAStopOnlyForTheCurrentPrimarySpecApproval drives a person's stop of a root,
// the person's handover the outbox writes for their approval and that write's echo through the native
// route. The person's backlog stops the root as the native route takes it: the issue worker reads the
// person's event and, the root being handed over and at work, its history through that move and
// Dispatch's row at that revision, then marks the stop, and the workflow leaves the root. Each write
// starts as the handover the workflow queued for the approval, so the gate's approvalSeq and the
// outbox's reading of it are checked together; each row then names its own approval sequence. With
// taskSynchronize on, the workflow does not clear a stop (engine_dispatch.go), so the issue worker's
// custody write must: the daemon's own todo, written under the row's request key for the person's
// current approval of the root's primary spec, clears the root's stop. Its event names the daemon's
// session, not the person; the person comes from the write's own asker row. The daemon's todo that no
// approval asked for, an approval of another document, a stale approval sequence and an approval a
// later status change overtook each leave the stop.
func TestTheNativeRouteClearsAStopOnlyForTheCurrentPrimarySpecApproval(t *testing.T) {
=======
func TestTheNativeRouteClearsAStopOnThePersonsOwnTodo(t *testing.T) {
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
	t.Parallel()
	const key, person = "LEGION-208", "smoke"
	for _, tc := range []struct {
		name  string
		actor dispatch.Actor
		clear bool
	}{
		{name: "a daemon todo with no person asking", actor: dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(key)}},
		{name: "the person's own todo", actor: dispatch.Actor{Kind: "user", ID: person}, clear: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
			putOutboxIssue(t, pool, records, record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key,
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Implementing,
				Generation: 1, Status: "in_progress", Rank: "A", HandedOver: true, LastDispatchSeq: 1})
			shown := &dispatch.WorkflowSnapshot{Issue: key, Project: "LEGION", Open: true, Labeled: true, Status: "backlog", Revision: 2}
			board := &perIssueBoard{
				nativeStopBoard: &nativeStopBoard{events: map[int64]json.RawMessage{
					1002: nativeStatusMove(key, 2, dispatch.Actor{Kind: "user", ID: person}, "backlog", nil),
				}},
				snapshots: map[string]*dispatch.WorkflowSnapshot{key: shown},
			}
			if _, err := nativeStopQueue(t, pool, records, board, engine).applyLifecycle(ctx, *shown, nativeLifecycleHint(key, 2), board.IssueEvent); err != nil {
				t.Fatal(err)
			}
			if got := readIssue(t, pool, key); got.StoppedBy != key {
				t.Fatalf("premise: the person stopped %s but its record names %q", key, got.StoppedBy)
			}
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
			approvals := approvalBoard(key, spec, tc.reviewed, person, tc.moved)
			// Dispatch's log of the root holds the approval and any later round trip too. The native
			// worker reads the begun root's history through the daemon's todo that the person's approval
			// asked for, as admission needs it, so the board serves those events as Dispatch would.
			for _, raw := range approvals.events {
				var event struct {
					ID int64 `json:"id"`
				}
				if err := json.Unmarshal(raw, &event); err != nil {
					t.Fatalf("decode an event of %s's approval board: %v", key, err)
				}
				board.events[event.ID] = raw
			}
			write := queuedHandover(t, pool, records, engine, key, spec, person)
			if write.ApprovalSeq != 3 {
				t.Fatalf("premise: the handover that the approval at sequence 3 queued carries approvalSeq %d, want 3", write.ApprovalSeq)
			}
			write.ApprovalSeq = tc.approval
			runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, dispatch: approvals, log: quietLogger(),
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, key, write, time.Now()))
			if err := runner.execute(ctx, row); err != nil {
				t.Fatal(err)
			}
			var wantWrites []string
			if tc.writes {
				wantWrites = []string{"todo"}
			}
			if !slices.Equal(approvals.statuses, wantWrites) {
				t.Fatalf("writes after %s = %v, want %v", tc.name, approvals.statuses, wantWrites)
			}
			if tc.clears {
				if wantKey := fmt.Sprintf("legion:outbox:%d", row.ID); approvals.writeKey != wantKey {
					t.Fatalf("the approval's write used key %q, want %q", approvals.writeKey, wantKey)
				}
			}
			// The daemon's todo as Dispatch stores it: its own session's move. Where the outbox wrote
			// nothing, it is a daemon todo at the next sequence that no asker row names.
			seq := approvals.issue.LastSeq
			if !tc.writes {
				seq++
			}
			board.events[1000+seq] = nativeStatusMove(key, seq, dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(key)}, "todo", nil)
			*shown = dispatch.WorkflowSnapshot{Issue: key, Project: "LEGION", Open: true, Labeled: true, Status: "todo", Revision: seq}
			queue := nativeStopQueue(t, pool, records, board)
			if _, err := queue.applyLifecycle(ctx, *shown, nativeLifecycleHint(key, seq), queue.work.dispatch.IssueEvent); err != nil {
=======
			board := &nativeStopBoard{events: map[int64]json.RawMessage{
				1002: nativeStatusMove(key, 2, dispatch.Actor{Kind: "user", ID: person}, "backlog", nil),
				1003: nativeStatusMove(key, 3, tc.actor, "todo", nil),
			}}
			queue := nativeStopQueue(t, pool, records, board)
			snapshot := dispatch.WorkflowSnapshot{Issue: key, Project: "LEGION", Open: true, Labeled: true, Status: "todo", Revision: 3}
			if _, err := queue.applyLifecycle(ctx, snapshot, nativeLifecycleHint(key, 3)); err != nil {
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
				t.Fatal(err)
			}
			if got := readIssue(t, pool, key); (got.StoppedBy == "") != tc.clear {
				t.Fatalf("stop after %s on the native route is %q, want it cleared: %t", tc.name, got.StoppedBy, tc.clear)
			}
		})
	}
}

// TestANativeControllersParkOfAVerifyingChildKeepsItsVerificationAndReleasesItsCheckerOnce moves a
// verifying child to backlog as Dispatch stores a controller's direct write: the controller's own
// session, which Dispatch names as the controller's status move. Nothing injects the daemon's own
// write for the controller. The issue worker marks the stop, and the workflow must take that move
// with the controller's authority, as its verification park: the child keeps verifying at backlog,
// its production check stays open, and its checker's session is released once, with the release
// row fencing the checker's older starts.
func TestANativeControllersParkOfAVerifyingChildKeepsItsVerificationAndReleasesItsCheckerOnce(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-208", "LEGION-209"
	ctx := t.Context()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	parent := root
	putOutboxIssue(t, pool, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: root, Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U",
		LastDispatchSeq: 1, HandedOver: true})
	verifying := record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: root, Parent: &parent, Title: child, Phase: phase.Verifying, Generation: 1, Status: "testing", DispatchStatus: "testing",
		Rank: "V", LastDispatchSeq: 1}
	putOutboxIssue(t, pool, records, verifying)
	check := openCheck(verifying, "merge-209")
	check.Generation, check.OpenedGeneration = verifying.Generation, verifying.Generation
	putProductionCheck(t, pool, records, check)
	checker := mustClaimToken(t, child, check.Role)
	if _, err := pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'legion', $2, $3, $4, 1, 'ses-checker', '/sessions/checker.jsonl', 'idle', 0, 0, 0, 0)`,
		string(checker), root, child, string(check.Role)); err != nil {
		t.Fatalf("seed the checker claim of %s: %v", child, err)
	}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, ProductionCheckRole: check.Role},
		quietLogger(), workflowtest.Core)
	board := &nativeStopBoard{events: map[int64]json.RawMessage{
		1002: nativeStatusMove(child, 2, dispatch.Actor{Kind: "session", ID: "ses-controller"}, "backlog",
			map[string]any{"parent": root, "rank": "V", "labels": []string{}, "status_role": string(claim.RoleController)}),
	}}
	queue := nativeStopQueue(t, pool, records, board, engine)
	snapshot := dispatch.WorkflowSnapshot{Issue: child, Project: "LEGION", Open: true, Status: "backlog", Revision: 2,
		Parent: &dispatch.WorkflowTaskReference{Issue: root, TaskKey: "default/child"}}
	if _, err := queue.applyLifecycle(ctx, snapshot, nativeLifecycleHint(child, 2), queue.work.dispatch.IssueEvent); err != nil {
		t.Fatal(err)
	}

	got := readIssue(t, pool, child)
	if got.StoppedBy != child {
		t.Fatalf("premise: the controller's park left %s stopped by %q, want its own stop", child, got.StoppedBy)
	}
	if got.Phase != phase.Verifying || got.Status != "backlog" || !record.VerificationParked(*got) {
		t.Fatalf("the controller's park left %s at %s/%s, want verifying/backlog: a verification park keeps verification standing", child, got.Phase, got.Status)
	}
	if standing := readProductionCheck(t, pool, records, child); !standing.Open() {
		t.Fatalf("the controller's park closed the production check of %s: %+v, want it open while verification stands", child, standing)
	}
	releases := releasesOf(t, pool, child, check.Role)
	if len(releases) != 1 {
		t.Fatalf("release rows of %s's checker after the controller's park = %+v, want exactly one", child, releases)
	}
	if releases[0].fence != releases[0].row {
		t.Fatalf("the checker claim of %s fences starts at row %d, want the release row %d: the park must fence the checker's older starts",
			child, releases[0].fence, releases[0].row)
	}
}

// TestNativePremarkingPassesThroughAClosedChildToItsOpenGrandchild stops a root whose child is
// closed (done) and still recorded here, beneath which a grandchild is open. The stop reaches the
// open grandchild through its closed parent and marks it; it does not mark the closed child, so the
// two record guards of rerun_child (architect.go) still let its architect run it again: phase done
// (not CHILD_RUNNING) and no stop source (not CHILD_STOPPED).
func TestNativePremarkingPassesThroughAClosedChildToItsOpenGrandchild(t *testing.T) {
	t.Parallel()
	const root, child, grandchild = "LEGION-310", "LEGION-311", "LEGION-312"
	ctx := t.Context()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	under := func(key string) *string { return &key }
	putOutboxIssue(t, pool, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: root, Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
	putOutboxIssue(t, pool, records, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: root, Parent: under(root), Title: child, Phase: phase.Done, Generation: 1, Status: record.DoneStatus,
		DispatchStatus: record.DoneStatus, Rank: "V", LastDispatchSeq: 1})
	putOutboxIssue(t, pool, records, record.Issue{Key: grandchild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: root, Parent: under(child), Title: grandchild, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
		DispatchStatus: "in_progress", Rank: "W", LastDispatchSeq: 1})
	board := &nativeStopBoard{
		events: map[int64]json.RawMessage{1002: nativeStatusMove(root, 2, dispatch.Actor{Kind: "user", ID: "smoke"}, "backlog", nil)},
		children: map[string][]dispatch.IssueSummary{
			root:  {{Key: child, Status: record.DoneStatus, Parent: under(root)}},
			child: {{Key: grandchild, Status: "in_progress", Parent: under(child)}},
		},
	}
	queue := nativeStopQueue(t, pool, records, board)
	snapshot := dispatch.WorkflowSnapshot{Issue: root, Project: "LEGION", Open: true, Labeled: true, Status: "backlog", Revision: 2}
	if _, err := queue.applyLifecycle(ctx, snapshot, nativeLifecycleHint(root, 2), queue.work.dispatch.IssueEvent); err != nil {
		t.Fatal(err)
	}
	if got := readIssue(t, pool, root).StoppedBy; got != root {
		t.Fatalf("premise: the person's backlog left %s stopped by %q, want its own stop", root, got)
	}
	if got := readIssue(t, pool, grandchild).StoppedBy; got != root {
		t.Fatalf("the open grandchild %s beneath the closed %s is stopped by %q, want %s: the stop passes through a closed issue", grandchild, child, got, root)
	}
	closed := readIssue(t, pool, child)
	if closed.StoppedBy != "" {
		t.Fatalf("the closed child %s is stopped by %q, want no stop source: a mark on it refuses its architect's rerun_child with CHILD_STOPPED", child, closed.StoppedBy)
	}
	if closed.Phase != phase.Done {
		t.Fatalf("the closed child %s stands at phase %s, want done, which rerun_child runs again", child, closed.Phase)
	}
}

type releaseRow struct{ row, fence int64 }

// releasesOf reads each queued release of the issue's claims of role, with the start row the claim
// fences its older starts at.
func releasesOf(t *testing.T, pool *store.Pool, issue string, role claim.Role) []releaseRow {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select o.id, c.stopped_start_row
		from outbox o join claims c on c.issue = o.issue and c.role = o.payload->>'role'
		where o.issue = $1 and o.kind = 'supervise' and o.payload->>'op' = 'end_session'
			and o.payload->>'release' = 'true' and c.role = $2
		order by o.id`, issue, string(role))
	if err != nil {
		t.Fatalf("read the releases of %s's %s: %v", issue, role, err)
	}
	defer rows.Close()
	var releases []releaseRow
	for rows.Next() {
		var release releaseRow
		if err := rows.Scan(&release.row, &release.fence); err != nil {
			t.Fatalf("read a release of %s's %s: %v", issue, role, err)
		}
		releases = append(releases, release)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the releases of %s's %s: %v", issue, role, err)
	}
	return releases
}
