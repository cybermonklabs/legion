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
	leaveOutWaitingOn := queuePastWaitingOn(ctx, b, ids)
	return func(ask *model.Ask, at string) bool {
		leaveOutWaitingOn(ask, at)
		undatedBlock := anchorNamesNoBlock(ask.Anchor) && blocks[ask.ID]
		applyAskFieldsAtTheCut(ctx, ask, at, trees, wording[ask.ID], undatedBlock)
		return undatedBlock
	}
}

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

func leaveOutInboxEntryAtTheCut(ctx context.Context, gate []displaymodel.ApprovalGateLine, place string) {
	leaveOut(ctx, place+"/snoozed_until")
	approvalGateAtTheCut(ctx, gate, place)
}

func (s *server) meInboxAtTheCut(ctx context.Context, rows []inboxAsk, trees bool, at func(int) string) error {
	if _, atCut := asof.CutFrom(ctx); !atCut {
		return nil
	}
	asks := make([]model.Ask, len(rows))
	threads := make([]*askThread, len(rows))
	places := make([]string, len(rows))
	for index := range rows {
		asks[index] = rows[index].Ask
		leaveOutInboxEntryAtTheCut(ctx, rows[index].ApprovalGate, at(index))
		threads[index], places[index] = &rows[index].Thread, at(index)+"/thread"
	}
	if err := s.threadsAtTheCut(ctx, threads, places, trees); err != nil {
		return err
	}
	_, err := s.askFieldsAtTheCut(ctx, asks, at, trees)
	return err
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
