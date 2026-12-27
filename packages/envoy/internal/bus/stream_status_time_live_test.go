//go:build natslive

package bus

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// StreamStatus answers, as ServerTime, the time the answering server stamped its STREAM.INFO reply
// with (its ts), read from the same answer as the stream's state: a watcher of every reply on the
// server reads that reply, and the status names its ts exactly.
func TestStreamStatusCarriesTheServersTime(t *testing.T) {
	const stream = "STATUS_TIME"
	_, uri := testnats.Start(t)
	client, _ := streamOn(t, uri, jetstream.StreamConfig{Name: stream, Subjects: []string{"time.>"}, Storage: jetstream.MemoryStorage})
	watcher := testnats.Connect(t, uri)
	replies, err := watcher.SubscribeSync("_INBOX.>")
	if err != nil {
		t.Fatalf("watch the replies: %v", err)
	}
	if err := watcher.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the watch of the replies: %v", err)
	}

	status, err := client.StreamStatus(testwait.Context(t), stream, "")
	if err != nil {
		t.Fatalf("StreamStatus(%s): %v", stream, err)
	}
	var reply struct {
		Type   string `json:"type"`
		Config *struct {
			Name string `json:"name"`
		} `json:"config"`
		TimeStamp time.Time `json:"ts"`
	}
	for reply.Config == nil || reply.Config.Name != stream || reply.Type != "io.nats.jetstream.api.v1.stream_info_response" {
		msg, err := replies.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatalf("read the STREAM.INFO reply of %s: %v", stream, err)
		}
		reply.Config = nil
		if err := json.Unmarshal(msg.Data, &reply); err != nil {
			t.Fatalf("decode the reply %q on %s: %v", msg.Data, msg.Subject, err)
		}
	}
	if reply.TimeStamp.IsZero() {
		t.Fatalf("the STREAM.INFO reply of %s carries no ts", stream)
	}
	if !status.ServerTime.Equal(reply.TimeStamp) {
		t.Errorf("StreamStatus(%s) answers the server time %s, want the reply's ts %s", stream, status.ServerTime.Format(time.RFC3339Nano), reply.TimeStamp.Format(time.RFC3339Nano))
	}
}
