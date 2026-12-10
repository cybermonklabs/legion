//go:build e2e

// The no-plugin-install control's driver (scripts/e2e/stale-plugin-no-install-kind.sh, which
// builds it with `-tags e2e`, owns the throwaway kind cluster, the Postgres and the NATS server it
// runs against, and picks the two worker images). A claim whose launch installs no plugin — a
// Claude Code role in an issue pod, whose plugin is the pod image's own claude-envoy — keeps the
// policy it had before automatic refreshes waited for a role's background work: it is served on
// the contract it registered with, and it is never relaunched for its plugin (supervise's
// staleRegistration and StaleRefusesCalls, this package's noPluginInstall and staleForTheLane,
// api's staleClaim). TestAClaudeCodeClaimOnAnotherContractKeepsItsPod holds that over a fake
// runtime; this driver holds it with a real Claude Code, the claude-envoy of an older worker image,
// and the head's daemon on a real cluster.
//
// The daemon is the whole daemon at the checkout's head (run, through startDaemonLogging) under
// `runtime: kubernetes`, its legion.yaml read by the daemon's own loader. Its runtime is the Agent
// Sandbox runtime on the kind cluster, built as the kind proofs build theirs
// (burstableLiveRuntime) over the daemon's own worker stream and store, with the runtime's own
// agent command, so the issue pod's implementer is a real Claude Code under the image's `legion
// claude-bridge`, its MCP server the image's claude-envoy. The daemon can relaunch onto a plugin
// (runtime.kubernetes.plugins names a pair), so the no-install rule, and no degraded mode, is what
// keeps the claim.
//
// It boots twice, on one store, one worker stream address and one set of stand-ins. The first boot
// configures the older worker image (LEGION_E2E_OLD_IMAGE): the issue's implementer is launched on
// it, registers on the older contract, says it is ready and reports its first turn's activity.
// The second boot is the same daemon configured with the head's own image (LEGION_E2E_IMAGE),
// which is what a deployment's upgrade does: the pod is kept on the older image, and every orphan
// sweep writes the Sandbox runtime's image-drift warning for it (sandbox's warnPodDrift). That
// warning is how this driver counts sweeps. The stale-plugin pass's own line, `daemon: the
// stale-plugin pass posted its claims`, is written only by a pass that posts a claim, and the pass
// never posts a claim whose launch installs no plugin (staleForTheLane), so a run whose one worker
// is such a claim writes none.
//
// The four checks print `check <name>: pass <detail>`, or `check <name>: fail <detail>` and end
// the test there:
//   - no-install-register: the worker's one registration was answered 200, and the daemon's line
//     for it names the older contract;
//   - no-install-served: each of its ready and activity calls was answered 204, and the store
//     holds its report;
//   - no-install-no-relaunch: across the restart onto the head's image and two sweeps, the claim
//     keeps its generation and its process, and registers nothing more;
//   - no-install-not-counted: the state's claimsToRefresh reads 0 while the project's one claim is
//     stale and holds a capability.
//
// What the driver stands in for lies outside that policy: the store and NATS are real servers of
// the script's, Dispatch is the package's board (liveDispatch), Envoy's listener answers the
// daemon's publishes as noticeListener does and the pod's session as the plugins' pane harness
// does (noInstallEnvoy), GitHub's REST root answers the proof's public repository alone, the App
// tokens are workflowTokenRecorder's placeholders, the shared public leak check is the kind
// proofs' stand-in (serveLiveLeakCheck), and Claude Code's model endpoint is a stand-in that
// answers every turn with one WAITING line. Every address a pod is handed is on the driver
// container's own address on the kind network (LEGION_E2E_STREAM_HOST), which pods reach. The
// daemon's API is reached by the pod through a recorder (noInstallAnswers) that passes each call
// on and keeps the status the daemon answered, which is what the first two checks read.
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// The daemon's API port and its worker stream's port, the same at both boots: the pod's shim
// dials the stream at the second boot where it dialled it at the first, and the recorder passes
// the pod's calls to the API port whichever boot holds it.
const (
	noInstallAPIPort    = 13370
	noInstallStreamPort = 13371
)

// The daemon's routes the pod's claude-envoy calls, which the first two checks read.
const (
	noInstallRegisterRoute = "/legion/v1/claims/register"
	noInstallReadyRoute    = "/legion/v1/claims/ready"
	noInstallActivityRoute = "/legion/v1/claims/activity"
)

// noInstallRegistered is the daemon's line for a registration it accepted, written just before the
// 200 (api's register); noInstallStaleRefused is its line for every call it refuses for the
// caller's plugin contract (api's logStaleRefusal).
const (
	noInstallRegistered   = "api: claim registered"
	noInstallStaleRefused = "api: refused a call from a process on another plugin contract"
)

// noInstallProvider is the model stand-in's provider name, which the answers it streams name.
const noInstallProvider = "noinstallpane"

// noInstallWaitingReply is the text the model stand-in answers every turn with: a WAITING line,
// which claude-envoy's phase reminder takes as a worker that said what it waits on.
const noInstallWaitingReply = "WAITING on the daemon's next task."

