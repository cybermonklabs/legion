package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/admit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch/dispatchtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

// The merge of a one-task root is one fact: the read of it moves the task to done and closes the
// root. The close's teardown would end the architect's session, and the task's end is addressed to
// that architect, so the order is the whole question. mergeClosesRootTask is that task.
const (
	mergeClosesRootTask     = "implement"
	mergeClosesRootSlot     = "implement-block"
	mergeClosesRootAttempt  = "run-implement"
	mergeClosesRootPlan     = "6f1c9d20-7b3e-4a58-9c4d-1e5a8b7306f2"
	mergeClosesRootRevision = 9
	mergeClosesRootEvent    = 12
	mergeClosesRootRequest  = "0f2d4a7c-9b61-4f0e-8a3b-5c6d7e8f9012"
)

// mergeClosesRootRead is Dispatch's workflow of the root at the merge: its one task holds the
// selected pass, its pull request is merged into a protected main, and the issue is closed done.
func mergeClosesRootRead(root record.Issue) dispatch.WorkflowSnapshot {
	task := dispatch.WorkflowTask{ID: mergeClosesRootTask, Role: "implementer", Type: "implementation", Merges: new(true)}
	return dispatch.WorkflowSnapshot{
		Issue: root.Key, Project: root.Project, Revision: mergeClosesRootRevision, Open: false,
		Status: record.DoneStatus, Labeled: true,
		Plan: &dispatch.WorkflowPlan{ID: mergeClosesRootPlan, Generation: 1, Source: "owner", Version: new(1),
			Tasks: []dispatch.WorkflowTask{task}},
		Tasks: []dispatch.WorkflowTaskSlot{{ID: mergeClosesRootTask, Key: mergeClosesRootSlot, Role: "implementer",
			Attempt: mergeClosesRootAttempt}},
		Attempts: []dispatch.WorkflowAttempt{{ID: mergeClosesRootAttempt, Task: mergeClosesRootTask, TaskKey: mergeClosesRootSlot,
			Definition: task, Current: true, Decision: "pass", PassStands: true, Delivered: true}},
		PullRequests: []dispatch.WorkflowPull{{Repository: root.GitHubRepo, Number: 42,
			Head: "a1b2c3d4e5f60718293a4b5c6d7e8f9001122334", Merge: "b2c3d4e5f60718293a4b5c6d7e8f900112233445",
			State: "merged", Base: root.DefaultBranch, Protected: true}},
	}
}

// mergeClosesRootBoard answers the two reads the merge's close asks of Dispatch: the workflow above
// and the issue.closed event that carries the verified close. Any other request fails the test
// rather than being answered with a shape nothing in the daemon asked for.
func mergeClosesRootBoard(t *testing.T, root record.Issue, at time.Time) *dispatch.HTTPClient {
	t.Helper()
	snapshot := mergeClosesRootRead(root)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/issues/"+root.Key+"/workflow":
			_ = json.NewEncoder(w).Encode(snapshot)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/issues/"+root.Key+"/events" &&
			r.URL.Query().Get("ids") == strconv.Itoa(mergeClosesRootEvent):
			_ = json.NewEncoder(w).Encode(dispatchtest.Page(r.URL.Query(), []map[string]any{{
				"id": mergeClosesRootEvent, "seq": mergeClosesRootRevision, "type": "issue.closed",
				"issue_key": root.Key, "project": root.Project, "created_at": at,
				"actor": map[string]any{"kind": "session", "id": dispatch.DaemonSession(root.Project)},
				"payload": map[string]any{"key": root.Key, "status": record.DoneStatus, "title": root.Title,
					"rank": root.Rank, "labels": []string{"legion"}, "resolved_repo": root.Repo, "closed_at": at,
					"close": map[string]string{"disposition": "verified", "request_id": mergeClosesRootRequest}},
			}}))
		default:
			t.Errorf("unexpected Dispatch request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return dispatch.New(server.URL, api.DaemonAPIVersion(), nil)
}

// queuedTaskFinishedRows reads the ids of the task-finished notice rows the daemon has queued for
// issue, oldest first.
func queuedTaskFinishedRows(t *testing.T, pool *store.Pool, issue string) []int64 {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select id from outbox where issue = $1 and kind = $2 and payload->>'kind' = $3 order by id`,
		issue, string(record.OutboxKindNotice), taskFinishedKind)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

// closeTeardownRows names, oldest first, the rows of issue that a task-finished notice holds and
// that the outbox would otherwise run at now: the issue's suspension, its linger close and the end
// of its architect's session. The shapes are spelled out here, not built from the daemon's own
// predicate: a probe that shares the production expression moves with a change to it and can never
// report one.
func closeTeardownRows(t *testing.T, pool *store.Pool, issue string, now time.Time) (ids []int64, named []string) {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select id, kind, coalesce(payload->>'op', ''), coalesce(payload->>'role', '')
		from outbox where issue = $1 and next_at <= $2
		and (kind in ('issue_suspend', 'linger_close')
			or (kind = 'supervise' and payload->>'op' in ('end_session', 'issue_close') and coalesce(payload->>'role', '') = 'architect'))
		order by id`, issue, now)
	if err != nil {
		t.Fatal(err)
	}
	type row struct {
		id             int64
		kind, op, role string
	}
	read, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
		var got row
		err := r.Scan(&got.id, &got.kind, &got.op, &got.role)
		return got, err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, got := range read {
		ids = append(ids, got.id)
		if got.kind == string(record.OutboxKindSupervise) {
			named = append(named, got.kind+"/"+got.op+"/"+got.role)
			continue
		}
		named = append(named, got.kind)
	}
	return ids, named
}

