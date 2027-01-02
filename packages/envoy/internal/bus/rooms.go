package bus

import (
	"context"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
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
	"golang.org/x/crypto/chacha20poly1305"
)

const RoomSubjectPrefix = "dispatch.rooms."

// RoomSealWindow is how far a room message's seal time can be from its receiver's clock, on either
// side, for the message to open. A replay can arrive for twice as long, since a sender's clock can be
// ahead.
const RoomSealWindow = time.Minute

var (
	ErrNotRoomSubject = errors.New("not a room subject")
	ErrRoomsClosed    = errors.New("bus: rooms are closed")
	ErrNoResponders   = errors.New("no room responders")
	ErrNoDeadline     = errors.New("room request requires a deadline")
	ErrRepliesDropped = errors.New("room replies dropped")
)

type RoomMessage struct {
	Subject string
	Data    []byte
	Sent    time.Time
	reply   string
}

type RoomQueueBound struct {
	Messages, Bytes int
}

type RoomDrops struct {
	Queue, Channel, Unverified uint64
}

type RoomRetained struct {
	ChannelMessages, QueueMessages, QueueBytes int
}

type RoomReplies struct {
	Read    int
	Dropped RoomDrops
}

func RoomSubject(document, kind string) (string, error) {
	return buildRoomSubject(document, kind, false)
}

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

const (
	roomSealVersion  = 1
	roomStampSize    = 1 + 8
	roomHeaderSize   = roomStampSize + chacha20poly1305.NonceSizeX
	RoomSealOverhead = roomHeaderSize + chacha20poly1305.Overhead
)

// RoomSeal is one AEAD for each room key. Seal uses the first, and Open tries them all, so a key can be
// rotated. The subject is part of what is sealed: a message opens only under the subject that it was
// sealed for.
type RoomSeal []cipher.AEAD

func NewRoomSeal(keys [][]byte) (RoomSeal, error) {
	if len(keys) == 0 {
		return nil, errors.New("bus: rooms require at least one room key")
	}
	seal := make(RoomSeal, len(keys))
	for i, key := range keys {
		aead, err := chacha20poly1305.NewX(key)
		if err != nil {
			return nil, fmt.Errorf("bus: room key %d must be %d bytes", i, chacha20poly1305.KeySize)
		}
		seal[i] = aead
	}
	return seal, nil
}

func (s RoomSeal) Seal(subject string, data []byte, now time.Time) []byte {
	wire := make([]byte, roomHeaderSize, RoomSealOverhead+len(data))
	wire[0] = roomSealVersion
	binary.BigEndian.PutUint64(wire[1:roomStampSize], uint64(now.UnixMilli()))
	nonce := wire[roomStampSize:roomHeaderSize]
	rand.Read(nonce)
	aad := roomAssociatedData(wire, subject)
	return s[0].Seal(wire, nonce, data, aad)
}

func (s RoomSeal) Open(subject string, wire []byte, now time.Time) (data []byte, sent time.Time, ok bool) {
	if len(wire) < RoomSealOverhead || wire[0] != roomSealVersion {
		return nil, time.Time{}, false
	}
	sent = time.UnixMilli(int64(binary.BigEndian.Uint64(wire[1:roomStampSize])))
	if age := now.Sub(sent); age < -RoomSealWindow || age > RoomSealWindow {
		return nil, time.Time{}, false
	}
	aad := roomAssociatedData(wire, subject)
	nonce, ciphertext := wire[roomStampSize:roomHeaderSize], wire[roomHeaderSize:]
	dst := make([]byte, 0, len(wire)-RoomSealOverhead)
	for _, key := range s {
		if data, err := key.Open(dst, nonce, ciphertext, aad); err == nil {
			return data, sent, true
		}
	}
	return nil, time.Time{}, false
}

func roomAssociatedData(wire []byte, subject string) []byte {
	aad := make([]byte, roomStampSize, roomStampSize+len(subject))
	copy(aad, wire[:roomStampSize])
	return append(aad, subject...)
}

type Rooms struct {
	client *Client
	seal   RoomSeal

	mu     sync.Mutex
	subs   map[*RoomSubscription]struct{}
	closed atomic.Bool
}

func NewRooms(client *Client, keys [][]byte) (*Rooms, error) {
	seal, err := NewRoomSeal(keys)
	if err != nil {
		return nil, err
	}
	return newRooms(client, seal), nil
}

func ConnectRooms(urls []string, keys [][]byte, options ...ConnectOption) (*Rooms, error) {
	seal, err := NewRoomSeal(keys)
	if err != nil {
		return nil, err
	}
	client, err := Connect(urls, options...)
	if err != nil {
		return nil, err
	}
	return newRooms(client, seal), nil
}

