//go:build e2e

package daemon

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg/sqlcheck"
)

const (
	startReplacesContext       = "kind-legion-start-replaces-"
	startReplacesContractField = "legion.dev/daemon-api-version"
	startReplacesResources     = `    resources:
      issue: {cpu: 1, cpu_request: 100m, memory: 2Gi, memory_request: 512Mi, ephemeral_storage: 4Gi, ephemeral_storage_request: 1Gi}
    repository_cache:
      resources: {cpu: 1, cpu_request: 100m, memory: 1Gi, memory_request: 512Mi, ephemeral_storage: 2Gi, ephemeral_storage_request: 1Gi}
`
)

var startReplacesProjects = map[string]string{"added": "SRADDED", "waits": "SRWAITS", "drift": "SRDRIFT", "floor": "SRFLOOR", "named": "SRNAMED", "again": "SRAGAIN"}

type startReplacesTokens struct{ *workflowTokenRecorder }

func (startReplacesTokens) ReadToken(ctx context.Context, app appauth.AppRole, owner string) (appauth.Lease, error) {
	return (outboxTokens{}).ReadToken(ctx, app, owner)
}

//nolint:paralleltest // it drives one cluster and prints its rows in order.
func TestStartReplacesLive(t *testing.T) {
	r := newStartReplacesLive(t)
	defer r.finish()
	times := startReplacesLiveTimes
	issue := func(n int) string { return r.cfg.Project + "-" + strconv.Itoa(n) }
	switch r.name {
	case "added":
		r.seed(issue(1), phase.Admitted, claim.RoleArchitect)
		r.giveWork(issue(1))
		r.boot()
		a1 := r.row("A1", issue(1), "a round opens for an agent that a later plan version adds, and the agent runs in the new pod")
		r.script([]*startReplacesRow{a1}, func() { r.addedAgent(a1, issue(1), times) })
	case "waits":
		r.seed(issue(1), phase.Admitted, claim.RoleArchitect)
		r.giveWork(issue(1))
		r.whileItWaits = func() time.Time { return r.restartAs(r.account, false) }
		r.boot()
		a2 := r.row("A2", issue(1), "a round opens for an added agent whose daemon restarts while its start waits, and the agent runs in the new pod")
		r.script([]*startReplacesRow{a2}, func() { r.addedAgent(a2, issue(1), times) })
	case "drift":
		r.seed(issue(1), phase.Implementing, claim.RoleArchitect, claim.RoleImplementer)
		r.boot()
		r1 := r.row("R1", issue(1), "a running pod under another ServiceAccount than the configured one is left alone")
		r2 := r.row("R2", issue(1), "replace_pod still opens a round over that pod and replaces it")
		r.script([]*startReplacesRow{r1, r2}, func() { r.changedAccount(r1, r2, issue(1), r.nextAccount, times) })
	case "floor":
		older := api.DaemonAPIFloor() - 1
		r.contracts[issue(1)] = older
		r.seed(issue(1), phase.Implementing, claim.RoleArchitect, claim.RoleImplementer)
		r.boot()
		r8 := r.row("R8", issue(1), "a pod below the contract floor stays when its role is started again on the daemon's plugin")
		r.script([]*startReplacesRow{r8}, func() { r.belowFloor(r8, issue(1), older, times) })
	case "named":
		r.seed(issue(1), phase.Admitted, claim.RoleArchitect)
		r.giveWork(issue(1))
		r.boot()
		r9 := r.row("R9", issue(1), "an agent that a later plan version only names opens no round")
		r.script([]*startReplacesRow{r9}, func() { r.namedAgent(r9, issue(1), times) })
	case "again":
		older := api.DaemonAPIFloor() - 1
		r.contracts[issue(1)] = older
		r.seed(issue(1), phase.Implementing, claim.RoleArchitect, claim.RoleImplementer)
		r.boot()
		r10 := r.row("R10", issue(1), "a role that is started again in a pod of the old ServiceAccount runs there, and the pod stays")
		r.script([]*startReplacesRow{r10}, func() { r.startedUnderAnotherAccount(r10, issue(1), r.nextAccount, older, times) })
	}
}