// heldBehind names the rows the state's held-rows read shows waiting on row, in the same spelling
// as closeTeardownRows.
func heldBehind(t *testing.T, pool *store.Pool, records record.Store, project, issue string, row int64, now time.Time) []string {
	t.Helper()
	held, err := store.ReadOnly(t.Context(), pool, "read the rows held behind the task's notice", func(ctx context.Context, tx pgx.Tx) ([]record.HeldRow, error) {
		return records.HeldRows(ctx, tx, project, issue, now)
	})
	if err != nil {
		t.Fatal(err)
	}
	var waiting []string
	for _, waits := range held {
		if waits.WaitsOn != row {
			continue
		}
		if waits.Kind != record.OutboxKindSupervise {
			waiting = append(waiting, string(waits.Kind))
			continue
		}
		payload, err := record.DecodeOutboxPayload(waits.OutboxRow)
		if err != nil {
			t.Fatal(err)
		}
		stop, ok := payload.(record.SuperviseRequest)
		if !ok {
			t.Fatalf("outbox row %d is a supervise row that decodes as %T", waits.ID, payload)
		}
		waiting = append(waiting, string(waits.Kind)+"/"+string(stop.Op)+"/"+string(stop.Role))
	}
	return waiting
}

// outboxSaidOfNotices gathers the outbox's own log lines about notices and task ends, so a failure
// says what the daemon decided and not only what the listener did not receive.
func outboxSaidOfNotices(logged string) []string {
	var said []string
	for line := range strings.SplitSeq(logged, "\n") {
		if strings.Contains(line, "notice") || strings.Contains(line, "task end") {
			said = append(said, line)
		}
	}
	return said
}

// taskEndMark reads the mark (record.NoticeTaskFinished.Mark) that the commit queueing the task end
// in row spent, which every copy of that end carries.
func taskEndMark(ctx context.Context, pool *store.Pool, row int64) (string, error) {
	var mark string
	err := pool.QueryRow(ctx, `select coalesce(payload->'taskFinished'->>'mark', '') from outbox where id = $1`, row).Scan(&mark)
	return mark, err
}

