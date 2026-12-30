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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsconn"
)

const (
	makeWithin   = 5 * time.Second
	removeWithin = 2 * time.Second
	removeAgain  = time.Second
	readerLasts  = time.Minute
)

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

func readerName(at int) string { return fmt.Sprintf("catchup-topic-%d", at+1) }

func (s *Searcher) take(at int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	free := !s.inUse[at]
	s.inUse[at] = true
	return free
}

func (s *Searcher) free(at int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inUse[at] = false
}

func (s *Searcher) removed(ctx context.Context, at int) bool {
	ctx, cancel := s.clock.WithTimeout(ctx, removeWithin)
	defer cancel()
	err := s.readers.remove(ctx, readerName(at))
	return err == nil || errors.Is(err, jetstream.ErrConsumerNotFound)
}

func (r *run) open(ctx context.Context, from uint64, filters []string) (reader, error) {
	r.made = slices.DeleteFunc(r.made, func(at int) bool {
		gone := r.removed(ctx, at)
		if gone {
			r.free(at)
		}
		return gone
	})
	ctx, cancel := r.clock.WithTimeout(ctx, makeWithin)
	defer cancel()
	for at := range readerNames {
		if !r.take(at) {
			continue
		}
		made, err := r.readers.open(ctx, readerName(at), from, filters)
		if errors.Is(err, jetstream.ErrConsumerExists) {
			r.free(at)
			continue
		}
		r.made = append(r.made, at)
		if err != nil {
			return nil, fmt.Errorf("search: make the reader %s: %w", readerName(at), err)
		}
		return made, nil
	}
	return nil, ErrBusy
}

func (r *run) cleanup(ctx context.Context) {
	ctx, cancel := r.clock.WithTimeout(ctx, readerLasts)
	defer cancel()
	for _, at := range r.made {
		for !r.removed(ctx, at) && r.clock.Sleep(ctx, removeAgain) == nil {
		}
		r.free(at)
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
	return natsReader{natsReaders: n, own: natsconn.NewOwnDeliveries(bus.Stream, name, n.logger, n.clock), pending: made.CachedInfo().NumPending}, nil
}

func (n natsReaders) remove(ctx context.Context, name string) error {
	err := n.js.DeleteConsumer(ctx, bus.Stream, name)
	eventline.APIError("search.remove", "CONSUMER.DELETE", err)
	return err
}

func (n natsReader) waits() bool { return n.pending > 0 }

func (n natsReader) pull(ctx context.Context, most int, wait time.Duration) ([]entry, error) {
	var entries []entry
	err := bus.PullOwn(ctx, n.conn, n.clock, n.own, most, wait, func(msg *nats.Msg, meta *nats.MsgMetadata) {
		entries = append(entries, entry{
			Message: Message{Seq: meta.Sequence.Stream, Subject: msg.Subject, Header: msg.Header, Data: msg.Data, StoredAt: meta.Timestamp},
			at:      n.clock.Now(),
			count:   meta.Sequence.Consumer,
			pending: meta.NumPending,
		})
	})
	return entries, err
}
