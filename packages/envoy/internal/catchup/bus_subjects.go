package catchup

import (
	"context"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
)

// lastBySubject, nextBySubject and publishIfLastSubjectSequence are the bus's leader reads and
// conditional write of one subject (bus.Client.LastBySubject, NextBySubject and
// PublishIfLastSubjectSequence), made on the connection of js, the storage connection's JetStream
// handle the service holds, and answered in the forms the service's code reads. A bus.Client that
// holds only that connection makes them on it, as every method of the three does. Their wire
// requests, their answers and their errors are the bus's: a key or subject that holds no message is
// bus.ErrNoMessage beside the stream's own *jetstream.APIError, which jetstream.ErrMsgNotFound
// matches, and a refusal of the stream other than the condition's is bus.ErrStreamRefused beside
// the stream's *jetstream.APIError.
func lastBySubject(ctx context.Context, js jetstream.JetStream, stream, subject string) (*jetstream.RawStreamMsg, error) {
	msg, err := (&bus.Client{Conn: js.Conn()}).LastBySubject(ctx, stream, subject)
	if err != nil {
		return nil, err
	}
	return rawStreamMsg(msg), nil
}

func nextBySubject(ctx context.Context, js jetstream.JetStream, stream, filter string, seq uint64) (*jetstream.RawStreamMsg, error) {
	msg, err := (&bus.Client{Conn: js.Conn()}).NextBySubject(ctx, stream, filter, seq)
	if err != nil {
		return nil, err
	}
	return rawStreamMsg(msg), nil
}

func publishIfLastSubjectSequence(ctx context.Context, js jetstream.JetStream, stream string, msg *nats.Msg, filter string, last uint64) (uint64, error) {
	write := bus.SubjectWrite{Subject: msg.Subject, Header: msg.Header, Data: msg.Data}
	return (&bus.Client{Conn: js.Conn()}).PublishIfLastSubjectSequence(ctx, stream, write, filter, last)
}

// rawStreamMsg is msg in the form the service's code reads a stored message in.
func rawStreamMsg(msg bus.SubjectMessage) *jetstream.RawStreamMsg {
	return &jetstream.RawStreamMsg{
		Subject:  msg.Subject,
		Sequence: msg.Sequence,
		Header:   msg.Header,
		Data:     msg.Data,
		Time:     msg.Time,
	}
}
