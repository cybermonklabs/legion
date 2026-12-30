package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testrank"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

type issueProvisionTokens struct{}

func (issueProvisionTokens) Token(context.Context, ghrepo.Repository) (string, error) {
	return "fixture-provision-token", nil
}

func TestIssueCloseDeletesTheSandboxAfterARestart(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	pool := isolatedOutboxPool(t)
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
	putOutboxIssue(t, pool, records, issue)
	if _, err := st.OpenTreeLifecycle(ctx, "legion", issue.Tree, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	name := "legion-legion-legion-208"
	api := newIssueSandboxAPI(issueSandbox(name, "sandbox-uid", issue.Tree, issue.Key))
	server := httptest.NewServer(api)
	t.Cleanup(func() { cancel(); server.Close() })
	newSupervisorRuntime := func() (*supervisor, context.CancelFunc) {
		t.Helper()
		runtimeCtx, stopRuntime := context.WithCancel(ctx)
		t.Cleanup(stopRuntime)
		reopened, err := testpg.OpenStore(ctx, pool.Config().ConnString())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(reopened.Close)
		rt, err := sandbox.New(runtimeCtx, sandboxRESTConfig(server.URL), issueSandboxOptions(t, reopened, quietLogger()))
		if err != nil {
			t.Fatal(err)
		}
		sup := newSupervisor(runtimeCtx, nil, "legion", "LEGION", t.TempDir(), quietLogger())
		sup.deps.Runtime = rt
		t.Cleanup(sup.stop)
		return sup, stopRuntime
	}
	sup, stopRuntime := newSupervisorRuntime()
	clock := time.Now()
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour}, quietLogger(), workflowtest.Core)
	newRunner := func(sup *supervisor) *outbox {
		return &outbox{pool: pool, records: records, project: "legion", dispatchProject: "LEGION", supervisor: sup, trees: st,
			dispatch: &outboxDispatch{issue: dispatch.Issue{Key: issue.Key, Status: "done"}}, notices: &outboxPublisher{},
			handlers: []intake.Handler{engine}, log: quietLogger(), now: func() time.Time { return clock },
			owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock },
		}
	}
	runner := newRunner(sup)
	token := claim.Token("legion-legion-legion-208-planner")
	stored := supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, TreeEpoch: 1, Issue: issue.Key, Role: claim.RolePlanner,
		State: supervise.StateLaunching, Generation: 1, Session: "saved-planner", SessionFile: "/legion/sessions/planner.jsonl"}
	if _, err := st.PutClaim(ctx, stored); err != nil {
		t.Fatal(err)
	}
	if _, err := intake.ApplyFact(ctx, pool, "dispatch", "close", intake.DispatchIssue{Key: issue.Key, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.closed", Status: "done", Title: issue.Title, Rank: "U"}, engine); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(time.Second)
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if got := api.mode(name); got != "Running" {
		t.Fatalf("close during launch changed Sandbox to %s", got)
	}
	var pendingStop bool
	if err := pool.QueryRow(ctx, `select exists (select 1 from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'end_session' and payload->>'role' = 'planner')`, issue.Key).Scan(&pendingStop); err != nil || !pendingStop {
		t.Fatalf("close lost the stored launching role's stop before its machine appeared: pending=%t, err=%v", pendingStop, err)
	}
	stopRuntime()
	restarted, _ := newSupervisorRuntime()
	runner = newRunner(restarted)
	stored.State = supervise.StateQueued
	if _, err := st.PutClaim(ctx, stored); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(time.Minute)
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if got := api.mode(name); got != "deleted" {
		t.Fatalf("Sandbox after issue close = %s, want it suspended and then deleted", got)
	}
	if options, deleted := api.deleted(name); !deleted || options.PropagationPolicy == nil || *options.PropagationPolicy != metav1.DeletePropagationForeground {
		t.Fatalf("Sandbox delete = %+v (requested %t), want foreground propagation", options, deleted)
	}
	claims, err := snapshotClaims(ctx, st, "legion")
	if err != nil || len(claims) != 1 || claims[0].Session != "saved-planner" || claims[0].SessionFile != "/legion/sessions/planner.jsonl" {
		t.Fatalf("close lost retained session: %+v, %v", claims, err)
	}
	if live, err := st.TreeLive(ctx, "legion", issue.Tree); err != nil || !live {
		t.Fatalf("close started tree cleanup: live=%t, err=%v", live, err)
	}
	stored.State = supervise.StateQueued
	if _, err := st.PutClaim(ctx, stored); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(2 * time.Hour)
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if got := api.mode(name); got != "deleted" {
		t.Fatalf("Sandbox after linger cleanup = %s, want it still gone", got)
	}
	if live, err := st.TreeLive(ctx, "legion", issue.Tree); err != nil || live {
		t.Fatalf("tree after its linger cleanup is live = %t, %v; want its cleanup confirmed", live, err)
	}
}

func issueSandboxOptions(t *testing.T, st sandbox.Store, log *slog.Logger) sandbox.Options {
	t.Helper()
	return sandbox.Options{
		Namespace: "legion", Project: "legion", DispatchProject: "LEGION", Store: st, Image: "ghcr.io/example/worker@sha256:" + strings.Repeat("a", 64),
		StorageClass: "standard", IssueVolume: resource.MustParse("1Gi"), StreamURL: "tcp://127.0.0.1:13371", Resources: defaultReservations(t),
		SessionStore: ompsessions.Store{Kind: ompsessions.StorePostgres, DSNSecret: "SESSION_DSN"}, Contracts: sandboxContracts(),
		Tools:       sandbox.Tools{GH: "/usr/bin/gh", Git: "/usr/bin/git", JJ: "/usr/bin/jj", Legion: "/opt/legion/bin/legion", AgentSecrets: "/opt/legion/bin/agent-secrets"},
		BootTimeout: time.Second, RegistrationIntervals: 3, BusyBackoff: time.Millisecond, TerminationGrace: time.Second, ProbeInterval: time.Hour,
		SlowCommandTimeout: 5 * time.Minute,
		Tokens:             issueProvisionTokens{}, GitHubBundles: appauth.GitHubBundles(outboxTokens{}, servesLegion, ghrepo.Renames{}, legionInstalled, nil, appauth.RoleApps{}, log),
		ControllerCredential: appauth.ControllerCredential(outboxTokens{}, servesLegion, ghrepo.Renames{}, legionInstalled, nil, log),
		GitHubDirs:           legionDirs, Conns: fake.NewConns(), Log: log,
		RepositoryCache: defaultRepositoryCache(t), CacheRepositories: noRepositories,
	}
}

func issueSandboxRuntime(t *testing.T, api *issueSandboxAPI, st sandbox.Store) *sandbox.Runtime {
	t.Helper()
	url := api.serve(t)
	ctx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	rt, err := sandbox.New(ctx, sandboxRESTConfig(url), issueSandboxOptions(t, st, quietLogger()))
	if err != nil {
		t.Fatal(err)
	}
	return rt
}

type sandboxTeardowns struct {
	*releaseRuntime
	sandboxes *sandbox.Runtime
}

func (r *sandboxTeardowns) SuspendIssue(ctx context.Context, issue, tree string, authorize func(context.Context) (bool, error),
	settle ...func(context.Context, runtime.ActRead) error) error {
	return r.sandboxes.SuspendIssue(ctx, issue, tree, authorize, settle...)
}

func TestACloseDeletesAKeptVolumesSandbox(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	overSandbox := func(t *testing.T, kept bool) (*idleRig, *issueSandboxAPI, string) {
		t.Helper()
		rig := newIdleRig(t)
		name := sandbox.SandboxName(rig.token)
		object := issueSandbox(name, "sandbox-uid", rig.issue.Tree, rig.issue.Key)
		if kept {
			object = keptIssueSandbox(name, "sandbox-uid", rig.issue.Tree, rig.issue.Key, "Running")
		}
		api := newIssueSandboxAPI(object)
		rig.sup.deps.Runtime = &sandboxTeardowns{releaseRuntime: rig.rt, sandboxes: issueSandboxRuntime(t, api, rig.st)}
		return rig, api, name
	}
	served := func(t *testing.T, api *issueSandboxAPI) {
		t.Helper()
		api.requireServed(t)
		api.mu.Lock()
		defer api.mu.Unlock()
		if api.pvcRequests != 0 {
			t.Fatalf("the runtime sent %d PVC requests, want none", api.pvcRequests)
		}
	}
	t.Run("a close deletes a kept volume's Sandbox", func(t *testing.T) {
		rig, api, name := overSandbox(t, true)
		engine := workflow.New(rig.issues, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
			Linger: time.Hour}, quietLogger(), workflowtest.Core)
		rig.runner.handlers = []intake.Handler{engine}
		if _, err := intake.ApplyFact(ctx, rig.pool, "dispatch", "park", intake.DispatchIssue{
			Key: rig.issue.Key, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
			Status: "backlog", Title: rig.issue.Title, Rank: rig.issue.Rank}, engine); err != nil {
			t.Fatal(err)
		}
		rig.drain(t)
		if got := api.mode(name); got != "deleted" {
			t.Fatalf("the kept volume's Sandbox after the close is %s, want it deleted", got)
		}
		if options, deleted := api.deleted(name); !deleted || options.PropagationPolicy == nil || *options.PropagationPolicy != metav1.DeletePropagationForeground {
			t.Fatalf("the kept volume's Sandbox delete = %+v (requested %t), want foreground propagation", options, deleted)
		}
		served(t, api)
	})
}

