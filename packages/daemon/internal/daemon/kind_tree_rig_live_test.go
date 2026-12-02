// The rig the daemon's whole-tree kind tests share: TestStage4bSandboxTreeOnTheKindRigLive,
// TestStage4bDaemonRestartsOnTheKindRigLive and TestStage4bControllerRestartOnTheKindRigLive of
// stage4b_kind_live_test.go. The kind job of ci.yaml runs each on the rig of internal/kindtest:
// the whole daemon, booted in this process from a legion.yaml its own loader reads, with the Agent
// Sandbox runtime it configures launching real issue pods in the kind cluster under gVisor, every
// role of them a real agent of the worker image under test.
//
// Where each part comes from:
//
//   - the cluster, Agent Sandbox, gVisor, the image, the fake GitHub (internal/fakegithub), which
//     the pods reach as github.com and api.github.com, and the stand-ins for the npm registry and
//     the pods' web-search provider (kindtest.TLSSites), which the pods reach under those hosts'
//     names: kindtest.Start;
//   - PostgreSQL on the kind network (kindtest.Rig.StartPostgres): the daemon's store, Dispatch's
//     database and the session store every pod keeps its sessions in (`session_store: postgres`);
//   - NATS, the Envoy listener and Dispatch, each built from this checkout and run as a process of
//     its own: natsd (packages/envoy/internal/testnats/cmd/natsd), cmd/listener and cmd/dispatch.
//     natsd and Dispatch listen on this host's loopback, and a relay at the kind network's gateway
//     carries a pod's connection to each; the listener listens at the gateway itself;
//   - GitHub: the fake's repository and two Apps, each App's installation tokens released by
//     kindtest.Rig.AppTokenCommand (appauth's token mode), the shared public leak check served
//     from the fake (kindtest.Rig.ServeLeakCheck), the daemon's own REST and GraphQL calls made
//     through a loopback proxy to the fake, and the fake's push and pull request events delivered
//     to the listener's /webhook/github as signed webhooks (fakegithub.Server.Webhooks), so they
//     reach the daemon by the production path, through NATS;
//   - the model: one Messages stand-in at the gateway (kindStandin), which the operator route's
//     models.yml names for every Oh My Pi role. It answers every turn with a WAITING line carrying
//     the run's marker, and a turn a step scripted with a call of the tool the step names.
//
// What the rig stands in for lies outside the daemon and its pods: the model, GitHub, the public
// TLS sites and the npm registry, and the operator's own reads and kills, which kubectl and the
// role namespaces' entry and a role's kill of scripts/e2e/lib/role-namespaces.sh make, as an
// operator reads a pod and ends one role in it.
package daemon

//ci:reads scripts/e2e/lib/role-namespaces.sh newKindTreeRig reads role_enter_sh and role_kill_sh from it under kindtest.RepositoryRoot
//ci:reads deploy/kubernetes/operator-route/*.yml operatorRoute and writeConfig read the operator route's models.yml, overlay.yml and pod.yml under kindtest.RepositoryRoot

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fakegithub"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/kindtest"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"gopkg.in/yaml.v3"
)

// The rig's names in the cluster and the credentials of its own processes. Every value is a
// throwaway of one run's own cluster, which nothing but this host reaches.
const (
	kindTreeNamespace     = "legion"
	kindTreeWorkerAccount = "legion-worker"
	kindTreeEnvoyToken    = "kind-envoy-token-not-a-secret"
	kindTreeWebhookSecret = "kind-webhook-secret-not-a-secret"
	// kindTreeModelAudience is the audience the operator route's projected model token is for,
	// and kindTreeRouteConfigMap the ConfigMap of its models.yml and overlay.yml, as the operator
	// route's pod block names it.
	kindTreeModelAudience  = "legion-model-gateway"
	kindTreeRouteConfigMap = "legion-operator-route"
	// kindTreeModel is the model the stand-in's answers name; the stand-in answers any.
	kindTreeModel = "claude-sonnet-5"
	// kindTreeIssueResources is the issue pod's reservation, set through
	// runtime.kubernetes.resources.issue: three quarters of a CPU and 1.5Gi, each requested in
	// full, so the pod is Guaranteed and three of them fit the kind job's node, one runner of four
	// CPUs and 16Gi, beside a repository cache and the cluster's own pods. The daemon's default,
	// two CPUs and 8Gi requested in full (config.DefaultResources), fits one such pod at most
	// there. pod-shape holds every container of every issue pod to this value as the loader settled
	// it.
	kindTreeIssueResources = "    resources:\n      issue: {cpu: 750m, memory: 1536Mi, ephemeral_storage: 6Gi, ephemeral_storage_request: 2Gi}\n"
)

// kindTreeWait is how long a step waits for a pod to start a role and register: a pod start under
// gVisor on the runner's one node, its init container's clone, and Oh My Pi's start.
const kindTreeWait = 10 * time.Minute

// The intervals await polls at: kindSlowPoll for a check that runs kubectl or reads the stand-in
// model's requests or the daemon's log, each a process of its own or a scan of everything the run
// kept, and kindPoll for every other check, which asks a process of the run or reads what the rig
// holds in memory.
const (
	kindSlowPoll = time.Second
	kindPoll     = 50 * time.Millisecond
)

// kindHTTP is the client of the rig's own calls to the processes it runs (Dispatch, the listener):
// a call that gets no answer fails at its timeout rather than holding the test.
var kindHTTP = &http.Client{Timeout: 10 * time.Second}

// kindLiveCache is the repository cache's reservation the rig's file sets, a quarter of a CPU and
// 512Mi rather than the daemon's one CPU and 4Gi: the kind job's node is one GitHub runner of four
// CPUs and 16Gi, which the issue pods, the cache beside them and the cluster's own pods share.
const kindLiveCache = "    repository_cache:\n      resources: {cpu: 250m, memory: 512Mi, ephemeral_storage: 2Gi, ephemeral_storage_request: 512Mi}\n"

// kindLiveLeakCheck is the top-level leak_check block the rig's file writes: the rig's stand-in
// shared public leak check (kindtest.RigLeakCheck), its repository and the manifest digest of
// its files. Under it the runtime pushes the stand-in to each pod's launcher and tells every role
// the install as PUBLIC_LEAK_CHECK and the digest beside it, so each role's `legion gh` and push
// run the stand-in; a file that names no check is a deployment whose pods are pushed none.
func kindLiveLeakCheck(t *testing.T) string {
	t.Helper()
	setting := kindtest.RigLeakCheck.Setting(t)
	return fmt.Sprintf("leak_check:\n  repository: %s\n  manifest_sha256: %s\n", setting.Repository, setting.ManifestSHA256)
}

