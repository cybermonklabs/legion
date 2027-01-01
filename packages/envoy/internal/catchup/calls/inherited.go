package calls

import (
	"context"
	"errors"

	"golang.org/x/sync/errgroup"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/forms"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/listentry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/lists"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

// readsAtOnce bounds one heartbeat's share of the replica's places: it can have to read a thousand names.
const readsAtOnce = 16

type inheritance struct {
	newest     map[string]uint64
	gaps       bool
	givenAgain bool
}

// link is the last entry of one session on the way to another one.
type link struct {
	mailrules.HandoverNode
	cameBy uint64
	// lost says that the log lacks the entry, so its number is not yet the one at which it will stand.
	lost bool
}

func (c *Calls) inherited(ctx context.Context, store *stores.Store, at lists.State) (inheritance, error) {
	out := inheritance{newest: map[string]uint64{}}
	links := map[string]link{at.Session: linkOf(at.Session, at.Newest, at.NewestList)}
	for next := at.Record.Unfinished; len(next) != 0; {
		found, err := gather(ctx, next, func(ctx context.Context, name string) (link, error) { return c.link(ctx, store, at, name) })
		if err != nil {
			return out, err
		}
		next = nil
		for _, each := range found {
			links[each.Session] = each
		}
		for _, each := range found {
			if _, read := links[each.To]; each.To != "" && !read {
				links[each.To] = link{}
				next = append(next, each.To)
			}
		}
	}
	var here []string
	ways := map[string]way{}
	for _, name := range at.Record.Unfinished {
		found := wayFrom(name, links)
		if !found.chain.Known {
			return out, errors.New("calls: the way of a replaced session is unread")
		}
		if found.chain.End == at.Session {
			here = append(here, name)
			ways[name] = found
		}
	}
	mailboxes, err := gather(ctx, here, func(ctx context.Context, name string) (mailbox, error) {
		return readMailbox(ctx, store, at, name, ways[name])
	})
	if err != nil {
		return out, err
	}
	for i, box := range mailboxes {
		if box.finished {
			continue
		}
		out.newest[here[i]] = box.newest
		out.gaps = out.gaps || box.gaps
		out.givenAgain = out.givenAgain || box.givenAgain
	}
	return out, nil
}

// link reads one session's copy. One that names other stores proves nothing until it is settled.
func (c *Calls) link(ctx context.Context, store *stores.Store, at lists.State, name string) (link, error) {
	for settled := false; ; settled = true {
		copyAt, copied, err := store.ReadListCopy(ctx, name)
		if err != nil {
			return link{}, err
		}
		none := linkOf(name, nil, listentry.List{})
		if copyAt.Value.Data == nil {
			return none, c.settings.Keeper.WithoutCopy(ctx, store, at, name)
		}
		if copied.Newest == nil && copied.RecordsID == at.RecordAt.StoreID {
			return none, nil
		}
		if copied.RecordsID == at.RecordAt.StoreID && copied.LogID == at.Log.Name {
			entry, err := forms.Finished(copied.Newest, copied.LogID)
			if err != nil {
				return link{}, err
			}
			list, err := listentry.DecodeList(copied.Newest.List)
			if err != nil {
				return link{}, err
			}
			found := linkOf(name, entry, list)
			found.lost = copied.Writing != nil && copied.Writing.Why == string(lists.Lost)
			return found, nil
		}
		if settled {
			return link{}, errors.New("calls: a replaced session's list names other stores")
		}
		if _, err := c.settings.Keeper.Settle(ctx, store, name, lists.Ask{}); err != nil {
			return link{}, err
		}
	}
}

func linkOf(session string, entry *mailrules.ListEntry, list listentry.List) link {
	out := link{HandoverNode: mailrules.HandoverNode{Session: session, Known: true, OnNewPath: list.Ended != "move"}, cameBy: valueOf(list.CameBy)}
	if entry != nil {
		out.Number, out.FirstNumber = entry.Number, entry.FirstNumber
	}
	if list.Handover != nil {
		out.To = list.Handover.To
	}
	return out
}

type way struct {
	chain  mailrules.ChainEnd
	cameBy uint64
	lost   bool
}

func wayFrom(name string, links map[string]link) way {
	out := way{cameBy: links[name].cameBy}
	var nodes []mailrules.HandoverNode
	passed := map[string]bool{}
	for next := name; next != "" && !passed[next]; next = links[next].To {
		passed[next] = true
		nodes = append(nodes, links[next].HandoverNode)
		out.lost = out.lost || links[next].lost
	}
	out.chain = mailrules.FollowHandovers(name, nodes)
	return out
}

type mailbox struct {
	newest     uint64
	finished   bool
	gaps       bool
	givenAgain bool
}

// readMailbox reads the slice's place, then the mark, then the row: a session that is behind loses its mark only once
// its row is right.
func readMailbox(ctx context.Context, store *stores.Store, at lists.State, name string, from way) (mailbox, error) {
	_, record, err := store.ReadSession(ctx, name)
	if err != nil {
		return mailbox{}, err
	}
	numbers, err := forms.Numbers(name, record)
	if err != nil {
		return mailbox{}, err
	}
	_, place, err := store.ReadFanoutPlace(ctx, topology.FanoutSliceOf(name))
	if err != nil {
		return mailbox{}, err
	}
	markAt, mark, markErr := store.ReadFanoutBehind(ctx, name)
	_, row, err := store.ReadFanoutRow(ctx, name)
	if err != nil {
		return mailbox{}, err
	}
	facts := mailrules.MailboxFinishFacts{
		LeadsHere: true, Required: from.chain.Places, Place: max(numbers.Place.Seq, numbers.OthersPlace.Seq), Newest: newestCopy(row, at.Mailboxes),
		StoreChanged: record.MailboxID != "" && record.MailboxID != at.Mailboxes.Name, Change: from.cameBy, BehindKnown: markErr == nil,
		GapsOpen: len(numbers.Gaps) != 0, LateOpen: len(numbers.Late) != 0, ReplayOpen: numbers.GivenAgain != nil, MustAskOpen: len(numbers.MustAsk) != 0,
	}
	if place.LogID == at.Log.Name {
		facts.FanoutPassed = place.LogSeq
	}
	if markAt.Value.Data != nil {
		facts.BehindChange = &mark.Change
	}
	return mailbox{
		newest: facts.Newest, finished: !from.lost && mailrules.MailboxFinished(facts), gaps: facts.GapsOpen, givenAgain: facts.ReplayOpen,
	}, nil
}

// gather reads each name, a few at a time, and keeps their order.
func gather[T any](ctx context.Context, names []string, read func(context.Context, string) (T, error)) ([]T, error) {
	found := make([]T, len(names))
	group, ctx := errgroup.WithContext(ctx)
	group.SetLimit(readsAtOnce)
	for i, name := range names {
		group.Go(func() (err error) {
			found[i], err = read(ctx, name)
			return err
		})
	}
	return found, group.Wait()
}
