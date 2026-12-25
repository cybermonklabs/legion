package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/sqlcheck"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

type ownedWaitStore struct {
	*outboxClaimStore
	admitUnanswered atomic.Bool
}

func (s *ownedWaitStore) AdmitClaim(ctx context.Context, c supervise.Claim) (supervise.Claim, error) {
	if s.admitUnanswered.Load() {
		return supervise.Claim{}, fmt.Errorf("admit claim %s: %w", c.Token, context.DeadlineExceeded)
	}
	return s.outboxClaimStore.AdmitClaim(ctx, c)
}

type ownedWaitRig struct {
	t          *testing.T
	ctx        context.Context
	pool       *store.Pool
	records    record.Store
	issue      record.Issue
	store      *ownedWaitStore
	clock      *heldClock
	sup        *supervisor
	rt         *fake.Runtime
	runner     *outbox
	token      claim.Token
	machine    *supervise.Machine
	stepUnread atomic.Bool
}

func newOwnedWaitRigOn(t *testing.T, task string, wrap func(*fake.Runtime) runtime.Runtime) *ownedWaitRig {
	t.Helper()
	r := &ownedWaitRig{t: t, ctx: context.Background(), pool: isolatedOutboxPool(t), records: record.NewStore(),
		store: &ownedWaitStore{outboxClaimStore: &outboxClaimStore{}}, clock: &heldClock{at: time.Now().UTC().Truncate(time.Microsecond)}}
	r.issue = record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, r.pool, r.records, r.issue)
	openTree(t, r.pool, "LEGION", r.issue.Tree)
	holdSlot(t, r.pool, r.issue.Key)
	r.token = mustClaimToken(t, r.issue.Key, claim.RoleImplementer)
	r.sup, r.rt = r.boot()
	if wrap != nil {
		r.sup.deps.Runtime = wrap(r.rt)
	}
	m, _, err := createPinnedForTest(t, r.sup, r.ctx, supervise.Claim{Token: r.token, Project: "legion", Tree: r.issue.Tree, Issue: r.issue.Key,
		Role: claim.RoleImplementer, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatalf("create the implementer claim: %v", err)
	}
	r.machine = m
	enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, r.issue.Key, record.SuperviseRequest{Op: "start", Tree: r.issue.Tree,
		Role: claim.RoleImplementer, Generation: r.issue.Generation, Phase: r.issue.Phase, Task: task}, r.clock.Now()))
	return r
}

func (r *ownedWaitRig) boot() (*supervisor, *fake.Runtime) {
	sup, rt := newOutboxSupervisor(r.t, "legion", r.t.TempDir())
	sup.deps.Store, sup.deps.Clock = r.store, r.clock
	stands := (&workflowRuntime{pool: r.pool, records: r.records}).stepStands
	sup.deps.StepStands = func(ctx context.Context, c supervise.Claim, d supervise.Delivery) (bool, error) {
		if r.stepUnread.Load() {
			return false, errors.New("read the step of LEGION-208: connection refused")
		}
		return stands(ctx, c, d)
	}
	r.runner = &outbox{log: quietLogger(), pool: r.pool, dispatchProject: "LEGION", records: r.records, supervisor: sup,
		tokens: outboxTokens{}, project: "legion", stateDir: r.t.TempDir(), now: r.clock.Now,
		acts: outboxActs{
			provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
				return workspace.Workspace{Dir: r.t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
			},
		},
	}
	return sup, rt
}

func (r *ownedWaitRig) runOutbox() {
	r.t.Helper()
	if err := r.runner.RunOnce(r.ctx); err != nil {
		r.t.Fatalf("run the outbox: %v", err)
	}
	r.machine.Wait()
}

func (r *ownedWaitRig) launches(rt *fake.Runtime) (int, []string) {
	calls := launchesOf(rt, r.token)
	methods := make([]string, 0, len(calls))
	for _, call := range calls {
		methods = append(methods, call.Method)
	}
	return len(calls), methods
}

const implementTask = "Implement LEGION-208."

type spawnHeldRuntime struct {
	*fake.Runtime
	entered, release chan struct{}
	once             sync.Once
}

func (r *spawnHeldRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	first := false
	r.once.Do(func() { first = true; close(r.entered) })
	if first {
		<-r.release
	}
	return r.Runtime.Spawn(ctx, spec)
}

