// The reads and the conditional writes of one subject, or one sequence, of any stream the caller
// names, as methods of a Client on its connection: LastBySubject, NextBySubject, MessageAt,
// PublishIfLastSubjectSequence and PublishIfLastSubjectSequenceWithID. The catch-up service makes
// them against ENVOY_MAILBOXES, ENVOY_NOTIFICATIONS, ENVOY_CATCHUP_REQUESTS and the streams of its
// buckets. Each takes and answers bus types alone (SubjectMessage, SubjectWrite, StoredAck), so a
// service holds no handle of nats.go's.
//
// Each read is a stream message get, `$JS.API.STREAM.MSG.GET.<stream>`, which the stream's leader
// alone answers (nats-server v2.15.1 jetstream_api.go:3956-3958), and never a direct get,
// `$JS.API.DIRECT.GET.<stream>`, which nats-server hands to any copy of the stream that is 90%
// caught up (kv_leader_read.go records the same hazard for a bucket's key). A copy that has not
// applied a write made a moment ago answers an older message than the newest, or none at all, so
// a write fenced on the sequence it answered is refused at every attempt, and a decision taken on
// a message being absent takes away what is still there. nats.go's own reads of a stream
// (Stream.GetMsg, Stream.GetLastMsgForSubject) send a direct get to every stream created
// AllowDirect, and open the stream with a read of its info first, so these send the stream message
// get themselves, on the client's connection (Connection).
//
// A write carries no Nats-Msg-Id derived from what it names. A stream drops a message whose id it
// already holds, whatever its subject (nats-server v2.15.1 server/stream.go, checkMsgId), and
// sessions publish into the streams the catch-up service writes its records to. A session that
// could predict an id derived from what a record names could store a message under that id first,
// and the record would be dropped as its duplicate. A write is fenced on the last sequence of its
// subject, or of a filter, instead, which no session can take ahead of it. Only
// PublishIfLastSubjectSequenceWithID carries an id, the one its caller names: an id drawn at
// random and kept where no session writes, for a message that must be stored once however often
// it is sent.
//
// A ctx that carries no deadline bounds each call by the client's request wait (jetStreamWait:
// WithRequestWait's, or RequestTimeout), which a zero-value Client holding only a connection in
// Conn answers too.

package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
)

// SubjectMessage is one message as a stream stores it or a subscription receives it: its subject,
// its headers, its data, its stream sequence (0 for a core message) and the time the stream stored
// it (zero for a core message).
type SubjectMessage struct {
	Subject  string
	Header   map[string][]string
	Data     []byte
	Sequence uint64
	Time     time.Time
}

// SubjectWrite is one message to write: its subject, its headers and its data.
type SubjectWrite struct {
	Subject string
	Header  map[string][]string
	Data    []byte
}

// ErrWrongLastSequence is wrapped by the error of a PublishIfLastSubjectSequence the stream
// refused because the last sequence of the subject, or of the filter, is no longer the one the
// write names: a write landed after the caller's read. The caller reads again and writes at the
// sequence it then reads. The stream's own answer is wrapped beside it: JetStream error 10071, or
// 10164 from the leader of a replicated stream whose winning write is still being replicated.
var ErrWrongLastSequence = errors.New("bus: the stream's last sequence is not the one the write names")

// ErrLastSequenceZero is wrapped beside ErrWrongLastSequence by the error of a conditional write
// the stream refused while it read the condition's last sequence as 0 (JetStream error 10071,
// "wrong last sequence: 0"), though the write named another. A caller that read the subject at the
// stream's leader holding a message just before takes it for a subject the leader lists but whose
// last message it cannot read (nats-io/nats-server#9072), as the guard does (CreateIfAbsent).
var ErrLastSequenceZero = errors.New("bus: the stream read the last sequence the write names as 0")

// ErrPublishCarriesMsgID is wrapped by the error of a write whose headers carry Nats-Msg-Id where
// the operation sets it (StoreMessage, which takes the id apart) or forbids it
// (PublishIfLastSubjectSequence), refused before anything is sent.
var ErrPublishCarriesMsgID = errors.New("bus: the write's headers carry a Nats-Msg-Id the operation sets or forbids")

