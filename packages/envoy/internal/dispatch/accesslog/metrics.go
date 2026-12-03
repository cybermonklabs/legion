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

// OtherMethod is the method label of a request whose method no mount of the router takes, so a
// caller that sends made-up methods cannot grow the series without bound.
const OtherMethod = "other"

// Observer times each request a route's line is written for into RequestDurationMetric. The
// time runs from the moment the line's handler took the request (serveLogged) to the end of the
// reply's last write - the last Write, ReadFrom or Flush, or the WriteHeader of a reply with no
// body - observed once the handler returns, so work a handler does after its answer is written
// is not counted. A response that streams is observed at its first byte instead (the 101 of an
// upgrade, or the first Write, ReadFrom or Flush), at the moment it is sent, and not again: a
// hijack, a text/event-stream, or an attachment (Content-Disposition: attachment), which every
// file version and download sets whatever type its bytes are stored as. The response decides,
// not its route: one pattern answers a document version's JSON and a file version's bytes.
//
// Labels stay bounded: route is the mounted pattern the line names ("unmatched" and "refused"
// included), method is one the router mounts or OtherMethod, and code is the status class the
// line's status falls in (a client's close, the line's 499, is 4xx; a panic is 5xx).
type Observer struct {
	histogram *metrics.Histogram
	methods   map[string]bool
}

// NewObserver registers RequestDurationMetric on registry, with metrics.LimitBuckets, and
// answers its observer. methods are the methods the router mounts: every other is OtherMethod.
func NewObserver(registry *metrics.Registry, methods []string) *Observer {
	mounted := make(map[string]bool, len(methods))
	for _, method := range methods {
		mounted[method] = true
	}
	return &Observer{
		histogram: registry.NewHistogram(RequestDurationMetric,
			"The server's time for each answered request, from the route taking it to the end of its last write, or to its first byte for a response that streams (an upgrade's 101, an event stream, an attachment), by method, route pattern and status class.",
			metrics.LimitBuckets),
		methods: mounted,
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

// observe records one request of method, under route, answered status, that took took.
func (o *Observer) observe(method, route string, status int, took time.Duration) {
	if !o.methods[method] {
		method = OtherMethod
	}
	o.histogram.Observe(took.Seconds(), [2]string{"method", method}, [2]string{"route", route}, [2]string{"code", statusClass(status)})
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
