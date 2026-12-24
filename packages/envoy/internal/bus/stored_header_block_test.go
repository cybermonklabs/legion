package bus

import (
	"bytes"
	"errors"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestStoredHeaderBlockReadsTheRawBlock(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	_, uri := testnats.StartNkeyUsers(t, testnats.NkeyUser{Public: public})
	client := serverClient(t, uri, WithEnvironment(testnats.SeedOnly(seed)))
	const stream = "HEADER_BLOCKS"
	if _, err := client.JS().AddStream(&nats.StreamConfig{Name: stream, Subjects: []string{"blocks.>"}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatalf("create %s: %v", stream, err)
	}
	ctx := testwait.Context(t)
	planted := []byte("NATS/1.0\r\nNats-Msg-Id: planted\r\n\r\nNats-Stream: PLANTED\r\n\r\n")
	testnats.PublishHeaderBlock(t, uri, seed, "blocks.planted", planted, []byte("planted"))
	plantedSeq := testwait.Until(t, stream+" to store the message published with a planted empty line", func() (uint64, bool) {
		info, err := client.JS().StreamInfo(stream)
		if err != nil {
			return 0, false
		}
		return info.State.LastSeq, info.State.LastSeq == 1
	})
	ack, err := client.JS().Publish("blocks.plain", []byte("plain"))
	if err != nil {
		t.Fatalf("publish a message with no headers: %v", err)
	}

	if block, err := client.StoredHeaderBlock(ctx, stream, plantedSeq); err != nil || !bytes.Equal(block, planted) {
		t.Errorf("StoredHeaderBlock of the planted message = %q, %v; want %q", block, err, planted)
	}
	if block, err := client.StoredHeaderBlock(ctx, stream, ack.Sequence); err != nil || block == nil || len(block) != 0 {
		t.Errorf("StoredHeaderBlock of a message with no headers = %#v, %v; want an empty block that is not nil", block, err)
	}
	if block, err := client.StoredHeaderBlock(ctx, stream, ack.Sequence+1); !errors.Is(err, ErrNoMessage) {
		t.Errorf("StoredHeaderBlock past the stream's last message = %q, %v; want ErrNoMessage", block, err)
	}
}
