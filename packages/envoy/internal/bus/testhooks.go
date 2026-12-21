package bus

import "sync/atomic"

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

// StreamRead is one stream message get of a Client (LastBySubject, NextBySubject,
// NextBySubjectSince, MessageAt) as a StreamReadAnswer sees it: the stream it reads, the subject or
// filter it names, "" for MessageAt, and the sequence it names, 0 for LastBySubject and
// NextBySubjectSince.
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
