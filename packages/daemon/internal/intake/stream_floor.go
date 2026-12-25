package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/streamfloor"
	"github.com/sjawhar/legion/daemon/internal/fault"
)

var errBelowFloor = errors.New("intake: a stored-message read by subject would start below the read floor")

// readAbove is the daemon's one read of the notification stream by subject. The server walks
// every block from start to the filter's next message under the stream's read lock, and every
// publish waits behind it (the streamfloor package says why a start at the stream's first
// sequence is no way around it), so a start the floor does not admit sends nothing.
func readAbove(ctx context.Context, stream jetstream.Stream, floor streamfloor.Floor, filter string, start uint64) (*jetstream.RawStreamMsg, error) {
	if !floor.Admits(start) {
		return nil, errBelowFloor
	}
	return stream.GetMsg(ctx, start, jetstream.WithGetMsgSubject(filter))
}

// sequenceAt is a start_time read that names no subject: the server answers it from each block's
// time range, loading one block. The jetstream client has no start_time read.
func sequenceAt(ctx context.Context, conn *nats.Conn, t time.Time) (seq uint64, at time.Time, found bool, err error) {
	request, err := json.Marshal(struct {
		StartTime time.Time `json:"start_time"`
		NoHeader  bool      `json:"no_hdr"`
	}{StartTime: t.UTC(), NoHeader: true})
	if err != nil {
		return 0, time.Time{}, false, err
	}
	reply, err := conn.RequestWithContext(ctx, "$JS.API.STREAM.MSG.GET."+notificationStream, request)
	if err != nil {
		return 0, time.Time{}, false, err
	}
	var answer struct {
		Message *struct {
			Sequence uint64    `json:"seq"`
			Time     time.Time `json:"time"`
		} `json:"message"`
		Error *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &answer); err != nil {
		return 0, time.Time{}, false, fmt.Errorf("read the answer to the read of %s at %s: %w", notificationStream, t.UTC().Format(time.RFC3339Nano), err)
	}
	switch {
	case answer.Error != nil && answer.Error.ErrorCode == jetstream.JSErrCodeMessageNotFound:
		return 0, time.Time{}, false, nil
	case answer.Error != nil:
		return 0, time.Time{}, false, answer.Error
	case answer.Message == nil:
		return 0, time.Time{}, false, fmt.Errorf("the answer to the read of %s at %s holds no message", notificationStream, t.UTC().Format(time.RFC3339Nano))
	}
	return answer.Message.Sequence, answer.Message.Time, true, nil
}

type floorReads struct {
	js     jetstream.JetStream
	stream jetstream.Stream
}

func (r floorReads) State(ctx context.Context) (streamfloor.State, error) {
	stream, err := r.js.Stream(ctx, notificationStream)
	if err != nil {
		return streamfloor.State{}, fmt.Errorf("read notification stream info: %w", err)
	}
	state := stream.CachedInfo().State
	return streamfloor.State{First: state.FirstSeq, Last: state.LastSeq, LastTime: state.LastTime, Messages: state.Msgs, Bytes: state.Bytes}, nil
}

func (r floorReads) SequenceAt(ctx context.Context, t time.Time) (uint64, time.Time, bool, error) {
	return sequenceAt(ctx, r.js.Conn(), t)
}

func (r floorReads) TimeAt(ctx context.Context, seq uint64) (time.Time, bool, error) {
	message, err := r.stream.GetMsg(ctx, seq)
	if fault.NATS(fault.NATSMessageGet, err).Class == fault.Gone {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	return message.Time, true, nil
}

func (c *Consumers) readFloor(ctx context.Context) (streamfloor.Floor, error) {
	return c.floors.Floor(ctx, floorReads{js: c.js, stream: c.stream}, c.spec.ReadFloor, c.spec.Clock.Now())
}
