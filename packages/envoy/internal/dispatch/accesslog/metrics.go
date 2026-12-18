package accesslog

import (
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/metrics"
)

// PrioritiesRequestDurationMetric is the histogram of the server's time for each priorities read
// whose handler noted its form (NotePrioritiesForm), by API version, read form and status class.
const PrioritiesRequestDurationMetric = "envoy_dispatch_priorities_request_duration_seconds"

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

// Observer times each priorities read whose handler noted its form (NotePrioritiesForm) into
// PrioritiesRequestDurationMetric. The time runs from the moment the line's handler took the
// request (serveLogged) to the end of the reply's last write after that note - the last Write,
// ReadFrom or Flush, or the WriteHeader of a reply with no body - observed once the handler
// returns, so work a handler does after its answer is written is not counted. A write before the
// note is not timed, so a route that notes no form reads no clock as it writes; a handler that
// wrote nothing after its note is observed at its return. A read that fails is observed under the
// form it noted.
//
// Labels stay bounded: api and form are the ones the handler noted, and code is the status class
// the line's status falls in (a client's close, the line's 499, is 4xx; a panic is 5xx).
type Observer struct {
	priorities *metrics.Histogram
}

// NewObserver registers PrioritiesRequestDurationMetric on registry, with metrics.LimitBuckets,
// and answers its observer.
func NewObserver(registry *metrics.Registry) *Observer {
	return &Observer{
		priorities: registry.NewHistogram(PrioritiesRequestDurationMetric,
			"The server's time for each priorities read whose form the handler chose, from the route taking it to the end of its last write, by API version, read form and status class.",
			metrics.LimitBuckets),
	}
}

// observe records one request answered status, that took took, under the priorities form its
// handler noted; a request that noted none is not observed.
func (o *Observer) observe(status int, took time.Duration, priorities prioritiesLabels) {
	if priorities.api == 0 {
		return
	}
	o.priorities.Observe(took.Seconds(),
		[2]string{"api", priorities.api.Label()}, [2]string{"form", priorities.form.Label()}, [2]string{"code", statusClass(status)})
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
