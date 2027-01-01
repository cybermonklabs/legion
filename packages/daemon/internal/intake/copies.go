package intake

import (
	"context"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/storetext"
)

const appliedEventsKept = 4096

type appliedEvents struct {
	mu    sync.Mutex
	seqs  map[appliedEvent]uint64
	order []appliedEvent
	next  int
}

type appliedEvent struct{ source, eventID string }

func newAppliedEvents() *appliedEvents {
	return &appliedEvents{seqs: map[appliedEvent]uint64{}}
}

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

func (a *appliedEvents) appliedFrom(source, eventID string) (uint64, bool) {
	if a == nil {
		return 0, false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	seq, held := a.seqs[appliedEvent{source, eventID}]
	return seq, held
}

func (r consumerRun) remember(metadata *jetstream.MsgMetadata, decoded decodedMessage) {
	if _, wake := decoded.Fact.(ListenerWake); decoded.EventID != "" && !wake {
		r.applied.add(decoded.Source, decoded.EventID, metadata.Sequence.Stream)
	}
}

func (r consumerRun) acknowledgeDuplicate(ctx context.Context, log messageLog, message jetstream.Msg, metadata *jetstream.MsgMetadata, decoded decodedMessage, position *streamPosition) bool {
	if _, wake := decoded.Fact.(ListenerWake); wake && metadata.NumDelivered == 1 {
		return acknowledged(message, metadata, r, position)
	}
	logDuplicate(log, decoded, metadata.Consumer, metadata.NumDelivered)
	return r.acknowledgeTaskSource(ctx, message, metadata, decoded, position)
}

type wakeCopiesKey struct{}

type wakeCopies struct {
	project string
	readers []string
}

func withWakeCopies(ctx context.Context, spec ConsumerSpec) context.Context {
	return context.WithValue(ctx, wakeCopiesKey{}, wakeCopies{spec.Project, spec.wakeReaders})
}

func discardedCopy(ctx context.Context, tx pgx.Tx, source, eventID string) (int64, error) {
	copies, ok := ctx.Value(wakeCopiesKey{}).(wakeCopies)
	if !ok {
		return 0, nil
	}
	_, discarded, err := record.NewStore().EventEnd(ctx, tx, copies.project, copies.readers, source, eventID)
	return discarded, err
}

type earlyEnd int

const (
	endsNotEarly earlyEnd = iota
	endsAsDuplicate
	endsAlone
)

func (r consumerRun) readEarly(ctx context.Context, metadata *jetstream.MsgMetadata, position *streamPosition, decoded decodedMessage) (earlyEnd, error) {
	if wake, ok := decoded.Fact.(ListenerWake); ok {
		return r.readWake(ctx, position, decoded, wake)
	}
	if r.appliedCopy(ctx, metadata, position, decoded) {
		return endsAsDuplicate, nil
	}
	return endsNotEarly, nil
}

func (r consumerRun) readWake(ctx context.Context, position *streamPosition, decoded decodedMessage, wake ListenerWake) (earlyEnd, error) {
	read, cancel := context.WithTimeout(ctx, r.spec.AckWait)
	defer cancel()
	end, err := store.ReadOnly(read, r.pool, "read whether the wake still has work", func(ctx context.Context, tx pgx.Tx) (earlyEnd, error) {
		processed, discarded, err := record.NewStore().EventEnd(ctx, tx, r.spec.Project, r.spec.wakeReaders,
			storetext.Text(decoded.Source), storetext.Text(decoded.EventID))
		switch {
		case err != nil:
			return endsNotEarly, err
		case processed:
			return endsAsDuplicate, nil
		case discarded != 0:
			return endsAlone, nil
		case r.spec.KnowsSession == nil || !wake.NamesSession():
			return endsNotEarly, nil
		}
		known, err := r.spec.KnowsSession(ctx, tx, wake.Session)
		if err != nil || known {
			return endsNotEarly, err
		}
		return endsAlone, nil
	})
	if err != nil || end == endsNotEarly || !r.placeDue(position) {
		return end, err
	}
	return end, store.Transact(read, r.pool, position.record)
}

func (r consumerRun) placeDue(position *streamPosition) bool {
	now := r.spec.Clock.Now()
	if !position.openFailure && now.Sub(*r.placed) < time.Second {
		return false
	}
	*r.placed = now
	return true
}

func (r consumerRun) appliedCopy(ctx context.Context, metadata *jetstream.MsgMetadata, position *streamPosition, decoded decodedMessage) bool {
	if decoded.EventID == "" || factApplies(decoded.Fact, false) {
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
