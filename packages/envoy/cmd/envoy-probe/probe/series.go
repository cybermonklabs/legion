package probe

import (
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	LastSendMetric         = "envoy_probe_last_send_timestamp_seconds"
	OldestUnreceivedMetric = "envoy_probe_oldest_unreceived_send_timestamp_seconds"
	OverdueTotalMetric     = "envoy_probe_overdue_messages_total"
	OverdueMetric          = "envoy_probe_overdue_messages"
	SendToReceiptMetric    = "envoy_probe_send_to_receipt_seconds"
	SendsMetric            = "envoy_probe_sends_total"
	DuplicatesMetric       = "envoy_probe_duplicate_receipts_total"
)

const (
	PathDirect = "direct"
	PathRole   = "role"
)

var paths = [...]string{PathDirect, PathRole}

const (
	ResultAccepted = "accepted"
	ResultRefused  = "refused"
	ResultFailed   = "failed"
)

var (
	pathLabel   = metrics.Label{Name: "path", Values: paths[:]}
	resultLabel = metrics.Label{Name: "result", Values: []string{ResultAccepted, ResultRefused, ResultFailed}}
)

var receiptBuckets = []float64{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 15, 30, 45, 60, 90, 120, 300, 600}

type series struct {
	lastSend         *metrics.FixedGauge
	oldestUnreceived *metrics.FixedGauge
	overdueTotal     *metrics.FixedCounter
	overdue          *metrics.FixedGauge
	sendToReceipt    *metrics.FixedHistogram
	sends            *metrics.FixedCounter
	duplicates       *metrics.FixedCounter
}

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
