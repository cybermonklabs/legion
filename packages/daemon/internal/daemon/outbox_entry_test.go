package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// entryStartRow is one supervise start row with the request it carries, so a case reads the phase
// entry the row is of (record.SuperviseRequest.Entry) beside the task on it.
type entryStartRow struct {
	row     record.OutboxRow
	request record.SuperviseRequest
}

// entryStartRows is every supervise start row issue holds, oldest first, each with its request.
// The daemon writes a start as a message and rewrites none, so a role can hold the row of an
// entry it has left beside the row of the entry its phases row names, and a case reads both here.
func entryStartRows(t *testing.T, pool *store.Pool, issue string) []entryStartRow {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select id, payload from outbox
		where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' order by id`, issue)
	if err != nil {
		t.Fatalf("read the start rows of %s: %v", issue, err)
	}
	defer rows.Close()
	var found []entryStartRow
	for rows.Next() {
		var start entryStartRow
		var payload []byte
		if err := rows.Scan(&start.row.ID, &payload); err != nil {
			t.Fatalf("read the start rows of %s: %v", issue, err)
		}
		start.row.Issue, start.row.Kind, start.row.Payload = issue, record.OutboxKindSupervise, json.RawMessage(payload)
		start.row.NextAt = time.Now()
		decoded, err := record.DecodeOutboxPayload(start.row)
		if err != nil {
			t.Fatalf("decode start row %d of %s: %v", start.row.ID, issue, err)
		}
		request, ok := decoded.(record.SuperviseRequest)
		if !ok {
			t.Fatalf("start row %d of %s is %T, want a supervise request", start.row.ID, issue, decoded)
		}
		start.request = request
		found = append(found, start)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the start rows of %s: %v", issue, err)
	}
	return found
}

// roleStartRows is every start row of issue entryStartRows reads that starts role, oldest first.
func roleStartRows(t *testing.T, pool *store.Pool, issue string, role claim.Role) []entryStartRow {
	t.Helper()
	var found []entryStartRow
	for _, start := range entryStartRows(t, pool, issue) {
		if start.request.Role == role {
			found = append(found, start)
		}
	}
	return found
}

