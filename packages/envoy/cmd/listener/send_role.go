// A send marked with the role it is sent for: whose mark the send route takes, and how it hands
// off or keeps a send whose role moved before it arrived.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
)

// refuseRoleMark answers a send carrying role, before anything is read, when the mark is not
// taken: from any caller but Dispatch's own principal it is the 403 naming the field
// (dispatchFieldRefusal), and a role no claim can name is the 400 naming it. It reports whether it
// answered; a send with no role is never answered here.
func refuseRoleMark(w http.ResponseWriter, r *http.Request, d *listenerDeps, record *requestRecord, role string) bool {
	if role == "" {
		return false
	}
	if refusal := dispatchFieldRefusal(r, d.dispatchPrincipal, "role"); refusal != "" {
		record.refuse(w, http.StatusForbidden, outcomeCapabilityRefused, refusal, "role")
		return true
	}
	if !roles.Valid(role) {
		record.refuse(w, http.StatusBadRequest, outcomeInvalidRequest, fmt.Sprintf("role %q is no role a claim can name", role), "role")
		return true
	}
	return false
}

// answerRoleSend answers a marked send whose target does not hold the role. The send route
// already read the claim from the role bucket (readRoleClaimHolder). A claim naming another
// session, or none, is a role that moved between Dispatch's resolution and this send, and the
// message is the role's (handOffOrKeepRoleSend). A claim naming a session is resolved first from
// the buckets' stream leaders alone (resolveRoleHolderFromLeaders, within the send's window),
// since a miss hands the message to the daemon of the role's stopped agent; a resolution that
// failed is answered as a claim read that failed is (refuseRoleClaimRead), with no wake reported
// and nothing handed off or kept. The message is kept for the session
// that holds the role live, and with no live holder it is handed to the daemon of the role's
// newest Legion session or kept for the role's next live holder, as a role publish that finds
// no live holder is, or, naming no source session and asking for no keep time, refused 404 with
// nothing kept, as such a publish is -
// unless the send asked connected_only, for a session running now, which is the 409 a stopped
// target gives, with nothing kept or handed off, since a message kept for the role would reach
// another session at a later time. sender is who the request speaks for, which decides how much
// of a copy the stream or the kept lane already held the answer may carry
// (handOffOrKeepRoleSend, keepRoleSend).
func answerRoleSend(ctx context.Context, r *http.Request, w http.ResponseWriter, d *listenerDeps, record *requestRecord, charge *senderCharge, item *contracts.Envelope, sender requestSender, request listenerwire.SendRequest, target, holder string, keep bus.Keep) *keyedRepeat {
	if request.ConnectedOnly {
		refuseConnectedRoleMiss(w, record, item.Role)
		return nil
	}
	var result roles.Resolution
	if holder == "" {
		result = roles.Resolution{State: roles.Unclaimed}
	} else {
		var err error
		result, err = resolveRoleHolderFromLeaders(ctx, d, item.Role)
		if err != nil {
			refuseRoleClaimRead(w, record, item.Role, err)
			return nil
		}
	}
	return handOffOrKeepRoleSend(ctx, r, w, d, record, charge, item, sender, request, target, keep, result)
}

