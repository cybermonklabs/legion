package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/url"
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
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/listenerwire"
)

type ResolvedMention struct {
	Target       string
	Delivery     string
	SessionID    *string
	ResolveError string

	title            string
	attemptSessionID string
	redirect         *handoffRedirect[ResolvedMention]
	unheldRole       string
}

func (s *server) resolveMentionTarget(ctx context.Context, target, delivery string) ResolvedMention {
	route, err := model.ParseRoute(target)
	if err != nil {
		return ResolvedMention{Target: target, Delivery: delivery, ResolveError: err.Error()}
	}
	return resolvedMention(target, delivery, s.resolveDeliveryTarget(ctx, route, delivery))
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
	envelopeID   *string
	heldEventID  string
	keptSequence uint64
	duplicate    bool
	queued       bool
	kept         bool
	unknown      bool
	failure      string
	refused      *ResolvedMention
	reached      string
	roleNotKept  bool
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
	directSend     *listenerwire.DirectSend
}

type filteredDelivery struct{ resolvedDelivery }

func (s *server) prepareDeliveryAudience(ctx context.Context, d resolvedDelivery) (filteredDelivery, sendOutcome) {
	target := d.target
	if target.ResolveError != "" {
		return filteredDelivery{}, sendOutcome{failure: target.ResolveError}
	}
	session := ""
	if routeRole(d.route) == "" && target.redirect == nil {
		session = deref(target.SessionID)
	}
	frame, err := s.sessionAudienceFrame(ctx, d.frame, session)
	if err != nil {
		slog.Error("dispatch: filter session delivery audience", "error", err)
		return filteredDelivery{}, sendOutcome{failure: "could not read the receiving session's audience"}
	}
	d.frame = frame
	return filteredDelivery{d}, sendOutcome{}
}

