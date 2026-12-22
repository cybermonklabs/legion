package catchup

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
)

// chainLink is a message of an authority subject or of the pass subject of ENVOY_NOTIFICATIONS as
// catch-up's reads take it (readChained). Newest is the sequence of the message read, a validation
// record's while one is the subject's newest; Seq is the sequence of the record it resolves to, 0
// for none, which Record holds and which the stream stored at Time.
type chainLink[T listenerwire.CatchupChainedRecord] struct {
	Newest uint64
	Seq    uint64
	Record T
	Time   time.Time
}

// readChained resolves msg, a message read at the leader of ENVOY_NOTIFICATIONS on subject, an
// authority subject or the pass subject, to the record it is or names. A record answers itself. A
// validation record passes over to the record it names once its claim is settled (settleClaim): the
// message at the sequence it names where the claim holds, none where it names 0, and the message
// the complete scan read last before it where the record is a race write. That message is read at
// the leader on conn and resolved the same way, so a validation record that names a validation
// record goes on. A message that does not decode names no record, and is logged. An unsettled
// claim, a message that cannot be read, and one on another subject than subject are errors.
func readChained[T listenerwire.CatchupChainedRecord](ctx context.Context, s *Service, conn *bus.Client, subject string, msg bus.SubjectMessage) (chainLink[T], error) {
	link := chainLink[T]{Newest: msg.Sequence}
	for {
		decoded, err := listenerwire.DecodeCatchupChained[T](msg.Sequence, msg.Header[listenerwire.CatchupAuthorityValidationHeader], msg.Data)
		if err != nil {
			s.logger.Warn("catch-up read a message of a chained subject that does not decode, and takes it as naming no record", "subject", subject, "seq", msg.Sequence, "error", err)
			return link, nil
		}
		if !decoded.Validation {
			link.Seq, link.Record, link.Time = msg.Sequence, decoded.Record, msg.Time
			return link, nil
		}
		claim, err := s.settleClaim(ctx, conn, bus.Stream, subject, msg.Sequence, decoded.Names)
		if err != nil {
			return chainLink[T]{}, fmt.Errorf("settle the claim of the validation record %d on %s: %w", msg.Sequence, subject, err)
		}
		next := decoded.Names
		if !claim.Holds {
			next = claim.RaceFrom
		}
		if next == 0 {
			return link, nil
		}
		named, err := conn.MessageAt(ctx, bus.Stream, next)
		if err != nil {
			return chainLink[T]{}, fmt.Errorf("read the message %d that the validation record %d on %s leads to: %w", next, msg.Sequence, subject, err)
		}
		if named.Subject != subject {
			return chainLink[T]{}, fmt.Errorf("the validation record %d on %s leads to the message %d on %s", msg.Sequence, subject, next, named.Subject)
		}
		msg = named
	}
}
