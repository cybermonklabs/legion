package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	legionruntime "github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/sessionproxy"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// idleRigImage is the worker image the rig's configuration names, pinned by digest as the runtime
// requires. Every pod the rig's controller makes runs it, so no pod is ever held back for an old
// image.
const idleRigImage = "ghcr.io/example/worker@sha256:" + "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// idleRigIdleMinutes and idleRigBackstopMinutes are the rig's `runtime.kubernetes.idle_release`.
// The idle period is long enough that a pod a wake brought back is not released again while the
// test still reads it, and the release wave costs nothing for it: the rule measures the period
// against the claim rows, which the rig back-dates half an hour (idleWakeRig.quiet), so the first
// release comes at the first tick either way. The backstop is long enough that no pod is woken by one it did not ask
// for: the subtest that drives the backstop brings its own pod's due time forward instead
// (idleWakeRig.dueBackstop), as the stuck-resume pass's ten minutes is driven by the recorded
// wake time (idleWakeRig.ageResume). Both are the clock those passes read, and nothing else.
const (
	idleRigIdleMinutes     = 5
	idleRigBackstopMinutes = 10
)

// idleRigTick is how often the rig's daemon decides every pod and fires the backstops that came
// due (overrides.idleTick, the daemon's own minute in production). Every moment the rig drives is
// a row it back-dates — the quiet period, a backstop's due time, a wake's age — so the tick's
// period buys nothing but the wait for it, and a quarter of a second takes minutes off the run
// while leaving each pass as far apart as the work it does.
const idleRigTick = 250 * time.Millisecond

// idleRigLinger is the rig's `linger_hours`: the 72 hours a deployment defaults to, long enough
// that a tree a test closes lingers until the test brings its end forward (endLinger).
const idleRigLinger = 72 * time.Hour

// idleRigStopGrace is the rig's worker_stop_timeout_seconds: how long a release's role stop lets a
// role process take to exit after its SIGTERM before the launcher kills it (the runtime's
// LauncherStop names it as its grace). It is longer than the daemon's default of 10 seconds, so a
// stop that a test holds past the daemon's 30-second wake retry (idleRigPlan.StopDelaySeconds)
// ends on its own and not by the kill. A role process that holds nothing exits at its SIGTERM, so
// the longer grace costs every other stop nothing.
const idleRigStopGrace = 60 * time.Second

// Stand-in roles do not load a saved session into memory. These fixtures can
// keep the gate and registration handshake without the memory-settling delay.
const idleRigFastPodLoadSettle = time.Millisecond

// idleRigOutboxSweep is how often the rig's daemon sweeps its outbox lanes (overrides.outboxSweep,
// outboxLease in production). A row the rig makes due or frees behind the daemon, such as a
// teardown or a start whose slot opened, runs at the next sweep, and at outboxLease that is up to
// 30 s of the wall clock per such row.
const idleRigOutboxSweep = time.Second

// idleWakeRig is the acceptance rig of INFRA-945's A3: the Go daemon on a real Postgres, a real
// nats-server, a real Envoy listener and the Sandbox runtime over a fake Kubernetes API whose
// controller stand-in starts a real `legion launcher` for every pod it reports Ready, each
// launcher running a scripted stand-in for Oh My Pi that registers, claims its role and records
// every message it is given.
//
// Where each part comes from:
//
//   - the whole-daemon boot, its Dispatch and GitHub stand-ins, its store seeding and its shim
//     protocol: packages/daemon/internal/daemon/check_wake_test.go's checkWakeRig;
//   - the fake Kubernetes API, its Sandbox-controller stand-in and its pods:
//     packages/daemon/internal/runtime/sandbox/rig_test.go, rebuilt over HTTP
//     (idle_rig_kube_test.go);
//   - the real launcher per Ready pod: packages/daemon/cmd/legion/launcher_test.go's in-process
//     launcher (idle_rig_pod_test.go);
//   - the scripted Oh My Pi: packages/daemon/internal/capabilities/image_test.go's fakeOmp, grown
//     a registration, a role claim and a record of every delivery (idle_rig_agent_test.go);
//   - Postgres through internal/testpg's database (isolatedOutboxPool) and NATS through
//     internal/testnats: a nats-server of its target's nats_jetstream_pool service, or, in a
//     pod, the one LEGION_TEST_NATS_URL and LEGION_TEST_NATS_MONITOR_URL name;
//   - the real Envoy listener, built from packages/envoy/cmd/listener and run as its own process
//     (idle_rig_listener_test.go).
type idleWakeRig struct {
	// t is the test the rig's waits and reads fail, and root, once a step of the test runs as a
	// subtest (step), the test the rig was made for, which owns every cleanup (owner).
	t       *testing.T
	root    *testing.T
	cfg     config.Config
	pool    *store.Pool
	natsURL string
	js      jetstream.JetStream
	board   *liveDispatch
	// kube is the stand-in for the cluster every rig boots its daemon on first, and second the
	// stand-in for another cluster, made for a test that moves a project between the two
	// (idleRigOptions.secondCluster), nil otherwise. kubeconfigs is the kubeconfig that reaches
	// each; the one the configuration names is the cluster the next boot reaches (aimAt).
	kube        *issueSandboxAPI
	second      *issueSandboxAPI
	kubeconfigs map[*issueSandboxAPI]string
	pods        *idleRigPods
	agents      *idleRigAgents
	listener    *idleRigListener
	records     record.Store
	project     string
	logs        *syncBuffer
	built       *built
	api         *daemon
	options     idleRigOptions
	// clock is the machines' clock every boot of the rig's daemon runs on (idleRigOptions.Clock),
	// which a test reads the daemon's time from.
	clock supervise.Clock
	// work is the remote every pod's workspace is provisioned from and those workspaces, nil
	// unless the test asked for them (idleRigOptions.workspaces).
	work *idleRigWorkspaces
	// issues are the rig's issues, in the order they were seeded.
	issues []idleRigIssue
	// daemonLog is where a copy of the daemon's log is kept.
	daemonLog *os.File
	// baseline is how many tasks each role had been given when markPrompts was called, so a
	// subtest counts the tasks a wake gave and not the phase start the daemon's boot gave.
	baseline map[string]int
	// toolsPath holds the rig's `legion` and `omp` stand-ins, made once.
	toolsPath string
	// streamSocket is the worker stream's listening socket, which every boot of the rig serves on
	// (heldSocketListen, cfg.WorkerStreamPort), so the launchers of a pod built before a restart
	// reach the daemon after it, as they reach a deployment's restarted daemon at its one address.
	streamSocket *os.File
	// apiSocket is the listening socket on cfg's port, held from the rig's start to the test's end,
	// nil unless the test asked the rig to hold it (idleRigOptions.holdAPIPort).
	apiSocket *os.File

	// stop ends the running daemon, and done answers when it has.
	stopMu sync.Mutex
	stop   context.CancelFunc
	done   chan error
}

// idleRigIssue is one issue of the rig: its key, the key of its tree's root (its own key, but for a
// child of another rig issue's tree, idleRigChildOf), the pod its claims run in, the role that owns
// its phase, and every role it has a claim of, that one first.
type idleRigIssue struct {
	// name is what the test calls the issue; key is the issue key its project gives it.
	name  string
	key   string
	tree  string
	pod   string
	role  claim.Role
	roles []claim.Role
	// heldBack is open while the rig starts no launcher in the issue's pod (idleRigSeed.heldBack)
	// and closed once the test lets them start (letStart); nil for an issue the rig never holds
	// back.
	heldBack chan struct{}
}

// idleRigOptions is what a test asks of the rig beyond what the idle release's tests run on, each
// left off by those tests: one daemon on one cluster, its machines on a clock whose timers never
// fire, whose pods hold no workspace.
type idleRigOptions struct {
	// holdAPIPort holds the API's port from the rig's start to the test's end (takeHeldSocket), as
	// the rig holds the worker stream's (streamSocket), and every boot listens on it
	// (heldSocketListen), as a deployment's port is fixed in its configuration: the role process of
	// a pod a restart did not end reaches the restarted daemon's API, which is how a restart adopts
	// a pod. No other program can take the port while the daemon is down, as every rig of this
	// package holds the ports it hands out (docs/testing.md).
	holdAPIPort bool
	// orphanSweep is how often the daemon's sweep runs (overrides.orphanSweep), which carries the
	// pod update rounds; zero is the daemon's minute.
	orphanSweep time.Duration
	// entrySweep is how often the daemon converges the phase entries with no fact arriving
	// (overrides.entrySweep); zero is the daemon's minute.
	entrySweep time.Duration
	// podLoadSettle keeps the pod's start gate in use but omits the real session's memory
	// settling delay for stand-in processes. Zero keeps the production delay.
	podLoadSettle time.Duration
	releaseTiming projectReleaseTiming
	// workspaces gives each issue pod a workspace made with git and jj from a local remote, where a
	// pod's provisioning puts one (idleRigWorkspaces), which the pod's role processes read and push.
	workspaces bool
	// secondCluster makes the stand-in for a second cluster beside the first, and aimSecond boots
	// the daemon on it first.
	secondCluster, aimSecond bool
	configure                func(*config.Config)
	// controllerPlan is the plan the project controller's role process follows, set before the
	// first boot, which launches it where configure names `controller: daemon`; nil leaves the
	// rig's own.
	controllerPlan *idleRigPlan
	// ListenerEnv is each NAME=VALUE the Envoy listener is started with beside the rig's own, at
	// its first start and at every start after (awaitListenerReady), such as the session windows a
	// test shortens so a session it stops hearing from is unresponsive, then gone, and its role
	// claim freed within the test.
	ListenerEnv []string
	// BeforeBoot is called with the seeded rig before the daemon's first boot, so a test changes
	// the configuration that boot reads, or a stand-in the boot reaches, once the rig's issues have
	// their keys.
	BeforeBoot func(*idleWakeRig)
	// Clock is the clock the daemon's machines run on, from the first boot on, which the test reads
	// the daemon's time from too (idleWakeRig.clock); nil is a clock whose timers never fire.
	// supervise.RealClock{} boots the daemon on the wall clock, as a deployment runs, so a timer a
	// machine arms fires: a suspension held for a turn ends at its deadline.
	Clock supervise.Clock
	// Parents names, by the name a test calls it, each seeded issue that is a child in the tree of
	// another seeded issue, and that parent's name, beside idleRigChildOf, which an issue Parents
	// names is not read for. The parent is seeded before its child (idleWakeRig.seed).
	Parents map[string]string
	// reviewedPulls names, by the name a test calls it, each seeded issue with a pull request
	// (idleRigSeed.pull) whose pull request the rig's GitHub answers (idleRigGitHub): a reviewer's
	// launch reads its base from that answer (readReviewBase) and is refused without one, so an
	// issue whose reviewer runs is named here.
	reviewedPulls []string
}

