package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Every read behind an ask card's initial data: the orchestrator, its reply chain, and the
// per-ask edits, followers and reach (claimant, route and route holder). An Inbox card and an
// issue's ask list render from the same reads, each batched over every ask on the page.
// `inboxsql.AskReplyChains` stays beside `inboxsql.CommentThreadColumns`, the columns of the other
// recursion over `comments`, so the two can be read against each other; query_plan_test.go pins
// both.

// scanListedAskEdits reads inboxsql.AskEdits' rows keyed by ask id; an ask never edited gets an
// empty slice.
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

// scanAskEdit reads one row of inboxsql.AskEdits: the ask it rewords and the rewording.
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

// askEditOf decodes one rewording of an ask from its ask.edited event: the wording the edit
// replaced, who edited, and when.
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

// scanListedAskFollowers reads inboxsql.AskFollowers' rows keyed by ask id; an ask nobody follows
// gets an empty slice.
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

// scanAskFollower reads one row of inboxsql.AskFollowers: the ask and one session following it.
func scanAskFollower(row pgx.Row) (string, model.AskFollower, error) {
	var askID string
	var follower model.AskFollower
	if err := row.Scan(&askID, &follower.SessionID, &follower.Since); err != nil {
		return "", model.AskFollower{}, fmt.Errorf("scan inbox ask follower: %w", err)
	}
	return askID, follower, nil
}

// askThreadParts is what an ask card's thread is shaped from (shapeAskThread): its reply chain,
// each reply with its mentions, attempts and block, its rewordings, its followers, and its claimant
// and route, with no route's reach yet.
type askThreadParts struct {
	replies   []model.Comment
	edits     []model.AskEdit
	followers []model.AskFollower
	reach     askReach
}

// shapeAskThread is an ask card's thread from its parts: the replies and the rewordings shaped over
// the request's reader, so their texts ride in that one read of the table, no answers (an Inbox row
// is an open ask), the followers, and the claimant and route with no live reach yet.
func shapeAskThread(parts askThreadParts, reader *displayTreeReader) askThread {
	return askThread{
		Replies:   shapedComments(parts.replies, reader),
		Edits:     askEditReads(parts.edits, reader),
		Answers:   []displaymodel.AskAnswerWithTree{},
		Followers: parts.followers,
		askReach:  parts.reach,
	}
}

// listedAskThreadRows holds the threads of a page of asks, read in two stages: its first stage
// (queueListedAskThreads) reads every thread's replies, rewordings, followers and reach, and the
// answers where the list carries them, and its second the replies' side tables
// (completeListedAskThreads).
type listedAskThreadRows struct {
	includeAnswers bool
	replies        []model.Comment
	spans          map[string][2]int
	edits          map[string][]model.AskEdit
	followers      map[string][]model.AskFollower
	reaches        map[string]askReach
	answers        map[string][]model.AskAnswer
}

// queueListedAskThreads reads all threads on a page together. The Inbox does not
// read answers: it lists open asks and has always given them an empty answer list.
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

// completeListedAskThreads reads the listed threads' second stage (readAskThreadSides).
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
	return s.readAskThreadSides(ctx, tx, who, rows.replies, rows.reaches, func(index int) string { return places[index] }, trees)
}

// resolveRoutes reads each routed thread's reach, for a read whose second stage ran on a
// transaction and so read no roster (readAskThreadSides). Call it once that transaction has
// ended, since askRouteReachReader may call the listener and store its answer.
func (rows *listedAskThreadRows) resolveRoutes(resolve func(*askReach)) {
	if rows == nil {
		return
	}
	for id, reach := range rows.reaches {
		resolve(&reach)
		rows.reaches[id] = reach
	}
}

// parts is the parts the thread of the ask id is shaped from (shapeAskThread).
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

// shape is the thread of the ask id, with its answers where the list read them.
func (rows *listedAskThreadRows) shape(id string, reader *displayTreeReader) askThread {
	thread := shapeAskThread(rows.parts(id), reader)
	if rows.answers != nil {
		thread.Answers = askAnswerReads(rows.answers[id], reader)
	}
	return thread
}

// singleAskThreadRows holds the data from the two stages of a single-ask thread, and the ask's
// rewrite, which the statement that reads its edits gives (queueAskEditsAndRewrite).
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
	return s.readAskThreadSides(ctx, nil, who, rows.replies, rows.reaches, elementsOf("/replies"), trees)
}

// readAskThreadSides reads the replies' side tables in one stage. On the pool (tx nil) the stored
// roster goes last in that stage, and each routed reach is read from it once the batch has
// released its connection, since only then may the roster reader call the listener. On tx it
// queues no roster, since a failed read of it would end tx: tx's caller reads the routes once tx
// has ended (listedAskThreadRows.resolveRoutes, or shapeInboxAsks for the Inbox).
func (s *server) readAskThreadSides(ctx context.Context, tx pgx.Tx, who model.Actor, replies []model.Comment, reaches map[string]askReach, at func(int) string, trees bool) error {
	_, atCut := asof.CutFrom(ctx)
	routed := false
	if !atCut && tx == nil {
		for _, reach := range reaches {
			if reach.Route != nil {
				routed = true
				break
			}
		}
	}
	// The side tables and the cut's omissions are queued for a thread with no reply too, so the
	// stage's statements, each an exchange of its own at a cut, do not depend on the replies.
	var sides pgx.Batch
	applySides, err := queueCommentSideTables(ctx, &sides, who, replies)
	if err != nil {
		return err
	}
	applyCut := queueCommentsAtTheCut(ctx, &sides, replies, at, trees)
	var roster *queuedRouteRoster
	if routed {
		roster = s.queueRouteRoster(&sides)
	}
	if err := s.sendStage(ctx, tx, &sides).Close(); err != nil && (roster == nil || roster.err == nil || !errors.Is(err, roster.err)) {
		return err
	}
	applySides()
	applyCut()
	if routed {
		got, err := roster.finish(ctx, s)
		got = routeRosterOrUnknown(ctx, got, err)
		for id, reach := range reaches {
			reach.IssueRouteReach = got.reach(reach.Route)
			reaches[id] = reach
		}
	}
	return nil
}

// askRouteReachReader reads a reach's route status from one roster for the whole response, read
// the first time a routed reach asks for it and not at a cut. Call it only once the read's
// database connection is released.
func (s *server) askRouteReachReader(ctx context.Context) func(*askReach) {
	_, atCut := asof.CutFrom(ctx)
	var roster routeRoster
	loaded := false
	return func(reach *askReach) {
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

// readAskReaches reads inboxsql.AskReaches' rows keyed by ask id; an ask the statement does not
// find keeps the zero askReach.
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

// scanAskReach reads one row of inboxsql.AskReaches: the ask, its claimant and its route.
func scanAskReach(row pgx.Row) (string, askReach, error) {
	var askID string
	var reach askReach
	if err := row.Scan(&askID, &reach.Claimant, &reach.Route); err != nil {
		return "", askReach{}, fmt.Errorf("scan ask reach: %w", err)
	}
	return askID, reach, nil
}

// scanReplies reads inboxsql.AskReplyChains' rows, which group replies by ask, oldest first in
// each, into one slice, so the next stage can hydrate them in place.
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