// rolePhaseRow is role's phases row of issue, and the zero row for a role the record holds none
// of: the architect's holds its entry and that entry's task (record.PhaseRow.Entry and EntryTask),
// and a phase worker's entry is its run's (roleEntryRun).
func rolePhaseRow(t *testing.T, pool *store.Pool, issue string, role claim.Role) record.PhaseRow {
	t.Helper()
	ctx := context.Background()
	var found record.PhaseRow
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := record.NewStore().Phases(ctx, tx, issue)
		if err != nil {
			return err
		}
		for _, row := range rows {
			if row.Role == role {
				found = row
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("read the %s's phases row of %s: %v", role, issue, err)
	}
	return found
}

// entryEngine is a workflow engine over the record, built as newOneStartRig builds the one whose
// transition wrote the start these cases run, so a case can raise a later entry of the phase or
// send the role the work its entry names.
func entryEngine(t *testing.T) *workflow.Engine {
	t.Helper()
	return workflow.New(record.NewStore(), workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
}

// startPromoted raises role's entry on issue as the promotion of a re-admitted tree does
// (workflow.Engine.StartPromotedWorker), in a transaction of its own that settles the runs its
// start ends, as a fact's does (workflow.Engine.OpenFact).
func startPromoted(ctx context.Context, db store.TxPool, engine *workflow.Engine, issue record.Issue, role claim.Role) error {
	ctx = engine.OpenFact(pg.InClass(ctx, pg.ClassFacts))
	return store.Transact(ctx, db, func(ctx context.Context, tx pgx.Tx) error {
		s, err := engine.PromotedScope(ctx, tx, issue, role)
		if err != nil {
			return err
		}
		if _, err := engine.StartPromotedWorker(ctx, tx, s, role, false, nil); err != nil {
			return err
		}
		return engine.SettleFact(ctx, tx)
	})
}

// A start row carries the phase entry its task is of (record.SuperviseRequest.Entry), and the
// role stands on the entry its latest start raised on the run it started (record.Run.Entry). A
// row below that number carries work a later entry of the same phase has superseded, and that
// entry's own start carries that entry's task, so the executor finishes the superseded row without
// delivering anything and without starting the role: running it would hand the worker work the
// record has moved past.
//
// That fence is what lets a start row be a message with no state of its own. The two rows stand
// together exactly when a lane holds the earlier one: EnqueueStart writes over the start an issue
// owes while it is unleased and leaves a leased one where it is, so the row the lane holds
// outlives its entry rather than being rewritten under the lane.
func TestAnAppendOnlyStartRowBelowItsRolesEntryDeliversNothingAndStartsNoRole(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newOneStartRig(t)
	rows := entryStartRows(t, rig.pool, rig.issue.Key)
	if len(rows) != 1 || rows[0].request.Role != claim.RoleImplementer || rows[0].request.Entry != 1 {
		t.Fatalf("the start rows after the planner's completion = %+v, want the implementer's one row of entry 1", rows)
	}
	first := rows[0]
	if _, err := rig.pool.Exec(ctx, `update outbox set lease_token = 'a-lane-that-holds-the-row',
		lease_until = now() + interval '1 minute' where id = $1`, first.row.ID); err != nil {
		t.Fatalf("lease the implementer's start row as the lane does: %v", err)
	}

	// The promotion of a re-admitted tree's member is a later entry of the same phase: it raises
	// the number, writes that entry's task on the run it starts and writes its own start
	// (workflow.Engine.StartPromotedWorker).
	issue := readIssue(t, rig.pool, rig.issue.Key)
	if err := startPromoted(ctx, rig.pool, entryEngine(t), *issue, claim.RoleImplementer); err != nil {
		t.Fatalf("raise the implementer's second entry: %v", err)
	}
	rows = entryStartRows(t, rig.pool, rig.issue.Key)
	if len(rows) != 2 || rows[0].row.ID != first.row.ID || rows[1].request.Entry != 2 {
		t.Fatalf("the start rows after the promotion = %+v, want the leased row of entry 1 and a second row of entry 2", rows)
	}
	second := rows[1]
	// Dispatch stopped this issue after entry 2 was owed. The old row still has no work
	// to do; the current row stays queued rather than being delivered or withdrawn.
	if _, err := rig.pool.Exec(ctx, `update issues set dispatch_status = 'backlog', backlog_at = now()
		where key = $1`, rig.issue.Key); err != nil {
		t.Fatal(err)
	}
	var waiting routineWaiting
	answered := rig.runner.execute(ctx, second.row)
	if !errors.As(answered, &waiting) {
		t.Fatal("the still-current ordinary start did not wait for the issue to return from backlog")
	}
	// settle retries a wait on its backoff and logs it as a wait; any other error is logged as a
	// failure at every attempt for as long as the backlog lasts.
	if !errors.Is(answered, wait.ErrWaiting) {
		t.Fatalf("the backlog start answered %v, want a wait (wait.ErrWaiting)", answered)
	}
	if pending := entryStartRows(t, rig.pool, rig.issue.Key); len(pending) != 2 || pending[1].row.ID != second.row.ID || !reflect.DeepEqual(pending[1].request, second.request) {
		t.Fatalf("backlog changed the owed start: got rows %+v, want the unchanged entry 2 row %+v", pending, second)
	}
	if run := roleEntryRun(t, rig.pool, rig.issue.Key, claim.RoleImplementer); run.Entry.Entry != 2 || run.Entry.Task != second.request.Task {
		t.Fatalf("the implementer's run = entry %d with task %q, want entry 2 with the second start's task %q",
			run.Entry.Entry, run.Entry.Task, second.request.Task)
	}

	if err := rig.runner.execute(ctx, first.row); err != nil {
		t.Fatalf("run the start row of the entry the record has left: %v", err)
	}

	if machine, found := rig.sup.Machine(rig.token); found {
		t.Fatalf("the row of entry 1 left the implementer's claim %+v, want none: a row below its role's entry starts no role",
			machine.Claim())
	}
	if *rig.provisioned != 0 || len(rig.rt.CallsOf("Spawn")) != 0 {
		t.Fatalf("the row of entry 1 provisioned %d workspaces and made %d spawns, want none of either: it delivers nothing and starts no role",
			*rig.provisioned, len(rig.rt.CallsOf("Spawn")))
	}
	if _, err := rig.pool.Exec(ctx, `update issues set dispatch_status = 'todo', backlog_at = null
		where key = $1`, rig.issue.Key); err != nil {
		t.Fatal(err)
	}

	// The row of the entry the record names does the start the superseded row did not, which is
	// what says the fence read the entry and not something else about the issue.
	if err := rig.runner.execute(ctx, second.row); err != nil {
		t.Fatalf("run the start row of entry 2: %v", err)
	}
	machine, found := rig.sup.Machine(rig.token)
	if !found {
		t.Fatal("the start row of entry 2 created no claim for the implementer")
	}
	machine.Wait()
	got := machine.Claim()
	if got.Pending == nil || got.Pending.Entry != 2 || got.Pending.Task != second.request.Task || got.GivenEntry != 2 {
		t.Fatalf("the claim after the start row of entry 2 = %+v, want it queued entry 2's task %q and given entry 2",
			got, second.request.Task)
	}
}

// Two tasks of one plan each stand at a tester's step, each step on a claim of its own: task a's on
// the tester's own claim, its run at entry 2, and task b's on tester-2's claim, its run at entry 3.
// A start carries the entry and task of its work, and the executor fences it on that claim's run
// (record.Store.RunOfClaim). Task a's start at entry 2 and task b's at entry 3 each start their own
// claim. Task a's stale entry 1 delivers nothing and starts no role.
//
// The fault: the fence read the role's latest entry, task b's, and dropped task a's start.
// So task a's start of entry 2 was taken for a start below its role's entry, and task a's claim was
// never started.
func TestTwoClaimsOfOneRoleEachStartAtTheirOwnStepsEntry(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	r.member(reconcileRoot, "", phase.Testing)
	// Every agent of the root took the version the gate stands approved at, so no start carries news.
	r.told(reconcileRoot, record.AudienceHolder, 5)
	steps := r.runningPlan(runningTask{id: "a", steps: "implementer tester", at: 2}, runningTask{id: "b", steps: "implementer tester", at: 2})
	tokens := map[string]claim.Token{}
	for task, entry := range map[string]int64{"a": 2, "b": 3} {
		tokens[task] = agentToken(t, planAgent(steps[task][1]))
		r.stepRow(claim.RoleTester, tokens[task], task, 2, entry)
	}
	if own := mustClaimToken(t, reconcileRoot, claim.RoleTester); tokens["a"] != own || tokens["b"] == own {
		t.Fatalf("the testers run on %s and %s, want task a's on the tester's own claim %s and task b's on another: the case's premise",
			tokens["a"], tokens["b"], own)
	}

	type start struct {
		task  string
		entry int64
		text  string
	}
	stale := start{task: "a", entry: 1, text: "Test task a at entry 1."}
	starts := []start{{task: "a", entry: 2, text: "Test task a at entry 2."}, {task: "b", entry: 3, text: "Test task b at entry 3."}}
	r.inTx(func(tx pgx.Tx) error {
		for _, s := range append([]start{stale}, starts...) {
			named, err := record.SuperviseClaimNamed("legion", reconcileRoot, claim.RoleTester, tokens[s.task])
			if err != nil {
				return err
			}
			row, err := record.NewOutboxRow(reconcileRoot, record.SuperviseRequest{Op: "start", Tree: reconcileRoot, Role: claim.RoleTester,
				Claim: named, Task: s.text, PlanTask: s.task, Generation: 1, Phase: phase.Testing, Entry: s.entry}, time.Now().UTC())
			if err != nil {
				return err
			}
			if err := r.records.Enqueue(r.ctx, tx, row); err != nil {
				return err
			}
		}
		return nil
	})
	rows := map[start]record.OutboxRow{}
	for _, queued := range roleStartRows(t, r.pool, reconcileRoot, claim.RoleTester) {
		rows[start{task: queued.request.PlanTask, entry: queued.request.Entry, text: queued.request.Task}] = queued.row
	}
	if len(rows) != 3 {
		t.Fatalf("the tester's start rows = %+v, want the three this case queued: the case's premise", rows)
	}

	if err := r.runner.execute(r.ctx, rows[stale]); err != nil {
		t.Fatalf("run task a's start of entry 1: %v", err)
	}
	if machine, found := r.sup.Machine(tokens["a"]); found {
		t.Fatalf("task a's start of entry 1 left its claim %+v, want none: entry 2 of its own step superseded it", machine.Claim())
	}
	if spawns := len(r.rt.CallsOf("Spawn")); spawns != 0 {
		t.Fatalf("task a's start of entry 1 made %d spawns, want none: it delivers nothing and starts no role", spawns)
	}

	for _, s := range starts {
		if err := r.runner.execute(r.ctx, rows[s]); err != nil {
			t.Fatalf("run task %s's start of entry %d: %v", s.task, s.entry, err)
		}
	}
	for _, s := range starts {
		machine, found := r.sup.Machine(tokens[s.task])
		if !found {
			t.Fatalf("task %s's start of entry %d created no claim %s, want it started: its own run stands at that entry",
				s.task, s.entry, tokens[s.task])
		}
		machine.Wait()
		got := machine.Claim()
		if got.Pending == nil || got.Pending.Entry != s.entry || got.Pending.Task != s.text || got.Pending.PlanTask != s.task ||
			got.GivenEntry != s.entry {
			t.Fatalf("the claim %s after task %s's start of entry %d = %+v, want it queued that entry's task %q of task %s and given entry %d",
				tokens[s.task], s.task, s.entry, got, s.text, s.task, s.entry)
		}
	}
}

// A start row is a message, and the work it carries is a fact of the record: the transition wrote
// the entry and that entry's task on the run it started, in its own transaction (record.RunEntry's
// Entry and Task). A row deleted from the outbox before a lane runs it therefore loses no work —
// the daemon writes that entry's own task again from the record alone
// (workflow.Engine.SendOwedEntry), and the worker is given what the deleted row carried, at the
// entry it carried.
func TestAppendOnlyStartRowsLoseNoWorkWhenOneIsDeletedBeforeTheLaneRunsIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newOneStartRig(t)
	rows := entryStartRows(t, rig.pool, rig.issue.Key)
	if len(rows) != 1 || rows[0].request.Role != claim.RoleImplementer || rows[0].request.Entry != 1 {
		t.Fatalf("the start rows after the planner's completion = %+v, want the implementer's one row of entry 1", rows)
	}
	deleted := rows[0]
	if _, err := rig.pool.Exec(ctx, "delete from outbox where id = $1", deleted.row.ID); err != nil {
		t.Fatalf("delete the implementer's start row: %v", err)
	}
	if left := entryStartRows(t, rig.pool, rig.issue.Key); len(left) != 0 {
		t.Fatalf("the start rows after the delete = %+v, want none: the case's own premise", left)
	}

	run := roleEntryRun(t, rig.pool, rig.issue.Key, claim.RoleImplementer)
	if run.Entry.Entry != deleted.request.Entry || run.Entry.Task != deleted.request.Task {
		t.Fatalf("the implementer's run = entry %d with task %q, want entry %d with the deleted row's task %q: the work is the record's, not the row's",
			run.Entry.Entry, run.Entry.Task, deleted.request.Entry, deleted.request.Task)
	}

	issue := readIssue(t, rig.pool, rig.issue.Key)
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		engine := entryEngine(t)
		s, err := engine.PromotedScope(ctx, tx, *issue, claim.RoleImplementer)
		if err != nil {
			return err
		}
		return engine.SendOwedEntry(ctx, tx, s, claim.RoleImplementer, run)
	}); err != nil {
		t.Fatalf("send the implementer the work its entry names: %v", err)
	}
	again := entryStartRows(t, rig.pool, rig.issue.Key)
	if len(again) != 1 || again[0].request.Entry != deleted.request.Entry || again[0].request.Task != deleted.request.Task {
		t.Fatalf("the start rows the record wrote again = %+v, want one of entry %d carrying the task %q the deleted row carried",
			again, deleted.request.Entry, deleted.request.Task)
	}

	if err := rig.runner.execute(ctx, again[0].row); err != nil {
		t.Fatalf("run the start row written from the record: %v", err)
	}
	machine, found := rig.sup.Machine(rig.token)
	if !found {
		t.Fatal("the start row written from the record created no claim for the implementer")
	}
	machine.Wait()
	got := machine.Claim()
	if got.Pending == nil || got.Pending.Task != deleted.request.Task || got.Pending.Entry != deleted.request.Entry {
		t.Fatalf("the claim after the start = %+v, want it queued the task %q of entry %d, which the deleted row carried",
			got, deleted.request.Task, deleted.request.Entry)
	}
}