// The waits of the run, each the bound of one fact the cluster has to bring about.
const (
	// noInstallLaunch bounds the issue pod's first launch to the worker's registration: the
	// repository cache, workspace-init's clone, the start script's install of the pinned Claude
	// Code from the npm registry, and Claude Code's own start.
	noInstallLaunch = 25 * time.Minute
	// noInstallTurn bounds the worker's first turn after its ready, and noInstallTask how long
	// the driver waits for the workflow's own task before it delivers one of the operator's.
	noInstallTurn = 10 * time.Minute
	noInstallTask = 4 * time.Minute
	// noInstallSweeps bounds the two orphan sweeps after the second boot, each a minute apart
	// (orphanSweepInterval), the shim's redial of the new worker stream among them.
	noInstallSweeps = 6 * time.Minute
)

// noInstallPoll is how often a wait asks the daemon or the cluster.
const noInstallPoll = 2 * time.Second

// noInstallKind is one run of the control: its environment, its stand-ins, the store it seeds, the
// daemon of the boot that runs now, and what the checks found.
type noInstallKind struct {
	t   *testing.T
	ctx context.Context
	// host is the driver container's address on the kind network, every stand-in's host;
	// dir the run's directory under LEGION_E2E_WORK.
	host, dir string
	// oldImage and headImage are the two worker images by digest, and oldContract and
	// headContract the contracts the script read from their commits' trees.
	oldImage, headImage       string
	oldContract, headContract int
	// storeDSN, sessionDSN and natsURL are the script's servers: the daemon's store by the
	// Postgres container's name, the session database a pod's launcher reaches by its address,
	// and the NATS server by its address.
	storeDSN, sessionDSN, natsURL string
	// kubeconfig and kubeContext are the cluster the script made, as the driver container reads
	// it (kind's internal kubeconfig).
	kubeconfig, kubeContext string
	// project is the Dispatch project, issue its one issue and token the issue's implementer.
	project, projectToken, issue string
	token                        claim.Token
	board                        *liveDispatch
	notices                      *noticeListener
	answers                      *noInstallAnswers
	model                        *modelStandin
	envoyURL, githubAPI          string
	leakCheckAPI                 string
	logs                         *recordingLog
	st                           *store.Store
	rc                           *rest.Config
	clients                      *kubernetes.Clientset
	d                            *daemon
	// registered is the worker's one registration, and process the claim as the first two
	// checks left it: its generation and its process.
	registered noInstallAnswer
	process    api.OperatorClaim
}

// TestStalePluginNoInstallKindLive boots the head's daemon on the older worker image, has it
// launch the issue's Claude Code implementer, boots it again on the head's own image, and runs the
// four checks of the package comment.
func TestStalePluginNoInstallKindLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live).
	fixtureenv.Live(t)
	r := newNoInstallKind(t)
	r.boot(r.oldImage)
	r.check("no-install-register", r.registers)
	r.check("no-install-served", r.served)
	r.check("no-install-no-relaunch", r.keptOverTheUpgrade)
	r.check("no-install-not-counted", r.notCounted)
}

