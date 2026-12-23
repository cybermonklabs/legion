package daemon

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/rest"

	"github.com/sjawhar/envoy/logtest"
	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/envoy/testnkeys"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/promptrefs"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// kubernetesConfig is testConfig under runtime: kubernetes, its client a kubeconfig whose current
// context points at server, and every role's reservation at the loader's defaults, as a loaded
// configuration holds them.
func kubernetesConfig(t *testing.T, server string) config.Config {
	t.Helper()
	cfg := testConfig(t)
	cfg.Runtime = config.Runtime{Name: "kubernetes", Kubernetes: &config.Kubernetes{
		Namespace: "legion", Image: "ghcr.io/cybermonklabs/legion-worker@sha256:" + strings.Repeat("a", 64),
		StorageClass: "gp2", IssueVolume: "20Gi", Kubeconfig: writeKubeconfig(t, server, "test"),
		Resources: config.DefaultResources(), RepositoryCache: config.DefaultRepositoryCache(),
	}}
	return cfg
}

// defaultReservations are both pods' container requirements at the daemon's defaults, translated as
// sandboxOptions translates them: what sandbox.New requires of a test that builds Options by hand,
// since it refuses a pod with no reservation.
func defaultReservations(t *testing.T) sandbox.PodResources {
	t.Helper()
	defaults := config.DefaultResources()
	issue, err := requirements("runtime.kubernetes.resources.issue", defaults.Issue)
	if err != nil {
		t.Fatal(err)
	}
	controller, err := requirements("runtime.kubernetes.resources.controller", defaults.Controller)
	if err != nil {
		t.Fatal(err)
	}
	return sandbox.PodResources{Issue: issue, Controller: controller}
}

// defaultRepositoryCache is the repository cache at the daemon's defaults, translated as
// sandboxOptions translates it, for a test that builds Options by hand.
func defaultRepositoryCache(t *testing.T) sandbox.RepositoryCache {
	t.Helper()
	cache, err := repositoryCache(config.DefaultRepositoryCache())
	if err != nil {
		t.Fatal(err)
	}
	return cache
}

func TestSandboxOptionsReadProjectRulesRetirementOptIn(t *testing.T) {
	t.Parallel()
	cfg := kubernetesConfig(t, "https://127.0.0.1:1")
	const targetKey = "LEGION_RETIRE_PROJECT_RULES_CONFIGMAP"
	const applyKey = "LEGION_RETIRE_PROJECT_RULES_APPLY"
	for _, tc := range []struct {
		name   string
		env    map[string]string
		target string
		apply  bool
		bad    bool
	}{
		{name: "off"},
		{name: "preview by default", env: map[string]string{targetKey: "example-config"}, target: "example-config"},
		{name: "explicit preview", env: map[string]string{targetKey: "example-config", applyKey: "false"}, target: "example-config"},
		{name: "apply", env: map[string]string{targetKey: "example-config", applyKey: "true"}, target: "example-config", apply: true},
		{name: "apply without target", env: map[string]string{applyKey: "true"}, apply: true},
		{name: "invalid", env: map[string]string{targetKey: "example-config", applyKey: "maybe"}, bad: true},
		{name: "empty", env: map[string]string{applyKey: ""}, bad: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts, err := sandboxOptions(cfg, *cfg.Runtime.Kubernetes, "test", sandbox.DispatchCredential{}, lookup(tc.env), quietLogger())
			if tc.bad {
				if err == nil || !strings.Contains(err.Error(), applyKey) {
					t.Fatalf("sandboxOptions error = %v, want an invalid %s error", err, applyKey)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if opts.RetireProjectRulesConfigMap != tc.target || opts.RetireProjectRulesApply != tc.apply {
				t.Errorf("retirement options = (%q, %v), want (%q, %v)",
					opts.RetireProjectRulesConfigMap, opts.RetireProjectRulesApply, tc.target, tc.apply)
			}
		})
	}
}

// noRepositories is a cache set that names none, for a test whose runtime makes no cache.
func noRepositories() []ghrepo.Repository { return nil }

// writeKubeconfig is a kubeconfig of one cluster at server and one context, its current context
// when current names it.
func writeKubeconfig(t *testing.T, server, current string) string {
	t.Helper()
	body := "apiVersion: v1\nkind: Config\n" +
		"clusters:\n- name: test\n  cluster:\n    server: " + server + "\n" +
		"users:\n- name: test\n  user:\n    token: kube-test-token\n" +
		"contexts:\n- name: test\n  context:\n    cluster: test\n    user: test\n"
	if current != "" {
		body += "current-context: " + current + "\n"
	}
	path := filepath.Join(t.TempDir(), "kubeconfig")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write the kubeconfig: %v", err)
	}
	return path
}

// A daemon reaches a cluster it does not run in through a kubeconfig whose user holds no token and
// is an exec credential instead: a command, which prints a token of the daemon's own cloud
// identity. kubeClient, which the boot calls for runtime.kubernetes.kubeconfig, keeps that command
// on the config it returns, so the first request a client of that config sends runs the command,
// and the token the command printed is the request's bearer. The API server speaks TLS, as a
// cluster's does: clientcmd reads a kubeconfig's user only for a server it reaches over TLS
// (rest.IsConfigTransportTLS), so a plain-HTTP server would be sent no credential of any kind.
func TestKubeClientCallsTheExecCommandOfItsUser(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var bearers []string
	apiServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		bearers = append(bearers, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"kind": "APIVersions", "versions": []string{"v1"}})
	}))
	defer apiServer.Close()
	authority := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: apiServer.Certificate().Raw})

	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	command := filepath.Join(dir, "credential")
	if strings.Contains(calls, "'") {
		t.Fatalf("%s cannot be quoted in the credential command", calls)
	}
	const token = "token-the-exec-command-printed"
	credential, err := json.Marshal(map[string]any{
		"apiVersion": "client.authentication.k8s.io/v1", "kind": "ExecCredential",
		"status": map[string]string{"token": token},
	})
	if err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nprintf 'called\\n' >>'" + calls + "'\ncat <<'CREDENTIAL'\n" + string(credential) + "\nCREDENTIAL\n"
	if err := testexec.WriteFile(command, []byte(script), 0o700); err != nil {
		t.Fatalf("write the credential command: %v", err)
	}
	kubeconfig := filepath.Join(dir, "kubeconfig")
	body := "apiVersion: v1\nkind: Config\n" +
		"clusters:\n- name: test\n  cluster:\n    server: " + strconv.Quote(apiServer.URL) + "\n" +
		"    certificate-authority-data: " + base64.StdEncoding.EncodeToString(authority) + "\n" +
		"users:\n- name: test\n  user:\n    exec:\n" +
		"      apiVersion: client.authentication.k8s.io/v1\n" +
		"      command: " + strconv.Quote(command) + "\n" +
		"      interactiveMode: Never\n" +
		"contexts:\n- name: test\n  context:\n    cluster: test\n    user: test\n" +
		"current-context: test\n"
	if err := os.WriteFile(kubeconfig, []byte(body), 0o600); err != nil {
		t.Fatalf("write the kubeconfig: %v", err)
	}

	rc, err := kubeClient(config.Kubernetes{Kubeconfig: kubeconfig})
	if err != nil {
		t.Fatalf("kubeClient: %v", err)
	}
	client, err := rest.HTTPClientFor(rc)
	if err != nil {
		t.Fatalf("a client of kubeClient's config: %v", err)
	}
	response, err := client.Get(apiServer.URL + "/api")
	if err != nil {
		t.Fatalf("the request to the API server: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("the API server answered %s", response.Status)
	}

	recorded, err := os.ReadFile(calls)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if got := strings.Count(string(recorded), "called\n"); got != 1 {
		t.Errorf("the kubeconfig's exec command ran %d times for one request, want once", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"Bearer " + token}; !slices.Equal(bearers, want) {
		t.Errorf("the API server got the bearers %q, want %q: the token the exec command printed", bearers, want)
	}
}

// A cluster without Agent Sandbox is refused by name (LEGION-206 Requirement 10) before the boot
// is recorded: the CRD and the controller's Deployment are each named, and nothing is launched.
func TestAKubernetesDaemonRefusesAClusterWithoutAgentSandboxBeforeItsBoot(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var requested []string
	apiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requested = append(requested, r.Method+" "+r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "NotFound", "code": 404})
	}))
	defer apiServer.Close()
	cfg := kubernetesConfig(t, apiServer.URL)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err := run(ctx, cfg, quietLogger(), overrides{clock: stillClock{}, listen: heldListen})
	if err == nil {
		t.Fatal("the daemon booted on a cluster without Agent Sandbox")
	}
	for _, want := range []string{"sandboxes.agents.x-k8s.io", "agent-sandbox-system/agent-sandbox-controller"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("boot refusal = %q, want it to name %s", err, want)
		}
	}
	if count, _ := boots(t, cfg); count != 0 {
		t.Errorf("a refused boot was recorded %d times", count)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(requested) == 0 {
		t.Error("the daemon asked the cluster nothing")
	}
	for _, request := range requested {
		if !strings.HasPrefix(request, "GET ") {
			t.Errorf("the install check sent %s; it may only read", request)
		}
	}
}

