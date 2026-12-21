package daemon

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// releasedPodUID is the uid of the pod the rig's release takes down: the pod of the issue whose
// roles are suspended and whose disk goes with it.
const releasedPodUID = "pod-being-released"

// releaseRuntime is the fake runtime with what the pod pass asks of a Kubernetes one: the read of
// the issue workspace for work origin does not hold, made through a role's shim (the embedded
// fake's WorkspaceWork, which ScriptWorkspaceWork and FailWorkspaceWork set and which answers no
// work for an issue nothing set), and the issue-level teardown that takes the pod down — the
// release's of a pod no claim owns (ReleaseIssue), and the close's of a left pod (SuspendIssue). It
// also answers what the daemon reads of the pod outside the transaction (issuePods): whether the
// runtime still holds the issue's Sandbox. The rest of issuePods, which pod the Sandbox holds and
// whether the runtime keeps the issue's volume, is the embedded fake's.
type releaseRuntime struct {
	*fake.Runtime
	mu        sync.Mutex
	suspended int
	refused   int
	// teardowns are the issue-level teardowns the daemon asked for, by method and in order,
	// whatever the store answered under the pod lock: ReleaseIssue for a release, SuspendIssue
	// for a close. A release that asked the close's teardown would delete a kept volume.
	teardowns []string
	// sandboxName is the name the runtime answers the issue's Sandbox under, as the rig derives
	// it from the issue's claim token (sandbox.SandboxName), and sandboxGone makes it answer that
	// it holds no Sandbox at all — the pod the runtime has already taken down, which a test sets
	// before the pass it wants to read that answer, or before a teardown that should find no
	// Sandbox to release (ReleaseIssue's false).
	sandboxName string
	sandboxGone bool
	// beforeAuthorize runs inside each teardown, before it asks the store: the pod lock is held
	// and the teardown's own read has already answered, which is where production's second
	// answer can differ from its first. A test sets it before the drain.
	beforeAuthorize func()
	// failsAfterAuthorize is how many teardowns the store authorized still fail after they took
	// the pod down, as production's runtime fails when a step after the suspend (the wait for the
	// pod, the delete of the Secrets, the record on the Sandbox) does not go through.
	failsAfterAuthorize int
	// sandboxReached, when set, is sent each issue whose Sandbox a pass reads, and sandboxGate
	// holds that read until the issue's channel closes: a test holds a pass open between two of
	// its issues with them.
	sandboxReached chan string
	sandboxGate    map[string]chan struct{}
	// afterPodRead, when set, runs once each read through the pod's launcher has answered and
	// before its answer reaches the daemon: a test replaces the issue's pod there, as a launch can
	// while a read is in flight.
	afterPodRead func()
	// lacks, when set, names each role the issue's live pod was built without, with that pod's uid
	// (runtime.IssuePodRoles), and lacksWorkingCopy, when set, is the uid of the live pod whose
	// `legion` cannot run `legion working-copy` (runtime.IssuePodWorkingCopy).
	lacks            map[claim.Role]string
	lacksWorkingCopy string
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

func (r *releaseRuntime) PodLacksWorkingCopy(string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lacksWorkingCopy, r.lacksWorkingCopy != ""
}

// PodWorkspaceWork is the embedded fake's read through the pod's launcher, with afterPodRead run
// between the read and its answer.
func (r *releaseRuntime) PodWorkspaceWork(ctx context.Context, issue string, mergedHeads []string) (runtime.WorkspaceWork, error) {
	work, err := r.Runtime.PodWorkspaceWork(ctx, issue, mergedHeads)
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

func (r *releaseRuntime) SuspendIssue(ctx context.Context, _, _ string, authorize func(context.Context) (bool, error)) error {
	_, err := r.teardown(ctx, "SuspendIssue", authorize, nil)
	return err
}

func (r *releaseRuntime) ReleaseIssue(ctx context.Context, _, _ string, authorize func(context.Context) (bool, error),
	writing func(context.Context) error) (bool, error) {
	return r.teardown(ctx, "ReleaseIssue", authorize, writing)
}

// teardown is both teardowns, method naming which: it records the call, runs beforeAuthorize,
// asks the store and counts the pod it took down, or the store's refusal. It answers whether it
// took a Sandbox down: an authorized teardown of a runtime that still holds one (sandboxGone
// false), which calls writing first, as the Kubernetes runtime calls it before its first write.
// A teardown that fails after it took the pod down (failsAfterAuthorize) has called writing too,
// and answers its error.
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

// teardownsAsked is every issue-level teardown the daemon asked for, by method and in order.
func (r *releaseRuntime) teardownsAsked() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.teardowns)
}

