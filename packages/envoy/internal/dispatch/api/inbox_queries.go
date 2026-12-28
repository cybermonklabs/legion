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

func (s *server) loadInboxAskFollowers(ctx context.Context, q queryer, askIDs []string) (map[string][]model.AskFollower, error) {
	followers := make(map[string][]model.AskFollower, len(askIDs))
	for _, askID := range askIDs {
		followers[askID] = []model.AskFollower{}
	}
	rows, err := q.Query(ctx, inboxsql.AskFollowers(ctx), askIDs)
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

func shapeAskThread(parts askThreadParts, reader *displayTreeReader) askThread {
	return askThread{
		Replies:   shapedComments(parts.replies, reader),
		Edits:     askEditReads(parts.edits, reader),
		Answers:   []displaymodel.AskAnswerWithTree{},
		Followers: parts.followers,
		askReach:  parts.reach,
	}
}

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

func (s *server) askRouteReachReader(ctx context.Context) func(*askReach) {
	_, atCut := asof.CutFrom(ctx)
	var roster routeRoster
	loaded := false
	return func(reach *askReach) {
		if reach.Route == nil || atCut {
			return
		}
		if !loaded {
			roster = s.shownRosterOrUnknown(ctx)
			loaded = true
		}
		reach.IssueRouteReach = roster.reach(reach.Route)
	}
}

var askReachesQuery = inboxsql.AskReaches + asof.ListAsks(`$1::uuid[]::text[]`)

func scanAskReaches(ctx context.Context, q queryer, askIDs []string) (map[string]askReach, error) {
	reaches := make(map[string]askReach, len(askIDs))
	var ids []string
	var read []*askReach
	rows, err := q.Query(ctx, askReachesQuery, askIDs)
	if err != nil {
		return nil, fmt.Errorf("load ask reach: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		askID, reach, err := scanAskReach(rows)
		if err != nil {
			return nil, err
		}
		ids, read = append(ids, askID), append(read, &reach)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("load ask reach: %w", err)
	}
	rows.Close()
	if err := hideClaimants(ctx, q, read); err != nil {
		return nil, err
	}
	for index, askID := range ids {
		reaches[askID] = *read[index]
	}
	return reaches, nil
}

func scanAskReach(row pgx.Row) (string, askReach, error) {
	var askID string
	var claimed *model.Actor
	var reach askReach
	if err := row.Scan(&askID, &claimed, &reach.Route); err != nil {
		return "", askReach{}, fmt.Errorf("scan ask reach: %w", err)
	}
	if claimed != nil && claimed.ID != "" && claimed.Kind == "session" {
		reach.Claimant, reach.claimed = &claimed.ID, claimed
	}
	return askID, reach, nil
}

var inboxAskReplyChainsAtCutQuery = inboxsql.AskReplyChainsAtCut + asof.ListComments(inboxsql.AskThreadComments(`$1::uuid[]`))

func (s *server) loadInboxAskReplyChains(ctx context.Context, q queryer, who model.Actor, askIDs []string) (map[string][]model.Comment, error) {
	replies := make(map[string][]model.Comment, len(askIDs))
	for _, askID := range askIDs {
		replies[askID] = []model.Comment{}
	}
	query := inboxsql.AskReplyChains
	if _, atCut := asof.CutFrom(ctx); atCut {
		query = inboxAskReplyChainsAtCutQuery
	}
	rows, err := q.Query(ctx, query, askIDs)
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
