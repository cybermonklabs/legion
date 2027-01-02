package conversationkit

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"

	"slices"

	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/threadpage"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type CommentListBasis struct {
	core.CommentListStamp `dispatch:"private"`
	Begun                 core.ListReadBegun `json:"-" dispatch:"private"`
	LastSeq               int64              `json:"-" dispatch:"private"`
	CreatedAt             time.Time          `json:"-" dispatch:"private"`
	OwnerHeld             bool               `json:"-" dispatch:"private"`
	Owed                  string             `json:"-" dispatch:"private"`
	Sight                 string             `json:"-" dispatch:"private"`
}

func (b CommentListBasis) Keeps() bool {
	return b.OwnerHeld && !b.Unstored
}

var (
	issueCommentListBasisQuery = `
			select ` + commentListStampSQL + `,
			       coalesce(i.last_seq, 0), i.created_at, i.key is not null, ` + core.CommentsOwedIndexSQL("issue_key") + `
			from (values (1)) as one(x)
			left join issues i on i.key = $1
			left join (select seq, xmin from comment_watermarks where issue_key = $1) w on true
		`
	artifactCommentListBasisQuery = `
			select ` + commentListStampSQL + `,
			       coalesce((select max(seq) from events where artifact_id = $1), 0),
			       null::timestamptz,
			       exists(select 1 from artifacts where id = $1), ` + core.CommentsOwedIndexSQL("artifact_id") + `
			from (values (1)) as one(x)
			left join (select seq, xmin from comment_watermarks where artifact_id = $1) w on true
		`
)

func (s *Server) ReadCommentListBasis(ctx context.Context, owner core.Owner) (CommentListBasis, error) {
	return s.ReadCommentListBasisOn(ctx, s.Deps.Store.Pool, owner)
}

// ReadCommentListBasisOn reads the basis on q, for the viewer that ctx holds.
func (s *Server) ReadCommentListBasisOn(ctx context.Context, q core.Queryer, owner core.Owner) (CommentListBasis, error) {
	var query, value string
	switch {
	case owner.IssueKey != nil:
		query, value = issueCommentListBasisQuery, *owner.IssueKey
	case owner.ArtifactID != nil:
		query, value = artifactCommentListBasisQuery, *owner.ArtifactID
	default:
		return CommentListBasis{}, core.Errorf(apicode.OwnerInvalid, "owner requires exactly one issue or artifact")
	}
	basis := CommentListBasis{Begun: s.Hooks.BeginListRead()}
	var createdAt *time.Time
	if err := q.QueryRow(ctx, query, value).Scan(&basis.Watermark, &basis.RaisedBy, &basis.Epoch, &basis.Storage,
		&basis.LastSeq, &createdAt, &basis.OwnerHeld, &basis.Owed); err != nil {
		return CommentListBasis{}, fmt.Errorf("read the comment list's watermark: %w", err)
	}
	basis.Settle()
	basis.CreatedAt = timeOrZero(createdAt)
	if core.ViewerHidesRows(ctx) {
		basis.Sight = core.ListAnswerSight(ctx)
	}
	return basis, nil
}

func (s *Server) CommentListETag(who model.Actor, owner core.Owner, artifactFilter string, basis CommentListBasis, trees bool, page *threadpage.Page) string {
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "issue=%s\ncreated=%d\nartifact=%s\nfilter=%s\nwatermark=%d\nraised_by=%d@%d\nstorage=%s\nlast_seq=%d\nowed=%s\n",
		core.Deref(owner.IssueKey), basis.CreatedAt.UnixMicro(), core.Deref(owner.ArtifactID), artifactFilter, basis.Watermark, basis.RaisedBy, basis.Epoch,
		basis.Storage, basis.LastSeq, basis.Owed)
	core.WriteReader(hash, who)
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

func (s *Server) LoadOwnerComments(ctx context.Context, q core.Queryer, who, scopeFor model.Actor, owner core.Owner, artifactFilter string) ([]model.Comment, error) {
	comments, err := readOwnerComments(ctx, q, owner, artifactFilter)
	if err != nil {
		return nil, err
	}
	return s.HydrateCommentReads(ctx, q, who, scopeFor, comments)
}

func readOwnerComments(ctx context.Context, q core.Queryer, owner core.Owner, artifactFilter string) ([]model.Comment, error) {
	return queryOwnerComments(ctx, q, owner, artifactFilter, "", nil)
}

func readOwnerCommentsAmong(ctx context.Context, q core.Queryer, owner core.Owner, artifactFilter string, ids []string) ([]model.Comment, error) {
	return queryOwnerComments(ctx, q, owner, artifactFilter, commentsAmong, nil, ids)
}

const commentsAmong = ` and id = any($3::uuid[])`

// listedComments are the comments that a kept list reads. revisions are those of their words, for a list of items alone: an edit names
// the revision of the words that its writer read, so one statement reads the two.
type listedComments struct {
	comments  []model.Comment
	revisions []string
}

