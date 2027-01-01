package lists

import (
	"cmp"
	"context"
	"errors"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/forms"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
)

const listOldAfter = 48 * time.Hour

// Attendance is when a session was last heard, and whether it counts as present.
type Attendance struct {
	Present bool
	Last    time.Time
}

// Seen tells the attendance of a session. One whose presence cannot be read counts as present.
type Seen func(ctx context.Context, session string) (Attendance, error)

// Outcome is what Renew did, also where an error stands beside it. Did is Renewed for a list, HandedOver for a handover,
// NamesKept for the names of the replaced sessions alone, and empty where it has written nothing by itself. LogTook says
// that the log has taken an entry of the session meanwhile, whoever began to write it.
type Outcome struct {
	Did     Did
	LogTook bool
}

// Renew writes the session's last entry once more if it is due, and its record with it. An end is not renewed. Where the
// log itself refused or did not answer, the error is an ErrLogTakesNothing.
//
// The age of an entry is that in the log, since a try that fails writes the copy too. An entry that is being written is
// finished whatever that age, once its writer has had WriterHas. Until then the error is ErrBeingWritten. Where the last
// entry is no longer due after that, it is not written again.
//
// The names of the sessions that it replaced are written again once a day, also where the entry is not due, is an end or
// cannot be renewed: they have to outlive it. They come first, since a store that gives no answer to the entry takes all
// the time that is left. replaced says that a key with these names can stand. Where it is false, nobody reads that key.
// Names that somebody else has just written live long enough already.
//
// A list that is due and could not be written is ListOld once the log took it more than 48 hours ago. One that somebody
// else has just written or is writing is not, and neither is one whose renewal was cut because ctx was canceled.
//
// A handover is due by the session that gets the mail: once a day while that one is there, or gone with a last entry that
// still stands. It ends by its age after that, or once its way leads nowhere. One that has to stand and that the log took
// more than 48 hours ago is HandoverOld, also where this renewal succeeds, since the one before it has not come.
func (k *Keeper) Renew(ctx context.Context, store *stores.Store, session string, seen Seen, replaced bool) (Outcome, error) {
	_, held, unread := store.ReadListCopy(ctx, session)
	if unread == nil && held.Newest == nil {
		return Outcome{}, nil
	}
	var kept Did
	var unkept error
	if replaced {
		kept, unkept = k.keepReplaced(ctx, store, session)
	}
	if unread != nil {
		return Outcome{Did: kept}, errors.Join(k.failed(session, "the copy of the list was not read", unread), unkept)
	}
	c := &call{store: store}
	did, err := k.renewEntry(ctx, c, session, held, seen)
	return Outcome{Did: cmp.Or(did, kept), LogTook: c.took}, errors.Join(err, unkept)
}

type dueness struct {
	write, topicsGone bool
	old               Case
}

type judge func(loggedAt int64, mark *mailrules.WholeWanted) dueness

func (k *Keeper) renewEntry(ctx context.Context, c *call, session string, held stores.ListCopy, seen Seen) (Did, error) {
	last, err := forms.Finished(held.Newest, held.LogID)
	if err != nil {
		return "", k.failed(session, "the copy of the list is not readable", err)
	}
	renews, dueAt, unjudged := Renewed, judge(func(int64, *mailrules.WholeWanted) dueness { return dueness{} }), error(nil)
	switch last.Kind {
	case "list":
		dueAt = k.listIsDue(ctx, session, seen)
	case "handover":
		renews = HandedOver
		dueAt, unjudged = k.handoverIsDue(ctx, c.store, session, held.Newest, seen)
	}
	due := dueAt(held.Newest.LoggedAt, forms.Mark(held.WholeWanted, held.LogID))
	if due.old == HandoverOld {
		k.settings.Found(HandoverOld, session)
	}
	if held.Writing == nil && !due.write {
		return "", unjudged
	}
	state, err := k.settle(ctx, session, c)
	if err != nil {
		k.countOld(ctx, c, session, due, err)
		return "", err
	}
	switch {
	case state.Newest == nil || state.Newest.Kind != last.Kind:
		return "", nil
	case state.Copy.Writing != nil:
		return "", ErrBeingWritten
	}
	if due = dueAt(state.Copy.Newest.LoggedAt, state.Mark); !due.write {
		return "", unjudged
	}
	next := Next{List: state.NewestList, Kind: last.Kind, Why: Renewal, TopicsGone: due.topicsGone}
	if _, err := k.write(ctx, c, state, next); err != nil {
		if !errors.Is(err, ErrChanged) {
			k.countOld(ctx, c, session, due, err)
		}
		return "", &TryAgain{Why: "the session's last entry was not renewed", Err: err}
	}
	k.settings.Done(renews)
	return renews, nil
}

func (k *Keeper) countOld(ctx context.Context, c *call, session string, due dueness, err error) {
	if due.old == ListOld && !c.took && !errors.Is(err, ErrBeingWritten) && !errors.Is(ctx.Err(), context.Canceled) {
		k.settings.Found(ListOld, session)
	}
}

func (k *Keeper) listIsDue(ctx context.Context, session string, seen Seen) judge {
	here, err := seen(ctx, session)
	if err != nil {
		here = Attendance{Present: true}
	}
	facts := mailrules.RenewalFacts{Now: k.settings.Clock.Now().UnixMilli(), Present: here.Present}
	if !here.Last.IsZero() {
		facts.LastPresent = here.Last.UnixMilli()
	}
	return func(loggedAt int64, mark *mailrules.WholeWanted) dueness {
		facts.LastWritten, facts.WholeWanted = loggedAt, mark
		due := dueness{write: mailrules.RenewList(facts)}
		if due.write && facts.Now-loggedAt > listOldAfter.Milliseconds() {
			due.old = ListOld
		}
		return due
	}
}

func (k *Keeper) handoverIsDue(ctx context.Context, store *stores.Store, session string, held *stores.FinishedList, seen Seen) (judge, error) {
	var facts mailrules.HandoverRenewalFacts
	dueAt := func(loggedAt int64, _ *mailrules.WholeWanted) dueness {
		facts.LastWritten = loggedAt
		renewal := mailrules.RenewHandover(facts)
		due := dueness{write: renewal.Write, topicsGone: renewal.DropTopics}
		if renewal.Old {
			due.old = HandoverOld
		}
		return due
	}
	if facts.Now = k.settings.Clock.Now().UnixMilli(); !mailrules.IsDayOld(facts.Now, held.LoggedAt) {
		return dueAt, nil
	}
	from, err := k.Finished(ctx, store, session, nil)
	if err != nil {
		return dueAt, err
	}
	way, end, err := k.Way(ctx, store, from.State)
	if err != nil || end.End == "" {
		return dueAt, err
	}
	here, unread := seen(ctx, end.End)
	facts.Since, facts.Leads = way[0].List.Handover.Since, true
	facts.Reader = mailrules.Whereabouts(mailrules.PresenceFacts{Live: here.Present, Unread: unread != nil})
	facts.ReaderStands = way[len(way)-1].Number != 0
	return dueAt, nil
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