// resolveMarkedKeepSend checks the leaders when the session read did not find a marked keep
// send's target live. It returns the resolution and true if the target still holds the role and
// is live, so the ordinary send can go on, carrying the holder epoch of the claim that resolution
// read (item.HolderEpoch). Otherwise it answers the request and returns false.
func resolveMarkedKeepSend(ctx context.Context, r *http.Request, w http.ResponseWriter, d *listenerDeps, record *requestRecord, charge *senderCharge, item *contracts.Envelope, sender requestSender, request listenerwire.SendRequest, target string, keep bus.Keep) (roles.Resolution, *keyedRepeat, bool) {
	result, err := resolveRoleHolderFromLeaders(ctx, d, item.Role)
	if err != nil {
		refuseRoleClaimRead(w, record, item.Role, err)
		return roles.Resolution{}, nil, false
	}
	targetHoldsRole := result.Holder == target
	switch {
	case targetHoldsRole && result.State == roles.Live:
		item.HolderEpoch = envelopeHolderEpoch(result.HolderEpoch)
		return result, nil, true
	case request.ConnectedOnly && targetHoldsRole:
		refuseConnectedRoleStopped(w, record, item.Role)
	case request.ConnectedOnly:
		refuseConnectedRoleMiss(w, record, item.Role)
	default:
		return roles.Resolution{}, handOffOrKeepRoleSend(ctx, r, w, d, record, charge, item, sender, request, target, keep, result), false
	}
	return roles.Resolution{}, nil, false
}

// connectedRoleSendRefusalSuffix tells a connected-only sender that a refused send keeps nothing.
const connectedRoleSendRefusalSuffix = ", and a send that asks for a running session keeps nothing"

// refuseConnectedRoleMiss answers a connected-only marked send whose target does not hold the
// role, without keeping, handing off or waking the role.
func refuseConnectedRoleMiss(w http.ResponseWriter, record *requestRecord, role string) {
	record.refuse(w, http.StatusConflict, outcomeSessionStopped,
		fmt.Sprintf("the session no longer holds role %s"+connectedRoleSendRefusalSuffix, role))
}

// refuseConnectedRoleStopped answers a connected-only marked send whose target holds the role
// but is not live, without keeping, handing off or waking the role.
func refuseConnectedRoleStopped(w http.ResponseWriter, record *requestRecord, role string) {
	record.refuse(w, http.StatusConflict, outcomeSessionStopped,
		fmt.Sprintf("the session holding role %s is not live"+connectedRoleSendRefusalSuffix, role))
}

// refuseRoleClaimRead answers a read of a role's claim that failed, as GET /v1/roles/<role>
// answers it: a claim record no read can decode (store.ErrMalformedRoleClaim) is the 500 that
// names it, and any other failure - a read that did not answer within its cap or
// sendRequestBudget among them - the bus-unavailable 503, or the 413 or 400 a refused key gets
// (requestRecord.refuseBusUnavailable). The send route's claim read, its resolution of the holder
// and the publish route's first resolution (roleSend.unresolved) are answered alike.
func refuseRoleClaimRead(w http.ResponseWriter, record *requestRecord, role string, err error) {
	if errors.Is(err, store.ErrMalformedRoleClaim) {
		record.refuseRoleClaimUnreadable(w, role, err)
		return
	}
	record.refuseBusUnavailable(w, err)
}

// dispatchFieldRefusal is why a request carrying field, a field the listener takes from Dispatch
// alone, is refused, or "" for one this listener takes it from: a request whose identity token
// proved dispatchPrincipal, Dispatch's own (ENVOY_DISPATCH_PRINCIPAL, verifiedPrincipal). Four
// fields are taken so. A send's role mark (listenerwire.SendRequest.Role) decides who receives
// the message once the role moves - the listener copies a marked message to the role's next
// holder, and keeps one whose role moved before it arrived. A role publish's Dispatch post
// (listenerwire.PublishRequest.DispatchPost, refuseDispatchPost) has the listener keep a message
// that names no source session and tell Dispatch the end of its copy's keep window, which
// settles a person's delivery attempt. A keep_for (parseKeepFor) asks the listener to keep a
// role copy for a chosen window and tell Dispatch its end by the send's dedupe key, even when
// it names no post or source session; a Legion daemon's own token may ask for one too. A send's
// source dispatch (sendHandler) has the session read the message as Dispatch's own delivery, a
// person's message or comment among them. So each is taken on Dispatch's verified identity (and a
// keep_for on a Legion daemon's own token too, which makes no message Dispatch's), never on what
// the body, the caller's own word, says of who sent it. Every other caller is refused: a session's
// broker token, the shared token, another service's identity token, no credential, and any caller
// of a listener that names no Dispatch principal.
func dispatchFieldRefusal(r *http.Request, dispatchPrincipal, field string) string {
	if dispatchPrincipal == "" {
		return field + " is taken from Dispatch's own principal alone, and this listener names none (ENVOY_DISPATCH_PRINCIPAL)"
	}
	if principal := verifiedPrincipal(r); principal != dispatchPrincipal {
		if principal == "" {
			return field + " is taken from Dispatch's own principal alone, and this request's credential proves no principal"
		}
		return fmt.Sprintf("%s is taken from Dispatch's own principal alone, and this request's credential proves %s", field, principal)
	}
	return ""
}

