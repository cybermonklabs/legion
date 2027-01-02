package conversationkit

import (
	"context"

	"fmt"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

var (
	MessageMissingRefusal = apicode.Refusal{Condition: apicode.MessageMissing, Code: apicode.MessageNotFound}
)

var (
	CommentInvalidRefusal    = apicode.Refusal{Condition: apicode.CommentInvalid, Code: apicode.InvalidComment}
	BodyDecisionBlockRefusal = apicode.Refusal{Condition: apicode.BodyHoldsDecisionBlock, Code: apicode.DecisionBlockInBody}
	MessageInvalidRefusal    = apicode.Refusal{Condition: apicode.MessageInvalid, Code: apicode.InvalidMessage}
	MessageInputRefusal      = apicode.Refusal{Condition: apicode.MessageInputRefused, Code: apicode.MessageInput}
	MentionInvalidRefusal    = apicode.Refusal{Condition: apicode.MentionInvalid, Code: apicode.MentionInput}
)

// CommentWriteRefusals adds the refusals of a comment that can anchor to a document's text.
func CommentWriteRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return core.AnchorRefusals(UnanchoredCommentRefusals(append(more, core.AnchorInvalidRefusal, core.ArtifactNotDocumentRefusal,
		apicode.Refusal{Condition: apicode.CommentVisibilityInvalid, Code: apicode.InvalidAttributeValue})...)...)
}

// UnanchoredCommentRefusals adds the refusals of a comment that reads no document.
func UnanchoredCommentRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append([]apicode.Refusal{
		core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, CommentInvalidRefusal, core.ValuePastBoundRefusal, BodyDecisionBlockRefusal,
		core.PostDeletedRefusal, MentionInvalidRefusal,
		{Condition: apicode.AskIDShort, Code: apicode.AskIDInput},
		{Condition: apicode.RouteMoved, Code: apicode.RouteChanged},
		{Condition: apicode.TurnWithoutAsk, Code: apicode.TurnRequiresAsk},
		{Condition: apicode.VisibilityNotAdmittedForKind, Code: apicode.VisibilityNotAdmitted},
		{Condition: apicode.AuthorProvedByNobody, Code: apicode.AuthorNamesNobody},
	}, more...)
}

func (s *Server) RequireHeldV2(w http.ResponseWriter, r *http.Request, id, what, exists string, missing error) bool {
	held, err := HeldV2(r.Context(), s.Database(), id, what, exists)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	if !held {
		s.WriteHandlerError(w, r, missing)
	}
	return held
}

func HeldV2(ctx context.Context, q core.Queryer, id, what, exists string, more ...any) (held bool, err error) {
	if _, err := uuid.Parse(id); err != nil || access.HidesID(ctx, id) {
		return false, nil
	}
	if err := q.QueryRow(ctx, exists, append([]any{id}, more...)...).Scan(&held); err != nil {
		return false, fmt.Errorf("read whether the %s exists: %w", what, err)
	}
	return held, nil
}

func MissingMessageV2(id string) error {
	return core.Errorf(apicode.MessageNotFound, "no message has the id %s", id)
}

func (s *Server) RequireMessageV2(w http.ResponseWriter, r *http.Request, id string) bool {
	return s.RequireHeldV2(w, r, id, "message", core.CommentHeldSQL, MissingMessageV2(id))
}

// CommentListPageV2 reads query's page of owner's comments for who. A page above routing.MaxListLimit
// is cut out of the rows kept for the whole list, whose name CommentListAnswer takes.
func (s *Server) CommentListPageV2(ctx context.Context, who model.Actor, owner core.Owner, filter, name string, trees bool, basis CommentListBasis, query core.PageQuery) (any, error) {
	if query.Limit > routing.MaxListLimit {
		listed, err := s.CommentListAnswer(ctx, who, owner, filter, name, trees, basis)
		if err != nil {
			return nil, err
		}
		return listed.Page(query), nil
	}
	listed, err := s.CommentPageV2(ctx, core.EveryReader, who, owner, filter, query)
	if err != nil {
		return nil, err
	}
	reader := s.ReadDisplayTrees(ctx, trees)
	reads := texttrees.ShapedComments(listed.Items, reader)
	reader.Resolve()
	return core.NewPage(reads, listed.Total, query), nil
}

func (s *Server) CommentPageV2(ctx context.Context, who, scopeFor model.Actor, owner core.Owner, artifactFilter string, query core.PageQuery) (core.Page[model.Comment], error) {
	listed, args, err := commentListOf(owner, artifactFilter)
	if err != nil {
		return core.Page[model.Comment]{}, err
	}
	rows, err := s.Deps.Store.Pool.Query(ctx, fmt.Sprintf(`
		select total, `+inboxsql.CommentColumns+`
		from (select count(*) as total from comments where `+listed+`) counted
		left join (
			select `+inboxsql.CommentThreadColumns+`
			from comments c
			where c.id = any(array(select id from comments where `+listed+` `+commentListOrderSQL+` limit $%d offset $%d))
		) page on true
		order by page.created_at, page.id`, len(args)+1, len(args)+2), append(args, query.Limit, query.Offset)...)
	if err != nil {
		return core.Page[model.Comment]{}, fmt.Errorf("read a page of comments: %w", err)
	}
	comments, total, err := core.CollectPage(rows, func(row pgx.CollectableRow) (model.Comment, error) { return ScanComment(row) })
	if err != nil {
		return core.Page[model.Comment]{}, fmt.Errorf("read a page of comments: %w", err)
	}
	if comments, err = s.HydrateCommentReads(ctx, s.Deps.Store.Pool, who, scopeFor, comments); err != nil {
		return core.Page[model.Comment]{}, err
	}
	return core.NewPage(comments, total, query), nil
}
