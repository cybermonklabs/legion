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
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"k8s.io/client-go/util/flowcontrol"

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

const idleRigImage = "ghcr.io/example/worker@sha256:" + "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

const (
	idleRigIdleMinutes     = 5
	idleRigBackstopMinutes = 10
)

const idleRigTick = 250 * time.Millisecond

const idleRigLinger = 72 * time.Hour

const idleRigStopGrace = 60 * time.Second

const idleRigFastPodLoadSettle = time.Millisecond

const idleRigOutboxSweep = time.Second

type idleWakeRig struct {
	t            *testing.T
	root         *testing.T
	cfg          config.Config
	pool         *store.Pool
	natsURL      string
	js           jetstream.JetStream
	board        *liveDispatch
	kube         *issueSandboxAPI
	second       *issueSandboxAPI
	kubeconfigs  map[*issueSandboxAPI]string
	pods         *idleRigPods
	agents       *idleRigAgents
	listener     *idleRigListener
	records      record.Store
	project      string
	logs         *syncBuffer
	built        *built
	api          *daemon
	options      idleRigOptions
	clock        supervise.Clock
	work         *idleRigWorkspaces
	issues       []idleRigIssue
	daemonLog    *os.File
	baseline     map[string]int
	toolsPath    string
	streamSocket *os.File
	apiSocket    *os.File

	stopMu sync.Mutex
	stop   context.CancelFunc
	done   chan error
}

type idleRigIssue struct {
	name     string
	key      string
	tree     string
	pod      string
	role     claim.Role
	roles    []claim.Role
	heldBack chan struct{}
}

type idleRigOptions struct {
	holdAPIPort              bool
	orphanSweep              time.Duration
	entrySweep               time.Duration
	outboxSweep              time.Duration
	podLoadSettle            time.Duration
	noWakeJitter             bool
	wakePaceClock            supervise.Clock
	releaseTiming            projectReleaseTiming
	parallelStarts           bool
	projectSecretsOnWrite    bool
	seededLaunchersOnly      bool
	unpacedKubeRequests      bool
	workspaces               bool
	secondCluster, aimSecond bool
	configure                func(*config.Config)
	controllerPlan           *idleRigPlan
	ListenerEnv              []string
	BeforeBoot               func(*idleWakeRig)
	Clock                    supervise.Clock
	Parents                  map[string]string
	reviewedPulls            []string
}

type idleRigSeed struct {
	name     string
	roles    []claim.Role
	pull     bool
	plan     *idleRigPlan
	heldBack bool
}

var idleRigChildOf = map[string]string{idleRigPastLingerChild: idleRigPastLinger}

func idleRigIsParent(name string) bool {
	for _, root := range idleRigChildOf {
		if root == name {
			return true
		}
	}
	return false
}

func newIdleWakeRig(t *testing.T, plans map[string]idleRigPlan, issues ...string) *idleWakeRig {
	t.Helper()
	return newIdleWakeRigWith(t, idleRigOptions{}, plans, issues...)
}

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
	if options.parallelStarts {
		rig.launchIssues(rig.issues...)
	} else {
		rig.launchAll()
	}
	return rig
}

func newIdleRigWith(t *testing.T, options idleRigOptions, seeds ...idleRigSeed) *idleWakeRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	if _, err := pool.Exec(context.Background(), idleRigSessionTable()); err != nil {
		t.Fatalf("make the session table the launchers look a resume up in: %v", err)
	}
	natsURL := testnats.URL(t)
	listener := startIdleRigListener(t, natsURL, "idlerig", options.ListenerEnv...)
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
	useScratchBrokerListener(&cfg)
	if options.configure != nil {
		options.configure(&cfg)
	}
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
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
	cluster.projectSecretsOnWrite = r.options.projectSecretsOnWrite
	cluster.run(r.t)
}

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

func (r *idleWakeRig) awaitListenerReady() {
	r.t.Helper()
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
		if !restarted && r.daemonReadsWakes() {
			restarted = true
			socket, port := r.listener.socket, r.listener.port
			r.listener.stop()
			r.listener = startIdleRigListenerOn(r.t, r.natsURL, "idlerig", socket, port, r.options.ListenerEnv...)
			r.t.Cleanup(r.stopDaemonAndPods)
		}
		return false
	})
}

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

