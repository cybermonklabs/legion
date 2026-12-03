package bus

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nuid"
)

// RoomSubjectPrefix starts the document-room subjects. A room subject is
// dispatch.rooms.<document>.<kind>; the document and kind are nonempty UTF-8
// NATS tokens without dots, wildcards, whitespace, or control characters.
// A room subscription can replace either or both tokens with a whole-token *;
// it cannot use >. A reply adds one NUID token to the request's subject, so
// four-token room subscriptions do not receive replies. The requester
// subscribes to its reply subject for the life of the request.
// Only Dispatch's grant may use these subjects. The prefix is outside
// notifications. so the notification stream does not store room traffic and
// grants for notifications.> do not reach it.
const RoomSubjectPrefix = "dispatch.rooms."

var (
	// ErrNotRoomSubject means an operation refused a subject outside the room grammar.
	ErrNotRoomSubject = errors.New("not a room subject")
	// ErrRoomsClosed means Close has begun on the rooms connection.
	ErrRoomsClosed = errors.New("bus: rooms are closed")
	// ErrNoResponders means the server found no subscriber for the room request.
	ErrNoResponders = errors.New("no room responders")
	// ErrNoDeadline means the request's context did not name a deadline.
	ErrNoDeadline = errors.New("room request requires a deadline")
	// ErrRepliesDropped accompanies the context error when a request hit a reply bound.
	ErrRepliesDropped = errors.New("room replies dropped")
)

// RoomMessage holds a room delivery. Only a request delivery carries an address for Reply.
type RoomMessage struct {
	Subject string
	Data    []byte
	reply   string
}

// RoomQueueBound limits a subscription's receive channel to Messages and its
// handler queue to Messages and Bytes. Both limits must be positive.
type RoomQueueBound struct {
	Messages, Bytes int
}

// RoomDrops counts the messages dropped by the handler queue and the receive channel, respectively.
type RoomDrops struct {
	Queue, Channel uint64
}

// RoomRetained counts the messages held in the receive channel and the messages
// and payload bytes (data and headers) held in the handler queue.
type RoomRetained struct {
	ChannelMessages, QueueMessages, QueueBytes int
}

// RoomReplies counts the replies handed to the request's callback and the drops before it ended.
type RoomReplies struct {
	Read    int
	Dropped RoomDrops
}

// RoomSubject builds a subject with one literal document token and one literal kind token.
func RoomSubject(document, kind string) (string, error) {
	return buildRoomSubject(document, kind, false)
}

// RoomPattern builds a subscription pattern. Either or both tokens may be "*".
func RoomPattern(document, kind string) (string, error) {
	return buildRoomSubject(document, kind, true)
}

func buildRoomSubject(document, kind string, pattern bool) (string, error) {
	if !validRoomToken(document, pattern) || !validRoomToken(kind, pattern) {
		return "", fmt.Errorf("%w: document %q, kind %q", ErrNotRoomSubject, document, kind)
	}
	return RoomSubjectPrefix + document + "." + kind, nil
}

func validRoomToken(token string, pattern bool) bool {
	if pattern && token == "*" {
		return true
	}
	if token == "" || !utf8.ValidString(token) {
		return false
	}
	for _, ch := range token {
		if ch == '.' || ch == '*' || ch == '>' || unicode.IsSpace(ch) || unicode.IsControl(ch) {
			return false
		}
	}
	return true
}

func validRoomSubject(subject string, pattern bool) bool {
	tokens, ok := strings.CutPrefix(subject, RoomSubjectPrefix)
	if !ok {
		return false
	}
	document, kind, ok := strings.Cut(tokens, ".")
	return ok && validRoomToken(document, pattern) && validRoomToken(kind, pattern)
}

func validRoomReply(subject, reply string) bool {
	if !validRoomSubject(subject, false) {
		return false
	}
	suffix, ok := strings.CutPrefix(reply, subject)
	return ok && len(suffix) > 1 && suffix[0] == '.' && validRoomToken(suffix[1:], false)
}

