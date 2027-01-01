package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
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
	if !strings.Contains(logs.String(), "deleted the closed issue's Sandbox") {
		t.Fatal("the close logged no line naming the issue's Sandbox")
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
	applyFact(t, pool, "dispatch", "child-todo", asTheIssueWorkerReads(t, pool, intake.DispatchIssue{Key: done.Key, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated", Status: "todo", Title: done.Title, Parent: root.Key, Rank: "V"}), engine, admission)
	admitTheReenteredChild(t, ctx, pool, engine, admission, root.Key, done.Key, 3)
	stopController := api.runSuspensionOnly(t)
	run("the re-entered child's branch and status")
	run("the re-entered child's architect start")
	stopController()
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
	rig := &fenceRig{ctx: ctx, pool: pool, st: st, api: api, engine: engine, admission: admission, logs: logs,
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

		applyFact(t, rig.pool, "dispatch", "child-todo", asTheIssueWorkerReads(t, rig.pool, intake.DispatchIssue{Key: child.Key, ResolvedRepo: child.Repo, Seq: 3, Type: "issue.updated", Status: "todo", Title: child.Title, Parent: rig.root.Key, Rank: "V"}), rig.engine, rig.admission)
		admitTheReenteredChild(t, rig.ctx, rig.pool, rig.engine, rig.admission, rig.root.Key, child.Key, 3)
		startFirstPhaseOf(t, rig.pool, rig.engine, child.Key)
		back := readIssue(t, rig.pool, child.Key)
		if back == nil {
			t.Fatalf("the re-entered child %s is gone from the records", child.Key)
		}
		if back.Generation != child.Generation+1 || back.Phase != phase.Planning || back.Tree != rig.root.Key {
			t.Fatalf("the re-entered child = %s at generation %d in tree %s, want its first phase at generation %d under the tree it was parked in",
				back.Phase, back.Generation, back.Tree, child.Generation+1)
		}
		var planners []record.SuperviseRequest
		for _, row := range startRequestsOf(t, rig.pool, child.Key) {
			if row.Role == claim.RolePlanner {
				planners = append(planners, row)
			}
		}
		if len(planners) != 1 {
			t.Fatalf("the read of the re-entered child's tasks queued %d starts of its planner, want the one of its first phase: %+v", len(planners), planners)
		}
		if row := planners[0]; row.Generation != back.Generation || row.Phase != phase.Planning || row.ResumeTask {
			t.Fatalf("the re-entry queued %+v, want a start of the planner at %s generation %d carrying no resume of the old run", row, phase.Planning, back.Generation)
		}
		if row := planners[0]; row.Task == "" || row.Entry == 0 {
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

	t.Run("a re-admitted member starts after its own todo", checkReopenedMembers)
}

func checkReopenedMembers(t *testing.T) {
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	recordOutboxWrites(t, pool)
	records := record.NewStore()
	clock := &heldClock{at: time.Now()}
	root := record.Issue{Key: "LEGION-308", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-308", Title: "root", Phase: phase.Implementing, Generation: 3, Status: "in_progress", Rank: "U", LastDispatchSeq: 5}
	parent := root.Key
	member := record.Issue{Key: "LEGION-309", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: root.Key, Parent: &parent, Title: "member", Phase: phase.Implementing, Generation: 2, Status: "in_progress", Rank: "V", LastDispatchSeq: 3}
	for _, issue := range []record.Issue{root, member} {
		putOutboxIssue(t, pool, records, issue)
	}
	seedApprovedSpec(t, pool, records, root.Key)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Specs = custodyPlacementSpecs{}
	logs := &syncBuffer{}
	logger := slog.New(slog.NewJSONHandler(logs, nil))
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
		Linger: time.Hour, Clock: clock.Now}, logger, workflowtest.Core)
	admission := admit.New(records, engine, 2, "LEGION", logger)
	trees := outboxTreeStore(t, pool, root.Key)
	onTheClaimsStore(sup, trees, false)
	definition := dispatch.WorkflowTask{ID: string(claim.RoleImplementer), Role: string(claim.RoleImplementer), Agent: string(claim.RoleImplementer),
		Type: "implementation", Repository: member.Repo, Text: "Finish the member's implementation from the branch its tree's close left."}
	board := newRetainedBoard(root, member, definition)
	board.slotHeld = func(issue string) bool {
		var held bool
		err := pool.QueryRow(context.Background(), `select exists (select 1 from slots where issue = $1)`, issue).Scan(&held)
		return err == nil && held
	}
	runner := &outbox{pool: pool, records: records, project: "legion", dispatchProject: "LEGION", supervisor: sup,
		trees: trees, tokens: outboxTokens{}, stateDir: t.TempDir(),
		githubAPI: newBranchGitHub(t, nil, branchExists).url, notices: &outboxPublisher{},
		dispatch: board,
		handlers: []intake.Handler{engine, admission}, log: logger, now: clock.Now,
		acts: outboxActs{
			provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
				return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + member.Key}, nil
			},
		},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: clock.Now,
	}
	work := &workflowRuntime{pool: pool, records: records, admission: admission, engine: engine, handlers: runner.handlers,
		dispatch: board, dispatchProject: root.Project, projectID: runner.project, bootStore: trees, outbox: runner,
		log: logger, installs: &installations{}, issueReconcileWake: make(chan struct{}, 1)}
	wireTaskIssueFixture(t, work, board, root.Repo)
	sup.OnDurableState(work.claimDurableState)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("Dispatch granted %v and confirmed %d launches; the daemon logged:\n%s", board.granted(), board.launchesConfirmed(), logs.String())
		}
	})
	run := func(what string) {
		t.Helper()
		clock.advance(max(2*time.Second, time.Since(clock.Now())))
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
			Session: "ses-" + strings.TrimSuffix(filepath.Base(session), ".jsonl"), SessionFile: session}); err != nil {
			t.Fatalf("register the %s of %s: %v", role, issue, err)
		}
		release()
		return tok
	}
	architect := started(root.Key, claim.RoleArchitect, root.Generation, "/tmp/architect.jsonl")
	memberArchitect := started(member.Key, claim.RoleArchitect, member.Generation, "/tmp/member-architect.jsonl")
	worker := started(member.Key, claim.RoleImplementer, member.Generation, "/tmp/implementer.jsonl")
	earlier := started(member.Key, claim.RolePlanner, member.Generation, "/tmp/planner.jsonl")

	spawnsBeforePark := len(rt.CallsOf("Spawn"))
	memberSpawns := func() []fake.Call {
		var spawned []fake.Call
		for _, call := range rt.CallsOf("Spawn")[spawnsBeforePark:] {
			if call.Spec.Issue == member.Key {
				spawned = append(spawned, call)
			}
		}
		return spawned
	}
	backlog := board.move(t, root.Key, "status", backlogStopPerson, backlogStopTo("backlog"))
	board.storeMemberStopNotice(t, backlog)
	reconcileStoredTaskIssueEvent(t, work.taskIssues, backlog)
	run("the root's park")
	if _, err := intake.ApplyFact(ctx, pool, "outbox", "linger:LEGION-308:3", intake.LingerExpired{Issue: root.Key, Generation: root.Generation}, engine, admission); err != nil {
		t.Fatal(err)
	}
	run("the linger's close of the tree")
	for _, tok := range []claim.Token{memberArchitect, worker, earlier} {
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

	todo := board.move(t, root.Key, "status", backlogStopPerson, backlogStopTo("todo"))
	reconcileStoredTaskIssueEvent(t, work.taskIssues, todo)
	tick := func() {
		t.Helper()
		run("the re-admitted tree's starts")
		for _, tok := range []claim.Token{architect, memberArchitect, worker} {
			if machine, found := sup.Machine(tok); found {
				testwait.Returns(t, string(tok)+"'s machine's decisions in flight to end", machine.Wait)
			}
		}
	}
	idle := func() bool { return taskIssueFixtureIdle(work.taskIssues) && !work.owesIssueReconcile() }
	var passes int
	settle := func(what string, settled func() bool) {
		t.Helper()
		waitCtx := testwait.Context(t)
		supervised := pg.Worker(waitCtx, pg.ClassSupervise)
		testwait.Eventually(t, what, func() bool {
			if owed, paid, last := admission.OwedPasses(); owed > paid {
				passes++
				if _, err := work.applyOwedAdmissionPass(supervised, fmt.Sprintf("owed-pass:readmission:%d", passes), intake.OwedPass{Since: last.Began}); err != nil {
					t.Fatalf("pay the owed admission pass %d: %v", passes, err)
				}
				return false
			}
			if ask, asked := admission.TakeRankAsk(); asked {
				work.applyRankFact(supervised, fmt.Sprintf("delivery-rank:%s:readmission:%d", ask.Project, ask.ID), work.fetchDeliveryRank(supervised, ask))
				return false
			}
			if !settleTaskIssueReads(waitCtx, work) {
				return false
			}
			if settled() {
				return true
			}
			tick()
			return false
		})
	}
	settle("the re-admission of "+root.Key+" into its admission slot", func() bool {
		back := readIssue(t, pool, root.Key)
		machine, found := sup.Machine(architect)
		return back != nil && back.Generation > root.Generation && back.StoppedBy == "" && slotHeld(t, pool, root.Key) &&
			found && machine.Claim().Pending != nil
	})
	carried := readIssue(t, pool, member.Key)
	if carried == nil {
		t.Fatalf("the member %s is gone from the records after the re-admission", member.Key)
	}
	if carried.Phase != phase.Done || carried.StoppedBy != root.Key || carried.Generation != member.Generation {
		t.Fatalf("after %s's todo, %s = %s at generation %d, stopped by %q; want it still stopped by %s at generation %d",
			root.Key, member.Key, carried.Phase, carried.Generation, carried.StoppedBy, root.Key, member.Generation)
	}
	queued := textRows(t, pool, `select payload->>'role' from outbox_written
		where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' order by id`, member.Key)
	resumedBeforeTodo := append(resumesOf(rt, worker), resumesOf(rt, earlier)...)
	resumedBeforeTodo = append(resumedBeforeTodo, resumesOf(rt, memberArchitect)...)
	if granted, spawned := board.granted(), memberSpawns(); len(queued)+len(granted)+len(resumedBeforeTodo)+len(spawned) != 0 {
		t.Fatalf("before %s's own todo: queued starts %v, grants %v, resumes %v, spawns %v; want none", member.Key, queued, granted, resumedBeforeTodo, spawned)
	}

	memberTodo := board.move(t, member.Key, "status", backlogStopPerson, backlogStopTo("todo"))
	reconcileStoredTaskIssueEvent(t, work.taskIssues, memberTodo)
	if back := readIssue(t, pool, member.Key); back == nil || back.StoppedBy != "" {
		t.Fatalf("after its own todo at %d, %s is %+v; want the issue worker to clear its hold using the stored stop notice", memberTodo.Seq, member.Key, back)
	}
	applyFact(t, pool, "controller", "tick-after-the-readmission", intake.ControllerTick{}, engine, admission)
	settle("the member's todo to reach the admission pass before gate registration", idle)
	registerReadmissionSpec(t, work, board, root, architect, todo.Seq)
	settle("the daemon to settle with Dispatch holding the launch of "+member.Key+"'s task", func() bool {
		return board.launchesConfirmed() > 0 && idle()
	})
	tick()
	implementer, found := sup.Machine(worker)
	if !found {
		t.Fatalf("re-admission did not restore %s", worker)
	}
	testwait.Returns(t, string(worker)+"'s machine's decisions in flight to end", implementer.Wait)
	if resumes := resumesOf(rt, worker); len(resumes) != 1 || resumes[0].Spec.ResumeSessionFile != "/tmp/implementer.jsonl" {
		t.Fatalf("%s came back on %+v, want its kept session relaunched exactly once", worker, resumes)
	}
	granted := board.granted()
	if len(granted) != 1 {
		t.Fatalf("Dispatch granted %v for %s's task, want one attempt", granted, member.Key)
	}
	board.mu.Lock()
	withoutSlot := board.takenWithoutSlot
	board.mu.Unlock()
	if withoutSlot != 0 {
		t.Fatalf("Dispatch was asked %d times to take %s's task while the member held no admission slot, want each take after admission gave it its slot", withoutSlot, member.Key)
	}
	sup.deps.Conns.(*fake.Conns).Register(worker, fake.NewConn())
	resumed := implementer.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: worker, Generation: resumed},
		supervise.RequestRegister{Claim: worker, Generation: resumed, Session: "ses-implementer", SessionFile: "/tmp/implementer.jsonl"},
		supervise.RequestReady{Claim: worker, Generation: resumed, Session: "ses-implementer"},
	} {
		if err := implementer.Handle(ctx, ev); err != nil {
			t.Fatalf("boot the resumed implementer: handle %T: %v", ev, err)
		}
	}
	testwait.Returns(t, "the implementer's machine's decisions in flight to end", implementer.Wait)
	settle("the resumed implementer to be given the brief of "+member.Key+"'s task", func() bool {
		held := implementer.Claim()
		return held.Pending != nil && held.Pending.TaskLaunch != nil && !held.Pending.DeliveredAt.IsZero() && idle()
	})
	held := implementer.Claim()
	launch, found, err := trees.LatestTaskLaunch(ctx, member.Key, "default/implementer", granted[0])
	if err != nil || !found || launch.Claim != worker || launch.EndedAt != nil || launch.ProcessGeneration != resumed || launch.Session != held.Session ||
		held.Pending.ID != launch.BindingID || *held.Pending.TaskLaunch != launch.TaskLaunch {
		t.Fatalf("the implementer of session %q at generation %d holds %+v; the launch of attempt %s = %+v, found=%t err=%v; want the launch bound to the resumed process and its session, and its delivery given",
			held.Session, held.Generation, held.Pending, granted[0], launch, found, err)
	}
	shown, err := board.WorkflowSnapshot(ctx, member.Key)
	if err != nil || len(shown.Attempts) != 1 || shown.Attempts[0].ID != granted[0] || len(shown.Attempts[0].Launches) != 1 {
		t.Fatalf("Dispatch shows attempts %+v, err=%v; want attempt %s with one confirmed launch", shown.Attempts, err, granted[0])
	}
	confirmed := shown.Attempts[0].Launches[0]
	if confirmed.Number != launch.Launch || confirmed.Session != held.Session || confirmed.BindingID != held.Pending.ID {
		t.Fatalf("Dispatch confirmed %+v; want launch %d of session %q with binding %q", confirmed, launch.Launch, held.Session, held.Pending.ID)
	}
	if spawned := memberSpawns(); len(spawned) != 0 {
		t.Fatalf("the member spawned %+v after its park; want only the retained session's resume", spawned)
	}
	if brief := held.Pending.Task; !strings.Contains(brief, definition.Text) {
		t.Fatalf("the resumed implementer was given %q, want the brief of attempt %s with its task's text %q", brief, granted[0], definition.Text)
	}
	if resumes := resumesOf(rt, earlier); len(resumes) != 0 {
		t.Fatalf("the member's planner came back on %+v, want it left down: no read of the member's tasks names a task of the planner", resumes)
	}
	var left int
	if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise'`, member.Key).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Fatalf("%d supervise rows of the re-admitted member remain, want every start of the new run run", left)
	}
}

