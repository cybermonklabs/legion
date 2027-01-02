package lists

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/forms"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/listentry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

type call struct {
	store  *stores.Store
	ask    Ask
	now    int64
	holder bool
	within []string
	gap    *mailrules.Gap
	took   bool
	wrote  bool
	hand   hand
}

type hand struct {
	store, write   string
	since, takenUp int64
}

type reading struct {
	State

	counts   bool
	finished *mailrules.ListEntry
	before   *mailrules.ListEntry
	fanout   mailrules.LogPosition
	row      mailrules.LogPosition
	rowID    string
	duty     *dutyFacts

	atFinished     *found
	atRow          *found
	newest         *mailrules.ListEntry
	landing        *mailrules.ListEntry
	met            bool
	firstChecked   bool
	ordered        bool
	bodies         map[string]listentry.List
	logged         map[numbered]int64
	owes           *mailrules.Gap
	notedListLost  uint64
	notedListAgain uint64
}

func (r *reading) hand() hand {
	w := r.Copy.Writing
	h := hand{store: r.CopyAt.StoreID, write: w.Write, since: w.Since}
	if w.TakenUp != nil {
		h.takenUp = *w.TakenUp
	}
	return h
}

func (c *call) holds(r *reading) bool { return r.Copy.Writing != nil && r.hand() == c.hand }

type numbered struct {
	write  string
	number uint64
}

type found struct {
	mailrules.ListBaseRead
	storedAt time.Time
}

func stands(at stores.Record) bool { return at.Value.Data != nil }

func (k *Keeper) read(ctx context.Context, c *call, session string) (*reading, error) {
	r := &reading{State: State{Session: session, Gap: c.gap, ask: c.ask}}
	place, value, err := c.store.ReadFanoutPlace(ctx, topology.FanoutSliceOf(session))
	if err != nil {
		return nil, k.failed(session, "fan-out's place was not read", err)
	}
	row, rowValue, err := c.store.ReadFanoutRow(ctx, session)
	if err != nil {
		return nil, k.failed(session, "fan-out's row was not read", err)
	}
	r.Place, r.Row, r.RowStands = value, rowValue, row.Value.Data != nil
	r.FanoutID, r.FanoutRecovery = row.Info.ID, stores.RecoveryOf(row.Info)
	if r.CopyAt, r.Copy, err = c.store.ReadListCopy(ctx, session); err != nil {
		return nil, k.failed(session, "the copy of the list was not read", err)
	}
	if r.RecordAt, r.Record, err = c.store.ReadSession(ctx, session); err != nil {
		return nil, k.failed(session, "the session's record was not read", err)
	}
	if err := k.identified(ctx, c, r); err != nil {
		return nil, err
	}
	if place.Info.ID != row.Info.ID || r.CopyAt.StoreID != r.RecordAt.StoreID {
		return nil, fmt.Errorf("%w: a store has another identity", ErrChanged)
	}
	r.recordMayBeNewer = r.RecordAt.Value.Seq > r.CopyAt.Value.Seq
	return r, k.derive(c, r)
}

func (k *Keeper) identified(ctx context.Context, c *call, r *reading) (err error) {
	if r.Mailboxes, err = c.store.ReadMailboxIdentity(ctx); err != nil {
		return k.failed(r.Session, "the mailboxes' identity was not read", err)
	}
	if r.Log, err = c.store.ReadLogIdentity(ctx); err != nil {
		return k.failed(r.Session, "the log's identity was not read", fromLog(err))
	}
	return nil
}

func (k *Keeper) derive(c *call, r *reading) error {
	r.counts = stands(r.CopyAt) && r.Copy.RecordsID == r.CopyAt.StoreID
	r.fanout = forms.Place(r.Place)
	r.row, r.rowID = forms.Row(r.Row)
	if r.bodies == nil {
		r.bodies, r.logged = make(map[string]listentry.List), make(map[numbered]int64)
	}
	var err error
	if r.finished, err = r.kept(c, r.Copy.Newest); err != nil {
		return k.failed(r.Session, "the copy of the list is not readable", err)
	}
	if r.before, err = r.kept(c, r.Copy.Before); err != nil {
		return k.failed(r.Session, "the copy of the list is not readable", err)
	}
	r.WritingList = listentry.List{}
	if w := r.Copy.Writing; w != nil {
		if r.WritingList, err = listentry.DecodeList(w.List); err != nil {
			return k.failed(r.Session, "the copy of the list is not readable", err)
		}
		r.bodies[w.Write] = r.WritingList
	}
	r.Mark = forms.Mark(r.Copy.WholeWanted, r.Copy.LogID)
	r.Newest, r.NewestList = r.finished, listentry.List{}
	if r.finished != nil {
		r.NewestList = r.bodies[r.finished.WriteID]
	}
	return nil
}

