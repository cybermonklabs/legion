package store

import (
	"context"
	"fmt"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/infra/writerhold"
	"github.com/sjawhar/envoy/internal/bus"
)

// Epoch is what a new epoch changed: the stream, the stream id it carried and the new one.
type Epoch struct {
	Event            string `json:"event"`
	Store            string `json:"store"`
	PreviousStreamID string `json:"previous_stream_id"`
	StreamID         string `json:"stream_id"`
}

// NewEpoch stamps a new StreamIDMetadataKey on stream, a nuid never the one it carried, with one
// read of its configuration and one update that carries that configuration whole: every other
// field and every other metadata key as the read gave them, but the keys nats-server sets itself,
// which it sets again (bus.OwnMetadata). A recovery from a lost quorum that may have lost
// acknowledged messages runs it once every stream has its copies again: new writes after such a
// recovery reuse the lost sequence numbers, so a resume whose cursor they pass would read no gap
// from its sequence alone, and a resume that names the old id is answered as a gap. An update the
// server answers with another id is an error. A failure once the update is sent is a
// *writerhold.Left, since the server may have stamped an id whose answer was lost, which a held
// new epoch's stop records. Each request waits restoreRequest at most.
func NewEpoch(ctx context.Context, js nats.JetStreamContext, stream string) (Epoch, error) {
	reading, cancel := context.WithTimeout(ctx, restoreRequest)
	defer cancel()
	info, err := js.StreamInfo(stream, nats.Context(reading))
	if err != nil {
		return Epoch{}, fmt.Errorf("read %s: %w", stream, err)
	}
	config := info.Config
	previous := config.Metadata[bus.StreamIDMetadataKey]
	id := newStreamID(previous)
	config.Metadata = bus.OwnMetadata(config.Metadata, 1)
	config.Metadata[bus.StreamIDMetadataKey] = id
	updating, cancel := context.WithTimeout(ctx, restoreRequest)
	defer cancel()
	sent := stream + " perhaps carries another stream id: its update was sent"
	updated, err := js.UpdateStream(&config, nats.Context(updating))
	if err != nil {
		return Epoch{}, &writerhold.Left{What: sent, Err: fmt.Errorf("stamp a new stream id on %s: %w", stream, err)}
	}
	if got := updated.Config.Metadata[bus.StreamIDMetadataKey]; got != id {
		return Epoch{}, &writerhold.Left{What: sent, Err: fmt.Errorf("stamp a new stream id on %s: the update answered stream id %q, not %q", stream, got, id)}
	}
	return Epoch{Event: NewEpochEvent, Store: stream, PreviousStreamID: previous, StreamID: id}, nil
}
