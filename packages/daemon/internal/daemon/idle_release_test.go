package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const releasedPodUID = "pod-being-released"

type releaseRuntime struct {
	*fake.Runtime
	mu                  sync.Mutex
	image               runtime.PodImage
	suspended           int
	refused             int
	teardowns           []string
	sandboxName         string
	sandboxGone         bool
	beforeAuthorize     func()
	failsAfterAuthorize int
	sandboxReached      chan string
	sandboxGate         map[string]chan struct{}
	afterPodRead        func()
	lacks               map[claim.Role]string
}

func (r *releaseRuntime) PodLacks(_ string, slot claim.Agent, role claim.Role) (string, runtime.PodLack) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var pod string
	lack := runtime.PodLacks(func(name claim.Role) bool {
		uid, lacks := r.lacks[name]
		if lacks {
			pod = uid
		}
		return lacks
	}, slot, role)
	if !lack.Any() {
		return "", lack
	}
	return pod, lack
}

func (r *releaseRuntime) IssuePodImage(string) runtime.PodImage {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.image
}

func (r *releaseRuntime) PodWorkspaceWork(ctx context.Context, issue string, allHeads bool, mergedHeads []string) (runtime.WorkspaceWork, error) {
	work, err := r.Runtime.PodWorkspaceWork(ctx, issue, allHeads, mergedHeads)
	r.mu.Lock()
	hook := r.afterPodRead
	r.mu.Unlock()
	if hook != nil {
		hook()
	}
	return work, err
}

func (r *releaseRuntime) IssueSandbox(issue string) (string, bool) {
	r.mu.Lock()
	reached, gate := r.sandboxReached, r.sandboxGate[issue]
	r.mu.Unlock()
	if reached != nil {
		reached <- issue
	}
	if gate != nil {
		<-gate
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sandboxGone {
		return "", false
	}
	return r.sandboxName, true
}

func (r *releaseRuntime) SuspendIssue(ctx context.Context, _, _ string, authorize func(context.Context) (bool, error),
	_ ...func(context.Context, runtime.ActRead) error) error {
	_, err := r.teardown(ctx, "SuspendIssue", authorize, nil)
	return err
}

func (r *releaseRuntime) ReleaseIssue(ctx context.Context, _, _ string, authorize func(context.Context) (bool, error),
	writing func(context.Context) error) (bool, error) {
	return r.teardown(ctx, "ReleaseIssue", authorize, writing)
}

func (r *releaseRuntime) teardown(ctx context.Context, method string, authorize func(context.Context) (bool, error),
	writing func(context.Context) error) (bool, error) {
	r.mu.Lock()
	r.teardowns = append(r.teardowns, method)
	hook := r.beforeAuthorize
	r.mu.Unlock()
	if hook != nil {
		hook()
	}
	act, err := authorize(ctx)
	if err != nil {
		return false, err
	}
	r.mu.Lock()
	if !act {
		r.refused++
		r.mu.Unlock()
		return false, nil
	}
	r.suspended++
	takes := !r.sandboxGone
	fails := r.failsAfterAuthorize > 0
	if fails {
		r.failsAfterAuthorize--
	}
	r.mu.Unlock()
	if takes && writing != nil {
		if err := writing(ctx); err != nil {
			return false, err
		}
	}
	if fails {
		return false, errors.New("the Secrets of the issue's Sandbox could not be deleted")
	}
	return takes, nil
}

func (r *releaseRuntime) teardownsAsked() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.teardowns)
}

func (r *releaseRuntime) reads() (read []claim.Role, suspended int) {
	for _, call := range r.CallsOf("WorkspaceWork") {
		agent, _ := call.Token.Slot()
		read = append(read, claim.Role(agent))
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return read, r.suspended
}

func (r *releaseRuntime) refusals() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.refused
}

type idleRig struct {
	pool    *store.Pool
	st      *store.Store
	issues  record.Store
	runner  *outbox
	sup     *supervisor
	rt      *releaseRuntime
	w       *workflowRuntime
	issue   record.Issue
	token   claim.Token
	machine *supervise.Machine
}

func newIdleRig(t *testing.T) *idleRig {
	t.Helper()
	return newIdleRigIn(t, phase.Implementing)
}

func newIdleRigIn(t *testing.T, at phase.Phase) *idleRig {
	t.Helper()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: "LEGION-208", Title: "root", Phase: at, Generation: 1,
		Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
	if at == phase.AwaitingChildren {
		waited := time.Now().UTC().Add(-time.Hour)
		issue.ChildrenWait = &record.ChildrenWait{Start: phase.Implementing, Task: "implement it",
			Reason: endedTheImplementersPhase.Reason, Since: waited}
		issue.ChildrenWaitedAt = &waited
	}
	return newIdleRigOf(t, issue)
}