// A cluster that still holds a per-claim Sandbox of the layout before issue pods is refused by
// name before the daemon opens its store: its Postgres is unreachable here, so a census that ran
// after the store opened, or after a migration, would be refused for the store instead. The
// cluster is only read.
func TestAKubernetesDaemonRefusesALegacyPerClaimSandboxBeforeItOpensItsStore(t *testing.T) {
	t.Parallel()
	const legacy = "legion-test-legion-208-tester"
	var mu sync.Mutex
	var requested []string
	apiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requested = append(requested, r.Method+" "+r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		var body map[string]any
		switch r.URL.Path {
		case "/apis/apiextensions.k8s.io/v1/customresourcedefinitions/sandboxes.agents.x-k8s.io":
			body = map[string]any{"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition",
				"metadata": map[string]any{"name": "sandboxes.agents.x-k8s.io"},
				"spec":     map[string]any{"versions": []any{map[string]any{"name": "v1beta1", "served": true}}}}
		case "/apis/apps/v1/namespaces/agent-sandbox-system/deployments/agent-sandbox-controller":
			body = map[string]any{"apiVersion": "apps/v1", "kind": "Deployment",
				"metadata": map[string]any{"name": "agent-sandbox-controller", "namespace": "agent-sandbox-system"},
				"status":   map[string]any{"availableReplicas": 1}}
		case "/apis/agents.x-k8s.io/v1beta1/namespaces/legion/sandboxes":
			body = map[string]any{"apiVersion": "agents.x-k8s.io/v1beta1", "kind": "SandboxList", "metadata": map[string]any{},
				"items": []any{map[string]any{"apiVersion": "agents.x-k8s.io/v1beta1", "kind": "Sandbox",
					"metadata": map[string]any{"name": legacy, "namespace": "legion"},
					"spec":     map[string]any{"podTemplate": map[string]any{"spec": map[string]any{"containers": []any{map[string]any{"name": "worker"}}}}}}}}
		default:
			w.WriteHeader(http.StatusNotFound)
			body = map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "NotFound", "code": 404}
		}
		_ = json.NewEncoder(w).Encode(body)
	}))
	defer apiServer.Close()
	cfg := kubernetesConfig(t, apiServer.URL)
	cfg.PostgresDSN = "postgres://legion:legion@127.0.0.1:1/legion?sslmode=disable&connect_timeout=1"

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err := run(ctx, cfg, quietLogger(), overrides{clock: stillClock{}, listen: heldListen})
	if err == nil || !strings.Contains(err.Error(), "legacy issue Sandbox "+legacy) {
		t.Fatalf("boot = %v, want the refusal naming the legacy Sandbox %s", err, legacy)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, request := range requested {
		if !strings.HasPrefix(request, "GET ") {
			t.Errorf("the cluster check sent %s; it may only read", request)
		}
	}
}

// The store opens outside the start budget the cluster check spends, and the steps after the open
// get a budget of their own (c-boot-db-retry case 7). Here the real cluster check uses 22 s of the
// 30 s budget, and the database accepts the first connection and never answers it: the first
// attempt ends at its own limit, the second opens the store, and the fresh database is migrated
// to the binary's newest migration more than 30 s into the start. That is the start LINUX's
// daemon could not make on 2026-10-26, which opened its store on what the cluster check had left
// of the budget and exited with `context deadline exceeded`.
func TestAKubernetesDaemonOpensItsStoreAfterAClusterCheckThatUsedMostOfItsBudget(t *testing.T) {
	t.Parallel()
	const censusTakes = 22 * time.Second
	var census sync.Once
	apiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var body map[string]any
		switch r.URL.Path {
		case "/apis/apiextensions.k8s.io/v1/customresourcedefinitions/sandboxes.agents.x-k8s.io":
			body = map[string]any{"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition",
				"metadata": map[string]any{"name": "sandboxes.agents.x-k8s.io"},
				"spec":     map[string]any{"versions": []any{map[string]any{"name": "v1beta1", "served": true}}}}
		case "/apis/apps/v1/namespaces/agent-sandbox-system/deployments/agent-sandbox-controller":
			body = map[string]any{"apiVersion": "apps/v1", "kind": "Deployment",
				"metadata": map[string]any{"name": "agent-sandbox-controller", "namespace": "agent-sandbox-system"},
				"status":   map[string]any{"availableReplicas": 1}}
		case "/apis/agents.x-k8s.io/v1beta1/namespaces/legion/sandboxes":
			// The census is the first read of the project's Sandboxes, and the only slow one.
			census.Do(func() {
				select {
				case <-time.After(censusTakes):
				case <-r.Context().Done():
				}
			})
			body = map[string]any{"apiVersion": "agents.x-k8s.io/v1beta1", "kind": "SandboxList", "metadata": map[string]any{}, "items": []any{}}
		default:
			w.WriteHeader(http.StatusNotFound)
			body = map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "NotFound", "code": 404}
		}
		_ = json.NewEncoder(w).Encode(body)
	}))
	defer apiServer.Close()
	cfg := kubernetesConfig(t, apiServer.URL)
	database := testdb.Database(t, "legion_daemon_late_open")
	cfg.PostgresDSN = testdb.Outage(t, database, testdb.Silent).DSN
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	newest := all[len(all)-1].Version
	reader, err := testpg.OpenStore(context.Background(), database)
	if err != nil {
		t.Fatalf("open the fresh database to read its schema version: %v", err)
	}
	t.Cleanup(reader.Close)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	started := time.Now()
	go func() { done <- run(ctx, cfg, quietLogger(), overrides{clock: stillClock{}, listen: heldListen}) }()
	// What follows the migration is not this test's: the runtime this configuration builds may
	// refuse it (it names no session store), and the test stops the start once it reads the
	// migration, so run may return before or after the stop, with anything but a refusal of the
	// store it opened.
	var version int
	var ended error
	returned := false
	testwait.Holds(2*time.Minute, 250*time.Millisecond, func() bool {
		if version, _ = reader.SchemaVersion(context.Background()); version == newest {
			return true
		}
		select {
		case ended = <-done:
			returned = true
			return true
		default:
			return false
		}
	})
	took := time.Since(started)
	if returned {
		// run may have returned between the migration's end and the read before it.
		version, _ = reader.SchemaVersion(context.Background())
	} else {
		cancel()
		select {
		case ended = <-done:
		case <-time.After(time.Minute):
			t.Fatal("run did not return within a minute of its stop")
		}
	}
	if version != newest {
		t.Fatalf("run returned %v %s into the start, and its database's schema version is %d, want %d", ended, took.Round(time.Second), version, newest)
	}
	if ended != nil && strings.Contains(ended.Error(), "connect to Postgres") {
		t.Errorf("run = %v, want no refusal of the store it opened", ended)
	}
	if took <= bootTimeout {
		t.Errorf("the database was migrated %s into the start, inside its first %s budget: the cluster check and the first attempt did not spend what this test is for", took, bootTimeout)
	}
}