// reads is the agents each workspace read of the issue was made through, in order, as each read's
// claim token names its agent (a role's own token names its role), and how many pods the runtime's
// teardown took down.
func (r *releaseRuntime) reads() (read []claim.Role, suspended int) {
	for _, call := range r.CallsOf("WorkspaceWork") {
		agent, _ := call.Token.Slot()
		read = append(read, claim.Role(agent))
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return read, r.suspended
}

// refusals is how many times the runtime asked the store under its pod lock and was refused.
func (r *releaseRuntime) refusals() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.refused
}

// idleRig is an admitted issue whose pod has been quiet past the pod quiet period: one live
// implementer in its own session, idle with the phase's task still pending, on the daemon's
// plugin contract and the configured image, with nothing queued for any role.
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
	return newIdleRigOf(t, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "root", Phase: phase.Implementing,
		Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
}

// newIdleRigOf is the rig over issue, its implementer at the issue's generation and holding the
// implementing phase's task unless the issue waits on its children, with each of above recorded
// before it: where issue is a child, its tree's root. The rig admits issue's tree as admission
// admits one (outboxTreeStore).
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
	// The store of a daemon with a workflow: its claim writes queue the role-holder publication
	// (store.PublishRoleHolders), so the seeded idle implementer leaves one queued row of that
	// kind before any pass, and a test reads what a pass queued with queuedBy.
	st.PublishRoleHolders(nil)

	// The workspace holds nothing that origin does not hold until a test scripts work into it
	// (ScriptWorkspaceWork), so a workspace check lets the release or close go on.
	rt := &releaseRuntime{Runtime: fake.NewRuntime()}
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Runtime, sup.deps.Store, sup.deps.PluginContract = rt, st, api.DaemonAPIVersion()
	// The teardown records the release through the supervisor's store, as the daemon's does.
	sup.store = st

	token := mustClaimToken(t, issue.Key, claim.RoleImplementer)
	locator, err := rt.Spawn(ctx, runtime.SpawnSpec{Claim: token, Role: claim.RoleImplementer})
	if err != nil {
		t.Fatalf("mint a locator: %v", err)
	}
	// The pod's Sandbox is named as the Kubernetes runtime names it, from a role claim of the
	// issue (sandbox.SandboxName, which the runtime's own IssueSandbox answers): the roles of an
	// issue share one Sandbox, so the implementer's token names the pod's.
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
	// The pod last did something half an hour ago, and its session reported five minutes later
	// that it runs no background work with no reminder armed.
	if _, err := pool.Exec(ctx, `update claims set updated_at = now() - interval '30 minutes',
		activity_at = now() - interval '25 minutes', activity_background = false,
		activity_kinds = '', activity_next_reminder_at = null where issue = $1`, issue.Key); err != nil {
		t.Fatalf("backdate the pod: %v", err)
	}

	// The drain runs a minute after whatever a pass queued, so every row of it is due. The
	// Dispatch takes the role-holder publications the claims' writes queue, as a deployment's does,
	// and none of the pod pass's rows calls Dispatch. A start of a claim queued over the session it
	// kept provisions the issue's workspace before it relaunches the claim (outbox's supervise), so
	// the runner has a state directory, tokens, and a provision act that answers a temporary
	// directory.
	runner := &outbox{
		pool: pool, records: records, project: "legion", dispatchProject: "LEGION", supervisor: sup, trees: st,
		notices: &outboxPublisher{}, dispatch: &roleHoldersDispatch{}, log: quietLogger(),
		now: func() time.Time { return time.Now().Add(time.Minute) }, coreNow: func() time.Time { return time.Now().Add(time.Minute) },
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, tokens: outboxTokens{}, stateDir: t.TempDir(),
		acts: outboxActs{provision: func(_ context.Context, request workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + request.Issue}, nil
		}},
	}
	// The rig's issue records carry the Dispatch project key and its claims the claim token's
	// spelling, as a deployment's do, and the two passes read the two: the candidate answer of
	// the rule for a pod no claim owns reads issues.project (dispatchProject), everything else
	// reads the claims' (projectID).
	w := &workflowRuntime{pool: pool, records: records, projectID: "legion", dispatchProject: "LEGION", log: quietLogger(),
		idleStore: st, idleRuntime: rt}
	return &idleRig{pool: pool, st: st, issues: records, runner: runner, sup: sup, rt: rt, w: w,
		issue: issue, token: token, machine: machine}
}

