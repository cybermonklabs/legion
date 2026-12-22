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

// idleRigTick is how often the rig's daemon runs its pod pass (overrides.idleTick, the daemon's own
// minute in production). Every moment the rig drives is a row it back-dates — the quiet period —
// so the tick's period buys nothing but the wait for it, and a quarter of a second takes minutes
// off the run while leaving each pass as far apart as the work it does.
const idleRigTick = 250 * time.Millisecond

// idleRigLinger is the rig's `linger_hours`: the 72 hours a deployment defaults to, long enough
// that a tree a test closes lingers until the test brings its end forward (endLinger).
const idleRigLinger = 72 * time.Hour

// idleRigStopGrace is the rig's worker_stop_timeout_seconds: how long a role stop lets a role
// process take to exit after its SIGTERM before the launcher kills it (the runtime's LauncherStop
// names it as its grace). It is longer than the daemon's default of 10 seconds, so a stop that a
// test holds (idleRigPlan.StopDelaySeconds) ends on its own and not by the kill. A role process
// that holds nothing exits at its SIGTERM, so the longer grace costs every other stop nothing.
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
//     internal/testnats: a nats-server of its target's nats_jetstream_pool service, or, in a
//     pod, the one LEGION_TEST_NATS_URL and LEGION_TEST_NATS_MONITOR_URL name;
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
	listenerEnv []string
	records     record.Store
	project     string
	logs        *syncBuffer
	built       *built
	api         *daemon
	clock       supervise.Clock
	stageBound  time.Duration
	// issues are the rig's issues, in the order they were seeded.
	issues []idleRigIssue
	// daemonLog is where a copy of the daemon's log is kept.
	daemonLog *os.File
	// toolsPath holds the rig's `legion` and `omp` stand-ins, made once.
	toolsPath string
	// streamSocket is the worker stream's listening socket, which every boot of the rig serves on
	// (heldSocketListen, cfg.WorkerStreamPort), so the launchers of a pod built before a restart
	// reach the daemon after it, as they reach a deployment's restarted daemon at its one address.
	// apiSocket is the API's, held the same way on cfg.Port, so a role process started before a
	// restart reaches the daemon after it at the URL its launch named (LEGION_DAEMON_URL).
	streamSocket *os.File
	apiSocket    *os.File

	// stop ends the running daemon, and done answers when it has.
	stopMu sync.Mutex
	stop   context.CancelFunc
	done   chan error
}

