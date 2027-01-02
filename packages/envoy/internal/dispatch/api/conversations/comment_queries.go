package conversations

import (
	"context"

	"errors"

	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func (s *Server) listComments(w http.ResponseWriter, r *http.Request) {
	core.DeclareReadBoundAtCut(w, r, commentsAtCutReadBound)
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	issuekit.Of(s.Server).AnswerCommentList(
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

func (s *Server) getComment(w http.ResponseWriter, r *http.Request) {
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

func (s *Server) commentDeliveryPredecessor(r *http.Request, caller model.Actor, comment displaymodel.ShapedComment) (string, error) {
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
	viewer, err := s.RequestViewer(r.Context())
	if err != nil {
		return "", err
	}
	for _, delivery := range comment.Deliveries {
		old := delivery.SessionID
		if delivery.Target != target || delivery.Attempt != attempt {
			continue
		}
		reads := access.ReadsDelivery(viewer, target, core.Deref(old))
		if !reads {
			holder, err := s.LookUpRoleHolderReply(r.Context(), target, old, caller, principal)
			if err != nil || !holder.Allows(target) {
				return "", err
			}
		}
		if delivery.State == model.DeliveryStatePending {
			return "", core.Errorf(apicode.EnvoyUnavailable, "Dispatch is still recording delivery attempt %d", attempt)
		}
		if old == nil || *old == session || !model.DeliveryTaken(delivery.State) {
			return "", nil
		}
		if reads {
			holder, err := s.LookUpRoleHolderReply(r.Context(), target, old, caller, principal)
			if err != nil {
				return "", err
			}
			if !holder.Allows(target) {
				return "", core.Errorf(apicode.EnvoyUnavailable, "the listener does not name this session as the current role holder")
			}
		}
		successors, err := s.Deps.Envoy.Successors(r.Context(), *old)
		if errors.Is(err, dispatchenvoy.ErrUnavailable) || successors.ReadPending {
			return "", core.DependencyRefusal(r.Context(), err,
				core.Errorf(apicode.EnvoyUnavailable, "the listener could not yet confirm the role delivery handover"), nil)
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
	movedTo            *string
}

func commentNotFoundV2(id string) error {
	return core.Errorf(apicode.CommentNotFound, "no comment has the id %s", id)
}

func (s *Server) readCommentThread(ctx context.Context, who model.Actor, id string, opts commentThreadOptions) (conversationkit.CommentRead, *displaymodel.ItemBlocks, error) {
	var first pgx.Batch
	comments := make([]model.Comment, 1)
	first.Queue(conversationkit.CommentRowQuery, id).QueryRow(func(row pgx.Row) error {
		var err error
		comments[0], err = conversationkit.ScanComment(row)
		if opts.v2 && errors.Is(err, pgx.ErrNoRows) {
			return commentNotFoundV2(id)
		}
		return err
	})
	queueCommentThreadReplies(&first, id, &comments)
	if opts.movedTo != nil {
		reader, err := s.GraphReader(ctx, who)
		if err != nil {
			return conversationkit.CommentRead{}, nil, err
		}
		if err := refs.QueueItemMovedTo(&first, reader, graphstore.KindComment, id, opts.movedTo); err != nil {
			return conversationkit.CommentRead{}, nil, err
		}
	}
	var blockRead *queuedItemBlocks
	var blockReader model.Actor
	if opts.includeBlocks {
		var err error
		if blockReader, err = s.GraphReader(ctx, who); err != nil {
			return conversationkit.CommentRead{}, nil, err
		}
	}
	var applySides func()
	var applyCut func() map[string]bool
	reply := asof.ElementsOf("/replies")
	stages := func(q core.Queryer, send func(*pgx.Batch) pgx.BatchResults) error {
		if err := send(&first).Close(); err != nil {
			return err
		}
		var err error
		if comments, err = readableThread(ctx, q, comments); err != nil {
			return err
		}
		var second pgx.Batch
		if applySides, err = conversationkit.QueueCommentSideTables(ctx, &second, who, s.Deps.Origins, &who, comments); err != nil {
			return err
		}
		applyCut = conversationkit.QueueCommentsAtTheCut(ctx, &second, comments, func(index int) string {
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
		err = pool.InSnapshot(ctx, func(tx pgx.Tx) error {
			return stages(tx, func(b *pgx.Batch) pgx.BatchResults { return pool.SendTxBatchInOneTrip(ctx, tx, b) })
		})
	} else {
		err = stages(pool, func(b *pgx.Batch) pgx.BatchResults { return pool.SendBatchInOneTrip(ctx, b) })
	}
	if err != nil {
		return conversationkit.CommentRead{}, nil, err
	}
	var blocks *displaymodel.ItemBlocks
	if blockRead != nil {
		read, err := blockRead.answer()
		if err != nil {
			return conversationkit.CommentRead{}, nil, err
		}
		blocks = &read
	}
	applySides()
	undatedBlocks := applyCut()
	root := &comments[0]
	root.AnchorPosition, err = docs.PositionOf(ctx, s.Deps.Docs, root.Anchor, "/comment", undatedBlocks[root.ID])
	if err != nil {
		return conversationkit.CommentRead{}, nil, err
	}
	reader := s.ReadDisplayTrees(ctx, opts.trees)
	read := conversationkit.CommentRead{Replies: texttrees.ShapedComments(comments[1:], reader)}
	read.Comment.Comment = *root
	texttrees.ShapeComment(&read.Comment, reader)
	if blocks != nil {
		shapeItemBlocks(blocks, reader)
	}
	reader.Resolve()
	return read, blocks, nil
}

func (s *Server) readCommentThreadRows(ctx context.Context, who model.Actor, id string) ([]model.Comment, error) {
	pool := s.Deps.Store.Pool
	comments := make([]model.Comment, 1)
	var first pgx.Batch
	first.Queue(conversationkit.CommentRowQuery, id).QueryRow(func(row pgx.Row) error {
		var err error
		comments[0], err = conversationkit.ScanComment(row)
		return err
	})
	queueCommentThreadReplies(&first, id, &comments)
	if err := pool.SendBatchInOneTrip(ctx, &first).Close(); err != nil {
		return nil, err
	}
	comments, err := readableThread(ctx, pool, comments)
	if err != nil {
		return nil, err
	}
	var second pgx.Batch
	applySides, err := conversationkit.QueueCommentSideTables(ctx, &second, who, s.Deps.Origins, &who, comments)
	if err != nil {
		return nil, err
	}
	if err := pool.SendBatchInOneTrip(ctx, &second).Close(); err != nil {
		return nil, err
	}
	applySides()
	return comments, nil
}

func readableThread(ctx context.Context, q core.Queryer, posts []model.Comment) ([]model.Comment, error) {
	replies, err := core.ReadableReplies(ctx, q, posts[1:])
	return posts[:1+len(replies)], err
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
		*replies, err = conversationkit.ScanReplyChain(rows, *replies)
		return err
	})
}

func (s *Server) hydrateCommentDeliveriesAndReplies(
	ctx context.Context, q core.Queryer, who model.Actor, comments []model.Comment,
) ([]model.Comment, error) {
	held := make([][]model.Mention, len(comments))
	for index := range comments {
		held[index] = comments[index].Mentions
	}
	hydrated, err := conversationkit.Of(s.Server).HydrateCommentSideTables(ctx, q, who, comments)
	if err != nil {
		return nil, err
	}
	for index := range hydrated {
		hydrated[index].Mentions = held[index]
	}
	return hydrated, nil
}

func (s *Server) LoadCommentMentions(ctx context.Context, q core.Queryer, commentIDs []string) (map[string][]model.Mention, error) {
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
	`, commentIDs, conversationkit.MentionCut(ctx))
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

func (s *Server) hydrateWrittenComment(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, who model.Actor, comment model.Comment) (model.Comment, error) {
	comment.Anchor = conversationkit.AnchorTheWriteLeft(ledger, comment.ID, comment.Anchor)
	comments, err := conversationkit.Of(s.Server).HydrateCommentSideTables(ctx, tx, who, []model.Comment{comment})
	if err != nil {
		return model.Comment{}, err
	}
	return comments[0], nil
}

func (s *Server) rereadComment(w http.ResponseWriter, r *http.Request, id string, status int, stored []byte) {
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	comment, err := conversationkit.Of(s.Server).FreshComment(r.Context(), s.Deps.Store.Pool, who, id)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.WriteRefreshed(w, r, status, stored, texttrees.NewShapedComment(comment, texttrees.Wanted(r)))
}

func (s *Server) rereadEditedComment(w http.ResponseWriter, r *http.Request, id string, status int, stored []byte) {
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	var revision string
	var comment model.Comment
	err := s.Deps.Store.Pool.InSnapshot(r.Context(), func(tx pgx.Tx) error {
		var err error
		if revision, err = refs.WordsRevision(r.Context(), tx, refs.ItemComment, id); err != nil {
			return err
		}
		comment, err = conversationkit.Of(s.Server).FreshComment(r.Context(), tx, who, id)
		return err
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.WriteRefreshed(w, r, status, stored, displaymodel.EditedComment{
		ShapedComment: texttrees.NewShapedComment(comment, texttrees.Wanted(r)), WordsRevision: revision,
	})
}

func (s *Server) rereadCommentReply(w http.ResponseWriter, r *http.Request, id string, status int, stored []byte) {
	switch {
	case status == http.StatusAccepted && s.replayDefinitionAnswer(w, r, id, status, stored):
	case status == http.StatusCreated:
		s.rereadComment(w, r, id, status, stored)
	default:
		// A repeated report of a delivery gives out the answer that another agent can have written.
		if err := s.RefuseUnreadDirectPost(r.Context(), s.Deps.Store.Pool, id, core.Errorf(apicode.CommentNotFound, "comment not found")); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		s.rereadDeletedComment(w, r, id, status, stored)
	}
}

func (s *Server) rereadDeletedComment(w http.ResponseWriter, r *http.Request, id string, status int, stored []byte) {
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	comment, err := conversationkit.Of(s.Server).FreshComment(r.Context(), s.Deps.Store.Pool, who, id)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.WriteRefreshed(w, r, status, stored, comment)
}
