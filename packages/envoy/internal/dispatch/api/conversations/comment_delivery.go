package conversations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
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
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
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
	nobodyHolds      bool
	// reachHeld carries deliveryTarget.reachHeld: Dispatch's own checks of a Legion role gave this
	// ResolveError, so no path sends this post to the role.
	reachHeld bool
	// namesExactly has the attempt name this session, or none, in place of the one it named before.
	// Without it an attempt keeps the first session it named.
	namesExactly bool
	// namesNobody says that no login of the session that the read found for a role gets the post (judgedHolder), so the
	// attempt names no session, and its failure says what it says for a role that no session holds.
	namesNobody bool
}

func (s *Server) resolveMentionTarget(ctx context.Context, writer PostWriter, target, delivery string) ResolvedMention {
	route, err := model.ParseRoute(target)
	if err != nil {
		return ResolvedMention{Target: target, Delivery: delivery, ResolveError: err.Error()}
	}
	return resolvedMention(target, delivery, s.ResolveDeliveryTarget(ctx, writer, route, delivery))
}

func resolvedMention(target, delivery string, found DeliveryTarget) ResolvedMention {
	item := ResolvedMention{
		Target: target, Delivery: delivery, ResolveError: found.resolveError,
		title: found.title, attemptSessionID: found.sessionID, holderEpoch: found.holderEpoch,
		nobodyHolds: found.nobodyHolds, reachHeld: found.reachHeld,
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

type ResolvedDelivery struct {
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

type PreparedDelivery struct {
	ResolvedDelivery `dispatch:"private"`
}

func (d PreparedDelivery) sendLimitPassed() bool {
	if d.deadline == nil {
		return false
	}
	limit := d.deadline()
	return !time.Now().Before(limit)
}

func (s *Server) PrepareDeliveryAudience(ctx context.Context, d ResolvedDelivery) (PreparedDelivery, SendOutcome) {
	target := d.target
	if failure := s.loginFailure(ctx, d); failure != "" {
		return PreparedDelivery{}, SendOutcome{failure: failure}
	}
	// The role service takes a post whose target did not resolve, because it keeps what is for a
	// role nobody holds. It does not take one Dispatch's own checks of a Legion role refused (the
	// writer rule, or a role that is no Legion role Dispatch holds): that post reaches nobody of the
	// role, and a read of those checks that did not answer leaves the attempt to the next pass.
	if target.ResolveError != "" && (!d.throughRoleService || target.reachHeld) {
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
	return PreparedDelivery{ResolvedDelivery: d}, SendOutcome{}
}

const (
	audienceUnreadText  = "could not read the receiving session's audience"
	noLoginForPostText  = "not sent: no login of this session names a project that gives it this post"
	noLoginForShownText = "not sent: this post shows words of an invited person, and this agent does not work in a project where it may read them. " +
		"Write to it in a post of its own."
)

func (s *Server) loginFailure(ctx context.Context, d ResolvedDelivery) string {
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
	outcome := sendAnswer(d.ResolvedDelivery, send, err)
	outcome.sendMade, outcome.roundTrip = true, roundTrip
	return outcome
}

func sendAnswer(d ResolvedDelivery, send dispatchenvoy.SendResult, err error) SendOutcome {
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
		payload.Body, payload.BodyTruncated, payload.EditedAt = body, truncated, stored.EditedAt
		if stored.EditedAt != nil {
			payload.Author = created.Actor
		}
		created.Payload = payload
	default:
		members := model.StoredPayloadMembers(payload)
		if err := errors.Join(model.SetStoredMember(members, "body", body), model.SetStoredMember(members, "edited_at", stored.EditedAt)); err != nil {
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

func editor(
	ctx context.Context, q core.Queryer, author model.Actor, edited, ownerColumn, ownerID, postID string, editedAt any,
) (model.Actor, error) {
	var stored []byte
	err := q.QueryRow(ctx, `
		select actor from events
		where `+ownerColumn+` = $1 and type = $2 and payload ->> 'id' = $3
		  and (payload ->> 'edited_at')::timestamptz = $4::timestamptz
		order by seq desc
		limit 1
	`, ownerID, edited, postID, editedAt).Scan(&stored)
	if errors.Is(err, pgx.ErrNoRows) {
		return author, nil
	}
	if err != nil {
		return model.Actor{}, fmt.Errorf("read who edited post %s: %w", postID, err)
	}
	var actor model.Actor
	if err := json.Unmarshal(stored, &actor); err != nil {
		return model.Actor{}, fmt.Errorf("decode who edited post %s: %w", postID, err)
	}
	return actor, nil
}

func (s *Server) loadCommentCreatedEvent(ctx context.Context, q core.Queryer, comment model.Comment) (model.Event, error) {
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

func (s *Server) commentFrameEvent(ctx context.Context, q core.Queryer, comment model.Comment) (model.Event, error) {
	created, err := s.loadCommentCreatedEvent(ctx, q, comment)
	if !errors.Is(err, pgx.ErrNoRows) {
		return created, err
	}
	mentions, err := s.loadCommentMentions(ctx, q, []string{comment.ID})
	if err != nil {
		return model.Event{}, fmt.Errorf("load the mentions of comment %s: %w", comment.ID, err)
	}
	comment.Mentions = mentions[comment.ID]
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

type commentReplyInput struct {
	posts.CommentReply
	Actor *model.Actor `json:"actor"`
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
	owner := core.OwnerOf(comment.IssueKey, comment.ArtifactID)
	if plan.thread, err = conversationkit.Of(s.Server).ThreadHeadOf(ctx, tx, owner, comment); err != nil {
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
	if plan.stored, err = conversationkit.CommentStored(ctx, tx, plan.id, who, plan.createdAt, graphstore.VisibilityProject, nil, comment.ArtifactID, replyProject, replyParties); err != nil {
		return plan, err
	}
	plan.changes, plan.write, err = s.PlanPendingItem(ctx, tx, who, refs.ItemComment, plan.id, body, refs.PendingSource{
		IssueKey: comment.IssueKey, ArtifactID: comment.ArtifactID, ReplyTo: plan.thread.ReplyTo, AskID: plan.thread.AskID,
	}, plan.createdAt, true, nil)
	return plan, err
}

func (s *Server) replyComment(w http.ResponseWriter, r *http.Request) {
	var input commentReplyInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.answerCommentDelivery(w, r, input)
}

func (s *Server) answerCommentDelivery(w http.ResponseWriter, r *http.Request, input commentReplyInput) {
	if s.AnsweredUnderWriteSchema(w, r, func(w http.ResponseWriter, r *http.Request) {
		s.answerCommentDelivery(w, r, input)
	}) {
		return
	}
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return
	}
	if actor.Kind != "session" || input.Attempt < 1 || (input.Body == nil) == (input.Error == nil) {
		core.WriteError(w, r, apicode.ReplyForbidden, "reply requires one body or error for a delivery attempt")
		return
	}
	if input.Body != nil {
		body := lineending.ToLF(*input.Body)
		input.Body = &body
		if strings.TrimSpace(*input.Body) == "" {
			core.WriteError(w, r, apicode.MentionInput, "comment body is required")
			return
		}
		if err := core.BlockBoundError(itemblocks.Check("body", *input.Body)); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	input.Error = core.LineFeedsOf(input.Error)
	if input.ReplyToBlock != nil && input.Body == nil {
		core.WriteError(w, r, apicode.InvalidComment, "reply_to_block names the block a reply's body answers; an error report has none")
		return
	}
	if err := conversationkit.ReplyQuoteRefusal(apicode.InvalidComment, "reply_to_block", input.ReplyToBlock, input.Quote, input.Occurrence); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var roleReply RoleHolderReply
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

	kept, err := s.keptMentionReplier(r.Context(), r.PathValue("id"), input.Attempt, input.Target)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var comment model.Comment
	var lock store.OwnerLock
	tx, err := s.BeginInTurn(r.Context(), func(ctx context.Context, tx pgx.Tx) (err error) {
		comment, lock, err = s.lockedCommentAllowingClosed(ctx, tx, r.PathValue("id"))
		return err
	})
	if err != nil {
		if core.Unaddressed(err) {
			core.WriteError(w, r, apicode.CommentNotFound, "comment not found")
			return
		}
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	if comment.DeletedAt != nil {
		var stored bool
		err := tx.QueryRow(r.Context(), `
			select exists (
				select from comment_deliveries
				where comment_id = $1 and target = coalesce($2, target) and attempt = $3::bigint
				  and (reply_id is not null or state = 'failed' and error = $4)
				  and (session_id = $5 or $6 and target = $7)
			)
		`, comment.ID, input.Target, input.Attempt, input.Error, actor.ID, roleReply.named, roleReply.route).Scan(&stored)
		if err == nil && !stored {
			err = core.DeletedPostError(refs.ItemComment)
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	var plan commentReplyPlan
	if input.Body != nil && comment.DeletedAt == nil {
		if plan, err = s.planCommentReply(r.Context(), tx, actor, comment, *input.Body, input.ReplyToBlock, input.Quote, input.Occurrence); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	targets, err := mentionTargets(r.Context(), tx, comment.ID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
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

	if !core.FitsIntegerColumn(input.Attempt) {
		core.WriteError(w, r, apicode.CommentNotFound, "comment delivery not found")
		return
	}
	var requestedBy *model.Actor
	attempt, err := conversationkit.ScanCommentDelivery(tx.QueryRow(r.Context(), `
		select `+inboxsql.CommentDeliveryColumns+`, requested_by
		from comment_deliveries where comment_id = $1 and target = $2 and attempt = $3 for update
	`, comment.ID, target, input.Attempt), &requestedBy)
	if err != nil {
		if core.Unaddressed(err) {
			core.WriteError(w, r, apicode.CommentNotFound, "comment delivery not found")
			return
		}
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
	intentNamesActor := false
	if attempt.SessionID == nil && attempt.State == model.DeliveryStatePending {
		if named, ok := strings.CutPrefix(attempt.Target, "session:"); ok && named == actor.ID {
			if err := tx.QueryRow(r.Context(), `
				select exists (
					select 1 from delivery_intents
					where post_kind in ('comment', 'message', 'broadcast') and post_id = $1 and target = $2
					  and attempt = $3 and addressee = $4
				)
			`, comment.ID, attempt.Target, input.Attempt, actor.ID).Scan(&intentNamesActor); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
		}
	}
	if !AttemptIsFor(core.Deref(attempt.SessionID), actor.ID) && !intentNamesActor && !roleReply.Allows(attempt.Target) {
		core.WriteError(w, r, apicode.ReplyForbidden, replyForbiddenSession)
		return
	}
	session := s.answeredBy(attempt.Target, core.Deref(attempt.SessionID), attempt.State, actor.ID)
	if attempt.ReplyID != nil {
		reply, err := conversationkit.Of(s.Server).LoadComment(r.Context(), tx, *attempt.ReplyID)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err := conversationkit.HydrateCommentReplyBlocks(r.Context(), tx, actor, &reply); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err := tx.Commit(r.Context()); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		routing.WriteJSON(w, http.StatusOK, reply)
		return
	}
	if attempt.State == "failed" && input.Error != nil {
		if attempt, err = timedCommentAttempt(r.Context(), tx, attempt); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err := tx.Commit(r.Context()); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		routing.WriteJSON(w, http.StatusOK, attempt)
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
		if err := tx.Commit(r.Context()); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		s.Publish(r.Context(), event)
		routing.WriteJSON(w, http.StatusOK, attempt)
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
	var reply model.Comment
	nodeKind, nodeAddress := plan.stored.RowNode()
	quote, occurrence := conversationkit.ReplyQuote(plan.replyBlock)
	if err := store.RunWrite(r.Context(), tx, func(b *store.WriteBatch) error {
		if !plan.stored.Unprojected {
			graphstore.QueueNodes(b, plan.stored.Written)
		}
		b.Queue("", `
			insert into comments (id, issue_key, artifact_id, author, body, reply_to, ask_id, turn, replies_to_block,
			                      replies_to_quote, replies_to_occurrence, answers, node_kind, node_address, created_at)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
			returning `+inboxsql.CommentColumns+`
		`, plan.id, comment.IssueKey, comment.ArtifactID, author, *input.Body, plan.thread.ReplyTo, plan.thread.AskID, turn,
			plan.thread.ReplyBlock.NodeID(), quote, occurrence, plan.thread.Answers, nodeKind, nodeAddress, plan.createdAt).QueryRow(func(row pgx.Row) error {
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
	receipted := replyOwesReceipt(attempt.State, pinnedKept)
	if _, err := tx.Exec(r.Context(), `
		update comment_deliveries set reply_id = $4, state = 'sent', error = null, session_id = nullif($5, ''),
		    claimed_at = case when $6 then null else claimed_at end
		where comment_id = $1 and target = $2 and attempt = $3
	`, comment.ID, attempt.Target, input.Attempt, reply.ID, session, receipted); err != nil {
		s.WriteHandlerError(w, r, err)
		return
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
		receipt := commentDeliveryReceipt(comment, replyReceiptActor(requestedBy, comment.Author), sent)
		return s.queueReplyReceipt(b, receipt, model.IntentPostComment, comment.ID, attempt.Target, attempt.Attempt,
			func(written model.Event) { receipts = append(receipts, written) })
	}); err != nil {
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
	routing.WriteJSON(w, http.StatusCreated, conversationkit.CommentWriteResponse{ShapedComment: texttrees.NewShapedComment(reply, texttrees.Wanted(r)), AskWaitingOn: waitingOn})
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
	b *store.WriteBatch, receipt model.Event, postKind, postID, target string, attempt int, appended func(model.Event),
) error {
	if err := s.Deps.Events.QueueAppend(b, receipt, appended); err != nil {
		return err
	}
	queueIntentReceipt(b, postKind, postID, target, attempt)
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
		FromKind: answered.itemKind, FromID: answered.itemID, Kind: graphstore.TupleDeliveredTo,
		ToKind: graphstore.KindSession, ToID: session,
		At: at, Who: actor, SourceEvent: event, Asserted: true,
	}})
	return nil
}
