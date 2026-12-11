package sandbox

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/metrics"
	"k8s.io/client-go/rest"
)

// Each answered attempt, including an error response, is counted separately.
func TestKubeSeriesCountsAttemptsAndInformerWatches(t *testing.T) {
	t.Parallel()
	reg := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{})
	attempts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		attempts++
		if attempts == 1 { w.WriteHeader(http.StatusConflict) }
	}))
	defer server.Close()
	for _, row := range []struct{ informer bool; path string; ctx context.Context }{
		{false, "/api/v1/namespaces/ns/secrets/one", metrics.WithKubePurpose(context.Background(), metrics.KubeCredential, metrics.KubeTriggerClock)},
		{false, "/api/v1/namespaces/ns/secrets/one", metrics.WithKubePurpose(context.Background(), metrics.KubeCredential, metrics.KubeTriggerClock)},
		{true, "/api/v1/namespaces/ns/pods?watch=true", context.Background()},
	} {
		cfg := withKubeSeries(&rest.Config{Host: server.URL}, reg, row.informer)
		transport, err := rest.TransportFor(cfg)
		if err != nil { t.Fatal(err) }
		method := http.MethodGet
		if !row.informer { method = http.MethodPut }
		req, err := http.NewRequestWithContext(row.ctx, method, server.URL+row.path, nil)
		if err != nil { t.Fatal(err) }
		res, err := transport.RoundTrip(req)
		if err != nil { t.Fatal(err) }
		_, _ = io.Copy(io.Discard, res.Body)
		res.Body.Close()
	}
	w := httptest.NewRecorder()
	reg.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for _, want := range []string{
		`legion_kube_requests_total{code="409",project="TEST",purpose="credential",resource="secrets",trigger="clock",verb="update"} 1`,
		`legion_kube_requests_total{code="200",project="TEST",purpose="credential",resource="secrets",trigger="clock",verb="update"} 1`,
		`legion_kube_requests_total{code="200",project="TEST",purpose="reconcile",resource="pods",trigger="clock",verb="watch"} 1`,
	} {
		if !strings.Contains(w.Body.String(), want) { t.Errorf("missing %s", want) }
	}
}
