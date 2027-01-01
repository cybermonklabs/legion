//go:build testhooks

package bus

import (
	"bytes"
	"context"
	"strconv"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

func TestAServerVersionBelow214LeavesTheStreamAsTheListenerFindsIt(t *testing.T) {
	t.Parallel()
	url, conn, js := ownServer(t)
	createThisGenerationsStream(t, js)
	older := WithConnectedVersion(func(context.Context, *nats.Conn) (string, error) { return "2.10.29", nil })
	for _, row := range []struct {
		allowed  bool
		maxBytes int64
	}{
		{allowed: true, maxBytes: keeperByteLimit},
		{allowed: false, maxBytes: 2 * keeperByteLimit},
	} {
		setStreamAllowsBatches(t, conn, row.allowed)
		_, held := heldKeeper()

		client := startOwning(t, url, older, held, WithStreamMaxBytes(row.maxBytes))

		served := requireAllowsBatches(t, conn, "a start that read the server as 2.10.29", row.allowed)
		if served.MaxBytes != row.maxBytes {
			t.Fatalf("the stream's byte limit is %d after the start, want it raised to %d", served.MaxBytes, row.maxBytes)
		}
		topic := "notifications.legion.omp.version-" + strconv.FormatBool(row.allowed)
		notice := contracts.Envelope{
			EventID:        topic,
			Source:         "agent",
			SourceEventID:  topic,
			Topic:          topic,
			DedupeKey:      "version-row:" + topic,
			IssuedAt:       contracts.NowMillis(),
			PayloadSummary: "published by a client that read the server as 2.10.29",
			TraceID:        topic,
		}
		if err := client.Publish(notice); err != nil {
			t.Fatalf("publish through the client that read the server as 2.10.29: %v", err)
		}
		stored, err := js.GetLastMsg(Stream, topic)
		if err != nil || !bytes.Contains(stored.Data, []byte(notice.PayloadSummary)) {
			t.Fatalf("the stream's last message on %s = %v, %v; want the client's publish", topic, stored, err)
		}
	}
}
