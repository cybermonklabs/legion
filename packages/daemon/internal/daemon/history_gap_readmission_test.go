package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

type gapReadmissionBoard struct {
	*rootReadmissionBoard
	missing      int64
	refuse       bool
	ranges       atomic.Int64
	refusedEvent atomic.Int64
}

func (b *gapReadmissionBoard) EventsPage(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
	page, err := b.xpBoard.EventsPage(ctx, key, after)
	if err != nil || key != xpRoot {
		return page, err
	}
	b.ranges.Add(1)
	if b.refuse {
		return dispatch.EventPage{}, &dispatch.Error{Status: http.StatusForbidden, Message: "the event range is unavailable"}
	}
	for i, raw := range page.Events {
		var event struct {
			Seq int64 `json:"seq"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			return dispatch.EventPage{}, err
		}
		if event.Seq == b.missing {
			page.Events = slices.Delete(page.Events, i, i+1)
			break
		}
	}
	return page, nil
}

func (b *gapReadmissionBoard) EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error) {
	page, err := b.EventsPage(ctx, key, after)
	return page.Events, err
}

func (b *gapReadmissionBoard) IssueEvent(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
	if key == xpRoot && id == b.refusedEvent.Load() {
		return nil, false, &dispatch.Error{Status: http.StatusForbidden, Message: "the exact Todo is unavailable"}
	}
	return b.xpBoard.IssueEvent(ctx, key, id)
}

func provePersonalDoneActor(event json.RawMessage) json.RawMessage {
	return json.RawMessage(strings.Replace(string(event), `"actor":{`, `"actor":{"proven":true,`, 1))
}

func TestAuthorizedRootTodoCarriesThePersonalDoneFailureAfterRestart(t *testing.T) {
	t.Parallel()
	for _, order := range []string{"listing first", "Todo first", "two missed closes"} {
		t.Run(order, func(t *testing.T) {
			t.Parallel()
			testAuthorizedRootTodoCarriesPersonalDone(t, order)
		})
	}
}

func testAuthorizedRootTodoCarriesPersonalDone(t *testing.T, order string) {
	t.Helper()
	const result, commit, check = "7ac44e3d-ff55-4eab-918b-336a1ab25c99", "8d393bec13e211a3d9c8d00b5ea2fa543897ebea", "production"
	ctx := t.Context()
	rig := newXPRig(t, xpShape{})
	if _, err := rig.pool.Exec(ctx, `update issues set parent = null, handout_seq = last_dispatch_seq where key = $1`, xpRoot); err != nil {
		t.Fatal(err)
	}
	openTree(t, rig.pool, "LEGION", xpRoot)
	rig.board.put(xpRoot, "in_progress", "", true)
	board := &gapReadmissionBoard{rootReadmissionBoard: &rootReadmissionBoard{xpBoard: rig.board, personal: true}, refuse: order != "Todo first"}
	rig.w.dispatch, rig.queue.client = board, board
	if order == "two missed closes" {
		storeReadmissionHistoryMove(rig.board, "issue.closed", record.DoneStatus, gcPerson, []string{"status", "closed_at"},
			map[string]any{"closed_at": time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC),
				"close": map[string]any{"disposition": "ordinary"}})
		storeReadmissionHistoryMove(rig.board, "issue.updated", "todo", gcPerson, []string{"status", "closed_at"},
			map[string]any{"closed_at": nil})
	}
	board.close = storeReadmissionHistoryMove(rig.board, "issue.closed", record.DoneStatus, gcPerson, []string{"status", "closed_at"},
		map[string]any{"closed_at": time.Date(2026, 12, 27, 12, 0, 2, 0, time.UTC),
			"close": map[string]any{"disposition": "ordinary", "production_results_pending": true}})
	rig.board.mu.Lock()
	key := gcEventKey{issue: xpRoot, id: board.close.Event}
	rig.board.events[key] = provePersonalDoneActor(rig.board.events[key])
	rig.board.mu.Unlock()
	if order != "two missed closes" {
		rig.read(board.close)
		if closed := rig.issue(); closed.Status != record.DoneStatus || closed.ClosedOnChecksAt != nil || closed.Generation != 1 {
			t.Fatalf("personal Done must close the original generation without verified-close state: %+v", closed)
		}
	}
	failure := rig.board.store(xpRoot, "result.recorded", gcPerson,
		map[string]any{"issue": xpRoot, "check_issue": xpRoot, "result_id": result, "check_block_id": check,
			"verdict": "fail", "commit_sha": commit, "after_personal_done": board.close.Revision})
	board.failures = []intake.IssueHint{failure}
	receiver := newPersonalDoneReceiver(t, rig.w, xpRoot)
	if !board.refuse {
		rig.read(failure)
	}
	receiver.expectSilent(t)
	board.todo = storeReadmissionHistoryMove(rig.board, "issue.updated", "todo", gcPerson, []string{"status", "closed_at"},
		map[string]any{"closed_at": nil})

	queue, err := newTaskIssueQueue(rig.w, board, rig.queue.apply)
	if err != nil {
		t.Fatal(err)
	}
	queue.life, queue.lifecycleHandlers = rig.w.life, rig.w.handlers
	rig.w.taskIssues, rig.queue, rig.w.caughtUp = queue, queue, nil
	if order == "Todo first" {
		rig.read(board.todo)
		reconcileRootListing(rig)
	} else {
		reconcileRootListing(rig)
		rig.read(board.todo)
	}
	if got := rig.issue(); got.Generation != 2 || got.NextChange != 2 || got.ReadmittedSeq != board.todo.Revision || got.ClosedOnChecksAt != nil {
		t.Fatalf("authorized Todo and replay must start one next change without a verified close: %+v", got)
	}
	start := supervise.Claim{Token: mustClaimToken(t, xpRoot, claim.RoleArchitect), Project: "legion",
		Tree: xpRoot, Issue: xpRoot, Role: claim.RoleArchitect, Generation: 2, ServingGeneration: 1,
		State: supervise.StateLaunching}
	if err := rig.w.checkArchitectProcessStart(ctx, start); err != nil {
		t.Fatalf("the authorized readmission refused its architect's launch: %v", err)
	}
	receiver.enqueueStart(t, rig.engine.StartPromotedArchitect)
	receiver.receive(t, result, commit, check)
	rig.read(board.todo)
	receiver.expectOne(t, result, commit, check)
	storeReadmissionHistoryMove(rig.board, "issue.updated", "backlog", gcPerson, []string{"status"}, nil)
	if err := rig.w.checkArchitectProcessStart(ctx, start); !errors.Is(err, supervise.ErrLaunchWaits) {
		t.Fatalf("the queued launch did not wait after a superseding person stop: %v", err)
	}
	failures, err := store.ReadOnly(ctx, rig.pool, "read the next change's failed checks", func(ctx context.Context, tx pgx.Tx) ([]record.Defect, error) {
		return record.NewStore().OpenDefects(ctx, tx, xpRoot)
	})
	if err != nil {
		t.Fatal(err)
	}
	var retained []record.Defect
	for _, got := range failures {
		if got.Kind == record.DefectKindCheck {
			retained = append(retained, got)
		}
	}
	if len(retained) != 1 || retained[0].Result != result || retained[0].Head != commit || retained[0].Check != check ||
		retained[0].CarriedBy != 2 {
		t.Fatalf("the next change must carry the exact production failure: %+v (%v)", failures, err)
	}
}

type personalDoneReceiver struct {
	issue  string
	token  claim.Token
	conn   *fake.Conn
	sup    *supervisor
	runner *outbox
}

func newPersonalDoneReceiver(t *testing.T, w *workflowRuntime, issue string) personalDoneReceiver {
	t.Helper()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	trees := openOutboxStore(t, w.pool)
	onTheClaimsStore(sup, trees, false)
	sup.deps.CheckProcessStart, sup.deps.RootTask = w.checkArchitectProcessStart, w.rootTask
	token := mustClaimToken(t, issue, claim.RoleArchitect)
	conn := fake.NewConn()
	sup.deps.Conns.(*fake.Conns).Register(token, conn)
	runner := &outbox{
		log: quietLogger(), pool: w.pool, dispatch: w.dispatch, dispatchProject: "LEGION", records: w.records,
		trees: trees, supervisor: sup, project: "legion", tokens: outboxTokens{}, stateDir: t.TempDir(),
		githubAPI: newBranchGitHub(t, nil, branchExists).url, now: func() time.Time { return time.Now().Add(time.Hour) },
		acts: outboxActs{provision: func(_ context.Context, req workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + req.Issue}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
	}
	return personalDoneReceiver{issue: issue, token: token, conn: conn, sup: sup, runner: runner}
}

func (r personalDoneReceiver) startRows(t *testing.T) []int64 {
	t.Helper()
	rows, err := r.runner.pool.Query(t.Context(), `select id from outbox
		where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = 'architect'
			and payload ? 'readmission'`, r.issue)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

func (r personalDoneReceiver) enqueueStart(t *testing.T, start func(context.Context, pgx.Tx, record.Issue) error) {
	t.Helper()
	if err := store.Transact(t.Context(), r.runner.pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := r.runner.records.Issue(ctx, tx, r.issue)
		if err != nil {
			return err
		}
		if issue == nil || issue.Readmitted() == nil || issue.StoppedBy != "" {
			return errors.New("the issue was not readmitted by its authorized Todo")
		}
		return start(ctx, tx, *issue)
	}); err != nil {
		t.Fatalf("queue the next authorized start of %s: %v", r.issue, err)
	}
}

func (r personalDoneReceiver) expectSilent(t *testing.T) {
	t.Helper()
	if starts, prompts := r.startRows(t), r.conn.Prompts(); len(starts) != 0 || len(prompts) != 0 {
		t.Fatalf("%s was started before its authorized Todo: rows=%v, deliveries=%+v", r.token, starts, prompts)
	}
}

func (r personalDoneReceiver) receive(t *testing.T, result, commit, check string) {
	t.Helper()
	ids := r.startRows(t)
	if len(ids) != 1 {
		t.Fatalf("%s has %v start rows after Todo; want one", r.token, ids)
	}
	runLeased(t, r.runner, ids[0])
	machine, ok := r.sup.Machine(r.token)
	if !ok {
		_, blocked, _ := rowUnder(t, r.runner.pool, ids[0])
		t.Fatalf("the scheduled start did not reach the architect %s: %s", r.token, blocked)
	}
	answerLaunch(t, t.Context(), machine, r.token, "architect-of-"+r.issue)
	testwait.Eventually(t, "the original issue's architect receives the failed check", func() bool {
		return slices.ContainsFunc(r.conn.Prompts(), func(p fake.Prompt) bool {
			return strings.Contains(p.Message, result)
		})
	})
	for _, prompt := range r.conn.Prompts() {
		if strings.Contains(prompt.Message, result) {
			if err := machine.Handle(t.Context(), supervise.StreamPromptResult{
				Claim: r.token, DeliveryID: prompt.DeliveryID, SendID: prompt.SendID,
				AgentInvoked: true, Status: "completed", Generation: machine.Claim().Generation,
			}); err != nil {
				t.Fatalf("acknowledge the architect's received prompt: %v", err)
			}
			break
		}
	}
	testwait.Returns(t, "the architect's prompt receipt to settle", machine.Wait)
	r.expectOne(t, result, commit, check)
}

func (r personalDoneReceiver) expectOne(t *testing.T, result, commit, check string) {
	t.Helper()
	if ids := r.startRows(t); len(ids) != 0 {
		t.Fatalf("%s still has unprocessed starts after delivery or Todo replay: %v", r.token, ids)
	}
	count := 0
	for _, prompt := range r.conn.Prompts() {
		if strings.Contains(prompt.Message, result) {
			if !strings.Contains(prompt.Message, commit) || !strings.Contains(prompt.Message, check) ||
				!strings.Contains(prompt.Message, r.issue) || strings.Count(prompt.Message, result) != 1 {
				t.Fatalf("the original architect received the wrong or repeated result: %q", prompt.Message)
			}
			count++
		}
	}
	if count != 1 {
		t.Fatalf("the original architect received the failure %d times", count)
	}
}

func TestAListingReadmitsARootAcrossAGapAfterItsVerifiedClose(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                                  string
		legacy, held, refuse, missedClose     bool
		listClose, closeOnly, restart, direct bool
		refuseExact, refuseClose              bool
		missing                               int64
	}{
		{name: "complete history"},
		{name: "older Dispatch with complete history", legacy: true},
		{name: "the range omits the close", missing: 2},
		{name: "the range omits the priority edit", missing: 3},
		{name: "a held root with a missing edit", missing: 3, held: true},
		{name: "closed listing with event ranges refused", refuse: true, listClose: true, closeOnly: true},
		{name: "Todo after a status-only close listing", refuse: true, listClose: true},
		{name: "Todo after a status-only close listing and restart", refuse: true, listClose: true, restart: true},
		{name: "direct Todo after a status-only close listing and restart", refuse: true, listClose: true, restart: true, direct: true},
		{name: "direct Todo after a status-only close when the exact close is unavailable", refuse: true, listClose: true, restart: true, direct: true, refuseClose: true},
		{name: "missed close and Todo with event ranges refused", refuse: true, missedClose: true},
		{name: "missed close and Todo after restart with event ranges refused", refuse: true, missedClose: true, restart: true},
		{name: "missed close and Todo with the exact Todo unavailable", refuseExact: true, missedClose: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig := newXPRig(t, xpShape{})
			if _, err := rig.pool.Exec(ctx, `update issues set parent = null, handout_seq = last_dispatch_seq where key = $1`, xpRoot); err != nil {
				t.Fatal(err)
			}
			rig.board.put(xpRoot, "in_progress", "", true)
			board := &gapReadmissionBoard{rootReadmissionBoard: &rootReadmissionBoard{xpBoard: rig.board, legacy: tc.legacy},
				missing: tc.missing, refuse: tc.refuse}
			rig.w.dispatch, rig.queue.client = board, board
			closed := storeReadmissionHistoryMove(rig.board, "issue.closed", record.DoneStatus, gcPerson, []string{"status", "closed_at"},
				map[string]any{"closed_at": time.Date(2026, 12, 27, 12, 0, 2, 0, time.UTC),
					"close": map[string]string{"disposition": "verified", "request_id": "34cfec54-94f1-4e10-b0f3-1b4407ecdaf9"}})
			board.close = closed
			if tc.listClose {
				reconcileRootListing(rig)
				got := rig.issue()
				if got.Status != record.DoneStatus || got.DispatchStatus != record.DoneStatus || got.ClosedOnChecksAt != nil ||
					got.LastDispatchSeq != closed.Revision || got.Generation != 1 || board.ranges.Load() != 0 || rig.queue.owesRetry() {
					t.Fatalf("the listing must record only the closed status without reading history: %+v, ranges=%d", got, board.ranges.Load())
				}
				if tc.closeOnly {
					return
				}
			} else if !tc.missedClose {
				rig.read(closed)
				if got := rig.issue(); !got.VerifiedClosedRoot() || got.LastDispatchSeq != closed.Revision || got.Generation != 1 {
					t.Fatalf("the daemon did not observe the verified close: %+v", got)
				}
			}
			if tc.held {
				if _, err := rig.pool.Exec(ctx, `update issues set stopped_by = key, stop_seq = $2 where key = $1`, xpRoot, closed.Revision); err != nil {
					t.Fatal(err)
				}
			}
			edit := storeReadmissionHistoryMove(rig.board, "issue.updated", record.DoneStatus, dispatch.Actor{Kind: "session", ID: "ses_other"},
				[]string{"priority"}, map[string]any{"priority": "high"})
			todo := storeReadmissionHistoryMove(rig.board, "issue.updated", "todo", gcPerson, []string{"status", "closed_at"}, map[string]any{"closed_at": nil})
			board.todo = todo
			if tc.refuseExact {
				board.refusedEvent.Store(todo.Event)
			}
			if tc.refuseClose {
				board.refusedEvent.Store(closed.Event)
			}
			if closed.Revision != 2 || edit.Revision != 3 || todo.Revision != 4 {
				t.Fatalf("expected close, edit and Todo at revisions 2, 3 and 4: %v %v %v", closed, edit, todo)
			}
			if tc.missing != 0 {
				omitted := closed
				if tc.missing == edit.Revision {
					omitted = edit
				}
				page, err := board.EventsPage(ctx, xpRoot, tc.missing-1)
				if err != nil {
					t.Fatal(err)
				}
				var hasTodo bool
				for _, raw := range page.Events {
					var event struct {
						ID int64 `json:"id"`
					}
					if err := json.Unmarshal(raw, &event); err != nil || event.ID == omitted.Event {
						t.Fatalf("the range still has the omitted event %d: %s, %v", omitted.Event, raw, err)
					}
					hasTodo = hasTodo || event.ID == todo.Event
				}
				if !hasTodo {
					t.Fatal("the gapped range does not contain Todo")
				}
				if _, found, err := board.IssueEvent(ctx, xpRoot, omitted.Event); err != nil || !found {
					t.Fatalf("the exact event %d remains available: found=%t, error=%v", omitted.Event, found, err)
				}
			}
			if tc.restart {
				queue, err := newTaskIssueQueue(rig.w, board, rig.queue.apply)
				if err != nil {
					t.Fatal(err)
				}
				queue.life, queue.lifecycleHandlers = rig.w.life, rig.w.handlers
				rig.w.taskIssues, rig.queue = queue, queue
				rig.w.caughtUp = nil
			}
			reads := board.ranges.Load()
			if tc.direct {
				rig.read(todo)
			} else {
				reconcileRootListing(rig)
				if tc.listClose {
					rig.pass()
					rig.settle()
				}
			}
			if got := rig.issue(); got.Generation != 2 || got.ReadmittedSeq != todo.Revision || got.LastDispatchSeq != todo.Revision ||
				(got.ClosedOnChecksAt != nil) == tc.listClose || got.StoppedBy != "" {
				t.Fatalf("listing did not admit generation 2 at Todo %d with the expected close evidence: %+v", todo.Revision, got)
			}
			board.refusedEvent.Store(0)
			rig.read(todo)
			if ranges := board.ranges.Load() - reads; (ranges > 0) != (tc.legacy || tc.refuseExact) {
				t.Errorf("listing and delivery read %d event ranges, expected ordered fallback %t", ranges, tc.legacy || tc.refuseExact)
			}
			if got := rig.issue(); got.Generation != 2 || got.ReadmittedSeq != todo.Revision ||
				got.LastDispatchSeq != todo.Revision || rig.queue.owesRetry() {
				t.Fatalf("late delivery moved the readmission at Todo %d or left a retry: %+v", todo.Revision, got)
			}
		})
	}
}

type gapStoppedRootBoard struct {
	*gapReadmissionBoard
	park, todo report.TaskLifecycleEvent
}

func (b *gapStoppedRootBoard) WorkflowSnapshot(ctx context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	snapshot, err := b.gapReadmissionBoard.WorkflowSnapshot(ctx, key)
	if err == nil && key == xpRoot {
		snapshot.Lifecycle.Last, snapshot.Lifecycle.Resumed = &b.park, &b.todo
	}
	return snapshot, err
}

func TestAStatusOnlyCloseWaitsWhenItsTodoCannotBeRead(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"reload", "a Todo notice with a later workflow revision"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig := newXPRig(t, xpShape{})
			if _, err := rig.pool.Exec(ctx, `update issues set parent = null, handout_seq = last_dispatch_seq where key = $1`, xpRoot); err != nil {
				t.Fatal(err)
			}
			rig.board.put(xpRoot, "in_progress", "", true)
			gap := &gapReadmissionBoard{rootReadmissionBoard: &rootReadmissionBoard{xpBoard: rig.board}, refuse: true}
			rig.w.dispatch, rig.queue.client = gap, gap
			park := storeReadmissionHistoryMove(rig.board, "issue.updated", "backlog", gcPerson, []string{"status"}, nil)
			close := storeReadmissionHistoryMove(rig.board, "issue.closed", record.DoneStatus, gcPerson, []string{"status", "closed_at"},
				map[string]any{"closed_at": time.Date(2026, 12, 27, 12, 0, 2, 0, time.UTC),
					"close": map[string]string{"disposition": "verified", "request_id": "34cfec54-94f1-4e10-b0f3-1b4407ecdaf9"}})
			gap.close = close
			reconcileRootListing(rig)
			if got := rig.issue(); got.Status != record.DoneStatus || got.ClosedOnChecksAt != nil || got.StoppedBy != "" ||
				got.LastDispatchSeq != close.Revision || got.Generation != 1 {
				t.Fatalf("expected a status-only close before Todo: %+v", got)
			}

			todo := storeReadmissionHistoryMove(rig.board, "issue.updated", "todo", gcPerson, []string{"status", "closed_at"}, map[string]any{"closed_at": nil})
			gap.todo = todo
			gap.refusedEvent.Store(todo.Event)
			person := report.TaskLifecycleActor{Kind: gcPerson.Kind, ID: gcPerson.ID}
			board := &gapStoppedRootBoard{
				gapReadmissionBoard: gap,
				park: report.TaskLifecycleEvent{ID: park.Event, Seq: park.Revision, By: xpRoot, BySeq: park.Revision,
					Status: "backlog", Cause: "backlog", Labeled: true, Actor: person},
				todo: report.TaskLifecycleEvent{ID: todo.Event, Seq: todo.Revision, By: xpRoot, BySeq: park.Revision,
					Status: "todo", Labeled: true, Actor: person, ClearsSeq: park.Revision},
			}
			rig.w.dispatch, rig.queue.client = board, board
			hint := todo
			if kind == "reload" {
				hint = intake.IssueHint{Issue: xpRoot, Revision: todo.Revision, Reload: true}
			} else {
				storeReadmissionHistoryMove(rig.board, "issue.updated", "todo", gcPerson, []string{"title"}, map[string]any{"title": "Revised title"})
			}
			reads := gap.ranges.Load()
			if err := rig.queue.reconcile(ctx, hint); err == nil {
				t.Error("the worker settled the Todo despite the unavailable reads")
			}
			if kind == "reload" && gap.ranges.Load() == reads {
				t.Error("the worker did not fall back to ordered history when the exact Todo was unavailable")
			}
			if got := rig.issue(); got.Status != record.DoneStatus || got.Generation != 1 || got.ReadmittedSeq != 0 ||
				got.LastDispatchSeq != close.Revision || got.ClosedOnChecksAt != nil {
				t.Errorf("the unread Todo changed the closed run: %+v", got)
			}
			id := intake.DispatchEventID(todo.Event)
			applied, err := intake.Applied(ctx, rig.pool, "dispatch", []string{id})
			if err != nil || applied[id] {
				t.Errorf("the worker recorded the unread Todo as applied: %v, %v", applied, err)
			}
		})
	}
}

func TestAStoppedRootTakesAPersonsTodoAfterAMissingEdit(t *testing.T) {
	t.Parallel()
	for _, first := range []string{"listing", "delivery"} {
		t.Run(first, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig := newXPRig(t, xpShape{})
			if _, err := rig.pool.Exec(ctx, `update issues set parent = null, handout_seq = last_dispatch_seq where key = $1`, xpRoot); err != nil {
				t.Fatal(err)
			}
			rig.board.put(xpRoot, "in_progress", "", true)
			base := &rootReadmissionBoard{xpBoard: rig.board}
			rig.w.dispatch, rig.queue.client = base, base
			park := storeReadmissionHistoryMove(rig.board, "issue.updated", "backlog", gcPerson, []string{"status"}, nil)
			rig.read(park)
			if got := rig.issue(); got.StoppedBy != xpRoot || got.LastDispatchSeq != park.Revision {
				t.Fatalf("the daemon did not observe the park: %+v", got)
			}
			edit := storeReadmissionHistoryMove(rig.board, "issue.updated", "backlog", gcPerson, []string{"title"}, map[string]any{"title": "Revised title"})
			todo := storeReadmissionHistoryMove(rig.board, "issue.updated", "todo", gcPerson, []string{"status"}, nil)
			person := report.TaskLifecycleActor{Kind: gcPerson.Kind, ID: gcPerson.ID}
			board := &gapStoppedRootBoard{
				gapReadmissionBoard: &gapReadmissionBoard{rootReadmissionBoard: base, missing: edit.Revision},
				park: report.TaskLifecycleEvent{ID: park.Event, Seq: park.Revision, By: xpRoot, BySeq: park.Revision,
					Status: "backlog", Cause: "backlog", Labeled: true, Actor: person},
				todo: report.TaskLifecycleEvent{ID: todo.Event, Seq: todo.Revision, By: xpRoot, BySeq: park.Revision,
					Status: "todo", Labeled: true, Actor: person, ClearsSeq: park.Revision},
			}
			rig.w.dispatch, rig.queue.client = board, board
			if first == "listing" {
				reconcileRootListing(rig)
			} else {
				rig.read(todo)
			}
			if got := rig.issue(); got.Generation != 2 || got.ReadmittedSeq != todo.Revision || got.StoppedBy != "" {
				t.Fatalf("%s left the root stopped or did not readmit at Todo %d: %+v", first, todo.Revision, got)
			}
			rig.read(todo)
			if reads := board.ranges.Load(); reads != 0 || rig.queue.owesRetry() {
				t.Fatalf("%s and repeat delivery read %d ranges and owe retry %t", first, reads, rig.queue.owesRetry())
			}
		})
	}
}

func TestWorkflowReadmissionFiltersLinkedRoots(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, tree, parent string
		bound              bool
		parentChange       int64
		keep               bool
	}{
		{name: "unlinked root", tree: xpRoot, parentChange: 3, keep: true},
		{name: "local parent", tree: xpRoot, parent: xpParent},
		{name: "task binding", tree: xpRoot, bound: true},
		{name: "parent edited after close", tree: xpRoot, parentChange: 5},
		{name: "bound child", tree: xpParent, parent: xpParent, bound: true, parentChange: 5, keep: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			local := &record.Issue{Key: xpRoot, Tree: tc.tree, Parent: record.ParentOf(tc.parent)}
			receipt := &report.TaskReadmission{Close: &report.TaskLifecycleEventRef{ID: 7003, Seq: 4}, ParentChangeSeq: tc.parentChange}
			shown := dispatch.WorkflowSnapshot{Issue: xpRoot, Lifecycle: &report.TaskLifecycle{CloseSeq: 4, Readmission: receipt}}
			if tc.bound {
				shown.Parent = &dispatch.WorkflowTaskReference{Issue: xpParent, TaskKey: "child"}
			}
			got := workflowReadmissionForIssue(shown, local)
			if got.Lifecycle.CloseSeq != 4 || shown.Lifecycle.Readmission != receipt ||
				(got.Lifecycle.Readmission != nil) != tc.keep {
				t.Fatalf("kept receipt %t, want %t, or changed original lifecycle: %+v", got.Lifecycle.Readmission != nil, tc.keep, shown.Lifecycle)
			}
		})
	}
}
