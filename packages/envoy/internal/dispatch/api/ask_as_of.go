package api

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The ask routes, the inbox, open asks and an agent's answers at a cut. Each runs its present
// statements under the cut, which the store binds to the shadows. What the shadows do not give of
// an ask, each answer leaves out: the fields of askFieldsAtTheCut, the reach of an ask's
// route (the route roster keeps no past state), of each reply of an ask's thread what
// commentsAtTheCut names, and of an agent's answers the question of each ask whose wording no
// record gives, and that question's tree beside it where the answer carries display trees
// (sessionAnswersAtTheCut).
// A request at no cut leaves out nothing.

// queueSingleAskAtTheCut uses the path's id: the anchor statement itself selects
// only an anchor with no recorded block at the cut.
func queueSingleAskAtTheCut(ctx context.Context, b *pgx.Batch, ids []string, trees bool) func(*model.Ask) bool {
	apply := queueAsksAtTheCut(ctx, b, ids, trees)
	if apply == nil {
		return func(*model.Ask) bool { return false }
	}
	return func(ask *model.Ask) bool {
		return apply(ask, "/ask")
	}
}

// leaveOutAskWording names the wording of the ask at place, which no record gives at the cut
// where a write with no event changed it at a time no record gives (reason E,
// asof.AsksWordingUnknownStatement): its question, its options, whether it takes several, and its
// urgency, and the tree of its question where the answer carries display trees (trees). The
// trees of the options are members of the options, so they go out with them.
func leaveOutAskWording(ctx context.Context, place string, trees bool) {
	leaveOut(ctx, place+"/question", place+"/options", place+"/multiple", place+"/urgency")
	if trees {
		leaveOut(ctx, place+"/question_tree")
	}
}

// leaveOutRouteReach names, for an item whose route is route, the route's status, its holder and
// the reason for its status at place (an issue's, the ask read's own place, or a thread's): the
// roster that gives them now keeps no past state. An item with no route holds none of them at any
// time, so nothing is left out.
func leaveOutRouteReach(ctx context.Context, route *string, place string) {
	if route != nil {
		leaveOut(ctx, place+"/route_status", place+"/route_holder", place+"/route_status_reason")
	}
}

// queueListedAsksAtTheCut reads omissions beside the other details of the same
// asks. The omission pointers follow response order, not SQL result order.
func queueListedAsksAtTheCut(ctx context.Context, b *pgx.Batch, ids []string, trees bool) func([]*model.Ask) {
	apply := queueAsksAtTheCut(ctx, b, ids, trees)
	if apply == nil {
		return func([]*model.Ask) {}
	}
	at := elementsOf("")
	return func(asks []*model.Ask) {
		for index, ask := range asks {
			apply(ask, at(index))
		}
	}
}

func queueAsksAtTheCut(ctx context.Context, b *pgx.Batch, ids []string, trees bool) func(*model.Ask, string) bool {
	cut, atCut := asof.CutFrom(ctx)
	if !atCut {
		return nil
	}
	var wording, blocks map[string]bool
	queueIDsAtTheCut(b, asof.AsksWordingUnknownStatement, ids, cut, &wording)
	queueIDsAtTheCut(b, asof.AskAnchorBlocksNotGivenStatement, ids, cut, &blocks)
	return func(ask *model.Ask, at string) bool {
		undatedBlock := anchorNamesNoBlock(ask.Anchor) && blocks[ask.ID]
		applyAskFieldsAtTheCut(ctx, ask, at, trees, wording[ask.ID], undatedBlock)
		return undatedBlock
	}
}

// openAsksAtTheCut names what open asks at a cut leave out of each of asks: the person an ask
// waits on, where it rests on a project default that the records at the cut do not give (reason
// D). The answer's as_of and each ask's age count from the cut in the read itself (listOpenAsks).
// Each ask is open at the cut, where the record gives its question and its urgency (the comment of
// the route's entry in asof.AbsentFields says why), so neither is left out.
func openAsksAtTheCut(ctx context.Context, asks []openAsk) {
	if _, atCut := asof.CutFrom(ctx); !atCut {
		return
	}
	at := elementsOf("/asks")
	for index := range asks {
		if asks[index].WaitingOnPerson == "" {
			leaveOut(ctx, at(index)+"/waiting_on_person")
		}
	}
}

// sessionAnswersAtTheCut names what an agent's answers at a cut leave out of each of items, the
// answer's items in its order: the question of the ask that an item is on (an answer, a decline,
// or a reply in the ask's thread), and the tree of that question where the answer carries display
// trees (trees), where the ask's wording at the cut no record gives (reason E,
// asof.AsksWordingUnknownStatement). The tree goes out with the question, as it does wherever a
// cut leaves a wording out (leaveOutAskWording): the read registers it from the wording the asks
// shadow gives, which is the wording of the ask's newest event at the cut, so an answer that kept
// it would draw the question the records do not give. The asks shadow gives that wording, which a
// restore changed with no event at a time no record gives. One statement reads every ask of the
// items, and none is sent where no item is on an ask. A request at no cut leaves out nothing and
// sends no statement.
func (s *server) sessionAnswersAtTheCut(ctx context.Context, items []displaymodel.SessionAnswerWithTrees, trees bool) error {
	cut, atCut := asof.CutFrom(ctx)
	if !atCut {
		return nil
	}
	var ids []string
	for index := range items {
		if ask := items[index].Ask; ask != nil {
			ids = append(ids, ask.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	// An ask can be on several items (its answer, its decline, the replies in its thread); the
	// statement reads each ask once.
	slices.Sort(ids)
	wordingUnknown, err := s.idsReadAtTheCut(ctx, asof.AsksWordingUnknownStatement, slices.Compact(ids), cut)
	if err != nil {
		return fmt.Errorf("read which asks of an agent's answers have no wording at the cut: %w", err)
	}
	at := elementsOf("/items")
	for index := range items {
		if ask := items[index].Ask; ask != nil && wordingUnknown[ask.ID] {
			leaveOut(ctx, at(index)+"/ask/question")
			if trees {
				leaveOut(ctx, at(index)+"/ask/question_tree")
			}
		}
	}
	return nil
}
