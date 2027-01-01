package conversations

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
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

func openCommentDeliveryAttempt(
	ctx context.Context, tx pgx.Tx, comment model.Comment, target ResolvedMention, requester []byte,
) (AttemptClaim, error) {
	var claim AttemptClaim
	if err := tx.QueryRow(ctx, `
		insert into comment_deliveries (comment_id, target, attempt, delivery, state, claimed_at, requested_by)
		values (
			$1, $2,
			(select coalesce(max(attempt), 0) + 1 from comment_deliveries where comment_id = $1 and target = $2),
			$3, 'pending', now(), $4
		)
		returning attempt, claimed_at
	`, comment.ID, target.Target, target.Delivery, requester).Scan(&claim.attempt, &claim.claimedAt); err != nil {
		return AttemptClaim{}, err
	}
	return claim, nil
}

func (s *Server) claimCommentDeliveryAttempt(
	ctx context.Context, comment model.Comment, target ResolvedMention, actor model.Actor,
	retry func(context.Context, pgx.Tx, claimedCommentDelivery) error,
) (claimedCommentDelivery, error) {
	requester, err := json.Marshal(actor)
	if err != nil {
		return claimedCommentDelivery{}, err
	}
	var stored model.Comment
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		stored, _, err = s.lockedCommentAllowingClosed(ctx, tx, comment.ID)
		return err
	})
	if err != nil {
		return claimedCommentDelivery{}, err
	}
	defer tx.Rollback(ctx)
	if stored.DeletedAt != nil {
		return claimedCommentDelivery{}, core.DeletedPostError(refs.ItemComment)
	}
	claimed := claimedCommentDelivery{comment: stored}
	if err := tx.QueryRow(ctx, `
		select delivery from comment_mentions where comment_id = $1 and target = $2 for update
	`, stored.ID, target.Target).Scan(&claimed.mentionMode); err != nil {
		return claimedCommentDelivery{}, err
	}
	if claimed.AttemptClaim, err = openCommentDeliveryAttempt(ctx, tx, stored, target, requester); err != nil {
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
	return model.CommentDeliveryEvent.New(
		core.OwnerOf(comment.IssueKey, comment.ArtifactID).Event(actor),
		actor,
		model.CommentDeliveryEventPayload{
			CommentID: comment.ID, AskID: comment.AskID, Target: attempt.Target,
			Attempt: attempt.Attempt, Delivery: attempt.Delivery, SessionID: attempt.SessionID,
			State: attempt.State, Duplicate: attempt.Duplicate, Error: receiptError(attempt.Error),
			ReplyID: attempt.ReplyID, DeferredBy: core.Deref(attempt.DeferredBy),
		},
	)
}

const (
	untriedSupersededText      = "not sent: a later attempt of this mention superseded it"
	possiblySentSupersededText = "superseded by a later attempt of this mention; it " + rolesend.PossiblyDeliveredWords
)

func mentionSupersededText(untried bool) string {
	if untried {
		return untriedSupersededText
	}
	return possiblySentSupersededText
}

const untriedCommentAttemptSQL = `exists (
	select 1 from delivery_intents i
	where i.post_kind = '` + model.IntentPostComment + `' and i.post_id = comment_deliveries.comment_id
	  and i.target = comment_deliveries.target and i.attempt = comment_deliveries.attempt and i.first_tried_at is null
)`