// keepForField names the request field that lets Dispatch or a Legion daemon set a kept role copy's
// window.
const keepForField = "keep_for"

// parseKeepFor reads a nonempty keep time from Dispatch's verified principal or a Legion daemon's
// own broker token (daemonCaller) alone: the daemon's notice core keeps no message of its own, and
// asks Envoy to keep each notice for its recipient's next holder for the time the core waits on it.
// role is the role the request is for, the lane of a role publish or a send's role mark, and empty
// for any other request. It checks the caller first, then that the request is for a role, then
// that a daemon's role is one of its own project's (roleNameOfProjects), and last that the
// duration is in whole minutes from one minute through maxRoleKeepWindow, and for a daemon's token
// through roleKeepWindow, Envoy's one-hour keep, which the daemon's notice core waits on.
// It reports whether it refused the request; zero without a refusal leaves the default window.
func parseKeepFor(w http.ResponseWriter, r *http.Request, d *listenerDeps, record *requestRecord, raw, role string) (time.Duration, bool) {
	if raw == "" {
		return 0, false
	}
	refusal := dispatchFieldRefusal(r, d.dispatchPrincipal, keepForField)
	fromDispatch := refusal == ""
	if !fromDispatch && !daemonCaller(r) {
		record.refuse(w, http.StatusForbidden, outcomeCapabilityRefused,
			refusal+"; a Legion daemon's own broker token may send it too, and this request's credential is not one", keepForField)
		return 0, true
	}
	if role == "" {
		record.refuse(w, http.StatusBadRequest, outcomeInvalidRequest, keepForField+" requires a role publish or a role-marked send", keepForField)
		return 0, true
	}
	most := maxRoleKeepWindow
	if !fromDispatch {
		most = roleKeepWindow
		caller, _ := brokerCaller(r)
		if _, own := roleNameOfProjects(role, caller.Projects); !own {
			record.refuse(w, http.StatusForbidden, outcomeCapabilityRefused,
				fmt.Sprintf("%s is taken from a Legion daemon's token for a role of its own project, %s, alone, and role %s is not one", keepForField, strings.Join(caller.Projects, ", "), role), keepForField)
			return 0, true
		}
	}
	keepFor, ok := bus.ParseKeepFor(raw)
	if !ok || keepFor > most {
		record.refuse(w, http.StatusBadRequest, outcomeInvalidRequest,
			fmt.Sprintf("%s must be a Go duration in whole minutes from %s to %s", keepForField, time.Minute, most), keepForField)
		return 0, true
	}
	return keepFor, false
}

