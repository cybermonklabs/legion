package conversations

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/listenerwire"
)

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
	project            string
	private            bool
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
		return listenerwire.NoLoginForPost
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
	input.DirectSend, input.Project, input.Private = d.directSend, d.project, d.private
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

const receiptTimeoutText = contracts.ReceiptTimeoutCause

const storeUnconfirmedText = contracts.StoreUnconfirmedCause
