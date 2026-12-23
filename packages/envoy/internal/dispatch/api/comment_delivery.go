package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox/copyrule"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/listenerwire"
)

// ResolvedMention binds a canonical mention to the session that owned it when the comment was
// created: its live holder, or the stopped Legion agent's session the listener said its daemon
// takes a send to (resolveDeliveryTarget). SessionID is nil when neither was found;
// attemptSessionID remains internal so legacy message attempts retain their existing session-id
// representation. redirect is set only on such a stopped agent's session or on a role no live
// session holds whose project answers (handoffRedirect): it carries the resolution the listener's
// own answer gave, which the attempt records when the listener refuses the send, and for such a
// role the role token the delivery is published on, which pins no session.
// unanswered says the lookup was cut short by its bound while the request was still live
// (resolveMentionTarget), so the listener has not said who holds the target. unheldRole is the
// role token of a Legion role no session holds whose project states no answering
// (deliveryTarget.unheldRole), which a comment's mention of a role of its own issue is published
// for (keptForIssueRole).
type ResolvedMention struct {
	Target       string
	Delivery     string
	SessionID    *string
	ResolveError string

	title            string
	attemptSessionID string
	redirect         *handoffRedirect[ResolvedMention]
	unanswered       bool
	unheldRole       string
}

func (m ResolvedMention) mentionedSession() (string, bool) {
	if m.SessionID == nil && !m.unanswered {
		return "", false
	}
	return model.MentionSession(deref(m.SessionID), m.Target)
}

const mentionLookupTimeout = 250 * time.Millisecond

func (s *server) resolveMentionTarget(
	ctx context.Context, target, delivery string, timeout time.Duration,
) ResolvedMention {
	route, err := model.ParseRoute(target)
	if err != nil {
		return ResolvedMention{Target: target, Delivery: delivery, ResolveError: err.Error()}
	}
	lookup := ctx
	if timeout > 0 {
		var cancel context.CancelFunc
		lookup, cancel = s.clock().WithTimeout(ctx, timeout)
		defer cancel()
	}
	found := s.resolveDeliveryTarget(lookup, route, delivery)
	if found.sessionID == "" && found.resolveError != "" && ctx.Err() == nil &&
		errors.Is(lookup.Err(), context.DeadlineExceeded) {
		return ResolvedMention{Target: target, Delivery: delivery, unanswered: true}
	}
	return resolvedMention(target, delivery, found)
}

func resolvedMention(target, delivery string, found deliveryTarget) ResolvedMention {
	item := ResolvedMention{
		Target: target, Delivery: delivery, ResolveError: found.resolveError,
		title: found.title, attemptSessionID: found.sessionID, unheldRole: found.unheldRole,
	}
	if found.redirect != nil {
		item.redirect = &handoffRedirect[ResolvedMention]{
			keepForRole:    found.redirect.keepForRole,
			listenerAnswer: resolvedMention(target, delivery, found.redirect.listenerAnswer),
		}
	}
	if found.sessionID != "" && !strings.HasPrefix(found.resolveError, contracts.NoLiveSession+" ") {
		item.SessionID = new(found.sessionID)
	}
	return item
}

type sendOutcome struct {
	envelopeID  *string
	duplicate   bool
	queued      bool
	failure     string
	refused     *ResolvedMention
	reached     string
	roleNotKept bool
}

func refusedWith(answer *ResolvedMention) sendOutcome {
	return sendOutcome{failure: answer.ResolveError, refused: answer}
}

type resolvedDelivery struct {
	target         ResolvedMention
	route          string
	post           listenerwire.DispatchPost
	body           string
	idempotencyKey string
	urgency        *string
	wanted         contracts.ExpectsReply
	frame          []byte
	connectedOnly  bool
}

func (s *server) sendResolvedDelivery(ctx context.Context, d resolvedDelivery) sendOutcome {
	target := d.target
	if target.ResolveError != "" {
		return sendOutcome{failure: target.ResolveError}
	}
	if target.redirect != nil && target.redirect.keepForRole != "" {
		return s.publishForRole(ctx, d)
	}
	if target.SessionID == nil {
		return sendOutcome{failure: contracts.NoLiveSession}
	}
	input := listenerSendInput(
		*target.SessionID, target.Delivery, d.body, d.idempotencyKey, d.urgency, d.wanted, d.frame, d.connectedOnly,
	)
	if target.redirect == nil {
		input.Role = routeRole(d.route)
	}
	send, err := s.deps.Envoy.Send(ctx, input)
	if target.redirect != nil && errors.Is(err, dispatchenvoy.ErrNotFound) {
		return refusedWith(&target.redirect.listenerAnswer)
	}
	if err != nil {
		return sendOutcome{failure: listenerFailureText(err), roleNotKept: errors.Is(err, dispatchenvoy.ErrRoleNotKept)}
	}
	queued := send.State == dispatchenvoy.SendStateStopped
	if target.redirect != nil && queued {
		return refusedWith(&target.redirect.listenerAnswer)
	}
	if send.Duplicate {
		return sendOutcome{duplicate: true, queued: queued}
	}
	return sendOutcome{envelopeID: &send.EnvelopeID, queued: queued}
}

func keptForIssueRole(target ResolvedMention, issueKey *string) (kept ResolvedMention, ok bool) {
	if issueKey == nil || target.unheldRole == "" {
		return target, false
	}
	project, issue, _, valid := legionclaim.CutClaimToken(target.unheldRole)
	issueProject, _, hasNumber := strings.Cut(*issueKey, "-")
	if !valid || !hasNumber || issue != *issueKey || !strings.EqualFold(project, issueProject) {
		return target, false
	}
	return ResolvedMention{
		Target: target.Target, Delivery: target.Delivery,
		redirect: &handoffRedirect[ResolvedMention]{keepForRole: target.unheldRole, listenerAnswer: target},
	}, true
}

func listenerFailureText(err error) string {
	switch {
	case errors.Is(err, dispatchenvoy.ErrReceiptTimeout):
		return receiptTimeoutText
	case errors.Is(err, dispatchenvoy.ErrStoreUnconfirmed):
		return storeUnconfirmedText
	default:
		return deliveryErrorText(err)
	}
}

func routeRole(route string) string {
	parsed, err := model.ParseRoute(route)
	if err != nil || parsed.Kind != "role" {
		return ""
	}
	return parsed.ID
}

