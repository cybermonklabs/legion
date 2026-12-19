package daemon

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/sessionproxy"
	"github.com/sjawhar/legion/daemon/internal/testnats"
)

// idlePassRig is the idle rig of the tests that set its daemon's tick or wait on its daemon's
// passes: every daemon it boots (boot, restart) ticks at idleTick and counts its passes through the
// store's tracer (passes). The rest is idleWakeRig's own, and the other tests of the rig boot that
// rig as it stands.
type idlePassRig struct {
	*idleWakeRig
	// passes counts the passes of every daemon the rig boots, which its store's tracer sees.
	passes *idleRigPassCount
	// idleTick is the daemon's idle and wake tick at every boot (overrides.idleTick).
	idleTick time.Duration
}

// newIdlePassRig is newIdleWakeRig with the daemon ticking at tick and its passes counted. It
// follows newIdleWakeRigWith with no option set, step for step, and that function says why each
// step is there; only the boot is this rig's own (idlePassRig.boot). A change to the assembly of
// newIdleWakeRigWith is a change to this copy as well.
func newIdlePassRig(t *testing.T, tick time.Duration, plans map[string]idleRigPlan, issues ...string) *idlePassRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	if _, err := pool.Exec(context.Background(), idleRigSessionTable()); err != nil {
		t.Fatalf("make the session table the launchers look a resume up in: %v", err)
	}
	natsURL := testnats.URL(t)
	listener := startIdleRigListener(t, natsURL, "idlerig")
	cfg := workflowConfig(t, natsURL)
	cfg.PostgresDSN = pool.Config().ConnString()
	cfg.EnvoyURL = listener.url
	cfg.AdmissionCap = len(issues) + 4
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
			kube: newIssueSandboxAPI(), agents: newIdleRigAgents(t, pool), listener: listener,
			records: record.NewStore(), project: project, logs: &syncBuffer{}, built: &built{}, streamSocket: streamSocket},
		passes: &idleRigPassCount{}, idleTick: tick,
	}
	rig.pods = newIdleRigPods(t, func(string, string) (string, bool, bool) { return rig.address(), false, true },
		cfg.Runtime.Kubernetes.SessionStore.Database,
		func(context.Context, sessionproxy.Signer) (sessionproxy.Dialer, error) {
			return idleRigDialer{address: idleRigHostPort(t, pool)}, nil
		})
	rig.kube.serve(t)
	rig.cfg.Runtime.Kubernetes.Kubeconfig = writeKubeconfig(t, rig.kube.url, "test")
	rig.kube.onPodReady = rig.podReady
	rig.kube.onPodGone = rig.pods.podGone
	rig.kube.onSecret = rig.pods.project
	rig.kube.run(t)

	rig.clock = stillClock{}
	for i, name := range issues {
		key, tree := cfg.Project+"-"+strconv.Itoa(i+1), ""
		if parent, child := idleRigChildOf[name]; child {
			tree = rig.issue(parent).key
		}
		rig.issues = append(rig.issues, rig.seed(name, key, i, tree))
	}
	for name, plan := range plans {
		issue := rig.issue(name)
		rig.agents.setPlan(issue.key, string(issue.role), plan)
	}
	rig.agents.holdEnvoy(true)
	rig.boot()
	rig.awaitListenerReady()
	rig.agents.holdEnvoy(false)
	for _, issue := range rig.issues {
		rig.launch(issue)
	}
	return rig
}

// boot is (idleWakeRig).boot with the daemon ticking at r.idleTick and its store traced by
// r.passes; every other part is that method's, which says why each is there. The log's writer is
// taken on the test's own goroutine, so its cleanup runs after r.stopDaemon's.
func (r *idlePassRig) boot() {
	r.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	logger := slog.New(slog.NewJSONHandler(io.MultiWriter(r.logs, r.logFile()), &slog.HandlerOptions{Level: slog.LevelDebug}))
	go func() {
		done <- run(ctx, r.cfg, logger, bootEnviron(r.cfg, overrides{
			listen: heldListen, streamListen: heldSocketListen(r.streamSocket, r.cfg.WorkerStreamPort), runtime: r.newRuntime, clock: r.clock,
			idleTick: r.idleTick, outboxSweep: idleRigOutboxSweep, storeTracer: r.passes,
			workflowTokens: idleRigAppTokens{workflowTokenRecorder: &workflowTokenRecorder{}}, githubAPI: repositoriesGitHub(r.t), owedRest: testOwedPassRest,
		}))
	}()
	r.stopMu.Lock()
	r.stop, r.done = cancel, done
	r.stopMu.Unlock()
	r.t.Cleanup(r.stopDaemon)
	awaitHealthz(r.t, r.cfg, done)
	transport := &http.Transport{}
	r.t.Cleanup(transport.CloseIdleConnections)
	replies, cancelReplies := replyContext(r.t)
	r.t.Cleanup(cancelReplies)
	r.api = &daemon{t: r.t, cfg: r.cfg, ctx: replies, transport: transport, client: &http.Client{Transport: transport},
		base: "http://127.0.0.1:" + strconv.Itoa(r.cfg.Port)}
	r.api.stopped.Store(true)
}

// restart is (idleWakeRig).restart through this rig's boot, so the daemon it boots again ticks at
// r.idleTick and its passes are counted, as the first one's were.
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
