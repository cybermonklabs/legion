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
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Every read behind an ask card's initial data: the orchestrator, its reply chain, and the
// per-ask edits, followers and reach (claimant, route and route holder). An Inbox card and an
// issue's ask list render from the same reads, each batched over every ask on the page.
// `inboxAskReplyChainsQuery` stays in comment_queries.go with `replyChainQuery`, the other
// recursion over `comments`, so the two can be read against each other; query_plan_test.go pins
// both from there.

// askEditsStatement reads every rewording of the asks whose ids $1 holds (text[]) from their
// ask.edited events, oldest first by ask, from the events askEventsSource gives at the time ctx
// carries, so a read at a cut reads each ask's events through that ask's own index.
func askEditsStatement(ctx context.Context) string {
	from, filter := askEventsSource(ctx)
	return `
		select e.payload->>'id', e.payload->'previous', e.payload->'edited_by', e.created_at
		from ` + from + `
		where e.type = 'ask.edited' and ` + filter + `
		order by e.payload->>'id', e.id
	`
}

// scanListedAskEdits reads askEditsStatement's rows keyed by ask id; an ask never edited gets an
// empty slice.
func scanListedAskEdits(rows pgx.Rows, askIDs []string) (map[string][]model.AskEdit, error) {
	edits := make(map[string][]model.AskEdit, len(askIDs))
	for _, askID := range askIDs {
		edits[askID] = []model.AskEdit{}
	}
	for rows.Next() {
		var askID string
		var previous, editedBy []byte
		var at time.Time
		if err := rows.Scan(&askID, &previous, &editedBy, &at); err != nil {
			return nil, fmt.Errorf("scan ask edit: %w", err)
		}
		edit, err := askEditOf(previous, editedBy, at)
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

const inboxAskFollowersQuery = `
		select ask_id::text, session_id, since
		from ask_followers
		where ask_id = any($1::uuid[])
		order by ask_id, since, session_id
	`

func scanListedAskFollowers(rows pgx.Rows, askIDs []string) (map[string][]model.AskFollower, error) {
	followers := make(map[string][]model.AskFollower, len(askIDs))
	for _, askID := range askIDs {
		followers[askID] = []model.AskFollower{}
	}
	for rows.Next() {
		var askID string
		var follower model.AskFollower
		if err := rows.Scan(&askID, &follower.SessionID, &follower.Since); err != nil {
			return nil, fmt.Errorf("scan inbox ask follower: %w", err)
		}
		followers[askID] = append(followers[askID], follower)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("load inbox ask followers: %w", err)
	}
	return followers, nil
}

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
	b.Queue(inboxAskReplyChainsQuery, ids).Query(thread.scanReplies)
	b.Queue(askEditsStatement(ctx), ids).Query(func(rows pgx.Rows) error {
		var err error
		thread.edits, err = scanListedAskEdits(rows, ids)
		return err
	})
	b.Queue(inboxAskFollowersQuery, ids).Query(func(rows pgx.Rows) error {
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

func (rows *listedAskThreadRows) shape(id string, reader *displayTreeReader) askThread {
	span := rows.spans[id]
	replies := []shapedComment{}
	if span[0] != span[1] {
		replies = shapedComments(rows.replies[span[0]:span[1]], reader)
	}
	answers := []displaymodel.AskAnswerWithTree{}
	if rows.answers != nil {
		answers = askAnswerReads(rows.answers[id], reader)
	}
	return askThread{
		Replies:   replies,
		Edits:     askEditReads(rows.edits[id], reader),
		Answers:   answers,
		Followers: rows.followers[id],
		askReach:  rows.reaches[id],
	}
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
// has ended (listedAskThreadRows.resolveRoutes).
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
	var sides pgx.Batch
	var applySides func()
	if len(replies) != 0 {
		var err error
		applySides, err = queueCommentSideTables(&sides, who, replies)
		if err != nil {
			return err
		}
	}
	applyCut := queueCommentsAtTheCut(ctx, &sides, replies, at, trees)
	var roster *queuedRouteRoster
	if routed {
		roster = s.queueRouteRoster(&sides)
	}
	if sides.Len() != 0 {
		err := s.sendStage(ctx, tx, &sides).Close()
		if err != nil && (roster == nil || roster.err == nil || !errors.Is(err, roster.err)) {
			return err
		}
	}
	if applySides != nil {
		applySides()
	}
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

const askReachQuery = `
		select a.id::text,
			case when i.claimed_by->>'kind' = 'session' then nullif(i.claimed_by->>'id', '') end,
			nullif(i.route, '')
		from asks a
		left join issues i on i.key = a.issue_key
		where a.id = any($1::uuid[])
	`

func queueAskReaches(b *pgx.Batch, askIDs []string, reaches *map[string]askReach) {
	b.Queue(askReachQuery, askIDs).Query(func(rows pgx.Rows) error {
		var err error
		*reaches, err = readAskReaches(rows, askIDs)
		return err
	})
}

func readAskReaches(rows pgx.Rows, askIDs []string) (map[string]askReach, error) {
	reaches := make(map[string]askReach, len(askIDs))
	for rows.Next() {
		var askID string
		var reach askReach
		if err := rows.Scan(&askID, &reach.Claimant, &reach.Route); err != nil {
			return nil, fmt.Errorf("scan ask reach: %w", err)
		}
		reaches[askID] = reach
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("load ask reach: %w", err)
	}
	return reaches, nil
}

// The chain statement groups replies by ask, then sorts them oldest first.
// Keep its rows in one slice so the next stage can hydrate them in place.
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
