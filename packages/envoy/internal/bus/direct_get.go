package bus

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
)

// ErrDirectGetRefused is wrapped by the error of DirectLastBySubject where no copy of the stream
// answered: the server refused the request under the connection's grant (ErrPublishDenied beside
// it), or no stream serves a direct get of the subject, which a no-responders answer reports.
var ErrDirectGetRefused = errors.New("bus: the direct get was refused, or no stream answered it")

// ErrBadDirectGet is wrapped by the error of a direct get whose answer is not one message the
// stream stores on the subject asked for: a status other than the server's own "no message", or
// other than exactly one value of each header a direct get adds, naming the stream, the subject, a
// sequence above 0 and an RFC 3339 store time.
var ErrBadDirectGet = errors.New("bus: the direct get's answer is not a message the stream stores on the subject")

// directGetHeaders are the headers a direct get adds to the message it answers with.
var directGetHeaders = [...]string{nats.JSStream, nats.JSSubject, nats.JSSequence, nats.JSTimeStamp}

// DirectLastBySubject reads the newest message stream holds on subject, one literal subject, by one
// subject-form direct get, `$JS.API.DIRECT.GET.<stream>.<subject>`: the read a grant can allow for
// that subject alone, where a stream message get would reach every subject of the stream. Any copy
// of a stream created AllowDirect may answer it, a copy that is behind among them
// (kv_leader_read.go records the hazard), so the message can be older than the stream's newest; a
// caller that compares reads keeps the highest Sequence it has seen. It answers the message with
// its headers, its data, its sequence and the time the stream stored it.
//
// The server's own "no message" is ErrNoMessage, which proves nothing absent. A refusal under the
// connection's grant and a no-responders answer are ErrDirectGetRefused, and any other answer that
// is not the message (directGetMessage) is ErrBadDirectGet. A stream name that would not stay one
// token, or a subject NATS does not accept, is refused before anything is sent. Every other error
// is the connection's. ctx bounds the request; one carrying no deadline is bounded by the bus's
// confirmed-request wait.
func (c *Client) DirectLastBySubject(ctx context.Context, stream, subject string) (SubjectMessage, error) {
	named := func(err error) error {
		return fmt.Errorf("bus: direct get of the newest message on %s of stream %s: %w", subject, stream, err)
	}
	if err := checkName("stream", stream); err != nil {
		return SubjectMessage{}, named(err)
	}
	if err := checkSubject(subject); err != nil {
		return SubjectMessage{}, named(err)
	}
	answer, err := RequestConfirmedOnConn(ctx, c.Connection(), "$JS.API.DIRECT.GET."+stream+"."+subject, nil)
	switch {
	case errors.Is(err, ErrPublishDenied), errors.Is(err, nats.ErrPermissionViolation), errors.Is(err, nats.ErrNoResponders):
		return SubjectMessage{}, named(fmt.Errorf("%w: %w", ErrDirectGetRefused, err))
	case err != nil:
		return SubjectMessage{}, named(err)
	}
	message, err := directGetMessage(answer, stream, subject)
	if err != nil {
		return SubjectMessage{}, named(err)
	}
	return message, nil
}

// directGetMessage reads answer, the answer of a subject-form direct get of subject in stream, as
// the message the stream stores there. A "404" status with none of the headers a direct get adds is
// the server's own "no message", ErrNoMessage, and a "503" with no data its no-responders answer,
// ErrDirectGetRefused. Every other answer is the message only with exactly one non-empty value of
// each header a direct get adds, the stream and the subject asked for, a decimal sequence above 0
// and an RFC 3339 store time, and with no status: anything else is ErrBadDirectGet. A record the
// server stored as its own answer to a request whose reply named the subject carries the headers of
// the message it copied beside the ones this direct get adds, so it is ErrBadDirectGet too.
func directGetMessage(answer *nats.Msg, stream, subject string) (SubjectMessage, error) {
	header := answer.Header
	if status := header.Get("Status"); status != "" {
		switch {
		case status == "404" && !holdsADirectGetHeader(header):
			return SubjectMessage{}, fmt.Errorf("%w: status %s %q", ErrNoMessage, status, header.Get("Description"))
		case status == "503" && len(answer.Data) == 0:
			return SubjectMessage{}, fmt.Errorf("%w: %w", ErrDirectGetRefused, nats.ErrNoResponders)
		}
		return SubjectMessage{}, fmt.Errorf("%w: status %s %q", ErrBadDirectGet, status, header.Get("Description"))
	}
	for _, name := range directGetHeaders {
		if values := header.Values(name); len(values) != 1 || values[0] == "" {
			return SubjectMessage{}, fmt.Errorf("%w: %s %q", ErrBadDirectGet, name, values)
		}
	}
	if got := header.Get(nats.JSStream); got != stream {
		return SubjectMessage{}, fmt.Errorf("%w: %s %q, want %q", ErrBadDirectGet, nats.JSStream, got, stream)
	}
	if got := header.Get(nats.JSSubject); got != subject {
		return SubjectMessage{}, fmt.Errorf("%w: %s %q, want %q", ErrBadDirectGet, nats.JSSubject, got, subject)
	}
	sequence, err := strconv.ParseUint(header.Get(nats.JSSequence), 10, 64)
	if err != nil || sequence == 0 {
		return SubjectMessage{}, fmt.Errorf("%w: %s %q", ErrBadDirectGet, nats.JSSequence, header.Get(nats.JSSequence))
	}
	stored, err := time.Parse(time.RFC3339Nano, header.Get(nats.JSTimeStamp))
	if err != nil {
		return SubjectMessage{}, fmt.Errorf("%w: %s: %w", ErrBadDirectGet, nats.JSTimeStamp, err)
	}
	return SubjectMessage{Subject: subject, Header: header, Data: answer.Data, Sequence: sequence, Time: stored}, nil
}

// holdsADirectGetHeader reports whether header holds any header a direct get adds.
func holdsADirectGetHeader(header nats.Header) bool {
	for _, name := range directGetHeaders {
		if len(header.Values(name)) > 0 {
			return true
		}
	}
	return false
}
