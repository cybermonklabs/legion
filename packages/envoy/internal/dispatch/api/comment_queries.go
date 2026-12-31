package api

import (
	"context"

	"errors"

	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func (s *server) listComments(w http.ResponseWriter, r *http.Request) {
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	s.AnswerCommentList(
		w, r, who,
		core.IssueOwner(r.PathValue("key")),
		strings.TrimSpace(r.URL.Query().Get("artifact")),
		r.PathValue("key"),
	)
}

type commentReadQuery struct {
	AsOf            string `query:"as_of"`
	DeliverySession string `query:"delivery_session"`
	DeliveryTarget  string `query:"delivery_target"`
	DeliveryAttempt int    `query:"delivery_attempt"`
}

func (s *server) getComment(w http.ResponseWriter, r *http.Request) {
	replaced, ok := s.admitsDirectPostReadAs(w, r)
	if !ok {
		return
	}
	if !core.RequireUUIDPath(w, r, "comment", apicode.CommentIDInput) {
		return
	}
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	read, _, err := s.readCommentThread(r.Context(), who, r.PathValue("id"), commentThreadOptions{trees: texttrees.Wanted(r)})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	read.ReplacedSession, err = s.commentDeliveryPredecessor(r, who, read.Comment)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if replaced != "" {
		read.ReplacedSession = replaced
	}
	core.WriteJSON(w, http.StatusOK, read)
}

func (s *server) commentDeliveryPredecessor(r *http.Request, caller model.Actor, comment displaymodel.ShapedComment) (string, error) {
	if r.URL.RawQuery == "" {
		return "", nil
	}
	if _, historical := asof.CutFrom(r.Context()); historical {
		return "", nil
	}
	query := r.URL.Query()
	session, target := query.Get("delivery_session"), query.Get("delivery_target")
	attempt, err := strconv.Atoi(query.Get("delivery_attempt"))
	if session == "" || target == "" || err != nil || attempt < 1 {
		return "", nil
	}
	route, err := model.ParseRoute(target)
	if err != nil || route.Kind != "role" {
		return "", nil
	}
	if !caller.Proven || caller.Kind != "session" || caller.ID != session {
		return "", nil
	}
	principal, err := s.CallerPrincipal(r)
	if err != nil {
		return "", err
	}
	if principal == "" {
		return "", nil
	}
	for _, delivery := range comment.Deliveries {
		old := delivery.SessionID
		if delivery.Target != target || delivery.Attempt != attempt {
			continue
		}
		if delivery.State == model.DeliveryStatePending {
			return "", core.Errorf(apicode.EnvoyUnavailable, "Dispatch is still recording delivery attempt %d", attempt)
		}
		if old == nil || *old == session || !model.DeliveryTaken(delivery.State) {
			return "", nil
		}
		holder, err := s.LookUpRoleHolderReply(r.Context(), target, old, caller, principal)
		if err != nil {
			return "", err
		}
		if !holder.Allows(target) {
			return "", core.Errorf(apicode.EnvoyUnavailable, "the listener does not name this session as the current role holder")
		}
		successors, err := s.Deps.Envoy.Successors(r.Context(), *old)
		if errors.Is(err, dispatchenvoy.ErrUnavailable) || successors.ReadPending {
			return "", core.Errorf(apicode.EnvoyUnavailable, "the listener could not yet confirm the role delivery handover")
		}
		if err != nil || (successors.Principal != "" && successors.Principal != principal) {
			return "", nil
		}
		if !slices.Contains(successors.Successors, session) || successors.Principal == "" {
			return "", core.Errorf(apicode.EnvoyUnavailable, "the listener has not confirmed the role delivery handover")
		}
		return *old, nil
	}
	return "", nil
}

type commentThreadOptions struct {
	trees              bool
	v2                 bool
	includeBlocks      bool
	suggestionDecision *suggestionDecisionRead
}

func commentNotFoundV2(id string) error {
	return core.Errorf(apicode.CommentNotFound, "no comment has the id %s", id)
}

func (s *server) readCommentThread(ctx context.Context, who model.Actor, id string, opts commentThreadOptions) (core.CommentRead, *displaymodel.ItemBlocks, error) {
	var first pgx.Batch
	comments := make([]model.Comment, 1)
	first.Queue(core.CommentRowQuery, id).QueryRow(func(row pgx.Row) error {
		var err error
		comments[0], err = core.ScanComment(row)
		if opts.v2 && errors.Is(err, pgx.ErrNoRows) {
			return commentNotFoundV2(id)
		}
		return err
	})
	queueCommentThreadReplies(&first, id, &comments)
	var blockRead *queuedItemBlocks
	var blockReader model.Actor
	if opts.includeBlocks {
		var err error
		if blockReader, err = s.GraphReader(ctx, who); err != nil {
			return core.CommentRead{}, nil, err
		}
	}
	var applySides func()
	var applyCut func() map[string]bool
	reply := asof.ElementsOf("/replies")
	stages := func(send func(*pgx.Batch) pgx.BatchResults) error {
		if err := send(&first).Close(); err != nil {
			return err
		}
		var second pgx.Batch
		var err error
		if applySides, err = core.QueueCommentSideTables(ctx, &second, who, &who, comments); err != nil {
			return err
		}
		applyCut = core.QueueCommentsAtTheCut(ctx, &second, comments, func(index int) string {
			if index == 0 {
				return "/comment"
			}
			return reply(index - 1)
		}, opts.trees)
		if opts.includeBlocks {
			if blockRead, err = s.queueItemBlocks(ctx, &second, asPostOwner(blockReader, comments[0].DirectSessionID), refs.ItemComment, id); err != nil {
				return err
			}
		}
		if opts.suggestionDecision != nil {
			queueSuggestionDecision(&second, ctx, comments[0], opts.suggestionDecision)
		}
		return send(&second).Close()
	}
	pool := s.Deps.Store.Pool
	var err error
	if opts.includeBlocks {
		err = pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			return stages(func(b *pgx.Batch) pgx.BatchResults { return pool.SendTxBatchInOneTrip(ctx, tx, b) })
		})
	} else {
		err = stages(func(b *pgx.Batch) pgx.BatchResults { return pool.SendBatchInOneTrip(ctx, b) })
	}
	if err != nil {
		return core.CommentRead{}, nil, err
	}
	var blocks *displaymodel.ItemBlocks
	if blockRead != nil {
		read, err := blockRead.answer()
		if err != nil {
			return core.CommentRead{}, nil, err
		}
		blocks = &read
	}
	applySides()
	undatedBlocks := applyCut()
	root := &comments[0]
	root.AnchorPosition, err = docs.PositionOf(ctx, s.Deps.Docs, root.Anchor, "/comment", undatedBlocks[root.ID])
	if err != nil {
		return core.CommentRead{}, nil, err
	}
	reader := s.ReadDisplayTrees(ctx, opts.trees)
	read := core.CommentRead{Replies: texttrees.ShapedComments(comments[1:], reader)}
	read.Comment.Comment = *root
	texttrees.ShapeComment(&read.Comment, reader)
	if blocks != nil {
		shapeItemBlocks(blocks, reader)
	}
	reader.Resolve()
	return read, blocks, nil
}

