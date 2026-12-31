package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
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
	Replicas            int
	FromLeader          bool
	// Subjects are the stream's declared subjects. A consumer whose filters are not all of them
	// passes over stored messages, so a jump in its stream sequences proves nothing.
	Subjects []string
}

func StreamEpoch(created time.Time) int64 { return created.UnixMicro() }

const ciCopyStream = cievidence.CopiesStream

func (c *Client) requestStoreStep(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	ctx, cancel := c.publishAcknowledgementClock.WithTimeout(ctx, PublishBound)
	defer cancel()
	return c.requestRead(ctx, subject, data, PublishBound/2)
}

var errCICopyUnfenced = errors.New("a CI copy is published only fenced to an epoch of the copy stream, and none was given")

// PublishCICopyWithin stores item on the CI copy stream under privateKey's message id, fenced to the
// copy stream's incarnation epoch (StreamEpoch of its creation time): the stream refuses the copy
// once it was deleted and made again after epoch. An epoch of 0 or less names no incarnation, so
// the copy is refused with an error and nothing is sent. published is told of the stored copy as
// PublishStoredEachWithin tells it. The fence's sequence check is on a marker subject that the
// copy's store does not move, so a send whose acknowledgement was lost with the connection is sent
// once more inside PublishBound, and the stream answers that send for a copy it already holds as a
// duplicate of that copy's sequence.
func (c *Client) PublishCICopyWithin(ctx context.Context, item contracts.Envelope, privateKey string, epoch int64, published func(string, bool, bool, int)) (uint64, error) {
	if epoch <= 0 {
		return 0, fmt.Errorf("bus: publish %s on %s: %w", item.Topic, ciCopyStream, errCICopyUnfenced)
	}
	ack, err := c.publishFencedCICopy(ctx, item, ForwardMsgID(privateKey, item.Topic), epoch)
	return toldStored(item.Topic, ack, err, published)
}

func ciCopyFenced(header nats.Header) bool {
	return strings.HasPrefix(header.Get(jetstream.ExpectedLastSubjSeqSubjHeader), cievidence.CopiesFenceSubjectPrefix)
}

type ciCopyFence struct {
	epoch int64
	mu    sync.Mutex
	idle  []ciCopyFenceMarker
}

type ciCopyFenceMarker struct {
	subject  string
	sequence uint64
}

func (f *ciCopyFence) take() ciCopyFenceMarker {
	f.mu.Lock()
	defer f.mu.Unlock()
	last := len(f.idle) - 1
	if last < 0 {
		return ciCopyFenceMarker{}
	}
	marker := f.idle[last]
	f.idle[last] = ciCopyFenceMarker{}
	f.idle = f.idle[:last]
	return marker
}

func (f *ciCopyFence) put(marker ciCopyFenceMarker) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.idle = append(f.idle, marker)
}

func (c *Client) checkoutCICopyFence(ctx context.Context, epoch int64, refresh bool) (*ciCopyFence, ciCopyFenceMarker, error) {
	pool := c.ciCopyFence.Load()
	if !refresh && pool != nil && pool.epoch == epoch {
		if marker := pool.take(); marker.sequence != 0 {
			return pool, marker, nil
		}
	}
	marker, err := c.newCICopyFenceMarker(ctx, epoch)
	if err != nil {
		return nil, ciCopyFenceMarker{}, err
	}
	if pool == nil || pool.epoch != epoch {
		next := &ciCopyFence{epoch: epoch}
		if c.ciCopyFence.CompareAndSwap(pool, next) {
			pool = next
		} else {
			pool = c.ciCopyFence.Load()
		}
	}
	return pool, marker, nil
}

func (c *Client) newCICopyFenceMarker(ctx context.Context, epoch int64) (ciCopyFenceMarker, error) {
	key := id.New()
	subject := cievidence.CopiesFenceSubjectPrefix + key
	seq, err := c.PublishStoredOnceWithin(ctx, contracts.Envelope{
		EventID: key, Source: "envoy", SourceEventID: key, Topic: subject, Payload: "{}",
	}, ciCopyStream)
	if err != nil {
		return ciCopyFenceMarker{}, err
	}
	data, err := json.Marshal(nats.StreamInfoRequest{SubjectsFilter: subject})
	if err != nil {
		return ciCopyFenceMarker{}, err
	}
	stored, err := askLeader(ctx, c, leadersAnswer[bool], func(ctx context.Context) (bool, error) {
		return c.ciCopyFenceStored(ctx, data, subject, epoch)
	})
	if err != nil {
		return ciCopyFenceMarker{}, err
	}
	if !stored {
		return ciCopyFenceMarker{}, fmt.Errorf("CI copy stream did not confirm a write fence in epoch %d", epoch)
	}
	return ciCopyFenceMarker{subject: subject, sequence: seq}, nil
}

