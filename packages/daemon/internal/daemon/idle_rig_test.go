package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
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
	"github.com/sjawhar/legion/daemon/internal/intake"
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
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// idleRigImage is the worker image the rig's configuration names, pinned by digest as the runtime
// requires. Every pod the rig's controller makes runs it, so no pod is ever held back for an old
// image.
const idleRigImage = "ghcr.io/example/worker@sha256:" + "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// idleRigBackstopMinutes is the backstop the rig keeps configured for pause and recovery.
const idleRigBackstopMinutes = 10

// idleRigTick is how often the rig's daemon fires the backstops that came due (overrides.idleTick,
// the daemon's own minute in production).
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
//     internal/testnats. This pod has no Docker, so testnats serves the nats-server
//     LEGION_TEST_NATS_URL and LEGION_TEST_NATS_MONITOR_URL name rather than a container, which is
//     what that package does when both are set;
//   - the real Envoy listener, built from packages/envoy/cmd/listener and run as its own process
//     (idle_rig_listener_test.go).
type idleWakeRig struct {
	t        *testing.T
	cfg      config.Config
	pool     *store.Pool
	natsURL  string
	js       jetstream.JetStream
	board    *liveDispatch
	kube     *issueSandboxAPI
	pods     *idleRigPods
	agents   *idleRigAgents
	listener *idleRigListener
	// listenerEnv is each NAME=VALUE the rig's listener is started with beside the rig's own
	// (idleRigOptions.ListenerEnv), at its first start and at every start after.
	listenerEnv   []string
	records       record.Store
	project       string
	logs          *syncBuffer
	built         *built
	api           *daemon
	clock         supervise.Clock
	launcherRoles []claim.Role
	supervised    *supervisor
	microVMIssues []string
	// waitBound, where it is set (idleRigOptions.WaitBound), ends each of the rig's own waits
	// (eventually) at that span, with what the rig holds then.
	waitBound time.Duration
	// keepsAddress, where it is set (idleRigOptions.KeepsAddress), boots each restart on the API
	// port the daemon had.
	keepsAddress bool
	// issues are the rig's issues, in the order they were seeded.
	issues []idleRigIssue
	// daemonLog is where a copy of the daemon's log is kept.
	daemonLog *os.File
	// toolsPath holds the rig's `legion` and `omp` stand-ins, made once.
	toolsPath string
	// streamSocket is the worker stream's listening socket, which every boot of the rig serves on
	// (heldSocketListen, cfg.WorkerStreamPort), so the launchers of a pod built before a restart
	// reach the daemon after it, as they reach a deployment's restarted daemon at its one address.
	streamSocket *os.File

	// stop ends the running daemon, and done answers when it has.
	stopMu sync.Mutex
	stop   context.CancelFunc
	done   chan error
}

// idleRigIssue is one issue of the rig: its key, the key of its tree's root (its own key, but for a
// child of another rig issue's tree, idleRigOptions.Children), the pod its claims run in, and the
// role that pod runs.
type idleRigIssue struct {
	// name is what the test calls the issue; key is the issue key its project gives it.
	name string
	key  string
	tree string
	pod  string
	role claim.Role
}

// newIdleWakeRig readies every part, boots the daemon, and waits until every seeded issue's pod
// runs its role, in order, with one issue per name given. Each issue is its own tree root, or a
// child in the tree of the root idleRigOptions.Children names, in the workflow at `implementing` with its
// implementer's claim suspended by the daemon, a source the boot's resume by rule acts on
// (supervise.SuspendSource.ByRule): the boot itself resumes each claim, and that launch is what
// makes the pod, its launcher and its role process, which can all start before the boot returns.
//
// plans is what the role process of each issue it names does, by the name the test calls the
// issue; an issue it does not name, and every issue when plans is nil, runs the default plan. They
// are set before the boot (idleRigPlan says why).
func newIdleWakeRig(t *testing.T, plans map[string]idleRigPlan, issues ...string) *idleWakeRig {
	t.Helper()
	return newIdleWakeRigWith(t, idleRigOptions{}, plans, issues...)
}

