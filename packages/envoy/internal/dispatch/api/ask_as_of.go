package api

import (
	"context"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func leaveOutInboxEntryAtTheCut(ctx context.Context, gate []displaymodel.ApprovalGateLine, place string) {
	asof.LeaveOut(ctx, place+"/snoozed_until")
	approvalGateAtTheCut(ctx, gate, place)
}

func (s *server) meInboxAtTheCut(ctx context.Context, rows []inboxAsk, trees bool, at func(int) string) error {
	if _, atCut := asof.CutFrom(ctx); !atCut {
		return nil
	}
	asks := make([]model.Ask, len(rows))
	threads := make([]*displaymodel.AskThread, len(rows))
	places := make([]string, len(rows))
	for index := range rows {
		asks[index] = rows[index].Ask
		leaveOutInboxEntryAtTheCut(ctx, rows[index].ApprovalGate, at(index))
		threads[index], places[index] = &rows[index].Thread, at(index)+"/thread"
	}
	if err := s.threadsAtTheCut(ctx, threads, places, trees); err != nil {
		return err
	}
	return s.askReads().LeaveOut(ctx, asks, at, trees)
}

func (s *server) threadsAtTheCut(ctx context.Context, threads []*displaymodel.AskThread, places []string, trees bool) error {
	var replies []model.Comment
	var at []string
	for index, thread := range threads {
		asof.LeaveOutReach(ctx, thread.Route, places[index])
		reply := asof.ElementsOf(places[index] + "/replies")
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
	wordingUnknown, err := asof.IDsAt(ctx, s.deps.Store.Pool, asof.AsksWordingUnknownStatement, slices.Compact(ids), cut)
	if err != nil {
		return fmt.Errorf("read which asks of an agent's answers have no wording at the cut: %w", err)
	}
	at := asof.ElementsOf("/items")
	for index := range items {
		if ask := items[index].Ask; ask != nil && wordingUnknown[ask.ID] {
			asof.LeaveOut(ctx, at(index)+"/ask/question")
			if trees {
				asof.LeaveOut(ctx, at(index)+"/ask/question_tree")
			}
		}
	}
	return nil
}
