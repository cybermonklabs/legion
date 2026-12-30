package lists

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/forms"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// call is what one Settle or Write keeps through all its readings.
type call struct {
	store  *stores.Store
	ask    Ask
	now    int64
	holder bool
	// gap is the one that this call has noted. What it finds later joins it, so that one call tells one gap.
	gap *mailrules.Gap
}

// reading is one look at all that speaks of a session's list.
type reading struct {
	State

	// counts says that the copy is of the present records, or that no list stands where there is no copy.
	counts   bool
	finished *mailrules.ListEntry
	before   *mailrules.ListEntry
	fanout   mailrules.LogPosition
	row      mailrules.LogPosition
	rowID    string
	duty     *dutyFacts

	atFinished *found
	atRow      *found
	// newest is the last entry on the session's subject, once somebody has read it.
	newest *mailrules.ListEntry
	// landing is what a refused sending has met, or nil where it has met nothing. met says that one was refused.
	landing *mailrules.ListEntry
	met     bool
	bodies  map[string]listentry.List
	owes    *mailrules.Gap
}

// found is what stands at one number of the log.
type found struct {
	mailrules.ListBaseRead
	storedAt time.Time
}

func stands(at stores.Record) bool { return at.Value.Data != nil }

// read takes fan-out's place before its row: a row that is read later then speaks for the place too. The identities come
// last. No number read before them can be above the log's end, and no name in the record can be newer than they are.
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
	r.Place, r.Row, r.RowStands, r.FanoutID = value, rowValue, row.Value.Data != nil, row.Info.ID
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
	return r, k.derive(c, r)
}

func (k *Keeper) identified(ctx context.Context, c *call, r *reading) (err error) {
	if r.Log, err = c.store.ReadLogIdentity(ctx); err != nil {
		return k.failed(r.Session, "the log's identity was not read", err)
	}
	if r.Mailboxes, err = c.store.ReadMailboxIdentity(ctx); err != nil {
		return k.failed(r.Session, "the mailboxes' identity was not read", err)
	}
	return nil
}

// derive puts the stored values of a reading into the form of the rules. It runs again after each write of the copy.
func (k *Keeper) derive(c *call, r *reading) error {
	r.counts = stands(r.CopyAt) && r.Copy.RecordsID == r.CopyAt.StoreID
	r.fanout = forms.Place(r.Place)
	r.row, r.rowID = forms.Row(r.Row)
	if r.bodies == nil {
		r.bodies = make(map[string]listentry.List)
	}
	var err error
	if r.finished, err = r.kept(c, r.Copy.Newest); err != nil {
		return k.failed(r.Session, "the copy of the list is not readable", err)
	}
	if r.before, err = r.kept(c, r.Copy.Before); err != nil {
		return k.failed(r.Session, "the copy of the list is not readable", err)
	}
	if w := r.Copy.Writing; w != nil {
		if r.bodies[w.Write], err = listentry.DecodeList(w.List); err != nil {
			return k.failed(r.Session, "the copy of the list is not readable", err)
		}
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
	r.know(c, entry, list)
	return entry, nil
}

// know keeps the text of an entry, and says whether the entry is from before the session's newest move.
func (r *reading) know(c *call, entry *mailrules.ListEntry, list listentry.List) {
	entry.BeforeMove = entry.BeforeMove || c.ask.Move != 0 && (list.CameBy == nil || *list.CameBy < c.ask.Move)
	r.bodies[entry.WriteID] = list
}

func (r *reading) names(entry *mailrules.ListEntry) bool {
	return entry != nil && r.row == mailrules.LogPosition{LogID: entry.LogID, LogSeq: entry.Number} && r.rowID == entry.WriteID
}

// byRow is the entry that fan-out's row names, if it stands.
func (r *reading) byRow() *mailrules.ListEntry {
	if r.names(r.finished) {
		return r.finished
	}
	if r.atRow != nil && r.names(r.atRow.Entry) {
		return r.atRow.Entry
	}
	return nil
}

// readAt reads one number of the log at its leader. A number above the log's last one was lost with the log's end, so
// nothing can stand there now. Between the first and the last one an empty answer can also be a block that the leader
// can't read, so it counts only after ten minutes.
func (k *Keeper) readAt(ctx context.Context, c *call, r *reading, seq uint64) (*found, error) {
	got, err := c.store.ReadLog(ctx, seq)
	if got.Info.ID != "" && got.Info.ID != r.Log.Info.ID {
		return nil, k.failed(r.Session, "the log has another identity", bus.ErrStreamIdentityChanged)
	}
	at := &found{ListBaseRead: mailrules.ListBaseRead{LogID: r.Log.Name, Number: seq, First: got.Info.State.FirstSeq, Leader: true}}
	inside := seq >= got.Info.State.FirstSeq && seq <= got.Info.State.LastSeq
	if inside || err == nil {
		at.NothingForTenMinutes = k.missing.looked(mailrules.LogPosition{LogID: r.Log.Name, LogSeq: seq}, err)
	}
	switch {
	case err == nil && got.Value.Subject != native.SessionListPrefix+r.Session:
		at.OtherSubject = true
	case err == nil:
		entry, landed, err := forms.Landed(got.Value, r.Log.Name)
		if err != nil {
			return nil, k.failed(r.Session, "an entry of the log is not readable", err)
		}
		r.know(c, entry, landed.List)
		at.SessionMatches, at.Entry, at.storedAt = true, entry, got.Value.StoredAt
	case !errors.Is(err, bus.ErrNoMessage):
		return nil, k.failed(r.Session, "a number of the log was not read", err)
	case seq > got.Info.State.LastSeq:
		at.NothingForTenMinutes = true
	}
	return at, nil
}

// placedEverywhere asks whether each slice of fan-out has a place in this log. Once true for a log and a bucket of
// fan-out it stays true for them, so the answer is no older than a new question.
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
