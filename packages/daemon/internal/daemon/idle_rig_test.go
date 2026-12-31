package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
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
	"k8s.io/client-go/util/flowcontrol"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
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
	idleTick                 time.Duration
	storeTracer              pgx.QueryTracer
	orphanSweep              time.Duration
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
	launchTools              func(*sandbox.Options)
	wrapRuntime              func(*sandbox.Runtime) legionruntime.Runtime
	ListenerEnv              []string
	BeforeBoot               func(*idleWakeRig)
	Clock                    supervise.Clock
	Parents                  map[string]string
	reviewedPulls            []string
	StageBound               time.Duration
	// MergingRole names the role whose task merges its issue's pull request in each plan selectTaskPlans holds.
	MergingRole claim.Role
}

type idleRigSeed struct {
	name     string
	roles    []claim.Role
	pull     bool
	plan     *idleRigPlan
	heldBack bool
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
		seeds[i] = idleRigSeed{name: name, roles: []claim.Role{claim.RoleImplementer}}
		if plan, ok := plans[name]; ok {
			seeds[i].plan = &plan
		}
	}
	before := options.BeforeBoot
	options.BeforeBoot = func(r *idleWakeRig) {
		if before != nil {
			before(r)
		}
		for name, plan := range plans {
			if !slices.Contains(issues, name) {
				t.Fatalf("the rig seeded no issue called %s", name)
			}
			issue := r.issue(name)
			r.agents.setPlan(issue.key, string(issue.role), plan)
		}
	}
	rig := newIdleRigWith(t, options, seeds...)
	if options.parallelStarts {
		rig.launchAtOnce()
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
	apiSocket := takeHeldSocket(t, "127.0.0.1:"+strconv.Itoa(cfg.Port))
	cfg.Linger = idleRigLinger
	cfg.WorkerStopTimeout = idleRigStopGrace
	idleRigSessionPassword(t, pool)
	cfg.Runtime = config.Runtime{Name: "kubernetes", Kubernetes: &config.Kubernetes{
		Namespace: sandboxNamespace, Image: idleRigImage, StorageClass: "standard", IssueVolume: "1Gi",
		Resources: config.DefaultResources(), RepositoryCache: config.DefaultRepositoryCache(),
		SessionStore: ompsessions.Store{Kind: ompsessions.StoreCloudSQLIAM,
			Database: ompsessions.Database{Instance: "legion-test:us-central1:sessions", Name: idleRigDatabase(t, pool), User: idleRigUser(t, pool)}},
	}}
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
		streamSocket: streamSocket, apiSocket: apiSocket}
	board.publish = func(subject, eventID, dedupeKey, payload string) error {
		_, err := rig.publishEnvelope(subject, "dispatch", eventID, dedupeKey, payload)
		return err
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
		rig.pods.workspaceOf = func(pod string) (string, bool) {
			live, ok := rig.work.running(pod)
			return live.dir, ok
		}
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
		if child {
			tree = rig.issue(parent).key
		}
		rig.issues = append(rig.issues, rig.seed(seed, keys[i], i, tree))
	}
	rig.selectTaskPlans()
	if options.controllerPlan != nil {
		rig.agents.setPlan(idleRigControllerPod, string(claim.RoleController), *options.controllerPlan)
	}
	if options.BeforeBoot != nil {
		options.BeforeBoot(rig)
	}
	rig.boot()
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
		if children := r.childrenOf(r.options.Parents, issue); len(children) > 0 {
			r.awaitChildrenWait(issue, children)
			continue
		}
		r.launch(issue)
	}
}

