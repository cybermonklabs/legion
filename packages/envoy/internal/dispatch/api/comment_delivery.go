package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	envelopeID  *string
	duplicate   bool
	queued      bool
	kept        bool
	failure     string
	refused     *ResolvedMention
	reached     string
	roleNotKept bool
	destination string
}

func (outcome sendOutcome) observeDelivered(fence model.Fence) {
	if outcome.destination != "" {
		fence.Delivered(outcome.destination)
	}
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

type preparedDelivery struct{ resolvedDelivery }

func (s *server) prepareDeliveryAudience(ctx context.Context, d resolvedDelivery) (preparedDelivery, sendOutcome) {
	target := d.target
	if target.ResolveError != "" {
		return preparedDelivery{}, sendOutcome{failure: target.ResolveError}
	}
	session := ""
	if routeRole(d.route) == "" && target.redirect == nil {
		session = deref(target.SessionID)
	}
	frame, err := s.sessionAudienceFrame(ctx, d.frame, session)
	if err != nil {
		slog.Error("dispatch: filter session delivery audience", "error", err)
		return preparedDelivery{}, sendOutcome{failure: "could not read the receiving session's audience"}
	}
	d.frame = frame
	return preparedDelivery{d}, sendOutcome{}
}

func (s *server) sendResolvedDelivery(ctx context.Context, d preparedDelivery) sendOutcome {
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
		return sendOutcome{failure: listenerFailureText(err), roleNotKept: errors.Is(err, dispatchenvoy.ErrRoleNotKept)}
	}
	queued := send.State == dispatchenvoy.SendStateStopped
	destination := "session"
	if send.Kept {
		destination = "role_kept"
	} else if routeRole(d.route) != "" {
		destination = "role_forward"
	}
	if target.redirect != nil && queued {
		outcome := refusedWith(&target.redirect.listenerAnswer)
		outcome.destination = destination
		return outcome
	}
	if send.Duplicate {
		return sendOutcome{duplicate: true, queued: queued, destination: destination}
	}
	return sendOutcome{envelopeID: &send.EnvelopeID, queued: queued, kept: send.Kept, destination: destination}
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

func (s *server) publishForRole(ctx context.Context, d preparedDelivery) sendOutcome {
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
	destination := "role_forward"
	if published.Kept {
		destination = "role_kept"
	}
	return sendOutcome{envelopeID: &published.EnvelopeID, queued: published.Kept, reached: published.Session,
		destination: destination}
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
	mentionMode string
	attemptClaim
}

func openCommentDeliveryAttempt(
	ctx context.Context, tx pgx.Tx, comment model.Comment, target ResolvedMention, requester []byte,
) (attemptClaim, error) {
	var claim attemptClaim
	if err := tx.QueryRow(ctx, `
		insert into comment_deliveries (comment_id, target, attempt, delivery, state, claimed_at, requested_by,
		                                queues_unknown_session, connected_only)
		select $1::uuid, $2::text, coalesce(max(attempt), 0) + 1, $3::text, 'pending', now(), $4::jsonb,
		       coalesce(bool_or(queues_unknown_session), false),
		       (select earliest.connected_only from comment_deliveries earliest
		        where earliest.comment_id = $1::uuid and earliest.target = $2::text order by earliest.attempt limit 1)
		from comment_deliveries where comment_id = $1::uuid and target = $2::text
		returning attempt, claimed_at
	`, comment.ID, target.Target, target.Delivery, requester).Scan(&claim.attempt, &claim.claimedAt); err != nil {
		return attemptClaim{}, err
	}
	return claim, nil
}

func lockCommentMention(ctx context.Context, tx pgx.Tx, commentID, target string) error {
	return store.ExecLockWait(ctx, tx, `select 1 from comment_mentions where comment_id = $1 and target = $2 for update`, commentID, target)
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
	if stored.DeletedAt != nil {
		return claimedCommentDelivery{}, deletedPostError(refs.ItemComment)
	}
	claimed := claimedCommentDelivery{comment: stored}
	if comment.AnswerTarget != nil {
		mention := mentionForTarget(target.Target, target.Delivery)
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
	if claimed.attemptClaim, err = openCommentDeliveryAttempt(ctx, tx, stored, target, requester); err != nil {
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
	return ownerOf(comment.IssueKey, comment.ArtifactID).event(
		"comment.delivery",
		actor,
		model.CommentDeliveryEventPayload{
			CommentID: comment.ID, AskID: comment.AskID, Target: attempt.Target,
			Attempt: attempt.Attempt, Delivery: attempt.Delivery, SessionID: attempt.SessionID,
			State: attempt.State, Duplicate: attempt.Duplicate, Error: receiptError(attempt.Error),
			ReplyID: attempt.ReplyID, DirectSessionID: comment.DirectSessionID,
		},
	)
}

// mentionSupersededText is the reason of an attempt of comment that a later attempt delivered in the
// place of. The first send of an attempt can arrive and lose its answer, so only one that nobody
// tried (attemptUntriedSQL) reads "not sent".
func mentionSupersededText(comment model.Comment, untried bool) string {
	what := "mention"
	if comment.IssueKey == nil && comment.ArtifactID == nil {
		what = "post"
	}
	if untried {
		return "not sent: a later attempt of this " + what + " superseded it"
	}
	return "superseded by a later attempt of this " + what + "; it may already have been delivered"
}

// attemptUntriedSQL is true of the comment_deliveries row named row while each intent that names it
// shows no try. A build before the intents left no record of its tries, so it is false of an attempt
// that no intent names.
func attemptUntriedSQL(row string) string {
	return `coalesce((select bool_and(tried.first_tried_at is null and tried.attempt_count = 0)
		from delivery_intents tried where ` + model.IntentAttemptSQL("tried", row) + `), false)`
}

func (s *server) supersedeCommentDelivery(
	ctx context.Context, comment model.Comment, bound model.CommentDelivery, actor model.Actor, claim attemptClaim,
) (model.CommentDelivery, error) {
	return settleDeliveryAttempt(ctx, s, bound,
		func(ctx context.Context, tx pgx.Tx) (model.CommentDelivery, error) {
			return scanCommentDelivery(tx.QueryRow(ctx, `
				update comment_deliveries set state = 'failed', claimed_at = null,
				       session_id = `+failedSessionSQL("comment_deliveries", "comment_deliveries.session_id")+`,
				       error = case when `+attemptUntriedSQL("comment_deliveries")+` then $5 else $6 end
				where comment_id = $1 and target = $2 and attempt = $3 and state = 'pending'
				  and (`+model.DeliveryClaimFreeSQL+` or `+model.DeliveryClaimSinceSQL("$4")+`)
				  and `+model.MentionAttemptDeliveredLaterSQL("comment_deliveries")+`
				returning `+inboxsql.CommentDeliveryColumns,
				comment.ID, bound.Target, claim.attempt, claim.claimedAt,
				mentionSupersededText(comment, true), mentionSupersededText(comment, false),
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
		payload.Body, payload.BodyTruncated, payload.EditedAt, payload.ReplyBlock = body, truncated, stored.EditedAt, stored.ReplyBlock
		created.Payload = payload
	case map[string]any:
		copied := maps.Clone(payload)
		copied["body"], copied["edited_at"], copied["reply_block"] = body, stored.EditedAt, stored.ReplyBlock
		delete(copied, "body_truncated")
		if truncated {
			copied["body_truncated"] = true
		}
		created.Payload = copied
	}
	return created
}

type directPostPayload struct {
	ID              string                  `json:"id"`
	IssueKey        *string                 `json:"issue_key"`
	ArtifactID      *string                 `json:"artifact_id"`
	ArtifactName    string                  `json:"artifact_name"`
	DirectSessionID *string                 `json:"direct_session_id"`
	BroadcastID     *string                 `json:"broadcast_id"`
	Author          model.Actor             `json:"author"`
	Body            string                  `json:"body"`
	BodyTruncated   bool                    `json:"body_truncated,omitempty"`
	ReplyTo         *string                 `json:"reply_to"`
	Answers         *string                 `json:"answers"`
	AskID           *string                 `json:"ask_id"`
	ThreadRootID    string                  `json:"thread_root_id,omitempty"`
	CreatedAt       time.Time               `json:"created_at"`
	EditedAt        *string                 `json:"edited_at"`
	DeletedAt       *time.Time              `json:"deleted_at"`
	DeletedBy       *model.Actor            `json:"deleted_by"`
	Mentions        []model.Mention         `json:"mentions"`
	Deliveries      []model.CommentDelivery `json:"deliveries"`
	ReplyBlock      *model.ReplyBlock       `json:"reply_block"`
}

func directPostDeliveries(deliveries []model.CommentDelivery) []model.CommentDelivery {
	if deliveries == nil {
		return []model.CommentDelivery{}
	}
	return deliveries
}

func directPostPayloadOf(comment model.Comment) directPostPayload {
	body, truncated := model.EventBody(comment.Body)
	payload := directPostPayload{
		ID: comment.ID, IssueKey: comment.IssueKey, ArtifactID: comment.ArtifactID, DirectSessionID: comment.DirectSessionID,
		BroadcastID: comment.BroadcastID, Author: comment.Author, Body: body, BodyTruncated: truncated, ReplyTo: comment.ReplyTo,
		Answers: comment.Answers, AskID: comment.AskID, CreatedAt: comment.CreatedAt, EditedAt: comment.EditedAt,
		DeletedAt: comment.DeletedAt, DeletedBy: comment.DeletedBy, Mentions: comment.Mentions,
		Deliveries: directPostDeliveries(comment.Deliveries), ReplyBlock: comment.ReplyBlock,
	}
	if comment.ReplyTo != nil && comment.AskID == nil {
		payload.ThreadRootID = *comment.ReplyTo
	}
	return payload
}

// directPostFramePayload is a direct post as its session's frame carries it. A plugin that reads no
// direct posts shows the payload as a card, and reply_with is all that tells its agent how to
// answer. The edge listener passes the frame only where its directPostKeys hold the member.
type directPostFramePayload struct {
	directPostPayload
	ReplyWith directPostReplyWith `json:"reply_with"`
}

type directPostReplyWith struct {
	Command string `json:"command"`
}

func directPostFrame(created model.Event, stored model.Comment, deliveries []model.CommentDelivery) (model.Event, error) {
	payload, ok := created.Payload.(directPostPayload)
	if !ok {
		return model.Event{}, fmt.Errorf("the comment.created of direct post %s carries a %T, not a direct post's payload", stored.ID, created.Payload)
	}
	payload.Body, payload.BodyTruncated = model.EventBody(stored.Body)
	payload.EditedAt, payload.DirectSessionID, payload.ReplyBlock = stored.EditedAt, stored.DirectSessionID, stored.ReplyBlock
	payload.Deliveries = directPostDeliveries(deliveries)
	created.Payload = directPostFramePayload{
		directPostPayload: payload,
		ReplyWith:         directPostReplyWith{Command: "dispatch message --in-reply-to " + stored.ID + " --body '…'"},
	}
	return created, nil
}

// loadCommentCreatedEvent reads comment's comment.created event within the comment's owner, so
// the read walks that owner's events by its (issue_key, seq) or (artifact_id, seq) index instead
// of matching the payload id across the whole log. A comment has one comment.created event, and
// every caller asks about a recent comment, so the walk starts from the owner's newest event. A
// comment of no issue and no document, which no owner's events hold, is read by its id
// (loadDirectPostCreatedEvent).
//
// The event names its owner's project as every reader of the log reads it (eventSelect, and the
// outbox's readBatchSQL): the issue's or the document's, the value the append read from the same
// row (events.Broker's lockEventOwner), which no route changes afterwards (project_scope.go). The
// event row cannot hold it, since its project_key names a project's own event alone
// (events_one_owner, migration 0027). Each caller builds a mention's frame from this event (a
// retry, the delivery sweep, a keyed repeat), as the comment's create builds its first one from the
// event it appended, and a frame of a document's comment has no issue: its event's project is all a
// reader of the frame has to tell whose document it is.
func (s *server) loadCommentCreatedEvent(ctx context.Context, q queryer, comment model.Comment) (model.Event, error) {
	if comment.IssueKey == nil && comment.ArtifactID == nil {
		return s.loadDirectPostCreatedEvent(ctx, q, comment.ID)
	}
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

func (s *server) loadDirectPostCreatedEvent(ctx context.Context, q queryer, id string) (model.Event, error) {
	var event model.Event
	var actor, payload []byte
	if err := q.QueryRow(ctx, eventSelect+`
		where e.type = 'comment.created' and e.payload ->> 'id' = $1
		order by e.id
		limit 1
	`, id).Scan(
		&event.ID, &event.IssueKey, &event.ArtifactID, &event.Project, &event.Seq, &event.Type,
		&actor, &event.Notify, &event.CreatedAt, &payload,
	); err != nil {
		return model.Event{}, err
	}
	if err := json.Unmarshal(actor, &event.Actor); err != nil {
		return model.Event{}, fmt.Errorf("decode the direct post's comment.created actor: %w", err)
	}
	var cut directPostPayload
	if err := json.Unmarshal(payload, &cut); err != nil {
		return model.Event{}, fmt.Errorf("decode the direct post's comment.created payload: %w", err)
	}
	event.Payload = cut
	return event, nil
}

// commentFrameEvent is the comment.created that a frame of comment carries. The log holds none for
// an answer, whose event is a comment.answered, nor for a carried post, whose event is a message's,
// so theirs is built from the comment as the create route builds one.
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
	if comment.IssueKey == nil && comment.ArtifactID == nil {
		return model.Event{
			Type: "comment.created", Actor: comment.Author, CreatedAt: comment.CreatedAt, Payload: directPostPayloadOf(comment),
		}, nil
	}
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
		&attempt.ReplyID, &attempt.CreatedAt, &attempt.RequestedBy, &attempt.AcceptedAt, &attempt.AcceptedAs,
		&attempt.WithdrawnAt, &attempt.Urgency, &attempt.ConnectedOnly, &attempt.CommandOutcome,
	}
	if err := row.Scan(append(fields, extra...)...); err != nil {
		return model.CommentDelivery{}, err
	}
	return attempt, nil
}

func loadCommentDelivery(ctx context.Context, q queryer, commentID, target string, attemptNumber int) (model.CommentDelivery, error) {
	attempt, err := scanCommentDelivery(q.QueryRow(ctx, `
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

func (s *server) createCommentDelivery(w http.ResponseWriter, r *http.Request) {
	actor, human, ok := s.admittedCaller(w, r)
	if !ok {
		return
	}
	var input createCommentDeliveryInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !human {
		var err error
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
	if comment.IssueKey == nil && comment.ArtifactID == nil && actor.Kind == "session" && *comment.DirectSessionID != actor.ID {
		writeError(w, r, apicode.ThreadForbidden, "session "+actor.ID+" is not the session of this direct conversation")
		return
	}
	if comment.DeletedAt != nil {
		s.writeHandlerError(w, r, deletedPostError(refs.ItemComment))
		return
	}
	mentions, err := s.loadCommentMentions(r.Context(), s.deps.Store.Pool, []string{comment.ID})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	comment.Mentions = mentions[comment.ID]
	if onMessageRoute(r.Context()) {
		answered := []model.Comment{comment}
		if err := loadAnswerTargets(r.Context(), s.deps.Store.Pool, answered); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		comment = answered[0]
	}
	target, err := retryTargetOf(r, comment, input.Target)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	origin, err := s.loadRetryOrigin(r.Context(), s.deps.Store.Pool, comment, target)
	if err != nil {
		s.writeHandlerError(w, r, err)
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
	answerPost(w, r, http.StatusCreated, attempt)
}

// retryTargetOf is the mention of comment that a Retry naming target opens an attempt of. A message
// route takes no target: its Retry is one at messageMentionOf, and a post with none has nothing to
// retry there.
func retryTargetOf(r *http.Request, comment model.Comment, target *string) (string, error) {
	if onMessageRoute(r.Context()) {
		if target = messageMentionOf(comment); target == nil {
			return "", errorf(apicode.CommentNotFound, "the message names no target")
		}
		return *target, nil
	}
	switch {
	case len(comment.Mentions) == 0:
		return "", errorf(apicode.CommentNotFound, "comment has no mentions")
	case target == nil && len(comment.Mentions) == 1:
		return comment.Mentions[0].Target, nil
	case target == nil:
		return "", errorf(apicode.MentionInput, "target is required when a comment has multiple mentions")
	case !slices.ContainsFunc(comment.Mentions, func(mention model.Mention) bool { return mention.Target == *target }):
		return "", errorf(apicode.MentionInput, "target must name one of the comment mentions")
	}
	return *target, nil
}

func intentsOfRetry(committed retriedIntent) []string {
	if committed.intentID == "" {
		return nil
	}
	return []string{committed.intentID}
}

func (s *server) commitMentionRetryIntent(
	ctx context.Context, tx pgx.Tx, origin retryOrigin, target string, claimed claimedCommentDelivery,
) (model.CommentDelivery, retriedIntent, error) {
	attempt, err := loadCommentDelivery(ctx, tx, claimed.comment.ID, target, claimed.attempt)
	if err != nil {
		return model.CommentDelivery{}, retriedIntent{}, err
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
		dedupeID:   model.CommentMentionIdempotencyKey(claimed.comment.ID, target, claimed.mentionMode, attempt.Attempt),
	}, origin.eventID, origin.eventSeq, claimed.claimedAt)
	if err != nil {
		return model.CommentDelivery{}, retriedIntent{}, err
	}
	return attempt, committed, nil
}

type commentReplyInput struct {
	Actor          *model.Actor                       `json:"actor"`
	Target         *string                            `json:"target"`
	Attempt        int                                `json:"attempt" required:"true"`
	Body           *string                            `json:"body"`
	Error          *string                            `json:"error"`
	CommandOutcome *model.SessionAnswerCommandOutcome `json:"command_outcome,omitempty" enum:"ran,refused,not_sent" description:"Terminal outcome reported by the original session of an accepted direct command Send or Aside. Omit while the command is still running."`
	ReplyToBlock   *string                            `json:"reply_to_block"`
	Quote          *string                            `json:"quote"`
	Occurrence     *int                               `json:"occurrence"`
}

type commentRepliesV2Query struct {
	FollowUp bool `query:"follow_up"`
}

type commentReplyRead struct {
	model.Comment
	Duplicate bool `json:"duplicate,omitempty"`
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
	owner := commentOwner(comment)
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
	if comment.DirectSessionID != nil {
		head := comment
		if comment.ReplyTo != nil {
			if head, err = s.loadComment(ctx, tx, *comment.ReplyTo); err != nil {
				return plan, err
			}
		}
		replyProject, replyParties = graphstore.CommentScope("", "", *comment.DirectSessionID, head.Author)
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
	var input commentReplyInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	followUp, followUpErr := followUpRequested(r)
	s.answerCommentDelivery(w, r, input, followUp, followUpErr)
}

// answeredTargetOf is the mention, of a comment's mentions, whose attempt a reply naming target
// answers. A message route has named the post's messageMention: a post with none has no attempt
// there, and neither has an agent's answer that nobody sent again, whose target is no mention yet.
func answeredTargetOf(r *http.Request, mentions []model.Mention, target *string) (string, error) {
	switch {
	case target == nil && onMessageRoute(r.Context()):
		return "", errorf(apicode.CommentNotFound, "comment delivery not found")
	case onMessageRoute(r.Context()):
		return *target, nil
	case target == nil && len(mentions) == 1:
		return mentions[0].Target, nil
	case target == nil:
		return "", errorf(apicode.MentionInput, "target is required when a comment has multiple mentions")
	case !slices.ContainsFunc(mentions, func(mention model.Mention) bool { return mention.Target == *target }):
		return "", errorf(apicode.MentionInput, "target must name one of the comment mentions")
	}
	return *target, nil
}

func (s *server) answerCommentDelivery(w http.ResponseWriter, r *http.Request, input commentReplyInput, followUp bool, followUpErr error) {
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	if actor.Kind != "session" || input.Attempt < 1 || (input.Body == nil) == (input.Error == nil) {
		writeError(w, r, apicode.ReplyForbidden, "reply requires one body or error for a delivery attempt")
		return
	}
	if input.Body != nil {
		body := lineending.ToLF(*input.Body)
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
	if input.CommandOutcome != nil && !input.CommandOutcome.Terminal() {
		writeError(w, r, apicode.InvalidComment, "command_outcome must be one of ran, refused, not_sent")
		return
	}
	if followUpErr != nil {
		s.writeHandlerError(w, r, followUpErr)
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
			_ = tx.Rollback(r.Context())
			if s.answerDefinitionFrame(w, r, actor, input.Body) {
				return
			}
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
	mentions, err := s.loadCommentMentions(r.Context(), tx, []string{comment.ID})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	target, err := answeredTargetOf(r, mentions[comment.ID], input.Target)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !fitsIntegerColumn(input.Attempt) {
		writeError(w, r, apicode.CommentNotFound, "comment delivery not found")
		return
	}
	attempt, err := scanCommentDelivery(tx.QueryRow(r.Context(), `
		select `+inboxsql.CommentDeliveryColumns+`
		from comment_deliveries where comment_id = $1 and target = $2 and attempt = $3 for update
	`, comment.ID, target, input.Attempt))
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, r, apicode.CommentNotFound, "comment delivery not found")
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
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
	intentNamesActor, err := committedIntentNamesSession(r.Context(), tx, attempt, actor.ID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !attemptIsFor(deref(attempt.SessionID), actor.ID) && !intentNamesActor && !roleReply.allows(attempt.Target) {
		dropDirectRefusal(r.Context(), comment)
		writeError(w, r, apicode.ReplyForbidden, replyForbiddenSession)
		return
	}
	if intentNamesActor {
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
	if input.CommandOutcome != nil && (!model.IsCommandLine(comment.Body) || attempt.AcceptedAt == nil || deref(attempt.SessionID) != actor.ID) {
		if deref(attempt.SessionID) != actor.ID {
			dropDirectRefusal(r.Context(), comment)
		}
		writeError(w, r, apicode.ReplyForbidden, "command_outcome requires the original session of an accepted direct command Send or Aside")
		return
	}
	var followsUp *model.Comment
	if attempt.ReplyID != nil {
		reply, err := s.loadComment(r.Context(), tx, *attempt.ReplyID)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if followUp && input.Body != nil {
			posted, resent, err := s.followUpOf(r.Context(), tx, actor, reply, input)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			if resent {
				reply = posted
			} else {
				followsUp = &reply
			}
		}
		if followsUp == nil {
			if err := hydrateCommentReplyBlocks(r.Context(), tx, actor, &reply); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			if onMessageRoute(r.Context()) {
				mentions, err := s.loadCommentMentions(r.Context(), tx, []string{reply.ID})
				if err != nil {
					s.writeHandlerError(w, r, err)
					return
				}
				reply.Mentions = mentions[reply.ID]
				answered := []model.Comment{reply}
				if err := loadAnswerTargets(r.Context(), tx, answered); err != nil {
					s.writeHandlerError(w, r, err)
					return
				}
				reply = answered[0]
			}
			if err := tx.Commit(r.Context()); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			answerPost(w, r, http.StatusOK, commentReplyRead{Comment: reply, Duplicate: true})
			return
		}
	}
	if attempt.State == "failed" && input.Error != nil {
		if attempt, err = timedCommentAttempt(r.Context(), tx, attempt); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if err := tx.Commit(r.Context()); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		answerPost(w, r, http.StatusOK, attempt)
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
		if err := recordCommentCommandOutcome(r.Context(), tx, attempt, input.CommandOutcome); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if err := tx.Commit(r.Context()); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		s.publish(r.Context(), event)
		answerPost(w, r, http.StatusOK, attempt)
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
	if followsUp != nil {
		plan.thread.Answers = &followsUp.ID
	}
	var reply model.Comment
	nodeKind, nodeAddress := plan.stored.rowNode()
	quote, occurrence := replyQuote(plan.replyBlock)
	if err := store.RunWrite(r.Context(), tx, func(b *store.WriteBatch) error {
		if !plan.stored.unprojected {
			graphstore.QueueNodes(b, plan.stored.written)
		}
		b.Queue("", `
			insert into comments (id, issue_key, artifact_id, direct_session_id, author, body, reply_to, ask_id, turn, replies_to_block,
			                      replies_to_quote, replies_to_occurrence, answers, node_kind, node_address, created_at, answer_target)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17)
			returning `+inboxsql.CommentColumns+`
		`, plan.id, comment.IssueKey, comment.ArtifactID, comment.DirectSessionID, author, *input.Body, plan.thread.ReplyTo, plan.thread.AskID, turn,
			plan.thread.ReplyBlock.nodeID(), quote, occurrence, plan.thread.Answers, nodeKind, nodeAddress, plan.createdAt, attempt.Target).QueryRow(func(row pgx.Row) error {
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
	if followsUp == nil {
		if _, err := tx.Exec(r.Context(), `
			update comment_deliveries set reply_id = $4, state = 'sent', error = null
			where comment_id = $1 and target = $2 and attempt = $3
		`, comment.ID, attempt.Target, input.Attempt, reply.ID); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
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
		if followsUp != nil {
			return nil
		}
		return queueAnsweredDelivery(b, answered, actor, event.CreatedAt, event.ID)
	}); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := recordCommentCommandOutcome(r.Context(), tx, attempt, input.CommandOutcome); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(r.Context(), event)
	s.storeBodyDisplayTrees(r.Context(), reply.ID, reply.Body)
	reply.AnswerTarget = &attempt.Target
	answerPost(w, r, http.StatusCreated, commentWriteResponse{shapedComment: newShapedComment(reply, wantsDisplayTrees(r)), AskWaitingOn: waitingOn})
}

func (s *server) followUpOf(
	ctx context.Context, tx pgx.Tx, actor model.Actor, answer model.Comment, input commentReplyInput,
) (model.Comment, bool, error) {
	if input.ReplyToBlock != nil {
		return model.Comment{}, false, errorf(apicode.InvalidComment,
			"a follow-up is filed under the session's first reply, so it names no block of comment %s", answer.ID)
	}
	if input.CommandOutcome != nil && (answer.Author.Kind != "session" || answer.Author.ID != actor.ID) {
		dropDirectRefusal(ctx, answer)
		return model.Comment{}, false, errorf(apicode.ReplyForbidden, "a command outcome follow-up requires a first reply by the original session")
	}
	if answer.DeletedAt != nil {
		return model.Comment{}, false, deletedPostError(refs.ItemComment)
	}
	posted, err := scanComment(tx.QueryRow(ctx, `
		select `+inboxsql.CommentColumns+`
		from comments
		where (id = $1 or answers = $1) and body = $2
		  and author->>'kind' = 'session' and author->>'id' = $3
		order by created_at desc limit 1
	`, answer.ID, *input.Body, actor.ID))
	if errors.Is(err, pgx.ErrNoRows) {
		return model.Comment{}, false, nil
	}
	return posted, err == nil, err
}

func recordCommentCommandOutcome(
	ctx context.Context, tx pgx.Tx, attempt model.CommentDelivery, outcome *model.SessionAnswerCommandOutcome,
) error {
	if outcome == nil {
		return nil
	}
	_, err := tx.Exec(ctx, `
		update comment_deliveries set command_outcome = $4, command_outcome_at = now()
		where comment_id = $1 and target = $2 and attempt = $3 and command_outcome is null
	`, attempt.CommentID, attempt.Target, attempt.Attempt, *outcome)
	return err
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
