package lists

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/catchup/forms"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
)

// Names are the sessions that one session has replaced, as one reading or write has them.
type Names struct {
	mailrules.Names
	stored stores.Replaced
	at     stores.Record
}

// WrittenAt is when the server stored the value that Keeper.Names has read.
func (n Names) WrittenAt() time.Time { return n.at.Value.StoredAt }

// Names reads the sessions that session has replaced.
func (k *Keeper) Names(ctx context.Context, store *stores.Store, session string) (Names, error) {
	at, held, err := store.ReadReplaced(ctx, session)
	if err != nil {
		return Names{}, k.failed(session, "the names of the replaced sessions were not read", err)
	}
	return Names{Names: forms.Names(held), stored: held, at: at}, nil
}

// PutNames writes next over held, the names of session, and returns them as they stand then. ErrChanged says that
// another writer was first.
func (k *Keeper) PutNames(ctx context.Context, store *stores.Store, session string, held Names, next mailrules.Names) (Names, error) {
	stored := forms.StoredNames(held.stored, next)
	body, err := stores.EncodeReplaced(stored)
	if err != nil {
		return held, k.failed(session, "the names of the replaced sessions were not written", err)
	}
	at, err := k.put(ctx, &call{store: store}, session, held.at, body)
	if err != nil {
		return held, err
	}
	return Names{Names: next, stored: stored, at: at}, nil
}

// NoteLed notes by mailrules.NoteLed in held, the names of session, that the handovers of led lead to it. It returns the
// names as they stand then, and the sessions of led that have to stay in unfinished.
func (k *Keeper) NoteLed(ctx context.Context, store *stores.Store, session string, held Names, led []string) (next Names, waits []string, err error) {
	after, waits, changed := mailrules.NoteLed(session, held.Names, led, k.settings.Clock.Now().UnixMilli())
	if !changed {
		return held, waits, nil
	}
	next, err = k.PutNames(ctx, store, session, held, after)
	return next, waits, err
}

const nameRounds = 8

// NameAgain gives the name of a replaced session back to the session at the end of its way, whose names can be from a
// backup that is older than the handover. It changes nothing where the name stands or where nobody replaced the session.
// It fails while a list on the way is not compared yet. It fails too while the names are closed for a handover that can
// still come, since that gives away the names alone and leaves the unfinished ones behind. Where it came, the next try
// leads to the session that took over. Names that stayed closed after a handover that never came are opened, also where
// the session at the end has no entry, since it takes its names along once it signs in. Where they have no room for all,
// they stay closed and the name waits in the unfinished ones of the record, since only the session's own call can tell
// what ends for those that are left out.
func (k *Keeper) NameAgain(ctx context.Context, store *stores.Store, session string) error {
	_, held, err := store.ReadListCopy(ctx, session)
	if err != nil {
		return k.failed(session, "the copy of the list was not read", err)
	}
	if held.Newest == nil {
		return nil
	}
	list, err := listentry.DecodeList(held.Newest.List)
	if err != nil {
		return k.failed(session, "the copy of the list is not readable", err)
	}
	if list.Handover == nil {
		return nil
	}
	from, err := k.Finished(ctx, store, session, nil)
	if err != nil {
		return err
	}
	_, end, err := k.Way(ctx, store, from.State)
	if err != nil || end.End == "" {
		return err
	}
	for range nameRounds {
		now := k.settings.Clock.Now().UnixMilli()
		names, err := k.Names(ctx, store, end.End)
		if err != nil {
			return err
		}
		_, waits, err := k.NoteLed(ctx, store, end.End, names, []string{session})
		if errors.Is(err, ErrChanged) {
			continue
		}
		if err != nil || len(waits) == 0 {
			return err
		}
		reader, err := k.Finished(ctx, store, end.End, nil)
		if err != nil {
			return err
		}
		if !mailrules.LeftClosed(names.Names, reader.Newest, names.WrittenAt().UnixMilli(), now) {
			return &TryAgain{Why: "the session that reads for the replaced one can be replaced itself at this moment"}
		}
		next, out, _ := mailrules.OpenNames(end.End, names.Names, slices.Concat(reader.Record.Unfinished, waits), nil, now)
		if len(out) == 0 {
			if _, err := k.PutNames(ctx, store, end.End, names, next); err != nil && !errors.Is(err, ErrChanged) {
				return err
			}
			continue
		}
		_, err = k.Note(ctx, store, reader.State, func(record *stores.Session) error {
			forms.PutUnfinished(record, waits)
			return nil
		})
		return err
	}
	return &TryAgain{Why: "the names of the replaced sessions change again and again", Err: ErrChanged}
}
