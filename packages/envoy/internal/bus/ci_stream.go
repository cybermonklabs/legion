package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

func StreamConfig() nats.StreamConfig {
	cfg := *streamCfg
	cfg.Subjects = slices.Clone(streamCfg.Subjects)
	return cfg
}

type NotificationStreamState struct {
	FirstSeq, LastSeq   uint64
	FirstTime, LastTime time.Time
	Epoch               int64
	Now                 time.Time
	MaxAge              time.Duration
}

func StreamEpoch(created time.Time) int64 { return created.UnixMicro() }

func (c *Client) NotificationStreamProgress(ctx context.Context) (id string, lastSeq uint64, maxAge time.Duration, err error) {
	info, err := c.JS().StreamInfo(Stream, nats.Context(ctx))
	if err != nil {
		return "", 0, 0, err
	}
	return info.Config.Metadata[StreamIDMetadataKey], info.State.LastSeq, info.Config.MaxAge, nil
}

func (c *Client) DeliveryDurableProgress(ctx context.Context) (bound bool, floor uint64, pending, ackPending int, err error) {
	info, err := c.JS().ConsumerInfo(Stream, DispatchDeliveryDurable, nats.Context(ctx))
	if err != nil {
		return false, 0, 0, 0, err
	}
	floor = AckFloor(ConsumerPosition{
		AckFloorStream: info.AckFloor.Stream, AckFloorConsumer: info.AckFloor.Consumer,
		OptStartSeq: info.Config.OptStartSeq, DeliveredStream: info.Delivered.Stream,
		NumAckPending: info.NumAckPending,
	})
	return info.PushBound, floor, int(info.NumPending), info.NumAckPending, nil
}

func (c *Client) NotificationStreamInfo(ctx context.Context) (NotificationStreamState, error) {
	return c.CIStreamInfo(ctx, Stream)
}

// CIStreamInfo reads stream's state with one STREAM.INFO, within ctx's bound. A stream the hub lacks
// that the topology Job or envoy-infra buckets create makes answers MissingStore's error, which names
// that maker; the session listener's stream keeps the server's answer.
func (c *Client) CIStreamInfo(ctx context.Context, stream string) (NotificationStreamState, error) {
	reply, err := c.requestConfirmed(ctx, "$JS.API.STREAM.INFO."+stream, nil)
	if err != nil {
		return NotificationStreamState{}, err
	}
	var response struct {
		Created time.Time `json:"created"`
		Now     time.Time `json:"ts"`
		Config  struct {
			MaxAge time.Duration `json:"max_age"`
		} `json:"config"`
		State struct {
			FirstSeq  uint64    `json:"first_seq"`
			FirstTime time.Time `json:"first_ts"`
			LastSeq   uint64    `json:"last_seq"`
			LastTime  time.Time `json:"last_ts"`
		} `json:"state"`
		Error *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &response); err != nil {
		return NotificationStreamState{}, fmt.Errorf("bus: read the info of %s: %w", stream, err)
	}
	if response.Error != nil {
		if response.Error.ErrorCode == jetstream.JSErrCodeStreamNotFound && MissingStoreRepair(stream) != RepairSessionListener {
			return NotificationStreamState{}, fmt.Errorf("bus: read the info of %s: %w", stream, MissingStore(stream, c.operatorMade, false, response.Error))
		}
		return NotificationStreamState{}, fmt.Errorf("bus: read the info of %s: %w", stream, response.Error)
	}
	return NotificationStreamState{
		FirstSeq: response.State.FirstSeq, LastSeq: response.State.LastSeq,
		FirstTime: response.State.FirstTime, LastTime: response.State.LastTime,
		Epoch: StreamEpoch(response.Created), Now: response.Now, MaxAge: response.Config.MaxAge,
	}, nil
}

// FirstStoredAfter is the store time of the first message above seq the notification stream holds
// under any of filters, and false when it holds none. Each filter is read through the floored
// reader. When seq+1 lies below the read floor, no read reaches the first such message, so the
// answer is bounded: the floor's store time, which no pending message there is newer than, and not
// a message's own store time. A caller that keeps an oldest pending time as its own position must
// keep its last measured time instead, because the floor's store time moves up with the floor and
// an age measured from it never grows. A floor whose message the stream no longer holds has no
// store time, which is an error.
func (c *Client) FirstStoredAfter(ctx context.Context, seq uint64, filters []string) (published time.Time, found, bounded bool, err error) {
	floor, err := c.CachedReadFloor(ctx, c.ciReadFloorBounds)
	if err != nil {
		return time.Time{}, false, false, fmt.Errorf("bus: read the read floor of %s: %w", Stream, err)
	}
	if !floor.Admits(seq + 1) {
		if floor.At.IsZero() {
			return time.Time{}, false, false, fmt.Errorf("bus: the first message of %s above %d lies below the read floor %d, whose store time is unknown", Stream, seq, floor.Seq)
		}
		return floor.At, true, true, nil
	}
	for _, filter := range filters {
		stored, err := c.NextStoredMessageAbove(ctx, floor, filter, seq+1)
		switch {
		case errors.Is(err, nats.ErrMsgNotFound):
		case err != nil:
			return time.Time{}, false, false, fmt.Errorf("bus: read the first message of %s under %s above %d: %w", Stream, filter, seq, err)
		case stored.Time.IsZero():
			return time.Time{}, false, false, fmt.Errorf("bus: first message of %s under %s above %d has no publish time", Stream, filter, seq)
		case !found || stored.Time.Before(published):
			published, found = stored.Time, true
		}
	}
	return published, found, false, nil
}

// NotificationSequenceMissing asks the stream leader for exactly seq. Only
// JetStream's MessageNotFound response is evidence of absence, not an
// independent check of the broker's storage health.
func (c *Client) NotificationSequenceMissing(ctx context.Context, seq uint64) (bool, error) {
	request := strconv.AppendUint([]byte(`{"seq":`), seq, 10)
	request = append(request, `,"no_hdr":true}`...)
	reply, err := c.requestConfirmed(ctx, "$JS.API.STREAM.MSG.GET."+Stream, request)
	if err != nil {
		return false, fmt.Errorf("bus: read notification sequence %d: %w", seq, err)
	}
	var response struct {
		Type    string `json:"type"`
		Message *struct {
			Sequence uint64 `json:"seq"`
		} `json:"message"`
		Error *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &response); err != nil {
		return false, fmt.Errorf("bus: decode notification sequence %d: %w", seq, err)
	}
	if response.Type != "io.nats.jetstream.api.v1.stream_msg_get_response" {
		return false, fmt.Errorf("bus: unexpected response type %q for notification sequence %d", response.Type, seq)
	}
	if response.Error != nil {
		if response.Message == nil && response.Error.Code == 404 && response.Error.ErrorCode == jetstream.JSErrCodeMessageNotFound {
			return true, nil
		}
		return false, fmt.Errorf("bus: read notification sequence %d: %w", seq, response.Error)
	}
	if response.Message == nil || response.Message.Sequence != seq {
		return false, fmt.Errorf("bus: response did not name requested notification sequence %d", seq)
	}
	return false, nil
}