type issueLaunchSpecs struct{ prompt string }

func (s issueLaunchSpecs) SpawnSpec(context.Context, supervise.Claim) (runtime.SpawnSpec, error) {
	return runtime.SpawnSpec{
		Env:           map[string]string{"JJ_USER": "legion-implement[bot]"},
		Prompt:        runtime.PromptParts{RolePromptPaths: []string{s.prompt}},
		Repository:    ghrepo.MustParse("acme/widgets"),
		DefaultBranch: "main",
	}, nil
}

func TestAChildClosedDoneDeletesItsSandboxWhileItsParentRuns(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t, fenceSetup{rootImplementer: true, children: []fenceChild{
		{status: "testing", at: phase.Testing, role: claim.RolePlanner, uid: "sandbox-uid-done"},
		{status: "in_progress", at: phase.Planning, role: claim.RoleTester, uid: "sandbox-uid-parked"},
	}})
	ctx, pool, api, st, logs := rig.ctx, rig.pool, rig.api, rig.st, rig.logs
	engine, admission := rig.engine, rig.admission
	root, done, parked := rig.root, rig.children[0], rig.children[1]
	rootSandbox, doneSandbox, parkedSandbox := rig.rootSandbox, done.sandbox, parked.sandbox
	architect, planner, tester := rig.architect, done.suspended, parked.suspended
	run, storedClaim, effectsLeft := rig.run, rig.storedClaim, rig.effectsLeft

	if _, err := intake.ApplyFact(ctx, pool, "dispatch", "child-done", intake.DispatchIssue{Key: done.Key, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.closed", Status: "done", Title: done.Title, Parent: root.Key, Rank: "V"}, engine, admission); err != nil {
		t.Fatal(err)
	}
	run("the done child's close")
	if got := api.mode(doneSandbox); got != "deleted" {
		t.Fatalf("done child's Sandbox after its close = %s, want deleted", got)
	}
	options, deleted := api.deleted(doneSandbox)
	if !deleted || options.PropagationPolicy == nil || *options.PropagationPolicy != metav1.DeletePropagationForeground {
		t.Fatalf("done child's Sandbox delete = %+v (requested %t), want foreground propagation", options, deleted)
	}
	if options.Preconditions == nil || options.Preconditions.UID == nil || *options.Preconditions.UID != "sandbox-uid-done" {
		t.Fatalf("done child's Sandbox delete preconditions = %+v, want fenced to uid sandbox-uid-done", options.Preconditions)
	}
	if api.disk(doneSandbox) {
		t.Fatal("the done child's pod's disk survived its Sandbox's foreground delete")
	}
	if got := api.mode(rootSandbox); got != "Running" || !api.disk(rootSandbox) || api.uid(rootSandbox) != "sandbox-uid-root" {
		t.Fatalf("root Sandbox after the child's close = %s (disk %t, uid %s), want the same Sandbox Running with its pod and that pod's disk", got, api.disk(rootSandbox), api.uid(rootSandbox))
	}
	if _, touched := api.deleted(rootSandbox); touched || api.pvcRequests != 0 {
		t.Fatalf("the child's close deleted the root's Sandbox (%t) or sent %d PVC requests, want neither", touched, api.pvcRequests)
	}
	if got := storedClaim(planner.Token); got.State != supervise.StateQueued || got.Session != planner.Session || got.SessionFile != planner.SessionFile || got.Locator != nil {
		t.Fatalf("done child's planner after the close = %+v, want retired with its session, its resume path and no locator", got)
	}
	if got := storedClaim(architect.Token); got.State != supervise.StateWorking || got.Session != "saved-architect" {
		t.Fatalf("root architect after the child's close = %+v, want it working with its session", got)
	}
	if left := effectsLeft(done.Key); left != 0 {
		t.Fatalf("%d supervise/issue_suspend rows of the done child remain, want every one finished", left)
	}
	if live, err := st.TreeLive(ctx, "legion", root.Key); err != nil || !live {
		t.Fatalf("tree live after the child's close = %t, %v; want the tree still live", live, err)
	}
	reportedDelete := slices.ContainsFunc(strings.Split(logs.String(), "\n"), func(line string) bool {
		fields := strings.Fields(line)
		return strings.Contains(line, "deleted") && slices.Contains(fields, "issue="+done.Key) &&
			slices.Contains(fields, "sandbox="+doneSandbox) && slices.Contains(fields, "uid="+string(*options.Preconditions.UID))
	})
	if !reportedDelete {
		t.Fatalf("the close logged no deletion of Sandbox %s for issue %s with UID %s", doneSandbox, done.Key, *options.Preconditions.UID)
	}

	if _, err := intake.ApplyFact(ctx, pool, "dispatch", "child-backlog", intake.DispatchIssue{Key: parked.Key, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "backlog", Title: parked.Title, Parent: root.Key, Rank: "W"}, engine, admission); err != nil {
		t.Fatal(err)
	}
	run("the parked child's move to backlog")
	if got := api.mode(parkedSandbox); got != "deleted" {
		t.Fatalf("parked child's Sandbox = %s, want it suspended and then deleted", got)
	}
	if options, deleted := api.deleted(parkedSandbox); !deleted || options.PropagationPolicy == nil || *options.PropagationPolicy != metav1.DeletePropagationForeground {
		t.Fatalf("parked child's Sandbox delete = %+v (requested %t), want foreground propagation", options, deleted)
	}
	if got := storedClaim(tester.Token); got.State != supervise.StateQueued || got.Session != "saved-tester" || got.SessionFile != "/legion/sessions/tester.jsonl" {
		t.Fatalf("parked child's tester = %+v, want it suspended with its session kept", got)
	}
	if left := effectsLeft(parked.Key); left != 0 {
		t.Fatalf("%d supervise/issue_suspend rows of the parked child remain, want every one finished", left)
	}

	confirmOutboxNeverMerged(t, pool, done.Key)
	started := rig.reopenChildAndStartPlanner(t, done)
	if started.ResumeFile != planner.SessionFile || started.Generation <= planner.Generation {
		t.Fatalf("the re-entered child's planner started generation %d resuming %q, want a new generation resuming %q",
			started.Generation, started.ResumeFile, planner.SessionFile)
	}
	if !slices.Contains(api.created, doneSandbox) {
		t.Fatalf("the re-entered child's start created %v, want a new Sandbox %s", api.created, doneSandbox)
	}
	if uid := api.uid(doneSandbox); uid == "" || uid == "sandbox-uid-done" {
		t.Fatalf("re-entered child's Sandbox uid = %q, want one other than the Sandbox its close deleted", uid)
	}
	env := api.initEnv(doneSandbox)
	if !slices.Contains(env, "PATH") {
		t.Fatalf("the re-entered child's workspace-init environment %v names no PATH; the Running patch wrote no pod template", env)
	}
	if got := storedClaim(planner.Token); got.Session != "saved-planner" || got.SessionFile != planner.SessionFile {
		t.Fatalf("re-entered child's planner = %+v, want the session and resume path it recorded kept", got)
	}
}