type retainedBoard struct {
	dispatch.TaskWorkflowClient
	dispatch.RunReports
	*backlogStopDispatch
	tasks            *readmitTaskBoard
	member           string
	parent           dispatch.WorkflowTaskReference
	plans            map[string]dispatch.WorkflowPlan
	slot             dispatch.WorkflowTaskSlot
	attempt          *dispatch.WorkflowAttempt
	confirmed        int
	slotHeld         func(issue string) bool
	takenWithoutSlot int
}

func newRetainedBoard(root, member record.Issue, definition dispatch.WorkflowTask) *retainedBoard {
	tasks := newReadmitTaskBoard(member.Project)
	tasks.placement = report.Placement{Workspace: "issue", PlaceKey: member.Key, Repository: member.Repo}
	board := &backlogStopDispatch{project: root.Project}
	for _, issue := range []record.Issue{root, member} {
		board.listed = append(board.listed, dispatch.IssueSummary{
			Key: issue.Key, Title: issue.Title, Status: cmp.Or(issue.DispatchStatus, issue.Status), Parent: issue.Parent, Rank: issue.Rank,
			Labels: []string{dispatch.LegionLabel}, HandedOver: true, LastSeq: issue.LastDispatchSeq, ResolvedRepo: issue.Repo,
		})
	}
	delegated := dispatch.WorkflowTask{ID: "member-work", Role: "implementer", Type: "implementation",
		ChildIssue: member.Key, Text: "Implement the member's work."}
	planOf := func(issue record.Issue, task dispatch.WorkflowTask) dispatch.WorkflowPlan {
		return dispatch.WorkflowPlan{ID: workflow.PlanID(issue.Key, issue.Generation), Generation: int64(issue.Generation),
			Source: record.PlanSourceDefault, Tasks: []dispatch.WorkflowTask{task}}
	}
	b := &retainedBoard{TaskWorkflowClient: tasks, RunReports: tasks, backlogStopDispatch: board, tasks: tasks,
		member: member.Key, parent: dispatch.WorkflowTaskReference{Issue: root.Key, TaskKey: importedTaskKey(delegated)},
		plans: map[string]dispatch.WorkflowPlan{root.Key: planOf(root, delegated), member.Key: planOf(member, definition)},
		slot:  dispatch.WorkflowTaskSlot{ID: definition.ID, Key: importedTaskKey(definition), Role: definition.Role, Ready: true, ReadinessRevision: 1}}
	b.approval = dispatch.Approval{State: "approved", LatestVersion: 1, Version: new(1), Seq: retainedSpecApproval.Seq,
		At: retainedSpecApproval.At, By: backlogStopPerson, Primary: true}
	b.statusWritten = b.daemonWrite
	return b
}