// idleRigOptions is what a test changes of the rig's parts before it boots. ListenerEnv is each
// NAME=VALUE the Envoy listener is started with beside the rig's own, such as the session windows
// a test shortens so a session it stops hearing from is unresponsive, then gone, and its role
// claim freed within the test. WaitBound ends each of the rig's own waits at that span rather
// than at the test binary's deadline: a proof whose daemon runs on a clock that fires its timers
// only when the proof moves it sets it, so a wait on a timer nobody fired fails in minutes and
// names what the rig held. KeepsAddress boots each restart on the same API port, as a deployment's
// restart keeps daemon_url: a process that recorded another address is replaced at the boot
// (supervise's stale address), which a proof of a process kept across a restart must not meet.
type idleRigOptions struct {
	ListenerEnv    []string
	Clock          supervise.Clock
	LauncherBinary string
	LauncherRoles  []claim.Role
	Children       map[string]string
	Configure      func(*config.Config)
	MicroVMIssues  []string
	Prepared       func(*idleWakeRig)
	WaitBound      time.Duration
	KeepsAddress   bool
}

// newIdleWakeRigWith is newIdleWakeRig with the parts opts changes.
func newIdleWakeRigWith(t *testing.T, opts idleRigOptions, plans map[string]idleRigPlan, issues ...string) *idleWakeRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	if _, err := pool.Exec(context.Background(), idleRigSessionTable()); err != nil {
		t.Fatalf("make the session table the launchers look a resume up in: %v", err)
	}
	natsURL := testnats.URL(t)
	// The listener owns the notification stream: it creates it with its own subjects before the
	// daemon binds a consumer on it, which is the order a deployment rolls them in.
	listener := startIdleRigListener(t, natsURL, "idlerig", opts.ListenerEnv...)
	cfg := workflowConfig(t, natsURL)
	cfg.PostgresDSN = pool.Config().ConnString()
	cfg.EnvoyURL = listener.url
	// One admission slot per issue of the rig, and a cap with room for them all: an issue the
	// daemon has not admitted is one its boot lingers closed.
	cfg.AdmissionCap = len(issues) + 4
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
		IdleRelease: config.IdleReleaseConfig{BackstopMinutes: idleRigBackstopMinutes},
	}}
	if opts.Configure != nil {
		opts.Configure(&cfg)
	}
	clock := opts.Clock
	if clock == nil {
		clock = stillClock{}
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
		kube: newIssueSandboxAPI(), agents: newIdleRigAgents(t, pool), listener: listener, listenerEnv: opts.ListenerEnv,
		records: record.NewStore(), project: project, logs: &syncBuffer{}, built: &built{}, streamSocket: streamSocket}
	rig.clock, rig.launcherRoles, rig.microVMIssues, rig.waitBound = clock, opts.LauncherRoles, opts.MicroVMIssues, opts.WaitBound
	rig.keepsAddress = opts.KeepsAddress
	rig.pods = newIdleRigPods(t, func(pod, _ string) (string, bool, bool) { return rig.address(), rig.microVMPod(pod), true },
		cfg.Runtime.Kubernetes.SessionStore.Database,
		func(context.Context, sessionproxy.Signer) (sessionproxy.Dialer, error) {
			return idleRigDialer{address: idleRigHostPort(t, pool)}, nil
		})
	if opts.LauncherBinary != "" {
		rig.pods.childBinary = opts.LauncherBinary
		rig.pods.sessionDSNFile = rig.pods.privateSessionFile(cfg.PostgresDSN)
	}
	rig.kube.serve(t)
	// Boot reads runtime.kubernetes' kubeconfig whatever runtime it is given (readSandbox,
	// kubeClient), and with none it reads the pod's in-cluster credentials, so the rig names its
	// own stand-in API: it runs the same way outside a cluster as in one, and never holds a
	// credential of the cluster it runs in. Nothing dials this client, since the runtime the
	// boot is given is the rig's own (prepareSandbox returns before it builds one).
	rig.cfg.Runtime.Kubernetes.Kubeconfig = writeKubeconfig(t, rig.kube.url, "test")
	rig.kube.onPodReady = rig.podReady
	rig.kube.onPodGone = rig.pods.podGone
	rig.kube.onSecret = rig.pods.project
	rig.kube.run(t)

	for i, name := range issues {
		key, tree := cfg.Project+"-"+strconv.Itoa(i+1), ""
		if root, child := opts.Children[name]; child {
			tree = rig.issue(root).key
		}
		rig.issues = append(rig.issues, rig.seed(name, key, i, tree))
	}
	for name, plan := range plans {
		issue := rig.issue(name)
		rig.agents.setPlan(issue.key, string(issue.role), plan)
	}
	if opts.Prepared != nil {
		opts.Prepared(rig)
	}
	// The boot starts the role process of every pod of the rig at once, while awaitListenerReady
	// may start the listener again. A process that registered with the listener then would meet
	// a refused connection or the starting listener's 503 "service starting", and end. So every
	// role process waits before the listener until the daemon has read the listener ready.
	rig.agents.holdEnvoy(true)
	rig.boot()
	rig.awaitListenerReady()
	rig.agents.holdEnvoy(false)
	for _, issue := range rig.issues {
		rig.launch(issue)
	}
	return rig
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
// listener, which shows the daemon's wake consumer is reading the listener. The listener publishes one at
// its start and every five minutes after, so a listener that came up before this daemon's durable
// consumer existed is started again rather than waited out. No role process may register with the
// listener meanwhile: newIdleWakeRig holds them before it (idleRigAgents.holdEnvoy). A later call,
// after a restart of the daemon, finds the report the first daemon recorded and starts nothing.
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
	began := time.Now()
	r.eventually(r.t, "the daemon reading the Envoy listener's ready report", func() bool {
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
		// behind it. The listener is started again on the socket the test holds, which publishes
		// a fresh one that the consumer does see and leaves every URL already handed out valid.
		if !restarted && time.Since(began) > 2*time.Second {
			restarted = true
			socket, port := r.listener.socket, r.listener.port
			r.listener.stop()
			r.listener = startIdleRigListenerOn(r.t, r.natsURL, "idlerig", socket, port, r.listenerEnv...)
		}
		return false
	})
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

