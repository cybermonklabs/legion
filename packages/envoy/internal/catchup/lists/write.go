package lists

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/catchup/forms"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
)

const (
	sendRounds     = 4
	refusalsAtMost = sendRounds - 1
)

// Write brings next into the copy as an entry that is being written, then into the log, and then into the copy as the
// newest one. Where the session's record changes meanwhile, it does what is left once more, at most as often as Settle
// reads. A stop between two of these leaves an entry that whoever meets it finishes. One that somebody else has finished
// in between counts as stored by this call, and Gap is then the loss that the record has got meanwhile.
func (k *Keeper) Write(ctx context.Context, store *stores.Store, at State, next Next) (State, error) {
	return k.write(ctx, &call{store: store, ask: at.ask, gap: at.Gap}, at, next)
}

func (k *Keeper) write(ctx context.Context, c *call, at State, next Next) (State, error) {
	c.now = k.settings.Clock.Now().UnixMilli()
	r := &reading{State: at}
	if err := k.derive(c, r); err != nil {
		return State{}, err
	}
	if r.Copy.Writing != nil {
		return State{}, ErrBeingWritten
	}
	if err := k.tell(ctx, c, r, nil, nil, false); err != nil {
		return State{}, err
	}
	r.Base = next.Base
	id := newID()
	facts := mailrules.NewListWriteFacts{
		Before: r.before, LastCount: r.Copy.LastCount, LogID: r.Log.Name, WriteID: id, Kind: next.Kind, Renewal: next.Why == Renewal, TopicsGone: next.TopicsGone,
		Fanout: r.fanout, Row: r.row, Base: next.Base, Above: r.markAbove(), LogLast: r.Log.Info.State.LastSeq,
	}
	if last := r.inLog(); last != nil {
		facts.Finished = *last
	} else if r.finished != nil {
		facts.LastCount = max(facts.LastCount, r.finished.Count)
	}
	attempt := mailrules.BeginListWrite(facts)
	if attempt.Above > r.Log.Info.State.LastSeq {
		k.settings.Found(NumberWentBack, r.Session)
		return State{}, &TryAgain{Why: "the log has not grown back to a number that somebody knows"}
	}
	list := next.List
	if next.Why == Renewal {
		list = forms.Again(list, attempt.Entry, r.Log.Name)
	}
	begun, err := begin(attempt, list, next.Why, c.now)
	if err != nil {
		return State{}, k.failed(r.Session, "the list does not fit into the copy", err)
	}
	stored := r.Copy
	stored.Writing = begun
	if err := k.copy(ctx, c, r, stored); err != nil {
		return State{}, err
	}
	for round := range settleRounds {
		if err = k.finish(ctx, c, r, round != 0); !errors.Is(err, ErrChanged) {
			break
		}
		if r, err = k.read(ctx, c, at.Session); err != nil || !r.stated() {
			break
		}
		if !c.holds(r) {
			c.gap, err = k.lossSince(c, r, at.Record)
			break
		}
	}
	if err == nil && r.Copy.Writing != nil && r.Copy.Writing.Write == id {
		why := "somebody else finishes the list"
		if c.holds(r) {
			why = "the call did not finish its own list"
		}
		err = &TryAgain{Why: why, Err: ErrBeingWritten}
	}
	if err != nil {
		return State{}, err
	}
	if r.finished == nil || r.finished.WriteID != id {
		return State{}, ErrChanged
	}
	out := r.State
	out.ask, out.Gap = at.ask, c.gap
	out.Base, out.BaseWrite, out.BaseLost = at.Base, at.BaseWrite, at.BaseLost
	return out, nil
}

func begin(attempt mailrules.ListWrite, list listentry.List, why Why, now int64) (*stores.WritingList, error) {
	body, err := listentry.EncodeList(list)
	return &stores.WritingList{
		LogID: attempt.LogID, Write: attempt.Entry.WriteID, Count: attempt.Entry.Count, After: attempt.After, WriteBefore: attempt.Entry.BeforeID,
		Why: string(why), Above: attempt.Above, Since: now, List: body,
	}, err
}

