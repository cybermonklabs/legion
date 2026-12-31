package core

import (
	"context"
	"fmt"
	"net/http"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var (
	MessageMissingRefusal = apicode.Refusal{Condition: apicode.MessageMissing, Code: apicode.MessageNotFound}
)

var NotAuthorRefusal = apicode.Refusal{Condition: apicode.NotTheAuthor, Code: apicode.NotAuthor}

var (
	RecoveryUnreadableRefusal = apicode.Refusal{Condition: apicode.RecoveryOfALaterBuild, Code: apicode.RecoveryUnreadable}
)

var (
	CommentInvalidRefusal    = apicode.Refusal{Condition: apicode.CommentInvalid, Code: apicode.InvalidComment}
	BodyDecisionBlockRefusal = apicode.Refusal{Condition: apicode.BodyHoldsDecisionBlock, Code: apicode.DecisionBlockInBody}
	MessageInvalidRefusal    = apicode.Refusal{Condition: apicode.MessageInvalid, Code: apicode.InvalidMessage}
	MessageInputRefusal      = apicode.Refusal{Condition: apicode.MessageInputRefused, Code: apicode.MessageInput}
	MentionInvalidRefusal    = apicode.Refusal{Condition: apicode.MentionInvalid, Code: apicode.MentionInput}
)

func CommentWriteRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(anchorRefusals([]apicode.Refusal{
		UndeclaredKeyRefusal, OwnerBusyRefusal, CommentInvalidRefusal, ValuePastBoundRefusal, BodyDecisionBlockRefusal,
		anchorInvalidRefusal, ArtifactNotDocumentRefusal, PostDeletedRefusal,
		MentionInvalidRefusal,
		{Condition: apicode.AskIDShort, Code: apicode.AskIDInput},
		{Condition: apicode.RouteMoved, Code: apicode.RouteChanged},
		{Condition: apicode.TurnWithoutAsk, Code: apicode.TurnRequiresAsk},
		{Condition: apicode.VisibilityNotAdmittedForKind, Code: apicode.VisibilityNotAdmitted},
		{Condition: apicode.AuthorProvedByNobody, Code: apicode.AuthorNamesNobody},
	}...), more...)
}

func MessageWriteRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append([]apicode.Refusal{
		UndeclaredKeyRefusal, MessageInvalidRefusal, MessageInputRefusal, ValuePastBoundRefusal,
		BodyDecisionBlockRefusal, PostDeletedRefusal, TargetMissingRefusal, QuoteAmbiguousRefusal,
	}, more...)
}

const MessageThreadText = "Each thread is one row: its root message's own fields at top level, with the root's delivery " +
	"attempts in deliveries, and replies, every message replying to it, oldest first, each with its own attempts."

func (s *Server) RequireHeldV2(w http.ResponseWriter, r *http.Request, id, what, exists string, missing error, more ...any) bool {
	held, err := HeldV2(r.Context(), s.Database(), id, what, exists, more...)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	if !held {
		s.WriteHandlerError(w, r, missing)
	}
	return held
}

func HeldV2(ctx context.Context, q Queryer, id, what, exists string, more ...any) (held bool, err error) {
	if _, err := uuid.Parse(id); err != nil || access.HidesID(ctx, id) {
		return false, nil
	}
	if err := q.QueryRow(ctx, exists, append([]any{id}, more...)...).Scan(&held); err != nil {
		return false, fmt.Errorf("read whether the %s exists: %w", what, err)
	}
	return held, nil
}

const MessageHeldSQL = `select exists (select 1 from messages where id = $1)`

func MissingMessageV2(id string) error {
	return Errorf(apicode.MessageNotFound, "no message has the id %s", id)
}

func (s *Server) RequireMessageV2(w http.ResponseWriter, r *http.Request, id string) bool {
	return s.RequireHeldV2(w, r, id, "message", MessageHeldSQL, MissingMessageV2(id))
}

func commentPageQuery(ids string) string {
	return `
	select ` + inboxsql.CommentColumns + `,
	       (select count(*) from (` + ids + `) counted)
	from (values (true)) as one (present)
	left join lateral (
		select ` + inboxsql.CommentThreadColumns + `
		from comments c
		where c.id = any(array(` + ids + ` limit $1 offset $2))
	) listed on true
	order by listed.created_at, listed.id`
}

var (
	issueCommentPageQuery    = commentPageQuery(`select id from comments where issue_key = $3 order by created_at, id`)
	anchorCommentPageQuery   = commentPageQuery(`select id from comments where issue_key = $3 and anchor->>'artifact_id' = $4 order by created_at, id`)
	documentCommentPageQuery = commentPageQuery(`select id from comments where artifact_id = $3 order by created_at, id`)
)

func (s *Server) CommentPageV2(ctx context.Context, who, scopeFor model.Actor, owner Owner, artifactFilter string, query PageQuery) (Page[model.Comment], error) {
	var statement string
	arguments := []any{query.Limit, query.Offset}
	switch {
	case owner.IssueKey != nil && artifactFilter == "":
		statement, arguments = issueCommentPageQuery, append(arguments, *owner.IssueKey)
	case owner.IssueKey != nil:
		statement, arguments = anchorCommentPageQuery, append(arguments, *owner.IssueKey, artifactFilter)
	case owner.ArtifactID != nil:
		statement, arguments = documentCommentPageQuery, append(arguments, *owner.ArtifactID)
	default:
		return Page[model.Comment]{}, OwnerInvalid()
	}
	rows, err := s.Deps.Store.Pool.Query(ctx, statement, arguments...)
	if err != nil {
		return Page[model.Comment]{}, fmt.Errorf("read a page of comments: %w", err)
	}
	defer rows.Close()
	var total int
	comments := make([]model.Comment, 0, query.Limit)
	for rows.Next() {
		if rows.RawValues()[0] == nil {
			skipped := make([]any, len(rows.FieldDescriptions()))
			skipped[len(skipped)-1] = &total
			if err := rows.Scan(skipped...); err != nil {
				return Page[model.Comment]{}, fmt.Errorf("scan an empty page of comments: %w", err)
			}
			continue
		}
		comment, err := ScanComment(rows, &total)
		if err != nil {
			return Page[model.Comment]{}, fmt.Errorf("scan a page of comments: %w", err)
		}
		comments = append(comments, comment)
	}
	if err := rows.Err(); err != nil {
		return Page[model.Comment]{}, fmt.Errorf("read a page of comments: %w", err)
	}
	if comments, err = s.hydrateCommentReads(ctx, s.Deps.Store.Pool, who, scopeFor, comments); err != nil {
		return Page[model.Comment]{}, err
	}
	return NewPage(comments, total, query), nil
}
