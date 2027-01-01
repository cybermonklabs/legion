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

// RequestDurationMetric is the histogram of the server's time for each answered request, by
// method, route and status class: the series Dispatch's load test judges its routes by, and that
// production's reads of the server's latency read.
const RequestDurationMetric = "envoy_dispatch_http_request_duration_seconds"

// OverloadRefusalsMetric counts the answers that refused work to stay within a limit, by the method,
// route and status class of RequestDurationMetric and by the refusal's code.
const OverloadRefusalsMetric = "envoy_dispatch_overload_refusals_total"

// PrioritiesRequestDurationMetric records request duration by priorities form.
const PrioritiesRequestDurationMetric = "envoy_dispatch_priorities_request_duration_seconds"

type prioritiesAPI uint8

const (
	// PrioritiesV1 is the v1 priorities read.
	PrioritiesV1 prioritiesAPI = iota + 1
	// PrioritiesV2 is the v2 priorities read.
	PrioritiesV2
)

// PrioritiesForm is the answer form the priorities handler chose.
type PrioritiesForm bool

const (
	// PrioritiesFull is the full priorities answer.
	PrioritiesFull PrioritiesForm = false
	// PrioritiesSummary is the summary priorities answer.
	PrioritiesSummary PrioritiesForm = true
)

// Label is the API version's metric label, or empty for an unnoted read.
func (a prioritiesAPI) Label() string {
	switch a {
	case PrioritiesV1:
		return "v1"
	case PrioritiesV2:
		return "v2"
	default:
		return ""
	}
}

// Label is the answer form's metric label.
func (f PrioritiesForm) Label() string {
	if f == PrioritiesSummary {
		return "summary"
	}
	return "full"
}

type prioritiesLabels struct {
	api  prioritiesAPI
	form PrioritiesForm
}

type prioritiesSeriesKey struct {
	prioritiesLabels
	code string
}

// OtherMethod is the method label of a request whose method no mount of the router takes, so a
// caller that sends made-up methods cannot grow the series without bound.
const OtherMethod = "other"

// Observer times each request a route's line is written for into RequestDurationMetric. The
// time runs from the moment the line's handler took the request (serveLogged) to the end of the
// reply's last write - the last Write, ReadFrom or Flush, or the WriteHeader of a reply with no
// body - observed once the handler returns, so work a handler does after its answer is written
// is not counted. A response that streams is timed to its first byte instead (the 101 of an
// upgrade, or the first Write, ReadFrom or Flush): a hijack, a text/event-stream, or an attachment
// (Content-Disposition: attachment), which every file version and download sets whatever type its
// bytes are stored as. A hijack and an event stream, which hold their connection for as long as
// their reader stays, are observed at that byte, as it is sent, and not again; an attachment is
// observed once its handler returns, so one whose handler aborts after its first byte (a store
// that fails mid-stream) is observed as a 5xx. The response decides, not its route: one pattern
// answers a document version's JSON and a file version's bytes.
//
// Labels stay bounded: route is the mounted pattern the line names ("unmatched", "refused" and the
// router's "/assets/" included), method is one the router mounts or OtherMethod, and code is the
// class of the line's status, 1xx to 5xx (a client's close, the line's 499, is 4xx; a panic is 5xx,
// unless the response is a hijack, or streams and was observed at its first byte, which keeps the
// class it had then).
//
// A request whose series exists takes no lock and allocates nothing: it reads the series from a
// snapshot of every series made so far. The first request of a method, route and status class
// makes its series under mu and stores a new snapshot that holds it.
type Observer struct {
	histogram           *metrics.Histogram
	refusals            *metrics.Counter
	prioritiesHistogram *metrics.Histogram
	priorities          atomic.Pointer[map[prioritiesSeriesKey]*metrics.HistogramSeries]
	methods             atomic.Pointer[map[string]bool]
	series              atomic.Pointer[map[seriesKey]*metrics.HistogramSeries]
	mu                  sync.Mutex
}

type seriesKey struct{ method, route, code string }