// The worker image is proven after the runtime is built and before the daemon is ready, so before
// a daemon without the workflow, as this one is, records its boot; a refusal refuses the boot,
// which then records none.
func TestAKubernetesDaemonRefusesTheBootItsWorkerImageProbeRefuses(t *testing.T) {
	t.Parallel()
	cfg := kubernetesConfig(t, "https://127.0.0.1:1")
	rt := fake.NewRuntime()
	o := fakeRuntime(rt, &built{})
	o.probe = func(context.Context, runtime.Runtime) (bootprobe.ImageReport, error) {
		return bootprobe.ImageReport{}, errors.New("worker image ghcr.io/cybermonklabs/legion-worker@sha256:aaaa refused: the plugin declares contract 3")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err := run(ctx, cfg, quietLogger(), o)
	if err == nil || !strings.Contains(err.Error(), "the plugin declares contract 3") {
		t.Fatalf("boot = %v, want the image probe's refusal", err)
	}
	if count, _ := boots(t, cfg); count != 0 {
		t.Errorf("a boot whose image was refused was recorded %d times", count)
	}
}

// Under kubernetes the worker stream is TCP on the daemon's bind, at a port the listener resolves
// itself, the one address the runtime hands every pod's shim, and the runtime is given the
// workflow's App tokens, its repository of an issue, already set when the runtime is built — for
// an issue no record names, the repository Dispatch resolves the issue to, at GitHub's default
// branch (unrecordedRepository) — and the cache set, the repositories the project's live records
// name, which its repository caches follow: none for a project with no record. The host's own
// agent machinery never runs: no pane launcher is installed, no Dispatch token file is written,
// and the workflow's boot has no worker-bin stage.
func TestAKubernetesDaemonServesItsWorkerStreamOnTCPAndRunsNoHostPaneMachinery(t *testing.T) {
	t.Parallel()
	cfg := workflowConfigOn(t, workflowNATS(t), func(t *testing.T, project string) string {
		return dispatchBoard(t, func(w http.ResponseWriter, r *http.Request) {
			var body any
			switch {
			case servedBootCall(t, w, r, project):
				return
			case r.Method == http.MethodGet && r.URL.Path == "/api/v1/issues":
				body = []any{}
			case r.Method == http.MethodGet && r.URL.Path == "/api/v2/issues/LEGSMOKE-9" && r.URL.RawQuery == "exclude=artifacts":
				body = map[string]any{"key": "LEGSMOKE-9", "title": "an operator's claim", "status": "in_progress", "labels": []string{},
					"last_seq": 1, "project": project, "resolved_repo": "acme/widgets"}
			default:
				t.Errorf("Dispatch request = %s %s", r.Method, r.URL.Path)
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(body); err != nil {
				t.Errorf("write %s: %v", r.URL.Path, err)
			}
		})
	})
	cfg.Runtime = kubernetesConfig(t, "https://127.0.0.1:1").Runtime
	tokens := &workflowTokenRecorder{}
	record := &built{}
	o := fakeRuntime(fake.NewRuntime(), record)
	o.workflowTokens, o.githubAPI = tokens, repositoriesGitHub(t)
	var logged logtest.Buffer
	logger := slog.New(slog.NewJSONHandler(&logged, nil))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, cfg, logger, bootEnviron(cfg, o)) }()
	defer func() {
		cancel()
		if err := testwait.Receive(t, "the daemon's run to return", done); err != nil {
			t.Errorf("run: %v", err)
		}
	}()
	awaitHealthz(t, cfg, done)

	record.mu.Lock()
	address, repository, cached := record.address, record.repository, record.cached
	record.mu.Unlock()
	if cached == nil {
		t.Fatal("the runtime was handed no cache set")
	}
	if got := cached(); len(got) != 0 {
		t.Errorf("the runtime's repository caches follow %v, want none: no live record of the project names a repository", got)
	}
	prefix := "tcp://" + cfg.Bind + ":"
	if !strings.HasPrefix(address, prefix) || strings.HasSuffix(address, ":0") {
		t.Fatalf("the runtime was told to have shims dial %q, want %s<bound port>", address, prefix)
	}
	if conn, err := net.DialTimeout("tcp", strings.TrimPrefix(address, "tcp://"), time.Second); err != nil {
		t.Errorf("the worker stream does not accept on %s: %v", address, err)
	} else {
		conn.Close()
	}
	if repository == nil {
		t.Fatal("the runtime was handed no repository rule, want the workflow's")
	}
	if repo, branch, err := repository(ctx, "LEGSMOKE-9"); err != nil || repo.String() != "acme/widgets" || branch != "main" {
		t.Errorf("the runtime's repository of an unrecorded issue = %s@%s, %v; want the one Dispatch resolves it to, acme/widgets@main", repo, branch, err)
	}
	for _, path := range []string{filepath.Join(cfg.StateDir, "bin"), filepath.Join(cfg.StateDir, "secrets", "dispatch-token")} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s exists (%v): the host's pane machinery ran under kubernetes", path, err)
		}
	}
	if strings.Contains(logged.String(), `"stage":"launcher"`) {
		t.Errorf("the boot installed the pane launcher:\n%s", logged.String())
	}
}