// handOffOrKeepRoleSend answers a marked send when the target no longer holds the role or is
// not live. result is the role's holder as its caller resolved it from the buckets' stream
// leaders (answerRoleSend, resolveMarkedKeepSend), and the answers below name the holder it read.
//
// A role that a session holds live is that holder's, whether its issue is finished or not: the
// session that took the role over - a person's resumed or forked session among them (#4387's
// takeover) - reads the message, so it is kept (keepRoleSend), whose keep hands the role's kept
// lane to that holder at once, and nothing is handed off.
//
// A role with no live holder - no claim, or a claim whose holder is not live - is answered as the
// publish route answers a send to such a role (roleSend.noHolder). A Legion role whose newest
// session's daemon answers for it, whether its issue has left the workflow or not and whether or
// not the daemon released that session's idle issue pod, takes the message through that daemon
// (handOffForRequest on the role token, under the conditions handOffToLegion's comment names),
// answered 200 as the send route answers a send it handed off, with the one answer both build
// (handedOffSendResponse): the envelope handed off, that session as recipient, recipient_state
// gone, and for a repeat whose hand-off the stream already held, that hand-off's envelope, with
// duplicate where it is another request's (answerHandedOff). Dispatch marks a role's message
// it sends to that stopped session whenever its recheck of the session pinned on the attempt
// finds the listener's own record of it, a known-session record among them, which names no
// registry redirect (mentionResolutionFor, resolveDeliveryTarget in internal/dispatch/api), so
// this is where such a message reaches the daemon. A body that carried "handoff": false is never
// handed off. A hand-off whose publish failed is the bus-unavailable 503, which the sender retries
// under the same key, and the hand-off's MsgId stores that message once. The hand-off costs the
// sender what its publish stored (senderCharge.published), and raises no wake report: the daemon
// decides what wakes the agent. Every other role's message - a role the registry holds no entry
// for, a project that does not answer - is kept (keepRoleSend), but one that names no source
// session and asks for no keep time (bus.KeptCopyUnanswered) would end its keep window with no
// dead letter and no expiry notice to anyone. It keeps nothing and is answered the 404 a role
// publish that names neither gets from a role with no live holder (roleSend.noHolder), recorded
// role_no_source_session (requestRecord.refuseRoleSendNoSourceSession), with the resolution's
// reason and holder fields and the code listenerwire.CodeRoleNotKept. A message for a role
// that a session holds live is kept for that holder whether or not it names a source session,
// as above, and so is one that names one, which the walk sends a dead letter when its keep
// window ends. A send that asks for a keep time is owed an expiry notice to Dispatch instead.
//
// Every message that is kept raises the role's wake report once its keep is decided, marked kept
// when the copy is stored (keepRoleSend, reportRoleWake): a role released with its pod is brought
// back only by the wake, a role with no claim is started only by a kept one, and the daemons decide
// what a wake of a role whose holder is live means, acting on it only for a released claim of
// their own or an unclaimed role of their own issue's task. The wake costs the sender one
// (senderCharge). Before the keep the route asks whether the bus would refuse the keep before it
// sent anything, because the deployed stream does not capture the role's kept lane, as a read of
// its subjects made for the request confirms (keptLaneRefusal, with the request's ctx), and answers
// such a refusal the not-sent 503 recorded subject_not_deployed, with no wake reported and nothing
// kept or charged. A send refused for naming no source session raises the wake too, not marked
// kept, as the publish route's refusal does: the wake brings back a released pod, and Dispatch's
// next send of the attempt reaches it once it has claimed the role again.
func handOffOrKeepRoleSend(ctx context.Context, r *http.Request, w http.ResponseWriter, d *listenerDeps, record *requestRecord, charge *senderCharge, item *contracts.Envelope, sender requestSender, request listenerwire.SendRequest, target string, keep bus.Keep, result roles.Resolution) *keyedRepeat {
	if result.State != roles.Live {
		handed, repeat, duplicate, err := d.handoff.handOffForRequest(ctx, legionHandoffTarget{
			roleToken: item.Role, stampSender: true,
			optedOut: optedOutOfHandoff(request.MessageBody), msgID: keyedSendMsgID(*item, request.IdempotencyKey),
		}, record, sender, item)
		if err != nil {
			record.refuseBusUnavailable(w, err)
			return nil
		}
		if repeat != nil {
			return repeat
		}
		if handed != nil {
			record.accept(w, handedOffSendResponse(ctx, r, d, *item, request.ExpectsReply, handed, duplicate))
			return nil
		}
		if bus.ClassifyKeptCopyFor(*item, keep.For) == bus.KeptCopyUnanswered {
			reportRoleWake(d, d.delivery.logger, item.Role, false)
			charge.woke()
			record.refuseRoleSendNoSourceSession(w, item.Role, result)
			return nil
		}
	}
	if refusal := keptLaneRefusal(ctx, *d.delivery, item.Role, keep.For); refusal != nil {
		record.refuseBusUnavailable(w, refusal)
		return nil
	}
	charge.woke()
	keepRoleSend(w, d, record, charge, item, sender, target, result.Holder, request.ExpectsReply, keep)
	return nil
}

