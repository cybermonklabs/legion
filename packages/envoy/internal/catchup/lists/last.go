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
	done         bool
	uncopiedDone bool
	first        *uint64
	restored     bool
	records      string
}

func (k *Keeper) dutyOf(ctx context.Context, c *call, r *reading) (*dutyFacts, error) {
	if r.duty != nil {
		return r.duty, nil
	}
	var err error
	r.duty, err = k.comparedFor(ctx, c.store, r.Session, r.Log, r.CopyAt.StoreID)
	return r.duty, err
}

func (k *Keeper) comparedFor(ctx context.Context, store *stores.Store, session string, log stores.Identity, records string) (*dutyFacts, error) {
	at, duty, err := store.ReadDuty(ctx, stores.DutyLists)
	if err != nil {
		return nil, k.failed(session, "the comparison of the lists was not read", err)
	}
	if at.StoreID != records {
		return nil, k.failed(session, "the records have another identity", bus.ErrStreamIdentityChanged)
	}
	open, word := slices.Contains(duty.Open, session), duty.DoneFor
	if open {
		word = duty.OpenFrom
	}
	last, err := stores.DecodeCompared(word)
	if err != nil {
		return nil, k.failed(session, "the comparison of the lists was not read", err)
	}
	uncopied, err := stores.DecodeCompared(duty.UncopiedFor)
	if err != nil {
		return nil, k.failed(session, "the comparison of the lists was not read", err)
	}
	first, err := stores.DecodeCompared(duty.FirstSeen)
	if err != nil {
		return nil, k.failed(session, "the comparison of the lists was not read", err)
	}
	now := stores.Compared{LogID: log.Name, RecordsID: records}
	facts := &dutyFacts{
		done:         last.SameStores(now) && !open,
		uncopiedDone: uncopied.SameStores(now) && !open,
		restored:     last == nil || mayHaveLost(log, last.LogID) && last.RecordsID != records,
	}
	if last != nil {
		facts.records = last.RecordsID
	}
	if first.SameStores(now) {
		facts.first = &first.LogLast
	}
	return facts, nil
}

func mayHaveLost(log stores.Identity, name string) bool {
	return name != log.Name && !log.LostNothingSince(name)
}

func (d *dutyFacts) withoutCopy() error {
	if d.done || d.uncopiedDone {
		return nil
	}
	return &TryAgain{Why: "the lists have not been compared since a store is new", Cause: CauseNotCompared}
}

// WithoutCopy returns nil where a session that has no copy has no list either. Under the stores of at that is known only
// once the log and fan-out were asked for it, and until then the error is a *TryAgain. Whoever finds no copy asks here.
// It looks for the copy once more after that, since the comparison can have written it after the caller looked.
func (k *Keeper) WithoutCopy(ctx context.Context, store *stores.Store, at State, session string) error {
	facts, err := k.comparedFor(ctx, store, session, at.Log, at.RecordAt.StoreID)
	if err != nil {
		return err
	}
	if err := facts.withoutCopy(); err != nil {
		return err
	}
	came, err := k.copied(ctx, store, session)
	if err != nil {
		return err
	}
	if came {
		return &TryAgain{Why: "the session's list was found just now", Cause: CauseOtherWriter}
	}
	return nil
}

func (k *Keeper) copied(ctx context.Context, store *stores.Store, session string) (bool, error) {
	at, _, err := store.ReadListCopyAgain(ctx, session)
	if err != nil {
		return false, k.failed(session, "the copy of the list was not read", err)
	}
	return stands(at), nil
}

func (k *Keeper) readLast(ctx context.Context, c *call, r *reading, above uint64) (*mailrules.ListEntry, error) {
	duty, err := k.dutyOf(ctx, c, r)
	if err != nil {
		return nil, err
	}
	var number uint64
	if r.finished != nil && r.finished.LogID == r.Log.Name {
		number = r.finished.Number
	} else {
		number = r.rowNumber()
	}
	if !c.holder {
		if !duty.done {
			if row := r.byRow(); row != nil && r.fanout.LogID == r.Log.Name && r.fanout.LogSeq >= above {
				return row, nil
			}
			return nil, &TryAgain{Why: "the lists have not been compared since a store is new", Cause: CauseNotCompared}
		}
		if number == 0 {
			return nil, nil
		}
	}
	reads := k.logReadsOf(c)
	if err := k.awaitGroup(ctx, reads, c.store, number); err != nil {
		return nil, err
	}
	select {
	case reads.last <- struct{}{}:
		defer func() { <-reads.last }()
	case <-ctx.Done():
		return nil, &TryAgain{Why: "others ask for their last entry too", Err: ctx.Err(), Cause: CauseNoTurn, Crowded: true}
	}
	got, err := c.store.ReadList(ctx, r.Session)
	if err != nil {
		return nil, k.failed(r.Session, "the last entry was not read", fromLog(err))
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
	r.know(c, entry, last.List, r.loggedAt(entry, got.Value.StoredAt))
	return entry, nil
}
