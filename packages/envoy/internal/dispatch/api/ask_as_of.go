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

// issueAsksAtTheCut names what an issue's ask list at a cut leaves out: of each row, the fields of
// askFieldsAtTheCut, and of a row's thread (?thread=1) what threadsAtTheCut names. asks are the
// rows' asks, in the rows' order; trees is whether the rows carry display trees.
func (s *server) issueAsksAtTheCut(ctx context.Context, asks []model.Ask, rows []issueAskRow, trees bool) error {
	if _, atCut := asof.CutFrom(ctx); !atCut {
		return nil
	}
	at := elementsOf("")
	if _, err := s.askFieldsAtTheCut(ctx, asks, at, trees); err != nil {
		return err
	}
	var threads []*askThread
	var places []string
	for index := range rows {
		if rows[index].Thread != nil {
			threads, places = append(threads, rows[index].Thread), append(places, at(index)+"/thread")
		}
	}
	return s.threadsAtTheCut(ctx, threads, places, trees)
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
// caller's snooze, which keeps no history, what approvalGateAtTheCut names of the row's approval
// gate, the fields of askFieldsAtTheCut, and of the row's thread what threadsAtTheCut names. trees
// is whether the rows carry display trees. One statement reads which documents of the gates'
// criteria lines that give an approval have a kind that no record at the cut gives
// (asof.ArtifactKindsNotGivenStatement), each document once, and none is sent where no such line
// gives an approval. Only a criteria line can name such a document: it names the issue's
// Verification document, and every other line names the issue's spec, which is a document at
// every cut, so the statement never names it. Where the statement answers a document, a client
// that reads such a document wrong is refused before any member is named (refuseOldClientAtCut).
func (s *server) inboxAtTheCut(ctx context.Context, rows []inboxAsk, trees bool) error {
	cut, atCut := asof.CutFrom(ctx)
	if !atCut {
		return nil
	}
	var gated []string
	for index := range rows {
		for _, line := range rows[index].ApprovalGate {
			if line.Step == model.GatedStepCriteria && line.ArtifactID != nil && line.Approval != nil {
				gated = append(gated, *line.ArtifactID)
			}
		}
	}
	var kindUnknown map[string]bool
	if len(gated) > 0 {
		slices.Sort(gated)
		var err error
		if kindUnknown, err = s.idsReadAtTheCut(ctx, asof.ArtifactKindsNotGivenStatement, slices.Compact(gated), cut); err != nil {
			return fmt.Errorf("read which documents of the inbox's approval gates have no kind at the cut: %w", err)
		}
	}
	if err := s.refuseOldClientAtCut(ctx, kindUnknown); err != nil {
		return err
	}
	asks := make([]model.Ask, len(rows))
	threads := make([]*askThread, len(rows))
	places := make([]string, len(rows))
	at := elementsOf("")
	for index := range rows {
		asks[index] = rows[index].Ask
		leaveOut(ctx, at(index)+"/snoozed_until")
		approvalGateAtTheCut(ctx, rows[index].ApprovalGate, at(index), kindUnknown)
		threads[index], places[index] = &rows[index].Thread, at(index)+"/thread"
	}
	if err := s.threadsAtTheCut(ctx, threads, places, trees); err != nil {
		return err
	}
	_, err := s.askFieldsAtTheCut(ctx, asks, at, trees)
	return err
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