// podReady starts the pod's launchers, for the roles the rig gave the issue a claim — the
// implementer, and each role the rig's configuration defines (cfg.Roles), which no other test of
// the rig defines — and records where each launcher writes its generations so the role process
// can be handed its boot token. Every issue of the rig has its implementer's claim; the root
// architect has a claim only where a subtest starts it (the wakes of a closed tree's root
// architect, INFRA-5602's s16 and s21, whose woken process must get the message sent to its role
// topic), so its launcher is started too. The seeded issues hold no architect claim, so no other
// subtest's pod runs a second launcher.
func (r *idleWakeRig) podReady(pod, uid string, roles map[string]string) {
	key := pod
	for _, issue := range r.issues {
		if issue.pod == pod {
			key = issue.key
		}
	}
	wanted := map[string]string{}
	for role, token := range roles {
		if role == string(claim.RoleImplementer) || role == string(claim.RoleArchitect) ||
			slices.Contains(r.launcherRoles, claim.Role(role)) ||
			slices.ContainsFunc(r.cfg.Roles, func(defined config.Role) bool { return string(defined.Name) == role }) {
			wanted[role] = token
		}
	}
	r.pods.podReady(pod, uid, wanted, func(role, dir string, _ *idleRigPodProcesses) { r.agents.setPrivate(key, role, dir) })
}

