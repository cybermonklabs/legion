package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func scanListedAskEdits(rows pgx.Rows, askIDs []string) (map[string][]model.AskEdit, error) {
	edits := make(map[string][]model.AskEdit, len(askIDs))
	for _, askID := range askIDs {
		edits[askID] = []model.AskEdit{}
	}
	for rows.Next() {
		askID, edit, err := scanAskEdit(rows)
		if err != nil {
			return nil, err
		}
		edits[askID] = append(edits[askID], edit)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("load ask edits: %w", err)
	}
	return edits, nil
}

func scanAskEdit(row pgx.Row) (string, model.AskEdit, error) {
	var askID string
	var previous, editedBy []byte
	var at time.Time
	if err := row.Scan(&askID, &previous, &editedBy, &at); err != nil {
		return "", model.AskEdit{}, fmt.Errorf("scan ask edit: %w", err)
	}
	edit, err := askEditOf(previous, editedBy, at)
	return askID, edit, err
}

func askEditOf(previous, editedBy []byte, at time.Time) (model.AskEdit, error) {
	var edit model.AskEdit
	if err := json.Unmarshal(previous, &edit.Previous); err != nil {
		return model.AskEdit{}, fmt.Errorf("decode ask edit previous: %w", err)
	}
	if err := json.Unmarshal(editedBy, &edit.EditedBy); err != nil {
		return model.AskEdit{}, fmt.Errorf("decode ask edit editor: %w", err)
	}
	edit.At = timestampValue(at)
	return edit, nil
}

func scanListedAskFollowers(rows pgx.Rows, askIDs []string) (map[string][]model.AskFollower, error) {
	followers := make(map[string][]model.AskFollower, len(askIDs))
	for _, askID := range askIDs {
		followers[askID] = []model.AskFollower{}
	}
	for rows.Next() {
		askID, follower, err := scanAskFollower(rows)
		if err != nil {
			return nil, err
		}
		followers[askID] = append(followers[askID], follower)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("load inbox ask followers: %w", err)
	}
	return followers, nil
}

func scanAskFollower(row pgx.Row) (string, model.AskFollower, error) {
	var askID string
	var follower model.AskFollower
	if err := row.Scan(&askID, &follower.SessionID, &follower.Since); err != nil {
		return "", model.AskFollower{}, fmt.Errorf("scan inbox ask follower: %w", err)
	}
	return askID, follower, nil
}

type askThreadParts struct {
	replies   []model.Comment
	edits     []model.AskEdit
	followers []model.AskFollower
	reach     askReach
}

func shapeAskThread(parts askThreadParts, reader *displayTreeReader) askThread {
	return askThread{
		Replies:   shapedComments(parts.replies, reader),
		Edits:     askEditReads(parts.edits, reader),
		Answers:   []displaymodel.AskAnswerWithTree{},
		Followers: parts.followers,
		askReach:  parts.reach,
	}
}

type listedAskThreadRows struct {
	includeAnswers bool
	replies        []model.Comment
	spans          map[string][2]int
	edits          map[string][]model.AskEdit
	followers      map[string][]model.AskFollower
	reaches        map[string]askReach
	answers        map[string][]model.AskAnswer
	routes         *askRoutes
}

func queueListedAskThreads(ctx context.Context, b *pgx.Batch, ids []string, thread *listedAskThreadRows) {
	b.Queue(inboxsql.AskReplyChains, ids).Query(thread.scanReplies)
	b.Queue(inboxsql.AskEdits(ctx), ids).Query(func(rows pgx.Rows) error {
		var err error
		thread.edits, err = scanListedAskEdits(rows, ids)
		return err
	})
	b.Queue(inboxsql.AskFollowers, ids).Query(func(rows pgx.Rows) error {
		var err error
		thread.followers, err = scanListedAskFollowers(rows, ids)
		return err
	})
	queueAskReaches(b, ids, &thread.reaches)
	if thread.includeAnswers {
		queueAskAnswersByAsk(ctx, b, ids, &thread.answers)
	}
}

