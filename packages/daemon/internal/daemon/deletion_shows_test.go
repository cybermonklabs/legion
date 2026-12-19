package daemon

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The Shows of the four deletions of #9523 (plan v73's p-tree: the 72-hour linger, child
// promotion, the accepted-ancestor hold and the mid-phase stop) that run on one daemon's
// handlers, outbox and supervisor (childArchitectRig): a live root in implementing whose
// implementer holds its phase's task, and a child its architect sets todo in Dispatch, which
// starts.

// showRow is one outbox row as the tests below read it.
type showRow struct {
	issue, kind, op string
	role            claim.Role
	due             time.Time
}

func (r showRow) String() string {
	return fmt.Sprintf("%s %s op=%q role=%q due %s", r.issue, r.kind, r.op, r.role, r.due.UTC().Format(time.RFC3339))
}

// showRows is every outbox row of keys still queued, oldest first: a row the outbox ran is gone.
func showRows(rig *childArchitectRig, keys ...string) []showRow {
	rig.t.Helper()
	rows, err := rig.pool.Query(rig.ctx, `select issue, kind, coalesce(payload->>'op', ''), coalesce(payload->>'role', ''), next_at
		from outbox where issue = any($1) order by id`, keys)
	if err != nil {
		rig.t.Fatalf("read the outbox rows of %v: %v", keys, err)
	}
	defer rows.Close()
	var got []showRow
	for rows.Next() {
		var row showRow
		if err := rows.Scan(&row.issue, &row.kind, &row.op, &row.role, &row.due); err != nil {
			rig.t.Fatalf("scan an outbox row of %v: %v", keys, err)
		}
		got = append(got, row)
	}
	if err := rows.Err(); err != nil {
		rig.t.Fatalf("read the outbox rows of %v: %v", keys, err)
	}
	return got
}

// childStarted is the child set todo in Dispatch by its architect (architectTodo) under the live
// root, its first phase started and the rows that start queued run: its architect's and its
// planner's claims are created.
func childStarted(rig *childArchitectRig) {
	rig.t.Helper()
	rig.architectTodo("release", childAt("todo", 2))
	rig.drain()
	if got := readIssue(rig.t, rig.pool, doorChild); got.Phase != phase.Planning || got.Tree != doorRoot {
		rig.t.Fatalf("the released child = %s in the tree of %s, want planning in the tree of %s", got.Phase, got.Tree, doorRoot)
	}
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RolePlanner} {
		rig.machine(doorChild, role)
	}
}

// rootDone is a person's done on the root in the Dispatch dashboard, at the next sequence.
func rootDone(rig *childArchitectRig) {
	rig.t.Helper()
	rig.apply("root-done", intake.DispatchIssue{Key: doorRoot, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.closed", Status: record.DoneStatus,
		HandedOver: true, Title: "root", Rank: "U"})
	if root := readIssue(rig.t, rig.pool, doorRoot); !root.Left() || root.Status != record.DoneStatus {
		rig.t.Fatalf("the root after a person's done = %s at %s (left %t), want it out of the workflow at done", root.Status, root.Phase, root.Left())
	}
}

// showDrainAt runs the outbox as the lanes would at at, a moment after now: every row due by then
// runs, so a row a fact queued for later runs here.
func showDrainAt(rig *childArchitectRig, at time.Time) {
	rig.t.Helper()
	runs := rig.runner.now
	rig.runner.now = func() time.Time { return at }
	defer func() { rig.runner.now = runs }()
	for range 4 {
		if err := rig.runner.RunOnce(rig.ctx); err != nil {
			rig.t.Fatalf("run the outbox at %s: %v", at, err)
		}
		for _, m := range rig.sup.supervised() {
			m.Wait()
		}
	}
}

