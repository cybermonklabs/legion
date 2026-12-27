package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// SubjectMessage is one message as a stream stores it.
type SubjectMessage struct {
	Subject  string
	Header   map[string][]string
	Data     []byte
	Sequence uint64
	Time     time.Time
}

// IsMarker reports whether m is the delete or purge marker of a bucket's key, which holds no value.
func (m SubjectMessage) IsMarker() bool {
	return kvOperation(m.Header) != nats.KeyValuePut
}

// SubjectWrite is one message to write.
type SubjectWrite struct {
	Subject string
	Header  map[string][]string
	Data    []byte
}

// ErrWrongLastSequence is wrapped by the error of a write the stream refused because another write
// landed after the read it is conditional on. The caller reads again and writes at what it reads.
var ErrWrongLastSequence = errors.New("bus: the stream's last sequence is not the one the write names")

// ErrPublishCarriesMsgID is wrapped by the error of a conditional write whose headers carry a
// Nats-Msg-Id, which is refused before anything is sent.
var ErrPublishCarriesMsgID = errors.New("bus: the write's headers carry a Nats-Msg-Id")

// ErrStreamRefused is wrapped, beside the server's own answer, a *nats.APIError, by the error of a
// conditional write that the stream refused for any reason but its condition. Nothing was stored, and
// the same write is refused again until the stream's state or configuration changes.
var ErrStreamRefused = errors.New("bus: the stream refused the write")

// LastBySubject reads the newest message stream holds on subject, which may hold wildcards; nats-server
// answers `>` alone with no message once the stream's last message has left. It asks the stream's
// leader and never sends a direct get, which nats-server hands to any copy of the stream: a copy
// behind the leader answers an older message, on whose sequence a conditional write is refused at
// every attempt.
//
// A subject the leader answers with no message is ErrNoMessage. Any other error, such as the end of
// ctx before an answer, decides nothing about the subject.
func (c *Client) LastBySubject(ctx context.Context, stream, subject string) (SubjectMessage, error) {
	message, err := c.lastBySubject(ctx, stream, subject)
	if err != nil {
		return SubjectMessage{}, fmt.Errorf("bus: read the newest message on %q of stream %s from its leader: %w", subject, stream, err)
	}
	return message, nil
}

func (c *Client) lastBySubject(ctx context.Context, stream, subject string) (SubjectMessage, error) {
	if err := checkName("stream", stream); err != nil {
		return SubjectMessage{}, err
	}
	if err := CheckFilterSubject(subject); err != nil {
		return SubjectMessage{}, err
	}
	request, err := json.Marshal(lastStoredMessageRequest{LastFor: subject})
	if err != nil {
		return SubjectMessage{}, err
	}
	reply, err := c.requestConfirmed(ctx, jsAPI("STREAM.MSG.GET", stream), request)
	if err != nil {
		return SubjectMessage{}, err
	}
	message, err := decodeSubjectMessage(reply.Data)
	if errors.Is(err, jetstream.ErrMsgNotFound) {
		return SubjectMessage{}, fmt.Errorf("%w: %w", ErrNoMessage, err)
	}
	return message, err
}

func decodeSubjectMessage(answer []byte) (SubjectMessage, error) {
	var got struct {
		Error   *jetstream.APIError `json:"error"`
		Message *struct {
			Subject  string    `json:"subject"`
			Sequence uint64    `json:"seq"`
			Header   []byte    `json:"hdrs"`
			Data     []byte    `json:"data"`
			Time     time.Time `json:"time"`
		} `json:"message"`
	}
	if err := json.Unmarshal(answer, &got); err != nil {
		return SubjectMessage{}, fmt.Errorf("decode the stream's answer: %w", err)
	}
	switch {
	case got.Error != nil:
		return SubjectMessage{}, got.Error
	case got.Message == nil:
		return SubjectMessage{}, errors.New("the stream's answer holds no message")
	}
	stored := got.Message
	message := SubjectMessage{Subject: stored.Subject, Data: stored.Data, Sequence: stored.Sequence, Time: stored.Time}
	if len(stored.Header) > 0 {
		header, err := nats.DecodeHeadersMsg(stored.Header)
		if err != nil {
			return SubjectMessage{}, fmt.Errorf("decode the headers of message %d: %w", stored.Sequence, err)
		}
		message.Header = header
	}
	return message, nil
}

// PublishIfLastSubjectSequence stores msg in stream only while last is the last sequence that stream
// holds on msg's subject: 0 while it holds no message there. It answers the sequence msg is stored at.
// The condition is always this one, whatever condition msg's headers name, and every other header goes
// out as given, so a key's write that carries a per-message TTL is this write on the key's own subject.
//
// A write that lost to a later one is ErrWrongLastSequence, and any other refusal of the stream
// ErrStreamRefused. A write whose acknowledgement did not come is ErrUnacknowledged: the stream may
// hold it, so it is not sent again, and the caller reads the subject to learn whether it landed.
// The write waits at most PublishBound, or until ctx ends where that is sooner.
//
// msg carries no Nats-Msg-Id: a stream drops a message under an id it has seen on any subject, so
// whoever could predict the id could have the write dropped as a duplicate.
func (c *Client) PublishIfLastSubjectSequence(ctx context.Context, stream string, msg SubjectWrite, last uint64) (uint64, error) {
	sequence, err := c.publishIfLast(ctx, stream, msg, last)
	if err != nil {
		return 0, fmt.Errorf("bus: store on %s of stream %s at its last sequence %d: %w", msg.Subject, stream, last, err)
	}
	return sequence, nil
}

func (c *Client) publishIfLast(ctx context.Context, stream string, msg SubjectWrite, last uint64) (uint64, error) {
	// The server skips the check of an empty stream name, and stores the write on whichever stream takes
	// its subject.
	if err := checkName("stream", stream); err != nil {
		return 0, err
	}
	if _, ok := msg.Header[nats.MsgIdHdr]; ok {
		return 0, ErrPublishCarriesMsgID
	}
	header := nats.Header{}
	maps.Copy(header, msg.Header)
	maps.Copy(header, expectLastSubjectSequence(last))
	header.Set(nats.ExpectedStreamHdr, stream)
	header.Del(jetstream.ExpectedLastSubjSeqSubjHeader)
	header.Del(nats.ExpectedLastSeqHdr)
	header.Del(nats.ExpectedLastMsgIdHdr)
	ack, err := c.publishStoredRaw(ctx, msg.Subject, msg.Data, header)
	var refusal *nats.APIError
	switch {
	case err == nil:
		return ack.Sequence, nil
	case preconditionLost(err):
		return 0, fmt.Errorf("%w: %w", ErrWrongLastSequence, err)
	case errors.As(err, &refusal):
		return 0, fmt.Errorf("%w: %w", ErrStreamRefused, refusal)
	}
	return 0, err
}
