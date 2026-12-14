package daemon

//ci:reads packages/contracts/fixtures/dispatch-privacy/*.json probeBootConfig serves captured project-state answers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/client-go/rest"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
)

// Unreachable Postgres and NATS keep an accidental workflow boot from passing this fixture.
func probeBootConfig(t *testing.T, server, fixture string) (config.Config, *atomic.Int32) {
	t.Helper()
	t.Setenv("LEGION_TEST_PG_DSN", "postgres://legion:legion@127.0.0.1:1/legion?sslmode=disable&connect_timeout=1")
	cfg := kubernetesConfig(t, server)
	cfg.Project = "PRIV"
	answer := privacyFixture(t, fixture)
	var dispatched atomic.Int32
	dispatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dispatched.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/projects/"+cfg.Project+"/privacy" {
			t.Errorf("unexpected Dispatch request %s %s", r.Method, r.URL)
			http.NotFound(w, r)
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer dispatch-test-token" {
			t.Errorf("Dispatch credential = %q, want the daemon's file credential", got)
		}
		answer.serve(w)
	}))
	t.Cleanup(dispatch.Close)
	cfg.DispatchURL = dispatch.URL
	cfg.DispatchTokenFile = filepath.Join(t.TempDir(), "dispatch-token")
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte("dispatch-test-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.NatsURLs = []string{"nats://127.0.0.1:1"}
	cfg.Projects = map[string]config.Project{cfg.Project: {}}
	return cfg, &dispatched
}

func agentSandboxCluster(t *testing.T, requests *[]string, mu *sync.Mutex) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		*requests = append(*requests, r.Method+" "+r.URL.Path)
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
			body = map[string]any{"apiVersion": "agents.x-k8s.io/v1beta1", "kind": "SandboxList", "metadata": map[string]any{}, "items": []any{}}
		default:
			w.WriteHeader(http.StatusNotFound)
			body = map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "NotFound", "code": 404}
		}
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(server.Close)
	return server
}

type recordedProber struct {
	report bootprobe.ImageReport
	probed []sandbox.ImageProbe
}

func (p *recordedProber) ProbeImage(_ context.Context, probe sandbox.ImageProbe) (bootprobe.ImageReport, error) {
	p.probed = append(p.probed, probe)
	return p.report, nil
}

func TestProbeBootRefusesARuntimeWithoutTheSandboxProbe(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (probeBootConfig).
	cfg, dispatched := probeBootConfig(t, "https://127.0.0.1:1", "public")
	cfg.Runtime = config.Runtime{Name: "tmux"}
	_, err := ProbeBoot(context.Background(), cfg, nil, quietLogger())
	if err == nil || !strings.Contains(err.Error(), `runtime "tmux"`) {
		t.Fatalf("ProbeBoot = %v, want a refusal naming runtime \"tmux\"", err)
	}
	if n := dispatched.Load(); n != 0 {
		t.Errorf("unsupported runtime sent Dispatch %d requests, want none", n)
	}
}

func TestProbeBootRefusesWhatBootRefusesOfTheFilesItNames(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (probeBootConfig).
	cfg, dispatched := probeBootConfig(t, "https://127.0.0.1:1", "public")
	cfg.OperatorTokenFile = filepath.Join(t.TempDir(), "absent")
	_, err := ProbeBoot(context.Background(), cfg, nil, quietLogger())
	if err == nil || !strings.Contains(err.Error(), "operator_token_file") {
		t.Fatalf("ProbeBoot = %v, want boot's refusal of operator_token_file", err)
	}
	if n := dispatched.Load(); n != 0 {
		t.Errorf("unreadable boot file sent Dispatch %d requests, want none", n)
	}
}

