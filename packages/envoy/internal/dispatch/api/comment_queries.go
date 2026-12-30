package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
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
		page, err = parseThreadPage(r.URL.Query(), "in", "none")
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
	owed      string
	sight     string
}

func (b commentListBasis) keeps() bool {
	return b.ownerHeld && !b.unstored
}

const owedIndexesReadWhole = 256

func commentsOwedIndexSQL(column string) string {
	owed := fmt.Sprintf(`from comment_block_state where owed_at is not null order by owed_at limit %d`, owedIndexesReadWhole+1)
	named := func(id string) string {
		return `md5(string_agg(` + id + `::text || '@' || floor(extract(epoch from s.owed_at) * 1000000)::bigint, ',' order by ` + id + `))`
	}
	return fmt.Sprintf(`coalesce(case when (select count(*) from (select %[1]s) o) <= %[2]d
			         then (select %[3]s from (select comment_id, owed_at %[1]s) s
			               join comments c on c.id = s.comment_id where c.%[5]s = $1)
			         else (select %[4]s from comments c
			               cross join lateral (select owed_at from comment_block_state where comment_id = c.id offset 0) s
			               where c.%[5]s = $1 and s.owed_at is not null)
			       end, '')`, owed, owedIndexesReadWhole, named("s.comment_id"), named("c.id"), column)
}

var (
	issueCommentListBasisQuery = `
			select ` + commentListStampSQL + `,
			       coalesce(i.last_seq, 0), i.created_at, i.key is not null, ` + commentsOwedIndexSQL("issue_key") + `
			from (values (1)) as one(x)
			left join issues i on i.key = $1
			left join (select seq, xmin from comment_watermarks where issue_key = $1) w on true
		`
	artifactCommentListBasisQuery = `
			select ` + commentListStampSQL + `,
			       coalesce((select max(seq) from events where artifact_id = $1), 0),
			       null::timestamptz,
			       exists(select 1 from artifacts where id = $1), ` + commentsOwedIndexSQL("artifact_id") + `
			from (values (1)) as one(x)
			left join (select seq, xmin from comment_watermarks where artifact_id = $1) w on true
		`
)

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
		&basis.lastSeq, &createdAt, &basis.ownerHeld, &basis.owed); err != nil {
		return commentListBasis{}, fmt.Errorf("read the comment list's watermark: %w", err)
	}
	basis.settle()
	basis.createdAt = timeOrZero(createdAt)
	if viewerHidesRows(ctx) {
		basis.sight = listAnswerSight(ctx)
	}
	return basis, nil
}

func (s *server) commentListETag(who model.Actor, owner owner, artifactFilter string, basis commentListBasis, trees bool, page *threadPage) string {
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "issue=%s\ncreated=%d\nartifact=%s\nfilter=%s\nwatermark=%d\nraised_by=%d@%d\nstorage=%s\nlast_seq=%d\nowed=%s\n",
		deref(owner.IssueKey), basis.createdAt.UnixMicro(), deref(owner.ArtifactID), artifactFilter, basis.watermark, basis.raisedBy, basis.epoch,
		basis.storage, basis.lastSeq, basis.owed)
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
	switch {
	case owner.IssueKey != nil:
		return comment.IssueKey != nil && *comment.IssueKey == *owner.IssueKey
	case owner.ArtifactID != nil:
		return comment.ArtifactID != nil && *comment.ArtifactID == *owner.ArtifactID
	case owner.SessionID != nil:
		return comment.IssueKey == nil && comment.ArtifactID == nil &&
			comment.DirectSessionID != nil && *comment.DirectSessionID == *owner.SessionID
	}
	return false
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
	replaced, ok := s.admitsDirectPostReadAs(w, r)
	if !ok {
		return
	}
	if !requireUUIDPath(w, r, "comment", apicode.CommentIDInput) {
		return
	}
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	read, _, err := s.readCommentThread(r.Context(), who, r.PathValue("id"), commentThreadOptions{trees: wantsDisplayTrees(r)})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	read.ReplacedSession, err = s.commentDeliveryPredecessor(r, who, read.Comment)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if replaced != "" {
		read.ReplacedSession = replaced
	}
	WriteJSON(w, http.StatusOK, read)
}