func (b *retainedBoard) storeMemberStopNotice(t *testing.T, stop intake.DispatchIssue) {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	index := slices.IndexFunc(b.listed, func(row dispatch.IssueSummary) bool { return row.Key == b.member })
	if index < 0 {
		t.Fatalf("Dispatch shows no member %s for the stop of %s", b.member, stop.Key)
	}
	b.listed[index].LastSeq++
	seq := b.listed[index].LastSeq
	b.logs[b.member] = append(b.logs[b.member], issueEvent(b.member, seq, intake.StopReachedEventType, backlogStopPerson,
		map[string]any{"by": stop.Key, "by_seq": stop.Seq, "cause": "backlog"}))
}

func (b *retainedBoard) daemonWrite(issue dispatch.Issue, status string) (dispatch.Issue, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	row, err := b.issueRowLocked(issue.Key)
	if err != nil {
		return dispatch.Issue{}, err
	}
	if issue.LastSeq != row.LastSeq {
		return dispatch.Issue{}, &dispatch.Error{Status: http.StatusConflict, Code: "ISSUE_CHANGED",
			Message: fmt.Sprintf("the issue changed since the sequence you read: read %d, now %d", issue.LastSeq, row.LastSeq)}
	}
	if _, err := b.commit(0, issue.Key, "status", dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(issue.Key)}, "", backlogStopTo(status)); err != nil {
		return dispatch.Issue{}, err
	}
	return b.issueRowLocked(issue.Key)
}

