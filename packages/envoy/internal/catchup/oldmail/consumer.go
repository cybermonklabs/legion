package oldmail

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsconn"
	"github.com/sjawhar/envoy/topology"
)

const (
	asksFor  = 2 * time.Second
	pullsFor = 2 * time.Second
)

var (
	errNoConsumer = errors.New("oldmail: the declared consumer is not there")
	errSilent     = errors.New("no server ended the pull")
)

type wire interface {
	leads(ctx context.Context) (lead, error)
	resets(ctx context.Context, from uint64) error
	pulls(ctx context.Context, most int, within time.Duration, take func(delivery)) error
	handsOver(ctx context.Context, to string) error
}

type lead struct {
	server string
	since  time.Time
	others []*nats.PeerInfo
}

func (l lead) is(before lead) bool {
	dated := !l.since.IsZero() || len(l.others)+len(before.others) == 0
	return dated && l.server == before.server && l.since.Equal(before.since)
}

type delivery struct {
	number    uint64
	delivered uint64
	storedAt  time.Time
	msg       *nats.Msg
}

type consumer struct {
	conn   *nats.Conn
	places *stores.Places
	clock  clock.Clock
	own    *natsconn.OwnDeliveries
	open   time.Time
}

func (c *consumer) asks(ctx context.Context, call string, body, answer any) error {
	ctx, cancel := clock.WithShownTimeout(c.clock, ctx, asksFor)
	defer cancel()
	var data []byte
	if body != nil {
		var err error
		if data, err = json.Marshal(body); err != nil {
			return err
		}
	}
	reply, err := stores.Request(ctx, c.conn, c.places, stores.Backlog, func() (*nats.Msg, error) {
		return bus.RequestConfirmedOnConn(ctx, c.conn, "$JS.API.CONSUMER."+call+"."+native.MailboxStream+"."+topology.CatchupOldMailDurable, data)
	})
	if err != nil {
		return fmt.Errorf("oldmail: %s: %w", call, err)
	}
	var refused struct {
		Error *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &refused); err != nil {
		return fmt.Errorf("oldmail: %s: %w", call, err)
	}
	if refused.Error != nil {
		eventline.APIErrorCode("oldmail.consumer.asks", "CONSUMER."+call, int(refused.Error.ErrorCode))
		if code := refused.Error.ErrorCode; code == jetstream.JSErrCodeConsumerNotFound || code == jetstream.JSErrCodeStreamNotFound {
			return errNoConsumer
		}
		return fmt.Errorf("oldmail: %s: %w", call, refused.Error)
	}
	return json.Unmarshal(reply.Data, answer)
}

func (c *consumer) leads(ctx context.Context) (lead, error) {
	var info nats.ConsumerInfo
	if err := c.asks(ctx, "INFO", nil, &info); err != nil {
		return lead{}, err
	}
	if info.Cluster == nil {
		return lead{}, nil
	}
	at := lead{server: info.Cluster.Leader, others: info.Cluster.Replicas}
	if info.Cluster.LeaderSince != nil {
		at.since = *info.Cluster.LeaderSince
	}
	return at, nil
}

func (c *consumer) resets(ctx context.Context, from uint64) error {
	if err := c.clock.Sleep(ctx, c.open.Sub(c.clock.Now())); err != nil {
		return err
	}
	return c.asks(ctx, "RESET", map[string]uint64{"seq": from}, &struct{}{})
}

func (c *consumer) pulls(ctx context.Context, most int, within time.Duration, take func(delivery)) error {
	place, err := c.places.Take(ctx, stores.Backlog)
	if err != nil {
		return err
	}
	defer place.Release()
	ends := c.clock.Now().Add(within)
	over, err := bus.PullOwn(ctx, c.conn, c.clock, c.own, most, within, func(msg *nats.Msg, meta *nats.MsgMetadata) {
		take(delivery{number: meta.Sequence.Stream, delivered: meta.Sequence.Consumer, storedAt: meta.Timestamp, msg: msg})
	})
	if err == nil && !over {
		err = errSilent
	}
	if err != nil {
		c.open = ends
		return fmt.Errorf("oldmail: pull: %w", err)
	}
	return nil
}

func (c *consumer) handsOver(ctx context.Context, to string) error {
	return c.asks(ctx, "LEADER.STEPDOWN", map[string]any{"placement": map[string]string{"preferred": to}}, &struct{}{})
}
