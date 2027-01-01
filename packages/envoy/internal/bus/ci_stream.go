package bus

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/contracts"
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
	Bytes, MaxBytes     int64
	Replicas            int
	FromLeader          bool
}

func StreamEpoch(created time.Time) int64 { return created.UnixMicro() }

const ciCopyStream = cievidence.CopiesStream

func (c *Client) requestStoreStep(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	ctx, cancel := c.publishAcknowledgementClock.WithTimeout(ctx, PublishBound)
	defer cancel()
	return c.requestRead(ctx, subject, data, readTry{again: PublishBound / 2})
}

var errCICopyWithoutEpoch = errors.New("a CI copy is published only for an epoch of the copy stream, and none was given")

// PublishCICopyWithin stores item on the CI copy stream under privateKey's message id, as
// PublishStoredEachWithin stores a message on another stream, for the copy stream's incarnation
// epoch (StreamEpoch of its creation time) that the copy's receipt names. An epoch of 0 or less
// names no incarnation, so the copy is refused with an error and nothing is sent. The copy stream
// holds the copies alone, one message each: the listener reads the stream's epoch again after the
// copy's acknowledgement and answers 503 where it changed, and an operator replaces the stream only
// with the CI lane suspended and its copy writers drained.
func (c *Client) PublishCICopyWithin(ctx context.Context, item contracts.Envelope, privateKey string, epoch int64, published func(string, bool, bool, int)) (uint64, error) {
	if epoch <= 0 {
		return 0, fmt.Errorf("bus: publish %s on %s: %w", item.Topic, ciCopyStream, errCICopyWithoutEpoch)
	}
	return c.publishStoredEach(ctx, item, ciCopyStream, privateKey, published)
}

// StreamEpochFromLeader asks the leader of stream for its epoch, StreamEpoch of its creation
// time, or 0 where the stream does not exist. A replica that is behind can still hold a stream
// that was deleted and created again, and nats-server lets it answer STREAM.INFO while its group
// has no leader, with the old creation time. So only the leader's answer gives an epoch. Where
// another server answers first, the leader is asked again for up to a second (LeaderAsks). asked is the
// time just before the question that the epoch answers was sent.
func StreamEpochFromLeader(ctx context.Context, conn *nats.Conn, stream string) (epoch int64, asked time.Time, err error) {
	subject := jsAPI("STREAM.INFO", stream)
	reads := refusalReads{owner: clientOwning(conn), conn: conn}
	epoch, err = askLeader(ctx, reads.owner, leadersAnswer[int64], func(ctx context.Context) (int64, error) {
		asked = time.Now()
		reply, err := refusalCall(reads, ctx, func(reads refusalReads) (*nats.Msg, error) {
			return refusedByContext(reads.owner, ctx, func() []string { return []string{subject} }, func(ctx context.Context) (*nats.Msg, error) {
				return conn.RequestWithContext(ctx, subject, nil)
			})
		})
		if err != nil {
			return 0, fmt.Errorf("bus: read the epoch of %s: %w", stream, err)
		}
		epoch, err := streamEpochAnswer(stream, reply.Data)
		eventline.APIError("StreamEpochFromLeader", "STREAM.INFO", err)
		return epoch, err
	})
	if errors.Is(err, jetstream.ErrStreamNotFound) {
		return 0, asked, nil
	}
	return epoch, asked, err
}

func streamEpochAnswer(stream string, data []byte) (int64, error) {
	var answer struct {
		Created time.Time              `json:"created"`
		Config  jetstream.StreamConfig `json:"config"`
		Cluster *jetstream.ClusterInfo `json:"cluster"`
		Error   *jetstream.APIError    `json:"error"`
	}
	if err := json.Unmarshal(data, &answer); err != nil {
		return 0, fmt.Errorf("bus: read the epoch of %s: %w", stream, err)
	}
	if answer.Error != nil {
		return 0, fmt.Errorf("bus: read the epoch of %s: %w", stream, answer.Error)
	}
	if err := RefuseOtherStream(stream, answer.Config.Name); err != nil {
		return 0, fmt.Errorf("bus: read the epoch of %s: %w", stream, err)
	}
	if err := answeredByLeader(answer.Cluster, answer.Config.Replicas); err != nil {
		return 0, fmt.Errorf("bus: read the epoch of %s: %w", stream, err)
	}
	if epoch := StreamEpoch(answer.Created); epoch > 0 {
		return epoch, nil
	}
	return 0, fmt.Errorf("bus: the info of %s has no valid creation time", stream)
}

