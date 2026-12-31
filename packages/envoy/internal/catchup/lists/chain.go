package lists

import (
	"context"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
)

// Link is one session on the way of a replaced session's mail. Entry is its last finished entry, and List the text of it.
// Written is when the copy of that entry was last written. Without an entry it is zero.
// Lost says that the log lacks an entry that goes back. Until it stands there again, no mailbox before it on the way is finished.
type Link struct {
	mailrules.HandoverNode
	Entry   mailrules.ListEntry
	List    listentry.List
	Written time.Time
	Lost    bool
}

// LinkOf is a session as its last finished entry has it.
func LinkOf(at State) Link {
	list := at.NewestList
	out := Link{
		HandoverNode: mailrules.HandoverNode{Session: at.Session, Known: true, OnNewPath: list.Ended != "move"},
		List:         list,
		Lost:         at.Copy.Writing != nil && Why(at.Copy.Writing.Why) == Lost,
	}
	if at.Newest != nil {
		out.Number, out.FirstNumber, out.Entry = at.Newest.Number, at.Newest.FirstNumber, *at.Newest
		out.Written = at.CopyAt.Value.StoredAt
	}
	if list.Handover != nil {
		out.To = list.Handover.To
	}
	return out
}

// Way follows the handovers from one session to the next, each by its copy as it stands, and puts nothing right. The
// first link is from itself. It fails where a copy cannot be read, and where the handovers count in two logs, since
// their numbers give no order then.
func (k *Keeper) Way(ctx context.Context, store *stores.Store, from State) ([]Link, mailrules.ChainEnd, error) {
	way, err := k.follow(ctx, store, from)
	if err != nil {
		return nil, mailrules.ChainEnd{}, err
	}
	logs := make(map[string]bool)
	for _, link := range way {
		if link.To != "" {
			logs[link.Entry.LogID] = true
		}
	}
	if len(logs) > 1 {
		return nil, mailrules.ChainEnd{}, &TryAgain{Why: "the handovers on the session's way count in two logs"}
	}
	return way, mailrules.FollowHandovers(from.Session, nodes(way)), nil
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
