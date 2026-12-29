package daemon

import (
	"context"
	"encoding/json"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
)

type storedWakeReport struct {
	Kind    string `json:"kind"`
	Role    string `json:"role"`
	Session string `json:"session"`
	Kept    bool   `json:"kept"`
}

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

func wakeAcked(ctx context.Context, js jetstream.JetStream, project string, sequence uint64) bool {
	consumer, err := js.Consumer(ctx, "ENVOY_NOTIFICATIONS", intake.WakeConsumerName(project))
	if err != nil {
		return false
	}
	info, err := consumer.Info(ctx)
	return err == nil && info.AckFloor.Stream >= sequence
}
