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

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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
	lifecycle, err := st.OpenTreeLifecycle(ctx, r.project, issue, treelifecycle.AuthorityWorkflow)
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
	c := supervise.Claim{Token: token, Project: r.project, Tree: issue, TreeEpoch: lifecycle.Epoch, Issue: issue,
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

type outsideStart struct {
	*issueRig
	st       *store.Store
	launcher *silentLauncher
	launch   store.SavedTaskLaunch
	loc      runtime.Locator
	boot     *supervision
}

// newOutsideStart has a team take a task of another issue. Its claim is in the given state.
func newOutsideStart(t *testing.T, state supervise.ClaimState, generation uint64) *outsideStart {
	t.Helper()
	ctx := t.Context()
	r := &outsideStart{issueRig: newIssueRig(t), st: taskCustodyTestStore(t)}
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
	if err := r.st.AdmitTaskClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	r.launch, err = r.st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: "LEGION-210", Task: "build", Attempt: custodyTestAttempt, Launch: 1}, team.TeamRun, c.Token)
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

func (r *outsideStart) bind(ctx context.Context) error {
	return r.st.BindTaskProcessAt(ctx, r.launch, r.loc)
}

func (r *outsideStart) saved() (store.SavedTaskLaunch, supervise.Claim) {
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
	m, found := r.sup.Machine(r.launch.Claim)
	if !found {
		t.Fatal("the supervisor holds no machine of the claim")
	}
	bound, goOn := make(chan struct{}), make(chan struct{})
	started, recovered := make(chan error, 1), make(chan error, 1)
	go func() {
		started <- m.StartTaskProcess(t.Context(), "", func(ctx context.Context, _ uint64, _ string) error {
			err := r.bind(ctx)
			close(bound)
			<-goOn
			return err
		})
	}()
	select {
	case <-bound:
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
	if err := <-started; err != nil {
		t.Fatal(err)
	}
	if err := <-recovered; err != nil {
		t.Errorf("the recovery after a good start = %v, want none", err)
	}
	if asked := r.launcher.stopped(); len(asked) != 0 {
		t.Errorf("the recovery stopped %+v, which had just started", asked)
	}
}

func TestTheArchitectHearsOnceOfAnEndThatStaysUnproved(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newOutsideStart(t, supervise.StateLaunching, 1)
	if err := r.bind(ctx); err != nil {
		t.Fatal(err)
	}
	r.launcher.answer = errors.New("the launcher did not prove it")
	start := time.Now().UTC().Truncate(time.Second)
	now := start
	w := &workflowRuntime{pool: r.st.Pool(), bootStore: r.st, records: record.NewStore(), dispatchProject: "LEGION", projectID: r.project,
		outbox: &outbox{supervisor: r.sup}, log: quietLogger(), now: func() time.Time { return now }}
	source := outsideBeforeReservationSnapshot(store.SavedTaskTake{Issue: r.launch.Issue, Task: r.launch.Task, TeamRun: r.launch.TeamRun, ReadinessRevision: 1}, true)
	var told string
	for _, pass := range []struct {
		after time.Duration
		told  int
	}{{0, 0}, {unprovedEndNoticeAfter - time.Second, 0}, {unprovedEndNoticeAfter, 1}, {2 * unprovedEndNoticeAfter, 1}} {
		now = start.Add(pass.after)
		if err := w.runSelectedTask(ctx, nil, source, source.Tasks[0], source.Attempts[0]); !errors.Is(err, r.launcher.answer) {
			t.Fatalf("after %s the pass = %v, want the launcher's answer", pass.after, err)
		}
		var count int
		if err := r.st.Pool().QueryRow(ctx, `select count(*), coalesce(max(payload->>'reason'), '') from outbox where kind = 'notice' and issue = $1`,
			custodyTestIssue).Scan(&count, &told); err != nil {
			t.Fatal(err)
		}
		if count != pass.told {
			t.Fatalf("after %s the architect has %d notices, want %d", pass.after, count, pass.told)
		}
	}
	for _, want := range []string{r.launch.Task + " of " + r.launch.Issue, "test/team", "UID team-pod", start.Format(time.RFC3339), r.launcher.answer.Error()} {
		if !strings.Contains(told, want) {
			t.Errorf("the notice does not say %q: %s", want, told)
		}
	}
}