func (r *fenceRig) reopenChildAndStartPlanner(t *testing.T, child fenceIssue) shimwire.LauncherStart {
	t.Helper()
	const move = 3
	snapshot := dispatch.WorkflowSnapshot{
		Issue: child.Key, Project: child.Project, Revision: move, Open: true, Status: "todo",
		Parent:    &dispatch.WorkflowTaskReference{Issue: r.root.Key, TaskKey: "default/child"},
		Admission: dispatch.WorkflowAdmission{Eligible: true},
	}
	var readWithSlot bool
	r.admission.UseTaskReader(func(key string) {
		if key == child.Key {
			if err := r.pool.QueryRow(r.ctx, `select exists (select 1 from slots where issue = $1)`, key).Scan(&readWithSlot); err != nil {
				t.Fatal(err)
			}
		}
	})
	r.admission.UseTaskAdmission(func(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
		if key != child.Key {
			return dispatch.WorkflowSnapshot{}, fmt.Errorf("unexpected admission read of %s", key)
		}
		return snapshot, nil
	}, func(string) {})
	applyFact(t, r.pool, "dispatch", "child-todo", intake.DispatchIssue{Key: child.Key, ResolvedRepo: child.Repo,
		Seq: move, Type: "issue.updated", Status: "todo", StatusChanged: true, Title: child.Title, Parent: r.root.Key, Rank: child.Rank}, r.engine, r.admission)
	afterTodo := readIssue(t, r.pool, child.Key)
	if afterTodo == nil || afterTodo.Generation != child.Generation+1 || afterTodo.Phase != phase.Admitted ||
		afterTodo.Status != "todo" || afterTodo.Tree != child.Tree || intake.ParentKey(afterTodo.Parent) != r.root.Key {
		t.Fatalf("child after the proven Todo = %+v, want generation %d awaiting its first phase in tree %s under %s\n%s",
			afterTodo, child.Generation+1, child.Tree, r.root.Key, r.logs)
	}
	pass := func(id string) {
		t.Helper()
		ctx := r.admission.ReadTaskAdmission(r.ctx, []string{child.Key})
		result, err := intake.ApplyFact(ctx, r.pool, "controller", id, intake.ControllerTick{}, r.engine, r.admission)
		if err != nil || result.Refusal != nil {
			t.Fatalf("admit the re-entered child: %+v, %v", result, err)
		}
	}
	pass("rank-reentered-child")
	if err := testrank.DrainAdmission(r.ctx, r.pool, r.admission, r.engine, r.admission); err != nil {
		t.Fatalf("rank the re-entered child: %v", err)
	}
	pass("admit-reentered-child")
	after := readIssue(t, r.pool, child.Key)
	if after == nil || after.Generation != afterTodo.Generation || after.Status != "in_progress" || !readWithSlot ||
		after.Tree != child.Tree || intake.ParentKey(after.Parent) != r.root.Key {
		t.Fatalf("child after admission = %+v, task read with committed slot = %t\n%s", after, readWithSlot, r.logs)
	}
	starts := startRequestsOf(t, r.pool, child.Key)
	want := record.SuperviseRequest{Op: "start", Tree: child.Tree, Role: claim.RoleArchitect, Generation: after.Generation, Readmission: after.Readmitted()}
	if want.Readmission == nil || want.Readmission.Seq != move || !reflect.DeepEqual(starts, []record.SuperviseRequest{want}) {
		t.Fatalf("the re-entered child's queued starts = %+v, want only the architect start for Todo move %d\n%s", starts, move, r.logs)
	}

	board := newReadmitTaskBoard(child.Project)
	board.placement = report.Placement{Workspace: "issue", PlaceKey: child.Key, Repository: child.Repo}
	w := &workflowRuntime{pool: r.pool, bootStore: r.st, dispatch: board, dispatchProject: child.Project,
		projectID: r.runner.project, outbox: r.runner, records: r.runner.records, engine: r.engine, log: r.runner.log, now: time.Now}
	planner := dispatch.WorkflowTask{ID: "planner", Role: "planner", Agent: "planner", Type: "planning"}
	plan := &dispatch.WorkflowPlan{ID: workflow.PlanID(child.Key, after.Generation), Generation: int64(after.Generation),
		Source: record.PlanSourceDefault, Tasks: []dispatch.WorkflowTask{planner}}
	slot := dispatch.WorkflowTaskSlot{ID: planner.ID, Key: liveTaskKey(map[string]any{"id": planner.ID}),
		Role: planner.Role, Ready: true, ReadinessRevision: 1}
	snapshot.Status, snapshot.Plan, snapshot.Tasks = after.Status, plan, []dispatch.WorkflowTaskSlot{slot}
	if err := w.launchSelectedTask(r.ctx, snapshot, slot); err != nil {
		t.Fatalf("take the child's ready planning task: %v", err)
	}
	grants := board.granted()
	if len(grants) != 1 {
		t.Fatalf("the child's ready planning task took %d attempts, want one", len(grants))
	}
	team, err := r.st.TaskTeamRun(r.ctx, child.Key)
	if err != nil || team == "" {
		t.Fatalf("the child's task team = %q, %v", team, err)
	}
	slot.Attempt, slot.TeamRun = grants[0], team
	slot.Ready, slot.LaunchReady = false, true
	slot.ReadinessRevision++
	snapshot.Tasks[0] = slot
	snapshot.Attempts = []dispatch.WorkflowAttempt{{ID: slot.Attempt, Task: planner.ID, TaskKey: slot.Key, TeamRun: team,
		TeamProject: child.Project, PlanID: plan.ID, Current: true, Definition: planner}}

	commands, stopController := r.observePlannerStart(t, child.sandbox)
	err = w.launchSelectedTask(r.ctx, snapshot, slot)
	stopController()
	if err != nil {
		t.Fatalf("launch the child's selected planning task: %v\n%s", err, r.logs)
	}
	select {
	case started := <-commands:
		token := mustClaimToken(t, child.Key, claim.RolePlanner)
		bound, found, err := r.st.LatestTaskLaunch(r.ctx, child.Key, slot.Key, slot.Attempt)
		if err != nil || !found || bound.BindingID == "" || bound.Launch != 1 || bound.Claim != token ||
			bound.TeamRun != team || bound.ProcessGeneration == 0 || bound.ProcessGeneration != started.Generation || started.Claim != string(token) {
			t.Fatalf("planner start of %s generation %d has custody %+v (found %t, error %v)",
				started.Claim, started.Generation, bound, found, err)
		}
		worker := r.storedClaim(token)
		if worker.Locator == nil || worker.Locator.Sandbox == nil || worker.Locator.Sandbox.PodUID != r.api.podUIDOf(child.sandbox) {
			t.Fatalf("planner's launch left no locator in its new Sandbox: %+v", worker)
		}
		return started
	default:
		t.Fatalf("the child's selected planning attempt sent no start to its launcher\n%s", r.logs)
		return shimwire.LauncherStart{}
	}
}