// A start whose claim already holds a task of its phase and run that the worker will work hands
// over no second prompt (keepsStartTask). The entry such a start records as given on the claim
// (supervise.Machine.EntryGiven) is the entry of the task the claim is holding, never the entry
// the row carried: the claim was given the work it holds and no other. The two cases below are
// the two a held-back start meets.
//
// The sequence each stands in is the one the record writes: a start queues an entry's task, and
// the promotion of a re-admitted tree's member raises the next entry with the phase's resume task
// (workflow.Engine.StartPromotedWorker, record.SuperviseRequest.ResumeTask), which a worker
// already at work needs no second prompt for.
func TestAnAppendOnlyStartThatDeliversNothingRecordsOnlyTheEntryItsClaimHolds(t *testing.T) {
	t.Parallel()
	t.Run("a start of the entry whose task the claim holds records that entry", func(t *testing.T) {
		ctx := context.Background()
		rig := newOneStartRig(t)
		machine, _, err := createPinnedForTest(t, rig.sup, ctx, supervise.Claim{Token: rig.token, Project: "legion", Tree: rig.issue.Tree,
			Issue: rig.issue.Key, Role: claim.RoleImplementer, State: supervise.StateReady, Generation: 1,
			Session: "ses-implementer", SessionFile: "/tmp/implementer.jsonl"}, "")
		if err != nil {
			t.Fatalf("create the implementer claim: %v", err)
		}

		// The promotion raises entry 2 with the phase's resume task. The claim holds nothing, so
		// the row that carries that task queues it, and the delivery records entry 2 as given
		// (supervise's queue, which writes Claim.GivenEntry with the delivery).
		issue := readIssue(t, rig.pool, rig.issue.Key)
		if err := startPromoted(ctx, rig.pool, entryEngine(t), *issue, claim.RoleImplementer); err != nil {
			t.Fatalf("raise the implementer's second entry: %v", err)
		}
		rows := entryStartRows(t, rig.pool, rig.issue.Key)
		if len(rows) != 1 || rows[0].request.Entry != 2 || !rows[0].request.ResumeTask {
			t.Fatalf("the start rows after the promotion = %+v, want the one row of entry 2 marked as the phase's resume task: the promotion's row is written over the unleased start the issue owed (record.Store.EnqueueStart)",
				rows)
		}
		promoted := rows[0]
		if err := rig.runner.execute(ctx, promoted.row); err != nil {
			t.Fatalf("run the start row of entry 2: %v", err)
		}
		machine.Wait()
		held := machine.Claim().Pending
		if held == nil || held.Entry != 2 || machine.Claim().GivenEntry != 2 {
			t.Fatalf("the claim after the start row of entry 2 = %+v, want it holding entry 2's task and given entry 2: the case's own premise",
				machine.Claim())
		}
		if !held.PhaseAssignment || held.PhaseAssignmentEntry != 2 {
			t.Fatalf("the promoted entry left %+v, want a phase assignment of entry 2", held)
		}

		// The same row runs again, as a row whose run was cut off before it finished does, and
		// finds the claim holding the very task it carries.
		if err := rig.runner.execute(ctx, promoted.row); err != nil {
			t.Fatalf("run the start row of entry 2 a second time: %v", err)
		}
		machine.Wait()

		got := machine.Claim()
		if got.Pending == nil || got.Pending.ID != held.ID || got.Pending.Task != held.Task || got.Pending.Entry != 2 {
			t.Fatalf("the pending delivery after the row ran again = %+v, want the entry 2 task %q of delivery %s the claim holds: the start hands no second prompt",
				got.Pending, held.Task, held.ID)
		}
		if run := roleEntryRun(t, rig.pool, rig.issue.Key, claim.RoleImplementer); got.GivenEntry != 2 || run.Entry.Entry != 2 {
			t.Fatalf("the claim was given entry %d under a run at entry %d, want 2 under 2: the entry of the task the claim holds is the entry recorded as given, so the role is owed nothing",
				got.GivenEntry, run.Entry.Entry)
		}
	})

	t.Run("a start of a later entry, whose task the claim is still working, records nothing", func(t *testing.T) {
		ctx := context.Background()
		rig := newOneStartRig(t)
		machine, _, err := createPinnedForTest(t, rig.sup, ctx, supervise.Claim{Token: rig.token, Project: "legion", Tree: rig.issue.Tree,
			Issue: rig.issue.Key, Role: claim.RoleImplementer, State: supervise.StateReady, Generation: 1,
			Session: "ses-implementer", SessionFile: "/tmp/implementer.jsonl"}, "")
		if err != nil {
			t.Fatalf("create the implementer claim: %v", err)
		}
		rows := entryStartRows(t, rig.pool, rig.issue.Key)
		if len(rows) != 1 || rows[0].request.Entry != 1 {
			t.Fatalf("the start rows after the planner's completion = %+v, want the implementer's one row of entry 1", rows)
		}
		first := rows[0]
		if _, err := rig.pool.Exec(ctx, `update outbox set lease_token = 'a-lane-that-holds-the-row',
		lease_until = now() + interval '1 minute' where id = $1`, first.row.ID); err != nil {
			t.Fatalf("lease the implementer's start row as the lane does: %v", err)
		}
		if err := rig.runner.execute(ctx, first.row); err != nil {
			t.Fatalf("run the start row of entry 1: %v", err)
		}
		machine.Wait()
		if got := machine.Claim(); got.Pending == nil || got.Pending.Entry != 1 || got.GivenEntry != 1 {
			t.Fatalf("the claim after the start row of entry 1 = %+v, want it holding entry 1's task and given entry 1: the case's own premise", got)
		}

		issue := readIssue(t, rig.pool, rig.issue.Key)
		if err := startPromoted(ctx, rig.pool, entryEngine(t), *issue, claim.RoleImplementer); err != nil {
			t.Fatalf("raise the implementer's second entry: %v", err)
		}
		rows = entryStartRows(t, rig.pool, rig.issue.Key)
		if len(rows) != 2 || rows[1].request.Entry != 2 || !rows[1].request.ResumeTask {
			t.Fatalf("the start rows after the promotion = %+v, want a second row of entry 2 marked as the phase's resume task", rows)
		}
		second := rows[1]
		held := machine.Claim().Pending

		if err := rig.runner.execute(ctx, second.row); err != nil {
			t.Fatalf("run the start row of entry 2: %v", err)
		}
		machine.Wait()

		got := machine.Claim()
		if got.Pending == nil || got.Pending.ID != held.ID || got.Pending.Task != held.Task || got.Pending.Entry != 1 {
			t.Fatalf("the pending delivery after the start row of entry 2 = %+v, want the entry 1 task %q of delivery %s the worker is working: the start hands no second prompt",
				got.Pending, held.Task, held.ID)
		}
		if run := roleEntryRun(t, rig.pool, rig.issue.Key, claim.RoleImplementer); got.GivenEntry != 1 || run.Entry.Entry != 2 {
			t.Fatalf("the claim was given entry %d under a run at entry %d, want 1 under 2: the claim holds entry 1's task, so the start of entry 2 records nothing and the claim stands below its entry, owed that entry's work (workflow.OwedEntry)",
				got.GivenEntry, run.Entry.Entry)
		}
	})
}

