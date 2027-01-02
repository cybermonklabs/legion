package conversationkit

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

func (s *Server) sendStage(ctx context.Context, tx pgx.Tx, b *pgx.Batch) pgx.BatchResults {
	if tx != nil {
		return s.Deps.Store.Pool.SendTxBatchInOneTrip(ctx, tx, b)
	}
	return s.Deps.Store.Pool.SendBatchInOneTrip(ctx, b)
}

func (s askServer) QueueReplies(b *pgx.Batch, askIDs []string) *asking.Replies {
	replies := &asking.Replies{Spans: map[string][2]int{}}
	b.Queue(inboxsql.AskReplyChains, askIDs).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			var askID string
			comment, err := ScanComment(rows, &askID)
			if err != nil {
				return fmt.Errorf("scan a reply to an ask: %w", err)
			}
			span, held := replies.Spans[askID]
			if !held {
				span[0] = len(replies.All)
			}
			replies.All = append(replies.All, comment)
			span[1] = len(replies.All)
			replies.Spans[askID] = span
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("load the replies to asks: %w", err)
		}
		return nil
	})
	return replies
}

func (s askServer) LeaveOutHiddenFollowers(ctx context.Context, tx pgx.Tx, viewer *model.Viewer, lists ...*[]model.AskFollower) error {
	if viewer != nil {
		var err error
		if ctx, _, err = core.WithSnapshotViewer(ctx, *viewer); err != nil {
			return err
		}
	}
	if tx != nil {
		return s.Server.LeaveOutHiddenFollowers(ctx, tx, lists...)
	}
	return s.Server.LeaveOutHiddenFollowers(ctx, s.Deps.Store.Pool, lists...)
}

func (s askServer) CompleteReplies(ctx context.Context, tx pgx.Tx, replies *asking.Replies, completing asking.Completing) (asking.Routes, error) {
	viewer := completing.Viewer
	if viewer != nil {
		var err error
		if ctx, _, err = core.WithSnapshotViewer(ctx, *viewer); err != nil {
			return nil, err
		}
	} else if shown, held := core.ViewerFrom(ctx); held {
		viewer = &shown
	}
	var sides pgx.Batch
	var applySides func()
	var applyCut func() map[string]bool
	if !completing.OfOne || len(replies.All) != 0 {
		var err error
		applySides, err = QueueCommentSideTables(ctx, &sides, completing.Who, s.Deps.Origins, &completing.Who, replies.All)
		if err != nil {
			return nil, err
		}
		applyCut = QueueCommentsAtTheCut(ctx, &sides, replies.All, completing.At, completing.Trees)
	}
	routes := &askRoutes{server: s.Server, viewer: viewer}
	if len(completing.Routed) != 0 {
		routes.shown = make([]core.RouteAndClaim, len(completing.Routed))
		for index := range completing.Routed {
			routes.shown[index].Route = &completing.Routed[index]
		}
		routes.queued = s.QueueRouteRoster(&sides)
	}
	if sides.Len() != 0 {
		err := Of(s.Server).sendStage(ctx, tx, &sides).Close()
		if unprepared, refused := errors.AsType[pgx.ErrPreprocessingBatch](err); refused && unprepared.SQL() == core.RouteRosterQuery {
			core.WarnRoutesUnknown(ctx, err)
			return nil, &asking.RoutesRefused{Err: err}
		}
		switch {
		case err == nil, routes.Failed() && errors.Is(err, routes.queued.Err):
		case tx != nil || len(replies.All) != 0:
			return nil, err
		case routes.queued != nil:
			routes.queued.Err = err
		case ctx.Err() == nil:
			slog.Warn("dispatch: the reply stage of asks without replies failed", "error", err)
		}
	}
	if applySides != nil {
		applySides()
		applyCut()
	}
	return routes, nil
}

type askRoutes struct {
	server *core.Server
	viewer *model.Viewer
	queued *core.QueuedRouteRoster
	shown  []core.RouteAndClaim
	known  *core.RouteRoster
}

func (routes *askRoutes) Failed() bool { return routes.queued != nil && routes.queued.Err != nil }

func (routes *askRoutes) GiveReach(ctx context.Context, reach *displaymodel.AskReach) {
	if _, atCut := asof.CutFrom(ctx); atCut {
		return
	}
	if routes.known == nil {
		roster, err := routes.roster(ctx)
		routes.known = new(core.RouteRosterOrUnknown(ctx, roster, err))
	}
	reach.IssueRouteReach = routes.known.Reach(reach.Route)
}

func (routes *askRoutes) roster(ctx context.Context) (core.RouteRoster, error) {
	if routes.viewer != nil {
		var err error
		if ctx, _, err = core.WithSnapshotViewer(ctx, *routes.viewer); err != nil {
			return core.RouteRoster{}, err
		}
	}
	roster, err := routes.queued.Finish(ctx, routes.server, false)
	if err != nil {
		return core.RouteRoster{}, err
	}
	return routes.server.SeeAgentsOf(ctx, roster, routes.shown)
}