// readListedComments reads the comments of ids among those of owner, and every one of owner's where ids is nil.
func readListedComments(ctx context.Context, q core.Queryer, owner core.Owner, key core.CommentListKey, ids []string) (listedComments, error) {
	listed := listedComments{}
	var err error
	switch {
	case key.Items && ids == nil:
		listed.revisions = []string{}
		listed.comments, err = queryOwnerComments(ctx, q, owner, key.Filter, "", &listed.revisions)
	case key.Items:
		listed.revisions = []string{}
		listed.comments, err = queryOwnerComments(ctx, q, owner, key.Filter, commentsAmong, &listed.revisions, ids)
	case ids == nil:
		listed.comments, err = readOwnerComments(ctx, q, owner, key.Filter)
	default:
		listed.comments, err = readOwnerCommentsAmong(ctx, q, owner, key.Filter, ids)
	}
	return listed, err
}

func queryOwnerComments(ctx context.Context, q core.Queryer, owner core.Owner, artifactFilter, among string, revisions *[]string, extra ...any) ([]model.Comment, error) {
	column, value, err := commentOwnerColumn(owner)
	if err != nil {
		return nil, err
	}
	args := append([]any{value, artifactFilter}, extra...)
	columns := inboxsql.CommentColumns
	var revision string
	var counted []any
	if revisions != nil {
		columns += `, ` + refs.WordsRevisionSQL(refs.ItemComment, "comments.id")
		counted = []any{&revision}
	}
	rows, err := q.Query(ctx, `
		select `+columns+`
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
		comment, err := ScanComment(rows, counted...)
		if err != nil {
			return nil, err
		}
		comments = append(comments, comment)
		if revisions != nil {
			*revisions = append(*revisions, revision)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return comments, nil
}

func commentOwnerColumn(owner core.Owner) (column, value string, err error) {
	switch {
	case owner.IssueKey != nil:
		return "issue_key", *owner.IssueKey, nil
	case owner.ArtifactID != nil:
		return "artifact_id", *owner.ArtifactID, nil
	}
	return "", "", core.Errorf(apicode.OwnerInvalid, "owner requires exactly one issue or artifact")
}

func commentHasOwner(comment model.Comment, owner core.Owner) bool {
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

func (s *Server) LoadReplyChain(ctx context.Context, q core.Queryer, who model.Actor, seedColumn, seedValue string) ([]model.Comment, error) {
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

func (s *Server) LoadComment(ctx context.Context, q core.Queryer, id string) (model.Comment, error) {
	return ScanComment(q.QueryRow(ctx, CommentRowQuery, id))
}

func (s *Server) loadOwnedComment(
	ctx context.Context, q core.Queryer, owner core.Owner, id string,
) (model.Comment, error) {
	if tx, writes := q.(core.LockedDirectPosts); writes && owner.SessionID != nil {
		if err := core.LockDirectPost(ctx, tx, id); err != nil {
			return model.Comment{}, err
		}
	}
	comment, err := s.LoadComment(ctx, q, id)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !commentHasOwner(comment, owner)) {
		return model.Comment{}, core.ErrReplyOutsideOwner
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
		&comment.DirectSessionID, &comment.BroadcastID, &comment.Moved, &comment.Note,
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

func (s *Server) HydrateCommentSideTables(ctx context.Context, q core.Queryer, who model.Actor, comments []model.Comment) ([]model.Comment, error) {
	comments, _, err := s.HydrateComments(ctx, q, who, nil, comments)
	return comments, err
}

func (s *Server) HydrateCommentReads(ctx context.Context, q core.Queryer, who, scopeFor model.Actor, comments []model.Comment) ([]model.Comment, error) {
	comments, _, err := s.HydrateComments(ctx, q, who, &scopeFor, comments)
	return comments, err
}

func (s *Server) HydrateComments(ctx context.Context, q core.Queryer, who model.Actor, scopeFor *model.Actor, comments []model.Comment) ([]model.Comment, map[string]commentScopes, error) {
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
		if err := core.LoadAnswerTargets(ctx, q, comments); err != nil {
			return nil, nil, err
		}
	}
	return comments, scopes, nil
}

func projectStatusComments(ctx context.Context, comments []model.Comment) {
	for i := range comments {
		comments[i].Body = ShownCommentBody(ctx, comments[i].Author, comments[i].Body)
	}
}

// ShownCommentBody returns the comment text visible to the request's viewer.
func ShownCommentBody(ctx context.Context, author model.Actor, body string) string {
	viewer, held := core.ViewerFrom(ctx)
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

func HydrateCommentSides(ctx context.Context, q core.Queryer, scopeFor *model.Actor, comments []model.Comment) (map[string]commentScopes, error) {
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
	if err := core.WithholdAttempts(ctx, q, comments); err != nil {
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
	applyWithheld := core.QueueWithheldAttempts(ctx, b, comments)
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

func (s *Server) FreshComment(ctx context.Context, q core.Queryer, who model.Actor, id string) (model.Comment, error) {
	comment, err := s.LoadComment(ctx, q, id)
	if err != nil {
		return model.Comment{}, err
	}
	comments, err := s.HydrateCommentSideTables(ctx, q, who, []model.Comment{comment})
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
	where comment_id = any((select $1::uuid[])::uuid[])
	union all
	select ` + inboxsql.CommentMentionColumns + `, true, null::text, null::text, null::boolean
	from comment_mentions
	where comment_id = any((select $1::uuid[])::uuid[]) and ` + inboxsql.CommentMentionAtCut + `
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