// idleRigIssue is one issue of the rig: its key, the key of its tree's root (its own key, but for a
// child in another rig issue's tree, idleRigOptions.Parents), the pod its claims run in, and the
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
// child in the tree of the root idleRigOptions.Parents names, in the workflow at `implementing`
// with its implementer's claim queued, its session ended by the daemon, which the boot's start of
// each open step's owner acts on: the boot itself starts each claim, and that launch is what
// makes the pod, its launcher and its role process, which can all start before the boot returns.
// A root that idleRigOptions.Parents gives children is the parent of open Dispatch children, so
// it starts no phase and runs no role (dispatch://INFRA-3320 R9): the rig waits for it to stand
// in awaiting_children on them (awaitChildrenWait) instead.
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
// claim freed within the test.
type idleRigOptions struct {
	ListenerEnv []string
	BeforeBoot  func(*idleWakeRig)
	Clock       supervise.Clock
	Parents     map[string]string
	// StageBound caps fixture observations. Zero keeps the existing test-deadline waits.
	StageBound time.Duration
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
	// The worker stream and the API each listen on one port the rig holds through every restart
	// (restart), so the address each launcher and each role process was handed stays the daemon's.
	streamSocket, streamPort := heldSocket(t)
	cfg.WorkerStreamPort = streamPort
	apiSocket := takeHeldSocket(t, "127.0.0.1:"+strconv.Itoa(cfg.Port))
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
	}}
	// The daemon presents its own broker token to the listener, the one it trades for Dispatch
	// (bootEnviron): only a notice the daemon publishes under its own session with that token asks
	// the listener for Envoy's take receipt, which is what ends the notice in the daemon's notice
	// core. The pods take no exchange identity from this (newRuntime).
	useScratchBrokerListener(&cfg)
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
		records: record.NewStore(), project: project, logs: &syncBuffer{}, built: &built{}, streamSocket: streamSocket, apiSocket: apiSocket,
		stageBound: opts.StageBound}
	rig.pods = newIdleRigPods(t, func(string, string) (string, bool, bool) { return rig.address(), false, true },
		cfg.Runtime.Kubernetes.SessionStore.Database,
		func(context.Context, sessionproxy.Signer) (sessionproxy.Dialer, error) {
			return idleRigDialer{address: idleRigHostPort(t, pool)}, nil
		})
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

	rig.clock = opts.Clock
	if rig.clock == nil {
		rig.clock = stillClock{}
	}
	for i, name := range issues {
		key, tree := cfg.Project+"-"+strconv.Itoa(i+1), ""
		parent, child := opts.Parents[name]
		if child {
			tree = rig.issue(parent).key
		}
		rig.pods.addIssueWorkspace(key)
		rig.issues = append(rig.issues, rig.seed(name, key, i, tree))
	}
	if opts.BeforeBoot != nil {
		opts.BeforeBoot(rig)
	}
	for name, plan := range plans {
		issue := rig.issue(name)
		rig.agents.setPlan(issue.key, string(issue.role), plan)
	}
	rig.boot()
	for _, issue := range rig.issues {
		if children := rig.childrenOf(opts.Parents, issue); len(children) > 0 {
			rig.awaitChildrenWait(issue, children)
			continue
		}
		rig.launch(issue)
	}
	return rig
}

// idleRigReceiptPrefix opens the key of Envoy's take receipt of a role message on the sending
// daemon's report subject (intake's envoyReceiptKeyPrefix): envoy.receipt.<role>.<message id>.
const idleRigReceiptPrefix = "envoy.receipt."

// idleRigReport is what the rig reads of a report the listener stored on the daemon's report
// subject (idleRigReportSubject): its event id, which the daemon's intake marks processed under
// the source envoy; its own key, a take receipt's or a dead letter's; the key the daemon gave the
// notice it reports on, which names the notice's outbox row; and its text, which names the session
// that took the notice.
type idleRigReport struct {
	EventID         string `json:"event_id"`
	Source          string `json:"source"`
	Topic           string `json:"topic"`
	DedupeKey       string `json:"dedupe_key"`
	SourceDedupeKey string `json:"source_dedupe_key"`
	Payload         string `json:"payload"`
}

// idleRigReportSubject is where the listener stores its take receipts and dead letters of the
// notices rig's daemon publishes under its own session, and where the daemon's notice-report
// consumer reads them (intake's noticeReportSubject).
func idleRigReportSubject(rig *idleWakeRig) string {
	return "notifications.legion." + rig.cfg.Project + ".reports"
}

// idleRigReports is every report the listener's stream holds on the daemon's report subject,
// oldest first (idleRigStoredOn).
func idleRigReports(t *testing.T, rig *idleWakeRig) []idleRigReport {
	t.Helper()
	subject := idleRigReportSubject(rig)
	var reports []idleRigReport
	for _, data := range idleRigStoredOn(t, rig, subject) {
		var report idleRigReport
		if err := json.Unmarshal(data, &report); err != nil {
			t.Fatalf("decode a report on %s: %v", subject, err)
		}
		reports = append(reports, report)
	}
	return reports
}

