package bus

import (
	"errors"
	"sync"

	"github.com/nats-io/nats.go"
)

// RoomSubscription is an ordered stream of core room messages with a bounded receive
// channel and a bounded handler queue. Messages held by a running callback are not queued.
type RoomSubscription struct {
	rooms      *Rooms
	pattern    string
	persistent bool
	byteLimit  int
	incoming   chan *nats.Msg
	ready      chan struct{}
	lost       chan struct{}
	stop       chan struct{}
	done       chan struct{}

	mu          sync.Mutex // Acquired after Rooms.mu when both are needed.
	conn        *nats.Conn
	active      *nats.Subscription
	closed      bool
	lastDropped int
	drops       RoomDrops
	queue       []*nats.Msg // Ring, with the head at first and length count.
	first       int
	count       int
	bytes       int
	peak        RoomRetained
}

// Dropped returns the cumulative drops counted at the queue and the receive channel.
// A connection loss may discard messages that neither count includes.
func (s *RoomSubscription) Dropped() RoomDrops {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.drops
}

// Lost signals possible loss on a channel drop or after a connection event is
// covered by the reconnect hook. A signal can cover multiple losses, or none
// (for example, if no message was sent during an outage).
func (s *RoomSubscription) Lost() <-chan struct{} { return s.lost }

// Retained reports the messages in the receive channel and the messages and
// payload bytes in the handler queue at the time of the read.
func (s *RoomSubscription) Retained() RoomRetained {
	s.mu.Lock()
	defer s.mu.Unlock()
	return RoomRetained{ChannelMessages: len(s.incoming), QueueMessages: s.count, QueueBytes: s.bytes}
}

// PeakRetained reports the queue's high-water marks. ChannelMessages is zero:
// the channel's capacity, set before binding, is the limit on its length.
func (s *RoomSubscription) PeakRetained() RoomRetained {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.peak
}

// Done closes when the handler worker stops, after any in-progress handler returns.
func (s *RoomSubscription) Done() <-chan struct{} { return s.done }

// Close ends the subscription without waiting for callbacks, so the handler may
// call it. It starts no further handler calls. The final channel drop-count
// read is the cutoff: messages still held or received after it are discarded
// without adding to either count.
func (s *RoomSubscription) Close() error {
	s.rooms.mu.Lock()
	defer s.rooms.mu.Unlock()
	delete(s.rooms.subs, s)
	return s.close()
}

// close leaves the channels owned by nats.go open and releases their contents
// after unsubscribe. The caller holds Rooms.mu, excluding a replacement bind.
func (s *RoomSubscription) close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.readChannelDrops()
	s.closed = true
	close(s.stop)
	s.queue, s.count, s.bytes = nil, 0, 0
	var err error
	if s.active != nil {
		err = s.active.Unsubscribe()
		s.active, s.conn = nil, nil
		if errors.Is(err, nats.ErrConnectionClosed) || errors.Is(err, nats.ErrBadSubscription) {
			err = nil // The connection already ended the subscription.
		}
	}
	for range len(s.incoming) {
		select {
		case <-s.incoming:
		default:
			return err
		}
	}
	return err
}

// bind keeps one channel across replacements, so any retained deliveries on
// the old connection stay ahead of deliveries on the new one. Only the new
// NATS subscription's count starts again at zero. nats.go resends the existing
// subscription on the same connection (v1.55.0, nats.go:6177-6213).
func (s *RoomSubscription) bind(conn *nats.Conn) error {
	if s.conn == conn {
		return nil
	}
	active, err := conn.ChanSubscribe(s.pattern, s.incoming)
	if err != nil {
		return err
	}
	s.conn, s.active, s.lastDropped = conn, active, 0
	return nil
}

func (s *RoomSubscription) forward(dropped func(RoomMessage)) {
	for {
		select {
		case <-s.stop:
			return
		case msg := <-s.incoming:
			if s.enqueue(msg) && dropped != nil {
				dropped(roomMessage(msg))
			}
		}
	}
}

// enqueue reports whether the queue dropped msg before the close cutoff.
func (s *RoomSubscription) enqueue(msg *nats.Msg) (dropped bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.readChannelDrops()
	size := roomPayloadBytes(msg)
	if s.count == len(s.queue) || size > s.byteLimit-s.bytes {
		s.drops.Queue++
		return true
	}
	s.queue[(s.first+s.count)%len(s.queue)] = msg
	s.count++
	s.bytes += size
	s.peak.QueueMessages = max(s.peak.QueueMessages, s.count)
	s.peak.QueueBytes = max(s.peak.QueueBytes, s.bytes)
	if s.count == 1 {
		signalRoom(s.ready)
	}
	return false
}

// nats.go v1.55.0, nats.go:3958-3964 and :876-888: on receipt Size holds
// the original wire payload size, which includes headers, plus the addresses.
func roomPayloadBytes(msg *nats.Msg) int { return msg.Size() - len(msg.Subject) - len(msg.Reply) }

// readChannelDrops reads under the NATS subscription lock, which processMsg
// holds from a failed channel send through dropped++ (nats.go v1.55.0,
// nats.go:3975-4048, :4121-4149, :6008-6018). A full channel always leaves a
// message to wake the forward goroutine for this read. After a terminal close,
// the old subscription's counter can no longer be read (:6283-6334).
func (s *RoomSubscription) readChannelDrops() {
	if s.active == nil {
		return
	}
	if n, err := s.active.Dropped(); err == nil && n > s.lastDropped {
		s.drops.Channel += uint64(n - s.lastDropped)
		s.lastDropped = n
		signalRoom(s.lost)
	}
}

func signalRoom(ch chan<- struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (s *RoomSubscription) work(handler func(RoomMessage)) {
	defer close(s.done)
	for {
		if msg := s.next(); msg != nil {
			handler(roomMessage(msg))
			continue
		}
		select {
		case <-s.stop:
			return
		case <-s.ready:
		}
	}
}

// next starts a delivery by removing it from the queue under the same lock as
// Close. Its callback runs outside the lock and can itself call Close.
func (s *RoomSubscription) next() *nats.Msg {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.count == 0 {
		return nil
	}
	msg := s.queue[s.first]
	s.queue[s.first] = nil
	s.first = (s.first + 1) % len(s.queue)
	s.count--
	s.bytes -= roomPayloadBytes(msg)
	return msg
}