// kindTreeOptions is what one test asks of the rig.
type kindTreeOptions struct {
	// prefix starts the run's Dispatch project key, and admissionCap is the file's
	// admission_cap.
	prefix       string
	admissionCap int
	// tokenLifetime, when set, is how long every App installation token the fake GitHub mints
	// lives (fakegithub.Server.SetTokenLifetime).
	tokenLifetime time.Duration
	// idleMinutes, when set, is runtime.kubernetes.idle_release.idle_minutes: how long a quiet
	// issue pod is kept before the daemon releases it. A test whose checkpoints read a quiet pod
	// for longer than the default ten minutes sets it past its own -timeout, since a release would
	// take the pod the checkpoint reads; the release itself is the idle-release tests' own
	// (idle_release_and_wake_test.go, idle_rig_test.go).
	idleMinutes int
}

// kindTreeRig is one run of the rig: the booted daemon and everything it runs against.
type kindTreeRig struct {
	liveAgentProof
	// parent is the test the rig belongs to, which owns every process and cleanup; liveProof.t
	// is the test or subtest a step runs as now (use).
	parent *testing.T
	opts   kindTreeOptions
	kind   *kindtest.Rig
	root   string
	work   string
	// repo is the run's private repository of the fake GitHub; implement and review are the two
	// Apps, both installed on its owner, implement also on the leak check's
	// (kindtest.LeakCheckRepository), whose read lease the daemon reads the check with.
	repo              fakegithub.Repository
	implement, review fakegithub.App
	// natsURL, listenerURL, dispatchURL and model's url are each as a pod and this process reach
	// them.
	natsURL, listenerURL, dispatchURL string
	dispatch                          *handoffDispatch
	model                             *kindStandin
	pg                                kindtest.Postgres
	githubAPI                         string
	// apiPort and streamPort are the daemon's API and worker stream ports.
	apiPort, streamPort int
	// configPath is the run's legion.yaml.
	configPath string
	controller bool
	tokens     *appauth.Manager
	// enter and kill are role_enter_sh and role_kill_sh of scripts/e2e/lib/role-namespaces.sh.
	enter, kill string
	watch       *kindPodWatch
}

// newKindTreeRig brings the rig up and readies everything the daemon boots against: the cluster,
// PostgreSQL, NATS, the listener, Dispatch with the run's project and its default repository, the
// fake GitHub's repository, Apps, leak check and webhook, the stand-in, the operator route's
// ConfigMap and the providers Secret, the `legion` this checkout builds, and the store, migrated.
// The four binaries it runs build while PostgreSQL starts (startKindBuilds). The daemon is booted
// by boot, after the test seeds what it boots on.
func newKindTreeRig(t *testing.T, opts kindTreeOptions) *kindTreeRig {
	t.Helper()
	fixtureenv.Live(t)
	kind := kindtest.Start(t)
	root := kindtest.RepositoryRoot(t)
	r := &kindTreeRig{parent: t, opts: opts, kind: kind, root: root, work: t.TempDir()}
	r.liveProof.t = t
	r.records = record.NewStore()

	builds := startKindBuilds(root, r.work)
	r.pg = kind.StartPostgres(t)
	builds.join(t)
	// Every database of the run is the rig's server's: the store takes one of its own
	// (testdb.Database), and so does Dispatch.
	t.Setenv("LEGION_TEST_PG_DSN", r.pg.Host)
	t.Setenv("LEGION_TEST_PG_DSN", testdb.Database(t, "legion_kind_tree"))

	r.natsURL = startKindNATS(t, kind.Gateway)
	r.repo = kind.GitHub.NewRepository(t, "legion-kind", "tree", false)
	r.implement = kind.GitHub.AddApp(t, "legion-kind-implement", r.repo.Owner, kindtest.LeakCheckRepository.Owner())
	r.review = kind.GitHub.AddApp(t, "legion-kind-review", r.repo.Owner)
	if opts.tokenLifetime > 0 {
		kind.GitHub.SetTokenLifetime(opts.tokenLifetime)
	}
	kind.ServeLeakCheck(t)
	r.listenerURL = startKindListener(t, kind, r.natsURL, strconv.FormatInt(r.review.ID, 10))
	kind.GitHub.Webhooks(r.listenerURL+"/webhook/github", kindTreeWebhookSecret)
	r.githubAPI = kindGitHubAPI(t, kind.GitHub)

	// ENVOY_ALLOW_REMOTE_NATS, as the listener's: natsURL is the relay at the kind network's gateway,
	// an address of this host the bus's guard reads as another machine's, which it refuses otherwise.
	options := scratchDispatchOptions{natsURL: r.natsURL, root: root, log: kindLogFile(t, kind, "dispatch.log"),
		env: []string{"ENVOY_ALLOW_REMOTE_NATS=1"}}
	r.dispatch = &handoffDispatch{scratchDispatch: startScratchDispatchOn(t, options), client: kindHTTP}
	dispatchHost, _ := strings.CutPrefix(r.dispatch.base, "http://")
	r.dispatchURL = "http://" + kindRelay(t, kind.Gateway, dispatchHost)

	r.cfg.Project = opts.prefix + randomSuffix(t)[:6]
	var err error
	if r.project, err = claim.ProjectToken(r.cfg.Project); err != nil {
		t.Fatal(err)
	}
	r.dispatch.user(http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": "kind tree " + r.cfg.Project}, http.StatusCreated, nil)
	r.dispatch.user(http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]any{"repo": r.repo.Slug()}, http.StatusOK, nil)

	r.model = newKindStandin(t, kind.Gateway, "kind-marker-"+randomSuffix(t)[:8])
	r.operatorRoute()
	r.legion = builds.legion
	r.apiPort, r.streamPort = kindFreePort(t), kindFreePort(t)
	r.writeConfig()
	if r.st, err = store.Open(context.Background(), os.Getenv("LEGION_TEST_PG_DSN")); err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(r.st.Close)
	if _, err := r.st.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate the store: %v", err)
	}
	scripts, err := exec.Command("bash", "-c", `. "$1" && printf '%s\0%s' "$role_enter_sh" "$role_kill_sh"`, "role-namespaces",
		filepath.Join(root, "scripts", "e2e", "lib", "role-namespaces.sh")).Output()
	enter, kill, split := strings.Cut(string(scripts), "\x00")
	if err != nil || !split || enter == "" || kill == "" {
		t.Fatalf("read role_enter_sh and role_kill_sh from scripts/e2e/lib/role-namespaces.sh: %v", err)
	}
	r.enter, r.kill = enter, kill
	r.watch = startKindPodWatch(t, r)
	r.note("project %s on %s; Dispatch %s, listener %s, NATS %s, the stand-in %s, all reached by the pods at the kind network's gateway",
		r.cfg.Project, r.repo.Slug(), r.dispatchURL, r.listenerURL, r.natsURL, r.model.url)
	return r
}

// kindBuilds is the four binaries a kind tree rig runs, each built on a goroutine of its own:
// natsd, the Envoy listener and Dispatch (testbuild.BuildEnvoy, whose one build of each the rig's
// later testbuild.EnvoyBinary reads), and the `legion` of this checkout (proofLegionBuild).
type kindBuilds struct {
	done   sync.WaitGroup
	legion string
	errs   [4]error
}

