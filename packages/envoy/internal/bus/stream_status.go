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
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/topology"
)

// errIncompleteSubjectList is a page of a stream's subject list that cannot be a page of one sorted
// list of one stream: a page short of the end that lists fewer than two subjects, or a page of
// another stream than the first page's (everySubject).
var errIncompleteSubjectList = errors.New("the stream's subject list did not add up to one list")

// StreamStatus is one stream's state as its leader answers it: its identity (ID, the
// StreamIDMetadataKey metadata it carries, empty for a stream that carries none), when it was
// created, the first and last sequences it holds, its stored bytes (Bytes), how many sequences its
// leader reports lost (LostMessages, the length of state.lost.msgs), its configuration
// metadata (Metadata), the largest message it takes (MaxMessageSize, 0 or less for the server's
// max payload), whether it allows a per-message TTL (Nats-TTL), whether it denies the delete of a
// message (DeniesDeletes) and a purge (DeniesPurges), the age past which it drops a message
// (MaxAge, 0 for no age limit), the streams it sources (Sources), the answering server's clock as
// it gathered the answer (ServerTime, the reply's ts), and, for a read under a filter, the count of
// messages it holds on each subject under that filter. A bucket's status is its stream's,
// KV_<bucket>.
type StreamStatus struct {
	ID               string
	Created          time.Time
	FirstSequence    uint64
	LastSequence     uint64
	Bytes            uint64
	LostMessages     uint64
	Metadata         map[string]string
	MaxMessageSize   int32
	MaxAge           time.Duration
	AllowsMessageTTL bool
	DeniesDeletes    bool
	DeniesPurges     bool
	MaxAge           time.Duration
	Sources          []StreamSource
	Peers            []PeerActivity
	ServerTime       time.Time
	Subjects         map[string]uint64
}

// PeerActivity is one replica of a stream other than its leader: its server name and how long ago
// the leader last heard from it (cluster.replicas[].active).
type PeerActivity struct {
	Name   string
	Active time.Duration
}

// StreamSource is one stream a stream sources, the durable consumer it sources through, "" for a
// source that names none, the external API prefix it reaches the stream's account through
// (sources[].external.api), "" for a stream of its own account, and Progress, the origin sequence
// of the last message the stream stored from it (sources[].seq), 0 where the leader reports none:
// every message of the source at or below Progress was stored or passed over. The leader's answer
// names no consumer beside a sequence, so where the stream has more than one source of that name,
// each takes the least sequence of them.
type StreamSource struct {
	Name      string
	Consumer  string
	APIPrefix string
	Progress  uint64
}

// streamPageConfig is what StreamStatus reads of the configuration a STREAM.INFO answer carries
// (subjectsPage), the metadata that holds the stream's identity (subjectsPage.id) among it. MaxAge
// is JetStream's max_age, in nanoseconds, 0 and an omitted field alike meaning no age limit.
type streamPageConfig struct {
	MaxMsgSize  int32             `json:"max_msg_size"`
	MaxAge      time.Duration     `json:"max_age"`
	AllowMsgTTL bool              `json:"allow_msg_ttl"`
	DenyDelete  bool              `json:"deny_delete"`
	DenyPurge   bool              `json:"deny_purge"`
	MaxAge      time.Duration     `json:"max_age"`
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
}

// StreamStatus reads stream's state from its leader: one STREAM.INFO for an empty filter, and for a
// non-empty filter (wildcards allowed) one STREAM.INFO for each page of the subjects under it, each
// page asked as StoredKeys asks its own (everySubject), so a subject added or removed between two
// pages costs no subject the stream held throughout. Every field but Subjects is the first page's,
// one answer of one moment, so the identity and the last sequence it reads belong together, and
// every later page must be of the stream the first page was (everySubject).
//
// Each page is taken from the stream's leader alone: an answer from a copy that is not the leader,
// by the cluster it names (answeredByLeader), as one of its members answers while the stream has
// no leader, is an error, never a status. A stream that does not exist is ErrNoStream, the
// server's answer. A stream name that would not stay one token of the request's subject, or a
// filter a read cannot filter on, is ErrInvalidSubject, refused before anything is sent. A refusal
// of the send while nats.go reconnects the connection is ErrReconnecting. ctx bounds every page;
// one carrying no deadline is bounded by the client's request wait (jetStreamWait), and one of
// AskAgain has each page asked again.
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
	ctx, cancel := c.requestBoundAs(ctx, TimedRequest{Op: TimedInfo, Subject: stream})
	defer cancel()
	status, err := streamStatusOf(filter, func(offset int) (subjectsPage, error) {
		return askLeader(ctx, func(ctx context.Context) (subjectsPage, error) {
			if err := c.connectionReady(ctx, conn); err != nil {
				return subjectsPage{}, err
			}
			page, err := streamStatusPageAt(ctx, conn, stream, filter, offset)
			if err != nil {
				return subjectsPage{}, c.readConnectionError(err)
			}
			return page, nil
		})
	})
	if err != nil {
		return StreamStatus{}, named(err)
	}
	return status, nil
}