// taskEndRowsQueued names, oldest first, the task-finished notice rows of issue that hold the end
// first queued in row: that row itself, or a copy of it (its resend_of names row, or it carries the
// end's mark). It returns its error rather than failing the test, so a reading deferred past a fatal
// check still reports what it found.
func taskEndRowsQueued(ctx context.Context, pool *store.Pool, issue string, row int64, mark string) ([]string, error) {
	rows, err := pool.Query(ctx, `select id, coalesce((payload->>'resend_of')::bigint, 0),
		coalesce((payload->'taskFinished'->>'closeFreed')::boolean, false), attempts, next_at
		from outbox where issue = $1 and kind = $2 and payload->>'kind' = $3
			and (id = $4 or (payload->>'resend_of')::bigint = $4 or payload->'taskFinished'->>'mark' = $5)
		order by id`, issue, string(record.OutboxKindNotice), taskFinishedKind, row, mark)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (string, error) {
		var id, of int64
		var freed bool
		var attempts int
		var due time.Time
		if err := r.Scan(&id, &of, &freed, &attempts, &due); err != nil {
			return "", err
		}
		return fmt.Sprintf("row %d (copy of %d, close freed %t, attempts %d, due %s)", id, of, freed, attempts,
			due.UTC().Format(time.RFC3339Nano)), nil
	})
}