// startKindBuilds starts the four builds of root into work.
func startKindBuilds(root, work string) *kindBuilds {
	b := &kindBuilds{}
	for i, command := range []string{"./internal/testnats/cmd/natsd", "./cmd/listener", "./cmd/dispatch"} {
		b.done.Go(func() { _, b.errs[i] = testbuild.BuildEnvoy(command) })
	}
	b.done.Go(func() { b.legion, b.errs[3] = proofLegionBuild(root, work) })
	return b
}

// join waits for the four builds and fails t, on its own goroutine, with each that failed.
func (b *kindBuilds) join(t *testing.T) {
	t.Helper()
	b.done.Wait()
	if err := errors.Join(b.errs[:]...); err != nil {
		t.Fatal(err)
	}
}

// use makes t the test every read and wait of the rig fails, the subtest a checkpoint runs as.
func (r *kindTreeRig) use(t *testing.T) {
	r.liveProof.t = t
	r.dispatch.t = t
	if r.d != nil {
		r.d.t = t
	}
}

// stream is the worker stream the run's file hands the pods.
func (r *kindTreeRig) stream() string {
	return fmt.Sprintf("tcp://%s:%d", r.kind.Gateway, r.streamPort)
}

// checkpoint runs body as the subtest name and stops the test at the first one that fails: every
// checkpoint reads the state the ones before it left. A failed one's CHECK line gives what the
// test can say of it: *testing.T hands no failure message back, and the subtest's own messages
// are the lines go test printed above it.
func (r *kindTreeRig) checkpoint(name string, body func()) {
	started := time.Now()
	// Run's answer, not the body's return, says whether the checkpoint passed: a t.Errorf lets
	// the body return and still fails the subtest.
	passed := r.parent.Run(name, func(t *testing.T) {
		r.use(t)
		defer r.use(r.parent)
		body()
	})
	if passed {
		fmt.Printf("CHECK %s: PASS (%ds)\n", name, int(time.Since(started).Seconds()))
		return
	}
	fmt.Printf("CHECK %s: FAIL: the checkpoint failed after %ds; its failure messages are the lines above\n",
		name, int(time.Since(started).Seconds()))
	r.parent.FailNow()
}

// operatorRoute creates what the operator route's pod block names (deploy/kubernetes/
// operator-route): the ServiceAccount the pods run as, the ConfigMap holding models.yml, whose
// anthropic provider is the stand-in, and overlay.yml; and the project's providers Secret, whose
// SESSION_DSN is the rig's PostgreSQL as a pod dials it.
func (r *kindTreeRig) operatorRoute() {
	t := r.parent
	route := filepath.Join(r.root, "deploy", "kubernetes", "operator-route")
	models, err := os.ReadFile(filepath.Join(route, "models.yml"))
	if err != nil {
		t.Fatal(err)
	}
	filled := strings.ReplaceAll(string(models), "${MODEL_BASE_URL}", r.model.url)
	modelsFile := filepath.Join(r.work, "models.yml")
	if err := os.WriteFile(modelsFile, []byte(filled), 0o600); err != nil {
		t.Fatal(err)
	}
	r.kind.Apply(t, fmt.Sprintf("apiVersion: v1\nkind: ServiceAccount\nmetadata: {name: %s, namespace: %s}\n", kindTreeWorkerAccount, kindTreeNamespace))
	r.kind.Kubectl(t, "-n", kindTreeNamespace, "create", "configmap", kindTreeRouteConfigMap,
		"--from-file=models.yml="+modelsFile, "--from-file=overlay.yml="+filepath.Join(route, "overlay.yml"))
	encoded, err := json.Marshal(map[string]string{"SESSION_DSN": r.pg.InCluster})
	if err != nil {
		t.Fatal(err)
	}
	r.kind.Apply(t, fmt.Sprintf("apiVersion: v1\nkind: Secret\nmetadata: {name: %s, namespace: %s}\nstringData: %s\n",
		sandbox.ProvidersSecretName(r.project), kindTreeNamespace, encoded))
}

