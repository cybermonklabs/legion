package daemon

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// These cases take a person's stop of a parent, P (gcParent), after an authorized Dispatch writer
// moved one of its children, M, to another root, Q, and through to the launcher. The daemon keeps no
// parent of its own that the move changes: its records still place M in P's tree, and the stop walks
// Dispatch's children instead (lifecycleIssues, workflow.StopWalk). The tree, all in this project:
//
//	gcParent (P) ─┬─ gcSibling ── smlGrandchild   running, a member of P's tree
//	              ├─ gcStopped ── gcMiddle (closed) ── gcGrandchild   running, a tree of its own
//	              ├─ smlCancelled   cancelled by its managing parent; its shutdown waits in the outbox
//	              └─ smlMoved       moved under smlNewParent (Q) in Dispatch, running on its first run
//
// P, gcSibling, smlGrandchild, gcGrandchild, smlCancelled and smlMoved each run a local agent the
// supervisor launched. P, smlGrandchild, gcGrandchild and smlCancelled each also hold a start queued
// before the stop, which only reaches the launcher after it.
const (
	smlMoved      = "LEGION-560"
	smlNewParent  = "LEGION-561"
	smlGrandchild = "LEGION-562"
	smlCancelled  = "LEGION-563"
)

type smlRig struct {
	*gcRig
	rt      *fake.Runtime
	sup     *supervisor
	runner  *outbox
	tokens  map[string]claim.Token
	started map[string]record.OutboxRow
}

func newSMLRig(t *testing.T) *smlRig {
	t.Helper()
	r := &smlRig{gcRig: newGCRig(t, gcLocal, gcShapes[0], gcParent, ""), tokens: map[string]claim.Token{}, started: map[string]record.OutboxRow{}}
	r.queue.work.dispatch = sjsBoard{r.board}
	put := func(key, parent, rank string) {
		putOutboxIssue(t, r.pool, r.records, r.running(key, gcParent, parent, rank))
		r.board.put(key, "in_progress", parent, false)
	}
	put(smlMoved, gcParent, "Y9")
	put(smlGrandchild, gcSibling, "W1")
	put(smlCancelled, gcParent, "V1")
	r.board.put(smlNewParent, "in_progress", "", true)
	for _, key := range []string{gcSibling, smlMoved, smlGrandchild} {
		if _, err := r.pool.Exec(t.Context(), `insert into flow_runs (project, issue, began_at, began_by)
			values ('LEGION', $1, now(), 'admission')`, key); err != nil {
			t.Fatalf("open the flow run of %s: %v", key, err)
		}
	}

	trees := outboxTreeStore(t, r.pool, gcParent, gcGrandchild)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Store = trees
	r.rt, r.sup = rt, sup
	r.runner = &outbox{dispatchProject: "LEGION", pool: r.pool, records: r.records, supervisor: sup, trees: trees, tokens: outboxTokens{},
		project: "legion", stateDir: t.TempDir(), notices: &outboxPublisher{}, now: time.Now, log: quietLogger(),
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		acts: outboxActs{provision: func(_ context.Context, request workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + request.Issue}, nil
		}}}
	// The rig's seed records a working implementer row for P, its sibling and the grandchild beneath
	// the closed intermediate; each is launched here instead, so the launcher holds its process.
	if _, err := r.pool.Exec(t.Context(), `delete from claims where issue = any($1)`, []string{gcParent, gcSibling, gcGrandchild}); err != nil {
		t.Fatalf("clear the seeded claims: %v", err)
	}
	for key, tree := range map[string]string{gcParent: gcParent, gcSibling: gcParent, gcGrandchild: gcGrandchild,
		smlMoved: gcParent, smlGrandchild: gcParent, smlCancelled: gcParent} {
		r.tokens[key] = mustClaimToken(t, key, claim.RoleImplementer)
		launchedClaimAs(t, sup, tree, key, claim.RoleImplementer, "ses-"+key, r.tokens[key])
	}
	for key, tree := range map[string]string{gcParent: gcParent, gcGrandchild: gcGrandchild, smlGrandchild: gcParent, smlCancelled: gcParent} {
		row := mustOutboxRow(t, key, record.SuperviseRequest{Op: "start", Tree: tree, Role: claim.RoleImplementer, Generation: 1}, time.Now())
		enqueueOutbox(t, r.pool, r.records, row)
		// The start is held until after the parent's stop: the launcher reaches it only once deliver
		// makes it due.
		if err := r.pool.QueryRow(t.Context(), `update outbox set next_at = now() + interval '1 day'
			where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' returning id`, key).Scan(&row.ID); err != nil {
			t.Fatalf("hold the queued start of %s: %v", key, err)
		}
		r.started[key] = row
	}
	return r
}