// Rooms owns a Client dedicated to document rooms. Core NATS echoes a connection's
// publishes to its own matching subscriptions. One publisher's messages reach
// a subscription in the order sent; there is no ordering across publishers.
//
// The connection is separate from other clients: a channel drop sets the NATS
// connection's last error (nats.go v1.55.0, nats.go:4142), which could otherwise
// affect confirmation of another client's core publishes.
type Rooms struct {
	client *Client

	mu     sync.Mutex
	subs   map[*RoomSubscription]struct{}
	closed atomic.Bool
}

// NewRooms takes ownership of client. Do not share client with other operations
// or register more reconnect hooks after calling NewRooms.
func NewRooms(client *Client) *Rooms {
	r := &Rooms{client: client, subs: make(map[*RoomSubscription]struct{})}
	client.AddReconnectHook(r.rebind)
	return r
}

// Connected reports whether the client has a live connection.
func (r *Rooms) Connected() bool { return r.client.Connected() }

// ConnectionChanged returns a channel that closes at the next connection event.
func (r *Rooms) ConnectionChanged() <-chan struct{} { return r.client.ConnectionChanged() }

// MaxPayload returns the server's payload limit in bytes, or zero before the first connection.
func (r *Rooms) MaxPayload() int64 {
	r.client.mu.Lock()
	conn, awaiting := r.client.Conn, r.client.awaitingConnection
	r.client.mu.Unlock()
	if conn == nil || (awaiting && !conn.IsConnected()) {
		return 0
	}
	return conn.MaxPayload()
}

// Close refuses new operations with ErrRoomsClosed, ends the subscriptions and
// drains the connection if it is up. During an outage it closes the connection
// without draining. It does not wait for handlers. Later calls return nil.
func (r *Rooms) Close() error {
	if !r.closed.CompareAndSwap(false, true) {
		return nil
	}
	r.mu.Lock()
	var err error
	for sub := range r.subs {
		err = errors.Join(err, sub.close())
	}
	clear(r.subs)
	r.mu.Unlock()

	if !r.client.Connected() {
		// The client buffers no publishes while reconnecting.
		r.client.Close()
		return nil
	}
	drainErr := r.client.Drain(5 * time.Second)
	if errors.Is(drainErr, nats.ErrConnectionReconnecting) {
		return nil // Drain closed the connection.
	}
	return errors.Join(err, drainErr)
}

// Publish sends one core message. It does not wait for a connection or confirm
// receipt. An oversized body returns ErrTooLarge; an outage returns ErrReconnecting.
// Once Close begins, Publish returns ErrRoomsClosed instead.
func (r *Rooms) Publish(subject string, data []byte) error {
	if r.closed.Load() {
		return ErrRoomsClosed
	}
	if !validRoomSubject(subject, false) {
		return fmt.Errorf("%w: %q", ErrNotRoomSubject, subject)
	}
	return r.publish(subject, data)
}

// Reply sends data to the reply address of request. It refuses a missing address
// or one that is not the request's subject followed by one literal UTF-8
// token. Once Close begins, Reply returns ErrRoomsClosed.
func (r *Rooms) Reply(request RoomMessage, data []byte) error {
	if r.closed.Load() {
		return ErrRoomsClosed
	}
	if !validRoomReply(request.Subject, request.reply) {
		return fmt.Errorf("%w: reply %q for %q", ErrNotRoomSubject, request.reply, request.Subject)
	}
	return r.publish(request.reply, data)
}

func (r *Rooms) publish(subject string, data []byte) error {
	err := publishRoom(r.client.Connection(), subject, "", data)
	if err != nil && r.closed.Load() {
		return ErrRoomsClosed
	}
	return err
}

func publishRoom(conn *nats.Conn, subject, reply string, data []byte) error {
	if err := checkRoomSubjectSize(len(subject)); err != nil {
		return err
	}
	if conn == nil || !conn.IsConnected() {
		return Reconnecting(nats.ErrConnectionReconnecting)
	}
	var err error
	if reply == "" {
		err = conn.Publish(subject, data)
	} else {
		err = conn.PublishRequest(subject, reply, data)
	}
	return roomSendError(conn, err, len(data))
}

// checkRoomSubjectSize applies the bus's protocol-line limit after grammar validation.
func checkRoomSubjectSize(size int) error {
	if size > maxSubjectBytes {
		return fmt.Errorf("%w: room subjects of %d bytes, past %d", ErrTooLarge, size, maxSubjectBytes)
	}
	return nil
}

