package lists

import (
	"cmp"
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/catchup/forms"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
)

// Attendance is when a session was last heard, and whether it counts as present.
type Attendance struct {
	Present bool
	Last    time.Time
}

// Seen tells the attendance of a session. One whose presence cannot be read counts as present.
type Seen func(ctx context.Context, session string) (Attendance, error)

// Renew writes the session's last entry once more if it is due, and its record with it. It says what it has written:
// Renewed is a list, HandedOver is a handover, NamesKept is only the names of the sessions that it replaced, and empty is
// nothing. An end is not renewed.
//
// The names of the sessions that it replaced are written again once a day, also where the entry is not due, is an end or
// cannot be renewed: they have to outlive it. They come first, since a store that gives no answer to the entry takes all
// the time that is left. replaced says that a key with these names can stand. Where it is false, nobody reads that key.
//
// A handover is due by the session that gets the mail: once a day while that one is there, or gone with a last entry that
// still stands. It ends by its age after that, or once its way leads nowhere. HandoverOld is found where one that has to
// stand was not renewed for two days.
//
// A presence that cannot be read counts as present, since an entry that is renewed for nothing harms nobody. Names
// that somebody else has just written live long enough already.
func (k *Keeper) Renew(ctx context.Context, store *stores.Store, session string, seen Seen, replaced bool) (Did, error) {
	at, held, unread := store.ReadListCopy(ctx, session)
	if unread == nil && held.Newest == nil {
		return "", nil
	}
	var kept Did
	var unkept error
	if replaced {
		kept, unkept = k.keepReplaced(ctx, store, session)
	}
	if unread != nil {
		return kept, errors.Join(k.failed(session, "the copy of the list was not read", unread), unkept)
	}
	did, err := k.renewEntry(ctx, store, session, at, held, seen)
	return cmp.Or(did, kept), errors.Join(err, unkept)
}

func (k *Keeper) renewEntry(ctx context.Context, store *stores.Store, session string, at stores.Record, held stores.ListCopy, seen Seen) (Did, error) {
	last, err := forms.Finished(held.Newest, held.LogID)
	if err != nil {
		return "", k.failed(session, "the copy of the list is not readable", err)
	}
	list, err := listentry.DecodeList(held.Newest.List)
	if err != nil {
		return "", k.failed(session, "the copy of the list is not readable", err)
	}
	next, renews, due := Next{Kind: last.Kind, Why: Renewal}, Renewed, false
	switch last.Kind {
	case "list":
		due = k.listIsDue(ctx, session, at, held, seen)
	case "handover":
		renews = HandedOver
		renewal, err := k.handoverIsDue(ctx, store, session, at, list, seen)
		if err != nil {
			return "", err
		}
		due, next.TopicsGone = renewal.Write, renewal.DropTopics
	}
	if !due {
		return "", nil
	}
	state, err := k.Settle(ctx, store, session, Ask{})
	if err != nil {
		return "", err
	}
	if state.Newest == nil || state.Newest.Kind != last.Kind {
		return "", nil
	}
	next.List = state.NewestList
	if _, err := k.Write(ctx, store, state, next); err != nil {
		return "", &TryAgain{Why: "the session's last entry was not renewed", Err: err}
	}
	k.settings.Done(renews)
	return renews, nil
}

func (k *Keeper) listIsDue(ctx context.Context, session string, at stores.Record, held stores.ListCopy, seen Seen) bool {
	here, err := seen(ctx, session)
	if err != nil {
		here = Attendance{Present: true}
	}
	facts := mailrules.RenewalFacts{
		Now: k.settings.Clock.Now().UnixMilli(), LastWritten: at.Value.StoredAt.UnixMilli(), Present: here.Present,
		WholeWanted: forms.Mark(held.WholeWanted, held.LogID),
	}
	if !here.Last.IsZero() {
		facts.LastPresent = here.Last.UnixMilli()
	}
	return mailrules.RenewList(facts)
}

func (k *Keeper) handoverIsDue(ctx context.Context, store *stores.Store, session string, at stores.Record, list listentry.List, seen Seen) (mailrules.HandoverRenewal, error) {
	facts := mailrules.HandoverRenewalFacts{
		Now: k.settings.Clock.Now().UnixMilli(), LastWritten: at.Value.StoredAt.UnixMilli(), Since: list.Handover.Since,
	}
	if !mailrules.IsDayOld(facts.Now, facts.LastWritten) {
		return mailrules.HandoverRenewal{}, nil
	}
	from, err := k.Finished(ctx, store, session, nil)
	if err != nil {
		return mailrules.HandoverRenewal{}, err
	}
	way, end, err := k.Way(ctx, store, from.State)
	if err != nil {
		return mailrules.HandoverRenewal{}, err
	}
	facts.Leads = end.End != ""
	if facts.Leads {
		here, err := seen(ctx, end.End)
		facts.Reader = mailrules.Whereabouts(mailrules.PresenceFacts{Live: here.Present, Unread: err != nil})
		facts.ReaderStands = way[len(way)-1].Number != 0
	}
	renewal := mailrules.RenewHandover(facts)
	if renewal.Old {
		k.settings.Found(HandoverOld, session)
	}
	return renewal, nil
}

func (k *Keeper) keepReplaced(ctx context.Context, store *stores.Store, session string) (Did, error) {
	at, _, err := store.ReadReplaced(ctx, session)
	if err != nil {
		return "", k.failed(session, "the names of the replaced sessions were not read", err)
	}
	if !stands(at) || !mailrules.IsDayOld(k.settings.Clock.Now().UnixMilli(), at.Value.StoredAt.UnixMilli()) {
		return "", nil
	}
	_, err = k.put(ctx, &call{store: store}, session, at, at.Value.Data)
	switch {
	case errors.Is(err, ErrChanged):
		return "", nil
	case err != nil:
		return "", err
	}
	return NamesKept, nil
}
