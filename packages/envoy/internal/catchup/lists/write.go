package lists

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/catchup/forms"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
)

const (
	storeTimeout = 3 * time.Second
	// sendRounds bounds how often one call sends. After a refusal it sends again only for what it found in the log.
	sendRounds = 4
)

// writeTimeout leaves half of the time for the reading that a write without an answer needs.
func writeTimeout(ctx context.Context) time.Duration {
	deadline, bounded := ctx.Deadline()
	if !bounded {
		return storeTimeout
	}
	return min(storeTimeout, time.Until(deadline)/2)
}

// Write brings next into the copy as an entry that is being written, then into the log, and then into the copy as the
// newest one. A stop between two of these leaves an entry that whoever meets it finishes.
func (k *Keeper) Write(ctx context.Context, store *stores.Store, at State, next Next) (State, error) {
	c := &call{store: store, ask: at.ask, now: k.settings.Clock.Now().UnixMilli(), gap: at.Gap}
	r := &reading{State: at}
	if err := k.derive(c, r); err != nil {
		return State{}, err
	}
	if r.Copy.Writing != nil {
		return State{}, &TryAgain{Why: "the list is being written"}
	}
	if err := k.tell(ctx, c, r, nil, nil); err != nil {
		return State{}, err
	}
	r.Base = next.Base
	id := newID()
	facts := mailrules.NewListWriteFacts{
		Before: r.before, LastCount: r.Copy.LastCount, LogID: r.Log.Name, WriteID: id, Kind: next.Kind, Renewal: next.Why == Renewal,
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
	err = k.finish(ctx, c, r, false)
	if errors.Is(err, ErrChanged) {
		// Somebody can have taken the entry up and finished it. Then this call has stored it all the same.
		if r, err = k.read(ctx, c, r.Session); err == nil && r.Copy.Writing != nil && r.Copy.Writing.Write == id {
			err = &TryAgain{Why: "somebody else finishes the list"}
		}
	}
	if err != nil {
		return State{}, err
	}
	if r.finished == nil || r.finished.WriteID != id {
		return State{}, ErrChanged
	}
	out := r.State
	out.ask, out.Gap = at.ask, c.gap
	out.NoList = mailrules.ClassifyListBase(mailrules.ListBaseFacts{LogID: r.Log.Name, Finished: r.finished, WholeWanted: r.Mark}).Status == "no_list"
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

// inLog is the finished entry if its number counts in the present log.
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

// copy writes next over the copy that was read, and goes on by it.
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
	r.CopyAt, r.Copy = at, next
	if wanted && k.settings.Wanted != nil {
		k.settings.Wanted(r.Session)
	}
	return k.derive(c, r)
}

// storedMark is mark in the form of a copy whose numbers count under logID. A number of another log means nothing
// there, and then the whole list is wanted whatever number a program names.
func storedMark(old stores.ListCopy, logID string, mark *mailrules.WholeWanted) *stores.WholeWanted {
	if mark != nil && mark.Above.LogID != "" && mark.Above.LogID != logID {
		mark = &mailrules.WholeWanted{Every: true, Since: mark.Since}
	}
	return forms.StoredMark(old.WholeWanted, mark)
}

func sameMark(a, b *mailrules.WholeWanted) bool {
	return a == b || a != nil && b != nil && *a == *b
}

// finish brings the entry that the copy says is being written into the log, and then its number into the copy. again
// says that somebody else has begun it, so that an earlier sending can have landed, or can still land.
func (k *Keeper) finish(ctx context.Context, c *call, r *reading, again bool) error {
	if again {
		if err := k.takeUp(ctx, c, r); err != nil {
			return err
		}
	}
	for range sendRounds {
		if err := k.noteLoss(ctx, c, r); err != nil {
			return err
		}
		if done, err := k.send(ctx, c, r, again); err != nil || done {
			return err
		}
	}
	return &TryAgain{Why: "the log refuses the list again and again"}
}

// takeUp says in the copy that this replica goes on with the entry, so that nobody else does. An entry that waits for
// the log to grow back is left alone.
func (k *Keeper) takeUp(ctx context.Context, c *call, r *reading) error {
	if err := k.noteLoss(ctx, c, r); err != nil {
		return err
	}
	send, err := k.sending(c, r, true)
	if err != nil {
		return err
	}
	next, writing := r.Copy, *r.Copy.Writing
	writing.TakenUp, writing.Above = &c.now, send.Write.Above
	next.Writing = &writing
	return k.copy(ctx, c, r, next)
}

// noteLoss tells the loss of a list that goes back, and opens the mailboxes behind it again, before the log gets it.
// The word in the copy stands for both, so a stop between the two writes tells the loss twice and never hides it.
func (k *Keeper) noteLoss(ctx context.Context, c *call, r *reading) error {
	if Why(r.Copy.Writing.Why) != Lost || r.Copy.Writing.Noted {
		return nil
	}
	gap := r.owes
	if gap == nil && (r.Copy.LogID == r.Log.Name || !stands(r.RecordAt)) {
		// Under a new identity of the log the record got its gap in the write that gave it the new name.
		gap = r.lost(mailrules.LostGapStart(c.now, nil))
	}
	names, err := behind(ctx, c.store, r.Session)
	if err != nil {
		return k.failed(r.Session, "the names of the replaced sessions were not read", err)
	}
	if err := k.tell(ctx, c, r, gap, func(record *stores.Session) error {
		reopen(record, names)
		return nil
	}); err != nil {
		return err
	}
	r.owes = nil
	next, writing := r.Copy, *r.Copy.Writing
	writing.Noted = true
	next.Writing = &writing
	return k.copy(ctx, c, r, next)
}

// sending asks the rules whether the entry may go into the log now.
func (k *Keeper) sending(c *call, r *reading, takeover bool) (mailrules.ListSendDecision, error) {
	w := r.Copy.Writing
	attempt, err := forms.Unfinished(w)
	if err != nil {
		return mailrules.ListSendDecision{}, k.failed(r.Session, "the copy of the list is not readable", err)
	}
	since := w.Since
	if w.TakenUp != nil {
		since = max(since, *w.TakenUp)
	}
	send := mailrules.BeforeListSend(mailrules.ListSendFacts{
		Write: *attempt, LogID: r.Log.Name, LogLast: r.Log.Info.State.LastSeq, Finished: r.inLog(), Before: r.before,
		Fanout: r.fanout, Row: r.row, Base: r.Base, Above: r.markAbove(),
		Now: c.now, Since: since, Takeover: takeover, Lost: Why(w.Why) == Lost, GapNoted: w.Noted,
	})
	switch {
	case send.Recover:
		return send, ErrChanged
	case send.LogBehind != 0:
		k.settings.Found(NumberWentBack, r.Session)
		return send, &TryAgain{Why: "the log has not grown back to a number that somebody knows"}
	case !send.Send:
		return send, &TryAgain{Why: "the list is being written"}
	}
	return send, nil
}

// send sends the entry once. It reports false where the log holds something else and the copy now says what goes in
// instead.
func (k *Keeper) send(ctx context.Context, c *call, r *reading, again bool) (bool, error) {
	var err error
	if r.Log, err = c.store.ReadLogIdentity(ctx); err != nil {
		return false, k.failed(r.Session, "the log's identity was not read", err)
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
	// The store's own id is the condition here. The name of the log has fan-out's loss value behind it.
	got, err := c.store.WriteList(ctx, writeTimeout(ctx), r.Session, r.Log.Info.ID, attempt.After, forms.Entry(attempt, r.bodies[attempt.Entry.WriteID]), again)
	if err != nil {
		return false, k.failed(r.Session, "the log did not take the list", err)
	}
	return k.landed(ctx, c, r, attempt, got, again)
}

// landed goes by what stands in the log after a sending. Neither a refusal nor silence proves anything by itself.
func (k *Keeper) landed(ctx context.Context, c *call, r *reading, attempt mailrules.ListWrite, got stores.ListWrite, again bool) (_ bool, err error) {
	why := Why(r.Copy.Writing.Why)
	// The log ends no lower than an entry that it has just named. The next write from this state goes by that.
	last := &r.Log.Info.State.LastSeq
	*last = max(*last, got.Revision, got.Current.Value.Seq)
	if got.Operation == stores.Stored {
		found := attempt.Entry
		found.LogID, found.Number, found.Before, found.BeforeID = attempt.LogID, got.Revision, 0, ""
		r.know(c, &found, r.bodies[found.WriteID])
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
		return false, &TryAgain{Why: "the log is full", Err: got.WriteError}
	}
	if got.Attempt != stores.NotStored || got.Current.Value.Seq == attempt.After {
		return false, k.failed(r.Session, "nobody can say whether the log took the list", got.WriteError)
	}
	if r.landing, err = k.entry(c, r, got.Current); err != nil {
		return false, err
	}
	r.met = true
	return k.rewrite(ctx, c, r, nil, nil, r.Mark)
}

// after is what stays of the mark once entry is the newest one, and the gap that has to be noted before the mark goes.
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

// rewrite decides what goes into the log instead of what stands there. It reports true where the log holds the right
// entry already, and then the copy has it. Else the copy says that its list is being written again.
func (k *Keeper) rewrite(ctx context.Context, c *call, r *reading, recovered *mailrules.ListEntry, above *mailrules.LogPosition, mark *mailrules.WholeWanted) (bool, error) {
	var finished mailrules.ListEntry
	if r.finished != nil {
		finished = *r.finished
	}
	var begun *mailrules.ListWrite
	if r.Copy.Writing != nil {
		var err error
		if begun, err = forms.Unfinished(r.Copy.Writing); err != nil {
			return false, k.failed(r.Session, "the copy of the list is not readable", err)
		}
	}
	lost := begun != nil && Why(r.Copy.Writing.Why) == Lost
	if recovered == nil && lost && begun.Entry.WriteID != finished.WriteID {
		recovered = &begun.Entry
	}
	switch {
	case above != nil:
	case begun != nil:
		above = &mailrules.LogPosition{LogID: begun.LogID, LogSeq: begun.Above}
	case mark != nil:
		above = &mark.Above
	}
	landing := r.highest()
	if finished.WriteID == "" && recovered == nil && landing == nil {
		// Nothing was finished yet, so there is nothing to put back. The program sends its list again.
		next := r.Copy
		next.LogID, next.Writing, next.WholeWanted = r.Log.Name, nil, storedMark(r.Copy, r.Log.Name, mark)
		return true, k.copy(ctx, c, r, next)
	}
	previous, through, _ := r.Log.Previous()
	d := mailrules.BeforeListRewrite(mailrules.LandingFacts{
		LogID: r.Log.Name, RecordLogID: r.recordLog(), Finished: finished, Recovered: recovered, Before: r.before, Landing: landing,
		Fanout: r.fanout, Row: r.row, RowID: r.rowID, Base: r.Base, Above: above, LogLast: r.Log.Info.State.LastSeq,
		PreviousRead: true, PreviousLogID: previous, Through: through,
	})
	if taken := d.Take; taken != nil {
		return true, k.settleOn(ctx, c, r, *taken, d.Gap, begun, mark)
	}
	entry := d.Writing.Entry
	if entry.Kind == "handover" {
		return false, &TryAgain{Why: "the log lacks the session's handover"}
	}
	from := r.Log.Name
	if entry.WriteID == finished.WriteID {
		from = finished.LogID
	}
	next, err := begin(d.Writing, forms.Again(r.bodies[entry.WriteID], entry, from), Lost, c.now)
	if err != nil {
		return false, k.failed(r.Session, "the list does not fit into the copy", err)
	}
	if lost && begun.Entry.WriteID == entry.WriteID && begun.LogID == d.Writing.LogID {
		next.Noted, next.TakenUp, next.Since = r.Copy.Writing.Noted, r.Copy.Writing.TakenUp, r.Copy.Writing.Since
	}
	stored := r.Copy
	stored.Writing, stored.WholeWanted = next, storedMark(r.Copy, r.Copy.LogID, mark)
	k.settings.Done(Repaired)
	return false, k.copy(ctx, c, r, stored)
}

// settleOn takes an entry that the log holds instead of the one that was being written.
func (k *Keeper) settleOn(ctx context.Context, c *call, r *reading, taken mailrules.ListEntry, landedAgain bool, begun *mailrules.ListWrite, mark *mailrules.WholeWanted) error {
	ours := begun != nil && begun.Entry.WriteID == taken.WriteID
	if !ours && (r.finished == nil || r.finished.WriteID != taken.WriteID) {
		k.settings.Found(ListForeign, r.Session)
	}
	r.Mark = mark
	mark, gap := r.after(taken, ours && Why(r.Copy.Writing.Why) == Change)
	if gap == nil {
		gap = r.owes
	}
	if gap == nil && landedAgain {
		gap = r.lost(mailrules.LostGapStart(c.now, nil))
	}
	return k.adopt(ctx, c, r, taken, mark, gap)
}

// highest is the last entry on the session's subject as far as this reading knows it. The log refuses a write on any
// other, and then it names the right one.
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

// recordLog is the log that the record names. A session without a record has noted no loss.
func (r *reading) recordLog() string {
	if !stands(r.RecordAt) {
		return ""
	}
	return r.Record.LogID
}
