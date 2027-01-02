package lists

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"golang.org/x/sync/errgroup"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/forms"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/listentry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
)

const (
	readsAtOnce = 16
	openRounds  = 4
)

// HandOver gives the mail of at's session to the session to, by an entry over the one that at holds. at is settled. Where
// another entry has come meanwhile, the error is ErrChanged and nothing is written.
//
// The caller names the session in the reader's record after it, by Reopen, and not before: a heartbeat that has read
// that the session leads nowhere could else take the name out again, and nobody would read that mail.
func (k *Keeper) HandOver(ctx context.Context, store *stores.Store, at State, to string) (State, error) {
	return k.handOver(ctx, store, at, to, k.settings.Clock.Now().UnixMilli())
}

func (k *Keeper) handOver(ctx context.Context, store *stores.Store, at State, to string, since int64) (State, error) {
	if at.Newest == nil || at.Newest.LogID != at.Log.Name {
		return State{}, &TryAgain{Why: "the log has no entry of the session that a handover could cover"}
	}
	over := mailrules.BeginListWrite(mailrules.NewListWriteFacts{Finished: *at.Newest, LogID: at.Log.Name, Kind: "handover"}).Entry
	out, err := k.Write(ctx, store, at, Next{List: forms.Handover(at.NewestList, over, to, since), Kind: "handover", Why: Change})
	if err == nil {
		k.settings.Done(HandedOver)
	}
	return out, err
}

// Reopen puts names into the unfinished ones of at's record. It always writes, also where each of them stands there
// already, so that whoever has decided on an older version of the record that such a mailbox is finished is refused. The
// session of at itself never goes in.
func (k *Keeper) Reopen(ctx context.Context, store *stores.Store, at State, names []string) (State, error) {
	others := slices.DeleteFunc(slices.Clone(names), func(name string) bool { return name == at.Session })
	return k.NoteAnew(ctx, store, at, func(record *stores.Session) error {
		forms.PutUnfinished(record, others)
		return nil
	})
}

// ReopenAt is Reopen in the record of session as it stands now, in the stores of beside.
func (k *Keeper) ReopenAt(ctx context.Context, store *stores.Store, beside State, session string, names []string) error {
	return k.noteAt(ctx, store, beside, session, func(at State) (State, error) { return k.Reopen(ctx, store, at, names) })
}

// DropAt takes names out of the unfinished ones of session as its record stands now, in the stores of beside. It is for
// those that session no longer names, once their mail no longer comes to it.
func (k *Keeper) DropAt(ctx context.Context, store *stores.Store, beside State, session string, names []string) error {
	return k.noteAt(ctx, store, beside, session, func(at State) (State, error) {
		return k.Note(ctx, store, at, func(record *stores.Session) error {
			forms.DropUnfinished(record, names)
			return nil
		})
	})
}

func (k *Keeper) noteAt(ctx context.Context, store *stores.Store, beside State, session string, note func(State) (State, error)) error {
	for range openRounds {
		at := State{Session: session, Log: beside.Log, Mailboxes: beside.Mailboxes, FanoutID: beside.FanoutID}
		var err error
		if at.RecordAt, at.Record, err = store.ReadSession(ctx, session); err != nil {
			return k.failed(session, "the session's record was not read", err)
		}
		if at.RecordAt.StoreID != beside.RecordAt.StoreID {
			return fmt.Errorf("%w: the records have another identity", ErrChanged)
		}
		if _, err = note(at); !errors.Is(err, ErrChanged) {
			return err
		}
	}
	return &TryAgain{Why: "the reader's record changes again and again"}
}

func (r *reading) handoverBack() *listentry.List {
	w := r.Copy.Writing
	if w == nil || Why(w.Why) != Lost {
		return nil
	}
	list := r.bodies[w.Write]
	if list.Handover == nil {
		return nil
	}
	return &list
}

func (k *Keeper) noteBehind(ctx context.Context, c *call, r *reading) error {
	from := r.State
	from.NewestList = *r.handoverBack()
	way, err := k.follow(ctx, c.store, from)
	if err != nil {
		return err
	}
	end := cmp.Or(mailrules.FollowHandovers(r.Session, nodes(way)).End, mailrules.BrokenWay(r.Session, nodes(way)))
	if end == "" {
		return nil
	}
	return k.reopenAt(ctx, c, r, end)
}

func (k *Keeper) reopenAt(ctx context.Context, c *call, r *reading, reader string) error {
	names, err := behind(ctx, c.store, r.Session)
	if err != nil {
		return k.failed(r.Session, "the names of the replaced sessions were not read", err)
	}
	return k.ReopenAt(ctx, c.store, r.State, reader, append(names, r.Session))
}

func (k *Keeper) olderFirst(ctx context.Context, c *call, r *reading) error {
	if back := r.handoverBack(); back == nil || back.FirstSeq != nil || r.ordered {
		return nil
	}
	names, err := behind(ctx, c.store, r.Session)
	if err != nil {
		return k.failed(r.Session, "the names of the replaced sessions were not read", err)
	}
	older := make([]bool, len(names))
	group, reads := errgroup.WithContext(ctx)
	group.SetLimit(readsAtOnce)
	for i, name := range names {
		if slices.Contains(c.within, name) {
			continue
		}
		group.Go(func() (err error) {
			older[i], err = k.handsTo(reads, c.store, name, r.Session)
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return err
	}
	within := append(slices.Clone(c.within), r.Session)
	for i, name := range names {
		if !older[i] {
			continue
		}
		if _, err := k.settle(ctx, name, &call{store: c.store, holder: c.holder, within: within}); err != nil {
			return &TryAgain{Why: "an older handover to the session does not stand yet", Err: err}
		}
	}
	r.ordered = true
	return nil
}

func (k *Keeper) handsTo(ctx context.Context, store *stores.Store, session, to string) (bool, error) {
	_, held, err := store.ReadListCopy(ctx, session)
	if err != nil {
		return false, k.failed(session, "the copy of the list was not read", err)
	}
	if held.Newest == nil {
		return false, nil
	}
	list, err := listentry.DecodeList(held.Newest.List)
	if err != nil {
		return false, k.failed(session, "the copy of the list is not readable", err)
	}
	return list.Handover != nil && list.Handover.To == to, nil
}

func (k *Keeper) straighten(ctx context.Context, c *call, r *reading) error {
	way, err := k.follow(ctx, c.store, r.State)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(way, func(link Link) bool { return link.Turning || link.To != "" && link.Entry.LogID != r.Log.Name }) {
		return nil
	}
	end := mailrules.BrokenWay(r.Session, nodes(way))
	if end == "" {
		return nil
	}
	names, err := behind(ctx, c.store, end)
	if err != nil {
		return k.failed(end, "the names of the replaced sessions were not read", err)
	}
	if !slices.Contains(names, r.Session) {
		return nil
	}
	if _, err := k.handOver(ctx, c.store, r.State, end, r.NewestList.Handover.Since); err != nil {
		return err
	}
	return k.reopenAt(ctx, c, r, end)
}