func (r *idleWakeRig) launchAtOnce() {
	r.t.Helper()
	var starts []idleRigIssue
	for _, issue := range r.issues {
		if len(r.childrenOf(r.options.Parents, issue)) == 0 {
			starts = append(starts, issue)
		}
	}
	r.launchIssues(starts...)
	for _, issue := range r.issues {
		if children := r.childrenOf(r.options.Parents, issue); len(children) > 0 {
			r.awaitChildrenWait(issue, children)
		}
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
	r.board.create(key, "in_progress", parent, root)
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
		if err := r.records.PutSlot(ctx, tx, record.Slot{Issue: key, Index: index, AdmittedAt: time.Now()}); err != nil {
			return err
		}
		if !root || !seed.pull {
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
	var pod string
	for _, role := range seed.roles {
		token, err := claim.NewToken(r.project, key, role)
		if err != nil {
			r.t.Fatal(err)
		}
		if _, err := st.AdmitClaim(ctx, supervise.Claim{
			Token: token, Project: r.project, Tree: tree, Issue: key, Role: role, Generation: 1,
			State: supervise.StateQueued,
		}); err != nil {
			r.t.Fatalf("record the queued %s of %s: %v", role, key, err)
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
		listen: heldSocketListen(r.apiSocket, r.cfg.Port), streamListen: heldSocketListen(r.streamSocket, r.cfg.WorkerStreamPort), runtime: r.newRuntime,
		clock: r.clock, idleTick: idleRigTick, orphanSweep: r.options.orphanSweep,
		outboxSweep:    idleRigOutboxSweep,
		workflowTokens: idleRigAppTokens{workflowTokenRecorder: &workflowTokenRecorder{}}, githubAPI: r.github(), owedRest: testOwedPassRest,
		podStartClock: supervise.RealClock{},
		podLoadSettle: r.options.podLoadSettle,
		noWakeJitter:  r.options.noWakeJitter,
		wakePaceClock: r.options.wakePaceClock,
		releaseTiming: r.options.releaseTiming,
	}
	if r.options.idleTick > 0 {
		o.idleTick = r.options.idleTick
	}
	o.storeTracer = r.options.storeTracer
	if r.options.outboxSweep > 0 {
		o.outboxSweep = r.options.outboxSweep
	}
	go func() {
		done <- run(ctx, r.cfg, logger, bootEnviron(r.cfg, o))
	}()
	r.stopMu.Lock()
	r.stop, r.done = cancel, done
	r.stopMu.Unlock()
	r.owner().Cleanup(r.stopDaemonAtCleanup)
	if r.options.StageBound == 0 {
		awaitHealthz(r.t, r.cfg, done)
	} else {
		r.awaitBoundedHealthz(done)
	}
	if r.options.StageBound != 0 {
		r.t.Logf("image drift: daemon boot completed on %s", r.cfg.Runtime.Kubernetes.Image)
	}
	transport := &http.Transport{}
	r.owner().Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport}
	if r.options.StageBound != 0 {
		client.Timeout = min(15*time.Second, r.options.StageBound)
	}
	r.api = &daemon{t: r.t, cfg: r.cfg, transport: transport, client: client,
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

func (r *idleWakeRig) observeStage(what string, read func(context.Context) (bool, string)) {
	r.t.Helper()
	r.t.Logf("image drift: waiting for %s", what)
	bound := testwait.Bounded(r.t, r.options.StageBound, testwait.Margin())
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
	done := r.detachDaemon()
	if done == nil {
		return
	}
	if r.options.StageBound != 0 {
		bound := testwait.Bounded(r.t, r.options.StageBound, testwait.Margin())
		reportRunError(r.t, testwait.ReceiveWithin(r.t, bound, "image drift: daemon stop", r.diagnose(), done))
		return
	}
	reportRunError(r.t, testwait.Receive(r.t, "the daemon's run to return after its stop", done))
}

func (r *idleWakeRig) stopDaemonAtCleanup() {
	if done := r.detachDaemon(); done != nil {
		awaitStopAtTeardown(r.t, r.options.StageBound, done, r.diagnose)
	}
}

func (r *idleWakeRig) detachDaemon() <-chan error {
	r.stopMu.Lock()
	stop, done := r.stop, r.done
	r.stop, r.done = nil, nil
	r.stopMu.Unlock()
	if stop == nil {
		return nil
	}
	stop()
	return done
}

func awaitStopAtTeardown(t testing.TB, bound time.Duration, done <-chan error, diagnose func() string) {
	ctx, cancel := stopAtTeardownContext(t, bound)
	defer cancel()
	select {
	case err := <-done:
		reportRunError(t, err)
		return
	case <-ctx.Done():
	}
	select {
	case err := <-done:
		reportRunError(t, err)
	default:
		end, _ := ctx.Deadline()
		t.Errorf("the daemon's run had not returned after its stop by its cleanup deadline %s\n%s", end.UTC().Format(time.RFC3339Nano), diagnose())
	}
}

func stopAtTeardownContext(t testing.TB, bound time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := testwait.TeardownContext(t)
	if bound == 0 {
		return ctx, cancel
	}
	bounded, cancelBound := context.WithTimeout(ctx, bound)
	return bounded, func() {
		cancelBound()
		cancel()
	}
}

func reportRunError(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Errorf("run: %v", err)
	}
}

func (r *idleWakeRig) restart() {
	r.t.Helper()
	r.stopDaemon()
	r.boot()
}

func (r *idleWakeRig) newRuntime(ctx context.Context, listener *stream.Listener, address string, _ appauth.Source, roleApps appauth.RoleApps,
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
	if r.options.launchTools != nil {
		r.options.launchTools(&opts)
	}
	rt, err := sandbox.New(ctx, restConfig, opts)
	if err != nil {
		return nil, fmt.Errorf("sandbox.New: %w", err)
	}
	listener.SetLauncherResolver(rt.LauncherResolver())
	if r.options.wrapRuntime != nil {
		return r.options.wrapRuntime(rt), nil
	}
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
	if r.options.StageBound != 0 {
		for _, issue := range issues {
			token := r.token(issue)
			r.observeStage("issue "+issue.name+"'s original pod and registered worker", func(_ context.Context) (bool, string) {
				c := r.api.claim(token)
				seen := r.agents.role(issue.key, string(issue.role))
				pod, exists := r.kube.controllerSandboxPodOf(issue.pod)
				return idleRigWorking(c) && seen.Registered > 0,
					fmt.Sprintf("claim=%s, session=%q, registrations=%d, sandbox=%s, pod=%q, exists=%t",
						c.State, c.Session, seen.Registered, r.kube.mode(issue.pod), pod.uid, exists)
			})
		}
		return
	}
	retried := map[claim.Token]time.Time{}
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
				if idleRigWorking(state) && r.agents.role(issue.key, string(role)).Registered > 0 {
					continue
				}
				up = false
				if role != issue.role && claimHeldIn(state, supervise.StateQueued, nil) && time.Since(retried[token]) > 3*time.Second {
					retried[token] = time.Now()
					r.api.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/retry", nil, true)
				}
			}
		}
		return up
	})
}