// idleRigSeed is one issue the rig seeds: what the test calls it, every role it has a claim of
// with the one that owns its phase first, whether it has a pull request open, the plan each
// of its role processes follows, set before the daemon's boot starts any of them (nil leaves the
// rig's own), and whether the rig holds its roles back.
type idleRigSeed struct {
	name  string
	roles []claim.Role
	pull  bool
	plan  *idleRigPlan
	// heldBack keeps every role of the issue from starting until the test lets it (letStart). Its
	// claims are seeded suspended by an operator, so no boot starts one and launchAll passes the
	// issue over, and a pod made for it meanwhile starts no launcher, as a pod whose init
	// containers have not finished starts none. A claim of it the test resumes meanwhile stands
	// launching in a pod no role process ever started in.
	heldBack bool
}

// idleRigChildOf names, by the name a test calls it, each issue of the rig that is a child in the
// tree of another rig issue, the root, rather than a root of its own, and that root's name: INFRA-
// 5602's s27, whose linger's end closes the root while the child's retro after its close is open.
// A root is seeded before its child, which holds no admission slot and no lifecycle of its own, and
// whose implementer's claim is bound to the root's tree.
var idleRigChildOf = map[string]string{idleRigPastLingerChild: idleRigPastLinger}

// idleRigIsParent is whether the rig issue called name is the root of a child of the rig
// (idleRigChildOf): a parent whose child is open starts no phase (awaiting_children), so the boot
// gives its role no start task.
func idleRigIsParent(name string) bool {
	for _, root := range idleRigChildOf {
		if root == name {
			return true
		}
	}
	return false
}

// newIdleWakeRig readies every part, boots the daemon, and waits until every seeded issue's pod
// runs its role, in order, with one issue per name given. Each issue is its own tree root, or a
// child in the tree of the root idleRigChildOf names, in the workflow at `implementing` with its
// implementer's claim suspended by the daemon, a source the boot's resume by rule acts on
// (supervise.SuspendSource.ByRule): the boot itself resumes each claim, and that launch is what
// makes the pod, its launcher and its role process, which can all start before the boot returns.
//
// plans is what the role process of each issue it names does, by the name the test calls the
// issue; an issue it does not name, and every issue when plans is nil, runs the default plan. They
// are set before the boot (idleRigPlan says why), as the plan of a seed is (idleRigSeed.plan). A
// name in plans that names no issue of issues fails the test.
func newIdleWakeRig(t *testing.T, plans map[string]idleRigPlan, issues ...string) *idleWakeRig {
	t.Helper()
	return newIdleWakeRigWith(t, idleRigOptions{}, plans, issues...)
}

// newIdleWakeRigWith is newIdleWakeRig with the parts options changes.
func newIdleWakeRigWith(t *testing.T, options idleRigOptions, plans map[string]idleRigPlan, issues ...string) *idleWakeRig {
	t.Helper()
	for name := range plans {
		if !slices.Contains(issues, name) {
			t.Fatalf("the rig seeded no issue called %s", name)
		}
	}
	seeds := make([]idleRigSeed, len(issues))
	for i, name := range issues {
		seeds[i] = idleRigSeed{name: name, roles: []claim.Role{claim.RoleImplementer}, pull: name == idleRigChecks}
		if plan, ok := plans[name]; ok {
			seeds[i].plan = &plan
		}
	}
	rig := newIdleRigWith(t, options, seeds...)
	rig.launchAll()
	return rig
}

// newIdleRigWith readies every part and boots the daemon, as newIdleWakeRig does, with what
// options asks beyond it and with the roles and plan each seed names. The boot starts the phase
// owner of each seed the rig does not hold back (idleRigSeed.heldBack), and that process can
// start before the boot returns, so a plan it reads at its start belongs on the seed
// (idleRigSeed.plan). It waits for no pod: its caller waits for them with launchAll.
func newIdleRigWith(t *testing.T, options idleRigOptions, seeds ...idleRigSeed) *idleWakeRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	if _, err := pool.Exec(context.Background(), idleRigSessionTable()); err != nil {
		t.Fatalf("make the session table the launchers look a resume up in: %v", err)
	}
	natsURL := testnats.URL(t)
	// The listener owns the notification stream: it creates it with its own subjects before the
	// daemon binds a consumer on it, which is the order a deployment rolls them in.
	listener := startIdleRigListener(t, natsURL, "idlerig", options.ListenerEnv...)
	cfg := workflowConfig(t, natsURL)
	cfg.PostgresDSN = pool.Config().ConnString()
	cfg.EnvoyURL = listener.url
	// One admission slot per issue of the rig, and a cap with room for them all: an issue the
	// daemon has not admitted is one its boot lingers closed.
	cfg.AdmissionCap = len(seeds) + 4
	// The worker stream listens on one port the rig holds through every restart (restart), so the
	// address each launcher was handed stays the daemon's.
	streamSocket, streamPort := heldSocket(t)
	cfg.WorkerStreamPort = streamPort
	// A tree a person closes lingers as it does in a deployment (`linger_hours`, 72 by default),
	// so its linger's end comes when a test brings it forward (endLinger) and not at once, which a
	// zero linger, the test configuration's, would make it: the close of INFRA-5602's s16, s21 and
	// s27 each wait on what the close leaves before the linger ends.
	cfg.Linger = idleRigLinger
	cfg.WorkerStopTimeout = idleRigStopGrace
	// Every launcher of the rig reaches that database through its generation's proxy, which
	// carries the launcher's own startup packet to it unchanged, so the password the rig's DSN
	// names has to be in the environment before the first launcher starts
	// (idleRigSessionPassword).
	idleRigSessionPassword(t, pool)
	cfg.Runtime = config.Runtime{Name: "kubernetes", Kubernetes: &config.Kubernetes{
		Namespace: sandboxNamespace, Image: idleRigImage, StorageClass: "standard", IssueVolume: "1Gi",
		Resources: config.DefaultResources(), RepositoryCache: config.DefaultRepositoryCache(),
		SessionStore: ompsessions.Store{Kind: ompsessions.StoreCloudSQLIAM,
			Database: ompsessions.Database{Instance: "legion-test:us-central1:sessions", Name: idleRigDatabase(t, pool), User: idleRigUser(t, pool)}},
		IdleRelease: config.IdleReleaseConfig{IdleMinutes: idleRigIdleMinutes, BackstopMinutes: idleRigBackstopMinutes},
	}}
	if options.configure != nil {
		options.configure(&cfg)
	}
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	// The rig's board lists the issues it holds: the daemon's boot lingers closed every recorded
	// issue Dispatch's listing does not name.
	board := newLiveDispatch(t, cfg.Project)
	board.lists = true
	cfg.DispatchURL = board.url
	rig := &idleWakeRig{t: t, cfg: cfg, board: board, pool: pool, natsURL: natsURL, js: workflowJetStream(t, natsURL),
		kube: newIssueSandboxAPI(), kubeconfigs: map[*issueSandboxAPI]string{}, agents: newIdleRigAgents(t, pool),
		listener: listener, records: record.NewStore(), project: project, logs: &syncBuffer{}, built: &built{}, options: options,
		streamSocket: streamSocket}
	if options.holdAPIPort {
		rig.apiSocket = takeHeldSocket(t, net.JoinHostPort(cfg.Bind, strconv.Itoa(cfg.Port)))
	}
	rig.pods = newIdleRigPods(t, func(string, string) (string, bool, bool) { return rig.address(), false, true },
		cfg.Runtime.Kubernetes.SessionStore.Database,
		func(context.Context, sessionproxy.Signer) (sessionproxy.Dialer, error) {
			return idleRigDialer{address: idleRigHostPort(t, pool)}, nil
		})
	keys := make([]string, len(seeds))
	for i := range seeds {
		keys[i] = cfg.Project + "-" + strconv.Itoa(i+1)
	}
	if options.workspaces {
		rig.work = newIdleRigWorkspaces(t, keys)
		rig.agents.setWorkspaces(func(pod string) (idleRigWorkspaceAnswer, bool) {
			// A role process names its pod by its issue (LEGION_ISSUE), the one name the runtime
			// gives an issue's roles.
			for _, seeded := range rig.issues {
				if seeded.key == pod {
					pod = seeded.pod
				}
			}
			live, ok := rig.work.running(pod)
			if !ok {
				return idleRigWorkspaceAnswer{}, false
			}
			issue := ""
			for _, seeded := range rig.issues {
				if seeded.pod == pod {
					issue = seeded.key
				}
			}
			return idleRigWorkspaceAnswer{Dir: live.dir, Issue: issue, Env: rig.work.env()}, true
		})
	}
	rig.kube.prefix = "a-"
	rig.serveCluster(rig.kube)
	if options.secondCluster {
		rig.second = newIssueSandboxAPI()
		rig.second.prefix = "b-"
		rig.serveCluster(rig.second)
	}
	// Boot reads runtime.kubernetes' kubeconfig whatever runtime it is given (readSandbox,
	// kubeClient), and with none it reads the pod's in-cluster credentials, so the rig names its
	// own stand-in API: it runs the same way outside a cluster as in one, and never holds a
	// credential of the cluster it runs in.
	rig.aimAt(rig.kube)
	if options.aimSecond {
		rig.aimAt(rig.second)
	}

	rig.clock = options.Clock
	if rig.clock == nil {
		rig.clock = stillClock{}
	}
	for i, seed := range seeds {
		tree := ""
		parent, child := options.Parents[seed.name]
		if !child {
			parent, child = idleRigChildOf[seed.name]
		}
		if child {
			tree = rig.issue(parent).key
		}
		rig.issues = append(rig.issues, rig.seed(seed, keys[i], i, tree))
	}
	if options.controllerPlan != nil {
		rig.agents.setPlan(idleRigControllerPod, string(claim.RoleController), *options.controllerPlan)
	}
	if options.BeforeBoot != nil {
		options.BeforeBoot(rig)
	}
	// The boot starts the role process of every pod of the rig at once, while awaitListenerReady
	// may start the listener again. A process that registered with the listener then would meet
	// a refused connection or the starting listener's 503 "service starting", and end. So every
	// role process waits before the listener until the daemon has read the listener ready.
	rig.agents.holdEnvoy(true)
	rig.boot()
	rig.awaitListenerReady()
	rig.agents.holdEnvoy(false)
	return rig
}

