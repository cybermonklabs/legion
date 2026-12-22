package api

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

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

// loadAskEditsByAsk reads every rewording of each listed ask back from its ask.edited events,
// oldest first, keyed by ask id; an ask never edited gets an empty slice. It reads the events
// inboxsql.AskEventsSource gives, so a read at a cut reads each ask's events through that ask's
// own index.
func (s *server) loadAskEditsByAsk(ctx context.Context, q queryer, askIDs []string) (map[string][]model.AskEdit, error) {
	edits := make(map[string][]model.AskEdit, len(askIDs))
	for _, askID := range askIDs {
		edits[askID] = []model.AskEdit{}
	}
	rows, err := q.Query(ctx, inboxsql.AskEdits(ctx), askIDs)
	if err != nil {
		return nil, fmt.Errorf("load ask edits: %w", err)
	}
	defer rows.Close()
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

func (s *server) loadInboxAskFollowers(ctx context.Context, q queryer, askIDs []string) (map[string][]model.AskFollower, error) {
	followers := make(map[string][]model.AskFollower, len(askIDs))
	for _, askID := range askIDs {
		followers[askID] = []model.AskFollower{}
	}
	rows, err := q.Query(ctx, inboxsql.AskFollowers, askIDs)
	if err != nil {
		return nil, fmt.Errorf("load inbox ask followers: %w", err)
	}
	defer rows.Close()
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

// readAskThreadParts reads the parts of each listed ask's card thread, for the Inbox and for an
// issue's ask list. Both write paths normalise a reply under an ask to that ask's ask_id, so the
// recursive reply_to walk only picks up rows a pre-0043 server wrote or is still draining; it
// matches loadReplyChain exactly either way. Answers are not among the reads: an Inbox row is an
// open ask and can have none, so a caller that does want them (an issue's ask list asked for a
// thread) merges loadAskAnswersByAsk over the same ask ids itself rather than making every
// Inbox load scan `events` for answers that cannot exist. The replies' blocks are read for who.
func (s *server) readAskThreadParts(ctx context.Context, q queryer, who model.Actor, askIDs []string) (map[string]askThreadParts, error) {
	parts := make(map[string]askThreadParts, len(askIDs))
	for _, askID := range askIDs {
		parts[askID] = askThreadParts{replies: []model.Comment{}, edits: []model.AskEdit{}, followers: []model.AskFollower{}}
	}
	if len(askIDs) == 0 {
		return parts, nil
	}

	replies, err := s.loadInboxAskReplyChains(ctx, q, who, askIDs)
	if err != nil {
		return nil, err
	}
	edits, err := s.loadAskEditsByAsk(ctx, q, askIDs)
	if err != nil {
		return nil, err
	}
	followers, err := s.loadInboxAskFollowers(ctx, q, askIDs)
	if err != nil {
		return nil, err
	}
	reaches, err := scanAskReaches(ctx, q, askIDs)
	if err != nil {
		return nil, err
	}
	for askID := range parts {
		parts[askID] = askThreadParts{replies: replies[askID], edits: edits[askID], followers: followers[askID], reach: reaches[askID]}
	}
	return parts, nil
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

// readAskThreads batches the data each ask card renders. It does not consult the live roster.
func (s *server) readAskThreads(ctx context.Context, q queryer, who model.Actor, askIDs []string, reader *displayTreeReader) (map[string]askThread, error) {
	parts, err := s.readAskThreadParts(ctx, q, who, askIDs)
	if err != nil {
		return nil, err
	}
	threads := make(map[string]askThread, len(parts))
	for askID, part := range parts {
		threads[askID] = shapeAskThread(part, reader)
	}
	return threads, nil
}

// loadAskThreads also fills live route reach for callers that read outside a transaction.
func (s *server) loadAskThreads(ctx context.Context, who model.Actor, askIDs []string, reader *displayTreeReader) (map[string]askThread, error) {
	threads, err := s.readAskThreads(ctx, s.deps.Store.Pool, who, askIDs, reader)
	if err != nil {
		return nil, err
	}
	resolveRoute := s.askRouteReachReader(ctx)
	for askID, thread := range threads {
		resolveRoute(&thread.askReach)
		threads[askID] = thread
	}
	return threads, nil
}

// loadAskReaches reads every listed ask's askReach (scanAskReaches) with its route's reach read
// off the roster, for the single-ask read.
func (s *server) loadAskReaches(ctx context.Context, askIDs []string) (map[string]askReach, error) {
	reaches, err := scanAskReaches(ctx, s.deps.Store.Pool, askIDs)
	if err != nil {
		return nil, err
	}
	resolveRoute := s.askRouteReachReader(ctx)
	for askID, reach := range reaches {
		resolveRoute(&reach)
		reaches[askID] = reach
	}
	return reaches, nil
}

// Ask readers call this only after releasing their database connection. The first routed ask
// needs a live roster; the rest of the response can reuse it.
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

// scanAskReaches reads every listed ask's claimant and route in one query and returns with the
// pooled connection released; an empty id or route is none. A project document's ask joins no
// issue, and an ask the query does not find keeps the zero askReach, so every key is null.
func scanAskReaches(ctx context.Context, q queryer, askIDs []string) (map[string]askReach, error) {
	reaches := make(map[string]askReach, len(askIDs))
	rows, err := q.Query(ctx, inboxsql.AskReaches, askIDs)
	if err != nil {
		return nil, fmt.Errorf("load ask reach: %w", err)
	}
	defer rows.Close()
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

// loadInboxAskReplyChains groups inboxsql.AskReplyChains's rows by the ask each belongs to,
// preserving the query's order within a thread, each reply's block read for who and each reply
// naming the document its body resolves against for who (hydrateCommentReads). The Inbox and an
// issue's ask list with ?thread=1 read their threads through it.
func (s *server) loadInboxAskReplyChains(ctx context.Context, q queryer, who model.Actor, askIDs []string) (map[string][]model.Comment, error) {
	replies := make(map[string][]model.Comment, len(askIDs))
	for _, askID := range askIDs {
		replies[askID] = []model.Comment{}
	}
	rows, err := q.Query(ctx, inboxsql.AskReplyChains, askIDs)
	if err != nil {
		return nil, fmt.Errorf("load inbox ask replies: %w", err)
	}
	defer rows.Close()
	type threadedComment struct {
		askID   string
		comment model.Comment
	}
	comments := []threadedComment{}
	for rows.Next() {
		var askID string
		comment, err := scanComment(rows, &askID)
		if err != nil {
			return nil, fmt.Errorf("scan inbox ask reply: %w", err)
		}
		comments = append(comments, threadedComment{askID: askID, comment: comment})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("load inbox ask replies: %w", err)
	}
	unhydrated := make([]model.Comment, len(comments))
	for index := range comments {
		unhydrated[index] = comments[index].comment
	}
	hydrated, err := s.hydrateCommentReads(ctx, q, who, who, unhydrated)
	if err != nil {
		return nil, fmt.Errorf("hydrate inbox ask replies: %w", err)
	}
	for index := range hydrated {
		replies[comments[index].askID] = append(replies[comments[index].askID], hydrated[index])
	}
	return replies, nil
}
