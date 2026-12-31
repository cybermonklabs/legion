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

// Attendance is when a session was last heard, and whether it counts as present.
type Attendance struct {
	Present bool
	Last    time.Time
}

// Seen tells the attendance of a session. One whose presence cannot be read counts as present.
type Seen func(ctx context.Context, session string) (Attendance, error)

// Renew writes the session's last entry once more if it is due, and its record with it. It says what it has written:
// Renewed is a list, HandedOver is a handover, and empty is nothing. An end is not renewed.
//
// The names of the sessions that it replaced are written again by mailrules.RenewNames, also where the entry is not due
// or is an end: they have to outlive it. replaced says that a key with these names can stand. Where it is false, nobody
// reads that key.
//
// A handover is due by the session that gets the mail: once a day while that one is there, and once more after it has
// gone, so that the handover outlives that session's last entry. It ends by its age after that, or once its way leads
// nowhere. HandoverOld is found where one that has to stand was not renewed for two days and cannot be written now.
//
// A presence that cannot be read counts as present, since an entry that is renewed for nothing harms nobody. Names
// that somebody else has just written live long enough already.
func (k *Keeper) Renew(ctx context.Context, store *stores.Store, session string, seen Seen, replaced bool) (Did, error) {
	at, held, err := store.ReadListCopy(ctx, session)
	if err != nil {
		return "", k.failed(session, "the copy of the list was not read", err)
	}
	if held.Newest == nil {
		return "", nil
	}
	last, err := forms.Finished(held.Newest, held.LogID)
	if err != nil {
		return "", k.failed(session, "the copy of the list is not readable", err)
	}
	list, err := listentry.DecodeList(held.Newest.List)
	if err != nil {
		return "", k.failed(session, "the copy of the list is not readable", err)
	}
	next, renews, due, late := Next{Kind: last.Kind, Why: Renewal}, Renewed, false, false
	switch last.Kind {
	case "list":
		due = k.listIsDue(ctx, session, at, held, seen)
	case "handover":
		renews = HandedOver
		renewal, err := k.handoverIsDue(ctx, store, session, at, list, seen)
		if err != nil {
			return "", err
		}
		due, late, next.TopicsGone = renewal.Write, renewal.Late, renewal.DropTopics
	}
	did, written := Did(""), at.Value.StoredAt
	if due {
		wrote, err := k.writeAgain(ctx, store, session, next)
		if err != nil && late {
			k.settings.Found(HandoverOld, session)
		}
		if err != nil || !wrote {
			return "", err
		}
		k.settings.Done(renews)
		did, written = renews, k.settings.Clock.Now()
	}
	if !replaced {
		return did, nil
	}
	return did, k.keepReplaced(ctx, store, session, written)
}

func (k *Keeper) writeAgain(ctx context.Context, store *stores.Store, session string, next Next) (wrote bool, err error) {
	state, err := k.Settle(ctx, store, session, Ask{})
	if err != nil {
		return false, err
	}
	if state.Newest == nil || state.Newest.Kind != next.Kind {
		return false, nil
	}
	next.List = state.NewestList
	if _, err := k.Write(ctx, store, state, next); err != nil {
		return false, &TryAgain{Why: "the session's last entry was not renewed", Err: err}
	}
	return true, nil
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
		Now: k.settings.Clock.Now().UnixMilli(), LastWritten: at.Value.StoredAt.UnixMilli(), Since: list.Handover.Since, Leads: true,
	}
	if !mailrules.RenewHandover(facts).Write {
		if named, err := seen(ctx, list.Handover.To); err != nil || named.Present {
			return mailrules.HandoverRenewal{}, nil
		}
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
		if reader := way[len(way)-1]; !reader.Written.IsZero() {
			facts.ReaderEntry = reader.Written.UnixMilli()
		}
	}
	return mailrules.RenewHandover(facts), nil
}

func (k *Keeper) keepReplaced(ctx context.Context, store *stores.Store, session string, entry time.Time) error {
	at, _, err := store.ReadReplaced(ctx, session)
	if err != nil {
		return k.failed(session, "the names of the replaced sessions were not read", err)
	}
	if !stands(at) || !mailrules.RenewNames(k.settings.Clock.Now().UnixMilli(), at.Value.StoredAt.UnixMilli(), entry.UnixMilli()) {
		return nil
	}
	if _, err := k.put(ctx, &call{store: store}, session, at, at.Value.Data); err != nil && !errors.Is(err, ErrChanged) {
		return err
	}
	return nil
}
