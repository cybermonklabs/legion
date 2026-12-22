package bus

import (
	"cmp"
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// firstConnectGate holds the channel the first-connect callback of a client that connects in the
// background waits on, once it has recorded the connection's report for the connected flag
// (Client.noteConnection) and before it logs the connection and runs onConnect
// (connectInBackground). Only tests set it (HoldFirstConnectForTest); it is nil otherwise, and the
// callback waits for nothing.
var firstConnectGate atomic.Pointer[<-chan struct{}]

// HoldFirstConnectForTest makes the first-connect callback of every client that connects in the
// background from here on wait until gate is closed, until the function it answers puts the gate
// it found back. It is for tests alone: it holds the moment nats.go reports the connection
// CONNECTED, which the client's connected flag takes, and the moment the client hears of it
// (onConnect) apart, so a test can land that callback inside work it chooses.
func HoldFirstConnectForTest(gate <-chan struct{}) (restore func()) {
	previous := firstConnectGate.Swap(&gate)
	return func() { firstConnectGate.Store(previous) }
}

// AwaitingConnectionForTest reports whether c connects in the background and has yet to run its
// first-connect callback (onConnect). It is for tests alone, which read it beside
// HoldFirstConnectForTest.
func (c *Client) AwaitingConnectionForTest() bool { return c.awaitingFirstConnection() }

// severResetHook is called by Sever once it has reset every socket of the connection and before it
// closes the connection. Only tests set it (AfterSeverResetForTest); it is nil otherwise, and Sever
// calls nothing between the two.
var severResetHook atomic.Pointer[func()]

// AfterSeverResetForTest makes every Sever from here on call reset once it has reset every socket
// of the connection (severableDialer.sever) and before it closes the connection, until the
// function it answers puts the hook it found back. reset runs on the caller of Sever, so it must
// not wait. It is for tests alone: a test that holds nats.go's connection lock itself, so the close
// that follows the reset waits for that lock and no state of the connection can be read without
// it, reads the hook as the one fact that the sever has reset the sockets.
func AfterSeverResetForTest(reset func()) (restore func()) {
	previous := severResetHook.Swap(&reset)
	return func() { severResetHook.Store(previous) }
}

// StreamRead is one stream message get of a Client (LastBySubject, NextBySubject, MessageAt) as a
// StreamReadAnswer sees it: the stream it reads, the subject or filter it names, "" for MessageAt,
// and the sequence it names, 0 for LastBySubject.
type StreamRead struct {
	Stream  string
	Subject string
	Seq     uint64
}

// StreamReadAnswer answers read in the place of the stream's leader: with leader's answer, which
// it gets by calling leader, or with one of its own. nats-server v2.15.4 answers "no message"
// (ErrNoMessage) for a load error and from a leader that lost its quorum too, and a copy that is
// behind answers an older message or none.
type StreamReadAnswer func(read StreamRead, leader func() (SubjectMessage, error)) (SubjectMessage, error)

// AnswerStreamReadsForTest makes answer answer each stream message get of c from here on, until the
// function it returns puts back the answer it found. It is for tests alone: a test answers chosen
// reads, by subject and by call, as a server that lost its quorum or a copy that is behind does,
// and reads what a caller decides on that answer.
func (c *Client) AnswerStreamReadsForTest(answer StreamReadAnswer) (restore func()) {
	previous := c.streamReads.Swap(&answer)
	return func() { c.streamReads.Store(previous) }
}

// ReaderRead is one Reader.Next as a ReaderReadAnswer sees it: the stream, the reader's filter, the
// sequence it reads from and the most messages it asks for.
type ReaderRead struct {
	Stream, Filter string
	Start          uint64
	Max            int
}

// ReaderReadAnswer answers read in the place of the reader's consumer: with the consumer's answer,
// which it gets by calling consumer, or with one of its own. A consumer on a peer that is behind
// answers fewer messages than the stream holds, and a pending count of 0 below the stream's tail.
type ReaderReadAnswer func(read ReaderRead, consumer func() ([]SubjectMessage, uint64, error)) ([]SubjectMessage, uint64, error)

// AnswerReaderReadsForTest makes answer answer each Reader.Next of a reader c opened from here on,
// until the function it returns puts back the answer it found. It is for tests alone.
func (c *Client) AnswerReaderReadsForTest(answer ReaderReadAnswer) (restore func()) {
	previous := c.readerReads.Swap(&answer)
	return func() { c.readerReads.Store(previous) }
}

// RecordedRead is one read a recording client made (RecordConditionalSendsForTest): the stream it
// read, the subject or filter it named, which for a read by sequence alone is the subject of the
// message it found, the sequence it answered, 0 for no message, when it was sent, and the number of
// its connection.
type RecordedRead struct {
	Stream, Subject string
	Answered        uint64
	At              time.Time
	Conn            uint64
}

// ConditionalSend is one conditional write a recording client sent: the stream and the subject it
// wrote, the subject its condition names (Expects) and the last sequence it expects there, when it
// was sent and the number of its connection, and Rests, the latest read of Expects made before it
// that answered Expected, nil where none did.
type ConditionalSend struct {
	Stream, Subject, Expects string
	Expected                 uint64
	Sent                     time.Time
	Conn                     uint64
	Rests                    *RecordedRead
}

// RecordConditionalSendsForTest makes c keep each read that answers it from here on and hand record
// each conditional write it sends, until the function it returns puts back the recorder it found;
// the reads kept go with the recorder. The reads are the stream message gets (LastBySubject,
// NextBySubject, MessageAt), the leader reads of a key of a bucket handle on c's connection
// (KeyValue's NewestFromLeader and the reads made through it, GetRevisionFromLeader,
// LastRevisionFromLeader) and the guard's reads through c's APIRequester (ReadSubject). A
// conditional write is one that carries Nats-Expected-Last-Subject-Sequence: each key write of
// kv_keys.go but PutKey, each conditional write of subject_messages.go and each message of a
// PublishBatch, and so each guarded create's write (CreateIfAbsent) that c sends. A connection is
// numbered from 1 in the order the recorder meets it: c's connection, and each one c dials after a
// close; nats.go's reconnect in place keeps its connection. record runs on the sending goroutine
// before the write goes out, so it must not wait. It is for tests alone: a test reads from it
// whether each write rests on a read made after a moment it chooses.
func (c *Client) RecordConditionalSendsForTest(record func(ConditionalSend)) (restore func()) {
	previous := c.conditionalSends.Swap(&sendRecorder{record: record})
	return func() { c.conditionalSends.Store(previous) }
}

// sendRecorder is what a recording client keeps (RecordConditionalSendsForTest): the latest read of
// each subject that answered each sequence, and the number it gave each connection.
type sendRecorder struct {
	record func(ConditionalSend)

	mu    sync.Mutex
	reads map[keptRead]RecordedRead
	conns map[*nats.Conn]uint64
}

// keptRead names the reads of a subject of a stream that answered one sequence.
type keptRead struct {
	stream, subject string
	answered        uint64
}

// recording is c's recorder (RecordConditionalSendsForTest), nil where none is set and for a nil c.
func (c *Client) recording() *sendRecorder {
	if c == nil {
		return nil
	}
	return c.conditionalSends.Load()
}

// recording is the recorder of the client whose APIRequester api sends through, with that client,
// and nil for any other requester.
func (api JetStreamAPI) recording() (*sendRecorder, *Client) {
	requests, ok := api.Requests.(APIRequester)
	if !ok {
		return nil, nil
	}
	return requests.client.recording(), requests.client
}

// recordedConn is c's connection now, read without c's lock (severable) where c dialled it.
func (c *Client) recordedConn() *nats.Conn {
	if current := c.severable.Load(); current != nil {
		return current.conn
	}
	return c.Connection()
}

// connLocked is conn's number, the next one where the recorder meets conn first, and 0 for none.
// The caller holds r.mu.
func (r *sendRecorder) connLocked(conn *nats.Conn) uint64 {
	if conn == nil {
		return 0
	}
	if number, ok := r.conns[conn]; ok {
		return number
	}
	if r.conns == nil {
		r.conns = map[*nats.Conn]uint64{}
	}
	number := uint64(len(r.conns)) + 1
	r.conns[conn] = number
	return number
}

// read keeps a read of subject of stream that answered answered, sent at at on conn, in place of an
// earlier one that answered the same.
func (r *sendRecorder) read(stream, subject string, answered uint64, at time.Time, conn *nats.Conn) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := keptRead{stream: stream, subject: subject, answered: answered}
	if kept, ok := r.reads[key]; ok && kept.At.After(at) {
		return
	}
	if r.reads == nil {
		r.reads = map[keptRead]RecordedRead{}
	}
	r.reads[key] = RecordedRead{Stream: stream, Subject: subject, Answered: answered, At: at, Conn: r.connLocked(conn)}
}

