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
// Boot 1 runs the older tree's own legion start as a separate process, with its own worker image
// and contract. Boot 2 runs HEAD in-process through startDaemonLogging on the same store and
// worker stream address, configured with HEAD's image, and must keep the older pod. Both boots are
// on dispatch_token_broker, since a daemon with a dispatch_url boots on nothing else: each trades
// its Dispatch token at the package's scratch broker, and its runtime.kubernetes.agent_secrets is
// the script's kind broker (lib/kind-broker.sh), where it registers the pod's session. Both put the
// pod on that broker's CA and account (kindBroker.trustedBy), so the kept pod's spec is one spec.
//
// The recorder holds the worker's genuine initial claims/ready until HEAD serves: this client
// sends ready at boot and on Envoy role regain, not on a daemon restart. The authenticated body
// is forwarded unchanged, and only HEAD's actual answer counts. The operator then delivers a
// uniquely marked task; the model must see that task and the worker must report activity.
// Image-drift warnings for the kept Sandbox count HEAD's boot reconciliation and its orphan
// sweeps: the fourth, the third sweep's, shows that the second sweep's stale-plugin pass has run.
// The stale-plugin pass posts nothing for this no-install claim.
//
// The four checks print `check <name>: pass <detail>`, or `check <name>: fail <detail>` and end
// the test there:
//   - no-install-register: the worker's one registration was answered 200, and the daemon's line
//     for it names the older contract;
//   - no-install-served: HEAD accepts the worker's ready and activity, stores its report, and
//     delivers the operator's post-upgrade task to a model request carrying that task's marker;
//   - no-install-no-relaunch: across the restart onto the head's image and two sweeps, the claim
//     keeps its generation and its process, and registers nothing more;
//   - no-install-not-counted: the state's claimsToRefresh reads 0 while the project's one claim is
//     stale and holds a capability.
//
// What the driver stands in for lies outside that policy: the store and NATS are real servers of
// the script's, Dispatch is the package's board (liveDispatch) behind the stale-plugin proof's
// front (staleDispatchFront), which hands the board the daemon's own calls and answers each call of
// the pod's plugins 404, logging it to dispatch-pod-requests.log, Envoy's listener answers the
// daemon's publishes as noticeListener does and the pod's session as the plugins' pane harness
// does (envoyFront, live_agent_proof_test.go), GitHub's REST root answers the proof's public
// repository alone, the App tokens are placeholders, the shared public leak check is the kind
// proofs' stand-in (liveLeakCheckMembers), and Claude Code's model endpoint
// is a stand-in that answers every turn with one WAITING line. Every address a pod is handed is on
// the driver container's own address on the kind network (LEGION_E2E_STREAM_HOST), which pods
// reach. The daemon's API is reached by the pod through a recorder (noInstallAnswers) that passes
// each call on and keeps the status the daemon answered, which is what the first two checks read.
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
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	corev1 "k8s.io/api/core/v1"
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
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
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

// noInstallRouteConfigMap holds the pods' Oh My Pi model route (roleProfileModels and
// roleProfileOverlay), mounted in every pod as kindRoutePod mounts it. The older daemon's boot
// probe runs Oh My Pi in its own pod and refuses an image whose prompt-dispatched task agents
// name a model role (@deep, @oracle, @review) the operator's settings leave unconfigured.
const noInstallRouteConfigMap = "stale-plugin-no-install-route"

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
	// noInstallBoot bounds the older daemon's real cluster check and worker image probe.
	noInstallBoot = 5 * time.Minute
	// noInstallTurn bounds readiness and the model's receipt of the operator's task.
	noInstallTurn = 10 * time.Minute
	// noInstallSweeps bounds the boot reconciliation and three orphan sweeps after the second
	// boot, each sweep a minute apart (orphanSweepInterval), the shim's redial of the new worker
	// stream among them.
	noInstallSweeps = 8 * time.Minute
	// noInstallDrifts is how many drift warnings keptOverTheUpgrade waits for: the boot
	// reconciliation's and three sweeps', the last of which follows the second sweep's pass.
	noInstallDrifts = 4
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
	oldLegion                 string
	// storeDSN, sessionDSN and natsURL are the script's servers: the daemon's store by the
	// Postgres container's name, the session database a pod's launcher reaches by its address,
	// and the NATS server by its address.
	storeDSN, sessionDSN, natsURL string
	// kubeconfig and kubeContext are the cluster the script made, as the driver container reads
	// it (kind's internal kubeconfig).
	kubeconfig, kubeContext string
	// broker is the script's kind broker (kindBrokerFromEnv).
	broker kindBroker
	// project is the Dispatch project, issue its one issue and token the issue's implementer.
	project, projectToken, issue string
	token                        claim.Token
	board                        *liveDispatch
	answers                      *noInstallAnswers
	model                        *modelStandin
	envoyURL, githubAPI          string
	leakCheckAPI                 string
	logs                         *recordingLog
	st                           *store.Store
	rc                           *rest.Config
	clients                      *kubernetes.Clientset
	d                            *daemon
	oldCmd                       *exec.Cmd
	leakTarball                  []byte
	leakTarballRoute             string
	oldExited                    chan struct{}
	oldExit                      error
	oldEnv                       []string
	oldConfig                    string
	headAt                       time.Time
	headFrom                     int
	// registered is the worker's one registration; process is its generation and process before
	// the older daemon stops.
	registered noInstallAnswer
	process    api.OperatorClaim
}