// A re-admission leaves the role's entry where it stood and takes the work of it away: the task
// is the ended generation's and goes with that generation's handoffs
// (workflow.Engine.ClearGeneration, which workflow's Adopt and ReenterChild run for each issue
// they move), while the number stays, because it counts the entries the role has been handed on
// this issue and nothing of a re-admission unhands one (record.RunEntry's Entry and Task, on the
// run whose start raised the entry, record.Run.StartedAt the moment it was raised).
//
// What writes the work again is the promotion of the re-admitted tree's member
// (workflow.Engine.StartPromotedWorker): it raises the entry, writes that entry's task beside the
// number on the run it starts in the same transaction and writes the start that carries both, so
// the worker is started under an entry above every entry a completion still in flight could name.
func TestAReadmissionLeavesTheEntryColumnsAndThePromotionWritesTheWorkAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newOneStartRig(t)
	rows := entryStartRows(t, rig.pool, rig.issue.Key)
	if len(rows) != 1 || rows[0].request.Role != claim.RoleImplementer || rows[0].request.Entry != 1 {
		t.Fatalf("the start rows after the planner's completion = %+v, want the implementer's one row of entry 1", rows)
	}
	before := roleEntryRun(t, rig.pool, rig.issue.Key, claim.RoleImplementer)
	if before.Entry.Entry != 1 || before.Entry.Task != rows[0].request.Task || before.StartedAt.IsZero() {
		t.Fatalf("the implementer's run = entry %d raised at %s with task %q, want entry 1 carrying the start's task %q: the case's own premise",
			before.Entry.Entry, before.StartedAt, before.Entry.Task, rows[0].request.Task)
	}

	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		return rig.engine.ClearGeneration(ctx, tx, rig.issue, time.Now().UTC())
	}); err != nil {
		t.Fatalf("clear the generation the re-admission ends: %v", err)
	}

	readmitted := roleEntryRun(t, rig.pool, rig.issue.Key, claim.RoleImplementer)
	if readmitted.Entry.Entry != before.Entry.Entry || !readmitted.StartedAt.Equal(before.StartedAt) {
		t.Fatalf("the implementer's run after the re-admission = entry %d raised at %s, want the entry %d raised at %s it stood on",
			readmitted.Entry.Entry, readmitted.StartedAt, before.Entry.Entry, before.StartedAt)
	}
	if readmitted.Entry.Task != "" {
		t.Fatalf("the implementer's run still names the work %q of the generation that ended, want none: its promotion writes the task it is given",
			readmitted.Entry.Task)
	}

	issue := readIssue(t, rig.pool, rig.issue.Key)
	if err := startPromoted(ctx, rig.pool, entryEngine(t), *issue, claim.RoleImplementer); err != nil {
		t.Fatalf("promote the re-admitted tree's implementer: %v", err)
	}

	promoted := roleEntryRun(t, rig.pool, rig.issue.Key, claim.RoleImplementer)
	if promoted.Entry.Entry != before.Entry.Entry+1 || promoted.Entry.Task == "" {
		t.Fatalf("the implementer's run after the promotion = entry %d with task %q, want entry %d carrying the work it is owed",
			promoted.Entry.Entry, promoted.Entry.Task, before.Entry.Entry+1)
	}
	// The promotion's start takes out the start the issue still owed, whose task the re-admission
	// cleared, and writes its own in its place (record.Store.EnqueueStart), so one start stands
	// and it is the one the implementer's run names.
	rows = entryStartRows(t, rig.pool, rig.issue.Key)
	if len(rows) != 1 || rows[0].request.Entry != promoted.Entry.Entry || rows[0].request.Task != promoted.Entry.Task {
		t.Fatalf("the start rows after the promotion = %+v, want the one row of entry %d carrying the task %q its run names",
			rows, promoted.Entry.Entry, promoted.Entry.Task)
	}
}