func (r *idleWakeRig) childrenOf(parents map[string]string, parent idleRigIssue) []idleRigIssue {
	var children []idleRigIssue
	for _, issue := range r.issues {
		if name, child := parents[issue.name]; child && name == parent.name {
			children = append(children, issue)
		}
	}
	return children
}

// selectTaskPlans holds in Dispatch, for each seeded issue, the plan an owner selected for the phase the rig seeds it
// in. Since #13801 the daemon gives a phase worker no step from its claim (workflow/catch_up.go claimReady) and starts
// it only for a task of the issue's selected plan (task_reconcile.go taskgraph.Decide, task_launch.go
// launchSelectedTask), so each role the seed launches but the architect has its task: its agent is the role, so the
// task launches the seeded claim (task_launch.go runSelectedTask: claim.AgentToken of the role is claim.NewToken), and
// its type is the role's type in the deployment, as the daemon's default plan types it (workflow_configuration.go).
// The daemon still starts the architect from its claim. A parent's plan delegates to each child a task that binds it
// (child_issue), and the parent's own tasks need those delegations, so no role of the parent works while a child is
// open.
func (r *idleWakeRig) selectTaskPlans() {
	r.t.Helper()
	roles := r.cfg.Deployment().Roles
	for _, issue := range r.issues {
		tasks := []dispatch.WorkflowTask{}
		needs := []string{}
		for i, child := range r.childrenOf(r.options.Parents, issue) {
			id := fmt.Sprintf("child-%d", i+1)
			needs = append(needs, id)
			tasks = append(tasks, dispatch.WorkflowTask{ID: id, Role: string(child.role), Type: string(roles[string(child.role)].Type),
				Needs: []string{}, ChildIssue: child.key, Merges: new(false)})
		}
		for _, role := range issue.roles {
			if role == claim.RoleArchitect {
				continue
			}
			tasks = append(tasks, dispatch.WorkflowTask{ID: string(role), BlockID: string(role), Role: string(role), Agent: string(role),
				Type: string(roles[string(role)].Type), Needs: slices.Clone(needs), Merges: new(role == r.options.MergingRole)})
		}
		if len(tasks) > len(needs) {
			r.board.selectTaskPlan(issue.key, tasks)
		}
	}
}

