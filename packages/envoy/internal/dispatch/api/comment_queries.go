package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *server) listComments(w http.ResponseWriter, r *http.Request) {
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	s.answerCommentList(
		w, r, who,
		issueOwner(r.PathValue("key")),
		strings.TrimSpace(r.URL.Query().Get("artifact")),
		r.PathValue("key"),
	)
}

// (refuseThreadPageAtCut).
func (s *server) answerCommentList(w http.ResponseWriter, r *http.Request, who model.Actor, owner owner, artifactFilter, name string) {
	var page *threadPage
	if owner.IssueKey != nil {
		if refuseThreadPageAtCut(w, r) {
			return
		}
		var err error
		page, err = parseThreadPage(r.URL.Query(), "in")
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	trees := wantsDisplayTrees(r)
	cut, atCut := asof.CutFrom(r.Context())
	var key listAnswerKey
	var basis commentListBasis
	if !atCut {
		var err error
		basis, err = s.readCommentListBasis(r.Context(), owner)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		validation, err := cacheViewerContext(r.Context(), basis.viewer)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		etag := s.commentListETag(scopeCacheReader(validation, who), owner, artifactFilter, basis, trees, page)
		if answerNotModified(w, r, etag) {
			return
		}
		key = listAnswerKeyFor(r.WithContext(validation), commentListRoute, name, etag)
		if s.listAnswers.answer(w, key) {
			return
		}
		if page == nil {
			answer, current, finalCtx, err := s.commentListMissAnswer(r.Context(), validation, who, owner, artifactFilter, name, trees, basis)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			basis = current
			etag = s.commentListETag(scopeCacheReader(finalCtx, who), owner, artifactFilter, basis, trees, page)
			w.Header().Set("ETag", etag)
			key = listAnswerKeyFor(r.WithContext(finalCtx), commentListRoute, name, etag)
			s.writeCommentListAnswer(w, key, answer, basis.keeps())
			return
		}
		reads, current, finalCtx, err := s.commentThreadPageMiss(r.Context(), validation, who, owner, *owner.IssueKey, artifactFilter, *page, trees, basis)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		basis = current
		etag = s.commentListETag(scopeCacheReader(finalCtx, who), owner, artifactFilter, basis, trees, page)
		w.Header().Set("ETag", etag)
		key = listAnswerKeyFor(r.WithContext(finalCtx), commentListRoute, name, etag)
		encoded, err := encodeListAnswer(reads)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		s.writeListAnswer(w, key, encoded, basis.keeps())
		return
	}
	var reads any
	var err error
	if page == nil {
		var comments []model.Comment
		comments, err = s.loadOwnerComments(r.Context(), s.deps.Store.Pool, everyReader, who, owner, artifactFilter)
		if err == nil {
			_, err = s.commentsAtTheCut(r.Context(), comments, elementsOf(""), trees)
		}
		if err == nil {
			reader := s.readDisplayTrees(r.Context(), trees)
			reads = shapedComments(comments, reader)
			reader.resolve()
		}
	} else {
		reads, err = s.readCommentThreadPage(r.Context(), who, *owner.IssueKey, artifactFilter, *page, trees)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	encoded, err := encodeListAnswer(reads)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if atCut {
		s.writePastListAnswer(w, r, cut, encoded, trees)
		return
	}
	s.writeListAnswer(w, key, encoded, basis.keeps())
}

type commentListBasis struct {
	commentListStamp
	lastSeq   int64
	createdAt time.Time
	ownerHeld bool
	sight     string
	viewer    []byte
}

func (b commentListBasis) keeps() bool {
	return b.ownerHeld && !b.unstored
}

func (b commentListBasis) sameReadAs(other commentListBasis) bool {
	return b.watermark == other.watermark &&
		b.raisedBy == other.raisedBy &&
		b.epoch == other.epoch &&
		b.rawStorage == other.rawStorage &&
		b.lastSeq == other.lastSeq &&
		b.createdAt.Equal(other.createdAt) &&
		b.ownerHeld == other.ownerHeld &&
		bytes.Equal(b.viewer, other.viewer)
}

var (
	issueCommentListBasisQuery    = commentListBasisSQL("issue")
	artifactCommentListBasisQuery = commentListBasisSQL("artifact")
)

func commentListBasisSelect(kind, ownerParam string) string {
	column, held, created, last := "issue_key", "i.key is not null", "i.created_at", "coalesce(i.last_seq,0)::bigint"
	ownerMatch := ownerParam
	join := "left join issues i on i.key=" + ownerParam
	if kind == "artifact" {
		ownerMatch = ownerParam + "::uuid"
		column = "artifact_id"
		held = "exists(select from artifacts a where a.id=" + ownerMatch + " and " + access.DocumentClause("a", cacheViewerValue) + ")"
		created = "null::timestamptz"
		last = "coalesce((select max(seq) from events where artifact_id=" + ownerMatch + "),0)::bigint"
		join = ""
	}
	viewer, reader := cacheViewerValue, cacheReaderValue
	dirty := store.ScopeCacheOwnerAffectedSQL("'"+kind+"'", ownerParam)
	pending := `coalesce((select md5(string_agg(row(c.id,` + refs.ScopeColumn("comment", "c.id", reader) + `,` +
		refs.ReplyBlockScopeColumn("c.replies_to_block", reader) + `)::text,',' order by c.id))
		from public.comments c where c.id in(select dirty.id::uuid from (` + dirty + `) dirty(id))), '')`
	return commentListStampSQL + `, ` + last + `, ` + created + `, ` + held + `, ` + viewer + `, ` +
		refs.ScopeCacheOwnerPhase("'"+kind+"'", ownerParam, viewer) + `, ` + pending + `
		from (values(1)) one(x) ` + join + ` left join (select seq,xmin from comment_watermarks where ` + column + `=` + ownerMatch + `) w on true`
}

func commentListBasisSQL(kind string) string {
	return scopeCacheReadWith("$2", "$3") + `select ` + commentListBasisSelect(kind, "$1")
}

func (s *server) readCommentListBasis(ctx context.Context, owner owner) (commentListBasis, error) {
	var query, value string
	switch {
	case owner.IssueKey != nil:
		query, value = issueCommentListBasisQuery, *owner.IssueKey
	case owner.ArtifactID != nil:
		query, value = artifactCommentListBasisQuery, *owner.ArtifactID
	default:
		return commentListBasis{}, errorf(apicode.OwnerInvalid, "owner requires exactly one issue or artifact")
	}
	var basis commentListBasis
	var createdAt *time.Time
	argument, err := cacheViewerArgument(ctx)
	if err != nil {
		return commentListBasis{}, err
	}
	author := refs.VisibilityArg(cacheAuthor(ctx))
	if err := s.scopeCacheQueryer(ctx).QueryRow(ctx, query, value, argument, author).Scan(&basis.watermark, &basis.raisedBy, &basis.epoch, &basis.storage,
		&basis.lastSeq, &createdAt, &basis.ownerHeld, &basis.viewer, &basis.phase, &basis.pending); err != nil {
		return commentListBasis{}, fmt.Errorf("read the comment list's watermark: %w", err)
	}
	basis.settle()
	basis.createdAt = timeOrZero(createdAt)
	viewing, err := cacheViewerContext(ctx, basis.viewer)
	if err != nil {
		return commentListBasis{}, err
	}
	basis.sight = listAnswerSight(viewing)
	return basis, nil
}

func (s *server) commentListETag(who model.Actor, owner owner, artifactFilter string, basis commentListBasis, trees bool, page *threadPage) string {
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "issue=%s\ncreated=%d\nartifact=%s\nfilter=%s\nwatermark=%d\nraised_by=%d@%d\nstorage=%s\nlast_seq=%d\n",
		deref(owner.IssueKey), basis.createdAt.UnixMicro(), deref(owner.ArtifactID), artifactFilter, basis.watermark, basis.raisedBy, basis.epoch,
		basis.storage, basis.lastSeq)
	_, _ = fmt.Fprintf(hash, "access_phase=%t\n", basis.phase)
	_, _ = fmt.Fprintf(hash, "pending_scope=%s\n", basis.pending)
	writeReader(hash, who)
	if basis.sight != "" {
		_, _ = fmt.Fprintf(hash, "sight=%s\n", basis.sight)
	}
	if page != nil {
		before := ""
		if page.before != nil {
			before = page.before.cursor()
		}
		_, _ = fmt.Fprintf(hash, "order=activity\nlimit=%d\nbefore=%q\nauthor=%q\nperson=%q\n",
			page.limit, before, page.author, page.person)
	}
	return s.listETag(hash, trees)
}

func (s *server) loadOwnerComments(ctx context.Context, q queryer, who, scopeFor model.Actor, owner owner, artifactFilter string) ([]model.Comment, error) {
	comments, err := readOwnerComments(ctx, q, owner, artifactFilter)
	if err != nil {
		return nil, err
	}
	return s.hydrateCommentReads(ctx, q, who, scopeFor, comments)
}

func readOwnerComments(ctx context.Context, q queryer, owner owner, artifactFilter string) ([]model.Comment, error) {
	return queryOwnerComments(ctx, q, owner, artifactFilter, "")
}

func readOwnerCommentsAmong(ctx context.Context, q queryer, owner owner, artifactFilter string, ids []string) ([]model.Comment, error) {
	return queryOwnerComments(ctx, q, owner, artifactFilter, ` and id = any($3::uuid[])`, ids)
}

func queryOwnerComments(ctx context.Context, q queryer, owner owner, artifactFilter, among string, extra ...any) ([]model.Comment, error) {
	column, value, err := commentOwnerColumn(owner)
	if err != nil {
		return nil, err
	}
	args := append([]any{value, artifactFilter}, extra...)
	rows, err := q.Query(ctx, `
		select `+inboxsql.CommentColumns+`
		from comments
		where `+column+` = $1 and ($2 = '' or anchor->>'artifact_id' = $2)`+among+`
		order by created_at, id
	`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	comments := []model.Comment{}
	for rows.Next() {
		comment, err := scanComment(rows)
		if err != nil {
			return nil, err
		}
		comments = append(comments, comment)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return comments, nil
}

func commentOwnerColumn(owner owner) (column, value string, err error) {
	switch {
	case owner.IssueKey != nil:
		return "issue_key", *owner.IssueKey, nil
	case owner.ArtifactID != nil:
		return "artifact_id", *owner.ArtifactID, nil
	}
	return "", "", errorf(apicode.OwnerInvalid, "owner requires exactly one issue or artifact")
}

func commentHasOwner(comment model.Comment, owner owner) bool {
	if owner.IssueKey != nil {
		return comment.IssueKey != nil && *comment.IssueKey == *owner.IssueKey
	}
	return owner.ArtifactID != nil && comment.ArtifactID != nil && *comment.ArtifactID == *owner.ArtifactID
}

type commentRead struct {
	Comment         shapedComment   `json:"comment"`
	Replies         []shapedComment `json:"replies"`
	ReplacedSession string          `json:"replaced_session,omitempty"`
}

type commentReadQuery struct {
	AsOf            string `query:"as_of"`
	DeliverySession string `query:"delivery_session"`
	DeliveryTarget  string `query:"delivery_target"`
	DeliveryAttempt int    `query:"delivery_attempt"`
}

func (s *server) getComment(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) || !requireUUIDPath(w, r, "comment", apicode.CommentIDInput) {
		return
	}
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	read, err := s.readCommentThread(r.Context(), who, r.PathValue("id"), wantsDisplayTrees(r))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	read.ReplacedSession, err = s.commentDeliveryPredecessor(r, read.Comment)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, read)
}

func (s *server) commentDeliveryPredecessor(r *http.Request, comment shapedComment) (string, error) {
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
	actor, _, err := s.optionalActor(r)
	if err != nil || !actor.Proven || actor.Kind != "session" || actor.ID != session {
		return "", err
	}
	principal := s.callerPrincipal(r)
	if principal == "" {
		return "", nil
	}
	for _, delivery := range comment.Deliveries {
		old := delivery.SessionID
		if delivery.Target != target || delivery.Attempt != attempt {
			continue
		}
		if delivery.State == model.DeliveryStatePending {
			return "", errorf(apicode.EnvoyUnavailable, "Dispatch is still recording delivery attempt %d", attempt)
		}
		if old == nil || *old == session || !model.DeliveryTaken(delivery.State) {
			return "", nil
		}
		holder, err := s.lookUpRoleHolderReply(r.Context(), target, old, actor, principal)
		if err != nil {
			return "", err
		}
		if !holder.allows(target) {
			return "", errorf(apicode.EnvoyUnavailable, "the listener does not name this session as the current role holder")
		}
		successors, err := s.deps.Envoy.Successors(r.Context(), *old)
		if errors.Is(err, dispatchenvoy.ErrUnavailable) || successors.ReadPending {
			return "", errorf(apicode.EnvoyUnavailable, "the listener could not yet confirm the role delivery handover")
		}
		if err != nil || (successors.Principal != "" && successors.Principal != principal) {
			return "", nil
		}
		if !slices.Contains(successors.Successors, session) || successors.Principal == "" {
			return "", errorf(apicode.EnvoyUnavailable, "the listener has not confirmed the role delivery handover")
		}
		return *old, nil
	}
	return "", nil
}

func (s *server) readCommentThread(ctx context.Context, who model.Actor, id string, trees bool) (commentRead, error) {
	comment, replies, err := s.readCommentThreadRows(ctx, s.deps.Store.Pool, who, id)
	if err != nil {
		return commentRead{}, err
	}
	return s.shapeCommentThread(ctx, comment, replies, trees)
}

func (s *server) readCommentThreadWithBlocks(ctx context.Context, who model.Actor, id string, trees bool) (commentRead, *displaymodel.ItemBlocks, error) {
	var comment model.Comment
	var replies []model.Comment
	var blocks displaymodel.ItemBlocks
	err := pgx.BeginTxFunc(ctx, s.deps.Store.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		if comment, replies, err = s.readCommentThreadRows(ctx, tx, who, id); err != nil {
			return err
		}
		blocks, err = s.itemBlocks(ctx, tx, who, refs.ItemComment, id)
		return err
	})
	if err != nil {
		return commentRead{}, nil, err
	}
	read, err := s.shapeCommentThread(ctx, comment, replies, trees)
	if err != nil {
		return commentRead{}, nil, err
	}
	return read, &blocks, nil
}

