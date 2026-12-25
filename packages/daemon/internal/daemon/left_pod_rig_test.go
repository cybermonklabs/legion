package daemon

import (
	"context"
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
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func newLeftPodRig(t *testing.T, parked bool) *idleRig {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: "LEGION-208", Title: "root", Phase: phase.Implementing, Generation: 1,
		Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
	parent := root.Key
	child := record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: root.Key, Parent: &parent, Title: "child", Phase: phase.Implementing, Generation: 1,
		Status: "in_progress", Rank: "V", LastDispatchSeq: 1}
	if parked {
		child.Phase, child.Status, child.DispatchStatus = phase.Done, "backlog", "backlog"
	}
	putOutboxIssue(t, pool, records, root)
	putOutboxIssue(t, pool, records, child)
	st := outboxTreeStore(t, pool, root.Key)

	rt := &releaseRuntime{Runtime: fake.NewRuntime()}
	rt.ScriptIssuePod(child.Key, releasedPodUID)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Runtime, sup.deps.Store, sup.deps.PluginContract = rt, st, api.DaemonAPIVersion()
	sup.deps.Clock = &heldClock{}
	sup.store = st

	token := mustClaimToken(t, child.Key, claim.RolePlanner)
	rt.sandboxName = sandbox.SandboxName(token)
	stored := supervise.Claim{Token: token, Project: "legion", Tree: root.Key, Issue: child.Key,
		Role: claim.RolePlanner, TreeEpoch: 1, Generation: 1, ServingGeneration: 1,
		State: supervise.StateIdle, Session: "ses-planner", SessionFile: "/tmp/planner.jsonl",
		PluginContract: api.DaemonAPIVersion()}
	if parked {
		stored.State = supervise.StateQueued
	} else {
		locator, err := rt.Spawn(ctx, runtime.SpawnSpec{Claim: token, Role: claim.RolePlanner})
		if err != nil {
			t.Fatalf("mint a locator: %v", err)
		}
		stored.Locator = &locator
	}
	if _, err := st.PutClaim(ctx, stored); err != nil {
		t.Fatalf("seed the child's planner: %v", err)
	}
	if _, err := sup.restore(ctx, []supervise.Claim{stored}); err != nil {
		t.Fatalf("restore the child's planner: %v", err)
	}
	machine, ok := sup.Machine(token)
	if !ok {
		t.Fatalf("no machine for %s", token)
	}
	runner := &outbox{
		pool: pool, records: records, project: "legion", dispatchProject: "LEGION", supervisor: sup, trees: st,
		notices: &outboxPublisher{}, dispatch: &roleHoldersDispatch{}, log: quietLogger(),
		now:           func() time.Time { return time.Now().Add(time.Minute) },
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return time.Now().Add(time.Minute) },
	}
	w := &workflowRuntime{pool: pool, projectID: "legion", dispatchProject: "LEGION", log: quietLogger()}
	rig := &idleRig{pool: pool, st: st, issues: records, runner: runner, sup: sup, rt: rt, w: w,
		issue: child, token: token, machine: machine}
	quietPod(t, rig)
	return rig
}

func quietPod(t *testing.T, rig *idleRig) {
	t.Helper()
	if _, err := rig.pool.Exec(context.Background(), `update claims set updated_at = now() - interval '30 minutes',
		activity_at = now(), activity_background = false,
		activity_kinds = '', activity_next_reminder_at = null where issue = $1`, rig.issue.Key); err != nil {
		t.Fatalf("leave the pod quiet: %v", err)
	}
}

func parkChild(t *testing.T, rig *idleRig) {
	t.Helper()
	ctx := context.Background()
	parked := rig.issue
	parked.Phase, parked.Status, parked.DispatchStatus = phase.Done, "backlog", "backlog"
	payloads := make([]record.OutboxPayload, 0, len(claim.Roles)+1)
	for _, role := range claim.Roles {
		payloads = append(payloads, record.SuperviseRequest{Op: "end_session", Tree: parked.Tree, Role: role,
			Generation: parked.Generation, Reason: parked.Key + " is backlog"})
	}
	payloads = append(payloads, record.IssueSuspend{Tree: parked.Tree, Generation: parked.Generation, TreeGeneration: 1})
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, rig.issues, parked, phase.Done); err != nil {
			return err
		}
		for _, payload := range payloads {
			if err := rig.issues.Enqueue(ctx, tx, mustOutboxRow(t, parked.Key, payload, time.Now())); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("park %s: %v", parked.Key, err)
	}
	rig.issue = parked
}

