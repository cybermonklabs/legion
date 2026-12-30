package lists

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/catchup/forms"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
)

const (
	// settleRounds bounds the readings of one call. Each round but the last has written something, or met a writer.
	settleRounds = 8
	// passedOverFor is how old the list has to be before one that fan-out has passed over is written once more.
	passedOverFor = time.Hour
	// writerHas is how long the writer of an entry has it for itself.
	writerHas = 5 * time.Second
)

// Settle reads a session until its copy, the log and fan-out's row agree, and puts right what differs. Each failure
// is a *TryAgain. Beside one with GapsFull stands the State as it was read, with the gaps that leave no room.
func (k *Keeper) Settle(ctx context.Context, store *stores.Store, session string, ask Ask) (State, error) {
	return k.settle(ctx, session, &call{store: store, ask: ask})
}

func (k *Keeper) settle(ctx context.Context, session string, c *call) (State, error) {
	c.now = k.settings.Clock.Now().UnixMilli()
	var met error
	for range settleRounds {
		r, err := k.read(ctx, c, session)
		if err == nil {
			var done bool
			if done, err = k.decide(ctx, c, r); done {
				r.Gap = c.gap
				return r.State, nil
			}
		}
		if err != nil && !errors.Is(err, ErrChanged) {
			var again *TryAgain
			if errors.As(err, &again) && again.GapsFull {
				return r.State, err
			}
			return State{}, err
		}
		met = err
	}
	return State{}, &TryAgain{Why: "the list did not come to rest", Err: met}
}

// decide goes by the rules once. It reports whether the list is settled. Without an error that is false where it has
// written something, and then the session is read again.
func (k *Keeper) decide(ctx context.Context, c *call, r *reading) (bool, error) {
	if written, err := k.identities(ctx, c, r); err != nil || written {
		return false, err
	}
	if r.counts && r.Copy.Writing != nil {
		if passes, err := k.meets(ctx, c, r); err != nil || !passes {
			return false, err
		}
	}
	facts, err := k.facts(ctx, c, r)
	if err != nil {
		return false, err
	}
	d, err := k.judge(ctx, c, r, &facts)
	if err != nil {
		return false, err
	}
	if d.NumberTooHigh {
		k.settings.Found(ListNumberTooHigh, r.Session)
	}
	if d.Gap {
		r.owes = r.lost(d.GapSince, d.OpenStart)
	}
	// The rules take an end like a list. Whether it counts as one is their answer to the program's list alone.
	answer := mailrules.ClassifyListBase(baseFacts(facts))
	r.NoList = d.Status == "no_list" || answer.Status == "no_list"
	r.Base, r.BaseWrite, r.BaseLost = d.Base, d.BaseWrite, d.BaseLost
	if r.counts && r.Copy.Writing != nil && (d.Status == "take_over" || d.Status == "repair") {
		return false, &TryAgain{Why: "the list is being written"}
	}
	switch d.Status {
	case "take", "no_list":
		return k.take(ctx, c, r, d)
	case "take_over":
		return false, k.takeOver(ctx, c, r, d)
	case "repair":
		return k.repair(ctx, c, r, d, answer)
	}
	return false, &TryAgain{Why: "the rules know no answer: " + d.Status}
}