// streamStatusOf is the StreamStatus that the pages read answers make: the first page's alone for
// an empty filter, and for a filter the first page's with every subject of every page under it
// (everySubject). A later page of another stream than the first page's, as a stream deleted and
// made again, or restored, between two pages is, ends the read with an error wrapping
// errIncompleteSubjectList, never a status that lists one stream's subjects under another's
// identity and tail.
func streamStatusOf(filter string, read func(offset int) (subjectsPage, error)) (StreamStatus, error) {
	if filter == "" {
		page, err := read(0)
		if err != nil {
			return StreamStatus{}, err
		}
		return page.status(), nil
	}
	var first *subjectsPage
	subjects := map[string]uint64{}
	err := everySubject(func(offset int) (subjectsPage, error) {
		page, err := read(offset)
		if err == nil && first == nil {
			first = &page
		}
		return page, err
	}, errIncompleteSubjectList, func(subject string, count uint64) error {
		subjects[subject] = count
		return nil
	})
	if err != nil {
		return StreamStatus{}, err
	}
	status := first.status()
	status.Subjects = subjects
	return status, nil
}

// streamStatusPageAt is stream's STREAM.INFO from offset on of its subjects under filter (none for
// an empty filter), asked within ctx on conn and taken from the stream's leader alone
// (answeredByLeader). The server's error answer is named by streamAnswer.
func streamStatusPageAt(ctx context.Context, conn *nats.Conn, stream, filter string, offset int) (subjectsPage, error) {
	body, err := json.Marshal(struct {
		SubjectsFilter string `json:"subjects_filter,omitempty"`
		Offset         int    `json:"offset,omitempty"`
	}{filter, offset})
	if err != nil {
		return subjectsPage{}, err
	}
	reply, _, err := Bounded(ctx, nil, func() (*nats.Msg, error) {
		return conn.RequestWithContext(ctx, jsAPI("STREAM.INFO", stream), body)
	})
	if err != nil {
		return subjectsPage{}, Reconnecting(err)
	}
	var page subjectsPage
	if err := json.Unmarshal(reply.Data, &page); err != nil {
		return subjectsPage{}, fmt.Errorf("decode the stream's answer: %w", err)
	}
	if page.Error != nil {
		return subjectsPage{}, streamAnswer(page.Error)
	}
	if page.State == nil || page.Config == nil {
		return subjectsPage{}, errors.New("the stream's answer holds no state or no configuration")
	}
	if err := answeredByLeader(page.Cluster); err != nil {
		return subjectsPage{}, err
	}
	return page, nil
}

// status is the StreamStatus page holds, with no subjects: a page streamStatusPageAt took, which
// holds a configuration.
func (page *subjectsPage) status() StreamStatus {
	progress := map[string]uint64{}
	for _, source := range page.Sources {
		if least, seen := progress[source.Name]; !seen || source.Seq < least {
			progress[source.Name] = source.Seq
		}
	}
	var sources []StreamSource
	for _, source := range page.Config.Sources {
		consumer, apiPrefix := "", ""
		if source.Consumer != nil {
			consumer = source.Consumer.Name
		}
		if source.External != nil {
			apiPrefix = source.External.API
		}
		sources = append(sources, StreamSource{Name: source.Name, Consumer: consumer, APIPrefix: apiPrefix, Progress: progress[source.Name]})
	}
	var peers []PeerActivity
	if page.Cluster != nil {
		peers = make([]PeerActivity, len(page.Cluster.Replicas))
		for i, peer := range page.Cluster.Replicas {
			peers[i] = PeerActivity{Name: peer.Name, Active: peer.Active}
		}
	}
	var lost uint64
	if page.State.Lost != nil {
		lost = uint64(len(page.State.Lost.Msgs))
	}
	return StreamStatus{
		ID:               page.id(),
		Created:          page.Created,
		FirstSequence:    page.State.FirstSeq,
		LastSequence:     page.State.LastSeq,
		Bytes:            page.State.Bytes,
		LostMessages:     lost,
		Metadata:         page.Config.Metadata,
		MaxMessageSize:   page.Config.MaxMsgSize,
		MaxAge:           page.Config.MaxAge,
		AllowsMessageTTL: page.Config.AllowMsgTTL,
		DeniesDeletes:    page.Config.DenyDelete,
		DeniesPurges:     page.Config.DenyPurge,
		MaxAge:           page.Config.MaxAge,
		Sources:          sources,
		Peers:            peers,
		ServerTime:       page.TimeStamp,
	}
}

