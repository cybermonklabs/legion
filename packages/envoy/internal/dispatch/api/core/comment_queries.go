package core

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"

	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/threadpage"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func (s *Server) AnswerCommentList(w http.ResponseWriter, r *http.Request, who model.Actor, owner Owner, artifactFilter, name string) {
	var page *threadpage.Page
	if owner.IssueKey != nil {
		if RefuseThreadPageAtCut(w, r) {
			return
		}
		var err error
		page, err = threadpage.Parse(r.URL.Query(), "in", "none")
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	trees := texttrees.Wanted(r)
	cut, atCut := asof.CutFrom(r.Context())
	var key ListAnswerKey
	var basis CommentListBasis
	if !atCut {
		var err error
		generation := s.ListAnswerGeneration()
		basis, err = s.ReadCommentListBasis(r.Context(), owner)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		etag := s.commentListETag(who, owner, artifactFilter, basis, trees, page)
		if AnswerNotModified(w, r, etag) {
			return
		}
		key = s.ListAnswerKeyFor(r, generation, commentListRoute, name, etag)
		if s.ListAnswers.Answer(w, key) {
			return
		}
		if page == nil {
			answer, err := s.CommentListAnswer(r.Context(), who, owner, artifactFilter, name, trees, basis)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			s.writeCommentListAnswer(w, key, answer, basis.Keeps())
			return
		}
	}
	var reads any
	var err error
	if page == nil {
		var comments []model.Comment
		comments, err = s.LoadOwnerComments(r.Context(), s.Deps.Store.Pool, EveryReader, who, owner, artifactFilter)
		if err == nil {
			_, err = s.CommentsAtTheCut(r.Context(), comments, asof.ElementsOf(""), trees)
		}
		if err == nil {
			reader := s.ReadDisplayTrees(r.Context(), trees)
			reads = texttrees.ShapedComments(comments, reader)
			reader.Resolve()
		}
	} else {
		reads, err = s.readCommentThreadPage(r.Context(), who, *owner.IssueKey, artifactFilter, *page, trees)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	encoded, err := EncodeListAnswer(reads)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if atCut {
		s.WritePastListAnswer(w, r, cut, encoded, trees)
		return
	}
	s.WriteListAnswer(w, key, encoded, basis.Keeps())
}

type CommentListBasis struct {
	commentListStamp
	LastSeq   int64     `json:"-" dispatch:"private"`
	CreatedAt time.Time `json:"-" dispatch:"private"`
	OwnerHeld bool      `json:"-" dispatch:"private"`
	Owed      string    `json:"-" dispatch:"private"`
	Sight     string    `json:"-" dispatch:"private"`
	// generation is the comment lists' generation (CommentListCache.Forget) before the read of
	// the basis, the read's first: a list built from a basis read before Forget is not kept.
	generation uint64
}

func (b CommentListBasis) Keeps() bool {
	return b.OwnerHeld && !b.unstored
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

func (s *Server) ReadCommentListBasis(ctx context.Context, owner Owner) (CommentListBasis, error) {
	var query, value string
	switch {
	case owner.IssueKey != nil:
		query, value = issueCommentListBasisQuery, *owner.IssueKey
	case owner.ArtifactID != nil:
		query, value = artifactCommentListBasisQuery, *owner.ArtifactID
	default:
		return CommentListBasis{}, Errorf(apicode.OwnerInvalid, "owner requires exactly one issue or artifact")
	}
	basis := CommentListBasis{generation: s.CommentLists.generationNow()}
	var createdAt *time.Time
	if err := s.Deps.Store.Pool.QueryRow(ctx, query, value).Scan(&basis.Watermark, &basis.RaisedBy, &basis.Epoch, &basis.Storage,
		&basis.LastSeq, &createdAt, &basis.OwnerHeld, &basis.Owed); err != nil {
		return CommentListBasis{}, fmt.Errorf("read the comment list's watermark: %w", err)
	}
	basis.settle()
	basis.CreatedAt = timeOrZero(createdAt)
	if ViewerHidesRows(ctx) {
		basis.Sight = listAnswerSight(ctx)
	}
	return basis, nil
}

func (s *Server) commentListETag(who model.Actor, owner Owner, artifactFilter string, basis CommentListBasis, trees bool, page *threadpage.Page) string {
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "issue=%s\ncreated=%d\nartifact=%s\nfilter=%s\nwatermark=%d\nraised_by=%d@%d\nstorage=%s\nlast_seq=%d\nowed=%s\n",
		Deref(owner.IssueKey), basis.CreatedAt.UnixMicro(), Deref(owner.ArtifactID), artifactFilter, basis.Watermark, basis.RaisedBy, basis.Epoch,
		basis.Storage, basis.LastSeq, basis.Owed)
	WriteReader(hash, who)
	if basis.Sight != "" {
		_, _ = fmt.Fprintf(hash, "sight=%s\n", basis.Sight)
	}
	if page != nil {
		before := ""
		if page.Before != nil {
			before = page.Before.Cursor()
		}
		_, _ = fmt.Fprintf(hash, "order=activity\nlimit=%d\nbefore=%q\nauthor=%q\nperson=%q\n",
			page.Limit, before, page.Author, page.Person)
	}
	return s.ListETag(hash, trees)
}

func (s *Server) LoadOwnerComments(ctx context.Context, q Queryer, who, scopeFor model.Actor, owner Owner, artifactFilter string) ([]model.Comment, error) {
	comments, err := readOwnerComments(ctx, q, owner, artifactFilter)
	if err != nil {
		return nil, err
	}
	return s.HydrateCommentReads(ctx, q, who, scopeFor, comments)
}

func readOwnerComments(ctx context.Context, q Queryer, owner Owner, artifactFilter string) ([]model.Comment, error) {
	return queryOwnerComments(ctx, q, owner, artifactFilter, "")
}

func readOwnerCommentsAmong(ctx context.Context, q Queryer, owner Owner, artifactFilter string, ids []string) ([]model.Comment, error) {
	return queryOwnerComments(ctx, q, owner, artifactFilter, ` and id = any($3::uuid[])`, ids)
}

func queryOwnerComments(ctx context.Context, q Queryer, owner Owner, artifactFilter, among string, extra ...any) ([]model.Comment, error) {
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
		comment, err := ScanComment(rows)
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

func commentOwnerColumn(owner Owner) (column, value string, err error) {
	switch {
	case owner.IssueKey != nil:
		return "issue_key", *owner.IssueKey, nil
	case owner.ArtifactID != nil:
		return "artifact_id", *owner.ArtifactID, nil
	}
	return "", "", Errorf(apicode.OwnerInvalid, "owner requires exactly one issue or artifact")
}

func commentHasOwner(comment model.Comment, owner Owner) bool {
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

type CommentRead struct {
	Comment         displaymodel.ShapedComment   `json:"comment"`
	Replies         []displaymodel.ShapedComment `json:"replies"`
	ReplacedSession string                       `json:"replaced_session,omitempty"`
}

const ReplyChainQuery = `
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

func (s *Server) LoadReplyChain(ctx context.Context, q Queryer, who model.Actor, seedColumn, seedValue string) ([]model.Comment, error) {
	rows, err := q.Query(ctx, fmt.Sprintf(ReplyChainQuery, seedColumn), seedValue)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	replies, err := ScanReplyChain(rows, []model.Comment{})
	if err != nil {
		return nil, err
	}
	return s.HydrateCommentSideTables(ctx, q, who, replies)
}

func ScanReplyChain(rows pgx.Rows, replies []model.Comment) ([]model.Comment, error) {
	for rows.Next() {
		reply, err := ScanComment(rows)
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

const CommentRowQuery = `
		select ` + inboxsql.CommentColumns + `
		from comments where id = $1
	`

func (s *Server) LoadComment(ctx context.Context, q Queryer, id string) (model.Comment, error) {
	return ScanComment(q.QueryRow(ctx, CommentRowQuery, id))
}

var errReplyOutsideOwner = Errorf(apicode.InvalidComment, "reply_to must identify a comment on this owner")

func (s *Server) loadOwnedComment(
	ctx context.Context, q Queryer, owner Owner, id string,
) (model.Comment, error) {
	if tx, writes := q.(LockedDirectPosts); writes && owner.SessionID != nil {
		if err := LockDirectPost(ctx, tx, id); err != nil {
			return model.Comment{}, err
		}
	}
	comment, err := s.LoadComment(ctx, q, id)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !commentHasOwner(comment, owner)) {
		return model.Comment{}, errReplyOutsideOwner
	}
	if err != nil {
		return model.Comment{}, err
	}
	return comment, nil
}

func ScanComment(row pgx.Row, extra ...any) (model.Comment, error) {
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
	comment.ResolvedAt = apiform.TimestampPtr(resolvedAt)
	comment.EditedAt = apiform.TimestampPtr(editedAt)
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

func (s *Server) HydrateCommentSideTables(ctx context.Context, q Queryer, who model.Actor, comments []model.Comment) ([]model.Comment, error) {
	comments, _, err := s.HydrateComments(ctx, q, who, nil, comments)
	return comments, err
}

func (s *Server) HydrateCommentReads(ctx context.Context, q Queryer, who, scopeFor model.Actor, comments []model.Comment) ([]model.Comment, error) {
	comments, _, err := s.HydrateComments(ctx, q, who, &scopeFor, comments)
	return comments, err
}

func (s *Server) HydrateComments(ctx context.Context, q Queryer, who model.Actor, scopeFor *model.Actor, comments []model.Comment) ([]model.Comment, map[string]commentScopes, error) {
	if len(comments) == 0 {
		return comments, nil, nil
	}
	replies := make([]*model.Comment, len(comments))
	for index := range comments {
		replies[index] = &comments[index]
	}
	if err := HydrateCommentReplyBlocks(ctx, q, who, replies...); err != nil {
		return nil, nil, err
	}
	projectStatusComments(ctx, comments)
	scopes, err := HydrateCommentSides(ctx, q, scopeFor, comments)
	if err != nil {
		return nil, nil, err
	}
	if OnMessageRoute(ctx) {
		if err := LoadAnswerTargets(ctx, q, comments); err != nil {
			return nil, nil, err
		}
	}
	return comments, scopes, nil
}

func LoadAnswerTargets(ctx context.Context, q Queryer, comments []model.Comment) error {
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

func answerTargets(ctx context.Context, q Queryer, ids []string) (map[string]string, error) {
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
		comments[i].Body = ShownCommentBody(ctx, comments[i].Author, comments[i].Body)
	}
}

// ShownCommentBody returns the comment text visible to the request's viewer.
func ShownCommentBody(ctx context.Context, author model.Actor, body string) string {
	viewer, held := ViewerFrom(ctx)
	if !held {
		return body
	}
	return refs.ShownCommentBody(viewer, author, body)
}

func MentionCut(ctx context.Context) *time.Time {
	cut, atCut := asof.CutFrom(ctx)
	if !atCut {
		return nil
	}
	at := cut.Time()
	return &at
}

func HydrateCommentSides(ctx context.Context, q Queryer, scopeFor *model.Actor, comments []model.Comment) (map[string]commentScopes, error) {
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
	if err := withholdAttempts(ctx, q, comments); err != nil {
		return nil, err
	}
	if err := LoadCommentAttemptTimes(ctx, q, failedCommentAttempts(comments)); err != nil {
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
	arguments := []any{ids, MentionCut(ctx)}
	if scopeFor != nil {
		statement = scopedCommentSideTablesQuery
		arguments = append(arguments, refs.VisibilityArg(*scopeFor))
		arguments = append(arguments, refs.CommentScopeArgs(comments)...)
	}
	return statement, arguments
}

func queueCommentSides(ctx context.Context, b *pgx.Batch, scopeFor *model.Actor, comments []model.Comment) func() map[string]commentScopes {
	statement, arguments := commentSidesQuery(ctx, scopeFor, comments)
	var sides map[string]CommentSideRows
	b.Queue(statement, arguments...).Query(func(rows pgx.Rows) error {
		var err error
		sides, err = scanCommentSideTables(rows)
		return err
	})
	return func() map[string]commentScopes {
		return applyCommentSides(comments, sides, scopeFor != nil)
	}
}

func applyCommentSides(comments []model.Comment, sides map[string]CommentSideRows, scoped bool) map[string]commentScopes {
	var scopes map[string]commentScopes
	if scoped {
		scopes = make(map[string]commentScopes, len(comments))
	}
	for index := range comments {
		comment := &comments[index]
		side := sides[comment.ID]
		comment.Mentions, comment.Deliveries = side.Mentions, side.Deliveries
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

func QueueCommentSideTables(ctx context.Context, b *pgx.Batch, who model.Actor, scopeFor *model.Actor, comments []model.Comment) (func(), error) {
	applySides := queueCommentSides(ctx, b, scopeFor, comments)
	applyWithheld := queueWithheldAttempts(ctx, b, comments)
	applyTimes := queueCommentAttemptTimes(ctx, b, comments)
	applyBlocks, err := queueCommentReplyBlocks(ctx, b, who, comments)
	if err != nil {
		return nil, err
	}
	return func() {
		applyBlocks()
		applySides()
		applyWithheld()
		applyTimes()
		projectStatusComments(ctx, comments)
	}, nil
}

func (s *Server) FreshComment(ctx context.Context, who model.Actor, id string) (model.Comment, error) {
	comment, err := s.LoadComment(ctx, s.Deps.Store.Pool, id)
	if err != nil {
		return model.Comment{}, err
	}
	comments, err := s.HydrateCommentSideTables(ctx, s.Deps.Store.Pool, who, []model.Comment{comment})
	if err != nil {
		return model.Comment{}, err
	}
	return comments[0], nil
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

type CommentSideRows struct {
	Mentions   []model.Mention         `json:"-" dispatch:"private"`
	Deliveries []model.CommentDelivery `json:"-" dispatch:"private"`
	scopes     commentScopes
}

func scanCommentSideTables(rows pgx.Rows) (map[string]CommentSideRows, error) {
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
	sides := make(map[string]CommentSideRows)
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
			side.Mentions = append(side.Mentions, mention)
			sides[commentID] = side
		default:
			delivery, err := ScanCommentDelivery(rows, afterDelivery...)
			if err != nil {
				return nil, err
			}
			side := sides[delivery.CommentID]
			side.Deliveries = append(side.Deliveries, delivery)
			sides[delivery.CommentID] = side
		}
	}
	return sides, rows.Err()
}