// facts reads what the rules can ask of the log only where the copy and the row do not say it already.
func (k *Keeper) facts(ctx context.Context, c *call, r *reading) (mailrules.ReconcileFacts, error) {
	previous, through, _ := r.Log.Previous()
	f := mailrules.ReconcileFacts{
		LogID: r.Log.Name, RecordLogID: r.recordLog(), Finished: r.finished, Before: r.before,
		Row: r.row, RowID: r.rowID, RowKnown: true, Fanout: r.fanout,
		Base: c.ask.Base, BaseWrite: c.ask.BaseWrite, Start: c.ask.Start, Whole: c.ask.Whole,
		WholeWanted: r.Mark, PreviousLogID: previous, Through: through, LogLossAt: int64(r.Log.Loss.At),
		LastCount: r.Copy.LastCount, LogLast: r.Log.Info.State.LastSeq, Now: c.now, AllSlicesPlaced: true,
	}
	open, err := r.openLoss()
	if err != nil {
		return f, k.failed(r.Session, "the session's record is not readable", err)
	}
	f.OpenLostGap = open
	if w := r.Copy.Writing; w != nil {
		f.CopyNumbers = []mailrules.LogPosition{{LogID: w.LogID, LogSeq: w.Above}}
	}
	if c.ask.AllSlices {
		placed, err := k.placedEverywhere(ctx, c, r)
		if err != nil {
			return f, err
		}
		f.AllSlicesPlaced = placed
	}
	if !r.counts {
		if err := k.backup(ctx, c, r, &f); err != nil {
			return f, err
		}
	}
	f.RecordsCurrent = r.counts

	first := r.Log.Info.State.FirstSeq
	named := r.row.LogID == r.Log.Name && r.row.LogSeq != 0
	f.RowExpired = named && r.row.LogSeq < first
	if f.RowExpired && r.counts && stands(r.CopyAt) && r.finished == nil {
		// The copy without an entry says that the session has heard of this. Each call would tell it again else.
		f.Row, f.RowID, f.RowExpired, named = mailrules.LogPosition{}, "", false, false
	}
	if named && !f.RowExpired && !(r.counts && (r.names(r.finished) || r.names(r.before))) {
		if r.atRow, err = k.readAt(ctx, c, r, r.row.LogSeq); err != nil {
			return f, err
		}
		// Nothing at a number that the copy's own has passed is no loss, so it holds up nobody. A list that has gone back
		// into the log leaves such a row until fan-out has read it.
		last := r.inLog()
		above := !r.counts || last == nil || r.row.LogSeq > last.Number
		if above && r.atRow.Entry == nil && !r.atRow.OtherSubject && !r.atRow.NothingForTenMinutes && r.row.LogSeq >= r.atRow.First {
			return f, &TryAgain{Why: "the log's leader finds nothing at the number of fan-out's row"}
		}
		f.AtRow = r.atRow.Entry
	}
	if last := r.finished; r.counts && last != nil && (last.LogID != r.Log.Name ||
		r.fanout.LogID == r.Log.Name && r.fanout.LogSeq >= last.Number && !r.names(last)) {
		if r.atFinished, err = k.readAt(ctx, c, r, last.Number); err != nil {
			return f, err
		}
		f.AtFinished = r.atFinished.Entry
	}
	return f, nil
}

// backup fills the facts where no copy of the present records stands. The copy can then be an old one from a backup,
// or missing from it, until all lists were compared or fan-out has passed all that the log held at the change.
func (k *Keeper) backup(ctx context.Context, c *call, r *reading, f *mailrules.ReconcileFacts) error {
	duty, err := k.dutyOf(ctx, c, r)
	if err != nil {
		return err
	}
	if !stands(r.CopyAt) && duty.done {
		r.counts = true
		return nil
	}
	if !stands(r.CopyAt) && !c.holder {
		return &TryAgain{Why: "the lists have not been compared since a store is new"}
	}
	f.BackupReached = duty.first != nil && r.fanout.LogID == r.Log.Name && r.fanout.LogSeq >= *duty.first
	f.BothStoresChanged = duty.restored
	if stands(r.CopyAt) {
		f.BothStoresChanged = r.Copy.LogID != r.Log.Name
	}
	if r.finished != nil {
		f.LastCount = max(f.LastCount, r.finished.Count)
	}
	return nil
}

// baseFacts is what the answer to the program's list alone goes by.
func baseFacts(f mailrules.ReconcileFacts) mailrules.ListBaseFacts {
	return mailrules.ListBaseFacts{
		LogID: f.LogID, PreviousLogID: f.PreviousLogID, Through: f.Through, LogLossAt: f.LogLossAt, LogLast: f.LogLast,
		Base: f.Base, BaseWrite: f.BaseWrite, AtBase: f.AtBase, Start: f.Start, Whole: f.Whole,
		Finished: f.Finished, Before: f.Before, Newest: f.Newest, NewestRead: f.NewestRead, CopyNumbers: f.CopyNumbers,
		Fanout: f.Fanout, Row: f.Row, WholeWanted: f.WholeWanted, OpenLostGap: f.OpenLostGap, Now: f.Now,
	}
}

