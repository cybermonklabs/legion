//go:build legion_stagefault

package intake

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/stagefault"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// Not parallel: the staging daemon has one active fault file.
func TestBacklogDeliveryTracesTheOriginalAndReplayedStreamMessage(t *testing.T) {
	const key = "CAPTURE-3"
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := testJetStream(t)
	var envelope envoyEnvelope
	if err := json.Unmarshal(capturedIssueUpdatedEnvelope(t), &envelope); err != nil {
		t.Fatal(err)
	}
	var event struct {
		ID      int64          `json:"id"`
		Seq     int64          `json:"seq"`
		Payload map[string]any `json:"payload"`
	}
	payload := map[string]json.RawMessage{}
	if err := json.Unmarshal([]byte(envelope.Payload), &payload); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(envelope.Payload), &event); err != nil {
		t.Fatal(err)
	}
	event.Payload["changed"], event.Payload["status"] = []string{"status"}, "backlog"
	var err error
	payload["payload"], err = json.Marshal(event.Payload)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	envelope.Payload = string(stored)
	message, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	logs := &lockedBuffer{}
	t.Cleanup(func() {
		if t.Failed() {
			t.Log(logs.String())
		}
	})
	spec := consumerSpec(logs)
	spec.ReadDispatchEvent = func(_ context.Context, issue string, id int64) (json.RawMessage, bool, error) {
		return stored, issue == key && id == event.ID, nil
	}
	applyPool := testpg.ForProject(pool)
	apply := writeHandler("apply the original", nil)
	spec.HandoffIssue = func(ctx context.Context, hint IssueHint, complete func(error)) bool {
		fact, _, err := DecodeDispatchEvent(spec.Project, hint.Issue, stored)
		if err == nil {
			_, err = ApplyFact(ctx, applyPool, "dispatch", DispatchEventID(hint.Event), fact, apply)
		}
		complete(err)
		return true
	}
	file := filepath.Join(t.TempDir(), "faults.json")
	if err := os.WriteFile(file, []byte(`{"backlog_freeze":{"issue":"CAPTURE-3","dispatch_seq":2}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	stagefault.SetActive(stagefault.New(file, spec.Logger))
	t.Cleanup(func() { stagefault.SetActive(nil) })
	defer startConsume(t, js, spec, pool)()
	dispatch := dispatchConsumerName(spec.Project)
	first := publish(t, js, envelope.Topic, message)
	assertAcknowledgedThrough(t, stream, dispatch, first)
	replayed := publish(t, js, envelope.Topic, message)
	assertAcknowledgedThrough(t, stream, dispatch, replayed)
	if first.Sequence == replayed.Sequence || writeCount(t, pool) != 1 {
		t.Fatalf("expected original and replay at different stream positions, with one effect: %+v and %+v", first, replayed)
	}
	for _, seq := range []uint64{first.Sequence, replayed.Sequence} {
		requireLogLine(t, logs, "stagefault: backlog delivery", "issue="+key, "dispatch_seq=2", "event_id=dispatch-15",
			"consumer="+dispatch, "stream_seq="+strconv.FormatUint(seq, 10), "deliveries=1")
	}
}