// sent hands record msg, a write to stream sent at at on conn, where its headers make it conditional
// on a subject's last sequence, with the latest read kept of that subject that answered that
// sequence.
func (r *sendRecorder) sent(stream string, msg *nats.Msg, at time.Time, conn *nats.Conn) {
	expected, err := strconv.ParseUint(msg.Header.Get(jetstream.ExpectedLastSubjSeqHeader), 10, 64)
	if err != nil {
		return
	}
	send := ConditionalSend{
		Stream: stream, Subject: msg.Subject, Expects: cmp.Or(msg.Header.Get(jetstream.ExpectedLastSubjSeqSubjHeader), msg.Subject),
		Expected: expected, Sent: at,
	}
	r.mu.Lock()
	send.Conn = r.connLocked(conn)
	if read, ok := r.reads[keptRead{stream: stream, subject: send.Expects, answered: expected}]; ok {
		send.Rests = &read
	}
	r.mu.Unlock()
	r.record(send)
}

// streamRead makes read, a stream message get of c, through get, and keeps what it answered: the
// message's sequence under the subject or filter read names, or the message's own subject for a
// read by sequence alone, and 0 for no message where read names one.
func (r *sendRecorder) streamRead(c *Client, read StreamRead, get func() (SubjectMessage, error)) (SubjectMessage, error) {
	at, conn := c.ownClock().Now(), c.recordedConn()
	message, err := get()
	switch {
	case err == nil:
		r.read(read.Stream, cmp.Or(read.Subject, message.Subject), message.Sequence, at, conn)
	case read.Subject != "" && errors.Is(err, ErrNoMessage):
		r.read(read.Stream, read.Subject, 0, at, conn)
	}
	return message, err
}

