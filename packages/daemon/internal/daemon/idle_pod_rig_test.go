package daemon

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/sandbox"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

const releasedPodUID = "pod-being-released"

type releaseRuntime struct {
	*fake.Runtime
	mu                  sync.Mutex
	suspended           int
	refused             int
	teardowns           []string
	sandboxName         string
	sandboxGone         bool
	beforeAuthorize     func()
	failsAfterAuthorize int
	afterPodRead        func()
}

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
	defer r.mu.Unlock()
	if r.sandboxGone {
		return "", false
	}
	return r.sandboxName, true
}

func (r *releaseRuntime) SuspendIssue(ctx context.Context, _, _ string, authorize func(context.Context) (bool, error),
	_ ...func(context.Context, runtime.ActRead) error) error {
	r.mu.Lock()
	r.teardowns = append(r.teardowns, "SuspendIssue")
	hook := r.beforeAuthorize
	r.mu.Unlock()
	if hook != nil {
		hook()
	}
	act, err := authorize(ctx)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !act {
		r.refused++
		return nil
	}
	r.suspended++
	if r.failsAfterAuthorize > 0 {
		r.failsAfterAuthorize--
		return errors.New("the Secrets of the issue's Sandbox could not be deleted")
	}
	return nil
}

var _ runtime.IssueSuspender = (*releaseRuntime)(nil)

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
	return newIdleRigOf(t, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "root", Phase: phase.Implementing,
		Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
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

	rt := &releaseRuntime{Runtime: fake.NewRuntime()}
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
		if _, err := st.PutClaim(ctx, stored); err != nil {
			t.Fatalf("seed the idle implementer: %v", err)
		}
	} else if _, err := st.PutClaimAndDelivery(ctx, stored, pending); err != nil {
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
	if _, err := pool.Exec(ctx, `update claims set updated_at = now() - interval '30 minutes',
		activity_at = now() - interval '25 minutes', activity_background = false,
		activity_kinds = '', activity_next_reminder_at = null where issue = $1`, issue.Key); err != nil {
		t.Fatalf("backdate the pod: %v", err)
	}

	runner := &outbox{
		pool: pool, records: records, project: "legion", dispatchProject: "LEGION", supervisor: sup, trees: st,
		notices: &outboxPublisher{}, dispatch: &roleHoldersDispatch{}, log: quietLogger(),
		now: func() time.Time { return time.Now().Add(time.Minute) }, coreNow: func() time.Time { return time.Now().Add(time.Minute) },
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, tokens: outboxTokens{}, stateDir: t.TempDir(),
		acts: outboxActs{provision: func(_ context.Context, request workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + request.Issue}, nil
		}},
	}
	w := &workflowRuntime{pool: pool, records: records, projectID: "legion", dispatchProject: "LEGION", log: quietLogger(),
		idleStore: st, idleRuntime: rt}
	return &idleRig{pool: pool, st: st, issues: records, runner: runner, sup: sup, rt: rt, w: w,
		issue: issue, token: token, machine: machine}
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

func (r *idleRig) declined(t *testing.T) bool {
	t.Helper()
	var declined bool
	if err := r.pool.QueryRow(context.Background(), `select exists (select 1 from idle_release_declines where issue = $1)`,
		r.issue.Key).Scan(&declined); err != nil {
		t.Fatalf("read the declined release: %v", err)
	}
	return declined
}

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

type idleRigRecords struct {
	Holds []store.PodHold
}

func (r *idleRig) records(t *testing.T) idleRigRecords {
	t.Helper()
	ctx := context.Background()
	var out idleRigRecords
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

const stoppedImplementerFailures = 3

func (r *idleRig) stoppedImplementer(t *testing.T, keepsProcess bool) {
	t.Helper()
	if _, err := r.pool.Exec(context.Background(), `update claims set state = 'failed',
		launch_failures = $2, locator = case when $3 then locator else null end,
		updated_at = now() - interval '30 minutes' where token = $1`,
		string(r.token), stoppedImplementerFailures, keepsProcess); err != nil {
		t.Fatalf("fail the implementer: %v", err)
	}
}

func (r *idleRig) storedClaim(t *testing.T, token claim.Token) supervise.Claim {
	t.Helper()
	c, found, err := r.st.ReadClaim(context.Background(), token)
	if err != nil {
		t.Fatalf("read the stored claims: %v", err)
	}
	if !found {
		t.Fatalf("no stored claim for %s", token)
	}
	return c
}

func (r *idleRig) restarted(t *testing.T) *outbox {
	t.Helper()
	ctx := context.Background()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Runtime, sup.deps.Store, sup.deps.PluginContract = r.rt, r.st, api.DaemonAPIVersion()
	sup.store = r.st
	claims, err := snapshotClaims(ctx, r.st, "legion")
	if err != nil {
		t.Fatalf("read the claims the restarted daemon restores: %v", err)
	}
	if _, err := sup.restore(ctx, claims); err != nil {
		t.Fatalf("restore the claims: %v", err)
	}
	return &outbox{
		pool: r.pool, records: r.issues, project: "legion", dispatchProject: "LEGION", supervisor: sup, trees: r.st,
		notices: &outboxPublisher{}, dispatch: &roleHoldersDispatch{}, log: quietLogger(),
		now:           func() time.Time { return time.Now().Add(time.Minute) },
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return time.Now().Add(time.Minute) },
	}
}
