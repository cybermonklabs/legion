package roombus

import (
	"context"
	"errors"
	"sync"

	"github.com/cybermonklabs/legion/packages/envoy/envoybus"
)

// SealWindow bounds the clock skew of a room message in either direction, so a copy of one still
// opens for up to ReplayWindow after the first, and a record that refuses copies lasts that long.
const (
	SealWindow   = envoybus.RoomSealWindow
	ReplayWindow = 2 * SealWindow
)

// Transport carries room messages. Over, None and Unreachable make one, and each of its methods acts
// as the method of envoybus.Rooms with that name.
type Transport interface {
	Publish(subject string, data []byte) error
	Subscribe(pattern string, bound envoybus.QueueBound, handler, dropped func(envoybus.RoomMessage)) (Subscription, error)
	Request(ctx context.Context, subject string, data []byte, bound envoybus.QueueBound, each func(envoybus.RoomMessage) (done bool)) (envoybus.Replies, error)
	Reply(request envoybus.RoomMessage, data []byte) error
	Connection() envoybus.RoomConnection
	ConnectionChanged() <-chan struct{}
	MaxPayload() int64
	Alone() bool
}

// Subscription is what a Bus reads of an envoybus.RoomSubscription.
type Subscription interface {
	Dropped() envoybus.RoomDrops
	Lost() <-chan struct{}
	Done() <-chan struct{}
	Close() error
}

type connected struct{ *envoybus.Rooms }

func (connected) Alone() bool { return false }

// Over is the transport on Envoy's bus. Its caller closes rooms, after Bus.Flush.
func Over(rooms *envoybus.Rooms) Transport { return connected{rooms} }

func (c connected) Subscribe(pattern string, bound envoybus.QueueBound, handler, dropped func(envoybus.RoomMessage)) (Subscription, error) {
	sub, err := c.Rooms.Subscribe(pattern, bound, handler, dropped)
	if err != nil {
		return nil, err
	}
	return sub, nil
}

type absent struct{ publish, request error }

// None is the transport of a deployment that has no bus. No other process can answer there, so each
// request ends with envoybus.ErrNoResponders and an earlier run's ownership is free to take. A
// process that only cannot reach its deployment's bus must use Unreachable: with None it would take
// documents from owners that live.
func None() Transport { return absent{request: envoybus.ErrNoResponders} }

// Unreachable is the transport of a process that has no connection to its deployment's bus. Its
// requests end with envoybus.ErrReconnecting, which says nothing about whether an owner lives.
func Unreachable() Transport {
	return absent{publish: envoybus.ErrReconnecting, request: envoybus.ErrReconnecting}
}

func (a absent) Publish(string, []byte) error { return a.publish }

func (absent) Subscribe(string, envoybus.QueueBound, func(envoybus.RoomMessage), func(envoybus.RoomMessage)) (Subscription, error) {
	return &silent{done: make(chan struct{})}, nil
}

func (a absent) Request(context.Context, string, []byte, envoybus.QueueBound, func(envoybus.RoomMessage) bool) (envoybus.Replies, error) {
	return envoybus.Replies{}, a.request
}

func (a absent) Reply(envoybus.RoomMessage, []byte) error { return a.request }

func (absent) Connection() envoybus.RoomConnection { return envoybus.RoomCut }

func (absent) ConnectionChanged() <-chan struct{} { return nil }

func (absent) MaxPayload() int64 { return 0 }

func (a absent) Alone() bool { return errors.Is(a.request, envoybus.ErrNoResponders) }

type silent struct {
	close sync.Once
	done  chan struct{}
}

func (*silent) Dropped() envoybus.RoomDrops { return envoybus.RoomDrops{} }

func (*silent) Lost() <-chan struct{} { return nil }

func (s *silent) Done() <-chan struct{} { return s.done }

func (s *silent) Close() error {
	s.close.Do(func() { close(s.done) })
	return nil
}