// reportTask stands the role of issue as done with its task: the board holds the report its worker sends at the
// issue's head (liveDispatch.reportTask) and publishes its events as Dispatch's broker does, and the daemon drops the
// task's delivery. Only that report lets another delivery reach the worker: the claim keeps its task-launch delivery
// for the life of the launch and refuses every other delivery while it does (supervise/delivery.go:396-397,
// 1612-1614). The daemon reads the issue's workflow on each Dispatch notification of the issue (task_reconcile.go
// reconcile), and drops a confirmed task delivery whose attempt's report stands once its worker is out of a turn
// (task_launch_delivery.go:37-52). So the report waits until the claim is idle with its role's own taken task, and
// the wait after it reads the drop itself: the claim holds no delivery. A wait that ends unmet, and the board's report,
// fail t, the subtest that reports. The reads the waits poll, the daemon's claims and the stored claim state, still
// fail the test that built the rig when they cannot read.
func (r *idleWakeRig) reportTask(t *testing.T, issue idleRigIssue) {
	t.Helper()
	token := r.token(issue)
	idleRigEventually(t, fmt.Sprintf("the %s of %s idle with its own taken task, to report it", issue.role, issue.key), func() bool {
		c, ok := r.claimsByToken()[token]
		return ok && c.Pending != nil && idleRigNoUntakenTask(c, issue, issue.role) && claimHeldIn(c, supervise.StateIdle, r.api.stored(token))
	})
	receipt := r.board.reportTask(t, issue.key, string(issue.role), idleRigHead(issue.key))
	idleRigEventually(t, fmt.Sprintf("the daemon dropping the delivery of the %s task of %s, whose report %s Dispatch holds", issue.role, issue.key, receipt.ID), func() bool {
		c, ok := r.claimsByToken()[token]
		return ok && c.Pending == nil
	})
}

// awaitChildrenWait checks that no role of a parent works while its children are open. The parent's selected plan
// delegates a task to each child (child_issue), and its own tasks need those delegations. Such a parent holds no
// awaiting_children phase: its plan is no positional plan, so admission reads no legacy child wait for it and drops
// the implicit one (admit/admit.go:223-229, 3013-3015; record/children_first.go:265-270), and Dispatch holds no task
// of the parent ready until each child closes (envoy dispatch/workflowstore task_dependency_graph.go:237-238 and
// task_dependency_results.go:239-243, 255-258). The daemon takes only a task a workflow read showed ready, or one
// whose take it already reserved, before it launches any work of the task (task_launch.go:35-79 launchSelectedTask).
// So the board fails the test on any take of a task of the parent while a child is open, whenever it comes
// (failTakesWhileChildOpen), and this check first finds that the daemon asked to take none so far, granted or refused.
// Each custody change of a child's task (its take, close or open) sends the parent a task dependency wake (envoy
// dispatch/outbox/publisher.go:1436-1451), and the daemon reloads the parent on it (intake/task_issue.go:987-999). So
// the check also waits for a read of the parent's workflow after the latest custody change of each child, then finds
// that no role of the parent registered and no pod or Sandbox of it exists. That read can come from another path of
// the daemon that reads the workflow, so it only marks a time by which a reload could have started work; a take
// such work makes later still fails the test on the board.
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
	if !r.board.failTakesWhileChildOpen(parent.key) {
		r.t.Fatalf("the board holds no task plan of the parent %s, so no plan of it delegates to its children %v", parent.key, keys)
	}
	if takes := r.board.taskTakes(parent.key); takes != 0 {
		r.t.Fatalf("the daemon asked %d times to take a task of the parent %s while its children %v are open: a parent with an open child starts no phase and no role of it works (dispatch://INFRA-3320 R9)",
			takes, parent.key, keys)
	}
	idleRigEventually(r.t, fmt.Sprintf("a read of the workflow of the parent %s after the latest custody change of each of its open children %s, whose tasks need them, or a role of it registering",
		parent.key, strings.Join(keys, ", ")), func() bool {
		return r.agents.role(parent.key, string(parent.role)).Registered > 0 || r.board.readSinceChildChanges(parent.key, keys)
	})
	if seen := r.agents.role(parent.key, string(parent.role)); seen.Registered > 0 {
		r.t.Fatalf("the parent %s ran its %s (%d registrations, session %q) while its children %v are open: a parent with an open child starts no phase and no role of it works (dispatch://INFRA-3320 R9)",
			parent.key, parent.role, seen.Registered, seen.Session, keys)
	}
	if r.kube.pod(parent.pod) || r.kube.sandbox(parent.pod) != nil {
		r.t.Fatalf("the parent %s has a pod (%t) or a Sandbox (%t) while its children %v are open: no role of a waiting parent works (dispatch://INFRA-3320 R9)",
			parent.key, r.kube.pod(parent.pod), r.kube.sandbox(parent.pod) != nil, keys)
	}
}

