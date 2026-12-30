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

func (r consumerRun) appliedCopy(ctx context.Context, metadata *jetstream.MsgMetadata, position *streamPosition, decoded decodedMessage) (bool, error) {
	if decoded.EventID == "" || factApplies(decoded.Fact, false) {
		return false, nil
	}
	_, wake := decoded.Fact.(ListenerWake)
	if seq, held := r.applied.appliedFrom(decoded.Source, decoded.EventID); !wake && (!held || seq == metadata.Sequence.Stream) {
		return false, nil
	}
	read, cancel := context.WithTimeout(ctx, r.spec.AckWait)
	defer cancel()
	records, source, eventID := record.NewStore(), storetext.Text(decoded.Source), storetext.Text(decoded.EventID)
	var ended bool
	err := store.Transact(read, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if wake {
			ended, err = records.ProcessedOrDiscarded(ctx, tx, r.spec.Project, wakeConsumerNames(r.spec.Project), source, eventID)
		} else {
			ended, err = records.Processed(ctx, tx, source, eventID)
		}
		if err != nil || !ended {
			return err
		}
		return position.record(ctx, tx)
	})
	if err != nil && wake {
		return false, err
	}
	return err == nil && ended, nil
}