// TestTheMergeThatClosesTheRootStillTellsItsLastTask drives a one-task root whose merge moves the
// task to done and closes the root in one fact: one read of Dispatch writes the task's end for the
// architect and, after it, the teardown that ends that architect's session. The test forces the
// suspension to run first: the outbox's test hold (outbox.hold, applied in runRow) defers the
// task-finished notice row while the lifecycle lane runs. The ordering rule
// (taskFinishedHoldsClose in record/store.go) is what keeps the teardown behind the notice all the
// same, so the architect is still there to be told. Once the state's held-rows read shows the
// teardown waiting on the notice, the hold lets the notice through: it is published once to the
// root architect's role topic, and only the run after that suspends the architect. However the
// test ends, a deferred reading then checks that the end was delivered or is still queued for the
// role, never finished undelivered.
func TestTheMergeThatClosesTheRootStillTellsItsLastTask(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	at := time.Now().UTC().Truncate(time.Microsecond)

	root := podIssueRecord()
	root.HandedOver = true
	root.DispatchStatus = "in_progress"
	root.LastDispatchSeq = mergeClosesRootRevision - 1
	putOutboxIssue(t, pool, records, root)
	recordOutboxWrites(t, pool)
	trees := outboxTreeStore(t, pool, root.Key)

	// The root's architect, working and holding the session a real notice listener answers for.
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	onTheClaimsStore(sup, trees, false)
	architect := mustClaimToken(t, root.Key, claim.RoleArchitect)
	const session = "ses_architect"
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: architect, Project: "legion",
		Tree: root.Tree, Issue: root.Key, Role: claim.RoleArchitect, State: supervise.StateWorking, Session: session})
	if err != nil {
		t.Fatalf("create the working architect: %v", err)
	}
	listener := newNoticeListener()
	listener.holds(string(architect), session)
	envoy := httptest.NewServer(listener)
	t.Cleanup(envoy.Close)
	topic := architectTopic(t, root.Key)

	// One fact: the merge Dispatch reports, read once by a new issue worker.
	client := mergeClosesRootBoard(t, root, at)
	engine := workflow.New(records, workflow.Config{Project: root.Project, Repositories: testRepositories, Linger: time.Hour},
		quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 2, root.Project, quietLogger())
	work := &workflowRuntime{pool: pool, bootStore: trees, records: records, engine: engine, dispatch: client,
		dispatchProject: root.Project, projectID: "legion", log: quietLogger(), now: time.Now,
		issueReconcileWake: make(chan struct{}, 1)}
	queue, err := newTaskIssueQueue(work, client, func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	queue.lifecycleHandlers = admit.Handlers(records, root.Project, engine, admission)
	if err := queue.reconcile(ctx, intake.IssueHint{Issue: root.Key, Revision: mergeClosesRootRevision,
		Event: mergeClosesRootEvent, Kind: "issue.closed"}); err != nil {
		t.Fatalf("read the merge that closes %s: %v", root.Key, err)
	}

	// The outbox's clock starts after the merge's rows were written, so each of them is due.
	clock := time.Now().UTC().Add(time.Second)
	notices := queuedTaskFinishedRows(t, pool, root.Key)
	closes, named := closeTeardownRows(t, pool, root.Key, clock)
	if len(notices) != 1 || len(closes) == 0 {
		t.Fatalf("the merge queued %d task-finished notice(s) and the due teardown rows %v; want the one end of %s and a teardown to hold behind it",
			len(notices), named, mergeClosesRootTask)
	}
	notice := notices[0]
	if closes[0] < notice {
		t.Fatalf("the merge queued teardown row %d before the task's notice %d, so no ordering rule could hold it: rows %v", closes[0], notice, named)
	}
	if closed := readIssue(t, pool, root.Key); closed == nil || closed.Phase != phase.Done || !closed.Lingers() {
		t.Fatalf("after the merge the record holds %+v, want the root closed and lingering: the teardown this test orders is that close's", closed)
	}
	t.Logf("the merge wrote notice row %d and the teardown rows %v", notice, named)
	mark, err := taskEndMark(ctx, pool, notice)
	if err != nil || mark == "" {
		t.Fatalf("read the mark the merge spent for the end in row %d: %q (%v), want the mark its queueing spent", notice, mark, err)
	}

	// The outbox that delivers to the listener, on a clock the test moves, with the hold on the
	// task's end. deferred counts the runs the hold turned the notice away, and logged keeps what
	// the outbox itself said about the notice.
	var holding atomic.Bool
	var deferred atomic.Int64
	holding.Store(true)
	now := func() time.Time { return clock }
	logged := &syncBuffer{}
	runner := &outbox{pool: pool, records: records, dispatchProject: root.Project, project: "legion",
		log:     slog.New(slog.NewJSONHandler(logged, &slog.HandlerOptions{Level: slog.LevelDebug})),
		notices: notify.New(envoy.URL, ""), supervisor: sup, trees: trees, tokens: outboxTokens{}, stateDir: t.TempDir(),
		dispatch: &outboxDispatch{issue: dispatch.Issue{Key: root.Key, Status: record.DoneStatus}},
		handlers: []intake.Handler{engine, admission}, now: now, coreNow: now,
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint,
		hold: func(row record.OutboxRow) bool {
			if !holding.Load() || row.ID != notice {
				return false
			}
			deferred.Add(1)
			return true
		},
	}

	// The end is owed to the root's architect role (task_end_owed.go), whatever the order checks
	// below find: a session of the role takes it, or a row of it, its own or a copy, stays queued.
	// The reading is deferred, so it runs after a fatal check too: a run in which the teardown went
	// first and the architect stopped still shows whether the outbox kept the end or finished it
	// undelivered.
	defer func() {
		ended := taskEndNotice{Task: mergeClosesRootTask, Ended: "done"}
		delivered := 0
		for _, end := range receivedTaskEnds(t, listener.acceptedOn(topic)) {
			if end == ended {
				delivered++
			}
		}
		queued, err := taskEndRowsQueued(ctx, pool, root.Key, notice, mark)
		if err != nil {
			t.Errorf("read the rows of the end of %s first queued in row %d: %v", mergeClosesRootTask, notice, err)
			return
		}
		spent, err := store.ReadOnly(ctx, pool, "read the end's mark", func(ctx context.Context, tx pgx.Tx) (bool, error) {
			return records.Processed(ctx, tx, "dispatch-task-finished", mark)
		})
		if err != nil {
			t.Errorf("read the mark %s of the end of %s: %v", mark, mergeClosesRootTask, err)
			return
		}
		switch {
		case delivered > 0:
			t.Logf("the end of %s was delivered: %d publishes on %s carried it; the rows of it still queued are %v, and its mark is spent=%t",
				mergeClosesRootTask, delivered, topic, queued, spent)
		case len(queued) > 0:
			t.Logf("the end of %s is still owed: no publish on %s carried it, the rows %v of it are queued, and its mark is spent=%t; the outbox said %v",
				mergeClosesRootTask, topic, queued, spent, outboxSaidOfNotices(logged.String()))
		default:
			t.Errorf("the end of %s was finished undelivered: no publish on %s carried it and no row of it is queued (its mark is spent=%t), want it delivered or still queued for the role; the outbox said %v",
				mergeClosesRootTask, topic, spent, outboxSaidOfNotices(logged.String()))
		}
	}()

	// The lifecycle lane runs with the task's end held back. The suspension does not run: the
	// ordering rule holds every teardown row behind the notice, and the architect still works.
	// These two readings are errors, not fatal: a run that suspends the architect here goes on to
	// show what that costs the notice.
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the outbox while the task's end is held: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if deferred.Load() == 0 {
		t.Fatalf("the hold turned the task's end away %d times in a run that offered it nothing: this run published nothing because it ran nothing",
			deferred.Load())
	}
	if got := listener.acceptedOn(topic); len(got) != 0 {
		t.Fatalf("the held notice reached %s as %+v, want nothing published while the hold stands", topic, got)
	}
	if got := storedClaimState(t, pool, architect); got == supervise.StateQueued {
		t.Errorf("the architect of %s is %s while its last task's end is still in the outbox: the suspension ran before the notice", root.Key, got)
	}
	if got := heldBehind(t, pool, records, root.Project, root.Key, notice, clock); !slices.Equal(got, named) {
		t.Errorf("the held-rows read shows %v waiting on the task's notice %d, want every teardown row the merge queued, %v", got, notice, named)
	}

	// The hold lets the notice through. It is published once, to the root architect's role topic,
	// and the architect is still there to take it.
	holding.Store(false)
	clock = clock.Add(time.Minute)
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the outbox once the hold lets the notice through: %v", err)
	}
	accepted := listener.acceptedOn(topic)
	want := []taskEndNotice{{Task: mergeClosesRootTask, Ended: "done"}}
	if got := receivedTaskEnds(t, accepted); !slices.Equal(got, want) || len(accepted) != 1 {
		t.Fatalf("%s received %+v (%d publishes), want the one end %+v on its role topic; the outbox said %v",
			topic, got, len(accepted), want, outboxSaidOfNotices(logged.String()))
	}
	if got := storedClaimState(t, pool, architect); got == supervise.StateQueued {
		t.Fatalf("the architect of %s is %s in the run that published its task's end, want it still live when it was told", root.Key, got)
	}
	if rows := writtenNotices(t, pool, root.Key, taskFinishedKind); len(rows) != 1 ||
		rows[0].TaskFinished == nil || rows[0].TaskFinished.Task != mergeClosesRootTask || rows[0].TaskFinished.Ended != "done" {
		t.Fatalf("the daemon wrote %+v for the merged task, want its one done end", rows)
	}

	// Only now does the teardown run, and the architect's claim reads suspended.
	clock = clock.Add(time.Minute)
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the teardown the notice held: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if got := storedClaimState(t, pool, architect); got != supervise.StateQueued {
		t.Fatalf("after its last task's end the architect of %s is %s, want it suspended by the close the notice held", root.Key, got)
	}
	if got := listener.acceptedOn(topic); len(got) != 1 {
		t.Fatalf("%s received %d publishes once the teardown ran, want the one task-finished notice: %+v", topic, len(got), got)
	}
}