func (r *idleWakeRig) serveCluster(cluster *issueSandboxAPI) {
	r.t.Helper()
	cluster.serve(r.t)
	r.kubeconfigs[cluster] = writeKubeconfig(r.t, cluster.url, "test")
	cluster.onPodReady = func(pod, uid string, roles map[string]string) { r.podReady(cluster, pod, uid, roles) }
	cluster.onPodGone = func(pod string) { r.podGone(cluster, pod) }
	cluster.onSecret = r.pods.project
	cluster.run(r.t)
}

// aimAt names cluster's kubeconfig in the configuration, so the daemon's next boot reaches that
// cluster, as an operator moves a daemon by changing runtime.kubernetes.kubeconfig. It is called
// while no daemon runs, and gives the configuration a Kubernetes section of its own, since the
// stopped daemon's may still be read by what it left running.
func (r *idleWakeRig) aimAt(cluster *issueSandboxAPI) {
	r.t.Helper()
	kubeconfig, ok := r.kubeconfigs[cluster]
	if !ok {
		r.t.Fatal("the rig serves no such cluster")
	}
	k := *r.cfg.Runtime.Kubernetes
	k.Kubeconfig = kubeconfig
	r.cfg.Runtime.Kubernetes = &k
}

func (r *idleWakeRig) aimed() *issueSandboxAPI {
	r.t.Helper()
	for cluster, kubeconfig := range r.kubeconfigs {
		if kubeconfig == r.cfg.Runtime.Kubernetes.Kubeconfig {
			return cluster
		}
	}
	r.t.Fatalf("the configuration names the kubeconfig %s, which reaches no cluster of the rig", r.cfg.Runtime.Kubernetes.Kubeconfig)
	return nil
}

// listenerReports is every row of listener_reports, by the project each is filed under.
func (r *idleWakeRig) listenerReports() map[string]string {
	rows, err := r.pool.Query(context.Background(), "select project, ready_at from listener_reports")
	if err != nil {
		return map[string]string{"error": err.Error()}
	}
	defer rows.Close()
	held := map[string]string{}
	for rows.Next() {
		var project string
		var at time.Time
		if err := rows.Scan(&project, &at); err != nil {
			return map[string]string{"error": err.Error()}
		}
		held[project] = at.UTC().Format(time.RFC3339Nano)
	}
	return held
}

// awaitListenerReady waits until the daemon has read a `listener_ready` report of the Envoy
// listener, which is R7's gate: it releases nothing until it has. The listener publishes one at
// its start and every five minutes after, so a listener that came up before this daemon's durable
// consumer existed is started again, once that consumer is on the stream, rather than waited out.
// No role process may register with the listener meanwhile: newIdleRigWith holds them before it
// (idleRigAgents.holdEnvoy). A later call, after a restart of the daemon, finds the report the
// first daemon recorded and starts nothing.
func (r *idleWakeRig) awaitListenerReady() {
	r.t.Helper()
	// The listener's own log is printed by its cleanup when the test fails
	// (startIdleRigListenerOn), so this prints only what the daemon read of it.
	defer func() {
		if r.t.Failed() {
			r.t.Logf("listener_reports holds %v; this daemon's project token is %q and its project key is %q",
				r.listenerReports(), r.project, r.cfg.Project)
		}
	}()
	restarted := false
	idleRigEventually(r.t, "the daemon reading the Envoy listener's ready report", func() bool {
		var found bool
		if err := r.pool.QueryRow(context.Background(),
			"select exists(select 1 from listener_reports where project = $1)", r.project).Scan(&found); err != nil {
			r.t.Fatalf("read the listener's report: %v", err)
		}
		if found {
			return true
		}
		// A durable consumer this daemon has just created starts at the next message
		// (intake's createConsumer), so the report the listener published at its own start is
		// behind it. Once that consumer is on the stream, the listener is started again on the
		// socket the test holds, which publishes a fresh one that the consumer does see and
		// leaves every URL already handed out valid.
		if !restarted && r.daemonReadsWakes() {
			restarted = true
			socket, port := r.listener.socket, r.listener.port
			r.listener.stop()
			r.listener = startIdleRigListenerOn(r.t, r.natsURL, "idlerig", socket, port, r.options.ListenerEnv...)
			// The listener started again registers its stop after the cleanups that end the
			// daemon and the pods, so it would run before them: the pods' role processes would
			// end against a port the test holds with no listener behind it, and a call each makes
			// of the listener as it ends (idleRigRoleProcess.unregister) would wait there until
			// its launcher's stop grace killed it. Registered here, after that listener's, the
			// daemon and the pods stop first, while the listener still runs, as they do when no
			// listener was started again.
			r.t.Cleanup(r.stopDaemonAndPods)
		}
		return false
	})
}

// daemonReadsWakes is whether the daemon's durable consumer of the listener's wake reports
// (intake's wakeConsumerName) is on the listener's stream, so a report published from now on
// reaches it. A read that fails is logged and answers false, so the caller's wait bound decides.
func (r *idleWakeRig) daemonReadsWakes() bool {
	r.t.Helper()
	_, err := r.js.Consumer(context.Background(), "ENVOY_NOTIFICATIONS", "legion-go-"+r.cfg.Project+"-wake")
	switch {
	case err == nil:
		return true
	case errors.Is(err, jetstream.ErrConsumerNotFound):
		return false
	}
	r.t.Logf("read the daemon's consumer of the listener's wake reports: %v", err)
	return false
}

// stopDaemonAndPods stops the daemon and then every pod's launchers, the order the rig's own
// cleanups stop them in (boot, newIdleRigPods); each is a no-op once done.
func (r *idleWakeRig) stopDaemonAndPods() {
	r.stopDaemon()
	r.pods.stopAll()
}

// issue is the seeded issue the test calls name.
func (r *idleWakeRig) issue(name string) idleRigIssue {
	r.t.Helper()
	for _, issue := range r.issues {
		if issue.name == name {
			return issue
		}
	}
	r.t.Fatalf("the rig seeded no issue called %s", name)
	return idleRigIssue{}
}

// launchAll waits until every seeded issue's pod runs its roles, in order, passing over an issue
// the rig holds back (idleRigSeed.heldBack), and resumes each role the boot does not start
// (launch). It is apart from newIdleRigWith so a caller can do slow work meanwhile (buildLegion),
// and can set the plan of a role the boot does not start before launch resumes it;
// newIdleWakeRig calls it before it returns.
func (r *idleWakeRig) launchAll() {
	r.t.Helper()
	for _, issue := range r.issues {
		if issue.heldBack != nil {
			continue
		}
		r.launch(issue)
	}
}

// idleRigDatabase and idleRigUser are the rig's own database and login, which its launchers'
// session proxies carry the generation's session lookup to.
func idleRigDatabase(t *testing.T, pool *store.Pool) string {
	t.Helper()
	return pool.Config().ConnConfig.Database
}

func idleRigUser(t *testing.T, pool *store.Pool) string {
	t.Helper()
	return pool.Config().ConnConfig.User
}

// idleRigSessionPassword checks that the rig's database password is where a launcher's own session
// client finds it, libpq's PGPASSWORD, which is the only place left for one: that client builds its
// URL from the endpoint alone (ompsessions.Endpoint.ClientURL), which carries no password, and the
// generation's proxy is a byte copy that hands the client's startup packet to the server
// unchanged, so a server that asks for one refuses the login (`failed SASL auth`, SQLSTATE
// 28P01) however the proxy's upstream was dialed. A pod's Cloud SQL asks for none — the
// connector mints the login as it dials and no password is ever written into a pod
// (internal/sessionproxy) — so this is the rig's stand-in for that identity and no production
// path reads it, as internal/launcher's sessionDatabaseAt is for that package's tests. TestMain
// puts it there once for the whole test binary, from LEGION_TEST_PG_DSN, the server and login
// every rig's database is cloned on, so the rigs run beside each other, which a t.Setenv refuses;
// this check fails a rig whose database is on another login. A trust-authenticated server, which
// this repository's own pod serves, names no password, and an empty PGPASSWORD is no setting at
// all (pgx's parseEnvSettings keeps only what is non-empty), so the rig runs the same against
// either.
func idleRigSessionPassword(t *testing.T, pool *store.Pool) {
	t.Helper()
	if os.Getenv("PGPASSWORD") != pool.Config().ConnConfig.Password {
		t.Fatal("PGPASSWORD does not hold the password of the rig's database: TestMain sets it from LEGION_TEST_PG_DSN, and the rig's database is on another login")
	}
}

// idleRigHostPort is the rig's Postgres as a dialable address, which the session proxy's upstream
// dialer connects to.
func idleRigHostPort(t *testing.T, pool *store.Pool) string {
	t.Helper()
	conn := pool.Config().ConnConfig
	return conn.Host + ":" + strconv.Itoa(int(conn.Port))
}

// address is the worker stream the daemon bound, which every launcher dials.
func (r *idleWakeRig) address() string {
	r.built.mu.Lock()
	defer r.built.mu.Unlock()
	return r.built.address
}

// idleRigControllerPod is what the rig calls the project controller's pod among its role processes
// (idleRigAgents' keys): a controller's role is given no issue to name its pod by, only
// LEGION_CONTROLLER (sandbox's controllerPod.agentEnv), and a project runs one.
const idleRigControllerPod = "controller"

// podReady starts the pod's launchers, for the roles the rig gave the issue a claim of and each
// role outside Legion's six (claim.IsPlanRoleName) whose claim the pod holds, which only a test
// that records it in the issue's plan gives a claim — or the
// controller's, for the project controller's pod — once the pod's workspace is provisioned where
// the rig makes workspaces, and records where each launcher writes its generations so the role
// process can be handed its boot token. An issue pod starts its root architect's launcher too,
// beside the roles of its seed: that architect has a claim only where a seed names it or a subtest
// starts it (the wakes of a closed tree's root architect, whose woken process must get the message
// sent to its role topic). The pod of an issue the rig holds back
// (idleRigSeed.heldBack) readies nothing and starts no launcher until the test lets it start
// (letStart), or at all when the pod goes first.
func (r *idleWakeRig) podReady(cluster *issueSandboxAPI, pod, uid string, roles map[string]string) {
	key := pod
	var issue *idleRigIssue
	for i := range r.issues {
		if r.issues[i].pod == pod {
			issue = &r.issues[i]
			key = issue.key
		}
	}
	keep := []claim.Role{claim.RoleImplementer, claim.RoleArchitect}
	switch {
	case issue != nil:
		keep = append(slices.Clone(issue.roles), claim.RoleArchitect)
	case pod == sandbox.SandboxName(claim.ControllerToken(r.project)):
		key, keep = idleRigControllerPod, []claim.Role{claim.RoleController}
	}
	wanted := map[string]string{}
	for _, role := range keep {
		if token, ok := roles[string(role)]; ok {
			wanted[string(role)] = token
		}
	}
	for role, token := range roles {
		if claim.IsPlanRoleName(claim.Role(role)) {
			wanted[role] = token
		}
	}
	var prepare func(context.Context) error
	if r.work != nil && issue != nil {
		disk, issueKey := cluster.diskID(pod), issue.key
		prepare = func(ctx context.Context) error { return r.work.provision(ctx, cluster.prefix, disk, pod, issueKey) }
	}
	if issue != nil && issue.heldBack != nil {
		ready, heldBack := prepare, issue.heldBack
		prepare = func(ctx context.Context) error {
			select {
			case <-heldBack:
			case <-ctx.Done():
				return ctx.Err()
			}
			if ready == nil {
				return nil
			}
			return ready(ctx)
		}
	}
	r.pods.podReady(cluster.prefix, pod, uid, wanted, prepare, func(role, dir string, _ *idleRigPodProcesses) { r.agents.setPrivate(key, role, dir) })
}