// ErrStoreUnsent is wrapped by the error of a stored write refused by its final store permission
// (WithStoreGate), or whose sending ended before handoff (PublishIfLastSubjectSequenceSentWithin):
// the stream stores none of it.
var ErrStoreUnsent = errors.New("bus: the write was refused before it was sent")

// LastBySubject reads the newest message stream holds on subject from the stream's leader: one
// stream message get naming last_by_subj, never a direct get (this file's header says why). It
// answers the message as the stream stores it: its subject, its sequence, the time the stream
// stored it, its headers and its data. A wildcard subject reads the newest message on any subject
// it matches, and ">" the newest the stream still holds, whatever has left after it
// (newestOnAnySubject). A key is read as its bucket's stream message: stream KV_<bucket>, subject
// $KV.<bucket>.<key>, whose KV-Operation header is DEL or PURGE for a marker.
//
// A subject the stream holds no message on is ErrNoMessage, the leader's answer; a stream that does
// not exist is ErrNoStream. Each wraps the stream's own answer, a *jetstream.APIError. A subject
// NATS does not accept, an empty one included, is ErrInvalidSubject, refused before anything is
// sent. A refusal of the send while nats.go reconnects the connection is ErrReconnecting. Any other
// error decides nothing about the subject.
func (c *Client) LastBySubject(ctx context.Context, stream, subject string) (SubjectMessage, error) {
	message, err := c.streamMessageGet(ctx, StreamRead{Stream: stream, Subject: subject}, lastStoredMessageRequest{LastFor: subject}, subject == ">", subject)
	if err != nil {
		return SubjectMessage{}, fmt.Errorf("bus: read the newest message on %s of stream %s from its leader: %w", subject, stream, err)
	}
	return message, nil
}

// NextBySubject reads the first message stream holds at or after sequence seq on a subject filter
// matches (wildcards allowed) from the stream's leader: one stream message get naming seq and
// next_by_subj, never a direct get (this file's header says why). A sequence below the stream's
// first reads from the first message it still holds. It answers the message as LastBySubject does.
//
// ErrNoMessage says that the filter matches no message at or after seq, which the leader shows
// (holdsFrom): nats-server answers "no message" for a read that failed too, as for a block of the
// stream's store that it cannot open (v2.15.4 server/jetstream_api.go, jsMsgGetRequest). A "no
// message" where the leader holds one is read once more, and a second one is ErrUnreadableSubject,
// so a caller never takes a part of a subject for the whole of it. An error of the reads that show
// the end is the call's own. Its other errors are LastBySubject's. An empty filter is refused too,
// before anything is sent: the stream would answer it with the message at seq, whatever its
// subject, where seq is not 0.
func (c *Client) NextBySubject(ctx context.Context, stream, filter string, seq uint64) (SubjectMessage, error) {
	named := func(err error) error {
		return fmt.Errorf("bus: read the first message at or after sequence %d on %s of stream %s from its leader: %w", seq, filter, stream, err)
	}
	for missed := false; ; missed = true {
		message, err := c.streamMessageGet(ctx, StreamRead{Stream: stream, Subject: filter, Seq: seq}, struct {
			Seq     uint64 `json:"seq"`
			NextFor string `json:"next_by_subj"`
		}{Seq: seq, NextFor: filter}, false, filter)
		if err == nil {
			return message, nil
		}
		if !errors.Is(err, ErrNoMessage) {
			return SubjectMessage{}, named(err)
		}
		held, heldErr := c.holdsFrom(ctx, stream, filter, seq)
		switch {
		case heldErr != nil:
			return SubjectMessage{}, named(heldErr)
		case !held:
			return SubjectMessage{}, named(err)
		case missed:
			return SubjectMessage{}, named(&UnreadableSubjectError{Stream: stream, Subject: filter})
		}
	}
}

// holdsFrom reports whether stream's leader shows a message at or after sequence seq on a subject
// filter matches: the newest message on the filter is one, or, where that read answers "no message"
// too, the leader's index, which reads no stored message, lists a subject under the filter.
func (c *Client) holdsFrom(ctx context.Context, stream, filter string, seq uint64) (bool, error) {
	newest, err := c.LastBySubject(ctx, stream, filter)
	if !errors.Is(err, ErrNoMessage) {
		return newest.Sequence >= seq, err
	}
	status, err := c.StreamStatus(ctx, stream, filter)
	return len(status.Subjects) > 0, err
}