// TestStalePluginNoInstallKindLive launches the worker with its older daemon, then requires HEAD
// to serve it and deliver work without replacing its pod.
func TestStalePluginNoInstallKindLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live).
	fixtureenv.Live(t)
	r := newNoInstallKind(t)
	r.bootOlder()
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
		"LEGION_E2E_HEAD_CONTRACT", "LEGION_E2E_OLD_CONTRACT", "LEGION_E2E_OLD_LEGION", "LEGION_E2E_STREAM_HOST", "LEGION_E2E_WORK",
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
		kubeconfig: env["LEGION_E2E_KUBECONFIG"], kubeContext: env["LEGION_E2E_KUBE_CONTEXT"], oldLegion: env["LEGION_E2E_OLD_LEGION"],
		broker: kindBrokerFromEnv(t)}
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
	// The daemon and the pod are told one dispatch_url, as a deployment tells them; the board models
	// the daemon's calls alone and fails the test on any other, so the pod's plugins' own reads (its
	// session's answers, the open asks) are answered by the front and logged.
	r.board.url = noInstallServe(t, r.host, &staleDispatchFront{board: r.board, log: filepath.Join(r.dir, "dispatch-pod-requests.log")})
	r.envoyURL = noInstallServe(t, r.host, envoyFront{notices: newNoticeListener()})
	r.model = &modelStandin{name: noInstallProvider}
	r.model.url = noInstallServe(t, r.host, noInstallModel{r.model})
	r.answers = newNoInstallAnswers(t, "http://"+net.JoinHostPort("127.0.0.1", strconv.Itoa(noInstallAPIPort)))
	r.answers.url = noInstallServe(t, r.host, r.answers)
	t.Cleanup(r.answers.releaseReady)
	r.githubAPI = githubtest.Server(t, githubtest.Spec{Handle: r.answerGitHub})
	r.leakCheckAPI = serveLiveLeakCheck(t)
	r.leakTarball = leakguardtest.GitHubTarball(t, liveLeakCheckMembers())

	testnats.CreateStream(t, workflowJetStream(t, r.natsURL), jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
	if r.st, err = store.Open(r.ctx, r.storeDSN); err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(r.st.Close)
	if _, err := r.st.Migrate(r.ctx); err != nil {
		t.Fatalf("migrate the store: %v", err)
	}
	cfg := r.config("boot-older-image", r.oldImage)
	r.leakTarballRoute = "/repos/" + cfg.LeakCheck.Repository.String() + "/tarball/"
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
	(&roleProfileRun{t: t, kube: r.clients}).apply(&corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: noInstallRouteConfigMap, Namespace: cfg.Runtime.Kubernetes.Namespace},
		Data:       map[string]string{"models.yml": roleProfileModels(r.model.url), "overlay.yml": roleProfileOverlay(roleProfileModel)},
	})
	fmt.Printf("   model route ConfigMap %s/%s: every model role on the stand-in's %s\n",
		cfg.Runtime.Kubernetes.Namespace, noInstallRouteConfigMap, roleProfileModel)
	return r
}