// writeConfig writes the run's legion.yaml from the rig's addresses as they are now: the daemon
// binds every interface and advertises the kind network's gateway, which the pods dial, names the
// rig's stand-in leak check (kindLiveLeakCheck), which ServeLeakCheck serves from the fake, sets
// github_url to the rig's (kindtest.GitHubURL), and adds to the operator route's pod the rig's
// trust as a deployment adds its own (kindTrustPod).
func (r *kindTreeRig) writeConfig() {
	t := r.parent
	for name, value := range map[string]string{"operator-token": testOperatorToken, "envoy-token": kindTreeEnvoyToken, "dispatch-token": r.dispatch.token} {
		if err := os.WriteFile(filepath.Join(r.work, name), []byte(value+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	route, err := os.ReadFile(filepath.Join(r.root, "deploy", "kubernetes", "operator-route", "pod.yml"))
	if err != nil {
		t.Fatal(err)
	}
	pod := strings.NewReplacer("${MODEL_TOKEN_AUDIENCE}", kindTreeModelAudience, "${POD_SERVICE_ACCOUNT}", kindTreeWorkerAccount).Replace(string(route))
	var podLines []string
	for _, line := range strings.Split(strings.TrimRight(kindTrustPod(t, pod), "\n"), "\n") {
		podLines = append(podLines, "      "+line)
	}
	controller := ""
	if r.controller {
		controller = "controller: daemon\n"
	}
	idle := ""
	if r.opts.idleMinutes > 0 {
		idle = fmt.Sprintf("    idle_release:\n      idle_minutes: %d\n", r.opts.idleMinutes)
	}
	body := fmt.Sprintf(`project: %[1]s
github_url: %[25]s
bind: 0.0.0.0
advertise_host: %[2]s
port: %[3]d
worker_stream_port: %[4]d
daemon_url: http://%[2]s:%[3]d
postgres_dsn: %[5]s
state_dir: %[6]s
operator_token_file: ./operator-token
envoy_url: %[7]s
envoy_token_file: ./envoy-token
nats_urls: [%[8]s]
dispatch_url: %[9]s
dispatch_token_file: ./dispatch-token
projects:
  %[1]s: {}
gates:
  design: "off"
admission_cap: %[10]d
worker_boot_timeout_seconds: 900
github_apps:
  implement: {app_id: "%[11]d", token_command: %[12]q}
  review: {app_id: "%[13]d", token_command: %[14]q}
%[23]s%[15]sruntime:
  kubernetes:
    namespace: %[16]s
    image: %[17]s
    storage_class: standard
    kubeconfig: %[18]s
    context: %[19]s
    session_store: postgres
    session_dsn_secret: SESSION_DSN
%[20]s%[21]s%[22]s    pod:
%[24]s
`, r.cfg.Project, r.kind.Gateway, r.apiPort, r.streamPort, os.Getenv("LEGION_TEST_PG_DSN"), filepath.Join(r.work, "state"),
		r.listenerURL, r.natsURL, r.dispatchURL, r.opts.admissionCap,
		r.implement.ID, r.kind.AppTokenCommand(t, r.implement, r.repo.Owner, kindtest.LeakCheckRepository.Owner()),
		r.review.ID, r.kind.AppTokenCommand(t, r.review, r.repo.Owner),
		controller, kindTreeNamespace, r.kind.Image, r.kind.Kubeconfig, r.kind.Context,
		kindTreeIssueResources, kindLiveCache, idle, kindLiveLeakCheck(t), strings.Join(podLines, "\n"), kindtest.GitHubURL().URL())
	r.configPath = filepath.Join(r.work, "legion.yaml")
	if err := os.WriteFile(r.configPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if r.cfg, err = config.Load(r.configPath, nil); err != nil {
		t.Fatalf("the daemon's loader refused the run's legion.yaml: %v\n%s", err, body)
	}
}

// kindTrustPod is the operator route's pod block, pod, with the rig's trust added as a deployment
// adds its own: a volume of the rig's trust ConfigMap (kindtest.TrustConfigMap), a read-only
// sub_path mount of each of its files over the worker image's own (kindtest.TrustFiles), and the
// variables beside them (kindtest.TrustEnv). They reach every role's container and the image
// probe's, so each reads the fake GitHub and the TLS sites as the real services.
func kindTrustPod(t *testing.T, pod string) string {
	t.Helper()
	var fields map[string]any
	if err := yaml.Unmarshal([]byte(pod), &fields); err != nil {
		t.Fatalf("read the operator route's pod.yml: %v", err)
	}
	volumes, _ := fields["volumes"].([]any)
	fields["volumes"] = append(volumes, map[string]any{"name": kindtest.TrustVolume, "config_map": map[string]any{"name": kindtest.TrustConfigMap}})
	mounts, _ := fields["volume_mounts"].([]any)
	for _, file := range kindtest.TrustFiles {
		mounts = append(mounts, map[string]any{"volume": kindtest.TrustVolume, "mount_path": file.Path, "sub_path": file.Key, "read_only": true})
	}
	fields["volume_mounts"] = mounts
	env, _ := fields["env"].(map[string]any)
	if env == nil {
		env = map[string]any{}
	}
	for name, value := range kindtest.TrustEnv() {
		env[name] = value
	}
	fields["env"] = env
	rendered, err := yaml.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return string(rendered)
}

// seedRoot files a root issue of the run in Dispatch, labelled legion and at the status at shows
// (workflow.PhaseStatus: in progress for a phase that shows none), and seeds the daemon's store
// with it in at, holding an admission slot where at keeps one (record.PhaseKeepsSlot), its
// lifecycle open, its design gate open on the issue's spec where at is past admitted, and its
// architect's claim and each of mid's mid-launch, as a daemon that stopped with them launching
// leaves it: the boot launches each into the issue's pod. A root seeded in accepting stood there
// on the pull request its implementer opened, so the fake GitHub opens one from the issue's branch
// onto main (openPullRequest) and the store records it. The architect's claim is seeded because
// nothing else makes it for a root past admitted: admission's promotion of a queued root starts a
// root's architect (workflow.Engine.StartArchitect), and the entry sweep weighs no root without
// an architect claim. It leaves out ServingGeneration, which on an architect's claim says it ran
// before. The gate is seeded because a root past admitted stood at its opening: under
// `gates.design: off` the architect's registration of the spec step opens it, and the waiting
// line starts no member of a tree whose gate is shut (record.Waiting, record.TreeGate.Open), so a
// child set todo under a root seeded without it would wait at admitted, its architect on the
// stand-in registering nothing. It returns the issue's key.
func (r *kindTreeRig) seedRoot(title string, at phase.Phase, mid ...claim.Role) string {
	t := r.t
	t.Helper()
	key := r.newIssue(title, "")
	status := cmp.Or(workflow.PhaseStatus(at), "in_progress")
	r.setStatus(key, status)
	var listed kindListedIssue
	r.dispatch.agentGet("/api/v1/issues/"+key, &listed)
	if at != phase.Admitted && listed.PrimaryArtifactID == "" {
		t.Fatalf("Dispatch shows no primary document for %s, which its design gate names", key)
	}
	var pr *record.PullRequest
	if at == phase.Accepting {
		opened := r.openPullRequest(key, listed.Title)
		pr = &opened
	}
	ctx := context.Background()
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutIssue(ctx, tx, record.Issue{
			Key: key, Repo: r.repo.Slug(), DefaultBranch: "main", GitHubRepo: r.repo.Slug(), Tree: key, Project: r.cfg.Project,
			Title: listed.Title, Phase: at, Generation: 1, Status: status, DispatchStatus: status,
			Rank: listed.Rank, LastDispatchSeq: listed.LastSeq,
		}); err != nil {
			return err
		}
		if at != phase.Admitted {
			approved := 1
			if err := r.records.PutGate(ctx, tx, record.DesignGate{Issue: key, Step: record.DesignStepSpec,
				ArtifactID: listed.PrimaryArtifactID, LatestVersion: 1, ApprovedVersion: &approved}); err != nil {
				return err
			}
		}
		if pr != nil {
			if err := r.records.PutPullRequest(ctx, tx, *pr); err != nil {
				return err
			}
		}
		if !record.PhaseKeepsSlot(at) {
			return nil
		}
		return r.admit(ctx, tx, key)
	}); err != nil {
		t.Fatalf("seed %s: %v", key, err)
	}
	if _, err := r.st.OpenTreeLifecycle(ctx, r.project, key, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", key, err)
	}
	architect := r.token(key, claim.RoleArchitect)
	if _, err := r.st.AdmitClaim(ctx, supervise.Claim{
		Token: architect, Project: r.project, Tree: key, Issue: key, Role: claim.RoleArchitect, Generation: 1,
		State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)),
	}); err != nil {
		t.Fatalf("record %s's unfinished launch: %v", architect, err)
	}
	writePrompt(t, r.cfg, architect)
	for _, role := range mid {
		token := r.token(key, role)
		if _, err := r.st.AdmitClaim(ctx, supervise.Claim{
			Token: token, Project: r.project, Tree: key, Issue: key, Role: role, Generation: 1, State: supervise.StateLaunching,
			BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)), ServingGeneration: 1,
		}); err != nil {
			t.Fatalf("record %s's unfinished launch: %v", token, err)
		}
		writePrompt(t, r.cfg, token)
	}
	r.note("seeded %s in %s (Dispatch %s), its architect and %v mid-launch", key, at, status, mid)
	return key
}

// openPullRequest makes issue's branch (branch) and opens its pull request onto main on the fake
// GitHub, as the issue's implementer opens one, and returns it as the daemon's store records an
// open pull request. Its head is main's commit: the run's stand-in roles commit nothing to it.
func (r *kindTreeRig) openPullRequest(issue, title string) record.PullRequest {
	r.t.Helper()
	r.branch(issue)
	head, branch := strings.TrimSpace(fixturegit.Isolated(r.t, r.t.TempDir()).Out("", "git", "--git-dir="+r.repo.Bare, "rev-parse", "refs/heads/main")),
		claim.IssueBranch(issue)
	opened := r.kind.GitHub.AddPullRequest(r.t, r.repo.Slug(), fakegithub.PullRequest{Title: title, Head: branch, Base: "main", HeadSHA: head})
	return record.PullRequest{State: record.PullRequestOpen, Issue: issue, Repo: r.repo.Slug(), Number: opened.Number, Branch: branch,
		HeadSHA: head, Base: "main", Generation: 1}
}

