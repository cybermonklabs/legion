package lists

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/forms"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/listentry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	examineRounds = 3
	examineWithin = 2 * time.Second
)

// Examined is a session of which each part was read for itself. A part with an error was not read, and its fields are
// zero: Record and Next for RecordUnread, Newest and Mark for ListUnread, Mailboxes for MailboxesUnread, and for
// FanoutUnread the log and all that fan-out wrote.
//
// Newest and Mark are what the session's next question would go by. Where another part is unread they are as the copy
// has them.
type Examined struct {
	Reading
	RecordUnread    error
	ListUnread      error
	MailboxesUnread error
	FanoutUnread    error
	// Unchecked says that nobody can tell yet which list of the session counts, since a store is new. ListUnread is set
	// beside it.
	Unchecked bool
	// Next is Record as the session's next question would leave it before it reads any mail: it counts under the present
	// mailboxes, and has the gaps that are owed for what the stores have lost. A gap that Record lacks is not noted.
	Next stores.Session
	// LogBehind is how many messages the log still has to store before a lost list can go back.
	LogBehind uint64
}

func (e *Examined) unread() error {
	return errors.Join(e.RecordUnread, e.ListUnread, e.MailboxesUnread, e.FanoutUnread)
}

// Examine reads a session as Finished does, the record first and fan-out's row last, and goes on where a part cannot be
// read. A store that does not answer costs it two seconds. It writes nothing.
func (k *Keeper) Examine(ctx context.Context, store *stores.Store, session string) Examined {
	var out Examined
	for range examineRounds {
		if out = k.examine(ctx, store, session); !errors.Is(out.unread(), ErrChanged) {
			break
		}
	}
	return out
}

func (k *Keeper) examine(ctx context.Context, store *stores.Store, session string) (out Examined) {
	c := &call{store: store, now: k.settings.Clock.Now().UnixMilli()}
	r := &reading{State: State{Session: session}}
	within := func(read func(ctx context.Context)) {
		ctx, cancel := k.settings.Clock.WithTimeout(ctx, examineWithin)
		defer cancel()
		read(ctx)
	}
	within(func(ctx context.Context) { k.examineRecords(ctx, c, r, &out) })
	within(func(ctx context.Context) { out.Reading, out.FanoutUnread = k.readFanout(ctx, store, r) })
	var err error
	var both sync.WaitGroup
	both.Go(func() { within(func(ctx context.Context) { r.Log, err = store.ReadLogIdentity(ctx) }) })
	both.Go(func() {
		within(func(ctx context.Context) { r.Mailboxes, out.MailboxesUnread = store.ReadMailboxIdentity(ctx) })
	})
	both.Wait()
	if err != nil && out.FanoutUnread == nil {
		out.FanoutUnread = k.failed(session, "the log's identity was not read", err)
	}
	if out.MailboxesUnread != nil {
		out.MailboxesUnread = k.failed(session, "the mailboxes' identity was not read", out.MailboxesUnread)
	}
	if out.FanoutUnread != nil {
		out.Reading = Reading{}
		r.Log, r.FanoutID, r.Place, r.Row, r.RowStands = stores.Identity{}, "", native.FanoutPlace{}, native.FanoutRow{}, false
	}
	within(func(ctx context.Context) { k.foresees(ctx, c, r, &out) })
	if out.ListUnread != nil {
		r.Newest, r.NewestList, r.Mark = nil, listentry.List{}, nil
	}
	out.State = r.State
	return out
}

func (k *Keeper) examineRecords(ctx context.Context, c *call, r *reading, out *Examined) {
	var err error
	if r.RecordAt, r.Record, err = c.store.ReadSession(ctx, r.Session); err != nil {
		out.RecordUnread = k.failed(r.Session, "the session's record was not read", err)
		r.RecordAt, r.Record = stores.Record{}, stores.Session{}
	}
	if r.CopyAt, r.Copy, err = c.store.ReadListCopy(ctx, r.Session); err != nil {
		out.ListUnread = k.failed(r.Session, "the copy of the list was not read", err)
		r.CopyAt, r.Copy = stores.Record{}, stores.ListCopy{}
		return
	}
	if out.RecordUnread == nil && r.CopyAt.StoreID != r.RecordAt.StoreID {
		out.ListUnread = fmt.Errorf("%w: a store has another identity", ErrChanged)
		return
	}
	out.ListUnread = k.derive(c, r)
}

func (k *Keeper) foresees(ctx context.Context, c *call, r *reading, out *Examined) {
	out.Next = r.Record
	if out.unread() != nil {
		k.foreseesByTheCopy(ctx, c, r, out)
		return
	}
	if err := k.derive(c, r); err != nil {
		out.ListUnread = err
		return
	}
	if stands(r.RecordAt) && !r.stated() {
		next, _, err := k.present(c, r, r.begun())
		if out.takes(next, err); err != nil {
			k.foreseesByTheCopy(ctx, c, r, out)
			return
		}
	}
	record := r.Record
	r.Record = out.Next
	gap, err := k.foreseesList(ctx, c, r, out)
	r.Record = record
	if err != nil {
		out.ListUnread, out.Unchecked = err, !r.counts && Unchecked(err)
		return
	}
	if gap != nil {
		next := out.Next
		if !stands(r.RecordAt) {
			next = r.begun()
		}
		next, _, err := k.withGap(r, next, *gap)
		out.takes(next, err)
	}
}