func (r *idleWakeRig) podGone(cluster *issueSandboxAPI, pod string) {
	r.pods.podGone(cluster.prefix, pod)
	if r.work != nil {
		r.work.podGone(cluster.prefix, pod)
	}
}

// seed records one issue, its tree's lifecycle and a suspended claim of each of its roles, as
// check_wake_test.go's rig seeds a claim the daemon will resume. The issue is its own tree root,
// or, where parent names the root it is a child of (idleRigChildOf, idleRigOptions.Parents), a
// child in that root's tree, which holds no slot and opens no lifecycle of its own: its claims
// bind the root's. Either is in the workflow at `implementing`, so the idle rule reads a live tree
// and the backstop has a phase worker to arm for (workflow.BackstopRole); the daemon's boot starts
// its implementer, the phase's owner, and a role of any other kind waits for the operator's resume
// (launch). The claims of an issue the rig holds back (idleRigSeed.heldBack) are suspended by an
// operator, which no boot starts.
func (r *idleWakeRig) seed(seed idleRigSeed, key string, index int, parent string) idleRigIssue {
	r.t.Helper()
	tree, root := key, parent == ""
	var above *string
	if !root {
		tree, above = parent, &parent
	}
	r.board.place(key, "in_progress", parent, root)
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, r.cfg.PostgresDSN)
	if err != nil {
		r.t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, r.records, record.Issue{
			Key: key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Project: r.cfg.Project,
			Tree: tree, Parent: above, Title: "An idle pod", Phase: phase.Implementing, Generation: 1, Status: "in_progress",
			HandedOver: root, Rank: "U",
		}, phase.Implementing); err != nil {
			return err
		}
		if !root {
			return nil
		}
		if err := r.records.PutSlot(ctx, tx, record.Slot{Issue: key, Index: index, AdmittedAt: time.Now()}); err != nil {
			return err
		}
		if !seed.pull {
			return nil
		}
		return r.records.PutPullRequest(ctx, tx, record.PullRequest{
			Issue: key, Repo: liveRepo, Number: idleRigPullNumber(key), Branch: "legion/" + key,
			HeadSHA: idleRigHead(key), HeadUpdatedAt: time.Now().Add(-time.Hour).UTC(), State: record.PullRequestOpen,
		})
	}); err != nil {
		r.t.Fatalf("record issue %s: %v", key, err)
	}
	if root {
		if _, err := st.OpenTreeLifecycle(ctx, r.project, key, treelifecycle.AuthorityWorkflow); err != nil {
			r.t.Fatalf("open the lifecycle of %s: %v", key, err)
		}
	}
	suspendedBy := supervise.SuspendedByDaemon
	if seed.heldBack {
		suspendedBy = supervise.SuspendedByOperator
	}
	var pod string
	for _, role := range seed.roles {
		token, err := claim.NewToken(r.project, key, role)
		if err != nil {
			r.t.Fatal(err)
		}
		if _, err := st.AdmitClaim(ctx, supervise.Claim{
			Token: token, Project: r.project, Tree: tree, Issue: key, Role: role, Generation: 1,
			State: supervise.StateSuspended, SuspendedBy: suspendedBy,
		}); err != nil {
			r.t.Fatalf("record the suspended %s of %s: %v", role, key, err)
		}
		writePrompt(r.t, r.cfg, token)
		if seed.plan != nil {
			r.agents.setPlan(key, string(role), *seed.plan)
		}
		pod = sandbox.SandboxName(token)
	}
	issue := idleRigIssue{name: seed.name, key: key, tree: tree, pod: pod, role: seed.roles[0], roles: slices.Clone(seed.roles)}
	if seed.heldBack {
		issue.heldBack = make(chan struct{})
	}
	return issue
}

// idleRigPullNumber is the pull request number of an issue, derived from its key so each issue has
// one of its own.
func idleRigPullNumber(key string) int {
	sum := 0
	for _, b := range []byte(key) {
		sum = (sum*31 + int(b)) % 9000
	}
	return 1000 + sum
}

// idleRigHead is the commit at the head of an issue's pull request, which its CI settlement names.
func idleRigHead(key string) string {
	head := ""
	for len(head) < 40 {
		head += fmt.Sprintf("%x", key)
	}
	return head[:40]
}

// github is the GitHub REST API the rig's daemon reads: idleRigGitHub over the pull request of each
// issue options.reviewedPulls names, and over none where it names none.
func (r *idleWakeRig) github() string {
	r.t.Helper()
	pulls := map[int]string{}
	for _, name := range r.options.reviewedPulls {
		issue := r.issue(name)
		pulls[idleRigPullNumber(issue.key)] = issue.key
	}
	return idleRigGitHub(r.owner(), pulls)
}

// idleRigGitHub is GitHub's REST API answering what repositoriesGitHub answers, each repository
// with default branch main and a launch's reads of its role file (answerRoleFileRead), and each
// pull request of pulls, a pull request number to its issue's key, open on its issue's branch at
// its head (idleRigHead) on a base tip of its own, from which a reviewer's launch reads its base
// (readReviewBase). Every other request is answered 404.
func idleRigGitHub(t *testing.T, pulls map[int]string) string {
	t.Helper()
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		rest, isRepository := strings.CutPrefix(req.URL.Path, "/repos/")
		parts := strings.Split(rest, "/")
		if req.Method == http.MethodGet && isRepository && len(parts) == 2 {
			_, _ = io.WriteString(w, `{"full_name":"`+parts[0]+"/"+parts[1]+`","default_branch":"main"}`)
			return
		}
		if answerRoleFileRead(w, req) {
			return
		}
		number := 0
		if req.Method == http.MethodGet && isRepository && len(parts) == 4 && parts[2] == "pulls" {
			number, _ = strconv.Atoi(parts[3])
		}
		key, known := pulls[number]
		if !known {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
			return
		}
		repo := parts[0] + "/" + parts[1]
		_, _ = fmt.Fprintf(w, `{"number":%d,"state":"open","head":{"ref":%q,"sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main","sha":%q,"repo":{"full_name":%q}},"mergeable":true,"mergeable_state":"clean"}`,
			number, "legion/"+key, idleRigHead(key), repo, idleRigHead("the base of "+key), repo)
	}})
}

// boot runs the daemon over the rig until the test ends, returning once it answers /healthz. The
// runtime it is given is the real Sandbox runtime over the rig's Kubernetes API.
func (r *idleWakeRig) boot() {
	r.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	// The log's writer is taken here, on the test's own goroutine, and not in the goroutine
	// below. Taking it registers the cleanup that prints the log's tail, and cleanups run in the
	// reverse of the order they were registered in: registered before r.stopDaemon below, the
	// tail is printed after the daemon has stopped, so it carries the shutdown's own lines and it
	// sees a failure the stop itself raised. Taken in the goroutine, it would usually be
	// registered after r.stopDaemon and so run before it, printing a log that ends where the
	// shutdown begins, or none at all when the stop is what failed.
	logger := slog.New(slog.NewJSONHandler(io.MultiWriter(r.logs, r.logFile()), &slog.HandlerOptions{Level: slog.LevelDebug}))
	o := overrides{
		listen: heldListen, streamListen: heldSocketListen(r.streamSocket, r.cfg.WorkerStreamPort), runtime: r.newRuntime,
		clock: r.clock, idleTick: idleRigTick, orphanSweep: r.options.orphanSweep,
		entrySweep: r.options.entrySweep, outboxSweep: idleRigOutboxSweep,
		workflowTokens: idleRigAppTokens{workflowTokenRecorder: &workflowTokenRecorder{}}, githubAPI: r.github(), owedRest: testOwedPassRest,
		// The still clock fires no timer, and the pod start gate ends a role's session load on a
		// timer a settle after its registration (supervise.PodStarts), so on it the second role of
		// a pod would never start. The gate runs on the wall clock, as in a deployment.
		podStartClock: supervise.RealClock{},
		podLoadSettle: r.options.podLoadSettle,
		releaseTiming: r.options.releaseTiming,
	}
	if r.options.holdAPIPort {
		o.listen = heldSocketListen(r.apiSocket, r.cfg.Port)
	}
	go func() {
		done <- run(ctx, r.cfg, logger, bootEnviron(r.cfg, o))
	}()
	r.stopMu.Lock()
	r.stop, r.done = cancel, done
	r.stopMu.Unlock()
	r.owner().Cleanup(r.stopDaemon)
	awaitHealthz(r.t, r.cfg, done)
	transport := &http.Transport{}
	r.owner().Cleanup(transport.CloseIdleConnections)
	// Every request the rig makes of the daemon carries a replyContext of its own (daemon.request)
	// and no timeout of the client's own: an answer a loaded machine makes slow is waited for, and a
	// poll that asks the daemon as it gives up still has its answer.
	r.api = &daemon{t: r.t, cfg: r.cfg, transport: transport, client: &http.Client{Transport: transport},
		base: "http://127.0.0.1:" + strconv.Itoa(r.cfg.Port)}
	r.api.stopped.Store(true)
}

// owner is the test the rig was made for, which every cleanup of the rig is registered on: a step
// of that test run as a subtest of its own (step) is where a failure is reported, but what the
// step starts — a daemon, a listener's connections, a log — outlives it.
func (r *idleWakeRig) owner() *testing.T {
	if r.root != nil {
		return r.root
	}
	return r.t
}

// step runs one step of the test that made the rig as a named subtest of it, with the rig's waits
// and reads failing that subtest. What the step starts is still the owner's, and outlives it.
func (r *idleWakeRig) step(name string, f func(t *testing.T)) bool {
	owner := r.owner()
	return owner.Run(name, func(t *testing.T) {
		r.root, r.t, r.api.t = owner, t, t
		defer func() { r.t, r.api.t = owner, owner }()
		f(t)
	})
}

