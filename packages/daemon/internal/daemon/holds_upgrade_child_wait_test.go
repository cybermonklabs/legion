package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planmodel "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestUpgradeRetiresTheStoppedTaskWithoutStoppingItsWorker(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	// The current record writer needs start_fresh to seed the earlier release's rows, so the store
	// holds it before the upgrade runs the migrations from the child stop on.
	lacks := slices.DeleteFunc(migrationsFrom(t, "no_mid_phase_child_stop.up.sql"), func(name string) bool {
		return strings.HasSuffix(name, "_start_fresh.up.sql")
	})
	st, dsn := storeBefore(t, lacks...)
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

// An earlier release held a task for its children at its retro or its merge after a run of that
// place from an earlier visit had ended (a move back out of merging, then the last step passing
// again), with a retro-held-entered mark or none: releases before that mark held parents with none.
// A task held so has no run of the visit the hold stands for, since the hold took the place of that
// start, and a retro done in this visit moved the task past its retro, so the ended run is an
// earlier visit's. The migration releases the task as any hold of a place that no run of its visit
// entered: the place's start waits for its agent (agent_wait_effect, the open start obligation
// <issue>/<task>/<place>/<role>/agent-wait and its three points) from the hold's time, its work
// point due at once, and no wait on the children is written, so the issue stands at the place's
// phase. After the boot, with the points due by then delivered, the place starts once.
//
//   - retro_after_an_ended_retro_run: the retro's earlier run ended and its implementer's phases row
//     completed.
//   - merge_after_an_ended_merge_run: the merge's earlier run ended on an open pull request.
//   - marked_retro_after_an_ended_retro_run: the retro case with the hold's mark, newer than the
//     run. The mark changes nothing.
//
// Before, the migration wrote the issue's wait on its children in place of the start (owner the
// task, the start of retro or merging, no child, task or reason named), and the issue stood at
// awaiting_children.
func TestAChildrenHoldAfterAnEndedRunStartsItsPlaceThroughTheMigration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		kind   string
		marked bool
	}{
		{name: "retro_after_an_ended_retro_run", kind: record.PlaceRetro},
		{name: "merge_after_an_ended_merge_run", kind: record.PlaceMerge},
		{name: "marked_retro_after_an_ended_retro_run", kind: record.PlaceRetro, marked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			childrenHoldAfterEndedRun(t, tc.kind, tc.marked)
		})
	}
}