// idleRigStoredOn is the data of every message the listener's stream holds on subject, which may
// hold wildcards, oldest first, read through an ordered consumer of the rig's own: it acknowledges
// nothing, so every consumer of the subject the listener or the daemon holds is left as it was,
// and the server lets it go 30 s after its last read.
func idleRigStoredOn(t *testing.T, rig *idleWakeRig, subject string) [][]byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	stream, err := rig.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("open the listener's notification stream: %v", err)
	}
	info, err := stream.Info(ctx, jetstream.WithSubjectFilter(subject))
	if err != nil {
		t.Fatalf("read how many messages the stream holds on %s: %v", subject, err)
	}
	stored := 0
	for _, count := range info.State.Subjects {
		stored += int(count)
	}
	if stored == 0 {
		return nil
	}
	consumer, err := stream.OrderedConsumer(ctx, jetstream.OrderedConsumerConfig{
		FilterSubjects: []string{subject}, DeliverPolicy: jetstream.DeliverAllPolicy, InactiveThreshold: 30 * time.Second,
	})
	if err != nil {
		t.Fatalf("read %s: %v", subject, err)
	}
	var messages [][]byte
	for len(messages) < stored {
		batch, err := consumer.Fetch(stored-len(messages), jetstream.FetchMaxWait(10*time.Second))
		if err != nil {
			t.Fatalf("fetch %s: %v", subject, err)
		}
		got := 0
		for msg := range batch.Messages() {
			got++
			messages = append(messages, msg.Data())
		}
		if got == 0 {
			t.Fatalf("fetch %s: %d of the %d messages the stream holds were read, and the next fetch read none: %v",
				subject, len(messages), stored, batch.Error())
		}
	}
	return messages
}

// idleRigTakeReceiptWait bounds the end of a notice row once a session has taken its notice: the
// listener stores Envoy's take receipt as the session answers the frame done, the daemon's
// notice-report consumer applies it and makes the row due at once (stepNoticeIn), and the outbox
// runs a due row within outboxLease (30 s), so three minutes is far past what the daemon's own
// clock makes it wait. A listener that sends no take receipt fails at this bound, not at the test
// binary's deadline.
const idleRigTakeReceiptWait = 3 * time.Minute

// idleRigAwaitTakeEnded waits, for at most idleRigTakeReceiptWait from a take the caller has seen,
// until ended holds: what, the end of notice rows to role that only Envoy's take receipt of each
// notice brings. It fails naming the take receipts of role that the daemon's report subject holds.
func idleRigAwaitTakeEnded(t *testing.T, rig *idleWakeRig, role, what string, ended func() bool) {
	t.Helper()
	if testwait.Holds(idleRigTakeReceiptWait, idleRigPoll, ended) {
		return
	}
	var receipts []string
	for _, report := range idleRigReports(t, rig) {
		if strings.HasPrefix(report.DedupeKey, idleRigReceiptPrefix+role+".") {
			receipts = append(receipts, report.DedupeKey)
		}
	}
	t.Fatalf("%s did not happen within %s of the take it waits on: it needs Envoy's take receipt of each notice, and %s holds %d take receipts of %s: %v",
		what, idleRigTakeReceiptWait, idleRigReportSubject(rig), len(receipts), role, receipts)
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
			slices.ContainsFunc(r.cfg.Roles, func(defined config.Role) bool { return string(defined.Name) == role }) {
			wanted[role] = token
		}
	}
	r.pods.podReady(pod, uid, key, wanted, func(role, dir string, _ *idleRigPodProcesses) { r.agents.setPrivate(key, role, dir) })
}