// drain runs the issue's lifecycle lane until it has nothing left to do.
func (r *idleRig) drain(t *testing.T) {
	t.Helper()
	for range 6 {
		if err := r.runner.RunOnce(context.Background()); err != nil {
			t.Fatalf("run the outbox: %v", err)
		}
	}
}

// idleRigRow is one outbox row of the rig's issue: its id, the version of it the table holds
// (xmin, which each insert and each update of the row gives it anew), and its kind with the
// supervise op where it has one.
type idleRigRow struct {
	id      int64
	version string
	label   string
}

// outboxRows is every outbox row of the issue, in id order.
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

// rows is every outbox row of the issue, by kind and the supervise op where it has one: what is
// left, as a drain reads it. What a pass queued is queuedBy's.
func (r *idleRig) rows(t *testing.T) []string {
	t.Helper()
	var kinds []string
	for _, row := range r.outboxRows(t) {
		kinds = append(kinds, row.label)
	}
	return kinds
}

// queuedBy is what act queued: each outbox row of the issue that act inserted or wrote again, in id
// order and named as rows names them. A test that asserts what a pass queued reads this and not
// rows, because the seed queues a row before any pass: the rig's store publishes, so the seeded
// idle implementer's write queues its issue's role-holder publication (store.putClaim). That row
// is true of the state the rig builds, and it is no row of the pass. A row the act wrote again is
// the act's: a second queue of that publication makes the standing row due again rather than add
// one beside it (store.EnqueueRoleHolders), so it adds no id, and only the row's new version shows
// the write.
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

// outboxID is an id the outbox's own sequence hands out, as a row's insert takes it: no row holds
// it and the sequence never hands it out again. One taken before a release is below every row of
// the release, and one taken after is above them.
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

// declined is whether the store records a declined release or close of the issue
// (idle_release_declines), which only a workspace check writes.
func (r *idleRig) declined(t *testing.T) bool {
	t.Helper()
	var declined bool
	if err := r.pool.QueryRow(context.Background(), `select exists (select 1 from idle_release_declines where issue = $1)`,
		r.issue.Key).Scan(&declined); err != nil {
		t.Fatalf("read the declined release: %v", err)
	}
	return declined
}

// queuedArchitect leaves the pod an architect claim whose session the daemon ended (queuedRole).
func (r *idleRig) queuedArchitect(t *testing.T) *supervise.Machine {
	t.Helper()
	return r.queuedRole(t, claim.RoleArchitect)
}