// branch makes the issue's branch, legion/<issue>, on the fake GitHub at main's commit: the branch
// an issue the store was seeded past planning has on GitHub, which its pod's workspace fetches.
func (r *kindTreeRig) branch(issue string) {
	r.t.Helper()
	fixturegit.Isolated(r.t, r.t.TempDir()).Run("", "git", "--git-dir="+r.repo.Bare, "update-ref", "refs/heads/"+claim.IssueBranch(issue), "refs/heads/main")
}

// argValue is the argument after flag in argv, "" when argv has no flag.
func argValue(argv []string, flag string) string {
	if i := slices.Index(argv, flag); i >= 0 && i+1 < len(argv) {
		return argv[i+1]
	}
	return ""
}

// newIssue files an issue of the run's project in Dispatch, as the proof human: a root carrying
// the legion label, or a child of parent.
func (r *kindTreeRig) newIssue(title, parent string) string {
	body := map[string]any{"project": r.cfg.Project, "title": title, "force": true}
	if parent == "" {
		body["labels"] = []string{"legion"}
		body["spec"] = "## Summary\n\nA kind tree proof: add one Markdown file under `smoke/` naming this issue.\n"
	} else {
		body["parent"] = parent
	}
	var created struct {
		Key string `json:"key"`
	}
	r.dispatch.user(http.MethodPost, "/api/v1/issues", body, http.StatusCreated, &created)
	if created.Key == "" {
		r.t.Fatalf("Dispatch created %q with no key", title)
	}
	return created.Key
}

