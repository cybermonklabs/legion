package api

import (
	"context"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The ask routes, the inbox, open asks and an agent's answers at a cut. Each runs its present
// statements under the cut, which the store binds to the shadows. What the shadows do not give of
// an ask, each answer leaves out: the fields of askFieldsAtTheCut, the reach of an ask's
// route, which the route roster gives now and which keeps no past state (loadAskReaches reads no
// roster at a cut), of each reply of an ask's thread what commentsAtTheCut names, and of an
// agent's answers the question of each ask whose wording no record gives (sessionAnswersAtTheCut).
// A request at no cut leaves out nothing.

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

// threadsAtTheCut names what a past-time answer leaves out of each of threads, the thread at
// places[index]: the reach of the ask's route, and of each reply what commentsAtTheCut names.
// trees is whether the answer carries display trees. One call of commentsAtTheCut reads the
// replies of every thread, as messagesAtTheCut reads every message of its threads, so a list of
// threads costs the statements of one.
func (s *server) threadsAtTheCut(ctx context.Context, threads []*askThread, places []string, trees bool) error {
	var replies []model.Comment
	var at []string
	for index, thread := range threads {
		leaveOutRouteReach(ctx, thread.Route, places[index])
		reply := elementsOf(places[index] + "/replies")
		for number := range thread.Replies {
			replies, at = append(replies, thread.Replies[number].Comment), append(at, reply(number))
		}
	}
	_, err := s.commentsAtTheCut(ctx, replies, func(index int) string { return at[index] }, trees)
	return err
}

// askRowsAtTheCut names what a past-time answer leaves out of each of asks, the ask of a row of a
// list of asks at at(index): the fields of askFieldsAtTheCut, and of the row's thread,
// threads[index] (nil for a row that carries none), at at(index)/thread, what threadsAtTheCut
// names. trees is whether the rows carry display trees. It answers askFieldsAtTheCut's ids of the
// asks whose anchor's block id it left out. The Inbox (inboxAtTheCut), an issue's ask list
// (issueAsksAtTheCut) and the /api/v2 reads of asks (asksV2AtTheCut) name theirs through it, each
// at the place its own answer holds its rows. A request at no cut leaves out nothing.
func (s *server) askRowsAtTheCut(ctx context.Context, asks []model.Ask, threads []*askThread, at func(index int) string, trees bool) (map[string]bool, error) {
	if _, atCut := asof.CutFrom(ctx); !atCut {
		return nil, nil
	}
	undatedBlocks, err := s.askFieldsAtTheCut(ctx, asks, at, trees)
	if err != nil {
		return nil, err
	}
	var held []*askThread
	var places []string
	for index, thread := range threads {
		if thread != nil {
			held, places = append(held, thread), append(places, at(index)+"/thread")
		}
	}
	if err := s.threadsAtTheCut(ctx, held, places, trees); err != nil {
		return nil, err
	}
	return undatedBlocks, nil
}

// issueAsksAtTheCut names what an issue's ask list at a cut leaves out of its rows, each at its
// index in the answer (askRowsAtTheCut): of each row, the fields of askFieldsAtTheCut, and of a
// row's thread (?thread=1) what threadsAtTheCut names. asks are the rows' asks, in the rows'
// order; trees is whether the rows carry display trees.
func (s *server) issueAsksAtTheCut(ctx context.Context, asks []model.Ask, rows []issueAskRow, trees bool) error {
	if _, atCut := asof.CutFrom(ctx); !atCut {
		return nil
	}
	threads := make([]*askThread, len(rows))
	for index := range rows {
		threads[index] = rows[index].Thread
	}
	_, err := s.askRowsAtTheCut(ctx, asks, threads, elementsOf(""), trees)
	return err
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

// inboxAtTheCut names what the inbox at a cut leaves out of each of rows (decision 10): the
// caller's snooze, which keeps no history, what approvalGateAtTheCut names of each row's approval
// gate, and what askRowsAtTheCut names of each row and of its thread, each row at its index in the
// answer. trees is whether the rows carry display trees.
func (s *server) inboxAtTheCut(ctx context.Context, rows []inboxAsk, trees bool) error {
	if _, atCut := asof.CutFrom(ctx); !atCut {
		return nil
	}
	asks := make([]model.Ask, len(rows))
	threads := make([]*askThread, len(rows))
	at := elementsOf("")
	for index := range rows {
		asks[index] = rows[index].Ask
		leaveOut(ctx, at(index)+"/snoozed_until")
		approvalGateAtTheCut(ctx, rows[index].ApprovalGate, at(index))
		threads[index] = &rows[index].Thread
	}
	_, err := s.askRowsAtTheCut(ctx, asks, threads, at, trees)
	return err
}

// asksV2AtTheCut names what a /api/v2 read of asks at a cut leaves out of rows, as completeAsksV2
// completed them: of each row, at at(index), what the /api/v1 reads leave out of an ask row, and
// of its thread, where the read carries one (include=thread), what they leave out of a thread
// (askRowsAtTheCut). The person an ask waits on, the one member GET /api/v1/asks/open leaves out
// (openAsksAtTheCut), is among what askFieldsAtTheCut leaves out of each row. The read of one ask
// (single) reads no document for its anchor's block at a cut (prepareAsksV2), as GET
// /api/v1/asks/{id} reads none, and leaves out the block's place where the anchor names a block or
// no record gives its block id (anchorAtTheCut). trees is whether the rows carry display trees. A
// request at no cut leaves out nothing.
func (s *server) asksV2AtTheCut(ctx context.Context, rows []askV2, at func(index int) string, single, trees bool) error {
	if _, atCut := asof.CutFrom(ctx); !atCut {
		return nil
	}
	asks := make([]model.Ask, len(rows))
	threads := make([]*askThread, len(rows))
	for index := range rows {
		asks[index], threads[index] = rows[index].Ask, rows[index].thread
	}
	undatedBlocks, err := s.askRowsAtTheCut(ctx, asks, threads, at, trees)
	if err != nil {
		return err
	}
	if single {
		for index := range rows {
			anchorAtTheCut(ctx, rows[index].Ask.Anchor, at(index), undatedBlocks[rows[index].ID])
		}
	}
	return nil
}

// sessionAnswersAtTheCut names what an agent's answers at a cut leave out of each of items, the
// answer's items in its order: the question of the ask that an item is on (an answer, a decline,
// or a reply in the ask's thread), where the ask's wording at the cut no record gives (reason E,
// asof.AsksWordingUnknownStatement). The asks shadow gives the wording of the ask's newest event at
// the cut, which a restore changed with no event at a time no record gives. One statement reads
// every ask of the items, and none is sent where no item is on an ask. A request at no cut leaves
// out nothing and sends no statement.
func (s *server) sessionAnswersAtTheCut(ctx context.Context, items []model.SessionAnswer) error {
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
		}
	}
	return nil
}