// logFile keeps a copy of the daemon's log beside the test, under the test's own temporary
// directory, which Go removes when the test ends whether it passed or failed: a finished run
// leaves no log behind. The file is still worth naming while the test runs, and the cleanup
// closes it and, when the test failed, prints the end of it into the test's own output, which Go
// shows for a failing test. That is where a failure's diagnosis is read now, the file itself
// being gone by the time anyone looks. It is called on the test's own goroutine, because the
// order its cleanup runs in is the order that call is made in (boot).
func (r *idleWakeRig) logFile() io.Writer {
	r.t.Helper()
	if r.daemonLog == nil {
		// TempDir registers the directory's removal the first time it is called, and cleanups run
		// in the reverse of the order they were registered in, so the cleanup below is registered
		// after this call: it reads the file while the directory holding it is still there.
		file, err := os.CreateTemp(r.t.TempDir(), "lgdaemon-*.log")
		if err != nil {
			r.t.Fatal(err)
		}
		r.t.Cleanup(func() {
			_ = file.Close()
			if !r.t.Failed() {
				return
			}
			tail, omitted, err := idleRigLogTail(file.Name())
			switch {
			case err != nil:
				r.t.Logf("the daemon's log %s could not be read back: %v", file.Name(), err)
			case tail == "":
				r.t.Logf("the daemon's log %s is empty: the daemon wrote nothing to it", file.Name())
			case omitted > 0:
				r.t.Logf("the daemon's log, its last %d bytes, %d earlier bytes left out; the rig's own diagnosis prints the last 40 lines of this same log, which are the end of what follows:\n%s",
					len(tail), omitted, tail)
			default:
				r.t.Logf("the daemon's log, whole, %d bytes:\n%s", len(tail), tail)
			}
		})
		r.t.Logf("the daemon's log: %s, a file the run removes when the test ends; a test that fails prints its last %d bytes instead",
			file.Name(), idleRigLogTailBytes)
		r.daemonLog = file
	}
	return r.daemonLog
}

// idleRigLogTailBytes is how much of the daemon's log a failing test prints. The whole log of a
// long run is a quarter of a megabyte, which nobody reads in CI output, while the last 32 KiB is
// the stretch the failure happened in and is still several times the 40 lines diagnose prints of
// the same log, so the two read as a wide window and the close one inside it.
const idleRigLogTailBytes = 32 << 10

// idleRigLogTail reads the last idleRigLogTailBytes of the named file, returning them and how
// many bytes it left out before them. It starts after the first newline in that window, so the
// text begins with a whole log line rather than half of one, and the count it returns says how
// much of the log the reader is not being shown.
func idleRigLogTail(name string) (tail string, omitted int64, err error) {
	file, err := os.Open(name)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = file.Close() }()
	size, err := file.Seek(0, io.SeekEnd)
	if err != nil {
		return "", 0, err
	}
	at := size - idleRigLogTailBytes
	if at < 0 {
		at = 0
	}
	window := make([]byte, size-at)
	if _, err := file.ReadAt(window, at); err != nil {
		return "", 0, err
	}
	text := string(window)
	if at > 0 {
		if newline := strings.IndexByte(text, '\n'); newline >= 0 {
			at += int64(newline) + 1
			text = text[newline+1:]
		}
	}
	return text, at, nil
}

// stopDaemon stops the running daemon, if one runs, and waits for its run to return with
// testwait.Receive: a stop a loaded machine makes slow is waited for, and a run that never returns
// fails by name when testwait.Receive gives up.
func (r *idleWakeRig) stopDaemon() {
	r.stopMu.Lock()
	stop, done := r.stop, r.done
	r.stop, r.done = nil, nil
	r.stopMu.Unlock()
	if stop == nil {
		return
	}
	stop()
	if err := testwait.Receive(r.t, "the daemon's run to return after its stop", done); err != nil {
		r.t.Errorf("run: %v", err)
	}
}

// restart stops the daemon and boots it again on the same store and the same worker stream port,
// as a deployment's restart does: the launchers of a pod built before it reach the new daemon at
// the address they were handed (streamSocket). A rig that holds its API port
// (idleRigOptions.holdAPIPort) boots again on that socket too, the port the stopped daemon served,
// which its role processes still name; any other boots on a fresh one. The wakes the listener
// reported while it was down are on its durable consumer, which is what makes them wait for it
// rather than be lost.
func (r *idleWakeRig) restart() {
	r.t.Helper()
	r.stopDaemon()
	if !r.options.holdAPIPort {
		rebindHeldPorts(r.t, &r.cfg)
	}
	r.boot()
}

// newRuntime is the runtime factory the daemon boots with: the real Sandbox runtime
// (sandbox.New) over the rig's Kubernetes API, with the worker stream, the boot's reader of a
// claim's App, the store and connection directory the boot hands it, and the rig's own tools — a
// `legion` that is the role process stand-in, and an agent command it never has to run.
func (r *idleWakeRig) newRuntime(ctx context.Context, listener *stream.Listener, address string, tokens appauth.Source, roleApps appauth.RoleApps,
	_ func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, _ func() []ghrepo.Repository,
	held func() bool,
) (legionruntime.Runtime, error) {
	r.built.mu.Lock()
	r.built.address = address
	r.built.mu.Unlock()
	k := *r.cfg.Runtime.Kubernetes
	opts, err := rigSandboxOptions(r.cfg, k, r.project, lookup(nil), slog.New(slog.NewJSONHandler(r.logs, nil)))
	if err != nil {
		return nil, fmt.Errorf("sandboxOptions: %w", err)
	}
	tools := r.toolsDir()
	// The boot's one reader of a role's App, as the daemon's own factory hands it to the runtime
	// it builds (sandboxRuntime): the issue roles of each pod and the gh files below read it.
	opts.Conns, opts.StreamURL, opts.Store, opts.RoleApps, opts.ProjectReleaseHolds = listener, address, st, roleApps, held
	opts.Tokens = idleRigTokens{}
	// Every role's gh bundle built as the daemon builds it over the boot's reader of a role's App
	// (appauth.GitHubBundles, opts.RoleApps): the review App's or the implement App's over
	// liveRepo's owner, the rig's one, so a role the issue's plan defines takes the bundle of its
	// App as each of Legion's roles does.
	opts.GitHubBundles = appauth.GitHubBundles(idleRigBundleTokens{}, func(repo ghrepo.Repository) bool { return strings.EqualFold(repo.String(), liveRepo) },
		ghrepo.Renames{}, nil, nil, opts.RoleApps, opts.Log)

	// The controller's own bundle, which its launch and its refresh both ask for by owner
	// (sandbox.Options.ControllerCredential, appauth.ControllerCredential): the review App's, over
	// liveRepo's owner, the rig's one.
	opts.ControllerCredential = func(_ context.Context, defaultOwner string) (ghconfig.Bundle, error) {
		rendered := ghconfig.Render("ghs_idle_rig", string(appauth.Review), time.Now().Add(time.Hour))
		owner := strings.Split(liveRepo, "/")[0]
		if defaultOwner != "" {
			owner = defaultOwner
		}
		return ghconfig.Bundle{Default: owner, Dirs: map[string]ghconfig.Rendered{owner: rendered}}, nil
	}
	// The directories the pods' gh is built from, which sandbox.New now requires
	// (checkSupervision) and the runtime reads a running pod's gh projection against: the rig's
	// issues are all on liveRepo, so its owner's directory is the whole set.
	opts.GitHubDirs = func(ghrepo.Repository, []appauth.AppRole) []string {
		return []string{strings.Split(liveRepo, "/")[0]}
	}
	opts.CacheRepositories = func() []ghrepo.Repository { return nil }
	opts.Tools.Legion = idleRigLegionTool(r.t, tools, r.agents.url)
	opts.Agent = idleRigAgentTool(r.t, tools)
	opts.DaemonURL = r.cfg.DaemonURL
	opts.EnvoyURL = r.cfg.EnvoyURL
	// The runtime reaches the cluster the configuration's kubeconfig names, through kubeClient as
	// the daemon's own boot reaches it (readSandbox), so aiming the rig's configuration at another
	// cluster (aimAt) is what moves the daemon. The stand-in decodes and encodes JSON alone
	// (sandboxRESTConfig).
	restConfig, err := kubeClient(k)
	if err != nil {
		return nil, err
	}
	restConfig.ContentType, restConfig.AcceptContentTypes = "application/json", "application/json"
	rt, err := sandbox.New(ctx, restConfig, opts)
	if err != nil {
		return nil, fmt.Errorf("sandbox.New: %w", err)
	}
	listener.SetLauncherResolver(rt.LauncherResolver())
	_ = tokens
	return rt, nil
}

// toolsDir holds the rig's `legion` and `omp` stand-ins, made once for the test. The longest
// path written under it is the `legion` stand-in (idleRigLegionTool).
func (r *idleWakeRig) toolsDir() string {
	r.t.Helper()
	r.stopMu.Lock()
	defer r.stopMu.Unlock()
	if r.toolsPath == "" {
		r.toolsPath = testtmp.Dir(r.t, "legion")
	}
	return r.toolsPath
}

// idleRigAppTokens is the package's workflow token source with one thing filled in: each lease's
// git identity carries an email as well as a login, as a real App's lease carries
// `<id>+<login>@users.noreply.github.com` (appauth.GitIdentity), which a launch hands its role as
// its commit identity.
type idleRigAppTokens struct{ *workflowTokenRecorder }

func (t idleRigAppTokens) Token(ctx context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	lease, err := t.workflowTokenRecorder.Token(ctx, role, owner)
	if err != nil {
		return lease, err
	}
	lease.Identity.Email = "1+" + lease.Identity.Name + "@users.noreply.github.com"
	return lease, nil
}

// idleRigTokens mints the provisioning token a pod's workspace fetch clones with; a public
// repository needs none, and no pod of this rig clones anything.
type idleRigTokens struct{}

func (idleRigTokens) Token(context.Context, ghrepo.Repository) (string, error) {
	return "idle-rig-provision", nil
}

// idleRigBundleTokens is the App token source the rig's gh bundles are built over
// (appauth.GitHubBundles): each App installed on liveRepo's owner alone, leasing a placeholder
// token for an hour.
type idleRigBundleTokens struct{}

func (idleRigBundleTokens) Token(context.Context, appauth.AppRole, string) (appauth.Lease, error) {
	return appauth.Lease{Token: "ghs_idle_rig", ExpiresAt: time.Now().Add(time.Hour)}, nil
}

func (t idleRigBundleTokens) ReadToken(ctx context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	return t.Token(ctx, role, owner)
}

func (idleRigBundleTokens) InstalledOwners(context.Context, appauth.AppRole) ([]string, error) {
	return []string{strings.Split(liveRepo, "/")[0]}, nil
}

