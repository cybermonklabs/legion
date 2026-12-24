//go:build natslive

package catchup_test

import (
	"errors"
	"fmt"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The collector's delete marker, KV-Operation DEL with its Nats-TTL, sent conditional on the key's
// revision into a full discard-new copy of envoy_context_records' stream, on one server and on a
// three-copy stream. The test records what the server does, an acknowledged marker or a refusal,
// and holds the stream to what that answer means; it decides neither in advance.
func TestAFullBucketsDeleteMarkerOnOneServerAndOnAReplicatedBucket(t *testing.T) {
	for _, replicas := range []int{1, 3} {
		t.Run(fmt.Sprintf("replicas=%d", replicas), func(t *testing.T) {
			var uri string
			if replicas == 1 {
				_, uri = testnats.Start(t)
			} else {
				uri = testnats.StartCluster(t, replicas).URL()
			}
			conn := testnats.Connect(t, uri)
			js, err := conn.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			var config natsgo.StreamConfig
			for _, store := range catchuptest.Stores() {
				if store.Stream != nil && store.Stream.Name == catchuptest.ContextRecordsStream {
					config = *store.Stream
				}
			}
			config.MaxBytes, config.Replicas, config.Metadata = 64<<10, replicas, nil
			if _, err := js.AddStream(&config, natsgo.Context(testnats.Context(t))); err != nil {
				t.Fatal(err)
			}
			prefix := "$KV." + native.ContextRecordsBucket + "."
			stored, err := js.Publish(prefix+"kept", []byte("kept"), natsgo.Context(testnats.Context(t)))
			if err != nil {
				t.Fatal(err)
			}
			testnats.FillStream(t, js, config.Name, prefix+"fill")
			before, err := js.StreamInfo(config.Name, natsgo.Context(testnats.Context(t)))
			if err != nil {
				t.Fatal(err)
			}
			client := &bus.Client{Conn: conn}
			marker := bus.SubjectWrite{Subject: prefix + "kept", Header: map[string][]string{"KV-Operation": {"DEL"}, "Nats-TTL": {"72h"}}}
			_, outcome := client.PublishIfLastSubjectSequence(testnats.Context(t), config.Name, marker, "", stored.Sequence)
			after, err := js.StreamInfo(config.Name, natsgo.Context(testnats.Context(t)))
			if err != nil {
				t.Fatal(err)
			}
			last, err := client.LastBySubject(testnats.Context(t), config.Name, prefix+"kept")
			if err != nil {
				t.Fatal(err)
			}
			operation := natsgo.Header(last.Header).Get("KV-Operation")
			t.Logf("nats-server=%s replicas=%d bytes_before=%d bytes_after=%d limit=%d delete_error=%v last_before=%d last_after=%d key_revision=%d operation=%q",
				testnats.ServerVersion(), replicas, before.State.Bytes, after.State.Bytes, before.Config.MaxBytes, outcome, before.State.LastSeq, after.State.LastSeq, last.Sequence, operation)
			switch {
			case outcome == nil:
				if operation != "DEL" || last.Sequence <= stored.Sequence {
					t.Fatalf("acknowledged deletion left %+v", last)
				}
			case errors.Is(outcome, bus.ErrBucketFull):
				if last.Sequence != stored.Sequence || after.State.LastSeq != before.State.LastSeq || string(last.Data) != "kept" {
					t.Fatalf("refused deletion changed the stream: before %+v, after %+v, key %+v", before.State, after.State, last)
				}
			default:
				t.Fatalf("the delete marker answered neither success nor a full bucket: %v", outcome)
			}
		})
	}
}