// setStatus sets the issue's Dispatch status, as the proof human.
func (r *kindTreeRig) setStatus(key, status string) {
	r.dispatch.user(http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": status}, http.StatusOK, nil)
}

// token is the claim token of role on issue, as the daemon spells it.
func (r *kindTreeRig) token(issue string, role claim.Role) claim.Token {
	token, err := claim.NewToken(r.project, issue, role)
	if err != nil {
		r.t.Fatal(err)
	}
	return token
}

// boot starts the daemon on the run's file, with its App tokens minted by a manager of the
// daemon's own over the fake GitHub, and its REST root the rig's proxy to it.
func (r *kindTreeRig) boot() {
	r.parent.Helper()
	if r.daemon == nil {
		r.daemon = newRecordingLog(slog.New(slog.NewJSONHandler(kindLogFile(r.parent, r.kind, "daemon.log"), &slog.HandlerOptions{Level: slog.LevelDebug})))
	}
	r.tokens = appauth.New(r.cfg.GitHubApps, appauth.Options{BaseURL: r.githubAPI, Log: slog.New(r.daemon)})
	current := r.t
	r.d = startDaemonLogging(r.parent, r.cfg, overrides{githubAPI: r.githubAPI, workflowTokens: r.tokens}, slog.New(r.daemon))
	r.use(current)
}

// stopDaemon stops the running daemon and its token manager.
func (r *kindTreeRig) stopDaemon() {
	r.d.stop()
	r.tokens.Close()
}

// restart stops the daemon, writes the file again from the rig's addresses and boots on it.
func (r *kindTreeRig) restart() {
	r.stopDaemon()
	r.writeConfig()
	r.boot()
}

// state is GET /legion/v1/state now, read as the operator.
func (r *kindTreeRig) state() api.State {
	r.t.Helper()
	status, body := r.d.request(http.MethodGet, "/legion/v1/state", nil, true)
	if status != http.StatusOK {
		r.t.Fatalf("GET /legion/v1/state = %d %s", status, body)
	}
	var state api.State
	if err := json.Unmarshal(body, &state); err != nil {
		r.t.Fatalf("decode the state: %v", err)
	}
	return state
}

// claimOf is role's claim on issue as the listing shows it now, and whether there is one.
func (r *kindTreeRig) claimOf(issue string, role claim.Role) (api.OperatorClaim, bool) {
	for _, held := range r.d.claims() {
		if held.Issue == issue && held.Role == role {
			return held, true
		}
	}
	return api.OperatorClaim{}, false
}

// awaitLive waits for role's claim on issue to run in a pod and register there, and returns it.
func (r *kindTreeRig) awaitLive(issue string, role claim.Role) api.OperatorClaim {
	r.t.Helper()
	var held api.OperatorClaim
	r.await(fmt.Sprintf("%s's %s to register from its pod", issue, role), kindTreeWait, kindPoll, func() bool {
		var ok bool
		held, ok = r.claimOf(issue, role)
		if ok && held.State == string(supervise.StateFailed) {
			r.t.Fatalf("%s failed before it registered: %+v", held.Token, held)
		}
		return ok && idleRigWorking(held.State) && held.Locator != nil && held.Locator.Sandbox != nil && held.Session != ""
	})
	return held
}

// await polls want every interval until it holds, failing once within has passed, as
// liveAgentProof.await does, but within ends kindtest.TeardownSpare before the test binary's
// deadline at the latest (testwait.Bounded), so a wait that would outlast the leg's go test
// -timeout fails while the test's cleanups and the rig's teardown have their time. Its failure
// names what each pod of the run's namespace was doing, as the operator reads it
// (kindtest.Rig.PodState): an issue pod that never registers, the repository cache its
// workspace-init waits on, and the controller's pod. The interval is kindSlowPoll or kindPoll.
func (r *kindTreeRig) await(what string, within, interval time.Duration, want func() bool) {
	r.t.Helper()
	bound := testwait.Bounded(r.parent, within, kindtest.TeardownSpare)
	deadline := time.Now().Add(bound)
	for {
		if want() {
			return
		}
		if time.Now().After(deadline) {
			cut := ""
			if bound < within {
				cut = fmt.Sprintf(", its %s cut to end %s before the test binary's deadline", within, kindtest.TeardownSpare)
			}
			r.t.Fatalf("timed out after %s waiting for %s%s\n%s", bound.Round(time.Second), what, cut, r.kind.PodState(kindTreeNamespace))
		}
		time.Sleep(interval)
	}
}

// liveClaims is every claim whose process runs now, by token.
func (r *kindTreeRig) liveClaims() map[claim.Token]api.OperatorClaim {
	live := map[claim.Token]api.OperatorClaim{}
	for _, held := range r.d.claims() {
		if idleRigWorking(held.State) && held.Locator != nil && held.Locator.Sandbox != nil {
			live[held.Token] = held
		}
	}
	return live
}

// kubectl runs kubectl against the rig's cluster in the run's namespace, as the operator, for two
// minutes at most.
func (r *kindTreeRig) kubectl(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	out, err := r.kind.KubectlContext(ctx, nil, append([]string{"-n", kindTreeNamespace}, args...)...)
	if err != nil {
		return out, fmt.Errorf("kubectl %s: %w", strings.Join(args, " "), err)
	}
	return out, nil
}

// podExec runs a command in the issue pod's one container, in the container's own view.
func (r *kindTreeRig) podExec(pod string, command ...string) (string, error) {
	out, err := r.kubectl(append([]string{"exec", pod, "-c", runtime.IssuePodContainer, "--"}, command...)...)
	return strings.TrimSpace(out), err
}

// roleExec runs a command inside one running role of the pod, in its own namespaces, as its
// shim's user: the view the role's agent has (role_enter_sh).
func (r *kindTreeRig) roleExec(pod string, role claim.Role, command ...string) (string, error) {
	return r.podExec(pod, append([]string{"sh", "-c", r.enter, "role-enter", string(role)}, command...)...)
}

// roleInits is every `launcher role-init` running in pod's roles container, one
// "ROLE GENERATION PID" a role generation, sorted: the init of each role generation's namespaces,
// its pid as the container sees it. The container prints each process's pid and its argv up to
// the shim's `--`, one line a process (printf, since dash's echo would expand a backslash an argv
// holds into a line break), and the match is made here on those words: role-init's own flags,
// which carry no space.
func (r *kindTreeRig) roleInits(pod string) ([]string, error) {
	out, err := r.podExec(pod, "sh", "-c", `for d in /proc/[0-9]*; do printf '%s %s\n' "${d##*/}" "$(tr '\0' '\n' 2>/dev/null <"$d/cmdline" | sed '/^--$/q' | tr '\n' ' ')"; done`)
	if err != nil {
		return nil, err
	}
	var inits []string
	for _, line := range strings.Split(out, "\n") {
		// The pid, then the argv, whose argv[1] and argv[2] a role-init's are `launcher role-init`.
		fields := strings.Fields(line)
		if len(fields) < 4 || fields[2] != "launcher" || fields[3] != launcher.RoleInitSubcommand {
			continue
		}
		inits = append(inits, fmt.Sprintf("%s %s %s", argValue(fields[1:], "--role"), argValue(fields[1:], "--generation"), fields[0]))
	}
	sort.Strings(inits)
	return inits, nil
}

// roleInit is the pid, as pod's roles container sees it, of the one `launcher role-init` there
// whose --role is role and whose --generation is generation (roleInits).
func (r *kindTreeRig) roleInit(pod string, role claim.Role, generation uint64) (string, error) {
	inits, err := r.roleInits(pod)
	if err != nil {
		return "", err
	}
	prefix := fmt.Sprintf("%s %d ", role, generation)
	var matched []string
	for _, line := range inits {
		if pid, ok := strings.CutPrefix(line, prefix); ok {
			matched = append(matched, pid)
		}
	}
	if len(matched) != 1 {
		return "", fmt.Errorf("pod %s runs %d role-inits of %s generation %d, not one; its role-inits: %q", pod, len(matched), role, generation, inits)
	}
	return matched[0], nil
}

// killRole sends SIGKILL, from the roles container outside every role's namespaces, to every
// process of the process group of role's role-init at generation in pod but that role-init
// (role_kill_sh over roleInit's pid). That group is the one internal/launcher's runRoleShim runs
// the worker-shim in, so the shim, its agent and each process they started without a group of
// their own die, and role-init stays to report the shim's exit and drain the generation, as it
// does for any shim that ends. The launcher and every other role run on. Its error is the kill's
// own, with role_kill_sh's refusal or kill's message in it.
func (r *kindTreeRig) killRole(pod string, role claim.Role, generation uint64) (string, error) {
	pid, err := r.roleInit(pod, role, generation)
	if err != nil {
		return "", err
	}
	return r.podExec(pod, "sh", "-c", r.kill, "role-kill", pid)
}

// pod is the pod as the API server holds it now.
func (r *kindTreeRig) pod(name string) (corev1.Pod, error) {
	out, err := r.kubectl("get", "pod", name, "-o", "json")
	if err != nil {
		return corev1.Pod{}, err
	}
	var pod corev1.Pod
	return pod, json.Unmarshal([]byte(out), &pod)
}

// send delivers message to session through the listener, as a sender's envoy_send does.
func (r *kindTreeRig) send(session, message string) {
	r.t.Helper()
	body, _ := json.Marshal(map[string]any{"target_session": session, "message": message, "source": "agent",
		"source_session": "ses_kind_proof_driver", "idempotency_key": "kind-" + randomSuffix(r.t)})
	request, err := http.NewRequest(http.MethodPost, r.listenerURL+"/v1/messages/send", bytes.NewReader(body))
	if err != nil {
		r.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+kindTreeEnvoyToken)
	response, err := kindHTTP.Do(request)
	if err != nil {
		r.t.Fatalf("send to %s: %v", session, err)
	}
	defer response.Body.Close()
	answer, _ := io.ReadAll(response.Body)
	if response.StatusCode >= 300 {
		r.t.Fatalf("the listener refused the message to %s: %d %s", session, response.StatusCode, answer)
	}
}

// writeRecord writes issue's word handoff record as session, as `dispatch handoff-write` of that
// session writes one, and returns it as Dispatch answers it. Dispatch takes a handoff body only as
// one JSON object (handoffs.go's HANDOFF_INPUT), the shape every role's prompt spells.
func (r *kindTreeRig) writeRecord(issue, session, word string) handoffRecord {
	r.t.Helper()
	body, err := json.Marshal(map[string]any{
		"schemaVersion": 1, "phase": word, "issue": issue, "summary": "The " + word + " of " + issue + ": one Markdown file under smoke/.",
	})
	if err != nil {
		r.t.Fatalf("encode %s's %s record: %v", issue, word, err)
	}
	status, answer := r.dispatch.agentPost("/api/v1/issues/"+issue+"/handoffs/"+word, map[string]any{
		"actor": map[string]string{"kind": "session", "id": session}, "body": string(body),
	})
	if status != http.StatusCreated {
		r.t.Fatalf("the write of %s's %s record as %s = %d %s", issue, word, session, status, answer)
	}
	return r.dispatch.latest(issue, word)
}

// logged is every record of the daemon's own log whose message is msg and whose attributes hold
// each of attrs.
func (r *kindTreeRig) logged(msg string, attrs map[string]string) []loggedRecord {
	return r.logs(func(record loggedRecord) bool {
		if record.Message != msg {
			return false
		}
		for key, want := range attrs {
			if fmt.Sprint(record.Attrs[key]) != want {
				return false
			}
		}
		return true
	})
}

// kindPodWatch records every issue pod of the run the API server held Running with its roles
// container ready, by uid, as it last read it then: the record pod-shape judges, deleted pods
// included. The image probe's pod, the repository cache's and the controller's carry the
// project's label too and run no roles container, so it leaves them out of that record; the uid
// of every pod of the project it read, in any state, is kept apart (seen), so a pod the run knows
// from another source and the watch never read at all is told from one it read before it was
// ready.
type kindPodWatch struct {
	mu   sync.Mutex
	pods map[string]corev1.Pod
	// streams is the worker stream each recorded pod was handed, by uid, as the run's file named
	// it when the pod was first read Running.
	streams map[string]string
	seen    map[string]bool
}

func startKindPodWatch(t *testing.T, r *kindTreeRig) *kindPodWatch {
	w := &kindPodWatch{pods: map[string]corev1.Pod{}, streams: map[string]string{}, seen: map[string]bool{}}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	t.Cleanup(func() { stop(); <-done })
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			out, err := r.kubectl("get", "pods", "-l", "legion.dev/project="+r.project, "-o", "json")
			var list corev1.PodList
			if err == nil && json.Unmarshal([]byte(out), &list) == nil {
				w.mu.Lock()
				for _, pod := range list.Items {
					uid := string(pod.UID)
					w.seen[uid] = true
					if pod.Status.Phase == corev1.PodRunning && slices.ContainsFunc(pod.Status.ContainerStatuses, func(s corev1.ContainerStatus) bool {
						return s.Name == runtime.IssuePodContainer && s.Ready
					}) {
						if _, seen := w.streams[uid]; !seen {
							w.streams[uid] = r.stream()
						}
						w.pods[uid] = pod
					}
				}
				w.mu.Unlock()
			}
			select {
			case <-ctx.Done():
			case <-time.After(5 * time.Second):
			}
		}
	}()
	return w
}