func listenerSendInput(
	sessionID, delivery, body, idempotencyKey string, urgency *string,
	wanted contracts.ExpectsReply, frame []byte, connectedOnly bool,
) dispatchenvoy.SendInput {
	carried, _ := model.EventBody(body)
	return dispatchenvoy.SendInput{
		TargetSession:  sessionID,
		Message:        carried,
		Payload:        frame,
		IdempotencyKey: idempotencyKey,
		Urgency:        deref(urgency),
		ExpectsReply:   deliveryExpectsReply(delivery, wanted),
		ConnectedOnly:  connectedOnly,
	}
}

func deliveryExpectsReply(delivery string, wanted contracts.ExpectsReply) contracts.ExpectsReply {
	if delivery == "btw" {
		return contracts.ExpectsReplyRequired
	}
	return wanted
}

func (s *server) publishForRole(ctx context.Context, d resolvedDelivery) sendOutcome {
	kept := d.target.redirect
	if d.connectedOnly {
		return refusedWith(&kept.listenerAnswer)
	}
	carried, _ := model.EventBody(d.body)
	published, err := s.deps.Envoy.PublishToRole(ctx, dispatchenvoy.RolePublishInput{
		Role:           kept.keepForRole,
		Post:           d.post,
		Message:        carried,
		Payload:        d.frame,
		IdempotencyKey: d.idempotencyKey,
		Urgency:        deref(d.urgency),
		ExpectsReply:   deliveryExpectsReply(d.target.Delivery, d.wanted),
	})
	if err != nil {
		return sendOutcome{failure: listenerFailureText(err)}
	}
	return sendOutcome{envelopeID: &published.EnvelopeID, queued: published.Kept, reached: published.Session}
}

func keptRoleAttempt(target, sessionID, state string) bool {
	return sessionID == "" && state == model.DeliveryStateQueued && strings.HasPrefix(target, "role:")
}

type keptRoleReplier struct{ target, holder string }

func (k keptRoleReplier) takes(target, sessionID, state, session string) bool {
	return k.holder != "" && k.holder == session && k.target == target && keptRoleAttempt(target, sessionID, state)
}

func (s *server) keptRoleHolder(ctx context.Context, target string) (keptRoleReplier, error) {
	role := routeRole(target)
	if role == "" {
		return keptRoleReplier{}, nil
	}
	if s.deps.Envoy == nil {
		return keptRoleReplier{}, errorf(apicode.EnvoyUnavailable, "%s", listenerNotConfiguredText)
	}
	holder, err := s.deps.Envoy.Role(ctx, role)
	if errors.Is(err, dispatchenvoy.ErrNoRoleHolder) {
		return keptRoleReplier{}, nil
	}
	if err != nil {
		return keptRoleReplier{}, errorf(apicode.EnvoyUnavailable, "%s", err.Error())
	}
	if holder.State != dispatchenvoy.StateLive {
		return keptRoleReplier{}, nil
	}
	return keptRoleReplier{target: target, holder: holder.SessionID}, nil
}

