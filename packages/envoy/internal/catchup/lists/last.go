package lists

import (
	"context"
	"slices"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/forms"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
)

type dutyFacts struct {
	done     bool
	first    *uint64
	restored bool
}

func (k *Keeper) dutyOf(ctx context.Context, c *call, r *reading) (*dutyFacts, error) {
	if r.duty != nil {
		return r.duty, nil
	}
	at, duty, err := c.store.ReadDuty(ctx, "lists")
	if err != nil {
		return nil, k.failed(r.Session, "the comparison of the lists was not read", err)
	}
	if at.StoreID != r.CopyAt.StoreID {
		return nil, k.failed(r.Session, "the records have another identity", bus.ErrStreamIdentityChanged)
	}
	done, err := stores.DecodeCompared(duty.DoneFor)
	if err != nil {
		return nil, k.failed(r.Session, "the comparison of the lists was not read", err)
	}
	first, err := stores.DecodeCompared(duty.FirstSeen)
	if err != nil {
		return nil, k.failed(r.Session, "the comparison of the lists was not read", err)
	}
	log, records := r.Log.Name, r.CopyAt.StoreID
	r.duty = &dutyFacts{
		done:     done != nil && done.LogID == log && done.RecordsID == records && !slices.Contains(duty.Open, r.Session),
		restored: done == nil || done.LogID != log && done.RecordsID != records,
	}
	if first != nil && first.LogID == log && first.RecordsID == records {
		r.duty.first = &first.LogLast
	}
	return r.duty, nil
}

func (k *Keeper) readLast(ctx context.Context, c *call, r *reading, above uint64) (*mailrules.ListEntry, error) {
	duty, err := k.dutyOf(ctx, c, r)
	if err != nil {
		return nil, err
	}
	var number uint64
	if r.finished != nil && r.finished.LogID == r.Log.Name {
		number = r.finished.Number
	} else if r.row.LogID == r.Log.Name {
		number = r.row.LogSeq
	}
	if !c.holder {
		if !duty.done {
			if row := r.byRow(); row != nil && r.fanout.LogID == r.Log.Name && r.fanout.LogSeq >= above {
				return row, nil
			}
			return nil, &TryAgain{Why: "the lists have not been compared since a store is new"}
		}
		if number == 0 {
			return nil, nil
		}
	}
	if err := k.AwaitGroup(ctx, c.store, number); err != nil {
		return nil, err
	}
	select {
	case k.last <- struct{}{}:
		defer func() { <-k.last }()
	case <-ctx.Done():
		return nil, &TryAgain{Why: "others ask for their last entry too", Err: ctx.Err(), Crowded: true}
	}
	got, err := c.store.ReadList(ctx, r.Session)
	if err != nil {
		return nil, k.failed(r.Session, "the last entry was not read", err)
	}
	return k.entry(c, r, got)
}

func (k *Keeper) entry(c *call, r *reading, got stores.MessageReading) (*mailrules.ListEntry, error) {
	if got.Info.ID != r.Log.Info.ID {
		return nil, k.failed(r.Session, "the log has another identity", bus.ErrStreamIdentityChanged)
	}
	if got.Value.Seq == 0 {
		return nil, nil
	}
	entry, last, err := forms.Landed(got.Value, r.Log.Name)
	if err != nil {
		return nil, k.failed(r.Session, "an entry of the log is not readable", err)
	}
	r.know(c, entry, last.List)
	return entry, nil
}
