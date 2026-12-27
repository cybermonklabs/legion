package bus

import (
	"context"
	"fmt"
	"maps"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// StoreUnconditional stores msg in stream with Nats-Expected-Stream naming stream, so a subject
// another stream captures is refused rather than stored there, and answers the stream's
// acknowledgement. It carries no Nats-Msg-Id and no expectation of a last sequence, so every send
// that the stream takes is a new message: it is for a record whose claim rests on what it names
// alone, where a second copy states the same fact, as catch-up's confirmation record. Headers of
// msg that carry a Nats-Msg-Id are ErrPublishCarriesMsgID, and a subject NATS does not accept is
// ErrInvalidSubject, each refused before anything is sent. The expectation headers msg carries give
// way on a copy of its headers, and msg itself is left as it came.
//
// It sends once and never sends again by itself. Its refusals, its lost acknowledgement
// (ErrUnacknowledged) and its bound are PublishIfLastSubjectSequence's, and each error names the
// subject and the stream.
func (c *Client) StoreUnconditional(ctx context.Context, stream string, msg SubjectWrite) (StoredAck, error) {
	named := func(err error) error {
		return fmt.Errorf("bus: store on %s of stream %s with no expectation: %w", msg.Subject, stream, err)
	}
	if _, ok := msg.Header[jetstream.MsgIDHeader]; ok {
		return StoredAck{}, named(ErrPublishCarriesMsgID)
	}
	if err := checkName("stream", stream); err != nil {
		return StoredAck{}, named(err)
	}
	if err := checkSubject(msg.Subject); err != nil {
		return StoredAck{}, named(err)
	}
	header := nats.Header(maps.Clone(msg.Header))
	if header == nil {
		header = nats.Header{}
	}
	for _, expectation := range []string{jetstream.ExpectedLastSeqHeader, jetstream.ExpectedLastSubjSeqHeader, jetstream.ExpectedLastSubjSeqSubjHeader, jetstream.ExpectedLastMsgIDHeader} {
		header.Del(expectation)
	}
	header.Set(jetstream.ExpectedStreamHeader, stream)
	return c.storeOnce(ctx, context.Background(), stream, &nats.Msg{Subject: msg.Subject, Header: header, Data: msg.Data}, named, nil)
}