// A move of the issue to backlog that commits while its claim's start is being spawned, after the
// launch gate read the issue in the workflow (supervise's decideTry), is met by the move's own end:
// the end_session row the move writes runs through the outbox behind the start and stops the
// process the start launched, so the claim is queued with no process.
//
// The negative control is to omit the end_session emission in workflow's beginLinger. The
// backlog move still commits, but the process the start launched keeps running.
func TestABacklogMoveAfterALaunchsGateReadStopsTheProcessItStarted(t *testing.T) {
	t.Parallel()
	held := &spawnHeldRuntime{entered: make(chan struct{}), release: make(chan struct{})}
	r := newOwnedWaitRigOn(t, implementTask, func(rt *fake.Runtime) runtime.Runtime {
		held.Runtime = rt
		return held
	})
	r.runner.trees = outboxTreeStore(t, r.pool)
	engine := workflow.New(r.records, workflow.Config{Project: r.issue.Project, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: r.clock.Now}, quietLogger(), workflowtest.Core)
	admission := admit.New(r.records, engine, 1, r.issue.Project, quietLogger())
	admission.UseClock(r.clock.Now)

	release := sync.OnceFunc(func() { close(held.release) })
	defer release()
	ran := make(chan error, 1)
	go func() { ran <- r.runner.RunOnce(r.ctx) }()
	select {
	case <-held.entered:
	case err := <-ran:
		t.Fatalf("the start row returned before asking the runtime to spawn: %v", err)
	case <-time.After(time.Minute):
		t.Fatal("the start row never asked the runtime for its process")
	}

	ctx, cancel := context.WithTimeout(r.ctx, time.Minute)
	defer cancel()
	move := intake.DispatchIssue{Key: r.issue.Key, Seq: 2, Type: "issue.updated", Status: "backlog",
		ResolvedRepo: r.issue.Repo, Title: r.issue.Title, Rank: "U", PersonActor: "a-person", StatusChanged: true}
	result, err := intake.ApplyFact(ctx, r.pool, "dispatch", "move-to-backlog", move, engine, admission)
	release()
	if err := <-ran; err != nil {
		t.Fatalf("run the start row: %v", err)
	}
	if err != nil || result.Refusal != nil {
		t.Fatalf("apply the backlog move: refusal %+v, error %v", result.Refusal, err)
	}
	if got := readIssue(t, r.pool, r.issue.Key); got == nil || got.Status != "backlog" || got.Phase != phase.Done {
		t.Fatalf("the move recorded %+v, want the issue in backlog at phase done", got)
	}
	r.machine.Wait()
	launched := r.machine.Claim().Locator
	if launched == nil {
		t.Fatal("the start recorded no process before its outbox lane could run the move's end")
	}

	r.runOutbox()
	if n, calls := r.launches(r.rt); n != 1 {
		t.Fatalf("the claim launched %d processes (%v), want only the start the move overlapped", n, calls)
	}
	stops := 0
	for _, call := range r.rt.CallsOf("Stop") {
		if call.Locator.Claim == r.token {
			if call.Locator.Incarnation != launched.Incarnation {
				t.Fatalf("the move stopped process %s, want the original process %s", call.Locator.Incarnation, launched.Incarnation)
			}
			stops++
		}
	}
	if got := r.machine.Claim(); got.State != supervise.StateQueued || got.Locator != nil || stops != 1 {
		t.Fatalf("after the move's end the claim is %s with process %+v after %d stops, want it queued with its process stopped once",
			got.State, got.Locator, stops)
	}
}

type readOnlyBegins struct {
	*sqlcheck.Tracer
	begun atomic.Int64
}

func (b *readOnlyBegins) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if sql := strings.ToLower(strings.TrimSpace(data.SQL)); strings.HasPrefix(sql, "begin") && strings.Contains(sql, "read only") {
		b.begun.Add(1)
	}
	return b.Tracer.TraceQueryStart(ctx, conn, data)
}

type specBuiltAt struct {
	supervise.Specs
	built func()
}

func (s specBuiltAt) SpawnSpec(ctx context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	spec, err := s.Specs.SpawnSpec(ctx, c)
	s.built()
	return spec, err
}

