package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Every read behind an ask card's initial data: the orchestrator, its reply chain, and the
// per-ask edits, followers and reach (claimant, route and route holder). An Inbox card and an
// issue's ask list render from the same reads, each over the asks on the page askThreadSlice at a
// time.
// `inboxAskReplyChainsQuery` stays in comment_queries.go with `replyChainQuery`, the other
// recursion over `comments`, so the two can be read against each other; query_plan_test.go pins
// both from there.

// loadAskEditsByAsk reads every rewording of each listed ask back from its ask.edited events,
// oldest first, keyed by ask id; an ask never edited gets an empty slice. It reads the events
// askEventsSource gives, so a read at a cut reads each ask's events through that ask's own index.
func (s *server) loadAskEditsByAsk(ctx context.Context, q queryer, askIDs []string) (map[string][]model.AskEdit, error) {
	edits := make(map[string][]model.AskEdit, len(askIDs))
	for _, askID := range askIDs {
		edits[askID] = []model.AskEdit{}
	}
	from, filter := askEventsSource(ctx)
	rows, err := q.Query(ctx, `
		select e.payload->>'id', e.payload->'previous', e.payload->'edited_by', e.created_at
		from `+from+`
		where e.type = 'ask.edited' and `+filter+`
		order by e.payload->>'id', e.id
	`, askIDs)
	if err != nil {
		return nil, fmt.Errorf("load ask edits: %w", err)
	}
	defer rows.Close()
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

func (s *server) loadInboxAskFollowers(ctx context.Context, q queryer, askIDs []string) (map[string][]model.AskFollower, error) {
	followers := make(map[string][]model.AskFollower, len(askIDs))
	for _, askID := range askIDs {
		followers[askID] = []model.AskFollower{}
	}
	rows, err := q.Query(ctx, `
		select ask_id::text, session_id, since
		from ask_followers
		where ask_id = any($1::uuid[])
		order by ask_id, since, session_id
	`, askIDs)
	if err != nil {
		return nil, fmt.Errorf("load inbox ask followers: %w", err)
	}
	defer rows.Close()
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

// askThreadSlice is how many asks one statement of loadAskThreads's reads names at most, so a
// statement's reads grow with its slice and not with the page. On the recipe's fixture, an Inbox of
// 998 asks, cold (shared buffers emptied, each page read charged at production's 0.687 ms): the
// reach read of all 998 read the whole issues table, 2,456 pages, 1.70 s, and the reply chain 1,651
// pages, 1.16 s. In slices of 100, the worst slice's reply chain read 975 pages, 0.69 s, and the two
// statements that read its replies' blocks 1.06 s in all; the reach read's worst slice took 0.16 s.
// The slices read in all about what one statement over the page read, in more statements; a reply
// chain still grows with the replies its asks hold.
var askThreadSlice = 100

// loadAskThreads batches the initial data each ask card of an issue's ask list renders (the Inbox
// reads its own, readInboxAskThreads). Both write paths normalise a reply under an ask to that
// ask's ask_id, so the recursive reply_to walk only picks up rows a pre-0043 server wrote or is
// still draining; it matches loadReplyChain exactly either way. Answers are not among the reads: an
// Inbox row is an open ask and can have none, so a caller that does want them (an issue's ask list
// asked for a thread) merges loadAskAnswersByAsk over the same ask ids itself rather than making
// every Inbox load scan `events` for answers that cannot exist. The roster is filled once these
// database reads are finished, because the roster may call the listener and write to the store.
// The reads take the asks askThreadSlice at a time, each read of a slice a statement and so a
// transaction of its own.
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

func (s *server) readAskThreads(ctx context.Context, q queryer, who model.Actor, askIDs []string, reader *displayTreeReader) (map[string]askThread, error) {
	rows, err := s.readAskThreadRows(ctx, q, who, askIDs)
	if err != nil {
		return nil, err
	}
	return rows.shape(askIDs, reader), nil
}

// inboxVisibleAsksStatement reads which of the asks $1 names the caller whose credential $2 binds
// may see, by the access filter of the Inbox's list (askProjectVisible).
var inboxVisibleAsksStatement = `
		with ask_visibility as materialized (select ` + access.ResolveArgumentSQL("$2") + ` as arg)
		select a.id::text
		from asks a
		left join issues i on i.key = a.issue_key
		left join artifacts ar on ar.id = a.artifact_id
		where a.id = any($1::uuid[])
		  and ` + askProjectVisible(inboxViewer)

// readInboxAskThreads reads the threads of the Inbox's asks once the list's transaction has
// committed, askThreadSlice asks at a time, each slice in a read-only transaction of its own, so no
// transaction grows with the Inbox. A slice reads at a later moment than the list did, so it keeps
// to what the list could show: it reads the threads of the asks the caller may still see by the
// list's access filter (inboxVisibleAsksStatement), which leaves the thread of an ask whose project
// the caller lost after the list empty, and it leaves out each reply written after listedAt, the
// list's statement time.
func (s *server) readInboxAskThreads(ctx context.Context, who model.Actor, credential []byte, askIDs []string, listedAt time.Time, reader *displayTreeReader) (map[string]askThread, error) {
	rows := newAskThreadRows(len(askIDs))
	for slice := range slices.Chunk(askIDs, askThreadSlice) {
		var read askThreadRows
		err := s.deps.Store.Pool.RunReadOnly(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
			visible, err := inboxVisibleAsks(ctx, tx, credential, slice)
			if err != nil {
				return err
			}
			read, err = s.readAskThreadRows(ctx, tx, who, visible)
			return err
		})
		if err != nil {
			return nil, err
		}
		rows.add(read)
	}
	for askID, replies := range rows.replies {
		rows.replies[askID] = slices.DeleteFunc(replies, func(reply model.Comment) bool { return reply.CreatedAt.After(listedAt) })
	}
	return rows.shape(askIDs, reader), nil
}

// inboxVisibleAsks reads which of askIDs the caller whose credential binds may see
// (inboxVisibleAsksStatement).
func inboxVisibleAsks(ctx context.Context, q queryer, credential []byte, askIDs []string) ([]string, error) {
	rows, err := q.Query(ctx, inboxVisibleAsksStatement, askIDs, credential)
	if err != nil {
		return nil, fmt.Errorf("read the asks the caller may see: %w", err)
	}
	visible, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the asks the caller may see: %w", err)
	}
	return visible, nil
}

