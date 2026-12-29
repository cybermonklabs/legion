package bus

import (
	"context"
	"encoding/json"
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
	// Subjects are the stream's declared subjects. A consumer whose filters are not all of them
	// passes over stored messages, so a jump in its stream sequences proves nothing.
	Subjects []string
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
			MaxAge   time.Duration `json:"max_age"`
			Subjects []string      `json:"subjects"`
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
		Subjects: response.Config.Subjects,
	}, nil
}

func (c *Client) FirstStoredAfter(ctx context.Context, seq uint64, filters []string) (published time.Time, found bool, err error) {
	for _, filter := range filters {
		request, err := json.Marshal(struct {
			Seq      uint64 `json:"seq"`
			NextFor  string `json:"next_by_subj"`
			NoHeader bool   `json:"no_hdr"`
		}{Seq: seq + 1, NextFor: filter, NoHeader: true})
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
			return time.Time{}, false, fmt.Errorf("bus: read the first message of %s under %s above %d: %w", Stream, filter, seq, err)
		}
		switch {
		case response.Error != nil && response.Error.ErrorCode == jetstream.JSErrCodeMessageNotFound:
		case response.Error != nil:
			return time.Time{}, false, fmt.Errorf("bus: read the first message of %s under %s above %d: %w", Stream, filter, seq, response.Error)
		case response.Message == nil || response.Message.Time.IsZero():
			return time.Time{}, false, fmt.Errorf("bus: first message of %s under %s above %d has no publish time", Stream, filter, seq)
		case response.Message != nil && (!found || response.Message.Time.Before(published)):
			published, found = response.Message.Time, true
		}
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

// CIDeliveryRetained reports whether stream retains, at a sequence in (after, through], a message
// under filter whose envelope names sourceEventID (contracts.Envelope's SourceEventID), reading the
// stream's messages under filter one at a time from the stream leader, at most max of them.
// complete is false where the read stopped at max before it passed through; found is then false
// too. A message whose data is not an envelope names no delivery.
func (c *Client) CIDeliveryRetained(ctx context.Context, stream, filter string, after, through uint64, sourceEventID string, max int) (found, complete bool, err error) {
	for seq, read := after, 0; seq < through; read++ {
		if read == max {
			return false, false, nil
		}
		request, err := json.Marshal(struct {
			Seq     uint64 `json:"seq"`
			NextFor string `json:"next_by_subj"`
		}{Seq: seq + 1, NextFor: filter})
		if err != nil {
			return false, false, err
		}
		reply, err := c.requestConfirmed(ctx, "$JS.API.STREAM.MSG.GET."+stream, request)
		if err != nil {
			return false, false, fmt.Errorf("bus: read %s under %s above %d: %w", stream, filter, seq, err)
		}
		var response struct {
			Message *struct {
				Sequence uint64 `json:"seq"`
				Data     []byte `json:"data"`
			} `json:"message"`
			Error *jetstream.APIError `json:"error"`
		}
		if err := json.Unmarshal(reply.Data, &response); err != nil {
			return false, false, fmt.Errorf("bus: decode %s under %s above %d: %w", stream, filter, seq, err)
		}
		switch {
		case response.Error != nil && response.Error.ErrorCode == jetstream.JSErrCodeMessageNotFound:
			return false, true, nil
		case response.Error != nil:
			return false, false, fmt.Errorf("bus: read %s under %s above %d: %w", stream, filter, seq, response.Error)
		case response.Message == nil || response.Message.Sequence <= seq:
			return false, false, fmt.Errorf("bus: %s under %s above %d answered no later message", stream, filter, seq)
		case response.Message.Sequence > through:
			return false, true, nil
		}
		var envelope struct {
			SourceEventID string `json:"source_event_id"`
		}
		if json.Unmarshal(response.Message.Data, &envelope) == nil && envelope.SourceEventID == sourceEventID {
			return true, true, nil
		}
		seq = response.Message.Sequence
	}
	return false, true, nil
}