// A retry of the phase its worker stands in hands that worker the entry its run already stands
// on, with a task of its own that names the retry's reason: the held phase's retry, by any
// route into it (workflow.Engine.restart). The claim it reaches here is the one the entry alone
// cannot decide: its worker confirmed the entry's last task and the turn that worked it ended,
// so the claim holds that entry as its given one (supervise.Claim.GivenEntry) with no delivery
// pending and no outbox row of the retry recorded against it. The start says it resends that
// entry (record.SuperviseRequest.ResendEntry), and the task reaches the worker; without the
// mark the claim would be relaunched with no prompt.
func TestAHeldPhasesRetryReachesAWorkerThatFinishedTheEntrysTask(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newOneStartRig(t)
	// The worker's own connection, as the integration cases register one: a prompt reaches no
	// claim without it, and this case is about the task reaching the worker.
	rig.sup.deps.Conns.(*fake.Conns).Register(rig.token, fake.NewConn())
	rows := entryStartRows(t, rig.pool, rig.issue.Key)
	if len(rows) != 1 || rows[0].request.Role != claim.RoleImplementer || rows[0].request.Entry != 1 {
		t.Fatalf("the start rows after the planner's completion = %+v, want the implementer's one row of entry 1", rows)
	}
	if err := rig.runner.execute(ctx, rows[0].row); err != nil {
		t.Fatalf("run the implementer's start row: %v", err)
	}
	machine, found := rig.sup.Machine(rig.token)
	if !found {
		t.Fatal("the start row created no claim for the implementer")
	}
	machine.Wait()
	generation := machine.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: rig.token, Generation: generation},
		supervise.RequestRegister{Claim: rig.token, Generation: generation, Session: "ses-impl", SessionFile: "/tmp/impl.jsonl"},
		supervise.RequestReady{Claim: rig.token, Generation: generation, Session: "ses-impl"},
	} {
		if err := machine.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	testwait.Eventually(t, "entry 1's task to be acknowledged", func() bool {
		p := machine.Claim().Pending
		return p != nil && !p.DeliveredAt.IsZero()
	})
	worked := machine.Claim().Pending.ID
	for _, ev := range []supervise.Event{
		supervise.StreamTurnStart{Claim: rig.token, DeliveryID: worked},
		supervise.StreamPromptResult{Claim: rig.token, DeliveryID: worked, AgentInvoked: true},
		supervise.StreamTurnEnd{Claim: rig.token},
	} {
		if err := machine.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	if got := machine.Claim(); got.Pending != nil || got.GivenEntry != 1 || got.ServedEntry != 1 {
		t.Fatalf("the claim after the turn = %+v, want it holding no task, given entry 1 and serving entry 1: the case's own premise", got)
	}

	applyFact(t, rig.pool, "api", "retry-the-implementer",
		intake.RestartPhase{Issue: rig.issue.Key, Role: claim.RoleImplementer}, entryEngine(t))

	// The row that started the worker finished when it ran, so the retry's is the one row left.
	rows = entryStartRows(t, rig.pool, rig.issue.Key)
	if len(rows) != 1 || rows[0].request.Entry != 1 || !rows[0].request.ResendEntry || rows[0].request.Task == "" {
		t.Fatalf("the start rows after the retry = %+v, want one row of entry 1, marked a resend and carrying the retry's own task", rows)
	}
	retry := rows[0]
	if run := roleEntryRun(t, rig.pool, rig.issue.Key, claim.RoleImplementer); run.Entry.Entry != 1 {
		t.Fatalf("the implementer's run = entry %d, want the entry 1 it stood on: a retry of a phase the issue never left raises none", run.Entry.Entry)
	}

	if err := rig.runner.execute(ctx, retry.row); err != nil {
		t.Fatalf("run the retry's start row: %v", err)
	}
	machine.Wait()

	got := machine.Claim()
	if got.Pending == nil || got.Pending.Task != retry.request.Task || got.Pending.Entry != 1 {
		t.Fatalf("the claim after the retry = %+v, want it queued the retry's own task %q of entry 1: the worker is relaunched with the work, not with nothing",
			got, retry.request.Task)
	}
}

// The whole way out of a phase entered again under a worker at work, on this package's own rigs:
// the claim holds the earlier entry's task, nothing records the later entry on it, the completion
// its worker reports for the task it holds is refused with nothing recorded, and the daemon sends
// the entry its phases row names of its own accord once that task is retired.
//
// The sequence is the record's. The implementer's completion hands testing to the tester, whose
// phases row is raised to entry 1 with that entry's task and whose claim takes it and begins a
// turn on it. The promotion of a re-admitted tree's member then raises entry 2 with the phase's
// resume task (workflow.Engine.StartPromotedWorker): the runner holds that task back, since the
// claim is working entry 1's (keepsStartTask), and records nothing, so the claim stands below its
// row.
//
// What the claim standing below its row then gives the worker is the rest of this case. The
// tester's completion of entry 1 is refused 409 HANDOFF_STALE_ENTRY with nothing recorded, and
// the refusal queues the task of entry 2, the entry the phase is on, to this claim
// (coreworkflow.StaleEntryInstruction): one start row carrying the task the tester's run names. The
// admission pass writes no second row, while that task waits for the turn on entry 1 or after the
// turn ends. Once the turn ends and the delivery is retired, that row gives the worker entry 2's
// task. The worker takes it, and the completion it reports in its turn is the one the daemon
// takes: the issue moves to reviewing.
//
// The supervisor writes its claims to the rig's own database here rather than to the outbox
// tests' in-memory claim store, because what the admission pass weighs against the phases row is
// the claim the record holds (record.RoleClaim.GivenEntry, workflow.OwedEntry).
func TestAClaimWorkingAnEarlierEntryIsSentItsRowsEntryOnceThatTaskIsRetired(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newOneStartRig(t)
	// The supervisor's own store, over the rig's database, with the issue's tree admitted as the
	// promotion admits one: a claim is bound to the work of a tree the lifecycle holds open.
	rig.sup.deps.Store = outboxTreeStore(t, rig.pool, rig.issue.Tree)
	holdSlot(t, rig.pool, rig.issue.Key)
	records := record.NewStore()
	engine := entryEngine(t)

	// The implementer's completion is held to an open pull request on the issue's branch
	// (workflow's TriggerImplementationReady), which the record holds here as the opened webhook
	// records one.
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: rig.issue.Key,
			Repo: "acme/widgets", Number: 42, Branch: "legion/" + rig.issue.Key, HeadSHA: "head", CheckedHead: "head",
			Failing: []string{}})
	}); err != nil {
		t.Fatalf("record the pull request the implementer's completion is held to: %v", err)
	}
	implementer := rolePhaseRow(t, rig.pool, rig.issue.Key, claim.RoleImplementer)
	applyCompletion(t, rig.pool, "implement-complete", intake.HandoffComplete{Generation: 1, Issue: rig.issue.Key,
		Role: claim.RoleImplementer, Claim: implementer.Claim, Summary: "implemented", Commit: "head",
		HandoffRecord: "implement", HandoffVersion: 1}, engine)
	if issue := readIssue(t, rig.pool, rig.issue.Key); issue.Phase != phase.Testing {
		t.Fatalf("the issue stands at %s after the implementer's completion, want testing: the case's own premise", issue.Phase)
	}

	tester, err := claim.NewToken("legion", rig.issue.Key, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	// The worker's own connection, as the integration cases register one: a prompt reaches no
	// claim without it, and this case is about the tasks that reach the worker.
	rig.sup.deps.Conns.(*fake.Conns).Register(tester, fake.NewConn())
	testerStarts := func() []entryStartRow {
		t.Helper()
		return roleStartRows(t, rig.pool, rig.issue.Key, claim.RoleTester)
	}
	testerStart := func(entry int64) entryStartRow {
		t.Helper()
		starts := testerStarts()
		if len(starts) != 1 || starts[0].request.Entry != entry {
			t.Fatalf("the tester's start rows = %+v, want the one row of entry %d", starts, entry)
		}
		return starts[0]
	}
	givenEntry := func() int64 {
		t.Helper()
		var given int64
		if err := rig.pool.QueryRow(ctx, "select given_entry from claims where token = $1", string(tester)).Scan(&given); err != nil {
			t.Fatalf("read the entry the record holds the tester's claim as given: %v", err)
		}
		return given
	}
	// run is one lane's run of a start row: the executor's work, and then the delete of the row by
	// id that the lane's finish makes (record.Store.FinishOutbox). What the outbox holds afterwards
	// is what the daemon still owes, which is what the rule weighing a role's entry reads beside
	// its claim (workflow.OwedEntry).
	run := func(what string, start entryStartRow) {
		t.Helper()
		if err := rig.runner.execute(ctx, start.row); err != nil {
			t.Fatalf("run %s: %v", what, err)
		}
		if _, err := rig.pool.Exec(ctx, "delete from outbox where id = $1", start.row.ID); err != nil {
			t.Fatalf("finish %s: %v", what, err)
		}
	}

	// The tester takes entry 1's task and begins its turn on it.
	run("the tester's start row of entry 1", testerStart(1))
	machine, found := rig.sup.Machine(tester)
	if !found {
		t.Fatal("the tester's start row created no claim")
	}
	machine.Wait()
	generation := machine.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: tester, Generation: generation},
		supervise.RequestRegister{Claim: tester, Generation: generation, Session: "ses-tester", SessionFile: "/tmp/tester.jsonl",
			CapabilityHash: []byte("capability-of-ses-tester")},
		supervise.RequestReady{Claim: tester, Generation: generation, Session: "ses-tester"},
	} {
		if err := machine.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	testwait.Eventually(t, "entry 1's task to be acknowledged", func() bool {
		p := machine.Claim().Pending
		return p != nil && !p.DeliveredAt.IsZero()
	})
	worked := machine.Claim().Pending.ID
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: tester, DeliveryID: worked}); err != nil {
		t.Fatalf("start the turn of entry 1's task: %v", err)
	}

	// The phase is handed out again while that turn runs: entry 2, with the phase's resume task,
	// whose row the runner holds back because the claim is working entry 1's task.
	issue := readIssue(t, rig.pool, rig.issue.Key)
	if err := startPromoted(ctx, rig.pool, engine, *issue, claim.RoleTester); err != nil {
		t.Fatalf("raise the tester's second entry: %v", err)
	}
	second := testerStart(2)
	if !second.request.ResumeTask {
		t.Fatalf("the start row of entry 2 = %+v, want it marked as the phase's resume task", second.request)
	}
	run("the start row of entry 2", second)
	machine.Wait()
	if got := machine.Claim(); got.Pending == nil || got.Pending.ID != worked || got.Pending.Entry != 1 || got.GivenEntry != 1 {
		t.Fatalf("the claim after the start row of entry 2 = %+v, want it still working entry 1's delivery %s and given entry 1", got, worked)
	}
	entry := roleEntryRun(t, rig.pool, rig.issue.Key, claim.RoleTester).Entry
	if given := givenEntry(); given != 1 || entry.Entry != 2 || entry.Task != second.request.Task {
		t.Fatalf("the record holds the tester's claim given entry %d under a run at entry %d carrying %q, want 1 under 2 carrying the promotion's task %q: the claim stands below its entry, which is what the admission pass reads",
			given, entry.Entry, entry.Task, second.request.Task)
	}

	// The completion that turn reports is of entry 1, which the phase has moved past.
	grants := credential.New(nil)
	handoffs := &fleetHandoffs{handoffs: map[string]dispatch.Handoff{}}
	handler := api.NewServer("127.0.0.1", 0, api.Options{
		Steps: config.DesignGateRootIssues.Steps(), Supervisor: rig.sup, Project: "legion", DispatchProject: "LEGION",
		Pool: rig.pool, Handlers: []intake.Handler{engine}, Completions: completionRunner(rig.pool, engine), Record: records,
		Grants: grants, Dispatch: handoffs,
		Log: quietLogger(),
	}).Handler
	complete := func(report string) (int, string) {
		t.Helper()
		grant, err := grants.Mint(machine.Claim())
		if err != nil {
			t.Fatalf("mint the grant the tester completes with: %v", err)
		}
		body, err := json.Marshal(api.HandoffCompleteRequest{GrantID: grant.ID, Summary: "the tests pass",
			Verdict: "pass", Report: report})
		if err != nil {
			t.Fatal(err)
		}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/legion/v1/handoff/complete", bytes.NewReader(body)))
		return recorder.Code, strings.TrimSpace(recorder.Body.String())
	}
	status, refusal := complete(handoffs.report("test", machine.Claim().Session))
	if status != http.StatusConflict {
		t.Fatalf("the completion of entry 1's task = %d %s, want 409: the phase was entered again, and this turn is on the entry before", status, refusal)
	}
	for _, want := range []string{
		"HANDOFF_STALE_ENTRY",
		"this completion is of entry 1, which is 1 behind the entry 2 the phase is on",
		"nothing was recorded",
		coreworkflow.StaleEntryInstruction,
	} {
		if !strings.Contains(refusal, want) {
			t.Fatalf("the refusal = %s, want it to say %q", refusal, want)
		}
	}
	if got := readIssue(t, rig.pool, rig.issue.Key); got.Phase != phase.Testing {
		t.Fatalf("the issue stands at %s after the refused completion, want testing: a refusal before the fact records nothing", got.Phase)
	}

	// The refusal queued entry 2's own task to the claim.
	owed := testerStart(2)
	if owed.row.ID == second.row.ID || owed.request.Task != entry.Task {
		t.Fatalf("the start the refusal queued = row %d carrying %q, want a row of its own carrying the task the tester's run names (%q)",
			owed.row.ID, owed.request.Task, entry.Task)
	}

	// The admission pass writes no second row for the entry, neither while the claim works the
	// task it holds nor once its turn ends.
	admission := admit.New(records, engine, 1, "LEGION", quietLogger())
	sweeper := &workflowRuntime{pool: rig.pool, records: records, admission: admission,
		handlers: []intake.Handler{engine, admission}, dispatchProject: "LEGION", bootID: "test-boot", log: quietLogger()}
	// Production runs every sweep on the one hold mark workflowRuntime.run gives the sweep loop
	// (pg.Worker(running, pg.ClassSupervise)), reused from one sweep to the next. Each sweep here takes
	// a fresh mark of its own, which the pool's guard reads the same way, since a sweep gives back
	// every connection it took before it returns: either way the guard sees the sweep as in
	// production, rather than refusing nothing on an unmarked context (INFRA-3169).
	sweeper.applyEntrySweep(pg.Worker(ctx, pg.ClassSupervise), time.Now())
	if again := testerStart(2); again.row.ID != owed.row.ID {
		t.Fatalf("the sweep wrote the tester row %d while its worker works entry 1's task, want only the refusal's row %d", again.row.ID, owed.row.ID)
	}
	endTurn(ctx, t, machine, tester)
	if got := machine.Claim(); got.Pending != nil || got.GivenEntry != 1 || got.ServedEntry != 1 {
		t.Fatalf("the claim after the turn = %+v, want its delivery retired, entry 1 given and entry 1 served", got)
	}
	sweeper.applyEntrySweep(pg.Worker(ctx, pg.ClassSupervise), time.Now().Add(time.Second))
	if again := testerStart(2); again.row.ID != owed.row.ID {
		t.Fatalf("the sweep after the turn wrote the tester row %d, want only the refusal's row %d", again.row.ID, owed.row.ID)
	}

	// The worker is given that task and completes it, which is the completion the daemon takes.
	run("the start row the refusal queued", owed)
	machine.Wait()
	if got := machine.Claim(); got.Pending == nil || got.Pending.Entry != 2 || got.Pending.Task != entry.Task || got.GivenEntry != 2 {
		t.Fatalf("the claim after the sweep's start row = %+v, want it queued entry 2's task and given entry 2", got)
	}
	testwait.Eventually(t, "entry 2's task to be acknowledged", func() bool {
		p := machine.Claim().Pending
		return p != nil && !p.DeliveredAt.IsZero()
	})
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: tester, DeliveryID: machine.Claim().Pending.ID}); err != nil {
		t.Fatalf("start the turn of entry 2's task: %v", err)
	}
	// Entry 2's task is work of its own, so the turn that works it completes with a report of its
	// own, which is what the refusal told the worker to do.
	if status, body := complete(`{"phase":"test","entry":2}`); status != http.StatusOK {
		t.Fatalf("the completion of entry 2's task = %d %s, want 200: the worker's turn is on the entry its phases row names", status, body)
	}
	if got := readIssue(t, rig.pool, rig.issue.Key); got.Phase != phase.Reviewing {
		t.Fatalf("the issue stands at %s after the completion of entry 2's task, want reviewing", got.Phase)
	}
}