func (b *retainedBoard) ListChildren(_ context.Context, parent string) ([]dispatch.IssueSummary, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var children []dispatch.IssueSummary
	for _, row := range b.listed {
		if intake.ParentKey(row.Parent) == parent {
			children = append(children, row)
		}
	}
	return children, nil
}

func (b *retainedBoard) WorkflowSnapshot(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	row, err := b.issueRowLocked(key)
	if err != nil {
		return dispatch.WorkflowSnapshot{}, err
	}
	open := row.Status != record.DoneStatus
	rank := row.Rank
	plan := b.plans[key]
	snapshot := dispatch.WorkflowSnapshot{Issue: key, Project: row.Project, Revision: row.LastSeq, Open: open, Status: row.Status,
		Labeled: row.HandedOver, Plan: &plan, People: b.statusSourceLocked(key, row.Status, row.LastSeq),
		Admission: dispatch.WorkflowAdmission{Rank: &rank, Eligible: open && row.HandedOver && !dispatch.Parked(row.Status) && row.Status != "triage"}}
	if key != b.member {
		member, err := b.issueRowLocked(b.member)
		if err != nil {
			return dispatch.WorkflowSnapshot{}, err
		}
		delegated := plan.Tasks[0]
		child := dispatch.WorkflowIssueState{Issue: member.Key, Status: member.Status, Open: member.Status != record.DoneStatus}
		snapshot.Children = []dispatch.WorkflowChild{{WorkflowIssueState: child, TaskKey: b.parent.TaskKey, Labeled: member.HandedOver}}
		snapshot.Tasks = []dispatch.WorkflowTaskSlot{{ID: delegated.ID, Key: b.parent.TaskKey, Role: delegated.Role, Child: &child}}
		return snapshot, nil
	}
	parent := b.parent
	snapshot.Parent, snapshot.Tasks = &parent, []dispatch.WorkflowTaskSlot{b.slot}
	if b.attempt != nil {
		attempt := *b.attempt
		attempt.Launches = slices.Clone(attempt.Launches)
		snapshot.Attempts = []dispatch.WorkflowAttempt{attempt}
	}
	return snapshot, nil
}

