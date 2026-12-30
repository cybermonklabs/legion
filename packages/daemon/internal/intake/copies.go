package intake

import (
	"context"
	"os"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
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
	if decoded.EventID != "" {
		r.applied.add(decoded.Source, decoded.EventID, metadata.Sequence.Stream)
	}
}

type earlyEnd int

const (
	endsNotEarly earlyEnd = iota
	endsAsDuplicate
	endsUnmarked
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

var measureForm = os.Getenv("MEASURE_FORM")

func (r consumerRun) placeDue(position *streamPosition) bool {
	now, last := r.spec.Clock.Now().UnixNano(), r.placed.Load()
	return position.openFailure || now-last >= int64(time.Second) && r.placed.CompareAndSwap(last, now)
}

func (r consumerRun) readWakeCheap(ctx context.Context, position *streamPosition, decoded decodedMessage, wake ListenerWake) (earlyEnd, error) {
	read, cancel := context.WithTimeout(ctx, r.spec.AckWait)
	defer cancel()
	end, err := endsNotEarly, error(nil)
	asks := func(ctx context.Context, tx pgx.Tx) (earlyEnd, error) {
		if measureForm == "ro" {
			ended, err := record.NewStore().ProcessedOrDiscarded(ctx, tx, r.spec.Project, wakeConsumerNames(r.spec.Project), storetext.Text(decoded.Source), storetext.Text(decoded.EventID))
			if err != nil || ended {
				return endsAsDuplicate, err
			}
		}
		if r.spec.KnowsSession == nil || !wake.NamesSession() {
			return endsNotEarly, nil
		}
		known, err := r.spec.KnowsSession(ctx, tx, wake.Session)
		if err != nil || known {
			return endsNotEarly, err
		}
		return endsUnmarked, nil
	}
	if measureForm == "one" {
		var ended bool
		if ended, err = record.NewStore().ProcessedOrDiscardedPlain(read, r.pool, r.spec.Project, wakeConsumerNames(r.spec.Project), storetext.Text(decoded.Source), storetext.Text(decoded.EventID)); err != nil {
			return endsNotEarly, err
		}
		if ended {
			end = endsAsDuplicate
		}
	}
	if end == endsNotEarly {
		if end, err = store.ReadOnly(read, r.pool, "read whether a wake still has work", asks); err != nil {
			return endsNotEarly, err
		}
	}
	if end == endsNotEarly || !r.placeDue(position) {
		return end, nil
	}
	return end, store.Transact(read, r.pool, position.record)
}

func (r consumerRun) readWake(ctx context.Context, position *streamPosition, decoded decodedMessage, wake ListenerWake) (earlyEnd, error) {
	if measureForm != "" {
		return r.readWakeCheap(ctx, position, decoded, wake)
	}
	read, cancel := context.WithTimeout(ctx, r.spec.AckWait)
	defer cancel()
	var end earlyEnd
	if err := store.Transact(read, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		end = endsNotEarly
		ended, err := record.NewStore().ProcessedOrDiscarded(ctx, tx, r.spec.Project, wakeConsumerNames(r.spec.Project),
			storetext.Text(decoded.Source), storetext.Text(decoded.EventID))
		if err != nil {
			return err
		}
		if ended {
			end = endsAsDuplicate
			return position.record(ctx, tx)
		}
		if r.spec.KnowsSession == nil || !wake.NamesSession() {
			return nil
		}
		known, err := r.spec.KnowsSession(ctx, tx, wake.Session)
		if err != nil || known {
			return err
		}
		end = endsUnmarked
		return position.record(ctx, tx)
	}); err != nil {
		return endsNotEarly, err
	}
	return end, nil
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