// askThreadRows is what the reads behind the threads of a list of asks give, by ask id, before
// the threads are shaped (shape). An ask the reads did not reach has no entry.
type askThreadRows struct {
	replies   map[string][]model.Comment
	edits     map[string][]model.AskEdit
	followers map[string][]model.AskFollower
	reaches   map[string]askReach
}

func newAskThreadRows(size int) askThreadRows {
	return askThreadRows{
		replies:   make(map[string][]model.Comment, size),
		edits:     make(map[string][]model.AskEdit, size),
		followers: make(map[string][]model.AskFollower, size),
		reaches:   make(map[string]askReach, size),
	}
}

// readAskThreadRows reads the replies, the rewordings and the followers of askIDs, askThreadSlice
// asks a statement, and then their reach.
func (s *server) readAskThreadRows(ctx context.Context, q queryer, who model.Actor, askIDs []string) (askThreadRows, error) {
	rows := newAskThreadRows(len(askIDs))
	for slice := range slices.Chunk(askIDs, askThreadSlice) {
		replies, err := s.loadInboxAskReplyChains(ctx, q, who, slice)
		if err != nil {
			return askThreadRows{}, err
		}
		edits, err := s.loadAskEditsByAsk(ctx, q, slice)
		if err != nil {
			return askThreadRows{}, err
		}
		followers, err := s.loadInboxAskFollowers(ctx, q, slice)
		if err != nil {
			return askThreadRows{}, err
		}
		maps.Copy(rows.replies, replies)
		maps.Copy(rows.edits, edits)
		maps.Copy(rows.followers, followers)
	}
	reaches, err := scanAskReaches(ctx, q, askIDs)
	if err != nil {
		return askThreadRows{}, err
	}
	maps.Copy(rows.reaches, reaches)
	return rows, nil
}

func (rows askThreadRows) add(more askThreadRows) {
	maps.Copy(rows.replies, more.replies)
	maps.Copy(rows.edits, more.edits)
	maps.Copy(rows.followers, more.followers)
	maps.Copy(rows.reaches, more.reaches)
}