func (s *server) readCommentThreadRows(ctx context.Context, who model.Actor, id string) ([]model.Comment, error) {
	pool := s.Deps.Store.Pool
	comments := make([]model.Comment, 1)
	var first pgx.Batch
	first.Queue(core.CommentRowQuery, id).QueryRow(func(row pgx.Row) error {
		var err error
		comments[0], err = core.ScanComment(row)
		return err
	})
	queueCommentThreadReplies(&first, id, &comments)
	if err := pool.SendBatchInOneTrip(ctx, &first).Close(); err != nil {
		return nil, err
	}
	var second pgx.Batch
	applySides, err := core.QueueCommentSideTables(ctx, &second, who, &who, comments)
	if err != nil {
		return nil, err
	}
	if err := pool.SendBatchInOneTrip(ctx, &second).Close(); err != nil {
		return nil, err
	}
	applySides()
	return comments, nil
}

const commentThreadRepliesQuery = `
		with recursive head as (
			select c.reply_to is null and c.ask_id is null as whole from comments c where c.id = $1
		), replies as (
			select ` + inboxsql.CommentThreadColumns + `
			from head h
			join lateral (
				(select ` + inboxsql.CommentThreadColumns + ` from comments c where c.reply_to = $1 offset 0)
				union all
				(select ` + inboxsql.CommentThreadColumns + ` from comments c where c.answers = $1 and not h.whole offset 0)
			) c on true
			union
			select ` + inboxsql.CommentThreadColumns + `
			from replies r cross join head h
			join lateral (
				(select ` + inboxsql.CommentThreadColumns + ` from comments c where c.reply_to = r.id offset 0)
				union all
				(select ` + inboxsql.CommentThreadColumns + ` from comments c where c.answers = r.id and not h.whole offset 0)
			) c on true
		)
		select ` + inboxsql.CommentColumns + `
		from replies
		order by created_at, id`

