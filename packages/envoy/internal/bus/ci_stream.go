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
		return NotificationStreamState{}, fmt.Errorf("bus: read the info of %s: %w", stream, response.Error)
	}
	return NotificationStreamState{
		FirstSeq: response.State.FirstSeq, LastSeq: response.State.LastSeq,
		FirstTime: response.State.FirstTime, LastTime: response.State.LastTime,
		Epoch: StreamEpoch(response.Created), Now: response.Now, MaxAge: response.Config.MaxAge,
	}, nil
}

const firstStoredAfterWindow = 15 * time.Minute

func (c *Client) FirstStoredAfter(ctx context.Context, seq uint64, filters []string) (published time.Time, found bool, err error) {
	type stamped struct {
		Sequence uint64    `json:"seq"`
		Time     time.Time `json:"time"`
	}
	var waiting []string
	for _, filter := range filters {
		last, err := requestStoredMessage[stamped](ctx, c, lastStoredMessageRequest{LastFor: filter, NoHeader: true})
		switch {
		case errors.Is(err, nats.ErrMsgNotFound):
		case err != nil:
			return time.Time{}, false, fmt.Errorf("bus: read the last message of %s under %s: %w", Stream, filter, err)
		case last.Sequence > seq:
			waiting = append(waiting, filter)
		}
	}
	if len(waiting) == 0 {
		return time.Time{}, false, nil
	}
	state, err := c.readStreamState(ctx)
	if err != nil {
		return time.Time{}, false, err
	}
	since := state.lastTime.Add(-firstStoredAfterWindow)
	start := seq + 1
	floor, err := requestStoredMessage[stamped](ctx, c, struct {
		StartTime time.Time `json:"start_time"`
		NoHeader  bool      `json:"no_hdr"`
	}{StartTime: since.UTC(), NoHeader: true})
	switch {
	case errors.Is(err, nats.ErrMsgNotFound):
		start = max(start, state.lastSeq+1)
	case err != nil:
		return time.Time{}, false, fmt.Errorf("bus: read the first message of %s since %s: %w", Stream, since, err)
	default:
		start = max(start, floor.Sequence)
	}
	floored := start > seq+1
	for _, filter := range waiting {
		request, err := json.Marshal(struct {
			Seq      uint64 `json:"seq"`
			NextFor  string `json:"next_by_subj"`
			NoHeader bool   `json:"no_hdr"`
		}{Seq: start, NextFor: filter, NoHeader: true})
		if err != nil {
			return time.Time{}, false, err
		}
		reply, err := c.requestConfirmed(ctx, "$JS.API.STREAM.MSG.GET."+Stream, request)
		if err != nil {
			return time.Time{}, false, err
		}
		var response struct {
			Message *struct {
				Time time.Time `json:"time"`
			} `json:"message"`
			Error *jetstream.APIError `json:"error"`
		}
		if err := json.Unmarshal(reply.Data, &response); err != nil {
			return time.Time{}, false, fmt.Errorf("bus: read the first message of %s under %s from %d: %w", Stream, filter, start, err)
		}
		switch {
		case response.Error != nil && response.Error.ErrorCode == jetstream.JSErrCodeMessageNotFound:
		case response.Error != nil:
			return time.Time{}, false, fmt.Errorf("bus: read the first message of %s under %s from %d: %w", Stream, filter, start, response.Error)
		case response.Message == nil || response.Message.Time.IsZero():
			return time.Time{}, false, fmt.Errorf("bus: first message of %s under %s from %d has no publish time", Stream, filter, start)
		case !found || response.Message.Time.Before(published):
			published, found = response.Message.Time, true
		}
	}
	if floored && !found {
		return since, true, nil
	}
	return published, found, nil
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