// MessageAt reads the message stream holds at sequence seq from the stream's leader: one stream
// message get naming seq alone, never a direct get (this file's header says why). It answers the
// message as LastBySubject does. A writer reads with it the copy a StoredAck names as the stream's
// duplicate, to learn whether that copy is the message it meant to store.
//
// A sequence that holds no message, one the stream never stored or no longer holds, is
// ErrNoMessage, the leader's answer; its other errors are LastBySubject's.
func (c *Client) MessageAt(ctx context.Context, stream string, seq uint64) (SubjectMessage, error) {
	message, err := c.streamMessageGet(ctx, StreamRead{Stream: stream, Seq: seq}, struct {
		Seq uint64 `json:"seq"`
	}{Seq: seq}, false)
	if err != nil {
		return SubjectMessage{}, fmt.Errorf("bus: read the message at sequence %d of stream %s from its leader: %w", seq, stream, err)
	}
	return message, nil
}

// streamMessageGet sends request, the stream message get read, to read.Stream's leader on the
// client's connection, and answers the message the stream stores. subjects are the subject or
// filter the request names, none for a read by sequence alone (MessageAt): one a read cannot filter
// on (CheckFilterSubject), an empty one included, is refused before anything is sent, and so is a
// stream name that would not stay one token of the request's subject (checkName). A recording
// client keeps what the read answered (RecordConditionalSendsForTest).
func (c *Client) streamMessageGet(ctx context.Context, read StreamRead, request any, lastAny bool, subjects ...string) (SubjectMessage, error) {
	for _, subject := range subjects {
		if err := CheckFilterSubject(subject); err != nil {
			return SubjectMessage{}, err
		}
	}
	if err := checkName("stream", read.Stream); err != nil {
		return SubjectMessage{}, err
	}
	if recorder := c.conditionalSends.Load(); recorder != nil {
		return recorder.streamRead(c, read, func() (SubjectMessage, error) { return c.answerStreamRead(ctx, read, request, lastAny) })
	}
	return c.answerStreamRead(ctx, read, request, lastAny)
}

// answerStreamRead answers read, whose stream message get is request: from read.Stream's leader, or
// from a test's answer in the leader's place (AnswerStreamReadsForTest).
func (c *Client) answerStreamRead(ctx context.Context, read StreamRead, request any, lastAny bool) (SubjectMessage, error) {
	leader := func() (SubjectMessage, error) {
		message, err := c.leaderMessageGet(ctx, read, request)
		if lastAny && errors.Is(err, ErrNoMessage) {
			return c.newestOnAnySubject(ctx, read.Stream, err)
		}
		return message, err
	}
	if answer := c.streamReads.Load(); answer != nil {
		return (*answer)(read, leader)
	}
	return leader()
}

// newestOnAnySubject is the newest message stream holds once a get by last_by_subj ">" has answered
// none, a "no message". nats-server answers that get from the stream's last sequence, which stays
// after its message has left by age or a delete, whatever the stream still holds (v2.15.4
// server/filestore.go and memstore.go, LoadLastMsg). It answers a get on "*.>" and one on "*" from
// its index of subjects, and the newer of the two is the stream's newest. One that answers "no
// message" too is read again where the leader's index lists a subject under it, and a second one is
// ErrUnreadableSubject, so an older message on one of them never stands for a newer one on the other
// that the leader cannot read. Where the index lists none under either, the answer is none.
func (c *Client) newestOnAnySubject(ctx context.Context, stream string, none error) (SubjectMessage, error) {
	var newest SubjectMessage
	for _, filter := range []string{"*.>", "*"} {
		for missed := false; ; missed = true {
			message, err := c.leaderMessageGet(ctx, StreamRead{Stream: stream, Subject: filter}, lastStoredMessageRequest{LastFor: filter})
			if err == nil {
				if message.Sequence > newest.Sequence {
					newest = message
				}
				break
			}
			if !errors.Is(err, ErrNoMessage) {
				return SubjectMessage{}, err
			}
			status, err := c.StreamStatus(ctx, stream, filter)
			if err != nil {
				return SubjectMessage{}, err
			}
			if len(status.Subjects) == 0 {
				break
			}
			if missed {
				return SubjectMessage{}, &UnreadableSubjectError{Stream: stream, Subject: filter}
			}
		}
	}
	if newest.Sequence == 0 {
		return SubjectMessage{}, none
	}
	return newest, nil
}