// moveTaskEndBehindTheClose moves the task end of a newTaskFinishedTeardownRig behind
// the three teardowns that rig queues after it: the same end is queued again after them and the
// row queued first is deleted, so the outbox holds the close first and the end after, the order
// the ordering rule (taskFinishedHoldsClose in record/store.go) does not hold. It fails the test
// unless every teardown row was queued before the end.
func moveTaskEndBehindTheClose(rig *taskFinishedBoundRig) {
	rig.t.Helper()
	end := rig.noticePayload()
	first := rig.notice
	rig.notice = rig.queue(mustOutboxRow(rig.t, taskFinishedBoundIssue, end, rig.clock))
	if _, err := rig.pool.Exec(context.Background(), `delete from outbox where id = $1`, first); err != nil {
		rig.t.Fatalf("delete the end %d queued before the teardowns: %v", first, err)
	}
	for _, teardown := range []int64{rig.ending, rig.suspending, rig.closing} {
		if teardown > rig.notice {
			rig.t.Fatalf("teardown row %d was queued after the end %d, want every teardown queued before it", teardown, rig.notice)
		}
	}
}

// TestATaskEndQueuedAfterTheCloseReachesTheRolesNextHolder drives a task end
// queued after the close's three teardown rows: the end of the architect's session, the issue's
// suspension and its linger close. The ordering rule (taskFinishedHoldsClose in record/store.go)
// holds a teardown only behind an end queued before it, so with this end queued and its close not
// freed the three teardowns are due at once, and the lifecycle lane runs them for real: the end of
// the architect's session stops its claim and the linger close closes the tree through the
// workflow engine. The end is offered only then, to an architect that stopped with its finished
// tree, the branch of the delivery that ends a notice on a session that is gone (deliverNotice).
// The end must not be dropped there: the branch runs and says so, the outbox keeps the end queued
// (keepTaskEnd) without offering it to anyone, and the session that next holds the role takes it
// once.
func TestATaskEndQueuedAfterTheCloseReachesTheRolesNextHolder(t *testing.T) {
	t.Parallel()
	rig := newTaskFinishedTeardownRig(t)
	moveTaskEndBehindTheClose(rig)
	if end := rig.noticePayload(); end.TaskFinished.CloseFreed {
		t.Fatalf("the end %d is queued with its close freed, want a close it could hold: %+v", rig.notice, end.TaskFinished)
	}
	if !rig.closeIsDue() {
		t.Fatalf("with the end %d queued after the teardowns of %s, the teardowns are held, want them due: an end holds only the teardowns queued after it",
			rig.notice, taskFinishedBoundIssue)
	}

	// The linger close queues the rows that close the tree at the engine's clock, the wall clock
	// (workflow.Config.Clock is unset), which runs ahead of the rig's. The teardowns run a minute
	// on, so those rows are due as well.
	rig.clock = time.Now().UTC().Add(time.Minute).Truncate(time.Microsecond)
	rig.runTeardownLanes()
	rig.wantArchitectStoppedWithTree("after the teardowns ran")
	if closed := linesOf(t, rig.logs, "workflow: linger closed the tree"); len(closed) != 1 {
		t.Fatalf("the teardowns logged %d linger closes, want the tree closed once by the engine:\n%s", len(closed), rig.logs.String())
	}

	rig.run("at the end's first attempt, after the teardowns ran")
	if lost := sleepLines(t, rig.logs, taskEndStoppedCause); len(lost) != 1 {
		t.Fatalf("at the end's first attempt the outbox logged %d lines %q for %q, want the stopped architect's branch reached once:\n%s",
			len(lost), taskEndOwedLine, taskEndStoppedCause, rig.logs.String())
	}
	rig.wantEndKept("after the architect's session ended,")
	rig.wantAttempts("at the end's first attempt, after the teardowns ran,", 0)

	// A respawn of the role resumes its agent session (supervise refuses any other), so the next
	// holder registers as the session that stopped.
	rig.relaunchArchitect("ses-architect")
	rig.publisher.live.Store(true)
	rig.clock = rig.noticeNextAt()
	rig.run("once the next session holds the role")
	_, delivered := rig.publisher.snapshot()
	topic := architectTopic(t, taskFinishedBoundIssue)
	if len(delivered) != 1 || delivered[0].topic != topic {
		t.Fatalf("once the next session holds the role the publisher delivered %+v, want the task end taken once on %s:\n%s",
			delivered, topic, rig.logs.String())
	}
	if taken, ok := delivered[0].payload.(record.Notice); !ok || !isTaskEnd(taken) || taken.TaskFinished.Task != "work" || taken.TaskFinished.Ended != "done" {
		t.Fatalf("the next session took %+v, want the end of task work, done", delivered[0].payload)
	}
	if rows := rig.noticeRows(); rows != 0 {
		t.Fatalf("after the delivery the outbox holds %d notice rows, want the delivered end finished", rows)
	}
}
