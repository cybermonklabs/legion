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

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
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
	answer, _, err := prepareDisplayResponse(r.Context(), func(ctx context.Context, schema pmdoc.Schema) (commentListResponse, error) {
		return s.readCommentListResponse(r.WithContext(ctx), who, owner, artifactFilter, name, page, schema)
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if answer.etag != "" {
		w.Header().Set("ETag", answer.etag)
	}
	switch {
	case answer.notModified:
		w.WriteHeader(http.StatusNotModified)
	case answer.cached != nil:
		s.listAnswers.writes.Add(1)
		writeListAnswerBytes(w, answer.key.gzip, answer.cached)
	case answer.rows != nil:
		s.writeCommentListAnswer(w, answer.key, answer.rows, answer.keep)
	case answer.atCut:
		writeListAnswerBytes(w, false, answer.encoded)
	default:
		s.writeListAnswer(w, answer.key, answer.encoded, answer.keep)
	}
}

type commentListResponse struct {
	key         listAnswerKey
	etag        string
	notModified bool
	cached      listAnswerBytes
	rows        *commentList
	encoded     listAnswerBytes
	keep        bool
	atCut       bool
}

func (s *server) readCommentListResponse(r *http.Request, who model.Actor, owner owner, artifactFilter, name string, page *threadPage, schema pmdoc.Schema) (commentListResponse, error) {
	ctx := r.Context()
	trees := wantsDisplayTrees(r)
	cut, atCut := asof.CutFrom(ctx)
	answer := commentListResponse{atCut: atCut}
	if !atCut {
		basis, err := s.readCommentListBasis(ctx, owner)
		if err != nil {
			return commentListResponse{}, err
		}
		answer.keep = basis.keeps()
		answer.etag = s.commentListETag(who, owner, artifactFilter, basis, trees, page, schema)
		if requestETagMatches(r, answer.etag) {
			answer.notModified = true
			return answer, nil
		}
		answer.key = listAnswerKeyFor(r, commentListRoute, name, answer.etag)
		if s.listAnswers != nil {
			if cached, held := s.listAnswers.Get(answer.key); held {
				answer.cached = cached
				return answer, nil
			}
		}
		if page == nil {
			answer.rows, err = s.commentListAnswer(ctx, who, owner, artifactFilter, name, trees, basis)
			return answer, err
		}
	}
	var reads any
	if page == nil {
		comments, err := s.loadOwnerComments(ctx, s.deps.Store.Pool, everyReader, who, owner, artifactFilter)
		if err != nil {
			return commentListResponse{}, err
		}
		if _, err := s.commentsAtTheCut(ctx, comments, elementsOf(""), trees); err != nil {
			return commentListResponse{}, err
		}
		reader := s.readDisplayTrees(ctx, trees)
		reads = shapedComments(comments, reader)
		reader.resolve()
	} else {
		var err error
		reads, err = s.readCommentThreadPage(ctx, who, *owner.IssueKey, artifactFilter, *page, trees)
		if err != nil {
			return commentListResponse{}, err
		}
	}
	if err := displayError(ctx); err != nil {
		return commentListResponse{}, err
	}
	var err error
	answer.encoded, err = encodeListAnswer(reads)
	if err == nil && atCut {
		answer.etag = s.pastListETag(cut, answer.encoded, trees, schema)
		answer.notModified = requestETagMatches(r, answer.etag)
	}
	return answer, err
}

type commentListBasis struct {
	commentListStamp
	lastSeq   int64
	createdAt time.Time
	ownerHeld bool
	sight     string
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
	if viewerHidesRows(ctx) {
		basis.sight = listAnswerSight(ctx)
	}
	return basis, nil
}

func (s *server) commentListETag(who model.Actor, owner owner, artifactFilter string, basis commentListBasis, trees bool, page *threadPage, schema pmdoc.Schema) string {
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "issue=%s\ncreated=%d\nartifact=%s\nfilter=%s\nwatermark=%d\nraised_by=%d@%d\nstorage=%s\nlast_seq=%d\n",
		deref(owner.IssueKey), basis.createdAt.UnixMicro(), deref(owner.ArtifactID), artifactFilter, basis.watermark, basis.raisedBy, basis.epoch,
		basis.storage, basis.lastSeq)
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
	return s.listETagUnder(hash, trees, schema)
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
	type threadRead struct {
		comment commentRead
		blocks  *displaymodel.ItemBlocks
	}
	answer, _, err := prepareDisplayResponse(ctx, func(ctx context.Context, _ pmdoc.Schema) (threadRead, error) {
		read, blocks, err := s.readCommentThreadUnder(ctx, who, id, opts)
		return threadRead{comment: read, blocks: blocks}, err
	})
	return answer.comment, answer.blocks, err
}

func (s *server) readCommentThreadUnder(ctx context.Context, who model.Actor, id string, opts commentThreadOptions) (commentRead, *displaymodel.ItemBlocks, error) {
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
		err = pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			if err := stages(func(b *pgx.Batch) pgx.BatchResults { return pool.SendTxBatchInOneTrip(ctx, tx, b) }); err != nil {
				return err
			}
			read, err := s.itemBlocks(ctx, tx, who, refs.ItemComment, id)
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

func projectStatusComment(ctx context.Context, author model.Actor, body string) string {
	if !viewerHidesRows(ctx) || !contracts.IsDispatchStatusCommentActor(author.Kind, author.ID) {
		return body
	}
	redacted, _ := contracts.RedactDispatchStatusComment(body, projectSeen(ctx))
	return redacted
}

func projectStatusComments(ctx context.Context, comments []model.Comment) {
	if !viewerHidesRows(ctx) {
		return
	}
	for i := range comments {
		comment := &comments[i]
		comment.Body = projectStatusComment(ctx, comment.Author, comment.Body)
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
	statement, arguments := commentSidesQuery(ctx, scopeFor, comments)
	rows, err := q.Query(ctx, statement, arguments...)
	if err != nil {
		return nil, err
	}
	sides, err := scanCommentSideTables(rows)
	rows.Close()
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
	s.writeRefreshed(w, r, status, stored, newShapedComment(r.Context(), comment, wantsDisplayTrees(r)))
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