func (s *server) keptMentionReplier(ctx context.Context, commentID string, attempt int, target *string) (keptRoleReplier, error) {
	if _, err := uuid.Parse(commentID); err != nil || !fitsIntegerColumn(attempt) {
		return keptRoleReplier{}, nil
	}
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select target, coalesce(session_id, ''), state
		from comment_deliveries
		where comment_id = $1 and attempt = $2 and ($3::text is null or target = $3)
	`, commentID, attempt, target)
	if err != nil {
		return keptRoleReplier{}, err
	}
	type row struct{ target, sessionID, state string }
	found, err := pgx.CollectRows(rows, func(scanned pgx.CollectableRow) (row, error) {
		var r row
		return r, scanned.Scan(&r.target, &r.sessionID, &r.state)
	})
	if err != nil {
		return keptRoleReplier{}, err
	}
	if len(found) != 1 || !keptRoleAttempt(found[0].target, found[0].sessionID, found[0].state) {
		return keptRoleReplier{}, nil
	}
	return s.keptRoleHolder(ctx, found[0].target)
}

func commentExpectsReply(comment model.Comment) contracts.ExpectsReply {
	if comment.AskID == nil && comment.ReplyTo == nil {
		return contracts.ExpectsReplyUnset
	}
	return contracts.ExpectsReplyOptional
}

const receiptTimeoutText = contracts.ReceiptTimeoutCause

const storeUnconfirmedText = contracts.StoreUnconfirmedCause

type claimedCommentDelivery struct {
	comment     model.Comment
	settled     *model.CommentDelivery
	superseded  bool
	mentionMode string
	attemptClaim
	pending *model.CommentDelivery
}

func openCommentDeliveryAttempt(
	ctx context.Context, tx pgx.Tx, comment model.Comment, target ResolvedMention,
) (attemptClaim, error) {
	var claim attemptClaim
	if err := tx.QueryRow(ctx, `
		insert into comment_deliveries (comment_id, target, attempt, delivery, state, claimed_at)
		values (
			$1, $2,
			(select coalesce(max(attempt), 0) + 1 from comment_deliveries where comment_id = $1 and target = $2),
			$3, 'pending', now()
		)
		returning attempt, claimed_at
	`, comment.ID, target.Target, target.Delivery).Scan(&claim.attempt, &claim.claimedAt); err != nil {
		return attemptClaim{}, err
	}
	return claim, nil
}

func (s *server) claimCommentDeliveryAttempt(
	ctx context.Context, comment model.Comment, target ResolvedMention, resume attemptClaim,
) (claimedCommentDelivery, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return claimedCommentDelivery{}, err
	}
	defer tx.Rollback(ctx)
	stored, err := s.lockedCommentAllowingClosed(ctx, tx, comment.ID)
	if err != nil {
		return claimedCommentDelivery{}, err
	}
	if resume.attempt == 0 && stored.DeletedAt != nil {
		return claimedCommentDelivery{}, deletedPostError(refs.ItemComment)
	}
	claimed := claimedCommentDelivery{comment: stored}
	if err := tx.QueryRow(ctx, `
		select delivery from comment_mentions where comment_id = $1 and target = $2 for update
	`, stored.ID, target.Target).Scan(&claimed.mentionMode); err != nil {
		return claimedCommentDelivery{}, err
	}
	var takeable bool
	if resume.attempt > 0 {
		var stands, delivered bool
		bound, err := scanCommentDelivery(tx.QueryRow(ctx, `
			select `+inboxsql.CommentDeliveryColumns+`, `+model.DeliveryClaimFreeSQL+` or `+model.DeliveryClaimSinceSQL("$4")+`,
			       `+model.MentionAttemptStandsSQL("comment_deliveries")+`,
			       `+model.MentionAttemptDeliveredLaterSQL("comment_deliveries")+`
			from comment_deliveries
			where comment_id = $1 and target = $2 and attempt = $3
			for update
		`, stored.ID, target.Target, resume.attempt, resume.claimedAt), &takeable, &stands, &delivered)
		if err != nil {
			return claimedCommentDelivery{}, fmt.Errorf(
				"read attempt %d of comment delivery %s/%s: %w", resume.attempt, stored.ID, target.Target, err)
		}
		switch {
		case bound.State != "pending" || !takeable:
			claimed.settled = &bound
		case delivered:
			claimed.settled, claimed.superseded = &bound, true
		case !stands:
			if err := claimed.standDown(ctx, tx, &bound, resume); err != nil {
				return claimedCommentDelivery{}, err
			}
			claimed.settled = &bound
		default:
			if err := claimed.take(ctx, tx, &bound); err != nil {
				return claimedCommentDelivery{}, err
			}
		}
		if err := tx.Commit(ctx); err != nil {
			return claimedCommentDelivery{}, err
		}
		return claimed, nil
	}
	pending, err := scanCommentDelivery(tx.QueryRow(ctx, `
		select `+inboxsql.CommentDeliveryColumns+`, `+model.DeliveryClaimFreeSQL+`
		from comment_deliveries
		where comment_id = $1 and target = $2 and state = 'pending'
		order by attempt
		limit 1
		for update
	`, stored.ID, target.Target), &takeable)
	switch {
	case err != nil && !errors.Is(err, pgx.ErrNoRows):
		return claimedCommentDelivery{}, err
	case err == nil && takeable:
		if err := claimed.take(ctx, tx, &pending); err != nil {
			return claimedCommentDelivery{}, err
		}
	default:
		if claimed.attemptClaim, err = openCommentDeliveryAttempt(ctx, tx, stored, target); err != nil {
			return claimedCommentDelivery{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return claimedCommentDelivery{}, err
	}
	return claimed, nil
}

func (claimed *claimedCommentDelivery) take(ctx context.Context, tx pgx.Tx, pending *model.CommentDelivery) error {
	if err := tx.QueryRow(ctx, `
		update comment_deliveries set claimed_at = now()
		where comment_id = $1 and target = $2 and attempt = $3
		returning claimed_at
	`, pending.CommentID, pending.Target, pending.Attempt).Scan(&claimed.claimedAt); err != nil {
		return err
	}
	claimed.attempt = pending.Attempt
	claimed.pending = pending
	return nil
}

func (claimed *claimedCommentDelivery) standDown(
	ctx context.Context, tx pgx.Tx, pending *model.CommentDelivery, resume attemptClaim,
) error {
	_, err := tx.Exec(ctx, `
		update comment_deliveries set claimed_at = null
		where comment_id = $1 and target = $2 and attempt = $3 and state = 'pending'
		  and (`+model.DeliveryClaimFreeSQL+` or `+model.DeliveryClaimSinceSQL("$4")+`)
	`, pending.CommentID, pending.Target, pending.Attempt, resume.claimedAt)
	return err
}

func commentDeliveryReceipt(
	comment model.Comment, actor model.Actor, attempt model.CommentDelivery,
) model.Event {
	return ownerOf(comment.IssueKey, comment.ArtifactID).event(
		"comment.delivery",
		actor,
		model.CommentDeliveryEventPayload{
			CommentID: comment.ID, AskID: comment.AskID, Target: attempt.Target,
			Attempt: attempt.Attempt, Delivery: attempt.Delivery, SessionID: attempt.SessionID,
			State: attempt.State, Duplicate: attempt.Duplicate, Error: receiptError(attempt.Error),
			ReplyID: attempt.ReplyID,
		},
	)
}

func (s *server) completeCommentDelivery(
	ctx context.Context,
	comment model.Comment,
	recorded model.CommentDelivery,
	actor model.Actor,
	claim attemptClaim,
	outcome sendOutcome,
) (model.CommentDelivery, error) {
	sent := recorded
	sent.State, sent.Error = deliveryOutcome(outcome.failure, outcome.queued)
	sent.Duplicate, sent.EnvelopeID = outcome.duplicate, outcome.envelopeID
	return settleDeliveryAttempt(ctx, s, sent,
		func(ctx context.Context, tx pgx.Tx) (model.CommentDelivery, error) {
			post := listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: comment.ID}
			state, failure, envelopeID, err := keptDeliveryExpired(ctx, tx, post, sent.Target, sent.State, sent.Error, sent.EnvelopeID)
			if err != nil {
				return model.CommentDelivery{}, err
			}
			return scanCommentDelivery(tx.QueryRow(ctx, `
				update comment_deliveries
				set envelope_id = $5, state = $6, error = $7, duplicate = $8, session_id = $9, resolve_error = $10
				where comment_id = $1 and target = $2 and attempt = $3
				  and state = 'pending' and claimed_at = $4
				returning `+inboxsql.CommentDeliveryColumns,
				comment.ID, sent.Target, claim.attempt, claim.claimedAt,
				envelopeID, state, failure, sent.Duplicate,
				sent.SessionID, sent.ResolveError,
			))
		},
		func(ctx context.Context, tx pgx.Tx) (model.CommentDelivery, bool, *string, error) {
			var mine bool
			answered, err := scanCommentDelivery(tx.QueryRow(ctx, `
				select `+inboxsql.CommentDeliveryColumns+`, claimed_at is not distinct from $4
				from comment_deliveries
				where comment_id = $1 and target = $2 and attempt = $3
			`, comment.ID, sent.Target, claim.attempt, claim.claimedAt), &mine)
			return answered, mine, answered.ReplyID, err
		},
		func(settled model.CommentDelivery) model.Event {
			return commentDeliveryReceipt(comment, actor, settled)
		},
		func(b *store.WriteBatch, settled model.CommentDelivery) error {
			session := ""
			if settled.SessionID != nil {
				session = *settled.SessionID
			}
			return graphstore.QueueReached(b, settled.State, session, actor, settled.CreatedAt, graphstore.LatestEvent)
		},
	)
}

const mentionSupersededError = "not sent: a later attempt of this mention superseded it"

func (s *server) supersedeCommentDelivery(
	ctx context.Context, comment model.Comment, bound model.CommentDelivery, actor model.Actor, claim attemptClaim,
) (model.CommentDelivery, error) {
	failed := bound
	failed.State, failed.Error = deliveryOutcome(mentionSupersededError, false)
	return settleDeliveryAttempt(ctx, s, failed,
		func(ctx context.Context, tx pgx.Tx) (model.CommentDelivery, error) {
			return scanCommentDelivery(tx.QueryRow(ctx, `
				update comment_deliveries set state = 'failed', error = $5, claimed_at = null
				where comment_id = $1 and target = $2 and attempt = $3 and state = 'pending'
				  and (`+model.DeliveryClaimFreeSQL+` or `+model.DeliveryClaimSinceSQL("$4")+`)
				  and `+model.MentionAttemptDeliveredLaterSQL("comment_deliveries")+`
				returning `+inboxsql.CommentDeliveryColumns,
				comment.ID, bound.Target, claim.attempt, claim.claimedAt, mentionSupersededError,
			))
		},
		func(ctx context.Context, tx pgx.Tx) (model.CommentDelivery, bool, *string, error) {
			var mine bool
			answered, err := scanCommentDelivery(tx.QueryRow(ctx, `
				select `+inboxsql.CommentDeliveryColumns+`, claimed_at is not distinct from $4
				from comment_deliveries
				where comment_id = $1 and target = $2 and attempt = $3
			`, comment.ID, bound.Target, claim.attempt, claim.claimedAt), &mine)
			return answered, mine, answered.ReplyID, err
		},
		func(settled model.CommentDelivery) model.Event {
			return commentDeliveryReceipt(comment, actor, settled)
		},
		nil,
	)
}

func (s *server) mentionResolutionFor(
	ctx context.Context, target ResolvedMention, pending *model.CommentDelivery,
) (ResolvedMention, *string) {
	if pending == nil || (pending.SessionID == nil && pending.ResolveError == nil) {
		resolved := s.resolveMentionTarget(ctx, target.Target, target.Delivery, 0)
		if resolved.ResolveError == "" {
			return resolved, nil
		}
		return resolved, &resolved.ResolveError
	}
	resumed := ResolvedMention{Target: target.Target, Delivery: pending.Delivery, SessionID: pending.SessionID}
	if pending.ResolveError != nil {
		resumed.ResolveError = *pending.ResolveError
	}
	if pending.SessionID != nil {
		recheck := s.resolveMentionTarget(ctx, "session:"+*pending.SessionID, pending.Delivery, 0)
		resumed.SessionID = recheck.SessionID
		resumed.ResolveError = recheck.ResolveError
		resumed.attemptSessionID = recheck.attemptSessionID
		resumed.title = recheck.title
		resumed.redirect = recheck.redirect
	}
	return resumed, pending.ResolveError
}

func (s *server) commentMentionResolution(
	ctx context.Context, target ResolvedMention, pending *model.CommentDelivery, issueKey *string,
) (ResolvedMention, *string) {
	resolved, resolveError := s.mentionResolutionFor(ctx, target, pending)
	if kept, ok := keptForIssueRole(resolved, issueKey); ok {
		return kept, nil
	}
	return resolved, resolveError
}

func (s *server) recordCommentDeliveryResolution(
	ctx context.Context,
	comment model.Comment,
	target ResolvedMention,
	claim attemptClaim,
	resolveError *string,
) (model.CommentDelivery, attemptClaim, bool, error) {
	renewed := claim
	tx, err := s.begin(ctx)
	if err != nil {
		return model.CommentDelivery{}, claim, false, err
	}
	defer tx.Rollback(ctx)
	recorded, err := scanCommentDelivery(tx.QueryRow(ctx, `
		update comment_deliveries
		set claimed_at = now(), delivery = $5, session_id = coalesce(session_id, $6), resolve_error = $7
		where comment_id = $1 and target = $2 and attempt = $3
		  and state = 'pending' and claimed_at = $4
		returning `+inboxsql.CommentDeliveryColumns+`, claimed_at`,
		comment.ID, target.Target, claim.attempt, claim.claimedAt, target.Delivery, target.SessionID, resolveError,
	), &renewed.claimedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.CommentDelivery{
			CommentID: comment.ID, Target: target.Target, Attempt: claim.attempt,
			Delivery: target.Delivery, SessionID: target.SessionID,
		}, claim, false, nil
	}
	if err != nil {
		return model.CommentDelivery{}, claim, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return model.CommentDelivery{}, claim, false, err
	}
	return recorded, renewed, true, nil
}

func (s *server) holdCommentDeliveryClaim(
	ctx context.Context, comment model.Comment, target string, claim attemptClaim,
) (attemptClaim, bool, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return claim, false, err
	}
	defer tx.Rollback(ctx)
	renewed := claim
	err = tx.QueryRow(ctx, `
		update comment_deliveries set claimed_at = now()
		where comment_id = $1 and target = $2 and attempt = $3 and state = 'pending' and claimed_at = $4
		returning claimed_at
	`, comment.ID, target, claim.attempt, claim.claimedAt).Scan(&renewed.claimedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return claim, false, nil
	}
	if err != nil {
		return claim, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return claim, false, err
	}
	return renewed, true, nil
}

func (s *server) deliverResolvedCommentMention(
	ctx context.Context,
	comment model.Comment,
	created model.Event,
	target ResolvedMention,
	actor model.Actor,
	resume attemptClaim,
	takeover takeoverRetry,
) (model.CommentDelivery, *mentionHeldForOrder, error) {
	claimed, err := s.claimCommentDeliveryAttempt(ctx, comment, target, resume)
	if err != nil {
		return model.CommentDelivery{}, nil, err
	}
	if claimed.settled != nil {
		if claimed.superseded {
			settled, err := s.supersedeCommentDelivery(ctx, claimed.comment, *claimed.settled, actor, resume)
			return settled, nil, err
		}
		return *claimed.settled, nil, nil
	}
	stored := claimed.comment
	decided := claimed.pending != nil && claimed.pending.Attempt == 1 &&
		(claimed.pending.SessionID != nil || claimed.pending.ResolveError != nil) && mentionsDecideRoutes(created)
	mention := target
	target, resolveError := s.commentMentionResolution(ctx, target, claimed.pending, stored.IssueKey)
	recorded, held, mine, err := s.recordCommentDeliveryResolution(ctx, stored, target, claimed.attemptClaim, resolveError)
	if err != nil {
		return model.CommentDelivery{}, nil, err
	}
	if !mine {
		settled, err := s.completeCommentDelivery(ctx, stored, recorded, actor, held, sendOutcome{})
		return settled, nil, err
	}
	frame, err := json.Marshal(struct {
		Event    model.Event `json:"event"`
		Delivery any         `json:"delivery"`
	}{
		Event: mentionFrameEvent(created, stored),
		Delivery: map[string]any{
			"attempt":    claimed.attempt,
			"mode":       target.Delivery,
			"comment_id": stored.ID,
			"target":     target.Target,
		},
	})
	if err != nil {
		return model.CommentDelivery{}, nil, fmt.Errorf("encode comment mention delivery frame: %w", err)
	}
	key := model.CommentMentionIdempotencyKey(stored.ID, target.Target, claimed.mentionMode)
	wanted := commentExpectsReply(stored)
	var outcome sendOutcome
	var heldBy *model.MentionCopyHolder
	var orderErr error
	var claimErr error
	send := func() string {
		if heldBy, orderErr = s.mentionCopyHolder(ctx, created, target); heldBy != nil || orderErr != nil {
			return mentionWaitsFailure
		}
		if s.afterMentionCopyRule != nil {
			s.afterMentionCopyRule()
		}
		if held, mine, claimErr = s.holdCommentDeliveryClaim(ctx, stored, target.Target, held); claimErr != nil || !mine {
			return mentionClaimGoneFailure
		}
		outcome = s.sendResolvedDelivery(ctx, resolvedDelivery{
			target: target, route: target.Target, post: listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: stored.ID},
			body: stored.Body, idempotencyKey: key, wanted: wanted, frame: frame,
		})
		return outcome.failure
	}
	if decided && claimed.pending.SessionID == nil {
		send()
	} else {
		err = takeover.retry(ctx, send, func() (bool, error) {
			var pinned *model.CommentDelivery
			if recorded.SessionID != nil {
				pinned = &recorded
			}
			var renewed bool
			var err error
			target, resolveError = s.commentMentionResolution(ctx, target, pinned, stored.IssueKey)
			recorded, held, renewed, err = s.recordCommentDeliveryResolution(ctx, stored, target, held, resolveError)
			return renewed, err
		})
		if err != nil {
			return model.CommentDelivery{}, nil, err
		}
	}
	if claimErr != nil {
		return model.CommentDelivery{}, nil, claimErr
	}
	if !mine {
		settled, err := s.completeCommentDelivery(ctx, stored, recorded, actor, held, sendOutcome{})
		return settled, nil, err
	}
	if orderErr != nil {
		slog.Error("dispatch: read whether a comment mention's recipient must take an earlier event first; the send waits",
			"comment", stored.ID, "target", target.Target, "attempt", recorded.Attempt, "error", orderErr)
		return recorded, &mentionHeldForOrder{comment: stored, target: target, claim: held, unread: true}, nil
	}
	if heldBy != nil {
		return recorded, &mentionHeldForOrder{comment: stored, target: target, claim: held, by: *heldBy}, nil
	}
	if answer := refusedMentionAnswer(mention, claimed.pending, outcome.refused); answer != nil {
		recorded.SessionID, recorded.ResolveError = answer.SessionID, &answer.ResolveError
		outcome.failure = answer.ResolveError
	}
	if outcome.reached != "" {
		recorded.SessionID = &outcome.reached
	}
	if outcome.roleNotKept {
		waiting, released, err := s.awaitMentionRoleHolder(ctx, recorded, held)
		if err != nil || released {
			return waiting, nil, err
		}
	}
	settled, err := s.completeCommentDelivery(ctx, stored, recorded, actor, held, outcome)
	if err != nil {
		return model.CommentDelivery{}, nil, err
	}
	if err := s.supersedeOvertakenAttempts(ctx, stored, settled, actor); err != nil {
		slog.Error("dispatch: settle the attempts a comment mention's send superseded",
			"comment", stored.ID, "target", settled.Target, "attempt", settled.Attempt, "error", err)
	}
	return settled, nil, nil
}

func (s *server) awaitMentionRoleHolder(ctx context.Context, attempt model.CommentDelivery, claim attemptClaim) (model.CommentDelivery, bool, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return model.CommentDelivery{}, false, err
	}
	defer tx.Rollback(ctx)
	waiting, err := scanCommentDelivery(tx.QueryRow(ctx, `
		update comment_deliveries set claimed_at = null
		where comment_id = $1 and target = $2 and attempt = $3
		  and state = 'pending' and claimed_at = $4
		  and created_at > now() - make_interval(secs => $5)
		returning `+inboxsql.CommentDeliveryColumns,
		attempt.CommentID, attempt.Target, claim.attempt, claim.claimedAt, roleHolderWait.Seconds(),
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return model.CommentDelivery{}, false, nil
	}
	if err != nil {
		return model.CommentDelivery{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return model.CommentDelivery{}, false, err
	}
	return waiting, true, nil
}

const mentionWaitsFailure = "the mention waits for an earlier event of its comment's owner"

const mentionClaimGoneFailure = "the mention's claim on its attempt is no longer its sender's"

type mentionHeldForOrder struct {
	comment model.Comment
	target  ResolvedMention
	claim   attemptClaim
	by      model.MentionCopyHolder
	unread  bool
}

func (h *mentionHeldForOrder) send(created model.Event, actor model.Actor, takeover takeoverRetry, now time.Time) mentionSend {
	item := mentionSend{
		comment: h.comment, created: created, mention: h.target, actor: actor,
		attempt: h.claim.attempt, claimed: h.claim.claimedAt, takeover: takeover,
	}
	item.held(h, now)
	return item
}

type mentionCopyRecipient struct {
	session  string
	keptRole string
}

func mentionCopyRecipientOf(target ResolvedMention) mentionCopyRecipient {
	switch {
	case target.ResolveError != "":
		return mentionCopyRecipient{}
	case target.redirect != nil && target.redirect.keepForRole != "":
		return mentionCopyRecipient{keptRole: target.redirect.keepForRole}
	case target.SessionID != nil:
		return mentionCopyRecipient{session: *target.SessionID}
	}
	return mentionCopyRecipient{}
}

func (s *server) mentionCopyHolder(ctx context.Context, created model.Event, target ResolvedMention) (*model.MentionCopyHolder, error) {
	return s.mentionCopyHolderFor(ctx, created, mentionCopyRecipientOf(target))
}

func (s *server) mentionCopyHolderFor(
	ctx context.Context, created model.Event, recipient mentionCopyRecipient,
) (*model.MentionCopyHolder, error) {
	if !s.deps.OutboxPublishes {
		return nil, nil
	}
	var key string
	var holds func(context.Context, string) bool
	switch {
	case recipient.keptRole != "":
		key = contracts.RoleTopicPrefix + recipient.keptRole
	case recipient.session != "":
		key = contracts.LegacyAgentSubject(recipient.session)
		holds = func(ctx context.Context, role string) bool { return s.roleHolderMayBe(ctx, role, recipient.session) }
	default:
		return nil, nil
	}
	return copyrule.Holder(ctx, s.deps.Store.Pool, created.ID, key, holds)
}

func (s *server) roleHolderMayBe(ctx context.Context, role, sessionID string) bool {
	if s.deps.Envoy == nil {
		return false
	}
	lookup, cancel := s.clock().WithTimeout(ctx, mentionLookupTimeout)
	defer cancel()
	holder, err := s.deps.Envoy.Role(lookup, role)
	switch {
	case errors.Is(err, dispatchenvoy.ErrNoRoleHolder):
		return false
	case err != nil || holder.SessionID == "":
		return true
	}
	return holder.SessionID == sessionID
}

func (s *server) supersedeOvertakenAttempts(
	ctx context.Context, comment model.Comment, sent model.CommentDelivery, actor model.Actor,
) error {
	if !model.DeliveryTaken(sent.State) || sent.Attempt < 2 {
		return nil
	}
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select `+inboxsql.CommentDeliveryColumns+`
		from comment_deliveries
		where comment_id = $1 and target = $2 and attempt < $3
		  and state = 'pending' and `+model.DeliveryClaimFreeSQL+`
		order by attempt
	`, comment.ID, sent.Target, sent.Attempt)
	if err != nil {
		return err
	}
	overtaken, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.CommentDelivery, error) {
		return scanCommentDelivery(row)
	})
	if err != nil {
		return err
	}
	for _, attempt := range overtaken {
		if _, err := s.supersedeCommentDelivery(
			ctx, comment, attempt, actor, attemptClaim{attempt: attempt.Attempt},
		); err != nil {
			return err
		}
	}
	return nil
}