// seed records one issue, its tree's lifecycle and its implementer's suspended claim, as
// check_wake_test.go's rig seeds a claim the daemon will resume. The issue is its own tree root,
// or, where parent names the root it is a child of (idleRigOptions.Parents), a child in that
// root's tree, which holds no slot and opens no lifecycle of its own: its claim binds the root's.
// Either is in the workflow at `implementing`.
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
		return r.records.PutSlot(ctx, tx, record.Slot{Issue: key, Index: index, AdmittedAt: time.Now()})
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
		State: supervise.StateQueued,
	}); err != nil {
		r.t.Fatalf("record the suspended implementer of %s: %v", key, err)
	}
	writePrompt(r.t, r.cfg, token)
	return idleRigIssue{name: name, key: key, tree: tree, pod: sandbox.SandboxName(token), role: claim.RoleImplementer}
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
	go func() {
		done <- run(ctx, r.cfg, logger, bootEnviron(r.cfg, overrides{
			listen: heldSocketListen(r.apiSocket, r.cfg.Port), streamListen: heldSocketListen(r.streamSocket, r.cfg.WorkerStreamPort), runtime: r.newRuntime, clock: r.clock,
			idleTick: idleRigTick, outboxSweep: idleRigOutboxSweep,
			workflowTokens: idleRigAppTokens{workflowTokenRecorder: &workflowTokenRecorder{}}, githubAPI: repositoriesGitHub(r.t), owedRest: testOwedPassRest,
		}))
	}()
	r.stopMu.Lock()
	r.stop, r.done = cancel, done
	r.stopMu.Unlock()
	r.t.Cleanup(r.stopDaemon)
	if r.stageBound == 0 {
		awaitHealthz(r.t, r.cfg, done)
	} else {
		r.awaitBoundedHealthz(done)
	}
	if r.stageBound != 0 {
		r.t.Logf("image drift: daemon boot completed on %s", r.cfg.Runtime.Kubernetes.Image)
	}
	transport := &http.Transport{}
	r.t.Cleanup(transport.CloseIdleConnections)
	// The ordinary rig lets a reply run to the test deadline. A diagnostic stage also bounds
	// each request, so a hung operator read cannot hide the stage that issued it.
	replies, cancelReplies := replyContext(r.t)
	r.t.Cleanup(cancelReplies)
	client := &http.Client{Transport: transport}
	if r.stageBound != 0 {
		client.Timeout = min(15*time.Second, r.stageBound)
	}
	r.api = &daemon{t: r.t, cfg: r.cfg, ctx: replies, transport: transport, client: client,
		base: "http://127.0.0.1:" + strconv.Itoa(r.cfg.Port)}
	r.api.stopped.Store(true)
}

func (r *idleWakeRig) awaitBoundedHealthz(done chan error) {
	r.t.Helper()
	url := "http://127.0.0.1:" + strconv.Itoa(r.cfg.Port) + "/healthz"
	var last string
	r.observeStage("the daemon to answer /healthz on "+r.cfg.Runtime.Kubernetes.Image, func(ctx context.Context) (bool, string) {
		select {
		case exited := <-done:
			done <- exited
			r.t.Fatalf("image drift: the daemon exited before /healthz: %v\n%s", exited, r.diagnose())
		default:
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			r.t.Fatal(err)
		}
		response, err := pollClient.Do(req)
		if err != nil {
			if ctx.Err() == nil || last == "" {
				last = err.Error()
			}
			return false, last
		}
		_ = response.Body.Close()
		last = response.Status
		return response.StatusCode == http.StatusOK, last
	})
}

// observeStage waits on both a polling bound and a context for reads that can block.
func (r *idleWakeRig) observeStage(what string, read func(context.Context) (bool, string)) {
	r.t.Helper()
	r.t.Logf("image drift: waiting for %s", what)
	bound := testwait.Bounded(r.t, r.stageBound, testwait.Margin)
	ctx, cancel := context.WithTimeout(r.t.Context(), bound)
	defer cancel()
	var last string
	if !testwait.Holds(bound, idleRigPoll, func() bool {
		if ctx.Err() != nil {
			return false
		}
		ok, observed := read(ctx)
		if observed != "" {
			last = observed
		}
		return ok
	}) {
		r.t.Fatalf("image drift: %s did not happen within %s; last read: %s\n%s", what, bound, last, r.diagnose())
	}
	r.t.Logf("image drift: observed %s: %s", what, last)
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
	if r.stageBound != 0 {
		bound := testwait.Bounded(r.t, r.stageBound, testwait.Margin)
		if err := testwait.ReceiveWithin(r.t, bound, "image drift: daemon stop", r.diagnose(), done); err != nil {
			r.t.Errorf("run: %v", err)
		}
		return
	}
	if err := testwait.Receive(r.t, "the daemon's run to return after its stop", done); err != nil {
		r.t.Errorf("run: %v", err)
	}
}

