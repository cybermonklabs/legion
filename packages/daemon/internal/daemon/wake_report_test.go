package daemon

import (
	"context"
	"encoding/json"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/intake"
)

// storedWakeReport is a listener's wake report as the notification stream holds it on
// notifications.legion.wake (packages/envoy/cmd/listener's wakeReport): its kind, the role or the
// session it wakes, and whether the listener stored the role message's copy before it reported.
type storedWakeReport struct {
	Kind    string `json:"kind"`
	Role    string `json:"role"`
	Session string `json:"session"`
	Kept    bool   `json:"kept"`
}

// decodeWakeReport is the wake report that data, a stored envelope of the listener's, carries in
// its payload, and whether it decodes as one.
func decodeWakeReport(data []byte) (storedWakeReport, bool) {
	var envelope struct {
		Payload string `json:"payload"`
	}
	var report storedWakeReport
	if json.Unmarshal(data, &envelope) != nil || json.Unmarshal([]byte(envelope.Payload), &report) != nil {
		return storedWakeReport{}, false
	}
	return report, true
}

// wakeAcked reports whether project's daemon has acknowledged every message of the notification
// stream up to sequence on its wake consumer (intake.WakeConsumerName): whether it has taken the
// wake report stored there, so a test can judge what the daemon did with it.
func wakeAcked(ctx context.Context, js jetstream.JetStream, project string, sequence uint64) bool {
	consumer, err := js.Consumer(ctx, "ENVOY_NOTIFICATIONS", intake.WakeConsumerName(project))
	if err != nil {
		return false
	}
	info, err := consumer.Info(ctx)
	return err == nil && info.AckFloor.Stream >= sequence
}