func (s *server) commentDeliveryPredecessor(r *http.Request, caller model.Actor, comment shapedComment) (string, error) {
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
	principal, err := s.callerPrincipal(r)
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
			return "", errorf(apicode.EnvoyUnavailable, "Dispatch is still recording delivery attempt %d", attempt)
		}
		if old == nil || *old == session || !model.DeliveryTaken(delivery.State) {
			return "", nil
		}
		holder, err := s.lookUpRoleHolderReply(r.Context(), target, old, caller, principal)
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

type commentThreadOptions struct {
	trees         bool
	v2            bool
	includeBlocks bool
}

func commentNotFoundV2(id string) error {
	return errorf(apicode.CommentNotFound, "no comment has the id %s", id)
}

func (s *server) readCommentThread(ctx context.Context, who model.Actor, id string, opts commentThreadOptions) (commentRead, *displaymodel.ItemBlocks, error) {
	var first pgx.Batch
	comments := make([]model.Comment, 1)
	first.Queue(commentRowQuery, id).QueryRow(func(row pgx.Row) error {
		var err error
		comments[0], err = scanComment(row)
		if opts.v2 && errors.Is(err, pgx.ErrNoRows) {
			return commentNotFoundV2(id)
		}
		return err
	})
	queueCommentThreadReplies(&first, id, &comments)
	var applySides func()
	var applyCut func() map[string]bool
	reply := elementsOf("/replies")
	stages := func(send func(*pgx.Batch) pgx.BatchResults) error {
		if err := send(&first).Close(); err != nil {
			return err
		}
		var second pgx.Batch
		var err error
		if applySides, err = queueCommentSideTables(ctx, &second, who, &who, comments); err != nil {
			return err
		}
		applyCut = queueCommentsAtTheCut(ctx, &second, comments, func(index int) string {
			if index == 0 {
				return "/comment"
			}
			return reply(index - 1)
		}, opts.trees)
		return send(&second).Close()
	}
	pool := s.deps.Store.Pool
	var blocks *displaymodel.ItemBlocks
	var err error
	if opts.includeBlocks {
		var reader model.Actor
		if reader, err = s.graphReader(ctx, who); err != nil {
			return commentRead{}, nil, err
		}
		err = pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			if err := stages(func(b *pgx.Batch) pgx.BatchResults { return pool.SendTxBatchInOneTrip(ctx, tx, b) }); err != nil {
				return err
			}
			read, err := s.itemBlocks(ctx, tx, asPostOwner(reader, comments[0].DirectSessionID), refs.ItemComment, id)
			blocks = &read
			return err
		})
	} else {
		err = stages(func(b *pgx.Batch) pgx.BatchResults { return pool.SendBatchInOneTrip(ctx, b) })
	}
	if err != nil {
		return commentRead{}, nil, err
	}
	applySides()
	undatedBlocks := applyCut()
	root := &comments[0]
	if !anchorAtTheCut(ctx, root.Anchor, "/comment", undatedBlocks[root.ID]) {
		root.AnchorPosition, err = s.anchorBlock(ctx, root.Anchor)
		if err != nil {
			return commentRead{}, nil, err
		}
	}
	reader := s.readDisplayTrees(ctx, opts.trees)
	read := commentRead{Replies: shapedComments(comments[1:], reader)}
	read.Comment.Comment = *root
	read.Comment.shape(reader)
	if blocks != nil {
		shapeItemBlocks(blocks, reader)
	}
	reader.resolve()
	return read, blocks, nil
}

func (s *server) readCommentThreadRows(ctx context.Context, who model.Actor, id string) ([]model.Comment, error) {
	pool := s.deps.Store.Pool
	comments := make([]model.Comment, 1)
	var first pgx.Batch
	first.Queue(commentRowQuery, id).QueryRow(func(row pgx.Row) error {
		var err error
		comments[0], err = scanComment(row)
		return err
	})
	queueCommentThreadReplies(&first, id, &comments)
	if err := pool.SendBatchInOneTrip(ctx, &first).Close(); err != nil {
		return nil, err
	}
	var second pgx.Batch
	applySides, err := queueCommentSideTables(ctx, &second, who, &who, comments)
	if err != nil {
		return nil, err
	}
	if err := pool.SendBatchInOneTrip(ctx, &second).Close(); err != nil {
		return nil, err
	}
	applySides()
	return comments, nil
}

const replyChainQuery = `
		with recursive replies as (
			select ` + inboxsql.CommentThreadColumns + `
			from comments c where c.%s = $1
			union
			select ` + inboxsql.CommentThreadColumns + `
			from replies r
			join lateral (
				select ` + inboxsql.CommentThreadColumns + `
				from comments c where c.reply_to = r.id
				offset 0
			) c on true
		)
		select ` + inboxsql.CommentColumns + `
		from replies
		order by created_at, id`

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