// recorded is every pod the watch has recorded, and the stream each was handed.
func (w *kindPodWatch) recorded() (map[string]corev1.Pod, map[string]string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return maps.Clone(w.pods), maps.Clone(w.streams)
}

// unseen is each of uids no read of the watch has seen, in any state.
func (w *kindPodWatch) unseen(uids []string) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var missing []string
	for _, uid := range uids {
		if !w.seen[uid] {
			missing = append(missing, uid)
		}
	}
	return missing
}

// startKindNATS runs natsd, built from this checkout, with JetStream on this host's loopback, and
// a relay at host, and answers the URL every process and pod of the run dials it at.
func startKindNATS(t *testing.T, host string) string {
	t.Helper()
	binary := testbuild.EnvoyBinary(t, "./internal/testnats/cmd/natsd")
	port := kindFreePortOn(t, "127.0.0.1")
	command := exec.Command(binary, "-p", strconv.Itoa(port), "-sd", t.TempDir())
	var output syncBuffer
	command.Stdout, command.Stderr = &output, &output
	if err := command.Start(); err != nil {
		t.Fatalf("start natsd: %v", err)
	}
	t.Cleanup(func() { _ = command.Process.Kill(); _ = command.Wait() })
	target := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	if !testwait.Holds(30*time.Second, 100*time.Millisecond, func() bool {
		conn, err := net.DialTimeout("tcp", target, time.Second)
		if err == nil {
			conn.Close()
		}
		return err == nil
	}) {
		t.Fatalf("natsd did not accept connections on %s:\n%s", target, output.String())
	}
	return "nats://" + kindRelay(t, host, target)
}

// startKindListener runs the Envoy listener, built from this checkout, at the kind network's
// gateway, on natsURL, with its API behind kindTreeEnvoyToken and GitHub's webhook verified against
// kindTreeWebhookSecret, logging into the rig's evidence (kindLogFile), and answers its URL once
// /healthz says healthy.
func startKindListener(t *testing.T, kind *kindtest.Rig, natsURL, reviewerAppID string) string {
	t.Helper()
	host := kind.Gateway
	binary := testbuild.EnvoyBinary(t, "./cmd/listener")
	home := t.TempDir()
	port := kindFreePortOn(t, host)
	command := exec.Command(binary)
	command.Dir = home
	// ENVOY_ALLOW_REMOTE_NATS: natsURL is the relay at the kind network's gateway, an address of this
	// host the bus's guard reads as another machine's, which it refuses otherwise.
	command.Env = append(os.Environ(), "HOME="+home, "PORT="+strconv.Itoa(port), "ENVOY_LISTEN_HOST="+host,
		"ENVOY_MACHINE_ID=kind", "NATS_URLS="+natsURL, "ENVOY_ALLOW_REMOTE_NATS=1", "ENVOY_API_TOKEN="+kindTreeEnvoyToken,
		"ENVOY_WEBHOOKS=github", "ENVOY_GITHUB_WEBHOOK_SECRET="+kindTreeWebhookSecret, "ENVOY_REVIEWER_APP_ID="+reviewerAppID)
	log := kindLogFile(t, kind, "listener.log")
	command.Stdout, command.Stderr = log, log
	if err := command.Start(); err != nil {
		t.Fatalf("start the Envoy listener: %v", err)
	}
	t.Cleanup(func() { _ = command.Process.Kill(); _ = command.Wait() })
	base := "http://" + net.JoinHostPort(host, strconv.Itoa(port))
	if !testwait.Holds(2*time.Minute, 250*time.Millisecond, func() bool {
		response, err := kindHTTP.Get(base + "/healthz")
		if err != nil {
			return false
		}
		defer response.Body.Close()
		var health struct {
			Status string `json:"status"`
		}
		return json.NewDecoder(response.Body).Decode(&health) == nil && health.Status == "healthy"
	}) {
		t.Fatalf("the Envoy listener at %s did not answer /healthz healthy", base)
	}
	return base
}

// kindRelay carries every connection to host's listener on a port of its own to target, until the
// test ends, and answers that listener's host:port.
func kindRelay(t *testing.T, host, target string) string {
	t.Helper()
	listener, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Fatalf("relay at %s: %v", host, err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				upstream, err := net.DialTimeout("tcp", target, 10*time.Second)
				if err != nil {
					return
				}
				defer upstream.Close()
				go func() { _, _ = io.Copy(upstream, conn); _ = upstream.(*net.TCPConn).CloseWrite() }()
				_, _ = io.Copy(conn, upstream)
			}()
		}
	}()
	return listener.Addr().String()
}

// kindGitHubAPI is GitHub's REST and GraphQL root as this process's daemon calls it: a loopback
// server that hands each request to the fake GitHub as api.github.com, over TLS that trusts the
// fake's authority alone (fakegithub.Server.Client).
func kindGitHubAPI(t *testing.T, github *fakegithub.Server) string {
	t.Helper()
	target, err := url.Parse(fakegithub.API)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = github.Client().Transport
	direct := proxy.Director
	proxy.Director = func(request *http.Request) {
		direct(request)
		request.Host = fakegithub.APIHost
	}
	server := httptest.NewServer(proxy)
	t.Cleanup(server.Close)
	return server.URL
}

// kindFreePort is a port nothing holds on any interface now, for a listener the daemon binds on
// every interface.
func kindFreePort(t *testing.T) int {
	return kindFreePortOn(t, "0.0.0.0")
}

