// What a service reads of a stream or a durable it names, from the stream's leader: StreamStatus
// (its identity, its sequences, its limits and the message count of each subject under a filter)
// and ConsumerState (a durable's acknowledgement wait, how far it has delivered and been
// acknowledged, and how it delivers). The catch-up service reads them at its start, to check the
// stores it needs, and on each read, for the identity and the tail of the stream it reads.

package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// errIncompleteSubjectList is a page of a stream's subject list that cannot be a page of one sorted
// list: a page short of the end that lists fewer than two subjects (StreamStatus, everySubject).
var errIncompleteSubjectList = errors.New("the stream's subject list did not add up to one list")

// StreamStatus is one stream's state as its leader answers it: its identity (ID, the
// StreamIDMetadataKey metadata it carries, empty for a stream that carries none), when it was
// created, the first and last sequences it holds, its stored bytes (Bytes), its configuration
// metadata (Metadata), the largest message it takes (MaxMessageSize, 0 or less for the server's
// max payload), whether it allows a per-message TTL (Nats-TTL), whether it refuses a delete of one
// message (DenyDelete) and a purge (DenyPurge), the streams it sources (Sources), when the leader
// built the answer by its own clock (ServerTime, the answer's ts, zero from a server that sends
// none), and, for a read under a filter, the count of messages it holds on each subject under that
// filter. A bucket's status is its stream's, KV_<bucket>.
type StreamStatus struct {
	ID               string
	Created          time.Time
	FirstSequence    uint64
	LastSequence     uint64
	Bytes            uint64
	Metadata         map[string]string
	MaxMessageSize   int32
	AllowsMessageTTL bool
	DenyDelete       bool
	DenyPurge        bool
	Sources          []StreamSource
	ServerTime       time.Time
	Subjects         map[string]uint64
}

// StreamSource is one stream a stream sources, the durable consumer it sources through, "" for a
// source that names none, and the external API prefix it reaches the stream's account through
// (sources[].external.api), "" for a stream of its own account.
type StreamSource struct {
	Name      string
	Consumer  string
	APIPrefix string
}

// streamStatusPage is one STREAM.INFO answer StreamStatus reads: the page of the stream's subject
// list it holds (subjectsPage) beside the stream's creation and configuration, and the leader's
// time of the answer.
type streamStatusPage struct {
	subjectsPage
	Created    time.Time `json:"created"`
	ServerTime time.Time `json:"ts"`
	Config     *struct {
		MaxMsgSize  int32             `json:"max_msg_size"`
		AllowMsgTTL bool              `json:"allow_msg_ttl"`
		DenyDelete  bool              `json:"deny_delete"`
		DenyPurge   bool              `json:"deny_purge"`
		Metadata    map[string]string `json:"metadata"`
		Sources     []struct {
			Name     string `json:"name"`
			Consumer *struct {
				Name string `json:"name"`
			} `json:"consumer,omitempty"`
			External *struct {
				API string `json:"api"`
			} `json:"external,omitempty"`
		} `json:"sources"`
	} `json:"config,omitempty"`
}