// No linger: a root's done closes its tree at once. The fact of the done queues the tree's close
// due at that moment, with no later deadline to wait for, and the outbox's next pass runs it:
// every claim of the child still in its first phase is closed (retired), as the tree's close
// closes each member, rather than suspended until a deadline. The record holds no column where a
// linger's deadline could be written. The control: the close queued 72 hours on, which leaves it
// queued and the child's claims suspended after the pass.
func TestShowNoLingerARootsDoneClosesItsTreeAtOnce(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	childStarted(rig)

	rootDone(rig)
	doneAt := time.Now()
	var closes []showRow
	for _, row := range showRows(rig, doorRoot, doorChild) {
		if row.kind == string(record.OutboxKindCloseTree) {
			closes = append(closes, row)
		}
	}
	if len(closes) != 1 || closes[0].issue != doorRoot || closes[0].due.After(doneAt) {
		t.Fatalf("the close_tree rows the root's done queued = %+v, want one of %s due by the done at %s", closes, doorRoot, doneAt)
	}

	rig.drain()
	for _, row := range showRows(rig, doorRoot, doorChild) {
		if row.kind == string(record.OutboxKindCloseTree) {
			t.Fatalf("the close of the tree is still queued after the outbox ran: %s", row)
		}
	}
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RolePlanner} {
		if got := rig.machine(doorChild, role).Claim(); got.State != supervise.StateRetired {
			t.Fatalf("the child's %s claim after the root's done and one pass of the outbox is %s, want retired by the tree's close", role, got.State)
		}
	}

	var lingerColumns, phaseColumns int
	if err := rig.pool.QueryRow(rig.ctx, `select count(*) filter (where column_name like '%linger%'), count(*) filter (where column_name = 'phase')
		from information_schema.columns where table_schema = current_schema() and table_name = 'issues'`).Scan(&lingerColumns, &phaseColumns); err != nil {
		t.Fatalf("read the columns of issues: %v", err)
	}
	if phaseColumns != 1 || lingerColumns != 0 {
		t.Fatalf("the issues table holds %d phase columns and %d linger columns, want its phase and no linger", phaseColumns, lingerColumns)
	}
}

// No promotion: a child under a root that closed stays a child. The root's done closes the tree
// with the child in its first phase, and three days later, past the deadline the deleted linger
// handed such a child to Legion at, the child is still a member of the root's tree under the
// root, at its generation and phase, handed from no tree, and the daemon wrote no status of it to
// Dispatch. The control: the tree's close making each member in the workflow a root of its own.
func TestShowNoPromotionAChildUnderAClosedRootStaysAChild(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	childStarted(rig)
	before := readIssue(t, rig.pool, doorChild)
	written := len(rig.dispatch.statuses)

	rootDone(rig)
	rig.drain()
	showDrainAt(rig, time.Now().Add(73*time.Hour))

	got := readIssue(t, rig.pool, doorChild)
	if got.Tree != doorRoot || claim.IsTreeRoot(got.Key, got.Tree) || got.HandedOverFrom != "" {
		t.Fatalf("the child after its root's done and three days = in the tree of %s, handed from %q, want a member of %s's tree handed from none",
			got.Tree, got.HandedOverFrom, doorRoot)
	}
	if got.Parent == nil || *got.Parent != doorRoot || got.Generation != before.Generation || got.Phase != before.Phase {
		t.Fatalf("the child after its root's done and three days = under %v at generation %d in %s, want under %s at generation %d in %s",
			got.Parent, got.Generation, got.Phase, doorRoot, before.Generation, before.Phase)
	}
	if after := rig.dispatch.statuses[written:]; len(after) != 0 {
		t.Fatalf("the daemon wrote the statuses %v to Dispatch after the root's done, want none: nothing hands the child to Legion", after)
	}
}

// rootStops is every row still queued that stops, or would stop, a claim of the root: a supervise
// row of any op but a start (suspend, step_stop, release, issue_close, tree_close, and any op added
// later), a phase_ended row, and a retire_task.
func rootStops(rig *childArchitectRig) []showRow {
	rig.t.Helper()
	var stops []showRow
	for _, row := range showRows(rig, doorRoot) {
		if row.kind == string(record.OutboxKindSupervise) && row.op != "start" || row.kind == "phase_ended" || row.op == "retire_task" {
			stops = append(stops, row)
		}
	}
	return stops
}