func refusedMentionAnswer(mention ResolvedMention, pending *model.CommentDelivery, refused *ResolvedMention) *ResolvedMention {
	switch {
	case refused == nil:
		return nil
	case pending == nil || pending.SessionID == nil:
		return refused
	case mention.redirect != nil && mention.SessionID != nil && *mention.SessionID == *pending.SessionID:
		return &mention.redirect.listenerAnswer
	default:
		return nil
	}
}

func mentionsDecideRoutes(created model.Event) bool {
	switch payload := created.Payload.(type) {
	case model.CommentEventPayload:
		return payload.MentionsDecideRoutes
	case map[string]any:
		decided, _ := payload["mentions_decide_routes"].(bool)
		return decided
	}
	return false
}

func mentionFrameEvent(created model.Event, stored model.Comment) model.Event {
	body, truncated := model.EventBody(stored.Body)
	switch payload := created.Payload.(type) {
	case model.CommentEventPayload:
		payload.Body, payload.BodyTruncated, payload.EditedAt = body, truncated, stored.EditedAt
		created.Payload = payload
	case map[string]any:
		copied := maps.Clone(payload)
		copied["body"], copied["edited_at"] = body, stored.EditedAt
		delete(copied, "body_truncated")
		if truncated {
			copied["body_truncated"] = true
		}
		created.Payload = copied
	}
	return created
}