// launch waits until the issue's pod runs each of its roles: each role's process registered, and
// its claim ready, working or idle. A session's first activity report comes just after the ready
// and is not waited for (quiet says what that leaves for a stop made at once). The daemon starts
// the implementer of an admitted issue whose phase is its own, so nothing here asks for that
// launch; a claim still suspended — another role, which no boot starts, or one a boot left
// suspended — is nudged with the operator's resume.
func (r *idleWakeRig) launch(issue idleRigIssue) {
	r.t.Helper()
	defer func() {
		if r.t.Failed() {
			r.t.Log(r.diagnose())
		}
	}()
	nudged := map[claim.Role]time.Time{}
	idleRigEventually(r.t, "the pod of "+issue.key+" running its roles, registered and ready", func() bool {
		claims := r.api.claims()
		up := true
		for _, role := range issue.roles {
			token := r.roleToken(issue, role)
			state := listedClaim(r.t, claims, token)
			if idleRigWorking(state.State) && r.agents.role(issue.key, string(role)).Registered > 0 {
				continue
			}
			up = false
			if state.State == string(supervise.StateSuspended) && time.Since(nudged[role]) > 3*time.Second {
				nudged[role] = time.Now()
				r.api.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/resume", nil, true)
			}
		}
		return up
	})
}

// diagnose is what a failure of the rig prints: the launchers' own log and the last of the
// daemon's, which is where a pod that never came up says why.
func (r *idleWakeRig) diagnose() string {
	daemonLog := strings.Split(strings.TrimSpace(r.logs.String()), "\n")
	if len(daemonLog) > 40 {
		daemonLog = daemonLog[len(daemonLog)-40:]
	}
	return "launchers:\n" + r.pods.log() + "\ndaemon:\n" + strings.Join(daemonLog, "\n")
}

// idleRigWorking is whether a claim's state is one a live role process is behind: waiting for
// work, in a turn, or between turns. A woken role passes through all three, and its pod becomes
// idle again a minute later, so a wait on one of them alone would miss it.
func idleRigWorking(state string) bool {
	switch supervise.ClaimState(state) {
	case supervise.StateReady, supervise.StateWorking, supervise.StateIdle:
		return true
	}
	return false
}

// token is the claim token of the issue's role, the one that owns its phase.
func (r *idleWakeRig) token(issue idleRigIssue) claim.Token {
	r.t.Helper()
	return r.roleToken(issue, issue.role)
}

// roleToken is the claim token of role on the issue.
func (r *idleWakeRig) roleToken(issue idleRigIssue, role claim.Role) claim.Token {
	r.t.Helper()
	token, err := claim.NewToken(r.project, issue.key, role)
	if err != nil {
		r.t.Fatal(err)
	}
	return token
}

// markPrompts records how many tasks each role has been given, which newPrompts counts from: the
// daemon's boot starts the implementer of an admitted issue whose phase is its own and gives it
// that phase's task, so a role of the rig has already been prompted once before its pod is ever
// released.
func (r *idleWakeRig) markPrompts() {
	r.baseline = map[string]int{}
	for _, issue := range r.issues {
		r.baseline[issue.key] = len(r.agents.prompts(issue.key, string(issue.role)))
	}
}

// newPrompts is every task the issue's role has been given since markPrompts.
func (r *idleWakeRig) newPrompts(issue idleRigIssue) []idleRigMessage {
	prompts := r.agents.prompts(issue.key, string(issue.role))
	from := r.baseline[issue.key]
	if from > len(prompts) {
		return nil
	}
	return prompts[from:]
}

// quiet back-dates when every claim of the project was last written, so the next pass of the
// daemon's idle tick reads a pod that has done nothing for longer than the idle period. Every row
// is moved, a row whose session has reported nothing (activity_at null) among them: an operator's
// stop that lands before the session's first report (launch does not wait for it) leaves such a
// row on a retired claim, and the release of a pod no claim owns measures the period against that
// row as against any other (pods.IdleView.QuietSince). Left out, the row kept the moment of the
// stop, so that release waited the idle period out on the wall clock, which was longer than the
// rig's wait for it when each wait had a span of its own (CI run 44911423665), and now makes the
// row wait that period out for nothing. The idle rule's decision is not moved by it: it keeps a
// live claim whose session has reported nothing since its last turn whatever the row's time
// (workflow.IdleRelease, IdleHoldUnreported). What such a pod can gain is a hold row, which the
// daemon records only for a pod past the quiet period (recordKeptPod); no row of this rig reads
// that hold. The session's own report is left as the session wrote it, because the rule reads it
// against that session's last turn and not against the clock. The rule reads the claim rows and
// nothing else (pods.IdleView), so the rows are the clock it is measured against.
func (r *idleWakeRig) quiet() {
	r.t.Helper()
	if _, err := r.pool.Exec(context.Background(),
		`update claims set updated_at = now() - interval '30 minutes'
		 where project = $1`, r.project); err != nil {
		r.t.Fatalf("back-date the project's claims: %v", err)
	}
}

// quietIssues is quiet for the claims of the given issues alone.
func (r *idleWakeRig) quietIssues(issues ...idleRigIssue) {
	r.t.Helper()
	keys := make([]string, 0, len(issues))
	for _, issue := range issues {
		keys = append(keys, issue.key)
	}
	if _, err := r.pool.Exec(context.Background(),
		`update claims set updated_at = now() - interval '30 minutes'
		 where project = $1 and issue = any($2)`, r.project, keys); err != nil {
		r.t.Fatalf("back-date the claims of %v: %v", keys, err)
	}
}

// quietWritten is quietIssues for only the rows of those claims written since they were last
// back-dated: a row already back-dated is older than any moment it could be moved to, so it is
// left as it is, and a wait may ask this at every poll while writing only what a role or the
// daemon wrote since.
func (r *idleWakeRig) quietWritten(issues ...idleRigIssue) {
	r.t.Helper()
	keys := make([]string, 0, len(issues))
	for _, issue := range issues {
		keys = append(keys, issue.key)
	}
	if _, err := r.pool.Exec(context.Background(),
		`update claims set updated_at = now() - interval '30 minutes'
		 where project = $1 and issue = any($2) and updated_at > now() - interval '30 minutes'`, r.project, keys); err != nil {
		r.t.Fatalf("back-date the claims of %v written since their last back-dating: %v", keys, err)
	}
}

// keepListenerGateShut ages the project's `listener_reports` row past the window the daemon
// reads it in, which shuts the one gate the idle release passes before it takes a pod
// (workflowRuntime.listenerLive, listenerReadyWindow), and keeps every report written after it
// aged until the test ends. The release of a pod no claim owns runs outside that gate, so a pass
// made with the gate shut is the one case that tells the two rules apart: it releases a pod no
// role can use and holds every idle one.
//
// The gate is kept shut by a trigger in the rig's database, and that is what makes it sound. The
// rig runs a real Envoy listener and cannot leave it out — the listener owns the notification
// stream the daemon binds its consumer on — and that listener publishes a ready report every five
// minutes, which the daemon writes into this very row while it decides every pod on a ticker of
// its own (idleRigTick). The trigger back-dates each row as it is inserted or updated, in the
// statement that writes it, so no write of a report leaves the row fresh for any read of the
// daemon's, however its ticks fall against the listener's reports. The trigger names no project,
// because the database is the rig's alone: isolatedOutboxPool clones one for each test, so
// nothing outside this rig writes the table or reads it. The trigger is made before the row is
// aged, so a report written between the two statements is aged as well. The ageing is the one
// quiet makes of the claim rows: the daemon reads this row against its own clock and nothing
// else.
//
// It returns only once a pass of the daemon's idle tick has read the gate shut, which the
// daemon's line idleRigGateTooOld says: a pass reads the gate once, at its start
// (workflowRuntime.releaseIdlePods), and then decides each pod in turn, which takes seconds on a
// loaded machine, so a pass that read the gate open just before the ageing goes on releasing pods
// after it. The line is logged only by a pass that read the gate shut, and the passes run one at a
// time (workflowRuntime.tickIdle), so once the count of that line has grown past the count taken
// before the trigger, every pass that could have read the gate open has ended.
func (r *idleWakeRig) keepListenerGateShut() {
	r.t.Helper()
	gated := r.logged(idleRigGateTooOld, nil)
	if _, err := r.pool.Exec(context.Background(), `
		create function idle_rig_age_listener_report() returns trigger language plpgsql as $$
		begin
			new.ready_at := now() - interval '30 minutes';
			return new;
		end
		$$;
		create trigger idle_rig_listener_gate_shut before insert or update on listener_reports
			for each row execute function idle_rig_age_listener_report();`); err != nil {
		r.t.Fatalf("make every listener report of the rig's database aged as it is written: %v", err)
	}
	aged, err := r.pool.Exec(context.Background(),
		`update listener_reports set ready_at = now() - interval '30 minutes' where project = $1`, r.project)
	if err != nil {
		r.t.Fatalf("age the Envoy listener's report of %s: %v", r.project, err)
	}
	if aged.RowsAffected() == 0 {
		r.t.Fatalf("there is no listener report of %s to age: the daemon has read none, so a pass made now is held by a gate this test did not shut",
			r.project)
	}
	idleRigEventually(r.t, "a pass of the daemon's idle tick reading the listener gate shut (its line \""+idleRigGateTooOld+"\")", func() bool {
		return r.logged(idleRigGateTooOld, nil) > gated
	})
}