const idleRigReceiptPrefix = "envoy.receipt."

type idleRigReport struct {
	EventID         string `json:"event_id"`
	Source          string `json:"source"`
	Topic           string `json:"topic"`
	DedupeKey       string `json:"dedupe_key"`
	SourceEventID   string `json:"source_event_id"`
	SourceDedupeKey string `json:"source_dedupe_key"`
	Payload         string `json:"payload"`
}

func idleRigReportSubject(rig *idleWakeRig) string {
	return "notifications.legion." + rig.cfg.Project + ".reports"
}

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

func idleRigRequireTakeReceipt(t *testing.T, rig *idleWakeRig, issue idleRigIssue, holder string, sourceEvents ...string) {
	t.Helper()
	token := string(rig.token(issue))
	subject := idleRigReportSubject(rig)
	reports := idleRigReports(t, rig)
	var taken []idleRigReport
	for _, report := range reports {
		if len(sourceEvents) != 0 && !slices.Contains(sourceEvents, report.SourceEventID) {
			continue
		}
		if report.Source == "envoy" && report.Topic == subject && strings.HasPrefix(report.DedupeKey, idleRigReceiptPrefix) &&
			strings.Contains(report.DedupeKey, token) && strings.Contains(report.Payload, "Session "+holder+", which holds role ") {
			taken = append(taken, report)
		}
	}
	if len(taken) == 0 {
		t.Fatalf("%s holds no take receipt of a notice to %s that session %s took, want one: a notice row of %s ended with no receipt from the listener; the subject holds %+v",
			subject, token, holder, issue.key, reports)
	}
	for _, receipt := range taken {
		row, ok := record.NoticeRowOfKey(receipt.SourceDedupeKey)
		if !ok {
			t.Fatalf("the take receipt %s names the key %q, which names no outbox row", receipt.DedupeKey, receipt.SourceDedupeKey)
		}
		var processed, held bool
		if err := rig.pool.QueryRow(context.Background(), `select
			exists(select 1 from processed_events where source = 'envoy' and event_id = $1),
			exists(select 1 from outbox where id = $2)`, receipt.EventID, row).Scan(&processed, &held); err != nil {
			t.Fatalf("read the daemon's mark of the take receipt %s and its outbox row %d: %v", receipt.DedupeKey, row, err)
		}
		if !processed || held {
			t.Errorf("the take receipt %s of outbox row %d is processed by the daemon %t, and the outbox still holds the row %t; want it processed and the row ended",
				receipt.DedupeKey, row, processed, held)
		}
	}
	if !testwait.Holds(idleRigTakeReceiptWait, idleRigPoll, func() bool {
		sent := rig.listener.receiptsSent(holder)
		for _, receipt := range taken {
			if !slices.Contains(sent, receipt.DedupeKey) {
				return false
			}
		}
		return true
	}) {
		t.Fatalf("the listener logged no line of some take receipt of a notice to %s that session %s took within %s of finding it on %s: %v",
			token, holder, idleRigTakeReceiptWait, subject, taken)
	}
}

const idleRigTakeReceiptWait = 3 * time.Minute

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

func (r *idleWakeRig) stopDaemonAndPods() {
	r.stopDaemon()
	r.pods.stopAll()
}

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

func (r *idleWakeRig) launchAll() {
	r.t.Helper()
	for _, issue := range r.issues {
		if issue.heldBack != nil {
			continue
		}
		r.launch(issue)
	}
}

func idleRigDatabase(t *testing.T, pool *store.Pool) string {
	t.Helper()
	return pool.Config().ConnConfig.Database
}

func idleRigUser(t *testing.T, pool *store.Pool) string {
	t.Helper()
	return pool.Config().ConnConfig.User
}

func idleRigSessionPassword(t *testing.T, pool *store.Pool) {
	t.Helper()
	if os.Getenv("PGPASSWORD") != pool.Config().ConnConfig.Password {
		t.Fatal("PGPASSWORD does not hold the password of the rig's database: TestMain sets it from LEGION_TEST_PG_DSN, and the rig's database is on another login")
	}
}