func (s *server) loadCommentCreatedEvent(ctx context.Context, q queryer, comment model.Comment) (model.Event, error) {
	ownerColumn, ownerID := commentEventOwner(comment)
	var event model.Event
	var actor, payload []byte
	if err := q.QueryRow(ctx, eventSelect+`
		where e.`+ownerColumn+` = $1 and e.type = 'comment.created' and e.payload ->> 'id' = $2
		order by e.seq desc
		limit 1
	`, ownerID, comment.ID).Scan(
		&event.ID, &event.IssueKey, &event.ArtifactID, &event.Project, &event.Seq, &event.Type,
		&actor, &event.Notify, &event.CreatedAt, &payload,
	); err != nil {
		return model.Event{}, err
	}
	if err := json.Unmarshal(actor, &event.Actor); err != nil {
		return model.Event{}, fmt.Errorf("decode comment-created event actor: %w", err)
	}
	if err := json.Unmarshal(payload, &event.Payload); err != nil {
		return model.Event{}, fmt.Errorf("decode comment-created event payload: %w", err)
	}
	return event, nil
}

func commentEventOwner(comment model.Comment) (column, id string) {
	switch {
	case comment.IssueKey != nil:
		return "issue_key", *comment.IssueKey
	case comment.ArtifactID != nil:
		return "artifact_id", *comment.ArtifactID
	}
	return "issue_key", ""
}

