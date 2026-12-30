package core

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/issuetree"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var RespondsToRefusal = apicode.Refusal{Condition: apicode.RespondsToNamesNoSibling, Code: apicode.UnderInput}

// respondsTo is the ask or comment of an issue that a new ask or comment responds to
// (graphstore.TupleRespondsTo), and the node of the conversation tree it stands right under
// (issuetree.ConversationParentSQL): the issue itself for a root, its address parentAddress.
type respondsTo struct {
	kind, id                            string
	parentKind, parentID, parentAddress string
	// what and address are the new row ("the comment", "the ask") and the responds_to it sent, for the
	// refusal.
	what, issue, address string
}

func (r *respondsTo) tuples(kind, id string, who model.Actor, at time.Time) []graphstore.Tuple {
	if r == nil {
		return nil
	}
	return []graphstore.Tuple{graphstore.RespondedTo(kind, id, r.kind, r.id, who, at, graphstore.NoEvent)}
}

// refuseUnder refuses an under that names another node than the one the row stands right under: a
// row responds only to an ask or a comment beside it.
func (r *respondsTo) refuseUnder(under string) error {
	if r == nil {
		return nil
	}
	if kind, id := underParent(under); kind != r.parentKind || id != r.parentID {
		return respondsToRefused(r.what, r.issue, r.address)
	}
	return nil
}

// respondsToRefused is the one refusal of a responds_to, whatever its cause, so that it tells
// nothing of a row the writer may not read.
func respondsToRefused(what, issue, address string) error {
	return Errorf(apicode.UnderInput,
		"responds_to %[3]s names no ask or comment of %[2]s that you can read and that stands right under the node %[1]s "+
			"stands under: name an earlier ask or comment of %[2]s by its dispatch:// address, dispatch://%[2]s/ask/<id> or "+
			"dispatch://%[2]s/comment/<id>, and send no under, or the under that the row stands under; a deleted ask or "+
			"comment does not count", what, issue, address)
}

// readRespondsTo reads the row that address names, the ask or comment of issue that a new ask or
// comment (what) responds to, with the node it stands right under: an ask or a comment of the
// issue that reader may read and that is not deleted, under a node reader may read too. Any other
// address is 400 UNDER_INPUT.
func readRespondsTo(ctx context.Context, q store.Queryer, reader model.Actor, issue string, address *string, what string) (*respondsTo, error) {
	if address == nil {
		return nil, nil
	}
	refused := respondsToRefused(what, issue, *address)
	place, err := resolveUnder(ctx, q, reader, issue, *address, underNodeKinds)
	switch {
	case err != nil:
		return nil, err
	case place == nil || place.kind != graphstore.KindAsk && place.kind != graphstore.KindComment:
		return nil, refused
	}
	named := &respondsTo{kind: place.kind, id: place.id, parentKind: graphstore.KindIssue, parentID: issue,
		parentAddress: issuetree.ConversationAddress(issue, graphstore.KindIssue, issue), what: what, issue: issue, address: *address}
	var kind, id string
	var placed bool
	err = q.QueryRow(ctx, issuetree.ConversationParentSQL("$1::text", "$2::text"), place.kind, place.id).Scan(&kind, &id, &placed)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return named, nil
	case err != nil:
		return nil, fmt.Errorf("read the node the %s %s stands under: %w", place.kind, place.id, err)
	}
	named.parentKind, named.parentID = kind, id
	if named.parentAddress = issuetree.ConversationAddress(issue, kind, id); named.parentAddress == "" {
		return nil, refused
	}
	if kind == graphstore.KindIssue {
		return named, nil
	}
	switch parent, err := resolveUnder(ctx, q, reader, issue, named.parentAddress, underNodeKinds); {
	case err != nil:
		return nil, err
	case parent == nil:
		return nil, refused
	}
	return named, nil
}

// placeKey is the place key that stands the new node kind/id, made at at, right after the row's
// branch among the nodes beside it: after the last of them that responds to the row, or to a node
// that does, or right after the row where none does.
func (r *respondsTo) placeKey(ctx context.Context, q store.Queryer, kind, id string, at time.Time) (string, error) {
	siblings, err := graphstore.Siblings(ctx, q, r.parentKind, r.parentID)
	if err != nil {
		return "", err
	}
	ends := make([][2]string, len(siblings))
	for i, sibling := range siblings {
		ends[i] = [2]string{sibling.Kind, sibling.ID}
	}
	links, err := graphstore.RespondsToOf(ctx, q, ends)
	if err != nil {
		return "", err
	}
	branch := map[[2]string]bool{{r.kind, r.id}: true}
	for grown := true; grown; {
		grown = false
		for from, to := range links {
			if branch[to] && !branch[from] {
				branch[from], grown = true, true
			}
		}
	}
	after, last := [2]string{r.kind, r.id}, ""
	for _, sibling := range siblings {
		if end := [2]string{sibling.Kind, sibling.ID}; branch[end] && sibling.Place > last {
			after, last = end, sibling.Place
		}
	}
	key, found, err := graphstore.PlaceRank(ctx, q, graphstore.TreePlace{
		ParentKind: r.parentKind, ParentID: r.parentID, AfterKind: after[0], AfterID: after[1],
	}, kind, id, at)
	switch {
	case err != nil:
		return "", err
	case !found:
		return "", respondsToRefused(r.what, r.issue, r.address)
	}
	return key, nil
}

// treeTuples is the tuples that place the new ask or comment kind/id, made at at, among the nodes
// under under: its place key right after the node after names (afterKey), or, without after,
// after the branch of the row responds names (placeKey); and its link to that row.
func treeTuples(
	ctx context.Context, q store.Queryer, who model.Actor, issue, under string, after *string, responds *respondsTo,
	kind, id string, at time.Time,
) ([]graphstore.Tuple, error) {
	key, err := treePlaceKey(ctx, q, issue, under, after, responds, kind, id, at)
	if err != nil {
		return nil, err
	}
	tuples := responds.tuples(kind, id, who, at)
	if key != "" {
		tuples = append(tuples, graphstore.RankTuple(kind, id, key, who, at, graphstore.NoEvent))
	}
	return tuples, nil
}

func treePlaceKey(
	ctx context.Context, q store.Queryer, issue, under string, after *string, responds *respondsTo, kind, id string, at time.Time,
) (string, error) {
	if after != nil || responds == nil {
		return afterKey(ctx, q, issue, under, after, kind, id, at)
	}
	return responds.placeKey(ctx, q, kind, id, at)
}
