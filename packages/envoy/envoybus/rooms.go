package envoybus

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natscred"
)

const RoomSubjectPrefix string = bus.RoomSubjectPrefix

// RoomSealWindow is how far a room message's seal time can be from its receiver's clock, on either
// side, for the message to open.
const RoomSealWindow time.Duration = bus.RoomSealWindow

// RoomConnection is what one reading says of a process's connection for room messages
// (Rooms.Connection).
type RoomConnection = bus.RoomConnection

// The readings of a room connection: connected, away for less than RoomRenewalLimit because of a
// planned renewal of its login, or away for any other reason or for longer.
const (
	RoomCut       RoomConnection = bus.RoomCut
	RoomRenewing  RoomConnection = bus.RoomRenewing
	RoomConnected RoomConnection = bus.RoomConnected
)

// RoomRenewalLimit is how long a planned renewal can keep a room connection away before it reads
// RoomCut.
const RoomRenewalLimit time.Duration = bus.RoomRenewalLimit

const RoomSealOverhead int = bus.RoomSealOverhead

// RoomSeal is the seal of the room bus, for a room message that goes another way than NATS.
type RoomSeal = bus.RoomSeal

func NewRoomSeal(keys [][]byte) (RoomSeal, error) { return bus.NewRoomSeal(keys) }

const roomWriteDeadline = 5 * time.Second

var (
	ErrNotRoomSubject     error = bus.ErrNotRoomSubject
	ErrClosed             error = bus.ErrRoomsClosed
	ErrLostWithConnection error = bus.ErrRequestLostWithConnection
	ErrNoResponders       error = bus.ErrNoResponders
	ErrNoDeadline         error = bus.ErrNoDeadline
	ErrRepliesDropped     error = bus.ErrRepliesDropped
	ErrTooLarge           error = bus.ErrTooLarge
	ErrReconnecting       error = bus.ErrReconnecting
)

type Rooms struct {
	rooms *bus.Rooms
}

func ConnectRooms(name string, urls []string, environment func(string) (string, bool), credential natscred.Credential, keys [][]byte, options ...bus.ConnectOption) (*Rooms, error) {
	if err := bus.CheckRoomKeys(keys); err != nil {
		return nil, err
	}
	option, err := bus.WithProcessCredential(credential)
	if err != nil {
		return nil, err
	}
	options = append(options, connectOptions(name, environment)...)
	rooms, err := bus.ConnectRooms(urls, keys, append(options, bus.WithWriteDeadline(roomWriteDeadline), option)...)
	if err != nil {
		return nil, err
	}
	return &Rooms{rooms: rooms}, nil
}

type QueueBound struct {
	Messages, Bytes int
}

type RoomMessage struct {
	Subject string
	Data    []byte
	Sent    time.Time
	request bus.RoomMessage
}

func roomMessage(m bus.RoomMessage) RoomMessage {
	subject, data := m.Subject, m.Data
	m.Subject, m.Data = "", nil
	return RoomMessage{Subject: subject, Data: data, Sent: m.Sent, request: m}
}

type RoomSubscription struct {
	sub *bus.RoomSubscription
}

type RoomDrops struct {
	Queue, Channel, Unverified uint64
}

type RoomRetained struct {
	ChannelMessages, QueueMessages, QueueBytes int
}

type Replies struct {
	Read    int
	Dropped RoomDrops
}

func RoomSubject(document, kind string) (string, error) {
	return bus.RoomSubject(document, kind)
}

func RoomPattern(document, kind string) (string, error) {
	return bus.RoomPattern(document, kind)
}

func (r *Rooms) Publish(subject string, data []byte) error {
	return r.rooms.Publish(subject, data)
}

func (r *Rooms) Subscribe(pattern string, bound QueueBound, handler func(RoomMessage), dropped func(RoomMessage)) (*RoomSubscription, error) {
	sub, err := r.rooms.Subscribe(pattern, bus.RoomQueueBound(bound), wrapHandler(handler), wrapHandler(dropped))
	if err != nil {
		return nil, err
	}
	return &RoomSubscription{sub: sub}, nil
}

func wrapHandler(handler func(RoomMessage)) func(bus.RoomMessage) {
	if handler == nil {
		return nil
	}
	return func(m bus.RoomMessage) { handler(roomMessage(m)) }
}

func (r *Rooms) Request(ctx context.Context, subject string, data []byte, bound QueueBound, each func(RoomMessage) (done bool)) (Replies, error) {
	var callback func(bus.RoomMessage) bool
	if each != nil {
		callback = func(m bus.RoomMessage) bool { return each(roomMessage(m)) }
	}
	replies, err := r.rooms.Request(ctx, subject, data, bus.RoomQueueBound(bound), callback)
	return Replies{Read: replies.Read, Dropped: RoomDrops(replies.Dropped)}, err
}

func (r *Rooms) Reply(request RoomMessage, data []byte) error {
	original := request.request
	original.Subject = request.Subject
	return r.rooms.Reply(original, data)
}

func (r *Rooms) Connected() bool { return r.rooms.Connected() }

// Connection reads the connection once, so that no change between two readings shows a planned
// renewal as a cut.
func (r *Rooms) Connection() RoomConnection { return r.rooms.Connection() }

func (r *Rooms) ConnectionChanged() <-chan struct{} { return r.rooms.ConnectionChanged() }

func (r *Rooms) MaxPayload() int64 { return r.rooms.MaxPayload() }

func (r *Rooms) Close() error { return r.rooms.Close() }

func (s *RoomSubscription) Dropped() RoomDrops { return RoomDrops(s.sub.Dropped()) }

func (s *RoomSubscription) Lost() <-chan struct{} { return s.sub.Lost() }

func (s *RoomSubscription) Retained() RoomRetained { return RoomRetained(s.sub.Retained()) }

func (s *RoomSubscription) PeakRetained() RoomRetained { return RoomRetained(s.sub.PeakRetained()) }

func (s *RoomSubscription) Close() error { return s.sub.Close() }

func (s *RoomSubscription) Done() <-chan struct{} { return s.sub.Done() }
