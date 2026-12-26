package accesslog

import (
	"context"
	"maps"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/metrics"
)

const RequestDurationMetric = "envoy_dispatch_http_request_duration_seconds"

const OtherMethod = "other"

type Observer struct {
	histogram *metrics.Histogram
	methods   atomic.Pointer[map[string]bool]
	series    atomic.Pointer[map[seriesKey]*metrics.HistogramSeries]
	mu        sync.Mutex
}

type seriesKey struct{ method, route, code string }

func NewObserver(registry *metrics.Registry, methods []string) *Observer {
	observer := &Observer{
		histogram: registry.NewHistogram(RequestDurationMetric,
			"The server's time for each answered request, from the route taking it to the end of its last write, or to its first byte for a response that streams (an upgrade's 101, an event stream, an attachment), by method, route pattern and status class.",
			metrics.LimitBuckets),
	}
	observer.Mount(methods)
	observer.series.Store(&map[seriesKey]*metrics.HistogramSeries{})
	return observer
}

func (o *Observer) Mount(methods []string) {
	mounted := make(map[string]bool, len(methods))
	for _, method := range methods {
		mounted[method] = true
	}
	o.methods.Store(&mounted)
}

type observerKey struct{}

func WithObserver(ctx context.Context, observer *Observer) context.Context {
	return context.WithValue(ctx, observerKey{}, observer)
}

func observerOf(ctx context.Context) *Observer {
	observer, _ := ctx.Value(observerKey{}).(*Observer)
	return observer
}

func (o *Observer) observe(method, route string, status int, took time.Duration) {
	if !(*o.methods.Load())[method] {
		method = OtherMethod
	}
	key := seriesKey{method: method, route: route, code: statusClass(status)}
	series := (*o.series.Load())[key]
	if series == nil {
		series = o.made(key)
	}
	series.Observe(took.Seconds())
}

func (o *Observer) made(key seriesKey) *metrics.HistogramSeries {
	o.mu.Lock()
	defer o.mu.Unlock()
	current := *o.series.Load()
	if series := current[key]; series != nil {
		return series
	}
	series := o.histogram.Series([2]string{"method", key.method}, [2]string{"route", key.route}, [2]string{"code", key.code})
	next := make(map[seriesKey]*metrics.HistogramSeries, len(current)+1)
	maps.Copy(next, current)
	next[key] = series
	o.series.Store(&next)
	return series
}

var statusClasses = [...]string{1: "1xx", 2: "2xx", 3: "3xx", 4: "4xx", 5: "5xx"}

func statusClass(status int) string {
	if class := status / 100; class >= 1 && class < len(statusClasses) {
		return statusClasses[class]
	}
	return statusClasses[5]
}

func streams(status int, header http.Header) bool {
	if status == http.StatusSwitchingProtocols {
		return true
	}
	return headerValueIs(header, "Content-Type", "text/event-stream") ||
		headerValueIs(header, "Content-Disposition", "attachment")
}

func headerValueIs(header http.Header, name, want string) bool {
	value, _, _ := strings.Cut(header.Get(name), ";")
	return strings.EqualFold(strings.TrimSpace(value), want)
}
