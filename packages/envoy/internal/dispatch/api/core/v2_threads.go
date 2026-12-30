package core

import (
	"context"

	"errors"
	"fmt"
	"net/http"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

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
		UndeclaredKeyRefusal, CommentInvalidRefusal, ValuePastBoundRefusal, BodyDecisionBlockRefusal,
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

func (s *Server) ReadHeldV2(ctx context.Context, id, what, exists string, missing error, more ...any) error {
	held := false
	if _, err := uuid.Parse(id); err == nil && !HidesID(ctx, id) {
		if err := s.Deps.Store.Pool.QueryRow(ctx, exists, append([]any{id}, more...)...).Scan(&held); err != nil {
			return fmt.Errorf("read whether the %s exists: %w", what, err)
		}
	}
	if !held {
		return missing
	}
	return nil
}

func (s *Server) RequireHeldV2(w http.ResponseWriter, r *http.Request, id, what, exists string, missing error, more ...any) bool {
	refusal := s.ReadHeldV2(r.Context(), id, what, exists, missing, more...)
	if refusal != nil {
		s.WriteHandlerError(w, r, refusal)
	}
	return refusal == nil
}

var errNotHeldV2 = errors.New("no row has the id")

func (s *Server) HeldV2(r *http.Request, id, what, exists string, more ...any) (held bool, err error) {
	err = s.ReadHeldV2(r.Context(), id, what, exists, errNotHeldV2, more...)
	if errors.Is(err, errNotHeldV2) {
		return false, nil
	}
	return err == nil, err
}

const MessageHeldSQL = `select exists (select 1 from messages where id = $1)`

func MissingMessageV2(id string) error {
	return Errorf(apicode.MessageNotFound, "no message has the id %s", id)
}

func (s *Server) RequireMessageV2(w http.ResponseWriter, r *http.Request, id string) bool {
	return s.RequireHeldV2(w, r, id, "message", MessageHeldSQL, MissingMessageV2(id))
}

func (s *Server) CommentPageV2(ctx context.Context, who, scopeFor model.Actor, owner Owner, artifactFilter string, query PageQuery) (Page[model.Comment], error) {
	comments, err := readOwnerComments(ctx, s.Deps.Store.Pool, owner, artifactFilter)
	if err != nil {
		return Page[model.Comment]{}, err
	}
	listed := PageOf(comments, query)
	if listed.Items, err = s.hydrateCommentReads(ctx, s.Deps.Store.Pool, who, scopeFor, listed.Items); err != nil {
		return Page[model.Comment]{}, err
	}
	return listed, nil
}
