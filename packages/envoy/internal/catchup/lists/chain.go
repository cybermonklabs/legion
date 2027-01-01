package lists

import (
	"context"
	"fmt"
	"slices"

	"golang.org/x/sync/errgroup"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/listentry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
)

// Link is one session on the way of a replaced session's mail. Entry is its last finished entry, and List the text of it.
// Lost says that the log lacks an entry that goes back. Until it stands there again, no mailbox before it on the way is finished.
// Turning says that an entry is being written that leads the mail another way, so nobody can say where the way ends.
type Link struct {
	mailrules.HandoverNode
	Entry   mailrules.ListEntry
	List    listentry.List
	Lost    bool
	Turning bool

	copyAt stores.Record
}

// LinkOf is a session as its last finished entry has it.
func LinkOf(at State) Link {
	out := Link{
		HandoverNode: nodeOf(at.Session, at.NewestList), List: at.NewestList, Turning: at.Turning(), copyAt: at.CopyAt,
		Lost: at.Copy.Writing != nil && Why(at.Copy.Writing.Why) == Lost,
	}
	if at.Newest != nil {
		out.Number, out.FirstNumber, out.Entry = at.Newest.Number, at.Newest.FirstNumber, *at.Newest
	}
	return out
}

// Turning says that an entry of the session is being written that leads its mail another way than the last finished one.
func (s State) Turning() bool {
	return s.Copy.Writing != nil && mailrules.LeadsElsewhere(nodeOf(s.Session, s.NewestList), nodeOf(s.Session, s.WritingList))
}

func nodeOf(session string, list listentry.List) mailrules.HandoverNode {
	node := mailrules.HandoverNode{Session: session, Known: true, OnNewPath: list.Ended != "move"}
	if list.Handover != nil {
		node.To = list.Handover.To
	}
	return node
}

// Way follows the handovers from one session to the next, each by its copy as it stands, and puts nothing right. It
// reads one after the other, so the last link is the newest. The first link is from itself. It fails where a copy cannot
// be read, and where the handovers count in two logs, since their numbers give no order then. ErrChanged says that the
// handovers did not stand together. It stands in a *TryAgain where one of them is being turned, since that can last.
func (k *Keeper) Way(ctx context.Context, store *stores.Store, from State) ([]Link, mailrules.ChainEnd, error) {
	way, err := k.follow(ctx, store, from)
	if err != nil {
		return nil, mailrules.ChainEnd{}, err
	}
	logs, links := make(map[string]bool), make(map[string]Link, len(way))
	for _, link := range way {
		if link.Turning {
			return nil, mailrules.ChainEnd{}, &TryAgain{Why: "a handover on the session's way is being turned", Err: ErrChanged}
		}
		if links[link.Session] = link; link.To != "" {
			logs[link.Entry.LogID] = true
		}
	}
	if len(logs) > 1 {
		return nil, mailrules.ChainEnd{}, &TryAgain{Why: "the handovers on the session's way count in two logs"}
	}
	if err := k.StoodTogether(ctx, store, links); err != nil {
		return nil, mailrules.ChainEnd{}, err
	}
	return way, mailrules.FollowHandovers(from.Session, nodes(way)), nil
}

// StoodTogether reads the copies of all links on a way of more than one handover once more, since links came one after the
// other: a handover can have gone before the next one came. ErrChanged says that one of them does not stand any more.
func (k *Keeper) StoodTogether(ctx context.Context, store *stores.Store, links map[string]Link) error {
	again := map[string]stores.Record{}
	for name, each := range links {
		if links[each.To].To != "" {
			again[name], again[each.To] = each.copyAt, links[each.To].copyAt
		}
	}
	group, reads := errgroup.WithContext(ctx)
	group.SetLimit(readsAtOnce)
	for name, read := range again {
		group.Go(func() error {
			now, _, err := store.ReadListCopy(reads, name)
			if err != nil {
				return k.failed(name, "the copy of the list was not read again", err)
			}
			if now.StoreID != read.StoreID || now.Value.Seq != read.Value.Seq {
				return fmt.Errorf("%w: a handover on the way of a replaced session", ErrChanged)
			}
			return nil
		})
	}
	return group.Wait()
}

func (k *Keeper) follow(ctx context.Context, store *stores.Store, from State) ([]Link, error) {
	way := []Link{LinkOf(from)}
	for {
		next := way[len(way)-1].To
		if next == "" || slices.ContainsFunc(way, func(link Link) bool { return link.Session == next }) {
			return way, nil
		}
		at, err := k.Copied(ctx, store, next, from)
		if err != nil {
			return nil, err
		}
		way = append(way, LinkOf(at))
	}
}

func nodes(way []Link) []mailrules.HandoverNode {
	out := make([]mailrules.HandoverNode, len(way))
	for i, link := range way {
		out[i] = link.HandoverNode
	}
	return out
}
