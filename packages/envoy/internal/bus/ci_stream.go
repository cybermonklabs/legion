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
}

func StreamEpoch(created time.Time) int64 { return created.UnixMicro() }

// StreamEpochFromLeader asks the leader of stream for its epoch, StreamEpoch of its creation
// time, or 0 where the stream does not exist. A replica that is behind can still hold a stream
// that was deleted and created again, and nats-server lets it answer STREAM.INFO while its group
// has no leader, with the old creation time. So only the leader's answer gives an epoch.
func StreamEpochFromLeader(ctx context.Context, conn *nats.Conn, stream string) (int64, error) {
	reply, err := conn.RequestWithContext(ctx, "$JS.API.STREAM.INFO."+stream, nil)
	if err != nil {
		return 0, fmt.Errorf("bus: read the epoch of %s: %w", stream, err)
	}
	return streamEpochAnswer(stream, reply.Data)
}

func streamEpochAnswer(stream string, data []byte) (int64, error) {
	var answer struct {
		Created time.Time              `json:"created"`
		Cluster *jetstream.ClusterInfo `json:"cluster"`
		Error   *jetstream.APIError    `json:"error"`
	}
	if err := json.Unmarshal(data, &answer); err != nil {
		return 0, fmt.Errorf("bus: read the epoch of %s: %w", stream, err)
	}
	if answer.Error != nil {
		if answer.Error.ErrorCode == jetstream.JSErrCodeStreamNotFound {
			return 0, nil
		}
		return 0, fmt.Errorf("bus: read the epoch of %s: %w", stream, answer.Error)
	}
	if err := answeredByLeader(answer.Cluster); err != nil {
		return 0, fmt.Errorf("bus: read the epoch of %s: %w", stream, err)
	}
	if epoch := StreamEpoch(answer.Created); epoch > 0 {
		return epoch, nil
	}
	return 0, fmt.Errorf("bus: the info of %s has no valid creation time", stream)
}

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