func (r *idleWakeRig) diagnose() string {
	daemonLog := strings.Split(strings.TrimSpace(r.logs.String()), "\n")
	if len(daemonLog) > 40 {
		daemonLog = daemonLog[len(daemonLog)-40:]
	}
	return "launchers:\n" + r.pods.log() + "\ndaemon:\n" + strings.Join(daemonLog, "\n")
}

func idleRigWorking(c api.OperatorClaim) bool {
	return claimHeldIn(c, supervise.StateReady, nil) || claimHeldIn(c, supervise.StateWorking, nil)
}

// idleRigNoUntakenTask says whether the claim of an issue's role holds no task its role has not taken: no delivery,
// or the confirmed delivery of this role's own task of this issue, whose first line names the task, the issue and the
// role (task_launch_brief.go:52). It reads the task key as the role, as selectTaskPlans keys each role's task.
// renderTaskLaunchBrief is the daemon's only writer of that line, so it marks a task-launch delivery: the claim's
// delivery view carries no other mark of one (api/operator_claim.go:90-101).
// A task worker keeps its task-launch delivery Pending after it confirms it ((*Machine).settle, supervise/delivery.go:1612-1614).
func idleRigNoUntakenTask(c api.OperatorClaim, issue idleRigIssue, role claim.Role) bool {
	if c.Pending == nil {
		return true
	}
	first, _, _ := strings.Cut(c.Pending.Task, "\n")
	return c.Pending.ConfirmedAt != nil && first == fmt.Sprintf("Work on task %s of %s as %s.", role, issue.key, role)
}

func TestIdleRigNoUntakenTaskReadsOnlyTheRolesOwnTakenTask(t *testing.T) {
	t.Parallel()
	issue := idleRigIssue{key: "T-1"}
	confirmed := time.Date(2026, 12, 31, 1, 0, 0, 0, time.UTC)
	// brief renders a task launch's text as the daemon does (renderTaskLaunchBrief, task_launch_brief.go:45-54) for the
	// role's task of key. The task key is the role: idleRigNoUntakenTask assumes it, as selectTaskPlans sets it.
	brief := func(key string, role claim.Role) string {
		t.Helper()
		c := taskTextOf(string(role))
		c.snapshot = dispatch.WorkflowSnapshot{Issue: key}
		c.attempt = dispatch.WorkflowAttempt{Definition: dispatch.WorkflowTask{Role: string(role)}}
		c.launch = store.SavedTaskLaunch{TaskLaunch: claim.TaskLaunch{Issue: key, Task: string(role)}}
		text, err := renderTaskLaunchBrief(c.snapshot, c.attempt, c.launch, c.confirmed, taskTextOptions{})
		if err != nil {
			t.Fatalf("render the %s task text of %s: %v", role, key, err)
		}
		return text
	}
	own := brief(issue.key, claim.RoleImplementer)
	for _, tc := range []struct {
		name    string
		pending *api.DeliveryView
		want    bool
	}{
		{"no delivery", nil, true},
		{"its own task, taken", &api.DeliveryView{Task: own, ConfirmedAt: &confirmed}, true},
		{"its own task, not taken", &api.DeliveryView{Task: own}, false},
		{"another role's task, taken", &api.DeliveryView{Task: brief(issue.key, claim.RoleReviewer), ConfirmedAt: &confirmed}, false},
		{"its role's task of another issue, taken", &api.DeliveryView{Task: brief("T-10", claim.RoleImplementer), ConfirmedAt: &confirmed}, false},
		{"a phase prompt, taken", &api.DeliveryView{Task: "Continue Workflow. Issue: T-1. Phase: implementing.", ConfirmedAt: &confirmed}, false},
	} {
		if got := idleRigNoUntakenTask(api.OperatorClaim{Pending: tc.pending}, issue, claim.RoleImplementer); got != tc.want {
			t.Errorf("%s: idleRigNoUntakenTask = %t, want %t", tc.name, got, tc.want)
		}
	}
}

func idleRigRunningWord(state string) bool { return state == string(api.ClaimRunning) }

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

