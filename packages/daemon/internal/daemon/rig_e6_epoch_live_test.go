//go:build e2e

package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/enginefault"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	legionplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func init() {
	registerEngineContractCase("v-engine-run-epoch", e6DaemonRunEpoch)
	registerEngineContractCase("backlog-return", e6DaemonBacklogReturn)
}

func moveE6Issue(t *testing.T, base, key, status string) {
	t.Helper()
	code, body := dispatchAnswerAs(t, base, http.MethodPatch, "/api/v1/issues/"+key, map[string]string{"status": status}, asPerson)
	if code != http.StatusOK {
		t.Fatalf("set %s to %s: HTTP %d: %s", key, status, code, body)
	}
}

func e6ProcessRuntime(t *testing.T, f *e6DaemonFeed) *localRuntime {
	t.Helper()
	state := t.TempDir()
	local := newLocalRuntime(t, state, "", "", t.TempDir(), "")
	local.standsIn = func(claim.Token) bool { return true }
	sup, _ := newOutboxSupervisor(t, "legion", state)
	sup.deps.Runtime = local
	f.w.outbox.supervisor = sup
	return local
}

func launchE6Process(t *testing.T, f *e6DaemonFeed, rt *localRuntime, issue string, role claim.Role, agent claim.Agent, mode string, epoch int64, generation uint64, step string) (supervise.Claim, *localPane) {
	t.Helper()
	token, err := claim.AgentToken("legion", issue, agent)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "prompt.md")
	writeProofFile(t, path, step+"\n")
	spec := runtime.SpawnSpec{Claim: token, Project: "legion", Tree: issue, Issue: issue, Role: role,
		Generation: generation, BootToken: uuid.NewString(), Repository: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main",
		Prompt:  runtime.PromptParts{RolePromptPaths: []string{path}},
		Session: runtime.SessionStart{RunEpoch: epoch, ModeEpoch: 1, Mode: mode}}
	loc, err := rt.Spawn(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}
	c := supervise.Claim{Token: token, Project: "legion", Tree: issue, Issue: issue, Role: role,
		Generation: generation, Session: uuid.NewString(), Locator: &loc, State: supervise.StateReady}
	if _, created, err := createPinnedForTest(t, f.w.outbox.supervisor, t.Context(), c, ""); err != nil || !created {
		t.Fatalf("attach process %s: created %t, error %v", token, created, err)
	}
	pane := rt.current(token)
	if pane == nil || !pane.running() || !alive(pane.pid) {
		t.Fatalf("UNKNOWN: runtime did not start the process of %s", token)
	}
	return c, pane
}

