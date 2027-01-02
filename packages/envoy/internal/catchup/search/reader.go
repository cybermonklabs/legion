package search

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/natsconn"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

const (
	makeWithin   = 5 * time.Second
	removeWithin = 2 * time.Second
	removeAgain  = time.Second
	readerLasts  = time.Minute
)

var errNotNew = errors.New("the new reader has the state of an earlier one")

type readers interface {
	open(ctx context.Context, name string, from uint64, filters []string) (reader, error)
	remove(ctx context.Context, name string) error
}

type reader interface {
	waits() bool
	pull(ctx context.Context, most int, wait time.Duration) ([]entry, error)
}

type entry struct {
	Message
	at      time.Time
	count   uint64
	pending uint64
}

func (s *Searcher) take(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	free := !s.inUse[name]
	s.inUse[name] = true
	return free
}

func (s *Searcher) free(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.inUse, name)
}

func (r *run) removed(ctx context.Context, name string) bool {
	ctx, cancel := r.clock.WithTimeout(ctx, removeWithin)
	defer cancel()
	err := r.readers.remove(ctx, name)
	return err == nil || errors.Is(err, jetstream.ErrConsumerNotFound)
}

func (r *run) letGo(ctx context.Context) {
	r.made = slices.DeleteFunc(r.made, func(name string) bool {
		gone := r.removed(ctx, name)
		if gone {
			r.free(name)
		}
		return gone
	})
}

func (r *run) open(ctx context.Context, from uint64, filters []string) (reader, error) {
	r.letGo(ctx)
	ctx, cancel := r.clock.WithTimeout(ctx, makeWithin)
	defer cancel()
	for _, name := range topology.CatchupTopicDurables() {
		if !r.take(name) {
			continue
		}
		made, err := r.readers.open(ctx, name, from, filters)
		if errors.Is(err, jetstream.ErrConsumerExists) {
			r.free(name)
			continue
		}
		r.made = append(r.made, name)
		if errors.Is(err, errNotNew) {
			r.letGo(ctx)
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("search: make the reader %s: %w", name, err)
		}
		return made, nil
	}
	return nil, ErrBusy
}

func (r *run) cleanup(ctx context.Context) {
	ctx, cancel := r.clock.WithTimeout(ctx, readerLasts)
	defer cancel()
	for _, name := range r.made {
		for !r.removed(ctx, name) && r.clock.Sleep(ctx, removeAgain) == nil {
		}
		r.free(name)
	}
}

type natsReaders struct {
	conn   *nats.Conn
	js     jetstream.JetStream
	logger *slog.Logger
	clock  clock.Clock
}

type natsReader struct {
	natsReaders
	own     *natsconn.OwnDeliveries
	pending uint64
}

func (n natsReaders) open(ctx context.Context, name string, from uint64, filters []string) (reader, error) {
	config := jetstream.ConsumerConfig{
		Name:              name,
		Metadata:          map[string]string{"envoy_search": rand.Text()},
		DeliverPolicy:     jetstream.DeliverByStartSequencePolicy,
		OptStartSeq:       from,
		FilterSubjects:    filters,
		HeadersOnly:       len(filters) == 0,
		AckPolicy:         jetstream.AckNonePolicy,
		Replicas:          1,
		MemoryStorage:     true,
		InactiveThreshold: readerLasts,
	}
	made, err := n.js.CreateConsumer(ctx, bus.Stream, config)
	eventline.APIError("search.open", "CONSUMER.CREATE", err)
	if err != nil {
		return nil, err
	}
	info := made.CachedInfo()
	if info.Delivered.Consumer != 0 || info.AckFloor.Consumer != 0 {
		return nil, errNotNew
	}
	return natsReader{natsReaders: n, own: natsconn.NewOwnDeliveries(bus.Stream, name, n.logger, n.clock), pending: info.NumPending}, nil
}

func (n natsReaders) remove(ctx context.Context, name string) error {
	err := n.js.DeleteConsumer(ctx, bus.Stream, name)
	eventline.APIError("search.remove", "CONSUMER.DELETE", err)
	return err
}

func (n natsReader) waits() bool { return n.pending > 0 }

func (n natsReader) pull(ctx context.Context, most int, wait time.Duration) ([]entry, error) {
	var entries []entry
	_, err := bus.PullOwn(ctx, n.conn, n.clock, n.own, most, wait, func(msg *nats.Msg, meta *nats.MsgMetadata) {
		entries = append(entries, entry{
			Message: Message{Seq: meta.Sequence.Stream, Subject: msg.Subject, Header: msg.Header, Data: msg.Data, StoredAt: meta.Timestamp},
			at:      n.clock.Now(),
			count:   meta.Sequence.Consumer,
			pending: meta.NumPending,
		})
	})
	return entries, err
}
