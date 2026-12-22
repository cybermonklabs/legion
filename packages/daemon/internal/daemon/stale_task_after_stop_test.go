package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planmodel "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// finishFixtureTaskJoin stands in for GitHub in fixtures that do not run the branch outbox.
// It finishes the queued join for a task with no inputs; the workflow still starts the worker.
func finishFixtureTaskJoin(t *testing.T, pool *store.Pool, issue string, generation uint64, task, branch string, handlers ...intake.Handler) record.TaskBranch {
	t.Helper()
	ctx := t.Context()
	row := record.OutboxRow{Issue: issue, Kind: record.OutboxKindTaskBranch}
	if err := pool.QueryRow(ctx, `select id, payload from outbox where issue = $1 and kind = $2
		and (payload->>'generation')::bigint = $3 and payload->>'task' = $4`, issue, string(row.Kind), int64(generation), task).Scan(&row.ID, &row.Payload); err != nil {
		t.Fatalf("read the branch join of task %s of %s at generation %d: %v", task, issue, generation, err)
	}
	decoded, err := record.DecodeOutboxPayload(row)
	if err != nil {
		t.Fatalf("decode task branch row %d: %v", row.ID, err)
	}
	join, ok := decoded.(record.TaskBranch)
	if !ok || join.ReadAttestations || join.Attempt <= 0 {
		t.Fatalf("task branch row %d = %+v, want a queued join", row.ID, decoded)
	}
	if join.Allocation != 0 {
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			if _, err := record.KeepTaskRefStart(ctx, tx, join.Allocation, branch, stepRecordsBase); err != nil {
				return err
			}
			if err := record.CheckTaskRefStart(ctx, tx, join.Allocation, branch); err != nil {
				return err
			}
			return record.FinishTaskRefStart(ctx, tx, join.Allocation, branch)
		}); err != nil {
			t.Fatalf("record the prepared task branch %s: %v", branch, err)
		}
	}
	runner := outbox{pool: pool, handlers: handlers}
	if err := runner.joined(ctx, row, intake.TaskJoined{Issue: issue, Generation: generation, Task: task,
		Branch: branch, Attempt: join.Attempt, Allocation: join.Allocation, Head: stepRecordsBase}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "delete from outbox where id = $1", row.ID); err != nil {
		t.Fatalf("finish task branch row %d: %v", row.ID, err)
	}
	return join
}