// newNoInstallKind reads the script's environment, starts the stand-ins on the driver's address,
// creates the stream the daemon's intake consumes, migrates and seeds the store, and puts the
// project's providers Secret on the cluster.
func newNoInstallKind(t *testing.T) *noInstallKind {
	t.Helper()
	env := map[string]string{}
	for _, name := range []string{"LEGION_E2E_KUBECONFIG", "LEGION_E2E_KUBE_CONTEXT", "LEGION_E2E_IMAGE", "LEGION_E2E_OLD_IMAGE",
		"LEGION_E2E_HEAD_CONTRACT", "LEGION_E2E_OLD_CONTRACT", "LEGION_E2E_STREAM_HOST", "LEGION_E2E_WORK",
		"LEGION_E2E_STORE_DSN", "LEGION_E2E_SESSION_DSN", "LEGION_E2E_NATS_URL"} {
		if env[name] = os.Getenv(name); env[name] == "" {
			t.Fatalf("%s is unset; scripts/e2e/stale-plugin-no-install-kind.sh sets it", name)
		}
	}
	// The control creates Sandboxes, so it runs only on a kind cluster, the one its script made,
	// and never on whatever the operator's current context is.
	if !strings.HasPrefix(env["LEGION_E2E_KUBE_CONTEXT"], "kind-") {
		t.Fatalf("LEGION_E2E_KUBE_CONTEXT %q is no kind cluster's context (kind-<name>); the control runs only on the cluster its script creates", env["LEGION_E2E_KUBE_CONTEXT"])
	}
	r := &noInstallKind{t: t, ctx: testwait.Context(t), host: env["LEGION_E2E_STREAM_HOST"],
		dir: filepath.Join(env["LEGION_E2E_WORK"], "stale-plugin-no-install"), oldImage: env["LEGION_E2E_OLD_IMAGE"], headImage: env["LEGION_E2E_IMAGE"],
		storeDSN: env["LEGION_E2E_STORE_DSN"], sessionDSN: env["LEGION_E2E_SESSION_DSN"], natsURL: env["LEGION_E2E_NATS_URL"],
		kubeconfig: env["LEGION_E2E_KUBECONFIG"], kubeContext: env["LEGION_E2E_KUBE_CONTEXT"]}
	var err error
	if r.oldContract, err = strconv.Atoi(env["LEGION_E2E_OLD_CONTRACT"]); err != nil {
		t.Fatalf("LEGION_E2E_OLD_CONTRACT %q is no contract: %v", env["LEGION_E2E_OLD_CONTRACT"], err)
	}
	if r.headContract, err = strconv.Atoi(env["LEGION_E2E_HEAD_CONTRACT"]); err != nil {
		t.Fatalf("LEGION_E2E_HEAD_CONTRACT %q is no contract: %v", env["LEGION_E2E_HEAD_CONTRACT"], err)
	}
	// The script read both contracts from the commits' trees; the head's is the one this binary,
	// built from the same checkout, speaks, and a stale claim is one whose contract is another.
	if r.headContract != api.DaemonAPIVersion() {
		t.Fatalf("the script read contract %d from the head's tree, and this driver, built from that checkout, speaks %d", r.headContract, api.DaemonAPIVersion())
	}
	if r.oldContract == r.headContract {
		t.Fatalf("the older image's contract %d is the head's own, so its claim would be no stale one", r.oldContract)
	}
	if err := os.MkdirAll(r.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	fmt.Printf("   head contract %d, image %s; older contract %d, image %s\n", r.headContract, r.headImage, r.oldContract, r.oldImage)

	// A Dispatch project key is at most ten characters, and the daemon's project is its Dispatch
	// project, so the run's project is a short one of its own, as late_completion_live_test.go's is.
	r.project = "NI" + randomSuffix(t)[:6]
	r.issue = r.project + "-1"
	if r.projectToken, err = claim.ProjectToken(r.project); err != nil {
		t.Fatal(err)
	}
	if r.token, err = claim.NewToken(r.projectToken, r.issue, claim.RoleImplementer); err != nil {
		t.Fatal(err)
	}
	log := evidenceFile(t, filepath.Join(r.dir, "daemon.log"))
	r.logs = newRecordingLog(slog.New(slog.NewJSONHandler(log, &slog.HandlerOptions{Level: slog.LevelDebug})))

	r.board = &liveDispatch{t: t, project: r.project, lists: true, issues: map[string]liveDispatchIssue{}, handoffs: map[string]map[string]any{},
		steps: map[string]map[string]any{}, plans: map[string]map[string]any{}}
	r.board.url = noInstallServe(t, r.host, r.board)
	r.notices = newNoticeListener()
	r.envoyURL = noInstallServe(t, r.host, noInstallEnvoy{notices: r.notices})
	r.model = &modelStandin{name: noInstallProvider}
	r.model.url = noInstallServe(t, r.host, noInstallModel{r.model})
	r.answers = newNoInstallAnswers(t, "http://"+net.JoinHostPort("127.0.0.1", strconv.Itoa(noInstallAPIPort)))
	r.answers.url = noInstallServe(t, r.host, r.answers)
	r.githubAPI = noInstallGitHub(t)
	r.leakCheckAPI = serveLiveLeakCheck(t)

	testnats.CreateStream(t, workflowJetStream(t, r.natsURL), jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
	if r.st, err = store.Open(r.ctx, r.storeDSN); err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(r.st.Close)
	if _, err := r.st.Migrate(r.ctx); err != nil {
		t.Fatalf("migrate the store: %v", err)
	}
	cfg := r.config("boot-older-image", r.oldImage)
	r.seed(cfg)

	if r.rc, err = kubeClient(*cfg.Runtime.Kubernetes); err != nil {
		t.Fatal(err)
	}
	if err := sandbox.CheckInstalled(r.ctx, r.rc, agentSandbox); err != nil {
		t.Fatalf("the cluster check: %v", err)
	}
	if r.clients, err = kubernetes.NewForConfig(r.rc); err != nil {
		t.Fatal(err)
	}
	r.putProvidersSecret(cfg)
	return r
}

// config writes the run's legion.yaml for one boot, under name, with image as the worker image,
// and loads it with the daemon's own loader. Everything else is the same at both boots: the
// store, the stream's address, the URLs every pod is told and the pod's environment, so the pod
// the first boot launched is the second boot's as it stands. The implementer runs on Claude Code;
// its model route is the deployment's own, as docs/deployment.md says to give it: ANTHROPIC_API_KEY
// through provider_keys, ANTHROPIC_BASE_URL and ANTHROPIC_MODEL in runtime.kubernetes.pod.env.
// runtime.kubernetes.plugins names a pair, so the daemon can relaunch onto a plugin
// (plan.pluginRelaunchable) and the claim is kept by the no-install rule alone; nothing is at the
// two paths, since no launch of this run may install them. The issue pod's reservation is the
// shared clone proof's (sharedCloneLiveResources), sized for one node of a hosted runner.
func (r *noInstallKind) config(name, image string) config.Config {
	r.t.Helper()
	dir := filepath.Join(r.dir, name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		r.t.Fatal(err)
	}
	for file, content := range map[string]string{
		"envoy-token": "placeholder-envoy-token", "operator-token": testOperatorToken, "dispatch-token": "placeholder-dispatch-token",
	} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(content+"\n"), 0o600); err != nil {
			r.t.Fatal(err)
		}
	}
	var podEnv strings.Builder
	for _, pair := range append([]string{"ANTHROPIC_BASE_URL=" + r.model.url, "ANTHROPIC_MODEL=" + stepModelsClaudeModel}, stepModelsClaudeQuiet...) {
		variable, value, _ := strings.Cut(pair, "=")
		fmt.Fprintf(&podEnv, "        %s: %q\n", variable, value)
	}
	kubeconfig, kubeContext := r.kubeconfig, r.kubeContext
	body := fmt.Sprintf(`project: %[1]s
controller: operator
postgres_dsn: %[2]q
state_dir: %[3]s
bind: 0.0.0.0
advertise_host: %[4]s
port: %[5]d
worker_stream_port: %[6]d
daemon_url: %[7]s
envoy_url: %[8]s
envoy_token_file: ./envoy-token
operator_token_file: ./operator-token
dispatch_url: %[9]s
dispatch_token_file: ./dispatch-token
nats_urls: [%[10]s]
worker_boot_timeout_seconds: 300
projects:
  %[1]s: {}
github_apps:
  implement: { app_id: "1", private_key_command: "exit 1" }
  review: { app_id: "2", private_key_command: "exit 1" }
worker_backends:
  implementer: claude
provider_keys:
  %[11]s: ANTHROPIC_API_KEY_STANDIN
runtime:
  kubernetes:
    namespace: legion
    image: %[12]s
    storage_class: standard
    kubeconfig: %[13]s
    context: %[14]s
    session_store: postgres
    session_dsn_secret: SESSION_DSN
    plugins:
      pi_legion: /opt/legion/stale-plugin-no-install/pi-legion.tgz
      pi_envoy: /opt/legion/stale-plugin-no-install/pi-envoy.tgz
    pod:
      env:
%[15]s%[16]s`, r.project, r.storeDSN, filepath.Join(r.dir, "state"), r.host, noInstallAPIPort, noInstallStreamPort,
		r.answers.url, r.envoyURL, r.board.url, r.natsURL, claudeKeyVariable, image, kubeconfig, kubeContext, podEnv.String(), sharedCloneLiveResources)
	path := filepath.Join(dir, "legion.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		r.t.Fatal(err)
	}
	cfg, err := config.LoadForValidation(path, nil)
	if err != nil {
		r.t.Fatalf("load %s: %v", path, err)
	}
	if cfg.LeakCheck, err = liveLeakCheckSetting(); err != nil {
		r.t.Fatal(err)
	}
	return cfg
}