// awaitReleased waits for every issue's claim to be suspended with the source `released` and its
// pod, and the pod's Sandbox, to be gone. One pass of the daemon's own idle tick decides them
// all, so they are waited for together.
//
// A failure names where every pod of the rig stands, beside the launchers' log and the daemon's.
// The pass this waits for walks the claims that are not already failed, retired or suspended
// (store.IdlePods) and logs a line for each pod it decides, so a claim that never reached
// `released` and a claim released whose pod outlived it are two different faults that leave the
// daemon's log equally silent, and the wait running out cannot tell them apart on its own.
func (r *idleWakeRig) awaitReleased(issues ...idleRigIssue) {
	r.t.Helper()
	seen := make([]string, len(issues))
	defer func() {
		if r.t.Failed() {
			r.t.Logf("the pods of the rig, as the wait last read them:\n%s", strings.Join(seen, "\n"))
			r.t.Log(r.diagnose())
		}
	}()
	// This is every launch undone at once: the wait with the most work behind it.
	idleRigEventually(r.t, "every pod of the rig released", func() bool {
		// The pods are back-dated rather than waited out: the idle rule reads the claim rows and
		// nothing else (pods.IdleView), so those rows are the clock it is measured against. Only
		// the claims of the issues this waits for are back-dated, so a pod that a wake brings
		// back while this waits is not made idle and released again. A row is back-dated at the
		// first poll that finds it written since its last back-dating: a woken role's turn end and
		// its activity report can land after this wait began, and the idle period runs from the
		// newest of them. A row back-dated only every two seconds would hold the release up to two
		// seconds longer.
		r.quietWritten(issues...)
		// One listing for every pod of the rig, not one each: the operator's route answers every
		// claim at once (daemon.claims, which daemon.claim reads to find one), and the pass this
		// waits for reads the same rows through the same pool, so a wait that asked once for each
		// pod every poll would be taking the daemon's own Postgres away from the release it is
		// waiting for.
		claims := r.api.claims()
		released := true
		for i, issue := range issues {
			state := listedClaim(r.t, claims, r.token(issue))
			pod, sandbox := r.kube.pod(issue.pod), r.kube.sandbox(issue.pod) != nil
			seen[i] = fmt.Sprintf("%s: claim %s (suspended by %q), pod %t, sandbox %t",
				issue.key, state.State, state.SuspendedBy, pod, sandbox)
			if state.State != string(supervise.StateSuspended) || state.SuspendedBy != string(supervise.SuspendedByReleased) ||
				pod || sandbox {
				released = false
			}
		}
		return released
	})
}

// awaitStopping waits until the issue's role process has begun a held stop
// (idleRigPlan.StopDelaySeconds): the release has reached that role's stop, the process has
// deleted its session record, and it still runs. Every claim row of the project is back-dated, at
// most every two seconds (quiet), because this wait is inside the same release wave as
// awaitReleased's.
func (r *idleWakeRig) awaitStopping(issue idleRigIssue) {
	r.t.Helper()
	defer func() {
		if r.t.Failed() {
			r.t.Log(r.diagnose())
		}
	}()
	var quieted time.Time
	idleRigEventually(r.t, "the role process of "+issue.key+" holding its stop", func() bool {
		if time.Since(quieted) > 2*time.Second {
			quieted = time.Now()
			r.quiet()
		}
		return r.agents.role(issue.key, string(issue.role)).Stopping > 0
	})
}

// claimLines is every claim of the issue as the operator's listing answers it, one line each in
// token order. It is what a release that suspends no role must leave exactly as it found it, so
// it carries what such a release could change and nothing that moves on its own: the claim's
// state and who suspended it, the session it records, whether it records a process, and the
// task it holds.
func (r *idleWakeRig) claimLines(issue idleRigIssue) []string {
	r.t.Helper()
	var lines []string
	for _, c := range r.api.claims() {
		if c.Issue != issue.key {
			continue
		}
		task := ""
		if c.Pending != nil {
			task = c.Pending.ID
		}
		lines = append(lines, fmt.Sprintf("%s: %s by %q, session %q, process %t, task %q",
			c.Token, c.State, c.SuspendedBy, c.Session, c.Locator != nil, task))
	}
	slices.Sort(lines)
	return lines
}

// awaitUnownedReleased waits for the issue's pod, that pod's disk and its Sandbox to be gone
// while every claim of the issue stays exactly as it was. It is the wait of the second release
// rule (workflow.UnownedPodRelease), beside awaitReleased: that one walks the claims a release
// suspended, and this release suspends none — there is no live claim to stop, so no claim state
// is a thing to wait for and the claims are what must not move.
//
// The claim rows are back-dated every couple of seconds, for the reason awaitReleased
// back-dates them: they are the clock the daemon reads the quiet period against. The listener's
// report is the other clock, which keepListenerGateShut keeps aged for the whole test, so this
// wait does nothing about it. A failure names where the pod stood when the wait last read it,
// beside the launchers' log and the daemon's.
func (r *idleWakeRig) awaitUnownedReleased(issue idleRigIssue) {
	r.t.Helper()
	before := r.claimLines(issue)
	seen := "never read"
	defer func() {
		if r.t.Failed() {
			r.t.Logf("the pod of %s, as the wait last read it: %s", issue.key, seen)
			r.t.Log(r.diagnose())
		}
	}()
	var quieted time.Time
	idleRigEventually(r.t, "the pod of "+issue.key+" released with every claim of it left as it was", func() bool {
		if time.Since(quieted) > 2*time.Second {
			quieted = time.Now()
			r.quiet()
		}
		if got := r.claimLines(issue); !slices.Equal(got, before) {
			r.t.Fatalf("the claims of %s read\n  %s\nwant the ones it stood at\n  %s\nthis release stops no role and changes no claim",
				issue.key, strings.Join(got, "\n  "), strings.Join(before, "\n  "))
		}
		pod, sandbox, disk := r.kube.pod(issue.pod), r.kube.sandbox(issue.pod) != nil, r.kube.disk(issue.pod)
		seen = fmt.Sprintf("pod %t, sandbox %t, disk %t", pod, sandbox, disk)
		return !pod && !sandbox && !disk
	})
}

// awaitResumed waits for the issue's role to be back: its claim live again, a second pod started
// for it, and its role process registered again.
func (r *idleWakeRig) awaitResumed(issue idleRigIssue, registrations int) {
	r.t.Helper()
	token := r.token(issue)
	idleRigEventually(r.t, "the pod of "+issue.key+" back with its role registered again", func() bool {
		return r.agents.role(issue.key, string(issue.role)).Registered >= registrations &&
			idleRigWorking(r.api.claim(token).State)
	})
}

// retry is the operator's `legion claims retry` of the issue's role, over the route that command
// posts to: POST /legion/v1/operator/claims/{token}/retry with the body that says which retry it
// is (api.RetryRequest). fresh is `--fresh-session`, which has the claim leave the session it
// recorded behind and come back in a new one; a retry without it resumes the recorded session, or
// a new one once supervise's Machine.forgetSession has dropped it.
// A phase worker's retry is its issue's phase started again, which answers 202: the start it
// queues is an outbox row that runs behind the answer (api's restartWorkedPhase).
func (r *idleWakeRig) retry(issue idleRigIssue, fresh bool) {
	r.t.Helper()
	token := r.token(issue)
	status, body := r.api.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/retry",
		api.RetryRequest{FreshSession: fresh}, true)
	if status != http.StatusOK && status != http.StatusAccepted {
		r.t.Fatalf("the operator's retry of %s = %d %s", token, status, body)
	}
}

// publish puts one Envoy envelope from source on the stream the daemon consumes. A Dispatch event
// of an issue goes through publishDispatch, which numbers it as Dispatch does.
func (r *idleWakeRig) publish(subject, source, eventID, payload string) {
	r.t.Helper()
	data, err := json.Marshal(map[string]any{
		"event_id": eventID, "source": source, "source_event_id": eventID + "-source", "topic": subject,
		"dedupe_key": eventID, "issued_at": time.Now().UnixMilli(), "payload_summary": "idle rig event",
		"payload": payload, "trace_id": eventID + "-trace",
	})
	if err != nil {
		r.t.Fatalf("encode the %s envelope: %v", subject, err)
	}
	if _, err := r.js.Publish(context.Background(), subject, data); err != nil {
		r.t.Fatalf("publish %s: %v", subject, err)
	}
}

// publishDispatch puts Dispatch's event on the stream the daemon consumes as Dispatch's publisher
// does, once the rig's board stores it (liveDispatch.storeNext): under the board's next event id,
// which the event takes as its id, and the event id dispatch-<id>, which the daemon reads it back
// by.
func (r *idleWakeRig) publishDispatch(subject string, event map[string]any) {
	r.t.Helper()
	stored, eventID := r.board.storeNext(event)
	r.publish(subject, "dispatch", eventID, string(stored))
}

// publishSettlement publishes the CI settlement of the issue's pull request head, as Envoy relays
// GitHub's check report.
func (r *idleWakeRig) publishSettlement(issue idleRigIssue) {
	r.t.Helper()
	group := func() map[string]any { return map[string]any{"names": []string{}, "truncated": false} }
	payload, err := json.Marshal(map[string]any{
		"kind": "checks", "repo": liveRepo, "number": strconv.Itoa(idleRigPullNumber(issue.key)), "sha": idleRigHead(issue.key),
		"check_runs": []map[string]any{{"name": "build", "id": 1}}, "generation": 1,
		"snapshot": issue.key + "-settled", "settled_at": time.Now().UnixMilli(),
		"failed": group(), "passed": group(), "running": group(), "queued": group(), "cancelled": group(), "skipped": group(),
	})
	if err != nil {
		r.t.Fatalf("encode the settlement payload: %v", err)
	}
	subject := fmt.Sprintf("notifications.github.%s.pr.%d.checks",
		strings.ReplaceAll(liveRepo, "/", "."), idleRigPullNumber(issue.key))
	r.publish(subject, "github", "checks-"+issue.key, string(payload))
}

// releaseRecords is the deployment's record of every release, resume and hold, read through the
// route a claim of the pod reads them on (POST /legion/v1/claims/release-records).
func (r *idleWakeRig) releaseRecords(issue idleRigIssue) api.ReleaseRecordsResponse {
	r.t.Helper()
	seen := r.agents.role(issue.key, string(issue.role))
	status, body := r.api.request(http.MethodPost, "/legion/v1/claims/release-records",
		api.ReleaseRecordsRequest{ClaimToken: claim.Token(seen.Claim), Secret: seen.Secret,
			Since: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)}, false)
	if status != http.StatusOK {
		r.t.Fatalf("read the release records = %d %s", status, body)
	}
	var records api.ReleaseRecordsResponse
	if err := json.Unmarshal(body, &records); err != nil {
		r.t.Fatalf("decode the release records: %v", err)
	}
	return records
}

// logged is how many of the daemon's log lines say msg with each of attributes, as
// check_wake_test.go's rig reads them.
func (r *idleWakeRig) logged(msg string, attributes map[string]string) int {
	return r.loggedWhere(msg, func(entry map[string]any) bool {
		for key, want := range attributes {
			if fmt.Sprint(entry[key]) != want {
				return false
			}
		}
		return true
	})
}

// loggedWhere is how many of the daemon's log lines say msg and answer true to match. match reads
// the line's attributes, so a caller can find a name inside a longer value, such as an error's
// text.
func (r *idleWakeRig) loggedWhere(msg string, match func(entry map[string]any) bool) int {
	count := 0
	for _, entry := range r.loggedEntries(msg) {
		if match(entry) {
			count++
		}
	}
	return count
}

// loggedEntries is every line of the daemon's log that says msg, decoded, read in one pass over
// the log. A line that does not decode as JSON is skipped.
func (r *idleWakeRig) loggedEntries(msg string) []map[string]any {
	var entries []map[string]any
	for _, line := range strings.Split(r.logs.String(), "\n") {
		if line == "" {
			continue
		}
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) != nil {
			continue
		}
		if entry["msg"] == msg {
			entries = append(entries, entry)
		}
	}
	return entries
}

