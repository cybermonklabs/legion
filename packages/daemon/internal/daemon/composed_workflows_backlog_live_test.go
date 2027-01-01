//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

type composedBacklogRuntime struct {
	*composedWorkerRuntime
	held        atomic.Pointer[composedBacklogStop]
	suspensions atomic.Uint64
}

type composedBacklogStop struct {
	issue      string
	locator    runtime.Locator
	generation uint64
	requested  chan struct{}
	allow      chan struct{}
	once       sync.Once
}

func (r *composedBacklogRuntime) StopTaskScope(ctx context.Context, loc runtime.Locator, generation uint64) error {
	if held := r.held.Load(); held != nil && composedProcessOf(loc) == composedProcessOf(held.locator) && generation == held.generation {
		held.once.Do(func() { close(held.requested) })
		select {
		case <-held.allow:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return r.composedWorkerRuntime.StopTaskScope(ctx, loc, generation)
}

func (r *composedBacklogRuntime) SuspendIssue(ctx context.Context, issue, _ string, authorize func(context.Context) (bool, error), _ ...func(context.Context, runtime.ActRead) error) error {
	if held := r.held.Load(); held != nil && issue == held.issue {
		r.suspensions.Add(1)
	}
	_, err := authorize(ctx)
	return err
}

func composedOutsideBacklog(t *testing.T) {
	const name, priorTask, task = "outside-backlog", "prior", "work"
	ctx := t.Context()
	f := newComposedOutside(t, name)
	f.sourceApp(f.home, f.other)
	runner := &composedBacklogRuntime{composedWorkerRuntime: f.workerRuntimes[f.other]}
	f.decorateRuntime = func(rig *personHandoverRig, workers *composedWorkerRuntime) runtime.Runtime {
		if rig == f.other {
			return runner
		}
		return workers
	}
	f.home.boot()
	f.other.boot()
	priorTeam := f.team(f.other, "Outside team that completed the prerequisite")
	team := f.team(f.other, "Outside team moved to Backlog")
	source := f.issue(f.home, "Source with an outside grant", "backlog", "")
	f.holdSpec(source)
	f.ownerPlan("source-plan", source.Key, f.document(source.Key, priorTask, task), 1,
		composedOutsideTask(priorTask), composedOutsideTask(task, priorTask))
	f.home.approve(source.PrimaryArtifactID)

	priorSlot := f.workflow("before-earlier-take", source.Key).slot(t, priorTask)
	f.requireDaemonTaskTake("earlier-take", priorTeam, source.Key, priorSlot)
	prior := f.worker(f.other, source.Key, claim.RoleImplementer)
	f.assertStart(prior, source.Key, f.workflow("earlier-launch", source.Key).slot(t, priorTask))
	priorHead := f.gitHome.Commit(t, "earlier-work", map[string]string{"prior.txt": "completed work\n"}, "Complete the prerequisite")
	standing := f.report(prior, report.Facts{Summary: "Earlier completed work", Commit: priorHead, Body: `{}`})
	f.completed("earlier-result", source.Key, prior, standing)

	slot := f.workflow("before-outside-take", source.Key).slot(t, task)
	taken := f.requireDaemonTaskTake("outside-take", team, source.Key, slot)
	worker := f.worker(f.other, source.Key, claim.RoleImplementer, prior.start.Claim)
	heldSlot := f.workflow("outside-launch", source.Key).slot(t, task)
	f.assertStart(worker, source.Key, heldSlot)
	if heldSlot.TeamRun != team.run || heldSlot.Attempt != taken.Attempt || worker.start.TeamIssue != team.issue || worker.start.Launch != 1 || worker.start.StartTicks == 0 {
		t.Fatalf("outside grant and launch do not name the executing team's original task: %+v, %+v", heldSlot, worker.start)
	}
	built := f.streams[f.other]
	built.mu.Lock()
	launchStore := built.store
	built.mu.Unlock()
	launchKey := claim.TaskLaunch{Issue: source.Key, Task: worker.start.Task, Attempt: taken.Attempt, Launch: 1}
	readLaunch := func() store.SavedTaskLaunch {
		t.Helper()
		launch, err := launchStore.ReadTaskLaunch(ctx, launchKey, team.run)
		if err != nil || launch.BindingID != worker.start.BindingID || launch.Session != worker.start.Session ||
			launch.ProcessGeneration != worker.start.Generation || launch.ProcessLocator == nil || launch.Claim != worker.start.Claim {
			t.Fatalf("the daemon did not retain the original process binding: %+v (%v)", launch, err)
		}
		return launch
	}
	original := readLaunch()
	if original.ExecutionEndedAt != nil || original.ScopeEnd != nil {
		t.Fatalf("the original launch already ended before the move: %+v", original)
	}
	gate := &composedBacklogStop{issue: team.issue, locator: *original.ProcessLocator, generation: original.ProcessGeneration,
		requested: make(chan struct{}), allow: make(chan struct{})}
	var release sync.Once
	allowStop := func() { release.Do(func() { close(gate.allow) }) }
	defer allowStop()
	runner.held.Store(gate)
	alive := func() bool {
		ticks, running, err := startTicks(worker.start.PID)
		return err == nil && running && ticks == worker.start.StartTicks
	}
	observe := func() runtime.Observation {
		t.Helper()
		state, err := runner.Probe(ctx, gate.locator)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	launches := func() []composedLaunch {
		return slices.DeleteFunc(runner.launchesFor(source.Key), func(l composedLaunch) bool {
			return l.teamIssue != team.issue && l.spec.Issue != team.issue
		})
	}
	if starts := launches(); !alive() || observe().Kind != runtime.Alive || len(starts) != 1 || starts[0].method != "Spawn" || starts[0].attempt != taken.Attempt {
		t.Fatalf("expected one live original Spawn before the move, got %+v", starts)
	}
	if before := f.other.issue(team.issue); before.Status != "in_progress" {
		t.Fatalf("the executing issue was not in progress before the move: %+v", before)
	}
	if moved := f.other.setStatus(team.issue, "backlog"); moved.Status != "backlog" {
		t.Fatalf("the executing issue did not move to backlog: %+v", moved)
	}
	f.sourceUnchanged(source)

	readWorkflow := func(label string) dispatch.WorkflowSnapshot {
		t.Helper()
		body := f.callWith(f.clients[f.home], label, http.MethodGet, "/api/v2/issues/"+source.Key+"/workflow", nil, http.StatusOK)
		var snapshot dispatch.WorkflowSnapshot
		if err := json.Unmarshal(body, &snapshot); err != nil || snapshot.Issue != source.Key || snapshot.Project != f.home.cfg.Project {
			t.Fatalf("read source workflow %s: %s (%v)", label, body, err)
		}
		return snapshot
	}
	releaseSlot := func(snapshot dispatch.WorkflowSnapshot) dispatch.WorkflowTaskSlot {
		t.Helper()
		for _, candidate := range snapshot.Tasks {
			if candidate.Key == heldSlot.Key {
				return candidate
			}
		}
		t.Fatalf("source workflow lost original task %s", heldSlot.Key)
		return dispatch.WorkflowTaskSlot{}
	}
	closed := testwait.Until(t, "close of the exact outside grant after the Backlog move", func() (dispatch.WorkflowTaskSlot, bool) {
		slot := releaseSlot(readWorkflow("wait-for-grant-close"))
		return slot, slot.ClosedAt != nil && slot.ReleaseID != "" && slot.Attempt == taken.Attempt && slot.TeamRun == team.run
	})
	select {
	case <-gate.requested:
	case <-time.After(20 * time.Second):
		before := readLaunch()
		if alive() && observe().Kind != runtime.Gone && before.ExecutionEndedAt == nil && before.ScopeEnd == nil {
			t.Fatalf("omit-shutdown: the original process stayed alive without a recorded execution end (PID %d)", worker.start.PID)
		}
		t.Fatalf("the exact launcher stop was not observed: %+v", before)
	}
	if stopped := readLaunch(); !alive() || stopped.ExecutionEndedAt != nil || stopped.ScopeEnd != nil {
		t.Fatalf("the delayed launcher did not hold the original process before its recorded end: %+v", stopped)
	}
	composedCapture(t, name+"-stop-request.json", map[string]any{"worker": worker.start, "locator": gate.locator, "generation": gate.generation, "release": closed})

	// Dispatch may accept the same status without appending another transition. Keep its
	// original suspension payload so the daemon also processes that move a second time.
	type suspension struct {
		id      int64
		payload json.RawMessage
	}
	pool, err := pgxpool.New(ctx, f.other.cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	kind := string(record.OutboxKindIssueSuspend)
	originalMove := testwait.Until(t, "the daemon's original Backlog suspension row", func() (suspension, bool) {
		var row suspension
		err := pool.QueryRow(ctx, `select id, payload from outbox where issue = $1 and kind = $2 order by id desc limit 1`, team.issue, kind).Scan(&row.id, &row.payload)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatal(err)
		}
		return row, err == nil && row.id > 0 && json.Valid(row.payload)
	})
	waitForSuspension := func(id int64) {
		t.Helper()
		testwait.Until(t, "acknowledgement of the Backlog suspension row", func() (int64, bool) {
			var pending bool
			if err := pool.QueryRow(ctx, `select exists (select 1 from outbox where id = $1)`, id).Scan(&pending); err != nil {
				t.Fatal(err)
			}
			return id, !pending
		})
	}

	attemptOf := func(snapshot dispatch.WorkflowSnapshot, id string) dispatch.WorkflowAttempt {
		t.Helper()
		attempt, ok := taskAttemptOf(snapshot, id)
		if !ok {
			t.Fatalf("source workflow lost original attempt %s", id)
		}
		return attempt
	}
	beforeResult := attemptOf(readWorkflow("before-late-report"), taken.Attempt)
	if beforeResult.Current || beforeResult.Report != nil {
		t.Fatalf("the closed grant must retain the original attempt without making it current or recording a result: %+v", beforeResult)
	}
	head := f.gitHome.Commit(t, "late-work", map[string]string{"work.txt": "late result\n"}, "Produce the late report's commit")
	facts := report.Facts{Summary: "Report after the executing issue moved to Backlog", Commit: head, Body: `{}`}
	if err := worker.input.Encode(composedWorkerReportInput{Facts: facts, Replay: true, WaitForStop: true}); err != nil {
		t.Fatal(err)
	}
	answered := worker.read(t)
	late := answered.Receipt
	if late == nil || late.ID == "" || !late.ForLaunch(source.Key, taken.Attempt, 1, worker.start.Session) || !late.Facts.SameAs(facts) {
		t.Fatalf("the original worker's late report did not receive its own receipt: %+v", answered)
	}
	afterReport := readWorkflow("after-late-report")
	afterResult := attemptOf(afterReport, taken.Attempt)
	if !reflect.DeepEqual(beforeResult.Report, afterResult.Report) || beforeResult.Decision != afterResult.Decision ||
		beforeResult.PassStands != afterResult.PassStands || beforeResult.Delivered != afterResult.Delivered {
		t.Fatalf("accept-late-report: the late report changed the current result: before %+v, after %+v", beforeResult, afterResult)
	}
	if late.Status != report.Historical || answered.ReportKey == "" || !reflect.DeepEqual(late, answered.ReplayReceipt) {
		t.Fatalf("Dispatch did not keep and replay one historical receipt: %+v", answered)
	}
	if stillClosed := releaseSlot(afterReport); !reflect.DeepEqual(stillClosed, closed) || !alive() {
		t.Fatalf("the historical report was not observed while the original grant was closed and the worker still alive: %+v", stillClosed)
	}
	composedCapture(t, name+"-historical-report.json", answered)

	allowStop()
	ended := testwait.Until(t, "the original worker to be gone with a durable execution end", func() (store.SavedTaskLaunch, bool) {
		launch := readLaunch()
		return launch, launch.ExecutionEndedAt != nil && launch.ScopeEnd != nil && observe().Kind == runtime.Gone && !alive()
	})
	composedCapture(t, name+"-launch-ended.json", ended)
	testwait.Until(t, "Dispatch to reopen the same release after the recorded end", func() (dispatch.WorkflowTaskSlot, bool) {
		slot := releaseSlot(readWorkflow("wait-for-release-open"))
		return slot, slot.ReleaseID == closed.ReleaseID && slot.ClosedAt == nil && slot.Attempt == ""
	})
	waitForSuspension(originalMove.id)
	firstSuspensions := runner.suspensions.Load()
	if firstSuspensions == 0 {
		t.Fatal("the executing daemon did not process the original suspension")
	}
	if moved := f.other.setStatus(team.issue, "backlog"); moved.Status != "backlog" {
		t.Fatalf("the same Backlog write did not replay: %+v", moved)
	}
	var replayID int64
	if err := pool.QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ($1, $2, $3, 0, now(), '') returning id`, kind, team.issue, originalMove.payload).Scan(&replayID); err != nil || replayID <= originalMove.id {
		t.Fatalf("requeue the exact observed Backlog suspension: row %d (%v)", replayID, err)
	}
	waitForSuspension(replayID)
	if runner.suspensions.Load() <= firstSuspensions {
		t.Fatal("the executing daemon did not process the replayed suspension")
	}
	if replayed := readLaunch(); !reflect.DeepEqual(ended, replayed) || observe().Kind != runtime.Gone || alive() || len(launches()) != 1 {
		t.Fatalf("replaying the move changed or replaced the original launch: ended %+v, replayed %+v, launches %+v", ended, replayed, launches())
	}
	composedCapture(t, name+"-move-replay.json", map[string]any{"original_outbox": originalMove.id, "replayed_outbox": replayID, "launch": ended})
	final := readWorkflow("after-backlog-replay")
	if attempt := attemptOf(final, taken.Attempt); attempt.Current || attempt.Report != nil ||
		len(attempt.Launches) != 1 || attempt.Launches[0].Number != 1 || !attempt.Launches[0].Retired || attempt.Launches[0].ScopeEndedAt == nil {
		t.Fatalf("the source workflow did not keep the historical original launch without a new result: %+v", attempt)
	}
	f.completed("earlier-result-after-replay", source.Key, prior, standing)
	f.sourceUnchanged(source)
	assertComposedHistoricalReport(t, f.board.database, *late)
	f.finish([]composedWorkerStart{prior.start, worker.start}, []report.Receipt{standing, *late})
}

func assertComposedHistoricalReport(t *testing.T, database string, receipt report.Receipt) {
	t.Helper()
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var count int
	var id, state, body string
	if err := pool.QueryRow(ctx, `select count(*) over (), id::text, state, historical_body
		from workflow_run_reports where issue_key = $1 and run_id = $2::uuid`, receipt.Issue, receipt.Run).Scan(&count, &id, &state, &body); err != nil ||
		count != 1 || id != receipt.ID || state != string(report.Historical) || body != receipt.Body {
		t.Fatalf("Dispatch did not store exactly one historical report for the original attempt: %d rows, receipt %q, state %q, body %q (%v)", count, id, state, body, err)
	}
}