// seedStartFenceTasks puts a at implementing (entry 4) and b at its own step (entry 3).
// The issue's phase stays implementing. Each task has its own implementer and tester agents.
func seedStartFenceTasks(t *testing.T, rig oneStartRig, bPosition int, bRole claim.Role) {
	t.Helper()
	issue := rig.issue.Key
	ctx := t.Context()
	records := record.NewStore()
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		open, err := records.OpenRuns(ctx, tx, []string{issue})
		if err != nil {
			return err
		}
		for _, run := range open {
			if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			}
		}
		if err := records.DeletePlan(ctx, tx, issue, 1); err != nil {
			return err
		}
		for _, row := range roleStartRows(t, rig.pool, issue, claim.RoleImplementer) {
			if err := records.FinishOutbox(ctx, tx, row.row.ID, ""); err != nil {
				return err
			}
		}
		v := record.PlanVersion{Issue: issue, Generation: 1, Version: 1, ArtifactID: "start-fence-plan",
			Source: record.PlanSourceOwner, GivenBy: mustClaimToken(t, issue, claim.RoleArchitect), GivenAt: time.Now()}
		var tasks []record.PlanTask
		var steps []record.PlanStep
		for _, task := range []string{"a", "b"} {
			tasks = append(tasks, record.PlanTask{Issue: issue, Generation: 1, Task: task, PlanVersion: 1,
				BlockText: "Work on " + task, State: record.TaskWaiting})
			steps = append(steps,
				record.PlanStep{Issue: issue, Generation: 1, Task: task, Position: 1, Role: "implementer", Type: "implementation", Agent: claim.Agent("impl-" + task)},
				record.PlanStep{Issue: issue, Generation: 1, Task: task, Position: 2, Role: "tester", Type: "testing", Agent: claim.Agent("test-" + task)})
		}
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		for _, found := range []struct {
			task     string
			role     claim.Role
			position int
			entry    int64
		}{{"a", claim.RoleImplementer, 1, 4}, {"b", bRole, bPosition, 3}} {
			if _, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, issue, 1, found.task)); err != nil {
				return err
			}
			if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, issue, 1, found.task), record.TaskPlace{Kind: record.PlaceStep, Position: found.position}, record.TaskRunning); err != nil {
				return err
			}
			agent := claim.Agent("impl-" + found.task)
			if found.role == claim.RoleTester {
				agent = claim.Agent("test-" + found.task)
			}
			token, err := claim.AgentToken("legion", issue, agent)
			if err != nil {
				return err
			}
			if _, err := records.StartRun(ctx, tx, storedTaskID(t, tx, records, issue, 1, found.task),
				record.TaskPlace{Kind: record.PlaceStep, Position: found.position},
				record.RunStart{Claim: token, StartedAt: v.GivenAt, Entry: record.RunEntry{Entry: found.entry},
					Record: func(ref record.StepRef) record.StepRecord {
						return record.StepRecord{ID: workflow.StepID(issue, 1, ref.Place(), ref.Starts()), Task: found.task,
							Step: found.position, Kind: record.PlaceStep, Role: string(found.role), Agent: string(token),
							Generation: 1, StartedAt: &v.GivenAt}
					}}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed two tasks for the start fence: %v", err)
	}
}

