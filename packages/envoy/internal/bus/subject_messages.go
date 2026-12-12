// The reads and the conditional write of one subject of any stream, named by the caller, on
// nats.go's jetstream package: LastBySubject, NextBySubject and PublishIfLastSubjectSequence. The
// catch-up service makes them against ENVOY_MAILBOXES, ENVOY_NOTIFICATIONS and
// ENVOY_CATCHUP_REQUESTS.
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
// get themselves, on the connection of the handle they are given.
//
// The write carries no Nats-Msg-Id. A stream drops a message whose id it already holds, whatever
// its subject (nats-server v2.15.1 server/stream.go, checkMsgId), and sessions publish into the
// streams the catch-up service writes its records to. A session that could predict an id derived
// from what a record names could store a message under that id first, and the record would be
// dropped as its duplicate. The write is fenced on the last sequence of its subject, or of a
// filter, instead, which no session can take ahead of it.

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
)

// ErrWrongLastSequence is wrapped by the error of a PublishIfLastSubjectSequence the stream
// refused because the last sequence of the subject, or of the filter, is no longer the one the
// write names: a write landed after the caller's read. The caller reads again and writes at the
// sequence it then reads. The stream's own answer is wrapped beside it: JetStream error 10071, or
// 10164 from the leader of a replicated stream whose winning write is still being replicated.
var ErrWrongLastSequence = errors.New("bus: the stream's last sequence is not the one the write names")

// ErrPublishCarriesMsgID is wrapped by the error of a PublishIfLastSubjectSequence whose headers
// carry Nats-Msg-Id, refused before anything is sent.
var ErrPublishCarriesMsgID = errors.New("bus: a write fenced on a last sequence carries no Nats-Msg-Id")

// LastBySubject reads the newest message stream holds on subject from the stream's leader: one
// stream message get naming last_by_subj, never a direct get (this file's header says why). It
// answers the message as the stream stores it: its subject, its sequence, the time the stream
// stored it, its headers and its data. A wildcard subject reads the newest message on any subject
// it matches.
//
// A subject the stream holds no message on is an error errors.Is matches to
// jetstream.ErrMsgNotFound; a stream that does not exist matches jetstream.ErrStreamNotFound; each
// is the stream's own answer, a *jetstream.APIError. A subject NATS does not accept, an empty one
// included, is ErrInvalidSubject, refused before anything is sent. ctx bounds the read
// (streamMessageGet).
func LastBySubject(ctx context.Context, js jetstream.JetStream, stream, subject string) (*jetstream.RawStreamMsg, error) {
	message, err := streamMessageGet(ctx, js, stream, subject, lastStoredMessageRequest{LastFor: subject})
	if err != nil {
		return nil, fmt.Errorf("bus: read the newest message on %s of stream %s from its leader: %w", subject, stream, err)
	}
	return message, nil
}

// NextBySubject reads the first message stream holds at or after sequence seq on a subject filter
// matches (wildcards allowed) from the stream's leader: one stream message get naming seq and
// next_by_subj, never a direct get (this file's header says why). A sequence below the stream's
// first reads from the first message it still holds. It answers the message as LastBySubject does.
//
// A filter that matches no message at or after seq is an error errors.Is matches to
// jetstream.ErrMsgNotFound; its other errors are LastBySubject's. An empty filter is refused too,
// before anything is sent: the stream would answer it with the message at seq, whatever its
// subject, where seq is not 0.
func NextBySubject(ctx context.Context, js jetstream.JetStream, stream, filter string, seq uint64) (*jetstream.RawStreamMsg, error) {
	message, err := streamMessageGet(ctx, js, stream, filter, struct {
		Seq     uint64 `json:"seq"`
		NextFor string `json:"next_by_subj"`
	}{Seq: seq, NextFor: filter})
	if err != nil {
		return nil, fmt.Errorf("bus: read the first message at or after sequence %d on %s of stream %s from its leader: %w", seq, filter, stream, err)
	}
	return message, nil
}