// seed records the issue as a running daemon leaves an admitted root in implementing whose
// implementer the daemon suspended, as the idle rig seeds one (idleWakeRig.seed): its record on
// the proof's public repository, its slot, its tree's lifecycle, the implementer's claim and its
// prompt, and its place on the board.
func (r *noInstallKind) seed(cfg config.Config) {
	r.t.Helper()
	repo := burstableLiveRepository.String()
	records := record.NewStore()
	if err := store.Transact(r.ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutIssue(ctx, tx, record.Issue{
			Key: r.issue, Repo: repo, DefaultBranch: "master", GitHubRepo: repo, Project: r.project, Tree: r.issue,
			Title: "A Claude Code worker on an older plugin", Phase: phase.Implementing, Generation: 1, Status: "in_progress",
			HandedOver: true, Rank: "U",
		}); err != nil {
			return err
		}
		return records.PutSlot(ctx, tx, record.Slot{Issue: r.issue, Index: 0, AdmittedAt: time.Now()})
	}); err != nil {
		r.t.Fatalf("record issue %s: %v", r.issue, err)
	}
	if _, err := r.st.OpenTreeLifecycle(r.ctx, r.projectToken, r.issue, treelifecycle.AuthorityWorkflow); err != nil {
		r.t.Fatalf("open the lifecycle of %s: %v", r.issue, err)
	}
	if _, err := r.st.AdmitClaim(r.ctx, supervise.Claim{
		Token: r.token, Project: r.projectToken, Tree: r.issue, Issue: r.issue, Role: claim.RoleImplementer, Generation: 1,
		State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByDaemon,
	}); err != nil {
		r.t.Fatalf("record the suspended implementer of %s: %v", r.issue, err)
	}
	writePrompt(r.t, cfg, r.token)
	r.board.place(r.issue, "in_progress", "", true)
	fmt.Printf("   seeded %s in implementing on %s, its implementer %s suspended by the daemon\n", r.issue, repo, r.token)
}

// putProvidersSecret puts the project's providers Secret on the cluster (putLiveProvidersSecret)
// and sets its session database key to the real database the pod's launcher keeps Claude Code's
// transcript in: the claim's registration waits for that save (claude-envoy's
// waitForSavedTranscript), so the kind proofs' placeholder, which no sleep stub dials, would hold
// it forever. The provider key keeps its placeholder, which the model stand-in never reads.
func (r *noInstallKind) putProvidersSecret(cfg config.Config) {
	r.t.Helper()
	putLiveProvidersSecret(r.ctx, r.t, cfg, slog.New(r.logs))
	key := cfg.Runtime.Kubernetes.SessionStore.DSNSecretKey()
	secrets := r.clients.CoreV1().Secrets(cfg.Runtime.Kubernetes.Namespace)
	held, err := secrets.Get(r.ctx, sandbox.ProvidersSecretName(r.projectToken), metav1.GetOptions{})
	if err != nil {
		r.t.Fatalf("read the providers Secret: %v", err)
	}
	held.Data[key] = []byte(r.sessionDSN)
	if _, err := secrets.Update(r.ctx, held, metav1.UpdateOptions{}); err != nil {
		r.t.Fatalf("set the providers Secret's %s: %v", key, err)
	}
	fmt.Printf("   providers Secret %s/%s: %s names the run's session database\n", held.Namespace, held.Name, key)
}