func (s *server) readCommentThreadRows(ctx context.Context, q queryer, who model.Actor, id string) (model.Comment, []model.Comment, error) {
	comment, err := s.loadComment(ctx, q, id)
	if err != nil {
		return model.Comment{}, nil, err
	}
	comments, err := s.hydrateCommentReads(ctx, q, who, who, []model.Comment{comment})
	if err != nil {
		return model.Comment{}, nil, err
	}
	query := focusedReplyChainQuery
	if comment.ReplyTo == nil && comment.AskID == nil {
		query = fmt.Sprintf(replyChainQuery, "reply_to")
	}
	replies, err := s.readReplyChainFor(ctx, q, who, &who, query, comment.ID)
	if err != nil {
		return model.Comment{}, nil, err
	}
	return comments[0], replies, nil
}

func (s *server) shapeCommentThread(ctx context.Context, comment model.Comment, replies []model.Comment, trees bool) (commentRead, error) {
	var undatedBlocks map[string]bool
	var err error
	if _, atCut := asof.CutFrom(ctx); atCut {
		thread := append([]model.Comment{comment}, replies...)
		reply := elementsOf("/replies")
		undatedBlocks, err = s.commentsAtTheCut(ctx, thread, func(index int) string {
			if index == 0 {
				return "/comment"
			}
			return reply(index - 1)
		}, trees)
		if err != nil {
			return commentRead{}, err
		}
	}
	if !anchorAtTheCut(ctx, comment.Anchor, "/comment", undatedBlocks[comment.ID]) {
		comment.AnchorPosition, err = s.anchorBlock(ctx, comment.Anchor)
		if err != nil {
			return commentRead{}, err
		}
	}
	reader := s.readDisplayTrees(ctx, trees)
	read := commentRead{Replies: shapedComments(replies, reader)}
	read.Comment.Comment = comment
	read.Comment.shape(reader)
	reader.resolve()
	return read, nil
}