func runTaskStart(t *testing.T, rig oneStartRig, task string, role claim.Role, agent claim.Role, at phase.Phase, entry int64) claim.Token {
	t.Helper()
	token := mustClaimToken(t, rig.issue.Key, agent)
	row := mustOutboxRow(t, rig.issue.Key, record.SuperviseRequest{Op: "start", Tree: rig.issue.Tree,
		Role: role, Claim: token, Generation: 1, Phase: at, PlanTask: task, Entry: entry, Task: "Work on task " + task + "."}, time.Now())
	row.ID = nextOutboxID(t, rig.pool)
	if err := rig.runner.execute(t.Context(), row); err != nil {
		t.Fatalf("execute %s start for task %s: %v", at, task, err)
	}
	return token
}

func assertTaskStart(t *testing.T, rig oneStartRig, token claim.Token, task string, entry int64) {
	t.Helper()
	machine, found := rig.sup.Machine(token)
	if !found {
		t.Fatalf("task %s's current start created no claim %s", task, token)
	}
	machine.Wait()
	got := machine.Claim().Pending
	if got == nil || got.PlanTask != task || got.Entry != entry {
		t.Fatalf("task %s's current start queued %+v, want its task at entry %d", task, got, entry)
	}
}

func TestTheOutboxFencesEachTaskAgainstItsOwnStepEntry(t *testing.T) {
	t.Parallel()
	rig := newOneStartRig(t)
	seedStartFenceTasks(t, rig, 1, claim.RoleImplementer)

	staleA := runTaskStart(t, rig, "a", claim.RoleImplementer, "impl-a", phase.Implementing, 3)
	if _, found := rig.sup.Machine(staleA); found {
		t.Fatal("task a's start at entry 3 created a claim after a moved to entry 4")
	}
	currentB := runTaskStart(t, rig, "b", claim.RoleImplementer, "impl-b", phase.Implementing, 3)
	assertTaskStart(t, rig, currentB, "b", 3)
}

