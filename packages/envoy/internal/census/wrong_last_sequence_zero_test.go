package census

import (
	"errors"
	"fmt"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestWrongLastSequenceZeroAnswersUnavailable(t *testing.T) {
	t.Parallel()
	t.Run("A7", func(t *testing.T) {
		url, expected := serverRefusingAtZero(t, "$KV."+bus.KnownSessionBucket+"."+clockKey)
		conn := bustest.Fixture(bustest.HeldClient(t, url).Connection())
		js, err := conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatal(err)
		}
		kv, err := bus.EnsureKeyValue(t.Context(), conn, js, &natsgo.KeyValueConfig{Bucket: bus.KnownSessionBucket, History: 1})
		if err != nil {
			t.Fatalf("open the known-session bucket: %v", err)
		}
		store := &knownBucketStore{bucket: func() (bus.KeyValue, bool) { return kv, true }}
		ctx := testwait.Context(t)
		empty, err := store.readClock(ctx)
		if err != nil || empty.Revision != 0 {
			t.Fatalf("an empty bucket's clock: %+v, %v", empty, err)
		}
		written, err := store.writeClock(ctx, empty.Revision, clockRecord{Version: 1, Owner: token("a")})
		if errors.Is(err, errFenced) || !errors.Is(err, bus.ErrUnreadableSubject) {
			t.Fatalf("the clock write refused at sequence 0 answered %+v, %v; want the bucket unavailable (bus.ErrUnreadableSubject), not ownership lost", written, err)
		}
		if header := testwait.Receive(t, "the clock write the server refused", expected); header != "0" {
			t.Fatalf("the clock write expected the subject's last sequence %q, want 0", header)
		}
	})
}

func serverRefusingAtZero(t *testing.T, subject string) (string, <-chan string) {
	t.Helper()
	const refused = "refused.write"
	_, url := testnats.StartConfig(t, fmt.Sprintf("mappings: {%q: %q}\n", subject, refused), []string{"-js"}, true)
	conn := testnats.Connect(t, url)
	expected := make(chan string, 1)
	if _, err := conn.Subscribe(refused, func(msg *natsgo.Msg) {
		select {
		case expected <- msg.Header.Get(natsgo.ExpectedLastSubjSeqHdr):
		default:
		}
		_ = msg.Respond([]byte(`{"error":{"code":400,"err_code":10071,"description":"wrong last sequence: 0"}}`))
	}); err != nil {
		t.Fatalf("answer the writes to %s: %v", subject, err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("answer the writes to %s: %v", subject, err)
	}
	return url, expected
}