func (s *server) completeListedAskThreads(ctx context.Context, tx pgx.Tx, who model.Actor, ids []string, rows *listedAskThreadRows, trees bool) error {
	var places []string
	if _, atCut := asof.CutFrom(ctx); atCut {
		places = make([]string, len(rows.replies))
		at := elementsOf("")
		for index, id := range ids {
			thread := at(index) + "/thread"
			leaveOutRouteReach(ctx, rows.reaches[id].Route, thread)
			reply := elementsOf(thread + "/replies")
			span := rows.spans[id]
			for i := span[0]; i < span[1]; i++ {
				places[i] = reply(i - span[0])
			}
		}
	}
	routes, err := s.readAskThreadSides(ctx, tx, who, rows.replies, true, rows.reaches, func(index int) string { return places[index] }, trees)
	if err != nil {
		return err
	}
	if tx != nil {
		rows.routes = routes
		return nil
	}
	routes.resolve(ctx, s)
	return nil
}

func (rows *listedAskThreadRows) routeLookup() *askRoutes {
	if rows == nil {
		return nil
	}
	return rows.routes
}

func (rows *listedAskThreadRows) parts(id string) askThreadParts {
	span := rows.spans[id]
	replies := []model.Comment{}
	if span[0] != span[1] {
		replies = rows.replies[span[0]:span[1]:span[1]]
	}
	return askThreadParts{
		replies:   replies,
		edits:     rows.edits[id],
		followers: rows.followers[id],
		reach:     rows.reaches[id],
	}
}

func (rows *listedAskThreadRows) shape(id string, reader *displayTreeReader) askThread {
	thread := shapeAskThread(rows.parts(id), reader)
	if rows.answers != nil {
		thread.Answers = askAnswerReads(rows.answers[id], reader)
	}
	return thread
}

type singleAskThreadRows struct {
	replies   []model.Comment
	edits     []model.AskEdit
	rewrite   *model.TextRewrite
	answers   map[string][]model.AskAnswer
	followers []model.AskFollower
	reaches   map[string]askReach
}

func queueSingleAskThread(ctx context.Context, b *pgx.Batch, id string, thread *singleAskThreadRows) {
	ids := []string{id}
	thread.replies = []model.Comment{}
	queueReplyChain(b, "ask_id", id, &thread.replies)
	queueAskEditsAndRewrite(ctx, b, id, &thread.edits, &thread.rewrite)
	queueAskAnswersByAsk(ctx, b, ids, &thread.answers)
	asks.QueueFollowers(b, id, &thread.followers)
	queueAskReaches(b, ids, &thread.reaches)
}

func (s *server) completeSingleAskThread(ctx context.Context, who model.Actor, id string, rows *singleAskThreadRows, trees bool) error {
	if _, atCut := asof.CutFrom(ctx); atCut {
		leaveOutRouteReach(ctx, rows.reaches[id].Route, "")
	}
	routes, err := s.readAskThreadSides(ctx, nil, who, rows.replies, false, rows.reaches, elementsOf("/replies"), trees)
	if err != nil {
		return err
	}
	routes.resolve(ctx, s)
	return nil
}

type askRoutes struct {
	reaches map[string]askReach
	roster  *queuedRouteRoster
}

func (routes *askRoutes) failed() bool {
	return routes != nil && routes.roster != nil && routes.roster.err != nil
}

func (routes *askRoutes) resolve(ctx context.Context, s *server) {
	if routes == nil {
		return
	}
	roster, err := routes.roster.finish(ctx, s)
	if err == nil && roster.fieldsVisible == nil {
		roster, err = s.routeRosterForViewer(ctx, roster, &routeSelection{routes: func(yield func(*string) bool) {
			for _, reach := range routes.reaches {
				if !yield(reach.Route) {
					return
				}
			}
		}})
	}
	roster = routeRosterOrUnknown(ctx, roster, err)
	for id, reach := range routes.reaches {
		reach.IssueRouteReach = roster.reach(reach.Route)
		routes.reaches[id] = reach
	}
}

func (s *server) askRosterScope(ctx context.Context, reaches map[string]askReach) rosterAskScope {
	if s.deps.Envoy == nil || s.deps.ListenerRosterUncached {
		return rosterAskScope{}
	}
	viewer, err := s.requestViewer(ctx)
	if err != nil {
		return rosterAskScope{}
	}
	scope := rosterAskScope{viewer: access.VisibilityArgument(viewer)}
	seen := make(map[string]bool)
	for _, reach := range reaches {
		if reach.Route == nil || seen[*reach.Route] {
			continue
		}
		seen[*reach.Route] = true
		route, err := model.ParseRoute(*reach.Route)
		if err != nil {
			continue
		}
		switch route.Kind {
		case "session":
			scope.sessions = append(scope.sessions, route.ID)
		case "role":
			scope.roles = append(scope.roles, route.ID)
		}
	}
	return scope
}

