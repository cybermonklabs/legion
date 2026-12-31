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

func refuseRoleMark(w http.ResponseWriter, r *http.Request, d *listenerDeps, record *requestRecord, role string) bool {
	if role == "" {
		return false
	}
	if refusal := d.dispatchFieldRefusal(r, "role"); refusal != "" {
		record.refuse(w, http.StatusForbidden, outcomeCapabilityRefused, refusal, "role")
		return true
	}
	if !roles.Valid(role) {
		record.refuse(w, http.StatusBadRequest, outcomeInvalidRequest, fmt.Sprintf("role %q is no role a claim can name", role), "role")
		return true
	}
	return false
}

func answerRoleSend(ctx context.Context, w http.ResponseWriter, d *listenerDeps, record *requestRecord, charge *senderCharge, item *contracts.Envelope, sender requestSender, request listenerwire.SendRequest, target, holder string, keep bus.Keep) {
	if request.ConnectedOnly {
		refuseConnectedRoleMiss(w, record, item.Role)
		return
	}
	var result roles.Resolution
	if holder == "" {
		result = roles.Resolution{State: roles.Unclaimed}
	} else {
		var err error
		result, err = resolveRoleHolderFromLeaders(ctx, d, item.Role)
		if err != nil {
			refuseRoleClaimRead(w, record, item.Role, err)
			return
		}
	}
	handOffOrKeepRoleSend(ctx, w, d, record, charge, item, sender, request, target, keep, result)
}

func resolveMarkedKeepSend(ctx context.Context, w http.ResponseWriter, d *listenerDeps, record *requestRecord, charge *senderCharge, item *contracts.Envelope, sender requestSender, request listenerwire.SendRequest, target string, keep bus.Keep) (roles.Resolution, bool) {
	result, err := resolveRoleHolderFromLeaders(ctx, d, item.Role)
	if err != nil {
		refuseRoleClaimRead(w, record, item.Role, err)
		return roles.Resolution{}, false
	}
	targetHoldsRole := result.Holder == target
	switch {
	case targetHoldsRole && result.State == roles.Live:
		item.HolderEpoch = envelopeHolderEpoch(result.HolderEpoch)
		return result, true
	case request.ConnectedOnly && targetHoldsRole:
		refuseConnectedRoleStopped(w, record, item.Role)
	case request.ConnectedOnly:
		refuseConnectedRoleMiss(w, record, item.Role)
	default:
		handOffOrKeepRoleSend(ctx, w, d, record, charge, item, sender, request, target, keep, result)
	}
	return roles.Resolution{}, false
}

const connectedRoleSendRefusalSuffix = ", and a send that asks for a running session keeps nothing"

func refuseConnectedRoleMiss(w http.ResponseWriter, record *requestRecord, role string) {
	record.refuse(w, http.StatusConflict, outcomeSessionStopped,
		fmt.Sprintf("the session no longer holds role %s"+connectedRoleSendRefusalSuffix, role))
}

func refuseConnectedRoleStopped(w http.ResponseWriter, record *requestRecord, role string) {
	record.refuse(w, http.StatusConflict, outcomeSessionStopped,
		fmt.Sprintf("the session holding role %s is not live"+connectedRoleSendRefusalSuffix, role))
}

func refuseRoleClaimRead(w http.ResponseWriter, record *requestRecord, role string, err error) {
	if errors.Is(err, store.ErrMalformedRoleClaim) {
		record.refuseRoleClaimUnreadable(w, role, err)
		return
	}
	record.refuseBusUnavailable(w, unresolvedHolder(record.logger, role, err))
}

func (d *listenerDeps) legacyDispatchWriter(r *http.Request) bool {
	return d.legacyDispatchPrincipal != "" && verifiedPrincipal(r) == d.legacyDispatchPrincipal
}

func (d *listenerDeps) dispatchFieldRefusal(r *http.Request, field string) string {
	if d.legacyDispatchWriter(r) {
		return ""
	}
	return dispatchFieldRefusal(r, d.dispatchPrincipal, field)
}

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

const keepForField = "keep_for"

func parseKeepFor(w http.ResponseWriter, r *http.Request, d *listenerDeps, record *requestRecord, raw, role string) (time.Duration, bool) {
	if raw == "" {
		return 0, false
	}
	refusal := d.dispatchFieldRefusal(r, keepForField)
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

func handOffOrKeepRoleSend(ctx context.Context, w http.ResponseWriter, d *listenerDeps, record *requestRecord, charge *senderCharge, item *contracts.Envelope, sender requestSender, request listenerwire.SendRequest, target string, keep bus.Keep, result roles.Resolution) {
	if result.State != roles.Live {
		handed, duplicate, err := d.handoff.handOffForRequest(ctx, legionHandoffTarget{
			roleToken: item.Role, stampSender: true,
			checkFinishedBody: d.stampedTooLarge,
			optedOut:          optedOutOfHandoff(request.MessageBody),
		}, record, sender, item)
		if err != nil {
			record.refuseBusUnavailable(w, err)
			return
		}
		if handed != nil {
			record.accept(w, handedOffSendResponse(*item, request.ExpectsReply, handed, duplicate))
			return
		}
		if !roleKeepable(item.Role, result) {
			record.refuse(w, http.StatusBadRequest, outcomeInvalidRequest,
				"no session holds the role, and no session can claim it: "+roles.ClaimRefusal(item.Role), "role")
			return
		}
		if bus.ClassifyKeptCopyFor(*item, keep.For) == bus.KeptCopyUnanswered {
			reportRoleWake(d, d.delivery.logger, item.Role, false)
			charge.woke()
			record.refuseRoleSendNoSourceSession(w, item.Role, result)
			return
		}
	}
	if err := d.keptForwardTooLarge(*item); err != nil {
		record.refuseBusUnavailable(w, err)
		return
	}
	if refusal := keptLaneRefusal(ctx, *d.delivery, item.Role, keep.For); refusal != nil {
		record.refuseBusUnavailable(w, refusal)
		return
	}
	keepRoleSend(w, d, record, charge, item, sender, target, result.Holder, request.ExpectsReply, keep)
}

func keepRoleSend(w http.ResponseWriter, d *listenerDeps, record *requestRecord, charge *senderCharge, item *contracts.Envelope, sender requestSender, target, holder string, expectsReply json.RawMessage, keep bus.Keep) {
	if err := keptRoleAdmissionTooLarge(d.client, item.Role, *item, keep); err != nil {
		charge.keepFailed(err)
		record.refuseBusUnavailable(w, err)
		return
	}
	charge.woke()
	kept, err := keepForNextHolder(*d.delivery, item.Role, *item, keep)
	reportRoleWake(d, d.delivery.logger, item.Role, err == nil)
	if err != nil {
		charge.keepFailed(err)
		record.refuseBusUnavailable(w, fmt.Errorf("keep the message for role %s's next holder: %w", item.Role, err))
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