func (r *fenceRig) observePlannerStart(t *testing.T, sandboxName string) (<-chan shimwire.LauncherStart, func()) {
	t.Helper()
	starts := make(chan shimwire.LauncherStart, 1)
	r.api.onPodReady = func(pod, uid string, roles map[string]string) {
		if pod != sandboxName {
			return
		}
		const role = string(claim.RolePlanner)
		hello := shimwire.LauncherHello{Role: role, Sandbox: pod, PodUID: uid, LauncherID: "returning-planner", Token: roles[role]}
		handler, _, refusal := r.runtime.LauncherResolver()(hello)
		if refusal != "" {
			t.Errorf("the planner's launcher could not connect to its new Sandbox: %s", refusal)
			return
		}
		server, peer := net.Pipe()
		done := make(chan struct{})
		t.Cleanup(func() {
			_ = peer.Close()
			_ = server.Close()
			testwait.Receive(t, "the returning planner's launcher to disconnect", done)
		})
		go handler.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
		go func() {
			defer close(done)
			writer := shimwire.NewWriter(peer)
			if err := writer.WriteFrame(shimwire.LauncherState{}); err != nil {
				return
			}
			reader := shimwire.NewReader(bufio.NewReader(peer))
			for {
				line, err := reader.ReadLine()
				if err != nil {
					return
				}
				frame, err := shimwire.Decode(line)
				if err != nil {
					t.Errorf("read the planner's launcher command: %v", err)
					return
				}
				switch command := frame.(type) {
				case shimwire.LauncherRefreshGitHub:
					err = writer.WriteFrame(shimwire.LauncherRefreshGitHubResult{ID: command.ID, OK: true})
				case shimwire.LauncherStart:
					select {
					case starts <- command:
					default:
						t.Error("the planner's launcher received a second start")
						return
					}
					err = writer.WriteFrame(shimwire.LauncherStartResult{ID: command.ID, OK: true, RunningGeneration: command.Generation})
				default:
					t.Errorf("the planner's launcher received %T", frame)
					return
				}
				if err != nil {
					return
				}
			}
		}()
	}
	return starts, r.api.loop(t, r.api.reconcile)
}

type fenceChild struct {
	status string
	at     phase.Phase
	role   claim.Role
	uid    string
}

type fenceSetup struct {
	children        []fenceChild
	rootImplementer bool
}

func oneFenceChild(status string, at phase.Phase, role claim.Role) fenceSetup {
	return fenceSetup{children: []fenceChild{{status: status, at: at, role: role, uid: "sandbox-uid-child"}}}
}

type fenceIssue struct {
	record.Issue
	sandbox   string
	suspended supervise.Claim
}

type fenceRig struct {
	ctx          context.Context
	pool         *store.Pool
	st           *store.Store
	api          *issueSandboxAPI
	runtime      *sandbox.Runtime
	runner       *outbox
	engine       *workflow.Engine
	admission    *admit.Admission
	logs         *syncBuffer
	root         record.Issue
	rootSandbox  string
	architect    supervise.Claim
	children     []fenceIssue
	base         time.Time
	run          func(what string)
	storedClaim  func(token claim.Token) supervise.Claim
	effectsLeft  func(issue string) int
	enqueueStart func(issue string, role claim.Role, due time.Time) int64
}

