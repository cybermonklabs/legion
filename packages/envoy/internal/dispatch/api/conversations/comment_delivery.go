package conversations

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/attempts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/listenerwire"
)

//carry:part mention_target.go

//carry:part resolved_delivery.go

//carry:part kept_role_reply.go

//carry:part mention_frame_event.go

//carry:part resolved_delivery.go

type claimedCommentDelivery struct {
	comment     model.Comment
	mentionMode string
	attempt     int
}

func lockCommentMention(ctx context.Context, tx pgx.Tx, commentID, target string) error {
	return store.ExecLockWait(ctx, tx, `select 1 from comment_mentions where comment_id = $1 and target = $2 for update`, commentID, target)
}

func (s *Server) claimCommentDeliveryAttempt(
	ctx context.Context, comment model.Comment, target ResolvedMention, actor model.Actor,
	retry func(context.Context, pgx.Tx, claimedCommentDelivery) error,
) (claimedCommentDelivery, error) {
	tx, stored, _, err := s.beginStoredCommentWrite(ctx, comment.ID, nil)
	if err != nil {
		return claimedCommentDelivery{}, err
	}
	defer tx.Rollback(ctx)
	if stored.DeletedAt != nil {
		return claimedCommentDelivery{}, core.DeletedPostError(refs.ItemComment)
	}
	claimed := claimedCommentDelivery{comment: stored}
	if comment.AnswerTarget != nil {
		mention := conversationkit.MentionForTarget(target.Target, target.Delivery)
		if _, err := tx.Exec(ctx, `
			insert into comment_mentions (comment_id, target, delivery, resolved_session_id, added_at)
			values ($1, $2, $3, $4, now()) on conflict (comment_id, target) do nothing
		`, stored.ID, mention.Target, mention.Delivery, mention.SessionID); err != nil {
			return claimedCommentDelivery{}, err
		}
	}
	if err := lockCommentMention(ctx, tx, stored.ID, target.Target); err != nil {
		return claimedCommentDelivery{}, err
	}
	if err := tx.QueryRow(ctx, `
		select delivery from comment_mentions where comment_id = $1 and target = $2
	`, stored.ID, target.Target).Scan(&claimed.mentionMode); err != nil {
		return claimedCommentDelivery{}, err
	}
	if claimed.attempt, _, err = attempts.OpenNext(ctx, tx, attempts.Next{
		PostID: stored.ID, Target: target.Target, Delivery: target.Delivery, RequestedBy: actor,
		QueuesUnknownSession: comment.AnswerTarget != nil && *comment.AnswerTarget == target.Target,
	}); err != nil {
		return claimedCommentDelivery{}, err
	}
	if err := retry(ctx, tx, claimed); err != nil {
		return claimedCommentDelivery{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return claimedCommentDelivery{}, err
	}
	return claimed, nil
}

func commentDeliveryReceipt(
	comment model.Comment, actor model.Actor, attempt model.CommentDelivery,
) model.Event {
	receipt := model.CommentDeliveryEventPayload{
		CommentID: comment.ID, AskID: comment.AskID, Target: attempt.Target,
		Attempt: attempt.Attempt, Delivery: attempt.Delivery, SessionID: attempt.SessionID,
		State: attempt.State, Duplicate: attempt.Duplicate, Error: receiptError(attempt.Error),
		DirectSessionID: comment.DirectSessionID, DeferredBy: core.Deref(attempt.DeferredBy),
	}
	if comment.DirectSessionID == nil {
		receipt.ReplyID = attempt.ReplyID
	}
	return model.CommentDeliveryEvent.New(core.OwnerOf(comment.IssueKey, comment.ArtifactID).Event(actor), actor, receipt)
}

func mentionSupersededText(comment model.Comment, untried bool) string {
	what := "mention"
	if comment.IssueKey == nil && comment.ArtifactID == nil {
		what = "post"
	}
	return core.SupersededText(what, untried)
}

func (s *Server) supersedeCommentDelivery(
	ctx context.Context, comment model.Comment, bound model.CommentDelivery, actor model.Actor,
) (model.CommentDelivery, error) {
	var attempt model.CommentDelivery
	var receipt *model.Event
	err := s.runDeliverySettlement(ctx, comment.ID, commentDeliveryReceipt(comment, actor, bound), func(ctx context.Context, tx pgx.Tx) (err error) {
		attempt, err = attempts.Supersede(ctx, tx, attemptKey(bound), mentionSupersededText(comment, true), mentionSupersededText(comment, false))
		if errors.Is(err, pgx.ErrNoRows) {
			attempt, err = conversationkit.LoadCommentDelivery(ctx, tx, comment.ID, bound.Target, bound.Attempt)
			return err
		}
		if err != nil {
			return err
		}
		written, err := s.AppendEvent(ctx, tx, commentDeliveryReceipt(comment, actor, attempt))
		receipt = &written
		return err
	})
	if err != nil {
		return model.CommentDelivery{}, err
	}
	if receipt != nil {
		s.Publish(ctx, *receipt)
	}
	return attempt, nil
}

func (s *Server) MentionResolutionFor(
	ctx context.Context, writer PostWriter, target ResolvedMention, pending *model.CommentDelivery,
) (ResolvedMention, *string) {
	if pending == nil || (pending.SessionID == nil && pending.ResolveError == nil) {
		resolved := s.resolveMentionTarget(ctx, writer, target.Target, target.Delivery)
		if resolved.ResolveError == "" {
			return resolved, nil
		}
		return resolved, &resolved.ResolveError
	}
	resumed := ResolvedMention{Target: target.Target, Delivery: pending.Delivery, SessionID: pending.SessionID}
	if pending.ResolveError != nil {
		resumed.ResolveError = *pending.ResolveError
	}
	if pending.SessionID == nil && resumed.ResolveError != "" {
		refused, denied, err := s.resumedRoleRefusal(ctx, writer, target.Target)
		switch {
		case err != nil:
			slog.Warn("dispatch: a read a check of a Legion role needs failed as an attempt resumed; the attempt is left to the next pass",
				"target", target.Target, "writer", writer.Author.ID, "error", err)
			failure := storeReadPrefix + err.Error()
			return ResolvedMention{Target: target.Target, Delivery: pending.Delivery, ResolveError: failure, reachHeld: true}, &failure
		case denied:
			resumed.ResolveError, resumed.reachHeld = refused, true
			return resumed, &resumed.ResolveError
		}
	}
	if pending.SessionID != nil {
		refused, denied, err := s.pinnedRoleRefusal(ctx, writer, target.Target)
		switch {
		case err != nil:
			slog.Warn("dispatch: a read the writer rule of a Legion role needs failed on a pinned retry; the attempt is left to the next pass",
				"target", target.Target, "writer", writer.Author.ID, "error", err)
			failure := storeReadPrefix + err.Error()
			return ResolvedMention{Target: target.Target, Delivery: pending.Delivery, ResolveError: failure, reachHeld: true}, &failure
		case denied:
			return ResolvedMention{Target: target.Target, Delivery: pending.Delivery, ResolveError: refused, reachHeld: true}, &refused
		}
		recheck := s.resolveMentionTarget(ctx, writer, "session:"+*pending.SessionID, pending.Delivery)
		resumed.SessionID = recheck.SessionID
		resumed.ResolveError = recheck.ResolveError
		resumed.attemptSessionID = recheck.attemptSessionID
		resumed.title = recheck.title
		resumed.redirect = recheck.redirect
	}
	return resumed, pending.ResolveError
}

func commentWriter(comment model.Comment) PostWriter {
	return PostWriter{Author: comment.Author, IssueKey: comment.IssueKey, ArtifactID: comment.ArtifactID}
}

//carry:part mention_target.go

//carry:part mention_frame_event.go

type createCommentDeliveryInput struct {
	Actor    *model.Actor `json:"actor"`
	Target   *string      `json:"target"`
	Delivery string       `json:"delivery" required:"true"`
}

func (s *Server) createCommentDelivery(w http.ResponseWriter, r *http.Request) {
	actor, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	var input createCommentDeliveryInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !human {
		var err error
		if actor, err = s.BearerSessionActor(r, actor, input.Actor); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	s.retryCommentMention(w, r, actor, input)
}

func (s *Server) retryCommentMention(w http.ResponseWriter, r *http.Request, actor model.Actor, input createCommentDeliveryInput) {
	if !listenerwire.IsDeliveryMode(input.Delivery) {
		core.WriteError(w, r, apicode.MentionInput, "delivery must be one of btw, aside, steer")
		return
	}
	comment, err := conversationkit.Of(s.Server).LoadComment(r.Context(), s.Deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		if core.Unaddressed(err) {
			core.WriteError(w, r, apicode.CommentNotFound, "comment not found")
			return
		}
		s.WriteHandlerError(w, r, err)
		return
	}
	if comment.IssueKey == nil && comment.ArtifactID == nil && actor.Kind == "session" &&
		actor.ID != *comment.DirectSessionID && actor.ID != comment.Author.ActingSession() {
		core.WriteError(w, r, apicode.ThreadForbidden, "session "+actor.ID+" is not the session of this direct conversation")
		return
	}
	if comment.DeletedAt != nil {
		s.WriteHandlerError(w, r, core.DeletedPostError(refs.ItemComment))
		return
	}
	mentions, err := s.LoadCommentMentions(r.Context(), s.Deps.Store.Pool, []string{comment.ID})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	comment.Mentions = mentions[comment.ID]
	if conversationkit.OnMessageRoute(r.Context()) {
		answered := []model.Comment{comment}
		if err := core.LoadAnswerTargets(r.Context(), s.Deps.Store.Pool, answered); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		comment = answered[0]
		if input.Target, err = core.MessageMention(r.Context(), s.Deps.Store.Pool, comment.ID); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	target, err := retryTargetOf(r, comment, input.Target)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	origin, err := s.loadRetryOrigin(r.Context(), s.Deps.Store.Pool, comment, target)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	withheld, err := core.AttemptsWithheld(r.Context(), s.Deps.Store.Pool, comment.ID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	mention := ResolvedMention{Target: target, Delivery: input.Delivery}
	var attempt model.CommentDelivery
	var committed core.DeliveryWrite
	if _, err := s.claimCommentDeliveryAttempt(r.Context(), comment, mention, actor,
		func(ctx context.Context, tx pgx.Tx, claimed claimedCommentDelivery) error {
			var err error
			attempt, committed, err = s.commitMentionRetryIntent(ctx, tx, origin, target, claimed)
			return err
		},
	); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	awaited := committed.IntentIDs
	if withheld {
		core.WithholdWriteRecipients(r.Context())
		awaited = nil
		if attempt, err = conversationkit.LoadReadersAttempt(r.Context(), s.Deps.Store.Pool, comment.ID, target, 1); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	conversationkit.Of(s.Server).AwaitRelayOutcome(r.Context(), committed, awaited, func(ctx context.Context) (bool, error) {
		settled, err := conversationkit.LoadReadersAttempt(ctx, s.Deps.Store.Pool, comment.ID, target, attempt.Attempt)
		if err != nil {
			return false, err
		}
		attempt = settled
		return settled.State != model.DeliveryStatePending, nil
	})
	conversationkit.AnswerPost(w, r, http.StatusCreated, attempt)
}

func retryTargetOf(r *http.Request, comment model.Comment, target *string) (string, error) {
	if conversationkit.OnMessageRoute(r.Context()) {
		if target == nil {
			return "", core.Errorf(apicode.CommentNotFound, "the message names no target")
		}
		return *target, nil
	}
	switch {
	case len(comment.Mentions) == 0:
		return "", core.Errorf(apicode.CommentNotFound, "comment has no mentions")
	case target == nil && len(comment.Mentions) == 1:
		return comment.Mentions[0].Target, nil
	case target == nil:
		return "", core.Errorf(apicode.MentionInput, "target is required when a comment has multiple mentions")
	case !slices.ContainsFunc(comment.Mentions, func(mention model.Mention) bool { return mention.Target == *target }):
		return "", core.Errorf(apicode.MentionInput, "target must name one of the comment mentions")
	}
	return *target, nil
}

func (s *Server) commitMentionRetryIntent(
	ctx context.Context, tx pgx.Tx, origin retryOrigin, target string, claimed claimedCommentDelivery,
) (model.CommentDelivery, core.DeliveryWrite, error) {
	attempt, err := conversationkit.LoadCommentDelivery(ctx, tx, claimed.comment.ID, target, claimed.attempt)
	if err != nil {
		return model.CommentDelivery{}, core.DeliveryWrite{}, err
	}
	send := attempts.Send{
		Key:        attemptKey(attempt),
		EventOwner: conversationkit.CommentEventOwnerKey(claimed.comment),
		DedupeID:   model.CommentMentionIdempotencyKey(claimed.comment.ID, target, claimed.mentionMode, attempt.Attempt),
	}
	if err := attempts.OpenSend(ctx, tx, send, origin.eventID, origin.eventSeq); err != nil {
		return model.CommentDelivery{}, core.DeliveryWrite{}, err
	}
	committed := core.DeliveryWrite{PostKind: model.IntentPostComment, PostID: claimed.comment.ID, IntentIDs: []string{send.Wait()}}
	return attempt, committed, s.Hooks.RunBeforeDeliveryCommit(ctx, tx, committed)
}

//carry:part comment_delivery_reply.go