// bootField is one field of the "legion daemon started" line in a daemon's JSON log.
func bootField(t *testing.T, logged, field string) string {
	t.Helper()
	for _, line := range strings.Split(logged, "\n") {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) != nil || entry["msg"] != "legion daemon started" {
			continue
		}
		value, ok := entry[field].(string)
		if !ok {
			t.Fatalf("the boot line has no string %s: %s", field, line)
		}
		return value
	}
	t.Fatalf("no \"legion daemon started\" line in:\n%s", logged)
	return ""
}

// The worker stream's listen address derives from bind and worker_stream_port (prepareSandbox,
// kubernetes.go), not a value prepare hardcodes or leaves at the zero a test's own config happens to
// carry: a daemon configured with a distinctive port builds its plan's stream address from exactly
// that port, before anything binds, and from bind even when advertise_host names the host pods dial
// (openSupervision substitutes that once the real listener exists). The test above proves the bound
// address is real and dialable; it cannot catch worker_stream_port being ignored, since
// testConfig's own port is always 0 — this does, by configuring a nonzero one and checking
// prepare()'s plan directly, with no listener bound.
func TestPrepareDerivesTheWorkerStreamAddressFromWorkerStreamPort(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, bind, advertiseHost string }{
		{"no advertise_host", "192.0.2.30", ""},
		{"advertise_host set", "0.0.0.0", "legion-daemon-legsmoke.legion.svc"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := kubernetesConfig(t, "https://127.0.0.1:1")
			cfg.EnvoyTokenFile = filepath.Join(t.TempDir(), "envoy-token")
			if err := os.WriteFile(cfg.EnvoyTokenFile, []byte("envoy-bearer\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg.NatsNkeySeedFile = testnkeys.SeedFile(t, testnkeys.UserSeed(t))
			cfg.Bind, cfg.AdvertiseHost, cfg.WorkerStreamPort = tc.bind, tc.advertiseHost, 47381

			p, err := prepare(cfg, quietLogger(), overrides{environ: []string{}})
			if err != nil {
				t.Fatalf("prepare: %v", err)
			}
			if want := "tcp://" + net.JoinHostPort(tc.bind, "47381"); p.stream != want {
				t.Errorf("prepare's worker stream address = %q, want %q (bind and worker_stream_port)", p.stream, want)
			}
		})
	}
}

// shimAddress is where advertise_host takes effect: the substitution openSupervision applies to the
// listener's bound address before handing it to the runtime factory. An address it cannot split
// beside an advertise_host is refused rather than handed to pods.
func TestShimAddressSubstitutesAdvertiseHostsHostKeepingTheBoundPort(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, bound, advertiseHost, want string }{
		{"no advertise_host, a real bind", "tcp://192.0.2.30:13371", "", "tcp://192.0.2.30:13371"},
		{"no advertise_host, a unix socket", "unix:///run/legion/stream.sock", "", "unix:///run/legion/stream.sock"},
		{"advertise_host over an IPv4 wildcard bind", "tcp://0.0.0.0:34353", "legion-daemon-legsmoke.legion.svc", "tcp://legion-daemon-legsmoke.legion.svc:34353"},
		{"advertise_host over an IPv6 wildcard bind", "tcp://[::]:34353", "legion-daemon-legsmoke.legion.svc", "tcp://legion-daemon-legsmoke.legion.svc:34353"},
		{"advertise_host over a real bind", "tcp://192.0.2.30:13371", "legion-daemon-legsmoke.legion.svc", "tcp://legion-daemon-legsmoke.legion.svc:13371"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := shimAddress(tc.bound, tc.advertiseHost)
			if err != nil || got != tc.want {
				t.Errorf("shimAddress(%q, %q) = %q, %v, want %q", tc.bound, tc.advertiseHost, got, err, tc.want)
			}
		})
	}
	for _, bound := range []string{"unix:///run/legion/stream.sock", "tcp://0.0.0.0"} {
		if got, err := shimAddress(bound, "legion-daemon-legsmoke.legion.svc"); err == nil || !strings.HasPrefix(err.Error(), "advertise_host legion-daemon-legsmoke.legion.svc") {
			t.Errorf("shimAddress(%q, advertise_host) = %q, %v, want a refusal naming advertise_host", bound, got, err)
		}
	}
}

// The full boot, through the real fake-runtime seam: with bind 0.0.0.0 and advertise_host
// configured, the address the runtime factory actually receives (record.address, the one
// prepareSandbox and openSupervision together produce) is advertise_host plus the listener's real,
// kernel-chosen port — never listener.Addr()'s own wildcard, which no pod could dial. The Service
// name resolves nowhere here, but the listener binds every interface, so 127.0.0.1 at the advertised
// port reaches it: the port is the stream listener's own.
func TestOpenSupervisionAdvertisesAdvertiseHostNotTheWildcardBind(t *testing.T) {
	t.Parallel()
	cfg := workflowConfig(t, workflowNATS(t))
	cfg.Runtime = kubernetesConfig(t, "https://127.0.0.1:1").Runtime
	cfg.Bind, cfg.AdvertiseHost = "0.0.0.0", "legion-daemon-legsmoke.legion.svc"
	cfg.Port = holdPortOn(t, "0.0.0.0")
	cfg.DaemonURL = "http://127.0.0.1:" + strconv.Itoa(cfg.Port)
	record := &built{}
	o := fakeRuntime(fake.NewRuntime(), record)
	o.workflowTokens, o.githubAPI = &workflowTokenRecorder{}, repositoriesGitHub(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, cfg, quietLogger(), bootEnviron(cfg, o)) }()
	defer func() {
		cancel()
		if err := testwait.Receive(t, "the daemon's run to return", done); err != nil {
			t.Errorf("run: %v", err)
		}
	}()
	awaitHealthz(t, cfg, done)

	record.mu.Lock()
	address := record.address
	record.mu.Unlock()
	prefix := "tcp://legion-daemon-legsmoke.legion.svc:"
	if !strings.HasPrefix(address, prefix) || strings.HasSuffix(address, ":0") {
		t.Fatalf("the runtime was told to have shims dial %q, want %s<bound port>", address, prefix)
	}
	if conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strings.TrimPrefix(address, prefix), time.Second); err != nil {
		t.Errorf("the worker stream does not accept on 127.0.0.1 at the advertised port of %s: %v", address, err)
	} else {
		conn.Close()
	}
}