func newIdleRigOf(t *testing.T, issue record.Issue, above ...record.Issue) *idleRig {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	for _, other := range above {
		putOutboxIssue(t, pool, records, other)
	}
	putOutboxIssue(t, pool, records, issue)
	st := outboxTreeStore(t, pool, issue.Tree)
	st.PublishRoleHolders(nil)

	rt := &releaseRuntime{Runtime: fake.NewRuntime(), image: runtime.PodImageConfigured}
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Runtime, sup.deps.Store, sup.deps.PluginContract = rt, st, api.DaemonAPIVersion()
	sup.store = st

	token := mustClaimToken(t, issue.Key, claim.RoleImplementer)
	locator, err := rt.Spawn(ctx, runtime.SpawnSpec{Claim: token, Role: claim.RoleImplementer})
	if err != nil {
		t.Fatalf("mint a locator: %v", err)
	}
	rt.sandboxName = sandbox.SandboxName(token)
	pending := supervise.Delivery{ID: "outbox:7", Task: "implement it", Phase: phase.Implementing,
		Generation: issue.Generation, QueuedAt: time.Now().UTC().Add(-time.Hour)}
	stored := supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
		Role: claim.RoleImplementer, TreeEpoch: 1, Generation: issue.Generation, ServingGeneration: issue.Generation,
		State: supervise.StateIdle, Locator: &locator, Session: "ses-implementer",
		SessionFile: "/tmp/implementer.jsonl", PluginContract: api.DaemonAPIVersion(), Pending: &pending}
	waits := issue.Phase == phase.AwaitingChildren
	if waits {
		stored.Pending = nil
		if err := st.PutClaim(ctx, stored); err != nil {
			t.Fatalf("seed the idle implementer: %v", err)
		}
	} else if err := st.PutClaimAndDelivery(ctx, stored, pending); err != nil {
		t.Fatalf("seed the idle implementer: %v", err)
	}
	if _, err := sup.restore(ctx, []supervise.Claim{stored}); err != nil {
		t.Fatalf("restore the idle implementer: %v", err)
	}
	machine, ok := sup.Machine(token)
	if !ok {
		t.Fatalf("no machine for %s", token)
	}
	if got := machine.Claim(); got.State != supervise.StateIdle || (got.Pending == nil) != waits {
		t.Fatalf("the restored claim = %+v, want it idle, holding its phase's task where its phase runs", got)
	}
	backdateIdlePod(t, pool, issue.Key)
	if _, err := pool.Exec(ctx, `insert into listener_reports (project, ready_at) values ($1, $2)
		on conflict (project) do update set ready_at = excluded.ready_at`, "legion", time.Now().UTC()); err != nil {
		t.Fatalf("seed the listener's report: %v", err)
	}

	runner := &outbox{
		pool: pool, records: records, project: "legion", dispatchProject: "LEGION", supervisor: sup, trees: st,
		notices: &outboxPublisher{}, dispatch: &roleHoldersDispatch{}, log: quietLogger(),
		now:           func() time.Time { return time.Now().Add(time.Minute) },
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return time.Now().Add(time.Minute) },
	}
	w := &workflowRuntime{pool: pool, records: records, projectID: "legion", dispatchProject: "LEGION", log: quietLogger(),
		idleStore: st, idleRuntime: rt, idlePeriod: 10 * time.Minute}
	rt.ScriptPodRepository(token, issue.Repo)
	s := &supervision{log: quietLogger(), supervisor: sup, plan: plan{recordedRepository: recordedRepositoryOf(w.recordedIssue)}}
	w.idleRepositoryDrifted = s.podRepositoryDrifted
	return &idleRig{pool: pool, st: st, issues: records, runner: runner, sup: sup, rt: rt, w: w,
		issue: issue, token: token, machine: machine}
}

func backdateIdlePod(t *testing.T, pool *store.Pool, issue string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `update claims set updated_at = now() - interval '30 minutes',
		activity_at = now() - interval '25 minutes', activity_background = false,
		activity_kinds = '', activity_next_reminder_at = null where issue = $1`, issue); err != nil {
		t.Fatalf("backdate the pod: %v", err)
	}
}

