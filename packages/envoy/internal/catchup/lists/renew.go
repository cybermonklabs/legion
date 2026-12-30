package lists

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/catchup/forms"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/marks"
)

// Attendance is when a session was last heard, and whether it counts as present. Replaced says that a key with the names
// of the sessions that it replaced can stand. Where it is false, nobody reads that key.
type Attendance struct {
	Present  bool
	Last     time.Time
	Replaced bool
}

// Renew writes the session's list once more if it is due, and its record with it. It reports whether it has written the
// list. An end is not renewed, and neither is a handover.
//
// An entry that is being written is finished whatever its age, once its writer has had WriterHas. Until then the answer is
// ErrBeingWritten. The copy is as young as that entry, so by its age nobody would look at the list for 6 hours, and never
// again once the session has left.
//
// The names of the sessions that it replaced are written again once they are 6 hours old and older than the list, also
// where the list is not due: one that changes often is never due, and would outlive them.
//
// A mark that cannot be read counts as one that stands, since a list that is renewed for nothing harms nobody. Names
// that somebody else has just written live long enough already.
func (k *Keeper) Renew(ctx context.Context, store *stores.Store, session string, seen Attendance) (bool, error) {
	at, held, err := store.ReadListCopy(ctx, session)
	if err != nil {
		return false, k.failed(session, "the copy of the list was not read", err)
	}
	if held.Newest == nil {
		return false, nil
	}
	list, err := forms.Finished(held.Newest, held.LogID)
	if err != nil {
		return false, k.failed(session, "the copy of the list is not readable", err)
	}
	if list.Kind != "list" {
		return false, nil
	}
	facts := mailrules.RenewalFacts{
		Now: k.settings.Clock.Now().UnixMilli(), LastWritten: at.Value.StoredAt.UnixMilli(), Present: seen.Present,
		WholeWanted: forms.Mark(held.WholeWanted, held.LogID),
	}
	if !seen.Last.IsZero() {
		facts.LastPresent = seen.Last.UnixMilli()
	}
	if !seen.Present {
		if facts.Mark, err = k.mark(ctx, store, session, held.Newest); err != nil {
			return false, err
		}
	}
	due, written := mailrules.RenewList(facts), at.Value.StoredAt
	if due || held.Writing != nil {
		state, err := k.Settle(ctx, store, session, Ask{})
		if err != nil {
			return false, err
		}
		if state.Newest == nil || state.Newest.Kind != "list" {
			return false, nil
		}
		if state.Copy.Writing != nil {
			return false, ErrBeingWritten
		}
		if due {
			if _, err := k.Write(ctx, store, state, Next{List: state.NewestList, Kind: "list", Why: Renewal}); err != nil {
				return false, &TryAgain{Why: "the list was not renewed", Err: err}
			}
			k.settings.Done(Renewed)
		}
		written = k.settings.Clock.Now()
	}
	if !seen.Replaced {
		return due, nil
	}
	return due, k.keepReplaced(ctx, store, session, written)
}

func (k *Keeper) mark(ctx context.Context, store *stores.Store, session string, newest *stores.FinishedList) (string, error) {
	list, err := listentry.DecodeList(newest.List)
	if err != nil {
		return "", k.failed(session, "the copy of the list is not readable", err)
	}
	if list.Owner == "" {
		return "", nil
	}
	read, err := store.ReadMark(ctx, list.Owner, session)
	if err != nil {
		return "unknown", nil
	}
	switch standing, _ := read.Judge(k.settings.Owners); standing {
	case marks.Stands:
		return "standing", nil
	case marks.Unknown:
		return "unknown", nil
	}
	return "", nil
}

func (k *Keeper) keepReplaced(ctx context.Context, store *stores.Store, session string, list time.Time) error {
	at, _, err := store.ReadReplaced(ctx, session)
	if err != nil {
		return k.failed(session, "the names of the replaced sessions were not read", err)
	}
	age := mailrules.RenewalFacts{Now: k.settings.Clock.Now().UnixMilli(), LastWritten: at.Value.StoredAt.UnixMilli(), Present: true}
	if !stands(at) || !at.Value.StoredAt.Before(list) || !mailrules.RenewList(age) {
		return nil
	}
	if _, err := k.put(ctx, &call{store: store}, session, at, at.Value.Data); err != nil && !errors.Is(err, ErrChanged) {
		return err
	}
	return nil
}