// config writes the run's legion.yaml for one boot, under name, with image as the worker image,
// and loads it with the daemon's own loader. Everything else is the same at both boots: the
// store, the stream's address, the URLs every pod is told and the pod's environment, so the pod
// the first boot launched is the second boot's as it stands. The implementer runs on Claude Code;
// its model route is the deployment's own, as docs/deployment.md says to give it: ANTHROPIC_API_KEY
// through provider_keys, ANTHROPIC_BASE_URL and ANTHROPIC_MODEL in runtime.kubernetes.pod.env.
// Oh My Pi's route, which the older daemon's image probe reads, is the ConfigMap
// noInstallRouteConfigMap, mounted in every pod and named in PI_CONFIG_FILES as kindRoutePod
// does; both boots mount it, and both put the pod on the kind broker (kindBrokerMembers), so HEAD
// sees no mount drift on the kept pod. Each boot is on dispatch_token_broker, so neither has a
// dispatch_token_file: under kubernetes no launch carries a Dispatch token, and the loader
// refuses that file beside the broker.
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
	for file, content := range map[string]string{"envoy-token": "placeholder-envoy-token", "operator-token": testOperatorToken} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(content+"\n"), 0o600); err != nil {
			r.t.Fatal(err)
		}
	}
	env := map[string]string{}
	for _, pair := range append([]string{"ANTHROPIC_BASE_URL=" + r.model.url, "ANTHROPIC_MODEL=" + stepModelsClaudeModel,
		"PI_CONFIG_FILES=" + roleProfileOverlayPath}, stepModelsClaudeQuiet...) {
		variable, value, _ := strings.Cut(pair, "=")
		env[variable] = value
	}
	broker := kindBrokerMembers(r.t, r.broker, map[string]any{
		"env": env,
		"volumes": []any{map[string]any{"name": noInstallRouteConfigMap, "config_map": map[string]any{"name": noInstallRouteConfigMap,
			"items": []any{map[string]string{"key": "models.yml", "path": "models.yml"}, map[string]string{"key": "overlay.yml", "path": "overlay.yml"}}}}},
		"volume_mounts": []any{
			map[string]string{"volume": noInstallRouteConfigMap, "mount_path": roleProfileModelsPath, "sub_path": "models.yml"},
			map[string]string{"volume": noInstallRouteConfigMap, "mount_path": roleProfileOverlayPath, "sub_path": "overlay.yml"},
		},
	})
	kubeconfig, kubeContext := r.kubeconfig, r.kubeContext
	setting, err := liveLeakCheckSetting()
	if err != nil {
		r.t.Fatal(err)
	}
	app := func(role string) string {
		installation := fmt.Sprintf(`{"installation_id":77,"token":%q,"expires_at":%q}`,
			noInstallAppToken(role), time.Now().Add(3*time.Hour).UTC().Format(time.RFC3339))
		release := fmt.Sprintf(`{"installations":{"octocat":%s,%q:%s}}`, installation, strings.ToLower(setting.Repository.Owner()), installation)
		return `printf '%s\n' ` + shellQuote(release)
	}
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
dispatch_token_broker: true
nats_urls: [%[10]s]
worker_boot_timeout_seconds: 300
projects:
  %[1]s: {}
github_apps:
  implement: { app_id: "1", token_command: %[17]q }
  review: { app_id: "2", token_command: %[18]q }
worker_backends:
  implementer: claude
provider_keys:
  %[11]s: ANTHROPIC_API_KEY_STANDIN
