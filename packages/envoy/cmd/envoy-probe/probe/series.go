package probe

import (
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/metrics"
)

// The series the probe serves on /metrics, each by path (pathLabel) and, for the sends, by result
// (resultLabel). Every series of the fixed lists is written from the probe's start, at 0, so the
// overdue counter is an increase from its first overdue message on and the rules read a path that
// never sent as 0 rather than as absent.
const (
	// LastSendMetric is the probe-clock time of the path's last send the listener accepted, in
	// Unix seconds, 0 before the first.
	LastSendMetric = "envoy_probe_last_send_timestamp_seconds"
	// OldestUnreceivedMetric is the send time of the path's oldest accepted message with no
	// receipt, in Unix seconds, 0 when every accepted message has its receipt.
	OldestUnreceivedMetric = "envoy_probe_oldest_unreceived_send_timestamp_seconds"
	// OverdueTotalMetric counts each of the path's accepted messages once, when it has had no
	// receipt for the receipt bound after its send, on the probe's clock. A late receipt does not
	// take the count back.
	OverdueTotalMetric = "envoy_probe_overdue_messages_total"
	// OverdueMetric is how many of the path's accepted messages are overdue now: a late receipt
	// lowers it.
	OverdueMetric = "envoy_probe_overdue_messages"
	// SendToReceiptMetric is the time from each accepted message's send to its receipt on the
	// probe's clock, beside its maximum gauge SendToReceiptMetric + "_max".
	SendToReceiptMetric = "envoy_probe_send_to_receipt_seconds"
	// SendsMetric counts each send by its path and what the listener answered (results).
	SendsMetric = "envoy_probe_sends_total"
	// DuplicatesMetric counts each copy of a message the probe had already received.
	DuplicatesMetric = "envoy_probe_duplicate_receipts_total"
)

// The probe's two paths, as its series' path label and its standard output name them: a direct
// message to its own session, and a role message to its own role.
const (
	PathDirect = "direct"
	PathRole   = "role"
)

// paths is the path label's fixed list, indexed as the probe indexes its paths (direct, role).
var paths = [...]string{PathDirect, PathRole}

// The results of a send, SendsMetric's result label: the listener answered it with success
// (2xx), refused it (4xx), or the send failed (a 5xx, or no answer at all).
const (
	ResultAccepted = "accepted"
	ResultRefused  = "refused"
	ResultFailed   = "failed"
)

var (
	pathLabel   = metrics.Label{Name: "path", Values: paths[:]}
	resultLabel = metrics.Label{Name: "result", Values: []string{ResultAccepted, ResultRefused, ResultFailed}}
)

// receiptBuckets are the send-to-receipt histogram's bounds, in seconds: tight below a second,
// where a healthy receipt lands, and on each side of the default receipt bound of 60 s, so a
// receipt at 58 s and one at 62 s fall in different buckets.
var receiptBuckets = []float64{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 15, 30, 45, 60, 90, 120, 300, 600}

// series is the probe's served series.
type series struct {
	lastSend         *metrics.FixedGauge
	oldestUnreceived *metrics.FixedGauge
	overdueTotal     *metrics.FixedCounter
	overdue          *metrics.FixedGauge
	sendToReceipt    *metrics.FixedHistogram
	sends            *metrics.FixedCounter
	duplicates       *metrics.FixedCounter
}

// newSeries registers the probe's series on registry, the histogram's maximum gauge over a window
// on clk, the probe's clock.
func newSeries(registry *metrics.Registry, clk clock.Clock) *series {
	return &series{
		lastSend: registry.NewFixedGauge(LastSendMetric,
			"The probe-clock time of the path's last send the listener accepted, in Unix seconds", pathLabel),
		oldestUnreceived: registry.NewFixedGauge(OldestUnreceivedMetric,
			"The send time of the path's oldest accepted message with no receipt, in Unix seconds, 0 for none", pathLabel),
		overdueTotal: registry.NewFixedCounter(OverdueTotalMetric,
			"The path's accepted messages with no receipt the receipt bound after their send, on the probe's clock, each counted once", pathLabel),
		overdue: registry.NewFixedGauge(OverdueMetric,
			"The path's accepted messages overdue now", pathLabel),
		sendToReceipt: registry.NewFixedHistogramWithMax(SendToReceiptMetric,
			"The time from an accepted message's send to its receipt, on the probe's clock", receiptBuckets, clk, pathLabel),
		sends: registry.NewFixedCounter(SendsMetric,
			"The probe's sends, by path and by what the listener answered", pathLabel, resultLabel),
		duplicates: registry.NewFixedCounter(DuplicatesMetric,
			"Copies of a message the probe had already received", pathLabel),
	}
}