func newStartReplacesLive(t *testing.T) *startReplacesRig {
	t.Helper()
	name := os.Getenv("LEGION_E2E_CASE")
	project, known := startReplacesProjects[name]
	if !known {
		t.Fatalf("LEGION_E2E_CASE %q: no such case", name)
	}
	env := map[string]string{}
	for _, name := range []string{
		"LEGION_E2E_ARM", "LEGION_E2E_WORK", "LEGION_E2E_IMAGE", "LEGION_E2E_KUBECONFIG", "LEGION_E2E_KUBE_CONTEXT",
		"LEGION_E2E_STREAM_HOST", "LEGION_E2E_STORE_DSN", "LEGION_E2E_REVISION", "LEGION_E2E_ACCOUNT", "LEGION_E2E_NEXT_ACCOUNT",
		"LEGION_TEST_NATS_URL", "LEGION_E2E_BROKER_URL", "LEGION_E2E_BROKER_TOKEN_FILE",
	} {
		if env[name] = os.Getenv(name); env[name] == "" {
			t.Fatalf("%s is unset; the script of the check c-no-round sets it", name)
		}
	}
	host := env["LEGION_E2E_STREAM_HOST"]
	if !strings.HasPrefix(env["LEGION_E2E_KUBE_CONTEXT"], startReplacesContext) {
		t.Fatalf("the test refuses the context %q: it drives only a throwaway cluster, whose context starts with %s", env["LEGION_E2E_KUBE_CONTEXT"], startReplacesContext)
	}
	if env["LEGION_E2E_ACCOUNT"] == env["LEGION_E2E_NEXT_ACCOUNT"] {
		t.Fatalf("LEGION_E2E_ACCOUNT and LEGION_E2E_NEXT_ACCOUNT are both %s, so no restart changes the pods' account", env["LEGION_E2E_ACCOUNT"])
	}
	fmt.Printf("START-REPLACES case=%s arm=%s revision=%s image=%s\n", name, env["LEGION_E2E_ARM"], env["LEGION_E2E_REVISION"], env["LEGION_E2E_IMAGE"])
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	r := &startReplacesRig{t: t, ctx: ctx, name: name, work: env["LEGION_E2E_WORK"], log: &syncBuffer{}, started: time.Now().UTC(),
		client: &http.Client{Transport: &http.Transport{}}, contracts: map[string]int{},
		account: env["LEGION_E2E_ACCOUNT"], nextAccount: env["LEGION_E2E_NEXT_ACCOUNT"], runtimeClass: "gvisor"}
	r.logger = slog.New(slog.NewJSONHandler(r.log, nil))
	var err error
	if r.project, err = claim.ProjectToken(project); err != nil {
		t.Fatal(err)
	}
	if r.sessions, err = startReplacesSessions(ctx, env["LEGION_E2E_STORE_DSN"]); err != nil {
		t.Fatal(err)
	}
	sessions := r.listen(host)
	sessionDSN, target, err := startReplacesThrough(r.sessions, sessions.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	startReplacesRelay(t, sessions, target)

	r.listener = &startReplacesListener{noticeListener: newNoticeListener()}
	r.control = newStartReplacesControl(func(issue string) int {
		r.mu.Lock()
		defer r.mu.Unlock()
		if contract, set := r.contracts[issue]; set {
			return contract
		}
		return api.DaemonAPIVersion()
	}, func(token claim.Token, session string) { r.listener.holds(string(token), session) })
	r.board = &startReplacesBoard{board: newLiveDispatch(t, project)}
	leakURL, err := url.Parse(serveLiveLeakCheck(t))
	if err != nil {
		t.Fatal(err)
	}
	r.github = &startReplacesGitHub{leakCheck: httputil.NewSingleHostReverseProxy(leakURL)}
	control := r.serve(host, r.control)
	envoy := r.serve(host, r.listener)
	dispatchURL := r.serve("127.0.0.1", sharedScratchBroker().answersWhoami(r.board))
	r.githubURL = r.serve("127.0.0.1", r.github)
	tarballs := r.serve(host, http.HandlerFunc(serveStartReplacesPlugin))
	js, err := jetstream.New(testnats.Connect(t, env["LEGION_TEST_NATS_URL"]))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	if _, err := js.CreateOrUpdateStream(ctx, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}}); err != nil {
		t.Fatalf("create the stream of the daemon's intake: %v", err)
	}

	broker := kindBrokerFromEnv(t)
	r.configure = func(account string, plugins bool) {
		r.cfg = r.liveConfig(project, host, env, broker, account, map[bool]string{true: tarballs}[plugins])
		r.cfg.EnvoyURL, r.cfg.DispatchURL = envoy, dispatchURL
		r.cfg.NatsURLs = []string{env["LEGION_TEST_NATS_URL"]}
	}
	r.configure(r.account, false)
	r.overrides = func() overrides { return r.liveOverrides(control) }

	if r.st, err = store.Open(ctx, env["LEGION_E2E_STORE_DSN"]); err != nil {
		t.Fatal(err)
	}
	r.st.Pool().UseProject(r.cfg.Project)
	t.Cleanup(r.st.Close)
	if _, err := r.st.Migrate(ctx); err != nil {
		t.Fatalf("migrate the store: %v", err)
	}
	if err := sqlcheck.Load(ctx, r.st.Pool()); err != nil {
		t.Fatalf("SETUP-FAIL load the tables of the statement guard: %v", err)
	}
	r.recordOutbox()
	r.connectCluster(sessionDSN)
	r.watchPods()
	return r
}