func queueCommentThreadReplies(b *pgx.Batch, id string, replies *[]model.Comment) {
	b.Queue(commentThreadRepliesQuery, id).Query(func(rows pgx.Rows) error {
		var err error
		*replies, err = core.ScanReplyChain(rows, *replies)
		return err
	})
}

func (s *server) hydrateCommentDeliveriesAndReplies(
	ctx context.Context, q core.Queryer, who model.Actor, comments []model.Comment,
) ([]model.Comment, error) {
	held := make([][]model.Mention, len(comments))
	for index := range comments {
		held[index] = comments[index].Mentions
	}
	hydrated, err := s.HydrateCommentSideTables(ctx, q, who, comments)
	if err != nil {
		return nil, err
	}
	for index := range hydrated {
		hydrated[index].Mentions = held[index]
	}
	return hydrated, nil
}

func (s *server) loadCommentMentions(ctx context.Context, q core.Queryer, commentIDs []string) (map[string][]model.Mention, error) {
	mentions := make(map[string][]model.Mention, len(commentIDs))
	for _, id := range commentIDs {
		mentions[id] = []model.Mention{}
	}
	if len(commentIDs) == 0 {
		return mentions, nil
	}
	rows, err := q.Query(ctx, `
		select comment_id::text, target, delivery, resolved_session_id, added_at
		from comment_mentions
		where comment_id = any($1::uuid[]) and `+inboxsql.CommentMentionAtCut+`
		order by comment_id, target
	`, commentIDs, core.MentionCut(ctx))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var commentID string
		var mention model.Mention
		if err := rows.Scan(&commentID, &mention.Target, &mention.Delivery, &mention.SessionID, &mention.AddedAt); err != nil {
			return nil, err
		}
		mentions[commentID] = append(mentions[commentID], mention)
	}
	return mentions, rows.Err()
}

func (s *server) hydrateWrittenComment(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, who model.Actor, comment model.Comment) (model.Comment, error) {
	comment.Anchor = core.AnchorTheWriteLeft(ledger, comment.ID, comment.Anchor)
	comments, err := s.HydrateCommentSideTables(ctx, tx, who, []model.Comment{comment})
	if err != nil {
		return model.Comment{}, err
	}
	return comments[0], nil
}

func (s *server) rereadComment(w http.ResponseWriter, r *http.Request, id string, status int, stored []byte) {
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	comment, err := s.FreshComment(r.Context(), who, id)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.WriteRefreshed(w, r, status, stored, texttrees.NewShapedComment(comment, texttrees.Wanted(r)))
}

func (s *server) rereadCommentReply(w http.ResponseWriter, r *http.Request, id string, status int, stored []byte) {
	switch {
	case status == http.StatusAccepted && s.replayDefinitionAnswer(w, r, id, status, stored):
	case status == http.StatusCreated:
		s.rereadComment(w, r, id, status, stored)
	default:
		s.rereadDeletedComment(w, r, id, status, stored)
	}
}

func (s *server) rereadDeletedComment(w http.ResponseWriter, r *http.Request, id string, status int, stored []byte) {
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	comment, err := s.FreshComment(r.Context(), who, id)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.WriteRefreshed(w, r, status, stored, comment)
}

func addCommentSideRow(row pgx.Row, kindColumn, fields int, sides map[string]core.CommentSideRows) error {
	if kindColumn < 0 {
		return errors.New("read comment side tables: no column is named mention")
	}
	var isMention bool
	kind := make([]any, fields)
	kind[kindColumn] = &isMention
	if err := row.Scan(kind...); err != nil {
		return err
	}
	if isMention {
		var commentID string
		var mention model.Mention
		if err := row.Scan(&commentID, &mention.Target, nil, &mention.Delivery, &mention.SessionID,
			nil, nil, nil, nil, nil, nil, &mention.AddedAt, nil, nil, nil, nil, nil, nil, nil, nil, nil); err != nil {
			return err
		}
		side := sides[commentID]
		side.Mentions = append(side.Mentions, mention)
		sides[commentID] = side
		return nil
	}
	delivery, err := core.ScanCommentDelivery(row, nil)
	if err != nil {
		return err
	}
	side := sides[delivery.CommentID]
	side.Deliveries = append(side.Deliveries, delivery)
	sides[delivery.CommentID] = side
	return nil
}
