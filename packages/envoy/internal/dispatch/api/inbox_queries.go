package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

func (s *server) sendStage(ctx context.Context, tx pgx.Tx, b *pgx.Batch) pgx.BatchResults {
	if tx != nil {
		return s.deps.Store.Pool.SendTxBatchInOneTrip(ctx, tx, b)
	}
	return s.deps.Store.Pool.SendBatchInOneTrip(ctx, b)
}

func (s askServer) QueueReplies(b *pgx.Batch, askIDs []string) *asking.Replies {
	replies := &asking.Replies{Spans: map[string][2]int{}}
	b.Queue(inboxsql.AskReplyChains, askIDs).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			var askID string
			comment, err := scanComment(rows, &askID)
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

func (s askServer) CompleteReplies(ctx context.Context, tx pgx.Tx, replies *asking.Replies, completing asking.Completing) (asking.Routes, error) {
	var sides pgx.Batch
	var applySides func()
	var applyCut func() map[string]bool
	if !completing.OfOne || len(replies.All) != 0 {
		var err error
		applySides, err = queueCommentSideTables(ctx, &sides, completing.Who, &completing.Who, replies.All)
		if err != nil {
			return nil, err
		}
		applyCut = queueCommentsAtTheCut(ctx, &sides, replies.All, completing.At, completing.Trees)
	}
	routes := &askRoutes{server: s.server}
	if completing.Routed {
		routes.queued = s.queueRouteRoster(&sides)
	}
	if err := s.readReplySides(ctx, tx, &sides, routes); err != nil {
		if tx != nil || len(replies.All) != 0 {
			return nil, err
		}
		if routes.queued != nil {
			routes.queued.err = err
		} else if ctx.Err() == nil {
			slog.Warn("dispatch: the reply stage of asks without replies failed", "error", err)
		}
	}
	if applySides != nil {
		applySides()
		applyCut()
	}
	return routes, nil
}

// readReplySides sends the stage of the replies' sides. The look-up of the routes stands last in it,
// so where it alone fails every other row was read. A look-up that PostgreSQL does not prepare lets
// none of the stage run, so the stage goes again without it, outside tx, which has ended by then.
func (s *server) readReplySides(ctx context.Context, tx pgx.Tx, sides *pgx.Batch, routes *askRoutes) error {
	if sides.Len() == 0 {
		return nil
	}
	err := s.sendStage(ctx, tx, sides).Close()
	if unprepared, refused := errors.AsType[pgx.ErrPreprocessingBatch](err); refused && unprepared.SQL() == routeRosterQuery {
		routes.queued.err = err
		if tx != nil {
			_ = tx.Rollback(ctx)
		}
		sides.QueuedQueries = slices.DeleteFunc(sides.QueuedQueries, func(queued *pgx.QueuedQuery) bool { return queued.SQL == routeRosterQuery })
		err = s.sendStage(ctx, nil, sides).Close()
	}
	if routes.Failed() && errors.Is(err, routes.queued.err) {
		return nil
	}
	return err
}

type askRoutes struct {
	server *server
	queued *queuedRouteRoster
	known  *routeRoster
}

func (routes *askRoutes) Failed() bool { return routes.queued != nil && routes.queued.err != nil }

func (routes *askRoutes) GiveReach(ctx context.Context, reach *displaymodel.AskReach) {
	if _, atCut := asof.CutFrom(ctx); atCut {
		return
	}
	if routes.known == nil {
		roster, err := routes.queued.finish(ctx, routes.server)
		routes.known = new(routeRosterOrUnknown(ctx, roster, err))
	}
	reach.IssueRouteReach = routes.known.reach(reach.Route)
}

func (s *server) askRouteReachReader(ctx context.Context) func(*displaymodel.AskReach) {
	_, atCut := asof.CutFrom(ctx)
	var roster routeRoster
	loaded := false
	return func(reach *displaymodel.AskReach) {
		if reach.Route == nil || atCut {
			return
		}
		if !loaded {
			roster = s.routeRosterOrUnknown(ctx)
			loaded = true
		}
		reach.IssueRouteReach = roster.reach(reach.Route)
	}
}