func (r *reading) inLog() *mailrules.ListEntry {
	if r.finished != nil && r.finished.LogID == r.Log.Name {
		return r.finished
	}
	return nil
}

func (r *reading) markAbove() *mailrules.LogPosition {
	if r.Mark == nil {
		return nil
	}
	return &r.Mark.Above
}

func (k *Keeper) copy(ctx context.Context, c *call, r *reading, next stores.ListCopy) error {
	next.RecordsID = r.CopyAt.StoreID
	if next.LogID == "" {
		next.LogID = r.Log.Name
	}
	body, err := stores.EncodeListCopy(next)
	if err != nil {
		return k.failed(r.Session, "the list does not fit into the copy", err)
	}
	at, err := k.put(ctx, c, r.Session, r.CopyAt, body)
	if err != nil {
		return err
	}
	wanted := next.WholeWanted != nil && (r.Copy.WholeWanted == nil || r.Copy.WholeWanted.Since != next.WholeWanted.Since)
	r.CopyAt, r.Copy, r.recordMayBeNewer = at, next, false
	if wanted && k.settings.Wanted != nil {
		k.settings.Wanted(r.Session)
	}
	return k.derive(c, r)
}

func storedMark(old stores.ListCopy, logID string, mark *mailrules.WholeWanted) *stores.WholeWanted {
	if mark != nil && mark.Above.LogID != "" && mark.Above.LogID != logID {
		mark = &mailrules.WholeWanted{Every: true, Since: mark.Since}
	}
	return forms.StoredMark(old.WholeWanted, mark)
}

func sameMark(a, b *mailrules.WholeWanted) bool {
	return a == b || a != nil && b != nil && *a == *b
}

func (k *Keeper) finish(ctx context.Context, c *call, r *reading, again bool) error {
	if again {
		if err := k.takeUp(ctx, c, r); err != nil {
			return err
		}
	}
	for range sendRounds {
		c.hand = r.hand()
		if err := k.noteLoss(ctx, c, r); err != nil {
			return err
		}
		if err := k.olderFirst(ctx, c, r); err != nil {
			return err
		}
		back := r.handoverBack()
		done, err := k.send(ctx, c, r, again)
		if err == nil && done && back != nil {
			err = k.straighten(ctx, c, r)
		}
		if err != nil || done {
			return err
		}
	}
	return &TryAgain{Why: "the log refuses the list again and again"}
}

func (k *Keeper) takeUp(ctx context.Context, c *call, r *reading) error {
	next, writing := r.Copy, *r.Copy.Writing
	if Why(writing.Why) != Lost || writing.Noted {
		send, err := k.sending(c, r, !c.holds(r))
		if err != nil {
			return err
		}
		writing.Above = send.Write.Above
	}
	writing.TakenUp = &c.now
	next.Writing = &writing
	return k.copy(ctx, c, r, next)
}

func (k *Keeper) noteLoss(ctx context.Context, c *call, r *reading) error {
	if Why(r.Copy.Writing.Why) != Lost || r.Copy.Writing.Noted {
		return nil
	}
	gap := r.lossOwed(r.owes, c.now)
	back := r.handoverBack()
	var names []string
	if back == nil {
		var err error
		if names, err = behind(ctx, c.store, r.Session); err != nil {
			return k.failed(r.Session, "the names of the replaced sessions were not read", err)
		}
	}
	if err := k.tell(ctx, c, r, gap, func(record *stores.Session) error {
		forms.PutUnfinished(record, names)
		return nil
	}, len(names) != 0); err != nil {
		return err
	}
	if back != nil {
		if err := k.noteBehind(ctx, c, r); err != nil {
			return err
		}
	}
	r.owes = nil
	next, writing := r.Copy, *r.Copy.Writing
	writing.Noted = true
	next.Writing = &writing
	return k.copy(ctx, c, r, next)
}