func TestTheOutboxFencesEachTaskAgainstItsOwnPhase(t *testing.T) {
	t.Parallel()
	rig := newOneStartRig(t)
	seedStartFenceTasks(t, rig, 2, claim.RoleTester)
	rig.sup.deps.StepStands = (&workflowRuntime{pool: rig.pool, records: record.NewStore()}).stepStands

	staleA := runTaskStart(t, rig, "a", claim.RoleTester, "test-a", phase.Testing, 3)
	if _, found := rig.sup.Machine(staleA); found {
		t.Fatal("task a's testing start created a claim while task a was implementing")
	}
	currentB := runTaskStart(t, rig, "b", claim.RoleTester, "test-b", phase.Testing, 3)
	assertTaskStart(t, rig, currentB, "b", 3)
}

// The issue's wait on its open child holds a's start of testing, its owner a (record.ChildrenWait.Owner,
// read from the store): a stands at its testing step with no open run, since the start the wait
// holds has not gone out. b, at testing or at implementing, is no owner of the wait, so the wait
// holds none of its starts, and only b has a queued start; both the outbox and the supervisor
// fence each start against its own task's run, never against another task's wait.
func seedStartWhileSiblingWaits(t *testing.T, bPhase phase.Phase) (oneStartRig, entryStartRow, record.ChildrenWait) {
	t.Helper()
	rig := newOneStartRig(t)
	bRole, bPosition, bAgent := claim.RoleTester, 2, claim.Role("test-b")
	if bPhase == phase.Implementing {
		bRole, bPosition, bAgent = claim.RoleImplementer, 1, "impl-b"
	}
	seedStartFenceTasks(t, rig, bPosition, bRole)
	issue := *readIssue(t, rig.pool, rig.issue.Key)
	now := time.Now().Truncate(time.Microsecond)
	var held record.ChildrenWait
	records := record.NewStore()
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		runs, err := records.OpenRuns(ctx, tx, []string{issue.Key})
		if err != nil {
			return err
		}
		for _, run := range runs {
			if run.Ref.Task().String() == "a" {
				if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
					return err
				}
			}
		}
		task := storedTaskID(t, tx, records, issue.Key, 1, "a")
		if err := records.MoveTask(ctx, tx, task, record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskRunning); err != nil {
			return err
		}
		held = record.ChildrenWait{Owner: task, Start: phase.Testing, Task: "Test a.", Reason: "a child is open",
			Since: now, Children: []string{"LEGION-210"}}
		issue.SetChildrenWait(&held)
		if err := records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: "LEGION-210", Project: "LEGION", Seq: 1,
			Status: record.Carry("todo"), Parent: record.Carry(issue.Key)}); err != nil {
			return err
		}
		if err := recordtest.WriteIssue(ctx, tx, records, issue); err != nil {
			return err
		}
		return workflow.StartOrOwe(ctx, tx, records, issue.Key, record.SuperviseRequest{
			Op: "start", Tree: issue.Tree, Role: bRole, Claim: mustClaimToken(t, issue.Key, bAgent),
			Phase: bPhase, PlanTask: "b", Generation: 1, Entry: 3, Task: "Work on b.",
		}, now)
	}); err != nil {
		t.Fatalf("seed the wait and b's testing start: %v", err)
	}
	rows := roleStartRows(t, rig.pool, issue.Key, bRole)
	if len(rows) != 1 || rows[0].request.PlanTask != "b" {
		t.Fatalf("tester starts while a waits = %+v, want only b's", rows)
	}
	return rig, rows[0], held
}

func assertTaskAStillWaits(t *testing.T, rig oneStartRig, want record.ChildrenWait) {
	t.Helper()
	err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		issue, err := records.Issue(ctx, tx, rig.issue.Key)
		if err != nil {
			return err
		}
		p, err := records.Plan(ctx, tx, rig.issue.Key, 1)
		if err != nil {
			return err
		}
		if issue == nil || issue.ChildrenWait == nil || issue.ChildrenWait.Start != want.Start ||
			issue.ChildrenWait.Task != want.Task || issue.ChildrenWait.Reason != want.Reason ||
			!issue.ChildrenWait.Since.Equal(want.Since) || !record.StartHeldByChildren(*issue, p, "a", phase.Testing) {
			t.Fatalf("a's issue wait = %+v, want %+v holding a's testing start", issue, want)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("read a's issue wait: %v", err)
	}
}

func TestTheOutboxStartsATaskWhileItsSiblingWaitsForChildren(t *testing.T) {
	t.Parallel()
	for _, at := range []phase.Phase{phase.Testing, phase.Implementing} {
		t.Run(string(at), func(t *testing.T) {
			rig, b, held := seedStartWhileSiblingWaits(t, at)
			if err := rig.runner.execute(t.Context(), b.row); err != nil {
				t.Fatalf("execute b's queued start: %v", err)
			}
			// b is no owner of the issue's wait, so its start goes out at a's phase as at any other.
			assertTaskStart(t, rig, b.request.Claim, "b", 3)
			// A duplicate delivery cannot start a while the issue's wait holds a's testing start.
			a := runTaskStart(t, rig, "a", claim.RoleTester, "test-a", phase.Testing, 4)
			if _, found := rig.sup.Machine(a); found {
				t.Fatal("a acquired a claim while its start was held for children")
			}
			assertTaskAStillWaits(t, rig, held)
		})
	}
}

func TestTheSupervisorStartsATaskWhileItsSiblingWaitsForChildren(t *testing.T) {
	t.Parallel()
	for _, at := range []phase.Phase{phase.Testing, phase.Implementing} {
		t.Run(string(at), func(t *testing.T) {
			rig, b, held := seedStartWhileSiblingWaits(t, at)
			rig.sup.deps.StepStands = (&workflowRuntime{pool: rig.pool, records: record.NewStore()}).stepStands
			// Ask the supervisor directly so the outbox's earlier check cannot decide this test.
			spawn := func(task string, token claim.Token, role claim.Role, at phase.Phase) (*supervise.Machine, error) {
				m, _, err := createPinnedForTest(t, rig.sup, t.Context(), supervise.Claim{Token: token, Project: "legion",
					Tree: rig.issue.Tree, Issue: rig.issue.Key, Role: role, State: supervise.StateQueued}, "")
				if err != nil {
					t.Fatalf("create claim for %s: %v", task, err)
				}
				return m, m.Handle(t.Context(), supervise.RequestSpawn{Claim: token, From: supervise.WorkflowLaunch(b.row.ID), Start: supervise.StartWork{
					Phase: at, Generation: b.request.Generation, PlanTask: task,
				}})
			}
			m, err := spawn("b", b.request.Claim, b.request.Role, at)
			if err != nil {
				t.Fatalf("start b under the machine lock: %v", err)
			}
			m.Wait()
			if got := m.Claim(); got.Locator == nil {
				t.Fatalf("b's accepted start did not launch a process: %+v", got)
			}
			a, err := spawn("a", mustClaimToken(t, rig.issue.Key, "test-a"), claim.RoleTester, phase.Testing)
			if !errors.Is(err, supervise.ErrStartLeft) || a.Claim().Locator != nil {
				t.Fatalf("start a under the machine lock = %v, want refusal and no process", err)
			}
			assertTaskAStillWaits(t, rig, held)
		})
	}
}