func idleRigHostPort(t *testing.T, pool *store.Pool) string {
	t.Helper()
	conn := pool.Config().ConnConfig
	return conn.Host + ":" + strconv.Itoa(int(conn.Port))
}

func (r *idleWakeRig) address() string {
	r.built.mu.Lock()
	defer r.built.mu.Unlock()
	return r.built.address
}

const idleRigControllerPod = "controller"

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
		keep = issue.roles
		if !r.options.seededLaunchersOnly && !slices.Contains(keep, claim.RoleArchitect) {
			keep = append(slices.Clone(keep), claim.RoleArchitect)
		}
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

func idleRigPullNumber(key string) int {
	sum := 0
	for _, b := range []byte(key) {
		sum = (sum*31 + int(b)) % 9000
	}
	return 1000 + sum
}

func idleRigHead(key string) string {
	head := ""
	for len(head) < 40 {
		head += fmt.Sprintf("%x", key)
	}
	return head[:40]
}

func (r *idleWakeRig) github() string {
	r.t.Helper()
	pulls := map[int]string{}
	for _, name := range r.options.reviewedPulls {
		issue := r.issue(name)
		pulls[idleRigPullNumber(issue.key)] = issue.key
	}
	return idleRigGitHub(r.owner(), pulls)
}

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