// reparent puts key under parent in Dispatch and answers the notification of the issue.updated
// event Dispatch stores for it, which names parent among the changed fields (gcBoard.reparent).
func (r *smlRig) reparent(key, parent string) intake.IssueHint {
	r.board.mu.Lock()
	r.board.issues[key].parent = parent
	status := r.board.issues[key].status
	r.board.mu.Unlock()
	return r.board.store(key, "issue.updated", gcPerson, map[string]any{"key": key, "title": key, "status": status, "rank": "Y",
		"labels": []string{}, "resolved_repo": gcRepo, "changed": []string{"parent"}, "parent": parent})
}

// restart is the engine's restart: the issue worker settles and stops, and a new one with nothing
// kept in memory reads the same records and board, then runs the daemon's walk.
func (r *smlRig) restart() {
	r.t.Helper()
	r.settle()
	r.halt()
	r.start()
	r.queue.work.dispatch = sjsBoard{r.board}
	r.walk()
}

// cancel closes smlCancelled as its managing parent's cancellation, as Dispatch stores it and the
// workflow applies it. The shutdown it queues waits in the outbox until run.
func (r *smlRig) cancel() []int64 {
	t := r.t
	t.Helper()
	r.board.setStatus(smlCancelled, record.DoneStatus)
	engine, ok := r.queue.lifecycleHandlers[0].(*workflow.Engine)
	if !ok {
		t.Fatalf("premise: the issue worker's lifecycle handler is %T, want the workflow engine", r.queue.lifecycleHandlers[0])
	}
	applyFact(t, r.pool, "dispatch", "cancelled-close-"+smlCancelled, intake.DispatchIssue{Key: smlCancelled, Seq: 2, Type: "issue.closed",
		Status: record.DoneStatus, Title: smlCancelled, Parent: gcParent, Rank: "V1", CancelledCloseSeq: 2, StatusChanged: true}, engine)
	return r.endRows(smlCancelled)
}

// endRows answers the ids of the supervise rows of key that end work: every op but a start.
func (r *smlRig) endRows(key string) []int64 {
	r.t.Helper()
	rows, err := r.pool.Query(r.t.Context(), `select id from outbox where issue = $1 and kind = 'supervise' and payload->>'op' <> 'start' order by id`, key)
	if err != nil {
		r.t.Fatalf("read the supervise rows of %s: %v", key, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		r.t.Fatalf("read the supervise rows of %s: %v", key, err)
	}
	return ids
}

// stopParent is a person's move of P to backlog, as Dispatch stores it, read by the issue worker with
// the lifecycle handlers production composes.
func (r *smlRig) stopParent() {
	r.t.Helper()
	r.board.setStatus(gcParent, "backlog")
	r.readWithAdmission(r.board.store(gcParent, "issue.updated", gcPerson, map[string]any{"key": gcParent, "title": gcParent,
		"status": "backlog", "rank": "T", "labels": []string{dispatch.LegionLabel}, "resolved_repo": gcRepo, "changed": []string{"status"}}))
}

// run lets the launcher take the due supervise rows of keys and requires that none is left. The held
// starts wait for deliver.
func (r *smlRig) run(keys ...string) {
	t := r.t
	t.Helper()
	for _, key := range keys {
		r.runner.drain(context.Background(), key, []record.OutboxKind{record.OutboxKindSupervise})
	}
	rows, err := r.pool.Query(t.Context(), `select issue || ' ' || (payload->>'op') || ': ' || last_error
		from outbox where kind = 'supervise' and issue = any($1) and next_at <= now() order by id`, keys)
	if err != nil {
		t.Fatal(err)
	}
	left, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Fatalf("supervise rows left after the launcher ran: %q", left)
	}
}

// deliver makes the starts held since before the stop due, lets the launcher take them, and requires
// that none is left.
func (r *smlRig) deliver(keys ...string) {
	r.t.Helper()
	for _, key := range keys {
		if tag, err := r.pool.Exec(r.t.Context(), `update outbox set next_at = now() where id = $1`, r.started[key].ID); err != nil || tag.RowsAffected() != 1 {
			r.t.Fatalf("deliver the start of %s held since before the stop: %v, %d rows", key, err, tag.RowsAffected())
		}
	}
	r.run(keys...)
}

// ends counts the launcher's Stop and Release calls on key's original agent.
func (r *smlRig) ends(key string) int {
	token, n := r.tokens[key], 0
	for _, call := range r.rt.CallsOf("Stop") {
		if call.Locator.Claim == token {
			n++
		}
	}
	for _, call := range r.rt.CallsOf("Release") {
		if call.Released.Claim == token {
			n++
		}
	}
	return n
}

