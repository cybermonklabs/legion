package conversations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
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
	holderEpoch      uint64
	redirect         *handoffRedirect[ResolvedMention]
	unheldRole       string
	nobodyHolds      bool
	// namesExactly has the attempt name this session, or none, in place of the one it named before.
	// Without it an attempt keeps the first session it named.
	namesExactly bool
	// namesNobody says that no login of the session that the read found for a role gets the post (judgedHolder), so the
	// attempt names no session, and its failure says what it says for a role that no session holds.
	namesNobody bool
}

func (s *Server) resolveMentionTarget(ctx context.Context, target, delivery string) ResolvedMention {
	route, err := model.ParseRoute(target)
	if err != nil {
		return ResolvedMention{Target: target, Delivery: delivery, ResolveError: err.Error()}
	}
	return resolvedMention(target, delivery, s.ResolveDeliveryTarget(ctx, route, delivery))
}

func resolvedMention(target, delivery string, found DeliveryTarget) ResolvedMention {
	item := ResolvedMention{
		Target: target, Delivery: delivery, ResolveError: found.resolveError,
		title: found.title, attemptSessionID: found.sessionID, holderEpoch: found.holderEpoch,
		unheldRole: found.unheldRole, nobodyHolds: found.nobodyHolds,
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

type SendOutcome struct {
	envelopeID      *string
	duplicate       bool
	queued          bool
	queueUnanswered bool
	kept            bool
	failure         string
	refused         *ResolvedMention
	reached         string
	roleNotKept     bool
	notSent         bool
	sendMade        bool
	destination     string
	answer          *rolesend.Answer
	roundTrip       time.Duration
}

func (outcome SendOutcome) observeDelivered(fence model.Fence) {
	if outcome.destination == "" {
		return
	}
	fence.Delivered(outcome.destination)
	fence.Acknowledged(outcome.roundTrip)
	if outcome.takenByRoleService() {
		fence.TakenByRoleService()
	}
}

func refusedWith(answer *ResolvedMention) SendOutcome {
	return SendOutcome{failure: answer.ResolveError, refused: answer}
}

type resolvedDelivery struct {
	project        string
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
	deadline       func() time.Time
	anyPrivate     bool
	protected      access.ProtectedProjects
	byLimited      bool

	throughRoleService bool
}

type PreparedDelivery struct{ resolvedDelivery }

func (d PreparedDelivery) sendLimitPassed() bool {
	if d.deadline == nil {
		return false
	}
	limit := d.deadline()
	return !time.Now().Before(limit)
}

func (s *Server) prepareDeliveryAudience(ctx context.Context, d resolvedDelivery) (PreparedDelivery, SendOutcome) {
	target := d.target
	if failure := s.loginFailure(ctx, d); failure != "" {
		return PreparedDelivery{}, SendOutcome{failure: failure}
	}
	if target.ResolveError != "" && !d.throughRoleService {
		return PreparedDelivery{}, SendOutcome{failure: target.ResolveError}
	}
	session := ""
	if routeRole(d.route) == "" && target.redirect == nil {
		session = core.Deref(target.SessionID)
	}
	frame, err := s.agentFrame(ctx, d.frame, session, d.project, d.anyPrivate, d.protected.For(session))
	if err != nil {
		slog.Error("dispatch: filter session delivery audience", apirefusal.LogFields(err)...)
		return PreparedDelivery{}, SendOutcome{failure: audienceUnreadText}
	}
	d.frame = frame
	return PreparedDelivery{resolvedDelivery: d}, SendOutcome{}
}

const (
	audienceUnreadText  = "could not read the receiving session's audience"
	noLoginForPostText  = "not sent: no login of this session names a project that gives it this post"
	noLoginForShownText = "not sent: this post shows words of an invited person, and this agent does not work in a project where it may read them. " +
		"Write to it in a post of its own."
)

func (s *Server) loginFailure(ctx context.Context, d resolvedDelivery) string {
	session, toSession := strings.CutPrefix(d.route, "session:")
	if !toSession {
		return ""
	}
	lacks, err := s.lacksLogin(ctx, session, d.protected.For(session))
	if err != nil {
		slog.Error("dispatch: read whether a session has used a login that a delivery goes to", apirefusal.LogFields(err)...)
		return audienceUnreadText
	}
	switch {
	case !lacks:
		return ""
	case d.byLimited:
		return noLoginForPostText
	}
	return noLoginForShownText
}

// lacksLogin says that no login of session ever named a project of protected.Login.
func (s *Server) lacksLogin(ctx context.Context, session string, protected access.ProtectedProjects) (bool, error) {
	copied := access.SessionCopy{Session: session, Login: protected.LoginEntry()}
	if session == "" || copied.Login == "" {
		return false, nil
	}
	outOfSight, err := access.CopiesOutOfSight(ctx, s.Deps.Store.Pool, []access.SessionCopy{copied})
	return outOfSight[copied], err
}

// judgedHolder is found, the answer of a read for the session of route. Where route is a role and no login of its holder gets
// a post of protected, found names nobody. The copy for a role says the same whoever holds it, so the holder's own words are
// no exception here.
func (s *Server) judgedHolder(
	ctx context.Context, route string, found ResolvedMention, protected access.ProtectedProjects,
) (ResolvedMention, error) {
	role := routeRole(route)
	if role == "" {
		return found, nil
	}
	lacks, err := s.lacksLogin(ctx, found.attemptSessionID, protected)
	if err != nil {
		return ResolvedMention{}, fmt.Errorf("read whether a login of the holder of a role gets a post: %w", err)
	}
	if !lacks {
		return found, nil
	}
	found.namesNobody, found.title = true, ""
	if found.ResolveError != "" {
		found.ResolveError = unheldRoleText(role)
	}
	return found, nil
}

// SendResolvedDelivery sends d and says what became of it. The listener takes a post for a role before anybody judges the
// login of its holder, so one that no login of the holder gets counts as waiting for the role. The role service judges the
// login first, so its answer stands.
func (s *Server) SendResolvedDelivery(ctx context.Context, d PreparedDelivery) SendOutcome {
	outcome := s.sendPrepared(ctx, d)
	if d.throughRoleService || outcome.notSent {
		return outcome
	}
	namesNobody := d.target.namesNobody
	if outcome.reached != "" {
		lacks, err := s.lacksLogin(ctx, outcome.reached, d.protected)
		if err != nil {
			slog.Error("dispatch: read whether the session that took a post for its role has used a login that gets it",
				apirefusal.LogFields(err)...)
		}
		namesNobody = lacks || err != nil
	}
	switch {
	case !namesNobody:
	case outcome.failure == "":
		outcome.queued, outcome.reached = true, ""
	case !retryableDeliveryFailure(outcome.failure) || strings.HasPrefix(outcome.failure, contracts.NoLiveSession):
		outcome.failure, outcome.refused = unheldRoleText(routeRole(d.route)), nil
	}
	return outcome
}

func (s *Server) sendPrepared(ctx context.Context, d PreparedDelivery) SendOutcome {
	if d.throughRoleService {
		return s.sendToRole(ctx, d)
	}
	target := d.target
	if target.redirect != nil && target.redirect.keepForRole != "" {
		return s.publishForRole(ctx, d)
	}
	if target.SessionID == nil {
		return SendOutcome{failure: contracts.NoLiveSession}
	}
	input := listenerSendInput(
		*target.SessionID, target.Delivery, d.body, d.idempotencyKey, d.urgency, d.wanted, d.frame, d.connectedOnly,
	)
	if target.redirect == nil {
		input.Role = routeRole(d.route)
	}
	input.DirectSend, input.Project = d.directSend, d.project
	input.LimitPassed = d.sendLimitPassed
	sentAt := time.Now()
	send, err := s.Deps.Envoy.Send(ctx, input)
	roundTrip := time.Since(sentAt)
	if errors.Is(err, dispatchenvoy.ErrSendLimit) {
		return SendOutcome{notSent: true}
	}
	outcome := sendAnswer(d.resolvedDelivery, send, err)
	outcome.sendMade, outcome.roundTrip = true, roundTrip
	return outcome
}

func sendAnswer(d resolvedDelivery, send dispatchenvoy.SendResult, err error) SendOutcome {
	target := d.target
	if target.redirect != nil && errors.Is(err, dispatchenvoy.ErrNotFound) {
		return refusedWith(&target.redirect.listenerAnswer)
	}
	if err != nil {
		return SendOutcome{failure: listenerFailureText(err), roleNotKept: errors.Is(err, dispatchenvoy.ErrRoleNotKept)}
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
		return SendOutcome{duplicate: true, queued: queued, destination: destination}
	}
	return SendOutcome{envelopeID: &send.EnvelopeID, queued: queued, kept: send.Kept, destination: destination}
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
		Target: target.Target, Delivery: target.Delivery, nobodyHolds: target.nobodyHolds,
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
		Urgency:        core.Deref(urgency),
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

func (s *Server) publishForRole(ctx context.Context, d PreparedDelivery) SendOutcome {
	kept := d.target.redirect
	if d.connectedOnly {
		return refusedWith(&kept.listenerAnswer)
	}
	carried, _ := model.EventBody(d.body)
	sentAt := time.Now()
	published, err := s.Deps.Envoy.PublishToRole(ctx, dispatchenvoy.RolePublishInput{
		Role:           kept.keepForRole,
		Post:           d.post,
		Message:        carried,
		Payload:        d.frame,
		IdempotencyKey: d.idempotencyKey,
		Urgency:        core.Deref(d.urgency),
		ExpectsReply:   deliveryExpectsReply(d.target.Delivery, d.wanted),
		LimitPassed:    d.sendLimitPassed,
	})
	if errors.Is(err, dispatchenvoy.ErrSendLimit) {
		return SendOutcome{notSent: true}
	}
	if err != nil {
		return SendOutcome{failure: listenerFailureText(err), sendMade: true}
	}
	roundTrip, destination := time.Since(sentAt), "role_forward"
	if published.Kept {
		destination = "role_kept"
	}
	return SendOutcome{envelopeID: &published.EnvelopeID, queued: published.Kept, reached: published.Session,
		destination: destination, sendMade: true, roundTrip: roundTrip}
}

func keptRoleAttempt(target, sessionID, state string) bool {
	return sessionID == "" && state == model.DeliveryStateQueued && strings.HasPrefix(target, "role:")
}

type KeptRoleReplier struct{ target, holder string }

func (k KeptRoleReplier) Takes(target, sessionID, state, session string) bool {
	return k.holder != "" && k.holder == session && k.target == target && keptRoleAttempt(target, sessionID, state)
}

func (s *Server) KeptRoleHolder(ctx context.Context, target string) (KeptRoleReplier, error) {
	role := routeRole(target)
	if role == "" {
		return KeptRoleReplier{}, nil
	}
	if s.Deps.Envoy == nil {
		return KeptRoleReplier{}, core.Errorf(apicode.EnvoyUnavailable, "%s", listenerNotConfiguredText)
	}
	holder, err := s.Deps.Envoy.Role(ctx, role)
	if errors.Is(err, dispatchenvoy.ErrNoRoleHolder) {
		return KeptRoleReplier{}, nil
	}
	if err != nil {
		refusal := core.Errorf(apicode.EnvoyUnavailable, "the Envoy listener did not say who holds %s", role)
		return KeptRoleReplier{}, core.DependencyRefusal(ctx, err, refusal, func() {
			s.Log().WarnContext(ctx, "dispatch: the Envoy listener did not say who holds a role",
				append([]any{"code", apicode.EnvoyUnavailable.Name(), "operation", core.RouteName(ctx), "role", role}, apirefusal.LogFields(err)...)...)
		})
	}
	if holder.State != dispatchenvoy.StateLive {
		return KeptRoleReplier{}, nil
	}
	return KeptRoleReplier{target: target, holder: holder.SessionID}, nil
}

func (s *Server) KeptMentionReplier(ctx context.Context, commentID string, attempt int, target *string) (KeptRoleReplier, error) {
	if _, err := uuid.Parse(commentID); err != nil || !core.FitsIntegerColumn(attempt) {
		return KeptRoleReplier{}, nil
	}
	rows, err := s.Deps.Store.Pool.Query(ctx, `
		select target, coalesce(session_id, ''), state
		from comment_deliveries
		where comment_id = $1 and attempt = $2 and ($3::text is null or target = $3)
	`, commentID, attempt, target)
	if err != nil {
		return KeptRoleReplier{}, err
	}
	type row struct{ target, sessionID, state string }
	found, err := pgx.CollectRows(rows, func(scanned pgx.CollectableRow) (row, error) {
		var r row
		return r, scanned.Scan(&r.target, &r.sessionID, &r.state)
	})
	if err != nil {
		return KeptRoleReplier{}, err
	}
	if len(found) != 1 || !keptRoleAttempt(found[0].target, found[0].sessionID, found[0].state) {
		return KeptRoleReplier{}, nil
	}
	return s.KeptRoleHolder(ctx, found[0].target)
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
		DirectSessionID: comment.DirectSessionID,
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

func (s *Server) mentionResolutionFor(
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

func (s *Server) commentMentionResolution(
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

func mentionFrameEvent(created model.Event, stored model.Comment) (model.Event, error) {
	body, truncated := model.EventBody(stored.Body)
	switch payload := created.Payload.(type) {
	case model.CommentEventPayload:
		payload.Body, payload.BodyTruncated, payload.EditedAt, payload.ReplyBlock = body, truncated, stored.EditedAt, stored.ReplyBlock
		if stored.EditedAt != nil {
			payload.Author = created.Actor
		}
		created.Payload = payload
	default:
		members := model.StoredPayloadMembers(payload)
		if err := errors.Join(model.SetStoredMember(members, "body", body), model.SetStoredMember(members, "edited_at", stored.EditedAt),
			model.SetStoredMember(members, "reply_block", stored.ReplyBlock)); err != nil {
			return model.Event{}, fmt.Errorf("put the text of comment %s in its mention: %w", stored.ID, err)
		}
		if stored.EditedAt != nil {
			if err := model.SetStoredMember(members, "author", created.Actor); err != nil {
				return model.Event{}, err
			}
		}
		delete(members, "body_truncated")
		if truncated {
			members["body_truncated"] = json.RawMessage("true")
		}
		created.Payload = members
	}
	return created, nil
}

type directPostFramePayload struct {
	core.DirectPostPayload `dispatch:"private"`
	ReplyWith              directPostReplyWith `json:"reply_with"`
}

type directPostReplyWith struct {
	Command string `json:"command"`
}

func directPostFrame(created model.Event, stored model.Comment, deliveries []model.CommentDelivery) (model.Event, error) {
	payload, ok := created.Payload.(core.DirectPostPayload)
	if !ok {
		return model.Event{}, fmt.Errorf("the comment.created of direct post %s carries a %T, not a direct post's payload", stored.ID, created.Payload)
	}
	payload.Body, payload.BodyTruncated = model.EventBody(stored.Body)
	payload.EditedAt, payload.DirectSessionID, payload.ReplyBlock = stored.EditedAt, stored.DirectSessionID, blockNamedAsAMessages(stored.ReplyBlock)
	payload.Deliveries = core.DirectPostDeliveries(deliveries)
	created.Payload = directPostFramePayload{
		DirectPostPayload: payload,
		ReplyWith:         directPostReplyWith{Command: "dispatch message --in-reply-to " + stored.ID + " --body '…'"},
	}
	return created, nil
}

func blockNamedAsAMessages(stored *model.ReplyBlock) *model.ReplyBlock {
	if stored == nil {
		return nil
	}
	block := *stored
	if address, comments := strings.CutPrefix(block.Node, string(refs.ItemComment)+"/"); comments {
		block.Node = string(refs.ItemMessage) + "/" + address
	}
	return &block
}

func editor(ctx context.Context, q core.Queryer, author model.Actor, comment model.Comment) (model.Actor, error) {
	ownerColumn, ownerID := commentEventOwner(comment)
	var stored []byte
	err := q.QueryRow(ctx, `
		select actor from events
		where `+ownerColumn+` = $1 and type in ('`+model.CommentEdited.Type()+`', '`+model.MessageEdited.Type()+`') and payload ->> 'id' = $2
		  and (payload ->> 'edited_at')::timestamptz = $3::timestamptz
		order by seq desc
		limit 1
	`, ownerID, comment.ID, comment.EditedAt).Scan(&stored)
	if errors.Is(err, pgx.ErrNoRows) {
		return author, nil
	}
	if err != nil {
		return model.Actor{}, fmt.Errorf("read who edited comment %s: %w", comment.ID, err)
	}
	var actor model.Actor
	if err := json.Unmarshal(stored, &actor); err != nil {
		return model.Actor{}, fmt.Errorf("decode who edited comment %s: %w", comment.ID, err)
	}
	return actor, nil
}

func (s *Server) loadCommentCreatedEvent(ctx context.Context, q core.Queryer, comment model.Comment) (model.Event, error) {
	if comment.IssueKey == nil && comment.ArtifactID == nil {
		return s.loadDirectPostCreatedEvent(ctx, q, comment.ID)
	}
	ownerColumn, ownerID := commentEventOwner(comment)
	var event model.Event
	var actor, payload []byte
	if err := q.QueryRow(ctx, core.EventSelect+`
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
	sorted, err := model.SortedMembers(payload)
	if err != nil {
		return model.Event{}, fmt.Errorf("decode comment-created event payload: %w", err)
	}
	event.Payload = sorted
	return event, nil
}

func (s *Server) loadDirectPostCreatedEvent(ctx context.Context, q core.Queryer, id string) (model.Event, error) {
	var event model.Event
	var actor, payload []byte
	if err := q.QueryRow(ctx, core.EventSelect+`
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
	var cut core.DirectPostPayload
	if err := json.Unmarshal(payload, &cut); err != nil {
		return model.Event{}, fmt.Errorf("decode the direct post's comment.created payload: %w", err)
	}
	event.Payload = cut
	return event, nil
}

func (s *Server) commentFrameEvent(ctx context.Context, q core.Queryer, comment model.Comment) (model.Event, error) {
	created, err := s.loadCommentCreatedEvent(ctx, q, comment)
	if !errors.Is(err, pgx.ErrNoRows) {
		return created, err
	}
	mentions, err := s.LoadCommentMentions(ctx, q, []string{comment.ID})
	if err != nil {
		return model.Event{}, fmt.Errorf("load the mentions of comment %s: %w", comment.ID, err)
	}
	comment.Mentions = mentions[comment.ID]
	if comment.IssueKey == nil && comment.ArtifactID == nil {
		return model.Event{
			Type: model.CommentCreated.Type(), Actor: comment.Author, CreatedAt: comment.CreatedAt, Payload: core.DirectPostPayloadOf(comment),
		}, nil
	}
	artifactName, err := conversationkit.Of(s.Server).CommentArtifactName(ctx, q, comment)
	if err != nil {
		return model.Event{}, fmt.Errorf("load the document comment %s is anchored in: %w", comment.ID, err)
	}
	owner := core.OwnerOf(comment.IssueKey, comment.ArtifactID)
	thread := conversationkit.CommentThreadTarget{ReplyTo: comment.ReplyTo}
	var waitingOn string
	var sessions []string
	if comment.AskID != nil {
		if thread, err = conversationkit.Of(s.Server).DescribeAsk(ctx, q, owner, comment.AskID); err != nil {
			return model.Event{}, fmt.Errorf("load the ask comment %s is in the thread of: %w", comment.ID, err)
		}
		followers, err := asks.FollowersUnchecked(ctx, q, *comment.AskID)
		if err != nil {
			return model.Event{}, err
		}
		sessions = conversationkit.AskSessions(followers, thread.AskAuthorSession, comment.Author)
		if thread.AskMoved || comment.Turn != nil {
			waitingOn = thread.WaitingOnAfter(comment.Turn)
		}
	}
	payload, err := conversationkit.Of(s.Server).CommentEventPayload(ctx, q, nil, &comment, artifactName, thread.EventThread(waitingOn), model.ReferenceChanges{})
	if err != nil {
		return model.Event{}, err
	}
	payload.AskSessions = sessions
	event := model.CommentCreated.New(owner.Event(comment.Author), comment.Author, payload)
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

type CommentReplyInput struct {
	posts.CommentReply
	Actor          *model.Actor                       `json:"actor"`
	CommandOutcome *model.SessionAnswerCommandOutcome `json:"command_outcome,omitempty" enum:"ran,refused,not_sent" description:"Terminal outcome reported by the original session of an accepted direct command Send or Aside. Omit while the command is still running."`
}

type commentRepliesV2Query struct {
	FollowUp bool `query:"follow_up"`
}

type commentReplyPlan struct {
	replyRowPlan
	thread conversationkit.CommentThreadTarget
	stored conversationkit.CommentStoreWrite
}

func (s *Server) planCommentReply(
	ctx context.Context, tx pgx.Tx, who model.Actor, comment model.Comment, body string, replyToBlock, quote *string, occurrence *int,
) (commentReplyPlan, error) {
	var plan commentReplyPlan
	var err error
	owner := core.CommentOwner(comment)
	if plan.thread, err = conversationkit.Of(s.Server).ThreadHeadOf(ctx, core.LockedDirectPosts{Tx: tx}, owner, comment); err != nil {
		plan.refusal, err = DeferredRefusal(err)
		return plan, err
	}
	if replyToBlock != nil {
		repair, block, err := conversationkit.Of(s.Server).PlanReplyBlock(ctx, tx, who, conversationkit.AnsweredComment(comment), *replyToBlock, "reply_to_block", apicode.InvalidComment, quote, occurrence)
		if err != nil {
			plan.refusal, err = DeferredRefusal(err)
			return plan, err
		}
		plan.parentIndex, plan.thread.ReplyBlock = repair, block
		issueKey, project, slug, err := conversationkit.Of(s.Server).OwnerAddress(ctx, tx, owner)
		if err != nil {
			return plan, err
		}
		plan.replyBlock = block.ReplyBlock(issueKey, project, slug)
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
			if head, err = conversationkit.Of(s.Server).LoadComment(ctx, tx, *comment.ReplyTo); err != nil {
				return plan, err
			}
		}
		replyProject, replyParties = graphstore.CommentScope("", "", *comment.DirectSessionID, head.Author)
	}
	if plan.stored, err = conversationkit.CommentStored(ctx, tx, plan.id, who, plan.createdAt, graphstore.VisibilityProject, nil, comment.ArtifactID, replyProject, replyParties); err != nil {
		return plan, err
	}
	plan.changes, plan.write, err = s.PlanPendingItem(ctx, tx, who, refs.ItemComment, plan.id, body, refs.PendingSource{
		IssueKey: comment.IssueKey, ArtifactID: comment.ArtifactID, ReplyTo: plan.thread.ReplyTo, AskID: plan.thread.AskID,
	}, plan.createdAt, true, nil)
	return plan, err
}

func (s *Server) replyComment(w http.ResponseWriter, r *http.Request) {
	var input CommentReplyInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	followUp, followUpErr := FollowUpRequested(r)
	s.answerCommentDelivery(w, r, input, followUp, followUpErr)
}

// commentReplyRefusal is what refuses a reply by its own members. body says whether the reply has a
// body: a check judges a call whose body its caller left out as one that has it.
func CommentReplyRefusal(actor model.Actor, input CommentReplyInput, body bool) error {
	const oneAnswer = "reply requires one body or error for a delivery attempt"
	if actor.Kind != "session" || body == (input.Error != nil) {
		return core.Errorf(apicode.ReplyForbidden, oneAnswer)
	}
	if input.Attempt < 1 {
		return core.InputErrorf("attempt", apicode.ReplyForbidden, oneAnswer)
	}
	if input.Body != nil {
		if strings.TrimSpace(*input.Body) == "" {
			return core.Errorf(apicode.MentionInput, "comment body is required")
		}
		if err := core.BlockBoundError(itemblocks.Check("body", *input.Body)); err != nil {
			return err
		}
	}
	if err := replacedErrorRefusal(apicode.InvalidComment, input.Error); err != nil {
		return err
	}
	if input.ReplyToBlock != nil && !body {
		return core.Errorf(apicode.InvalidComment, "reply_to_block names the block a reply's body answers; an error report has none")
	}
	if err := conversationkit.ReplyQuoteRefusal(apicode.InvalidComment, "reply_to_block", input.ReplyToBlock, input.Quote, input.Occurrence); err != nil {
		return err
	}
	if input.CommandOutcome != nil && !input.CommandOutcome.Terminal() {
		return core.Errorf(apicode.InvalidComment, "command_outcome must be one of ran, refused, not_sent")
	}
	return nil
}

func replacedErrorRefusal(code apicode.Code, reported *string) error {
	if reported == nil || !slices.Contains(sessionanswers.MessageReplacedErrors, *reported) {
		return nil
	}
	return core.Errorf(code, "error holds the words Dispatch writes for an attempt that a Retry in another mode replaced; say in other words why this attempt failed")
}

const AnsweredAttemptSelect = `select ` + inboxsql.CommentDeliveryColumns + `
	from comment_deliveries where comment_id = $1 and target = $2 and attempt = $3`

// ErrAttemptMissing answers an attempt that the comment does not have, and one that the caller may not learn of (ShowsAttempt).
var ErrAttemptMissing = core.Errorf(apicode.CommentNotFound, "comment delivery not found")

// ShowsAttempt reports whether the request's viewer may learn that the attempt exists (conversationkit.LoadReadersAttempt).
func ShowsAttempt(ctx context.Context, q core.Queryer, attempt model.CommentDelivery) (bool, error) {
	_, err := conversationkit.LoadReadersAttempt(ctx, q, attempt.CommentID, attempt.Target, attempt.Attempt)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func AnsweredAttempt(ctx context.Context, q core.Queryer, statement, commentID, target string, number int) (model.CommentDelivery, error) {
	if !core.FitsIntegerColumn(number) {
		return model.CommentDelivery{}, ErrAttemptMissing
	}
	attempt, err := conversationkit.ScanCommentDelivery(q.QueryRow(ctx, statement, commentID, target, number))
	if core.Unaddressed(err) {
		return model.CommentDelivery{}, ErrAttemptMissing
	}
	return attempt, err
}

func CommandOutcomeRefusal(outcome bool, comment model.Comment, attempt model.CommentDelivery, actor model.Actor) error {
	if outcome && (!model.IsCommandLine(comment.Body) || attempt.AcceptedAt == nil || core.Deref(attempt.SessionID) != actor.ID) {
		return core.Errorf(apicode.ReplyForbidden, "command_outcome requires the original session of an accepted direct command Send or Aside")
	}
	return nil
}

func AnsweredTargetOf(ctx context.Context, mentions []model.Mention, target *string) (string, error) {
	switch {
	case target == nil && conversationkit.OnMessageRoute(ctx):
		return "", ErrAttemptMissing
	case conversationkit.OnMessageRoute(ctx):
		return *target, nil
	case target == nil && len(mentions) == 1:
		return mentions[0].Target, nil
	case target == nil:
		return "", core.Errorf(apicode.MentionInput, "target is required when a comment has multiple mentions")
	case !slices.ContainsFunc(mentions, func(mention model.Mention) bool { return mention.Target == *target }):
		return "", core.Errorf(apicode.MentionInput, "target must name one of the comment mentions")
	}
	return *target, nil
}

func (s *Server) answerCommentDelivery(w http.ResponseWriter, r *http.Request, input CommentReplyInput, followUp bool, followUpErr error) {
	if s.AnsweredUnderWriteSchema(w, r, func(w http.ResponseWriter, r *http.Request) {
		s.answerCommentDelivery(w, r, input, followUp, followUpErr)
	}) {
		return
	}
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return
	}
	input.Body, input.Error = core.LineFeedsOf(input.Body), core.LineFeedsOf(input.Error)
	if err := CommentReplyRefusal(actor, input, input.Body != nil); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if followUpErr != nil {
		s.WriteHandlerError(w, r, followUpErr)
		return
	}
	var roleReply core.RoleHolderReply
	var err error
	if core.FitsIntegerColumn(input.Attempt) {
		roleReply, err = s.roleHolderReplyOf(r, actor, r.PathValue("id"), `
		select m.target, d.session_id
		from comment_mentions m
		left join comment_deliveries d on d.comment_id = m.comment_id and d.target = m.target and d.attempt = $3
		where m.comment_id = $1 and m.target = coalesce($2, m.target)
		order by m.target
		limit 1
	`, input.Target, input.Attempt)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}

	kept, err := s.KeptMentionReplier(r.Context(), r.PathValue("id"), input.Attempt, input.Target)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	tx, comment, lock, err := s.beginStoredCommentWrite(r.Context(), r.PathValue("id"), nil)
	if err != nil {
		if core.Unaddressed(err) {
			if s.answerDefinitionFrame(w, r, actor, input.Body) {
				return
			}
			core.WriteError(w, r, apicode.CommentNotFound, "comment not found")
			return
		}
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	if err := DeletedPostReplyRefusal(r.Context(), tx, comment, input, actor, roleReply); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var plan commentReplyPlan
	if input.Body != nil && comment.DeletedAt == nil {
		if plan, err = s.planCommentReply(r.Context(), tx, actor, comment, *input.Body, input.ReplyToBlock, input.Quote, input.Occurrence); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	mentions, err := s.LoadCommentMentions(r.Context(), tx, []string{comment.ID})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	target, err := AnsweredTargetOf(r.Context(), mentions[comment.ID], input.Target)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	attempt, err := AnsweredAttempt(r.Context(), tx, AnsweredAttemptSelect+" for update", comment.ID, target, input.Attempt)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	pinnedKept := false
	if kept.Takes(attempt.Target, core.Deref(attempt.SessionID), attempt.State, actor.ID) {
		pinned, err := conversationkit.ScanCommentDelivery(tx.QueryRow(r.Context(), `
			update comment_deliveries set session_id = $4
			where comment_id = $1 and target = $2 and attempt = $3 and session_id is null and state = 'queued'
			returning `+inboxsql.CommentDeliveryColumns,
			comment.ID, attempt.Target, input.Attempt, actor.ID,
		))
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err == nil {
			attempt, pinnedKept = pinned, true
		}
	}
	intentNamesActor, err := CommittedIntentNamesSession(r.Context(), tx, attempt, actor.ID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !AttemptIsFor(core.Deref(attempt.SessionID), actor.ID) && !intentNamesActor && !roleReply.Allows(attempt.Target) {
		dropDirectRefusal(r.Context(), comment)
		shown, err := ShowsAttempt(r.Context(), tx, attempt)
		if err == nil && !shown {
			err = ErrAttemptMissing
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		core.WriteError(w, r, apicode.ReplyForbidden, replyForbiddenSession)
		return
	}
	if intentNamesActor {
		attempt.SessionID = &actor.ID
	}
	session := s.answeredBy(attempt.Target, core.Deref(attempt.SessionID), attempt.State, actor.ID)
	if err := CommandOutcomeRefusal(input.CommandOutcome != nil, comment, attempt, actor); err != nil {
		if core.Deref(attempt.SessionID) != actor.ID {
			dropDirectRefusal(r.Context(), comment)
		}
		s.WriteHandlerError(w, r, err)
		return
	}
	var followsUp *model.Comment
	if attempt.ReplyID != nil {
		reply, err := conversationkit.Of(s.Server).LoadComment(r.Context(), tx, *attempt.ReplyID)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if reply.DirectSessionID != nil {
			missing := error(core.Errorf(apicode.CommentNotFound, "comment not found"))
			if conversationkit.OnMessageRoute(r.Context()) {
				missing = core.ErrMessageMissing
			}
			if err := s.RefuseUnreadDirectPost(r.Context(), tx, reply.ID, missing); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
		}
		if followUp && input.Body != nil {
			posted, resent, err := s.followUpOf(r.Context(), tx, actor, comment, reply, input)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			if resent {
				reply = posted
			} else {
				followsUp = &reply
			}
		}
		if followsUp == nil {
			if err := conversationkit.HydrateCommentReplyBlocks(r.Context(), tx, actor, &reply); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			if conversationkit.OnMessageRoute(r.Context()) {
				mentions, err := s.LoadCommentMentions(r.Context(), tx, []string{reply.ID})
				if err != nil {
					s.WriteHandlerError(w, r, err)
					return
				}
				reply.Mentions = mentions[reply.ID]
				answered := []model.Comment{reply}
				if err := core.LoadAnswerTargets(r.Context(), tx, answered); err != nil {
					s.WriteHandlerError(w, r, err)
					return
				}
				reply = answered[0]
			}
			if err := tx.Commit(r.Context()); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			conversationkit.AnswerPost(w, r, http.StatusOK, core.CommentReplyRead{Comment: reply, Duplicate: true})
			return
		}
	}
	if attempt.State == "failed" && input.Error != nil {
		if attempt, err = conversationkit.LoadReadersAttempt(r.Context(), tx, comment.ID, attempt.Target, attempt.Attempt); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err := tx.Commit(r.Context()); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		conversationkit.AnswerPost(w, r, http.StatusOK, attempt)
		return
	}
	if input.Error != nil {
		errorAuthor, err := json.Marshal(actor)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		updated, err := conversationkit.ScanCommentDelivery(tx.QueryRow(r.Context(), `
			update comment_deliveries
			set state = 'failed', error = $4, error_author = $5, session_id = nullif($6, '')
			where comment_id = $1 and target = $2 and attempt = $3
			returning `+inboxsql.CommentDeliveryColumns,
			comment.ID, attempt.Target, input.Attempt, *input.Error, errorAuthor, session,
		))
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		attempt = updated
		event, err := s.AppendEvent(r.Context(), tx, commentDeliveryReceipt(comment, actor, attempt))
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err := recordCommentCommandOutcome(r.Context(), tx, attempt, input.CommandOutcome); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err := tx.Commit(r.Context()); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		s.Publish(r.Context(), event)
		conversationkit.AnswerPost(w, r, http.StatusOK, attempt)
		return
	}
	author, err := json.Marshal(actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if plan.refusal != nil {
		s.WriteHandlerError(w, r, plan.refusal)
		return
	}
	if err := plan.parentIndex.Write(r.Context(), tx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	turn := plan.thread.ReplyTurn(actor, nil)
	if followsUp != nil {
		plan.thread.Answers = &followsUp.ID
	}
	var reply model.Comment
	nodeKind, nodeAddress := plan.stored.RowNode()
	quote, occurrence := conversationkit.ReplyQuote(plan.replyBlock)
	if err := store.RunWrite(r.Context(), tx, func(b *store.WriteBatch) error {
		if !plan.stored.Unprojected {
			graphstore.QueueNodes(b, plan.stored.Written)
		}
		b.Queue("", `
			insert into comments (id, issue_key, artifact_id, direct_session_id, author, body, reply_to, ask_id, turn, replies_to_block,
			                      replies_to_quote, replies_to_occurrence, answers, node_kind, node_address, created_at, answer_target)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17)
			returning `+inboxsql.CommentColumns+`
		`, plan.id, comment.IssueKey, comment.ArtifactID, comment.DirectSessionID, author, *input.Body, plan.thread.ReplyTo, plan.thread.AskID, turn,
			plan.thread.ReplyBlock.NodeID(), quote, occurrence, plan.thread.Answers, nodeKind, nodeAddress, plan.createdAt, attempt.Target).QueryRow(func(row pgx.Row) error {
			var err error
			reply, err = conversationkit.ScanComment(row)
			return err
		})
		return nil
	}); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reply.ReplyBlock = plan.replyBlock
	waitingOn := plan.thread.WaitingOnAfter(turn)
	if err := store.RunWrite(r.Context(), tx, plan.write); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	receipted := followsUp == nil && replyOwesReceipt(attempt.State, pinnedKept)
	if followsUp == nil {
		if _, err := tx.Exec(r.Context(), `
			update comment_deliveries set reply_id = $4, state = 'sent', error = null, session_id = nullif($5, ''),
			    claimed_at = case when $6 then null else claimed_at end
			where comment_id = $1 and target = $2 and attempt = $3
		`, comment.ID, attempt.Target, input.Attempt, reply.ID, session, receipted); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	artifactName, err := conversationkit.Of(s.Server).CommentArtifactName(r.Context(), tx, reply)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	payload, err := conversationkit.Of(s.Server).CommentEventPayload(
		r.Context(), tx, nil, &reply, artifactName, plan.thread.EventThread(waitingOn), plan.changes,
	)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	payload.ThreadLogins, err = commentThreadLogins(r.Context(), tx, reply)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	event, err := s.AppendEvent(r.Context(), tx, model.CommentAnswered.New(
		core.OwnerOf(reply.IssueKey, reply.ArtifactID).Event(actor), actor, payload,
	))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answered := answeredDelivery{session: session, was: attempt.State, itemKind: graphstore.KindComment, itemID: comment.ID}
	writes := writequeue.New(tx, writequeue.Hooks{})
	defer writes.Discard()
	if err := writes.Queue(func(b *store.WriteBatch) error {
		refs.QueueStamp(b, graphstore.KindComment, reply.ID)
		if plan.stored.Unprojected {
			return nil
		}
		graphstore.QueueCaused(b, plan.stored.Written, event.ID)
		return graphstore.QueueAuthored(b, graphstore.KindComment, reply.ID, actor, reply.CreatedAt, event.ID)
	}); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var following asks.Following
	if plan.thread.AskID != nil {
		if following, err = asks.FollowAuthor(
			r.Context(), asks.NewUnsent(writes, s.Deps.Origins), lock, *plan.thread.AskID, actor, plan.createdAt,
		); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	var receipts []model.Event
	if err := writes.Queue(func(b *store.WriteBatch) error {
		following.QueueCaused(b, event.ID)
		if followsUp != nil {
			return nil
		}
		if err := queueAnsweredDelivery(b, answered, actor, event.CreatedAt, event.ID); err != nil {
			return err
		}
		if !receipted {
			return nil
		}
		sent := attempt
		sent.State, sent.Error, sent.ReplyID = model.DeliveryStateSent, nil, &reply.ID
		if session != "" {
			sent.SessionID = &session
		}
		receipt := commentDeliveryReceipt(comment, replyReceiptActor(attempt.RequestedBy, comment.Author), sent)
		return s.queueReplyReceipt(b, receipt, attempt, func(written model.Event) { receipts = append(receipts, written) })
	}); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := recordCommentCommandOutcome(r.Context(), tx, attempt, input.CommandOutcome); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := writes.Commit(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(r.Context(), event)
	s.PublishUnnamed(r.Context(), receipts...)
	conversationkit.Of(s.Server).StoreBodyDisplayTrees(r.Context(), reply.ID, reply.Body)
	reply.AnswerTarget = &attempt.Target
	conversationkit.AnswerPost(w, r, http.StatusCreated, core.CommentWriteResponse{ShapedComment: texttrees.NewShapedComment(reply, texttrees.Wanted(r)), AskWaitingOn: waitingOn})
}

func (s *Server) followUpOf(
	ctx context.Context, tx pgx.Tx, actor model.Actor, comment, answer model.Comment, input CommentReplyInput,
) (model.Comment, bool, error) {
	if err := FollowUpRefusal(actor, answer, input); err != nil {
		var refusal *apicode.Refused
		if errors.As(err, &refusal) && refusal.Code == apicode.ReplyForbidden {
			dropDirectRefusal(ctx, answer)
		}
		return model.Comment{}, false, err
	}
	return ResentFollowUp(ctx, tx, comment, answer, *input.Body, actor)
}

// DeletedPostReplyRefusal refuses each answer and error report to a deleted post but one that repeats
// what its attempt holds, by a session that may answer the attempt. Another session gets the same
// refusal whatever the attempt holds.
func DeletedPostReplyRefusal(
	ctx context.Context, q core.Queryer, comment model.Comment, input CommentReplyInput, actor model.Actor, roleReply core.RoleHolderReply,
) error {
	if comment.DeletedAt == nil {
		return nil
	}
	var stored bool
	if err := q.QueryRow(ctx, `
		select exists (
			select from comment_deliveries
			where comment_id = $1 and target = coalesce($2, target) and attempt = $3::bigint
			  and (reply_id is not null or state = 'failed' and error = $4)
			  and (session_id = $5 or target = $6)
		)
	`, comment.ID, input.Target, input.Attempt, input.Error, actor.ID, roleReply.Route()).Scan(&stored); err != nil {
		return err
	}
	if !stored {
		return core.DeletedPostError(refs.ItemComment)
	}
	return nil
}

// ResentFollowUp is the follow-up under answer, the first reply to comment, that already holds body,
// and whether there is one (DeletedFollowUpRefusal refuses new text under a deleted post).
func ResentFollowUp(ctx context.Context, q core.Queryer, comment, answer model.Comment, body string, actor model.Actor) (model.Comment, bool, error) {
	posted, err := conversationkit.ScanComment(q.QueryRow(ctx, `
		select `+inboxsql.CommentColumns+`
		from comments
		where (id = $1 or answers = $1) and body = $2
		  and author->>'kind' = 'session' and author->>'id' = $3
		order by created_at desc limit 1
	`, answer.ID, body, actor.ID))
	if errors.Is(err, pgx.ErrNoRows) {
		return model.Comment{}, false, DeletedFollowUpRefusal(comment, answer)
	}
	return posted, err == nil, err
}

// DeletedFollowUpRefusal refuses new text as a follow-up once comment, or answer, the first reply to
// it, is deleted.
func DeletedFollowUpRefusal(comment, answer model.Comment) error {
	if comment.DeletedAt != nil || answer.DeletedAt != nil {
		return core.DeletedPostError(refs.ItemComment)
	}
	return nil
}

func FollowUpRefusal(actor model.Actor, answer model.Comment, input CommentReplyInput) error {
	switch {
	case input.ReplyToBlock != nil:
		return core.Errorf(apicode.InvalidComment,
			"a follow-up is filed under the session's first reply, so it names no block of comment %s", answer.ID)
	case input.CommandOutcome != nil && (answer.Author.Kind != "session" || answer.Author.ID != actor.ID):
		return core.Errorf(apicode.ReplyForbidden, "a command outcome follow-up requires a first reply by the original session")
	}
	return nil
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

func replyReceiptActor(requestedBy *model.Actor, author model.Actor) model.Actor {
	actor := author
	if requestedBy != nil {
		actor = *requestedBy
	}
	if actor.Origin != nil && actor.Origin.SessionTitle != "" {
		origin := *actor.Origin
		origin.SessionTitle = ""
		actor.Origin = &origin
	}
	return actor
}

func replyOwesReceipt(state string, pinnedKept bool) bool {
	return pinnedKept || !model.DeliveryTaken(state)
}

func (s *Server) queueReplyReceipt(
	b *store.WriteBatch, receipt model.Event, attempt model.CommentDelivery, appended func(model.Event),
) error {
	if err := s.Deps.Events.QueueAppend(b, receipt, appended); err != nil {
		return err
	}
	queueIntentReceipt(b, attempt)
	return nil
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
		FromKind: answered.itemKind, FromID: answered.itemID, Kind: graphstore.LinkDeliveredTo,
		ToKind: graphstore.KindSession, ToID: session,
		At: at, Who: actor, SourceEvent: event, Asserted: true,
	}})
	return nil
}
