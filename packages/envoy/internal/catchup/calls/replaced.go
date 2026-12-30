package calls

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/chains"
	"github.com/sjawhar/envoy/internal/catchup/forms"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
)

const (
	readsAtOnce = 16
	takenMax    = 1000
)

type replaced struct {
	Session  string
	At       lists.Reading
	Entry    mailrules.ListEntry
	End      mailrules.ChainEnd
	Here     bool
	Passed   bool
	handover mailrules.ListEntry
	full     bool
}

func (c *Calls) readReplaced(ctx context.Context, store *stores.Store, own lists.State, session string) (replaced, error) {
	read, err := c.follows(ctx, store, own, []string{session}, c.asItStands)
	if err != nil {
		return replaced{}, err
	}
	return read[0], nil
}

func (c *Calls) settleReplaced(ctx context.Context, store *stores.Store, own lists.State, names []string) ([]replaced, error) {
	return c.follows(ctx, store, own, names, c.putRight)
}

type howToRead func(ctx context.Context, store *stores.Store, own lists.State, session string, read func() (lists.Reading, error)) (at lists.Reading, full bool, err error)

func (c *Calls) follows(ctx context.Context, store *stores.Store, own lists.State, names []string, by howToRead) ([]replaced, error) {
	out, err := gather(ctx, names, func(ctx context.Context, name string) (replaced, error) {
		at, full, err := by(ctx, store, own, name, func() (lists.Reading, error) {
			return c.settings.Keeper.Finished(ctx, store, name, &own)
		})
		return replaced{Session: name, At: at, full: full}, err
	})
	if err != nil {
		return nil, err
	}
	links := map[string]link{own.Session: linkOf(own)}
	for _, each := range out {
		links[each.Session] = linkOf(each.At.State)
	}
	for next := beyond(links); len(next) != 0; next = beyond(links) {
		found, err := gather(ctx, next, func(ctx context.Context, name string) (link, error) {
			at, _, err := by(ctx, store, own, name, func() (lists.Reading, error) {
				at, err := c.settings.Keeper.Copied(ctx, store, name, own)
				return lists.Reading{State: at}, err
			})
			return linkOf(at.State), err
		})
		if err != nil {
			return nil, err
		}
		for _, each := range found {
			links[each.Session] = each
		}
	}
	for i := range out {
		if err := out[i].leads(own, links); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (c *Calls) asItStands(_ context.Context, _ *stores.Store, _ lists.State, _ string, read func() (lists.Reading, error)) (lists.Reading, bool, error) {
	at, err := read()
	return at, false, err
}

func (c *Calls) putRight(ctx context.Context, store *stores.Store, own lists.State, session string, read func() (lists.Reading, error)) (lists.Reading, bool, error) {
	at, err := read()
	right := err == nil && !ofAnotherLog(at.State)
	if right || err != nil && !errors.Is(err, lists.ErrBackup) {
		return at, false, err
	}
	settled, settling := c.settings.Keeper.Settle(ctx, store, session, lists.Ask{})
	if settling != nil {
		if _, full := Wait(settling); full && err == nil {
			return at, true, nil
		}
		return at, false, settling
	}
	if at, err = read(); err == nil && ofAnotherLog(at.State) {
		err = fmt.Errorf("%w: a replaced session's list names another log", lists.ErrChanged)
	}
	at.Gap = settled.Gap
	return at, false, err
}

func ofAnotherLog(at lists.State) bool { return at.Newest != nil && at.Newest.LogID != at.Log.Name }

type link struct {
	mailrules.HandoverNode
	entry mailrules.ListEntry
	lost  bool
}

func linkOf(at lists.State) link {
	list := at.NewestList
	out := link{
		HandoverNode: mailrules.HandoverNode{Session: at.Session, Known: true, OnNewPath: list.Ended != "move"},
		lost:         at.Copy.Writing != nil && at.Copy.Writing.Why == string(lists.Lost),
	}
	if at.Newest != nil {
		out.Number, out.FirstNumber, out.entry = at.Newest.Number, at.Newest.FirstNumber, *at.Newest
	}
	if list.Handover != nil {
		out.To = list.Handover.To
	}
	return out
}

func beyond(links map[string]link) (names []string) {
	for _, each := range links {
		if each.To == "" {
			continue
		}
		if _, read := links[each.To]; !read {
			links[each.To] = link{}
			names = append(names, each.To)
		}
	}
	return names
}

func (r *replaced) leads(own lists.State, links map[string]link) error {
	r.Entry = links[r.Session].entry
	var nodes []mailrules.HandoverNode
	lost, logs := false, map[string]bool{}
	passed := map[string]bool{}
	for next := r.Session; next != "" && !passed[next]; next = links[next].To {
		at := links[next]
		passed[next] = true
		nodes = append(nodes, at.HandoverNode)
		lost = lost || at.lost
		if at.To != "" {
			logs[at.entry.LogID] = true
			r.handover = at.entry
		}
	}
	r.End = mailrules.FollowHandovers(r.Session, nodes)
	if !r.End.Known || len(logs) > 1 {
		return errors.New("calls: the way of a replaced session is not known")
	}
	r.Here = r.End.End == own.Session
	facts := r.arrival()
	if place := r.At.Place; place.LogID == own.Log.Name && !lost && !ofAnotherLog(r.At.State) {
		facts.FanoutPassed = place.LogSeq
	}
	facts.Required = r.End.Places
	r.Passed = r.Here && mailrules.MailboxFinished(facts)
	return nil
}

func (r replaced) arrival() mailrules.MailboxFinishFacts {
	facts := mailrules.MailboxFinishFacts{LeadsHere: true, BehindKnown: true, Change: valueOf(r.At.NewestList.CameBy)}
	if r.At.Behind != nil {
		facts.BehindChange = &r.At.Behind.Change
	}
	return facts
}

func (r replaced) newest() uint64 { return chains.Index(r.At.Row, r.At.Mailboxes).Newest }

func (r replaced) finished() (bool, error) {
	if !r.Here {
		return true, nil
	}
	numbers, err := forms.Numbers(r.Session, r.At.Record)
	if err != nil || !r.Passed {
		return false, err
	}
	facts := r.arrival()
	facts.Place, facts.Newest = max(numbers.Place.Seq, numbers.OthersPlace.Seq), r.newest()
	facts.StoreChanged = numbers.MailboxID != "" && numbers.MailboxID != r.At.Mailboxes.Name
	facts.GapsOpen, facts.LateOpen = len(numbers.Gaps) != 0, len(numbers.Late) != 0
	facts.ReplayOpen, facts.MustAskOpen = numbers.GivenAgain != nil, len(numbers.MustAsk) != 0
	return mailrules.MailboxFinished(facts), nil
}

func looked(read []replaced) (map[string]bool, error) {
	look := make(map[string]bool, len(read))
	for _, each := range read {
		finished, err := each.finished()
		if err != nil {
			return nil, err
		}
		look[each.Session] = finished
	}
	return look, nil
}

type takenEntry struct {
	log   string
	seq   uint64
	write string
}

func (c *Calls) takenAt(ctx context.Context, store *stores.Store, log stores.Identity, entry mailrules.ListEntry) (int64, error) {
	key := takenEntry{log.Name, entry.Number, entry.WriteID}
	c.mu.Lock()
	at, known := c.taken[key]
	c.mu.Unlock()
	if known {
		return at, nil
	}
	at, sure, err := storedAt(ctx, store, log, entry)
	if err != nil || !sure {
		return at, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.taken) == takenMax {
		clear(c.taken)
	}
	c.taken[key] = at
	return at, nil
}

func storedAt(ctx context.Context, store *stores.Store, log stores.Identity, entry mailrules.ListEntry) (at int64, sure bool, err error) {
	if entry.LogID != log.Name {
		return 0, false, errors.New("calls: the entry counts in another log")
	}
	sure = true
	for _, each := range []struct {
		seq   uint64
		write string
	}{{cmp.Or(entry.FirstNumber, entry.Number), cmp.Or(entry.FirstWrite, entry.WriteID)}, {entry.Number, entry.WriteID}} {
		got, err := store.ReadLog(ctx, each.seq)
		switch state := got.Info.State; {
		case got.Info.ID != "" && got.Info.ID != log.Info.ID:
			return 0, false, bus.ErrStreamIdentityChanged
		case errors.Is(err, bus.ErrNoMessage) && each.seq < state.FirstSeq:
			return state.FirstTime.UnixMilli(), true, nil
		case errors.Is(err, bus.ErrNoMessage):
			sure = sure && each.seq > state.LastSeq
		case err != nil:
			return 0, false, fmt.Errorf("calls: read the log at %d: %w", each.seq, err)
		default:
			if landed, _, err := forms.Landed(got.Value, log.Name); err == nil && landed.WriteID == each.write {
				return got.Value.StoredAt.UnixMilli(), sure, nil
			}
		}
	}
	return 0, false, errors.New("calls: the log does not hold the entry")
}

func gather[K, T any](ctx context.Context, keys []K, read func(context.Context, K) (T, error)) ([]T, error) {
	found := make([]T, len(keys))
	group, ctx := errgroup.WithContext(ctx)
	group.SetLimit(readsAtOnce)
	for i, key := range keys {
		group.Go(func() (err error) {
			found[i], err = read(ctx, key)
			return err
		})
	}
	return found, group.Wait()
}
