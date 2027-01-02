package lists

import (
	"cmp"
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/catchup/forms"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
)

const (
	// WriterHas is how long the one that began a writing has to finish it, before others do.
	WriterHas = 5 * time.Second

	settleRounds  = 8
	askRounds     = 2
	passedOverFor = time.Hour
)

// Settle reads a session until its copy, the log and fan-out's row agree, and puts right what differs. Each failure
// is a *TryAgain. A loss that it finds goes into the record also where that is full.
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
			return State{}, err
		}
		met = err
	}
	return State{}, &TryAgain{Why: "the list did not come to rest", Err: met}
}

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
	r.notedListLost, r.notedListAgain = d.NotedListLost, d.NotedListAgain
	if d.NumberTooHigh {
		k.settings.Found(ListNumberTooHigh, r.Session)
	}
	if d.Gap {
		r.owes = r.lost(d.GapSince, d.OpenStart)
	}
	r.Base, r.BaseWrite, r.BaseLost = d.Base, d.BaseWrite, d.BaseLost
	if r.counts && r.Copy.Writing != nil && (d.Status == "take_over" || d.Status == "repair") {
		return false, ErrBeingWritten
	}
	switch d.Status {
	case "take", "no_list":
		return k.take(ctx, c, r, d)
	case "take_over":
		return false, k.takeOver(ctx, c, r, d)
	case "repair":
		return k.repair(ctx, c, r, d, mailrules.ClassifyListBase(baseFacts(facts)))
	}
	return false, &TryAgain{Why: "the rules know no answer: " + d.Status}
}