// judge asks the rules, and reads what they still want to know into f, once each.
func (k *Keeper) judge(ctx context.Context, c *call, r *reading, f *mailrules.ReconcileFacts) (mailrules.ReconcileDecision, error) {
	if !r.counts && f.BackupReached && f.AllSlicesPlaced && r.byRow() == nil && r.row.LogSeq == 0 {
		// Without a row nothing but the log itself can say which list the session has.
		if !c.holder {
			return mailrules.ReconcileDecision{}, &TryAgain{Why: "only the comparison of all lists can find the session's last entry"}
		}
		if err := k.askLast(ctx, c, r, f, 0); err != nil {
			return mailrules.ReconcileDecision{}, err
		}
	}
	for {
		d := mailrules.ReconcileList(*f)
		switch d.Status {
		case "read_base":
			if f.AtBase != nil {
				return d, &TryAgain{Why: "the log's leader finds nothing at the number of the program's list"}
			}
			at, err := k.readAt(ctx, c, r, c.ask.Base.LogSeq)
			if err != nil {
				return d, err
			}
			f.AtBase = &at.ListBaseRead
		case "read_last":
			if f.NewestRead {
				return d, &TryAgain{Why: "the last entry does not answer the rules"}
			}
			above := r.row.LogSeq
			if c.ask.Base != nil {
				above = max(above, c.ask.Base.LogSeq)
			}
			if err := k.askLast(ctx, c, r, f, above); err != nil {
				return d, err
			}
		case "later":
			return d, &TryAgain{Why: "fan-out has not come far enough in this log"}
		case "unavailable":
			return d, &TryAgain{Why: "the number of the program's list was not read"}
		default:
			return d, nil
		}
	}
}

func (k *Keeper) askLast(ctx context.Context, c *call, r *reading, f *mailrules.ReconcileFacts, above uint64) (err error) {
	r.newest, err = k.readLast(ctx, c, r, above)
	f.Newest, f.NewestRead = r.newest, err == nil
	return err
}

// take goes by the list that the copy names, or by none. The record has the gap before the copy forgets what shows it.
func (k *Keeper) take(ctx context.Context, c *call, r *reading, d mailrules.ReconcileDecision) (bool, error) {
	copied := stands(r.CopyAt)
	if c.holder && !copied && d.Entry == nil {
		return true, nil
	}
	if r.owes != nil {
		if err := k.tell(ctx, c, r, r.owes, nil); err != nil {
			return false, err
		}
	}
	gone := d.Entry == nil && r.finished != nil
	if r.counts && !gone && sameMark(r.Mark, d.WholeWanted) && (copied || r.owes == nil) {
		return true, nil
	}
	if r.Copy.Writing != nil && r.counts {
		return false, &TryAgain{Why: "the list is being written"}
	}
	next, counted := r.Copy, r.counts
	next.WholeWanted = storedMark(r.Copy, r.Log.Name, d.WholeWanted)
	if d.Entry == nil {
		next.LogID, next.Newest, next.Before, next.Writing, next.LastCount = r.Log.Name, nil, nil, nil, d.LastCount
	}
	if err := k.copy(ctx, c, r, next); err != nil {
		return false, err
	}
	return counted, nil
}

// takeOver makes an entry that stands in the log the newest one of the copy. The session's record first gets the gap
// and the rights that the entry names, since a receipt under other rights moves no place.
func (k *Keeper) takeOver(ctx context.Context, c *call, r *reading, d mailrules.ReconcileDecision) error {
	if d.Alarm {
		k.settings.Found(ListForeign, r.Session)
	}
	if err := k.adopt(ctx, c, r, *d.Entry, d.WholeWanted, r.owes); err != nil {
		return err
	}
	k.settings.Done(TakenOver)
	return nil
}