func scanCommentDelivery(row pgx.Row, extra ...any) (model.CommentDelivery, error) {
	var attempt model.CommentDelivery
	fields := []any{
		&attempt.CommentID, &attempt.Target, &attempt.Attempt, &attempt.Delivery, &attempt.SessionID,
		&attempt.EnvelopeID, &attempt.Duplicate, &attempt.State, &attempt.Error, &attempt.ResolveError,
		&attempt.ReplyID, &attempt.CreatedAt,
	}
	if err := row.Scan(append(fields, extra...)...); err != nil {
		return model.CommentDelivery{}, err
	}
	return attempt, nil
}

type createCommentDeliveryInput struct {
	Actor    *model.Actor `json:"actor"`
	Target   *string      `json:"target"`
	Delivery string       `json:"delivery" required:"true"`
}

func (s *server) createCommentDelivery(w http.ResponseWriter, r *http.Request) {
	actor, human, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	var input createCommentDeliveryInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !human {
		if actor, err = bearerSessionActor(r, actor, input.Actor); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	s.retryCommentMention(w, r, actor, input)
}

func (s *server) retryCommentMention(w http.ResponseWriter, r *http.Request, actor model.Actor, input createCommentDeliveryInput) {
	if !validDelivery(input.Delivery) {
		writeError(w, r, apicode.MentionInput, "delivery must be one of btw, aside, steer")
		return
	}
	comment, err := s.loadComment(r.Context(), s.deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		writeError(w, r, apicode.CommentNotFound, "comment not found")
		return
	}
	if comment.DeletedAt != nil {
		s.writeHandlerError(w, r, deletedPostError(refs.ItemComment))
		return
	}
	rows, err := s.deps.Store.Pool.Query(r.Context(), `
		select target from comment_mentions where comment_id = $1 order by target
	`, comment.ID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	targets := []string{}
	for rows.Next() {
		var target string
		if err := rows.Scan(&target); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		targets = append(targets, target)
	}
	if err := rows.Err(); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	rows.Close()
	if len(targets) == 0 {
		writeError(w, r, apicode.CommentNotFound, "comment has no mentions")
		return
	}
	target := ""
	if input.Target == nil {
		if len(targets) != 1 {
			writeError(w, r, apicode.MentionInput, "target is required when a comment has multiple mentions")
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
			writeError(w, r, apicode.MentionInput, "target must name one of the comment mentions")
			return
		}
	}
	created, err := s.loadCommentCreatedEvent(r.Context(), s.deps.Store.Pool, comment)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	resolved := ResolvedMention{Target: target, Delivery: input.Delivery}
	attempt, held, err := s.deliverResolvedCommentMention(
		context.WithoutCancel(r.Context()), comment, created, resolved, actor, attemptClaim{}, s.newTakeoverRetry(),
	)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if held != nil {
		s.mentions.enqueue(context.WithoutCancel(r.Context()), held.send(created, actor, s.newTakeoverRetry(), s.mentions.sendClock().Now()))
	}
	WriteJSON(w, http.StatusCreated, attempt)
}

type commentReplyInput struct {
	Actor        *model.Actor `json:"actor"`
	Target       *string      `json:"target"`
	Attempt      int          `json:"attempt" required:"true"`
	Body         *string      `json:"body"`
	Error        *string      `json:"error"`
	ReplyToBlock *string      `json:"reply_to_block"`
	Quote        *string      `json:"quote"`
	Occurrence   *int         `json:"occurrence"`
}

type commentReplyPlan struct {
	replyRowPlan
	thread commentThreadTarget
	stored commentStoreWrite
}

func (s *server) planCommentReply(
	ctx context.Context, tx pgx.Tx, who model.Actor, comment model.Comment, body string, replyToBlock, quote *string, occurrence *int,
) (commentReplyPlan, error) {
	var plan commentReplyPlan
	var err error
	owner := ownerOf(comment.IssueKey, comment.ArtifactID)
	if plan.thread, err = s.threadHeadOf(ctx, tx, owner, comment); err != nil {
		plan.refusal, err = deferredRefusal(err)
		return plan, err
	}
	if replyToBlock != nil {
		repair, block, err := s.planReplyBlock(ctx, tx, who, refs.ItemComment, comment.ID, *replyToBlock, "reply_to_block", apicode.InvalidComment, quote, occurrence)
		if err != nil {
			plan.refusal, err = deferredRefusal(err)
			return plan, err
		}
		plan.parentIndex, plan.thread.ReplyBlock = repair, block
		issueKey, project, slug, err := s.ownerAddress(ctx, tx, owner)
		if err != nil {
			return plan, err
		}
		plan.replyBlock = block.replyBlock(issueKey, project, slug)
	}
	if err := tx.QueryRow(ctx, `select gen_random_uuid()::text, clock_timestamp()`).Scan(&plan.id, &plan.createdAt); err != nil {
		return plan, err
	}
	replyProject, replyParties, err := graphstore.ScopeOf(ctx, tx, comment.IssueKey, comment.ArtifactID)
	if err != nil {
		return plan, err
	}
	if plan.stored, err = commentStored(ctx, tx, plan.id, who, plan.createdAt, graphstore.VisibilityProject, nil, comment.ArtifactID, replyProject, replyParties); err != nil {
		return plan, err
	}
	plan.changes, plan.write, err = s.planPendingItem(ctx, tx, who, refs.ItemComment, plan.id, body, refs.PendingSource{
		IssueKey: comment.IssueKey, ArtifactID: comment.ArtifactID, ReplyTo: plan.thread.ReplyTo, AskID: plan.thread.AskID,
	}, plan.createdAt, true, nil)
	return plan, err
}

func (s *server) replyComment(w http.ResponseWriter, r *http.Request) {
	if strings.TrimSpace(r.Header.Get("Authorization")) == "" {
		writeError(w, r, apicode.ReplyForbidden, "reply requires an agent bearer token")
		return
	}
	var input commentReplyInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.answerCommentDelivery(w, r, input)
}

func (s *server) answerCommentDelivery(w http.ResponseWriter, r *http.Request, input commentReplyInput) {
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	if actor.Kind != "session" || input.Attempt < 1 || (input.Body == nil) == (input.Error == nil) {
		writeError(w, r, apicode.ReplyForbidden, "reply requires one body or error for a delivery attempt")
		return
	}
	if input.Body != nil {
		body := pmdoc.LineFeeds(*input.Body)
		input.Body = &body
		if strings.TrimSpace(*input.Body) == "" {
			writeError(w, r, apicode.MentionInput, "comment body is required")
			return
		}
		if err := blockBoundError(itemblocks.Check("body", *input.Body)); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	input.Error = lineFeedsOf(input.Error)
	if input.ReplyToBlock != nil && input.Body == nil {
		writeError(w, r, apicode.InvalidComment, "reply_to_block names the block a reply's body answers; an error report has none")
		return
	}
	if err := replyQuoteRefusal(apicode.InvalidComment, "reply_to_block", input.ReplyToBlock, input.Quote, input.Occurrence); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var roleReply roleHolderReply
	var err error
	if fitsIntegerColumn(input.Attempt) {
		roleReply, err = s.roleHolderReplyOf(r, actor, r.PathValue("id"), `
		select m.target, d.session_id
		from comment_mentions m
		left join comment_deliveries d on d.comment_id = m.comment_id and d.target = m.target and d.attempt = $3
		where m.comment_id = $1 and m.target = coalesce($2, m.target)
		order by m.target
		limit 1
	`, input.Target, input.Attempt)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}

	kept, err := s.keptMentionReplier(r.Context(), r.PathValue("id"), input.Attempt, input.Target)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	comment, err := s.lockedCommentAllowingClosed(r.Context(), tx, r.PathValue("id"))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, r, apicode.CommentNotFound, "comment not found")
			return
		}
		s.writeHandlerError(w, r, err)
		return
	}
	if comment.DeletedAt != nil {
		s.writeHandlerError(w, r, deletedPostError(refs.ItemComment))
		return
	}
	var plan commentReplyPlan
	if input.Body != nil {
		if plan, err = s.planCommentReply(r.Context(), tx, actor, comment, *input.Body, input.ReplyToBlock, input.Quote, input.Occurrence); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	rows, err := tx.Query(r.Context(), `
		select target from comment_mentions where comment_id = $1 order by target
	`, comment.ID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	targets := []string{}
	for rows.Next() {
		var target string
		if err := rows.Scan(&target); err != nil {
			rows.Close()
			s.writeHandlerError(w, r, err)
			return
		}
		targets = append(targets, target)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		s.writeHandlerError(w, r, err)
		return
	}
	rows.Close()
	target := ""
	if input.Target == nil {
		if len(targets) != 1 {
			writeError(w, r, apicode.MentionInput, "target is required when a comment has multiple mentions")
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
			writeError(w, r, apicode.MentionInput, "target must name one of the comment mentions")
			return
		}
	}

	if !fitsIntegerColumn(input.Attempt) {
		writeError(w, r, apicode.CommentNotFound, "comment delivery not found")
		return
	}
	attempt, err := scanCommentDelivery(tx.QueryRow(r.Context(), `
		select `+inboxsql.CommentDeliveryColumns+`
		from comment_deliveries where comment_id = $1 and target = $2 and attempt = $3 for update
	`, comment.ID, target, input.Attempt))
	if err != nil {
		writeError(w, r, apicode.CommentNotFound, "comment delivery not found")
		return
	}
	if kept.takes(attempt.Target, deref(attempt.SessionID), attempt.State, actor.ID) {
		pinned, err := scanCommentDelivery(tx.QueryRow(r.Context(), `
			update comment_deliveries set session_id = $4
			where comment_id = $1 and target = $2 and attempt = $3 and session_id is null and state = 'queued'
			returning `+inboxsql.CommentDeliveryColumns,
			comment.ID, attempt.Target, input.Attempt, actor.ID,
		))
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			s.writeHandlerError(w, r, err)
			return
		}
		if err == nil {
			attempt = pinned
		}
	}
	if (attempt.SessionID == nil || *attempt.SessionID != actor.ID) && !roleReply.allows(attempt.Target) {
		writeError(w, r, apicode.ReplyForbidden, replyForbiddenSession)
		return
	}
	if attempt.ReplyID != nil {
		reply, err := s.loadComment(r.Context(), tx, *attempt.ReplyID)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if err := hydrateCommentReplyBlocks(r.Context(), tx, actor, &reply); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if err := tx.Commit(r.Context()); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, reply)
		return
	}
	if attempt.State == "failed" && input.Error != nil {
		if err := tx.Commit(r.Context()); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, attempt)
		return
	}
	if input.Error != nil {
		updated, err := scanCommentDelivery(tx.QueryRow(r.Context(), `
			update comment_deliveries
			set state = 'failed', error = $4
			where comment_id = $1 and target = $2 and attempt = $3
			returning `+inboxsql.CommentDeliveryColumns,
			comment.ID, attempt.Target, input.Attempt, *input.Error,
		))
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		attempt = updated
		event, err := s.appendEvent(r.Context(), tx, commentDeliveryReceipt(comment, actor, attempt))
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if err := tx.Commit(r.Context()); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		s.publish(r.Context(), event)
		WriteJSON(w, http.StatusOK, attempt)
		return
	}
	author, err := json.Marshal(actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if plan.refusal != nil {
		s.writeHandlerError(w, r, plan.refusal)
		return
	}
	var follow asks.PlannedFollow
	if plan.thread.AskID != nil {
		var err error
		if follow, err = asks.PlanFollowAuthor(r.Context(), tx, *plan.thread.AskID, actor, plan.createdAt); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	if err := plan.parentIndex.Write(r.Context(), tx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	turn := plan.thread.replyTurn(actor, nil)
	var reply model.Comment
	nodeKind, nodeAddress := plan.stored.rowNode()
	quote, occurrence := replyQuote(plan.replyBlock)
	if err := store.RunWrite(r.Context(), tx, func(b *store.WriteBatch) error {
		if !plan.stored.unprojected {
			graphstore.QueueNodes(b, plan.stored.written)
		}
		b.Queue("", `
			insert into comments (id, issue_key, artifact_id, author, body, reply_to, ask_id, turn, replies_to_block,
			                      replies_to_quote, replies_to_occurrence, answers, node_kind, node_address, created_at)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
			returning `+inboxsql.CommentColumns+`
		`, plan.id, comment.IssueKey, comment.ArtifactID, author, *input.Body, plan.thread.ReplyTo, plan.thread.AskID, turn,
			plan.thread.ReplyBlock.nodeID(), quote, occurrence, plan.thread.Answers, nodeKind, nodeAddress, plan.createdAt).QueryRow(func(row pgx.Row) error {
			var err error
			reply, err = scanComment(row)
			return err
		})
		return nil
	}); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reply.ReplyBlock = plan.replyBlock
	waitingOn := plan.thread.waitingOnAfter(turn)
	if err := store.RunWrite(r.Context(), tx, plan.write); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if _, err := tx.Exec(r.Context(), `
		update comment_deliveries set reply_id = $4, state = 'sent', error = null
		where comment_id = $1 and target = $2 and attempt = $3
	`, comment.ID, attempt.Target, input.Attempt, reply.ID); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	artifactName, err := s.commentArtifactName(r.Context(), tx, reply)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	payload, err := s.commentEventPayload(
		r.Context(), tx, &reply, artifactName, plan.thread.eventThread(waitingOn), plan.changes,
	)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	payload.ThreadLogins, err = commentThreadLogins(r.Context(), tx, reply)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	event, err := s.appendEvent(r.Context(), tx, ownerOf(reply.IssueKey, reply.ArtifactID).event(
		"comment.answered", actor, payload,
	))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answered := answeredDelivery{was: attempt.State, itemKind: graphstore.KindComment, itemID: comment.ID}
	if attempt.SessionID != nil {
		answered.session = *attempt.SessionID
	}
	if err := store.RunWrite(r.Context(), tx, func(b *store.WriteBatch) error {
		refs.QueueStamp(b, graphstore.KindComment, reply.ID)
		if !plan.stored.unprojected {
			graphstore.QueueCaused(b, plan.stored.written, event.ID)
			if err := graphstore.QueueAuthored(b, graphstore.KindComment, reply.ID, actor, reply.CreatedAt, event.ID); err != nil {
				return err
			}
		}
		if plan.thread.AskID != nil {
			if _, err := follow.Queue(b, event.ID); err != nil {
				return err
			}
		}
		return queueAnsweredDelivery(b, answered, actor, event.CreatedAt, event.ID)
	}); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(r.Context(), event)
	s.storeBodyDisplayTrees(r.Context(), reply.ID, reply.Body)
	WriteJSON(w, http.StatusCreated, commentWriteResponse{shapedComment: newShapedComment(reply, wantsDisplayTrees(r)), AskWaitingOn: waitingOn})
}

type answeredDelivery struct {
	session  string
	was      string
	itemKind string
	itemID   string
}

func queueAnsweredDelivery(
	b *store.WriteBatch, answered answeredDelivery, actor model.Actor, at time.Time, event int64,
) error {
	session := strings.TrimSpace(answered.session)
	if session == "" {
		return nil
	}
	if err := graphstore.QueueSessionRecorded(b, session, actor, at, event); err != nil {
		return fmt.Errorf("record the session the answered attempt reached: %w", err)
	}
	if answered.itemID == "" || model.DeliveryTaken(answered.was) || !graphstore.AddressFits(session) {
		return nil
	}
	graphstore.QueueWrite(b, nil, []graphstore.Tuple{{
		FromKind: answered.itemKind, FromID: answered.itemID, Kind: graphstore.TupleDeliveredTo,
		ToKind: graphstore.KindSession, ToID: session,
		At: at, Who: actor, SourceEvent: event, Asserted: true,
	}})
	return nil
}
