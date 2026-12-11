package sandbox

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/metrics"
	"k8s.io/client-go/rest"
	clientmetrics "k8s.io/client-go/tools/metrics"
)

var kubeMetricsOnce sync.Once
var unmarkedKubeRequests sync.Map

type kubeLimiterMetric struct{}

func (kubeLimiterMetric) Observe(ctx context.Context, _ string, _ url.URL, duration time.Duration) {
	if purpose, _, ok := metrics.KubePurposeOf(ctx); ok {
		metrics.From(ctx).KubeLimiterWait(string(purpose), duration)
	}
}

func releasePurpose(ctx context.Context) context.Context {
	trigger := metrics.KubeTriggerClock
	if _, current, ok := metrics.KubePurposeOf(ctx); ok && current == metrics.KubeTriggerLaunch {
		trigger = current
	}
	return metrics.WithKubePurpose(ctx, metrics.KubeRelease, trigger)
}

func reconcilePurpose(ctx context.Context) context.Context {
	if _, _, ok := metrics.KubePurposeOf(ctx); ok { return ctx }
	return metrics.WithKubePurpose(ctx, metrics.KubeReconcile, metrics.KubeTriggerClock)
}

func (r *Runtime) metricContext(ctx context.Context) context.Context {
	if r.series == nil { return ctx }
	return metrics.With(ctx, r.series)
}

func withKubeSeries(rc *rest.Config, reg *metrics.Registry, informer bool) *rest.Config {
	kubeMetricsOnce.Do(func() { clientmetrics.Register(clientmetrics.RegisterOpts{RateLimiterLatency: kubeLimiterMetric{}}) })
	cfg := rest.CopyConfig(rc)
	cfg.Wrap(func(next http.RoundTripper) http.RoundTripper {
		return kubeSeriesTransport{next: next, registry: reg, informer: informer}
	})
	return cfg
}

type kubeSeriesTransport struct {
	next http.RoundTripper
	registry *metrics.Registry
	informer bool
}

func (t kubeSeriesTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	verb, resource := kubeRequestLabels(req)
	purpose, trigger, marked := metrics.KubePurposeOf(req.Context())
	if t.informer {
		purpose, trigger, marked = metrics.KubeReconcile, metrics.KubeTriggerClock, true
		if resource == "secrets" { purpose = metrics.KubeCredential }
	}
	started := time.Now()
	response, err := t.next.RoundTrip(req)
	if !marked {
		if _, seen := unmarkedKubeRequests.LoadOrStore(verb+"/"+resource, struct{}{}); !seen {
			slog.Warn("Kubernetes request has no purpose", "verb", verb, "resource", resource)
		}
		return response, err
	}
	status := 0
	if response != nil { status = response.StatusCode }
	t.registry.KubeRequest(purpose, trigger, verb, resource, status, time.Since(started))
	return response, err
}

func kubeRequestLabels(req *http.Request) (string, string) {
	parts := strings.Split(strings.Trim(req.URL.Path, "/"), "/")
	i := 0
	if len(parts) >= 2 && parts[0] == "api" { i = 2
	} else if len(parts) >= 3 && parts[0] == "apis" { i = 3
	} else { return "get", "other" }
	if i+2 < len(parts) && parts[i] == "namespaces" { i += 2 }
	resource := "other"
	if i < len(parts) { resource = parts[i] }
	verb := "get"
	switch req.Method {
	case http.MethodGet:
		if req.URL.Query().Get("watch") == "true" || req.URL.Query().Get("watch") == "1" { verb = "watch" } else if i+1 >= len(parts) { verb = "list" }
	case http.MethodPost: verb = "create"
	case http.MethodPut: verb = "update"
	case http.MethodPatch: verb = "patch"
	case http.MethodDelete: verb = "delete"
	}
	return verb, resource
}
