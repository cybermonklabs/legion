package daemon

import (
	"context"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ompsessions"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/sandbox"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
)

// The old tree's cleanup, run before the new tree's start, is confirmed, deletes the root's Sandbox with its disk,
// and labels the carried child's Sandbox with the child's tree LEGION-208, keeping its uid and its disk; the sweep
// after it acts on nothing (cleanupAndSweep). The child's implementer then starts in tree LEGION-208 in that same
// Sandbox: no Sandbox is created, the Sandbox keeps uid sandbox-uid-child, its disk and the label of tree LEGION-208,
// the implementer's pod template is written into it and the start reaches its wait for the pod, and the
// implementer's claim stands in LEGION-208 with its session file.
func TestAnOldTreesCleanupBeforeTheNewTreesStartKeepsTheCarriedChildsSandboxForItsImplementer(t *testing.T) {
	t.Parallel()
	f := newCarriedCleanup(t, true)
	api, childSandbox := f.api, f.childSandbox
	disk := api.diskID(childSandbox)
	f.cleanupAndSweep()

	f.startTheImplementerInItsOwnTree()
	if created := api.createdNames(); slices.Contains(created, childSandbox) || api.uid(childSandbox) != "sandbox-uid-child" ||
		!api.disk(childSandbox) || api.diskID(childSandbox) != disk {
		t.Fatalf("the new tree's start created %v and left Sandbox uid %q with disk %q (kept %t); want no Sandbox created and %s kept with uid sandbox-uid-child and disk %s",
			created, api.uid(childSandbox), api.diskID(childSandbox), api.disk(childSandbox), childSandbox, disk)
	}
}

func TestACarriedChildsStartMakesItsSandboxAgainInItsOwnTree(t *testing.T) {
	t.Parallel()
	f := newCarriedCleanup(t, true)
	f.cleanupAndSweep()
	if gone := f.api.deleteEverySandbox(); !slices.Equal(gone, []string{f.childSandbox}) {
		t.Fatalf("the old tree's cleanup left Sandboxes %v, want the carried child's alone", gone)
	}
	f.startTheImplementerInItsOwnTree()
	if created, uid := f.api.createdNames(), f.api.uid(f.childSandbox); !slices.Contains(created, f.childSandbox) || uid == "" || uid == "sandbox-uid-child" {
		t.Fatalf("the new tree's start created %v and left Sandbox uid %q; want a new Sandbox in place of the one that is gone", created, uid)
	}
}

func (f *carriedCleanup) startTheImplementerInItsOwnTree() {
	t := f.t
	t.Helper()
	ctx, st, api, logs, childKey, childSandbox, implementer := f.ctx, f.st, f.api, f.logs, f.childKey, f.childSandbox, f.implementer
	clock := time.Now()
	runner := &outbox{pool: f.pool, records: f.records, project: "legion", dispatchProject: "LEGION", supervisor: f.sup, trees: st, tokens: outboxTokens{},
		stateDir: t.TempDir(), githubAPI: newBranchGitHub(t, nil, branchExists).url,
		dispatch: &outboxDispatch{issue: dispatch.Issue{Key: childKey, Status: "todo"}}, notices: &outboxPublisher{},
		log: f.logger, now: func() time.Time { return clock },
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock },
	}
	enqueueOutbox(t, f.pool, f.records, mustOutboxRow(t, childKey, record.SuperviseRequest{Op: "start", Tree: childKey, Role: claim.RoleImplementer,
		Generation: 2, Phase: phase.Implementing, Task: "Issue: " + childKey + ". Phase: implementing. Resume the existing phase work.", ResumeTask: true}, clock))
	stopController := api.runSuspensionOnly(t)
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("the new tree's start: %v", err)
	}
	stopController()
	if got := api.label(childSandbox, "legion.dev/tree"); got != childKey {
		t.Fatalf("the carried child's Sandbox after the new tree's start is under tree %q, want %s", got, childKey)
	}
	if env := api.initEnv(childSandbox); !slices.Contains(env, "PATH") {
		t.Fatalf("the implementer's start wrote no pod template into its Sandbox (init env %v)", env)
	}
	if !strings.Contains(logs.String(), "wait for its new pod") {
		t.Fatalf("the implementer's start did not reach its wait for the pod:\n%s", logs.String())
	}
	stored, err := snapshotClaims(ctx, st, "legion")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range stored {
		if c.Token != implementer.Token {
			continue
		}
		found = true
		if c.Tree != childKey || c.SessionFile != implementer.SessionFile {
			t.Fatalf("the implementer after the new tree's start = %+v; want it in %s with its session file", c, childKey)
		}
	}
	if !found {
		t.Fatalf("the store holds no claim %s after the new tree's start", implementer.Token)
	}
}