// childrenHoldAfterEndedRun seeds an issue of one task at kind, its retro or its merge, whose run
// there started and ended, held for its children with the issue's copy held from that place's
// phase, and the hold's mark where marked says so. It migrates and reads the task, its wait for its
// agent, the issue's copy and the obligations, then boots, delivers each point due by then, and
// reads the starts queued.
func childrenHoldAfterEndedRun(t *testing.T, kind string, marked bool) {
	t.Helper()
	const key, task = "LEGION-417", "default"
	const generation = 1
	ctx := t.Context()
	st := openHeldUpgradePredecessor(t)
	pool, records := st.Pool(), record.NewStore()
	at, role, work := phase.Retro, claim.RoleImplementer, "Write the retro."
	if kind == record.PlaceMerge {
		at, role, work = phase.Merging, claim.RoleMerger, "Merge the change."
	}
	token := mustClaimToken(t, key, role)
	version := record.PlanVersion{Issue: key, Generation: generation, Version: 1, Source: record.PlanSourceOwner,
		ArtifactID: "one-task-plan", GivenBy: mustClaimToken(t, key, claim.RoleArchitect), GivenAt: time.Now().UTC()}
	tasks := []record.PlanTask{{Issue: key, Generation: generation, Task: task, PlanVersion: 1, BlockText: "Make the change.",
		State: record.TaskRunning, Place: record.TaskPlace{Kind: kind}}}
	steps := []record.PlanStep{
		{Issue: key, Generation: generation, Task: task, Position: 1, Role: "implementer", Type: "implementation"},
		{Issue: key, Generation: generation, Task: task, Position: 2, Role: "tester", Type: "testing"},
	}
	status := workflow.PhaseStatus(at)
	var markAt, holdAt time.Time
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: key, Project: "LEGION", Tree: key, Title: "a held terminal place",
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Generation: generation,
			Status: status, DispatchStatus: status, HandedOver: true}, phase.Admitted); err != nil {
			return err
		}
		if err := seedRunningPlan(ctx, tx, records, version, tasks, steps,
			map[string]record.RunEntry{task: {Entry: 2, Task: work, Given: work, From: phase.Testing}},
			map[string]claim.Token{task: token}); err != nil {
			return err
		}
		runs, err := records.OpenRuns(ctx, tx, []string{key})
		if err != nil {
			return err
		}
		open := slices.IndexFunc(runs, func(run record.Run) bool { return run.Ref.Kind() == kind })
		if open < 0 {
			return fmt.Errorf("the seed has no open %s run", kind)
		}
		run := runs[open]
		if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
			return err
		}
		markAt, holdAt = run.StartedAt.Add(time.Second), run.StartedAt.Add(2*time.Second)
		if kind == record.PlaceMerge {
			if err := records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "acme/widgets",
				Number: 44, Branch: claim.IssueBranch(key), Base: "main", HeadSHA: "head-44", Failing: []string{}}); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `update step_starts set pr_repo='acme/widgets', pr_number=44
				where issue=$1 and generation=$2 and task=$3 and kind='merge'`, key, generation, task); err != nil {
				return err
			}
		} else {
			if _, err := tx.Exec(ctx, `insert into phases (issue, role, claim, handoff_commit, verdict, step_task, step_place)
				values ($1, $2, $3, '', '', $4, 0)`, key, string(role), string(token), task); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `update phases set completed_at=$4 where (issue, role, step_task, step_place)=($1, $2, $3, 0)`,
				key, string(role), task, markAt); err != nil {
				return err
			}
		}
		if marked {
			if _, err := tx.Exec(ctx, `insert into processed_events (source, event_id, processed_at) values ('retro-held-entered', $1, $2)`,
				fmt.Sprintf("%s:%d:%s:%d", key, generation, task, run.Ref.Starts()), markAt); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `update plan_tasks set state='held', hold_reason='children'
			where issue=$1 and generation=$2 and task=$3`, key, generation, task); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update issues set phase='held', held_from=$3, hold_reason='children'
			where key=$1 and generation=$2`, key, generation, string(at)); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `insert into issue_holds(issue,held_at) values ($1,$2)`, key, holdAt)
		return err
	}); err != nil {
		t.Fatalf("load the predecessor's %s held for its children after an ended run: %v", kind, err)
	}
	read := func() (state, hold, place, wait, issuePhase, waitStart string, since time.Time, effect int64, runs int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `select t.state, t.hold_reason, t.running_kind, t.step_wait, i.phase,
			coalesce(i.children_wait_start, ''), coalesce(t.step_wait_since, 'epoch'::timestamptz), t.agent_wait_effect,
			(select count(*) from step_starts s where s.issue=i.key and s.run='ended' and s.kind=t.running_kind)
			from issues i join plan_tasks t on (t.issue, t.generation) = (i.key, i.generation)
			where i.key=$1 and t.task=$2`, key, task).
			Scan(&state, &hold, &place, &wait, &issuePhase, &waitStart, &since, &effect, &runs); err != nil {
			t.Fatalf("read %s, task %s, its wait and the issue's wait on its children: %v", key, task, err)
		}
		return
	}
	state, hold, place, wait, issuePhase, waitStart, _, effect, runs := read()
	if state != "held" || hold != "children" || place != kind || wait != "" || effect != 0 || issuePhase != "held" || waitStart != "" || runs != 1 {
		t.Fatalf("predecessor task %s for %q at %s waiting for %q (mark %d), issue %s, wait on the children %q, %d ended runs there; want held for its children at %s with no wait, its one ended run and the issue held",
			state, hold, place, wait, effect, issuePhase, waitStart, runs, kind)
	}
	if starts := entryStartRows(t, pool, key); len(starts) != 0 {
		t.Fatalf("the predecessor queued %d starts for %s; want none", len(starts), key)
	}

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	state, hold, place, wait, issuePhase, waitStart, since, effect, _ := read()
	if state != "running" || hold != "" || place != kind {
		t.Fatalf("after the migration, task %s is %s for %q at %s; want it released to running at %s", task, state, hold, place, kind)
	}
	if waitStart != "" || issuePhase != string(at) {
		t.Fatalf("after the migration, %s stands %s with a wait on its children holding the start of %q; want %s and no wait on the children",
			key, issuePhase, waitStart, at)
	}
	var obligations, points int
	var subject string
	var episode int64
	if err := pool.QueryRow(ctx, `select count(*), coalesce(min(l.subject) filter (where l.kind='start'), ''),
		coalesce(min(l.episode) filter (where l.kind='start'), 0)
		from core_live_obligations l where l.core='workflow' and l.issue=$1`, key).Scan(&obligations, &subject, &episode); err != nil {
		t.Fatalf("read the obligations of %s: %v", key, err)
	}
	if err := pool.QueryRow(ctx, `select count(*) from outbox where kind='core_point' and issue=$1
		and payload->'obligation' @> jsonb_build_object('kind','start','subject',$2::text,'episode',$3::bigint)`,
		key, subject, episode).Scan(&points); err != nil {
		t.Fatalf("read the points of %s: %v", subject, err)
	}
	if wait != "agent" || !since.Equal(holdAt) || effect <= 0 || effect != episode || obligations != 1 || points != 3 ||
		!strings.HasPrefix(subject, key+"/"+task+"/") || !strings.HasSuffix(subject, "/"+string(role)+"/agent-wait") {
		t.Fatalf("after the migration, task %s waits for %q since %v with mark %d; %s has %d obligations, the start %q at episode %d with %d points; want the %s's start of its %s waiting for its agent since %v on that one start obligation, with its three points",
			task, wait, since, effect, key, obligations, subject, episode, points, role, kind, holdAt)
	}
	if starts := entryStartRows(t, pool, key); len(starts) != 0 {
		t.Fatalf("after the migration, %s has %d ordinary queued starts, the first %+v; want none before the start's work point", key, len(starts), starts[0].request)
	}
	later := time.Now().Add(20 * time.Minute).UTC()
	due := bootAndDeliverPointsDueBy(t, pool, key, later)
	starts := entryStartRows(t, pool, key)
	if len(starts) != 1 {
		t.Fatalf("after the boot and the %d points due by %v, %s has %d ordinary queued starts; want one start of its %s", due, later, key, len(starts), kind)
	}
	if start := starts[0].request; start.Role != role || start.PlanTask != task || start.Phase != at {
		t.Fatalf("the queued start is %+v; want the %s's start of task %s's %s", start, role, task, kind)
	}
}

// An earlier release left an issue at awaiting_children: task a's start at its implementer's step
// held by the issue's wait on its open children (the wait's owner) and, beside it, task b held for
// its tester's failed claim at step 2 on its open run at entry 3; task z, needing both, waits. The
// migration releases b and resends its entry, so b runs at testing, and the issue's copy stands
// where b runs, as record.TaskStanding computes it with the wait's owner set aside: at testing,
// where admission gives b's start the slot it waits for. The wait on the children stands, a's.
// The control, the_held_owner_alone, is an issue whose one task is the wait's owner, held beside its
// own wait: released, it runs nowhere else, so the copy stays at awaiting_children.
//
// Before, the migration recomputed the copy only of an issue held or at a working phase, so the
// issue stayed at awaiting_children with b's start queued, and admission, which gives an issue
// there no slot, never started b.
func TestAnIssueAtAwaitingChildrenStandsWhereItsReleasedTaskRunsAfterTheMigration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		beside bool
	}{
		{name: "held_task_beside_the_wait", beside: true},
		{name: "the_held_owner_alone"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			awaitingChildrenBesideHeldTask(t, tc.beside)
		})
	}
}

// awaitingChildrenBesideHeldTask seeds the issue at awaiting_children on a's wait, with b held beside
// it where beside says so and a itself held where it does not, migrates once, and reads the copy,
// the held task, the wait and the starts queued.
func awaitingChildrenBesideHeldTask(t *testing.T, beside bool) {
	t.Helper()
	const key = "LEGION-421"
	const generation, entry = 1, 3
	const work = "Test task b."
	ctx := t.Context()
	st := openHeldUpgradePredecessor(t)
	pool, records := st.Pool(), record.NewStore()
	token := mustClaimToken(t, key, claim.RoleTester)
	now := time.Now().UTC().Truncate(time.Microsecond)
	version := record.PlanVersion{Issue: key, Generation: generation, Version: 1, Source: record.PlanSourceOwner,
		ArtifactID: "awaiting-plan", GivenBy: mustClaimToken(t, key, claim.RoleArchitect), GivenAt: now}
	step := func(task string, position int, role string, typ planmodel.Type) record.PlanStep {
		return record.PlanStep{Issue: key, Generation: generation, Task: task, Position: position, Role: role, Type: typ}
	}
	at := func(position int) record.TaskPlace {
		return record.TaskPlace{Kind: record.PlaceStep, Position: position}
	}
	tasks := []record.PlanTask{{Issue: key, Generation: generation, Task: "a", PlanVersion: 1, BlockText: "Implement task a.",
		State: record.TaskRunning, Place: at(1)}}
	steps := []record.PlanStep{step("a", 1, "implementer", "implementation"), step("a", 2, "tester", "testing")}
	held := "a"
	if beside {
		tasks = append(tasks,
			record.PlanTask{Issue: key, Generation: generation, Task: "b", PlanVersion: 1, BlockText: "Implement task b.",
				State: record.TaskRunning, Place: at(2)},
			record.PlanTask{Issue: key, Generation: generation, Task: "z", PlanVersion: 1, BlockText: "Review a and b.",
				Needs: []string{"a", "b"}, State: record.TaskWaiting})
		steps = append(steps, step("b", 1, "implementer", "implementation"), step("b", 2, "tester", "testing"),
			step("z", 1, "reviewer", "review"))
		held = "b"
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: key, Project: "LEGION", Tree: key, Title: "a wait beside a hold",
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Generation: generation,
			Status: "in_progress", HandedOver: true}, phase.Admitted); err != nil {
			return err
		}
		if err := seedRunningPlan(ctx, tx, records, version, tasks, steps,
			map[string]record.RunEntry{"b": {Entry: entry, Task: work, Given: work, From: phase.Implementing}},
			map[string]claim.Token{"b": token}); err != nil {
			return err
		}
		// The wait on the children holds a's start, so a's place has no open run.
		runs, err := records.OpenRuns(ctx, tx, []string{key})
		if err != nil {
			return err
		}
		for _, run := range runs {
			if run.Ref.Task().String() != "a" {
				continue
			}
			if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `update plan_tasks set state='held', hold_reason=''
			where issue=$1 and generation=$2 and task=$3`, key, generation, held); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `update issues set phase='awaiting_children', held_from=null, hold_reason=null,
			children_wait_start='implementing', children_wait_owner='a', children_wait_task='Continue task a.',
			children_wait_reason='these Dispatch children of LEGION-421 were open: LEGION-422 (todo)',
			children_wait_since=$3, children_wait_children=array['LEGION-422']
			where key=$1 and generation=$2`, key, generation, now)
		return err
	}); err != nil {
		t.Fatalf("load the predecessor's wait on the children beside a held task: %v", err)
	}
	if beside {
		failed := supervise.Claim{Token: token, Project: "legion", Issue: key, Tree: key, TreeEpoch: 1,
			Role: claim.RoleTester, Generation: 1, ServingGeneration: generation, GivenEntry: entry, ServedEntry: entry,
			State: supervise.StateFailed, Failure: "the launch budget ran out", FailureCause: supervise.CauseLaunchRefused,
			FailedAt: now, Budgets: supervise.Budgets{LaunchFailures: 3}}
		if err := st.PutClaim(ctx, failed); err != nil {
			t.Fatalf("record the failed testing claim: %v", err)
		}
	}
	read := func() (issuePhase, state, waitStart, waitOwner string) {
		t.Helper()
		if err := pool.QueryRow(ctx, `select i.phase,
			(select state from plan_tasks where issue=i.key and generation=i.generation and task=$2),
			coalesce(i.children_wait_start, ''), coalesce(i.children_wait_owner, '')
			from issues i where i.key=$1`, key, held).Scan(&issuePhase, &state, &waitStart, &waitOwner); err != nil {
			t.Fatalf("read %s, task %s and its wait on the children: %v", key, held, err)
		}
		return
	}
	issuePhase, state, waitStart, waitOwner := read()
	if issuePhase != string(phase.AwaitingChildren) || state != "held" || waitStart != string(phase.Implementing) || waitOwner != "a" {
		t.Fatalf("predecessor %s stands %s, task %s %s, wait on the children holding %q for %q; want awaiting_children on a's start of implementing, task %s held",
			key, issuePhase, held, state, waitStart, waitOwner, held)
	}
	if starts := entryStartRows(t, pool, key); len(starts) != 0 {
		t.Fatalf("the predecessor queued %d starts for %s; want none", len(starts), key)
	}

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	issuePhase, state, waitStart, waitOwner = read()
	starts := entryStartRows(t, pool, key)
	if state != "running" || waitStart != string(phase.Implementing) || waitOwner != "a" {
		t.Fatalf("after the migration, task %s is %s and the wait on the children holds %q for %q; want the task running and a's wait kept",
			held, state, waitStart, waitOwner)
	}
	if !beside {
		if issuePhase != string(phase.AwaitingChildren) || len(starts) != 0 {
			t.Fatalf("after the migration, %s stands %s with %d queued starts; want awaiting_children and none: its one task is the wait's owner",
				key, issuePhase, len(starts))
		}
		return
	}
	if issuePhase != string(phase.Testing) {
		t.Fatalf("after the migration, %s stands %s; want testing, where task b runs beside a's wait, so admission gives b's start its slot", key, issuePhase)
	}
	if len(starts) != 1 {
		t.Fatalf("after the migration, %s has %d ordinary queued starts; want one resend of task b's entry %d", key, len(starts), entry)
	}
	start := starts[0].request
	got, err := start.ClaimOf("legion", key)
	if err != nil || got != token || start.PlanTask != "b" || start.Role != claim.RoleTester || start.Entry != entry ||
		start.Phase != phase.Testing || start.Task != work || !start.ResendEntry {
		t.Fatalf("after the migration, queued start = %+v for %s (%v); want the tester's resend of task b's entry %d under %s",
			start, got, err, entry, token)
	}
}