func (c *Client) NotificationStreamProgress(ctx context.Context) (id string, lastSeq uint64, maxAge time.Duration, err error) {
	info, err := c.JS().StreamInfo(Stream, nats.Context(ctx))
	eventline.APIError("Client.NotificationStreamProgress", "STREAM.INFO", err)
	if err != nil {
		return "", 0, 0, err
	}
	return info.Config.Metadata[StreamIDMetadataKey], info.State.LastSeq, info.Config.MaxAge, nil
}

func (c *Client) DeliveryDurableProgress(ctx context.Context) (bound bool, floor uint64, pending, ackPending int, err error) {
	info, err := c.JS().ConsumerInfo(Stream, DispatchDeliveryDurable, nats.Context(ctx))
	eventline.APIError("Client.DeliveryDurableProgress", "CONSUMER.INFO", err)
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
	return c.ciStreamInfo(ctx, stream, c.requestConfirmed, false)
}

// CIStreamInfoFromLeader reads stream's state as CIStreamInfo does, from the stream's leader alone:
// a copy that is behind can answer while its group has no leader. Where another server answers
// first, the leader is asked again for up to a second (LeaderAsks), and then the read fails with
// ErrNotFromLeader.
func (c *Client) CIStreamInfoFromLeader(ctx context.Context, stream string) (NotificationStreamState, error) {
	return c.ciStreamInfoFromLeader(ctx, stream, c.requestConfirmed)
}

// CIStreamInfoWithin reads stream's state as CIStreamInfoFromLeader does, as one step of a store
// whose later steps need the time that it leaves: it waits for each answer at most PublishBound, on
// the clock of a stored publish's bound, and sends its STREAM.INFO once more where half of that
// passes with no answer. So a server that never answers holds the read no longer than an
// unanswered stored publish.
func (c *Client) CIStreamInfoWithin(ctx context.Context, stream string) (NotificationStreamState, error) {
	return c.ciStreamInfoFromLeader(ctx, stream, c.requestStoreStep)
}

func (c *Client) ciStreamInfoFromLeader(ctx context.Context, stream string, request func(context.Context, string, []byte) (*nats.Msg, error)) (NotificationStreamState, error) {
	return askLeader(ctx, c, leadersAnswer[NotificationStreamState], func(ctx context.Context) (NotificationStreamState, error) {
		return c.ciStreamInfo(ctx, stream, request, true)
	})
}

