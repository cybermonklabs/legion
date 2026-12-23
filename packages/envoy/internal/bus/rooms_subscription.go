package bus

import (
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
)

// RoomSubscription is an ordered stream of core room messages with a bounded receive
// channel and a bounded handler queue. Messages held by a running callback are not queued.
type RoomSubscription struct {
	rooms          *Rooms
	pattern        string
	requestSubject string
	byteLimit      int
	incoming       chan *nats.Msg
	ready          chan struct{}
	lost           chan struct{}
	stop           chan struct{}
	done           chan struct{}

	mu          sync.Mutex
	conn        *nats.Conn
	active      *nats.Subscription
	closed      bool
	lastDropped int
	reconnects  uint64
	up          bool
	drops       RoomDrops
	queue       []roomDelivery
	first       int
	count       int
	bytes       int
	peak        RoomRetained
}

// Dropped returns the cumulative queue, channel and verification drops. A
// connection loss may discard messages that none of the counts include.
func (s *RoomSubscription) Dropped() RoomDrops {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.drops
}

// Lost signals possible loss on a channel drop, or once the reconnect hook covers a
// connection event the subscription lived through. A subscription made after an event takes no
// signal for it. A signal can cover multiple losses, or none (for example, if no message was
// sent during an outage).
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
// without adding to any count.
func (s *RoomSubscription) Close() error {
	s.rooms.mu.Lock()
	defer s.rooms.mu.Unlock()
	delete(s.rooms.subs, s)
	return s.close()
}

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
			err = nil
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

func (s *RoomSubscription) bind(conn *nats.Conn) error {
	if s.conn == conn {
		return nil
	}
	reconnects := conn.Stats().Reconnects
	active, err := conn.ChanSubscribe(s.pattern, s.incoming)
	if err != nil {
		return err
	}
	s.conn, s.active, s.lastDropped = conn, active, 0
	s.reconnects, s.up = reconnects, conn.IsConnected()
	return nil
}

func (s *RoomSubscription) livedThrough(conn *nats.Conn) (bool, uint64) {
	now := conn.Stats().Reconnects
	return !s.up || now != s.reconnects, now
}

func (s *RoomSubscription) forward(dropped func(RoomMessage)) {
	for {
		select {
		case <-s.stop:
			return
		case msg := <-s.incoming:
			delivery, verified := s.verify(msg, time.Now())
			if s.enqueue(delivery, verified) && dropped != nil {
				dropped(delivery.message)
			}
		}
	}
}

type roomDelivery struct {
	message      RoomMessage
	bytes        int
	noResponders bool
}

func (s *RoomSubscription) verify(msg *nats.Msg, now time.Time) (roomDelivery, bool) {
	noResponders := false
	if s.requestSubject != "" {
		if msg.Subject != s.pattern {
			return roomDelivery{}, false
		}
		noResponders = roomNoResponders(msg, s.requestSubject)
	} else if !roomPatternMatches(s.pattern, msg.Subject) {
		return roomDelivery{}, false
	}

	data := msg.Data
	if !noResponders {
		var ok bool
		data, ok = s.rooms.seal.open(msg.Subject, msg.Data, now)
		if !ok {
			return roomDelivery{}, false
		}
	}
	size := msg.Size() - len(msg.Subject) - len(msg.Reply) - len(msg.Data) + len(data)
	return roomDelivery{
		message:      RoomMessage{Subject: msg.Subject, Data: data, reply: msg.Reply},
		bytes:        size,
		noResponders: noResponders,
	}, true
}

func roomPatternMatches(pattern, subject string) bool {
	if !validRoomSubject(subject, false) {
		return false
	}
	if pattern == subject {
		return true
	}
	pdoc, pkind, _ := strings.Cut(pattern[len(RoomSubjectPrefix):], ".")
	doc, kind, _ := strings.Cut(subject[len(RoomSubjectPrefix):], ".")
	return (pdoc == "*" || pdoc == doc) && (pkind == "*" || pkind == kind)
}

func roomNoResponders(msg *nats.Msg, requestSubject string) bool {
	headers := len(msg.Header)
	if len(msg.Data) != 0 || msg.Reply != "" || (headers != 1 && headers != 2) {
		return false
	}
	status := msg.Header["Status"]
	if len(status) != 1 || status[0] != "503" {
		return false
	}
	if headers == 1 {
		return true
	}
	original := msg.Header["Nats-Subject"]
	return len(original) == 1 && original[0] == requestSubject
}

func (s *RoomSubscription) enqueue(delivery roomDelivery, verified bool) (dropped bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.readChannelDrops()
	if !verified {
		s.drops.Unverified++
		return false
	}
	if s.count == len(s.queue) || delivery.bytes > s.byteLimit-s.bytes {
		s.drops.Queue++
		return true
	}
	s.queue[(s.first+s.count)%len(s.queue)] = delivery
	s.count++
	s.bytes += delivery.bytes
	s.peak.QueueMessages = max(s.peak.QueueMessages, s.count)
	s.peak.QueueBytes = max(s.peak.QueueBytes, s.bytes)
	if s.count == 1 {
		signalRoom(s.ready)
	}
	return false
}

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
		if delivery, ok := s.next(); ok {
			handler(delivery.message)
			continue
		}
		select {
		case <-s.stop:
			return
		case <-s.ready:
		}
	}
}

func (s *RoomSubscription) next() (roomDelivery, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.count == 0 {
		return roomDelivery{}, false
	}
	delivery := s.queue[s.first]
	s.queue[s.first] = roomDelivery{}
	s.first = (s.first + 1) % len(s.queue)
	s.count--
	s.bytes -= delivery.bytes
	return delivery, true
}
