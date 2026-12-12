package main

import (
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/clock"
)

const bindingEvidenceBound = 90 * time.Second

// bindingMetricEvidence is metric-only metadata under bindEvidenceHolder.mu, beside (not inside)
// the immutable bind snapshot. The clock affects no probe deadline, monitor tick or relay state.
type bindingMetricEvidence struct {
	clock    clock.Clock
	positive time.Time
	// onSettled is an optional evidence observer, called outside the holder lock.
	// Tests use it to end a confirming wait after a proved raw unbound read.
	onSettled func(observedBindingEvidence)
}

// metricNowLocked reads the metric's monotonic clock. Callers hold h.mu.
func (h *bindEvidenceHolder) metricNowLocked() time.Time {
	if h.metric.clock == nil {
		return clock.Real().Now()
	}
	return h.metric.clock.Now()
}

// setMetricClock sets the metric-only clock before any binding publication or read.
func (h *bindEvidenceHolder) setMetricClock(clk clock.Clock) {
	h.mu.Lock()
	h.metric.clock = clk
	h.mu.Unlock()
}

func (h *bindEvidenceHolder) metricFresh() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.latest != nil && !h.metric.positive.IsZero() && h.metricNowLocked().Sub(h.metric.positive) < bindingEvidenceBound
}

// bindingMetricRead captures one read's start, generation and actual subscription before the
// native read starts. It never changes the historical bind evidence.
type bindingMetricRead struct {
	holder    *bindEvidenceHolder
	binding   *bindEvidence
	subject   string
	onSettled func(observedBindingEvidence)
	started   time.Time
}

func (h *bindEvidenceHolder) beginMetricRead(subject string) bindingMetricRead {
	if h == nil {
		return bindingMetricRead{}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return bindingMetricRead{holder: h, binding: h.latest, subject: subject, started: h.metricNowLocked(), onSettled: h.metric.onSettled}
}

// observedBindingEvidence reports a raw read completion, independently of the deliberately lossy
// probe return. The observation build alone records it; production's hook is a no-op. Generation
// is the binding generation the read began on (bindingReadGeneration), which the observation build
// alone names.
type observedBindingEvidence struct {
	Result     string    `json:"result,omitempty"`
	Error      string    `json:"error,omitempty"`
	Started    time.Time `json:"started,omitempty"`
	Subject    string    `json:"subject,omitempty"`
	Generation string    `json:"generation,omitempty"`
}

func (read bindingMetricRead) settled(info *nats.ConsumerInfo, err error, currentSubject string) {
	report := observedBindingEvidence{Started: read.started, Subject: read.subject, Generation: bindingReadGeneration(read.binding)}
	switch {
	case err != nil:
		report.Result = "failed"
	case info == nil || !info.PushBound || info.Config.DeliverSubject != read.subject:
		report.Result = "unbound"
	default:
		report.Result = "stale"
		h := read.holder
		if h != nil {
			h.mu.Lock()
			if read.binding != nil && h.latest == read.binding && read.subject == currentSubject && read.subject == read.binding.deliverSubject {
				if read.started.After(h.metric.positive) {
					h.metric.positive = read.started
				}
				report.Result = "positive"
			}
			h.mu.Unlock()
		}
	}
	observeBindingReadSettled(report, err)
	if read.onSettled != nil {
		if err != nil {
			report.Error = err.Error()
		}
		read.onSettled(report)
	}
}