// shape is the thread of each of askIDs, an ask the reads did not reach keeping an empty one. Every
// read of asks' threads shapes them here, over the reader of the request that asked for them, so
// the replies' and the rewordings' texts ride in that one read of the table and what it did not
// hold is stored back once.
func (rows askThreadRows) shape(askIDs []string, reader *displayTreeReader) map[string]askThread {
	threads := make(map[string]askThread, len(askIDs))
	for _, askID := range askIDs {
		thread := askThread{
			Replies:   []shapedComment{},
			Edits:     []askEditRead{},
			Answers:   []displaymodel.AskAnswerWithTree{},
			Followers: []model.AskFollower{},
			askReach:  rows.reaches[askID],
		}
		if replies, ok := rows.replies[askID]; ok {
			thread.Replies = shapedComments(replies, reader)
		}
		if edits, ok := rows.edits[askID]; ok {
			thread.Edits = askEditReads(edits, reader)
		}
		if followers, ok := rows.followers[askID]; ok {
			thread.Followers = followers
		}
		threads[askID] = thread
	}
	return threads
}

// loadAskReaches reads every listed ask's askReach, keyed by ask id: the claimant only while a
// session holds the claim on the ask's issue (the same rule the outbox's readBatch
// reads), the issue's route, and that route's reach now (status and holder). The reach comes
// from one listener read for the whole batch (routeRosterOrUnknown), made only when some ask has
// a route and only once scanAskReaches has released its pooled connection, so the listener call
// never runs inside a transaction or with a connection held; a listener that is unconfigured or
// does not answer, or a failed read of the stored answer, marks every route's status unknown
// with a null holder and never fails the read, since the ask itself was read. A route whose
// holder has missed its heartbeats reads holder_unresponsive, naming that holder: the ask still
// reaches it, since what is sent to it waits for it.
//
// A read at a cut, which ctx carries, reads the claimant and the route at the cut and no roster,
// which keeps no past state: each reach holds no status and no holder, and the answer leaves both
// out where the ask has a route (leaveOutRouteReach).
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

// scanAskReaches reads every listed ask's claimant and route, in one query for each slice of
// askThreadSlice asks, and returns with the pooled connection released; an empty id or route is
// none. A project document's ask joins no issue, and an ask the query does not find keeps the zero
// askReach, so every key is null.
func scanAskReaches(ctx context.Context, q queryer, askIDs []string) (map[string]askReach, error) {
	reaches := make(map[string]askReach, len(askIDs))
	for slice := range slices.Chunk(askIDs, askThreadSlice) {
		if err := scanAskReachSlice(ctx, q, slice, reaches); err != nil {
			return nil, err
		}
	}
	return reaches, nil
}

// scanAskReachSlice reads the claimant and the route of each of askIDs into reaches, in one query.
func scanAskReachSlice(ctx context.Context, q queryer, askIDs []string, reaches map[string]askReach) error {
	rows, err := q.Query(ctx, `
		select a.id::text,
			case when i.claimed_by->>'kind' = 'session' then nullif(i.claimed_by->>'id', '') end,
			nullif(i.route, '')
		from asks a
		left join issues i on i.key = a.issue_key
		where a.id = any($1::uuid[])
	`, askIDs)
	if err != nil {
		return fmt.Errorf("load ask reach: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var askID string
		var reach askReach
		if err := rows.Scan(&askID, &reach.Claimant, &reach.Route); err != nil {
			return fmt.Errorf("scan ask reach: %w", err)
		}
		reaches[askID] = reach
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("load ask reach: %w", err)
	}
	return nil
}

// loadInboxAskReplyChains groups inboxAskReplyChainsQuery's rows by the ask each belongs to,
// preserving the query's order within a thread, each reply's block read for who.
func (s *server) loadInboxAskReplyChains(ctx context.Context, q queryer, who model.Actor, askIDs []string) (map[string][]model.Comment, error) {
	replies := make(map[string][]model.Comment, len(askIDs))
	for _, askID := range askIDs {
		replies[askID] = []model.Comment{}
	}
	rows, err := q.Query(ctx, inboxAskReplyChainsQuery, askIDs)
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
