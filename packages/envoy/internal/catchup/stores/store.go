package stores

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

// Store uses the storage connections and one kind's fixed request places, for one call or for one pass of a duty.
// Successive connections of the same replica must share their Places.
type Store struct {
	conns   Conns
	places  *Places
	kind    Kind
	asks    *bus.LeaderAsks
	api     bus.JetStreamAPI
	infoAPI bus.JetStreamAPI

	absences   absences
	metSilence atomic.Bool
}

// New uses connections with reconnect buffering disabled so an old conditional write cannot
// be sent on a later connection. It creates no stream, bucket or consumer.
//
// Each request goes to the servers of its stream. What a Store reads in several steps, and what it writes on the
// strength of a reading, counts only while both connections still stand, whichever of them it used.
//
// asks belongs to one call, or to one pass of a duty: once one of its reads of a message has asked for a whole
// second and no server that leads the stream answered, its later ones take the first answer. With asks that
// live longer, they would do so for good. A stream's state goes by what Places remembers of the stream, and a reading that
// calls share has LeaderAsks of its own, so that none of them goes by what another has met.
func New(conns Conns, places *Places, kind Kind, asks *bus.LeaderAsks) (*Store, error) {
	if err := conns.check(); err != nil {
		return nil, err
	}
	if asks == nil {
		return nil, errors.New("stores: a store needs the LeaderAsks of its call or of its duty's pass")
	}
	if _, err := places.channel(kind); err != nil {
		return nil, err
	}
	s := &Store{conns: conns, places: places, kind: kind, asks: asks}
	s.api = bus.JetStreamAPI{Requests: s}
	s.infoAPI = bus.JetStreamAPI{Requests: infoRequests{store: s}}
	return s, nil
}

// MetSilence reports whether a read has waited more than a second for its answer, with its wait for a place, or the call
// for the list of private projects (NotesWait), and so has used up time of its call.
func (s *Store) MetSilence() bool { return s.metSilence.Load() }

// RequestWithContext accounts for each bus request, including index reads and retries.
func (s *Store) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	conn, err := s.conns.toStreamOf(subject)
	if err != nil {
		return nil, err
	}
	defer s.NotesWait(time.Now())
	if _, stream, asksIndex := strings.Cut(subject, infoRequest); asksIndex {
		return s.askIndex(ctx, conn, stream, subject, data)
	}
	stream := strings.TrimPrefix(subject, valueRequest)
	reply, _, err := bus.Bounded(ctx, conn, func() (*nats.Msg, error) {
		return s.readStored(ctx, conn, stream, subject, data)
	})
	return reply, err
}

// Request holds this kind's place until call ends, including a call that outlives its caller's wait.
func Request[T any](ctx context.Context, conn *nats.Conn, places *Places, kind Kind, call func() (T, error)) (T, error) {
	value, _, err := bus.Bounded(ctx, conn, func() (T, error) { return inPlace(ctx, places, kind, call) })
	return value, err
}

func inPlace[T any](ctx context.Context, places *Places, kind Kind, call func() (T, error)) (T, error) {
	place, err := places.Take(ctx, kind)
	if err != nil {
		var zero T
		return zero, err
	}
	defer place.Release()
	return call()
}

func (s *Store) publish(ctx context.Context, stream string, call func(conn *nats.Conn) (uint64, error)) (uint64, error) {
	conn, err := s.conns.To(stream)
	if err != nil {
		return 0, err
	}
	value, _, err := bus.Bounded(ctx, conn, func() (uint64, error) {
		place, err := s.places.TakeWrite(ctx, s.kind)
		if err != nil {
			return 0, err
		}
		defer place.Release()
		return call(conn)
	})
	return value, err
}

func concreteKey(key string) error {
	if key == "" || strings.HasPrefix(key, ".") || strings.HasSuffix(key, ".") || strings.Contains(key, "..") {
		return fmt.Errorf("stores: %q is not a key", key)
	}
	for _, c := range key {
		if c < '!' || c > '~' || strings.ContainsRune("*>\\", c) {
			return fmt.Errorf("stores: %q is not a concrete key", key)
		}
	}
	return nil
}

func sameStore(before, after bus.StreamInfo) error {
	if before.ID != after.ID {
		return bus.ErrStreamIdentityChanged
	}
	if after.State.LastSeq < before.State.LastSeq {
		return bus.ErrStreamWentBack
	}
	return nil
}

func (s *Store) connection() reconnects { return s.conns.reconnects() }

func (s *Store) sameConnection(before reconnects) error {
	if s.conns.lost() || before != s.connection() {
		return errors.New("stores: the connection changed during the operation")
	}
	return nil
}