// seed records one issue, its tree's lifecycle and its implementer's suspended claim, as
// check_wake_test.go's rig seeds a claim the daemon will resume. The issue is its own tree root,
// or, where parent names the root it is a child of (idleRigOptions.Children), a child in that root's tree,
// which holds no slot and opens no lifecycle of its own: its claim binds the root's. Either is in
// the workflow at `implementing`.
func (r *idleWakeRig) seed(name, key string, index int, parent string) idleRigIssue {
	r.t.Helper()
	tree, root := key, parent == ""
	var above *string
	if !root {
		tree, above = parent, &parent
	}
	r.board.place(key, "in_progress", parent, root)
	token, err := claim.NewToken(r.project, key, claim.RoleImplementer)
	if err != nil {
		r.t.Fatal(err)
	}
	ctx := context.Background()
	st, err := store.Open(ctx, r.cfg.PostgresDSN)
	if err != nil {
		r.t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutIssue(ctx, tx, record.Issue{
			Key: key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Project: r.cfg.Project,
			Tree: tree, Parent: above, Title: "An idle pod", Phase: phase.Implementing, Generation: 1, Status: "in_progress",
			HandedOver: root, Rank: "U",
		}); err != nil {
			return err
		}
		if !root {
			return nil
		}
		if err := r.records.PutSlot(ctx, tx, record.Slot{Issue: key, Index: index, AdmittedAt: time.Now()}); err != nil {
			return err
		}
		if name != idleRigChecks {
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
	if _, err := st.AdmitClaim(ctx, supervise.Claim{
		Token: token, Project: r.project, Tree: tree, Issue: key, Role: claim.RoleImplementer, Generation: 1,
		State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByDaemon,
	}); err != nil {
		r.t.Fatalf("record the suspended implementer of %s: %v", key, err)
	}
	writePrompt(r.t, r.cfg, token)
	return idleRigIssue{name: name, key: key, tree: tree, pod: sandbox.SandboxName(token), role: claim.RoleImplementer}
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
	var outboxNow func() time.Time
	if moved, ok := r.clock.(*idleRigClock); ok {
		outboxNow = moved.Now
	}
	go func() {
		done <- run(ctx, r.cfg, logger, bootEnviron(r.cfg, overrides{
			listen: heldListen, streamListen: heldSocketListen(r.streamSocket, r.cfg.WorkerStreamPort), runtime: r.newRuntime, clock: r.clock,
			idleTick: idleRigTick, outboxSweep: idleRigOutboxSweep, outboxNow: outboxNow,
			workflowTokens: idleRigAppTokens{workflowTokenRecorder: &workflowTokenRecorder{}}, githubAPI: repositoriesGitHub(r.t), owedRest: testOwedPassRest,
			supervising: func(sup *supervisor, _ func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
				r.built.mu.Lock()
				r.supervised = sup
				r.built.mu.Unlock()
			},
		}))
	}()
	r.stopMu.Lock()
	r.stop, r.done = cancel, done
	r.stopMu.Unlock()
	r.t.Cleanup(r.stopDaemon)
	awaitHealthz(r.t, r.cfg, done)
	transport := &http.Transport{}
	r.t.Cleanup(transport.CloseIdleConnections)
	// Every request the rig makes of the daemon carries idleRigRequestContext and no timeout of the
	// client's own, as every request it makes of the listener does: an answer a loaded machine makes
	// slow is waited for, and a wait that asks the daemon as it gives up still has its answer.
	r.api = &daemon{t: r.t, cfg: r.cfg, ctx: idleRigRequestContext(r.t), transport: transport, client: &http.Client{Transport: transport},
		base: "http://127.0.0.1:" + strconv.Itoa(r.cfg.Port)}
	r.api.stopped.Store(true)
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

// stopDaemon stops the running daemon, if one runs, and waits for its run to return. The wait sets
// no span of its own (testwait.Receive): a stop a loaded machine makes slow is waited for, and a
// run that never returns fails by name 30 s before the test binary's deadline.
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
// the address they were handed (streamSocket). The wakes the listener reported while it was down
// are on its durable consumer, which is what makes them wait for it rather than be lost.
func (r *idleWakeRig) restart() {
	r.t.Helper()
	r.stopDaemon()
	if r.keepsAddress {
		holdPortAt(r.t, "127.0.0.1", r.cfg.Port)
	} else {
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
) (legionruntime.Runtime, error) {
	r.built.mu.Lock()
	r.built.address = address
	r.built.mu.Unlock()
	k := *r.cfg.Runtime.Kubernetes
	opts, err := sandboxOptions(r.cfg, k, r.project, sandbox.DispatchCredential{Bearer: "placeholder-dispatch-token"}, lookup(nil), slog.New(slog.NewJSONHandler(r.logs, nil)))
	if err != nil {
		return nil, fmt.Errorf("sandboxOptions: %w", err)
	}
	tools := r.toolsDir()
	// The boot's one reader of a role's App, as the daemon's own factory hands it to the runtime
	// it builds (sandboxRuntime): the issue roles of each pod and the gh files below read it.
	opts.Conns, opts.StreamURL, opts.Store, opts.RoleApps = listener, address, st, roleApps
	opts.Tokens = idleRigTokens{}
	// Every role's gh bundle built as the daemon builds it over the boot's reader of a role's App
	// (appauth.GitHubBundles, opts.RoleApps): the review App's or the implement App's over
	// liveRepo's owner, the rig's one, so a role the rig's settings define (cfg.Roles) or the
	// issue's plan defines takes the bundle of its App as each of Legion's roles does.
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
	rt, err := sandbox.New(ctx, sandboxRESTConfig(r.kube.url), opts)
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
// git identity carries an email as well as a login. The daemon asks a role's shim to adopt the
// working copy under that identity before it prompts it, and shimwire refuses an
// `adopt-working-copy` whose identity has no email ("adopt-working-copy carries no jj identity"),
// which loses every prompt. A real App's lease carries `<id>+<login>@users.noreply.github.com`
// (appauth.GitIdentity).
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

// launch waits until the issue's pod runs its role: its process registered, and its claim ready,
// working or idle. The session's first activity report comes just after the ready and is not
// waited for (quiet says what that leaves for a stop made at once). The daemon starts the
// implementer of an admitted issue whose phase is its own, so nothing here asks for the launch; a
// claim still suspended is nudged with the operator's resume, which is what a boot that left it
// suspended needs.
func (r *idleWakeRig) launch(issue idleRigIssue) {
	r.t.Helper()
	defer func() {
		if r.t.Failed() {
			r.t.Log(r.diagnose())
		}
	}()
	token := r.token(issue)
	var nudged time.Time
	r.eventually(r.t, "the pod of "+issue.key+" running its role, registered and ready", func() bool {
		state := r.api.claim(token)
		if idleRigWorking(state.State) && r.agents.role(issue.key, string(issue.role)).Registered > 0 {
			return true
		}
		if state.State == string(supervise.StateSuspended) && time.Since(nudged) > 3*time.Second {
			nudged = time.Now()
			r.api.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/resume", nil, true)
		}
		return false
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

// token is the claim token of the issue's role.
func (r *idleWakeRig) token(issue idleRigIssue) claim.Token {
	r.t.Helper()
	token, err := claim.NewToken(r.project, issue.key, issue.role)
	if err != nil {
		r.t.Fatal(err)
	}
	return token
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

// idleRigPoll is how often a wait of the rig asks its condition: the rig's own 250 ms tick rather
// than testwait's ten milliseconds, because a condition here is a listing of the daemon's claims
// over its API and not a read of a variable. Asked a hundred times a second, as testwait's pace
// would ask it, the waiting test takes the runner from the daemon whose work it is waiting for;
// four times a second it does not.
const idleRigPoll = idleRigTick

// idleRigWaiting waits for condition until it holds, asking it once every pace, and fails naming
// what it waited for. It sets no span of its own: its one bound is the test binary's deadline
// less testwait's margin (testwait.Remaining), so the work behind a wait, which a loaded runner
// with every pod of the rig and a launcher for each, a nats-server, a Postgres and an Envoy
// listener on it makes slow, is waited for, and a fault (a release that never happens) fails the
// wait by name before Go's alarm. A condition that asks the listener or the daemon is answered as
// the wait gives up, because the rig's requests to them end only after every wait has
// (idleRigRequestContext).
// The cost is testwait's own (its package comment): a fault holds the test binary until that
// moment, and every later wait in the binary begins with the moment passed, asks its question
// once and fails, where a span of its own once failed one row and left the rest of the binary its
// time. Each wait once carried such a span (150 s for a pod, a minute for a record), and on a
// machine at load5 1,100 to 2,000 a pod whose role process registered late outlasted its span.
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

// idleRigWaitSpare is how long before the test binary's deadline a bounded wait of the rig gives
// up where that deadline comes before its bound: testwait's own margin, the time the failing
// test's cleanups need to end the launchers, the daemon and the listener before Go's alarm.
const idleRigWaitSpare = 30 * time.Second

// eventually is idleRigEventually for one of the rig's own waits, in t. With a waitBound, a
// condition that has not held by then, or by the test binary's deadline less idleRigWaitSpare,
// fails t naming what it waited for and what the rig holds (waitState).
func (r *idleWakeRig) eventually(t *testing.T, what string, condition func() bool) {
	t.Helper()
	if r.waitBound == 0 {
		idleRigEventually(t, what, condition)
		return
	}
	bound := testwait.Bounded(t, r.waitBound, idleRigWaitSpare)
	if !testwait.Holds(bound, idleRigPoll, condition) {
		t.Fatalf("waited %s for %s, which did not hold; the rig holds:\n%s", bound.Round(time.Second), what, r.waitState())
	}
}

// waitState is what a bounded wait that gave up prints: the daemon clock, and for each issue of
// the rig its pod and Sandbox as the Kubernetes stand-in holds them, each of its claims as the
// store last recorded it, the child process starts and registrations the rig saw of each, and
// each outbox row of the issue that has not finished, since a row that never comes due or never
// leaves its lane leaves no line in the daemon's log.
func (r *idleWakeRig) waitState() string {
	var b strings.Builder
	fmt.Fprintf(&b, "daemon clock %s\n", r.clock.Now().UTC().Format(time.RFC3339Nano))
	for _, issue := range r.issues {
		fmt.Fprintf(&b, "%s (%s): pod present %t uid %q, Sandbox present %t uid %q, modeled disk %t\n", issue.key, issue.name,
			r.kube.pod(issue.pod), r.podUID(issue), r.kube.sandbox(issue.pod) != nil, r.kube.uid(issue.pod), r.kube.disk(issue.pod))
		rows, err := r.pool.Query(context.Background(), `select role, generation, state, suspended_by, locator is not null
			from claims where issue = $1 order by role`, issue.key)
		if err != nil {
			fmt.Fprintf(&b, "  claims unread: %v\n", err)
			continue
		}
		for rows.Next() {
			var role, state, by string
			var generation int64
			var live bool
			if err := rows.Scan(&role, &generation, &state, &by, &live); err != nil {
				fmt.Fprintf(&b, "  a claim unread: %v\n", err)
				break
			}
			fmt.Fprintf(&b, "  %s: stored state %s, suspended by %q, generation %d, process recorded %t; child process starts %d, registrations %d\n",
				role, state, by, generation, live, len(r.pods.actualStarts(issue.pod, role)), r.agents.role(issue.key, role).Registered)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			fmt.Fprintf(&b, "  claims unread: %v\n", err)
		}
		r.writeOutboxState(&b, issue.key)
	}
	return b.String()
}

func (r *idleWakeRig) writeOutboxState(b *strings.Builder, issue string) {
	rows, err := r.pool.Query(context.Background(), `select id, kind, coalesce(payload->>'op', ''), coalesce(payload->>'role', ''),
		attempts, next_at, lease_until is not null, held_by_pause is not null, awaits_pod_since is not null, left(last_error, 200)
		from outbox where issue = $1 order by id`, issue)
	if err != nil {
		fmt.Fprintf(b, "  outbox unread: %v\n", err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var kind, op, role, lastError string
		var attempts int
		var next time.Time
		var leased, held, awaitsPod bool
		if err := rows.Scan(&id, &kind, &op, &role, &attempts, &next, &leased, &held, &awaitsPod, &lastError); err != nil {
			fmt.Fprintf(b, "  an outbox row unread: %v\n", err)
			return
		}
		fmt.Fprintf(b, "  outbox %d %s op %q role %q: attempts %d, next %s, leased %t, held by pause %t, awaits pod %t, last error %q\n",
			id, kind, op, role, attempts, next.UTC().Format(time.RFC3339Nano), leased, held, awaitsPod, lastError)
	}
	if err := rows.Err(); err != nil {
		fmt.Fprintf(b, "  outbox unread: %v\n", err)
	}
}

const idleRigChecks = "checks"

func (r *idleWakeRig) deliver(issue idleRigIssue, task string) {
	r.t.Helper()
	token := r.token(issue)
	status, body := r.api.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/deliver", api.DeliverRequest{Task: task}, true)
	if status != http.StatusOK && status != http.StatusAccepted {
		r.t.Fatalf("deliver to %s = %d %s", token, status, body)
	}
}

// Without the unfinished blocker, admission gives the issue its slot back and clears the wait.
func (r *idleWakeRig) waitsOnAnother(issue idleRigIssue, blocker string) {
	r.t.Helper()
	r.board.place(blocker, "in_progress", "", false)
	recordWaitingOn(context.Background(), r.t, r.pool, r.cfg.Project, issue.key, blocker, time.Now().UTC())
}

func (r *idleWakeRig) podUID(issue idleRigIssue) string {
	pod, _ := r.kube.controllerSandboxPodOf(issue.pod)
	return pod.uid
}

func (r *idleWakeRig) livePodUID(issue idleRigIssue) string {
	r.t.Helper()
	uid := r.podUID(issue)
	if uid == "" {
		r.t.Fatalf("the pod of %s has no live UID to compare", issue.key)
	}
	return uid
}

func (r *idleWakeRig) awaitReported(token claim.Token, kinds string) {
	r.t.Helper()
	r.eventually(r.t, fmt.Sprintf("the report of %s naming background work %q", token, kinds), func() bool {
		var background bool
		var held string
		err := r.pool.QueryRow(context.Background(), `select activity_background, activity_kinds from claims
			where token=$1 and activity_at is not null`, string(token)).Scan(&background, &held)
		if err == pgx.ErrNoRows {
			return false
		}
		if err != nil {
			r.t.Fatal(err)
		}
		return background == (kinds != "") && held == kinds
	})
}

func (r *idleWakeRig) stopRole(issue idleRigIssue) {
	r.t.Helper()
	token := r.token(issue)
	status, body := r.api.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/stop", nil, true)
	if status != http.StatusOK && status != http.StatusAccepted {
		r.t.Fatalf("the operator's stop of %s = %d %s", token, status, body)
	}
	r.eventually(r.t, "the stopped role of "+issue.key+" recording no process", func() bool {
		stopped := r.api.claim(token)
		return stopped.State == string(supervise.StateRetired) && stopped.Locator == nil
	})
	if !r.kube.pod(issue.pod) || r.kube.sandbox(issue.pod) == nil {
		r.t.Fatalf("stopping %s removed its pod or Sandbox", issue.key)
	}
}

func (r *idleWakeRig) microVMPod(pod string) bool {
	for _, issue := range r.issues {
		if issue.pod == pod && slices.Contains(r.microVMIssues, issue.name) {
			return true
		}
	}
	return false
}

// idleRigClock follows the wall clock plus an offset the test moves; timers fire only at a move,
// so a quiet interval is crossed without sleeping it and without a frozen clock stalling rows.
type idleRigClock struct {
	mu     sync.Mutex
	offset time.Duration
	timers []*idleRigTimer
}

type idleRigTimer struct {
	clock *idleRigClock
	due   time.Time
	f     func()
	done  bool
}

func (c *idleRigClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Now().Add(c.offset)
}

func (c *idleRigClock) AfterFunc(d time.Duration, f func()) supervise.Cancel {
	return c.At(c.Now().Add(d), f)
}

func (c *idleRigClock) At(at time.Time, f func()) supervise.Cancel {
	c.mu.Lock()
	defer c.mu.Unlock()
	timer := &idleRigTimer{clock: c, due: at, f: f}
	c.timers = append(c.timers, timer)
	return timer
}

func (c *idleRigClock) Sleep(ctx context.Context, _ time.Duration) error { return ctx.Err() }

func (t *idleRigTimer) Stop() bool {
	t.clock.mu.Lock()
	defer t.clock.mu.Unlock()
	stopped := !t.done
	t.done = true
	return stopped
}

func (c *idleRigClock) advance(by time.Duration) {
	c.mu.Lock()
	c.offset += by
	c.mu.Unlock()
	for {
		c.mu.Lock()
		now := time.Now().Add(c.offset)
		var next *idleRigTimer
		live := c.timers[:0]
		for _, timer := range c.timers {
			if timer.done {
				continue
			}
			live = append(live, timer)
			if !timer.due.After(now) && (next == nil || timer.due.Before(next.due)) {
				next = timer
			}
		}
		c.timers = live
		if next != nil {
			next.done = true
		}
		c.mu.Unlock()
		if next == nil {
			return
		}
		next.f()
	}
}
