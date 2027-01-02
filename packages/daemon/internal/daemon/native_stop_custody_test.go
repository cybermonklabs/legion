package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/admit"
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

func TestTheNativeRouteRequiresAPersonsTodoAfterAStoppedRootsSpecApproval(t *testing.T) {
	t.Parallel()
	const key, spec = "LEGION-208", "the-spec"
	person := dispatch.Actor{Kind: "user", ID: "smoke"}
	for _, status := range []string{"backlog", "icebox"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
			putOutboxIssue(t, pool, records, record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key,
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Implementing,
				Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "A", HandedOver: true, LastDispatchSeq: 1})
			shown := dispatch.WorkflowSnapshot{Issue: key, Project: "LEGION", Open: true, Labeled: true}
			client := approvalBoard(key, spec, spec, person.ID, false)
			client.issue.Status, client.issue.Project, client.issue.ResolvedRepo = status, "LEGION", "acme/widgets"
			board := &nativeStopBoard{Client: client, events: map[int64]json.RawMessage{
				1003: issueEvent(key, 3, "artifact.approved", person, map[string]any{"artifact_id": spec, "version": 2, "kind": "person"}),
			}, rows: make(map[string]dispatch.Issue)}
			client.events = []json.RawMessage{board.events[1003]}
			admission := admit.New(records, engine, 2, "LEGION", quietLogger())
			queue := nativeStopQueue(t, pool, records, board, admit.Handlers(records, "LEGION", engine, admission)...)
			queue.work.engine, queue.work.admission = engine, admission
			move := func(seq int64, actor dispatch.Actor, to string) {
				t.Helper()
				board.events[1000+seq] = nativeStatusMove(key, seq, actor, to, nil)
				shown.Status, shown.Revision = to, seq
				current := client.issue
				current.Status, current.LastSeq = to, seq
				board.rows[key] = current
				if _, err := queue.applyLifecycle(ctx, shown, nativeLifecycleHint(key, seq), board.IssueEvent); err != nil {
					t.Fatalf("take %s at sequence %d: %v", to, seq, err)
				}
			}
			move(2, person, status)
			stopped := readIssue(t, pool, key)
			if stopped.StoppedBy != key || stopped.Status != status {
				t.Fatalf("premise: the person's move to %s left %+v", status, stopped)
			}
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				return records.PutGate(ctx, tx, record.DesignGate{Issue: key, ArtifactID: spec, LatestVersion: 2, ApprovedVersion: new(1)})
			}); err != nil {
				t.Fatal(err)
			}
			decoded, _, err := intake.DecodeDispatchEvent("LEGION", key, board.events[1003])
			if err != nil {
				t.Fatal(err)
			}
			approval := decoded.(intake.DispatchArtifact)
			approval.Issue = &client.issue
			applyFact(t, pool, "dispatch", "approved", approval, engine)

			var rows int
			if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'dispatch_status'`, key).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, dispatch: client, log: quietLogger(),
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
			if drained, _ := runner.drain(ctx, key, []record.OutboxKind{record.OutboxKindDispatchStatus}); !drained {
				t.Fatal("drain the root's status writes")
			}
			if rows != 0 || len(client.statuses) != 0 {
				t.Fatalf("the approval at %s queued %d status rows and wrote %v, want zero rows and writes", status, rows, client.statuses)
			}
			move(4, dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(key)}, "todo")
			if got := readIssue(t, pool, key); got.StoppedBy != key || got.Generation != stopped.Generation {
				t.Fatalf("an unowned daemon todo changed the stop or generation: %+v", got)
			}
			move(5, person, status)
			move(6, person, "todo")
			if got := readIssue(t, pool, key); got.StoppedBy != "" {
				t.Fatalf("the person's own todo did not clear the stop: %+v", got)
			}
		})
	}
}

// TestTheNativeRouteAcknowledgesAStoppedRootsControllerTodoWithoutResuming takes and replays the
// controller event that older Dispatch accepted. Since the issue already showed Todo, the person
// parks it again before making a Todo of their own.
func TestTheNativeRouteAcknowledgesAStoppedRootsControllerTodoWithoutResuming(t *testing.T) {
	t.Parallel()
	const key, ask = "LEGION-208", "the-kept-answer"
	const controllerSeq = 4
	person := dispatch.Actor{Kind: "user", ID: "smoke"}
	for _, parked := range []string{"backlog", "icebox"} {
		t.Run(parked, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			putOutboxIssue(t, pool, records, record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key,
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Implementing,
				Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "A", HandedOver: true, LastDispatchSeq: 1})
			board := &nativeStopBoard{events: map[int64]json.RawMessage{}, rows: make(map[string]dispatch.Issue)}
			restart := func() *taskIssueQueue {
				engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
				admission := admit.New(records, engine, 2, "LEGION", quietLogger())
				queue := nativeStopQueue(t, pool, records, board, admit.Handlers(records, "LEGION", engine, admission)...)
				queue.work.engine, queue.work.admission = engine, admission
				return queue
			}
			queue := restart()
			move := func(seq int64, actor dispatch.Actor, status string, fields map[string]any) {
				t.Helper()
				if fields == nil {
					fields = make(map[string]any)
				}
				fields["parent"] = nil
				board.events[1000+seq] = nativeStatusMove(key, seq, actor, status, fields)
				board.rows[key] = dispatch.Issue{Key: key, Project: "LEGION", Title: key, Status: status, LastSeq: seq,
					Rank: "A", HandedOver: true, Labels: []string{dispatch.LegionLabel}, ResolvedRepo: "acme/widgets"}
			}
			take := func(seq int64) bool {
				t.Helper()
				row := board.rows[key]
				shown := dispatch.WorkflowSnapshot{Issue: key, Project: "LEGION", Open: true, Labeled: true,
					Status: row.Status, Revision: row.LastSeq}
				resumed, err := queue.applyLifecycle(ctx, shown, nativeLifecycleHint(key, seq), board.IssueEvent)
				if err != nil {
					t.Fatalf("take event at sequence %d while Dispatch shows %s at %d: %v", seq, row.Status, row.LastSeq, err)
				}
				settleOwedPasses(t, pool, queue.lifecycleHandlers...)
				return resumed
			}
			move(2, person, parked, nil)
			take(2)
			stopped := readIssue(t, pool, key)
			if stopped.StoppedBy != key || stopped.Status != parked {
				t.Fatalf("premise: the person's move to %s left %+v", parked, stopped)
			}
			board.events[1003] = issueEvent(key, 3, "ask.answered", person, map[string]any{"id": ask, "kind": "question"})
			answer, _, err := intake.DecodeDispatchEvent("LEGION", key, board.events[1003])
			if err != nil {
				t.Fatal(err)
			}
			applyFact(t, pool, "dispatch", intake.DispatchEventID(1003), answer, queue.lifecycleHandlers...)
			settleOwedPasses(t, pool, queue.lifecycleHandlers...)
			var outboxBefore int64
			if err := pool.QueryRow(ctx, `select coalesce(max(id), 0) from outbox`).Scan(&outboxBefore); err != nil {
				t.Fatal(err)
			}
			move(controllerSeq, nativeReadmitController, "todo", nativeReadmitControllerFields())
			move(5, person, parked, nil)
			controllerID := intake.DispatchEventID(nativeLifecycleHint(key, controllerSeq).Event)
			for _, delivery := range []string{"delivery", "replay after restart"} {
				if take(controllerSeq) {
					t.Fatalf("%s of the controller's Todo reported a resume", delivery)
				}
				marked, err := intake.Applied(ctx, pool, "dispatch", []string{controllerID})
				if err != nil || !marked[controllerID] {
					t.Fatalf("%s of the controller's Todo has processed mark %t, error %v, want a durable acknowledgment", delivery, marked[controllerID], err)
				}
				got := readIssue(t, pool, key)
				if got.StoppedBy != key || got.StopSeq != stopped.StopSeq || got.Generation != stopped.Generation || got.Status != parked {
					t.Fatalf("%s of the controller's Todo changed the stopped issue: %+v", delivery, got)
				}
				var effects int
				if err := pool.QueryRow(ctx, `select count(*) from outbox where id > $1`, outboxBefore).Scan(&effects); err != nil || effects != 0 {
					t.Fatalf("%s of the controller's Todo queued %d outbox rows, error %v, want none", delivery, effects, err)
				}
				queue = restart()
			}
			take(5)
			move(6, person, "todo", nil)
			take(6)
			take(6)
			// Let the admission pass read the resumed root's rank and give it a slot.
			applyFact(t, pool, "test", "admission-after-persons-todo", intake.ControllerTick{}, queue.lifecycleHandlers...)
			drainFixtureRank(t, pool, queue.work.admission, &outboxDispatch{}, queue.lifecycleHandlers...)
			settleOwedPasses(t, pool, queue.lifecycleHandlers...)
			resumed := readIssue(t, pool, key)
			if resumed.StoppedBy != "" || resumed.Generation != stopped.Generation+1 || resumed.ReadmittedSeq != 6 {
				t.Fatalf("the person's Todo left %+v, want one new generation resumed at sequence 6", resumed)
			}
			var starts int
			var prompt string
			if err := pool.QueryRow(ctx, `select count(*), coalesce(min(payload->>'task'), '') from outbox
				where issue = $1 and id > $2 and kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = 'architect'`,
				key, outboxBefore).Scan(&starts, &prompt); err != nil {
				t.Fatal(err)
			}
			told := "dispatch://" + key + "/ask/" + ask + " (ask-answered by " + person.Name() + ")"
			if starts != 1 || !strings.Contains(prompt, told) {
				t.Fatalf("the person's Todo left the root at %s/%s and queued %d architect starts with prompt %q, want one naming the kept answer %q",
					resumed.Phase, resumed.Status, starts, prompt, told)
			}
		})
	}
}

// TestAWorkflowSnapshotKeepsARootStoppedUntilItsPersonsTodo recovers a missed park without event
// history. The snapshot holds the stop on both a parked root and a root that older Dispatch shows
// at the controller's Todo.
func TestAWorkflowSnapshotKeepsARootStoppedUntilItsPersonsTodo(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	person := report.TaskLifecycleActor{Kind: "user", ID: "smoke"}
	for _, parked := range []string{"backlog", "icebox"} {
		for _, legacy := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/legacy_todo=%t", parked, legacy), func(t *testing.T) {
				t.Parallel()
				ctx := t.Context()
				pool, records := isolatedOutboxPool(t), record.NewStore()
				putOutboxIssue(t, pool, records, record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key,
					Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Implementing,
					Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "A", HandedOver: true, LastDispatchSeq: 1})
				park := &report.TaskLifecycleEvent{ID: 1002, Seq: 2, Status: parked, Labeled: true,
					Cause: "backlog", By: key, BySeq: 2, Actor: person}
				snapshot := dispatch.WorkflowSnapshot{Issue: key, Project: "LEGION", Open: true, Labeled: true,
					Status: parked, Revision: 3, Lifecycle: &report.TaskLifecycle{Last: park, Holding: park, HoldSeq: 2}}
				if legacy {
					snapshot.Status = "todo"
				}
				board := &nativeRecoveryBoard{nativeStopBoard: &nativeStopBoard{}, snapshot: &snapshot,
					pageErr: errors.New("only the workflow snapshot is available")}
				recover := func() {
					t.Helper()
					engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
					admission := admit.New(records, engine, 2, "LEGION", quietLogger())
					queue := nativeStopQueue(t, pool, records, board, admit.Handlers(records, "LEGION", engine, admission)...)
					queue.work.engine, queue.work.admission = engine, admission
					if err := queue.recoverMissedTaskStop(ctx, snapshot, snapshot.Revision, 0, &missedStopScan{}, fromCursor); err != nil {
						t.Fatalf("recover %s from the workflow snapshot at %d: %v", key, snapshot.Revision, err)
					}
				}
				recover()
				held := readIssue(t, pool, key)
				if held.StoppedBy != key || held.StopSeq != 2 || held.Generation != 1 || held.Status != parked {
					t.Fatalf("the snapshot showing %s changed or lost the stop: %+v", snapshot.Status, held)
				}
				if legacy {
					park = &report.TaskLifecycleEvent{ID: 1004, Seq: 4, Status: parked, Labeled: true,
						Cause: "backlog", By: key, BySeq: 4, Actor: person}
					snapshot.Status, snapshot.Revision = parked, park.Seq
					snapshot.Lifecycle.Last, snapshot.Lifecycle.HoldSeq = park, park.Seq
					recover()
				}
				snapshot.Status = "todo"
				snapshot.Revision++
				snapshot.Lifecycle = &report.TaskLifecycle{Last: park, Resumed: &report.TaskLifecycleEvent{
					ID: 1000 + snapshot.Revision, Seq: snapshot.Revision, Status: "todo", Labeled: true, Actor: person,
					By: key, BySeq: 2, ClearsSeq: park.Seq,
				}}
				recover()
				recover()
				got := readIssue(t, pool, key)
				if got.StoppedBy != "" || got.Generation != held.Generation+1 || got.ReadmittedSeq != snapshot.Revision {
					t.Fatalf("the person's Todo recovered from the workflow snapshot left %+v, want one new generation", got)
				}
			})
		}
	}
}

func TestPersistedApprovalHandoverSettlesOnlyIfItsWriteAlreadyLanded(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, tc := range []struct {
		name      string
		phase     phase.Phase
		stoppedBy string
	}{
		{name: "marked stop", phase: phase.Done, stoppedBy: key},
		{name: "historical verification park", phase: phase.Verifying},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			testPersistedApprovalHandover(t, tc.phase, tc.stoppedBy)
		})
	}
}

func testPersistedApprovalHandover(t *testing.T, at phase.Phase, stoppedBy string) {
	t.Helper()
	const key, spec, person = "LEGION-208", "the-spec", "smoke"
	for _, status := range []string{"backlog", "icebox"} {
		for _, landed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/landed=%t", status, landed), func(t *testing.T) {
				t.Parallel()
				ctx := t.Context()
				pool, records := isolatedOutboxPool(t), record.NewStore()
				putOutboxIssue(t, pool, records, record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key,
					Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: at,
					Generation: 1, Status: status, DispatchStatus: status, Rank: "A", HandedOver: true, LastDispatchSeq: 2})
				if stoppedBy != "" {
					if _, err := pool.Exec(ctx, `update issues set stopped_by = $2, stop_seq = 2 where key = $1`, key, stoppedBy); err != nil {
						t.Fatal(err)
					}
				}
				write := record.PersonHandoverStatusWrite("todo", status)
				write.ApprovalSeq = 3
				row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, key, write, time.Now()))
				operation := fmt.Sprintf("legion:outbox:%d", row.ID)
				recordOwnWriteIn(t, pool, record.OwnWriteAsker{Issue: key, ReadingSeq: 3, Status: "todo",
					Requester: record.RequesterPerson, Person: person, Operation: operation})
				client := &keyedReplayDispatch{approvalStatusDispatch: approvalBoard(key, spec, spec, person, false), answers: map[string]dispatch.Issue{}}
				client.issue.Status = status
				want := map[int64]int64{3: 0}
				var requests []string
				if landed {
					client.issue.Status, client.issue.LastSeq = "todo", 4
					client.answers[operation] = client.issue
					want[3] = 4
					requests = []string{operation + " at 3"}
				}

				runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, dispatch: client, log: quietLogger(),
					owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
				if err := runner.execute(ctx, row); err != nil {
					t.Fatal(err)
				}
				runner.settle(ctx, row, nil)
				if len(client.statuses) != 0 || !slices.Equal(client.sends, requests) {
					t.Fatalf("fresh status writes = %v, keyed requests = %v; want no fresh writes and keyed requests %v",
						client.statuses, client.sends, requests)
				}
				if got := ownWriteLandings(t, pool, key); !maps.Equal(got, want) || outboxRowPending(t, pool, row.ID) {
					t.Fatalf("after settlement the outbox row must be finished and landings must be %v, got %v", want, got)
				}
				if landed {
					board := &nativeStopBoard{Client: client, events: map[int64]json.RawMessage{
						1004: nativeStatusMove(key, 4, dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(key)}, "todo", nil),
					}}
					engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
					queue := nativeStopQueue(t, pool, records, board, engine)
					queue.work.engine = engine
					shown := dispatch.WorkflowSnapshot{Issue: key, Project: "LEGION", Open: true, Labeled: true, Status: "todo", Revision: 4}
					if _, err := queue.applyLifecycle(ctx, shown, nativeLifecycleHint(key, 4), board.IssueEvent); err != nil {
						t.Fatal(err)
					}
					if got := readIssue(t, pool, key); got.StoppedBy != stoppedBy || got.Status != status || got.Generation != 1 {
						t.Fatalf("the recovered approval Todo changed the stopped root: %+v", got)
					}
				}
			})
		}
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