// queuedRole leaves the pod a claim of role whose session the daemon ended, queued with its
// session kept, as quiet as the rest of the pod, and restored into the supervisor the way the
// daemon's boot restores it.
func (r *idleRig) queuedRole(t *testing.T, role claim.Role) *supervise.Machine {
	t.Helper()
	ctx := context.Background()
	token := mustClaimToken(t, r.issue.Key, role)
	stored := supervise.Claim{Token: token, Project: "legion", Tree: r.issue.Tree, Issue: r.issue.Key,
		Role: role, TreeEpoch: 1, Generation: 1, ServingGeneration: 1,
		State:   supervise.StateQueued,
		Session: "ses-" + string(role), SessionFile: "/tmp/" + string(role) + ".jsonl", PluginContract: api.DaemonAPIVersion()}
	if err := r.st.PutClaim(ctx, stored); err != nil {
		t.Fatalf("seed the queued %s: %v", role, err)
	}
	if _, err := r.sup.restore(ctx, []supervise.Claim{stored}); err != nil {
		t.Fatalf("restore the queued %s: %v", role, err)
	}
	if _, err := r.pool.Exec(ctx, `update claims set updated_at = now() - interval '30 minutes'
		where token = $1`, string(token)); err != nil {
		t.Fatalf("backdate the queued %s: %v", role, err)
	}
	machine, ok := r.sup.Machine(token)
	if !ok {
		t.Fatalf("no machine for %s", token)
	}
	if got := machine.Claim(); got.State != supervise.StateQueued {
		t.Fatalf("the restored %s = %s, want it queued", role, got.State)
	}
	return machine
}

// runRow runs the rig issue's one outbox row of kind, and of the supervise op where op is not "",
// as the outbox's lane runs it.
func (r *idleRig) runRow(t *testing.T, kind, op string) {
	t.Helper()
	ctx := context.Background()
	var row record.OutboxRow
	if err := r.pool.QueryRow(ctx, `select id, kind, issue, payload from outbox where issue = $1 and kind = $2
		and ($3 = '' or payload->>'op' = $3)`, r.issue.Key, kind, op).Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
		t.Fatalf("read the %s %s row: %v", kind, op, err)
	}
	if err := r.runner.execute(ctx, row); err != nil {
		t.Fatalf("run the %s %s row: %v", kind, op, err)
	}
}

// idleRigRecords is every release and every hold streak of a pod the rig's project has recorded,
// each in id order.
type idleRigRecords struct {
	Releases []store.PodRelease
	Holds    []store.PodHold
}

func (r *idleRig) records(t *testing.T) idleRigRecords {
	t.Helper()
	ctx := context.Background()
	var out idleRigRecords
	releases, err := r.pool.Query(ctx, `select id, project, issue, generation, at, coalesce(issue_release_id, 0)
		from pod_releases where project = 'legion' order by id`)
	if err != nil {
		t.Fatalf("read the release records: %v", err)
	}
	if out.Releases, err = pgx.CollectRows(releases, func(row pgx.CollectableRow) (store.PodRelease, error) {
		var release store.PodRelease
		err := row.Scan(&release.ID, &release.Project, &release.Issue, &release.Generation, &release.At, &release.Release)
		return release, err
	}); err != nil {
		t.Fatalf("read the release records: %v", err)
	}
	holds, err := r.pool.Query(ctx, `select id, project, issue, reason, detail, first_at, at, passes
		from pod_holds where project = 'legion' order by id`)
	if err != nil {
		t.Fatalf("read the hold records: %v", err)
	}
	if out.Holds, err = pgx.CollectRows(holds, func(row pgx.CollectableRow) (store.PodHold, error) {
		var hold store.PodHold
		err := row.Scan(&hold.ID, &hold.Project, &hold.Issue, &hold.Reason, &hold.Detail, &hold.FirstAt, &hold.At, &hold.Passes)
		return hold, err
	}); err != nil {
		t.Fatalf("read the hold records: %v", err)
	}
	return out
}

// seedStepWorker records token on the actual run of role's step. An ended issue keeps the
// replacement run ended too, so production-check readers still exercise historical ownership.
func seedStepWorker(t *testing.T, pool *store.Pool, issue string, role claim.Role, token claim.Token) {
	t.Helper()
	run := seedEntryRun(t, pool, issue, role, record.RunEntry{Entry: 1}, time.Time{})
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		member, err := records.Issue(ctx, tx, issue)
		if err != nil {
			return err
		}
		worked, err := restartRun(ctx, tx, records, run, token, run.Entry, time.Time{})
		if err != nil {
			return err
		}
		if !record.InWorkflow(*member) {
			_, _, err = records.EndRun(ctx, tx, worked.Ref, "")
		}
		return err
	}); err != nil {
		t.Fatalf("record the working claim: %v", err)
	}
}