leak_check:
  repository: %[19]s
  manifest_sha256: %[20]s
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
%[15]s%[16]s`, r.project, r.storeDSN, filepath.Join(r.dir, "state"), r.host, noInstallAPIPort, noInstallStreamPort,
		r.answers.url, r.envoyURL, r.board.url, r.natsURL, claudeKeyVariable, image, kubeconfig, kubeContext, broker, sharedCloneLiveResources,
		app("implement"), app("review"), setting.Repository.String(), setting.ManifestSHA256)
	path := filepath.Join(dir, "legion.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		r.t.Fatal(err)
	}
	cfg, err := config.LoadForValidation(path, nil)
	if err != nil {
		r.t.Fatalf("load %s: %v", path, err)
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
		if _, err := recordtest.SeedAt(ctx, tx, records, record.Issue{
			Key: r.issue, Repo: repo, DefaultBranch: "master", GitHubRepo: repo, Project: r.project, Tree: r.issue,
			Title: "A Claude Code worker on an older plugin", Phase: phase.Implementing, Generation: 1, Status: "in_progress",
			HandedOver: true, Rank: "U",
		}, phase.Implementing); err != nil {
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

// boot starts HEAD in-process on the same API and stream addresses the older daemon used.
func (r *noInstallKind) boot() {
	r.t.Helper()
	cfg := r.config("boot-head-image", r.headImage)
	r.d = startDaemonLogging(r.t, cfg, overrides{
		runtime:        r.runtime(cfg),
		workflowTokens: idleRigAppTokens{workflowTokenRecorder: &workflowTokenRecorder{}},
		githubAPI:      r.githubAPI,
	}, slog.New(r.logs))
	fmt.Printf("   HEAD at contract %d serves on port %d, worker image %s\n", api.DaemonAPIVersion(), noInstallAPIPort, r.headImage)
}

// bootOlder runs the older binary under an isolated home. Only HTTPS uses the closed GitHub
// fixture; the Kubernetes server, the kind broker and the driver's HTTP stand-ins bypass it. The
// daemon trades its Dispatch token at the package's scratch broker (withDaemonIdentity), and reads
// the kind broker's CA where the script's SSL_CERT_DIR names it.
func (r *noInstallKind) bootOlder() {
	r.t.Helper()
	cfg := r.config("boot-older-image", r.oldImage)
	r.oldConfig = filepath.Join(r.dir, "boot-older-image", "legion.yaml")
	home := filepath.Join(r.dir, "old-home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		r.t.Fatal(err)
	}
	proxy, ca := loopbackGitHub(r.t, "", repositoriesGitHubHead, func(w http.ResponseWriter, req *http.Request) bool {
		switch req.URL.Path {
		case "/graphql", "/apps/legion-implement", "/apps/legion-review", "/users/legion-implement[bot]", "/users/legion-review[bot]":
			return false
		}
		r.answerGitHub(w, req)
		return true
	})
	kubeURL, err := url.Parse(r.rc.Host)
	if err != nil {
		r.t.Fatal(err)
	}
	brokerURL, err := url.Parse(r.broker.URL)
	if err != nil || brokerURL.Hostname() == "" {
		r.t.Fatalf("LEGION_E2E_BROKER_URL %q names no host: %v", r.broker.URL, err)
	}
	r.oldEnv = sharedScratchBroker().withDaemonIdentity(append(fixtureenv.Isolated(home), "PATH="+os.Getenv("PATH"),
		"HTTPS_PROXY="+proxy, "https_proxy="+proxy, "HTTP_PROXY=", "http_proxy=", "ALL_PROXY=", "all_proxy=",
		"NO_PROXY="+strings.Join([]string{kubeURL.Hostname(), brokerURL.Hostname(), r.host, "localhost", "127.0.0.0/8", "::1"}, ","), "no_proxy=",
		"SSL_CERT_FILE="+ca, "SSL_CERT_DIR="+os.Getenv("SSL_CERT_DIR")))
	tap := &noInstallDaemonLog{file: evidenceFile(r.t, filepath.Join(r.dir, "old-daemon.log")), logs: r.logs}
	cmd := exec.Command(r.oldLegion, "start", "--config", r.oldConfig)
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = home, r.oldEnv, tap, tap
	if err := cmd.Start(); err != nil {
		r.t.Fatalf("start the older daemon: %v", err)
	}
	r.oldCmd, r.oldExited = cmd, make(chan struct{})
	go func() { r.oldExit = cmd.Wait(); close(r.oldExited) }()
	r.t.Cleanup(func() {
		select {
		case <-r.oldExited:
			return
		default:
		}
		if err := r.stopOlder(); err != nil {
			r.t.Errorf("stop the older daemon during cleanup: %v", err)
			stopLegion(cmd, r.oldExited)
		}
	})
	base := "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(noInstallAPIPort))
	r.d = &daemon{t: r.t, cfg: cfg, base: base, client: &http.Client{Timeout: 10 * time.Second}}
	if !testwait.Holds(noInstallBoot, noInstallPoll, func() bool {
		select {
		case <-r.oldExited:
			r.t.Fatalf("the older daemon exited during its cluster check, image probe or workflow boot: %v; see old-daemon.log", r.oldExit)
		default:
		}
		response, err := r.d.client.Get(base + "/healthz")
		if err != nil {
			return false
		}
		_ = response.Body.Close()
		return response.StatusCode == http.StatusOK
	}) {
		r.t.Fatalf("the older daemon did not serve /healthz within %s; its real cluster check and older-image probe must pass; see old-daemon.log", noInstallBoot)
	}
	fmt.Printf("   older legion start at contract %d serves on port %d, worker image %s\n", r.oldContract, noInstallAPIPort, r.oldImage)
}

// stopOlder uses the same binary, configuration and environment as start, and waits for that
// process to exit before HEAD can take its ports and project lock. It does not stop the pod.
func (r *noInstallKind) stopOlder() error {
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	stop := exec.CommandContext(ctx, r.oldLegion, "stop", "--config", r.oldConfig)
	stop.Dir, stop.Env = r.oldCmd.Dir, r.oldEnv
	out, err := stop.CombinedOutput()
	if err != nil {
		return fmt.Errorf("older legion stop: %w: %s", err, out)
	}
	// `legion stop` exits 0 without signalling when it judges the registered pid gone, which its
	// registry.Alive does for any argv[0] not named legion; only its "stopped" answer is a stop.
	if !strings.Contains(string(out), ": stopped (pid ") {
		return fmt.Errorf("older legion stop signalled no daemon: %s", strings.TrimSpace(string(out)))
	}
	select {
	case <-r.oldExited:
		if r.oldExit != nil {
			return fmt.Errorf("older legion start exited after stop: %w; see old-daemon.log", r.oldExit)
		}
		return nil
	case <-ctx.Done():
		return fmt.Errorf("older legion start did not exit after its own stop: %w", ctx.Err())
	}
}

// noInstallDaemonLog keeps the external daemon's bytes and decodes its JSON lines into the same
// recording log as HEAD, so the registration check reads the actual older daemon's evidence.
type noInstallDaemonLog struct {
	mu      sync.Mutex
	file    *os.File
	logs    *recordingLog
	pending []byte
}

func (d *noInstallDaemonLog) Write(p []byte) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	n, err := d.file.Write(p)
	if err != nil {
		return n, err
	}
	d.pending = append(d.pending, p...)
	for {
		end := bytes.IndexByte(d.pending, '\n')
		if end < 0 {
			return len(p), nil
		}
		var fields map[string]any
		if json.Unmarshal(d.pending[:end], &fields) == nil {
			at, _ := time.Parse(time.RFC3339Nano, fmt.Sprint(fields["time"]))
			message := fmt.Sprint(fields["msg"])
			delete(fields, "time")
			delete(fields, "level")
			delete(fields, "msg")
			d.logs.keep(loggedRecord{Message: message, Attrs: fields, at: at})
		}
		d.pending = d.pending[end+1:]
	}
}

// runtime is the daemon's runtime factory for cfg: the Agent Sandbox runtime on the kind cluster,
// as the kind proofs build theirs (burstableLiveRuntime), over the stream and the store the daemon
// hands it, at the address its pods dial, recording each start in a kept pod as boot's own factory
// does (keptPodStart), reading each role's App through the reader the boot hands it as that
// factory does (sandboxRuntime's RoleApps), and with the runtime's own agent command in place of
// those proofs' sleep stub. Its log is the daemon's, so the drift warnings the sweeps read are in it.
func (r *noInstallKind) runtime(cfg config.Config) runtimeFactory {
	return func(ctx context.Context, listener *stream.Listener, address string, _ appauth.Source, roleApps appauth.RoleApps,
		_ func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, _ func() []ghrepo.Repository) (runtime.Runtime, error) {
		rt, _, err := burstableLiveRuntime(ctx, cfg, r.rc, listener, r.leakCheckAPI, slog.New(r.logs), burstableLiveRepository, func(opts *sandbox.Options) {
			opts.Store, opts.StreamURL, opts.Agent, opts.RoleApps = st, address, nil, roleApps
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
	r.process = held
	return fmt.Sprintf("%s registered at generation %d declaring contract %d to the daemon at contract %d, answered 200, in pod %s (%s)",
		r.token, held.Generation, r.oldContract, r.oldContract, pod, held.Locator.Incarnation), nil
}

// served holds the worker's initial ready across the daemon transition, then requires HEAD to
// accept that call and activity and to deliver a uniquely marked operator task to the model.
func (r *noInstallKind) served() (string, error) {
	deadline := time.Now().Add(noInstallTurn)
	select {
	case <-r.answers.readyArrived:
	case <-time.After(time.Until(deadline)):
		return "", fmt.Errorf("the registered worker made no ready call within %s", noInstallTurn)
	}
	if err := r.stopOlder(); err != nil {
		return "", err
	}
	r.headFrom = r.logs.count()
	r.boot()
	r.headAt = time.Now()
	r.answers.releaseReady()
	if time.Now().After(deadline) {
		return "", fmt.Errorf("the daemon transition exhausted the %s ready-and-delivery bound", noInstallTurn)
	}
	if !testwait.Holds(time.Until(deadline), noInstallPoll, func() bool {
		return len(r.headAnswers(noInstallReadyRoute)) > 0
	}) {
		return "", fmt.Errorf("HEAD answered no live worker ready call within %s; cancelled requests do not count", noInstallTurn)
	}
	if err := r.acceptedCalls(); err != nil {
		return "", err
	}
	marker := "no-install-operator-task-" + r.issue
	task := marker + ": Say what you are waiting on, in one line."
	before := r.model.requestsHolding(marker)
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(r.token)+"/deliver",
		api.DeliverRequest{Task: task}, true)
	if status < 200 || status >= 300 {
		return "", fmt.Errorf("HEAD refused the operator's task: %d %s", status, body)
	}
	if !testwait.Holds(time.Until(deadline), noInstallPoll, func() bool {
		return r.model.requestsHolding(marker) > before && len(r.headAnswers(noInstallActivityRoute)) > 0
	}) {
		return "", fmt.Errorf("within %s HEAD's task reached %d new model requests carrying %q and the worker made %d activity calls; want both",
			noInstallTurn, r.model.requestsHolding(marker)-before, marker, len(r.headAnswers(noInstallActivityRoute)))
	}
	if err := r.acceptedCalls(); err != nil {
		return "", err
	}
	report, found, err := r.st.ClaimActivity(r.ctx, r.token, r.registered.generation)
	if err != nil {
		return "", err
	}
	if !found || report.At.Before(r.headAt) {
		return "", fmt.Errorf("the store holds no post-upgrade activity of %s at generation %d", r.token, r.registered.generation)
	}
	return fmt.Sprintf("HEAD accepted %d genuine ready and %d activity calls with 2xx; generation %d reported at %s; operator task %q reached %d new model requests",
		len(r.headAnswers(noInstallReadyRoute)), len(r.headAnswers(noInstallActivityRoute)), r.registered.generation,
		report.At.Format(time.RFC3339), marker, r.model.requestsHolding(marker)-before), nil
}

// headAnswers contains only calls forwarded to HEAD, not requests cancelled while held.
func (r *noInstallKind) headAnswers(route string) []noInstallAnswer {
	var answers []noInstallAnswer
	for _, answer := range r.answers.of(route, r.token) {
		if !answer.started.Before(r.headAt) {
			answers = append(answers, answer)
		}
	}
	return answers
}

// acceptedCalls is read after delivery and after the sweeps, so later refusals cannot hide behind
// the first successful call.
func (r *noInstallKind) acceptedCalls() error {
	for _, route := range []string{noInstallReadyRoute, noInstallActivityRoute} {
		for _, answer := range r.headAnswers(route) {
			if answer.status < 200 || answer.status >= 300 {
				return fmt.Errorf("HEAD answered %s %d, want 2xx (%s)", route, answer.status, describeAnswers(r.headAnswers(route)))
			}
		}
	}
	if refused := r.logs.matchingFrom(r.headFrom, func(l loggedRecord) bool {
		return l.Message == noInstallStaleRefused && fmt.Sprint(l.Attrs["claim"]) == string(r.token)
	}); len(refused) > 0 {
		return fmt.Errorf("HEAD refused %d calls of %s for its plugin contract: %v", len(refused), r.token, refused)
	}
	return nil
}

// keptOverTheUpgrade waits for two whole HEAD orphan sweeps and holds the claim to the older
// daemon's generation, incarnation, pod identity, plugin contract and single registration. The
// boot's reconciliation writes the Sandbox runtime's drift warning (runtime.ReconcileOrphans), and
// so does each sweep, before its stale-plugin pass (refreshStalePlugins); a pass that posts nothing
// writes nothing. So the fourth warning, the third sweep's, is what shows that the second sweep's
// pass has run before notCounted reads what the passes posted.
func (r *noInstallKind) keptOverTheUpgrade() (string, error) {
	sandboxName := r.process.Locator.Sandbox.Name
	prefix := "sandbox runtime: " + sandboxName + " runs image "
	var drifts []loggedRecord
	swept := testwait.Holds(noInstallSweeps, noInstallPoll, func() bool {
		drifts = r.logs.matchingFrom(r.headFrom, func(l loggedRecord) bool {
			return strings.HasPrefix(l.Message, prefix) && l.Attrs["sandbox"] == sandboxName
		})
		return len(drifts) >= noInstallDrifts
	})
	held := r.d.claim(r.token)
	if !swept {
		return "", fmt.Errorf("the head's daemon wrote %d drift warnings for %s within %s of its boot, want %d, the boot's and three sweeps' (the claim is %s at generation %d)",
			len(drifts), sandboxName, noInstallSweeps, noInstallDrifts, held.State, held.Generation)
	}
	if err := r.acceptedCalls(); err != nil {
		return "", err
	}
	if held.Generation != r.process.Generation || held.Locator == nil || held.Locator.Sandbox == nil ||
		held.Locator.Incarnation != r.process.Locator.Incarnation || held.Locator.Sandbox.PodUID != r.process.Locator.Sandbox.PodUID {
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
	at := make([]string, 0, len(drifts))
	for _, drift := range drifts {
		at = append(at, drift.at.Format(time.RFC3339))
	}
	return fmt.Sprintf("the daemon booted again on %s; over its drift warnings for %s at %s, %s kept generation %d and process %s on %s at contract %d, with one registration in the run",
		r.headImage, sandboxName, strings.Join(at, ", "), r.token, held.Generation, held.Locator.Incarnation, image, held.PluginContract), nil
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
	if err := r.acceptedCalls(); err != nil {
		return "", err
	}
	posted := r.logs.matchingFrom(r.headFrom, func(l loggedRecord) bool {
		return l.Message == stalePassLine || (strings.Contains(strings.ToLower(l.Message), "stale-plugin") &&
			(strings.Contains(fmt.Sprint(l.Attrs), string(r.token)) || strings.Contains(l.Message, string(r.token))))
	})
	if len(posted) > 0 {
		return "", fmt.Errorf("HEAD's stale-plugin pass posted work or named the no-install claim: %v", posted)
	}
	return fmt.Sprintf("the stale-plugin pass posted nothing; %s = 0 with %s the project's one claim, %s at contract %d under the daemon's %d, session %s, no update round",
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

// noInstallModel is Claude Code's model endpoint: every Messages request is a turn, answered with
// one WAITING line, and every other request is answered as the late-completion proof's stand-in
// answers it (completionStandin), a token count.
type noInstallModel struct {
	*modelStandin
}

func (m noInstallModel) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if !strings.HasSuffix(req.URL.Path, "/v1/messages") {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"input_tokens":1000}`)
		return
	}
	if _, ok := m.take(w, req); !ok {
		return
	}
	streamAnthropicText(w, m.name, noInstallWaitingReply)
}

