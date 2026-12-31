package inbox

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func (s *Server) meInboxAtTheCut(ctx context.Context, rows []core.InboxAsk, trees bool, at func(int) string) error {
	if _, atCut := asof.CutFrom(ctx); !atCut {
		return nil
	}
	asks := make([]model.Ask, len(rows))
	threads := make([]*displaymodel.AskThread, len(rows))
	places := make([]string, len(rows))
	for index := range rows {
		asks[index] = rows[index].Ask
		core.LeaveOutInboxEntryAtTheCut(ctx, rows[index].ApprovalGate, at(index))
		threads[index], places[index] = &rows[index].Thread, at(index)+"/thread"
	}
	if err := s.threadsAtTheCut(ctx, threads, places, trees); err != nil {
		return err
	}
	return s.AskReads().LeaveOut(ctx, asks, at, trees)
}

func (s *Server) threadsAtTheCut(ctx context.Context, threads []*displaymodel.AskThread, places []string, trees bool) error {
	var replies []model.Comment
	var at []string
	for index, thread := range threads {
		asof.LeaveOutReach(ctx, thread.Route, places[index])
		reply := asof.ElementsOf(places[index] + "/replies")
		for number := range thread.Replies {
			replies, at = append(replies, thread.Replies[number].Comment), append(at, reply(number))
		}
	}
	_, err := s.CommentsAtTheCut(ctx, replies, func(index int) string { return at[index] }, trees)
	return err
}
