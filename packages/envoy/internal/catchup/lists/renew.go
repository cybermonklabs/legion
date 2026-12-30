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

// Attendance is when a session was last heard, and whether it counts as present.
type Attendance struct {
	Present bool
	Last    time.Time
}

// Renew writes the session's list once more if it is due, and lets its record and its replaced names live as long. It
// reports whether it has written the list. An end is not renewed, and a handover is part 7's.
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
	if !mailrules.RenewList(facts) {
		return false, nil
	}
	state, err := k.Settle(ctx, store, session, Ask{})
	if err != nil {
		return false, err
	}
	if state.Newest == nil || state.Newest.Kind != "list" {
		return false, nil
	}
	if state, err = k.Write(ctx, store, state, Next{List: state.NewestList, Kind: "list", Why: Renewal}); err != nil {
		return false, &TryAgain{Why: "the list was not renewed", Err: err}
	}
	k.settings.Done(Renewed)
	return true, k.keep(ctx, store, state)
}

// mark says whether the session's agent is suspended, in the words of the rules. A mark that cannot be read counts
// like one that stands: a list that is renewed for nothing harms nobody.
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

// keep writes the record and the replaced names once more, each over the version that was read. A key that does not
// stand is not made, and one that somebody else has just written lives long enough already.
func (k *Keeper) keep(ctx context.Context, store *stores.Store, at State) error {
	replaced, _, err := store.ReadReplaced(ctx, at.Session)
	if err != nil {
		return k.failed(at.Session, "the names of the replaced sessions were not read", err)
	}
	c := &call{store: store}
	for _, key := range []stores.Record{at.RecordAt, replaced} {
		if !stands(key) {
			continue
		}
		if _, err := k.put(ctx, c, at.Session, key, key.Value.Data); err != nil && !errors.Is(err, ErrChanged) {
			return err
		}
	}
	return nil
}