func e6DaemonRunEpoch(t *testing.T) {
	r := startEngineContract(t)
	d := r.startDispatch()
	key := createScratchDispatchIssue(t, d.base)
	db, err := pgx.Connect(t.Context(), d.database)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(t.Context(), `update issues set mode='a2' where key=$1`, key)
	db.Close(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	moveE6Issue(t, d.base, key, "todo")
	f := newE6DaemonFeed(t, r)
	stop := f.start()
	first := f.view(key)
	rt := e6ProcessRuntime(t, f)
	old, pane := launchE6Process(t, f, rt, key, claim.RoleImplementer, "implementer", first.Mode, first.RunEpoch, 7, "old epoch")
	id := uuid.NewString()
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	at := time.Now().UTC()
	if err := store.Transact(ctx, f.w.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, _, err := record.WantSessionAttempt(ctx, tx, record.SessionAttempt{ID: id, Issue: key, Claim: string(old.Token),
			Role: string(old.Role), RunEpoch: first.RunEpoch, ModeEpoch: first.ModeEpoch, Revision: first.Revision, IntentAt: at}); err != nil {
			return err
		}
		_, _, err := record.StartSessionAttempt(ctx, tx, id, old.Generation, old.Session)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	stop()
	moveE6Issue(t, d.base, key, "backlog")
	moveE6Issue(t, d.base, key, "todo")
	// Control for an instrument that could report a process dead without seeing the old launch.
	if !pane.running() || !alive(pane.pid) {
		t.Fatalf("UNKNOWN: the old launch %d did not survive the disconnected interval", pane.pid)
	}
	f.start()
	after := f.view(key)
	if after.Status != "todo" || after.RunEpoch != first.RunEpoch+1 {
		t.Fatalf("restart did not read the resumed issue: %+v; old epoch %d", after, first.RunEpoch)
	}
	if os.Getenv(rigLeaveOutEnv) == "skip-receipt-epoch" {
		t.Setenv("LEGION_ENGINEFAULT_POINT", "skip-receipt-epoch")
		if !enginefault.SkipReceiptEpoch() {
			t.Fatal("UNKNOWN: the late-receipt control requires a driver built with enginefault")
		}
	}
	// Delay draining the stop long enough for the old live process to try its receipt.
	if err := f.w.recordEngineReceipt(ctx, old); !errors.Is(err, claim.SameAgentRefusal) {
		t.Fatalf("FAIL: the late receipt of %s at epoch %d was not refused: %v", old.Token, first.RunEpoch, err)
	}
	if err := f.w.outbox.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if !waitGone(pane, 3*time.Second) || alive(pane.pid) {
		t.Fatalf("FAIL: old process %d remains live after epoch %d retired", pane.pid, first.RunEpoch)
	}
	if err := store.Transact(ctx, f.w.pool, func(ctx context.Context, tx pgx.Tx) error {
		attempt, found, err := record.ReadSessionAttempt(ctx, tx, id)
		if err != nil || !found || attempt.State != record.SessionEnded || attempt.ReceiptAt != nil {
			t.Fatalf("old attempt = %+v, found %t, error %v; want ended without a receipt", attempt, found, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	t.Logf("old process %d ended; late receipt refused; %s advanced from epoch %d to %d", pane.pid, key, first.RunEpoch, after.RunEpoch)
}

func e6DaemonBacklogReturn(t *testing.T) {
	r := startEngineContract(t)
	d := r.startDispatch()
	key := createScratchDispatchIssue(t, d.base)
	moveE6Issue(t, d.base, key, "todo")
	moveE6Issue(t, d.base, key, "in_progress")
	f := newE6DaemonFeed(t, r)
	f.start()
	first := f.view(key)
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	const repository = "acme/widgets"
	arch, err := claim.NewToken("legion", key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	type cursor struct {
		task string
		step int
		role claim.Role
	}
	open := []cursor{{"a", 2, claim.RoleImplementer}, {"b", 3, claim.RoleReviewer}}
	positions := make(map[string]int, len(open))
	records := f.w.records
	if err := store.Transact(ctx, f.w.pool, func(ctx context.Context, tx pgx.Tx) error {
		var tasks []record.PlanTask
		var steps []record.PlanStep
		for _, c := range open {
			positions[c.task] = c.step
			tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, PlanVersion: 1, Task: c.task,
				State: record.TaskRunning, BlockText: "Work on " + c.task + ".",
				Place: record.TaskPlace{Kind: record.PlaceStep, Position: c.step}})
			for pos := 1; pos <= c.step; pos++ {
				role := c.role
				if pos < c.step {
					role = claim.RolePlanner
				}
				steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: c.task, Position: pos, Role: string(role),
					Type: legionplan.BuiltinRoles()[string(role)].Type, Agent: claim.Agent(fmt.Sprintf("%s-%s-%d", role, c.task, pos))})
			}
		}
		tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, PlanVersion: 1, Task: "join",
			Needs: []string{"a", "b"}, State: record.TaskWaiting, BlockText: "Join both tasks."})
		steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: "join", Position: 1, Role: string(claim.RoleTester),
			Type: legionplan.BuiltinRoles()[string(claim.RoleTester)].Type, Agent: "join-tester"})
		return records.PutPlan(ctx, tx, record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "a1-plan",
			Source: record.PlanSourceOwner, GivenBy: arch, GivenAt: time.Now()}, tasks, steps)
	}); err != nil {
		t.Fatal(err)
	}
	putOutboxIssue(t, f.w.pool, records, record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key,
		Repo: repository, GitHubRepo: repository, DefaultBranch: "main", Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "A", Generation: 1, LastDispatchSeq: first.Revision, HandedOver: true, Phase: phase.Implementing})
	if err := store.Transact(ctx, f.w.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: key, Index: 0, AdmittedAt: time.Now()}); err != nil {
			return err
		}
		return openTreeTx(ctx, tx, "LEGION", key)
	}); err != nil {
		t.Fatal(err)
	}
	rt := e6ProcessRuntime(t, f)
	old := make(map[string]*localPane, len(open))
	for _, c := range open {
		agent := claim.Agent(fmt.Sprintf("%s-%s-%d", c.role, c.task, c.step))
		held, pane := launchE6Process(t, f, rt, key, c.role, agent, first.Mode, first.RunEpoch, 1, fmt.Sprintf("task %s step %d", c.task, c.step))
		old[c.task] = pane
		id := uuid.NewString()
		if err := store.Transact(ctx, f.w.pool, func(ctx context.Context, tx pgx.Tx) error {
			if _, _, err := record.WantSessionAttempt(ctx, tx, record.SessionAttempt{ID: id, Issue: key, Claim: string(held.Token),
				Role: string(held.Role), RunEpoch: first.RunEpoch, ModeEpoch: first.ModeEpoch, Revision: first.Revision, IntentAt: time.Now()}); err != nil {
				return err
			}
			_, _, err := record.StartSessionAttempt(ctx, tx, id, held.Generation, held.Session)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, f.w.log, workflowtest.Core)
	admission := admit.New(records, engine, 2, "LEGION", f.w.log)
	move := func(status string) record.EngineIssue {
		t.Helper()
		moveE6Issue(t, d.base, key, status)
		f.await(key, status, first.AppliedEventSeq+1)
		row := f.view(key)
		update := intake.DispatchIssue{Key: key, Seq: row.Revision, Type: "issue.updated", Status: row.Status,
			Title: key, ResolvedRepo: repository, Rank: "A", HandedOver: true}
		if _, err := intake.ApplyFact(ctx, f.w.pool, "dispatch", fmt.Sprintf("e6-backlog-%d", row.Revision), update, engine, admission); err != nil {
			t.Fatal(err)
		}
		return row
	}
	parked := move("backlog")
	if parked.RunEpoch != first.RunEpoch+1 {
		t.Fatalf("backlog epoch %d, want %d", parked.RunEpoch, first.RunEpoch+1)
	}
	stops, err := f.w.pool.Query(ctx, `select id from outbox where issue=$1 and kind='engine_run_stop' order by id`, key)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(stops, pgx.RowTo[int64])
	if err != nil || len(ids) != len(open) {
		t.Fatalf("stop rows = %v, error %v; want %d", ids, err, len(open))
	}
	for _, id := range ids {
		if err := f.w.outbox.runRow(ctx, record.OutboxRow{ID: id, Issue: key, Kind: record.OutboxKindEngineRunStop}); err != nil {
			t.Fatal(err)
		}
	}
	for task, pane := range old {
		if !waitGone(pane, 3*time.Second) || alive(pane.pid) {
			t.Fatalf("FAIL: backlog left the old %s process %d live", task, pane.pid)
		}
	}
	if os.Getenv(rigLeaveOutEnv) == "park-old-cursor" {
		t.Setenv("LEGION_ENGINEFAULT_POINT", "park-old-cursor")
		if !enginefault.ParkOldCursor() {
			t.Fatal("UNKNOWN: the cursor control requires a driver built with enginefault")
		}
	}
	returned := move("todo")
	if returned.RunEpoch != parked.RunEpoch {
		t.Fatalf("the todo return opened another epoch: %d, want %d", returned.RunEpoch, parked.RunEpoch)
	}
	drainFixtureRank(t, f.w.pool, admission, f.client, engine, admission)
	for _, c := range open {
		var pos, epoch int64
		err := f.w.pool.QueryRow(ctx, `select p.position, p.run_epoch from plan_tasks p join issues i on i.key=p.issue
			where p.issue=$1 and p.generation=i.generation and p.task=$2 and p.state='running'`, key, c.task).Scan(&pos, &epoch)
		if err != nil || pos != int64(positions[c.task]) || epoch != returned.RunEpoch {
			t.Fatalf("FAIL: returned task %s at step %d epoch %d: %v; want step %d epoch %d", c.task, pos, epoch, err, c.step, returned.RunEpoch)
		}
	}
	starts, err := f.w.pool.Query(ctx, `select payload->>'planTask', payload->>'role', payload->>'task', run_epoch
		from outbox where issue=$1 and kind='supervise' and payload->>'op'='start' and payload ? 'planTask'
		and coalesce(payload->>'task','') <> '' order by id`, key)
	if err != nil {
		t.Fatal(err)
	}
	type queued struct {
		task  string
		role  claim.Role
		text  string
		epoch int64
	}
	queuedStarts, err := pgx.CollectRows(starts, func(row pgx.CollectableRow) (queued, error) {
		var v queued
		err := row.Scan(&v.task, &v.role, &v.text, &v.epoch)
		return v, err
	})
	if err != nil || len(queuedStarts) != len(open) {
		t.Fatalf("FAIL: return offered %d work starts, error %v; want %d", len(queuedStarts), err, len(open))
	}
	rt = e6ProcessRuntime(t, f)
	seen := map[string]bool{}
	for _, s := range queuedStarts {
		step, ok := taskStepOf(shimwire.Prompt{Message: s.text})
		if !ok || seen[s.task] || step.task != s.task || step.place != positions[s.task] || s.epoch != returned.RunEpoch {
			t.Fatalf("FAIL: task %s offered %+v, prompt %q; want only one start at step %d in epoch %d", s.task, s, s.text, positions[s.task], returned.RunEpoch)
		}
		seen[s.task] = true
		_, pane := launchE6Process(t, f, rt, key, s.role, claim.Agent(fmt.Sprintf("%s-%s-%d", s.role, s.task, step.place)),
			returned.Mode, s.epoch, 2, s.text)
		if pane.pid == old[s.task].pid || old[s.task].running() {
			t.Fatalf("FAIL: task %s did not get a new process after backlog", s.task)
		}
		t.Logf("task %s returned at step %d under epoch %d in process %d (was %d)", s.task, step.place, s.epoch, pane.pid, old[s.task].pid)
	}
}
