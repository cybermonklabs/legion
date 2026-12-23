package api

import (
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

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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
		etag := s.commentListETag(who, owner, artifactFilter, basis, trees, page)
		if answerNotModified(w, r, etag) {
			return
		}
		key = listAnswerKeyFor(r, commentListRoute, name, etag)
		if s.listAnswers.answer(w, key) {
			return
		}
		if page == nil {
			answer, err := s.commentListAnswer(r.Context(), who, owner, artifactFilter, name, trees, basis)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			s.writeCommentListAnswer(w, key, answer, basis.keeps())
			return
		}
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
}

func (b commentListBasis) keeps() bool {
	return b.ownerHeld && !b.unstored
}

var (
	issueCommentListBasisQuery = `
			select ` + commentListStampSQL + `,
			       coalesce(i.last_seq, 0), i.created_at, i.key is not null
			from (values (1)) as one(x)
			left join issues i on i.key = $1
			left join (select seq, xmin from comment_watermarks where issue_key = $1) w on true
		`
	artifactCommentListBasisQuery = `
			select ` + commentListStampSQL + `,
			       coalesce((select max(seq) from events where artifact_id = $1), 0),
			       null::timestamptz,
			       exists(select 1 from artifacts where id = $1)
			from (values (1)) as one(x)
			left join (select seq, xmin from comment_watermarks where artifact_id = $1) w on true
		`
)

// readCommentListBasis reads, in one statement, the basis of a list that answers every comment of
// its owner. Each counter reads 0, the stamp no transaction and created_at the zero time where no
// row answers - an owner nothing has written carries no counter, a document has no created_at,
// and a key no issue holds answers the empty list rather than a refusal, as this route has always
// done - so a list never written and one whose owner does not exist are one case in the answer.
// They are two for the server's own keeping: the empty list of an owner no row holds is kept under
// no key, since that key is the path the caller spelled (writeKeptListAnswer). The issue's row and
// the watermark's are each read once, joined to a one-row table so that a key no row holds still
// answers a row.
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
	if err := s.deps.Store.Pool.QueryRow(ctx, query, value).Scan(&basis.watermark, &basis.raisedBy, &basis.epoch, &basis.storage,
		&basis.lastSeq, &createdAt, &basis.ownerHeld); err != nil {
		return commentListBasis{}, fmt.Errorf("read the comment list's watermark: %w", err)
	}
	basis.settle()
	basis.createdAt = timeOrZero(createdAt)
	return basis, nil
}

func (s *server) commentListETag(who model.Actor, owner owner, artifactFilter string, basis commentListBasis, trees bool, page *threadPage) string {
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "issue=%s\ncreated=%d\nartifact=%s\nfilter=%s\nwatermark=%d\nraised_by=%d@%d\nstorage=%s\nlast_seq=%d\n",
		deref(owner.IssueKey), basis.createdAt.UnixMicro(), deref(owner.ArtifactID), artifactFilter, basis.watermark, basis.raisedBy, basis.epoch,
		basis.storage, basis.lastSeq)
	writeReader(hash, who)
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

// readReplyChainFor returns every comment query answers for seedValue, in its order, each reply's
// block read for who, naming for scopeFor the document each reply's body resolves against
// (hydrateCommentReads); nil names none, as a write's answer does.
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

// hydrateCommentReads is hydrateCommentSideTables for a read that answers scopeFor: each comment
// also names the document its body's `#id`s resolve against for that reader (model.TextScope,
// refs.CommentScopes, read for all the comments at once from the rows in hand), which the
// statement that reads the comments' mentions and delivery attempts reads beside them
// (scopedCommentSideTablesQuery), so the read costs no statement and no round trip more. who is
// the reader of each reply's block, which a kept list reads as everyReader while it names the
// documents for its own reader.
func (s *server) hydrateCommentReads(ctx context.Context, q queryer, who, scopeFor model.Actor, comments []model.Comment) ([]model.Comment, error) {
	comments, _, err := s.hydrateComments(ctx, q, who, &scopeFor, comments)
	return comments, err
}

// hydrateComments is the hydration both of those make: hydrateCommentReplyBlocks loads the block
// each reply answers for who, then hydrateCommentSides reads the comments' mentions and delivery
// attempts, and where scopeFor is not nil each comment's documents for that reader beside them,
// which it also answers by comment. A comment with no mention or attempt answers empty lists, and
// its Scope and its block's are set only where scopeFor is not nil.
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
	scopes, err := hydrateCommentSides(ctx, q, scopeFor, comments)
	if err != nil {
		return nil, nil, err
	}
	return comments, scopes, nil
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
		rows, err = q.Query(ctx, scopedCommentSideTablesQuery, append([]any{ids, cut, refs.VisibilityArg(*scopeFor)}, refs.CommentScopeArgs(comments)...)...)
	}
	if err != nil {
		return nil, err
	}
	sides, err := scanCommentSideTables(rows)
	rows.Close()
	if err != nil {
		return nil, err
	}
	var scopes map[string]commentScopes
	if scopeFor != nil {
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
		if scopeFor == nil {
			continue
		}
		comment.Scope = side.scopes.body
		if comment.ReplyBlock != nil {
			comment.ReplyBlock.Scope = side.scopes.block
		}
		scopes[comment.ID] = side.scopes
	}
	return scopes, nil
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