// leaderMessageGet sends request, the stream message get of read, to read.Stream's leader on the
// client's connection, and answers the message the stream stores.
//
// ctx bounds the request; one carrying no deadline is bounded by the client's request wait
// (jetStreamWait). nats.go's wait for its connection lock, which it holds through a reconnect's
// dial and handshake, is one ctx cannot end, so the request runs on a goroutine of its own beside
// the caller's wait (Bounded): a request ctx ends first answers ctx's error at once, and its
// goroutine ends once nats.go lets the lock go, which a read does with nothing changed. The request
// goes to the default JetStream API prefix (`$JS.API.`), where every connection of this module
// sends its own. A refusal of the send while nats.go reconnects the connection is ErrReconnecting
// (Reconnecting); the stream's error answer is named by streamAnswer.
// Under AskAgain the request is asked again while no leader answers it.
func (c *Client) leaderMessageGet(ctx context.Context, read StreamRead, request any) (SubjectMessage, error) {
	body, err := json.Marshal(request)
	if err != nil {
		return SubjectMessage{}, err
	}
	conn, err := c.liveConnection()
	if err != nil {
		return SubjectMessage{}, err
	}
	ctx, cancel := c.requestBoundAs(ctx, TimedRequest{Op: TimedRead, Subject: read.Subject})
	defer cancel()
	return askLeader(ctx, func(ctx context.Context) (SubjectMessage, error) {
		return c.askMessageGet(ctx, conn, read.Stream, body)
	})
}

// askMessageGet is one send of body, a stream message get, to stream's leader on conn (leaderMessageGet).
func (c *Client) askMessageGet(ctx context.Context, conn *nats.Conn, stream string, body []byte) (SubjectMessage, error) {
	if err := c.connectionReady(ctx, conn); err != nil {
		return SubjectMessage{}, err
	}
	reply, _, err := Bounded(ctx, nil, func() (*nats.Msg, error) {
		return conn.RequestWithContext(ctx, jsAPI("STREAM.MSG.GET", stream), body)
	})
	if err != nil {
		return SubjectMessage{}, c.readConnectionError(err)
	}
	var response struct {
		Message *struct {
			Subject  string    `json:"subject"`
			Sequence uint64    `json:"seq"`
			Header   []byte    `json:"hdrs"`
			Data     []byte    `json:"data"`
			Time     time.Time `json:"time"`
		} `json:"message"`
		Error *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &response); err != nil {
		return SubjectMessage{}, fmt.Errorf("decode the stream's answer: %w", err)
	}
	if response.Error != nil {
		return SubjectMessage{}, streamAnswer(response.Error)
	}
	if response.Message == nil {
		return SubjectMessage{}, errors.New("the stream's answer holds no message")
	}
	stored := response.Message
	var header nats.Header
	if len(stored.Header) > 0 {
		if header, err = nats.DecodeHeadersMsg(stored.Header); err != nil {
			return SubjectMessage{}, fmt.Errorf("decode the headers of the message at %d: %w", stored.Sequence, err)
		}
	}
	return SubjectMessage{
		Subject:  stored.Subject,
		Header:   header,
		Data:     stored.Data,
		Sequence: stored.Sequence,
		Time:     stored.Time,
	}, nil
}

// liveConnection is the client's connection now (Connection), or an error for a client that holds
// none or made WithoutReconnect whose connection has ended.
func (c *Client) liveConnection() (*nats.Conn, error) {
	conn := c.Connection()
	if c.withoutReconnect && !c.Connected() {
		return nil, ErrConnectionEnded
	}
	if conn == nil {
		return nil, errors.New("bus: the client holds no connection")
	}
	return conn, nil
}

// requestBound is ctx, bounded by the client's request wait (jetStreamWait) on its clock
// (WithClock) where ctx carries no deadline, so a request made under it ends; on a client with a
// request timeout (WithRequestTimeout), ctx bounded by that timeout too (timedRequest).
func (c *Client) requestBound(ctx context.Context) (context.Context, context.CancelFunc) {
	return c.requestBoundAs(ctx, TimedRequest{})
}