// prepare refuses what the cluster would refuse only later: a kubeconfig with no current context
// when runtime.kubernetes.context names none, or a context the kubeconfig does not have.
func TestAKubernetesDaemonRefusesAConfigurationTheClusterWouldRefuseLater(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*config.Kubernetes, *testing.T)
		want   string
	}{
		{
			name: "no current context",
			change: func(k *config.Kubernetes, t *testing.T) {
				k.Kubeconfig = writeKubeconfig(t, "https://127.0.0.1:1", "")
			},
			want: "runtime.kubernetes.context is required: the kubeconfig",
		},
		{
			name: "a context the kubeconfig does not have",
			change: func(k *config.Kubernetes, t *testing.T) {
				k.Kubeconfig, k.Context = writeKubeconfig(t, "https://127.0.0.1:1", ""), "production"
			},
			want: `context "production" does not exist`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := kubernetesConfig(t, "https://127.0.0.1:1")
			tc.change(cfg.Runtime.Kubernetes, t)
			if _, err := prepare(cfg, quietLogger(), overrides{}); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("prepare = %v, want a refusal containing %q", err, tc.want)
			}
		})
	}
}

// Every Oh My Pi resume in a pod carries --resume-in-cwd, so the image probe requires the image's
// Oh My Pi to take it wherever a role runs on Oh My Pi: under the default backends, and where
// every phase worker runs on Claude Code, since the architect runs on Oh My Pi alone. A regression
// that required it for the reviewer alone would let a deployment boot on an image whose resumed
// architect or worker stops at the flag, and would leave the pods' maker record no evidence that
// their Oh My Pi takes it.
func TestTheImageProbeRequiresResumeInCWDWheneverARoleRunsOnOhMyPi(t *testing.T) {
	t.Parallel()
	claudeWorkers := map[claim.Role]runtime.Backend{}
	for _, role := range []claim.Role{claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, claim.RoleMerger} {
		claudeWorkers[role] = runtime.BackendClaude
	}
	for name, backends := range map[string]map[claim.Role]runtime.Backend{
		"the default backends":              nil,
		"every phase worker on Claude Code": claudeWorkers,
		"the reviewer alone on Claude Code": {claim.RoleReviewer: runtime.BackendClaude},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := kubernetesConfig(t, "https://127.0.0.1:1")
			cfg.WorkerBackends = backends
			probe, err := imageProbe(cfg, promptrefs.New())
			if err != nil {
				t.Fatalf("imageProbe: %v", err)
			}
			if !probe.RequireResumeInCWD {
				t.Errorf("imageProbe under %v requires no --resume-in-cwd, want it required: the architect resumes on Oh My Pi", backends)
			}
		})
	}
}

// runtime.kubernetes.sandbox reaches sandbox.Options: its canary issue runs in gVisor and every
// other issue in a microVM, while leaving the block out runs every pod in gVisor.
func TestKubernetesSandboxReachesTheSandboxRuntime(t *testing.T) {
	t.Parallel()
	cfg := config.Config{Project: "TEST", Projects: map[string]config.Project{"TEST": {}}}
	k := config.Kubernetes{
		Namespace: "legion", Image: "ghcr.io/cybermonklabs/legion-worker@sha256:" + strings.Repeat("a", 64),
		StorageClass: "gp2", IssueVolume: "20Gi", Resources: config.DefaultResources(), RepositoryCache: config.DefaultRepositoryCache(),
	}
	k.Sandbox = config.SandboxConfig{
		Type: config.SandboxMicroVM, CanaryIssues: []string{"TEST-7"},
		MicroVM: &config.MicroVMConfig{
			ComputeClass: "example-microvm", RuntimeClass: "legion-microvm-roomy", DefaultMemory: 512, StorageClass: "gp2", KeepVolume: true,
			Metadata: &config.MetadataConfig{
				WorkloadPool:     "example-project.svc.id.goog",
				IdentityProvider: "https://container.googleapis.com/v1/projects/example-project/locations/us-central1/clusters/example-cluster",
			},
		},
		Virtual: &config.VirtualConfig{Issues: []string{"TEST-8"}, Repositories: []string{"acme/widgets"}, DiskSize: "128Gi", Listing: config.VirtualListingLazy, GitCache: "https://git-cache.example/mirror"},
	}
	opts, err := sandboxOptions(cfg, k, "test", sandbox.DispatchCredential{}, lookup(nil), quietLogger())
	if err != nil {
		t.Fatalf("sandboxOptions: %v", err)
	}
	if opts.Sandbox.Of("TEST-7") != sandbox.SandboxGVisor || opts.Sandbox.Of("TEST-8") != sandbox.SandboxMicroVM {
		t.Errorf("Options.Sandbox runs TEST-7 in %s and TEST-8 in %s, want the canary in gVisor and every other issue in a microVM",
			opts.Sandbox.Of("TEST-7"), opts.Sandbox.Of("TEST-8"))
	}

	k.Sandbox = config.SandboxConfig{}
	opts, err = sandboxOptions(cfg, k, "test", sandbox.DispatchCredential{}, lookup(nil), quietLogger())
	if err != nil {
		t.Fatalf("sandboxOptions without a sandbox block: %v", err)
	}
	if opts.Sandbox.AnyMicroVM() {
		t.Errorf("Options.Sandbox = %+v without runtime.kubernetes.sandbox, want every pod in gVisor", opts.Sandbox)
	}
}

