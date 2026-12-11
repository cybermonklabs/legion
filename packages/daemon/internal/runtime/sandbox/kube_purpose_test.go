package sandbox

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/metrics"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/rest"
)

type kubeContextRecord struct {
	mu sync.Mutex
	unmarked []string
}

type kubeContextTransport struct {
	next http.RoundTripper
	record *kubeContextRecord
}

func (t kubeContextTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	p, trigger, ok := metrics.KubePurposeOf(req.Context())
	validPurpose := p == metrics.KubeLaunch || p == metrics.KubeRelease || p == metrics.KubeReconcile ||
		p == metrics.KubeCredential || p == metrics.KubeHello || p == metrics.KubeProbe
	validTrigger := trigger == metrics.KubeTriggerLaunch || trigger == metrics.KubeTriggerPodChange || trigger == metrics.KubeTriggerClock
	if !ok || !validPurpose || !validTrigger {
		t.record.mu.Lock()
		t.record.unmarked = append(t.record.unmarked, req.Method+" "+req.URL.RequestURI())
		t.record.mu.Unlock()
	}
	return t.next.RoundTrip(req)
}

// A request with no purpose is absent from the series, so the recorder-to-counter
// comparison catches an unmarked request even when every other request is valid.
func TestEveryKubeRequestCarriesPurposeAndTrigger(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withoutController())
	handler := &kubeHTTPRig{g: g}
	server := httptest.NewServer(handler)
	reg := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{})
	ctx, cancel := context.WithCancel(metrics.With(g.ctx, reg))
	t.Cleanup(func() { cancel(); server.Close() })
	record := &kubeContextRecord{}
	rc := &rest.Config{Host: server.URL, WrapTransport: func(next http.RoundTripper) http.RoundTripper {
		return kubeContextTransport{next: next, record: record}
	}}
	clients, err := clientsWithMetrics(rc, reg)
	if err != nil { t.Fatal(err) }
	r, err := configure(g.opts)
	if err != nil { t.Fatal(err) }
	opened := g.openedWatches()
	if err := r.start(ctx, clients); err != nil { t.Fatal(err) }
	g.awaitWatches(opened)
	g.r = r
	go g.control()
	loc := g.spawn(rootSpec(t))
	secretName := roleSecretName(loc.Sandbox.Name, claim.RoleArchitect)
	secret := g.secret(secretName)
	hello := shimwire.LauncherHello{Token: string(secret.Data[LauncherTokenFile]), Sandbox: loc.Sandbox.Name,
		Role: string(claim.RoleArchitect), PodUID: loc.Sandbox.PodUID, LauncherID: "metrics-hello"}
	r.launcherAuth.forget(secretName)
	if accepted, _, why := r.LauncherResolver()(hello); accepted == nil { t.Fatalf("hello refused: %s", why) }
	editSecret(g, secretName, func(s *corev1.Secret) { s.Data[GitHubHostsKey("sjawhar")] = []byte(ghconfig.Hosts("ghs_stale_lease")) })
	handler.mu.Lock()
	handler.conflictSecret = true
	handler.mu.Unlock()
	r.refreshGitHubCredentials(ctx)
	if _, err := r.Probe(ctx, loc); err != nil { t.Fatalf("probe: %v", err) }
	// CheckInstalled uses a separate boot client, so its missing fixture is expected.
	_ = CheckInstalled(ctx, rc, InstallRef{CRD: "sandboxes.agents.x-k8s.io", ControllerNamespace: "legion", ControllerName: "controller"})
	if _, err := r.ReleaseIssue(ctx, testTree, testTree, authorized, nil); err != nil { t.Fatalf("release: %v", err) }
	cancel()
	server.Close()
	handler.mu.Lock()
	requests := append([]string(nil), handler.requests...)
	conflictRemaining := handler.conflictSecret
	handler.mu.Unlock()
	if conflictRemaining { t.Fatal("credential walk did not attempt the conflicting Secret update") }
	record.mu.Lock()
	unmarked := append([]string(nil), record.unmarked...)
	record.mu.Unlock()
	if len(unmarked) != 0 { t.Errorf("requests without a valid purpose and trigger: %v", unmarked) }
	response := httptest.NewRecorder()
	reg.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := response.Body.String()
	for _, fragment := range []string{
		`purpose="launch"`, `purpose="release"`, `purpose="credential"`, `purpose="hello"`, `purpose="probe"`,
		`purpose="reconcile"`, `verb="watch"`, `code="409"`, `trigger="clock"`, `trigger="launch"`,
	} {
		if !strings.Contains(body, fragment) { t.Errorf("missing %s from Kubernetes attempt series", fragment) }
	}
	total := 0
	for _, line := range strings.Split(body, "\n") {
		if !strings.HasPrefix(line, "legion_kube_requests_total{") { continue }
		fields := strings.Fields(line)
		if len(fields) != 2 { t.Fatalf("malformed metric %q", line) }
		n, err := strconv.Atoi(fields[1])
		if err != nil { t.Fatal(err) }
		total += n
	}
	if total != len(requests) { t.Errorf("recorded %d HTTP requests but counted %d attempts: %v", len(requests), total, requests) }
}
