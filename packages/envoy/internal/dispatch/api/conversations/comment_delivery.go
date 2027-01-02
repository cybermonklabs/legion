package conversations

import (
	"context"
	"encoding/json"
	"errors"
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

//carry:part mention_target.go

//carry:part resolved_delivery.go

<<<<<<< HEAD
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
	vacantRole      bool
	notSent         bool
	sendMade        bool
	destination     string
	answer          *rolesend.Answer
	beforeSendErr   error
	roundTrip       time.Duration
}
=======
//carry:part kept_role_reply.go
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993

//carry:part mention_frame_event.go

<<<<<<< HEAD
func refusedWith(answer *ResolvedMention) SendOutcome {
	return SendOutcome{failure: answer.ResolveError, refused: answer}
}

type resolvedDelivery struct {
	project            string
	target             ResolvedMention
	route              string
	post               listenerwire.DispatchPost
	body               string
	idempotencyKey     string
	urgency            *string
	wanted             contracts.ExpectsReply
	frame              []byte
	connectedOnly      bool
	controllerDelivery string
	directSend         *listenerwire.DirectSend
	deadline           func() time.Time
	checked            bool
	anyPrivate         bool
	protected          access.ProtectedProjects
	byLimited          bool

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
		return PreparedDelivery{}, SendOutcome{failure: target.ResolveError, vacantRole: target.nobodyHolds}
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
	if !contracts.IsDispatchDeliveryClass(d.controllerDelivery) {
		return SendOutcome{beforeSendErr: fmt.Errorf("Dispatch %s %s has invalid controller_delivery %q", d.post.Kind, d.post.ID, d.controllerDelivery)}
	}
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
		*target.SessionID, target.Delivery, d.body, d.idempotencyKey, d.urgency, d.wanted, d.frame, d.connectedOnly, d.controllerDelivery,
	)
	if target.redirect == nil {
		input.Role = routeRole(d.route)
	}
	input.DirectSend, input.Project = d.directSend, d.project
	input.GuardAutomaticDelivery = s.Deps.ControllerDeliveryGate
	input.LimitPassed = d.sendLimitPassed
	sentAt := time.Now()
	send, err := s.Deps.Envoy.Send(ctx, input)
	roundTrip := time.Since(sentAt)
	if errors.Is(err, dispatchenvoy.ErrSendLimit) {
		return SendOutcome{notSent: true}
	}
	if d.controllerDelivery == contracts.ControllerDeliverySearch && errors.Is(err, dispatchenvoy.ErrSearchIntakeController) {
		return SendOutcome{beforeSendErr: errSearchIntakeController}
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
	wanted contracts.ExpectsReply, frame []byte, connectedOnly bool, controllerDelivery string,
) dispatchenvoy.SendInput {
	carried, _ := model.EventBody(body)
	return dispatchenvoy.SendInput{
		TargetSession:      sessionID,
		Message:            carried,
		Payload:            frame,
		IdempotencyKey:     idempotencyKey,
		Urgency:            core.Deref(urgency),
		ExpectsReply:       deliveryExpectsReply(delivery, wanted),
		ConnectedOnly:      connectedOnly,
		ControllerDelivery: controllerDelivery,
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
		Role:               kept.keepForRole,
		Post:               d.post,
		Message:            carried,
		Payload:            d.frame,
		IdempotencyKey:     d.idempotencyKey,
		Urgency:            core.Deref(d.urgency),
		ExpectsReply:       deliveryExpectsReply(d.target.Delivery, d.wanted),
		ControllerDelivery: d.controllerDelivery,
		LimitPassed:        d.sendLimitPassed,
	})
	if errors.Is(err, dispatchenvoy.ErrSendLimit) {
		return SendOutcome{notSent: true}
	}
	if err != nil {
		return SendOutcome{failure: listenerFailureText(err), vacantRole: errors.Is(err, dispatchenvoy.ErrNoRoleHolder), sendMade: true}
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

func (s *Server) keptMentionReplier(ctx context.Context, commentID string, attempt int, target *string) (KeptRoleReplier, error) {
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
=======
//carry:part resolved_delivery.go
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993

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