func (r *reading) lossOwed(owes *mailrules.Gap, now int64) *mailrules.Gap {
	if owes == nil && (r.Copy.LogID == r.Log.Name || !stands(r.RecordAt)) {
		return r.lost(mailrules.LostGapStart(now, nil))
	}
	return owes
}

func (k *Keeper) maySend(c *call, r *reading, takeover bool) (mailrules.ListSendDecision, error) {
	w := r.Copy.Writing
	attempt, err := forms.Unfinished(w)
	if err != nil {
		return mailrules.ListSendDecision{}, k.failed(r.Session, "the copy of the list is not readable", err)
	}
	since := w.Since
	if w.TakenUp != nil {
		since = max(since, *w.TakenUp)
	}
	return mailrules.BeforeListSend(mailrules.ListSendFacts{
		Write: *attempt, LogID: r.Log.Name, LogLast: r.Log.Info.State.LastSeq, Finished: r.inLog(), Before: r.before,
		Fanout: r.fanout, Row: r.row, Base: r.Base, Above: r.markAbove(),
		Now: c.now, Since: since, Takeover: takeover, Lost: Why(w.Why) == Lost, GapNoted: w.Noted,
	}), nil
}

func (k *Keeper) sending(c *call, r *reading, takeover bool) (mailrules.ListSendDecision, error) {
	send, err := k.maySend(c, r, takeover)
	switch {
	case err != nil:
		return send, err
	case send.Recover:
		return send, ErrChanged
	case send.LogBehind != 0:
		k.settings.Found(NumberWentBack, r.Session)
		return send, &TryAgain{Why: "the log has not grown back to a number that somebody knows"}
	case !send.Send:
		return send, ErrBeingWritten
	}
	return send, nil
}

func (k *Keeper) send(ctx context.Context, c *call, r *reading, again bool) (bool, error) {
	var err error
	if r.Log, err = c.store.ReadLogIdentity(ctx); err != nil {
		return false, k.failed(r.Session, "the log's identity was not read", fromLog(err))
	}
	if Why(r.Copy.Writing.Why) == Lost {
		placed, err := k.placedEverywhere(ctx, c, r)
		if err != nil {
			return false, err
		}
		if !placed {
			return false, &TryAgain{Why: "fan-out has not come into this log everywhere"}
		}
	}
	decision, err := k.sending(c, r, false)
	if err != nil {
		return false, err
	}
	attempt := decision.Write
	if attempt.Entry.FirstNumber != 0 && r.handoverBack() != nil && !r.firstChecked {
		return k.rewrite(ctx, c, r, nil, nil, r.Mark)
	}
	got, err := c.store.WriteList(ctx, stores.WriteTimeout(ctx), r.Session, r.Log.Info.ID, attempt.After, forms.Entry(attempt, r.bodies[attempt.Entry.WriteID]), again)
	if err != nil {
		return false, k.failed(r.Session, "the log did not take the list", fromLog(err))
	}
	if stores.NumberRefused(got.WriteError) && got.Current.Value.Seq == attempt.After {
		return false, nil
	}
	return k.landed(ctx, c, r, attempt, got, again)
}

