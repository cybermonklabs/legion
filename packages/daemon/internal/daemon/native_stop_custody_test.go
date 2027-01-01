package daemon

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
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

func TestTheNativeRouteKeepsTheRootStoppedAfterSpecApproval(t *testing.T) {
	t.Parallel()
	const key, spec, person = "LEGION-208", "the-spec", "smoke"
	for _, tc := range []struct {
		name, reviewed string
		approval       int64
		moved          bool
	}{
		{name: "the root's primary spec", reviewed: spec, approval: 3},
		{name: "another document", reviewed: "some-notes", approval: 3},
		{name: "a status change after approval", reviewed: spec, approval: 3, moved: true},
		{name: "a stale approval sequence", reviewed: spec, approval: 2},
		{name: "a historical row without an approval sequence", reviewed: spec},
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
			approvals := approvalBoard(key, spec, tc.reviewed, person, tc.moved)
			applyHandoverApproval(t, pool, records, engine, key, spec, person)
			var pending bool
			if err := pool.QueryRow(ctx, `select exists (select 1 from outbox where issue = $1 and kind = $2 and payload->>'kind' = $3)`,
				key, record.OutboxKindDispatchStatus, record.PersonHandoverStatusRow).Scan(&pending); err != nil || pending {
				t.Fatalf("approval queued a handover for a stopped root: pending=%t, err=%v", pending, err)
			}
			write := record.PersonHandoverStatusWrite("todo", "backlog")
			write.ApprovalSeq = tc.approval
			runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, dispatch: approvals, log: quietLogger(),
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, key, write, time.Now()))
			if err := runner.execute(ctx, row); err != nil {
				t.Fatal(err)
			}
			if len(approvals.statuses) != 0 || approvals.writeKey != "" {
				t.Fatalf("the historical row asked Dispatch to move a stopped root: statuses=%v, request key=%q", approvals.statuses, approvals.writeKey)
			}
			seq := approvals.issue.LastSeq + 1
			board.events[1000+seq] = nativeStatusMove(key, seq, dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(key)}, "todo", nil)
			*shown = dispatch.WorkflowSnapshot{Issue: key, Project: "LEGION", Open: true, Labeled: true, Status: "todo", Revision: seq}
			queue := nativeStopQueue(t, pool, records, board)
			if _, err := queue.applyLifecycle(ctx, *shown, nativeLifecycleHint(key, seq), queue.work.dispatch.IssueEvent); err != nil {
				t.Fatal(err)
			}
			if got := readIssue(t, pool, key); got.StoppedBy != key {
				t.Fatalf("the daemon's Todo cleared the stop for %s: %+v", tc.name, got)
			}
		})
	}
}

func TestTheNativeRouteDropsLegacyPersonAttributionAfterAnInheritedStop(t *testing.T) {
	t.Parallel()
	const key, parent = "LEGION-208", "OTHER-1"
	const reading, stop, landed = 2, 3, 4
	ctx := t.Context()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{
		Key: key, Tree: key, Project: "LEGION", Parent: record.ParentOf(parent), Title: key,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Rank: "A",
		Phase: phase.Done, Status: "backlog", DispatchStatus: "in_progress", HandedOver: true,
		Generation: 1, LastDispatchSeq: reading,
	})
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := records.MarkStopped(ctx, tx, []string{key}, parent); err != nil {
			return err
		}
		_, err := records.HoldStopSeq(ctx, tx, key, parent, stop)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if held := readIssue(t, pool, key); held == nil || held.StoppedBy != parent || held.StopSeq != stop {
		t.Fatalf("premise: the database did not retain the stop from %s at %d: %+v", parent, stop, held)
	}
	if applied := appliedSeqIn(t, pool, key); applied >= stop {
		t.Fatalf("premise: applied cursor %d reached the inherited stop at %d", applied, stop)
	}
	asker := record.OwnWriteAsker{Issue: key, ReadingSeq: reading, Status: "todo",
		Requester: record.RequesterPerson, Person: "smoke", Operation: "legacy-todo"}
	recordOwnWriteIn(t, pool, asker)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.LandOwnWriteAsker(ctx, tx, asker, landed)
	}); err != nil {
		t.Fatal(err)
	}
	board := &nativeStopBoard{events: map[int64]json.RawMessage{
		1000 + landed: nativeStatusMove(key, landed, dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(key)}, "todo",
			map[string]any{"parent": parent}),
	}}
	seen := &factCollector{}
	queue := nativeStopQueue(t, pool, records, board, seen)
	shown := dispatch.WorkflowSnapshot{Issue: key, Project: "LEGION", Open: true, Labeled: true, Status: "todo", Revision: landed}
	if _, err := queue.applyLifecycle(ctx, shown, nativeLifecycleHint(key, landed), board.IssueEvent); err != nil {
		t.Fatal(err)
	}
	echoes := 0
	for _, fact := range seen.facts {
		if issue, ok := fact.(intake.DispatchIssue); ok && issue.Seq == landed && issue.DaemonActor && !issue.Observed {
			echoes++
			if issue.Requester != "" || issue.PersonActor != "" || issue.PersonAskedOwnStatus() {
				t.Errorf("legacy daemon Todo at %d inherited person authority: requester=%q person=%q", landed, issue.Requester, issue.PersonActor)
			}
		}
	}
	if echoes != 1 {
		t.Fatalf("the lifecycle handlers saw %d settled legacy echoes, want one", echoes)
	}
	if held := readIssue(t, pool, key); held == nil || held.StoppedBy != parent || held.StopSeq != stop || held.Generation != 1 {
		t.Fatalf("the legacy Todo changed the inherited hold or generation: %+v", held)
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
