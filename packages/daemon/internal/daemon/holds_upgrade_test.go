package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestUpgradeRetiresTheStoppedTaskWithoutStoppingItsWorker(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	// Seed with the current record code, but leave the data migration for the daemon's boot.
	st, dsn := storeBefore(t, "no_mid_phase_child_stop.up.sql")
	cfg := workflowConfigOn(t, workflowNATS(t), liveTreeBoard)
	cfg.PostgresDSN = dsn
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	root, child := cfg.Project+"-310", cfg.Project+"-311"
	token, err := claim.NewToken(project, root, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	const session, bootToken = "ses-upgrade-implementer", "upgrade-implementer-boot"
	rt := fake.NewRuntime()
	loc, err := rt.Spawn(ctx, runtime.SpawnSpec{Claim: token, Role: claim.RoleImplementer, Generation: 1})
	if err != nil {
		t.Fatal(err)
	}
	calls := len(rt.Calls())
	at := time.Now().UTC().Add(-time.Minute)
	wait := record.ChildrenWait{Start: phase.Implementing, Task: "Finish the parent change.", Reason: "a child is still open",
		Since: at, Children: []string{child}}
	seedWorkflowTreeIn(t, st, project, record.Issue{Key: root, Tree: root, Project: cfg.Project, Title: "Parent",
		Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Phase: phase.AwaitingChildren,
		Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true, LastDispatchSeq: 1,
		ChildrenWait: &wait, ChildrenWaitedAt: &at},
		supervise.Claim{Token: token, Project: project, Issue: root, Tree: root, Role: claim.RoleImplementer,
			Generation: 1, State: supervise.StateWorking, Session: session, SessionFile: filepath.Join(cfg.StateDir, "implementer.jsonl"),
			Locator: &loc, PluginContract: api.DaemonAPIVersion(), BootTokenHash: supervise.HashBootToken(bootToken),
			ServingGeneration: 1, GivenEntry: 1, LastTurnStart: at,
			Pending: &supervise.Delivery{ID: "stopped-delivery", Task: "Work before the wait.", Phase: phase.Implementing,
				PlanTask: "default", Generation: 1, Entry: 1, QueuedAt: at, DeliveredAt: at, ConfirmedAt: at}})
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := recordtest.SeedEntry(ctx, tx, record.NewStore(), root, claim.RoleImplementer,
			record.RunEntry{Entry: 1, Task: "Work before the wait."}, at)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	setChild := func(status string, seq int64) {
		t.Helper()
		if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			return record.NewStore().PutDispatchIssue(ctx, tx, record.DispatchReading{Key: child, Project: cfg.Project, Seq: seq,
				Status: record.Carry(status), Parent: record.Carry(root)})
		}); err != nil {
			t.Fatal(err)
		}
	}
	setChild("in_progress", 1)
	if _, err := st.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('supervise', $1, '{"op":"retire_task","role":"implementer","phase":"implementing","entry":1,"generation":1}', 0, now(), '')`, root); err != nil {
		t.Fatal(err)
	}
	recordOutboxWrites(t, st.Pool())
	writePrompt(t, cfg, token)
	hostWorkspace(t, cfg.StateDir, "acme/widgets", root)
	b := &built{}
	o := fakeRuntime(rt, b)
	o.workflowTokens = &workflowTokenRecorder{}
	ticks := make(chan time.Time, 1)
	o.controllerTicks = ticks
	startDaemon(t, cfg, o)

	readClaim := func() supervise.Claim {
		t.Helper()
		c, found, err := st.ReadClaim(ctx, token)
		if err != nil || !found {
			t.Fatalf("read %s: found=%t, err=%v", token, found, err)
		}
		return c
	}
	if c := readClaim(); c.State != supervise.StateWorking || c.Session != session || !reflect.DeepEqual(c.Locator, &loc) || c.Pending != nil {
		t.Fatalf("after boot: %s on %q, locator=%+v, delivery=%+v; want working on %s at %s with the stopped delivery gone",
			c.State, c.Session, c.Locator, c.Pending, session, loc.Incarnation)
	}
	bootScans := rt.CallsOf("ReconcileOrphans")
	if len(bootScans) == 0 || !slices.ContainsFunc(bootScans[0].Known, func(k runtime.Known) bool {
		return k.Claim == token && reflect.DeepEqual(k.Locator, &loc)
	}) {
		t.Fatalf("the boot's orphan scan does not keep the worker at %s: %+v", loc.Incarnation, bootScans)
	}
	wantProcessKept := func() {
		t.Helper()
		for _, call := range rt.Calls()[calls:] {
			switch {
			case (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token,
				call.Method == "Suspend" && call.Locator.Claim == token,
				call.Method == "Release" && call.Released.Claim == token:
				t.Fatalf("the upgrade or its return replaced the worker: %+v", call)
			}
		}
	}
	wantProcessKept()

	b.mu.Lock()
	address := b.address
	b.mu.Unlock()
	sh := dialShim(t, address, bootToken)
	sh.inTurn.Store(true)
	prompts := make(chan shimwire.Prompt, 8)
	sh.serve(func() {
		for {
			line, err := sh.lines.ReadBytes('\n')
			if err != nil {
				return
			}
			frame, err := shimwire.Decode(line)
			if err != nil {
				t.Error(err)
				return
			}
			switch f := frame.(type) {
			case shimwire.NegotiateProtocol:
				_ = sh.writer.WriteFrame(shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
			case shimwire.GetState:
				streaming := sh.inTurn.Load()
				data, _ := json.Marshal(shimwire.StateData{IsStreaming: &streaming})
				_ = sh.writer.WriteFrame(shimwire.Response{ID: f.ID, Command: shimwire.TypeGetState, Success: true, Data: data})
			case shimwire.AdoptWorkingCopy:
				_ = sh.writer.WriteFrame(shimwire.AdoptWorkingCopyResult{ID: f.ID, OK: true})
			case shimwire.Prompt:
				_ = sh.writer.WriteFrame(shimwire.Response{ID: f.ID, Command: shimwire.TypePrompt, Success: true})
				select {
				case prompts <- f:
				case <-sh.stopping:
					return
				}
			}
		}
	})
	sh.send(shimwire.AgentEnd{})
	testwait.Eventually(t, "the re-adopted worker to finish its old turn", func() bool {
		return readClaim().State == supervise.StateIdle
	})
	parent := recordOf(t, st.Pool(), record.NewStore(), root)
	if parent.Phase != phase.AwaitingChildren || parent.ChildrenWait == nil || len(prompts) != 0 {
		t.Fatalf("the old turn changed the saved wait or prompted the worker: parent=%+v, prompts=%d", parent, len(prompts))
	}
	setChild("done", 2)
	ticks <- time.Now()
	var prompt shimwire.Prompt
	testwait.Eventually(t, "the saved start to prompt the same connection", func() bool {
		select {
		case prompt = <-prompts:
			return true
		default:
			return false
		}
	})
	testwait.Eventually(t, "the saved start's acknowledgement to be recorded", func() bool {
		p := readClaim().Pending
		return p != nil && p.ID == prompt.DeliveryID && !p.DeliveredAt.IsZero()
	})
	var starts int
	var row int64
	if err := st.Pool().QueryRow(ctx, `select count(*), coalesce(min(id), 0) from outbox_written where issue = $1
		and kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = 'implementer'`, root).Scan(&starts, &row); err != nil {
		t.Fatal(err)
	}
	if starts != 1 || prompt.DeliveryID != fmt.Sprintf("%s%d", outboxDeliveryPrefix, row) || len(prompts) != 0 {
		t.Fatalf("after the child closed: starts=%d, prompt=%s, extra prompts=%d; want only start %d", starts, prompt.DeliveryID, len(prompts), row)
	}
	if c := readClaim(); c.Session != session || c.Generation != 1 || !reflect.DeepEqual(c.Locator, &loc) {
		t.Fatalf("the return did not keep the original worker in %s: %+v", session, c)
	}
	wantProcessKept()
}

func TestLegacyChildWaitDeathStartsNoWorkerUntilTheChildCloses(t *testing.T) {
	t.Parallel()
	const session = "ses-implementer-stopped"
	r := newLeftRig(t)
	r.implementingRecord()
	token := r.launch(leftRoot, leftRoot, claim.RoleImplementer)
	r.bringUp(token, session)
	r.runStarts(leftRoot, claim.RoleImplementer)
	delivered := r.machine(token).Claim().Pending
	if delivered == nil || delivered.Phase != phase.Implementing {
		t.Fatalf("the implementer holds %+v after its start ran, want its implementing task", delivered)
	}
	r.must(token, supervise.StreamTurnStart{Claim: token, DeliveryID: delivered.ID})
	if got := r.machine(token).Claim(); got.State != supervise.StateWorking || got.Pending == nil || got.Pending.ID != delivered.ID {
		t.Fatalf("the implementer is %s holding %+v, want it working on %s", got.State, got.Pending, delivered.ID)
	}

	putLegacyChildWait(t, r)

	calls, sent := len(r.rt.Calls()), len(r.conns[token].Prompts())
	machine := r.machine(token)
	gone := machine.Handle(r.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *machine.Claim().Locator, Kind: runtime.Gone, At: time.Now()}})
	machine.Wait()
	r.settle()
	got := r.machine(token).Claim()
	if launches := launchesSince(r.rt, token, calls); len(launches) != 0 || got.State != supervise.StateSuspended ||
		got.SuspendedBy != supervise.SuspendedByDaemon || got.Session != session {
		t.Fatalf("the earlier release's process of %s was reported gone while %s waits on its open child %s: the claim is %s (suspended by %q) on session %q after %d launches (report answered %v); want it suspended for the daemon on %s with no launch",
			token, leftRoot, leftChild, got.State, got.SuspendedBy, got.Session, len(launches), gone, session)
	}
	if gone != nil {
		t.Fatalf("the report of the dead process answered %v", gone)
	}
	if got.Pending != nil {
		t.Fatalf("the suspended worker still holds %s of %s, want the stopped phase's task gone with the suspension", got.Pending.ID, got.Pending.Phase)
	}

	legacyChildMirror(t, r, "done", 2)
	r.admitPass()
	if parent := r.issue(leftRoot); parent.ChildrenWait != nil {
		t.Fatalf("%s still waits %+v after its child closed", leftRoot, parent.ChildrenWait)
	}
	r.runStarts(leftRoot, claim.RoleImplementer)
	if launches := launchesSince(r.rt, token, calls); len(launches) != 1 {
		t.Fatalf("the return launched %s %d times, want once", token, len(launches))
	}
	r.bringUp(token, session)
	r.settle()
	prompts := r.conns[token].Prompts()[sent:]
	want := fmt.Sprintf("%s%d", outboxDeliveryPrefix, r.ran[leftRoot+"/"+string(claim.RoleImplementer)])
	if len(prompts) != 1 || prompts[0].DeliveryID != want {
		t.Fatalf("after the return %s was sent %+v, want the return's start %s once", token, prompts, want)
	}
}

func TestLegacyChildWaitDoesNotRefreshAWorkerWithNoTask(t *testing.T) {
	t.Parallel()
	const session = "ses-legacy-idle"
	r := newLeftRig(t)
	r.implementingRecord()
	token := r.launch(leftRoot, leftRoot, claim.RoleImplementer)
	r.bringUp(token, session)
	machine := r.machine(token)
	if c := machine.Claim(); c.Pending != nil || c.PluginContract == r.sup.deps.PluginContract {
		t.Fatalf("need a stale worker with no task, got pending=%+v plugin=%d", c.Pending, c.PluginContract)
	}
	putLegacyChildWait(t, r)

	calls := len(r.rt.Calls())
	r.must(token, supervise.StalePlugin{Claim: token, Trigger: "sweep"})
	if c := machine.Claim(); c.State != supervise.StateSuspended || c.SuspendedBy != supervise.SuspendedByDaemon ||
		c.Session != session || c.Pending != nil || c.Locator != nil || len(launchesSince(r.rt, token, calls)) != 0 {
		t.Fatalf("refresh left the waiting role %s by %q on session %q, with task %v and process %v; want daemon suspension with the session and no launch",
			c.State, c.SuspendedBy, c.Session, c.Pending, c.Locator)
	}
	if c, found, err := r.st.ReadClaim(r.ctx, token); err != nil || !found || c.State != supervise.StateSuspended ||
		c.SuspendedBy != supervise.SuspendedByDaemon || c.Session != session || c.Pending != nil {
		t.Fatalf("stored claim after refresh = %+v (found %t, error %v), want the suspended claim without a task", c, found, err)
	}
}

func TestAWorkerWhoseStepStillStandsRelaunchesAfterDeath(t *testing.T) {
	t.Parallel()
	const session = "ses-active-implementer"
	r := newLeftRig(t)
	r.implementingRecord()
	token := r.launch(leftRoot, leftRoot, claim.RoleImplementer)
	r.bringUp(token, session)
	r.runStarts(leftRoot, claim.RoleImplementer)
	machine := r.machine(token)
	task := machine.Claim().Pending
	if task == nil || task.Phase != phase.Implementing {
		t.Fatalf("implementer has %+v, want its implementing delivery", task)
	}
	r.must(token, supervise.StreamTurnStart{Claim: token, DeliveryID: task.ID})

	calls := len(r.rt.Calls())
	r.must(token, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *machine.Claim().Locator, Kind: runtime.Gone, At: time.Now()}})
	if launched := launchesSince(r.rt, token, calls); len(launched) != 1 || launched[0].Method != "Resume" ||
		launched[0].Spec.ResumeSessionFile != leftSessionFile(session) {
		t.Fatalf("the active implementer launched %+v, want one resume of %s", launched, session)
	}
	if got := machine.Claim().Pending; got == nil || got.ID != task.ID {
		t.Fatalf("the active implementer holds %+v, want its original delivery %s", got, task.ID)
	}
}

func putLegacyChildWait(t *testing.T, r *leftRig) {
	t.Helper()
	legacyChildMirror(t, r, "in_progress", 1)
	waited := time.Now().UTC().Add(-time.Minute)
	r.put(record.Issue{Key: leftRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: leftRoot, Title: "root", Phase: phase.AwaitingChildren, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true,
		LastDispatchSeq: 5, ChildrenWaitedAt: &waited, ChildrenWait: &record.ChildrenWait{Start: phase.Implementing, Task: leftTask,
			Reason: "The implementing start waits for an open child.", Since: waited, Children: []string{leftChild}}})
}

func legacyChildMirror(t *testing.T, r *leftRig, status string, seq int64) {
	t.Helper()
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: leftChild, Project: "LEGION", Seq: seq,
			Status: record.Carry(status), Parent: record.Carry(leftRoot)})
	}); err != nil {
		t.Fatalf("write Dispatch's %s of %s at %d: %v", status, leftChild, seq, err)
	}
}
