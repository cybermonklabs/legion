package stores

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

// Store uses one storage connection and one kind's fixed request places, for one call or for one pass of a duty.
// Successive connections of the same replica must share their Places.
type Store struct {
	conn    *nats.Conn
	places  *Places
	kind    Kind
	asks    *bus.LeaderAsks
	api     bus.JetStreamAPI
	infoAPI bus.JetStreamAPI
}

// New uses a connection with reconnect buffering disabled so an old conditional write cannot
// be sent on a later connection. It creates no stream, bucket or consumer.
//
// asks belongs to one call, or to one pass of a duty: once one of its reads of a message has asked for a whole
// second and no server that leads the stream answered, its later ones take the first answer. With asks that
// live longer, they would do so for good. A stream's state goes by what Places remembers of the stream.
func New(conn *nats.Conn, places *Places, kind Kind, asks *bus.LeaderAsks) (*Store, error) {
	if conn == nil || conn.Opts.ReconnectBufSize >= 0 {
		return nil, errors.New("stores: use a connection with nats.ReconnectBufSize(-1)")
	}
	if asks == nil {
		return nil, errors.New("stores: a store needs the LeaderAsks of its call or of its duty's pass")
	}
	if _, err := places.channel(kind); err != nil {
		return nil, err
	}
	return (&Store{conn: conn, places: places, kind: kind, asks: asks}).asking(), nil
}

// For returns a store on the same connection that takes the places of kind and has LeaderAsks of its own. It is for a
// reading that calls of several kinds wait for, and that goes on without the one that began it.
func (s *Store) For(kind Kind) *Store {
	other := *s
	other.kind, other.asks = kind, new(bus.LeaderAsks)
	return other.asking()
}

func (s *Store) asking() *Store {
	s.api = bus.JetStreamAPI{Requests: s}
	s.infoAPI = bus.JetStreamAPI{Requests: infoRequests{store: s}}
	return s
}

// RequestWithContext accounts for each bus request, including index reads and retries.
func (s *Store) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	return Request(ctx, s.conn, s.places, s.kind, func() (*nats.Msg, error) {
		return s.request(ctx, subject, data)
	})
}

// Request holds this kind's place until call ends, including a call that outlives its caller's wait.
func Request[T any](ctx context.Context, conn *nats.Conn, places *Places, kind Kind, call func() (T, error)) (T, error) {
	value, _, err := bus.Bounded(ctx, conn, func() (T, error) {
		place, err := places.Take(ctx, kind)
		if err != nil {
			var zero T
			return zero, err
		}
		defer place.Release()
		return call()
	})
	return value, err
}

func (s *Store) publish(ctx context.Context, call func() (uint64, error)) (uint64, error) {
	value, _, err := bus.Bounded(ctx, s.conn, func() (uint64, error) {
		place, err := s.places.TakeWrite(ctx, s.kind)
		if err != nil {
			return 0, err
		}
		defer place.Release()
		return call()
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

func (s *Store) connection() uint64 {
	if s.conn == nil {
		return 0
	}
	return s.conn.Stats().Reconnects
}

func (s *Store) sameConnection(before uint64) error {
	if s.conn != nil && (!s.conn.IsConnected() || before != s.connection()) {
		return errors.New("stores: the connection changed during the operation")
	}
	return nil
}