// restart stops the daemon and boots it again on the same store, the same worker stream port and
// the same API port, as a deployment's restart does: the launchers and role processes of a pod
// built before it reach the new daemon at the addresses they were handed (streamSocket,
// apiSocket). The wakes the listener reported while it was down are on its durable consumer,
// which is what makes them wait for it rather than be lost.
func (r *idleWakeRig) restart() {
	r.t.Helper()
	r.stopDaemon()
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
	// The agent-secrets block is the daemon's own listener credential here
	// (useScratchBrokerListener), and a pod made for its exchange identity would carry a projected
	// token this fake cluster never mounts. So the pods are made without it: each role process
	// reaches the listener presenting nothing, which the listener serves, and no launch carries
	// Dispatch (rigSandboxOptions).
	k := *r.cfg.Runtime.Kubernetes
	k.AgentSecrets = nil
	podConfig := r.cfg
	podConfig.Runtime.Kubernetes = &k
	opts, err := rigSandboxOptions(podConfig, k, r.project, lookup(nil), slog.New(slog.NewJSONHandler(r.logs, nil)))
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
// implementer of an admitted issue whose phase is its own, so nothing here asks for the launch.
func (r *idleWakeRig) launch(issue idleRigIssue) {
	r.t.Helper()
	defer func() {
		if r.t.Failed() {
			r.t.Log(r.diagnose())
		}
	}()
	token := r.token(issue)
	if r.stageBound != 0 {
		r.observeStage("issue "+issue.name+"'s original pod and registered worker", func(_ context.Context) (bool, string) {
			c := r.api.claim(token)
			seen := r.agents.role(issue.key, string(issue.role))
			pod, exists := r.kube.controllerSandboxPodOf(issue.pod)
			return idleRigWorking(c) && seen.Registered > 0,
				fmt.Sprintf("claim=%s, session=%q, registrations=%d, sandbox=%s, pod=%q, exists=%t",
					c.State, c.Session, seen.Registered, r.kube.mode(issue.pod), pod.uid, exists)
		})
		return
	}
	idleRigEventually(r.t, "the pod of "+issue.key+" running its role, registered and ready", func() bool {
		return idleRigWorking(r.api.claim(token)) && r.agents.role(issue.key, string(issue.role)).Registered > 0
	})
}

// childrenOf is every rig issue that parents seeds as a child of parent, in the order the rig
// seeded them. Each is an open Dispatch child: the rig places every issue in_progress (seed).
func (r *idleWakeRig) childrenOf(parents map[string]string, parent idleRigIssue) []idleRigIssue {
	var children []idleRigIssue
	for _, issue := range r.issues {
		if name, child := parents[issue.name]; child && name == parent.name {
			children = append(children, issue)
		}
	}
	return children
}

// awaitChildrenWait waits until parent, a root whose rig children are open Dispatch children
// (childrenOf), stands where dispatch://INFRA-3320 R9 puts a parent with an open child: in
// awaiting_children, its wait naming each of those children, with no role process, pod or Sandbox
// of its own. A parent starts no phase while a child of it is open (workflow's StopForChildren),
// so the role launch the rig waits for of every other issue (launch) never comes for it; the
// workflow's return sends its held start once no child is open, which a test makes happen by
// closing them. A role of the parent that registers ends the wait at once and fails it.
func (r *idleWakeRig) awaitChildrenWait(parent idleRigIssue, children []idleRigIssue) {
	r.t.Helper()
	defer func() {
		if r.t.Failed() {
			r.t.Log(r.diagnose())
		}
	}()
	keys := make([]string, 0, len(children))
	for _, child := range children {
		keys = append(keys, child.key)
	}
	var read *record.Issue
	idleRigEventually(r.t, "the parent "+parent.key+" standing in awaiting_children on its open children "+strings.Join(keys, ", ")+", or a role of it registering", func() bool {
		if r.agents.role(parent.key, string(parent.role)).Registered > 0 {
			return true
		}
		read = readIssue(r.t, r.pool, parent.key)
		return read.Phase == phase.AwaitingChildren && read.ChildrenWait != nil
	})
	if seen := r.agents.role(parent.key, string(parent.role)); seen.Registered > 0 {
		r.t.Fatalf("the parent %s ran its %s (%d registrations, session %q) while its children %v are open: a parent with an open child starts no phase and no role of it works (dispatch://INFRA-3320 R9)",
			parent.key, parent.role, seen.Registered, seen.Session, keys)
	}
	for _, key := range keys {
		if !slices.Contains(read.ChildrenWait.Children, key) {
			r.t.Fatalf("the parent %s waits in awaiting_children on the children %v, want each of its open children %v", parent.key, read.ChildrenWait.Children, keys)
		}
	}
	if r.kube.pod(parent.pod) || r.kube.sandbox(parent.pod) != nil {
		r.t.Fatalf("the parent %s waits in awaiting_children on %v and has a pod (%t) or a Sandbox (%t): no role of a waiting parent works (dispatch://INFRA-3320 R9)",
			parent.key, keys, r.kube.pod(parent.pod), r.kube.sandbox(parent.pod) != nil)
	}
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

// idleRigWorking is whether a claim is one a live role process is behind: waiting for work, in a
// turn, or between turns. A woken role passes through all three, and its pod becomes idle again a
// minute later, so a wait on one of them alone would miss it. The operator's view serves ready and
// idle as one word out of a turn, so the claim is ready or idle there, or working.
func idleRigWorking(c api.OperatorClaim) bool {
	return claimHeldIn(c, supervise.StateReady, nil) || claimHeldIn(c, supervise.StateWorking, nil)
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

// quiet back-dates when every claim of the project was last written, so the next run of the
// daemon's pod pass reads a pod that has done nothing for longer than the quiet period. Every row
// is moved, a row whose session has reported nothing (activity_at null) among them: an operator's
// stop that lands before the session's first report (launch does not wait for it) leaves such a
// row on a retired claim, and the release of a pod no claim owns measures the period against that
// row as against any other (pods.IdleView.QuietSince). Left out, the row kept the moment of the
// stop, so that release waited the quiet period out on the wall clock, which was longer than the
// rig's wait for it when each wait had a span of its own (CI run 44911423665), and now makes the
// row wait that period out for nothing. The session's own report is left as the session wrote
// it. The rule reads the claim rows and nothing else (pods.IdleView), so the rows are the clock it
// is measured against.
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
		lines = append(lines, fmt.Sprintf("%s: %s, session %q, process %t, task %q",
			c.Token, c.State, c.Session, c.Locator != nil, task))
	}
	slices.Sort(lines)
	return lines
}

// awaitUnownedReleased waits for the issue's pod, that pod's disk and its Sandbox to be gone
// while every claim of the issue stays exactly as it was: the release of a pod no claim owns
// (workflow.UnownedPodRelease) suspends none, so no claim state is a thing to wait for and the
// claims are what must not move.
//
// The claim rows are back-dated every couple of seconds: they are the clock the daemon reads the
// quiet period against. A failure names where the pod stood when the wait last read it, beside
// the launchers' log and the daemon's.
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
			idleRigWorking(r.api.claim(token))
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
// idleRigEventually is this wait at the pace its callers need.
func idleRigWaiting(t *testing.T, what string, pace time.Duration, condition func() bool) {
	t.Helper()
	testwait.WithinPolling(t, testwait.Remaining(t), pace, what, condition)
}

// idleRigEventually waits for condition at the rig's pace, failing with what it waited for.
func idleRigEventually(t *testing.T, what string, condition func() bool) {
	t.Helper()
	idleRigWaiting(t, what, idleRigPoll, condition)
}