func TestProbeBootRefusesAClusterWithoutAgentSandboxBeforeAnyProbe(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (probeBootConfig).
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
	cfg, dispatched := probeBootConfig(t, apiServer.URL, "public")

	_, err := probeBoot(context.Background(), cfg, nil, quietLogger(),
		func(context.Context, *rest.Config, sandbox.Options) (imageProber, error) {
			t.Error("the probe ran on a cluster without Agent Sandbox")
			return &recordedProber{}, nil
		})

	for _, want := range []string{"sandboxes.agents.x-k8s.io", "agent-sandbox-system/agent-sandbox-controller"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("ProbeBoot = %v, want a refusal naming %s", err, want)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	for _, request := range requested {
		if !strings.HasPrefix(request, "GET ") {
			t.Errorf("the cluster check sent %s; it may only read", request)
		}
	}
	if n := dispatched.Load(); n != 0 {
		t.Errorf("probe-boot sent Dispatch %d requests, want none", n)
	}
}

func TestProbeBootRunsTheDaemonsImageProbeAfterTheClusterCheck(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (probeBootConfig).
	var mu sync.Mutex
	var requested []string
	server := agentSandboxCluster(t, &requested, &mu)
	cfg, dispatched := probeBootConfig(t, server.URL, "public")
	prober := &recordedProber{report: bootprobe.ImageReport{ModelFallback: "off"}}
	var built []sandbox.Options
	var checkedFirst, privacyReadFirst bool
	census := "GET /apis/agents.x-k8s.io/v1beta1/namespaces/" + cfg.Runtime.Kubernetes.Namespace + "/sandboxes"

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	report, err := probeBoot(ctx, cfg, nil, quietLogger(),
		func(_ context.Context, _ *rest.Config, opts sandbox.Options) (imageProber, error) {
			mu.Lock()
			checkedFirst = slices.Contains(requested, census)
			mu.Unlock()
			privacyReadFirst = dispatched.Load() > 0
			built = append(built, opts)
			return prober, nil
		})

	if err != nil {
		t.Fatalf("ProbeBoot = %v, want a pass", err)
	}
	if report.ModelFallback != "off" {
		t.Errorf("report = %+v, want the probe's", report)
	}
	if !checkedFirst {
		t.Error("the prober was built before the cluster check ran")
	}
	if !privacyReadFirst {
		t.Error("the prober was built before the daemon read project privacy")
	}
	if len(built) != 1 || len(prober.probed) != 1 {
		t.Fatalf("built %d probers and probed %d times, want 1 and 1", len(built), len(prober.probed))
	}
	budget, _ := ProbeBudget(cfg)
	if got := prober.probed[0].Budget; got != budget {
		t.Errorf("probe-boot ImageProbe.Budget = %s, want ProbeBudget(cfg) %s", got, budget)
	}
	opts := built[0]
	k := cfg.Runtime.Kubernetes
	if opts.Namespace != k.Namespace || opts.Image != k.Image || opts.DispatchURL != cfg.DispatchURL || opts.Dispatch != (sandbox.DispatchCredential{Bearer: "dispatch-test-token"}) {
		t.Errorf("built from %+v, want the Options boot reads from the configuration", opts)
	}
	if opts.Tokens != nil || opts.GitHubBundles != nil || opts.Store != nil || opts.Conns != nil || opts.StreamURL != "" {
		t.Errorf("built with supervision's options (%+v); probe-boot has none", opts)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, request := range requested {
		if !strings.HasPrefix(request, "GET ") {
			t.Errorf("probe-boot sent %s before its probe; the cluster check may only read", request)
		}
	}
}

func TestProbeBootReadsProjectPrivacyBeforeAnyProbe(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (probeBootConfig).
	for _, tc := range []struct {
		name, fixture string
		allowed       bool
	}{
		{name: "public", fixture: "public", allowed: true},
		{name: "closing", fixture: "closing"},
		{name: "private", fixture: "private"},
		{name: "unreadState", fixture: "unavailable"},
		{name: "routeNotServed", fixture: "no-route", allowed: true},
		{name: "otherNotFound", fixture: "hidden"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var requested []string
			server := agentSandboxCluster(t, &requested, &mu)
			cfg, dispatched := probeBootConfig(t, server.URL, tc.fixture)
			prober := &recordedProber{report: bootprobe.ImageReport{ModelFallback: "off"}}
			built := 0
			report, err := probeBoot(t.Context(), cfg, nil, quietLogger(),
				func(context.Context, *rest.Config, sandbox.Options) (imageProber, error) {
					built++
					return prober, nil
				})

			if tc.allowed {
				if err != nil || report.ModelFallback != "off" || built != 1 || len(prober.probed) != 1 {
					t.Errorf("ProbeBoot = %+v, %v; built %d probers, probed %d times; want the successful image probe", report, err, built, len(prober.probed))
				}
			} else {
				if err == nil {
					t.Errorf("ProbeBoot accepted %s project privacy", tc.name)
				}
				if built != 0 || len(prober.probed) != 0 {
					t.Errorf("project privacy %s built %d probers and probed %d times; want refusal before either", tc.name, built, len(prober.probed))
				}
			}
			if dispatched.Load() == 0 {
				t.Error("no project privacy read with the daemon's own credential")
			}
			mu.Lock()
			defer mu.Unlock()
			for _, want := range []string{
				"GET /apis/apiextensions.k8s.io/v1/customresourcedefinitions/sandboxes.agents.x-k8s.io",
				"GET /apis/apps/v1/namespaces/agent-sandbox-system/deployments/agent-sandbox-controller",
				"GET /apis/agents.x-k8s.io/v1beta1/namespaces/legion/sandboxes",
			} {
				if !slices.Contains(requested, want) {
					t.Errorf("cluster prerequisite %s was not checked; requests %v", want, requested)
				}
			}
			for _, request := range requested {
				if !strings.HasPrefix(request, "GET ") {
					t.Errorf("probe-boot sent %s; the injected probe needs no cluster writes", request)
				}
			}
		})
	}
}