const replyChainQuery = `
		with recursive replies as (
			select ` + inboxsql.CommentThreadColumns + `
			from comments c where c.%s = $1
			union
			select ` + inboxsql.CommentThreadColumns + `
			from comments c join replies r on c.reply_to = r.id
		)
		select ` + inboxsql.CommentColumns + `
		from replies
		order by created_at, id`

const focusedReplyChainQuery = `
		with recursive replies as (
			select ` + inboxsql.CommentThreadColumns + `
			from comments c where c.answers = $1 or c.reply_to = $1
			union
			select ` + inboxsql.CommentThreadColumns + `
			from comments c join replies r on c.answers = r.id or c.reply_to = r.id
		)
		select ` + inboxsql.CommentColumns + `
		from replies
		order by created_at, id`

func (s *server) loadReplyChain(ctx context.Context, q queryer, who model.Actor, seedColumn, seedValue string) ([]model.Comment, error) {
	return s.readReplyChainFor(ctx, q, who, nil, fmt.Sprintf(replyChainQuery, seedColumn), seedValue)
}

func (s *server) readReplyChainFor(ctx context.Context, q queryer, who model.Actor, scopeFor *model.Actor, query, seedValue string) ([]model.Comment, error) {
	rows, err := q.Query(ctx, query, seedValue)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	replies := []model.Comment{}
	for rows.Next() {
		reply, err := scanComment(rows)
		if err != nil {
			return nil, err
		}
		replies = append(replies, reply)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	replies, _, err = s.hydrateComments(ctx, q, who, scopeFor, replies)
	return replies, err
}

func withReply(replies []model.Comment, reply model.Comment) []model.Comment {
	index, _ := slices.BinarySearchFunc(replies, reply, func(stored, added model.Comment) int {
		if order := stored.CreatedAt.Compare(added.CreatedAt); order != 0 {
			return order
		}
		return strings.Compare(stored.ID, added.ID)
	})
	return slices.Insert(replies, index, reply)
}

func (s *server) loadComment(ctx context.Context, q queryer, id string) (model.Comment, error) {
	return scanComment(q.QueryRow(ctx, `
		select `+inboxsql.CommentColumns+`
		from comments where id = $1
	`, id))
}

func (s *server) loadOwnedComment(
	ctx context.Context, tx pgx.Tx, owner owner, id string,
) (model.Comment, error) {
	comment, err := s.loadComment(ctx, tx, id)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !commentHasOwner(comment, owner)) {
		return model.Comment{}, errorf(apicode.InvalidComment, "reply_to must identify a comment on this owner")
	}
	if err != nil {
		return model.Comment{}, err
	}
	return comment, nil
}