// The old tree's cleanup keeps the Sandbox of a carried child that waits in the line for its slot under the
// child's key, with its uid and its disk, and the sweep keeps it while the child waits (cleanupAndSweep). Once the
// child goes to backlog, the sweep deletes that Sandbox and logs the delete.
func TestTheSweepDeletesACarriedChildsOwnSandboxOnceItLeavesTheLine(t *testing.T) {
	t.Parallel()
	f := newCarriedCleanup(t, false)
	f.cleanupAndSweep()
	child := f.child
	child.Status, child.DispatchStatus = "backlog", "backlog"
	putOutboxIssue(t, f.pool, f.records, child)
	if err := f.newRuntime().ReconcileOrphans(f.ctx, nil, 0); err != nil {
		t.Fatal(err)
	}
	if got := f.api.mode(f.childSandbox); got != "deleted" {
		t.Fatalf("the carried child's Sandbox after it left the line = %s, want it deleted", got)
	}
	if !strings.Contains(f.logs.String(), "deleted an orphaned sandbox") {
		t.Fatalf("the sweep logged no delete of the carried child's Sandbox:\n%s", f.logs.String())
	}
}

type carriedCleanup struct {
	t                         *testing.T
	ctx                       context.Context
	pool                      *store.Pool
	st                        *store.Store
	records                   record.Store
	api                       *issueSandboxAPI
	rt                        *sandbox.Runtime
	newRuntime                func() *sandbox.Runtime
	sup                       *supervisor
	logs                      *syncBuffer
	logger                    *slog.Logger
	lifecycle                 treelifecycle.Lifecycle
	rootKey, childKey         string
	rootSandbox, childSandbox string
	child                     record.Issue
	implementer               supervise.Claim
}