// StreamStatus reads stream's state from its leader: one STREAM.INFO for an empty filter, and for a
// non-empty filter (wildcards allowed) one STREAM.INFO for each page of the subjects under it, each
// page asked as StoredKeys asks its own (everySubject), so a subject added or removed between two
// pages costs no subject the stream held throughout. Every field but Subjects is the first page's,
// one answer of one moment, so the identity and the last sequence it reads belong together.
//
// Each page is taken from the stream's leader alone: an answer from a copy that is not the leader,
// by the cluster it names (answeredByLeader), as one of its members answers while the stream has
// no leader, is an error, never a status. A stream that does not exist is ErrNoStream, the
// server's answer. A stream name that would not stay one token of the request's subject, or a
// filter a read cannot filter on, is ErrInvalidSubject, refused before anything is sent. A refusal
// of the send while nats.go reconnects the connection is ErrReconnecting. ctx bounds every page;
// one carrying no deadline is bounded by the client's request wait (jetStreamWait).
func (c *Client) StreamStatus(ctx context.Context, stream, filter string) (StreamStatus, error) {
	named := func(err error) error {
		if filter == "" {
			return fmt.Errorf("bus: read the state of stream %s from its leader: %w", stream, err)
		}
		return fmt.Errorf("bus: read the state of stream %s with its subjects under %s from its leader: %w", stream, filter, err)
	}
	if err := checkName("stream", stream); err != nil {
		return StreamStatus{}, named(err)
	}
	if filter != "" {
		if err := CheckFilterSubject(filter); err != nil {
			return StreamStatus{}, named(err)
		}
	}
	conn, err := c.liveConnection()
	if err != nil {
		return StreamStatus{}, named(err)
	}
	ctx, cancel := c.requestBound(ctx)
	defer cancel()
	var first *streamStatusPage
	read := func(offset int) (subjectsPage, error) {
		if err := c.connectionReady(ctx, conn); err != nil {
			return subjectsPage{}, err
		}
		page, err := streamStatusPageAt(ctx, conn, stream, filter, offset)
		if err != nil {
			return subjectsPage{}, c.readConnectionError(err)
		}
		if first == nil {
			first = &page
		}
		return page.subjectsPage, nil
	}
	if filter == "" {
		if _, err := read(0); err != nil {
			return StreamStatus{}, named(err)
		}
		return first.status(), nil
	}
	subjects := map[string]uint64{}
	err = everySubject(read, errIncompleteSubjectList, func(subject string, count uint64) error {
		subjects[subject] = count
		return nil
	})
	if err != nil {
		return StreamStatus{}, named(err)
	}
	status := first.status()
	status.Subjects = subjects
	return status, nil
}

// streamStatusPageAt is stream's STREAM.INFO from offset on of its subjects under filter (none for
// an empty filter), asked within ctx on conn and taken from the stream's leader alone
// (answeredByLeader). The server's error answer is named by streamAnswer.
func streamStatusPageAt(ctx context.Context, conn *nats.Conn, stream, filter string, offset int) (streamStatusPage, error) {
	body, err := json.Marshal(struct {
		SubjectsFilter string `json:"subjects_filter,omitempty"`
		Offset         int    `json:"offset,omitempty"`
	}{filter, offset})
	if err != nil {
		return streamStatusPage{}, err
	}
	reply, err := conn.RequestWithContext(ctx, jsAPI("STREAM.INFO", stream), body)
	if err != nil {
		return streamStatusPage{}, Reconnecting(err)
	}
	var page streamStatusPage
	if err := json.Unmarshal(reply.Data, &page); err != nil {
		return streamStatusPage{}, fmt.Errorf("decode the stream's answer: %w", err)
	}
	if page.Error != nil {
		return streamStatusPage{}, streamAnswer(page.Error)
	}
	if page.State == nil || page.Config == nil {
		return streamStatusPage{}, errors.New("the stream's answer holds no state or no configuration")
	}
	if err := answeredByLeader(page.Cluster); err != nil {
		return streamStatusPage{}, err
	}
	return page, nil
}

// status is the StreamStatus page holds, with no subjects.
func (page *streamStatusPage) status() StreamStatus {
	var sources []StreamSource
	for _, source := range page.Config.Sources {
		consumer, apiPrefix := "", ""
		if source.Consumer != nil {
			consumer = source.Consumer.Name
		}
		if source.External != nil {
			apiPrefix = source.External.API
		}
		sources = append(sources, StreamSource{Name: source.Name, Consumer: consumer, APIPrefix: apiPrefix})
	}
	return StreamStatus{
		ID:               page.Config.Metadata[StreamIDMetadataKey],
		Created:          page.Created,
		FirstSequence:    page.State.FirstSeq,
		LastSequence:     page.State.LastSeq,
		Bytes:            page.State.Bytes,
		Metadata:         page.Config.Metadata,
		MaxMessageSize:   page.Config.MaxMsgSize,
		AllowsMessageTTL: page.Config.AllowMsgTTL,
		DenyDelete:       page.Config.DenyDelete,
		DenyPurge:        page.Config.DenyPurge,
		Sources:          sources,
		ServerTime:       page.ServerTime,
	}
}