func (r *idleWakeRig) awaitReported(token claim.Token, kinds string) {
	r.t.Helper()
	idleRigEventually(r.t, fmt.Sprintf("the report of %s naming background work %q", token, kinds), func() bool {
		var background bool
		var held string
		err := r.pool.QueryRow(context.Background(),
			`select activity_background, activity_kinds from claims where token = $1 and activity_at is not null`,
			string(token)).Scan(&background, &held)
		if errors.Is(err, pgx.ErrNoRows) {
			return false
		}
		if err != nil {
			r.t.Fatalf("read the activity report of %s: %v", token, err)
		}
		return background == (kinds != "") && held == kinds
	})
}

func (r *idleWakeRig) awaitResumed(issue idleRigIssue, registrations int) {
	r.t.Helper()
	token := r.token(issue)
	idleRigEventually(r.t, "the pod of "+issue.key+" back with its role registered again", func() bool {
		return r.agents.role(issue.key, string(issue.role)).Registered >= registrations &&
			idleRigWorking(r.api.claim(token))
	})
}

func (r *idleWakeRig) publish(subject, source, eventID, payload string) uint64 {
	r.t.Helper()
	sequence, err := r.publishEnvelope(subject, source, eventID, eventID, payload)
	if err != nil {
		r.t.Fatalf("publish %s: %v", subject, err)
	}
	return sequence
}

// publishEnvelope sends payload on subject in the envelope a broker publisher sends, keyed for deduplication by
// dedupeKey, and answers the stream sequence the broker stored it at. Dispatch gives each task dependency wake it
// derives from one event that event's id and a dedupe key of its own (envoy dispatch/outbox/publisher.go:1655-1672).
func (r *idleWakeRig) publishEnvelope(subject, source, eventID, dedupeKey, payload string) (uint64, error) {
	data, err := json.Marshal(map[string]any{
		"event_id": eventID, "source": source, "source_event_id": eventID + "-source", "topic": subject,
		"dedupe_key": dedupeKey, "issued_at": time.Now().UnixMilli(), "payload_summary": "idle rig event",
		"payload": payload, "trace_id": eventID + "-trace",
	})
	if err != nil {
		return 0, fmt.Errorf("encode the %s envelope: %w", subject, err)
	}
	ack, err := r.js.Publish(context.Background(), subject, data)
	if err != nil {
		return 0, err
	}
	return ack.Sequence, nil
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

func (r *idleWakeRig) stopRole(issue idleRigIssue) {
	r.t.Helper()
	token := r.token(issue)
	status, body := r.api.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/stop", nil, true)
	if status != http.StatusOK && status != http.StatusAccepted {
		r.t.Fatalf("the operator's stop of %s = %d %s", token, status, body)
	}
	idleRigEventually(r.t, "the stopped role of "+issue.key+" recording no process", func() bool {
		stopped := r.api.claim(token)
		return claimHeldIn(stopped, supervise.StateQueued, nil) && stopped.Locator == nil
	})
	if !r.kube.pod(issue.pod) || r.kube.sandbox(issue.pod) == nil {
		r.t.Fatalf("the pod of %s reads pod %t and sandbox %t after its role was stopped, want the pod a stop leaves standing with nobody in it",
			issue.key, r.kube.pod(issue.pod), r.kube.sandbox(issue.pod) != nil)
	}
}

func watchedLog() (*syncBuffer, *slog.Logger) {
	logs := &syncBuffer{}
	return logs, slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
}

func releaseLogLines(logs *syncBuffer, message string) []string {
	var found []string
	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.Contains(line, `msg="`+message+`"`) {
			found = append(found, line)
		}
	}
	return found
}

type idlePassRig struct {
	*idleWakeRig
	passes *idleRigPassCount
}

func newIdlePassRig(t *testing.T, tick time.Duration, options idleRigOptions, plans map[string]idleRigPlan, issues ...string) *idlePassRig {
	t.Helper()
	passes := &idleRigPassCount{}
	options.idleTick, options.storeTracer = tick, passes
	return &idlePassRig{idleWakeRig: newIdleWakeRigWith(t, options, plans, issues...), passes: passes}
}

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

func (r *idlePassRig) settle(what string, passes int64, counts []*atomic.Int64, check func()) {
	r.t.Helper()
	from := make([]int64, len(counts))
	for i, count := range counts {
		from[i] = count.Load()
	}
	observeUntil := time.Now().Add(time.Duration(passes) * r.options.idleTick)
	idleRigEventually(r.t, what, func() bool {
		check()
		if time.Now().Before(observeUntil) {
			return false
		}
		for i, count := range counts {
			if count.Load() <= from[i]+passes {
				return false
			}
		}
		return true
	})
	check()
}