// The launch gate over a closed issue's checker wake, a special start no person asked for, reads
// the claim's row and the wake's own record in one read-only transaction (the daemon's read scope,
// gateReadScope): from the end of the launch's spec to the end of the wake's read the store opens
// one transaction.
//
// The negative control is the gate reading the claim's row outside its read scope, under which the
// store opens two.
func TestTheGateOverAClosedIssuesCheckerWakeReadsInOneTransaction(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	issue := checkRoot()
	issue.DispatchStatus = "in_progress"
	putOutboxIssue(t, pool, records, issue)
	begins := &readOnlyBegins{Tracer: sqlcheck.Process}
	st, err := store.OpenGated(ctx, pool.Config().ConnString(), pg.Gate{}, begins)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	testpg.ForProject(st.Pool())
	if _, err := st.OpenTreeLifecycle(ctx, "legion", issue.Tree, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("admit the tree of %s: %v", issue.Tree, err)
	}
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.store, sup.deps.Store = st, st
	sup.deps.LeftWorkflow = record.OutOfWorkflow
	sup.deps.ReadScope = gateReadScope(st.Pool())
	answers := &workflowRuntime{pool: st.Pool(), records: records, log: quietLogger()}
	sup.deps.LookHolds = answers.lookHolds
	var built, read atomic.Int64
	built.Store(-1)
	read.Store(-1)
	sup.deps.Specs = specBuiltAt{Specs: outboxSpecs{}, built: func() { built.Store(begins.begun.Load()) }}
	sup.deps.SpecialStartHolds = func(ctx context.Context, key string, token claim.Token, start supervise.StartWork) (bool, error) {
		holds, err := answers.specialStartHolds(ctx, key, token, start)
		read.Store(begins.begun.Load())
		return holds, err
	}
	id := mustClaimToken(t, issue.Key, claim.RoleImplementer)
	if _, created, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: id, Project: "legion", Issue: issue.Key, Tree: issue.Tree,
		Role: claim.RoleImplementer, State: supervise.StateQueued}, ""); err != nil || !created {
		t.Fatalf("store the unstarted claim: created=%t, err=%v", created, err)
	}
	check := openCheck(issue, "a1b2c3d4")
	check.Generation, check.OpenedGeneration, check.LookOpen = issue.Generation, issue.Generation, false
	wakeAt := time.Now().Add(time.Hour)
	check.WakeAt = &wakeAt
	putProductionCheck(t, pool, records, check)
	runner := &outbox{pool: pool, records: records, supervisor: sup, trees: st, tokens: outboxTokens{},
		project: "legion", dispatchProject: issue.Project, stateDir: t.TempDir(), log: quietLogger(), now: time.Now}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree,
		Role: claim.RoleImplementer, Generation: issue.Generation, WakeKind: pods.WakeRoleMessage, WakeDetail: string(id),
		CheckOpenedAt: check.OpenedAt}, runner.now()))
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the outbox: %v", err)
	}
	if machine, found := sup.Machine(id); found {
		machine.Wait()
	}
	if spawns := rt.CallsOf("Spawn"); len(spawns) != 1 || spawns[0].Spec.Claim != id {
		t.Fatalf("the checker's wake over the closed issue asked the runtime for %d processes, want one of %s: the case's own premise",
			len(spawns), id)
	}
	if built.Load() < 0 || read.Load() < 0 {
		t.Fatalf("the launch's spec was built %t and the wake's own record read %t, want both: the case's own premise",
			built.Load() >= 0, read.Load() >= 0)
	}
	if n := read.Load() - built.Load(); n != 1 {
		t.Fatalf("from the end of the launch's spec to the end of the wake's read the store opened %d read-only transactions, want the gate's one", n)
	}
}

const launchFromMigration = 20261225083748

