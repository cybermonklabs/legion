package conversations

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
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
	comment      model.Comment
	mentionMode  string
	AttemptClaim `dispatch:"private"`
}

// openCommentDeliveryAttempt writes the next attempt of the comment's mention of target. The attempt
// waits for a session the listener does not know where an earlier attempt of the mention does, and
// at the comment's AnswerTarget: an answer is stored with no attempt, so its first Retry has none to
// take that from.
func openCommentDeliveryAttempt(
	ctx context.Context, tx pgx.Tx, comment model.Comment, target ResolvedMention, requester []byte,
) (AttemptClaim, error) {
	var claim AttemptClaim
	if err := tx.QueryRow(ctx, `
		insert into comment_deliveries (comment_id, target, attempt, delivery, state, claimed_at, requested_by,
		                                queues_unknown_session, connected_only)
		select $1::uuid, $2::text, coalesce(max(attempt), 0) + 1, $3::text, 'pending', now(), $4::jsonb,
		       coalesce(bool_or(queues_unknown_session), false) or $5::boolean,
		       (select earliest.connected_only from comment_deliveries earliest
		        where earliest.comment_id = $1::uuid and earliest.target = $2::text order by earliest.attempt limit 1)
		from comment_deliveries where comment_id = $1::uuid and target = $2::text
		returning attempt, claimed_at
	`, comment.ID, target.Target, target.Delivery, requester,
		comment.AnswerTarget != nil && *comment.AnswerTarget == target.Target).Scan(&claim.attempt, &claim.claimedAt); err != nil {
		return AttemptClaim{}, err
	}
	return claim, nil
}

func lockCommentMention(ctx context.Context, tx pgx.Tx, commentID, target string) error {
	return store.ExecLockWait(ctx, tx, `select 1 from comment_mentions where comment_id = $1 and target = $2 for update`, commentID, target)
}

func (s *Server) claimCommentDeliveryAttempt(
	ctx context.Context, comment model.Comment, target ResolvedMention, actor model.Actor,
	retry func(context.Context, pgx.Tx, claimedCommentDelivery) error,
) (claimedCommentDelivery, error) {
	requester, err := json.Marshal(actor)
	if err != nil {
		return claimedCommentDelivery{}, err
	}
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
	if claimed.AttemptClaim, err = openCommentDeliveryAttempt(ctx, tx, comment, target, requester); err != nil {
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

func attemptUntriedSQL(row string) string {
	return `coalesce((select bool_and(tried.first_tried_at is null and tried.attempt_count = 0)
		from delivery_intents tried where ` + model.IntentAttemptSQL("tried", row) + `), false)`
}

func (s *Server) supersedeCommentDelivery(
	ctx context.Context, comment model.Comment, bound model.CommentDelivery, actor model.Actor, claim AttemptClaim,
) (model.CommentDelivery, error) {
	var attempt model.CommentDelivery
	var receipt *model.Event
	err := s.runDeliverySettlement(ctx, comment.ID, commentDeliveryReceipt(comment, actor, bound), func(ctx context.Context, tx pgx.Tx) (err error) {
		attempt, err = conversationkit.ScanCommentDelivery(tx.QueryRow(ctx, `
			update comment_deliveries set state = 'failed', claimed_at = null,
			       session_id = `+failedSessionSQL("comment_deliveries", "comment_deliveries.session_id")+`,
			       error = case when `+attemptUntriedSQL("comment_deliveries")+` then $5 else $6 end
			where comment_id = $1 and target = $2 and attempt = $3 and state = 'pending'
			  and (`+model.DeliveryClaimFreeSQL+` or `+model.DeliveryClaimSinceSQL("$4")+`)
			  and `+model.MentionAttemptDeliveredLaterSQL("comment_deliveries")+`
			returning `+inboxsql.CommentDeliveryColumns,
			comment.ID, bound.Target, claim.attempt, claim.claimedAt,
			mentionSupersededText(comment, true), mentionSupersededText(comment, false)))
		if errors.Is(err, pgx.ErrNoRows) {
			attempt, err = conversationkit.LoadCommentDelivery(ctx, tx, comment.ID, bound.Target, claim.attempt)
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
	var committed retriedIntent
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
	awaited := intentsOfRetry(committed)
	if withheld {
		core.WithholdWriteRecipients(r.Context())
		awaited = nil
		if attempt, err = conversationkit.LoadReadersAttempt(r.Context(), s.Deps.Store.Pool, comment.ID, target, 1); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	conversationkit.Of(s.Server).AwaitRelayOutcome(r.Context(), committed.write, awaited, func(ctx context.Context) (bool, error) {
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

func intentsOfRetry(committed retriedIntent) []string {
	if committed.intentID == "" {
		return nil
	}
	return []string{committed.intentID}
}

func (s *Server) commitMentionRetryIntent(
	ctx context.Context, tx pgx.Tx, origin retryOrigin, target string, claimed claimedCommentDelivery,
) (model.CommentDelivery, retriedIntent, error) {
	attempt, err := conversationkit.LoadCommentDelivery(ctx, tx, claimed.comment.ID, target, claimed.attempt)
	if err != nil {
		return model.CommentDelivery{}, retriedIntent{}, err
	}
	committed, err := s.commitRetryIntent(ctx, tx, conversationkit.DeliveryIntentInsert{
		PostKind:   model.IntentPostComment,
		PostID:     claimed.comment.ID,
		Target:     target,
		Attempt:    attempt.Attempt,
		EventOwner: conversationkit.CommentEventOwnerKey(claimed.comment),
		Addressee:  conversationkit.IntentAddressee(target),
		Reason:     model.IntentReasonMention,
		Delivery:   attempt.Delivery,
		DedupeID:   model.CommentMentionIdempotencyKey(claimed.comment.ID, target, claimed.mentionMode, attempt.Attempt),
	}, origin.eventID, origin.eventSeq, claimed.claimedAt)
	if err != nil {
		return model.CommentDelivery{}, retriedIntent{}, err
	}
	return attempt, committed, nil
}

//carry:part comment_delivery_reply.go