func scanComment(row pgx.Row, extra ...any) (model.Comment, error) {
	var comment model.Comment
	var author, anchor, resolvedBy, suggestion, deletedBy []byte
	var resolvedAt, editedAt, deletedAt *time.Time
	destinations := []any{
		&comment.ID, &comment.IssueKey, &comment.ArtifactID, &author, &comment.Body, &anchor, &comment.ReplyTo, &comment.AskID, &comment.Turn, &comment.Resolved,
		&resolvedBy, &resolvedAt, &editedAt, &suggestion, &comment.CreatedAt, &comment.RepliesToBlock, &comment.Answers, &deletedAt, &deletedBy,
	}
	destinations = append(destinations, extra...)
	if err := row.Scan(destinations...); err != nil {
		return model.Comment{}, err
	}
	if err := json.Unmarshal(author, &comment.Author); err != nil {
		return model.Comment{}, fmt.Errorf("decode comment author: %w", err)
	}
	if len(anchor) > 0 {
		var value model.Anchor
		if err := model.DecodeAnchor(anchor, &value); err != nil {
			return model.Comment{}, fmt.Errorf("decode comment anchor: %w", err)
		}
		comment.Anchor = &value
	}
	if len(resolvedBy) > 0 {
		var value model.Actor
		if err := json.Unmarshal(resolvedBy, &value); err != nil {
			return model.Comment{}, fmt.Errorf("decode comment resolved_by: %w", err)
		}
		comment.ResolvedBy = &value
	}
	var err error
	if comment.DeletedAt, comment.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
		return model.Comment{}, err
	}
	comment.ResolvedAt = timestampPtr(resolvedAt)
	comment.EditedAt = timestampPtr(editedAt)
	if len(suggestion) > 0 {
		var value model.Suggestion
		if err := json.Unmarshal(suggestion, &value); err != nil {
			return model.Comment{}, fmt.Errorf("decode comment suggestion: %w", err)
		}
		comment.Suggestion = &value
	}
	comment.Mentions = []model.Mention{}
	comment.Deliveries = []model.CommentDelivery{}
	return comment, nil
}