func (k *Keeper) landed(ctx context.Context, c *call, r *reading, attempt mailrules.ListWrite, got stores.ListWrite, again bool) (_ bool, err error) {
	why := Why(r.Copy.Writing.Why)
	last := &r.Log.Info.State.LastSeq
	*last = max(*last, got.Revision, got.Current.Value.Seq)
	if got.Operation == stores.Stored {
		c.took = true
		found, loggedAt := attempt.Entry, c.now
		found.LogID, found.Number, found.Before, found.BeforeID = attempt.LogID, got.Revision, 0, ""
		if got.Current.Value.Seq == got.Revision {
			loggedAt = got.Current.Value.StoredAt.UnixMilli()
		}
		r.know(c, &found, r.bodies[found.WriteID], loggedAt)
		if !mailrules.ListWriteLanded(attempt, found) {
			r.landing, r.met = &found, true
			return k.rewrite(ctx, c, r, nil, nil, r.Mark)
		}
		mark, gap := r.after(found, why == Change)
		return true, k.adopt(ctx, c, r, found, mark, gap)
	}
	if stores.LogFull(got.WriteError) && !again && why != Lost {
		next := r.Copy
		next.Writing = nil
		if err := k.copy(ctx, c, r, next); err != nil {
			return false, err
		}
		return false, &TryAgain{Why: "the log is full", Err: fromLog(got.WriteError)}
	}
	if got.Attempt != stores.NotStored || got.Current.Value.Seq == attempt.After {
		return false, k.failed(r.Session, "nobody can say whether the log took the list", fromLog(got.WriteError))
	}
	if r.landing, err = k.entry(c, r, got.Current); err != nil {
		return false, err
	}
	r.met = true
	if finished := r.inLog(); finished != nil && (r.landing == nil || r.landing.Number <= finished.Number && r.landing.WriteID != finished.WriteID) {
		if err := k.askComparison(ctx, c, r, finished.Number); err != nil {
			return false, err
		}
	}
	return k.rewrite(ctx, c, r, nil, nil, r.Mark)
}

func (r *reading) after(entry mailrules.ListEntry, program bool) (*mailrules.WholeWanted, *mailrules.Gap) {
	var finished mailrules.ListEntry
	if r.finished != nil {
		finished = *r.finished
	}
	mark, since := mailrules.WholeWantedAfterList(r.Mark, finished, entry, program)
	if since == nil {
		return mark, nil
	}
	return mark, r.lost(*since, false)
}

func (r *reading) recovers(selected *mailrules.ListEntry) *mailrules.ListEntry {
	if selected.WriteID == r.finished.WriteID {
		return nil
	}
	return selected
}

type landing struct {
	mailrules.LandingDecision
	finished mailrules.ListEntry
	begun    *mailrules.ListWrite
	lost     bool
	nothing  bool
}

func (k *Keeper) landing(ctx context.Context, c *call, r *reading, recovered *mailrules.ListEntry, above *mailrules.LogPosition, mark *mailrules.WholeWanted) (out landing, err error) {
	if r.finished != nil {
		out.finished = *r.finished
	}
	if r.Copy.Writing != nil {
		if out.begun, err = forms.Unfinished(r.Copy.Writing); err != nil {
			return out, k.failed(r.Session, "the copy of the list is not readable", err)
		}
	}
	finished, begun := out.finished, out.begun
	out.lost = begun != nil && Why(r.Copy.Writing.Why) == Lost
	if recovered == nil && out.lost && begun.Entry.WriteID != finished.WriteID {
		recovered = &begun.Entry
	}
	switch {
	case above != nil:
	case begun != nil:
		above = &mailrules.LogPosition{LogID: begun.LogID, LogSeq: begun.Above}
	case mark != nil:
		above = &mark.Above
	}
	highest := r.highest()
	if finished.WriteID == "" && recovered == nil && highest == nil {
		out.nothing = true
		return out, nil
	}
	previous, through, _ := r.Log.Previous()
	out.LandingDecision, err = k.goesBack(ctx, c, r, mailrules.LandingFacts{
		LogID: r.Log.Name, RecordLogID: r.recordLog(), Finished: finished, Recovered: recovered, Before: r.before, Landing: highest,
		Fanout: r.fanout, Row: r.row, RowID: r.rowID, RowLogID: r.Row.LogID, Base: r.Base, Above: above, LogLast: r.Log.Info.State.LastSeq,
		PreviousRead: true, PreviousLogID: previous, Through: through,
	})
	return out, err
}