func (s *server) loadReplyChain(ctx context.Context, q queryer, who model.Actor, seedColumn, seedValue string) ([]model.Comment, error) {
	rows, err := q.Query(ctx, fmt.Sprintf(replyChainQuery, seedColumn), seedValue)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	replies, err := scanReplyChain(rows, []model.Comment{})
	if err != nil {
		return nil, err
	}
	return s.hydrateCommentSideTables(ctx, q, who, replies)
}

func queueCommentThreadReplies(b *pgx.Batch, id string, replies *[]model.Comment) {
	b.Queue(commentThreadRepliesQuery, id).Query(func(rows pgx.Rows) error {
		var err error
		*replies, err = scanReplyChain(rows, *replies)
		return err
	})
}

func queueReplyChain(b *pgx.Batch, seedColumn, seedValue string, replies *[]model.Comment) {
	b.Queue(fmt.Sprintf(replyChainQuery, seedColumn), seedValue).Query(func(rows pgx.Rows) error {
		var err error
		*replies, err = scanReplyChain(rows, *replies)
		return err
	})
}

func scanReplyChain(rows pgx.Rows, replies []model.Comment) ([]model.Comment, error) {
	for rows.Next() {
		reply, err := scanComment(rows)
		if err != nil {
			return nil, err
		}
		replies = append(replies, reply)
	}
	return replies, rows.Err()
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

const commentRowQuery = `
		select ` + inboxsql.CommentColumns + `
		from comments where id = $1
	`

func (s *server) loadComment(ctx context.Context, q queryer, id string) (model.Comment, error) {
	return scanComment(q.QueryRow(ctx, commentRowQuery, id))
}

var errReplyOutsideOwner = errorf(apicode.InvalidComment, "reply_to must identify a comment on this owner")

func (s *server) loadOwnedComment(
	ctx context.Context, tx pgx.Tx, owner owner, id string,
) (model.Comment, error) {
	if owner.SessionID != nil {
		if err := lockDirectPost(ctx, tx, id); err != nil {
			return model.Comment{}, err
		}
	}
	comment, err := s.loadComment(ctx, tx, id)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !commentHasOwner(comment, owner)) {
		return model.Comment{}, errReplyOutsideOwner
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
		&comment.DirectSessionID, &comment.BroadcastID, &comment.Moved,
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
	if onMessageRoute(ctx) {
		if err := loadAnswerTargets(ctx, q, comments); err != nil {
			return nil, nil, err
		}
	}
	return comments, scopes, nil
}

func loadAnswerTargets(ctx context.Context, q queryer, comments []model.Comment) error {
	answers := map[string]*model.Comment{}
	for index := range comments {
		if comment := &comments[index]; comment.Answers != nil {
			answers[comment.ID] = comment
		}
	}
	if len(answers) == 0 {
		return nil
	}
	targets, err := answerTargets(ctx, q, slices.Collect(maps.Keys(answers)))
	if err != nil {
		return err
	}
	for id, target := range targets {
		answers[id].AnswerTarget = &target
	}
	return nil
}

func answerTargets(ctx context.Context, q queryer, ids []string) (map[string]string, error) {
	rows, err := q.Query(ctx, `
		select c.id::text, coalesce(c.answer_target, answered.target)
		from comments c
		left join comment_deliveries answered on answered.comment_id = c.answers and answered.reply_id = c.id
		where c.id = any($1::uuid[]) and coalesce(c.answer_target, answered.target) is not null`, ids)
	if err != nil {
		return nil, fmt.Errorf("read the targets of answers: %w", err)
	}
	targets := map[string]string{}
	var id, target string
	_, err = pgx.ForEachRow(rows, []any{&id, &target}, func() error {
		targets[id] = target
		return nil
	})
	return targets, err
}

func projectStatusComments(ctx context.Context, comments []model.Comment) {
	for i := range comments {
		comments[i].Body = shownCommentBody(ctx, comments[i].Author, comments[i].Body)
	}
}

func shownCommentBody(ctx context.Context, author model.Actor, body string) string {
	viewer, held := viewerFrom(ctx)
	if !held {
		return body
	}
	return refs.ShownCommentBody(viewer, author, body)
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
		select comment_id::text, target, delivery, resolved_session_id, added_at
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
		if err := rows.Scan(&commentID, &mention.Target, &mention.Delivery, &mention.SessionID, &mention.AddedAt); err != nil {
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
	statement, arguments := commentSidesQuery(ctx, scopeFor, comments)
	rows, err := q.Query(ctx, statement, arguments...)
	if err != nil {
		return nil, err
	}
	sides, err := scanCommentSideTables(rows)
	if err != nil {
		return nil, err
	}
	scopes := applyCommentSides(comments, sides, scopeFor != nil)
	if err := loadCommentAttemptTimes(ctx, q, failedCommentAttempts(comments)); err != nil {
		return nil, err
	}
	return scopes, nil
}

func commentSidesQuery(ctx context.Context, scopeFor *model.Actor, comments []model.Comment) (string, []any) {
	ids := make([]string, len(comments))
	for index := range comments {
		ids[index] = comments[index].ID
	}
	statement := inboxsql.CommentSideTablesAtCut
	arguments := []any{ids, mentionCut(ctx)}
	if scopeFor != nil {
		statement = scopedCommentSideTablesQuery
		arguments = append(arguments, refs.VisibilityArg(*scopeFor))
		arguments = append(arguments, refs.CommentScopeArgs(comments)...)
	}
	return statement, arguments
}

func queueCommentSides(ctx context.Context, b *pgx.Batch, scopeFor *model.Actor, comments []model.Comment) func() map[string]commentScopes {
	statement, arguments := commentSidesQuery(ctx, scopeFor, comments)
	var sides map[string]commentSideRows
	b.Queue(statement, arguments...).Query(func(rows pgx.Rows) error {
		var err error
		sides, err = scanCommentSideTables(rows)
		return err
	})
	return func() map[string]commentScopes {
		return applyCommentSides(comments, sides, scopeFor != nil)
	}
}

func applyCommentSides(comments []model.Comment, sides map[string]commentSideRows, scoped bool) map[string]commentScopes {
	var scopes map[string]commentScopes
	if scoped {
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
		if scoped {
			comment.Scope = side.scopes.body
			if comment.ReplyBlock != nil {
				comment.ReplyBlock.Scope = side.scopes.block
			}
			scopes[comment.ID] = side.scopes
		}
	}
	return scopes
}

func queueCommentSideTables(ctx context.Context, b *pgx.Batch, who model.Actor, scopeFor *model.Actor, comments []model.Comment) (func(), error) {
	applySides := queueCommentSides(ctx, b, scopeFor, comments)
	applyTimes := queueCommentAttemptTimes(ctx, b, comments)
	applyBlocks, err := queueCommentReplyBlocks(ctx, b, who, comments)
	if err != nil {
		return nil, err
	}
	return func() {
		applyBlocks()
		applySides()
		applyTimes()
		projectStatusComments(ctx, comments)
	}, nil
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
	switch {
	case status == http.StatusAccepted && s.replayDefinitionAnswer(w, r, id, status, stored):
	case status == http.StatusCreated:
		s.rereadComment(w, r, id, status, stored)
	default:
		s.rereadDeletedComment(w, r, id, status, stored)
	}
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

const commentScopeRowColumns = `ids.id::text, null::text, null::integer, null::text, null::text, null::text, null::boolean, ` +
	`null::text, null::text, null::text, null::text, null::timestamptz, null::jsonb, null::timestamptz, null::text, ` +
	`null::timestamptz, null::text, null::boolean, null::text, null::boolean`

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
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the comments' side tables: %w", err)
	}
	fields := rows.FieldDescriptions()
	named := func(name string) int {
		return slices.IndexFunc(fields, func(field pgconn.FieldDescription) bool { return field.Name == name })
	}
	kindColumn, bodyColumn, blockColumn, boundColumn := named("mention"), named("body_scope"), named("block_scope"), named("reader_bound")
	if kindColumn < 0 {
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return nil, errors.New("read comment side tables: no column is named mention")
	}
	var isMention pgtype.Bool
	kind := make([]any, len(fields))
	kind[kindColumn] = &isMention
	afterDelivery := make([]any, len(fields)-kindColumn)
	var commentID string
	var mention model.Mention
	mentioned := make([]any, len(fields))
	mentioned[0], mentioned[1], mentioned[3], mentioned[4] = &commentID, &mention.Target, &mention.Delivery, &mention.SessionID
	mentioned[11] = &mention.AddedAt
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