// A stopped task's replacement can reach the same phase and run before the outbox stops its old
// worker. That worker must drop its old entry at ready, before either queued row can retire it.
func TestAStoppedTasksOldEntryIsNotDeliveredAfterAReplacementPlan(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Admitted, Generation: 1,
		Status: "in_progress", DispatchStatus: "in_progress"}
	putOutboxIssue(t, pool, records, issue)
	trees := outboxTreeStore(t, pool, issue.Tree)
	holdSlot(t, pool, issue.Key)
	engine := entryEngine(t)
	owner := mustClaimToken(t, issue.Key, claim.RoleArchitect)
	const document = "plan-artifact"
	const oldText, newText = "stale-task-original-marker", "stale-task-replacement-marker"
	const oldSteps = " Steps: 1 implementer, 2 reviewer then"
	const newSteps = " Steps: 1 implementer, 2 reviewer, 3 acceptance:owner then"
	applyFact(t, pool, "api", "plan-v1", intake.PlanGiven{Issue: issue.Key, Generation: issue.Generation, GivenBy: owner,
		Plan: planmodel.Plan{ArtifactID: document, Version: 1, Tasks: []planmodel.Task{{ID: "a", Text: oldText,
			Steps: []planmodel.Step{{Role: "implementer"}, {Role: "reviewer"}}}}},
	}, engine)
	if err := store.TransactScoped(engine.OpenFact(ctx), pool, "the first phase's fact", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		if err := engine.StartFirstPhase(ctx, tx, issue, nil); err != nil {
			return err
		}
		return engine.SettleFact(ctx, tx)
	}); err != nil {
		t.Fatalf("start task a's first step: %v", err)
	}
	branch := "legion/LEGION-208.a"
	finishFixtureTaskJoin(t, pool, issue.Key, issue.Generation, "a", branch, engine)
	starts := roleStartRows(t, pool, issue.Key, claim.RoleImplementer)
	if len(starts) != 1 || starts[0].request.Entry <= 0 || starts[0].request.PlanTask != "a" ||
		starts[0].request.Phase != phase.Implementing || !strings.Contains(starts[0].request.Task, oldSteps) {
		t.Fatalf("initial implementing starts = %+v, want task a's original two-step plan at a positive entry", starts)
	}
	first := starts[0]
	entry := first.request.Entry
	holdsText(t, "original implementer", first.request.Task, oldText, newText)

	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	sender := &workflowRuntime{pool: pool, records: records}
	sup.deps.Store, sup.deps.StepStands, sup.deps.TaskText = trees, sender.stepStands, sender.taskText
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup,
		trees: trees, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), now: time.Now,
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + issue.Key}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
	}
	// As in the entry tests, execute the stored row and finish it by id, leaving unrelated writes alone.
	run := func(row record.OutboxRow) {
		t.Helper()
		if err := runner.execute(ctx, row); err != nil {
			t.Fatalf("execute supervise row %d: %v", row.ID, err)
		}
		if _, err := pool.Exec(ctx, "delete from outbox where id = $1", row.ID); err != nil {
			t.Fatalf("finish supervise row %d: %v", row.ID, err)
		}
	}
	run(first.row)
	token := mustClaimToken(t, issue.Key, claim.RoleImplementer)
	machine, found := sup.Machine(token)
	if !found {
		t.Fatal("the implementing start created no worker")
	}
	testwait.Returns(t, "the implementer's machine's decisions in flight to end", machine.Wait)
	launched := machine.Claim()
	pending := launched.Pending
	if launched.State != supervise.StateLaunching || pending == nil || pending.Entry != entry || pending.PlanTask != "a" ||
		pending.Generation != issue.Generation || pending.Phase != phase.Implementing ||
		!pending.DeliveredAt.IsZero() || !pending.ConfirmedAt.IsZero() {
		t.Fatalf("original launch = %+v, pending %+v; want entry %d of task a queued and unsent", launched, pending, entry)
	}
	oldDelivery, oldLaunch := pending.ID, launched.Generation

	applyFact(t, pool, "api", "stop-task-a", intake.TaskStopped{Issue: issue.Key, Task: "a", By: owner, Generation: issue.Generation}, engine)
	if stopped := readIssue(t, pool, issue.Key); stopped == nil || stopped.Phase != phase.Held || stopped.Hold == nil ||
		stopped.Hold.From != phase.Implementing || stopped.Hold.Reason != record.HoldTaskStopped {
		t.Fatalf("issue after stop_task = %+v, want held from implementing for its stopped task", stopped)
	}
	stop := record.OutboxRow{Issue: issue.Key, Kind: record.OutboxKindSupervise}
	if err := pool.QueryRow(ctx, `select id, payload from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'step_stop' order by id`, issue.Key).Scan(&stop.ID, &stop.Payload); err != nil {
		t.Fatalf("read the queued step_stop: %v", err)
	}
	applyFact(t, pool, "api", "plan-v2", intake.PlanGiven{Issue: issue.Key, Generation: issue.Generation, GivenBy: owner,
		Plan: planmodel.Plan{ArtifactID: document, Version: 2, Tasks: []planmodel.Task{{ID: "a", Text: newText,
			Steps: []planmodel.Step{{Role: "implementer"}, {Role: "reviewer"}, {Role: "acceptance", Key: "owner"}}}}},
		Held: intake.HeldPlan{ArtifactID: document, Version: 1},
	}, engine)
	finishFixtureTaskJoin(t, pool, issue.Key, issue.Generation, "a", branch, engine)
	var stored *record.StoredPlan
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		stored, err = records.Plan(ctx, tx, issue.Key, issue.Generation)
		return err
	}); err != nil {
		t.Fatalf("read the replacement plan: %v", err)
	}
	if stored == nil || stored.Version.Version != 2 || stored.Version.ArtifactID != document {
		t.Fatalf("stored plan = %+v, want version 2 of the same document", stored)
	}
	if task, ok := stored.TaskOf("a"); !ok || task.State != record.TaskRunning || task.BlockText != newText ||
		task.StoppedReason != "" || task.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) {
		t.Fatalf("replacement task a = %+v (found %v), want the new text running at step 1 with no stop", task, ok)
	}
	if replaced := readIssue(t, pool, issue.Key); replaced == nil || replaced.Phase != phase.Implementing ||
		replaced.Generation != issue.Generation || replaced.Hold != nil {
		t.Fatalf("issue after plan v2 = %+v, want implementing in the same run with no hold", replaced)
	}
	// A phase worker's entry is its run's: its phases row holds none (record.Store.PutPhase).
	role := rolePhaseRow(t, pool, issue.Key, claim.RoleImplementer)
	raised := roleEntryRun(t, pool, issue.Key, claim.RoleImplementer)
	starts = roleStartRows(t, pool, issue.Key, claim.RoleImplementer)
	if raised.Entry.Entry != entry+1 || role.StepTask != "a" || role.StepPlace != 1 || len(starts) != 1 ||
		starts[0].request.Entry != entry+1 || starts[0].request.PlanTask != "a" || starts[0].row.ID <= stop.ID || stop.ID <= first.row.ID {
		t.Fatalf("replacement phase row = %+v, entry run %+v, starts %+v, stop row %d; want entry %d after the old start and stop", role, raised, starts, stop.ID, entry+1)
	}
	replacement := starts[0]
	if held := machine.Claim(); held.Generation != oldLaunch || held.LastStartRow != first.row.ID || held.Pending == nil ||
		held.Pending.ID != oldDelivery || held.Pending.Entry != entry || !held.Pending.DeliveredAt.IsZero() || !held.Pending.ConfirmedAt.IsZero() {
		t.Fatalf("claim before the old worker connects = %+v, want its original unsent delivery untouched", held)
	}

	sessionFile := t.TempDir() + "/implementer.jsonl"
	ready := func(conn *fake.Conn) {
		t.Helper()
		sup.deps.Conns.(*fake.Conns).Register(token, conn)
		generation := machine.Claim().Generation
		for _, ev := range []supervise.Event{
			supervise.StreamHello{Claim: token, Generation: generation},
			supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses-implementer", SessionFile: sessionFile},
			supervise.RequestReady{Claim: token, Generation: generation, Session: "ses-implementer"},
		} {
			if err := machine.Handle(ctx, ev); err != nil {
				t.Fatalf("handle %T: %v", ev, err)
			}
		}
		testwait.Returns(t, "the implementer's machine's decisions in flight to end", machine.Wait)
	}
	// Neither queued row has run: readiness must exercise the delivery fence, not the stop's retirement.
	oldConn := fake.NewConn()
	ready(oldConn)
	if prompts := oldConn.Prompts(); len(prompts) != 0 {
		t.Fatalf("stopped entry %d reached the worker before step_stop or the replacement start ran: %+v", entry, prompts)
	}
	if held := machine.Claim().Pending; held != nil {
		t.Fatalf("pending after the old launch became ready = %+v, want its superseded entry retired", held)
	}

	run(stop)
	testwait.Returns(t, "the implementer's machine's decisions in flight to end", machine.Wait)
	if held := machine.Claim(); held.State != supervise.StateSuspended || held.Pending != nil {
		t.Fatalf("claim after step_stop = %+v, want suspended with no pending task", held)
	}
	sup.deps.Conns.(*fake.Conns).Remove(token)
	run(replacement.row)
	testwait.Returns(t, "the implementer's machine's decisions in flight to end", machine.Wait)
	if held := machine.Claim(); held.State != supervise.StateLaunching || held.Generation <= oldLaunch {
		t.Fatalf("claim after the replacement start = %+v, want a new launch", held)
	}
	conn := fake.NewConn()
	ready(conn)
	prompts := conn.Prompts()
	got := machine.Claim().Pending
	if len(prompts) != 1 || got == nil || prompts[0].DeliveryID != got.ID || got.Entry != entry+1 ||
		got.Generation != issue.Generation || got.PlanTask != "a" || got.Phase != phase.Implementing || got.DeliveredAt.IsZero() {
		t.Fatalf("replacement prompts = %+v, pending %+v; want the delivered prompt of task a at entry %d in run %d", prompts, got, entry+1, issue.Generation)
	}
	holdsText(t, "replacement implementer", prompts[0].Message, newText, oldText)
	if !strings.Contains(prompts[0].Message, newSteps) || strings.Contains(prompts[0].Message, oldSteps) {
		t.Fatalf("replacement prompt = %q, want the new three-step list and never the old two-step list", prompts[0].Message)
	}
	if prompts := oldConn.Prompts(); len(prompts) != 0 {
		t.Fatalf("old launch received prompts after its replacement: %+v", prompts)
	}
}