func (r *smlRig) alive(key string) bool {
	r.t.Helper()
	machine, found := r.sup.Machine(r.tokens[key])
	if !found {
		r.t.Fatalf("the launcher holds no machine for %s", key)
	}
	loc := machine.Claim().Locator
	if loc == nil {
		return false
	}
	observed, err := r.rt.Probe(r.t.Context(), *loc)
	return err == nil && observed.Kind == runtime.Alive
}

// recordsOf answers every row of the daemon's records that names key in its issue column, and its
// issues row, table by table: its claims, flow runs, report bindings, attestations, outbox rows,
// stop fences and the rest.
func (r *smlRig) recordsOf(key string) map[string]string {
	t := r.t
	t.Helper()
	rows, err := r.pool.Query(t.Context(), `select c.table_name from information_schema.columns c
		join information_schema.tables t on t.table_schema = c.table_schema and t.table_name = c.table_name
		where c.table_schema = current_schema() and c.column_name = 'issue' and t.table_type = 'BASE TABLE' order by 1`)
	if err != nil {
		t.Fatalf("list the tables that name an issue: %v", err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(tables) == 0 {
		t.Fatalf("list the tables that name an issue: %v, %d tables", err, len(tables))
	}
	held := map[string]string{}
	read := func(table, query string) {
		var rows string
		if err := r.pool.QueryRow(t.Context(), query, key).Scan(&rows); err != nil {
			t.Fatalf("read the %s rows of %s: %v", table, key, err)
		}
		if rows != "[]" {
			held[table] = rows
		}
	}
	for _, table := range tables {
		if table == "linger_spared" {
			// P's linger records a member its stop leaves running as spared through that linger
			// (record.SpareThroughLinger): tree state, which TestTheDaemonSchemaHoldsNoTreeState in the
			// store package names, not the child's work or evidence.
			continue
		}
		read(table, fmt.Sprintf(`select coalesce(jsonb_agg(to_jsonb(r) order by to_jsonb(r)::text), '[]')::text from %s r where r.issue = $1`, pgx.Identifier{table}.Sanitize()))
	}
	read("issues", `select coalesce(jsonb_agg(to_jsonb(r)), '[]')::text from issues r where r.key = $1`)
	return held
}

func (r *smlRig) requireRecordsKept(stage, key string, before map[string]string) {
	r.t.Helper()
	after := r.recordsOf(key)
	tables := map[string]bool{}
	for table := range before {
		tables[table] = true
	}
	for table := range after {
		tables[table] = true
	}
	for _, table := range slices.Sorted(maps.Keys(tables)) {
		if before[table] != after[table] {
			r.t.Errorf("%s: the %s rows of %s changed:\nbefore %s\nafter  %s", stage, table, key, before[table], after[table])
		}
	}
}

// TestAMovedChildKeepsItsWorkThroughAReplayAndItsFormerParentsStopWhileTheLauncherEndsTheTree runs
// the check's old-reparent case to the launcher. Dispatch first assigned smlMoved to P, then an
// authorized writer moved it to Q. The engine restarts and the earlier event that assigned it to P is
// delivered again. Dispatch still names Q, and every record of smlMoved, its claim, flow run, session
// and report binding among them, is as it was before the move. A person then moves P to backlog
// while the cancelled child's shutdown waits in the outbox. After the stop, smlMoved's records are
// still unchanged, its agent takes no end and its process lives. The launcher ends P's own agent,
// the sibling's, the grandchild's in P's tree and the grandchild's beneath the closed intermediate.
// The starts queued before the stop for P and for both descendants, the grandchild and the cancelled
// child, take no work. The cancelled child's shutdown is the same row before and after the stop, its
// process lives until that row is released, and the launcher then ends it once.
func TestAMovedChildKeepsItsWorkThroughAReplayAndItsFormerParentsStopWhileTheLauncherEndsTheTree(t *testing.T) {
	t.Parallel()
	r := newSMLRig(t)
	run, binding := uuid.New(), uuid.New()
	if _, err := r.pool.Exec(t.Context(), `insert into workflow_report_launches (issue, run, launch, claim, role, session, binding_id, given)
		values ($1, $2, 1, $3, $4, $5, $6, true)`, smlMoved, run, string(r.tokens[smlMoved]), string(claim.RoleImplementer), "ses-"+smlMoved, binding); err != nil {
		t.Fatalf("record the report binding of %s's original launch: %v", smlMoved, err)
	}
	assigned := r.reparent(smlMoved, gcParent)
	r.read(assigned)
	original := r.recordsOf(smlMoved)
	for _, table := range []string{"claims", "flow_runs", "workflow_report_launches"} {
		if original[table] == "" {
			t.Fatalf("premise: %s holds no %s row before the move", smlMoved, table)
		}
	}

	r.read(r.reparent(smlMoved, smlNewParent))
	r.restart()
	r.readWithAdmission(assigned)
	const replayed = "after the move to Q, the engine's restart and the replay of the event that assigned it to P"
	if row, err := r.board.IssueRow(t.Context(), smlMoved); err != nil || row.Parent == nil || *row.Parent != smlNewParent {
		t.Fatalf("%s: Dispatch shows %s under %v (%v), want %s", replayed, smlMoved, row.Parent, err, smlNewParent)
	}
	r.requireRecordsKept(replayed, smlMoved, original)

	pending := r.cancel()
	if len(pending) == 0 {
		t.Fatalf("premise: the cancellation of %s queued no shutdown of its agent", smlCancelled)
	}
	if !r.alive(smlCancelled) || r.ends(smlCancelled) != 0 {
		t.Fatalf("premise: %s's original agent is not live with its shutdown held (alive %t, %d ends)", smlCancelled, r.alive(smlCancelled), r.ends(smlCancelled))
	}

	r.stopParent()
	const stopped = "after the person's stop of P"
	if got := readIssue(t, r.pool, gcSibling); got == nil || got.StoppedBy != gcParent {
		t.Errorf("%s: the control %s stands as %+v, want it stopped by %s", stopped, gcSibling, got, gcParent)
	}
	for _, key := range []string{smlGrandchild, gcGrandchild} {
		if got := readIssue(t, r.pool, key); got == nil || got.StoppedBy != gcParent {
			t.Errorf("%s: the open grandchild %s stands as %+v, want it stopped by %s", stopped, key, got, gcParent)
		}
	}
	r.requireRecordsKept(stopped, smlMoved, original)
	if got := r.endRows(smlCancelled); !slices.ContainsFunc(pending, func(id int64) bool { return !slices.Contains(got, id) }) {
		t.Logf("%s: %s's held shutdown rows %v stand; its rows are now %v", stopped, smlCancelled, pending, got)
	} else {
		t.Errorf("%s: the shutdown rows of %s are %v, want each held row of %v still pending", stopped, smlCancelled, got, pending)
	}
	if got := readIssue(t, r.pool, smlCancelled); got == nil || got.StoppedBy != "" {
		t.Errorf("%s: the cancelled %s stands as %+v, want it unmarked: the stop passes a closed child", stopped, smlCancelled, got)
	}

	r.run(gcParent, gcSibling, smlGrandchild, gcGrandchild, smlMoved)
	const ended = "after the launcher took the rows of the stop"
	for _, key := range []string{gcParent, gcSibling, smlGrandchild, gcGrandchild} {
		if got := r.ends(key); got == 0 || r.alive(key) {
			t.Errorf("%s: the launcher ended %s's original agent %d times and it is alive=%t, want it ended", ended, key, got, r.alive(key))
		}
	}
	called := len(r.rt.Calls())
	r.deliver(gcParent, smlGrandchild, gcGrandchild)
	const delivered = "after the launcher took the starts queued before the stop"
	for _, key := range []string{gcParent, smlGrandchild, gcGrandchild} {
		if launches := launchesSince(r.rt, r.tokens[key], called); len(launches) != 0 {
			t.Errorf("%s: the start queued for %s before the stop launched %+v, want it to take no work", delivered, key, launches)
		}
	}
	if got := r.ends(smlMoved); got != 0 || !r.alive(smlMoved) {
		t.Errorf("%s: the moved %s's original agent took %d ends and is alive=%t, want it running untouched", delivered, smlMoved, got, r.alive(smlMoved))
	}
	r.requireRecordsKept(delivered, smlMoved, original)
	if !r.alive(smlCancelled) || r.ends(smlCancelled) != 0 {
		t.Errorf("%s: %s's original agent, whose shutdown is still held, is alive=%t with %d ends; want it live until the release",
			delivered, smlCancelled, r.alive(smlCancelled), r.ends(smlCancelled))
	}

	r.run(smlCancelled)
	const released = "after the cancelled child's held shutdown was released"
	if got := r.ends(smlCancelled); got != 1 || r.alive(smlCancelled) {
		t.Errorf("%s: the launcher ended %s's original agent %d times and it is alive=%t, want it ended once", released, smlCancelled, got, r.alive(smlCancelled))
	}
	called = len(r.rt.Calls())
	r.deliver(smlCancelled)
	if launches := launchesSince(r.rt, r.tokens[smlCancelled], called); len(launches) != 0 {
		t.Errorf("%s: the start queued for the cancelled %s before the stop launched %+v, want it to take no work", released, smlCancelled, launches)
	}
	if got := r.ends(smlMoved); got != 0 || !r.alive(smlMoved) {
		t.Errorf("%s: the moved %s's original agent took %d ends and is alive=%t, want it running untouched", released, smlMoved, got, r.alive(smlMoved))
	}
}
