package bus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/nats-io/nats.go"
)

// A stream has one duplicate window for all its subjects, and it also counts the copies the server
// stores from a direct get or a pull delivery, which keep the headers their requester wrote. So a
// user can plant the message id a genuine publish will carry, and the stream then answers that
// publish as a duplicate and drops it. A publisher of a lane its readers trust checks each duplicate
// answer (republishPastPlants): it reads the copy the answer names, takes the answer only when that
// copy is its own, and otherwise publishes the envelope again under a republish id
// (<id>.republish.<the copy's sequence>, contracts.CIRepublishMsgID), which every reader takes and
// dedupes by the envelope's key.

// maxPlantedChecks is how many copies a publish's duplicate answers may name before it fails with
// ErrPlantedDuplicate: the first publish's, and each republish's while the stream answers it as a
// duplicate again. Each check is one read and each republish one publish, each under its caller's
// own bound: the CI lane's 2 s (ciPublishBound) can carry the webhook route's answer past GitHub's
// 10 s wait in the worst case, when GitHub counts the delivery failed and Dispatch's redelivery
// sweep has it sent again.
const maxPlantedChecks = 3

// ErrPlantedDuplicate is the failure of a publish whose every send the stream answered as a
// duplicate of a copy that is not the publisher's, maxPlantedChecks of them: nothing of the
// envelope is stored, so its caller fails it and it is sent again (GitHub's redelivery, Dispatch's
// outbox).
var ErrPlantedDuplicate = errors.New("the stream holds another message under each id the publish was sent under")

// republishPastPlants takes ack, the stream's answer to a publish under msgID, and while the answer
// is a duplicate, one that answers the bus's own resend (StoredAck.Resent) among them, reads the
// copy it names with read and asks foreign whether that copy is the publisher's own. foreign
// answers "" for its own copy, and otherwise why it is not, given the id the answered publish was
// sent under; a sequence the stream no longer holds is no copy of its own. For a copy not its own it
// logs a WARN and publishes again with send under republishID(msgID, the copy's sequence), each
// republish id built from msgID itself and never from an earlier republish id. It returns the answer
// that stands, the one that stored the envelope or named its own copy, and whether it published
// again; a read or a send that fails, with its error; and after maxPlantedChecks copies not its own,
// ErrPlantedDuplicate.
func (c *Client) republishPastPlants(ctx context.Context, msgID string, ack StoredAck,
	read func(ctx context.Context, seq uint64) (StoredMessage, error),
	foreign func(stored StoredMessage, sentUnder string) string,
	republishID func(msgID string, seq uint64) string,
	send func(id string) (StoredAck, error)) (StoredAck, bool, error) {
	republished, sentUnder := false, msgID
	for checks := 1; ack.Duplicate; checks++ {
		stored, err := read(ctx, ack.Sequence)
		why := ""
		switch {
		case errors.Is(err, nats.ErrMsgNotFound):
			why = "the stream holds no message at that sequence"
		case err != nil:
			return ack, republished, fmt.Errorf("bus: read the copy at sequence %d that a publish under %q was answered a duplicate of: %w", ack.Sequence, sentUnder, err)
		default:
			why = foreign(stored, sentUnder)
		}
		if why == "" {
			return ack, republished, nil
		}
		if checks == maxPlantedChecks {
			return ack, republished, fmt.Errorf("bus: %w: the copy at sequence %d under %q, the last of %d checked: %s", ErrPlantedDuplicate, ack.Sequence, sentUnder, maxPlantedChecks, why)
		}
		planted := ack.Sequence
		sentUnder = republishID(msgID, planted)
		c.log().Warn("bus: the stream answered a publish as a duplicate of a copy that is not the publisher's, so it publishes the envelope again under a republish id",
			slog.String("msg_id", msgID), slog.Uint64("planted_sequence", planted), slog.String("planted_subject", stored.Subject),
			slog.String("republish_id", sentUnder), slog.String("reason", why))
		if ack, err = send(sentUnder); err != nil {
			return ack, republished, err
		}
		republished = true
	}
	return ack, republished, nil
}