// keyRead makes get, a leader read of stream, the stream of a bucket handle that owner owns on
// conn, and keeps what it answered: for the newest message of subject, a key's or a pattern of
// keys', the message's sequence, 0 where it holds none, and for a read of one revision the
// message's sequence under its own subject.
func (r *sendRecorder) keyRead(owner *Client, conn *nats.Conn, stream, subject string, revision uint64, get func() (*nats.RawStreamMsg, error)) (*nats.RawStreamMsg, error) {
	at := owner.ownClock().Now()
	message, err := get()
	switch {
	case err == nil && revision == 0:
		r.read(stream, subject, message.Sequence, at, conn)
	case err == nil:
		r.read(stream, message.Subject, message.Sequence, at, conn)
	case revision == 0 && errors.Is(err, nats.ErrMsgNotFound):
		r.read(stream, subject, 0, at, conn)
	}
	return message, err
}

// subjectRead makes the guard's read of subject of stream through c's APIRequester, through read,
// and keeps the last sequence it answered, 0 where the subject is not listed.
func (r *sendRecorder) subjectRead(c *Client, stream, subject string, read func() (SubjectRead, error)) (SubjectRead, error) {
	at, conn := c.ownClock().Now(), c.recordedConn()
	got, err := read()
	if err == nil {
		r.read(stream, subject, got.Seq, at, conn)
	}
	return got, err
}

type streamReadStep uint8

const (
	beforeStreamJS streamReadStep = iota
	beforeStreamAnswerWait
	beforeStreamAnswerSent
	streamAnswered
	afterStreamReport
	beforeConnectionChanged
	beforeConnected
)

// streamReadStepHook runs at the steps of the stream read and the connection wait (streamReadStep):
// before the stream read and the connection wait take a lock, so a test can end a live context at
// that step while holding the lock itself; and at the stream read's wait (streamReadWatch), before
// it reads its request's answer and its listener's report, before and once its request puts its
// answer where that wait reads it, and once the wait has taken a report, so a test can choose
// which of the two the wait takes first. Only tests set it.
var streamReadStepHook atomic.Pointer[func(*Client, streamReadStep)]