// keepRoleSend keeps item, a send marked with its role whose target no longer holds the role or
// is not live, for the role's next live holder, with the keep the publish route's role
// send takes (keepForNextHolder), which also hands the role's kept lane to whoever holds the role
// now: a live holder that took the role while the send was on its way receives it at once. The
// copy carries no holder_epoch (storeKeptRoleCopy): the walk's forward of it carries the epoch of
// the claim the walk reads. It
// answers the 202 listenerwire.KeptSendResponse with the copy the lane holds, which the record's
// line names too, as the publish route's kept answer does (roleSend.kept): whole for its own
// sender, and for anyone else the key-taken answer or the envelope this send built
// (requestSender.answer), with duplicate where it is another request's copy, and its expects_reply
// the answered envelope's (expectsReplyAnswer). A copy the keep stored costs the sender one; one
// the lane already held inside its keep window costs nothing (senderCharge). A keep that stored
// nothing is the bus-unavailable 503, which the sender retries under the same key, and the lane stores that
// message once (bus.KeptMsgID); a keep whose publish went unacknowledged may have stored the copy,
// so its 503 says so (writeBusUnavailable, listenerwire.CodeMaybeStored) and it costs the sender
// as a stored one. A keep whose publish the bus refused before it sent anything, because the
// deployed stream does not capture the role's kept lane, as a read of its subjects made for the
// keep's publish confirms (bus.ErrSubjectNotDeployed), is the not-sent 503 recorded
// subject_not_deployed, and costs nothing, the wake reported before it included. A keep whose
// publish reached JetStream over the listener's NATS connection, where no stream answered it
// because the stream does not capture the lane and no such read confirmed that (keepUnanswered),
// stored nothing either: it is the bus-unavailable 503 with Retry-After: 1, never a text that says
// the stream does not capture the lane, and costs nothing, the wake included. Every other keep
// that failed costs the sender one, since the wake stands (senderCharge.keepFailed), one made
// while the listener has no NATS connection for the whole of the keep's window among them: its
// publish waits for a reconnect and sends nothing, and it is the bus-unavailable 503 with
// Retry-After: 1.
func keepRoleSend(w http.ResponseWriter, d *listenerDeps, record *requestRecord, charge *senderCharge, item *contracts.Envelope, sender requestSender, target, holder string, expectsReply json.RawMessage, keep bus.Keep) {
	kept, err := keepForNextHolder(*d.delivery, item.Role, *item, keep)
	reportRoleWake(d, d.delivery.logger, item.Role, err == nil)
	if err != nil {
		charge.keepFailed(err)
		record.refuseBusUnavailable(w, fmt.Errorf("the kept lane of role %s did not store the message: %w", item.Role, err))
		return
	}
	if kept.repeat {
		charge.forgive()
	} else {
		charge.stored()
	}
	duplicate := record.answerStored(item, kept.item, sender)
	record.holder = holder
	record.acceptWith(w, http.StatusAccepted, listenerwire.KeptSendResponse{
		Envelope:     *item,
		ExpectsReply: expectsReplyAnswer(expectsReply, item.ExpectsReply),
		Recipient:    target,
		Holder:       holder,
		Kept:         true,
		KeptUntil:    kept.until,
		Duplicate:    duplicate,
	})
}