// boot starts the daemon on the run's legion.yaml with image as the worker image, over the
// Sandbox runtime this run builds (runtime), and keeps it as r.d.
func (r *noInstallKind) boot(image string) {
	r.t.Helper()
	name := "boot-older-image"
	if image == r.headImage {
		name = "boot-head-image"
	}
	cfg := r.config(name, image)
	r.d = startDaemonLogging(r.t, cfg, overrides{
		runtime:        r.runtime(cfg),
		workflowTokens: idleRigAppTokens{workflowTokenRecorder: &workflowTokenRecorder{}},
		githubAPI:      r.githubAPI,
	}, slog.New(r.logs))
	fmt.Printf("   the daemon at contract %d serves on port %d, worker image %s (%s)\n", api.DaemonAPIVersion(), noInstallAPIPort, image, name)
}

// runtime is the daemon's runtime factory for cfg: the Agent Sandbox runtime on the kind cluster,
// as the kind proofs build theirs (burstableLiveRuntime), over the stream and the store the daemon
// hands it, at the address its pods dial, recording each start in a kept pod as boot's own factory
// does (keptPodStart), and with the runtime's own agent command in place of those proofs' sleep
// stub. Its log is the daemon's, so the drift warnings the sweeps read are in it.
func (r *noInstallKind) runtime(cfg config.Config) runtimeFactory {
	return func(ctx context.Context, listener *stream.Listener, address string, _ appauth.Source,
		_ func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, _ func() []ghrepo.Repository) (runtime.Runtime, error) {
		rt, _, err := burstableLiveRuntime(ctx, cfg, r.rc, listener, r.leakCheckAPI, slog.New(r.logs), burstableLiveRepository, func(opts *sandbox.Options) {
			opts.Store, opts.StreamURL, opts.Agent = st, address, nil
			opts.KeptPodStart = keptPodStart(st, opts.Project)
		})
		if err != nil {
			return nil, err
		}
		return rt, nil
	}
}

// check runs one check of the control and prints its line: `check <name>: pass <detail>`, or
// `check <name>: fail <why>`, after which the test ends.
func (r *noInstallKind) check(name string, body func() (string, error)) {
	r.t.Helper()
	detail, err := body()
	if err != nil {
		fmt.Printf("check %s: fail %v\n", name, err)
		r.t.Fatalf("check %s: %v", name, err)
	}
	fmt.Printf("check %s: pass %s\n", name, detail)
}

// registers waits for the worker's registration, resuming the suspended claim as an operator
// would until the daemon has launched it, and holds it to the one registration the run makes:
// answered 200 for the issue's implementer, the daemon's own line for it naming the older
// contract, and the claim recording that contract. The recorder passes every call any pod makes,
// and the run's one pod is the worker's, so every registration it saw is the worker's.
func (r *noInstallKind) registers() (string, error) {
	var (
		registrations []noInstallAnswer
		held          api.OperatorClaim
		nudged        time.Time
	)
	arrived := testwait.Holds(noInstallLaunch, noInstallPoll, func() bool {
		if registrations = r.answers.on(noInstallRegisterRoute); len(registrations) > 0 {
			return true
		}
		held = r.d.claim(r.token)
		if held.State == string(supervise.StateSuspended) && time.Since(nudged) > 10*time.Second {
			nudged = time.Now()
			r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(r.token)+"/resume", nil, true)
		}
		return held.State == string(supervise.StateFailed)
	})
	if !arrived {
		return "", fmt.Errorf("no registration reached the daemon within %s of the boot; the claim is %s (last start failure %q, last death %q)",
			noInstallLaunch, held.State, held.LastStartFailure, held.LastDeathCause)
	}
	if len(registrations) == 0 {
		return "", fmt.Errorf("the claim failed before its worker registered: last start failure %q, last death %q", held.LastStartFailure, held.LastDeathCause)
	}
	if len(registrations) != 1 {
		return "", fmt.Errorf("the run saw %d registrations, want the worker's one: %s", len(registrations), describeAnswers(registrations))
	}
	r.registered = registrations[0]
	if r.registered.status != http.StatusOK || r.registered.claim != r.token {
		return "", fmt.Errorf("the worker's registration was answered %d naming claim %q, want 200 naming %s", r.registered.status, r.registered.claim, r.token)
	}
	if r.registered.pluginContract != r.oldContract {
		return "", fmt.Errorf("the worker registered declaring contract %d, want the older image's %d", r.registered.pluginContract, r.oldContract)
	}
	lines := r.logs.matching(func(l loggedRecord) bool {
		return l.Message == noInstallRegistered && fmt.Sprint(l.Attrs["claim"]) == string(r.token)
	})
	if len(lines) != 1 || lines[0].Attrs["pluginContract"] != float64(r.oldContract) || lines[0].Attrs["generation"] != float64(r.registered.generation) {
		return "", fmt.Errorf("the daemon wrote %d %q lines for %s (%v), want one naming generation %d and pluginContract %d",
			len(lines), noInstallRegistered, r.token, lines, r.registered.generation, r.oldContract)
	}
	held = r.d.claim(r.token)
	if held.Generation != r.registered.generation || held.PluginContract != r.oldContract || held.Locator == nil || held.Locator.Sandbox == nil {
		return "", fmt.Errorf("the claim records generation %d, plugin contract %d and process %v, want generation %d, contract %d and a pod's process",
			held.Generation, held.PluginContract, held.Locator, r.registered.generation, r.oldContract)
	}
	pod, err := r.podOf(held)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(r.dir, "result"), []byte(pod+" "+held.Locator.Sandbox.Name+"\n"), 0o600); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s registered at generation %d declaring contract %d to the daemon at contract %d, answered 200, in pod %s (%s)",
		r.token, held.Generation, r.oldContract, api.DaemonAPIVersion(), pod, held.Locator.Incarnation), nil
}