func (r *idleRig) drain(t *testing.T) {
	t.Helper()
	for range 6 {
		if err := r.runner.RunOnce(context.Background()); err != nil {
			t.Fatalf("run the outbox: %v", err)
		}
	}
}

type idleRigRow struct {
	id      int64
	version string
	label   string
}

func (r *idleRig) outboxRows(t *testing.T) []idleRigRow {
	t.Helper()
	found, err := r.pool.Query(context.Background(), `select id, xmin::text, kind, coalesce(payload->>'op', '')
		from outbox where issue = $1 order by id`, r.issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	defer found.Close()
	var rows []idleRigRow
	for found.Next() {
		var row idleRigRow
		var op string
		if err := found.Scan(&row.id, &row.version, &row.label, &op); err != nil {
			t.Fatal(err)
		}
		if op != "" {
			row.label += ":" + op
		}
		rows = append(rows, row)
	}
	if err := found.Err(); err != nil {
		t.Fatal(err)
	}
	return rows
}

func (r *idleRig) rows(t *testing.T) []string {
	t.Helper()
	var kinds []string
	for _, row := range r.outboxRows(t) {
		kinds = append(kinds, row.label)
	}
	return kinds
}

func (r *idleRig) queuedBy(t *testing.T, act func()) []string {
	t.Helper()
	seeded := map[int64]string{}
	for _, row := range r.outboxRows(t) {
		seeded[row.id] = row.version
	}
	act()
	var queued []string
	for _, row := range r.outboxRows(t) {
		if version, ok := seeded[row.id]; !ok || version != row.version {
			queued = append(queued, row.label)
		}
	}
	return queued
}

func (r *idleRig) boundary(t *testing.T) int64 {
	t.Helper()
	var boundary int64
	if err := r.pool.QueryRow(context.Background(), `select boundary_row from issue_releases where issue = $1`,
		r.issue.Key).Scan(&boundary); err != nil {
		t.Fatalf("read the release's boundary: %v", err)
	}
	return boundary
}

func (r *idleRig) outboxID(t *testing.T) int64 {
	t.Helper()
	var id int64
	if err := r.pool.QueryRow(context.Background(), `select nextval(pg_get_serial_sequence('outbox', 'id'))`).Scan(&id); err != nil {
		t.Fatalf("take an outbox id: %v", err)
	}
	return id
}

func (r *idleRig) marked(t *testing.T) bool {
	t.Helper()
	var marked bool
	if err := r.pool.QueryRow(context.Background(), `select exists (select 1 from issue_releases where issue = $1)`,
		r.issue.Key).Scan(&marked); err != nil {
		t.Fatal(err)
	}
	return marked
}

func (r *idleRig) declined(t *testing.T) bool {
	t.Helper()
	var declined bool
	if err := r.pool.QueryRow(context.Background(), `select exists (select 1 from idle_release_declines where issue = $1)`,
		r.issue.Key).Scan(&declined); err != nil {
		t.Fatalf("read the declined release: %v", err)
	}
	return declined
}

func (r *idleRig) releasedArchitect(t *testing.T) *supervise.Machine {
	t.Helper()
	return r.releasedRole(t, claim.RoleArchitect)
}

func (r *idleRig) releasedRole(t *testing.T, role claim.Role) *supervise.Machine {
	t.Helper()
	ctx := context.Background()
	token := mustClaimToken(t, r.issue.Key, role)
	stored := supervise.Claim{Token: token, Project: "legion", Tree: r.issue.Tree, Issue: r.issue.Key,
		Role: role, TreeEpoch: 1, Generation: 1, ServingGeneration: 1,
		State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByReleased,
		Session: "ses-" + string(role), SessionFile: "/tmp/" + string(role) + ".jsonl", PluginContract: api.DaemonAPIVersion()}
	if err := r.st.PutClaim(ctx, stored); err != nil {
		t.Fatalf("seed the %s an earlier release left released: %v", role, err)
	}
	if _, err := r.sup.restore(ctx, []supervise.Claim{stored}); err != nil {
		t.Fatalf("restore the released %s: %v", role, err)
	}
	if _, err := r.pool.Exec(ctx, `update claims set updated_at = now() - interval '30 minutes'
		where token = $1`, string(token)); err != nil {
		t.Fatalf("backdate the released %s: %v", role, err)
	}
	machine, ok := r.sup.Machine(token)
	if !ok {
		t.Fatalf("no machine for %s", token)
	}
	if got := machine.Claim(); !got.Released() {
		t.Fatalf("the restored %s = %s by %s, want it released", role, got.State, got.SuspendedBy)
	}
	return machine
}

func TestARecordedReleaseTellsAHeldWakeThatTheReleaseTookItsPod(t *testing.T) {
	t.Parallel()
	rig := newIdleRig(t)
	ctx := context.Background()
	rig.w.releaseIdlePod(ctx, rig.issue.Key)
	holdTeardownBack(t, rig)
	rig.drain(t)
	if got := rig.machine.Claim(); !got.Released() || !rig.marked(t) {
		t.Fatalf("the claim = %s by %s and the mark stands = %t, want it released under a release still running",
			got.State, got.SuspendedBy, rig.marked(t))
	}
	pause := openLegionPause(t, rig.pool, time.Now().UTC())

	if taken, err := rig.st.TakePodWake(ctx, "legion", rig.issue.Key, rig.token, claim.RoleImplementer, pods.WakeChecks, time.Now().UTC(), 0); err != nil || !taken {
		t.Fatalf("take the settlement's wake = %t, %v; want it taken", taken, err)
	}
	const detail = "head1 failed build"
	wake, err := record.NewOutboxRow(rig.issue.Key, record.SuperviseRequest{Op: "start", Tree: rig.issue.Tree,
		Role: claim.RoleImplementer, Generation: 1, Task: workflow.WakeTask(pods.WakeChecks, detail, workflow.StoppedByPause),
		WakeKind: pods.WakeChecks, WakeDetail: detail, Pause: pause}, time.Now().UTC())
	if err != nil {
		t.Fatalf("encode the wake's start: %v", err)
	}
	if _, err := rig.pool.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
		values ($1, $2, $3, 0, now(), '', '')`, string(wake.Kind), rig.issue.Key, string(wake.Payload)); err != nil {
		t.Fatalf("queue the wake's start: %v", err)
	}

	var teardown record.OutboxRow
	if err := rig.pool.QueryRow(ctx, `select id, kind, issue, payload from outbox where issue = $1 and kind = 'issue_release'`,
		rig.issue.Key).Scan(&teardown.ID, &teardown.Kind, &teardown.Issue, &teardown.Payload); err != nil {
		t.Fatalf("read the teardown row: %v", err)
	}
	if err := rig.runner.execute(ctx, teardown); err != nil {
		t.Fatalf("run the teardown: %v", err)
	}
	if records := rig.records(t); rig.marked(t) || len(records.Releases) != 1 {
		t.Fatalf("the mark stands = %t and the releases = %+v, want the release finished and recorded once", rig.marked(t), records.Releases)
	}

	starts := startRequestsOf(t, rig.pool, rig.issue.Key)
	want := workflow.WakeTask(pods.WakeChecks, detail, workflow.StoppedByRelease)
	if len(starts) != 1 || starts[0].Role != claim.RoleImplementer || starts[0].Task != want ||
		starts[0].WakeKind != pods.WakeChecks || starts[0].Pause != pause {
		t.Fatalf("queued starts = %+v, want the held wake's one start of the implementer, of the %s wake held by pause %d, with the task %q: the release took the pod",
			starts, pods.WakeChecks, pause, want)
	}
	if _, held, open, err := rig.st.OpenPodResume(ctx, "legion", rig.issue.Key, rig.token); err != nil || !open || held != pause {
		t.Fatalf("the implementer's open resume = pause %d, open %t, %v; want the held wake, held by pause %d", held, open, err, pause)
	}
	if resumes := rig.records(t).Resumes; len(resumes) != 1 || resumes[0].Release != 0 || resumes[0].Pause != pause {
		t.Fatalf("resumes = %+v, want the held wake's one resume, paired with no release and held by pause %d", resumes, pause)
	}
}

func TestABoundaryWhoseClaimRunsNothingStillAnswersADeliveryAroundTheMark(t *testing.T) {
	t.Parallel()
	rig := newIdleRig(t)
	ctx := context.Background()
	below := rig.outboxID(t)
	rig.w.releaseIdlePod(ctx, rig.issue.Key)
	if boundary := rig.boundary(t); below >= boundary {
		t.Fatalf("control: the start's id %d is not below the release's boundary %d", below, boundary)
	}
	if _, err := rig.pool.Exec(ctx, `insert into outbox (id, kind, issue, payload, attempts, next_at, last_error)
		values ($1, 'supervise', $2, '{"op":"start","tree":"LEGION-208","role":"tester","generation":1}', 0, now() + interval '1 hour', '')`,
		below, rig.issue.Key); err != nil {
		t.Fatal(err)
	}
	if err := rig.machine.Handle(ctx, supervise.RequestStop{Claim: rig.token, By: supervise.SuspendedByOperator}); err != nil {
		t.Fatalf("retire the claim the boundary stops: %v", err)
	}

	rig.drain(t)

	if _, suspended := rig.rt.reads(); suspended != 0 {
		t.Fatalf("Sandbox teardowns = %d, want none: the pod is the one that answers the queued start", suspended)
	}
	if rig.declined(t) {
		t.Fatal("the cancelled release recorded a decline: only its workspace check declines")
	}
	if rig.marked(t) {
		t.Fatal("the cancelled release left its mark behind")
	}
	records := rig.records(t)
	if len(records.Releases) != 0 {
		t.Fatalf("releases recorded = %+v, want none: the release was cancelled at its boundary", records.Releases)
	}
	if len(records.Holds) != 1 || records.Holds[0].Reason != workflow.IdleHoldOvertaken.String() {
		t.Fatalf("holds = %+v, want the one %s", records.Holds, workflow.IdleHoldOvertaken)
	}
}

func TestAReleaseArmsNoBackstopForARoleAWakeIsBringingBack(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		woken     bool
		backstops int
	}{
		{name: "no wake during the release", backstops: 1},
		{name: "a wake after the release recorded the role", woken: true, backstops: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newIdleRig(t)
			ctx := context.Background()
			rig.runner.backstop = time.Hour
			rig.w.releaseIdlePod(ctx, rig.issue.Key)
			holdTeardownBack(t, rig)
			rig.drain(t)
			if got := rig.machine.Claim(); !got.Released() || !rig.marked(t) {
				t.Fatalf("the claim = %s by %s and the mark stands = %t, want it released under a release still running",
					got.State, got.SuspendedBy, rig.marked(t))
			}
			if tc.woken {
				if taken, err := rig.st.TakePodWake(ctx, "legion", rig.issue.Key, rig.token, claim.RoleImplementer,
					pods.WakeAgentMessage, time.Now().UTC(), 0); err != nil || !taken {
					t.Fatalf("take the wake after the record = %t, %v; want it taken", taken, err)
				}
			}
			if _, err := rig.pool.Exec(ctx, `update outbox set next_at = now() where issue = $1 and kind = 'issue_release'`,
				rig.issue.Key); err != nil {
				t.Fatalf("let the teardown run: %v", err)
			}
			rig.drain(t)
			if records := rig.records(t); rig.marked(t) || len(records.Releases) != 1 {
				t.Fatalf("the mark stands = %t and the releases = %+v, want the release finished and recorded once", rig.marked(t), records.Releases)
			}
			var open int
			if err := rig.pool.QueryRow(ctx, `select count(*) from pod_wake_backstops where issue = $1 and role = 'implementer' and not fired`,
				rig.issue.Key).Scan(&open); err != nil {
				t.Fatalf("count the implementer's open backstops: %v", err)
			}
			if open != tc.backstops {
				t.Fatalf("the implementer's open backstops = %d, want %d", open, tc.backstops)
			}
		})
	}
}

func TestAnIdleIssuesPodIsReleasedWithItsClaimsKeepingTheirPhaseAndTask(t *testing.T) {
	t.Parallel()
	rig := newIdleRig(t)
	ctx := context.Background()

	queued := rig.queuedBy(t, func() { rig.w.releaseIdlePods(ctx) })
	if want := []string{"issue_bundle", "supervise:release", "issue_release"}; !slices.Equal(queued, want) {
		t.Fatalf("queued rows = %v, want the workspace check, then the role stop, then the teardown", queued)
	}
	if !rig.marked(t) {
		t.Fatal("the release left no mark")
	}

	rig.drain(t)

	got := rig.machine.Claim()
	if got.State != supervise.StateSuspended || got.SuspendedBy != supervise.SuspendedByReleased {
		t.Fatalf("the released claim = %s by %s, want suspended by released", got.State, got.SuspendedBy)
	}
	if got.Pending == nil || got.Pending.Phase != phase.Implementing || got.Pending.ID != "outbox:7" {
		t.Fatalf("the released claim's task = %+v, want its phase's task kept", got.Pending)
	}
	if got.Generation != 1 || got.ServingGeneration != 1 {
		t.Fatalf("the released claim = %+v, want its place in the phase kept", got)
	}
	var state, by string
	if err := rig.pool.QueryRow(ctx, `select state, suspended_by from claims where token = $1`, string(rig.token)).Scan(&state, &by); err != nil {
		t.Fatal(err)
	}
	if state != "suspended" || by != "released" {
		t.Fatalf("the stored claim = %s by %s, want suspended by released", state, by)
	}
	var tasks int
	if err := rig.pool.QueryRow(ctx, `select count(*) from pending_task_deliveries where claim_token = $1`, string(rig.token)).Scan(&tasks); err != nil {
		t.Fatal(err)
	}
	if tasks != 1 {
		t.Fatalf("stored pending tasks = %d, want the phase's task kept through the release", tasks)
	}

	read, suspended := rig.rt.reads()
	if len(read) != 1 || read[0] != claim.RoleImplementer {
		t.Fatalf("the workspace was read through %v, want the pod's one live role", read)
	}
	if suspended != 1 {
		t.Fatalf("Sandbox teardowns = %d, want one", suspended)
	}
	if asked := rig.rt.teardownsAsked(); !slices.Equal(asked, []string{"ReleaseIssue"}) {
		t.Fatalf("teardowns asked = %v, want the release's alone: the issue stays in the workflow", asked)
	}
	if rig.declined(t) {
		t.Fatal("the release of a clean workspace recorded a decline")
	}
	if rig.marked(t) {
		t.Fatal("the finished release left its mark behind")
	}
	if got := rig.rows(t); len(got) != 0 {
		t.Fatalf("rows left after the release = %v, want none", got)
	}
}

func TestADeliveryThePodIsGivenAroundTheMarkCancelsTheRelease(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		before bool
	}{
		{name: "queued below the release's rows", before: true},
		{name: "queued above them", before: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newIdleRig(t)
			ctx := context.Background()
			below := rig.outboxID(t)
			rig.w.releaseIdlePods(ctx)
			boundary := rig.boundary(t)

			id := below
			if !tc.before {
				id = rig.outboxID(t)
			}
			if (id < boundary) != tc.before {
				t.Fatalf("control: the delivery's id %d against the release's boundary %d is not where the row says", id, boundary)
			}
			if _, err := rig.pool.Exec(ctx, `insert into outbox (id, kind, issue, payload, attempts, next_at, last_error)
				values ($1, 'supervise', $2, '{"op":"start","tree":"LEGION-208","role":"tester","generation":1}', 0, now() + interval '1 hour', '')`,
				id, rig.issue.Key); err != nil {
				t.Fatal(err)
			}

			rig.drain(t)

			got := rig.machine.Claim()
			if got.State == supervise.StateSuspended {
				t.Fatalf("the claim = %s by %s, want the cancelled release to have left it running", got.State, got.SuspendedBy)
			}
			if _, suspended := rig.rt.reads(); suspended != 0 {
				t.Fatalf("Sandbox teardowns = %d, want none: the pod goes on", suspended)
			}
			if rig.declined(t) {
				t.Fatal("the cancelled release recorded a decline: only its workspace check declines")
			}
			if rig.marked(t) {
				t.Fatal("the release's mark outlived it")
			}
			holds := rig.records(t).Holds
			if len(holds) != 1 || holds[0].Reason != workflow.IdleHoldOvertaken.String() {
				t.Fatalf("the holds are %+v, want one %s", holds, workflow.IdleHoldOvertaken)
			}
			var left int
			if err := rig.pool.QueryRow(ctx, `select count(*) from outbox where issue = $1
				and payload->>'op' = 'start' and payload->>'role' = 'tester'`, rig.issue.Key).Scan(&left); err != nil {
				t.Fatal(err)
			}
			if left != 1 {
				t.Fatalf("the queued start = %d rows, want it left for its own turn", left)
			}
		})
	}
}

func TestATurnStartedAfterTheMarkCancelsTheRelease(t *testing.T) {
	t.Parallel()
	rig := newIdleRig(t)
	ctx := context.Background()
	rig.w.releaseIdlePods(ctx)
	if _, err := rig.pool.Exec(ctx, `update claims set state = 'working' where issue = $1`, rig.issue.Key); err != nil {
		t.Fatal(err)
	}

	rig.drain(t)

	if got := rig.machine.Claim(); got.State == supervise.StateSuspended {
		t.Fatalf("the claim = %s by %s, want the cancelled release to have left it in its turn", got.State, got.SuspendedBy)
	}
	if _, suspended := rig.rt.reads(); suspended != 0 {
		t.Fatalf("Sandbox teardowns = %d, want none: the pod is in a turn", suspended)
	}
	if rig.declined(t) {
		t.Fatal("the cancelled release recorded a decline: only its workspace check declines")
	}
	if rig.marked(t) {
		t.Fatal("the release's mark outlived it")
	}
}

func TestAWorkspaceCheckThatCannotShowACleanWorkspaceDeclinesTheRelease(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		work     runtime.WorkspaceWork
		err      error
		reason   string
		hold     workflow.IdleHold
		messages int
	}{
		{name: "the read failed", err: errors.New("the launcher answered nothing"),
			reason: pods.DeclineWorkspaceUnread, hold: workflow.IdleHoldWorkspaceUnread},
		{name: "the working copy holds a change", work: runtime.WorkspaceWork{Head: "abc", Changed: true},
			reason: pods.DeclineUnpushedWork, hold: workflow.IdleHoldUnpushedWork, messages: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newIdleRig(t)
			ctx := context.Background()
			rig.rt.ScriptWorkspaceWork(rig.issue.Key, tc.work)
			rig.rt.FailWorkspaceWork(rig.issue.Key, tc.err)

			rig.w.releaseIdlePods(ctx)
			rig.drain(t)

			if got := rig.machine.Claim(); got.State == supervise.StateSuspended {
				t.Fatalf("the claim = %s by %s, want it left running in the pod the release kept", got.State, got.SuspendedBy)
			}
			if _, suspended := rig.rt.reads(); suspended != 0 {
				t.Fatalf("Sandbox teardowns = %d, want none", suspended)
			}
			if rig.marked(t) {
				t.Fatal("the declined release left its mark behind")
			}
			var reason string
			if err := rig.pool.QueryRow(ctx, `select reason from idle_release_declines where issue = $1`, rig.issue.Key).Scan(&reason); err != nil || reason != tc.reason {
				t.Fatalf("the recorded decline = %q, %v; want %q", reason, err, tc.reason)
			}
			if holds := rig.records(t).Holds; len(holds) != 1 || holds[0].Reason != tc.hold.String() {
				t.Fatalf("holds = %+v, want the one %s", holds, tc.hold)
			}
			publisher, ok := rig.runner.notices.(*outboxPublisher)
			if !ok {
				t.Fatalf("the rig's publisher is a %T, which records no message", rig.runner.notices)
			}
			if messages := roleMessages(publisher, string(rig.token)); len(messages) != tc.messages {
				t.Fatalf("messages to %s = %q, want %d", rig.token, messages, tc.messages)
			}
		})
	}
}

func TestTheIdleTickDoesNothingWhenReleaseIsOff(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		w    *workflowRuntime
	}{
		{name: "idle_minutes is 0", w: &workflowRuntime{idleStore: &store.Store{}, idleRuntime: &releaseRuntime{}}},
		{name: "no store", w: &workflowRuntime{idlePeriod: time.Minute, idleRuntime: &releaseRuntime{}}},
		{name: "a runtime that reads no issue pod", w: &workflowRuntime{idlePeriod: time.Minute, idleStore: &store.Store{}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			done := make(chan struct{})
			go func() { defer close(done); tc.w.tickIdle(context.Background()) }()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("tickIdle kept running with release off")
			}
		})
	}
}

func TestIdleReleaseRequiresIssueAuthorityBeforeMarking(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, mode string
		want       []string
	}{{"A1", "a1", []string{"issue_bundle", "supervise:release", "issue_release"}}, {"A2", "a2", nil}, {"unknown", "", nil}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newIdleRig(t)
			ctx := t.Context()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/v2/issues/"+rig.issue.Key {
					t.Errorf("unexpected Dispatch read: %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"key":%q,"project":"LEGION","status":"in_progress","labels":["legion"],"mode":%q,"mode_epoch":1,"run_epoch":1,"last_seq":5}`, rig.issue.Key, tc.mode)
			}))
			t.Cleanup(server.Close)
			rig.w.dispatch = dispatch.New(server.URL, 1, nil)
			rows := rig.queuedBy(t, func() { rig.w.releaseIdlePods(ctx) })
			if !slices.Equal(rows, tc.want) || rig.marked(t) != (tc.mode == "a1") {
				t.Fatalf("authority %q queued %v and marked release %t; want %v and a mark only in A1", tc.mode, rows, rig.marked(t), tc.want)
			}
		})
	}
}