// CheckRoomKeys returns the error that ConnectRooms gives for keys, before a caller reads the credential to connect with.
func CheckRoomKeys(keys [][]byte) error {
	_, err := NewRoomSeal(keys)
	return err
}

func newRooms(client *Client, seal RoomSeal) *Rooms {
	r := &Rooms{client: client, seal: seal, subs: make(map[*RoomSubscription]struct{})}
	client.AddReconnectHook(r.rebind)
	return r
}

// RoomConnection is what one reading says of a process's connection for room messages.
type RoomConnection int

// The readings of a room connection. RoomRenewing is a connection that a planned renewal of its
// login (natscred.Renewals) cut less than RoomRenewalLimit ago, and RoomCut every other one that is
// not connected.
const (
	RoomCut RoomConnection = iota
	RoomRenewing
	RoomConnected
)

// RoomRenewalLimit is how long a planned renewal can keep a room connection away before it reads
// RoomCut. At a renewal nats.go dials at once, and it waits a second before it dials again, so a
// renewal that passes this limit is not about to end.
const RoomRenewalLimit = 500 * time.Millisecond

func (r *Rooms) Connection() RoomConnection { return r.client.roomConnection() }

func (c *Client) roomConnection() RoomConnection {
	c.connFlagMu.Lock()
	defer c.connFlagMu.Unlock()
	if c.connectedConn.Load() != nil {
		return RoomConnected
	}
	cut := c.connReports[c.installedConn].renewalCut
	if !cut.IsZero() && c.ownClock().Now().Sub(cut) < RoomRenewalLimit {
		return RoomRenewing
	}
	return RoomCut
}

func (r *Rooms) ConnectionChanged() <-chan struct{} { return r.client.ConnectionChanged() }

func (r *Rooms) MaxPayload() int64 {
	r.client.mu.Lock()
	conn, awaiting := r.client.Conn, r.client.awaitingConnection
	r.client.mu.Unlock()
	if conn == nil || (awaiting && !conn.IsConnected()) {
		return 0
	}
	return max(0, conn.MaxPayload()-RoomSealOverhead)
}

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
		r.client.Close()
		return nil
	}
	drainErr := r.client.Drain(5 * time.Second)
	if errors.Is(drainErr, nats.ErrConnectionReconnecting) {
		return nil
	}
	return errors.Join(err, drainErr)
}

func (r *Rooms) Publish(subject string, data []byte) error {
	if r.closed.Load() {
		return ErrRoomsClosed
	}
	if !validRoomSubject(subject, false) {
		return fmt.Errorf("%w: %q", ErrNotRoomSubject, subject)
	}
	return r.publish(subject, data)
}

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
	conn := r.client.Connection()
	wire, err := r.prepareSend(context.Background(), conn, subject, "", data)
	if err == nil {
		err = roomSendError(conn, conn.Publish(subject, wire), len(data))
	}
	if err != nil && r.closed.Load() {
		return ErrRoomsClosed
	}
	return err
}

func (r *Rooms) prepareSend(ctx context.Context, conn *nats.Conn, subject, reply string, data []byte) ([]byte, error) {
	if err := checkRoomSubjectSize(len(subject) + len(reply)); err != nil {
		return nil, err
	}
	if conn == nil {
		return nil, Reconnecting(nats.ErrConnectionReconnecting)
	}
	report, answered := readWithin(ctx, func() roomConnection {
		return roomConnection{closed: conn.IsClosed(), up: conn.IsConnected(), maxPayload: conn.MaxPayload()}
	})
	switch {
	case !answered:
		return nil, reconnectWaitEnded(ctx)
	case report.closed:
		return nil, roomSendError(conn, nats.ErrConnectionClosed, len(data))
	case !report.up:
		return nil, Reconnecting(nats.ErrConnectionReconnecting)
	}
	if int64(len(data)) > report.maxPayload-RoomSealOverhead {
		return nil, roomSendError(conn, nats.ErrMaxPayload, len(data))
	}
	return r.seal.Seal(subject, data, time.Now()), nil
}

type roomConnection struct {
	closed, up bool
	maxPayload int64
}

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
		return reconnectingSend{refusal: err, seen: "the room's connection is closed: " + err.Error()}
	case errors.Is(err, nats.ErrMaxPayload):
		return fmt.Errorf("%w: room body of %d bytes with %d bytes of seal overhead against the server's max payload of %d bytes",
			ErrTooLarge, size, RoomSealOverhead, conn.MaxPayload())
	default:
		return Reconnecting(err)
	}
}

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
	sub, err := r.subscribe(pattern, bound, r.client.Connection(), "", dropped)
	if err != nil {
		return nil, err
	}
	go sub.work(handler)
	return sub, nil
}