// served waits for the worker's first turn, delivering the operator's task where the workflow's
// own has not started one within noInstallTask, and holds every ready and activity call the
// worker has made to a 204, the store to its report of the registered generation, and the daemon
// to no stale refusal of the claim.
func (r *noInstallKind) served() (string, error) {
	delivered := false
	began := time.Now()
	reported := testwait.Holds(noInstallTurn+noInstallTask, noInstallPoll, func() bool {
		if len(r.answers.of(noInstallActivityRoute, r.token)) > 0 {
			return true
		}
		if !delivered && time.Since(began) > noInstallTask {
			held := r.d.claim(r.token)
			if held.State == string(supervise.StateReady) || held.State == string(supervise.StateIdle) {
				delivered = true
				status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(r.token)+"/deliver",
					api.DeliverRequest{Task: "Say what you are waiting on, in one line."}, true)
				fmt.Printf("   no turn within %s of the registration; the operator's task was delivered: %d %s\n", noInstallTask, status, strings.TrimSpace(string(body)))
			}
		}
		return false
	})
	readies, activities := r.answers.of(noInstallReadyRoute, r.token), r.answers.of(noInstallActivityRoute, r.token)
	if !reported {
		return "", fmt.Errorf("the worker reported no activity within %s of its registration (ready calls: %s; model requests: %d)",
			noInstallTurn+noInstallTask, describeAnswers(readies), r.model.count())
	}
	if len(readies) == 0 {
		return "", fmt.Errorf("the worker reported its activity (%s) and made no ready call", describeAnswers(activities))
	}
	for _, answer := range append(append([]noInstallAnswer{}, readies...), activities...) {
		if answer.status != http.StatusNoContent {
			return "", fmt.Errorf("the daemon answered %s %d, want 204; ready calls: %s; activity calls: %s",
				answer.route, answer.status, describeAnswers(readies), describeAnswers(activities))
		}
	}
	if refused := r.logs.matching(func(l loggedRecord) bool {
		return l.Message == noInstallStaleRefused && fmt.Sprint(l.Attrs["claim"]) == string(r.token)
	}); len(refused) > 0 {
		return "", fmt.Errorf("the daemon refused %d calls of %s for its plugin contract: %v", len(refused), r.token, refused)
	}
	report, found, err := r.st.ClaimActivity(r.ctx, r.token, r.registered.generation)
	if err != nil {
		return "", err
	}
	if !found {
		return "", fmt.Errorf("the store holds no activity report of %s at generation %d, though %d activity calls were answered 204",
			r.token, r.registered.generation, len(activities))
	}
	r.process = r.d.claim(r.token)
	return fmt.Sprintf("%d ready and %d activity calls of %s, each answered 204; the store holds its report of generation %d at %s (background %t)",
		len(readies), len(activities), r.token, r.registered.generation, report.At.Format(time.RFC3339), report.Background), nil
}

// keptOverTheUpgrade stops the daemon and boots it again configured with the head's own image,
// then waits for two orphan sweeps, each read by its drift warning for the worker's Sandbox, and
// holds the claim to what the first boot left: its generation, its process, its older contract,
// one registration in the whole run, and its pod on the older image.
func (r *noInstallKind) keptOverTheUpgrade() (string, error) {
	sandboxName := r.process.Locator.Sandbox.Name
	r.d.stop()
	from := r.logs.count()
	r.boot(r.headImage)
	prefix := "sandbox runtime: " + sandboxName + " runs image "
	var drifts []loggedRecord
	swept := testwait.Holds(noInstallSweeps, noInstallPoll, func() bool {
		drifts = recordsSince(r.logs, from, func(l loggedRecord) bool {
			return strings.HasPrefix(l.Message, prefix) && l.Attrs["sandbox"] == sandboxName
		})
		return len(drifts) >= 2
	})
	held := r.d.claim(r.token)
	if !swept {
		return "", fmt.Errorf("the head's daemon wrote %d drift warnings for %s within %s of its boot, want two sweeps' (the claim is %s at generation %d)",
			len(drifts), sandboxName, noInstallSweeps, held.State, held.Generation)
	}
	if held.Generation != r.process.Generation || held.Locator == nil || held.Locator.Incarnation != r.process.Locator.Incarnation {
		return "", fmt.Errorf("over two sweeps of the head's daemon %s moved from generation %d (%s) to generation %d (%v): it was relaunched",
			r.token, r.process.Generation, r.process.Locator.Incarnation, held.Generation, held.Locator)
	}
	if registrations := r.answers.on(noInstallRegisterRoute); len(registrations) != 1 {
		return "", fmt.Errorf("the run saw %d registrations, want the worker's one: %s", len(registrations), describeAnswers(registrations))
	}
	if held.PluginContract != r.oldContract || !supervise.HoldsCapability(supervise.ClaimState(held.State)) {
		return "", fmt.Errorf("the claim records contract %d in state %s, want the older contract %d and a live process", held.PluginContract, held.State, r.oldContract)
	}
	image, err := r.rolesImage(held)
	if err != nil {
		return "", err
	}
	if image != r.oldImage {
		return "", fmt.Errorf("the worker's pod runs %s, want the older image %s it was launched on", image, r.oldImage)
	}
	return fmt.Sprintf("the daemon booted again on %s; over its drift warnings for %s at %s and %s, %s kept generation %d and process %s on %s at contract %d, with one registration in the run",
		r.headImage, sandboxName, drifts[0].at.Format(time.RFC3339), drifts[1].at.Format(time.RFC3339), r.token, held.Generation,
		held.Locator.Incarnation, image, held.PluginContract), nil
}