// No mid-phase stop: a child that opens and starts under a parent whose phase runs stops nothing
// of the parent. The root's implementer holds its implementing task when its architect sets the
// child todo in Dispatch: the fact that starts the child queues no row that stops a claim of the
// root (rootStops) and moves the root nowhere. After the outbox runs, still no such row is queued,
// and the root stands in implementing with its implementer working on the same task. The root's
// claims have no machine in this rig, so a stop of one would not run: it finds no machine while the
// stored claim may run, and waits on its backoff (the outbox's stopWithoutMachine), so the rows
// queued after the drain are what tell a stop from none. The controls: a stop of the root's
// implementer queued with the child's start, as step_stop or as suspend, each of which fails both
// row checks.
func TestShowNoMidPhaseStopARunningParentKeepsItsStepWhenAChildStarts(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	implementer := mustClaimToken(t, doorRoot, claim.RoleImplementer)
	// The rig gives the implementer its task on the claim it puts; the store keeps a claim's task
	// in a table of its own, which this fills so the task can be read after the outbox runs.
	if _, err := rig.pool.Exec(rig.ctx, `insert into pending_task_deliveries (claim_token, delivery_id, task, phase, generation,
		queued_at, delivered_at, confirmed_at) values ($1, 'outbox:1', 'Continue root. Issue: LEGION-1. Phase: implementing.', 'implementing', 1,
		now(), now(), now())`, string(implementer)); err != nil {
		t.Fatalf("store the implementing task of %s: %v", implementer, err)
	}
	before := showHeldTask(rig, implementer)
	if before.state != supervise.StateWorking || before.delivery == "" || before.phase != phase.Implementing {
		t.Fatalf("the root's implementer before the child = %+v, want working on its implementing task", before)
	}

	rig.architectTodo("release", childAt("todo", 2))
	if got := readIssue(t, rig.pool, doorChild); got.Phase != phase.Planning {
		t.Fatalf("the released child stands at %s, want planning: the scenario needs it started under the running root", got.Phase)
	}
	if stops := rootStops(rig); len(stops) != 0 {
		t.Fatalf("the child's start queued %v, want no stop of a claim of the root", stops)
	}
	if root := readIssue(t, rig.pool, doorRoot); root.Phase != phase.Implementing || root.WaitsOnChildren() || root.Hold != nil {
		t.Fatalf("the root after its child started = %s (hold %+v), want implementing, holding and waiting on nothing", root.Phase, root.Hold)
	}

	rig.drain()
	if stops := rootStops(rig); len(stops) != 0 {
		t.Fatalf("after the outbox ran, %v is queued, want no stop of a claim of the root", stops)
	}
	if root := readIssue(t, rig.pool, doorRoot); root.Phase != phase.Implementing || root.WaitsOnChildren() {
		t.Fatalf("the root after the outbox ran = %s, want implementing", root.Phase)
	}
	if after := showHeldTask(rig, implementer); after != before {
		t.Fatalf("the root's implementer after the outbox ran = %+v, want it working on the task it held, %+v", after, before)
	}
}

// showTask is a claim's state and the pending delivery it holds, as the daemon's store keeps them.
type showTask struct {
	state          supervise.ClaimState
	delivery, task string
	phase          phase.Phase
}

// showHeldTask is the stored state of token's claim and of its pending delivery, failing the test
// when no claim holds token.
func showHeldTask(rig *childArchitectRig, token claim.Token) showTask {
	rig.t.Helper()
	held, found, err := rig.sup.deps.Store.ReadClaim(rig.ctx, token)
	if err != nil || !found {
		rig.t.Fatalf("read the claim %s = found %t, %v; want it stored", token, found, err)
	}
	got := showTask{state: held.State}
	if err := rig.pool.QueryRow(rig.ctx, `select delivery_id, task, coalesce(phase, '') from pending_task_deliveries where claim_token = $1`,
		string(token)).Scan(&got.delivery, &got.task, &got.phase); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		rig.t.Fatalf("read the pending delivery of %s: %v", token, err)
	}
	return got
}
