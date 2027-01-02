package daemon

import (
	"context"
	"encoding/json"
	"errors"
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

func probeBootConfig(t *testing.T, server string) (config.Config, *atomic.Int32) {
	t.Helper()
	t.Setenv("LEGION_TEST_PG_DSN", "postgres://legion:legion@127.0.0.1:1/legion?sslmode=disable&connect_timeout=1")
	cfg := kubernetesConfig(t, server)
	var dispatched atomic.Int32
	dispatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		dispatched.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(dispatch.Close)
	cfg.DispatchURL, cfg.DispatchTokenBroker = dispatch.URL, true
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
	err    error
	probed []sandbox.ImageProbe
}

func (p *recordedProber) ProbeImage(_ context.Context, probe sandbox.ImageProbe) (bootprobe.ImageReport, error) {
	p.probed = append(p.probed, probe)
	return p.report, p.err
}

func (*recordedProber) ProbeInputDigest(sandbox.ImageProbe) (string, error) {
	return strings.Repeat("5", 64), nil
}

//nolint:paralleltest // it sets environment variables of the whole process (probeBootConfig).
func TestProbeBootRefusesARuntimeWithoutTheSandboxProbe(t *testing.T) {
	cfg, _ := probeBootConfig(t, "https://127.0.0.1:1")
	cfg.Runtime = config.Runtime{Name: "tmux"}
	_, err := ProbeBoot(context.Background(), cfg, nil, quietLogger())
	if err == nil || !strings.Contains(err.Error(), `runtime "tmux"`) {
		t.Fatalf("ProbeBoot = %v, want a refusal naming runtime \"tmux\"", err)
	}
}

//nolint:paralleltest // it sets environment variables of the whole process (probeBootConfig).
func TestProbeBootRefusesWhatBootRefusesOfTheFilesItNames(t *testing.T) {
	cfg, _ := probeBootConfig(t, "https://127.0.0.1:1")
	cfg.OperatorTokenFile = filepath.Join(t.TempDir(), "absent")
	_, err := ProbeBoot(context.Background(), cfg, nil, quietLogger())
	if err == nil || !strings.Contains(err.Error(), "operator_token_file") {
		t.Fatalf("ProbeBoot = %v, want boot's refusal of operator_token_file", err)
	}
}

//nolint:paralleltest // it sets environment variables of the whole process (probeBootConfig).
func TestConfigCheckAndProbeBootRefuseACallerRecordsClientTheDaemonCannotMake(t *testing.T) {
	cfg, _ := probeBootConfig(t, "https://127.0.0.1:1")
	missing := filepath.Join(t.TempDir(), "absent-kubeconfig")
	cfg.CallerRecords = &config.CallerRecordsConfig{Issuer: callerIssuer, Kubeconfig: missing}
	answers := func(cfg config.Config) map[string]error {
		_, _, checked := CheckStart(cfg, nil, "")
		stopped, stop := context.WithCancel(context.Background())
		stop()
		_, probed := probeBoot(stopped, cfg, nil, quietLogger(), func(context.Context, *rest.Config, sandbox.Options) (imageProber, error) {
			return nil, errors.New("the test runs no image probe")
		})
		return map[string]error{"legion config check": checked, "probe-boot": probed}
	}
	for what, err := range answers(cfg) {
		if err == nil || !strings.Contains(err.Error(), "caller_records") || !strings.Contains(err.Error(), missing) {
			t.Errorf("%s with a missing caller_records.kubeconfig = %v, want a refusal naming caller_records and %s", what, err, missing)
		}
	}
	cfg.CallerRecords.Kubeconfig = writeKubeconfig(t, "https://127.0.0.1:1", "test")
	for what, err := range answers(cfg) {
		if err != nil && strings.Contains(err.Error(), "caller_records") {
			t.Errorf("%s with a caller_records.kubeconfig it can read = %v, want no refusal of caller_records", what, err)
		}
	}
}

//nolint:paralleltest // it sets environment variables of the whole process (probeBootConfig).
func TestProbeBootRefusesAClusterWithoutAgentSandboxBeforeAnyProbe(t *testing.T) {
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
	cfg, dispatched := probeBootConfig(t, apiServer.URL)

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

//nolint:paralleltest // it sets environment variables of the whole process (probeBootConfig).
func TestProbeBootRunsTheDaemonsImageProbeAfterTheClusterCheck(t *testing.T) {
	var mu sync.Mutex
	var requested []string
	server := agentSandboxCluster(t, &requested, &mu)
	cfg, dispatched := probeBootConfig(t, server.URL)
	cfg.Revision = strings.Repeat("1", 40)
	cfg.SourceDigest = [32]byte{2}
	verdictPath := filepath.Join(t.TempDir(), "verdict.json")
	prober := &recordedProber{report: bootprobe.ImageReport{ModelFallback: "off"}}
	var built []sandbox.Options
	var checkedFirst bool
	census := "GET /apis/agents.x-k8s.io/v1beta1/namespaces/" + cfg.Runtime.Kubernetes.Namespace + "/sandboxes"

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	report, err := probeBoot(ctx, cfg, []string{"LEGION_BOOT_PROBE_VERDICT_OUT=" + verdictPath}, quietLogger(),
		func(_ context.Context, _ *rest.Config, opts sandbox.Options) (imageProber, error) {
			mu.Lock()
			checkedFirst = slices.Contains(requested, census)
			mu.Unlock()
			built = append(built, opts)
			return prober, nil
		})

	if err != nil {
		t.Fatalf("ProbeBoot = %v, want a pass", err)
	}
	data, err := os.ReadFile(verdictPath)
	if err != nil {
		t.Fatalf("a successful preflight did not write its boot verdict: %v", err)
	}
	var verdict struct {
		Project, Image, Revision string
		Report                   bootprobe.ImageReport
	}
	if err := json.Unmarshal(data, &verdict); err != nil {
		t.Fatal(err)
	}
	if verdict.Project != cfg.Project || verdict.Image != cfg.Runtime.Kubernetes.Image || verdict.Revision != cfg.Revision || verdict.Report != report {
		t.Fatalf("verdict did not name the exact boot or carry its report: %+v", verdict)
	}
	if report.ModelFallback != "off" {
		t.Errorf("report = %+v, want the probe's", report)
	}
	if !checkedFirst {
		t.Error("the prober was built before the cluster check ran")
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
	if opts.Namespace != k.Namespace || opts.Image != k.Image || opts.DispatchURL != cfg.DispatchURL || opts.Dispatch != (sandbox.DispatchCredential{Broker: true}) {
		t.Errorf("built from %+v, want the Options boot reads from the configuration", opts)
	}
	if opts.Tokens != nil || opts.GitHubBundles != nil || opts.Store != nil || opts.Conns != nil || opts.StreamURL != "" {
		t.Errorf("built with supervision's options (%+v); probe-boot has none", opts)
	}
	if n := dispatched.Load(); n != 0 {
		t.Errorf("probe-boot sent Dispatch %d requests, want none", n)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, request := range requested {
		if !strings.HasPrefix(request, "GET ") {
			t.Errorf("probe-boot sent %s before its probe; the cluster check may only read", request)
		}
	}
}

func TestBootProbeVerdictOnlyReplacesTheMatchingRecentProbe(t *testing.T) {
	t.Parallel()
	now := time.Now()
	key := bootProbeIdentity{
		Project: "VLX", Image: "ghcr.io/example/worker@sha256:" + strings.Repeat("a", 64),
		Revision: strings.Repeat("1", 40), ConfigSHA256: strings.Repeat("2", 64),
		ProbeSHA256: strings.Repeat("5", 64), Cluster: "https://central.example", Namespace: "legion", Contract: 396,
	}
	passed := bootprobe.ImageReport{ModelFallback: bootprobe.ModelFallbackOff, DispatchPlugin: true}
	liveFailure := errors.New("the live probe refused the worker")
	for _, tc := range []struct {
		name   string
		change func(*bootProbeVerdict)
		miss   bool
	}{
		{name: "exact verdict"},
		{name: "missing file", miss: true},
		{name: "another rendered configuration", change: func(v *bootProbeVerdict) { v.ConfigSHA256 = strings.Repeat("3", 64) }},
		{name: "another effective pod template", change: func(v *bootProbeVerdict) { v.ProbeSHA256 = strings.Repeat("6", 64) }},
		{name: "another worker digest", change: func(v *bootProbeVerdict) { v.Image = "ghcr.io/example/worker@sha256:" + strings.Repeat("b", 64) }},
		{name: "another daemon build", change: func(v *bootProbeVerdict) { v.Revision = strings.Repeat("4", 40) }},
		{name: "another cluster", change: func(v *bootProbeVerdict) { v.Cluster = "https://other.example" }},
		{name: "expired", change: func(v *bootProbeVerdict) { v.CompletedAt = now.Add(-bootProbeVerdictAge - time.Second) }},
		{name: "future", change: func(v *bootProbeVerdict) { v.CompletedAt = now.Add(time.Second) }},
		{name: "no report", change: func(v *bootProbeVerdict) { v.Report = bootprobe.ImageReport{} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "verdict.json")
			if !tc.miss {
				verdict := bootProbeVerdict{bootProbeIdentity: key, Format: 1, CompletedAt: now, Report: passed}
				if tc.change != nil {
					tc.change(&verdict)
				}
				raw, err := json.Marshal(verdict)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, raw, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			runs := 0
			var installed []bootprobe.ImageReport
			report, err := probeOrUseVerdict(path, key, now, quietLogger(), func(r bootprobe.ImageReport) {
				installed = append(installed, r)
			}, func() (bootprobe.ImageReport, error) {
				runs++
				return bootprobe.ImageReport{}, liveFailure
			})
			if !tc.miss && tc.change == nil {
				if len(installed) != 1 || installed[0] != passed {
					t.Fatalf("installed reports = %+v, want just the cached verdict %+v", installed, passed)
				}
				if err != nil || report != passed || runs != 0 {
					t.Fatalf("exact receipt: report %+v, error %v, live runs %d", report, err, runs)
				}
			} else if len(installed) != 0 {
				t.Fatalf("installed a discarded verdict: %+v", installed)
			} else if !errors.Is(err, liveFailure) || runs != 1 {
				t.Fatalf("unusable receipt must not pass without a live probe: error %v, live runs %d", err, runs)
			}
		})
	}
}

func TestBootProbeVerdictPreservesBlockWorkDispatchPlugin(t *testing.T) {
	t.Parallel()
	now := time.Now()
	key := bootProbeIdentity{
		Project: "VLX", Image: "ghcr.io/example/worker@sha256:" + strings.Repeat("a", 64),
		Revision: strings.Repeat("1", 40), ConfigSHA256: strings.Repeat("2", 64),
		ProbeSHA256: strings.Repeat("5", 64), Cluster: "https://central.example", Namespace: "legion", Contract: 396,
	}
	for _, tc := range []struct {
		name   string
		report bootprobe.ImageReport
	}{
		{name: "both dispatch flags",
			report: bootprobe.ImageReport{ModelFallback: bootprobe.ModelFallbackOff, DispatchPlugin: true, BlockWorkDispatchPlugin: true}},
		{name: "only block-work dispatch",
			report: bootprobe.ImageReport{ModelFallback: bootprobe.ModelFallbackOff, BlockWorkDispatchPlugin: true}},
		{name: "only default dispatch",
			report: bootprobe.ImageReport{ModelFallback: bootprobe.ModelFallbackOff, DispatchPlugin: true}},
		{name: "neither dispatch flag",
			report: bootprobe.ImageReport{ModelFallback: bootprobe.ModelFallbackOff}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "verdict.json")
			if err := writeProbeVerdict(path, key, tc.report, now); err != nil {
				t.Fatal(err)
			}
			got, err := readProbeVerdict(path, key, now)
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.report {
				t.Fatalf("verdict round trip: got %+v, want %+v", got, tc.report)
			}
		})
	}
}

func TestOldVerdictLackingBlockWorkDispatchPluginDefaultsToFalse(t *testing.T) {
	t.Parallel()
	now := time.Now()
	key := bootProbeIdentity{
		Project: "VLX", Image: "ghcr.io/example/worker@sha256:" + strings.Repeat("a", 64),
		Revision: strings.Repeat("1", 40), ConfigSHA256: strings.Repeat("2", 64),
		ProbeSHA256: strings.Repeat("5", 64), Cluster: "https://central.example", Namespace: "legion", Contract: 396,
	}
	raw := []byte(`{
		"Project":"VLX", "Image":"ghcr.io/example/worker@sha256:` + strings.Repeat("a", 64) + `",
		"Revision":"` + strings.Repeat("1", 40) + `", "ConfigSHA256":"` + strings.Repeat("2", 64) + `",
		"ProbeSHA256":"` + strings.Repeat("5", 64) + `", "Cluster":"https://central.example",
		"Namespace":"legion", "Contract":396, "Format":1, "CompletedAt":"` + now.Format(time.RFC3339Nano) + `",
		"Report":{"ModelFallback":"off","CapacityWaits":0,"CapacityReason":"","DispatchPlugin":true}
	}`)
	path := filepath.Join(t.TempDir(), "verdict.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := readProbeVerdict(path, key, now)
	if err != nil {
		t.Fatal(err)
	}
	if !got.DispatchPlugin {
		t.Fatal("DispatchPlugin should be true from old verdict")
	}
	if got.BlockWorkDispatchPlugin {
		t.Fatal("BlockWorkDispatchPlugin should default to false from old verdict, not guess it present")
	}
}

//nolint:paralleltest // it sets environment variables of the whole process (probeBootConfig).
func TestProbeBootWritesNoVerdictWhenTheWorkerProbeFails(t *testing.T) {
	var mu sync.Mutex
	var requested []string
	server := agentSandboxCluster(t, &requested, &mu)
	cfg, _ := probeBootConfig(t, server.URL)
	cfg.Revision = strings.Repeat("1", 40)
	cfg.SourceDigest = [32]byte{2}
	path := filepath.Join(t.TempDir(), "verdict.json")
	refusal := errors.New("the worker image did not pass")
	_, err := probeBoot(t.Context(), cfg, []string{"LEGION_BOOT_PROBE_VERDICT_OUT=" + path}, quietLogger(),
		func(context.Context, *rest.Config, sandbox.Options) (imageProber, error) {
			return &recordedProber{err: refusal}, nil
		})
	if !errors.Is(err, refusal) {
		t.Fatalf("probe = %v, want the original refusal", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("a failed worker probe left a verdict: %v", err)
	}
}