// notCounted reads the state's claimsToRefresh off the wire and holds it to 0 while the project's
// one claim is a stale claim of every other term the count reads (staleForTheLane): a session, a
// capability, a contract other than the daemon's and no update round.
func (r *noInstallKind) notCounted() (string, error) {
	state := bootState(r.t, r.d)
	raw, ok := state[api.ClaimsToRefreshField]
	if !ok {
		return "", fmt.Errorf("the state carries no %s", api.ClaimsToRefreshField)
	}
	var count int
	if err := json.Unmarshal(raw, &count); err != nil {
		return "", fmt.Errorf("decode %s %s: %v", api.ClaimsToRefreshField, raw, err)
	}
	claims := r.d.claims()
	if len(claims) != 1 || claims[0].Token != r.token {
		tokens := make([]string, 0, len(claims))
		for _, c := range claims {
			tokens = append(tokens, string(c.Token))
		}
		return "", fmt.Errorf("the daemon holds claims %v, want %s alone", tokens, r.token)
	}
	held := claims[0]
	if held.PluginContract == api.DaemonAPIVersion() || held.Session == "" || held.UpdateRound != "" || !supervise.HoldsCapability(supervise.ClaimState(held.State)) {
		return "", fmt.Errorf("the claim is %s at contract %d with session %q and update round %q, want a stale claim the count's other terms take",
			held.State, held.PluginContract, held.Session, held.UpdateRound)
	}
	if count != 0 {
		return "", fmt.Errorf("%s = %d with %s the project's one claim, want 0: its launch installs no plugin", api.ClaimsToRefreshField, count, r.token)
	}
	return fmt.Sprintf("%s = 0 with %s the project's one claim, %s at contract %d under the daemon's %d, session %s, no update round",
		api.ClaimsToRefreshField, r.token, held.State, held.PluginContract, api.DaemonAPIVersion(), held.Session), nil
}

// podOf names the pod whose uid the claim's process records.
func (r *noInstallKind) podOf(held api.OperatorClaim) (string, error) {
	pods, err := r.clients.CoreV1().Pods(held.Locator.Sandbox.Namespace).List(r.ctx, metav1.ListOptions{})
	if err != nil {
		return "", err
	}
	for _, pod := range pods.Items {
		if string(pod.UID) == held.Locator.Sandbox.PodUID {
			return pod.Name, nil
		}
	}
	return "", fmt.Errorf("no pod in %s has the uid %s the claim's process records", held.Locator.Sandbox.Namespace, held.Locator.Sandbox.PodUID)
}

// rolesImage is the image of the roles container of the pod the claim's process records.
func (r *noInstallKind) rolesImage(held api.OperatorClaim) (string, error) {
	name, err := r.podOf(held)
	if err != nil {
		return "", err
	}
	pod, err := r.clients.CoreV1().Pods(held.Locator.Sandbox.Namespace).Get(r.ctx, name, metav1.GetOptions{})
	if err != nil {
		return "", err
	}
	for _, container := range pod.Spec.Containers {
		if container.Name == held.Locator.Sandbox.Container {
			return container.Image, nil
		}
	}
	return "", fmt.Errorf("pod %s has no container %s", name, held.Locator.Sandbox.Container)
}

// recordsSince is each record the log kept from its from-th on that want takes: what a boot wrote,
// read from the count taken before it began.
func recordsSince(logs *recordingLog, from int, want func(loggedRecord) bool) []loggedRecord {
	logs.mu.Lock()
	defer logs.mu.Unlock()
	var matched []loggedRecord
	for _, kept := range logs.records[from:] {
		if want(kept) {
			matched = append(matched, kept)
		}
	}
	return matched
}

// noInstallServe serves handler on host at a port the kernel picks, until the test ends, and
// answers its URL: httptest's server on a listener of the driver's own address on the kind
// network, which pods reach, where httptest's own would listen on loopback.
func noInstallServe(t *testing.T, host string, handler http.Handler) string {
	t.Helper()
	listener, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Fatalf("listen on %s: %v", host, err)
	}
	server := httptest.NewUnstartedServer(handler)
	_ = server.Listener.Close()
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)
	return server.URL
}

// noInstallEnvoy is Envoy's listener as both sides of the run reach it at the one envoy_url a
// deployment has: the daemon's publishes and its role reads answered as noticeListener answers
// them, and the pod's session answered as the pane listener answers a pane (newPaneListener: the
// session, a machine and no topics for every path, the consumer delivery on a subscribe), with
// each role the session claims recorded, so a read of that role names its holder.
type noInstallEnvoy struct {
	notices *noticeListener
}

func (e noInstallEnvoy) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if (req.Method == http.MethodPost && req.URL.Path == "/v1/messages/publish") ||
		(req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/v1/roles/")) {
		e.notices.ServeHTTP(w, req)
		return
	}
	var sent struct {
		SessionID string `json:"session_id"`
		Dir       string `json:"dir"`
		Role      string `json:"role"`
	}
	if body, err := io.ReadAll(req.Body); err == nil {
		_ = json.Unmarshal(body, &sent)
	}
	if req.Method == http.MethodPost && req.URL.Path == "/v1/roles/set" && sent.Role != "" && sent.SessionID != "" {
		e.notices.holds(sent.Role, sent.SessionID)
	}
	dir := sent.Dir
	if dir == "" {
		dir = "/"
	}
	answer := map[string]any{"session_id": sent.SessionID, "machine_id": "stale-plugin-no-install", "dir": dir, "topics": []string{}}
	if req.URL.Path == "/v1/interests/subscribe" {
		answer["delivery"] = paneListenerDelivery(sent.SessionID)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(answer)
}