// answerGitHub serves the public repository's metadata and launch reads, the installation's
// repository list, and the shared leak-check tarball. A missing repository role file is a 404.
// loopbackGitHub serves the older token command's GraphQL viewer, App and bot-identity reads.
func (r *noInstallKind) answerGitHub(w http.ResponseWriter, req *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, r.leakTarballRoute) {
		if req.Header.Get("Authorization") != "Bearer "+noInstallAppToken("implement") {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/gzip")
		_, _ = w.Write(r.leakTarball)
		return
	}
	if req.Method == http.MethodGet && req.URL.Path == "/installation/repositories" {
		_, _ = io.WriteString(w, `{"total_count":1,"repositories":[{"full_name":"`+burstableLiveRepository.String()+`"}]}`)
		return
	}
	repository := "/repos/" + burstableLiveRepository.String()
	if req.Method == http.MethodGet && len(req.URL.Path) >= len(repository) && strings.EqualFold(req.URL.Path[:len(repository)], repository) {
		switch req.URL.Path[len(repository):] {
		case "":
			_, _ = io.WriteString(w, `{"full_name":"`+burstableLiveRepository.String()+`","default_branch":"master"}`)
			return
		case "/git/ref/heads/master":
			_, _ = io.WriteString(w, `{"ref":"refs/heads/master","object":{"sha":"`+repositoriesGitHubHead+`","type":"commit"}}`)
			return
		case "/git/trees/" + repositoriesGitHubHead:
			_, _ = io.WriteString(w, `{"sha":"`+repositoriesGitHubHead+`","tree":[],"truncated":false}`)
			return
		}
	}
	w.WriteHeader(http.StatusNotFound)
	_, _ = io.WriteString(w, `{"message":"Not Found"}`)
}

