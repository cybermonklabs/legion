package accesslog

import (
	"context"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/metrics"
)

// RequestDurationMetric is the histogram of the server's time for each answered request, by
// method, route and status class: the series Dispatch's load test judges its routes by, and that
// production's reads of the server's latency read.
const RequestDurationMetric = "envoy_dispatch_http_request_duration_seconds"

// PrioritiesRequestDurationMetric is the same request time for priorities reads, by API version,
// read form and status class.
const PrioritiesRequestDurationMetric = "envoy_dispatch_priorities_request_duration_seconds"

// OtherMethod is the method label of a request whose method no mount of the router takes, so a
// caller that sends made-up methods cannot grow the series without bound.
const OtherMethod = "other"

// prioritiesAPI names the two versions that serve a priorities read. Zero means no form was noted.
type prioritiesAPI uint8

const (
	// PrioritiesV1 labels a priorities read served by /api/v1.
	PrioritiesV1 prioritiesAPI = iota + 1
	// PrioritiesV2 labels a priorities read served by /api/v2.
	PrioritiesV2
)

// PrioritiesForm reports whether the handler asked for a summary rather than a full read.
type PrioritiesForm bool

const (
	// PrioritiesFull labels a read of the full priorities answer.
	PrioritiesFull PrioritiesForm = false
	// PrioritiesSummary labels a read of the fault counts alone.
	PrioritiesSummary PrioritiesForm = true
)

// Label is the api label of a priorities read's series: "v1" or "v2", and "" for the zero value,
// which names no read.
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

// Label is the form label of a priorities read's series: "summary" or "full".
func (f PrioritiesForm) Label() string {
	if f == PrioritiesSummary {
		return "summary"
	}
	return "full"
}

// prioritiesLabels holds the version and form a handler chose for its priorities read.
type prioritiesLabels struct {
	api  prioritiesAPI
	form PrioritiesForm
}

// prioritiesSeriesKey selects the prebound series for a form and its response's status class.
type prioritiesSeriesKey struct {
	prioritiesLabels
	code string
}

// Observer times each request a route's line is written for into RequestDurationMetric, and a
// priorities read whose handler noted its form (NotePrioritiesForm) into
// PrioritiesRequestDurationMetric too, with the same time. The time runs from the moment the
// line's handler took the request (serveLogged) to the end of the reply's last write - the last
// Write, ReadFrom or Flush, or the WriteHeader of a reply with no body - observed once the handler
// returns, so work a handler does after its answer is written is not counted. A response that
// streams is observed at its first byte instead (the 101 of an upgrade, or the first Write,
// ReadFrom or Flush), at the moment it is sent, and not again: a hijack, a text/event-stream, or an
// attachment (Content-Disposition: attachment), which every file version and download sets
// whatever type its bytes are stored as. The response decides, not its route: one pattern answers
// a document version's JSON and a file version's bytes.
//
// Labels stay bounded: route is the mounted pattern the line names ("unmatched" and "refused"
// included), method is one the router mounts or OtherMethod, and code is the status class the
// line's status falls in (a client's close, the line's 499, is 4xx; a panic is 5xx).
type Observer struct {
	histogram  *metrics.Histogram
	priorities map[prioritiesSeriesKey]*metrics.HistogramSeries
	methods    map[string]bool
}

// NewObserver registers both request histograms on registry with metrics.LimitBuckets.
// methods are the methods the router mounts: every other is OtherMethod.
func NewObserver(registry *metrics.Registry, methods []string) *Observer {
	mounted := make(map[string]bool, len(methods))
	for _, method := range methods {
		mounted[method] = true
	}
	priorities := registry.NewHistogram(PrioritiesRequestDurationMetric,
		"The server's time for each priorities read whose form the handler chose, measured at the same boundary as the request duration, by API version, read form and status class.",
		metrics.LimitBuckets)
	series := make(map[prioritiesSeriesKey]*metrics.HistogramSeries, 2*2*9)
	for _, api := range []prioritiesAPI{PrioritiesV1, PrioritiesV2} {
		for _, form := range []PrioritiesForm{PrioritiesFull, PrioritiesSummary} {
			// net/http accepts three-digit status codes. Bind the labels once; the series
			// appears on a scrape only after the first observation.
			for status := 100; status < 1000; status += 100 {
				code := statusClass(status)
				series[prioritiesSeriesKey{prioritiesLabels{api, form}, code}] =
					priorities.Series([2]string{"api", api.Label()}, [2]string{"form", form.Label()}, [2]string{"code", code})
			}
		}
	}
	return &Observer{
		histogram: registry.NewHistogram(RequestDurationMetric,
			"The server's time for each answered request, from the route taking it to the end of its last write, or to its first byte for a response that streams (an upgrade's 101, an event stream, an attachment), by method, route pattern and status class.",
			metrics.LimitBuckets),
		priorities: series,
		methods:    mounted,
	}
}

// observerKey carries the request's Observer.
type observerKey struct{}

// Observed serves next with observer on every request's context, so each route's line under it
// (Handler, Refused) also times its request. A request no Observed handler served is timed by
// nothing, which is how this package's tests and every handler outside cmd/dispatch run.
func Observed(observer *Observer, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), observerKey{}, observer)))
	})
}

// observerOf is the Observer ctx carries, nil for none.
func observerOf(ctx context.Context) *Observer {
	observer, _ := ctx.Value(observerKey{}).(*Observer)
	return observer
}

// observe records one request and its noted priorities form, if any, with the same time and
// status class in both histograms.
func (o *Observer) observe(method, route string, status int, took time.Duration, priorities prioritiesLabels) {
	if !o.methods[method] {
		method = OtherMethod
	}
	code, seconds := statusClass(status), took.Seconds()
	o.histogram.Observe(seconds, [2]string{"method", method}, [2]string{"route", route}, [2]string{"code", code})
	if priorities.api != 0 {
		if series := o.priorities[prioritiesSeriesKey{priorities, code}]; series != nil {
			series.Observe(seconds)
		}
	}
}

// statusClass is status's class as the series labels it: "2xx" for 204. A class of a real status
// is a constant, so the per-request observation allocates no label.
func statusClass(status int) string {
	switch status / 100 {
	case 1:
		return "1xx"
	case 2:
		return "2xx"
	case 3:
		return "3xx"
	case 4:
		return "4xx"
	case 5:
		return "5xx"
	}
	return strconv.Itoa(status/100) + "xx"
}

// streams reports whether a response answered status under header streams: an upgrade's 101, an
// event stream, or an attachment.
func streams(status int, header http.Header) bool {
	if status == http.StatusSwitchingProtocols {
		return true
	}
	if media, _, err := mime.ParseMediaType(header.Get("Content-Type")); err == nil && media == "text/event-stream" {
		return true
	}
	disposition, _, _ := strings.Cut(header.Get("Content-Disposition"), ";")
	return strings.EqualFold(strings.TrimSpace(disposition), "attachment")
}
