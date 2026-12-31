package lists

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// ErrBackup says that the copy of a list can be from a backup. Only Settle finds out.
var ErrBackup = errors.New("lists: the copy of the list can be from a backup")

// Reading is a session as its last finished entry has it. Behind is fan-out's mark for the session, nil without one.
// PlaceAt and BehindAt are when fan-out last wrote its place and that mark.
type Reading struct {
	State
	Behind   *native.FanoutBehind
	PlaceAt  time.Time
	BehindAt time.Time
}

// Finished reads the record before the copy, and fan-out's place, mark and row after both. It puts nothing right. It
// takes the identities of beside, a settled state of this call, or reads them after all others where beside is nil. It
// gives ErrChanged where the identity of the mailboxes in the record shows that beside is too old. Else it fails only
// where a fact cannot be read, the copy is from a backup, or WithoutCopy does not know yet that a session without a copy
// has no list.
//
// A sign-in over a handover writes the gap into the record before the list. So a list that was read too early shows at the
// write on this record, which then has another version.
//
// A copy that names an earlier log is no failure. Its numbers count under Newest.LogID, and not under Log.
func (k *Keeper) Finished(ctx context.Context, store *stores.Store, session string, beside *State) (Reading, error) {
	c := &call{store: store}
	r := &reading{State: State{Session: session}}
	var err error
	if r.RecordAt, r.Record, err = store.ReadSession(ctx, session); err != nil {
		return Reading{}, k.failed(session, "the session's record was not read", err)
	}
	if r.CopyAt, r.Copy, err = store.ReadListCopy(ctx, session); err != nil {
		return Reading{}, k.failed(session, "the copy of the list was not read", err)
	}
	fanout, err := k.readFanout(ctx, store, r)
	if err != nil {
		return Reading{}, err
	}
	if r.CopyAt.StoreID != r.RecordAt.StoreID {
		return Reading{}, fmt.Errorf("%w: a store has another identity", ErrChanged)
	}
	if beside == nil {
		err = k.identified(ctx, c, r)
	} else {
		err = k.standsBeside(ctx, c, r, *beside)
	}
	if err != nil {
		return Reading{}, err
	}
	if err := k.fromCopy(ctx, c, r); err != nil {
		return Reading{}, err
	}
	fanout.State = r.State
	return fanout, nil
}

func (k *Keeper) readFanout(ctx context.Context, store *stores.Store, r *reading) (Reading, error) {
	place, value, err := store.ReadFanoutPlace(ctx, topology.FanoutSliceOf(r.Session))
	if err != nil {
		return Reading{}, k.failed(r.Session, "fan-out's place was not read", err)
	}
	at, mark, err := store.ReadFanoutBehind(ctx, r.Session)
	if err != nil {
		return Reading{}, k.failed(r.Session, "fan-out's mark was not read", err)
	}
	row, rowValue, err := store.ReadFanoutRow(ctx, r.Session)
	if err != nil {
		return Reading{}, k.failed(r.Session, "fan-out's row was not read", err)
	}
	if place.Info.ID != row.Info.ID || at.Info.ID != row.Info.ID {
		return Reading{}, fmt.Errorf("%w: a store has another identity", ErrChanged)
	}
	r.Place, r.Row, r.RowStands, r.FanoutID = value, rowValue, row.Value.Data != nil, row.Info.ID
	out := Reading{PlaceAt: place.Value.StoredAt}
	if at.Value.Data != nil {
		out.Behind, out.BehindAt = &mark, at.Value.StoredAt
	}
	return out, nil
}

// Copied is a session by its copy alone, in the stores of beside. It is for one that only stands on the way of another
// session's mail. It fails as Finished does.
func (k *Keeper) Copied(ctx context.Context, store *stores.Store, session string, beside State) (State, error) {
	r := &reading{State: State{Session: session, Log: beside.Log, Mailboxes: beside.Mailboxes, RecordAt: stores.Record{StoreID: beside.RecordAt.StoreID}}}
	var err error
	if r.CopyAt, r.Copy, err = store.ReadListCopy(ctx, session); err != nil {
		return State{}, k.failed(session, "the copy of the list was not read", err)
	}
	if r.CopyAt.StoreID != beside.RecordAt.StoreID {
		return State{}, fmt.Errorf("%w: the records have another identity", ErrChanged)
	}
	if err := k.fromCopy(ctx, &call{store: store}, r); err != nil {
		return State{}, err
	}
	return r.State, nil
}

func (k *Keeper) standsBeside(ctx context.Context, c *call, r *reading, beside State) error {
	if r.FanoutID != beside.FanoutID || r.RecordAt.StoreID != beside.RecordAt.StoreID {
		return fmt.Errorf("%w: a store has another identity", ErrChanged)
	}
	r.Log, r.Mailboxes = beside.Log, beside.Mailboxes
	if !stands(r.RecordAt) || r.Record.MailboxID == beside.Mailboxes.Name {
		return nil
	}
	now, err := c.store.ReadMailboxIdentity(ctx)
	if err != nil {
		return k.failed(r.Session, "the mailboxes' identity was not read", err)
	}
	if now.Name != beside.Mailboxes.Name {
		return fmt.Errorf("%w: the mailboxes have another identity", ErrChanged)
	}
	return nil
}

func (k *Keeper) fromCopy(ctx context.Context, c *call, r *reading) error {
	if !stands(r.CopyAt) {
		if err := k.WithoutCopy(ctx, c.store, r.State, r.Session); err != nil {
			return err
		}
	} else if r.Copy.RecordsID != r.CopyAt.StoreID {
		return &TryAgain{Why: "the session's list is not known since the records are new", Err: ErrBackup}
	}
	return k.derive(c, r)
}

// Cut is Note for a record that may still name an older identity of the mailboxes. Between first and then it cuts the
// numbers of the old identity and notes that loss. A record of the present identity it leaves as first and then make it.
//
// All three are one write, and either edit may be nil.
func (k *Keeper) Cut(ctx context.Context, store *stores.Store, at State, first, then func(*stores.Session) error) (State, error) {
	c := &call{store: store, ask: at.ask, now: k.settings.Clock.Now().UnixMilli(), gap: at.Gap}
	r := &reading{State: at}
	next := r.begun()
	if first != nil {
		if err := first(&next); err != nil {
			return State{}, k.failed(r.Session, "the session's record was not changed", err)
		}
	}
	gap := c.gap
	if next.MailboxID != r.Mailboxes.Name {
		var err error
		if next, gap, err = k.present(c, r, next); err != nil {
			return State{}, err
		}
	}
	if then != nil {
		if err := then(&next); err != nil {
			return State{}, k.failed(r.Session, "the session's record was not changed", err)
		}
	}
	if err := k.record(ctx, c, r, next, false); err != nil {
		return State{}, err
	}
	r.Gap, r.Wrote = gap, c.wrote
	return r.State, nil
}
