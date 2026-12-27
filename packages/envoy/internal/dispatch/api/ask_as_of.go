package api

import (
	"context"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func leaveOutAskWording(ctx context.Context, place string, trees bool) {
	leaveOut(ctx, place+"/question", place+"/options", place+"/multiple", place+"/urgency")
	if trees {
		leaveOut(ctx, place+"/question_tree")
	}
}

func leaveOutRouteReach(ctx context.Context, route *string, place string) {
	if route != nil {
		leaveOut(ctx, place+"/route_status", place+"/route_holder", place+"/route_status_reason")
	}
}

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

func (s *server) openAsksAtTheCut(ctx context.Context, asks []openAsk) error {
	if _, atCut := asof.CutFrom(ctx); !atCut {
		return nil
	}
	at := elementsOf("/asks")
	past := make([]model.Ask, len(asks))
	for index := range asks {
		past[index] = model.Ask{ID: asks[index].ID, WaitingOnPerson: asks[index].WaitingOnPerson}
		if asks[index].WaitingOnPerson == "" {
			leaveOut(ctx, at(index)+"/waiting_on_person")
		}
	}
	return s.leaveOutPastWaitingOn(ctx, past, at)
}

func (s *server) inboxAtTheCut(ctx context.Context, rows []inboxAsk, trees bool, known knownPastWaits) error {
	return s.inboxAtTheCutUnder(ctx, rows, trees, elementsOf(""), known)
}

// inboxAtTheCutUnder takes the decision of the snapshot that read rows on whom their reader may
// know: a later one could leave out the person of an ask that a filter by that person listed.
func (s *server) inboxAtTheCutUnder(ctx context.Context, rows []inboxAsk, trees bool, at func(int) string, known knownPastWaits) error {
	if _, atCut := asof.CutFrom(ctx); !atCut {
		return nil
	}
	asks := make([]model.Ask, len(rows))
	threads := make([]*askThread, len(rows))
	places := make([]string, len(rows))
	for index := range rows {
		asks[index] = rows[index].Ask
		leaveOut(ctx, at(index)+"/snoozed_until")
		approvalGateAtTheCut(ctx, rows[index].ApprovalGate, at(index))
		threads[index], places[index] = &rows[index].Thread, at(index)+"/thread"
	}
	if err := s.threadsAtTheCut(ctx, threads, places, trees); err != nil {
		return err
	}
	leaveOutUnknownWaits(ctx, known, asks, at)
	_, err := s.askRecordsAtTheCut(ctx, asks, at, trees)
	return err
}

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