func (c *Client) ciStreamInfo(ctx context.Context, stream string, request func(context.Context, string, []byte) (*nats.Msg, error),
	fromLeader bool) (NotificationStreamState, error) {
	reply, err := request(ctx, "$JS.API.STREAM.INFO."+stream, nil)
	if err != nil {
		return NotificationStreamState{}, err
	}
	var response struct {
		Created time.Time `json:"created"`
		Now     time.Time `json:"ts"`
		Config  struct {
			Name     string        `json:"name"`
			MaxAge   time.Duration `json:"max_age"`
			MaxBytes int64         `json:"max_bytes"`
			Replicas int           `json:"num_replicas"`
		} `json:"config"`
		State struct {
			FirstSeq  uint64    `json:"first_seq"`
			FirstTime time.Time `json:"first_ts"`
			LastSeq   uint64    `json:"last_seq"`
			LastTime  time.Time `json:"last_ts"`
			Bytes     int64     `json:"bytes"`
		} `json:"state"`
		Cluster *jetstream.ClusterInfo `json:"cluster"`
		Error   *jetstream.APIError    `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &response); err != nil {
		return NotificationStreamState{}, fmt.Errorf("bus: read the info of %s: %w", stream, err)
	}
	if response.Error != nil {
		eventline.APIErrorCode("Client.CIStreamInfo", "STREAM.INFO", int(response.Error.ErrorCode))
		if response.Error.ErrorCode == jetstream.JSErrCodeStreamNotFound && MissingStoreRepair(stream) != RepairSessionListener {
			return NotificationStreamState{}, fmt.Errorf("bus: read the info of %s: %w", stream, MissingStore(stream, c.operatorMade, false, response.Error))
		}
		return NotificationStreamState{}, fmt.Errorf("bus: read the info of %s: %w", stream, response.Error)
	}
	if err := RefuseOtherStream(stream, response.Config.Name); err != nil {
		return NotificationStreamState{}, fmt.Errorf("bus: read the info of %s: %w", stream, err)
	}
	if fromLeader {
		if err := answeredByLeader(response.Cluster, response.Config.Replicas); err != nil {
			return NotificationStreamState{}, fmt.Errorf("bus: read the info of %s: %w", stream, err)
		}
	}
	return NotificationStreamState{
		FirstSeq: response.State.FirstSeq, LastSeq: response.State.LastSeq,
		FirstTime: response.State.FirstTime, LastTime: response.State.LastTime,
		Epoch: StreamEpoch(response.Created), Now: response.Now, MaxAge: response.Config.MaxAge,
		Bytes: response.State.Bytes, MaxBytes: response.Config.MaxBytes,
		Replicas: response.Config.Replicas, FromLeader: answeredByLeader(response.Cluster, response.Config.Replicas) == nil,
	}, nil
}

// MessageStoredAt reads when the notification stream stored the message at sequence seq, by the clock
// of the server that led the stream then. It is the zero time where the stream holds no such message.
func (c *Client) MessageStoredAt(ctx context.Context, seq uint64) (time.Time, error) {
	request, err := json.Marshal(struct {
		Seq      uint64 `json:"seq"`
		NoHeader bool   `json:"no_hdr"`
	}{Seq: seq, NoHeader: true})
	if err != nil {
		return time.Time{}, err
	}
	reply, err := c.requestConfirmed(ctx, storedMessageAPI, request)
	if err != nil {
		return time.Time{}, err
	}
	message, err := readStoredMessage[struct {
		Sequence uint64    `json:"seq"`
		Time     time.Time `json:"time"`
	}](Stream, reply.Data)
	eventline.APIError("Client.MessageStoredAt", "STREAM.MSG.GET", err)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("bus: read when %s stored the message at %d: %w", Stream, seq, err)
	}
	if message.Sequence != seq {
		return time.Time{}, otherSequence(Stream, seq, message.Sequence)
	}
	return message.Time, nil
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
				Subject  string    `json:"subject"`
				Sequence uint64    `json:"seq"`
				Time     time.Time `json:"time"`
			} `json:"message"`
			Error *jetstream.APIError `json:"error"`
		}
		if err := json.Unmarshal(reply.Data, &response); err != nil {
			return time.Time{}, false, fmt.Errorf("bus: read the first message of %s under %s above %d: %w", Stream, filter, seq, err)
		}
		if response.Error != nil {
			eventline.APIErrorCode("Client.FirstStoredAfter", "STREAM.MSG.GET", int(response.Error.ErrorCode))
			if LeaderReturnedNoMessage(response.Error) {
				continue
			}
			return time.Time{}, false, fmt.Errorf("bus: read the first message of %s under %s above %d: %w", Stream, filter, seq, response.Error)
		}
		if response.Message == nil || response.Message.Time.IsZero() {
			return time.Time{}, false, fmt.Errorf("bus: first message of %s under %s above %d has no publish time", Stream, filter, seq)
		}
		if err := cmp.Or(RefuseOutside(filter, response.Message.Subject), refuseBefore(seq+1, response.Message.Sequence)); err != nil {
			return time.Time{}, false, fmt.Errorf("bus: read the first message of %s under %s above %d: %w", Stream, filter, seq, err)
		}
		if !found || response.Message.Time.Before(published) {
			published, found = response.Message.Time, true
		}
	}
	return published, found, nil
}