func kindFreePortOn(t *testing.T, host string) int {
	t.Helper()
	listener, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

// kindLogFile is a log file of the run's in the rig's evidence directory (kindtest.Rig.Evidence),
// which the kind job uploads on every run.
func kindLogFile(t *testing.T, rig *kindtest.Rig, name string) *os.File {
	t.Helper()
	file, err := os.OpenFile(filepath.Join(rig.Evidence, name), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { file.Close() })
	return file
}

// kindStandin is the run's one Messages endpoint, at the kind network's gateway: Oh My Pi's
// anthropic provider (the operator route's models.yml). It keeps every Messages request it was
// sent; it answers a request a step scripted (callOn) with a call of the step's tool, the plugin's
// side question and a compaction's summary as the package's other stand-ins do, and every other
// turn with one WAITING line carrying marker, so a session's earlier turns are told apart from a
// new one by what its context holds.
type kindStandin struct {
	url, marker string
	mu          sync.Mutex
	rules       []*kindRule
	seen        []kindSeen
}

// kindRule is one scripted answer: the first request match takes, answered with a call of tool
// with input.
type kindRule struct {
	match func(kindSeen) bool
	tool  string
	input map[string]any
	spent bool
}

// kindSeen is one Messages request: when it came, its whole body and the text of its turn. The
// turn is every message after the request's last assistant message (turnOf): pi-envoy hands a
// session's first Envoy card to an idle RPC host as a follow-up that starts no turn, and the turn
// it then starts ends with its own wake notice after the card, so the card is not the request's
// last message.
type kindSeen struct {
	at   time.Time
	body string
	turn string
}

func newKindStandin(t *testing.T, host, marker string) *kindStandin {
	t.Helper()
	s := &kindStandin{marker: marker}
	listener, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(s)
	_ = server.Listener.Close()
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)
	s.url = server.URL
	return s
}

// callOn answers the first request match takes with a call of tool with input, the one-line
// intent every Oh My Pi tool takes among it.
func (s *kindStandin) callOn(match func(kindSeen) bool, tool string, input map[string]any) {
	called := map[string]any{"i": "Running the proof's step"}
	maps.Copy(called, input)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rules = append(s.rules, &kindRule{match: match, tool: tool, input: called})
}

// requests is every Messages request since since whose body carries each of needles.
func (s *kindStandin) requests(since time.Time, needles ...string) []kindSeen {
	s.mu.Lock()
	defer s.mu.Unlock()
	var held []kindSeen
	for _, seen := range s.seen {
		if seen.at.Before(since) {
			continue
		}
		if !slices.ContainsFunc(needles, func(needle string) bool { return !strings.Contains(seen.body, needle) }) {
			held = append(held, seen)
		}
	}
	return held
}

func (s *kindStandin) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method == http.MethodGet {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[],"has_more":false}`)
		return
	}
	body, err := io.ReadAll(req.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if !strings.HasSuffix(req.URL.Path, "/v1/messages") {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"input_tokens":1000}`)
		return
	}
	var request struct {
		messagesRequest
		Stream bool `json:"stream"`
	}
	_ = json.Unmarshal(body, &request)
	text := string(body)
	seen := kindSeen{at: time.Now(), body: text, turn: blocksText(turnOf(request.messagesRequest))}
	switch {
	case strings.Contains(text, compactSummaryMarker):
		s.text(w, request.Stream, "The session so far, written as text: the task, the decisions and what is still open.")
		return
	case isSideQuestion(text):
		s.text(w, request.Stream, "PROCEEDING")
		return
	}
	s.mu.Lock()
	s.seen = append(s.seen, seen)
	var rule *kindRule
	for _, candidate := range s.rules {
		if !candidate.spent && candidate.match(seen) {
			candidate.spent, rule = true, candidate
			break
		}
	}
	id := fmt.Sprintf("toolu_kind_%d", len(s.seen))
	s.mu.Unlock()
	if rule != nil && request.Stream {
		streamAnthropicToolUse(w, "kind", id, rule.tool, rule.input)
		return
	}
	s.text(w, request.Stream, "WAITING for the proof's next instruction ("+s.marker+").")
}

// text answers with one text block: streamed (streamAnthropicText) when the request streams, and
// otherwise as one message of the rig's model, under the stand-in's provider.
func (s *kindStandin) text(w http.ResponseWriter, streamed bool, text string) {
	if streamed {
		streamAnthropicText(w, "kind", text)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"id": "answered", "type": "message", "role": "assistant", "model": kindTreeModel,
		"content": []map[string]string{{"type": "text", "text": text}}, "stop_reason": "end_turn", "stop_sequence": nil,
		"usage": map[string]int{"input_tokens": 1000, "output_tokens": 16},
	})
}

// kindListedIssue is an issue as Dispatch's issue route answers it, with the document Dispatch
// made with it: a root's spec, which its architect registers as its design gate.
type kindListedIssue struct {
	Title             string `json:"title"`
	Status            string `json:"status"`
	Rank              string `json:"rank"`
	LastSeq           int64  `json:"last_seq"`
	PrimaryArtifactID string `json:"primary_artifact_id"`
}

// dispatchStatus is the status Dispatch shows issue in now.
func (r *kindTreeRig) dispatchStatus(issue string) string {
	var listed kindListedIssue
	r.dispatch.agentGet("/api/v1/issues/"+issue, &listed)
	return listed.Status
}

// operatorStatus writes status on issue from the operator shell, over the operator bearer: `legion
// issue status <issue> <status> --sequence <last_seq>` at the issue's last_seq, read from Dispatch
// right before each attempt, the reading the daemon fences the write on. Only an answer that
// holds ISSUE_CHANGED, an event that moved last_seq between the read and the write, is read again
// and written again, up to five attempts; any other refusal fails the test at once, naming it,
// STATUS_APPLY_BACKOFF's 409 among them, since its write landed in Dispatch.
func (r *kindTreeRig) operatorStatus(issue, status string) {
	r.t.Helper()
	const attempts = 5
	for attempt := 1; ; attempt++ {
		var listed kindListedIssue
		r.dispatch.agentGet("/api/v1/issues/"+issue, &listed)
		sequence := strconv.FormatInt(listed.LastSeq, 10)
		out, err := stage4bRun(r.legion, "issue", "status", issue, status, "--sequence", sequence,
			"--operator-token-file", filepath.Join(r.work, "operator-token"), "--config", r.configPath)
		switch {
		case err == nil:
			return
		case !strings.Contains(out, "409 Conflict (ISSUE_CHANGED):"):
			r.t.Fatalf("legion issue status %s %s --sequence %s from the operator shell: %v %s", issue, status, sequence, err, out)
		case attempt == attempts:
			r.t.Fatalf("legion issue status %s %s from the operator shell was refused ISSUE_CHANGED on all %d attempts, the last at --sequence %s: %s", issue, status, attempts, sequence, out)
		}
		r.note("legion issue status %s %s --sequence %s was refused ISSUE_CHANGED (attempt %d/%d); reading last_seq again", issue, status, sequence, attempt, attempts)
	}
}
