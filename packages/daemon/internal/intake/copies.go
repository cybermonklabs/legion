package intake

import (
	"context"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

// appliedEventsKept is how many facts each durable consumer remembers having applied
// (appliedEvents). Dispatch publishes the two copies of one issue event one after the other on
// the issue's own chain, so only the messages other publishers store in that short gap come
// between the two, which this bound is far above.
const appliedEventsKept = 4096

// appliedEvents is what one durable consumer remembers of the facts it applied, or found applied
// already: each fact's source and event id, with the stream sequence of the message it came in,
// at most appliedEventsKept of them, the oldest forgotten first. It holds no fact as applied: the
// store does (Applied), and this only says which messages are worth asking it about. A nil one
// remembers nothing, as the consumerRun a test builds without one does. It is safe for use by
// several goroutines at once.
type appliedEvents struct {
	mu   sync.Mutex
	seqs map[appliedEvent]uint64
	// order is the facts held in the order they were added; once it holds appliedEventsKept of
	// them it is a ring whose oldest fact is at next.
	order []appliedEvent
	next  int
}

// appliedEvent is one fact as the store marks it processed: its source and its event id.
type appliedEvent struct{ source, eventID string }

func newAppliedEvents() *appliedEvents {
	return &appliedEvents{seqs: map[appliedEvent]uint64{}}
}

// add remembers that the fact source/eventID was applied, or found applied, from the message at
// stream sequence seq. A fact added to a full memory takes the place of the oldest one held.
func (a *appliedEvents) add(source, eventID string, seq uint64) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	fact := appliedEvent{source, eventID}
	if _, held := a.seqs[fact]; !held {
		if len(a.order) < appliedEventsKept {
			a.order = append(a.order, fact)
		} else {
			delete(a.seqs, a.order[a.next])
			a.order[a.next] = fact
			a.next = (a.next + 1) % appliedEventsKept
		}
	}
	a.seqs[fact] = seq
}

// appliedFrom is the stream sequence of the message the fact source/eventID was last applied, or
// found applied, from, and whether the memory holds the fact at all.
func (a *appliedEvents) appliedFrom(source, eventID string) (uint64, bool) {
	if a == nil {
		return 0, false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	seq, held := a.seqs[appliedEvent{source, eventID}]
	return seq, held
}

// remember records decoded as applied from the message metadata describes (appliedEvents.add):
// what consumeMessage does once ApplyFact applied the fact or found it applied already.
// Metadata that did not parse names no message, and nothing is remembered.
func (r consumerRun) remember(metadata *jetstream.MsgMetadata, decoded decodedMessage) {
	if metadata != nil && decoded.EventID != "" {
		r.applied.add(decoded.Source, decoded.EventID, metadata.Sequence.Stream)
	}
}

// appliedCopy reports whether decoded, delivered as metadata describes, is a copy of a fact this
// consumer applied from another message of the stream and the store still holds as applied
// (processed_events, as ApplyFact marks it). Dispatch publishes each issue event twice, under
// each form of its name (dispatch://INFRA-3862), and the Dispatch durable hears both;
// logDuplicate lists the other copies a consumer meets. Such a copy needs none of its fact's
// preparation, no fact turn and no fact lock. Without this check, readDispatchFact would find a
// Dispatch fact's copy applied before any read and record it through recordDuplicate, which
// waits for the pool's fact turn (store.Pool.FactTurn) and takes the fact lock (SerializeFacts);
// a copy of any other fact would be prepared, with its GitHub reads, before ApplyFact took the
// turn and the lock and only then found it applied. These are no copy, and take the path every
// delivery takes:
//   - a delivery of the very message the fact was applied from, such as a redelivery;
//   - a fact ApplyFact applies whatever its mark (factApplies, a PlanGiven);
//   - a fact the store no longer holds as applied, such as one a handler left unspent;
//   - a fact this consumer has not seen applied since it started, or has forgotten.
//
// The read that finds a copy records the copy's position in its own transaction, as ApplyFact
// records a duplicate's, deleting its open failure where it may have one (streamPosition.record):
// the copy is acknowledged as applied, so its consumer is past it either way. A transaction that
// fails or outlasts AckWait answers false and writes nothing, so the copy then takes that same
// path, whose own reads of the store succeed or fail as this one would.
func (r consumerRun) appliedCopy(ctx context.Context, metadata *jetstream.MsgMetadata, position *streamPosition, decoded decodedMessage) bool {
	if metadata == nil || position == nil || decoded.EventID == "" || factApplies(decoded.Fact, false) {
		return false
	}
	seq, held := r.applied.appliedFrom(decoded.Source, decoded.EventID)
	if !held || seq == metadata.Sequence.Stream {
		return false
	}
	read, cancel := context.WithTimeout(ctx, r.spec.AckWait)
	defer cancel()
	var applied bool
	err := store.Transact(read, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if applied, err = record.NewStore().Processed(ctx, tx, storetext.Text(decoded.Source), storetext.Text(decoded.EventID)); err != nil || !applied {
			return err
		}
		return position.record(ctx, tx)
	})
	return err == nil && applied
}