func (k *Keeper) rewrite(ctx context.Context, c *call, r *reading, recovered *mailrules.ListEntry, above *mailrules.LogPosition, mark *mailrules.WholeWanted) (bool, error) {
	d, err := k.landing(ctx, c, r, recovered, above, mark)
	if err != nil {
		return false, err
	}
	if d.nothing {
		next := r.Copy
		next.LogID, next.Writing, next.WholeWanted = r.Log.Name, nil, storedMark(r.Copy, r.Log.Name, mark)
		return true, k.copy(ctx, c, r, next)
	}
	finished, begun := d.finished, d.begun
	if d.Take != nil {
		return true, k.settleOn(ctx, c, r, d, mark)
	}
	entry := d.Writing.Entry
	from := r.Log.Name
	if entry.WriteID == finished.WriteID {
		from = finished.LogID
	}
	next, err := begin(d.Writing, forms.Again(r.bodies[entry.WriteID], entry, from), Lost, c.now)
	if err != nil {
		return false, k.failed(r.Session, "the list does not fit into the copy", err)
	}
	if d.lost && begun.Entry.WriteID == entry.WriteID && begun.LogID == d.Writing.LogID {
		next.Noted, next.TakenUp, next.Since = r.Copy.Writing.Noted, r.Copy.Writing.TakenUp, r.Copy.Writing.Since
	}
	stored := r.Copy
	stored.Writing, stored.WholeWanted = next, storedMark(r.Copy, r.Copy.LogID, mark)
	r.firstChecked = d.LogBehind == 0
	if err := k.copy(ctx, c, r, stored); err != nil {
		return false, err
	}
	if c.wrote {
		k.settings.Done(Repaired)
	}
	return false, nil
}

func (k *Keeper) goesBack(ctx context.Context, c *call, r *reading, facts mailrules.LandingFacts) (mailrules.LandingDecision, error) {
	d := mailrules.BeforeListRewrite(facts)
	if d.ReadFirst == nil {
		return d, nil
	}
	at, err := k.readAt(ctx, c, r, d.ReadFirst.LogSeq)
	if err != nil {
		return d, err
	}
	facts.AtFirst = &at.ListBaseRead
	if d = mailrules.BeforeListRewrite(facts); d.ReadFirst != nil {
		return d, &TryAgain{Why: "the log's leader finds nothing at the first number of the handover"}
	}
	return d, nil
}

func (d landing) takesBegun() bool { return d.begun != nil && d.begun.Entry.WriteID == d.Take.WriteID }

func (d landing) ours(writing *stores.WritingList) bool {
	return d.takesBegun() && Why(writing.Why) == Change
}

func (k *Keeper) settleOn(ctx context.Context, c *call, r *reading, d landing, mark *mailrules.WholeWanted) error {
	taken := *d.Take
	if !d.takesBegun() && (r.finished == nil || r.finished.WriteID != taken.WriteID) {
		k.settings.Found(ListForeign, r.Session)
	}
	r.Mark = mark
	mark, gap := r.onto(taken, d.ours(r.Copy.Writing), d.Gap, c.now)
	return k.adopt(ctx, c, r, taken, mark, gap)
}

func (r *reading) onto(taken mailrules.ListEntry, program, landedAgain bool, now int64) (*mailrules.WholeWanted, *mailrules.Gap) {
	mark, gap := r.after(taken, program)
	if gap == nil {
		gap = r.owes
	}
	if gap == nil && landedAgain {
		gap = r.lost(mailrules.LostGapStart(now, nil))
	}
	return mark, gap
}

func (r *reading) highest() *mailrules.ListEntry {
	if r.met {
		return r.landing
	}
	out := r.newest
	for _, at := range []*found{r.atFinished, r.atRow} {
		if at != nil && at.Entry != nil && (out == nil || at.Entry.Number > out.Number) {
			out = at.Entry
		}
	}
	return out
}

func (r *reading) recordLog() string {
	if !stands(r.RecordAt) {
		return ""
	}
	return r.Record.LogID
}
