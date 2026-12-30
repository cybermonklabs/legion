package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func ScanListedAskEdits(rows pgx.Rows, askIDs []string) (map[string][]model.AskEdit, error) {
	edits := make(map[string][]model.AskEdit, len(askIDs))
	for _, askID := range askIDs {
		edits[askID] = []model.AskEdit{}
	}
	for rows.Next() {
		askID, edit, err := ScanAskEdit(rows)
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

func ScanAskEdit(row pgx.Row) (string, model.AskEdit, error) {
	var askID string
	var previous, editedBy []byte
	var at time.Time
	if err := row.Scan(&askID, &previous, &editedBy, &at); err != nil {
		return "", model.AskEdit{}, fmt.Errorf("scan ask edit: %w", err)
	}
	edit, err := AskEditOf(previous, editedBy, at)
	return askID, edit, err
}

func AskEditOf(previous, editedBy []byte, at time.Time) (model.AskEdit, error) {
	var edit model.AskEdit
	if err := json.Unmarshal(previous, &edit.Previous); err != nil {
		return model.AskEdit{}, fmt.Errorf("decode ask edit previous: %w", err)
	}
	if err := json.Unmarshal(editedBy, &edit.EditedBy); err != nil {
		return model.AskEdit{}, fmt.Errorf("decode ask edit editor: %w", err)
	}
	edit.At = TimestampValue(at)
	return edit, nil
}

func scanListedAskFollowers(rows pgx.Rows, askIDs []string) (map[string][]model.AskFollower, error) {
	followers := make(map[string][]model.AskFollower, len(askIDs))
	for _, askID := range askIDs {
		followers[askID] = []model.AskFollower{}
	}
	for rows.Next() {
		askID, follower, err := ScanAskFollower(rows)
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

func ScanAskFollower(row pgx.Row) (string, model.AskFollower, error) {
	var askID string
	var follower model.AskFollower
	if err := row.Scan(&askID, &follower.SessionID, &follower.Since); err != nil {
		return "", model.AskFollower{}, fmt.Errorf("scan inbox ask follower: %w", err)
	}
	return askID, follower, nil
}

type AskThreadParts struct {
	Replies   []model.Comment     `json:"-" dispatch:"private"`
	Edits     []model.AskEdit     `json:"-" dispatch:"private"`
	Followers []model.AskFollower `json:"-" dispatch:"private"`
	Reach     AskReach            `json:"-" dispatch:"private"`
}

func shapeAskThread(parts AskThreadParts, reader *DisplayTreeReader) AskThread {
	return AskThread{
		Replies:   ShapedComments(parts.Replies, reader),
		Edits:     AskEditReads(parts.Edits, reader),
		Answers:   []displaymodel.AskAnswerWithTree{},
		Followers: parts.Followers,
		AskReach:  parts.Reach,
	}
}

type ListedAskThreadRows struct {
	IncludeAnswers bool `json:"-" dispatch:"private"`
	replies        []model.Comment
	spans          map[string][2]int
	edits          map[string][]model.AskEdit
	followers      map[string][]model.AskFollower
	reaches        map[string]AskReach
	answers        map[string][]model.AskAnswer
	Routes         *askRoutes `json:"-" dispatch:"private"`
	RoutesRefused  error      `json:"-" dispatch:"private"`
}

func queueListedAskThreads(ctx context.Context, b *pgx.Batch, ids []string, thread *ListedAskThreadRows) {
	b.Queue(inboxsql.AskReplyChains, ids).Query(thread.scanReplies)
	b.Queue(inboxsql.AskEdits(ctx), ids).Query(func(rows pgx.Rows) error {
		var err error
		thread.edits, err = ScanListedAskEdits(rows, ids)
		return err
	})
	b.Queue(inboxsql.AskFollowers, ids).Query(func(rows pgx.Rows) error {
		var err error
		thread.followers, err = scanListedAskFollowers(rows, ids)
		return err
	})
	QueueAskReaches(b, ids, &thread.reaches)
	if thread.IncludeAnswers {
		QueueAskAnswersByAsk(ctx, b, ids, &thread.answers)
	}
}

func (s *Server) CompleteListedAskThreads(ctx context.Context, tx pgx.Tx, who model.Actor, ids []string, rows *ListedAskThreadRows, trees bool) error {
	var places []string
	if _, atCut := asof.CutFrom(ctx); atCut {
		places = make([]string, len(rows.replies))
		at := ElementsOf("")
		for index, id := range ids {
			thread := at(index) + "/thread"
			LeaveOutRouteReach(ctx, rows.reaches[id].Route, thread)
			reply := ElementsOf(thread + "/replies")
			span := rows.spans[id]
			for i := span[0]; i < span[1]; i++ {
				places[i] = reply(i - span[0])
			}
		}
	}
	routes, err := s.ReadAskThreadSides(ctx, tx, who, rows.replies, true, rows.reaches, rows.RoutesRefused, func(index int) string { return places[index] }, trees)
	if err != nil {
		return err
	}
	if tx != nil {
		rows.Routes = routes
		return nil
	}
	routes.Resolve(ctx, s)
	return nil
}

func (rows *ListedAskThreadRows) RouteLookup() *askRoutes {
	if rows == nil {
		return nil
	}
	return rows.Routes
}

func (rows *ListedAskThreadRows) Parts(id string) AskThreadParts {
	span := rows.spans[id]
	replies := []model.Comment{}
	if span[0] != span[1] {
		replies = rows.replies[span[0]:span[1]:span[1]]
	}
	return AskThreadParts{
		Replies:   replies,
		Edits:     rows.edits[id],
		Followers: rows.followers[id],
		Reach:     rows.reaches[id],
	}
}

func (rows *ListedAskThreadRows) Shape(id string, reader *DisplayTreeReader) AskThread {
	thread := shapeAskThread(rows.Parts(id), reader)
	if rows.answers != nil {
		thread.Answers = AskAnswerReads(rows.answers[id], reader)
	}
	return thread
}

type askRoutes struct {
	reaches map[string]AskReach
	roster  *queuedRouteRoster
}

func (routes *askRoutes) Failed() bool {
	return routes != nil && routes.roster != nil && routes.roster.err != nil
}

func (routes *askRoutes) Resolve(ctx context.Context, s *Server) {
	if routes == nil {
		return
	}
	roster, err := routes.roster.finish(ctx, s, false)
	roster = RouteRosterOrUnknown(ctx, roster, err)
	for id, reach := range routes.reaches {
		reach.IssueRouteReach = roster.Reach(reach.Route)
		routes.reaches[id] = reach
	}
}

func routeLookupRefused(err error) bool {
	var unprepared pgx.ErrPreprocessingBatch
	return errors.As(err, &unprepared) && unprepared.SQL() == routeRosterQuery
}

func AgainWithoutRefusedRoutes(read func(routesRefused error) error) error {
	err := read(nil)
	if routeLookupRefused(err) {
		return read(err)
	}
	return err
}

func (s *Server) ReadAskThreadSides(ctx context.Context, tx pgx.Tx, who model.Actor, replies []model.Comment, page bool, reaches map[string]AskReach, routesRefused error, at func(int) string, trees bool) (*askRoutes, error) {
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
		applySides, err = QueueCommentSideTables(ctx, &sides, who, &who, replies)
		if err != nil {
			return nil, err
		}
		applyCut = QueueCommentsAtTheCut(ctx, &sides, replies, at, trees)
	}
	var routes *askRoutes
	var roster *queuedRouteRoster
	if routed {
		if routesRefused == nil {
			roster = s.QueueRouteRoster(&sides)
		} else {
			roster = &queuedRouteRoster{err: routesRefused}
		}
		routes = &askRoutes{reaches: reaches, roster: roster}
	}
	if sides.Len() != 0 {
		err := s.SendStage(ctx, tx, &sides).Close()
		if tx == nil && routeLookupRefused(err) {
			roster.err = err
			sides.QueuedQueries = slices.DeleteFunc(sides.QueuedQueries, func(queued *pgx.QueuedQuery) bool { return queued.SQL == routeRosterQuery })
			err = s.SendStage(ctx, nil, &sides).Close()
		}
		switch {
		case err == nil, routes.Failed() && errors.Is(err, roster.err):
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

func QueueAskReaches(b *pgx.Batch, askIDs []string, reaches *map[string]AskReach) {
	b.Queue(inboxsql.AskReaches, askIDs).Query(func(rows pgx.Rows) error {
		var err error
		*reaches, err = readAskReaches(rows, askIDs)
		return err
	})
}

func readAskReaches(rows pgx.Rows, askIDs []string) (map[string]AskReach, error) {
	reaches := make(map[string]AskReach, len(askIDs))
	for rows.Next() {
		askID, reach, err := ScanAskReach(rows)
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

func ScanAskReach(row pgx.Row) (string, AskReach, error) {
	var askID string
	var reach AskReach
	if err := row.Scan(&askID, &reach.Claimant, &reach.Route); err != nil {
		return "", AskReach{}, fmt.Errorf("scan ask reach: %w", err)
	}
	return askID, reach, nil
}

func (thread *ListedAskThreadRows) scanReplies(rows pgx.Rows) error {
	thread.spans = map[string][2]int{}
	var previous string
	for rows.Next() {
		var askID string
		comment, err := ScanComment(rows, &askID)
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