// NewObserver registers RequestDurationMetric on registry, with metrics.LimitBuckets, and
// answers its observer. methods are the methods the router mounts (Mount).
func NewObserver(registry *metrics.Registry, methods []string) *Observer {
	observer := &Observer{
		histogram: registry.NewHistogram(RequestDurationMetric,
			"The server's time for each answered request, from the route taking it to the end of its last write, or to its first byte for a response that streams (an upgrade's 101, an event stream, an attachment), by method, route pattern and status class.",
			metrics.LimitBuckets),
		refusals: registry.NewCounter(OverloadRefusalsMetric,
			"Answers in which the server refused work to stay within a limit, once for each answer, by method, route pattern and status class as in "+RequestDurationMetric+", and by the refusal's error code."),
	}
	observer.prioritiesHistogram = registry.NewHistogram(PrioritiesRequestDurationMetric,
		"The server's time for each priorities read whose form the handler chose, from the route taking it to the end of its last write, by API version, read form and status class.",
		metrics.LimitBuckets)
	observer.priorities.Store(&map[prioritiesSeriesKey]*metrics.HistogramSeries{})
	observer.Mount(methods)
	observer.series.Store(&map[seriesKey]*metrics.HistogramSeries{})
	return observer
}

// Mount sets the methods the router mounts: a request of every other method is timed under
// OtherMethod. A server that listens before its router is built, as cmd/dispatch's step-on server
// does while its readiness gate is shut, makes its observer with no methods and mounts them before
// the gate hands a request to a route. Mount may run concurrently with observations; each
// observation uses one complete method-set snapshot.
func (o *Observer) Mount(methods []string) {
	mounted := make(map[string]bool, len(methods))
	for _, method := range methods {
		mounted[method] = true
	}
	o.methods.Store(&mounted)
}

type observerKey struct{}

// WithObserver is ctx carrying observer, so each route's line (HandlerOn, Refused) of a request
// whose context is built on it also times that request. A server sets it once, as the base
// context every request's context is built on (cmd/dispatch's newHTTPServer), so a request costs
// nothing to carry it. A request whose context carries none is timed by nothing, which is how
// this package's tests and every handler outside cmd/dispatch run.
func WithObserver(ctx context.Context, observer *Observer) context.Context {
	return context.WithValue(ctx, observerKey{}, observer)
}

func observerOf(ctx context.Context) *Observer {
	observer, _ := ctx.Value(observerKey{}).(*Observer)
	return observer
}

func (o *Observer) observe(method, route string, status int, took time.Duration) {
	key := seriesKey{method: o.methodLabel(method), route: route, code: statusClass(status)}
	series := (*o.series.Load())[key]
	if series == nil {
		series = o.made(key)
	}
	series.Observe(took.Seconds())
}

func (o *Observer) refused(method, route string, status int, code string) {
	o.refusals.Inc([2]string{"method", o.methodLabel(method)}, [2]string{"route", route},
		[2]string{"code", statusClass(status)}, [2]string{"error", code})
}

func (o *Observer) methodLabel(method string) string {
	if !(*o.methods.Load())[method] {
		return OtherMethod
	}
	return method
}

func (o *Observer) observePriorities(status int, took time.Duration, labels prioritiesLabels) {
	if labels.api == 0 {
		return
	}
	key := prioritiesSeriesKey{labels, statusClass(status)}
	series := (*o.priorities.Load())[key]
	if series == nil {
		series = o.madePriorities(key)
	}
	series.Observe(took.Seconds())
}

func (o *Observer) madePriorities(key prioritiesSeriesKey) *metrics.HistogramSeries {
	o.mu.Lock()
	defer o.mu.Unlock()
	current := *o.priorities.Load()
	if series := current[key]; series != nil {
		return series
	}
	series := o.prioritiesHistogram.Series([2]string{"api", key.api.Label()}, [2]string{"form", key.form.Label()}, [2]string{"code", key.code})
	next := make(map[prioritiesSeriesKey]*metrics.HistogramSeries, len(current)+1)
	maps.Copy(next, current)
	next[key] = series
	o.priorities.Store(&next)
	return series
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

func lastsLong(status int, header http.Header) bool {
	return status == http.StatusSwitchingProtocols || headerValueIs(header, "Content-Type", "text/event-stream")
}

func headerValueIs(header http.Header, name, want string) bool {
	value, _, _ := strings.Cut(header.Get(name), ";")
	return strings.EqualFold(strings.TrimSpace(value), want)
}
