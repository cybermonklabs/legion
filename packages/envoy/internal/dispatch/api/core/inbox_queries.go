package core

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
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

func (s askServer) HideClaimants(ctx context.Context, tx pgx.Tx, viewer *model.Viewer, histories map[string]asks.History) error {
	if viewer != nil {
		ctx = WithHeldViewer(ctx, *viewer)
	}
	var q Queryer = s.Deps.Store.Pool
	if tx != nil {
		q = tx
	}
	reaches := make(map[string]*asks.Reach, len(histories))
	for id, history := range histories {
		reaches[id] = &history.Reach
	}
	if err := HideClaimants(ctx, q, slices.Collect(maps.Values(reaches))...); err != nil {
		return err
	}
	for id, history := range histories {
		history.Reach = *reaches[id]
		histories[id] = history
	}
	return nil
}

func (s askServer) CompleteReplies(ctx context.Context, tx pgx.Tx, replies *asking.Replies, completing asking.Completing) (asking.Routes, error) {
	if completing.Viewer != nil {
		var err error
		if ctx, _, err = WithSnapshotViewer(ctx, *completing.Viewer); err != nil {
			return nil, err
		}
	}
	var sides pgx.Batch
	var applySides func()
	var applyCut func() map[string]bool
	if !completing.OfOne || len(replies.All) != 0 {
		var err error
		applySides, err = QueueCommentSideTables(ctx, &sides, completing.Who, &completing.Who, replies.All)
		if err != nil {
			return nil, err
		}
		applyCut = QueueCommentsAtTheCut(ctx, &sides, replies.All, completing.At, completing.Trees)
	}
	routes := &askRoutes{server: s.Server}
	if completing.Routed {
		routes.queued = s.QueueRouteRoster(&sides)
	}
	if sides.Len() != 0 {
		err := s.sendStage(ctx, tx, &sides).Close()
		if unprepared, refused := errors.AsType[pgx.ErrPreprocessingBatch](err); refused && unprepared.SQL() == routeRosterQuery {
			warnRoutesUnknown(ctx, err)
			return nil, &asking.RoutesRefused{Err: err}
		}
		switch {
		case err == nil, routes.Failed() && errors.Is(err, routes.queued.err):
		case tx != nil || len(replies.All) != 0:
			return nil, err
		case routes.queued != nil:
			routes.queued.err = err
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
	server *Server
	queued *queuedRouteRoster
	known  *RouteRoster
}

func (routes *askRoutes) Failed() bool { return routes.queued != nil && routes.queued.err != nil }

func (routes *askRoutes) GiveReach(ctx context.Context, reach *displaymodel.AskReach) {
	if _, atCut := asof.CutFrom(ctx); atCut {
		return
	}
	if routes.known == nil {
		roster, err := routes.queued.finish(ctx, routes.server, false)
		routes.known = new(RouteRosterOrUnknown(ctx, roster, err))
	}
	reach.IssueRouteReach = routes.known.Reach(reach.Route)
}