// ConsumerState is what one durable's leader answers of it: its acknowledgement wait, its limits on
// pending acknowledgements (MaxAckPending) and deliveries per message (MaxDeliver), the count of
// messages under its filter it has yet to deliver (Pending), the stream sequences of the last
// message it delivered (Delivered) and of the last below which every message is acknowledged
// (AckFloor), and how it delivers: whether its readers pull from it (Pull), which they do from a
// durable that names no deliver subject; whether it takes an explicit acknowledgement of each
// message (AckExplicit); and its filters (FilterSubjects), its one filter_subject or each of its
// filter_subjects in the order its configuration lists them, none for a durable of no filter.
type ConsumerState struct {
	AckWait        time.Duration
	MaxAckPending  int
	MaxDeliver     int
	Pending        uint64
	Delivered      uint64
	AckFloor       uint64
	Pull           bool
	AckExplicit    bool
	FilterSubjects []string
}

// ConsumerState reads the durable named durable of stream: one CONSUMER.INFO, which the durable's
// leader answers. A durable the stream does not hold is ErrNoConsumer, and a stream that does not
// exist ErrNoStream, each the server's answer. A stream or durable name that would not stay one
// token of the request's subject is ErrInvalidSubject, refused before anything is sent. A refusal
// of the send while nats.go reconnects the connection is ErrReconnecting. ctx bounds the read; one
// carrying no deadline is bounded by the client's request wait (jetStreamWait).
func (c *Client) ConsumerState(ctx context.Context, stream, durable string) (ConsumerState, error) {
	named := func(err error) error {
		return fmt.Errorf("bus: read the durable %s of stream %s: %w", durable, stream, err)
	}
	if err := checkName("stream", stream); err != nil {
		return ConsumerState{}, named(err)
	}
	if err := checkName("durable", durable); err != nil {
		return ConsumerState{}, named(err)
	}
	conn, err := c.liveConnection()
	if err != nil {
		return ConsumerState{}, named(err)
	}
	ctx, cancel := c.requestBound(ctx)
	defer cancel()
	if err := c.connectionReady(ctx, conn); err != nil {
		return ConsumerState{}, named(err)
	}
	reply, err := conn.RequestWithContext(ctx, jsAPI("CONSUMER.INFO", stream, durable), nil)
	if err != nil {
		return ConsumerState{}, named(c.readConnectionError(err))
	}
	var info struct {
		Error *jetstream.APIError `json:"error,omitempty"`
		*jetstream.ConsumerInfo
	}
	if err := json.Unmarshal(reply.Data, &info); err != nil {
		return ConsumerState{}, named(fmt.Errorf("decode the durable's answer: %w", err))
	}
	if info.Error != nil {
		return ConsumerState{}, named(streamAnswer(info.Error))
	}
	if info.ConsumerInfo == nil {
		return ConsumerState{}, named(errors.New("the durable's answer holds no state"))
	}
	filters := info.Config.FilterSubjects
	if info.Config.FilterSubject != "" {
		filters = []string{info.Config.FilterSubject}
	}
	return ConsumerState{
		AckWait:        info.Config.AckWait,
		MaxAckPending:  info.Config.MaxAckPending,
		MaxDeliver:     info.Config.MaxDeliver,
		Pending:        info.NumPending,
		Delivered:      info.Delivered.Stream,
		AckFloor:       info.AckFloor.Stream,
		Pull:           info.Config.DeliverSubject == "",
		AckExplicit:    info.Config.AckPolicy == jetstream.AckExplicitPolicy,
		FilterSubjects: filters,
	}, nil
}