// noInstallModel is Claude Code's model endpoint: every Messages request is a turn, answered with
// one WAITING line, and every other request is answered as the late-completion proof's stand-in
// answers it (completionStandin), a token count.
type noInstallModel struct {
	*modelStandin
}

func (m noInstallModel) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if _, ok := m.take(w, req); !ok {
		return
	}
	if !strings.HasSuffix(req.URL.Path, "/v1/messages") {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"input_tokens":1000}`)
		return
	}
	streamAnthropicText(w, m.name, noInstallWaitingReply)
}

// noInstallGitHub is GitHub's REST root as the daemon reads it for this run: the proof's public
// repository, at its default branch, and a 404 for everything else, as repositoriesGitHub answers
// with the default branch the repository really has.
func noInstallGitHub(t *testing.T) string {
	t.Helper()
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet && strings.EqualFold(req.URL.Path, "/repos/"+burstableLiveRepository.String()) {
			_, _ = io.WriteString(w, `{"full_name":"`+burstableLiveRepository.String()+`","default_branch":"master"}`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	}})
}

// noInstallAnswer is one call a pod made of the daemon's API and what the daemon answered it: the
// route, the status, the claim the call named (a registration's from its answer), and for a
// registration the contract it declared and the generation it was answered.
type noInstallAnswer struct {
	route          string
	status         int
	claim          claim.Token
	pluginContract int
	generation     uint64
	at             time.Time
}

// noInstallAnswers is the daemon_url every pod is told: it passes each call to the daemon's own API
// unchanged and keeps what the daemon answered.
type noInstallAnswers struct {
	url   string
	proxy *httputil.ReverseProxy
	mu    sync.Mutex
	kept  []noInstallAnswer
}

func newNoInstallAnswers(t *testing.T, daemonURL string) *noInstallAnswers {
	t.Helper()
	target, err := url.Parse(daemonURL)
	if err != nil {
		t.Fatal(err)
	}
	return &noInstallAnswers{proxy: httputil.NewSingleHostReverseProxy(target)}
}

func (a *noInstallAnswers) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		http.Error(w, "read the request: "+err.Error(), http.StatusBadRequest)
		return
	}
	req.Body, req.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	answered := &noInstallAnswered{ResponseWriter: w, status: http.StatusOK, keep: req.URL.Path == noInstallRegisterRoute}
	a.proxy.ServeHTTP(answered, req)
	var asked struct {
		ClaimToken     claim.Token `json:"claimToken"`
		PluginContract int         `json:"pluginContract"`
	}
	_ = json.Unmarshal(body, &asked)
	kept := noInstallAnswer{route: req.URL.Path, status: answered.status, claim: asked.ClaimToken, pluginContract: asked.PluginContract, at: time.Now()}
	if answered.keep && answered.status == http.StatusOK {
		var registered claim.RegisterResponse
		if json.Unmarshal(answered.body.Bytes(), &registered) == nil {
			kept.claim, kept.generation = registered.ClaimToken, registered.Generation
		}
	}
	a.mu.Lock()
	a.kept = append(a.kept, kept)
	a.mu.Unlock()
}

// on is every call of route the recorder kept, in the order the daemon answered them.
func (a *noInstallAnswers) on(route string) []noInstallAnswer {
	a.mu.Lock()
	defer a.mu.Unlock()
	var matched []noInstallAnswer
	for _, kept := range a.kept {
		if kept.route == route {
			matched = append(matched, kept)
		}
	}
	return matched
}

// of is every call of route that named token.
func (a *noInstallAnswers) of(route string, token claim.Token) []noInstallAnswer {
	var matched []noInstallAnswer
	for _, kept := range a.on(route) {
		if kept.claim == token {
			matched = append(matched, kept)
		}
	}
	return matched
}

// describeAnswers names each call by its status and time, for a failure's line.
func describeAnswers(answers []noInstallAnswer) string {
	if len(answers) == 0 {
		return "none"
	}
	described := make([]string, 0, len(answers))
	for _, answer := range answers {
		described = append(described, fmt.Sprintf("%d at %s", answer.status, answer.at.Format(time.RFC3339)))
	}
	return strings.Join(described, ", ")
}

// noInstallAnswered is the response writer the recorder hands the proxy: it keeps the status the
// daemon answered, and the body where keep is set, which a registration's answer is.
type noInstallAnswered struct {
	http.ResponseWriter
	status int
	wrote  bool
	keep   bool
	body   bytes.Buffer
}

func (a *noInstallAnswered) WriteHeader(status int) {
	if !a.wrote {
		a.status, a.wrote = status, true
	}
	a.ResponseWriter.WriteHeader(status)
}

func (a *noInstallAnswered) Write(b []byte) (int, error) {
	a.wrote = true
	if a.keep {
		a.body.Write(b)
	}
	return a.ResponseWriter.Write(b)
}

// Unwrap lets the proxy's flushes reach the server's own writer (http.ResponseController).
func (a *noInstallAnswered) Unwrap() http.ResponseWriter { return a.ResponseWriter }