func (r *reading) kept(c *call, stored *stores.FinishedList) (*mailrules.ListEntry, error) {
	entry, err := forms.Finished(stored, r.Copy.LogID)
	if err != nil || entry == nil {
		return nil, err
	}
	list, err := listentry.DecodeList(stored.List)
	if err != nil {
		return nil, err
	}
	r.know(c, entry, list, stored.LoggedAt)
	return entry, nil
}

func (r *reading) know(c *call, entry *mailrules.ListEntry, list listentry.List, loggedAt int64) {
	entry.BeforeMove = entry.BeforeMove || c.ask.Move != 0 && (list.CameBy == nil || *list.CameBy < c.ask.Move)
	r.bodies[entry.WriteID] = list
	r.logged[numbered{entry.WriteID, entry.Number}] = loggedAt
}

func (r *reading) loggedAt(entry *mailrules.ListEntry, inLog time.Time) int64 {
	if copied, stands := r.logged[numbered{entry.WriteID, entry.Number}]; stands {
		return copied
	}
	return inLog.UnixMilli()
}

func (r *reading) names(entry *mailrules.ListEntry) bool {
	return entry != nil && r.row == mailrules.LogPosition{LogID: entry.LogID, LogSeq: entry.Number} && r.rowID == entry.WriteID
}

func (r *reading) rowNumber() uint64 {
	if r.row.LogID != r.Log.Name {
		return 0
	}
	return r.row.LogSeq
}

func (r *reading) byRow() *mailrules.ListEntry {
	if r.rowNumber() == 0 {
		return nil
	}
	if r.names(r.finished) {
		return r.finished
	}
	if r.atRow != nil && r.names(r.atRow.Entry) {
		return r.atRow.Entry
	}
	return nil
}

func (k *Keeper) readAt(ctx context.Context, c *call, r *reading, seq uint64) (*found, error) {
	got, err := c.store.ReadLog(ctx, seq)
	if got.Info.ID != "" && got.Info.ID != r.Log.Info.ID {
		return nil, k.failed(r.Session, "the log has another identity", bus.ErrStreamIdentityChanged)
	}
	foreign := got.Value.Subject != native.SessionListPrefix+r.Session
	if foreign && errors.Is(err, bus.ErrBrokenHeader) {
		err = nil
	}
	at := &found{ListBaseRead: mailrules.ListBaseRead{LogID: r.Log.Name, Number: seq, First: got.Info.State.FirstSeq, Leader: true}}
	inside := seq >= got.Info.State.FirstSeq && seq <= got.Info.State.LastSeq
	if inside || err == nil {
		at.NothingForTenMinutes = k.missing.looked(mailrules.LogPosition{LogID: r.Log.Name, LogSeq: seq}, err)
	}
	switch {
	case err == nil && foreign:
		at.OtherSubject = true
	case err == nil:
		entry, landed, err := forms.Landed(got.Value, r.Log.Name)
		if err != nil {
			return nil, k.failed(r.Session, "an entry of the log is not readable", err)
		}
		r.know(c, entry, landed.List, r.loggedAt(entry, got.Value.StoredAt))
		at.SessionMatches, at.Entry, at.storedAt = true, entry, got.Value.StoredAt
	case !errors.Is(err, bus.ErrNoMessage):
		return nil, k.failed(r.Session, "a number of the log was not read", fromLog(err))
	case seq > got.Info.State.LastSeq:
		at.NothingForTenMinutes = true
	}
	return at, nil
}

func (k *Keeper) placedEverywhere(ctx context.Context, c *call, r *reading) (bool, error) {
	pair := [2]string{r.Log.Name, r.FanoutID}
	k.mu.Lock()
	known := k.placed == pair
	k.mu.Unlock()
	if known {
		return true, nil
	}
	for slice := range native.FanoutSlices {
		at, place, err := c.store.ReadFanoutPlace(ctx, slice)
		if err != nil {
			return false, k.failed(r.Session, "fan-out's places were not read", err)
		}
		if at.Info.ID != r.FanoutID || place.LogID != r.Log.Name {
			return false, nil
		}
	}
	k.mu.Lock()
	k.placed = pair
	k.mu.Unlock()
	return true, nil
}