func (s *server) hydrateCommentSideTables(ctx context.Context, q queryer, who model.Actor, comments []model.Comment) ([]model.Comment, error) {
	comments, _, err := s.hydrateComments(ctx, q, who, nil, comments)
	return comments, err
}

func (s *server) hydrateCommentReads(ctx context.Context, q queryer, who, scopeFor model.Actor, comments []model.Comment) ([]model.Comment, error) {
	comments, _, err := s.hydrateComments(ctx, q, who, &scopeFor, comments)
	return comments, err
}

func (s *server) hydrateComments(ctx context.Context, q queryer, who model.Actor, scopeFor *model.Actor, comments []model.Comment) ([]model.Comment, map[string]commentScopes, error) {
	if len(comments) == 0 {
		return comments, nil, nil
	}
	replies := make([]*model.Comment, len(comments))
	for index := range comments {
		replies[index] = &comments[index]
	}
	if err := hydrateCommentReplyBlocks(ctx, q, who, replies...); err != nil {
		return nil, nil, err
	}
	projectStatusComments(ctx, comments)
	scopes, err := hydrateCommentSides(ctx, q, scopeFor, comments)
	if err != nil {
		return nil, nil, err
	}
	return comments, scopes, nil
}

func projectStatusComments(ctx context.Context, comments []model.Comment) {
	if !viewerHidesRows(ctx) {
		return
	}
	sees := projectSeen(ctx)
	for i := range comments {
		comment := &comments[i]
		if contracts.IsDispatchStatusCommentActor(comment.Author.Kind, comment.Author.ID) {
			comment.Body, _ = contracts.RedactDispatchStatusComment(comment.Body, sees)
		}
	}
}

func (s *server) hydrateCommentDeliveriesAndReplies(
	ctx context.Context, q queryer, who model.Actor, comments []model.Comment,
) ([]model.Comment, error) {
	held := make([][]model.Mention, len(comments))
	for index := range comments {
		held[index] = comments[index].Mentions
	}
	hydrated, err := s.hydrateCommentSideTables(ctx, q, who, comments)
	if err != nil {
		return nil, err
	}
	for index := range hydrated {
		hydrated[index].Mentions = held[index]
	}
	return hydrated, nil
}

func (s *server) loadCommentMentions(ctx context.Context, q queryer, commentIDs []string) (map[string][]model.Mention, error) {
	mentions := make(map[string][]model.Mention, len(commentIDs))
	for _, id := range commentIDs {
		mentions[id] = []model.Mention{}
	}
	if len(commentIDs) == 0 {
		return mentions, nil
	}
	rows, err := q.Query(ctx, `
		select comment_id::text, target, delivery, resolved_session_id
		from comment_mentions
		where comment_id = any($1::uuid[]) and `+inboxsql.CommentMentionAtCut+`
		order by comment_id, target
	`, commentIDs, mentionCut(ctx))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var commentID string
		var mention model.Mention
		if err := rows.Scan(&commentID, &mention.Target, &mention.Delivery, &mention.SessionID); err != nil {
			return nil, err
		}
		mentions[commentID] = append(mentions[commentID], mention)
	}
	return mentions, rows.Err()
}

