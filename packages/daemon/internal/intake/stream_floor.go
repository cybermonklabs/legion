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

// readAbove is the first message on filter at or after start, the daemon's one read of the
// notification stream by subject: the server walks every block from start to the filter's next
// message under the stream's read lock, and every publish waits behind it, so a start floor does
// not admit (streamfloor.Floor.Admits) is refused with errBelowFloor and nothing is sent.
func readAbove(ctx context.Context, stream jetstream.Stream, floor streamfloor.Floor, filter string, start uint64) (*jetstream.RawStreamMsg, error) {
	if !floor.Admits(start) {
		return nil, errBelowFloor
	}
	return stream.GetMsg(ctx, start, jetstream.WithGetMsgSubject(filter))
}

// sequenceAt is the first message the notification stream stored at or after t, read by a
// start_time request that names no subject, which the server answers from each block's time
// range by loading one block; found is false when the stream stored nothing since t. The jetstream
// client names no start_time read, so the request is sent by hand.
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

// floorReads reads the notification stream for its read floor (streamfloor.Read).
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

// readFloor is the read floor of the consumers' reads by subject, read within streamfloor.Reuse.
func (c *Consumers) readFloor(ctx context.Context) (streamfloor.Floor, error) {
	return c.floors.Floor(ctx, floorReads{js: c.js, stream: c.stream}, c.spec.ReadFloor, c.spec.Clock.Now())
}