// requestBoundAs is requestBound for the request name names.
func (c *Client) requestBoundAs(ctx context.Context, name TimedRequest) (context.Context, context.CancelFunc) {
	if c.requestTimeout > 0 {
		return c.timedRequest(ctx, name)
	}
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return clock.WithShownTimeout(c.ownClock(), ctx, c.jetStreamWait())
}

// errRequestTimedOut is the cause of a request's end at the client's request timeout.
var errRequestTimedOut = errors.New("bus: the request reached the client's request timeout")

// The operations a TimedRequest names.
const (
	TimedRead  = "read"
	TimedStore = "store"
	TimedInfo  = "info"
)

// TimedRequest names a request of a client with a request timeout (WithRequestTimeout) to the
// function told of its end: Op TimedRead for a stream message get, whose Subject is the subject or
// filter it reads; TimedStore for a store sent once, whose Subject is the subject it stores; and
// TimedInfo for a read of a stream's state, whose Subject is the stream. Any other request is the
// zero TimedRequest.
type TimedRequest struct {
	Op, Subject string
}

type timedRequestKey struct{}

// TimedRequestOf is the request that the context WithRequestTimeout's function is told of an end
// with names, and false where no TimedRequest names it.
func TimedRequestOf(ctx context.Context) (TimedRequest, bool) {
	name, ok := ctx.Value(timedRequestKey{}).(TimedRequest)
	return name, ok
}

// timedRequest is ctx bounded by the client's request timeout (WithRequestTimeout) as well, and the
// function that ends it and tells requestEnded of the request's end: how long it took, whether the
// timeout ended it, and under its caller's ctx the name the request has, where it has one.
func (c *Client) timedRequest(ctx context.Context, name TimedRequest) (context.Context, context.CancelFunc) {
	began := time.Now()
	timed, cancel := context.WithTimeoutCause(ctx, c.requestTimeout, errRequestTimedOut)
	return timed, func() {
		timedOut := errors.Is(context.Cause(timed), errRequestTimedOut)
		cancel()
		if c.requestEnded == nil {
			return
		}
		if name != (TimedRequest{}) {
			ctx = context.WithValue(ctx, timedRequestKey{}, name)
		}
		c.requestEnded(ctx, time.Since(began), timedOut)
	}
}

// PublishIfLastSubjectSequence stores msg in stream only while the last sequence stream holds on
// msg's own subject, or on filter where filter is not empty (wildcards allowed), is last: 0 while
// that subject or filter holds no message. It answers the sequence the stream stored msg at. The
// condition travels in the message's headers, Nats-Expected-Last-Subject-Sequence and, for a
// filter, Nats-Expected-Last-Subject-Sequence-Subject, beside Nats-Expected-Stream naming stream,
// so a subject another stream captures is refused rather than stored there. The stream's leader
// judges the condition against every write it has taken. Every other header of msg, Nats-TTL among
// them, goes out as given: a key-value write that must carry a per-message TTL is this write on the
// key's own subject of its bucket's stream.
//
// A write that lost to one that landed after the caller's read is ErrWrongLastSequence: the caller
// reads again (LastBySubject) and writes at the sequence it reads. Where the stream read the last
// sequence as 0, ErrLastSequenceZero is beside it. The message carries no
// Nats-Msg-Id (this file's header says why), and headers that carry one, with any value, are
// refused with ErrPublishCarriesMsgID before anything is sent. The condition is the one the
// arguments name: the expected-stream and expected-last-subject-sequence headers msg carries give
// way to it, on a copy of its headers, and msg itself is left as it came, so a retry sends its own
// condition alone. A subject or filter NATS does not accept is ErrInvalidSubject, refused before
// anything is sent, and a message past the server's max payload is ErrTooLarge, which nats.go
// refuses before it sends anything. A refusal of ENVOY_NOTIFICATIONS at its byte limit is
// ErrStreamFull, which the same write is taken under once room frees, and any other refusal of the
// stream is ErrStreamRefused, beside the stream's own answer, a *jetstream.APIError, and beside
// ErrBucketFull where that stream holds its byte limit: nothing was stored.
//
// It sends one request and never sends again by itself. A send that went out under a live ctx and
// drew no answer, ctx's end before the answer among them, is ErrUnacknowledged: the stream may hold
// the message, so the caller reads back the subject it wrote (LastBySubject or NextBySubject) to
// learn whether it landed, and the condition refuses a second copy where it did. So is a send that
// ctx ended while it waited for nats.go's connection lock, which nats.go holds through a
// reconnect's dial and handshake: it goes out once nats.go lets the lock go. A refusal of the send
// while nats.go reconnects the connection is ErrReconnecting (Reconnecting), and no stream
// answering the subject is ErrNoStreamResponder beside nats.ErrNoResponders, never
// ErrUnacknowledged: nothing of either was stored. ctx bounds the publish and its acknowledgement;
// one carrying no deadline is bounded by the client's request wait (jetStreamWait). Each error
// names the subject, the stream and the condition.
func (c *Client) PublishIfLastSubjectSequence(ctx context.Context, stream string, msg SubjectWrite, filter string, last uint64) (uint64, error) {
	return c.PublishIfLastSubjectSequenceSent(ctx, stream, msg, filter, last, nil)
}