func (b *retainedBoard) PutTaskPlan(_ context.Context, issue, id string, write dispatch.TaskPlanWrite) (dispatch.WorkflowPlan, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, err := b.issueRowLocked(issue); err != nil {
		return dispatch.WorkflowPlan{}, err
	}
	if plan, selected := b.plans[issue]; selected {
		return plan, nil
	}
	plan := dispatch.WorkflowPlan{ID: id, Generation: int64(write.Generation), Source: write.Source, Tasks: write.Tasks}
	b.plans[issue] = plan
	return plan, nil
}

func (*retainedBoard) OutsideTaskGrants(context.Context, string) ([]dispatch.OutsideTaskGrant, error) {
	return nil, nil
}

func (b *retainedBoard) TakeTask(ctx context.Context, issue, task string, take dispatch.TaskTake) (dispatch.TaskGrant, error) {
	if issue != b.member {
		return dispatch.TaskGrant{}, fmt.Errorf("the board holds no task of %s", issue)
	}
	if !b.slotHeld(issue) {
		b.mu.Lock()
		b.takenWithoutSlot++
		b.mu.Unlock()
	}
	grant, err := b.tasks.TakeTask(ctx, issue, task, take)
	if err != nil {
		return grant, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.slot.Attempt, b.slot.TeamRun = grant.Attempt, grant.TeamRun
	b.slot.Ready, b.slot.LaunchReady = false, true
	b.slot.ReadinessRevision++
	plan := b.plans[issue]
	b.attempt = &dispatch.WorkflowAttempt{ID: grant.Attempt, Task: b.slot.ID, TaskKey: b.slot.Key, TeamRun: grant.TeamRun,
		TeamProject: b.projectKey(), PlanID: plan.ID, Current: true, Definition: plan.Tasks[0]}
	return grant, nil
}

func (b *retainedBoard) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.attempt == nil || b.attempt.ID != attempt {
		return report.Confirmation{}, fmt.Errorf("the board holds no attempt %s for %s", attempt, issue)
	}
	confirmed, err := b.tasks.ConfirmTaskLaunch(ctx, issue, attempt, number, binding)
	if err != nil {
		return confirmed, err
	}
	b.confirmed++
	held := slices.IndexFunc(b.attempt.Launches, func(launch dispatch.WorkflowLaunch) bool { return launch.Number == number })
	if held < 0 {
		placement := *confirmed.Placement
		b.attempt.Launches = append(b.attempt.Launches, dispatch.WorkflowLaunch{Number: number, Session: binding.Session,
			Agent: binding.AgentKey, BindingID: binding.BindingID, Placement: &placement})
	} else if stored := &b.attempt.Launches[held]; stored.Session == "" && binding.Session != "" {
		stored.Session, stored.Agent = binding.Session, binding.AgentKey
	}
	return confirmed, nil
}