func (r *idleWakeRig) boot() {
	r.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	logger := slog.New(slog.NewJSONHandler(io.MultiWriter(r.logs, r.logFile()), &slog.HandlerOptions{Level: slog.LevelDebug}))
	o := overrides{
		listen: heldListen, streamListen: heldSocketListen(r.streamSocket, r.cfg.WorkerStreamPort), runtime: r.newRuntime,
		clock: r.clock, idleTick: idleRigTick, orphanSweep: r.options.orphanSweep,
		entrySweep: r.options.entrySweep, outboxSweep: idleRigOutboxSweep,
		workflowTokens: idleRigAppTokens{workflowTokenRecorder: &workflowTokenRecorder{}}, githubAPI: r.github(), owedRest: testOwedPassRest,
		podStartClock: supervise.RealClock{},
		podLoadSettle: r.options.podLoadSettle,
		noWakeJitter:  r.options.noWakeJitter,
		wakePaceClock: r.options.wakePaceClock,
		releaseTiming: r.options.releaseTiming,
	}
	if r.options.outboxSweep > 0 {
		o.outboxSweep = r.options.outboxSweep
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
	r.api = &daemon{t: r.t, cfg: r.cfg, transport: transport, client: &http.Client{Transport: transport},
		base: "http://127.0.0.1:" + strconv.Itoa(r.cfg.Port)}
	r.api.stopped.Store(true)
}

func (r *idleWakeRig) owner() *testing.T {
	if r.root != nil {
		return r.root
	}
	return r.t
}

func (r *idleWakeRig) step(name string, f func(t *testing.T)) bool {
	owner := r.owner()
	return owner.Run(name, func(t *testing.T) {
		r.root, r.t, r.api.t = owner, t, t
		defer func() { r.t, r.api.t = owner, owner }()
		f(t)
	})
}

func (r *idleWakeRig) logFile() io.Writer {
	r.t.Helper()
	if r.daemonLog == nil {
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

const idleRigLogTailBytes = 32 << 10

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

func (r *idleWakeRig) restart() {
	r.t.Helper()
	r.stopDaemon()
	if !r.options.holdAPIPort {
		rebindHeldPorts(r.t, &r.cfg)
	}
	r.boot()
}

func (r *idleWakeRig) newRuntime(ctx context.Context, listener *stream.Listener, address string, tokens appauth.Source, roleApps appauth.RoleApps,
	_ func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, _ func() []ghrepo.Repository,
	held func() bool,
) (legionruntime.Runtime, error) {
	r.built.mu.Lock()
	r.built.address = address
	r.built.mu.Unlock()
	k := *r.cfg.Runtime.Kubernetes
	k.AgentSecrets = nil
	podConfig := r.cfg
	podConfig.Runtime.Kubernetes = &k
	opts, err := rigSandboxOptions(podConfig, k, r.project, lookup(nil), slog.New(slog.NewJSONHandler(r.logs, nil)))
	if err != nil {
		return nil, fmt.Errorf("sandboxOptions: %w", err)
	}
	tools := r.toolsDir()
	opts.Conns, opts.StreamURL, opts.Store, opts.RoleApps, opts.ProjectReleaseHolds = listener, address, st, roleApps, held
	opts.Tokens = idleRigTokens{}
	opts.GitHubBundles = appauth.GitHubBundles(idleRigBundleTokens{}, func(repo ghrepo.Repository) bool { return strings.EqualFold(repo.String(), liveRepo) },
		ghrepo.Renames{}, nil, nil, opts.RoleApps, opts.Log)

	opts.ControllerCredential = func(_ context.Context, defaultOwner string) (ghconfig.Bundle, error) {
		rendered := ghconfig.Render("ghs_idle_rig", string(appauth.Review), time.Now().Add(time.Hour))
		owner := strings.Split(liveRepo, "/")[0]
		if defaultOwner != "" {
			owner = defaultOwner
		}
		return ghconfig.Bundle{Default: owner, Dirs: map[string]ghconfig.Rendered{owner: rendered}}, nil
	}
	opts.GitHubDirs = func(ghrepo.Repository, []appauth.AppRole) []string {
		return []string{strings.Split(liveRepo, "/")[0]}
	}
	opts.CacheRepositories = func() []ghrepo.Repository { return nil }
	opts.Tools.Legion = idleRigLegionTool(r.t, tools, r.agents.url)
	opts.Agent = idleRigAgentTool(r.t, tools)
	opts.DaemonURL = r.cfg.DaemonURL
	opts.EnvoyURL = r.cfg.EnvoyURL
	restConfig, err := kubeClient(k)
	if err != nil {
		return nil, err
	}
	restConfig.ContentType, restConfig.AcceptContentTypes = "application/json", "application/json"
	if r.options.unpacedKubeRequests {
		restConfig.RateLimiter = flowcontrol.NewFakeAlwaysRateLimiter()
	}
	rt, err := sandbox.New(ctx, restConfig, opts)
	if err != nil {
		return nil, fmt.Errorf("sandbox.New: %w", err)
	}
	listener.SetLauncherResolver(rt.LauncherResolver())
	_ = tokens
	return rt, nil
}

func (r *idleWakeRig) toolsDir() string {
	r.t.Helper()
	r.stopMu.Lock()
	defer r.stopMu.Unlock()
	if r.toolsPath == "" {
		r.toolsPath = testtmp.Dir(r.t, "legion")
	}
	return r.toolsPath
}

type idleRigAppTokens struct{ *workflowTokenRecorder }

func (t idleRigAppTokens) Token(ctx context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	lease, err := t.workflowTokenRecorder.Token(ctx, role, owner)
	if err != nil {
		return lease, err
	}
	lease.Identity.Email = "1+" + lease.Identity.Name + "@users.noreply.github.com"
	return lease, nil
}

type idleRigTokens struct{}

func (idleRigTokens) Token(context.Context, ghrepo.Repository) (string, error) {
	return "idle-rig-provision", nil
}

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

func (r *idleWakeRig) launch(issue idleRigIssue) {
	r.t.Helper()
	r.launchIssues(issue)
}

func (r *idleWakeRig) launchIssues(issues ...idleRigIssue) {
	r.t.Helper()
	defer func() {
		if r.t.Failed() {
			r.t.Log(r.diagnose())
		}
	}()
	nudged := map[claim.Token]time.Time{}
	names := make([]string, 0, len(issues))
	for _, issue := range issues {
		names = append(names, issue.key)
	}
	idleRigEventually(r.t, "the pods of "+strings.Join(names, ", ")+" running their roles, registered and ready", func() bool {
		claims := r.api.claims()
		up := true
		for _, issue := range issues {
			for _, role := range issue.roles {
				token := r.roleToken(issue, role)
				state := listedClaim(r.t, claims, token)
				if idleRigWorking(state.State) && r.agents.role(issue.key, string(role)).Registered > 0 {
					continue
				}
				up = false
				if state.State == string(supervise.StateSuspended) && time.Since(nudged[token]) > 3*time.Second {
					nudged[token] = time.Now()
					r.api.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/resume", nil, true)
				}
			}
		}
		return up
	})
}

func (r *idleWakeRig) diagnose() string {
	daemonLog := strings.Split(strings.TrimSpace(r.logs.String()), "\n")
	if len(daemonLog) > 40 {
		daemonLog = daemonLog[len(daemonLog)-40:]
	}
	return "launchers:\n" + r.pods.log() + "\ndaemon:\n" + strings.Join(daemonLog, "\n")
}

func idleRigWorking(state string) bool {
	switch supervise.ClaimState(state) {
	case supervise.StateReady, supervise.StateWorking, supervise.StateIdle:
		return true
	}
	return false
}

func (r *idleWakeRig) token(issue idleRigIssue) claim.Token {
	r.t.Helper()
	return r.roleToken(issue, issue.role)
}

func (r *idleWakeRig) roleToken(issue idleRigIssue, role claim.Role) claim.Token {
	r.t.Helper()
	token, err := claim.NewToken(r.project, issue.key, role)
	if err != nil {
		r.t.Fatal(err)
	}
	return token
}

func (r *idleWakeRig) markPrompts() {
	r.baseline = map[string]int{}
	for _, issue := range r.issues {
		r.baseline[issue.key] = len(r.agents.prompts(issue.key, string(issue.role)))
	}
}

func (r *idleWakeRig) newPrompts(issue idleRigIssue) []idleRigMessage {
	prompts := r.agents.prompts(issue.key, string(issue.role))
	from := r.baseline[issue.key]
	if from > len(prompts) {
		return nil
	}
	return prompts[from:]
}

func (r *idleWakeRig) quiet() {
	r.t.Helper()
	if _, err := r.pool.Exec(context.Background(),
		`update claims set updated_at = now() - interval '30 minutes'
		 where project = $1`, r.project); err != nil {
		r.t.Fatalf("back-date the project's claims: %v", err)
	}
}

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

func (r *idleWakeRig) awaitReleased(issues ...idleRigIssue) {
	r.t.Helper()
	seen := make([]string, len(issues))
	defer func() {
		if r.t.Failed() {
			r.t.Logf("the pods of the rig, as the wait last read them:\n%s", strings.Join(seen, "\n"))
			r.t.Log(r.diagnose())
		}
	}()
	idleRigEventually(r.t, "every pod of the rig released", func() bool {
		r.quietWritten(issues...)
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

func (r *idleWakeRig) awaitResumed(issue idleRigIssue, registrations int) {
	r.t.Helper()
	token := r.token(issue)
	idleRigEventually(r.t, "the pod of "+issue.key+" back with its role registered again", func() bool {
		return r.agents.role(issue.key, string(issue.role)).Registered >= registrations &&
			idleRigWorking(r.api.claim(token).State)
	})
}

func (r *idleWakeRig) retry(issue idleRigIssue, fresh bool) {
	r.t.Helper()
	token := r.token(issue)
	status, body := r.api.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/retry",
		api.RetryRequest{FreshSession: fresh}, true)
	if status != http.StatusOK && status != http.StatusAccepted {
		r.t.Fatalf("the operator's retry of %s = %d %s", token, status, body)
	}
}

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

func (r *idleWakeRig) publishDispatch(subject string, event map[string]any) {
	r.t.Helper()
	stored, eventID := r.board.storeNext(event)
	r.publish(subject, "dispatch", eventID, string(stored))
}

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

func (r *idleWakeRig) loggedWhere(msg string, match func(entry map[string]any) bool) int {
	count := 0
	for _, entry := range r.loggedEntries(msg) {
		if match(entry) {
			count++
		}
	}
	return count
}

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

const idleRigPoll = idleRigTick

func idleRigWaiting(t *testing.T, what string, pace time.Duration, condition func() bool) {
	t.Helper()
	testwait.WithinPolling(t, testwait.Remaining(t), pace, what, condition)
}

func idleRigEventually(t *testing.T, what string, condition func() bool) {
	t.Helper()
	idleRigWaiting(t, what, idleRigPoll, condition)
}