func (r *Rooms) Request(ctx context.Context, subject string, data []byte, bound RoomQueueBound, each func(RoomMessage) (done bool)) (replies RoomReplies, err error) {
	if r.closed.Load() {
		return replies, ErrRoomsClosed
	}
	defer func() {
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
	changed := r.client.ConnectionChanged()
	conn := r.client.Connection()
	reply := subject + "." + nuid.Next()
	wire, err := r.prepareSend(ctx, conn, subject, reply, data)
	if err != nil {
		return replies, err
	}

	r.mu.Lock()
	sub, err := r.subscribe(reply, bound, conn, subject, nil)
	r.mu.Unlock()
	if err != nil {
		return replies, roomSendError(conn, err, len(data))
	}
	defer func() {
		_ = sub.Close()
		replies.Dropped = sub.Dropped()
		if (err == context.DeadlineExceeded || err == context.Canceled) &&
			(replies.Dropped.Queue != 0 || replies.Dropped.Channel != 0) {
			err = fmt.Errorf("%w: %w", ErrRepliesDropped, err)
		}
	}()
	if err := ctx.Err(); err != nil {
		return replies, err
	}
	closed := lifeOf(conn).quit
	if err := r.sendRequest(ctx, conn, &nats.Msg{Subject: subject, Reply: reply, Data: wire}, len(data)); err != nil {
		return replies, err
	}
	lost := false
	for {
		if err := ctx.Err(); err != nil {
			return replies, err
		}
		if answer, ok := sub.next(); ok {
			if answer.noResponders {
				return replies, ErrNoResponders
			}
			replies.Read++
			if each(answer.message) {
				return replies, nil
			}
			continue
		}
		if lost {
			return replies, fmt.Errorf("bus: room request to %q: %w", subject, r.client.lostOrClosed(nil, false))
		}
		select {
		case <-sub.ready:
		case <-sub.stop:
			return replies, ErrRoomsClosed
		case <-ctx.Done():
			return replies, ctx.Err()
		case <-closed:
			closed, lost = nil, !r.client.stopped()
		case <-changed:
			changed = r.client.ConnectionChanged()
			if r.client.stopped() {
				changed = nil
			} else {
				lost = r.client.Connection() != conn
			}
		}
	}
}

func (r *Rooms) sendRequest(ctx context.Context, conn *nats.Conn, msg *nats.Msg, size int) error {
	var refused error
	err := r.client.publishConfirmed(ctx, conn, msg, func(sealed *nats.Msg) error {
		refused = roomSendError(conn, conn.PublishMsg(sealed), size)
		return refused
	})
	switch {
	case refused != nil:
		return refused
	case errors.Is(err, ErrWindowEndedBeforePublish):
		return err
	default:
		return nil
	}
}

func (r *Rooms) subscribe(pattern string, bound RoomQueueBound, conn *nats.Conn, requestSubject string, dropped func(RoomMessage)) (*RoomSubscription, error) {
	if r.closed.Load() {
		return nil, ErrRoomsClosed
	}
	if bound.Messages <= 0 || bound.Bytes <= 0 {
		return nil, errors.New("bus: room queue bounds must be positive")
	}
	sub := &RoomSubscription{
		rooms: r, pattern: pattern, requestSubject: requestSubject, byteLimit: bound.Bytes,
		incoming: make(chan *nats.Msg, bound.Messages),
		queue:    make([]roomDelivery, bound.Messages),
		ready:    make(chan struct{}, 1),
		stop:     make(chan struct{}),
	}
	if conn != nil {
		err := sub.bind(conn)
		if err != nil && (requestSubject != "" || !errors.Is(err, nats.ErrConnectionClosed)) {
			return nil, err
		}
	}
	if requestSubject == "" {
		sub.lost = make(chan struct{}, 1)
		sub.done = make(chan struct{})
	}
	r.subs[sub] = struct{}{}
	go sub.forward(dropped)
	return sub, nil
}

func (r *Rooms) rebind(ctx context.Context, conn *nats.Conn) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	type lived struct {
		sub        *RoomSubscription
		reconnects uint64
	}
	var signal []lived
	for sub := range r.subs {
		if sub.requestSubject != "" {
			continue
		}
		sub.mu.Lock()
		rebound := sub.conn != conn
		if err := sub.bind(conn); err != nil {
			sub.mu.Unlock()
			return err
		}
		if rebound {
			sub.up = false
		}
		through, reconnects := sub.livedThrough(conn)
		sub.mu.Unlock()
		if through {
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
