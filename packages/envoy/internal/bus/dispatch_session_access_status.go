package bus

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
)

// DispatchSessionAccessPublic identifies an authoritative deployment with no closing or private projects or restricted members.
const DispatchSessionAccessPublic = "public"

// DispatchSessionAccessScoped requires canonical authorization of each stored item.
const DispatchSessionAccessScoped = "scoped"

const dispatchSessionAccessStatusLifetime = 5 * time.Second

// DispatchSessionAccessStatus carries database evidence. ObservedAt is no later than when the
// authoritative read began: Dispatch's time, or the asking listener's request time when that is
// earlier, so clock skew never lengthens its life.
type DispatchSessionAccessStatus struct {
	Mode       string    `json:"mode"`
	ObservedAt time.Time `json:"observed_at"`
	epoch      uint64
}

func (status DispatchSessionAccessStatus) fresh() bool {
	age := time.Since(status.ObservedAt)
	return !status.ObservedAt.IsZero() && age >= 0 && age < dispatchSessionAccessStatusLifetime &&
		(status.Mode == DispatchSessionAccessPublic || status.Mode == DispatchSessionAccessScoped)
}

// Public reports fresh positive evidence that every receiving viewer may read every item.
func (status DispatchSessionAccessStatus) Public() bool {
	return status.Mode == DispatchSessionAccessPublic && status.fresh()
}

type dispatchSessionAccessStatusCache struct {
	mu         sync.Mutex
	conn       *nats.Conn
	reconnects uint64
	sub        *nats.Subscription
	epoch      atomic.Uint64
	value      DispatchSessionAccessStatus
	reading    chan struct{}
}

func (s *DispatchSessionAccess) statusConnection() error {
	cache := &s.status
	conn := s.client.Connection()
	if conn == nil || !conn.IsConnected() {
		cache.value = DispatchSessionAccessStatus{}
		cache.epoch.Add(1)
		return errors.New("session access status: no NATS connection")
	}
	reconnects := conn.Stats().Reconnects
	if cache.conn == conn && cache.reconnects == reconnects && cache.sub != nil && cache.sub.IsValid() {
		if pending, _, err := cache.sub.Pending(); err != nil || pending > 0 {
			cache.value = DispatchSessionAccessStatus{}
			cache.epoch.Add(1)
		}
		return nil
	}
	if cache.sub != nil {
		_ = cache.sub.Unsubscribe()
	}
	cache.conn, cache.reconnects = conn, reconnects
	cache.value = DispatchSessionAccessStatus{}
	cache.epoch.Add(1)
	sub, err := conn.Subscribe(DispatchSessionAccessStatusSubject, func(*nats.Msg) {
		cache.epoch.Add(1)
	})
	if err != nil {
		cache.sub = nil
		return err
	}
	cache.sub = sub
	return nil
}

// Status shares one bounded authoritative deployment read across this listener's recipients.
// Missing, expired or invalidated evidence never authorizes the public path.
func (s *DispatchSessionAccess) Status(ctx context.Context) (DispatchSessionAccessStatus, error) {
	ctx, cancel := context.WithTimeout(ctx, dispatchSessionAccessTimeout)
	defer cancel()
	cache := &s.status
	for {
		cache.mu.Lock()
		if err := s.statusConnection(); err != nil {
			cache.mu.Unlock()
			return DispatchSessionAccessStatus{}, err
		}
		if cache.value.fresh() && cache.value.epoch == cache.epoch.Load() {
			value := cache.value
			cache.mu.Unlock()
			return value, nil
		}
		if reading := cache.reading; reading != nil {
			cache.mu.Unlock()
			select {
			case <-reading:
				continue
			case <-ctx.Done():
				return DispatchSessionAccessStatus{}, ctx.Err()
			}
		}
		reading := make(chan struct{})
		cache.reading = reading
		epoch := cache.epoch.Load()
		conn, reconnects := cache.conn, cache.reconnects
		cache.mu.Unlock()

		requested := time.Now()
		answer, err := s.Request(ctx, DispatchSessionAccessRequest{StatusOnly: true})

		cache.mu.Lock()
		defer cache.mu.Unlock()
		cache.reading = nil
		close(reading)
		if connectionErr := s.statusConnection(); connectionErr != nil {
			err = connectionErr
		}
		if err == nil && (cache.epoch.Load() != epoch || cache.conn != conn || cache.reconnects != reconnects) {
			err = errors.New("session access status changed during its read")
		}
		if err == nil && answer.Status == nil {
			err = errors.New("session access status is missing")
		}
		if err != nil {
			return DispatchSessionAccessStatus{}, err
		}
		value := *answer.Status
		if requested.Before(value.ObservedAt) {
			value.ObservedAt = requested
		}
		if !value.fresh() {
			return DispatchSessionAccessStatus{}, errors.New("session access status is expired")
		}
		value.epoch = epoch
		cache.value = value
		return value, nil
	}
}

// StatusCurrent reports whether status is still this connection's unexpired, uninvalidated evidence.
func (s *DispatchSessionAccess) StatusCurrent(status DispatchSessionAccessStatus) bool {
	cache := &s.status
	cache.mu.Lock()
	defer cache.mu.Unlock()
	return s.statusConnection() == nil && status.fresh() && status.epoch == cache.epoch.Load() && cache.value == status
}

// InvalidateDispatchSessionAccessStatus retires every listener's cached status without granting access.
func InvalidateDispatchSessionAccessStatus(client *Client) error {
	conn := client.Connection()
	if conn == nil {
		return errors.New("session access status: no NATS connection")
	}
	return conn.Publish(DispatchSessionAccessStatusSubject, nil)
}