// ConsumerSettings is how a durable delivers, as its configuration sets it: its acknowledgement
// wait, its limits on pending acknowledgements (MaxAckPending) and deliveries per message
// (MaxDeliver), whether its readers pull from it (Pull), which they do from a durable that names no
// deliver subject; whether it takes an explicit acknowledgement of each message (AckExplicit);
// whether it delivers from the first message under its filter the stream holds (DeliverAll), its
// deliver policy all; and its filters (FilterSubjects), its one filter_subject or each of its
// filter_subjects in the order its configuration lists them, none for a durable of no filter.
type ConsumerSettings struct {
	AckWait        time.Duration
	MaxAckPending  int
	MaxDeliver     int
	Pull           bool
	AckExplicit    bool
	DeliverAll     bool
	FilterSubjects []string
}

// DeclaredConsumerSettings is the ConsumerSettings a durable's declaration sets (topology.Consumer),
// mapped as ConsumerState maps what a durable's leader answers, so a declared durable compares with
// the one the server holds field by field (Equal).
func DeclaredConsumerSettings(consumer topology.Consumer) ConsumerSettings {
	return consumerSettingsOf(consumer.Config)
}

func consumerSettingsOf(config nats.ConsumerConfig) ConsumerSettings {
	filters := config.FilterSubjects
	if config.FilterSubject != "" {
		filters = []string{config.FilterSubject}
	}
	return ConsumerSettings{
		AckWait:        config.AckWait,
		MaxAckPending:  config.MaxAckPending,
		MaxDeliver:     config.MaxDeliver,
		Pull:           config.DeliverSubject == "",
		AckExplicit:    config.AckPolicy == nats.AckExplicitPolicy,
		DeliverAll:     config.DeliverPolicy == nats.DeliverAllPolicy,
		FilterSubjects: filters,
	}
}

// Equal reports whether s and other are the same settings, with the same filters in the same
// order.
func (s ConsumerSettings) Equal(other ConsumerSettings) bool {
	return s.AckWait == other.AckWait && s.MaxAckPending == other.MaxAckPending && s.MaxDeliver == other.MaxDeliver &&
		s.Pull == other.Pull && s.AckExplicit == other.AckExplicit && s.DeliverAll == other.DeliverAll &&
		slices.Equal(s.FilterSubjects, other.FilterSubjects)
}

// ConsumerState is what one durable's leader answers of it: how it delivers (ConsumerSettings), the
// count of messages under its filter it has yet to deliver (Pending), and the stream sequences of
// the last message it delivered (Delivered) and of the last below which every message is
// acknowledged (AckFloor).
type ConsumerState struct {
	ConsumerSettings
	Pending   uint64
	Delivered uint64
	AckFloor  uint64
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
	reply, _, err := Bounded(ctx, nil, func() (*nats.Msg, error) {
		return conn.RequestWithContext(ctx, jsAPI("CONSUMER.INFO", stream, durable), nil)
	})
	if err != nil {
		return ConsumerState{}, named(c.readConnectionError(err))
	}
	var info struct {
		Error *jetstream.APIError `json:"error,omitempty"`
		*nats.ConsumerInfo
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
	return ConsumerState{
		ConsumerSettings: consumerSettingsOf(info.Config),
		Pending:          info.NumPending,
		Delivered:        info.Delivered.Stream,
		AckFloor:         info.AckFloor.Stream,
	}, nil
}
