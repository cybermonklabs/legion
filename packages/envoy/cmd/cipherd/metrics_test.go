//ci:reads packages/envoy/internal/cipher/**/*.go TestCipherImportsNothingFromInternalMetrics lists these packages and parses their Go imports
//ci:reads packages/envoy/cmd/cipher/*.go TestCipherImportsNothingFromInternalMetrics parses the command's Go imports
//ci:reads packages/envoy/cmd/cipherd/*.go TestCipherImportsNothingFromInternalMetrics parses the server's Go imports
package main

import (
	"bytes"
	"encoding/json"
	"go/parser"
	"go/token"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/machine"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// mainMetricSamples builds metrics with the constructors and wiring main uses, on one registry.
// Every family records a real sample, including answers from both the API and edge ports.
func mainMetricSamples(t *testing.T) *prometheus.Registry {
	t.Helper()
	registry := prometheus.NewRegistry()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	answers := answer.NewAnswers(registry)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /sample", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	for _, handler := range []http.Handler{answer.Middleware(mux, answers), edgeHandler(mux, answers, log)} {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/sample", nil))
	}

	kept := storetest.Open(t)
	dispatch := projectaccesstest.NewServer(t, nil, nil)
	dispatch.SetDown(true)
	access := projectaccess.New(dispatch.URL, dispatch.Account, nil)
	access.Keep(kept, log, registry)
	_, _ = access.MemberKind(t.Context(), "ada@example.com")
	_, _ = access.Access(projectaccess.OrKept(t.Context()), "EXAMPLE", "ada@example.com")
	gate := hold.New(hold.Config{Access: access, Log: log, Metrics: registry})
	if verdict := gate.Decide(t.Context(), "ada@example.com"); verdict.Kind != hold.Served {
		t.Fatalf("hold.Decide = %+v, want served from no kept answer", verdict)
	}
	machine.NewApprovalsWithoutGeneration(registry).WithLabelValues().Inc()

	cfg := config.Config{Secrets: awsSecretsConfig(t, policytest.Prefix)}
	refused := policytest.Secret("REFUSED", "ada@example.com", policy.TierAgent, "fixture")
	refused.OffKey = true
	local := memory.New(refused)
	reader := newGroupReader(cfg, "", nil)
	_, err := loadFirstPolicy(t.Context(), policyLoader(cfg, local, policy.Profiles{}, registry, reader), reader, registry, firstGroupReadsWait)
	if err != nil {
		t.Fatal(err)
	}

	service, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(service.Close)
	stand := proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{Installations: map[string]int64{"acme-org": 7}})
	service.AnswerWith(stand.Answer)
	requests := newRequestMachine(config.Config{Secrets: cfg.Secrets, AirlockTestGitHubAPIBase: service.URL()}, nil, nil, nil, nil, nil, secrets.NewRetry(registry), nil, nil)
	if _, err := requests.Minters[policy.TypeGitHubApp](t.Context(), secrets.MintRequest{
		Type: policy.TypeGitHubApp, Value: policytest.TypeValue(policy.TypeGitHubApp), GitHub: appScope("acme-org"),
	}); err != nil {
		t.Fatal(err)
	}

	keys := testnats.NewCalloutKeys(t)
	url := testnats.StartWithCallout(t, keys)
	dir := t.TempDir()
	writeSeed := func(name, seed string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(seed), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	calloutMetrics := natscallout.NewMetrics(registry)
	settings := natscallout.Settings{
		URLs: []string{url}, SeedFile: writeSeed("service.seed", keys.ServiceSeed),
		IssuerSeedFile: writeSeed("issuer.seed", keys.IssuerSeed), XKeySeedFile: writeSeed("xkey.seed", keys.XKeySeed),
	}
	callout, err := natscallout.Start(t.Context(), settings, natscallout.Deps{Log: log, Metrics: calloutMetrics})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(callout.Close)
	if err := callout.Ready(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	if conn, err := nats.Connect(url, nats.NoReconnect()); err == nil {
		conn.Close()
		t.Fatal("the auth service admitted a client with no credential")
	}
	// A second hub seals to a different curve key. Its request cannot be opened and is dropped,
	// rather than answered, so it records the fourth callout family on the same registry.
	wrongKey := keys
	wrongKey.XKeyPublic = testnats.NewCalloutKeys(t).XKeyPublic
	settings.URLs = []string{testnats.StartWithCallout(t, wrongKey)}
	dropping, err := natscallout.Start(t.Context(), settings, natscallout.Deps{Log: log, Metrics: calloutMetrics})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(dropping.Close)
	if err := dropping.Ready(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	if conn, err := nats.Connect(settings.URLs[0], nats.NoReconnect()); err == nil {
		conn.Close()
		t.Fatal("a hub admitted a client whose request the auth service could not open")
	}
	testwait.Eventually(t, "the callout's drop to be counted", func() bool {
		w := httptest.NewRecorder()
		metricsHandler(registry, &atomic.Pointer[natscallout.Service]{}).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		return strings.Contains(w.Body.String(), "broker_nats_callout_dropped_total{")
	})
	return registry
}

// metricShapes records the original families' types and each nonempty label-name set. Empty
// label values disappear when Prometheus stores a scrape. le belongs to histogram buckets,
// not to the family. New families do not change main's immutable preservation golden.
func metricShapes(text string, original map[string]bool) string {
	types := map[string]string{}
	for line := range strings.Lines(text) {
		if fields := strings.Fields(line); len(fields) == 4 && fields[0] == "#" && fields[1] == "TYPE" {
			types[fields[2]] = fields[3]
		}
	}
	labels := regexp.MustCompile(`([a-zA-Z_][a-zA-Z0-9_]*)=("(?:[^"\\]|\\.)*")`)
	shapes := map[string]bool{}
	for line := range strings.Lines(text) {
		if strings.HasPrefix(line, "#") || strings.TrimSpace(line) == "" {
			continue
		}
		name := strings.FieldsFunc(line, func(c rune) bool { return c == '{' || c == ' ' })[0]
		family := name
		if types[family] == "" {
			for _, suffix := range []string{"_bucket", "_sum", "_count"} {
				if candidate, ok := strings.CutSuffix(name, suffix); ok && types[candidate] == "histogram" {
					family = candidate
					break
				}
			}
		}
		if !original[family] {
			continue
		}
		var names []string
		for _, match := range labels.FindAllStringSubmatch(line, -1) {
			value, _ := strconv.Unquote(match[2])
			if value != "" && match[1] != "le" {
				names = append(names, match[1])
			}
		}
		slices.Sort(names)
		shapes[family+" "+types[family]+" {"+strings.Join(names, ",")+"}"] = true
	}
	var lines []string
	for shape := range shapes {
		lines = append(lines, shape)
	}
	slices.Sort(lines)
	return strings.Join(lines, "\n") + "\n"
}

func TestTheMetricsPortKeepsEverySeriesNameOfMain(t *testing.T) {
	t.Parallel()
	registry := mainMetricSamples(t)
	w := httptest.NewRecorder()
	metricsHandler(registry, &atomic.Pointer[natscallout.Service]{}).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET /metrics = %d: %s", w.Code, w.Body.String())
	}
	want, err := os.ReadFile("testdata/metric-series-main.txt")
	if err != nil {
		t.Fatal(err)
	}
	original := map[string]bool{}
	for line := range strings.Lines(string(want)) {
		if fields := strings.Fields(line); len(fields) != 0 {
			original[fields[0]] = true
		}
	}
	if got := metricShapes(w.Body.String(), original); got != string(want) {
		t.Errorf("metric families, types and nonempty label-name sets differ from main:\ngot:\n%swant:\n%s", got, want)
	}
}

func TestCipherImportsNothingFromInternalMetrics(t *testing.T) {
	t.Parallel()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	list := exec.CommandContext(testwait.Context(t), "go", "list", "-json", "./internal/cipher/...", "./cmd/cipherd", "./cmd/cipher")
	list.Dir = root
	out, err := list.Output()
	if err != nil {
		t.Fatalf("go list of Cipher packages: %v\n%s", err, out)
	}
	const forbidden = "github.com/sjawhar/envoy/internal/metrics"
	decoder := json.NewDecoder(bytes.NewReader(out))
	packages := 0
	for {
		var pkg struct {
			ImportPath, Dir                                              string
			Imports, TestImports, XTestImports                           []string
			GoFiles, CgoFiles, TestGoFiles, XTestGoFiles, IgnoredGoFiles []string
		}
		if err := decoder.Decode(&pkg); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		packages++
		imports := slices.Concat(pkg.Imports, pkg.TestImports, pkg.XTestImports)
		if slices.Contains(imports, forbidden) {
			t.Errorf("package %s imports %s", pkg.ImportPath, forbidden)
		}
		for _, name := range slices.Concat(pkg.GoFiles, pkg.CgoFiles, pkg.TestGoFiles, pkg.XTestGoFiles, pkg.IgnoredGoFiles) {
			file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(pkg.Dir, name), nil, parser.ImportsOnly)
			if err != nil {
				t.Fatal(err)
			}
			for _, imported := range file.Imports {
				if path, err := strconv.Unquote(imported.Path.Value); err == nil && path == forbidden {
					t.Errorf("package %s: %s imports %s", pkg.ImportPath, filepath.ToSlash(filepath.Join(strings.TrimPrefix(pkg.Dir, root+string(filepath.Separator)), name)), forbidden)
				}
			}
		}
	}
	if packages == 0 {
		t.Fatal("go list listed no Cipher package; this check enumerated nothing")
	}
}