func TestIdleA2IssueQueuesNoLegacyRelease(t *testing.T) {
	t.Parallel()
	rig := newIdleRig(t)
	ctx := t.Context()
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := record.PutEngineIssue(ctx, tx, record.EngineIssue{
			IssueKey: rig.issue.Key, Project: rig.issue.Project, Status: rig.issue.Status,
			Mode: "a2", ModeEpoch: 1, RunEpoch: 1, Revision: 4, AppliedEventSeq: 4,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if rows := rig.queuedBy(t, func() { rig.w.releaseIdlePods(ctx) }); len(rows) != 0 || rig.marked(t) {
		t.Fatalf("legacy idle pass queued %v and marked release %v for an A2 issue", rows, rig.marked(t))
	}
}

func TestUnownedA2IssueQueuesNoLegacyRelease(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"a1", "a2"} {
		t.Run(mode, func(t *testing.T) {
			rig := newIdleRig(t)
			rig.stoppedImplementer(t, false)
			recordIdleRigMode(t, rig, mode)
			queued := rig.queuedBy(t, func() { rig.w.releaseUnownedPods(t.Context()) })
			var want []string
			if mode == "a1" {
				want = []string{"issue_bundle", "issue_release"}
			}
			if !slices.Equal(queued, want) || rig.marked(t) != (mode == "a1") {
				t.Fatalf("unowned pod in %s queued %v and marked release %t, want %v", mode, queued, rig.marked(t), want)
			}
		})
	}
}

func TestQueuedIdleReleaseDoesNotActAfterA2Ownership(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"a1", "a2"} {
		t.Run(mode, func(t *testing.T) {
			rig := newIdleRig(t)
			ctx := t.Context()
			rig.w.releaseIdlePods(ctx)
			rows := slices.DeleteFunc(rig.outboxRows(t), func(row idleRigRow) bool { return row.label == "role_holders_publish" })
			var kinds []string
			for _, row := range rows {
				kinds = append(kinds, row.label)
			}
			if !slices.Equal(kinds, []string{"issue_bundle", "supervise:release", "issue_release"}) {
				t.Fatalf("queued legacy release rows = %v, want workspace check, role stop and teardown", kinds)
			}

			recordIdleRigMode(t, rig, mode)
			want := store.ReleaseActs
			if mode == "a2" {
				want = store.ReleaseCancel
			}
			check, err := rig.st.IssueReleaseCheck(ctx, "legion", rig.issue.Key, rows[0].id)
			if err != nil || check.Act != want {
				t.Errorf("queued workspace check in %s = %s (%v), want %s", mode, check.Act, err, want)
			}
			stop, err := rig.st.IssueReleaseStop(ctx, "legion", rig.issue.Key, rows[1].id)
			if err != nil || stop.Act != want {
				t.Errorf("queued role stop in %s = %s (%v), want %s", mode, stop.Act, err, want)
			}

			rig.drain(t)
			reads, deleted := rig.rt.reads()
			wantCalls, wantState := 1, supervise.StateSuspended
			if mode == "a2" {
				wantCalls, wantState = 0, supervise.StateIdle
			}
			if len(reads) != wantCalls || deleted != wantCalls || rig.machine.Claim().State != wantState {
				t.Fatalf("release in %s read %v, tore down %d pods and left claim %s, want %d reads/teardowns and %s",
					mode, reads, deleted, rig.machine.Claim().State, wantCalls, wantState)
			}
			if rig.marked(t) || len(rig.rows(t)) != 0 {
				t.Fatalf("release in %s left mark %t and rows %v, want none", mode, rig.marked(t), rig.rows(t))
			}
		})
	}

	t.Run("mode learned at final teardown authorization", func(t *testing.T) {
		rig := newIdleRig(t)
		rig.w.releaseIdlePods(t.Context())
		rig.rt.beforeAuthorize = func() { recordIdleRigMode(t, rig, "a2") }
		rig.drain(t)
		if _, deleted := rig.rt.reads(); deleted != 0 || len(rig.rt.teardownsAsked()) != 1 {
			t.Fatalf("late A2 ownership saw %v and tore down %d pods, want one authorization attempt and no teardown",
				rig.rt.teardownsAsked(), deleted)
		}
		if rig.marked(t) {
			t.Fatal("the refused teardown left its release mark")
		}
	})
}

func recordIdleRigMode(t *testing.T, rig *idleRig, mode string) {
	t.Helper()
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := record.PutEngineIssue(ctx, tx, record.EngineIssue{
			IssueKey: rig.issue.Key, Project: rig.issue.Project, Status: rig.issue.Status,
			Mode: mode, ModeEpoch: 1, RunEpoch: 1, Revision: 4, AppliedEventSeq: 4,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