// streamMessageGet sends request, a stream message get naming subject, to stream's leader on js's
// connection, and answers the message the stream stores. A subject a read cannot filter on
// (CheckFilterSubject) is refused before anything is sent.
//
// ctx bounds the request; one carrying no deadline is bounded by js's DefaultTimeout, as nats.go
// bounds every request of js. The request goes to the default JetStream API prefix (`$JS.API.`),
// where every handle this module builds with jetstream.New sends its own. A refusal of the send
// while nats.go reconnects the connection is ErrReconnecting (Reconnecting); the stream's error
// answer is that *jetstream.APIError.
func streamMessageGet(ctx context.Context, js jetstream.JetStream, stream, subject string, request any) (*jetstream.RawStreamMsg, error) {
	if err := CheckFilterSubject(subject); err != nil {
		return nil, err
	}
	body, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, js.Options().DefaultTimeout)
		defer cancel()
	}
	reply, err := js.Conn().RequestWithContext(ctx, jsAPI("STREAM.MSG.GET", stream), body)
	if err != nil {
		return nil, Reconnecting(err)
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
		return nil, fmt.Errorf("decode the stream's answer: %w", err)
	}
	if response.Error != nil {
		return nil, response.Error
	}
	if response.Message == nil {
		return nil, errors.New("the stream's answer holds no message")
	}
	stored := response.Message
	var header nats.Header
	if len(stored.Header) > 0 {
		if header, err = nats.DecodeHeadersMsg(stored.Header); err != nil {
			return nil, fmt.Errorf("decode the headers of the message at %d: %w", stored.Sequence, err)
		}
	}
	return &jetstream.RawStreamMsg{
		Subject:  stored.Subject,
		Sequence: stored.Sequence,
		Header:   header,
		Data:     stored.Data,
		Time:     stored.Time,
	}, nil
}

// PublishIfLastSubjectSequence stores msg in stream only while the last sequence stream holds on
// msg's own subject, or on filter where filter is not empty (wildcards allowed), is last: 0 while
// that subject or filter holds no message. It answers the sequence the stream stored msg at. The
// condition travels in the message's headers, Nats-Expected-Last-Subject-Sequence and, for a
// filter, Nats-Expected-Last-Subject-Sequence-Subject, beside Nats-Expected-Stream naming stream,
// so a subject another stream captures is refused rather than stored there. The stream's leader
// judges the condition against every write it has taken.
//
// A write that lost to one that landed after the caller's read is ErrWrongLastSequence: the caller
// reads again (LastBySubject) and writes at the sequence it reads. The message carries no
// Nats-Msg-Id (this file's header says why), and headers that carry one, with any value, are
// refused with ErrPublishCarriesMsgID before anything is sent. So a write whose acknowledgement
// was lost, ctx's end before the answer among them, cannot be sent again for the stream to drop as
// a duplicate: the caller reads the subject to learn whether it landed, and the condition refuses a
// second copy where it did. The condition is the one the arguments name: the expected-stream and
// expected-last-subject-sequence headers msg carries give way to it, on a copy of its headers, and
// msg itself is left as it came, so a retry sends its own condition alone. A subject or filter
// NATS does not accept is ErrInvalidSubject, refused before anything is sent.
//
// ctx bounds the publish and its acknowledgement; one carrying no deadline is bounded by js's
// DefaultTimeout, as nats.go's PublishMsg bounds it. A refusal of the send while nats.go
// reconnects the connection is ErrReconnecting (Reconnecting); every other error is nats.go's.
// Each error names the subject, the stream and the condition.
func PublishIfLastSubjectSequence(ctx context.Context, js jetstream.JetStream, stream string, msg *nats.Msg, filter string, last uint64) (uint64, error) {
	named := func(err error) error {
		fenced := msg.Subject
		if filter != "" {
			fenced = filter
		}
		return fmt.Errorf("bus: store on %s of stream %s at the last sequence %d of %s: %w", msg.Subject, stream, last, fenced, err)
	}
	if _, ok := msg.Header[jetstream.MsgIDHeader]; ok {
		return 0, named(ErrPublishCarriesMsgID)
	}
	if err := checkSubject(msg.Subject); err != nil {
		return 0, named(err)
	}
	header := maps.Clone(msg.Header)
	if header == nil {
		header = nats.Header{}
	}
	header.Set(jetstream.ExpectedStreamHeader, stream)
	header.Set(jetstream.ExpectedLastSubjSeqHeader, strconv.FormatUint(last, 10))
	if filter == "" {
		delete(header, jetstream.ExpectedLastSubjSeqSubjHeader)
	} else {
		if err := CheckFilterSubject(filter); err != nil {
			return 0, named(err)
		}
		header.Set(jetstream.ExpectedLastSubjSeqSubjHeader, filter)
	}
	ack, err := js.PublishMsg(ctx, &nats.Msg{Subject: msg.Subject, Header: header, Data: msg.Data})
	if err != nil {
		var refusal *jetstream.APIError
		if errors.As(err, &refusal) && (refusal.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence ||
			refusal.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequenceConstant) {
			return 0, named(fmt.Errorf("%w: %w", ErrWrongLastSequence, err))
		}
		return 0, named(Reconnecting(err))
	}
	return ack.Sequence, nil
}