// PublishIfLastSubjectSequenceSent is PublishIfLastSubjectSequence with sent called once the client
// has its live connection and is about to hand the request to nats.go, so a caller that must name
// only writes that may have reached the stream counts none refused before that point: a send check,
// a client whose connection has ended (ErrConnectionEnded) and a connection not yet ready call no
// sent. nats.go can still refuse the request after sent without writing it, so ErrReconnecting,
// ErrTooLarge and ErrStoreUnsent prove nothing went out and the caller takes back what sent recorded;
// every other answer after sent, ErrUnacknowledged among them, may have reached the stream.
// sent may be nil.
func (c *Client) PublishIfLastSubjectSequenceSent(ctx context.Context, stream string, msg SubjectWrite, filter string, last uint64, sent func()) (uint64, error) {
	return c.publishExpecting(ctx, context.Background(), stream, msg, filter, last, sent)
}

// PublishIfLastSubjectSequenceSentWithin is PublishIfLastSubjectSequence whose message goes out only
// while sending lives: it is handed to the connection only where sending has not ended by then, on
// the goroutine that sends it, and otherwise the write answers ErrStoreUnsent, never
// ErrUnacknowledged, while ctx alone bounds the wait for the stream's answer. So a write whose answer
// may outlive the request that made it is not sent after that request's end, and still learns the
// fate of one it sent.
func (c *Client) PublishIfLastSubjectSequenceSentWithin(ctx, sending context.Context, stream string, msg SubjectWrite, filter string, last uint64) (uint64, error) {
	return c.publishExpecting(ctx, sending, stream, msg, filter, last, nil)
}

func (c *Client) publishExpecting(ctx, sending context.Context, stream string, msg SubjectWrite, filter string, last uint64, sent func()) (uint64, error) {
	named := func(err error) error {
		fenced := msg.Subject
		if filter != "" {
			fenced = filter
		}
		return fmt.Errorf("bus: store on %s of stream %s at the last sequence %d of %s: %w", msg.Subject, stream, last, fenced, err)
	}
	ack, err := c.publishIfLast(ctx, sending, stream, msg, filter, last, "", named, sent)
	return ack.Sequence, err
}

// PublishIfLastSubjectSequenceWithID is PublishIfLastSubjectSequence under the publication id id,
// which the message carries as its Nats-Msg-Id, for a message that must be stored once however
// often its writer sends it: an id the writer drew at random and keeps where no session writes,
// since a session that took it first would have the message dropped as its duplicate (this file's
// header). It answers the stream's acknowledgement. A message the stream already holds under id is
// no error: it comes back Duplicate, with the sequence of the copy the stream holds. A replicated
// stream's leader judges id before the condition (nats-server v2.15.4
// checkMsgHeadersPreClusteredProposal), but a lone server judges it after (stream.go,
// processJetStreamMsgWithBatch), so a resend at the sequence its first send was conditional on can
// be ErrWrongLastSequence there, and the writer reads again and sends again under id.
//
// An empty id is ErrNoPublicationID, and headers of msg that carry a Nats-Msg-Id beside id are
// ErrPublishCarriesMsgID, each refused before anything is sent. A clustered stream that still
// stores an earlier send under id refuses it with ErrDuplicateInProcess, which the writer sends
// again once that send is stored. Its other refusals, its lost acknowledgement and its single send
// are PublishIfLastSubjectSequence's, and each error names the id too.
func (c *Client) PublishIfLastSubjectSequenceWithID(ctx context.Context, stream string, msg SubjectWrite, filter string, last uint64, id PublicationID) (StoredAck, error) {
	named := func(err error) error {
		fenced := msg.Subject
		if filter != "" {
			fenced = filter
		}
		return fmt.Errorf("bus: store on %s of stream %s at the last sequence %d of %s under the publication id %q: %w", msg.Subject, stream, last, fenced, id, err)
	}
	if id == "" {
		return StoredAck{}, named(ErrNoPublicationID)
	}
	return c.publishIfLast(ctx, context.Background(), stream, msg, filter, last, id, named, nil)
}

