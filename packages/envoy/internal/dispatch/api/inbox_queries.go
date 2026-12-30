package api

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type singleAskThreadRows struct {
	replies   []model.Comment
	edits     []model.AskEdit
	rewrite   *model.TextRewrite
	answers   map[string][]model.AskAnswer
	followers []model.AskFollower
	reaches   map[string]core.AskReach
}

func queueSingleAskThread(ctx context.Context, b *pgx.Batch, id string, thread *singleAskThreadRows) {
	ids := []string{id}
	thread.replies = []model.Comment{}
	queueReplyChain(b, "ask_id", id, &thread.replies)
	queueAskEditsAndRewrite(ctx, b, id, &thread.edits, &thread.rewrite)
	core.QueueAskAnswersByAsk(ctx, b, ids, &thread.answers)
	asks.QueueFollowers(b, id, &thread.followers)
	core.QueueAskReaches(b, ids, &thread.reaches)
}

func (s *server) completeSingleAskThread(ctx context.Context, who model.Actor, id string, rows *singleAskThreadRows, trees bool) error {
	if _, atCut := asof.CutFrom(ctx); atCut {
		core.LeaveOutRouteReach(ctx, rows.reaches[id].Route, "")
	}
	routes, err := s.ReadAskThreadSides(ctx, nil, who, rows.replies, false, rows.reaches, nil, core.ElementsOf("/replies"), trees)
	if err != nil {
		return err
	}
	routes.Resolve(ctx, s.Server)
	return nil
}

func (s *server) askRouteReachReader(ctx context.Context) func(*core.AskReach) {
	_, atCut := asof.CutFrom(ctx)
	var roster core.RouteRoster
	loaded := false
	return func(reach *core.AskReach) {
		if reach.Route == nil || atCut {
			return
		}
		if !loaded {
			roster = s.RouteRosterOrUnknown(ctx)
			loaded = true
		}
		reach.IssueRouteReach = roster.Reach(reach.Route)
	}
}

func (rows *singleAskThreadRows) shape(id string, reader *core.DisplayTreeReader) core.AskThread {
	return core.AskThread{
		Replies:   core.ShapedComments(rows.replies, reader),
		Edits:     core.AskEditReads(rows.edits, reader),
		Answers:   core.AskAnswerReads(rows.answers[id], reader),
		Followers: rows.followers,
		AskReach:  rows.reaches[id],
	}
}