// commentScopes are the documents a read names for one comment for its reader (model.TextScope):
// its body's, and the excerpt's of the block it answers, which is the scope of the item holding
// that block; and readerBound, whether another reader may read either otherwise
// (refs.CommentScopesReaderBound).
type commentScopes struct {
	body, block model.TextScope
	readerBound bool
}

// commentScopeRowColumns fills the inboxsql.CommentDeliveryColumns positions in the scope arm:
// the listed comment's ID and typed nulls for the other columns. Keep the order and types aligned.
const commentScopeRowColumns = `ids.id::text, null::text, null::integer, null::text, null::text, null::text, null::boolean, null::text, null::text, null::text, null::text, null::timestamptz`

// scopedCommentSideTablesQuery adds scopes to inboxsql.CommentSideTablesAtCut for a read that names
// each comment's documents for the reader bound at $3. Its first two arms have null body_scope,
// block_scope and reader_bound after the kind. The mention arm excludes mentions added after
// the cut at $2. The last arm has a row per distinct comment: its ID (commentScopeRowColumns),
// a null kind, the scope of its body and of the block it answers (refs.CommentScopes, bound
// from $4 by refs.CommentScopeArgs), and whether another reader may read either otherwise
// (refs.CommentScopesReaderBound), which walks nothing where the store reserves no node a scope
// reads. A comment two Inbox threads hold is listed twice in the input, and refs.CommentScopes
// answers it once.
var scopedCommentSideTablesQuery = `
	select ` + inboxsql.CommentDeliveryColumns + `, false as mention, null::text as body_scope, null::text as block_scope, null::boolean as reader_bound
	from comment_deliveries
	where comment_id = any($1::uuid[])
	union all
	select ` + inboxsql.CommentMentionColumns + `, true, null::text, null::text, null::boolean
	from comment_mentions
	where comment_id = any($1::uuid[]) and ` + inboxsql.CommentMentionAtCut + `
	union all
	select ` + commentScopeRowColumns + `, null::boolean, ids.body_scope, ids.block_scope,
		` + refs.CommentScopesReaderBound("ids.id", "ids.replies_to_block") + `
	from ` + refs.CommentScopes(4, "$3") + ` ids
	order by comment_id, target, attempt
`

type commentSideRows struct {
	mentions   []model.Mention
	deliveries []model.CommentDelivery
	scopes     commentScopes
}

func scanCommentSideTables(rows pgx.Rows) (map[string]commentSideRows, error) {
	fields := rows.FieldDescriptions()
	named := func(name string) int {
		return slices.IndexFunc(fields, func(field pgconn.FieldDescription) bool { return field.Name == name })
	}
	kindColumn, bodyColumn, blockColumn, boundColumn := named("mention"), named("body_scope"), named("block_scope"), named("reader_bound")
	var isMention pgtype.Bool
	kind := make([]any, len(fields))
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
	sides := make(map[string]commentSideRows)
	for rows.Next() {
		if kindColumn < 0 {
			return nil, errors.New("read comment side tables: no column is named mention")
		}
		if err := rows.Scan(kind...); err != nil {
			return nil, err
		}
		switch {
		case !isMention.Valid:
			if scoped == nil {
				return nil, errors.New("read comment side tables: a row of scopes, and no column is named body_scope or block_scope")
			}
			commentID, body, block, bound = "", nil, nil, pgtype.Bool{}
			if err := rows.Scan(scoped...); err != nil {
				return nil, err
			}
			side := sides[commentID]
			side.scopes = commentScopes{body: model.ScopeNamed(body), block: model.ScopeNamed(block), readerBound: bound.Bool}
			sides[commentID] = side
		case isMention.Bool:
			commentID, mention = "", model.Mention{}
			if err := rows.Scan(mentioned...); err != nil {
				return nil, err
			}
			side := sides[commentID]
			side.mentions = append(side.mentions, mention)
			sides[commentID] = side
		default:
			delivery, err := scanCommentDelivery(rows, afterDelivery...)
			if err != nil {
				return nil, err
			}
			side := sides[delivery.CommentID]
			side.deliveries = append(side.deliveries, delivery)
			sides[delivery.CommentID] = side
		}
	}
	return sides, rows.Err()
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