// publishIfLast stores msg in stream once (storeOnce), conditional on the last sequence last of
// msg's subject, or of filter where filter is not empty, under the Nats-Msg-Id id where id is not
// empty, each error named by named. The conditions and the id are set on a copy of msg's headers,
// after the refusals that send nothing: headers carrying a Nats-Msg-Id, then a subject or a filter
// NATS does not accept.
func (c *Client) publishIfLast(ctx, sending context.Context, stream string, msg SubjectWrite, filter string, last uint64, id PublicationID, named func(error) error, sent func()) (StoredAck, error) {
	if _, ok := msg.Header[jetstream.MsgIDHeader]; ok {
		return StoredAck{}, named(ErrPublishCarriesMsgID)
	}
	if err := checkSubject(msg.Subject); err != nil {
		return StoredAck{}, named(err)
	}
	header := nats.Header(maps.Clone(msg.Header))
	if header == nil {
		header = nats.Header{}
	}
	header.Set(jetstream.ExpectedStreamHeader, stream)
	header.Set(jetstream.ExpectedLastSubjSeqHeader, strconv.FormatUint(last, 10))
	if filter == "" {
		delete(header, jetstream.ExpectedLastSubjSeqSubjHeader)
	} else {
		if err := CheckFilterSubject(filter); err != nil {
			return StoredAck{}, named(err)
		}
		header.Set(jetstream.ExpectedLastSubjSeqSubjHeader, filter)
	}
	if id != "" {
		header.Set(jetstream.MsgIDHeader, string(id))
	}
	return c.storeOnce(ctx, sending, stream, &nats.Msg{Subject: msg.Subject, Header: header, Data: msg.Data}, named, sent)
}

// storeOnce sends msg, whose headers carry its stream and its conditions, to the stream once on
// the client's connection, and answers the stream's acknowledgement: the sequence it stored msg at,
// or for a duplicate of a message it holds under msg's Nats-Msg-Id that copy's sequence, Duplicate.
// Each error is named by named: ErrWrongLastSequence beside the stream's refusal of a condition,
// any other refusal as refusedWrite names it (ErrStreamFull for ENVOY_NOTIFICATIONS at its byte
// limit, ErrBucketFull for another stream at its byte limit, ErrDuplicateInProcess,
// ErrStreamRefused), ErrUnacknowledged for a send under a live ctx
// that drew no answer, ErrReconnecting for a send nats.go refused while it reconnects, ErrTooLarge
// for a message past the server's max payload, which nats.go refuses before it sends anything
// (Client.refused), and ErrNoStreamResponder where no stream answers the subject; a write the
// client's WithSendCheck refuses is that check's error, and nothing is sent. ctx bounds the send and
// its acknowledgement, and the send runs beside the caller's wait (Bounded), since nats.go's wait
// for its connection lock is one ctx cannot end; one carrying no deadline is bounded by the client's
// request wait (jetStreamWait). The send's goroutine hands msg to nats.go only while sending lives,
// and otherwise the answer is ErrStoreUnsent; a write that ctx alone bounds passes a sending that
// never ends (context.Background). A test's answer takes the stream's place where one is set
// (AnswerStoresForTest), and a test's hold runs on the send's goroutine before it reads sending
// (HoldStoresForTest).
func (c *Client) storeOnce(ctx, sending context.Context, stream string, msg *nats.Msg, named func(error) error, sent func()) (StoredAck, error) {
	if err := c.sendCheck.allows(stream, msg); err != nil {
		return StoredAck{}, named(err)
	}
	if err := c.storeGate.open(ctx); err != nil {
		return StoredAck{}, named(err)
	}
	if answer := c.storeAnswers.Load(); answer != nil {
		return (*answer)(StoredWrite{Stream: stream, Subject: msg.Subject, Header: msg.Header}, func() (StoredAck, error) {
			return c.sendOnce(ctx, sending, stream, msg, named, sent)
		})
	}
	return c.sendOnce(ctx, sending, stream, msg, named, sent)
}