func newFenceRig(t *testing.T, setup fenceSetup) *fenceRig {
	t.Helper()
	if len(setup.children) == 0 {
		t.Fatal("a fence rig stands on at least one child")
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	pool := isolatedOutboxPool(t)
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	records := record.NewStore()
	root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
	parent := root.Key
	rootSandbox := "legion-legion-" + strings.ToLower(root.Key)
	sandboxes := []map[string]any{issueSandbox(rootSandbox, "sandbox-uid-root", root.Key, root.Key)}
	children := make([]fenceIssue, 0, len(setup.children))
	putOutboxIssue(t, pool, records, root)
	for i, spec := range setup.children {
		key := fmt.Sprintf("LEGION-%d", 209+i)
		child := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: root.Key, Parent: &parent, Title: "child", Phase: spec.at, Generation: 1, Status: spec.status, Rank: string(rune('V' + i)), LastDispatchSeq: 1}
		name := "legion-legion-" + strings.ToLower(key)
		sandboxes = append(sandboxes, issueSandbox(name, spec.uid, root.Key, key))
		children = append(children, fenceIssue{Issue: child, sandbox: name})
		putOutboxIssue(t, pool, records, child)
	}
	approved := 1
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: root.Key, Index: 0, AdmittedAt: time.Now()}); err != nil {
			return err
		}
		return records.PutGate(ctx, tx, record.DesignGate{Issue: root.Key, ArtifactID: "artifact-208", LatestVersion: 1, ApprovedVersion: &approved})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.OpenTreeLifecycle(ctx, "legion", root.Key, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	api := newIssueSandboxAPI(sandboxes...)
	server := httptest.NewServer(api)
	t.Cleanup(func() { cancel(); server.Close() })
	logs := &syncBuffer{}
	logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	runtimeCtx, stopRuntime := context.WithCancel(ctx)
	t.Cleanup(stopRuntime)
	opts := issueSandboxOptions(t, st, logger)
	opts.BootTimeout, opts.TerminationGrace = 300*time.Millisecond, 100*time.Millisecond
	rt, err := sandbox.New(runtimeCtx, sandboxRESTConfig(server.URL), opts)
	if err != nil {
		t.Fatal(err)
	}
	prompt := filepath.Join(t.TempDir(), "role.md")
	if err := os.WriteFile(prompt, []byte("You are the role.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sup := newSupervisor(runtimeCtx, st, "legion", "LEGION", t.TempDir(), logger)
	sup.deps = supervise.Deps{
		Runtime: rt, Conns: fake.NewConns(), Store: st, Specs: issueLaunchSpecs{prompt: prompt}, Clock: stillClock{}, Log: logger,
		Limits:         supervise.Limits{LaunchFailures: 1, PromptFailures: 2, PromptRetires: 2},
		Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract: 24,
		RefreshGate:    supervise.NewRefreshGate(0),
	}
	t.Cleanup(sup.stop)
	architect := supervise.Claim{Token: "legion-legion-legion-208-architect", Project: "legion", Tree: root.Key, TreeEpoch: 1, Issue: root.Key, Role: claim.RoleArchitect,
		State: supervise.StateWorking, Generation: 1, Session: "saved-architect", SessionFile: "/legion/sessions/architect.jsonl"}
	seeded := []supervise.Claim{architect}
	if setup.rootImplementer {
		seeded = append(seeded, supervise.Claim{Token: "legion-legion-legion-208-implementer", Project: "legion", Tree: root.Key, TreeEpoch: 1, Issue: root.Key, Role: claim.RoleImplementer,
			State: supervise.StateWorking, Generation: 1, Session: "saved-implementer", SessionFile: "/legion/sessions/implementer.jsonl",
			Pending: &supervise.Delivery{ID: "outbox:1", Task: "Continue root. Issue: LEGION-208. Phase: implementing.", Generation: 1,
				Phase: phase.Implementing, QueuedAt: time.Now(), DeliveredAt: time.Now(), ConfirmedAt: time.Now()}})
	}
	stopped := make([]supervise.Claim, 0, len(setup.children))
	for i, spec := range setup.children {
		child := children[i].Issue
		stopped = append(stopped, supervise.Claim{Token: mustClaimToken(t, child.Key, spec.role), Project: "legion", Tree: root.Key, TreeEpoch: 1, Issue: child.Key, Role: spec.role,
			State: supervise.StateQueued, Generation: 1, Session: "saved-" + string(spec.role), SessionFile: "/legion/sessions/" + string(spec.role) + ".jsonl"})
		children[i].suspended = stopped[i]
	}
	for _, c := range append(seeded, stopped...) {
		if _, err := st.PutClaim(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := sup.restore(ctx, stopped); err != nil {
		t.Fatal(err)
	}
	base := time.Now()
	clock := base
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour}, logger, workflowtest.Core)
	admission := admit.New(records, engine, 2, "LEGION", logger)
	runner := &outbox{pool: pool, records: records, project: "legion", dispatchProject: "LEGION", supervisor: sup, trees: st, tokens: outboxTokens{},
		stateDir: t.TempDir(), githubAPI: newBranchGitHub(t, nil, branchExists).url,
		dispatch: &outboxDispatch{issue: dispatch.Issue{Key: children[0].Key, Status: "todo"}}, notices: &outboxPublisher{},
		handlers: []intake.Handler{engine, admission}, log: logger, now: func() time.Time { return clock },
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock },
	}
	rig := &fenceRig{ctx: ctx, pool: pool, st: st, api: api, runtime: rt, runner: runner, engine: engine, admission: admission, logs: logs,
		root: root, rootSandbox: rootSandbox, architect: architect, children: children, base: base}
	rig.run = func(what string) {
		t.Helper()
		clock = clock.Add(2 * time.Second)
		if now := time.Now(); clock.Before(now) {
			clock = now
		}
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	rig.storedClaim = func(token claim.Token) supervise.Claim {
		t.Helper()
		c, found, err := st.ReadClaim(ctx, token)
		if err != nil {
			t.Fatal(err)
		}
		if !found {
			t.Fatalf("no stored claim %s", token)
		}
		return c
	}
	rig.effectsLeft = func(issue string) int {
		t.Helper()
		var left int
		if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind in ('supervise', 'issue_suspend')`, issue).Scan(&left); err != nil {
			t.Fatal(err)
		}
		return left
	}
	rig.enqueueStart = func(issue string, role claim.Role, due time.Time) int64 {
		t.Helper()
		row := mustOutboxRow(t, issue, record.SuperviseRequest{Op: "start", Tree: root.Key, Role: role, Generation: 1}, due)
		var id int64
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			id, err = records.EnqueueID(ctx, tx, row)
			return err
		}); err != nil {
			t.Fatalf("enqueue the %s's start: %v", role, err)
		}
		return id
	}
	return rig
}

func TestAStartThatOutlivesItsIssuesDepartureStartsNothing(t *testing.T) {
	t.Parallel()
	departed := func(t *testing.T, rig *fenceRig, child fenceIssue, start int64) {
		t.Helper()
		if slices.Contains(rig.api.created, child.sandbox) {
			t.Fatalf("the start of the departed issue created %v, want no Sandbox %s built again", rig.api.created, child.sandbox)
		}
		got := rig.storedClaim(child.suspended.Token)
		if got.LastStartRow != 0 {
			t.Fatalf("the departed issue's planner records start row %d, want start row %d declined before it was recorded", got.LastStartRow, start)
		}
		if !got.RunsNothing() || got.Locator != nil {
			t.Fatalf("the departed issue's planner = %s with locator %+v, want a claim that runs nothing and holds no process", got.State, got.Locator)
		}
		options, deleted := rig.api.deleted(child.sandbox)
		if mode := rig.api.mode(child.sandbox); mode != "deleted" || !deleted || options.PropagationPolicy == nil || *options.PropagationPolicy != metav1.DeletePropagationForeground {
			t.Fatalf("the departed issue's Sandbox = %s, delete %+v (requested %t), want it deleted with foreground propagation", mode, options, deleted)
		}
		if options.Preconditions == nil || options.Preconditions.UID == nil || *options.Preconditions.UID != "sandbox-uid-child" {
			t.Fatalf("the departed issue's Sandbox delete preconditions = %+v, want fenced to uid sandbox-uid-child", options.Preconditions)
		}
		if left := rig.effectsLeft(child.Key); left != 0 {
			t.Fatalf("%d supervise/issue_suspend rows of the departed issue remain, want the start finished and no suspension left to delete its Sandbox a second time", left)
		}
	}

	t.Run("a start queued before the close runs after it", func(t *testing.T) {
		rig := newFenceRig(t, oneFenceChild("testing", phase.Testing, claim.RolePlanner))
		child := rig.children[0]
		start := rig.enqueueStart(child.Key, claim.RolePlanner, rig.base.Add(time.Second))
		if _, err := intake.ApplyFact(rig.ctx, rig.pool, "dispatch", "child-done", intake.DispatchIssue{Key: child.Key, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.closed", Status: "done", Title: child.Title, Parent: "LEGION-208", Rank: "V"}, rig.engine, rig.admission); err != nil {
			t.Fatal(err)
		}
		rig.run("the child's close, with a start queued before it")
		departed(t, rig, child, start)
		if got := rig.storedClaim(child.suspended.Token); got.State != supervise.StateQueued {
			t.Fatalf("the closed issue's planner = %s, want it left retired as its close retired it", got.State)
		}
	})

	t.Run("a start queued after the close waits behind it", func(t *testing.T) {
		rig := newFenceRig(t, oneFenceChild("testing", phase.Testing, claim.RolePlanner))
		child := rig.children[0]
		if _, err := intake.ApplyFact(rig.ctx, rig.pool, "dispatch", "child-done", intake.DispatchIssue{Key: child.Key, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.closed", Status: "done", Title: child.Title, Parent: "LEGION-208", Rank: "V"}, rig.engine, rig.admission); err != nil {
			t.Fatal(err)
		}
		start := rig.enqueueStart(child.Key, claim.RolePlanner, rig.base.Add(time.Second))
		rig.run("the child's close, with a start queued after it")
		departed(t, rig, child, start)
		if got := rig.storedClaim(child.suspended.Token); got.State != supervise.StateQueued {
			t.Fatalf("the closed issue's planner = %s, want it left retired as its close retired it", got.State)
		}
	})

	t.Run("a start queued before the park runs after it", func(t *testing.T) {
		rig := newFenceRig(t, oneFenceChild("in_progress", phase.Planning, claim.RolePlanner))
		child := rig.children[0]
		start := rig.enqueueStart(child.Key, claim.RolePlanner, rig.base.Add(time.Second))
		if _, err := intake.ApplyFact(rig.ctx, rig.pool, "dispatch", "child-backlog", intake.DispatchIssue{Key: child.Key, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "backlog", Title: child.Title, Parent: "LEGION-208", Rank: "V"}, rig.engine, rig.admission); err != nil {
			t.Fatal(err)
		}
		rig.run("the child's park, with a start queued before it")
		departed(t, rig, child, start)
		if got := rig.storedClaim(child.suspended.Token); got.State != supervise.StateQueued || got.Session != "saved-planner" || got.SessionFile != "/legion/sessions/planner.jsonl" {
			t.Fatalf("the parked issue's planner = %+v, want it left suspended with its session kept", got)
		}
	})

	for _, status := range []string{"triage", "icebox", "backlog", "done"} {
		t.Run("a start of an issue at "+status, func(t *testing.T) {
			if !record.OutOfWorkflow(status) {
				t.Fatalf("%s no longer takes an issue out of the workflow; this table reads the rule the fence is held to", status)
			}
			rig := newFenceRig(t, oneFenceChild(status, phase.Planning, claim.RolePlanner))
			child := rig.children[0]
			start := rig.enqueueStart(child.Key, claim.RolePlanner, rig.base)
			rig.run("the start of the issue at " + status)
			if slices.Contains(rig.api.created, child.sandbox) {
				t.Fatalf("the start of the issue at %s created %v, want no Sandbox built behind it", status, rig.api.created)
			}
			got := rig.storedClaim(child.suspended.Token)
			if got.LastStartRow != 0 || got.State != supervise.StateQueued || got.Session != "saved-planner" {
				t.Fatalf("the planner of the issue at %s = %s with last start %d and session %q, want start row %d declined and the claim untouched",
					status, got.State, got.LastStartRow, got.Session, start)
			}
			if left := rig.effectsLeft(child.Key); left != 0 {
				t.Fatalf("the start of the issue at %s left %d rows, want it declined and finished", status, left)
			}
		})
	}
	t.Run("a start of an issue the workflow still runs", func(t *testing.T) {
		if record.OutOfWorkflow("testing") {
			t.Fatal("testing now takes an issue out of the workflow; this control reads a status the workflow runs in")
		}
		rig := newFenceRig(t, oneFenceChild("testing", phase.Testing, claim.RolePlanner))
		child := rig.children[0]
		start := rig.enqueueStart(child.Key, claim.RolePlanner, rig.base)
		rig.run("the start of the issue at testing")
		if got := rig.storedClaim(child.suspended.Token); got.LastStartRow != start {
			t.Fatalf("the planner of the issue at testing records start row %d, want start row %d to have reached it", got.LastStartRow, start)
		}
	})
}

func TestAnIssueThatComesBackIsNotStrandedByTheStartFence(t *testing.T) {
	t.Parallel()
	t.Run("a parked child moved back to todo re-enters and starts its first phase", func(t *testing.T) {
		rig := newFenceRig(t, oneFenceChild("in_progress", phase.Implementing, claim.RoleImplementer))
		child := rig.children[0]

		startID := rig.enqueueStart(child.Key, claim.RoleImplementer, rig.base.Add(time.Second))
		if _, err := intake.ApplyFact(rig.ctx, rig.pool, "dispatch", "child-backlog", intake.DispatchIssue{Key: child.Key, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "backlog", Title: child.Title, Parent: rig.root.Key, Rank: "V"}, rig.engine, rig.admission); err != nil {
			t.Fatal(err)
		}
		rig.run("the child's park, with its implementer's start queued behind it")
		if slices.Contains(rig.api.created, child.sandbox) {
			t.Fatalf("the park's drain created %v, want the start of the parked child declined and no pod built behind it", rig.api.created)
		}
		if got := rig.storedClaim(child.suspended.Token); got.LastStartRow != 0 || got.State != supervise.StateQueued || got.SessionFile != child.suspended.SessionFile {
			t.Fatalf("the parked child's implementer = %s with last start %d and session file %q, want start row %d declined and the claim left suspended with its session",
				got.State, got.LastStartRow, got.SessionFile, startID)
		}
		if left := rig.effectsLeft(child.Key); left != 0 {
			t.Fatalf("%d supervise/issue_suspend rows of the parked child remain, want the declined start finished with the park's own", left)
		}

		applyFact(t, rig.pool, "dispatch", "child-todo", intake.DispatchIssue{Key: child.Key, ResolvedRepo: child.Repo, Seq: 3, Type: "issue.updated", Status: "todo", Title: child.Title, Parent: rig.root.Key, Rank: "V"}, rig.engine, rig.admission)
		back := readIssue(t, rig.pool, child.Key)
		if back == nil {
			t.Fatalf("the re-entered child %s is gone from the records", child.Key)
		}
		if back.Generation != child.Generation+1 || back.Phase != phase.Planning || back.Tree != rig.root.Key {
			t.Fatalf("the re-entered child = %s at generation %d in tree %s, want its first phase at generation %d under the tree it was parked in",
				back.Phase, back.Generation, back.Tree, child.Generation+1)
		}
		queued := startRequestsOf(t, rig.pool, child.Key)
		if len(queued) != 2 {
			t.Fatalf("the re-entry queued %d starts, want the child's architect's and the one of the planner's first phase: %+v", len(queued), queued)
		}
		readmission := record.Readmission{Issue: child.Key, Seq: 3}
		if row := queued[0]; !reflect.DeepEqual(row, record.SuperviseRequest{Op: "start", Tree: rig.root.Key, Role: claim.RoleArchitect, Generation: back.Generation,
			Readmission: &readmission}) {
			t.Fatalf("the re-entry's first start = %+v (re-admission %v), want the plain start of the child's own architect at generation %d naming the re-admission %+v",
				row, row.Readmission, back.Generation, readmission)
		}
		if row := queued[1]; row.Role != claim.RolePlanner || row.Generation != back.Generation || row.Phase != phase.Planning || row.ResumeTask {
			t.Fatalf("the re-entry queued %+v, want a start of the planner at %s generation %d carrying no resume of the old run", row, phase.Planning, back.Generation)
		}
		if row := queued[1]; row.Task == "" || row.Entry == 0 {
			t.Fatalf("the re-entry's start = %+v, want it carrying the phase's own task at the entry the transition raised", row)
		}

		stopController := rig.api.runSuspensionOnly(t)
		rig.run("the re-entered child's branch and status")
		rig.run("the re-entered child's planner start")
		stopController()
		if !slices.Contains(rig.api.created, child.sandbox) {
			t.Fatalf("the re-entered child's start created %v, want the Sandbox %s built again: the way back is the way in", rig.api.created, child.sandbox)
		}
		if uid := rig.api.uid(child.sandbox); uid == "" || uid == "sandbox-uid-child" {
			t.Fatalf("the re-entered child's Sandbox uid = %q, want one other than the Sandbox its park deleted", uid)
		}
		if got := rig.storedClaim("legion-legion-legion-209-planner"); got.LastStartRow == 0 || got.SessionFile != "" {
			t.Fatalf("the re-entered child's planner = %+v, want a fresh launch of the new run's first phase", got)
		}
		if got := rig.storedClaim(child.suspended.Token); got.LastStartRow != 0 || got.State != supervise.StateQueued || got.Session != child.suspended.Session {
			t.Fatalf("the re-entered child's implementer = %+v, want the old run's role left suspended with its session and no start recorded against it", got)
		}
	})

	t.Run("a re-admitted tree starts its mid-phase member again", checkReopenedMembers)
}

func checkReopenedMembers(t *testing.T) {
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	clock := time.Now()
	root := record.Issue{Key: "LEGION-308", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-308", Title: "root", Phase: phase.Implementing, Generation: 3, Status: "in_progress", Rank: "U", LastDispatchSeq: 5}
	parent := root.Key
	member := record.Issue{Key: "LEGION-309", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: root.Key, Parent: &parent, Title: "member", Phase: phase.Implementing, Generation: 2, Status: "in_progress", Rank: "V", LastDispatchSeq: 3}
	for _, issue := range []record.Issue{root, member} {
		putOutboxIssue(t, pool, records, issue)
	}
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
		Linger: time.Hour, Clock: func() time.Time { return clock }}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 2, "LEGION", quietLogger())
	trees := outboxTreeStore(t, pool, root.Key)
	onTheClaimsStore(sup, trees, false)
	runner := &outbox{pool: pool, records: records, project: "legion", dispatchProject: "LEGION", supervisor: sup,
		trees: trees, tokens: outboxTokens{}, stateDir: t.TempDir(),
		githubAPI: newBranchGitHub(t, nil, branchExists).url, notices: &outboxPublisher{},
		dispatch: &outboxDispatch{issue: dispatch.Issue{Key: root.Key, Status: "todo"}},
		handlers: []intake.Handler{engine, admission}, log: quietLogger(), now: func() time.Time { return clock },
		acts: outboxActs{
			provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
				return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + member.Key}, nil
			},
		},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock },
	}
	run := func(what string) {
		t.Helper()
		clock = clock.Add(2 * time.Second)
		if now := time.Now(); clock.Before(now) {
			clock = now
		}
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	started := func(issue string, role claim.Role, generation uint64, session string) claim.Token {
		t.Helper()
		tok := mustClaimToken(t, issue, role)
		machine, release, _, err := sup.Create(ctx, supervise.Claim{Token: tok, Project: "legion", Tree: root.Tree, Issue: issue,
			Role: role, State: supervise.StateQueued, Generation: generation})
		if err != nil {
			t.Fatalf("create the %s of %s: %v", role, issue, err)
		}
		defer release()
		if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: tok}); err != nil {
			t.Fatalf("spawn the %s of %s: %v", role, issue, err)
		}
		testwait.Returns(t, "the "+string(role)+"'s machine's decisions in flight to end", machine.Wait)
		if err := machine.Handle(ctx, supervise.RequestRegister{Claim: tok, Generation: machine.Claim().Generation,
			Session: "ses-" + string(role), SessionFile: session}); err != nil {
			t.Fatalf("register the %s of %s: %v", role, issue, err)
		}
		release()
		return tok
	}
	started(root.Key, claim.RoleArchitect, root.Generation, "/tmp/architect.jsonl")
	worker := started(member.Key, claim.RoleImplementer, member.Generation, "/tmp/implementer.jsonl")
	earlier := started(member.Key, claim.RolePlanner, member.Generation, "/tmp/planner.jsonl")

	if _, err := intake.ApplyFact(ctx, pool, "dispatch", "root-backlog", intake.DispatchIssue{Key: root.Key, ResolvedRepo: "acme/widgets", Seq: 6, Type: "issue.updated", Status: "backlog", Title: root.Title, Rank: root.Rank}, engine, admission); err != nil {
		t.Fatal(err)
	}
	run("the root's park")
	if _, err := intake.ApplyFact(ctx, pool, "outbox", "linger:LEGION-308:3", intake.LingerExpired{Issue: root.Key, Generation: root.Generation}, engine, admission); err != nil {
		t.Fatal(err)
	}
	run("the linger's close of the tree")
	for _, tok := range []claim.Token{worker, earlier} {
		machine, found := sup.Machine(tok)
		if !found {
			t.Fatalf("the queued claim %s, of a member whose issue stays in the workflow, has no machine after the linger closed the tree", tok)
		}
		testwait.Returns(t, string(tok)+"'s machine's decisions in flight to end", machine.Wait)
		if held := machine.Claim(); held.State != supervise.StateQueued || held.SessionFile == "" || held.Over {
			t.Fatalf("%s after the linger closed the tree = %s with over %t and session file %q, want it queued, not over, its session kept",
				tok, held.State, held.Over, held.SessionFile)
		}
		stopped, found, err := trees.ClaimOfProject(ctx, "legion", tok)
		if err != nil || !found || stopped.State != supervise.StateQueued || stopped.Over || stopped.SessionFile == "" {
			t.Fatalf("%s after close = %+v, found=%t err=%v; want its stored claim queued, not over, with its session", tok, stopped, found, err)
		}
	}

	applyFact(t, pool, "dispatch", "root-todo", intake.DispatchIssue{Key: root.Key, ResolvedRepo: root.Repo, Seq: 7, Type: "issue.updated", Status: "todo", Title: root.Title, Rank: root.Rank, HandedOver: true}, engine, admission)
	carried := readIssue(t, pool, member.Key)
	if carried == nil {
		t.Fatalf("the member %s is gone from the records after the re-admission", member.Key)
	}
	if carried.Phase != phase.Implementing || carried.Generation != member.Generation {
		t.Fatalf("the member after the re-admission = %s at generation %d, want it still standing where the linger left it", carried.Phase, carried.Generation)
	}
	resume := resumeTaskOf(t, pool, engine, member.Key)
	taskless := map[claim.Role]bool{}
	var owed *record.SuperviseRequest
	for _, row := range startRequestsOf(t, pool, member.Key) {
		wantPhase := phase.Phase("")
		if row.Role == claim.RoleImplementer {
			wantPhase = carried.Phase
		}
		if row.Generation != carried.Generation || row.Phase != wantPhase || row.Tree != root.Tree {
			t.Fatalf("the re-admission queued %+v for the member, want its own run, tree and phase %q: only the step's worker starts phase work", row, wantPhase)
		}
		if row.Role != claim.RoleImplementer {
			taskless[row.Role] = row.Task == "" && !row.NeedsSlot && !row.ResumeTask
			continue
		}
		if owed != nil {
			t.Fatalf("the re-admission queued a second start of the member's implementer, %+v: its start is one row that carries the task", row)
		}
		owed = &row
	}
	if len(taskless) != 1 || !taskless[claim.RolePlanner] {
		t.Fatalf("the re-admission wrote the task-less starts %v of the member, want the planner's alone: it is the only role beside the phase's own that has run", taskless)
	}
	if owed == nil || !implementerStartHolds(owed.Task, resume, claim.IssueBranch(member.Key)) || !owed.ResumeTask || !owed.NeedsSlot {
		t.Fatalf("the member's start row = %+v, want the one StartOrOwe writes: the phase's resume task %q with the implementer's branch preparation, held for the member's slot", owed, resume)
	}

	run("the re-admitted tree's branches and relaunches")
	run("the relaunches left over the branches")
	applyFact(t, pool, "controller", "tick-after-the-readmission", intake.ControllerTick{}, engine, admission)
	run("the member's resume task, once its slot came")
	for _, tc := range []struct {
		token   claim.Token
		session string
	}{{worker, "/tmp/implementer.jsonl"}, {earlier, "/tmp/planner.jsonl"}} {
		machine, found := sup.Machine(tc.token)
		if !found {
			t.Fatalf("re-admission did not restore %s", tc.token)
		}
		testwait.Returns(t, string(tc.token)+"'s machine's decisions in flight to end", machine.Wait)
		resumes := resumesOf(rt, tc.token)
		if len(resumes) != 1 || resumes[0].Spec.ResumeSessionFile != tc.session {
			t.Fatalf("%s came back on %+v, want its kept session %s relaunched exactly once", tc.token, resumes, tc.session)
		}
	}
	machine, _ := sup.Machine(worker)
	testwait.Returns(t, "the implementer's machine's decisions in flight to end", machine.Wait)
	if got := machine.Claim(); got.Pending == nil || !implementerStartHolds(got.Pending.Task, resume, claim.IssueBranch(member.Key)) || got.Pending.Phase != carried.Phase {
		t.Fatalf("the member's implementer holds %+v, want the phase's resume task with its branch preparation, carried by the row that waited for the slot", got.Pending)
	}
	if got, _ := sup.Machine(earlier); got.Claim().Pending != nil {
		t.Fatalf("the member's planner holds %+v, want a role with nothing to do brought back and told nothing", got.Claim().Pending)
	}
	var left int
	if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise'`, member.Key).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Fatalf("%d supervise rows of the re-admitted member remain, want every start of the new run run", left)
	}
}

func startRequestsOf(t *testing.T, pool *store.Pool, issue string) []record.SuperviseRequest {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select payload from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' order by id`, issue)
	if err != nil {
		t.Fatalf("read the start rows of %s: %v", issue, err)
	}
	defer rows.Close()
	var starts []record.SuperviseRequest
	for rows.Next() {
		var payload json.RawMessage
		if err := rows.Scan(&payload); err != nil {
			t.Fatalf("read a start row of %s: %v", issue, err)
		}
		var request record.SuperviseRequest
		if err := json.Unmarshal(payload, &request); err != nil {
			t.Fatalf("decode a start row of %s: %v", issue, err)
		}
		starts = append(starts, request)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the start rows of %s: %v", issue, err)
	}
	return starts
}

func TestAProductionCheckLookStillStartsItsRole(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	root := checkRoot()
	root.LingerUntil = nil
	putOutboxIssue(t, pool, records, root)
	putProductionCheck(t, pool, records, openCheck(root, "a1b2c3d4"))
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	machine, _ := queuedImplementer(t, sup, root)
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), log: quietLogger(), now: time.Now,
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + root.Key}, nil
		}}}

	row := checkStart(t, root, 1)
	if err := runner.execute(ctx, row); err != nil {
		t.Fatalf("check start under a root that does not linger = %v, want the implementer started", err)
	}
	if got := machine.Claim(); got.LastStartRow != row.ID || len(rt.CallsOf("Resume")) != 1 {
		t.Fatalf("implementer after the look's start = %s with last start %d and %d resumes, want it resumed by row %d",
			got.State, got.LastStartRow, len(rt.CallsOf("Resume")), row.ID)
	}
	after := readIssue(t, pool, root.Key)
	if after == nil {
		t.Fatalf("%s is gone from the records after the look's start", root.Key)
	}
	if after.Status != "done" || after.Lingers() {
		t.Fatalf("%s after the look's start = %q lingering until %v, want it left done under a tree that does not linger",
			root.Key, after.Status, after.LingerUntil)
	}
}

