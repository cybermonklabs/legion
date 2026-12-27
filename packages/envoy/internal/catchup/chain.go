package catchup

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
)

// chainLink is a message of an authority subject of ENVOY_NOTIFICATIONS, or of ENVOY_CONTROL's pass
// subject, as catch-up's reads take it (readChained). Newest is the sequence of the message read, a
// validation record's while one is the subject's newest; Seq is the sequence of the record it
// resolves to, 0 for none, which Record holds and which the stream stored at Time. Passed is the
// sequence of each message the read passed over on its way to Seq, newest first: a validation
// record, or a record that is a race write. Absent is true where Seq is 0 because the last record
// the read reached names Gone, a message the stream does not hold, as a validation record whose
// claim holds names it or a race write leads to it, or is a validation record whose claim holds
// and names 0, Gone then being 0: the one cause of a Seq of 0 that a walk can prove an age-out from
// (passChain). It is false for every other cause, as a message that does not decode, which proves
// nothing aged out.
type chainLink[T listenerwire.CatchupChainedRecord] struct {
	Newest uint64
	Seq    uint64
	Record T
	Time   time.Time
	Passed []uint64
	Absent bool
	Gone   uint64
}

// readChained resolves msg, a message read at the leader of stream on subject, an authority subject
// or ENVOY_CONTROL's pass subject, under the stream's identity identity, read before msg, to the
// record it is or names, once the claim of each message it meets is settled (settleClaim). A record
// whose claim holds answers itself, and a validation record whose claim holds passes over to the
// message at the sequence it names, none, Absent, where it names 0. A record or a validation record
// that is a race write passes over to the message the complete scan read last before it, which a
// kept claim can name after it aged out. That message is read at the leader on conn and resolved
// the same way, so a validation record that names a validation record goes on; one the stream no
// longer holds resolves to none, Absent, which is logged, so a walk decides from the stream's first
// sequence whether it aged out. A message that does not decode names no record, and is logged. An
// unsettled claim, a message that cannot be read, and one on another subject than subject are
// errors.
func readChained[T listenerwire.CatchupChainedRecord](ctx context.Context, s *Service, conn *bus.Client, stream, identity, subject string, msg bus.SubjectMessage) (chainLink[T], error) {
	link := chainLink[T]{Newest: msg.Sequence}
	for {
		decoded, err := listenerwire.DecodeCatchupChained[T](msg.Sequence, msg.Header[listenerwire.CatchupAuthorityValidationHeader], msg.Data)
		if err != nil {
			s.logger.Warn("catch-up read a message of a chained subject that does not decode, and takes it as naming no record", "subject", subject, "seq", msg.Sequence, "error", err)
			return link, nil
		}
		claim, err := s.settleClaim(ctx, conn, stream, identity, subject, msg.Sequence, decoded.Names)
		if err != nil {
			return chainLink[T]{}, fmt.Errorf("settle the claim of the record %d on %s: %w", msg.Sequence, subject, err)
		}
		if claim.Holds && !decoded.Validation {
			link.Seq, link.Record, link.Time = msg.Sequence, decoded.Record, msg.Time
			return link, nil
		}
		link.Passed = append(link.Passed, msg.Sequence)
		next := decoded.Names
		if !claim.Holds {
			next = claim.RaceFrom
		}
		if next == 0 {
			link.Absent = claim.Holds
			return link, nil
		}
		named, err := conn.MessageAt(ctx, stream, next)
		if errors.Is(err, bus.ErrNoMessage) {
			s.logger.Warn("catch-up read a record that leads to a message its stream no longer holds, and takes it as naming no record", "stream", stream, "subject", subject, "seq", msg.Sequence, "names", next)
			link.Absent, link.Gone = true, next
			return link, nil
		}
		if err != nil {
			return chainLink[T]{}, fmt.Errorf("read the message %d that the record %d on %s leads to: %w", next, msg.Sequence, subject, err)
		}
		if named.Subject != subject {
			return chainLink[T]{}, fmt.Errorf("the record %d on %s leads to the message %d on %s", msg.Sequence, subject, next, named.Subject)
		}
		msg = named
	}
}