func (c *Client) sendOnce(ctx, sending context.Context, stream string, msg *nats.Msg, named func(error) error, sent func()) (StoredAck, error) {
	conn, err := c.liveConnection()
	if err != nil {
		return StoredAck{}, named(err)
	}
	ctx, cancel := c.requestBoundAs(ctx, TimedRequest{Op: TimedStore, Subject: msg.Subject})
	defer cancel()
	if err := c.connectionReady(ctx, conn); err != nil {
		return StoredAck{}, named(err)
	}
	if err := c.storeGate.allows(); err != nil {
		return StoredAck{}, named(fmt.Errorf("%w: %w", ErrStoreUnsent, err))
	}
	if recorder := c.conditionalSends.Load(); recorder != nil {
		recorder.sent(stream, msg, c.ownClock().Now(), conn)
	}
	if sent != nil {
		sent()
	}
	live := ctx.Err() == nil
	reply, _, err := Bounded(ctx, nil, func() (*nats.Msg, error) {
		if hold := c.storeHolds.Load(); hold != nil {
			(*hold)(StoredWrite{Stream: stream, Subject: msg.Subject, Header: msg.Header})
		}
		if err := sending.Err(); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrStoreUnsent, err)
		}
		if err := c.storeGate.allows(); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrStoreUnsent, err)
		}
		return conn.RequestMsgWithContext(ctx, msg)
	})
	if errors.Is(err, ErrStoreUnsent) {
		return StoredAck{}, named(err)
	}
	if errors.Is(err, nats.ErrNoResponders) {
		return StoredAck{}, named(fmt.Errorf("%w: %w", ErrNoStreamResponder, err))
	}
	if err != nil {
		return StoredAck{}, named(unacknowledged(c.refused(err, msg), live && sendUnanswered(err)))
	}
	ack, err := readStoredAnswer(reply.Data)
	if err != nil {
		return StoredAck{}, named(unacknowledged(err, true))
	}
	if refusal := ack.Error; refusal != nil {
		if refusal.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence || refusal.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequenceConstant {
			if lastSequenceZero(refusal) {
				return StoredAck{}, named(fmt.Errorf("%w: %w: %w", ErrWrongLastSequence, ErrLastSequenceZero, refusal))
			}
			return StoredAck{}, named(fmt.Errorf("%w: %w", ErrWrongLastSequence, refusal))
		}
		return StoredAck{}, named(refusedWrite(stream, refusal))
	}
	return StoredAck{Sequence: ack.Sequence, Duplicate: ack.Duplicate}, nil
}

// storedAnswer is a stream's answer to a stored write: the stream, the sequence it stored the
// message at (a duplicate's earlier sequence) and whether it was a duplicate, or its refusal.
type storedAnswer struct {
	Stream    string              `json:"stream"`
	Sequence  uint64              `json:"seq"`
	Duplicate bool                `json:"duplicate"`
	Error     *jetstream.APIError `json:"error"`
}

// readStoredAnswer decodes data as a stream's answer to a stored write, and refuses one that is
// neither a refusal nor names the stream and a stored sequence: such an answer decides nothing, so
// each writer answers it as ErrUnacknowledged, since the stream may hold the message all the same.
func readStoredAnswer(data []byte) (storedAnswer, error) {
	var answer storedAnswer
	if err := json.Unmarshal(data, &answer); err != nil {
		return storedAnswer{}, fmt.Errorf("decode the stream's answer %q: %w", data, err)
	}
	if answer.Error == nil && (answer.Stream == "" || answer.Sequence == 0) {
		return storedAnswer{}, fmt.Errorf("the stream's answer %q names no stored sequence", data)
	}
	return answer, nil
}