// A Kubernetes daemon refuses, before its boot, an operator pod that collides with Legion's own —
// a mount at Legion's launcher token projection, a volume named as a volume of the slot of one of
// Legion's roles, a provider key or pod variable a launch secret's pointer names (the Envoy
// bearer's, the NATS nkey seed's), and, under dispatch_token_broker, a provider key named for the
// Dispatch token — so no pod is ever built with it.
func TestAKubernetesDaemonRefusesAnOperatorPodCollidingWithLegionsBeforeItsBoot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*config.Config)
		want   string
	}{
		{
			name: "a mount at Legion's launcher token projection",
			change: func(cfg *config.Config) {
				cfg.Runtime.Kubernetes.Pod = config.PodConfig{
					Volumes:      []corev1.Volume{{Name: "creds", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "legion-creds"}}}},
					VolumeMounts: []corev1.VolumeMount{{Name: "creds", MountPath: "/var/run/legion/launcher", ReadOnly: true}},
				}
			},
			want: "runtime.kubernetes.pod.volume_mounts[0].mount_path /var/run/legion/launcher overlaps /var/run/legion/launcher, which Legion mounts in every pod: a mount may be neither at, under, nor above one of Legion's",
		},
		{
			name: "a volume of the slot of a role",
			change: func(cfg *config.Config) {
				cfg.Runtime.Kubernetes.Pod.Volumes = []corev1.Volume{{Name: "launcher-implementer", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}}
			},
			want: "runtime.kubernetes.pod.volumes[0].name launcher-implementer is a volume Legion puts in every pod",
		},
		{
			name: "a provider key the Envoy bearer's pointer names",
			change: func(cfg *config.Config) {
				cfg.ProviderKeys = []config.ProviderKey{{Env: "ENVOY_TOKEN", Secret: "envoy"}}
			},
			want: "provider_keys names ENVOY_TOKEN, the launch secret every launch carries behind its ENVOY_TOKEN_FILE pointer: a provider key may not name a launch secret",
		},
		{
			name: "a provider key the NATS nkey seed's pointer names",
			change: func(cfg *config.Config) {
				cfg.ProviderKeys = []config.ProviderKey{{Env: "NATS_NKEY_SEED", Secret: "seed"}}
			},
			want: "provider_keys names NATS_NKEY_SEED, the launch secret every launch carries behind its NATS_NKEY_SEED_FILE pointer: a provider key may not name a launch secret",
		},
		{
			name: "a pod variable that is the NATS nkey seed's pointer",
			change: func(cfg *config.Config) {
				cfg.Runtime.Kubernetes.Pod = config.PodConfig{Env: map[string]string{"NATS_NKEY_SEED_FILE": "/etc/operator/seed"}}
			},
			want: "runtime.kubernetes.pod.env sets NATS_NKEY_SEED_FILE, which every launch sets (the pointer to the launch secret NATS_NKEY_SEED)",
		},
		{
			name: "a provider key reading the NATS nkey seed's providers Secret key",
			change: func(cfg *config.Config) {
				cfg.ProviderKeys = []config.ProviderKey{{Env: "FOO", Secret: "NATS_NKEY_SEED"}}
			},
			want: "provider_keys names FOO from the providers Secret's key NATS_NKEY_SEED, which the pod mounts as the launch secret NATS_NKEY_SEED: the shim would export that secret into Oh My Pi's environment as FOO",
		},
		{
			// The boot refuses this key with or without dispatch_token_broker, since the runtime
			// owns its pointer, DISPATCH_TOKEN_FILE. Under the setting it gives the broker's own
			// reason: each role trades its pod's identity for its own Dispatch token.
			name: "a provider key for the Dispatch token under dispatch_token_broker",
			change: func(cfg *config.Config) {
				cfg.DispatchTokenBroker = true
				cfg.Runtime.Kubernetes.AgentSecrets = &config.AgentSecretsConfig{URL: "https://secrets.internal.example", Audience: "agent-secrets", TokenExpirySeconds: 3600, ExchangeAudience: "legion-broker-exchange"}
				cfg.ProviderKeys = []config.ProviderKey{{Env: "DISPATCH_TOKEN", Secret: "dispatch"}}
			},
			want: "provider_keys names DISPATCH_TOKEN, a Dispatch credential, under dispatch_token_broker: each role trades its pod's identity for its own Dispatch token, so the providers Secret may hold no shared one; remove the key",
		},
		{
			// Every agent reads it, and the dispatch command turns Dispatch off over a value that is
			// not a URL, so the daemon refuses it here rather than leave each agent to find out.
			name: "a public Dispatch dashboard that is not a URL",
			change: func(cfg *config.Config) {
				cfg.Runtime.Kubernetes.Pod = config.PodConfig{Env: map[string]string{"DISPATCH_PUBLIC_URL": "dispatch.example.org"}}
			},
			want: `runtime.kubernetes.pod.env sets DISPATCH_PUBLIC_URL to "dispatch.example.org", which is not an http or https URL with no userinfo, a host that is a DNS name of ASCII letters, digits and hyphens, a dotted-quad IPv4 address or a bracketed IPv6 address, and any port from 1 to 65535: boot accepts only a dashboard address every agent's dispatch command reads`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := kubernetesConfig(t, "https://127.0.0.1:1")
			cfg.EnvoyTokenFile = filepath.Join(t.TempDir(), "envoy-token")
			if err := os.WriteFile(cfg.EnvoyTokenFile, []byte("envoy-bearer\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg.NatsNkeySeedFile = testnkeys.SeedFile(t, testnkeys.UserSeed(t))
			tc.change(&cfg)
			if _, err := prepare(cfg, quietLogger(), overrides{environ: []string{}}); err == nil || err.Error() != tc.want {
				t.Fatalf("prepare = %v, want %q", err, tc.want)
			}
		})
	}
}

// The daemon holds the operator's pod to the exchange identity's names, before its boot and for
// `legion config check`, only where runtime.kubernetes.agent_secrets names an
// exchange_audience. With no agent_secrets block, or one that names no exchange_audience, an
// operator's AGENT_SECRETS_MACHINE_IDENTITY and AGENT_SECRETS_MACHINE_TOKEN_FILE, a volume named
// agent-secrets-exchange and a mount at /var/run/legion/agent-secrets-exchange are the operator's,
// as they were before the key existed (R9); with one, the first of them is refused by name.
func TestTheDaemonLeavesTheExchangeNamesToTheOperatorWhileTheExchangeIsOff(t *testing.T) {
	t.Parallel()
	emptyDir := corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}
	pod := config.PodConfig{
		Env: map[string]string{"AGENT_SECRETS_MACHINE_IDENTITY": "metadata", "AGENT_SECRETS_MACHINE_TOKEN_FILE": "/etc/operator/identity/token"},
		Volumes: []corev1.Volume{
			{Name: "agent-secrets-exchange", VolumeSource: emptyDir},
			{Name: "operator-identity", VolumeSource: emptyDir},
		},
		VolumeMounts: []corev1.VolumeMount{{Name: "operator-identity", MountPath: "/var/run/legion/agent-secrets-exchange"}},
	}
	enrolled := func(exchange string) *config.AgentSecretsConfig {
		return &config.AgentSecretsConfig{URL: "https://secrets.internal.example", Audience: "agent-secrets", TokenExpirySeconds: 3600, ExchangeAudience: exchange}
	}
	for name, tc := range map[string]struct {
		agentSecrets *config.AgentSecretsConfig
		want         string
	}{
		"no agent_secrets block":                  {nil, ""},
		"agent_secrets with no exchange_audience": {enrolled(""), ""},
		"exchange_audience set": {enrolled("legion-broker-exchange"),
			"runtime.kubernetes.pod.env sets AGENT_SECRETS_MACHINE_IDENTITY, which Legion's runtime sets in every enrolled pod under runtime.kubernetes.agent_secrets.exchange_audience"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := kubernetesConfig(t, "https://127.0.0.1:1")
			cfg.Runtime.Kubernetes.AgentSecrets, cfg.Runtime.Kubernetes.Pod = tc.agentSecrets, pod
			_, err := checkOperatorConfig(cfg, lookup(nil))
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("checkOperatorConfig = %v, want the operator's pod accepted as it was before the key existed", err)
			case tc.want != "" && (err == nil || err.Error() != tc.want):
				t.Fatalf("checkOperatorConfig = %v, want %q", err, tc.want)
			}
		})
	}
}