type heldMetricResponse struct {
	header           http.Header
	entered, release chan struct{}
	once             sync.Once
}

func (w *heldMetricResponse) Header() http.Header { return w.header }
func (w *heldMetricResponse) WriteHeader(int)     {}
func (w *heldMetricResponse) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte("broker_test_answers_total{")) {
		w.once.Do(func() { close(w.entered) })
		<-w.release
	}
	return len(p), nil
}

func TestAStalledScrapeBlocksNoRecording(t *testing.T) {
	// Not parallel: the recording operations must each finish within the wall-clock bound of 2 s.
	registry := prometheus.NewRegistry()
	counter := prometheus.NewCounterVec(prometheus.CounterOpts{Name: "broker_test_answers_total", Help: "Answers the stalled-scrape test counts."}, []string{"outcome"})
	counter.WithLabelValues("refused").Inc()
	histogram := prometheus.NewHistogram(prometheus.HistogramOpts{Name: "broker_test_seconds", Help: "Seconds the stalled-scrape test counts.", Buckets: []float64{0.1, 1}})
	histogram.Observe(0.05)
	registry.MustRegister(counter, histogram)
	stalled := &heldMetricResponse{header: http.Header{}, entered: make(chan struct{}), release: make(chan struct{})}
	scraped := make(chan struct{})
	go func() {
		defer close(scraped)
		metricsHandler(registry, &atomic.Pointer[natscallout.Service]{}).ServeHTTP(stalled, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	}()
	t.Cleanup(func() {
		close(stalled.release)
		testwait.Receive(t, "the released scrape to return", scraped)
	})
	testwait.Receive(t, "the scrape's write to stop", stalled.entered)
	for _, row := range []struct {
		name   string
		record func()
	}{
		{"a series in the scrape", func() { counter.WithLabelValues("refused").Inc() }},
		{"a new series", func() { counter.WithLabelValues("served").Inc() }},
		{"a histogram", func() { histogram.Observe(0.5) }},
		{"registering a new family", func() {
			registry.MustRegister(prometheus.NewCounter(prometheus.CounterOpts{Name: "broker_test_late_total", Help: "A family registered while a scrape waits."}))
		}},
	} {
		done := make(chan struct{})
		go func() { defer close(done); row.record() }()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatalf("%s waited for the stalled scrape", row.name)
		}
	}
}