func (s *server) sendResolvedDelivery(ctx context.Context, d filteredDelivery) sendOutcome {
	target := d.target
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
	input.DirectSend = d.directSend
	send, err := s.deps.Envoy.Send(ctx, input)
	if target.redirect != nil && errors.Is(err, dispatchenvoy.ErrNotFound) {
		return refusedWith(&target.redirect.listenerAnswer)
	}
	if err != nil {
		return sendOutcome{
			failure: listenerFailureText(err), unknown: sendResultUnknown(err),
			roleNotKept: errors.Is(err, dispatchenvoy.ErrRoleNotKept),
		}
	}
	queued := send.State == dispatchenvoy.SendStateStopped
	if target.redirect != nil && queued {
		return refusedWith(&target.redirect.listenerAnswer)
	}
	if send.Duplicate {
		return sendOutcome{duplicate: true, queued: queued, heldEventID: send.EnvelopeID}
	}
	return sendOutcome{
		envelopeID: &send.EnvelopeID, heldEventID: send.EnvelopeID, keptSequence: send.KeptSequence, queued: queued, kept: send.Kept,
	}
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

func sendResultUnknown(err error) bool {
	if errors.Is(err, dispatchenvoy.ErrReceiptTimeout) || errors.Is(err, dispatchenvoy.ErrStoreUnconfirmed) {
		return true
	}
	var transport *url.Error
	var connection *net.OpError
	return errors.As(err, &transport) && !(errors.As(err, &connection) && connection.Op == "dial")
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

func (s *server) publishForRole(ctx context.Context, d filteredDelivery) sendOutcome {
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
		return sendOutcome{failure: listenerFailureText(err), unknown: sendResultUnknown(err)}
	}
	return sendOutcome{
		envelopeID: &published.EnvelopeID, heldEventID: published.EnvelopeID, keptSequence: published.KeptSequence,
		queued: published.Kept, reached: published.Session,
	}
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
	schema      sendSchema
	form        string
	mentionMode string
	attemptClaim
	pending *model.CommentDelivery
}

func openCommentDeliveryAttempt(
	ctx context.Context, tx pgx.Tx, comment model.Comment, target ResolvedMention, active bool, requester []byte,
) (attemptClaim, error) {
	var claim attemptClaim
	if active {
		if err := tx.QueryRow(ctx, `
			insert into comment_deliveries (comment_id, target, attempt, post_attempt, delivery, state, claimed_at, requested_by)
			select $1, $2, p.comment_attempt, p.post_attempt, $3, 'pending', now(), $4
			from public.reserve_post_attempt($1, $2) p
			returning attempt, claimed_at
		`, comment.ID, target.Target, target.Delivery, requester).Scan(&claim.attempt, &claim.claimedAt); err != nil {
			return attemptClaim{}, err
		}
		return claim, nil
	}
	if err := tx.QueryRow(ctx, `
		insert into comment_deliveries (comment_id, target, attempt, delivery, state, claimed_at, requested_by)
		values (
			$1, $2,
			(select coalesce(max(attempt), 0) + 1 from comment_deliveries where comment_id = $1 and target = $2),
			$3, 'pending', now(), $4
		)
		returning attempt, claimed_at
	`, comment.ID, target.Target, target.Delivery, requester).Scan(&claim.attempt, &claim.claimedAt); err != nil {
		return attemptClaim{}, err
	}
	return claim, nil
}

func (s *server) claimCommentDeliveryAttempt(
	ctx context.Context, comment model.Comment, target ResolvedMention, actor model.Actor,
	retry func(context.Context, pgx.Tx, claimedCommentDelivery) error,
) (claimedCommentDelivery, error) {
	requester, err := json.Marshal(actor)
	if err != nil {
		return claimedCommentDelivery{}, err
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return claimedCommentDelivery{}, err
	}
	defer tx.Rollback(ctx)
	stored, err := s.lockedCommentAllowingClosed(ctx, tx, comment.ID)
	if err != nil {
		return claimedCommentDelivery{}, err
	}
	active, schema, err := s.enterAttemptWrite(ctx, tx, stored.ID)
	if err != nil {
		return claimedCommentDelivery{}, err
	}
	if stored.DeletedAt != nil {
		return claimedCommentDelivery{}, deletedPostError(refs.ItemComment)
	}
	claimed := claimedCommentDelivery{comment: stored, schema: schema}
	if claimed.form, err = schema.form(ctx, tx, stored.ID); err != nil {
		return claimedCommentDelivery{}, err
	}
	if err := tx.QueryRow(ctx, `
		select delivery from comment_mentions where comment_id = $1 and target = $2 for update
	`, stored.ID, target.Target).Scan(&claimed.mentionMode); err != nil {
		return claimedCommentDelivery{}, err
	}
	var takeable bool
	pending, err := scanCommentDelivery(tx.QueryRow(ctx, `
		select `+inboxsql.CommentDeliveryColumns+`, `+model.DeliveryClaimFreeSQL+`
		from comment_deliveries d
		where d.comment_id = $1 and d.target = $2 and d.state = 'pending' and not `+model.CommentAttemptLeftSQL(schema.witness, "d")+`
		order by d.attempt
		limit 1
		for update
	`, stored.ID, target.Target), &takeable)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return claimedCommentDelivery{}, err
	}
	lapsed := err == nil && takeable
	replaces := lapsed && claimed.form != "" && pending.SessionID != nil && pending.Delivery != target.Delivery
	var superseded *model.Event
	if lapsed && !replaces {
		if err := claimed.take(ctx, tx, &pending, target.Delivery, requester); err != nil {
			return claimedCommentDelivery{}, err
		}
	} else {
		var session *string
		if replaces {
			receipt, err := s.replaceCommentAttempt(ctx, tx, claimed, pending, actor)
			if err != nil {
				return claimedCommentDelivery{}, err
			}
			superseded, session = &receipt, pending.SessionID
		}
		if claimed.attemptClaim, err = openCommentDeliveryAttempt(ctx, tx, stored, target, active, requester); err != nil {
			return claimedCommentDelivery{}, err
		}
		if err := markPersonRetry(ctx, tx, stored.ID, commentAddress{target.Target, claimed.attempt}, false, session); err != nil {
			return claimedCommentDelivery{}, err
		}
	}
	if err := retry(ctx, tx, claimed); err != nil {
		return claimedCommentDelivery{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return claimedCommentDelivery{}, err
	}
	if superseded != nil {
		s.publish(ctx, *superseded)
	}
	return claimed, nil
}

func (claimed *claimedCommentDelivery) take(
	ctx context.Context, tx pgx.Tx, pending *model.CommentDelivery, mode string, requester []byte,
) error {
	takenOver := claimed.form != "" && pending.Delivery != mode
	if takenOver {
		pending.Delivery = mode
	}
	if err := tx.QueryRow(ctx, `
		update comment_deliveries set claimed_at = now(), requested_by = $4, delivery = $5
		where comment_id = $1 and target = $2 and attempt = $3
		returning claimed_at
	`, pending.CommentID, pending.Target, pending.Attempt, requester, pending.Delivery).Scan(&claimed.claimedAt); err != nil {
		return err
	}
	claimed.attempt = pending.Attempt
	claimed.pending = pending
	address := commentAddress{pending.Target, pending.Attempt}
	if err := markPersonRetry(ctx, tx, pending.CommentID, address, takenOver, nil); err != nil {
		return err
	}
	if claimed.form == "" {
		return nil
	}
	return retargetIntents(ctx, tx, claimed.schema, pending.CommentID, address, pending.Delivery,
		claimed.idempotencyKey(pending.Target, pending.Delivery))
}

func (claimed claimedCommentDelivery) idempotencyKey(target, mode string) string {
	return model.PostSendKey(claimed.comment.ID, target, mode, claimed.mentionMode, claimed.form)
}

func (s *server) replaceCommentAttempt(
	ctx context.Context, tx pgx.Tx, claimed claimedCommentDelivery, replaced model.CommentDelivery, actor model.Actor,
) (model.Event, error) {
	replaced.State, replaced.Error = deliveryOutcome(supersededByModeChangeText, false)
	if _, err := tx.Exec(ctx, `
		update comment_deliveries set state = $4, error = $5, claimed_at = now()
		where comment_id = $1 and target = $2 and attempt = $3
	`, replaced.CommentID, replaced.Target, replaced.Attempt, replaced.State, replaced.Error); err != nil {
		return model.Event{}, err
	}
	if _, err := tx.Exec(ctx, failNamedIntentsSQL+`comment_deliveries d
		where i.state = 'pending' and d.comment_id = $2 and d.target = $3 and d.attempt = $4
		  and `+model.IntentNamesCommentAttemptSQL(claimed.schema.witness, "i", "d"),
		replaced.Error, replaced.CommentID, replaced.Target, replaced.Attempt); err != nil {
		return model.Event{}, err
	}
	return s.appendEvent(ctx, tx, commentDeliveryReceipt(claimed.comment, actor, replaced))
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

const mentionSupersededError = "not sent: a later attempt of this mention superseded it"

func (s *server) supersedeCommentDelivery(
	ctx context.Context, comment model.Comment, bound model.CommentDelivery, actor model.Actor, claim attemptClaim,
) (model.CommentDelivery, error) {
	failed := bound
	failed.State, failed.Error = deliveryOutcome(mentionSupersededError, false)
	return settleDeliveryAttempt(ctx, s, failed,
		func(ctx context.Context, tx pgx.Tx) (model.CommentDelivery, error) {
			_, schema, err := s.enterAttemptWrite(ctx, tx)
			if err != nil {
				return model.CommentDelivery{}, err
			}
			return scanCommentDelivery(tx.QueryRow(ctx, `
				update comment_deliveries set state = 'failed', error = $5, claimed_at = null
				where comment_id = $1 and target = $2 and attempt = $3 and state = 'pending'
				  and (`+model.DeliveryClaimFreeSQL+` or `+model.DeliveryClaimSinceSQL("$4")+`)
				  and `+model.MentionAttemptDeliveredLaterSQL("comment_deliveries")+` and not `+model.CommentAttemptLeftSQL(schema.witness, "comment_deliveries")+`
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
		resolved := s.resolveMentionTarget(ctx, target.Target, target.Delivery)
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
		recheck := s.resolveMentionTarget(ctx, "session:"+*pending.SessionID, pending.Delivery)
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

func (s *server) commentFrameEvent(ctx context.Context, q queryer, comment model.Comment) (model.Event, error) {
	created, err := s.loadCommentCreatedEvent(ctx, q, comment)
	if !errors.Is(err, pgx.ErrNoRows) {
		return created, err
	}
	mentions, err := s.loadCommentMentions(ctx, q, []string{comment.ID})
	if err != nil {
		return model.Event{}, fmt.Errorf("load the mentions of comment %s: %w", comment.ID, err)
	}
	comment.Mentions = mentions[comment.ID]
	artifactName, err := s.commentArtifactName(ctx, q, comment)
	if err != nil {
		return model.Event{}, fmt.Errorf("load the document comment %s is anchored in: %w", comment.ID, err)
	}
	owner := ownerOf(comment.IssueKey, comment.ArtifactID)
	thread := commentThreadTarget{ReplyTo: comment.ReplyTo}
	var waitingOn string
	var sessions []string
	if comment.AskID != nil {
		if thread, err = s.describeAsk(ctx, q, owner, comment.AskID); err != nil {
			return model.Event{}, fmt.Errorf("load the ask comment %s is in the thread of: %w", comment.ID, err)
		}
		followers, err := asks.Followers(ctx, q, *comment.AskID)
		if err != nil {
			return model.Event{}, err
		}
		sessions = askSessions(followers, thread.AskAuthorSession, comment.Author)
		if thread.AskMoved || comment.Turn != nil {
			waitingOn = thread.waitingOnAfter(comment.Turn)
		}
	}
	payload, err := s.commentEventPayload(ctx, q, &comment, artifactName, thread.eventThread(waitingOn), model.ReferenceChanges{})
	if err != nil {
		return model.Event{}, err
	}
	payload.AskSessions = sessions
	event := owner.event("comment.created", comment.Author, payload)
	event.CreatedAt = comment.CreatedAt
	if event.Project, _, err = graphstore.ScopeOf(ctx, q, comment.IssueKey, comment.ArtifactID); err != nil {
		return model.Event{}, err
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

func loadCommentDelivery(ctx context.Context, q queryer, commentID, target string, attemptNumber int) (model.CommentDelivery, error) {
	return scanCommentDelivery(q.QueryRow(ctx, `
		select `+inboxsql.CommentDeliveryColumns+`
		from comment_deliveries
		where comment_id = $1 and target = $2 and attempt = $3
	`, commentID, target, attemptNumber))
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
	mention := ResolvedMention{Target: target, Delivery: input.Delivery}
	var attempt model.CommentDelivery
	var committed retriedIntent
	if _, err := s.claimCommentDeliveryAttempt(r.Context(), comment, mention, actor,
		func(ctx context.Context, tx pgx.Tx, claimed claimedCommentDelivery) error {
			var err error
			attempt, committed, err = s.commitMentionRetryIntent(ctx, tx, target, claimed)
			return err
		},
	); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.awaitRelayOutcome(r.Context(), committed.write, intentsOfRetry(committed), func(ctx context.Context) (bool, error) {
		settled, err := loadCommentDelivery(ctx, s.deps.Store.Pool, comment.ID, target, attempt.Attempt)
		if err != nil {
			return false, err
		}
		attempt = settled
		return settled.State != model.DeliveryStatePending, nil
	})
	WriteJSON(w, http.StatusCreated, attempt)
}

func intentsOfRetry(committed retriedIntent) []string {
	if committed.intentID == "" {
		return nil
	}
	return []string{committed.intentID}
}

func (s *server) commitMentionRetryIntent(
	ctx context.Context, tx pgx.Tx, target string, claimed claimedCommentDelivery,
) (model.CommentDelivery, retriedIntent, error) {
	attempt := claimed.pending
	if attempt == nil {
		opened, err := loadCommentDelivery(ctx, tx, claimed.comment.ID, target, claimed.attempt)
		if err != nil {
			return model.CommentDelivery{}, retriedIntent{}, err
		}
		attempt = &opened
	}
	eventID, eventSeq, err := firstTargetEvent(ctx, tx, claimed.schema, claimed.comment.ID, target)
	if err != nil {
		return model.CommentDelivery{}, retriedIntent{}, err
	}
	if eventID == nil {
		created, err := s.loadCommentCreatedEvent(ctx, tx, claimed.comment)
		switch {
		case err == nil:
			eventID, eventSeq = &created.ID, int64(created.Seq)
		case !errors.Is(err, pgx.ErrNoRows):
			return model.CommentDelivery{}, retriedIntent{}, err
		}
	}
	committed, err := s.commitRetryIntent(ctx, tx, deliveryIntentInsert{
		postKind:   model.IntentPostComment,
		postID:     claimed.comment.ID,
		target:     target,
		attempt:    attempt.Attempt,
		eventOwner: commentEventOwnerKey(claimed.comment),
		addressee:  intentAddressee(target),
		reason:     model.IntentReasonMention,
		delivery:   attempt.Delivery,
		dedupeID:   claimed.idempotencyKey(target, attempt.Delivery),
	}, eventID, eventSeq, claimed.claimedAt)
	if err != nil {
		return model.CommentDelivery{}, retriedIntent{}, err
	}
	return *attempt, committed, nil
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
	stored, err := s.readSendSchema(r.Context(), s.deps.Store.Pool)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var roleReply roleHolderReply
	if fitsIntegerColumn(input.Attempt) {
		roleReply, err = s.roleHolderReplyOf(r, actor, r.PathValue("id"), `
		select m.target, `+stored.answeringSession("d.session_id", "d.comment_id", "d.target")+`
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
	_, schema, err := s.enterAttemptWrite(r.Context(), tx)
	if err != nil {
		s.writeHandlerError(w, r, err)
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
	form, err := schema.form(r.Context(), tx, comment.ID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	intentNamesActor := false
	if attempt.SessionID == nil && attempt.State == model.DeliveryStatePending && attempt.Target == "session:"+actor.ID {
		if err := tx.QueryRow(r.Context(), `
			select exists (
				select 1 from comment_deliveries d join delivery_intents i on `+model.IntentNamesCommentAttemptSQL(schema.witness, "i", "d")+`
				where d.comment_id = $1 and d.target = $2 and d.attempt = $3 and i.addressee = $4
			)
		`, comment.ID, attempt.Target, input.Attempt, actor.ID).Scan(&intentNamesActor); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	answering := answeringSessionOf(form, attempt.Target, deref(attempt.SessionID))
	if !attemptIsFor(answering, actor.ID) && !intentNamesActor && !roleReply.allows(attempt.Target) {
		writeError(w, r, apicode.ReplyForbidden, replyForbiddenSession)
		return
	}
	if intentNamesActor || (attempt.SessionID == nil && answering != "") {
		pinned, err := scanCommentDelivery(tx.QueryRow(r.Context(), `
			update comment_deliveries set session_id = $4
			where comment_id = $1 and target = $2 and attempt = $3
			returning `+inboxsql.CommentDeliveryColumns,
			comment.ID, attempt.Target, input.Attempt, actor.ID,
		))
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		attempt = pinned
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
		if err := recordErrorSession(r.Context(), tx, comment.ID, commentAddress{attempt.Target, input.Attempt}, &actor.ID); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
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
			set state = 'failed', error = $4, error_session_id = $5
			where comment_id = $1 and target = $2 and attempt = $3
			returning `+inboxsql.CommentDeliveryColumns,
			comment.ID, attempt.Target, input.Attempt, *input.Error, actor.ID,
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
		update comment_deliveries set reply_id = $4, state = 'sent', error = null, error_session_id = null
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