func newCarriedCleanup(t *testing.T, opened bool) *carriedCleanup {
	t.Helper()
	const rootKey, childKey = "LEGION-207", "LEGION-208"
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	pool := isolatedOutboxPool(t)
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	records := record.NewStore()
	expired := time.Now().Add(-time.Minute)
	parent := rootKey
	root := record.Issue{Key: rootKey, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: rootKey, Title: "root", Phase: phase.Done, Generation: 1, Status: "done", Rank: "A",
		LingerUntil: &expired, LastDispatchSeq: 1}
	child := record.Issue{Key: childKey, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: childKey, Parent: &parent, Title: "child", Phase: phase.Implementing, Generation: 2,
		Status: "todo", DispatchStatus: "todo", HandedOver: true, Rank: "B", LastDispatchSeq: 2}
	for _, issue := range []record.Issue{root, child} {
		putOutboxIssue(t, pool, records, issue)
	}
	trees := []string{rootKey}
	if opened {
		trees = append(trees, childKey)
	}
	for _, tree := range trees {
		if _, err := st.OpenTreeLifecycle(ctx, "legion", tree, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open the lifecycle of %s: %v", tree, err)
		}
	}
	lifecycle, reserved, err := st.ReserveWorkflowTreeCleanup(ctx, "legion", rootKey, 1)
	if err != nil || !reserved {
		t.Fatalf("reserve the old tree's cleanup = %+v, %t, %v; want it reserved", lifecycle, reserved, err)
	}
	rootSandbox, childSandbox := "legion-legion-legion-207", "legion-legion-legion-208"
	api := newIssueSandboxAPI(issueSandbox(rootSandbox, "sandbox-uid-root", rootKey, rootKey), issueSandbox(childSandbox, "sandbox-uid-child", rootKey, childKey))
	server := httptest.NewServer(api)
	t.Cleanup(func() { cancel(); server.Close() })
	logs := &syncBuffer{}
	logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	runtimeCtx, stopRuntime := context.WithCancel(ctx)
	t.Cleanup(stopRuntime)
	newRuntime := func() *sandbox.Runtime {
		t.Helper()
		rt, err := sandbox.New(runtimeCtx, sandboxRESTConfig(server.URL), sandbox.Options{
			Namespace: "legion", Project: "legion", DispatchProject: "LEGION", Store: st, Image: "ghcr.io/example/worker@sha256:" + strings.Repeat("a", 64),
			StorageClass: "standard", IssueVolume: resource.MustParse("1Gi"), StreamURL: "tcp://127.0.0.1:13371", Resources: defaultReservations(t),
			SessionStore: ompsessions.Store{Kind: ompsessions.StorePostgres, DSNSecret: "SESSION_DSN"}, Contracts: sandboxContracts(),
			Tools:       sandbox.Tools{GH: "/usr/bin/gh", Git: "/usr/bin/git", JJ: "/usr/bin/jj", Legion: "/opt/legion/bin/legion", AgentSecrets: "/opt/legion/bin/agent-secrets"},
			BootTimeout: 300 * time.Millisecond, RegistrationIntervals: 3, BusyBackoff: time.Millisecond, TerminationGrace: 100 * time.Millisecond, ProbeInterval: time.Hour, SlowCommandTimeout: time.Second,
			Tokens: issueProvisionTokens{}, GitHubBundles: appauth.GitHubBundles(outboxTokens{}, servesLegion, ghrepo.Renames{}, legionInstalled, nil, appauth.RoleApps{}, logger),
			ControllerCredential: appauth.ControllerCredential(outboxTokens{}, servesLegion, ghrepo.Renames{}, legionInstalled, nil, logger),
			GitHubDirs:           legionDirs, Conns: fake.NewConns(), Log: logger,
			RepositoryCache: defaultRepositoryCache(t), CacheRepositories: noRepositories,
		})
		if err != nil {
			t.Fatal(err)
		}
		return rt
	}
	rt := newRuntime()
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
	architect := supervise.Claim{Token: "legion-legion-legion-207-architect", Project: "legion", Tree: rootKey, Issue: rootKey,
		Role: claim.RoleArchitect, State: supervise.StateQueued, Generation: 1}
	implementer := supervise.Claim{Token: "legion-legion-legion-208-implementer", Project: "legion", Tree: rootKey, Issue: childKey,
		Role: claim.RoleImplementer, State: supervise.StateQueued, Generation: 1,
		Session: "saved-implementer", SessionFile: "/home/legion/.omp/profiles/legion/agent/sessions/--legion-workspaces-acme-widgets-legion-208--/implementer.jsonl"}
	for _, c := range []supervise.Claim{architect, implementer} {
		if _, err := st.PutClaim(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := sup.restore(ctx, []supervise.Claim{implementer}); err != nil {
		t.Fatal(err)
	}
	return &carriedCleanup{t: t, ctx: ctx, pool: pool, st: st, records: records, api: api, rt: rt, newRuntime: newRuntime, sup: sup, logs: logs,
		logger: logger, lifecycle: lifecycle, rootKey: rootKey, childKey: childKey, rootSandbox: rootSandbox, childSandbox: childSandbox,
		child: child, implementer: implementer}
}

func (f *carriedCleanup) cleanupAndSweep() {
	t, api := f.t, f.api
	t.Helper()
	disk := api.diskID(f.childSandbox)
	if err := f.st.CleanupReservedTree(f.ctx, "legion", f.rootKey, f.lifecycle.Epoch, f.rt); err != nil {
		t.Fatalf("the old tree's cleanup: %v", err)
	}
	if got := api.mode(f.rootSandbox); got != "deleted" || api.disk(f.rootSandbox) {
		t.Fatalf("the root's Sandbox %s after the cleanup = %s (disk %t), want it deleted with its pod and that pod's disk", f.rootSandbox, got, api.disk(f.rootSandbox))
	}
	f.requireTheChildsSandboxKept(disk, "the cleanup")
	if !strings.Contains(f.logs.String(), "relabelled a sandbox for the tree its issue is in") {
		t.Fatalf("the old tree's cleanup logged no relabel of the carried child's Sandbox:\n%s", f.logs.String())
	}
	if live, err := f.st.TreeLive(f.ctx, "legion", f.rootKey); err != nil || live {
		t.Fatalf("the old tree after its cleanup is live = %t, %v; want its cleanup confirmed", live, err)
	}
	if err := f.newRuntime().ReconcileOrphans(f.ctx, nil, 0); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(f.logs.String(), "orphaned sandbox") {
		t.Fatalf("the orphan sweep found something of the cleaned-up tree to act on:\n%s", f.logs.String())
	}
	f.requireTheChildsSandboxKept(disk, "the sweep")
}

func (f *carriedCleanup) requireTheChildsSandboxKept(disk, after string) {
	f.t.Helper()
	api, name := f.api, f.childSandbox
	if got := api.mode(name); got != "Running" || api.uid(name) != "sandbox-uid-child" || !api.disk(name) || api.diskID(name) != disk ||
		api.label(name, "legion.dev/tree") != f.childKey || api.label(name, "legion.dev/issue") != f.childKey {
		f.t.Fatalf("the carried child's Sandbox %s after %s = %s, uid %q, disk %q (kept %t), tree %q, issue %q; want it Running with uid sandbox-uid-child and disk %s, in tree %s",
			name, after, got, api.uid(name), api.diskID(name), api.disk(name), api.label(name, "legion.dev/tree"), api.label(name, "legion.dev/issue"), disk, f.childKey)
	}
}