// At its boot the daemon takes an operator's pod volume named as the slot volume of an agent an
// issue's plan can name beside its role's own, such as state-implementer-2: it logs a warning for
// each such volume that names the volume, the form and the agent, and says that Kubernetes refuses
// a pod with two volumes of one name. A volume no agent of a plan can collide with, such as
// gh-cache, is taken with no warning.
func TestTheDaemonWarnsOfAnOperatorVolumeOfASlotsForm(t *testing.T) {
	t.Parallel()
	boot := func(t *testing.T, names ...string) (string, error) {
		t.Helper()
		cfg := kubernetesConfig(t, "https://127.0.0.1:1")
		cfg.EnvoyTokenFile = filepath.Join(t.TempDir(), "envoy-token")
		if err := os.WriteFile(cfg.EnvoyTokenFile, []byte("envoy-bearer\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg.NatsNkeySeedFile = testnkeys.SeedFile(t, testnkeys.UserSeed(t))
		for _, name := range names {
			cfg.Runtime.Kubernetes.Pod.Volumes = append(cfg.Runtime.Kubernetes.Pod.Volumes,
				corev1.Volume{Name: name, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}})
		}
		var logged logtest.Buffer
		_, err := prepare(cfg, slog.New(slog.NewJSONHandler(&logged, nil)), overrides{environ: []string{}})
		return logged.String(), err
	}
	t.Run("volumes of the form of a slot's volume", func(t *testing.T) {
		logged, err := boot(t, "gh-cache", "operator-extra", "state-implementer-2")
		if err != nil {
			t.Fatalf("prepare = %v, want the volumes taken with a warning", err)
		}
		var warned []string
		for _, entry := range loggedMessages(t, logged, "runtime.kubernetes.pod.volumes[") {
			if entry["level"] == "WARN" {
				warned = append(warned, fmt.Sprint(entry["msg"]))
			}
		}
		want := []string{
			"runtime.kubernetes.pod.volumes[2].name state-implementer-2 has the form state-<slot> of a volume Legion gives each slot of a pod, and collides with the state volume of the slot of an agent named implementer-2 wherever an issue's plan names one, and Kubernetes refuses a pod with two volumes of one name: rename the volume",
		}
		if !slices.Equal(warned, want) {
			t.Errorf("the boot warned %q, want %q", warned, want)
		}
	})
}

// The NATS nkey seed reaches every pod from the providers Secret, never from a copy in a claim's
// Secret: whenever the daemon has one — from nats_nkey_seed_file, NATS_NKEY_SEED_FILE, or
// NATS_NKEY_SEED — it is a launch secret the runtime reads from the providers mount, and with none
// it is neither.
func TestTheNatsSeedReachesTheSandboxRuntimeAsTheProvidersSecrets(t *testing.T) {
	t.Parallel()
	seedFile := testnkeys.SeedFile(t, testnkeys.UserSeed(t))
	for _, tc := range []struct {
		name string
		key  string
		env  map[string]string
		want []string
	}{
		{"nats_nkey_seed_file", seedFile, nil, []string{"NATS_NKEY_SEED"}},
		{"NATS_NKEY_SEED_FILE", "", map[string]string{"NATS_NKEY_SEED_FILE": seedFile}, []string{"NATS_NKEY_SEED"}},
		{"NATS_NKEY_SEED", "", map[string]string{"NATS_NKEY_SEED": "SU…"}, []string{"NATS_NKEY_SEED"}},
		{"no seed", "", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := kubernetesConfig(t, "https://127.0.0.1:1")
			cfg.NatsNkeySeedFile = tc.key
			opts, err := sandboxOptions(cfg, *cfg.Runtime.Kubernetes, "test", sandbox.DispatchCredential{}, lookup(tc.env), quietLogger())
			if err != nil {
				t.Fatalf("sandboxOptions: %v", err)
			}
			if !reflect.DeepEqual(opts.ProvidersSecrets, tc.want) {
				t.Errorf("ProvidersSecrets = %v, want %v", opts.ProvidersSecrets, tc.want)
			}
			if got := slices.Contains(opts.LaunchSecrets, "NATS_NKEY_SEED"); got != (tc.want != nil) {
				t.Errorf("LaunchSecrets = %v: carries NATS_NKEY_SEED %t, want %t", opts.LaunchSecrets, got, tc.want != nil)
			}
		})
	}
}

// awaitHealthz returns once the daemon answers /healthz, and fails at once if it exits first. The
// wait asks until testwait.Remaining's bound ends, so a daemon a loaded machine boots slowly is
// waited for (one beside six busy loops on a two-CPU pod took 14 s to reach its intake stage), and
// one that never answers fails naming the last error its poll read.
func awaitHealthz(t *testing.T, cfg config.Config, done chan error) {
	t.Helper()
	var err error
	if !testwait.Holds(testwait.Remaining(t), 20*time.Millisecond, func() bool {
		var response *http.Response
		response, err = pollClient.Get("http://127.0.0.1:" + strconv.Itoa(cfg.Port) + "/healthz")
		if err == nil {
			response.Body.Close()
			if response.StatusCode == http.StatusOK {
				return true
			}
		}
		select {
		case exited := <-done:
			done <- exited
			t.Fatalf("the daemon exited before it answered /healthz: %v", exited)
		default:
		}
		return false
	}) {
		t.Fatalf("the daemon never answered /healthz: %v", err)
	}
}

