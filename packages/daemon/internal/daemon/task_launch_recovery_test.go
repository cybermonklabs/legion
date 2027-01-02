package daemon

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestTaskLaunchBootAdoptsTheProcessWhoseLocatorWasNotRecorded(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newIssueRig(t)
	st := openOutboxStore(t, isolatedOutboxPool(t))
	r.sup.store, r.sup.deps.Store = st, st
	const issue, task = "LEGION-209", "test-build"
	if _, err := st.Pool().Exec(ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, 'LEGION', $1, 'Recover an existing worker', 'testing', 1, 'in_progress', 'A', 1)`, issue); err != nil {
		t.Fatal(err)
	}
	_, err := st.OpenTreeLifecycle(ctx, r.project, issue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken(r.project, issue, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	take, err := st.ReserveTaskTake(ctx, issue, task, 1)
	if err != nil {
		t.Fatal(err)
	}
	const attempt = "209db86a-35ed-4f17-a283-25dc38cccd76"
	if err := st.RecordTaskTake(ctx, take, attempt); err != nil {
		t.Fatal(err)
	}
	key := claim.TaskLaunch{Issue: issue, Task: task, Attempt: attempt, Launch: 1}
	launch, err := st.ReserveTaskLaunch(ctx, key, take.TeamRun, token)
	if err != nil {
		t.Fatal(err)
	}
	const boot = "original-task-process-boot"
	c := supervise.Claim{Token: token, Project: r.project, Tree: issue, Issue: issue,
		Role: claim.RoleTester, State: supervise.StateLaunching, Generation: 1, BootTokenHash: supervise.HashBootToken(boot)}
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if err := st.BindTaskProcess(ctx, launch, c.Generation); err != nil {
		t.Fatal(err)
	}
	original, err := r.rt.Spawn(ctx, runtime.SpawnSpec{Claim: token, Project: r.project, Tree: issue, Issue: issue, Role: c.Role,
		Generation: c.Generation, BootToken: boot})
	if err != nil {
		t.Fatal(err)
	}
	unfinished, err := r.sup.restore(ctx, []supervise.Claim{c})
	if err != nil || len(unfinished) != 1 {
		t.Fatalf("restore missing locator: %v, %v", unfinished, err)
	}
	s := &supervision{log: quietLogger(), supervisor: r.sup, runtime: r.rt}
	if refused := s.launchUnfinished(ctx, waitingLaunches(unfinished)); len(refused) != 0 {
		t.Fatalf("the boot could not recover the process: %v", refused)
	}
	recovered, found, err := st.ReadClaim(ctx, token)
	if err != nil || !found || recovered.Locator == nil || recovered.Locator.Incarnation != original.Incarnation || recovered.Generation != c.Generation {
		t.Fatalf("read recovered process = %+v, found %v, %v, want original incarnation %s and generation %d", recovered, found, err, original.Incarnation, c.Generation)
	}
	if calls := r.rt.CallsOf("Spawn"); len(calls) != 1 {
		t.Fatalf("runtime spawned %d processes, want only the original", len(calls))
	}
}

// silentLauncher is the runtime of a pod whose launcher reports neither a process nor an end of the start
// it was given, as after one that it refused. It answers only a stop.
type silentLauncher struct {
	*fake.Runtime
	mu     sync.Mutex
	asked  []runtime.Locator
	answer error
	unread error
}

func (r *silentLauncher) FindTaskProcess(ctx context.Context, token claim.Token, generation uint64) (runtime.Locator, bool, error) {
	if r.unread != nil {
		return runtime.Locator{}, false, r.unread
	}
	return r.Runtime.FindTaskProcess(ctx, token, generation)
}

func (r *silentLauncher) TaskScopeEnd(context.Context, runtime.Locator, uint64) (bool, error) {
	return false, nil
}

func (r *silentLauncher) StopTaskScope(_ context.Context, loc runtime.Locator, _ uint64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.asked = append(r.asked, loc)
	return r.answer
}

func (r *silentLauncher) stopped() []runtime.Locator {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.asked)
}

type taskStartRecovery struct {
	*issueRig
	st       *store.Store
	launcher *silentLauncher
	launch   store.SavedTaskLaunch
	loc      runtime.Locator
	boot     *supervision
}

// newOutsideStart has a team take a task of another issue. Its claim is in the given state.
func newOutsideStart(t *testing.T, state supervise.ClaimState, generation uint64) *taskStartRecovery {
	t.Helper()
	return newTaskStartRecovery(t, state, generation, "LEGION-210")
}

func newTaskStartRecovery(t *testing.T, state supervise.ClaimState, generation uint64, taskIssue string) *taskStartRecovery {
	t.Helper()
	ctx := t.Context()
	r := &taskStartRecovery{issueRig: newIssueRig(t), st: taskCustodyTestStore(t)}
	r.launcher = &silentLauncher{Runtime: r.rt}
	r.sup.store, r.sup.deps.Store, r.sup.deps.Runtime = r.st, r.st, r.launcher
	if _, err := r.st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, custodyTestIssue); err != nil {
		t.Fatal(err)
	}
	team, err := r.st.ReserveTaskTake(ctx, custodyTestIssue, "@plan", 1)
	if err != nil {
		t.Fatal(err)
	}
	c := supervise.Claim{Token: mustClaimToken(t, custodyTestIssue, claim.RoleImplementer), Issue: custodyTestIssue, Project: r.project,
		Tree: custodyTestIssue, Role: claim.RoleImplementer, State: state, Generation: generation}
	if supervise.IsGone(state) {
		c.Failure, c.FailureCause, c.FailedAt = "launch failures ran out", supervise.CauseDied, time.Now()
	}
	if err := r.st.AdmitTaskClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	r.launch, err = r.st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: taskIssue, Task: "build", Attempt: custodyTestAttempt, Launch: 1}, team.TeamRun, c.Token)
	if err != nil {
		t.Fatal(err)
	}
	r.loc = runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: c.Token, Incarnation: runtime.SandboxIncarnation("team-pod", 1),
		Sandbox: &runtime.SandboxLocator{Namespace: "test", Name: "team", PodUID: "team-pod",
			Container: runtime.IssuePodContainer, Generation: 1, TaskRepository: "example/project"}}
	if _, err := r.sup.restore(ctx, []supervise.Claim{c}); err != nil {
		t.Fatal(err)
	}
	r.boot = &supervision{log: quietLogger(), supervisor: r.sup, runtime: r.launcher}
	return r
}

func (r *taskStartRecovery) bind(ctx context.Context) error {
	return r.st.BindTaskProcessAt(ctx, r.launch, r.loc)
}

func (r *taskStartRecovery) saved() (store.SavedTaskLaunch, supervise.Claim) {
	r.t.Helper()
	launch, err := r.st.ReadTaskLaunch(r.t.Context(), r.launch.TaskLaunch, r.launch.TeamRun)
	if err != nil {
		r.t.Fatal(err)
	}
	c, found, err := r.st.ReadClaim(r.t.Context(), r.launch.Claim)
	if err != nil || !found {
		r.t.Fatalf("read the claim: found %t, %v", found, err)
	}
	return launch, c
}

func TestReleasingADetachedTaskSettlesItsExactExecutionScope(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newTaskStartRecovery(t, supervise.StateQueued, 1, custodyTestIssue)
	r.loc.Sandbox.TaskRepository = ""
	if err := r.bind(ctx); err != nil {
		t.Fatal(err)
	}
	launch, c := r.saved()
	if launch.ProcessLocator == nil {
		t.Fatal("the detached task has no recorded process")
	}
	if err := r.st.OpenExecutionScope(ctx, runtime.ExecutionScope{
		Claim: c.Token, Generation: c.Generation, Project: c.Project, Issue: c.Issue, Tree: c.Tree,
		Locator: launch.ProcessLocator,
	}); err != nil {
		t.Fatal(err)
	}
	r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	now := time.Now()
	w, _ := r.workflow(&now)
	if err := w.endReleasedTaskLaunch(ctx, launch); err != nil {
		t.Fatal(err)
	}
	scope, found, err := r.st.ReadExecutionScope(ctx, c.Token, c.Generation)
	if err != nil || !found || scope.EndedAt.IsZero() {
		t.Fatalf("released task scope = %+v, found %t, %v, want its exact end", scope, found, err)
	}
}

func TestAnOutsideStartThatItsLauncherRefusedLetsTheTaskGo(t *testing.T) {
	t.Parallel()
	r := newOutsideStart(t, supervise.StateLaunching, 1)
	if err := r.bind(t.Context()); err != nil {
		t.Fatal(err)
	}
	waiting := waitingLaunches([]claim.Token{r.launch.Claim})
	r.launcher.answer = errors.New("the launcher did not prove it")
	m, found := r.sup.Machine(r.launch.Claim)
	if !found {
		t.Fatal("the supervisor holds no machine of the claim")
	}
	if _, err := r.boot.recoverUnfinishedTaskProcess(t.Context(), m, false); err == nil || len(r.launcher.stopped()) != 0 {
		t.Fatalf("a look that may not ask settled the start (error %v) or asked for the end of %+v", err, r.launcher.stopped())
	}
	if held := r.boot.launchUnfinished(t.Context(), waiting); len(held) != 1 {
		t.Fatalf("the launcher proved no end, and %d launches still wait, want 1", len(held))
	}
	if launch, c := r.saved(); launch.EndedAt != nil || launch.ScopeEnd != nil || c.State != supervise.StateLaunching {
		t.Fatalf("the launcher proved no end, and the launch = %+v with its claim %s, want both as before", launch, c.State)
	}
	r.launcher.answer = nil
	if held := r.boot.launchUnfinished(t.Context(), waiting); len(held) != 0 {
		t.Fatalf("the launcher proved the end, and %d launches still wait, want none", len(held))
	}
	if launch, c := r.saved(); launch.EndedAt == nil || launch.ScopeEnd == nil || c.State != supervise.StateQueued {
		t.Errorf("the launcher proved the end, and the launch = %+v with its claim %s, want its end recorded and the claim queued", launch, c.State)
	}
	if asked := r.launcher.stopped(); !reflect.DeepEqual(asked, []runtime.Locator{r.loc, r.loc}) {
		t.Errorf("the launcher was asked for the end of %+v, want %+v once in each pass", asked, r.loc)
	}
}

func TestAnOutsideStartThatStillGoesOnIsNotStopped(t *testing.T) {
	t.Parallel()
	r := newOutsideStart(t, supervise.StateQueued, 0)
	checkRecoveryDuringStart(t, r, "", false, true, r.bind)
}

func TestAnOutsideStartThatWaitedForReportsStillProvesScopeEnd(t *testing.T) {
	t.Parallel()
	r := newOutsideStart(t, supervise.StateQueued, 0)
	r.rt.ScriptSpawn(fake.SpawnResult{Err: runtime.ErrReportsWait})
	err := recoverDuringStart(t, r, r.launch.BindingID, false, true, r.bind, runtime.ErrReportsWait)
	if err != nil {
		t.Fatal(err)
	}
	launch, c := r.saved()
	if c.State != supervise.StateQueued || c.Locator != nil || launch.ScopeEnd == nil || launch.EndedAt == nil {
		t.Fatalf("the report wait left claim %s and launch %+v without a scope end", c.State, launch)
	}
	if asked := r.launcher.stopped(); !reflect.DeepEqual(asked, []runtime.Locator{r.loc}) {
		t.Fatalf("the report wait asked for scope proof of %+v, want exactly %+v", asked, r.loc)
	}
}

func TestANativeStartThatStillGoesOnIsNotSettled(t *testing.T) {
	t.Parallel()
	for _, boundBeforeLookup := range []bool{true, false} {
		name := "prepared pod"
		if !boundBeforeLookup {
			name = "before preparation"
		}
		t.Run(name, func(t *testing.T) {
			r := newTaskStartRecovery(t, supervise.StateQueued, 0, custodyTestIssue)
			r.loc.Sandbox.TaskRepository = ""
			r.rt.ScriptSpawn(fake.SpawnResult{Locator: r.loc})
			prepare := func(ctx context.Context) error {
				return r.st.BindPreparedTaskPod(ctx, r.launch, r.loc)
			}
			checkRecoveryDuringStart(t, r, r.launch.BindingID, true, boundBeforeLookup, prepare)
			launch, c := r.saved()
			if c.Locator == nil || c.Locator.Incarnation != r.loc.Incarnation || launch.ProcessLocator == nil ||
				launch.ProcessLocator.Incarnation != r.loc.Incarnation || launch.ProcessGeneration != c.Generation ||
				launch.EndedAt != nil || launch.PreparedPod != nil || launch.ScopeEnd != nil {
				t.Fatalf("the start left claim %s at %+v and launch %+v", c.State, c.Locator, launch)
			}
		})
	}
}

type fencedTaskStartRuntime struct{ *fake.Runtime }

func (*fencedTaskStartRuntime) FencesTaskProcessStart() {}

func (r *fencedTaskStartRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if err := spec.IssueProcessStart(ctx); err != nil {
		return runtime.Locator{}, err
	}
	return r.Runtime.Spawn(ctx, spec)
}

func TestAFencedTaskStartRefusalBeforeBindingSettlesTheExactGeneration(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newTaskStartRecovery(t, supervise.StateQueued, 0, custodyTestIssue)
	_, initial := r.saved()
	deps := r.sup.deps
	deps.Runtime = &fencedTaskStartRuntime{r.rt}
	deps.TaskClaim = r.st.HasTaskClaim
	deps.SealUnlocatedTaskScope = r.st.SealUnlocatedTaskScope
	deps.CheckProcessStart = func(_ context.Context, c supervise.Claim) error {
		if c.State == supervise.StateLaunching && c.Generation == initial.Generation+1 {
			return runtime.ErrProcessStartStopped
		}
		return nil
	}
	m, err := supervise.NewMachine(ctx, deps, initial)
	if err != nil {
		t.Fatal(err)
	}
	bind := func(ctx context.Context, generation uint64, _ string) error {
		return r.st.BindTaskProcess(ctx, r.launch, generation)
	}
	start := func() error {
		return m.StartTaskProcess(ctx, r.launch.BindingID, false, supervise.EndsWithIssue, bind)
	}
	endedScope := func(c supervise.Claim) bool {
		t.Helper()
		scope, found, err := r.st.ReadExecutionScope(ctx, c.Token, c.Generation)
		if err != nil || !found {
			t.Fatalf("read the scope of generation %d: found %t, %v", c.Generation, found, err)
		}
		return scope.StartBinding == r.launch.BindingID && scope.Locator == nil && !scope.EndedAt.IsZero() && scope.EndKind == runtime.ScopeStartRefused
	}

	if err := start(); !errors.Is(err, runtime.ErrProcessStartStopped) {
		t.Fatalf("the pre-bind check returned %v, want the start refusal", err)
	}
	launch, refused := r.saved()
	if refused.Generation != initial.Generation+1 || launch.ProcessGeneration != 0 || len(r.rt.CallsOf("Spawn")) != 0 {
		t.Fatalf("pre-bind refusal left generation %d and launch %+v", refused.Generation, launch)
	}
	if !endedScope(refused) {
		t.Errorf("the exact unissued generation %d was not settled when the refusal was recorded", refused.Generation)
	}
	if ended, err := r.st.SealUnlocatedTaskScope(ctx, refused); err != nil || !ended {
		t.Fatalf("the historical seal after pre-bind refusal = %t, %v, want done", ended, err)
	}

	r.rt.ScriptSpawn(fake.SpawnResult{Err: runtime.ErrNoProcessStarted})
	if err := start(); !errors.Is(err, runtime.ErrNoProcessStarted) {
		t.Fatalf("the next start was refused after binding, got %v", err)
	}
	launch, bound := r.saved()
	if bound.Generation != refused.Generation+1 || launch.ProcessGeneration != bound.Generation ||
		len(r.rt.CallsOf("Spawn")) != 1 || endedScope(bound) {
		t.Fatalf("the bound refusal bypassed normal settlement: claim generation %d, launch %+v", bound.Generation, launch)
	}
	if ended, err := r.st.SealUnlocatedTaskScope(ctx, bound); err != nil || !ended || !endedScope(bound) {
		t.Fatalf("the historical seal after bound refusal = %t, %v, want its exact scope settled", ended, err)
	}
}

type refusedFencedOpeningWrite struct {
	*store.Store
	generation uint64
	err        error
}

func (s *refusedFencedOpeningWrite) PutClaim(ctx context.Context, c supervise.Claim) (bool, error) {
	if c.State == supervise.StateLaunching && c.Generation == s.generation {
		s.generation = 0
		return false, s.err
	}
	return s.Store.PutClaim(ctx, c)
}

func TestAFencedTaskStartWhoseOpeningWriteFailsSettlesOnRepair(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newTaskStartRecovery(t, supervise.StateQueued, 0, custodyTestIssue)
	_, initial := r.saved()
	generation := initial.Generation + 1
	writeErr := &pgconn.PgError{Code: "40001", Message: "the opening transaction did not commit"}
	deps := r.sup.deps
	deps.Store = &refusedFencedOpeningWrite{Store: r.st, generation: generation, err: writeErr}
	deps.Runtime = &fencedTaskStartRuntime{r.rt}
	deps.TaskClaim = r.st.HasTaskClaim
	deps.SealUnlocatedTaskScope = r.st.SealUnlocatedTaskScope
	m, err := supervise.NewMachine(ctx, deps, initial)
	if err != nil {
		t.Fatal(err)
	}
	start := func() error {
		return m.StartTaskProcess(ctx, r.launch.BindingID, false, supervise.EndsWithIssue,
			func(ctx context.Context, generation uint64, _ string) error {
				return r.st.BindTaskProcess(ctx, r.launch, generation)
			})
	}
	if err := start(); !errors.Is(err, writeErr) {
		t.Fatalf("opening write = %v, want the transient failure", err)
	}
	if scope, found, err := r.st.ReadExecutionScope(ctx, initial.Token, generation); err != nil || found {
		t.Fatalf("the failed write left scope %+v, found %t, %v", scope, found, err)
	}
	if err := m.WriteOwedTaskStartRefusal(ctx, generation); err != nil {
		t.Fatal(err)
	}
	launch, held := r.saved()
	scope, found, err := r.st.ReadExecutionScope(ctx, held.Token, generation)
	if err != nil || !found || scope.EndedAt.IsZero() || scope.EndKind != runtime.ScopeStartRefused ||
		held.Generation != generation || launch.ProcessGeneration != 0 || len(r.rt.CallsOf("Spawn")) != 0 {
		t.Fatalf("repair left claim at %d, launch at %d, and scope %+v, found %t, %v, want the unstarted generation settled",
			held.Generation, launch.ProcessGeneration, scope, found, err)
	}
	if released, err := m.ReleaseUnfinishedLaunchAt(ctx, generation); err != nil || !released {
		t.Fatalf("release after repair = %t, %v, want the claim queued", released, err)
	}
	r.rt.ScriptSpawn(fake.SpawnResult{Err: runtime.ErrNoProcessStarted})
	if err := start(); !errors.Is(err, runtime.ErrNoProcessStarted) {
		t.Fatalf("the successor did not reach its runtime, got %v", err)
	}
	launch, held = r.saved()
	if held.Generation != generation+1 || launch.ProcessGeneration != held.Generation {
		t.Fatalf("successor left claim at %d and binding at %d, want both at %d",
			held.Generation, launch.ProcessGeneration, generation+1)
	}
}

type fencedStartBackoffClock struct {
	stillClock
	sleep func(context.Context) error
}

func (c fencedStartBackoffClock) Sleep(ctx context.Context, _ time.Duration) error {
	return c.sleep(ctx)
}

func TestAProjectReleaseSettlesAFencedTaskStartItCuts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		bound     bool
		confirmed bool
		backoff   bool
	}{
		{name: "before binding", confirmed: true},
		{name: "bound with refusal", bound: true, confirmed: true},
		{name: "charged backoff", confirmed: true, backoff: true},
		{name: "bound after an ambiguous start", bound: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			r := newTaskStartRecovery(t, supervise.StateQueued, 0, custodyTestIssue)
			_, initial := r.saved()
			generation := initial.Generation + 1
			deps := r.sup.deps
			deps.Runtime = &fencedTaskStartRuntime{r.rt}
			deps.TaskClaim = r.st.HasTaskClaim
			deps.SealUnlocatedTaskScope = r.st.SealUnlocatedTaskScope
			entered := make(chan struct{}, 1)
			waitForCut := func(ctx context.Context) error {
				entered <- struct{}{}
				<-ctx.Done()
				return ctx.Err()
			}
			if tc.backoff {
				deps.Clock = fencedStartBackoffClock{sleep: waitForCut}
				initial.Budgets.LaunchFailures = 1
				if _, err := r.st.PutClaim(ctx, initial); err != nil {
					t.Fatal(err)
				}
			} else if tc.bound {
				r.rt.OnSpawn = func(ctx context.Context) error {
					err := waitForCut(ctx)
					if tc.confirmed {
						return runtime.NoProcessStarted(err)
					}
					return err
				}
			} else {
				deps.CheckProcessStart = func(ctx context.Context, c supervise.Claim) error {
					if c.State == supervise.StateLaunching && c.Generation == generation {
						return waitForCut(ctx)
					}
					return nil
				}
			}
			m, err := supervise.NewMachine(ctx, deps, initial)
			if err != nil {
				t.Fatal(err)
			}
			started := make(chan error, 1)
			go func() {
				started <- m.StartTaskProcess(ctx, r.launch.BindingID, false, supervise.EndsWithIssue,
					func(ctx context.Context, generation uint64, _ string) error {
						return r.st.BindTaskProcess(ctx, r.launch, generation)
					})
			}()
			testwait.Receive(t, "the fenced start to reach the cut", entered)
			launch, held := r.saved()
			if held.Generation != generation || held.Locator != nil || (launch.ProcessGeneration == generation) != tc.bound {
				t.Fatalf("the start reached the cut with claim %+v and launch %+v", held, launch)
			}
			if attempt, cut := m.CutStartShort(generation, "test project release"); !cut || attempt == "" {
				t.Fatalf("the project release cut attempt %q = %t, want the in-flight start", attempt, cut)
			}
			if err := testwait.Receive(t, "the fenced start cut by project release", started); err == nil {
				t.Fatal("the cancelled start succeeded")
			}
			clear := func(ctx context.Context, token claim.Token, generation uint64) error {
				if token != launch.Claim {
					t.Fatalf("the cutoff tried to clear the wrong claim %s", token)
				}
				return r.st.ClearUnstartedTaskProcess(ctx, launch, generation)
			}
			if tc.bound {
				if cleared, err := m.SettleCutStart(ctx, generation, clear); err != nil || cleared != tc.confirmed {
					t.Fatalf("clear of the cut bound launch = %t, %v, want %t", cleared, err, tc.confirmed)
				}
			}
			if !tc.confirmed {
				if err := clear(ctx, launch.Claim, generation); !errors.Is(err, store.ErrTaskCustodyChanged) {
					t.Errorf("clearing the ambiguous start = %v, want custody refusal", err)
				}
			}
			launch, held = r.saved()
			if (launch.ProcessGeneration == 0) != tc.confirmed {
				t.Errorf("the launch after the cut = %+v, want clear %t", launch, tc.confirmed)
			}
			if ended, err := r.st.SealUnlocatedTaskScope(ctx, held); ended != tc.confirmed || tc.confirmed && err != nil {
				t.Errorf("historical seal after the cutoff = %t, %v, want ended %t", ended, err, tc.confirmed)
			}
			scope, found, err := r.st.ReadExecutionScope(ctx, held.Token, generation)
			if err != nil || !found || scope.EndedAt.IsZero() == tc.confirmed ||
				tc.confirmed && scope.EndKind != runtime.ScopeStartRefused {
				t.Errorf("the scope after the cutoff = %+v, found %t, %v, want refused end %t", scope, found, err, tc.confirmed)
			}
		})
	}
}

func checkRecoveryDuringStart(t *testing.T, r *taskStartRecovery, binding string, native, prepareFirst bool, prepare func(context.Context) error) {
	t.Helper()
	if err := recoverDuringStart(t, r, binding, native, prepareFirst, prepare, nil); err != nil {
		t.Errorf("the recovery after a good start = %v, want none", err)
	}
	if asked := r.launcher.stopped(); len(asked) != 0 {
		t.Errorf("the recovery stopped %+v, which had just started", asked)
	}
}

func recoverDuringStart(t *testing.T, r *taskStartRecovery, binding string, native, prepareFirst bool,
	prepare func(context.Context) error, wantStartErr error,
) error {
	t.Helper()
	m, found := r.sup.Machine(r.launch.Claim)
	if !found {
		t.Fatal("the supervisor holds no machine of the claim")
	}
	paused, goOn := make(chan struct{}), make(chan struct{})
	started, recovered := make(chan error, 1), make(chan error, 1)
	go func() {
		started <- m.StartTaskProcess(t.Context(), binding, native, supervise.EndsWithIssue, func(ctx context.Context, _ uint64, _ string) error {
			var err error
			if prepareFirst {
				err = prepare(ctx)
			}
			close(paused)
			<-goOn
			if !prepareFirst {
				err = prepare(ctx)
			}
			return err
		})
	}()
	select {
	case <-paused:
	case err := <-started:
		t.Fatalf("the start ended before it bound its task: %v", err)
	}
	if c := m.View().Claim; !c.UnfinishedLaunch() || c.Generation != 1 {
		t.Fatalf("control: during the start the claim's view = %s at generation %d, want an unfinished launch at 1", c.State, c.Generation)
	}
	go func() {
		defer close(recovered)
		_, err := r.boot.recoverUnfinishedTaskProcess(t.Context(), m, true)
		recovered <- err
	}()
	select {
	case err := <-recovered:
		t.Errorf("the recovery ended during the start: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	close(goOn)
	if err := <-started; !errors.Is(err, wantStartErr) {
		t.Fatalf("the start returned %v, want %v", err, wantStartErr)
	}
	return <-recovered
}

// A retry can write an end of the launch that a stop ended. For a start in the pod of another issue that is
// no proof, so the task goes on only when the launcher has answered.
func TestAnOutsideStartThatWasStoppedAndRetriedWaitsForItsLauncher(t *testing.T) {
	t.Parallel()
	for name, ends := range map[string]bool{"the retry ends the launch": true, "the retry leaves the launch open": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r := newOutsideStart(t, supervise.StateLaunching, 1)
			if err := r.bind(ctx); err != nil {
				t.Fatal(err)
			}
			m, found := r.sup.Machine(r.launch.Claim)
			if !found {
				t.Fatal("the supervisor holds no machine of the claim")
			}
			if err := m.Handle(ctx, supervise.RequestStop{Claim: r.launch.Claim, By: supervise.AskedByOperator, Asked: true}); err != nil {
				t.Fatal(err)
			}
			c := m.Claim()
			if ends {
				if err := r.st.EndStoppedTaskLaunch(ctx, c.Token, r.launch.TaskLaunch, r.launch.TaskLaunchProof, c.StoppedStartRow, c.StopHolds(), c.Generation); err != nil {
					t.Fatal(err)
				}
			}
			if err := m.PrepareTaskRetry(ctx, supervise.TaskRetry{Generation: c.Generation, StoppedRow: c.StoppedStartRow, Stopped: c.StopHolds(),
				By: supervise.AskedByOperator}); err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			w, source := r.workflow(&now)
			for _, proved := range []bool{false, true} {
				r.launcher.answer = nil
				if !proved {
					r.launcher.answer = errors.New("the launcher did not prove it")
				}
				r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
				err := taskPass(ctx)(w, source)
				// The rig has no Dispatch, so a pass that goes on ends where it retires the launch there.
				goesOn := err != nil && strings.Contains(err.Error(), "cannot retire the task's ended launch in Dispatch")
				if launch, _ := r.saved(); goesOn != proved || (launch.ScopeEnd != nil) != proved {
					t.Fatalf("the launcher proved the end: %t, and the task goes on: %t (%v), with the launch %+v", proved, goesOn, err, launch)
				}
			}
			if len(r.launcher.stopped()) == 0 {
				t.Error("control: the launcher was never asked")
			}
		})
	}
}

func (r *taskStartRecovery) workflow(now *time.Time) (*workflowRuntime, dispatch.WorkflowSnapshot) {
	return &workflowRuntime{pool: r.st.Pool(), bootStore: r.st, records: record.NewStore(), dispatchProject: "LEGION", projectID: r.project,
			outbox: &outbox{supervisor: r.sup}, log: quietLogger(), now: func() time.Time { return *now }},
		outsideBeforeReservationSnapshot(store.SavedTaskTake{Issue: r.launch.Issue, Task: r.launch.Task, TeamRun: r.launch.TeamRun, ReadinessRevision: 1}, true)
}

// notices returns how many notices the architect has, and the last one.
func (r *taskStartRecovery) notices() (count int, last string) {
	r.t.Helper()
	if err := r.st.Pool().QueryRow(r.t.Context(), `select count(*), coalesce(max(payload->>'reason'), '') from outbox where kind = 'notice' and issue = $1`,
		custodyTestIssue).Scan(&count, &last); err != nil {
		r.t.Fatal(err)
	}
	return count, last
}

// passesOver has the daemon look at the start again and again for twenty minutes. It returns the notices
// that the architect has after ten minutes less a second, after ten and after twenty, and the last one.
func (r *taskStartRecovery) passesOver(start time.Time, look func(*workflowRuntime, dispatch.WorkflowSnapshot) error) (told []int, last string) {
	r.t.Helper()
	now := start
	w, source := r.workflow(&now)
	for _, after := range []time.Duration{0, 10*time.Minute - time.Second, 10 * time.Minute, 20 * time.Minute} {
		now = start.Add(after)
		if err := look(w, source); err == nil {
			r.t.Fatalf("after %s a look settled the start", after)
		}
		count, reason := r.notices()
		if last = reason; after > 0 {
			told = append(told, count)
		}
	}
	return told, last
}

func taskPass(ctx context.Context) func(*workflowRuntime, dispatch.WorkflowSnapshot) error {
	return func(w *workflowRuntime, source dispatch.WorkflowSnapshot) error {
		return w.runSelectedTask(ctx, nil, source, source.Tasks[0], source.Attempts[0])
	}
}

func TestTheArchitectHearsOnceOfAnEndThatStaysUnproved(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		state    supervise.ClaimState
		released bool
		// other has the task's start ended, and a start of another task on the same claim without an end.
		other bool
	}{
		"a start that is still open":    {state: supervise.StateLaunching},
		"a start that failed for good":  {state: supervise.StateFailed},
		"a start whose task was closed": {state: supervise.StateFailed, released: true},
		"the start of another task":     {state: supervise.StateLaunching, other: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r := newOutsideStart(t, tc.state, 1)
			if err := r.bind(ctx); err != nil {
				t.Fatal(err)
			}
			held := r.launch
			if tc.other {
				launch, _ := r.saved()
				err := r.st.RecordTaskScopeEnd(ctx, launch, runtime.Observation{Locator: r.loc, Kind: runtime.Gone, At: time.Now()})
				if err != nil {
					t.Fatal(err)
				}
				held, err = r.st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: held.Issue, Task: "check",
					Attempt: "b73401a7-e801-46bd-b838-598b80b0cae1", Launch: 1}, held.TeamRun, held.Claim)
				if err != nil {
					t.Fatal(err)
				}
				if err := r.st.BindTaskProcessAt(ctx, held, r.loc); err != nil {
					t.Fatal(err)
				}
			}
			r.launcher.answer = errors.New("the launcher did not prove it")
			// The launcher holds no process of the start.
			for range 4 {
				r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
			}
			look := taskPass(ctx)
			if tc.released {
				look = func(w *workflowRuntime, _ dispatch.WorkflowSnapshot) error {
					launch, _ := r.saved()
					return w.endReleasedTaskLaunch(ctx, launch)
				}
			}
			start := time.Now().UTC().Truncate(time.Second)
			told, last := r.passesOver(start, look)
			if want := []int{0, 1, 1}; !slices.Equal(told, want) {
				t.Fatalf("the architect has %v notices short of ten minutes, after ten and after twenty, want %v", told, want)
			}
			for _, want := range []string{held.Task + " of " + held.Issue + ", attempt " + held.Attempt, "test/team", "UID team-pod", start.Format(time.RFC3339), r.launcher.answer.Error()} {
				if !strings.Contains(last, want) {
					t.Errorf("the notice does not say %q: %s", want, last)
				}
			}
		})
	}
}

func TestTheArchitectHearsOnceOfAStartWhoseProcessCannotBeLookedUp(t *testing.T) {
	t.Parallel()
	r := newOutsideStart(t, supervise.StateLaunching, 1)
	if err := r.st.BindTaskProcess(t.Context(), r.launch, 1); err != nil {
		t.Fatal(err)
	}
	r.launcher.unread = errors.New("the record of the launcher is broken")
	told, last := r.passesOver(time.Now().UTC(), taskPass(t.Context()))
	if want := []int{0, 1, 1}; !slices.Equal(told, want) {
		t.Fatalf("the architect has %v notices short of ten minutes, after ten and after twenty, want %v", told, want)
	}
	for _, want := range []string{r.launch.Task + " of " + r.launch.Issue, r.launcher.unread.Error()} {
		if !strings.Contains(last, want) {
			t.Errorf("the notice does not say %q: %s", want, last)
		}
	}
}

// A worker that failed for good and was retried without a stop waits in the queue, with its start still
// open. Nobody asks for the end of that start while its launcher does not say that it is over.
func TestTheArchitectHearsOnceOfARetriedStartThatIsNotOver(t *testing.T) {
	t.Parallel()
	for name, kind := range map[string]runtime.ObservationKind{"its launcher is not connected": runtime.Uncertain, "its process runs": runtime.Alive} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r := newOutsideStart(t, supervise.StateQueued, 1)
			if err := r.bind(ctx); err != nil {
				t.Fatal(err)
			}
			for range 4 {
				r.rt.ScriptProbe(fake.ProbeResult{Kind: kind, Detail: "the state of the start"})
			}
			told, last := r.passesOver(time.Now().UTC(), func(w *workflowRuntime, source dispatch.WorkflowSnapshot) error {
				if err := taskPass(ctx)(w, source); err != nil {
					t.Fatal(err)
				}
				if launch, _ := r.saved(); launch.EndedAt != nil || launch.ScopeEnd != nil {
					t.Fatalf("control: the look recorded an end of the start: %+v", launch)
				}
				return errors.New("the start still waits")
			})
			if want := []int{0, 1, 1}; !slices.Equal(told, want) {
				t.Fatalf("the architect has %v notices short of ten minutes, after ten and after twenty, want %v", told, want)
			}
			for _, want := range []string{r.launch.Task + " of " + r.launch.Issue, "UID team-pod", "the state of the start"} {
				if !strings.Contains(last, want) {
					t.Errorf("the notice does not say %q: %s", want, last)
				}
			}
		})
	}
}

// The failure of a worker that ended for good has a notice of its own, so its open start brings no second one.
func TestTheArchitectHearsOnlyOfTheFailureOfAWorkerThatEnded(t *testing.T) {
	t.Parallel()
	for _, state := range []supervise.ClaimState{supervise.StateFailed, supervise.StateExhausted} {
		t.Run(string(state), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r := newOutsideStart(t, state, 1)
			if err := r.bind(ctx); err != nil {
				t.Fatal(err)
			}
			for range 4 {
				r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Alive, Detail: "the state of the start"})
			}
			told, last := r.passesOver(time.Now().UTC(), func(w *workflowRuntime, source dispatch.WorkflowSnapshot) error {
				if err := taskPass(ctx)(w, source); err != nil {
					t.Fatal(err)
				}
				return errors.New("the start still waits")
			})
			if want := []int{1, 1, 1}; !slices.Equal(told, want) {
				t.Fatalf("the architect has %v notices short of ten minutes, after ten and after twenty, want %v; the last: %s", told, want, last)
			}
		})
	}
}

func TestTheTimeOfAnUnprovedEndStartsAgainAfterTheAgentRan(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newOutsideStart(t, supervise.StateWorking, 1)
	if err := r.bind(ctx); err != nil {
		t.Fatal(err)
	}
	r.launcher.answer = errors.New("the launcher is not connected")
	start := time.Now().UTC().Truncate(time.Second)
	now := start
	w, source := r.workflow(&now)
	if err := taskPass(ctx)(w, source); err == nil {
		t.Fatal("control: the first look settled the start")
	}
	m, found := r.sup.Machine(r.launch.Claim)
	if !found {
		t.Fatal("the supervisor holds no machine of the claim")
	}
	if err := m.AdoptTaskProcess(ctx, 1, r.loc); err != nil {
		t.Fatal(err)
	}
	now = start.Add(30 * time.Minute)
	if err := taskPass(ctx)(w, source); err != nil {
		t.Fatalf("a pass over the agent that runs: %v", err)
	}
	launch, _ := r.saved()
	for _, after := range []time.Duration{0, 10*time.Minute - time.Second, 10 * time.Minute} {
		now = start.Add(time.Hour + after)
		if err := w.endReleasedTaskLaunch(ctx, launch); err == nil {
			t.Fatal("control: the launcher proved the end of the agent")
		}
		want := 0
		if after == 10*time.Minute {
			want = 1
		}
		if told, last := r.notices(); told != want {
			t.Errorf("%s after the first ask for the end of the agent the architect has %d notices, want %d: %s", after, told, want, last)
		}
	}
}

func TestAnEndThatIsProvedAndNotRecordedTellsNobodyToDeleteThePod(t *testing.T) {
	t.Parallel()
	r := newOutsideStart(t, supervise.StateLaunching, 1)
	if err := r.bind(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.Pool().Exec(t.Context(), `create function refuse_end() returns trigger language plpgsql as $$ begin raise exception 'the end is refused'; end $$;
		create trigger refuse_end before update of scope_end on task_agent_launches for each row execute function refuse_end()`); err != nil {
		t.Fatal(err)
	}
	if told, last := r.passesOver(time.Now().UTC(), taskPass(t.Context())); !slices.Equal(told, []int{0, 0, 0}) {
		t.Errorf("the launcher proved the end each time, and the architect has %v notices, the last: %s", told, last)
	}
	if len(r.launcher.stopped()) == 0 {
		t.Error("control: the launcher was never asked")
	}
}