func (s *Server) supersedeCommentDelivery(
	ctx context.Context, comment model.Comment, bound model.CommentDelivery, actor model.Actor, claim AttemptClaim,
) (model.CommentDelivery, error) {
	var attempt model.CommentDelivery
	var receipt *model.Event
	err := s.runDeliverySettlement(ctx, comment.ID, commentDeliveryReceipt(comment, actor, bound), func(ctx context.Context, tx pgx.Tx) (err error) {
		attempt, err = conversationkit.ScanCommentDelivery(tx.QueryRow(ctx, `
			update comment_deliveries set state = 'failed', claimed_at = null,
			       error = case when `+untriedCommentAttemptSQL+` then $5 else $6 end
			where comment_id = $1 and target = $2 and attempt = $3 and state = 'pending'
			  and (`+model.DeliveryClaimFreeSQL+` or `+model.DeliveryClaimSinceSQL("$4")+`)
			  and `+model.MentionAttemptDeliveredLaterSQL("comment_deliveries")+` and not `+model.LaterReleaseCommentAttemptSQL("comment_deliveries")+`
			returning `+inboxsql.CommentDeliveryColumns,
			comment.ID, bound.Target, claim.attempt, claim.claimedAt, untriedSupersededText, possiblySentSupersededText))
		if errors.Is(err, pgx.ErrNoRows) {
			attempt, err = loadCommentDelivery(ctx, tx, comment.ID, bound.Target, claim.attempt)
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
	// A stored failure carries no mark of why it was given, and Dispatch's own refusals of a Legion
	// role read like the role's own no-holder answer, so each check is asked again for a role whose
	// attempt resumes with a failure and no session: an attempt that is resumed after its
	// resolution was written and its send never recorded would otherwise reach the role service
	// unmarked.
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

func messageWriter(message model.Message) PostWriter {
	return PostWriter{Author: message.Author, IssueKey: message.IssueKey}
}

//carry:part mention_target.go

//carry:part mention_frame_event.go

func loadCommentDelivery(ctx context.Context, q core.Queryer, commentID, target string, attemptNumber int) (model.CommentDelivery, error) {
	attempt, err := conversationkit.ScanCommentDelivery(q.QueryRow(ctx, `
		select `+inboxsql.CommentDeliveryColumns+`
		from comment_deliveries
		where comment_id = $1 and target = $2 and attempt = $3
	`, commentID, target, attemptNumber))
	if err != nil {
		return model.CommentDelivery{}, err
	}
	return timedCommentAttempt(ctx, q, attempt)
}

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

func mentionTargets(ctx context.Context, q core.Queryer, comment string) ([]string, error) {
	rows, err := q.Query(ctx, `select target from comment_mentions where comment_id = $1 order by target`, comment)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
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
	if comment.DeletedAt != nil {
		s.WriteHandlerError(w, r, core.DeletedPostError(refs.ItemComment))
		return
	}
	targets, err := mentionTargets(r.Context(), s.Deps.Store.Pool, comment.ID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if len(targets) == 0 {
		core.WriteError(w, r, apicode.CommentNotFound, "comment has no mentions")
		return
	}
	target := ""
	if input.Target == nil {
		if len(targets) != 1 {
			core.WriteError(w, r, apicode.MentionInput, "target is required when a comment has multiple mentions")
			return
		}
		target = targets[0]
	} else {
		target = *input.Target
		found := false
		for _, candidate := range targets {
			if candidate == target {
				found = true
				break
			}
		}
		if !found {
			core.WriteError(w, r, apicode.MentionInput, "target must name one of the comment mentions")
			return
		}
	}
	eventID, eventSeq, err := s.loadMentionRetryEvent(r.Context(), s.Deps.Store.Pool, comment, target)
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
			attempt, committed, err = s.commitMentionRetryIntent(ctx, tx, eventID, eventSeq, target, claimed)
			return err
		},
	); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	conversationkit.Of(s.Server).AwaitRelayOutcome(r.Context(), committed.write, intentsOfRetry(committed), func(ctx context.Context) (bool, error) {
		settled, err := loadCommentDelivery(ctx, s.Deps.Store.Pool, comment.ID, target, attempt.Attempt)
		if err != nil {
			return false, err
		}
		attempt = settled
		return settled.State != model.DeliveryStatePending, nil
	})
	routing.WriteJSON(w, http.StatusCreated, attempt)
}

func intentsOfRetry(committed retriedIntent) []string {
	if committed.intentID == "" {
		return nil
	}
	return []string{committed.intentID}
}

func (s *Server) commitMentionRetryIntent(
	ctx context.Context, tx pgx.Tx, eventID *int64, eventSeq int64, target string, claimed claimedCommentDelivery,
) (model.CommentDelivery, retriedIntent, error) {
	attempt, err := loadCommentDelivery(ctx, tx, claimed.comment.ID, target, claimed.attempt)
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
	}, eventID, eventSeq, claimed.claimedAt)
	if err != nil {
		return model.CommentDelivery{}, retriedIntent{}, err
	}
	return attempt, committed, nil
}

//carry:part comment_delivery_reply.go