func (k *Keeper) facts(ctx context.Context, c *call, r *reading) (mailrules.ReconcileFacts, error) {
	previous, through, _ := r.Log.Previous()
	f := mailrules.ReconcileFacts{
		LogID: r.Log.Name, RecordLogID: r.recordLog(), Finished: r.finished, Before: r.before,
		Row: r.row, RowID: r.rowID, RowLogID: r.Row.LogID, RowKnown: true, Copied: stands(r.CopyAt), Fanout: r.fanout,
		Base: c.ask.Base, BaseWrite: c.ask.BaseWrite, Start: c.ask.Start, Whole: c.ask.Whole,
		WholeWanted: r.Mark, PreviousLogID: previous, Through: through, LogLossAt: int64(r.Log.Loss.At),
		LastCount: r.Copy.LastCount, LogLast: r.Log.Info.State.LastSeq, Now: c.now, AllSlicesPlaced: true,
	}
	open, err := r.openLoss()
	if err != nil {
		return f, k.failed(r.Session, "the session's record is not readable", err)
	}
	f.OpenLostGap, f.NotedListLost, f.NotedListAgain = open, r.Record.NotedListLost, r.Record.NotedListAgain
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
	f.RecordsCurrent, f.RestoreNoted = r.counts, r.Record.RecordsID == r.RecordAt.StoreID

	first := r.Log.Info.State.FirstSeq
	named := r.rowNumber() != 0
	f.RowExpired = named && r.row.LogSeq < first
	if named && !f.RowExpired && !(r.counts && (r.names(r.finished) || r.names(r.before))) {
		if r.atRow, err = k.readAt(ctx, c, r, r.row.LogSeq); err != nil {
			return f, err
		}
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

func (k *Keeper) backup(ctx context.Context, c *call, r *reading, f *mailrules.ReconcileFacts) error {
	duty, err := k.dutyOf(ctx, c, r)
	if err != nil {
		return err
	}
	if !stands(r.CopyAt) {
		unknown := duty.withoutCopy()
		if unknown == nil {
			came, err := k.copied(ctx, c.store, r.Session)
			if err != nil {
				return err
			}
			if came {
				return ErrChanged
			}
			r.counts = true
			return nil
		}
		if !c.holder {
			return unknown
		}
	}
	f.BackupReached = duty.first != nil && r.fanout.LogID == r.Log.Name && r.fanout.LogSeq >= *duty.first
	f.BothStoresChanged = duty.restored
	if stands(r.CopyAt) {
		f.BothStoresChanged = mayHaveLost(r.Log, r.Copy.LogID)
	}
	if before := cmp.Or(r.Copy.RecordsID, duty.records); before != "" && before == r.CopyAt.Recovery.Before {
		f.RecordsLostAt = r.CopyAt.Recovery.At.UnixMilli()
	}
	if r.finished != nil {
		f.LastCount = max(f.LastCount, r.finished.Count)
	}
	return nil
}

func baseFacts(f mailrules.ReconcileFacts) mailrules.ListBaseFacts {
	return mailrules.ListBaseFacts{
		LogID: f.LogID, PreviousLogID: f.PreviousLogID, Through: f.Through, LogLossAt: f.LogLossAt, LogLast: f.LogLast,
		Base: f.Base, BaseWrite: f.BaseWrite, AtBase: f.AtBase, Start: f.Start, Whole: f.Whole,
		Finished: f.Finished, Before: f.Before, Newest: f.Newest, NewestRead: f.NewestRead, CopyNumbers: f.CopyNumbers,
		Fanout: f.Fanout, Row: f.Row, WholeWanted: f.WholeWanted, OpenLostGap: f.OpenLostGap, Now: f.Now,
	}
}

func (k *Keeper) judge(ctx context.Context, c *call, r *reading, f *mailrules.ReconcileFacts) (mailrules.ReconcileDecision, error) {
	if !r.counts && f.BackupReached && f.AllSlicesPlaced && r.rowNumber() == 0 {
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
			above := r.rowNumber()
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

func (k *Keeper) take(ctx context.Context, c *call, r *reading, d mailrules.ReconcileDecision) (bool, error) {
	copied := stands(r.CopyAt)
	if c.holder && !copied && d.Entry == nil {
		return true, nil
	}
	if r.owes != nil {
		if err := k.tell(ctx, c, r, r.owes, nil, false); err != nil {
			return false, err
		}
	}
	gone := d.Entry == nil && r.finished != nil
	if r.counts && !gone && sameMark(r.Mark, d.WholeWanted) && (copied || r.owes == nil) {
		return true, nil
	}
	if r.Copy.Writing != nil && r.counts {
		return false, ErrBeingWritten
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

func (k *Keeper) takeOver(ctx context.Context, c *call, r *reading, d mailrules.ReconcileDecision) error {
	if d.Alarm {
		k.settings.Found(ListForeign, r.Session)
	}
	if err := k.adopt(ctx, c, r, *d.Entry, d.WholeWanted, r.owes); err != nil {
		return err
	}
	if c.wrote {
		k.settings.Done(TakenOver)
	}
	return nil
}

func (k *Keeper) adopt(ctx context.Context, c *call, r *reading, entry mailrules.ListEntry, mark *mailrules.WholeWanted, gap *mailrules.Gap) error {
	list := r.bodies[entry.WriteID]
	known := r.finished != nil && r.counts && r.finished.WriteID == entry.WriteID
	edit := func(record *stores.Session) error {
		if list.CameBy != nil && *list.CameBy == record.PlaceSetFor {
			record.FirstListOpen = false
		}
		if known {
			return nil
		}
		record.ContextID = list.ContextID
		if entry.Kind == "list" && r.finished != nil && r.finished.Kind == "handover" {
			record.GivenAgain = nil
		}
		if stands(r.RecordAt) {
			return nil
		}
		numbers, err := forms.Numbers(r.Session, *record)
		if err != nil {
			return err
		}
		numbers.MaybeUpTo = mailrules.MailboxSeq{MailboxID: r.Mailboxes.Name, Seq: r.Mailboxes.Info.State.LastSeq}
		return forms.PutNumbers(record, numbers)
	}
	if err := k.tell(ctx, c, r, gap, edit, !known); err != nil {
		return err
	}
	kept, err := forms.Kept(entry, list)
	if err != nil {
		return k.failed(r.Session, "an entry of the log does not fit into the copy", err)
	}
	kept.LoggedAt = r.logged[numbered{entry.WriteID, entry.Number}]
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

func (k *Keeper) repair(ctx context.Context, c *call, r *reading, d mailrules.ReconcileDecision, answer mailrules.ListBaseDecision) (bool, error) {
	finished := *r.finished
	stood, foreign, err := k.stood(ctx, c, r, *d.Entry)
	if err != nil {
		return false, err
	}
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
	if !stood && finished.LogID == r.Log.Name {
		if err := k.askComparison(ctx, c, r, finished.Number); err != nil {
			return false, err
		}
	}
	if taken, err := k.rewrite(ctx, c, r, r.recovers(d.Entry), &d.Above, d.WholeWanted); err != nil || taken {
		return false, err
	}
	return false, k.finish(ctx, c, r, false)
}

func (k *Keeper) stood(ctx context.Context, c *call, r *reading, selected mailrules.ListEntry) (stood, foreign bool, err error) {
	finished := *r.finished
	above := func(entry *mailrules.ListEntry) bool {
		return entry != nil && entry.LogID == r.Log.Name && entry.Number > finished.Number && entry.WriteID != finished.WriteID
	}
	foreign = selected.WriteID != finished.WriteID || above(r.newest) || r.atRow != nil && above(r.atRow.Entry)
	if finished.LogID != r.Log.Name {
		return false, foreign, nil
	}
	if r.atFinished == nil {
		if r.atFinished, err = k.readAt(ctx, c, r, finished.Number); err != nil {
			return false, foreign, err
		}
	}
	return r.atFinished.Entry != nil && r.atFinished.Entry.WriteID == finished.WriteID, foreign, nil
}

func (k *Keeper) meets(ctx context.Context, c *call, r *reading) (bool, error) {
	w := r.Copy.Writing
	if w.LogID != r.Log.Name {
		if err := k.readsLanding(ctx, c, r); err != nil {
			return false, err
		}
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
	if !c.holds(r) && c.now-since < WriterHas.Milliseconds() {
		if Why(w.Why) == Renewal && !c.ask.AllSlices {
			return true, nil
		}
		return false, ErrBeingWritten
	}
	return false, k.finish(ctx, c, r, true)
}

func (k *Keeper) readsLanding(ctx context.Context, c *call, r *reading) error {
	got, err := c.store.ReadList(ctx, r.Session)
	if err != nil {
		return k.failed(r.Session, "the last entry was not read", fromLog(err))
	}
	if r.landing, err = k.entry(c, r, got); err != nil {
		return err
	}
	r.met = true
	return nil
}

func (k *Keeper) askComparison(ctx context.Context, c *call, r *reading, seq uint64) error {
	const unasked = "the comparison of all lists was not asked for"
	for range askRounds {
		at, asked, err := c.store.ReadComparison(ctx)
		if err != nil {
			return k.failed(r.Session, unasked, err)
		}
		if stands(at) && asked.Begun == nil {
			return nil
		}
		got, err := c.store.WriteComparison(ctx, stores.WriteTimeout(ctx), at, stores.Comparison{Session: r.Session, ListSeq: seq, Since: c.now}, false)
		if err == nil && got.Operation != stores.Stored && got.Current.Value.Seq == at.Value.Seq {
			err = got.WriteError
		}
		if err != nil {
			return k.failed(r.Session, unasked, err)
		}
		if got.Operation == stores.Stored {
			return nil
		}
	}
	return ErrChanged
}
