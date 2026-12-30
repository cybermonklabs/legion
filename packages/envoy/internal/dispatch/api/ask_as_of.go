package api

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func queueSingleAskAtTheCut(ctx context.Context, b *pgx.Batch, ids []string, trees bool) func(*model.Ask) bool {
	apply := core.QueueAsksAtTheCut(ctx, b, ids, trees)
	if apply == nil {
		return func(*model.Ask) bool { return false }
	}
	return func(ask *model.Ask) bool {
		return apply(ask, "/ask")
	}
}

func openAsksAtTheCut(ctx context.Context, asks []openAsk) {
	if _, atCut := asof.CutFrom(ctx); !atCut {
		return
	}
	at := core.ElementsOf("/asks")
	for index := range asks {
		if asks[index].WaitingOnPerson == "" {
			core.LeaveOut(ctx, at(index)+"/waiting_on_person")
		}
	}
}

func (s *server) meInboxAtTheCut(ctx context.Context, rows []core.InboxAsk, trees bool, at func(int) string) error {
	if _, atCut := asof.CutFrom(ctx); !atCut {
		return nil
	}
	asks := make([]model.Ask, len(rows))
	threads := make([]*core.AskThread, len(rows))
	places := make([]string, len(rows))
	for index := range rows {
		asks[index] = rows[index].Ask
		core.LeaveOutInboxEntryAtTheCut(ctx, rows[index].ApprovalGate, at(index))
		threads[index], places[index] = &rows[index].Thread, at(index)+"/thread"
	}
	if err := s.threadsAtTheCut(ctx, threads, places, trees); err != nil {
		return err
	}
	_, err := s.AskFieldsAtTheCut(ctx, asks, at, trees)
	return err
}

func (s *server) threadsAtTheCut(ctx context.Context, threads []*core.AskThread, places []string, trees bool) error {
	var replies []model.Comment
	var at []string
	for index, thread := range threads {
		core.LeaveOutRouteReach(ctx, thread.Route, places[index])
		reply := core.ElementsOf(places[index] + "/replies")
		for number := range thread.Replies {
			replies, at = append(replies, thread.Replies[number].Comment), append(at, reply(number))
		}
	}
	_, err := s.CommentsAtTheCut(ctx, replies, func(index int) string { return at[index] }, trees)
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
	wordingUnknown, err := s.IdsReadAtTheCut(ctx, asof.AsksWordingUnknownStatement, slices.Compact(ids), cut)
	if err != nil {
		return fmt.Errorf("read which asks of an agent's answers have no wording at the cut: %w", err)
	}
	at := core.ElementsOf("/items")
	for index := range items {
		if ask := items[index].Ask; ask != nil && wordingUnknown[ask.ID] {
			core.LeaveOut(ctx, at(index)+"/ask/question")
			if trees {
				core.LeaveOut(ctx, at(index)+"/ask/question_tree")
			}
		}
	}
	return nil
}