// idleRigPoll is how often a wait of the rig asks its condition: the rig's own 250 ms tick rather
// than testwait's ten milliseconds, because a condition here is a listing of the daemon's claims
// over its API and not a read of a variable. Asked a hundred times a second, as testwait's pace
// would ask it, the waiting test takes the runner from the daemon whose work it is waiting for;
// four times a second it does not.
const idleRigPoll = idleRigTick

// idleRigWaiting waits for condition until it holds, asking it once every pace, and fails naming
// what it waited for. Its bound is testwait.Remaining's, so the work behind a wait, which a loaded
// runner with every pod of the rig and a launcher for each, a nats-server, a Postgres and an Envoy
// listener on it makes slow, is waited for, and a fault (a release that never happens) fails the
// wait by name before Go's alarm. A condition that asks the listener or the daemon is answered as
// the wait gives up, because the rig's requests to them end only replySpare, 15 s, before the
// deadline, after the wait has given up, no later than 30 s before it (replyContext).
// The cost is testwait's own (its package comment): a fault holds its test until the wait ends, and
// where that end is the deadline less the margin, every later wait in the binary begins with it
// passed, asks its question once and fails. A span of the wait's own shorter than testwait's, 150 s
// for a pod or a minute for a record, would fail one row and leave the rest of the binary its time,
// but on a machine at load5 1,100 to 2,000 a pod whose role process registers late can outlast
// 150 s.
// idleRigEventually and idleRigUntil are this wait, each at the pace its callers need.
func idleRigWaiting(t *testing.T, what string, pace time.Duration, condition func() bool) {
	t.Helper()
	testwait.WithinPolling(t, testwait.Remaining(t), pace, what, condition)
}

// idleRigEventually waits for condition at the rig's pace, failing with what it waited for.
func idleRigEventually(t *testing.T, what string, condition func() bool) {
	t.Helper()
	idleRigWaiting(t, what, idleRigPoll, condition)
}

// idlePassRig is the idle rig of the tests that set its daemon's tick or wait on its daemon's
// passes: every daemon it boots (boot, restart) ticks at idleTick and counts its passes through the
// store's tracer (passes). The rest is idleWakeRig's own, and the other tests of the rig boot that
// rig as it stands.
type idlePassRig struct {
	*idleWakeRig
	passes   *idleRigPassCount
	idleTick time.Duration
}

// newIdlePassRig is newIdleWakeRig with the daemon ticking at tick and its passes counted. It
// follows newIdleWakeRigWith and newIdleRigWith with no option set, step for step, and those
// functions say why each step is there; only the boot is this rig's own (idlePassRig.boot). A
// change to the assembly of newIdleWakeRigWith or newIdleRigWith is a change to this copy as well.
func newIdlePassRig(t *testing.T, tick time.Duration, plans map[string]idleRigPlan, issues ...string) *idlePassRig {
	t.Helper()
	for name := range plans {
		if !slices.Contains(issues, name) {
			t.Fatalf("the rig seeded no issue called %s", name)
		}
	}
	seeds := make([]idleRigSeed, len(issues))
	for i, name := range issues {
		seeds[i] = idleRigSeed{name: name, roles: []claim.Role{claim.RoleImplementer}, pull: name == idleRigChecks}
		if plan, ok := plans[name]; ok {
			seeds[i].plan = &plan
		}
	}
	pool := isolatedOutboxPool(t)
	if _, err := pool.Exec(context.Background(), idleRigSessionTable()); err != nil {
		t.Fatalf("make the session table the launchers look a resume up in: %v", err)
	}
	natsURL := testnats.URL(t)
	listener := startIdleRigListener(t, natsURL, "idlerig")
	cfg := workflowConfig(t, natsURL)
	cfg.PostgresDSN = pool.Config().ConnString()
	cfg.EnvoyURL = listener.url
	cfg.AdmissionCap = len(seeds) + 4
	streamSocket, streamPort := heldSocket(t)
	cfg.WorkerStreamPort = streamPort
	cfg.Linger = idleRigLinger
	cfg.WorkerStopTimeout = idleRigStopGrace
	idleRigSessionPassword(t, pool)
	cfg.Runtime = config.Runtime{Name: "kubernetes", Kubernetes: &config.Kubernetes{
		Namespace: sandboxNamespace, Image: idleRigImage, StorageClass: "standard", IssueVolume: "1Gi",
		Resources: config.DefaultResources(), RepositoryCache: config.DefaultRepositoryCache(),
		SessionStore: ompsessions.Store{Kind: ompsessions.StoreCloudSQLIAM,
			Database: ompsessions.Database{Instance: "legion-test:us-central1:sessions", Name: idleRigDatabase(t, pool), User: idleRigUser(t, pool)}},
		IdleRelease: config.IdleReleaseConfig{IdleMinutes: idleRigIdleMinutes, BackstopMinutes: idleRigBackstopMinutes},
	}}
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	board := newLiveDispatch(t, cfg.Project)
	board.lists = true
	cfg.DispatchURL = board.url
	rig := &idlePassRig{
		idleWakeRig: &idleWakeRig{t: t, cfg: cfg, board: board, pool: pool, natsURL: natsURL, js: workflowJetStream(t, natsURL),
			kube: newIssueSandboxAPI(), kubeconfigs: map[*issueSandboxAPI]string{}, agents: newIdleRigAgents(t, pool),
			listener: listener, records: record.NewStore(), project: project, logs: &syncBuffer{}, built: &built{},
			streamSocket: streamSocket},
		passes: &idleRigPassCount{}, idleTick: tick,
	}
	rig.pods = newIdleRigPods(t, func(string, string) (string, bool, bool) { return rig.address(), false, true },
		cfg.Runtime.Kubernetes.SessionStore.Database,
		func(context.Context, sessionproxy.Signer) (sessionproxy.Dialer, error) {
			return idleRigDialer{address: idleRigHostPort(t, pool)}, nil
		})
	keys := make([]string, len(seeds))
	for i := range seeds {
		keys[i] = cfg.Project + "-" + strconv.Itoa(i+1)
	}
	rig.kube.prefix = "a-"
	rig.serveCluster(rig.kube)
	rig.aimAt(rig.kube)

	rig.clock = stillClock{}
	for i, seed := range seeds {
		tree := ""
		if parent, child := idleRigChildOf[seed.name]; child {
			tree = rig.issue(parent).key
		}
		rig.issues = append(rig.issues, rig.seed(seed, keys[i], i, tree))
	}
	rig.agents.holdEnvoy(true)
	rig.boot()
	rig.awaitListenerReady()
	rig.agents.holdEnvoy(false)
	rig.launchAll()
	return rig
}

// boot is (idleWakeRig).boot with no option set, the daemon ticking at r.idleTick and its store
// traced by r.passes; every other part is that method's, which says why each is there. The log's
// writer is taken on the test's own goroutine, so its cleanup runs after r.stopDaemon's.
func (r *idlePassRig) boot() {
	r.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	logger := slog.New(slog.NewJSONHandler(io.MultiWriter(r.logs, r.logFile()), &slog.HandlerOptions{Level: slog.LevelDebug}))
	o := overrides{
		listen: heldListen, streamListen: heldSocketListen(r.streamSocket, r.cfg.WorkerStreamPort), runtime: r.newRuntime,
		clock: r.clock, idleTick: r.idleTick, outboxSweep: idleRigOutboxSweep, storeTracer: r.passes,
		workflowTokens: idleRigAppTokens{workflowTokenRecorder: &workflowTokenRecorder{}}, githubAPI: r.github(), owedRest: testOwedPassRest,
		podStartClock: supervise.RealClock{},
	}
	go func() {
		done <- run(ctx, r.cfg, logger, bootEnviron(r.cfg, o))
	}()
	r.stopMu.Lock()
	r.stop, r.done = cancel, done
	r.stopMu.Unlock()
	r.owner().Cleanup(r.stopDaemon)
	awaitHealthz(r.t, r.cfg, done)
	transport := &http.Transport{}
	r.owner().Cleanup(transport.CloseIdleConnections)
	r.api = &daemon{t: r.t, cfg: r.cfg, transport: transport, client: &http.Client{Transport: transport},
		base: "http://127.0.0.1:" + strconv.Itoa(r.cfg.Port)}
	r.api.stopped.Store(true)
}

// restart is (idleWakeRig).restart with no option set, through this rig's boot, so the daemon it
// boots again ticks at r.idleTick and its passes are counted, as the first one's were.
func (r *idlePassRig) restart() {
	r.t.Helper()
	r.stopDaemon()
	rebindHeldPorts(r.t, &r.cfg)
	r.boot()
}

// idleRigPassCount counts the passes of the rig's daemon by a statement each sends once, as the
// store's tracer sees it (overrides.storeTracer): an idle pass begins with the read of the pods
// whose issue left the workflow (store.LeftPods, closeLeftPods), and every wake pass reads the
// backstops that came due (store.DuePodBackstops, fireDueBackstops). waitReads counts the wake
// passes that read a backstop due, each of which reads once whether its issue waits on another
// (store.IssuesReleasedForWait). Each tick runs its passes one at a time, so the start of one more
// pass says that every pass counted before it has ended.
type idleRigPassCount struct {
	idle, wake, waitReads atomic.Int64
}

func (p *idleRigPassCount) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	switch {
	case strings.Contains(q.SQL, "where i.project = $1 and i.key <> i.tree"):
		p.idle.Add(1)
	case strings.Contains(q.SQL, "from pod_wake_backstops where project = $1 and not fired and due_at <= $2"):
		p.wake.Add(1)
	case strings.Contains(q.SQL, "select key from issues where key = any($1) and released_for_wait_at is not null"):
		p.waitReads.Add(1)
	}
	return ctx
}

func (*idleRigPassCount) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// settle runs check at the rig's pace until each of counts, counters of r.passes, has counted
// passes more passes, and once more after: a test that must see nothing happen watches the passes
// of the daemon that could make it happen, rather than a span of the wall clock that a loaded
// machine fits fewer passes into. It waits for one more start than passes, so the last pass it
// counts has ended when check last runs.
func (r *idlePassRig) settle(what string, passes int64, counts []*atomic.Int64, check func()) {
	r.t.Helper()
	from := make([]int64, len(counts))
	for i, count := range counts {
		from[i] = count.Load()
	}
	idleRigEventually(r.t, what, func() bool {
		check()
		for i, count := range counts {
			if count.Load() <= from[i]+passes {
				return false
			}
		}
		return true
	})
	check()
}