func (k *Keeper) foreseesByTheCopy(ctx context.Context, c *call, r *reading, out *Examined) {
	switch {
	case out.ListUnread != nil:
	case stands(r.CopyAt) && !r.counts:
		out.Unchecked, out.ListUnread = true, ErrBackup
	case stands(r.CopyAt):
	case out.FanoutUnread != nil:
		out.ListUnread = out.FanoutUnread
	default:
		at := r.State
		at.RecordAt.StoreID = r.CopyAt.StoreID
		out.ListUnread = k.WithoutCopy(ctx, c.store, at, r.Session)
		out.Unchecked = Unchecked(out.ListUnread)
	}
}

func (k *Keeper) foreseesList(ctx context.Context, c *call, r *reading, out *Examined) (*mailrules.Gap, error) {
	if w := r.Copy.Writing; r.counts && w != nil {
		switch {
		case w.LogID != r.Log.Name:
			if err := k.readsLanding(ctx, c, r); err != nil {
				return nil, err
			}
			return k.foreseesLanding(ctx, c, r, out, nil, nil)
		case Why(w.Why) == Lost:
			send, err := k.maySend(c, r, false)
			if err != nil {
				return nil, err
			}
			out.LogBehind = send.LogBehind
			if w.Noted {
				return nil, nil
			}
			return r.lossOwed(nil, c.now), nil
		case Why(w.Why) != Renewal:
			return nil, nil
		}
	}
	facts, err := k.facts(ctx, c, r)
	if err != nil {
		return nil, err
	}
	d, err := k.judge(ctx, c, r, &facts)
	if err != nil {
		return nil, err
	}
	r.notedListLost, r.notedListAgain = d.NotedListLost, d.NotedListAgain
	r.goesBy(d.Entry)
	r.Mark = d.WholeWanted
	if d.Gap {
		r.owes = r.lost(d.GapSince, d.OpenStart)
	}
	if d.Status != "repair" {
		return r.owes, nil
	}
	stood, foreign, err := k.stood(ctx, c, r, *d.Entry)
	if err != nil {
		return nil, err
	}
	if stood && !(d.Alarm && foreign) && time.UnixMilli(c.now).Sub(r.atFinished.storedAt) < passedOverFor {
		if answer := mailrules.ClassifyListBase(baseFacts(facts)); answer.Gap {
			return r.lost(answer.GapSince, answer.OpenStart), nil
		}
		return nil, nil
	}
	return k.foreseesLanding(ctx, c, r, out, r.recovers(d.Entry), &d.Above)
}

func (k *Keeper) foreseesLanding(ctx context.Context, c *call, r *reading, out *Examined, recovered *mailrules.ListEntry, above *mailrules.LogPosition) (*mailrules.Gap, error) {
	d, err := k.landing(ctx, c, r, recovered, above, r.Mark)
	if err != nil {
		return nil, err
	}
	var gap *mailrules.Gap
	switch {
	case d.nothing:
		r.goesBy(nil)
	case d.Take != nil:
		r.Mark, gap = r.onto(*d.Take, d.ours(r.Copy.Writing), d.Gap, c.now)
		r.goesBy(d.Take)
	default:
		gap, out.LogBehind = r.lossOwed(r.owes, c.now), d.LogBehind
		r.Mark = forms.Mark(storedMark(r.Copy, r.Copy.LogID, r.Mark), r.Copy.LogID)
		if again := d.Writing.Entry; d.LogBehind == 0 && (r.Newest == nil || r.Newest.WriteID != again.WriteID) {
			r.goesBy(&again)
		}
	}
	if d.LogBehind == 0 {
		r.Mark = forms.Mark(storedMark(r.Copy, r.Log.Name, r.Mark), r.Log.Name)
	}
	return gap, nil
}

func (r *reading) goesBy(entry *mailrules.ListEntry) {
	r.Newest, r.NewestList = entry, listentry.List{}
	if entry != nil {
		r.NewestList = r.bodies[entry.WriteID]
	}
}

func (e *Examined) takes(next stores.Session, err error) {
	if err != nil {
		e.RecordUnread, next = err, stores.Session{}
	}
	e.Next = next
}

// Unchecked says that err is no failed read: nobody can tell yet which list of a session counts, since a store is new.
func Unchecked(err error) bool {
	var again *TryAgain
	return errors.Is(err, ErrBackup) || errors.As(err, &again) && again.Err == nil
}

// Present is the record of at as its next Cut without an edit would write it. It writes nothing.
func (k *Keeper) Present(at State) (stores.Session, error) {
	r := &reading{State: at}
	next, _, err := k.counting(&call{now: k.settings.Clock.Now().UnixMilli()}, r, r.begun())
	return next, err
}