func (s *server) readAskThreadSides(ctx context.Context, tx pgx.Tx, who model.Actor, replies []model.Comment, page bool, reaches map[string]askReach, at func(int) string, trees bool) (*askRoutes, error) {
	_, atCut := asof.CutFrom(ctx)
	routed := false
	if !atCut {
		for _, reach := range reaches {
			if reach.Route != nil {
				routed = true
				break
			}
		}
	}
	var sides pgx.Batch
	var applySides func()
	var applyCut func() map[string]bool
	if page || len(replies) != 0 {
		var err error
		applySides, err = queueCommentSideTables(ctx, &sides, who, &who, replies)
		if err != nil {
			return nil, err
		}
		applyCut = queueCommentsAtTheCut(ctx, &sides, replies, at, trees)
	}
	var routes *askRoutes
	var roster *queuedRouteRoster
	if routed {
		roster = s.queueRouteRoster(&sides, s.askRosterScope(ctx, reaches))
		routes = &askRoutes{reaches: reaches, roster: roster}
	}
	if sides.Len() != 0 {
		err := s.sendStage(ctx, tx, &sides).Close()
		var unprepared pgx.ErrPreprocessingBatch
		if errors.As(err, &unprepared) && unprepared.SQL() == routeRosterQuery {
			roster.err = err
			if tx != nil {
				_ = tx.Rollback(ctx)
			}
			sides.QueuedQueries = sides.QueuedQueries[:sides.Len()-1]
			err = s.sendStage(ctx, nil, &sides).Close()
		}
		switch {
		case err == nil, routes.failed() && errors.Is(err, roster.err):
		case tx != nil || len(replies) != 0:
			return nil, err
		case roster != nil:
			roster.err = err
		case ctx.Err() == nil:
			slog.Warn("dispatch: the reply stage of asks without replies failed", "error", err)
		}
	}
	if applySides != nil {
		applySides()
	}
	if applyCut != nil {
		applyCut()
	}
	return routes, nil
}

func (s *server) askRouteReachReader(ctx context.Context, routes iter.Seq[*string]) func(*askReach) {
	_, atCut := asof.CutFrom(ctx)
	var roster routeRoster
	loaded := false
	return func(reach *askReach) {
		if reach.Route == nil || atCut {
			return
		}
		if !loaded {
			roster = s.routeRosterOrUnknown(ctx, &routeSelection{routes: routes})
			loaded = true
		}
		reach.IssueRouteReach = roster.reach(reach.Route)
	}
}

func (rows *singleAskThreadRows) shape(id string, reader *displayTreeReader) askThread {
	return askThread{
		Replies:   shapedComments(rows.replies, reader),
		Edits:     askEditReads(rows.edits, reader),
		Answers:   askAnswerReads(rows.answers[id], reader),
		Followers: rows.followers,
		askReach:  rows.reaches[id],
	}
}

func queueAskReaches(b *pgx.Batch, askIDs []string, reaches *map[string]askReach) {
	b.Queue(inboxsql.AskReaches, askIDs).Query(func(rows pgx.Rows) error {
		var err error
		*reaches, err = readAskReaches(rows, askIDs)
		return err
	})
}

func readAskReaches(rows pgx.Rows, askIDs []string) (map[string]askReach, error) {
	reaches := make(map[string]askReach, len(askIDs))
	for rows.Next() {
		askID, reach, err := scanAskReach(rows)
		if err != nil {
			return nil, err
		}
		reaches[askID] = reach
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("load ask reach: %w", err)
	}
	return reaches, nil
}

func scanAskReach(row pgx.Row) (string, askReach, error) {
	var askID string
	var reach askReach
	if err := row.Scan(&askID, &reach.Claimant, &reach.Route); err != nil {
		return "", askReach{}, fmt.Errorf("scan ask reach: %w", err)
	}
	return askID, reach, nil
}

func (thread *listedAskThreadRows) scanReplies(rows pgx.Rows) error {
	thread.spans = map[string][2]int{}
	var previous string
	for rows.Next() {
		var askID string
		comment, err := scanComment(rows, &askID)
		if err != nil {
			return fmt.Errorf("scan inbox ask reply: %w", err)
		}
		span := thread.spans[askID]
		if previous != askID {
			span[0] = len(thread.replies)
			previous = askID
		}
		thread.replies = append(thread.replies, comment)
		span[1] = len(thread.replies)
		thread.spans[askID] = span
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("load inbox ask replies: %w", err)
	}
	return nil
}
