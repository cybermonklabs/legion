package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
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
	consumer, err := js.Consumer(ctx, "ENVOY_NOTIFICATIONS", consumernames.DaemonConsumerName(project, consumernames.DaemonWake))
	if err != nil {
		return false
	}
	info, err := consumer.Info(ctx)
	return err == nil && info.AckFloor.Stream >= sequence
}

func TestAWakeOfASessionTheDaemonDoesNotKnowWaitsForNoProjectBarrier(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	r.boot()
	holder, err := r.st.Pool().BeginTx(t.Context(), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if err := treelock.HoldExclusiveForTests(t.Context(), holder, r.cfg.Project); err != nil {
		t.Fatal(err)
	}
	sequence := r.publishEnvelope("notifications.legion.wake", map[string]any{
		"event_id": "nobodys-wake", "source": "envoy", "source_event_id": "nobodys-wake", "topic": "notifications.legion.wake", "dedupe_key": "nobodys-wake",
		"issued_at": time.Now().UnixMilli(), "payload_summary": "legion wake", "trace_id": "nobodys-wake",
		"payload": fmt.Sprintf(`{"kind":"agent_message","session":"nobody","at":%d}`, time.Now().UnixMilli()),
	})
	testwait.Eventually(t, "the acknowledgement of a wake whose session no claim holds", func() bool {
		return wakeAcked(testwait.Context(t), r.js, r.cfg.Project, sequence)
	})
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatalf("the project's barrier did not stand until the wake was acknowledged: %v", err)
	}
}