func roomSendError(conn *nats.Conn, err error, size int) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, nats.ErrConnectionClosed):
		return reconnectingSend{refusal: err}
	case errors.Is(err, nats.ErrMaxPayload):
		return fmt.Errorf("%w: room body of %d bytes against the server's max payload of %d bytes",
			ErrTooLarge, size, conn.MaxPayload())
	default:
		return Reconnecting(err)
	}
}

// Subscribe runs handler on one worker in arrival order. The separate forward
// goroutine calls dropped, if non-nil, for a message over the queue's bound;
// dropped must return at once. A channel drop does not carry a message to either
// function: it increments the channel drop count and signals Lost instead.
//
// A subscription made before the first connection is sent when it connects.
// nats.go resends the subscription on a reconnect in place. On a replacement
// connection, Rooms binds the open subscription again.
// Once Close begins, Subscribe returns ErrRoomsClosed.
func (r *Rooms) Subscribe(pattern string, bound RoomQueueBound, handler func(RoomMessage), dropped func(RoomMessage)) (*RoomSubscription, error) {
	if r.closed.Load() {
		return nil, ErrRoomsClosed
	}
	if !validRoomSubject(pattern, true) {
		return nil, fmt.Errorf("%w: %q", ErrNotRoomSubject, pattern)
	}
	if err := checkRoomSubjectSize(len(pattern)); err != nil {
		return nil, err
	}
	if handler == nil {
		return nil, errors.New("bus: room subscription requires a handler")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	sub, err := r.subscribe(pattern, bound, r.client.Connection(), true, dropped)
	if err != nil {
		return nil, err
	}
	go sub.work(handler)
	return sub, nil
}

// Request sends once and calls each on the calling goroutine until it returns
// true or the context ends. A callback and a deadline are required. Request
// unsubscribes from the reply subject before returning.
//
// ErrNoResponders means no subscription matched, not that a particular
// responder is absent. A member's document-wide pattern counts as a match.
// To probe an owner, use a kind that only the owner subscribes to, by its exact
// name. An empty reply without status is still a reply.
//
// A reconnect in place resends the reply subscription (nats.go v1.55.0,
// nats.go:3599-3604). A replacement does not: the request ends at its deadline,
// not with ErrNoResponders. An outage before the send returns ErrReconnecting.
// A query that the responder's channel drops also goes unanswered; treat that
// deadline as a refusal. If the request itself dropped replies, the context
// error also wraps ErrRepliesDropped.
// Close ends an in-flight request with ErrRoomsClosed and refuses new requests
// with the same error.
func (r *Rooms) Request(ctx context.Context, subject string, data []byte, bound RoomQueueBound, each func(RoomMessage) (done bool)) (replies RoomReplies, err error) {
	if r.closed.Load() {
		return replies, ErrRoomsClosed
	}
	defer func() {
		// Close can race the connection or the context that ends the request, so a request that
		// fails once Close has begun reports the close. One whose callback finished keeps nil.
		if err != nil && r.closed.Load() {
			err = ErrRoomsClosed
		}
	}()
	if !validRoomSubject(subject, false) {
		return replies, fmt.Errorf("%w: %q", ErrNotRoomSubject, subject)
	}
	if _, ok := ctx.Deadline(); !ok {
		return replies, ErrNoDeadline
	}
	if each == nil {
		return replies, errors.New("bus: room request requires a callback")
	}
	if err := ctx.Err(); err != nil {
		return replies, err
	}
	conn := r.client.Connection()
	if conn == nil || !conn.IsConnected() {
		return replies, Reconnecting(nats.ErrConnectionReconnecting)
	}
	reply := subject + "." + nuid.Next()
	if err := checkRoomSubjectSize(len(subject) + len(reply)); err != nil {
		return replies, err
	}
	if size, limit := len(data), conn.MaxPayload(); int64(size) > limit {
		return replies, roomSendError(conn, nats.ErrMaxPayload, size)
	}

	r.mu.Lock()
	sub, err := r.subscribe(reply, bound, conn, false, nil)
	r.mu.Unlock()
	if err != nil {
		return replies, roomSendError(conn, err, len(data))
	}
	defer func() {
		closeErr := sub.Close()
		replies.Dropped = sub.Dropped()
		if (err == context.DeadlineExceeded || err == context.Canceled) && replies.Dropped != (RoomDrops{}) {
			err = fmt.Errorf("%w: %w", ErrRepliesDropped, err)
		}
		if closeErr != nil {
			err = errors.Join(err, closeErr)
		}
	}()
	if err := ctx.Err(); err != nil {
		return replies, err
	}
	if err := publishRoom(conn, subject, reply, data); err != nil {
		return replies, err
	}
	for {
		if err := ctx.Err(); err != nil {
			return replies, err
		}
		if answer := sub.next(); answer != nil {
			done, err := readRoomReply(answer, each)
			if err != nil {
				return replies, err
			}
			replies.Read++
			if done {
				return replies, nil
			}
			continue
		}
		select {
		case <-sub.ready:
		case <-sub.stop:
			return replies, ErrRoomsClosed
		case <-ctx.Done():
			return replies, ctx.Err()
		}
	}
}

func readRoomReply(msg *nats.Msg, each func(RoomMessage) bool) (bool, error) {
	// Like RequestCore, distinguish the server's empty 503 response (nats-server
	// v2.15.1, server/client.go:4591-4604) from an empty user reply.
	if len(msg.Data) == 0 && msg.Header.Get("Status") == "503" {
		return false, ErrNoResponders
	}
	return each(roomMessage(msg)), nil
}

func roomMessage(msg *nats.Msg) RoomMessage {
	return RoomMessage{Subject: msg.Subject, Data: msg.Data, reply: msg.Reply}
}

// subscribe starts the common receive path. The caller holds r.mu. A reply
// subscription belongs to its original connection, never to its replacement.
func (r *Rooms) subscribe(pattern string, bound RoomQueueBound, conn *nats.Conn, persistent bool, dropped func(RoomMessage)) (*RoomSubscription, error) {
	if r.closed.Load() {
		return nil, ErrRoomsClosed
	}
	if bound.Messages <= 0 || bound.Bytes <= 0 {
		return nil, errors.New("bus: room queue bounds must be positive")
	}
	sub := &RoomSubscription{
		rooms: r, pattern: pattern, persistent: persistent, byteLimit: bound.Bytes,
		incoming: make(chan *nats.Msg, bound.Messages),
		queue:    make([]*nats.Msg, bound.Messages),
		ready:    make(chan struct{}, 1),
		stop:     make(chan struct{}),
	}
	if conn != nil {
		err := sub.bind(conn)
		if err != nil && !(persistent && errors.Is(err, nats.ErrConnectionClosed)) {
			return nil, err
		}
	}
	if persistent {
		sub.lost = make(chan struct{}, 1)
		sub.done = make(chan struct{})
	}
	r.subs[sub] = struct{}{}
	go sub.forward(dropped)
	return sub, nil
}

// rebind runs after the client's other reconnect hooks. It binds each open subscription to
// conn, and signals Lost for each one that lived through a connection event: one bound again to
// a replacement, or one whose connection was down or has reconnected since it was bound or last
// signalled (livedThrough). A subscription made after the event, while this run was due, lived
// through none and takes no signal. It signals only after every bind succeeds; a failed or
// superseded run leaves the hooks due, and the subscriptions' marks as they were.
func (r *Rooms) rebind(ctx context.Context, conn *nats.Conn) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	type lived struct {
		sub        *RoomSubscription
		reconnects uint64
	}
	var signal []lived
	for sub := range r.subs {
		if !sub.persistent {
			continue
		}
		sub.mu.Lock()
		rebound := sub.conn != conn
		err := sub.bind(conn)
		through, reconnects := sub.livedThrough(conn)
		sub.mu.Unlock()
		if err != nil {
			return err
		}
		if rebound || through {
			signal = append(signal, lived{sub, reconnects})
		}
	}
	if err := runSuperseded(ctx, conn); err != nil {
		return err
	}
	for _, each := range signal {
		each.sub.mu.Lock()
		each.sub.reconnects, each.sub.up = each.reconnects, true
		each.sub.mu.Unlock()
		signalRoom(each.sub.lost)
	}
	return nil
}