// ciCopyFenceStored asks the copy stream whether its incarnation epoch holds one message on the
// fence marker's subject. Only the stream's leader's answer counts: a copy that is behind can answer
// while its group has no leader, without the newest writes, so another answer fails with
// ErrNotFromLeader and askLeader asks again.
func (c *Client) ciCopyFenceStored(ctx context.Context, data []byte, subject string, epoch int64) (bool, error) {
	reply, err := c.requestStoreStep(ctx, "$JS.API.STREAM.INFO."+ciCopyStream, data)
	if err != nil {
		return false, err
	}
	var info struct {
		Created time.Time `json:"created"`
		Config  struct {
			Replicas int `json:"num_replicas"`
		} `json:"config"`
		State struct {
			Subjects map[string]uint64 `json:"subjects"`
		} `json:"state"`
		Cluster *jetstream.ClusterInfo `json:"cluster"`
		Error   *jetstream.APIError    `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &info); err != nil {
		return false, err
	}
	if info.Error != nil {
		return false, fmt.Errorf("bus: read the write fence of %s: %w", ciCopyStream, info.Error)
	}
	if err := answeredByLeader(info.Cluster, info.Config.Replicas); err != nil {
		return false, fmt.Errorf("bus: read the write fence of %s: %w", ciCopyStream, err)
	}
	return StreamEpoch(info.Created) == epoch && info.State.Subjects[subject] == 1, nil
}

func (c *Client) publishFencedCICopy(ctx context.Context, item contracts.Envelope, msgID string, epoch int64) (StoredAck, error) {
	// The sequence check uses a subject observed in this stream, so the publish
	// can omit Nats-Expected-Stream and fit within the original relay limit.
	header := nats.Header{}
	for attempt := 0; ; attempt++ {
		pool, marker, err := c.checkoutCICopyFence(ctx, epoch, attempt > 0)
		if err != nil {
			return StoredAck{}, err
		}
		header.Set(nats.ExpectedLastSubjSeqHdr, strconv.FormatUint(marker.sequence, 10))
		header.Set(jetstream.ExpectedLastSubjSeqSubjHeader, marker.subject)
		ack, err := c.publishAckOnAs(ctx, item.Topic, item, true, header, msgID)
		if ciCopyFenceErrorCode(err) == jetstream.JSErrCodeStreamWrongLastSequenceConstant {
			if pause := c.ownClock().Sleep(ctx, time.Millisecond); pause != nil {
				return StoredAck{}, err
			}
			ack, err = c.publishAckOnAs(ctx, item.Topic, item, true, header, msgID)
		}
		switch ciCopyFenceErrorCode(err) {
		case jetstream.JSErrCodeStreamWrongLastSequence, jetstream.JSErrCodeStreamWrongLastSequenceConstant:
		default:
			if pool.epoch == epoch && !errors.Is(err, ErrUnacknowledged) {
				pool.put(marker)
			}
			return ack, err
		}
		if attempt > 0 {
			return StoredAck{}, err
		}
	}
}

func ciCopyFenceErrorCode(err error) jetstream.ErrorCode {
	var apiErr *nats.APIError
	if errors.As(err, &apiErr) {
		return jetstream.ErrorCode(apiErr.ErrorCode)
	}
	return 0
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
			MaxAge   time.Duration `json:"max_age"`
			Subjects []string      `json:"subjects"`
			Replicas int           `json:"num_replicas"`
		} `json:"config"`
		State struct {
			FirstSeq  uint64    `json:"first_seq"`
			FirstTime time.Time `json:"first_ts"`
			LastSeq   uint64    `json:"last_seq"`
			LastTime  time.Time `json:"last_ts"`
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
	if fromLeader {
		if err := answeredByLeader(response.Cluster, response.Config.Replicas); err != nil {
			return NotificationStreamState{}, fmt.Errorf("bus: read the info of %s: %w", stream, err)
		}
	}
	return NotificationStreamState{
		FirstSeq: response.State.FirstSeq, LastSeq: response.State.LastSeq,
		FirstTime: response.State.FirstTime, LastTime: response.State.LastTime,
		Epoch: StreamEpoch(response.Created), Now: response.Now, MaxAge: response.Config.MaxAge,
		Replicas: response.Config.Replicas, FromLeader: answeredByLeader(response.Cluster, response.Config.Replicas) == nil,
		Subjects: response.Config.Subjects,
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
		return time.Time{}, otherSequence(seq, message.Sequence)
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
				Time time.Time `json:"time"`
			} `json:"message"`
			Error *jetstream.APIError `json:"error"`
		}
		if err := json.Unmarshal(reply.Data, &response); err != nil {
			return time.Time{}, false, fmt.Errorf("bus: read the first message of %s under %s above %d: %w", Stream, filter, seq, err)
		}
		if response.Error != nil {
			eventline.APIErrorCode("Client.FirstStoredAfter", "STREAM.MSG.GET", int(response.Error.ErrorCode))
		}
		switch {
		case response.Error != nil && LeaderReturnedNoMessage(response.Error):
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

// CICopyDeliveryRetained reads at most limit copies under filter in (after, through].
// An incomplete scan cannot rule out another retained copy of the delivery.
// An empty interval still checks that the caller's scoped copy read works.
func (c *Client) CICopyDeliveryRetained(ctx context.Context, filter string, after, through uint64, delivery string, limit int) (found, complete bool, err error) {
	const stream = cievidence.CopiesStream
	if after >= through {
		answer, err := c.readExactSequence(ctx, stream, through)
		err = errors.Join(err, answer.err)
		return false, err == nil, err
	}
	for seq, read := after, 0; seq < through; read++ {
		if read == limit {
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
		if json.Unmarshal(response.Message.Data, &envelope) == nil && envelope.SourceEventID == delivery {
			return true, true, nil
		}
		seq = response.Message.Sequence
	}
	return false, true, nil
}