// No credential material — no key, no launcher credential, no bearer, no ServiceAccount token —
// ever reaches a pod or a launch secret: the daemon's login reads its own token from token_file and
// holds the key it wins only in the *cipher.Client's process memory, which sandbox.Options
// carry no field for at all. newSecretsLogin hands the runtime only the broker URL, audience and
// pod token lifetime, and no launch's secrets ever name an AGENT_SECRETS_* variable.
func TestNoCredentialMaterialReachesAPod(t *testing.T) {
	t.Parallel()
	cfg := kubernetesConfig(t, "https://127.0.0.1:1")
	cfg.Runtime.Kubernetes.AgentSecrets = &config.AgentSecretsConfig{
		URL: "https://s", TokenFile: filepath.Join(t.TempDir(), "token"), Audience: "agent-secrets", TokenExpirySeconds: 3600,
	}
	for _, secret := range launchSecrets(cfg, lookup(nil)) {
		if strings.HasPrefix(secret.name, "AGENT_SECRETS") {
			t.Fatalf("launch secret %s: no daemon credential material may reach a pod", secret.name)
		}
	}
	opts, err := sandboxOptions(cfg, *cfg.Runtime.Kubernetes, "test", sandbox.DispatchCredential{}, lookup(nil), quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	if opts.AgentSecrets == nil || opts.AgentSecrets.URL != "https://s" || opts.AgentSecrets.Audience != "agent-secrets" || opts.AgentSecrets.TokenExpiry != time.Hour {
		t.Fatalf("AgentSecrets = %+v, want only the URL, audience and token lifetime the pod's own client needs", opts.AgentSecrets)
	}
	enroller, registrar, client := newSecretsLogin(cfg, quietLogger())
	if enroller == nil || client == nil {
		t.Fatalf("enroller %v, client %v; want both", enroller, client)
	}
	if registrar != nil {
		t.Fatalf("registrar %v with no exchange_audience, want none: no pod session is registered without the key", registrar)
	}
	if client.URL != "https://s" || client.TokenFile != cfg.Runtime.Kubernetes.AgentSecrets.TokenFile {
		t.Fatalf("client = %+v, want only the configured URL and token file, never a key or a bearer", client)
	}
	cfg.Runtime.Kubernetes.AgentSecrets.ExchangeAudience = "legion-broker-exchange"
	if _, registrar, client := newSecretsLogin(cfg, quietLogger()); registrar == nil || client == nil {
		t.Fatalf("with exchange_audience: registrar %v, client %v; want both", registrar, client)
	}
	cfg.Runtime.Kubernetes.AgentSecrets = nil
	if enroller, registrar, client := newSecretsLogin(cfg, quietLogger()); enroller != nil || registrar != nil || client != nil {
		t.Fatalf("without the block: %v, %v, %v; want nil, nil, nil", enroller, registrar, client)
	}
}

// newSecretsLogin logs in at boot with the token token_file holds, posting it to the broker's token
// route, and logs that it did; no confirmation code exists, so nothing waits for a person.
func TestNewSecretsLoginLogsInWithTheDaemonsToken(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var tokens []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/launcher-credentials/token" {
			http.NotFound(w, r)
			return
		}
		var body struct {
			Token string `json:"token"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		tokens = append(tokens, body.Token)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"credential_id": "cred-1", "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
	}))
	defer server.Close()

	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("the-daemon's-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := kubernetesConfig(t, "https://127.0.0.1:1")
	cfg.Runtime.Kubernetes.AgentSecrets = &config.AgentSecretsConfig{
		URL: server.URL, TokenFile: tokenFile, Audience: "agent-secrets", TokenExpirySeconds: 3600,
	}
	var logged logtest.Buffer
	enroller, _, client := newSecretsLogin(cfg, slog.New(slog.NewJSONHandler(&logged, nil)))
	if enroller == nil || client == nil {
		t.Fatal("want an enroller and a client")
	}
	if !testwait.Holds(2*time.Second, time.Millisecond, func() bool {
		return strings.Contains(logged.String(), "agent-secrets: logged in with the daemon's ServiceAccount token") && client.LoginStatus().State == "issued"
	}) {
		t.Fatalf("log = %s, state %q; want the token login logged and issued", logged.String(), client.LoginStatus().State)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(tokens) != 1 || tokens[0] != "the-daemon's-token" {
		t.Fatalf("the broker saw tokens %q, want the token file's one", tokens)
	}
	if strings.Contains(logged.String(), "enter code") {
		t.Fatalf("log = %s, want no confirmation code", logged.String())
	}
}

// The machines' Enroller hands the broker the claim a process runs for beside the rest of its
// identity, so the broker files the pod's requests under the claim and the claim's next pod reads
// them.
func TestTheBrokerEnrollerSendsTheClaim(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var enrolled []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/launcher-credentials/token":
			_ = json.NewEncoder(w).Encode(map[string]string{"credential_id": "cred-1", "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/enrollments":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			enrolled = append(enrolled, body)
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"enrollment_id":"enr-1","lease_expires_at":"2026-09-26T12:15:00Z"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("the-daemon's-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := kubernetesConfig(t, "https://127.0.0.1:1")
	cfg.Runtime.Kubernetes.AgentSecrets = &config.AgentSecretsConfig{
		URL: server.URL, TokenFile: tokenFile, Audience: "agent-secrets", TokenExpirySeconds: 3600,
	}
	enroller, _, client := newSecretsLogin(cfg, quietLogger())
	if !testwait.Holds(5*time.Second, time.Millisecond, func() bool { return client.LoginStatus().State == "issued" }) {
		t.Fatalf("login state %q, want issued", client.LoginStatus().State)
	}
	const claim = "legion-acme-acme-12-planner"
	id, err := enroller.Enroll(context.Background(), supervise.PodEnrollment{
		PodUID: "pod-uid-1", Slot: "planner-g1", Thumbprint: "tp", PodToken: "a.b.c", Session: "ses_planner", Claim: claim,
	})
	if err != nil || id != "enr-1" {
		t.Fatalf("Enroll = %q, %v; want enr-1", id, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(enrolled) != 1 || enrolled[0]["claim"] != claim || enrolled[0]["session_id"] != "ses_planner" || enrolled[0]["slot"] != "planner-g1" {
		t.Fatalf("the broker was sent %v, want one enrollment stating claim %s beside its session and slot", enrolled, claim)
	}
}

// ProbeBudget is the image probe's attempt budget: slow_command_timeout_seconds, or
// worker_boot_timeout_seconds plus probeBudgetMargin when that is larger — derived true only then
// — so the capacity stop (sandbox.Runtime.stuck) always has room, within one attempt, to see a
// probe pod's Unschedulable age pass the boot timeout (LEGION-636: a deployment whose
// worker_boot_timeout_seconds reached slow_command_timeout_seconds never got there).
func TestProbeBudgetIsTheLargerOfTheTwoTimeoutsPlusAMargin(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		bootTimeout, slowCommand time.Duration
		wantBudget               time.Duration
		wantDerived              bool
	}{
		{120 * time.Second, 300 * time.Second, 300 * time.Second, false},
		{600 * time.Second, 300 * time.Second, 660 * time.Second, true},
		{240 * time.Second, 300 * time.Second, 300 * time.Second, false},
		{241 * time.Second, 300 * time.Second, 301 * time.Second, true},
	} {
		cfg := config.Config{WorkerBootTimeout: tc.bootTimeout, SlowCommandTimeout: tc.slowCommand}
		budget, derived := ProbeBudget(cfg)
		if budget != tc.wantBudget || derived != tc.wantDerived {
			t.Errorf("ProbeBudget(boot=%s, slow=%s) = %s, derived %v; want %s, derived %v",
				tc.bootTimeout, tc.slowCommand, budget, derived, tc.wantBudget, tc.wantDerived)
		}
	}
}

// The boot log carries the derived budget, naming both keys, only when ProbeBudget derives one
// above slow_command_timeout_seconds; a daemon whose worker_boot_timeout_seconds leaves it under
// that bound logs nothing of it.
func TestTheBootLogNamesTheDerivedProbeBudgetOnlyWhenItIsDerived(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		bootTimeout time.Duration
		wantLogged  bool
	}{
		{"derived", 600 * time.Second, true},
		{"not derived", 120 * time.Second, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			cfg := config.Config{WorkerBootTimeout: tc.bootTimeout, SlowCommandTimeout: 300 * time.Second}
			logProbeBudget(slog.New(slog.NewJSONHandler(&buf, nil)), cfg)
			got := buf.String()
			logged := strings.Contains(got, `"msg":"daemon: the image probe's attempt outlives slow_command_timeout_seconds"`)
			if logged != tc.wantLogged {
				t.Fatalf("logProbeBudget(worker_boot_timeout_seconds=%s) logged = %v, want %v:\n%s", tc.bootTimeout, logged, tc.wantLogged, got)
			}
			if tc.wantLogged {
				budget, _ := ProbeBudget(cfg)
				for _, want := range []string{
					fmt.Sprintf(`"budgetSeconds":%d`, int(budget.Seconds())),
					fmt.Sprintf(`"slow_command_timeout_seconds":%d`, int(cfg.SlowCommandTimeout.Seconds())),
					fmt.Sprintf(`"worker_boot_timeout_seconds":%d`, int(cfg.WorkerBootTimeout.Seconds())),
				} {
					if !strings.Contains(got, want) {
						t.Errorf("logProbeBudget wrote %q, want it to contain %q", got, want)
					}
				}
			}
		})
	}
}