func resumeAsOperator(t *testing.T, rig *idleRig) {
	t.Helper()
	ctx := context.Background()
	rig.sup.deps.Conns.(*fake.Conns).Register(rig.token, fake.NewConn())
	if err := rig.machine.Handle(ctx, supervise.RequestSpawn{Claim: rig.token, Exempt: true}); err != nil {
		t.Fatalf("the operator's start of %s: %v", rig.token, err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", rig.machine.Wait)
	generation := rig.machine.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: rig.token, Generation: generation},
		supervise.RequestRegister{Claim: rig.token, Generation: generation, Session: "ses-planner",
			SessionFile: "/tmp/planner.jsonl", PluginContract: api.DaemonAPIVersion()},
		supervise.RequestReady{Claim: rig.token, Generation: generation, Session: "ses-planner"},
	} {
		if err := rig.machine.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T for %s: %v", ev, rig.token, err)
		}
	}
	testwait.Returns(t, "the machine's decisions in flight to end", rig.machine.Wait)
	if got := rig.machine.Claim(); got.State != supervise.StateReady && got.State != supervise.StateIdle {
		t.Fatalf("the planner after the operator's start = %s, want it ready in a pod of its own", got.State)
	}
	rig.rt.mu.Lock()
	rig.rt.sandboxGone = false
	rig.rt.mu.Unlock()
	quietPod(t, rig)
}

func resumeLeftPlannerInPod(t *testing.T, rig *idleRig, pod string) {
	t.Helper()
	rig.rt.ScriptIssuePod(rig.issue.Key, pod)
	rig.rt.ScriptResume(fake.SpawnResult{Locator: *podUpdateLocator(rig.token, rig.issue.Key, pod)})
	resumeAsOperator(t, rig)
	if loc := rig.machine.Claim().Locator; loc == nil || loc.Sandbox == nil || loc.Sandbox.PodUID != pod {
		t.Fatalf("the planner came back at %+v, want it in pod %q", loc, pod)
	}
}

func leftPodGone(rig *idleRig) {
	rig.rt.mu.Lock()
	rig.rt.sandboxGone = true
	rig.rt.mu.Unlock()
	rig.rt.ScriptIssuePod(rig.issue.Key, "")
}

func noRoleRig(t *testing.T, parked bool) (*idleRig, *outboxPublisher) {
	t.Helper()
	ctx := context.Background()
	rig := newLeftPodRig(t, parked)
	publisher := &outboxPublisher{}
	rig.runner.notices = publisher
	if _, err := rig.pool.Exec(ctx, `update claims set state = 'failed', locator = null
		where token = $1`, string(rig.token)); err != nil {
		t.Fatalf("fail the planner: %v", err)
	}
	implementer := supervise.Claim{Token: mustClaimToken(t, rig.issue.Key, claim.RoleImplementer), Project: "legion",
		Tree: rig.issue.Tree, Issue: rig.issue.Key, Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1,
		ServingGeneration: 1, State: supervise.StateQueued,
		Session: "ses-implementer", SessionFile: "/tmp/implementer.jsonl", PluginContract: api.DaemonAPIVersion()}
	if _, err := rig.st.PutClaim(ctx, implementer); err != nil {
		t.Fatalf("seed the child's suspended implementer: %v", err)
	}
	quietPod(t, rig)
	if _, _, err := createPinnedForTest(t, rig.sup, ctx, supervise.Claim{Token: mustClaimToken(t, rig.issue.Tree, claim.RoleArchitect),
		Project: "legion", Tree: rig.issue.Tree, Issue: rig.issue.Tree, Role: claim.RoleArchitect,
		State: supervise.StateWorking}, ""); err != nil {
		t.Fatalf("create the root's architect: %v", err)
	}
	return rig, publisher
}

func queueLeftPodSuspension(t *testing.T, rig *idleRig) {
	t.Helper()
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		return rig.issues.Enqueue(ctx, tx, mustOutboxRow(t, rig.issue.Key,
			record.IssueSuspend{Tree: rig.issue.Tree, Generation: rig.issue.Generation, TreeGeneration: 1}, time.Now()))
	}); err != nil {
		t.Fatalf("queue the suspension of %s's pod: %v", rig.issue.Key, err)
	}
}