func (b *retainedBoard) granted() []string { return b.tasks.granted() }

func (b *retainedBoard) launchesConfirmed() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.confirmed
}

var retainedSpecApproval = record.EventMark{Seq: 2, At: time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC)}

const retainedSpecArtifact = "7c1e9a52-3f4b-4d8e-9a61-2b5c8d0e4f17"

func seedApprovedSpec(t *testing.T, pool *store.Pool, records record.Store, root string) {
	t.Helper()
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutGate(ctx, tx, record.DesignGate{Issue: root, Step: record.DesignStepSpec, ArtifactID: retainedSpecArtifact,
			LatestVersion: 1, ApprovedVersion: new(1), ApprovedMark: retainedSpecApproval, EverOpened: true})
	}); err != nil {
		t.Fatalf("seed the approved spec of %s: %v", root, err)
	}
}

func registerReadmissionSpec(t *testing.T, work *workflowRuntime, board *retainedBoard, root record.Issue, architect claim.Token, todo int64) {
	t.Helper()
	if granted := board.granted(); len(granted) != 0 {
		t.Fatalf("Dispatch granted %v before the architect registered the design gate again", granted)
	}
	ctx := t.Context()
	readmitted := readIssue(t, work.pool, root.Key)
	row, err := board.IssueRow(ctx, root.Key)
	if err != nil {
		t.Fatal(err)
	}
	approval, err := board.Approval(ctx, root.Key)
	if err != nil {
		t.Fatal(err)
	}
	read := intake.ReadApproval(approval, row.LastSeq, time.Now().UTC(), false)
	if read.Kind != intake.DispatchArtifactApproved || read.Version != approval.LatestVersion || read.Mark.Seq >= todo {
		t.Fatalf("the gate route reads the spec of %s at revision %d as %+v; want version %d approved before the re-admission at revision %d",
			root.Key, row.LastSeq, read, approval.LatestVersion, todo)
	}
	if _, err := intake.ApplyFact(ctx, work.pool, "api", fmt.Sprintf("gate:%s:%d:spec", root.Key, readmitted.Generation), intake.GateRegistered{
		Issue: root.Key, Step: record.DesignStepSpec, ArtifactID: retainedSpecArtifact, Version: approval.LatestVersion,
		ReviewedBy: read.Actor, DispatchVersion: approval.LatestVersion, Since: record.EventMark{Seq: row.LastSeq},
		DigestOwed: read.DigestOwed, Verdict: read.Verdict, VerdictMark: read.VerdictMark, CurrentSHA256: read.CurrentSHA256,
		ApprovedVersion: read.Version, ApprovedMark: read.Mark, By: architect, Generation: readmitted.Generation}, work.handlers...); err != nil {
		t.Fatalf("register the approved spec of %s: %v", root.Key, err)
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

func admitTheReenteredChild(t *testing.T, ctx context.Context, pool *store.Pool, engine *workflow.Engine, admission *admit.Admission, tree, key string, seq int64) {
	t.Helper()
	var mu sync.Mutex
	reads := 0
	admission.UseTaskReader(func(read string) {
		mu.Lock()
		defer mu.Unlock()
		if read == key {
			reads++
		}
	})
	admission.UseTaskAdmission(func(_ context.Context, read string) (dispatch.WorkflowSnapshot, error) {
		issue := readIssue(t, pool, read)
		if issue == nil {
			return dispatch.WorkflowSnapshot{}, fmt.Errorf("the rig records no issue %s", read)
		}
		snapshot := dispatch.WorkflowSnapshot{Issue: read, Project: "LEGION", Revision: issue.LastDispatchSeq, Status: issue.Status,
			Open: true, Labeled: true, Admission: dispatch.WorkflowAdmission{Eligible: true}}
		if parent := intake.ParentKey(issue.Parent); parent != "" {
			snapshot.Parent = &dispatch.WorkflowTaskReference{Issue: parent, TaskKey: "default/" + read}
		}
		return snapshot, nil
	}, func(string) {})
	result, err := intake.ApplyFact(admission.ReadTaskAdmission(ctx, []string{key}), pool, "controller", "tick-after-the-re-entry", intake.ControllerTick{}, engine, admission)
	if err != nil || result.Refusal != nil {
		t.Fatalf("the admission pass after the re-entry of %s = %+v, %v; want it accepted", key, result.Refusal, err)
	}
	back := readIssue(t, pool, key)
	if back == nil {
		t.Fatalf("the re-entered child %s is gone from the records", key)
	}
	var slots int
	if err := pool.QueryRow(ctx, `select count(*) from slots where issue = $1`, key).Scan(&slots); err != nil || slots != 1 {
		t.Fatalf("the re-entered child %s holds %d admission slots after the pass, %v; want the one its admission grants", key, slots, err)
	}
	readmission := record.Readmission{Issue: key, Seq: seq}
	if queued := startRequestsOf(t, pool, key); len(queued) != 1 || !reflect.DeepEqual(queued[0], record.SuperviseRequest{Op: "start", Tree: tree,
		Role: claim.RoleArchitect, Generation: back.Generation, Readmission: &readmission}) {
		t.Fatalf("the admission of the re-entered child %s queued %+v, want the plain start of its own architect alone, at generation %d naming the re-admission %+v",
			key, queued, back.Generation, readmission)
	}
	mu.Lock()
	asked := reads
	mu.Unlock()
	if asked == 0 {
		t.Fatalf("the admission of the re-entered child %s asked for no read of its tasks, want the read that starts its worker", key)
	}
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