// noInstallAppToken is the placeholder installation token both boots' token commands print for
// role; the leak-check stand-in accepts only the implement App's.
func noInstallAppToken(role string) string {
	return fmt.Sprintf("ghs_%s_fixture", role)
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
	started        time.Time
	at             time.Time
}

// noInstallAnswers is the daemon_url every pod is told: it passes each call to the daemon's own API
// unchanged and keeps what the daemon answered.
type noInstallAnswers struct {
	url          string
	proxy        *httputil.ReverseProxy
	mu           sync.Mutex
	kept         []noInstallAnswer
	readyArrived chan struct{}
	readyRelease chan struct{}
	readySeen    sync.Once
	release      sync.Once
}

func newNoInstallAnswers(t *testing.T, daemonURL string) *noInstallAnswers {
	t.Helper()
	target, err := url.Parse(daemonURL)
	if err != nil {
		t.Fatal(err)
	}
	a := &noInstallAnswers{proxy: httputil.NewSingleHostReverseProxy(target),
		readyArrived: make(chan struct{}), readyRelease: make(chan struct{})}
	return a
}

func (a *noInstallAnswers) releaseReady() { a.release.Do(func() { close(a.readyRelease) }) }

func (a *noInstallAnswers) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		http.Error(w, "read the request: "+err.Error(), http.StatusBadRequest)
		return
	}
	req.Body, req.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	if req.URL.Path == noInstallReadyRoute {
		a.readySeen.Do(func() { close(a.readyArrived) })
		select {
		case <-a.readyRelease:
		case <-req.Context().Done():
			return
		}
	}
	if req.Context().Err() != nil {
		return
	}
	started := time.Now()
	answered := &noInstallAnswered{ResponseWriter: w, keep: req.URL.Path == noInstallRegisterRoute}
	a.proxy.ServeHTTP(answered, req)
	if req.Context().Err() != nil {
		// A client that left before its answer is not evidence that a live worker was served.
		answered.status = 0
	}
	var asked struct {
		ClaimToken     claim.Token `json:"claimToken"`
		PluginContract int         `json:"pluginContract"`
	}
	_ = json.Unmarshal(body, &asked)
	kept := noInstallAnswer{route: req.URL.Path, status: answered.status, claim: asked.ClaimToken,
		pluginContract: asked.PluginContract, started: started, at: time.Now()}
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
	if !a.wrote {
		a.WriteHeader(http.StatusOK)
	}
	if a.keep {
		a.body.Write(b)
	}
	return a.ResponseWriter.Write(b)
}

// Unwrap lets the proxy's flushes reach the server's own writer (http.ResponseController).
func (a *noInstallAnswered) Unwrap() http.ResponseWriter { return a.ResponseWriter }