func mentionCut(ctx context.Context) *time.Time {
	cut, atCut := asof.CutFrom(ctx)
	if !atCut {
		return nil
	}
	at := cut.Time()
	return &at
}

func hydrateCommentSides(ctx context.Context, q queryer, scopeFor *model.Actor, comments []model.Comment) (map[string]commentScopes, error) {
	ids := make([]string, len(comments))
	for index := range comments {
		ids[index] = comments[index].ID
	}
	cut := mentionCut(ctx)
	var rows pgx.Rows
	var err error
	if scopeFor == nil {
		rows, err = q.Query(ctx, inboxsql.CommentSideTablesAtCut, ids, cut)
	} else {
		argument, argumentErr := scopeReadArgument(ctx, *scopeFor)
		if argumentErr != nil {
			return nil, argumentErr
		}
		rows, err = q.Query(ctx, scopedCommentSideTablesQuery, append([]any{ids, cut, argument}, refs.CommentScopeArgs(comments)...)...)
	}
	if err != nil {
		return nil, err
	}
	sides, err := scanCommentSideTables(rows)
	rows.Close()
	if err != nil {
		return nil, err
	}
	return applyCommentSides(comments, sides, scopeFor != nil), nil
}

func hydrateCommentSidesWithBasis(
	ctx context.Context, q queryer, owner owner, scopeFor *model.Actor, comments []model.Comment,
) (map[string]commentScopes, commentListBasis, error) {
	var query, value string
	switch {
	case owner.IssueKey != nil:
		query, value = issueScopedCommentSideTablesWithBasisQuery, *owner.IssueKey
	case owner.ArtifactID != nil:
		query, value = artifactScopedCommentSideTablesWithBasisQuery, *owner.ArtifactID
	default:
		return nil, commentListBasis{}, errorf(apicode.OwnerInvalid, "owner requires exactly one issue or artifact")
	}
	ids := make([]string, len(comments))
	for index := range comments {
		ids[index] = comments[index].ID
	}
	viewerArg, err := cacheViewerArgument(ctx)
	if err != nil {
		return nil, commentListBasis{}, err
	}
	authorArg := refs.VisibilityArg(*scopeFor)
	args := append([]any{ids, mentionCut(ctx), value, viewerArg, authorArg}, refs.CommentScopeArgs(comments)...)
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, commentListBasis{}, err
	}
	sides, basis, err := scanCommentSideTablesWithBasis(ctx, rows)
	rows.Close()
	if err != nil {
		return nil, commentListBasis{}, err
	}
	return applyCommentSides(comments, sides, true), basis, nil
}

func applyCommentSides(comments []model.Comment, sides map[string]commentSideRows, keepScopes bool) map[string]commentScopes {
	var scopes map[string]commentScopes
	if keepScopes {
		scopes = make(map[string]commentScopes, len(comments))
	}
	for index := range comments {
		comment := &comments[index]
		side := sides[comment.ID]
		comment.Mentions, comment.Deliveries = side.mentions, side.deliveries
		if comment.Mentions == nil {
			comment.Mentions = []model.Mention{}
		}
		if comment.Deliveries == nil {
			comment.Deliveries = []model.CommentDelivery{}
		}
		if !keepScopes {
			continue
		}
		comment.Scope = side.scopes.body
		if comment.ReplyBlock != nil {
			comment.ReplyBlock.Scope = side.scopes.block
		}
		scopes[comment.ID] = side.scopes
	}
	return scopes
}

func (s *server) hydrateWrittenComment(ctx context.Context, tx pgx.Tx, who model.Actor, comment model.Comment) (model.Comment, error) {
	comments, err := s.hydrateCommentSideTables(ctx, tx, who, []model.Comment{comment})
	if err != nil {
		return model.Comment{}, err
	}
	return comments[0], nil
}

func (s *server) freshComment(ctx context.Context, who model.Actor, id string) (model.Comment, error) {
	comment, err := s.loadComment(ctx, s.deps.Store.Pool, id)
	if err != nil {
		return model.Comment{}, err
	}
	comments, err := s.hydrateCommentSideTables(ctx, s.deps.Store.Pool, who, []model.Comment{comment})
	if err != nil {
		return model.Comment{}, err
	}
	return comments[0], nil
}

func (s *server) rereadComment(w http.ResponseWriter, r *http.Request, id string, status int, stored []byte) {
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	comment, err := s.freshComment(r.Context(), who, id)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.writeRefreshed(w, r, status, stored, newShapedComment(comment, wantsDisplayTrees(r)))
}