func (r *startReplacesRig) liveConfig(project, host string, env map[string]string, broker kindBroker, account, tarballs string) config.Config {
	t := r.t
	t.Helper()
	extra := startReplacesResources
	if tarballs != "" {
		extra += fmt.Sprintf("    plugins: {pi_legion: %s/pi-legion.tgz, pi_envoy: %s/pi-envoy.tgz}\n", tarballs, tarballs)
	}
	extra += "advertise_host: " + host + "\npod_update_grace_minutes: 720\n"
	path := writeBurstableLiveConfig(t, filepath.Join(r.work, "configuration"), project, host, env["LEGION_E2E_IMAGE"],
		env["LEGION_E2E_KUBECONFIG"], env["LEGION_E2E_KUBE_CONTEXT"], extra)
	written, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	const kubernetesEnd = "\n    session_dsn_secret: SESSION_DSN\n"
	file := string(written)
	for _, change := range [][2]string{
		{"\nbind: " + host + "\n", "\nbind: 0.0.0.0\n"},
		{"\ndispatch_token_file: ./dispatch-token\n", "\ndispatch_token_broker: true\n"},
		{kubernetesEnd, kubernetesEnd + firstMessagePodBroker(t, broker)},
		{"service_account: " + kindBrokerPodAccount + "\n", "service_account: " + account + "\n"},
	} {
		if n := strings.Count(file, change[0]); n != 1 {
			t.Fatalf("%s holds the line %q %d times, want once", path, strings.TrimSpace(change[0]), n)
		}
		file = strings.Replace(file, change[0], change[1], 1)
	}
	if err := os.WriteFile(path, []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadForValidation(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Bind != "0.0.0.0" || cfg.AdvertiseHost != host || cfg.PodUpdateGrace != 720*time.Minute || cfg.Runtime.Kubernetes.Pod.ServiceAccount != account {
		t.Fatalf("the loaded configuration binds %q, advertises %q, bounds a round at %s and runs its pods as %q", cfg.Bind, cfg.AdvertiseHost, cfg.PodUpdateGrace, cfg.Runtime.Kubernetes.Pod.ServiceAccount)
	}
	cfg.PostgresDSN = env["LEGION_E2E_STORE_DSN"]
	cfg.ControllerLaunch = config.ControllerLaunchOperator
	cfg.WorkerWakesPerMinute = 0
	cfg.ControllerWakeInterval = time.Hour
	if cfg.LeakCheck, err = liveLeakCheckSetting(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.OperatorTokenFile, []byte(testOperatorToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func (r *startReplacesRig) liveOverrides(control string) overrides {
	return overrides{
		workflowTokens: startReplacesTokens{&workflowTokenRecorder{}}, githubAPI: r.githubURL, controllerFirstWake: time.Hour,
		editSandboxOptions: func(options *sandbox.Options) { options.Agent = startReplacesAgent(control) },
		probe: func(_ context.Context, built runtime.Runtime) (bootprobe.ImageReport, error) {
			if _, ok := built.(*sandbox.Runtime); !ok {
				return bootprobe.ImageReport{}, fmt.Errorf("the image probe stand-in was handed %T, not the *sandbox.Runtime that boot built", built)
			}
			fmt.Printf("IMAGE-PROBE-STAND-IN runtime=%T\n", built)
			return bootprobe.ImageReport{}, nil
		},
	}
}

func (r *startReplacesRig) connectCluster(sessionDSN string) {
	t := r.t
	t.Helper()
	rc, err := kubeClient(*r.cfg.Runtime.Kubernetes)
	if err != nil {
		t.Fatal(err)
	}
	r.namespace = r.cfg.Runtime.Kubernetes.Namespace
	if r.kube, err = kubernetes.NewForConfig(rc); err != nil {
		t.Fatal(err)
	}
	objects, err := dynamic.NewForConfig(rc)
	if err != nil {
		t.Fatal(err)
	}
	sandboxes := objects.Resource(schema.GroupVersionResource{Group: "agents.x-k8s.io", Version: "v1beta1", Resource: "sandboxes"}).Namespace(r.namespace)
	secret, err := liveProvidersSecret(r.cfg, r.logger)
	if err != nil {
		t.Fatal(err)
	}
	placed := 0
	for key, value := range secret.Data {
		if string(value) == liveSessionDSN {
			secret.Data[key], placed = []byte(sessionDSN), placed+1
		}
	}
	if placed != 1 {
		t.Fatalf("the providers Secret holds the session store's DSN under %d keys, want one", placed)
	}
	if err := r.putSecret(secret); err != nil {
		t.Fatal(err)
	}
	r.recordedContract = func(_ string, pod startReplacesPod) int {
		held, err := sandboxes.Get(r.ctx, pod.Name, metav1.GetOptions{})
		if err != nil {
			return 0
		}
		recorded, _, _ := unstructured.NestedString(held.Object, "spec", "podTemplate", "metadata", "annotations", startReplacesContractField)
		contract, _ := strconv.Atoi(recorded)
		return contract
	}
	r.lowerContract = func(_ string, pod startReplacesPod, contract int) {
		annotations := map[string]any{"annotations": map[string]string{startReplacesContractField: strconv.Itoa(contract)}}
		onPod, err := json.Marshal(map[string]any{"metadata": annotations})
		if err != nil {
			startReplacesBreak("%v", err)
		}
		onSandbox, err := json.Marshal(map[string]any{"spec": map[string]any{"podTemplate": map[string]any{"metadata": annotations}}})
		if err != nil {
			startReplacesBreak("%v", err)
		}
		if _, err := r.kube.CoreV1().Pods(r.namespace).Patch(r.ctx, pod.Name, types.MergePatchType, onPod, metav1.PatchOptions{}); err != nil {
			startReplacesBreak("record the contract %d on the pod %s: %v", contract, pod.Name, err)
		}
		if _, err := sandboxes.Patch(r.ctx, pod.Name, types.MergePatchType, onSandbox, metav1.PatchOptions{}); err != nil {
			startReplacesBreak("record the contract %d on the Sandbox %s: %v", contract, pod.Name, err)
		}
	}
}

func (r *startReplacesRig) putSecret(secret *corev1.Secret) error {
	secrets := r.kube.CoreV1().Secrets(secret.Namespace)
	_, err := secrets.Create(r.ctx, secret, metav1.CreateOptions{})
	if !apierrors.IsAlreadyExists(err) {
		return err
	}
	held, err := secrets.Get(r.ctx, secret.Name, metav1.GetOptions{})
	if err != nil {
		return err
	}
	held.Data, held.StringData = secret.Data, nil
	_, err = secrets.Update(r.ctx, held, metav1.UpdateOptions{})
	return err
}

func serveStartReplacesPlugin(w http.ResponseWriter, req *http.Request) {
	name, ok := strings.CutSuffix(strings.TrimPrefix(req.URL.Path, "/"), ".tgz")
	if !ok || (name != "pi-legion" && name != "pi-envoy") {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	manifest, err := json.Marshal(map[string]any{"name": runtime.PluginScope + "/" + name, "version": "0.0.1",
		"legion": map[string]int{"daemonApiVersion": api.DaemonAPIVersion()}})
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	var packed bytes.Buffer
	zipped := gzip.NewWriter(&packed)
	archive := tar.NewWriter(zipped)
	_ = archive.WriteHeader(&tar.Header{Name: "package/package.json", Mode: 0o644, Size: int64(len(manifest)), Typeflag: tar.TypeReg})
	_, _ = archive.Write(manifest)
	_, _ = archive.Close(), zipped.Close()
	w.Header().Set("Content-Type", "application/gzip")
	_, _ = w.Write(packed.Bytes())
}
