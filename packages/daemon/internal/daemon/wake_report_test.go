package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/lockwaittest"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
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
	project, err := claim.ProjectToken(r.cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	role, err := claim.NewToken(project, r.key(1), claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	r.boot()
	holder, err := r.st.Pool().BeginTx(t.Context(), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if err := treelock.HoldExclusiveForTests(t.Context(), holder, r.cfg.Project); err != nil {
		t.Fatal(err)
	}
	report := func(id, payload string) uint64 {
		return r.publishEnvelope("notifications.legion.wake", map[string]any{
			"event_id": id, "source": "envoy", "source_event_id": id, "topic": "notifications.legion.wake", "dedupe_key": id,
			"issued_at": time.Now().UnixMilli(), "payload_summary": "legion wake", "payload": payload, "trace_id": id,
		})
	}
	acked := func(sequence uint64) func() bool {
		return func() bool { return wakeAcked(testwait.Context(t), r.js, r.cfg.Project, sequence) }
	}
	var pid int32
	if err := holder.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	barrierWaits := func() (waits bool) {
		if err := r.st.Pool().QueryRow(t.Context(), `select exists (select from pg_stat_activity
			where $1::int = any(pg_blocking_pids(pid)) and `+lockwaittest.WaitingOn("advisory")+`)`, pid).Scan(&waits); err != nil {
			t.Fatal(err)
		}
		return waits
	}
	at := time.Now().UnixMilli()
	testwait.Eventually(t, "the acknowledgement of a wake whose session no claim holds", acked(
		report("nobodys-wake", fmt.Sprintf(`{"kind":"agent_message","session":"nobody","at":%d}`, at))))
	roleWake := report("a-roles-wake", fmt.Sprintf(`{"kind":"role_message","role":%q,"at":%d}`, string(role), at))
	roleAcked := acked(roleWake)
	testwait.Eventually(t, "control: the role wake delivered, and a transaction that waits behind the project's barrier", func() bool {
		consumer, err := r.js.Consumer(t.Context(), "ENVOY_NOTIFICATIONS", consumernames.DaemonConsumerName(r.cfg.Project, consumernames.DaemonWake))
		return err == nil && consumer.CachedInfo().Delivered.Stream >= roleWake && barrierWaits()
	})
	if roleAcked() {
		t.Error("control: a role wake was acknowledged although the project's barrier is held, so the barrier proves nothing")
	}
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the acknowledgement of the role wake once the barrier is free", roleAcked)
}
