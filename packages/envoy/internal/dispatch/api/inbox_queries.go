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
func (s *server) readAskThreadParts(ctx context.Context, who model.Actor, askIDs []string) (map[string]askThreadParts, error) {
	parts := make(map[string]askThreadParts, len(askIDs))
	for _, askID := range askIDs {
		parts[askID] = askThreadParts{replies: []model.Comment{}, edits: []model.AskEdit{}, followers: []model.AskFollower{}}
	}
	if len(askIDs) == 0 {
		return parts, nil
	}
	q := s.deps.Store.Pool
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

// askReachRoster is the listener's roster the reach of the asks' routes is read off: one listener
// read for the whole page (routeRosterOrUnknown), made only when some ask has a route, which
// routed says, and only after the reads that held a pooled connection, so the listener call never
// runs inside a transaction or with a connection held. A listener that is unconfigured or does not
// answer, or a failed read of the stored answer, marks every route's status unknown with a null
// holder and never fails the read, since the ask itself was read. A route whose holder has missed
// its heartbeats reads holder_unresponsive, naming that holder: the ask still reaches it, since
// what is sent to it waits for it.
//
// A read at a cut, which ctx carries, reads the claimant and the route at the cut and no roster,
// which keeps no past state: it answers nil, so each reach holds no status and no holder, and the
// answer leaves both out where the ask has a route (leaveOutRouteReach).
func (s *server) askReachRoster(ctx context.Context, routed bool) *routeRoster {
	if _, atCut := asof.CutFrom(ctx); atCut || !routed {
		return nil
	}
	roster := s.routeRosterOrUnknown(ctx)
	return &roster
}

// shapeAskThread is an ask card's thread from its parts: the replies and the rewordings shaped over
// the request's reader, so their texts ride in that one read of the table, no answers (an Inbox row
// is an open ask), the followers, and the claimant and route with the route's reach read off roster,
// none where roster is nil (askReachRoster).
func shapeAskThread(parts askThreadParts, roster *routeRoster, reader *displayTreeReader) askThread {
	thread := askThread{
		Replies:   shapedComments(parts.replies, reader),
		Edits:     askEditReads(parts.edits, reader),
		Answers:   []displaymodel.AskAnswerWithTree{},
		Followers: parts.followers,
		askReach:  parts.reach,
	}
	if roster != nil {
		thread.IssueRouteReach = roster.reach(thread.Route)
	}
	return thread
}

// loadAskThreads batches the initial data each ask card renders, for an issue's ask list
// (readAskThreadParts, then shapeAskThread). It reads on the pool, never inside a transaction,
// because the reach read ends with a listener call (askReachRoster).
func (s *server) loadAskThreads(ctx context.Context, who model.Actor, askIDs []string, reader *displayTreeReader) (map[string]askThread, error) {
	parts, err := s.readAskThreadParts(ctx, who, askIDs)
	if err != nil {
		return nil, err
	}
	roster := s.askReachRoster(ctx, askThreadsRouted(parts))
	threads := make(map[string]askThread, len(parts))
	for askID, part := range parts {
		threads[askID] = shapeAskThread(part, roster, reader)
	}
	return threads, nil
}

// askThreadsRouted says whether some ask of parts has a route, whose reach needs the roster.
func askThreadsRouted(parts map[string]askThreadParts) bool {
	for _, part := range parts {
		if part.reach.Route != nil {
			return true
		}
	}
	return false
}

// loadAskReaches reads every listed ask's askReach (scanAskReaches) with its route's reach read
// off the roster (askReachRoster), for the single-ask read.
func (s *server) loadAskReaches(ctx context.Context, askIDs []string) (map[string]askReach, error) {
	reaches, err := scanAskReaches(ctx, s.deps.Store.Pool, askIDs)
	if err != nil {
		return nil, err
	}
	routed := false
	for _, reach := range reaches {
		routed = routed || reach.Route != nil
	}
	if roster := s.askReachRoster(ctx, routed); roster != nil {
		for askID, reach := range reaches {
			reach.IssueRouteReach = roster.reach(reach.Route)
			reaches[askID] = reach
		}
	}
	return reaches, nil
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
// preserving the query's order within a thread, each reply's block read for who.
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
	hydrated, err := s.hydrateCommentSideTables(ctx, q, who, unhydrated)
	if err != nil {
		return nil, fmt.Errorf("hydrate inbox ask replies: %w", err)
	}
	for index := range hydrated {
		replies[comments[index].askID] = append(replies[comments[index].askID], hydrated[index])
	}
	return replies, nil
}