func (s *server) rereadCommentReply(w http.ResponseWriter, r *http.Request, id string, status int, stored []byte) {
	if status == http.StatusCreated {
		s.rereadComment(w, r, id, status, stored)
		return
	}
	s.rereadDeletedComment(w, r, id, status, stored)
}

func (s *server) rereadDeletedComment(w http.ResponseWriter, r *http.Request, id string, status int, stored []byte) {
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	comment, err := s.freshComment(r.Context(), who, id)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.writeRefreshed(w, r, status, stored, comment)
}

type commentScopes struct {
	body, block model.TextScope
	readerBound bool
}

const commentScopeRowColumns = `ids.id::text, null::text, null::integer, null::text, null::text, null::text, null::boolean, null::text, null::text, null::text, null::text, null::timestamptz`

var scopedCommentSideTablesQuery = `
	select ` + inboxsql.CommentDeliveryColumns + `, false as mention, null::text as body_scope, null::text as block_scope, null::boolean as reader_bound
	from comment_deliveries
	where comment_id = any($1::uuid[])
	union all
	select ` + inboxsql.CommentMentionColumns + `, true, null::text, null::text, null::boolean
	from comment_mentions
	where comment_id = any($1::uuid[]) and ` + inboxsql.CommentMentionAtCut + `
	union all
	select ` + commentScopeRowColumns + `, null::boolean, ids.body_scope, ids.block_scope, ids.reader_bound
	from ` + refs.CommentScopes(4, "$3") + ` ids
	order by comment_id, target, attempt
`

const (
	commentBasisNullColumns = `null::bigint as basis_watermark, null::xid as basis_raised_by, null::bigint as basis_epoch, null::text as basis_storage,
		null::bigint as basis_last_seq, null::timestamptz as basis_created_at, null::boolean as basis_owner_held,
		null::jsonb as basis_viewer, null::boolean as basis_phase, null::text as basis_pending`
	commentBasisNullValues = `null::bigint, null::xid, null::bigint, null::text, null::bigint, null::timestamptz, null::boolean, null::jsonb, null::boolean, null::text`
	commentBasisRowPrefix  = `null::text, null::text, null::integer, null::text, null::text, null::text, null::boolean, null::text, null::text, null::text, null::text, null::timestamptz, null::boolean, null::text, null::text, null::boolean`
)

var (
	issueScopedCommentSideTablesWithBasisQuery    = scopedCommentSideTablesWithBasisSQL("issue")
	artifactScopedCommentSideTablesWithBasisQuery = scopedCommentSideTablesWithBasisSQL("artifact")
)

func scopedCommentSideTablesWithBasisSQL(kind string) string {
	return scopeCacheReadWith("$4", "$5") + `
	select ` + inboxsql.CommentDeliveryColumns + `, false as mention, null::text as body_scope, null::text as block_scope, null::boolean as reader_bound, ` + commentBasisNullColumns + `
	from comment_deliveries
	where comment_id = any($1::uuid[])
	union all
	select ` + inboxsql.CommentMentionColumns + `, true, null::text, null::text, null::boolean, ` + commentBasisNullValues + `
	from comment_mentions
	where comment_id = any($1::uuid[]) and ` + inboxsql.CommentMentionAtCut + `
	union all
	select ` + commentScopeRowColumns + `, null::boolean, ids.body_scope, ids.block_scope, ids.reader_bound, ` + commentBasisNullValues + `
	from ` + refs.CommentScopes(6, cacheReaderValue) + ` ids
	union all
	select ` + commentBasisRowPrefix + `, ` + commentListBasisSelect(kind, "$3") + `
	order by comment_id, target, attempt`
}

type commentSideRows struct {
	mentions   []model.Mention
	deliveries []model.CommentDelivery
	scopes     commentScopes
}

func scanCommentSideTables(rows pgx.Rows) (map[string]commentSideRows, error) {
	sides, _, _, err := scanCommentSideTablesCore(context.Background(), rows)
	return sides, err
}

func scanCommentSideTablesWithBasis(ctx context.Context, rows pgx.Rows) (map[string]commentSideRows, commentListBasis, error) {
	sides, basis, hasBasis, err := scanCommentSideTablesCore(ctx, rows)
	if err != nil {
		return nil, commentListBasis{}, err
	}
	if !hasBasis {
		return nil, commentListBasis{}, errors.New("read comment side tables: no basis row was returned")
	}
	return sides, basis, nil
}