// A checker's wake that the release before the upgrade parked, written before a launch's origin was
// stored, keeps that release's decision at the first boot on this release: the boot launches it
// again, though its issue moved out of the workflow after the upgrade (to backlog, which does not
// mark the claim over, so the boot's relaunch reaches the launch gate).
//
// The negative control is the gate judging a launch stored with no origin as the daemon's own,
// under which the boot's relaunch over that issue starts nothing.
func TestTheFirstBootRelaunchesACheckersWakeParkedBeforeTheUpgradeOverAnIssueThatLeftTheWorkflowSince(t *testing.T) {
	t.Parallel()
	ctx := pg.Worker(context.Background(), pg.ClassSupervise)
	st, err := testpg.OpenStore(ctx, testdb.Database(t, "legion_gate_upgrade"))
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	cut := slices.IndexFunc(all, func(migration migrations.Migration) bool { return migration.Version >= launchFromMigration })
	if cut < 0 || all[cut].Version != launchFromMigration {
		t.Fatalf("no embedded migration has version %d", launchFromMigration)
	}
	if _, err := st.PG().Migrate(ctx, all[:cut]); err != nil {
		t.Fatalf("migrate the store as the release before the upgrade left it: %v", err)
	}
	issue := checkRoot()
	issue.Phase, issue.Status, issue.LingerUntil = phase.Verifying, "in_progress", nil
	seedWorkflowTreeIn(t, st, "legion", issue)
	token := mustClaimToken(t, issue.Key, claim.RoleImplementer)
	check := openCheck(issue, "a1b2c3d4")
	check.Generation, check.OpenedGeneration, check.LookOpen = issue.Generation, issue.Generation, false
	wakeAt := time.Now().Add(time.Hour)
	check.WakeAt = &wakeAt
	putProductionCheck(t, st.Pool(), record.NewStore(), check)
	if _, err := st.Pool().Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, deaths, prompt_failures, prompt_retires, uncertain_streak, last_start_row, plugin_contract)
		values ($1, 'legion', $2, $2, 'implementer', 1, '', '', 'launching', 0, 0, 0, 0, 0, 19, $3)`,
		string(token), issue.Key, api.DaemonAPIVersion()); err != nil {
		t.Fatalf("write the parked wake as the release before the upgrade wrote it: %v", err)
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the upgrade: %v", err)
	}
	if tag, err := st.Pool().Exec(ctx, `update issues set status = 'backlog' where key = $1`, issue.Key); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("move %s to backlog: %d rows, error %v", issue.Key, tag.RowsAffected(), err)
	}
	rt := fake.NewRuntime()
	sup := newSupervisor(ctx, st, "legion", "LEGION", t.TempDir(), quietLogger())
	answers := &workflowRuntime{pool: st.Pool(), records: record.NewStore(), log: quietLogger()}
	sup.deps = supervise.Deps{
		Runtime: rt, Conns: fake.NewConns(), Store: st, Specs: outboxSpecs{}, Clock: &hourClock{}, Log: quietLogger(),
		Limits: supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts: supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second,
			Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract:    api.DaemonAPIVersion(),
		Worker:            func(ctx context.Context) context.Context { return pg.Worker(ctx, pg.ClassSupervise) },
		StepStands:        answers.stepStands,
		SpecialStartHolds: answers.specialStartHolds,
		LeftWorkflow:      record.OutOfWorkflow,
	}
	t.Cleanup(sup.stop)
	stored, err := sup.LiveClaims(ctx)
	if err != nil {
		t.Fatalf("read the live claims: %v", err)
	}
	restored, err := sup.restore(ctx, stored)
	if err != nil || len(restored) != 1 || restored[0] != token {
		t.Fatalf("restore = %v, %v; want the parked wake of %s restored as unfinished", restored, err, token)
	}
	s := &supervision{log: quietLogger(), supervisor: sup}
	if refused := s.launchUnfinished(ctx, restored); len(refused) != 0 {
		t.Fatalf("the boot's release of the parked wake was refused for %v", refused)
	}
	machine, found := sup.Machine(token)
	if !found {
		over, _, _ := st.ReadClaim(ctx, token)
		t.Fatalf("the boot evicted the machine of %s before its relaunch: the store holds it %s with over %t", token, over.State, over.Over)
	}
	machine.Wait()
	got, found, err := st.ReadClaim(ctx, token)
	if spawns := rt.CallsOf("Spawn"); len(spawns) != 1 || spawns[0].Spec.Claim != token || err != nil || !found || got.Locator == nil {
		t.Fatalf("the boot asked the runtime for %d processes and the store holds %s with process %v (found %t, error %v); want one launch of %s, recorded",
			len(spawns), got.State, got.Locator, found, err, token)
	}
}