func TestAQueuedProductionCheckLookDoesNotStartAfterAnAncestorStop(t *testing.T) {
	t.Parallel()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	root := checkRoot()
	root.Phase, root.Status, root.LingerUntil = phase.Implementing, "in_progress", nil
	putOutboxIssue(t, pool, records, root)
	child := root
	child.Key, child.Parent, child.Phase, child.Status = "LEGION-209", &root.Key, phase.Verifying, "testing"
	putOutboxIssue(t, pool, records, child)
	putProductionCheck(t, pool, records, openCheck(child, "a1b2c3d4"))
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	machine, token := queuedImplementer(t, sup, child)
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup,
		tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), log: quietLogger(), now: time.Now,
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + child.Key}, nil
		}}}
	row := checkStart(t, child, 1)
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps()},
		quietLogger(), workflowtest.Core)
	applyFact(t, pool, "dispatch", "person-stops-parent",
		intake.DispatchIssue{Key: root.Key, Seq: root.LastDispatchSeq + 1, Type: "issue.updated", Status: "backlog",
			PersonActor: "smoke", StatusChanged: true, Title: root.Title, Rank: root.Rank, ResolvedRepo: root.Repo}, engine)
	if got := readIssue(t, pool, child.Key); got.StoppedBy != root.Key || got.Phase != phase.Done {
		t.Fatalf("ancestor stop left %s at %s with stopped_by=%q; want done, stopped by %s", got.Key, got.Phase, got.StoppedBy, root.Key)
	}
	if err := runner.execute(t.Context(), row); err != nil {
		t.Fatalf("a stale look should finish without acting: %v", err)
	}
	if got := machine.Claim(); got.LastStartRow == row.ID || len(rt.CallsOf("Resume")) != 0 {
		t.Fatalf("queued look of stopped %s: last start=%d and %d resumes, want row %d not to start the checker",
			token, got.LastStartRow, len(rt.CallsOf("Resume")), row.ID)
	}
}
