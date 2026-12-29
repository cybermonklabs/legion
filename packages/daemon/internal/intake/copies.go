package intake

import (
	"context"
	"sync"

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
	if metadata != nil && decoded.EventID != "" {
		r.applied.add(decoded.Source, decoded.EventID, metadata.Sequence.Stream)
	}
}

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