func scanCommentSideTablesCore(ctx context.Context, rows pgx.Rows) (map[string]commentSideRows, commentListBasis, bool, error) {
	fields := rows.FieldDescriptions()
	named := func(name string) int {
		return slices.IndexFunc(fields, func(field pgconn.FieldDescription) bool { return field.Name == name })
	}
	kindColumn, bodyColumn, blockColumn, boundColumn, basisColumn := named("mention"), named("body_scope"), named("block_scope"), named("reader_bound"), named("basis_watermark")
	var rowID pgtype.Text
	var isMention pgtype.Bool
	kind := make([]any, len(fields))
	kind[0] = &rowID
	var afterDelivery []any
	if kindColumn >= 0 {
		kind[kindColumn] = &isMention
		afterDelivery = make([]any, len(fields)-kindColumn)
	}
	var commentID string
	var mention model.Mention
	mentioned := slices.Concat([]any{&commentID, &mention.Target, nil, &mention.Delivery, &mention.SessionID,
		nil, nil, nil, nil, nil, nil, nil}, afterDelivery)
	var body, block *string
	var bound pgtype.Bool
	var scoped []any
	if bodyColumn >= 0 && blockColumn >= 0 {
		scoped = make([]any, len(fields))
		scoped[0], scoped[bodyColumn], scoped[blockColumn] = &commentID, &body, &block
		if boundColumn >= 0 {
			scoped[boundColumn] = &bound
		}
	}
	var basis commentListBasis
	var basisCreatedAt *time.Time
	var basisViewer []byte
	var basisScan []any
	hasBasis := false
	if basisColumn >= 0 && basisColumn+9 < len(fields) {
		basisScan = make([]any, len(fields))
		basisScan[basisColumn] = &basis.watermark
		basisScan[basisColumn+1] = &basis.raisedBy
		basisScan[basisColumn+2] = &basis.epoch
		basisScan[basisColumn+3] = &basis.storage
		basisScan[basisColumn+4] = &basis.lastSeq
		basisScan[basisColumn+5] = &basisCreatedAt
		basisScan[basisColumn+6] = &basis.ownerHeld
		basisScan[basisColumn+7] = &basisViewer
		basisScan[basisColumn+8] = &basis.phase
		basisScan[basisColumn+9] = &basis.pending
	}
	sides := make(map[string]commentSideRows)
	for rows.Next() {
		if kindColumn < 0 {
			return nil, commentListBasis{}, false, errors.New("read comment side tables: no column is named mention")
		}
		rowID, isMention = pgtype.Text{}, pgtype.Bool{}
		if err := rows.Scan(kind...); err != nil {
			return nil, commentListBasis{}, false, err
		}
		if !rowID.Valid {
			if basisScan == nil {
				return nil, commentListBasis{}, false, errors.New("read comment side tables: a basis row, and no basis columns are present")
			}
			basis, basisCreatedAt, basisViewer = commentListBasis{}, nil, nil
			if err := rows.Scan(basisScan...); err != nil {
				return nil, commentListBasis{}, false, err
			}
			basis.viewer = slices.Clone(basisViewer)
			basis.settle()
			basis.createdAt = timeOrZero(basisCreatedAt)
			viewing, err := cacheViewerContext(ctx, basis.viewer)
			if err != nil {
				return nil, commentListBasis{}, false, err
			}
			basis.sight = listAnswerSight(viewing)
			hasBasis = true
			continue
		}
		switch {
		case !isMention.Valid:
			if scoped == nil {
				return nil, commentListBasis{}, false, errors.New("read comment side tables: a row of scopes, and no column is named body_scope or block_scope")
			}
			commentID, body, block, bound = "", nil, nil, pgtype.Bool{}
			if err := rows.Scan(scoped...); err != nil {
				return nil, commentListBasis{}, false, err
			}
			side := sides[commentID]
			side.scopes = commentScopes{body: model.ScopeNamed(body), block: model.ScopeNamed(block), readerBound: bound.Bool}
			sides[commentID] = side
		case isMention.Bool:
			commentID, mention = "", model.Mention{}
			if err := rows.Scan(mentioned...); err != nil {
				return nil, commentListBasis{}, false, err
			}
			side := sides[commentID]
			side.mentions = append(side.mentions, mention)
			sides[commentID] = side
		default:
			delivery, err := scanCommentDelivery(rows, afterDelivery...)
			if err != nil {
				return nil, commentListBasis{}, false, err
			}
			side := sides[delivery.CommentID]
			side.deliveries = append(side.deliveries, delivery)
			sides[delivery.CommentID] = side
		}
	}
	return sides, basis, hasBasis, rows.Err()
}
func addCommentSideRow(row pgx.Row, kindColumn, fields int, sides map[string]commentSideRows) error {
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
			nil, nil, nil, nil, nil, nil, nil, nil); err != nil {
			return err
		}
		side := sides[commentID]
		side.mentions = append(side.mentions, mention)
		sides[commentID] = side
		return nil
	}
	delivery, err := scanCommentDelivery(row, nil)
	if err != nil {
		return err
	}
	side := sides[delivery.CommentID]
	side.deliveries = append(side.deliveries, delivery)
	sides[delivery.CommentID] = side
	return nil
}
