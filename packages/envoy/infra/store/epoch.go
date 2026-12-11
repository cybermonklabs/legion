package store

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/nats-io/jsm.go/api"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/infra/writerhold"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/streamset"
)

// Epoch is what a new epoch changed: the stream, the stream id it carried and the new one.
type Epoch struct {
	Event            string `json:"event"`
	Store            string `json:"store"`
	PreviousStreamID string `json:"previous_stream_id"`
	StreamID         string `json:"stream_id"`
}

// NewEpoch stamps a new StreamIDMetadataKey on stream, a nuid never the one it carried, with one
// read of its info on conn and one update that carries its configuration whole: every other field,
// allow_msg_schedules and allow_atomic among them (streamset.Info.UpdateConfig), and every other
// metadata key as the read gave them, but the keys nats-server sets itself, which it sets again
// (bus.OwnMetadata). A recovery from a lost quorum that may have lost acknowledged messages runs it
// once every stream has its copies again: new writes after such a recovery reuse the lost sequence
// numbers, so a resume whose cursor they pass would read no gap from its sequence alone, and a
// resume that names the old id is answered as a gap. An update the server answers with another id
// is an error. A failure once the update is sent is a *writerhold.Left, since the server may have
// stamped an id whose answer was lost, which a held new epoch's stop records. Each request waits
// restoreRequest at most.
func NewEpoch(ctx context.Context, conn *nats.Conn, stream string) (Epoch, error) {
	var info streamset.Info
	if err := epochRequest(ctx, conn, "INFO", stream, nil, &info); err != nil {
		return Epoch{}, fmt.Errorf("read %s: %w", stream, err)
	}
	config := info.Config
	previous := config.Metadata[bus.StreamIDMetadataKey]
	id := newStreamID(previous)
	config.Metadata = bus.OwnMetadata(config.Metadata, 1)
	config.Metadata[bus.StreamIDMetadataKey] = id
	sent := stream + " perhaps carries another stream id: its update was sent"
	var updated streamset.Info
	if err := epochRequest(ctx, conn, "UPDATE", stream, info.UpdateConfig(config), &updated); err != nil {
		return Epoch{}, &writerhold.Left{What: sent, Err: fmt.Errorf("stamp a new stream id on %s: %w", stream, err)}
	}
	if got := updated.Config.Metadata[bus.StreamIDMetadataKey]; got != id {
		return Epoch{}, &writerhold.Left{What: sent, Err: fmt.Errorf("stamp a new stream id on %s: the update answered stream id %q, not %q", stream, got, id)}
	}
	return Epoch{Event: NewEpochEvent, Store: stream, PreviousStreamID: previous, StreamID: id}, nil
}

// epochRequest sends body, JSON-encoded (an empty body when nil), on stream's
// $JS.API.STREAM.<action> subject on conn, waiting restoreRequest at most, and reads the answer
// into into. The error the answer carries is its error. NewEpoch sends here rather than through
// nats.go's legacy JetStream calls, whose StreamInfo and StreamConfig lack allow_atomic.
func epochRequest(ctx context.Context, conn *nats.Conn, action, stream string, body any, into *streamset.Info) error {
	var data []byte
	if body != nil {
		var err error
		if data, err = json.Marshal(body); err != nil {
			return err
		}
	}
	bounded, cancel := context.WithTimeout(ctx, restoreRequest)
	defer cancel()
	reply, err := conn.RequestWithContext(bounded, "$JS.API.STREAM."+action+"."+stream, data)
	if err != nil {
		return err
	}
	var answer api.JSApiResponse
	if err := json.Unmarshal(reply.Data, &answer); err != nil {
		return err
	}
	if answer.IsError() {
		return answer.ToError()
	}
	return json.Unmarshal(reply.Data, into)
}
