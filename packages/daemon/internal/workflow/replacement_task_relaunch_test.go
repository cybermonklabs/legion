package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A stopped task's replacing start must replace the task its worker's claim already holds, not
// only its queued outbox start. Here the claim is working a delivered resume of t-pr-b, so that
// delivery names no entry. The owner stops t-pr-b and gives a version with t-mechanism in its
// place. The controller takes over the held suspension, the process dies, and the controller
// resumes the claim. The replacing start reaches the launching claim before its ready.
// StepStands sees the claim's new open run, and the held resume carries no entry to reject.
// SentTask deliberately keeps a removed task's text, so the claim must hold the replacing start
// before the relaunch sends it.
func TestAStoppedTasksReplacingVersionReplacesItsDeliveredStartAtRelaunch(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepEngine(nil)
	apply := applyFacts(t, pool, engine)
	root := stepRoot(t, pool, phase.Admitted)
	task := givenTask(t, "Open pull request B.", "implementer:builder", "reviewer")
	task.ID = "t-pr-b"
	mustTake(t, "version 1", apply(planID(root.Key, root.Generation, 1), ownersPlan(t, root.Key, root.Generation, 1, task)))
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})

	startOf := func() (int64, record.SuperviseRequest) {
		t.Helper()
		var id int64
		var start record.SuperviseRequest
		for _, row := range issueOutboxOf(t, pool, root.Key, "supervise") {
			if request := decodeSupervise(t, row); request.Op == "start" && request.Role == claim.RoleImplementer {
				id, start = row.id, request
			}
		}
		if id == 0 {
			t.Fatal("the implementer has no start")
		}
		return id, start
	}
	firstID, first := startOf()
	st, err := store.Open(t.Context(), pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	token := claim.Token(treeRoleToken(t, root.Key, claim.RoleImplementer))
	rt := fake.NewRuntime()
	locator, err := rt.Spawn(ctx, runtime.SpawnSpec{Claim: token, Generation: 1})
	if err != nil {
		t.Fatal(err)
	}
	held := supervise.Delivery{ID: "outbox:resume", Task: phaseResumeTask(t, pool, engine, root.Key), PlanTask: first.PlanTask,
		Phase: first.Phase, Generation: first.Generation, QueuedAt: stepClock, DeliveredAt: stepClock,
		ConfirmedAt: stepClock, Prompted: true, Ran: true}
	c, err := st.AdmitClaim(ctx, supervise.Claim{Token: token, Project: "legion", Tree: root.Tree, Issue: root.Key,
		Role: claim.RoleImplementer, Generation: 1, State: supervise.StateWorking, Locator: &locator,
		Session: "ses-implementer", SessionFile: "/sessions/implementer.jsonl", SessionAgent: first.Agent,
		GivenEntry: first.Entry, LastStartRow: firstID, PluginContract: 1, LastTurnStart: stepClock, Pending: &held})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutClaimAndDelivery(ctx, c, held); err != nil {
		t.Fatal(err)
	}
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		return engine.store.FinishOutbox(ctx, tx, firstID, "")
	})
	conns := fake.NewConns()
	deps := supervise.Deps{
		Runtime: rt, Conns: conns, Store: st, Specs: relaunchSpecs{}, Clock: stillClock{},
		Limits: supervise.Limits{LaunchFailures: 3, PromptFailures: 3, PromptRetires: 2},
		Timeouts: supervise.Timeouts{Boot: time.Minute, RegistrationIntervals: 3, RPC: time.Second,
			Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract: 1, RefreshGate: supervise.NewRefreshGate(0),
	}
	deps.StepStands = func(ctx context.Context, c supervise.Claim, d supervise.Delivery) (bool, error) {
		stands := true
		err := store.TransactWith(ctx, st.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			issue, err := engine.store.Issue(ctx, tx, c.Issue)
			if err != nil || issue == nil {
				return err
			}
			generation := d.Generation
			if generation == 0 {
				generation = issue.Generation
			} else if generation != issue.Generation {
				stands = false
				return nil
			}
			stands, err = engine.store.StepStands(ctx, tx, c.Issue, generation, c.Token, d.Phase)
			if err != nil || !stands || d.Entry == 0 {
				return err
			}
			runs, err := engine.store.EntryRuns(ctx, tx, []string{c.Issue})
			if err != nil {
				return err
			}
			run, _ := record.RoleEntryRun(runs, c.Issue, c.Role)
			stands = d.Entry >= run.Entry.Entry
			return nil
		})
		return stands, err
	}
	deps.TaskText = func(ctx context.Context, _ supervise.Claim, d supervise.Delivery) (string, []byte, error) {
		text := d.Task
		err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			stored, err := engine.store.Plan(ctx, tx, root.Key, d.Generation)
			if err == nil {
				text = SentTask(d.Task, d.PlanTask, stored)
			}
			return err
		})
		return text, d.News, err
	}
	machine, err := supervise.NewMachine(ctx, deps, c)
	if err != nil {
		t.Fatal(err)
	}
	defer machine.Wait()
	send := func(event supervise.Event) {
		t.Helper()
		if err := machine.Handle(ctx, event); err != nil {
			t.Fatalf("handle %T: %v", event, err)
		}
		machine.Wait()
	}

	mustTake(t, "the owner's stop", apply("stop", ownersStop(t, root, task.ID)))
	stop := superviseRowsOf(t, pool, root.Key, "step_stop")[0]
	if err := machine.Handle(ctx, supervise.RequestSuspend{Claim: token, By: supervise.SuspendedByDaemon, Reason: stop.Reason}); !errors.Is(err, supervise.ErrSuspendHeld) {
		t.Fatalf("the stop's suspension = %v, want it held for the worker's turn", err)
	}
	task.ID, task.Text = "t-mechanism", "Build the mechanism."
	mustTake(t, "the replacing version", apply(planID(root.Key, root.Generation, 2), ownersPlan(t, root.Key, root.Generation, 2, task)))
	id, start := startOf()
	if start.PlanTask != task.ID || start.Entry <= first.Entry || start.Agent != first.Agent {
		t.Fatalf("the replacing start = %+v, want the new task at a higher entry on the same agent", start)
	}
	if err := machine.Handle(ctx, supervise.RequestSuspend{Claim: token, By: supervise.SuspendedByController}); !errors.Is(err, supervise.ErrSuspendHeld) {
		t.Fatalf("the controller's suspension = %v, want it held for the worker's turn", err)
	}
	send(supervise.RuntimeObservation{Observation: runtime.Observation{Locator: locator, Kind: runtime.Gone}})
	if c := machine.Claim(); c.State != supervise.StateSuspended || c.Pending == nil || !c.Pending.Interrupted {
		t.Fatalf("after the process died the claim = %+v, want it suspended holding its interrupted task", c)
	}
	send(supervise.RequestResume{Claim: token, By: supervise.SuspendedByController})
	replacing := supervise.RequestDeliver{Claim: token, ID: fmt.Sprintf("outbox:%d", id), Row: id, Task: start.Task,
		PlanTask: start.PlanTask, Phase: start.Phase, Generation: start.Generation, Entry: start.Entry, Agent: start.Agent}
	if err := machine.StartedBy(ctx, id, &replacing); err != nil {
		t.Fatal(err)
	}
	delivered := machine.Handle(ctx, replacing)
	conn := fake.NewConn()
	conns.Register(token, conn)
	generation := machine.Claim().Generation
	send(supervise.StreamHello{Claim: token, Generation: generation})
	send(supervise.RequestRegister{Claim: token, Generation: generation, Session: c.Session, SessionFile: c.SessionFile,
		CapabilityHash: []byte("capability"), PluginContract: 1})
	send(supervise.RequestReady{Claim: token, Generation: generation, Session: c.Session})
	prompts := conn.Prompts()
	if delivered != nil || len(prompts) != 1 || !strings.Contains(prompts[0].Message, "Task: t-mechanism.") ||
		!strings.Contains(prompts[0].Message, "\nBuild the mechanism.\n") || strings.Contains(prompts[0].Message, "Task: t-pr-b.") ||
		strings.Contains(prompts[0].Message, "\nOpen pull request B.\n") {
		t.Fatalf("the replacing delivery answered %v; the relaunch sent %+v; want t-mechanism's Task line and block text, not t-pr-b's", delivered, prompts)
	}
	if c := machine.Claim(); c.Pending == nil || c.Pending.ID != replacing.ID || c.Pending.PlanTask != task.ID {
		t.Fatalf("the relaunched claim holds %+v, want the replacing start", c.Pending)
	}
	stored, found, err := st.ReadClaim(ctx, token)
	if err != nil || !found || stored.Pending == nil || stored.Pending.ID != replacing.ID || stored.Pending.PlanTask != task.ID ||
		stored.GivenEntry != start.Entry {
		t.Fatalf("the stored claim = %+v (found %t, error %v), want the replacing start and entry %d", stored, found, err, start.Entry)
	}
}