// adopt writes the record and then the copy for an entry that the log holds.
func (k *Keeper) adopt(ctx context.Context, c *call, r *reading, entry mailrules.ListEntry, mark *mailrules.WholeWanted, gap *mailrules.Gap) error {
	list := r.bodies[entry.WriteID]
	rights := func(record *stores.Session) error {
		record.ContextID = list.ContextID
		return nil
	}
	if r.finished != nil && r.counts && r.finished.WriteID == entry.WriteID {
		rights = nil
	}
	if err := k.tell(ctx, c, r, gap, rights); err != nil {
		return err
	}
	kept, err := forms.Kept(entry, list)
	if err != nil {
		return k.failed(r.Session, "an entry of the log does not fit into the copy", err)
	}
	next := r.Copy
	next.WholeWanted = storedMark(r.Copy, r.Log.Name, mark)
	switch {
	case !r.counts || r.finished == nil || r.finished.LogID != r.Log.Name:
		next.Before = nil
	case r.finished.WriteID != entry.WriteID:
		next.Before = r.Copy.Newest
	}
	next.LogID, next.Newest, next.Writing, next.LastCount = r.Log.Name, kept, nil, 0
	return k.copy(ctx, c, r, next)
}

// repair writes the newest list into the log once more. It reports true only for a list that fan-out has passed over
// within the last hour: it stands, so the calls go on by it, and only what answer finds lost is owed.
func (k *Keeper) repair(ctx context.Context, c *call, r *reading, d mailrules.ReconcileDecision, answer mailrules.ListBaseDecision) (bool, error) {
	finished := *r.finished
	above := func(entry *mailrules.ListEntry) bool {
		return entry != nil && entry.LogID == r.Log.Name && entry.Number > finished.Number && entry.WriteID != finished.WriteID
	}
	foreign := d.Entry.WriteID != finished.WriteID || above(r.newest) || r.atRow != nil && above(r.atRow.Entry)
	stood := finished.LogID == r.Log.Name && r.atFinished != nil && r.atFinished.Entry != nil && r.atFinished.Entry.WriteID == finished.WriteID
	switch {
	case d.Alarm && foreign:
		k.settings.Found(ListForeign, r.Session)
	case stood:
		k.settings.Found(ListPassedOver, r.Session)
		if time.UnixMilli(c.now).Sub(r.atFinished.storedAt) < passedOverFor {
			r.owes = nil
			if answer.Gap {
				r.owes = r.lost(answer.GapSince, answer.OpenStart)
			}
			return k.take(ctx, c, r, d)
		}
	}
	if !stood && !c.holder && finished.LogID == r.Log.Name {
		if err := k.askComparison(ctx, c, r, finished.Number); err != nil {
			return false, err
		}
	}
	var recovered *mailrules.ListEntry
	if d.Entry.WriteID != finished.WriteID {
		recovered = d.Entry
	}
	if taken, err := k.rewrite(ctx, c, r, recovered, &d.Above, d.WholeWanted); err != nil || taken {
		return false, err
	}
	return false, k.finish(ctx, c, r, false)
}

// meets decides about an entry that somebody has begun. It reports whether the call goes on beside it: a renewal
// changes nothing in the list.
func (k *Keeper) meets(ctx context.Context, c *call, r *reading) (bool, error) {
	w := r.Copy.Writing
	if w.LogID != r.Log.Name {
		taken, err := k.rewrite(ctx, c, r, nil, nil, r.Mark)
		if err != nil || taken {
			return false, err
		}
		return false, k.finish(ctx, c, r, false)
	}
	since := w.Since
	if w.TakenUp != nil {
		since = max(since, *w.TakenUp)
	}
	if c.now-since < writerHas.Milliseconds() {
		if Why(w.Why) == Renewal && !c.ask.AllSlices {
			return true, nil
		}
		return false, &TryAgain{Why: "the list is being written"}
	}
	return false, k.finish(ctx, c, r, true)
}

// askComparison asks the holder of the duty to compare all lists: what the log lacks of one session it can lack of
// others, whose agents may be suspended and ask nothing.
func (k *Keeper) askComparison(ctx context.Context, c *call, r *reading, seq uint64) error {
	at, _, err := c.store.ReadComparison(ctx)
	if err == nil && stands(at) {
		return nil
	}
	if err == nil {
		_, err = c.store.WriteComparison(ctx, writeTimeout(ctx), at, stores.Comparison{Session: r.Session, ListSeq: seq, Since: c.now}, false)
	}
	if err != nil {
		return k.failed(r.Session, "the comparison of all lists was not asked for", err)
	}
	return nil
}
