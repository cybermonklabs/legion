package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/rolelease"
)

func refuseRoleMark(w http.ResponseWriter, r *http.Request, d *listenerDeps, record *requestRecord, role string, arrived time.Time) bool {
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
	budget, cancelBudget := d.clk().WithDeadline(r.Context(), arrived.Add(listenerSendRequestBudget))
	defer cancelBudget()
	ctx, cancel := clock.WithShownDeadline(budget)
	defer cancel()
	side, err := d.sides.route(ctx, rolelease.ActMessage, role, false)
	d.sides.reached(rolelease.ActMessage, side)
	if side.service() {
		err = d.sides.away(role, roleDispatchLate)
	}
	if err != nil {
		record.refuseBusUnavailable(w, err)
	}
	return err != nil
}

func answerRoleSend(ctx context.Context, r *http.Request, w http.ResponseWriter, d *listenerDeps, record *requestRecord, charge *senderCharge, item *contracts.Envelope, sender requestSender, request listenerwire.SendRequest, target, holder, keyed string, keep bus.Keep) *keyedRepeat {
	if request.ConnectedOnly {
		refuseConnectedRoleMiss(w, record, item.Role)
		return nil
	}
	var result roles.Resolution
	if holder == "" {
		result = roles.Resolution{State: roles.Unclaimed}
	} else {
		var err error
		result, err = resolveHere(ctx, d, item.Role, false)
		if err != nil {
			refuseRoleClaimRead(w, record, item.Role, err)
			return nil
		}
	}
	return handOffOrKeepRoleSend(ctx, r, w, d, record, charge, item, sender, request, target, keyed, keep, result)
}

func resolveMarkedKeepSend(ctx context.Context, r *http.Request, w http.ResponseWriter, d *listenerDeps, record *requestRecord, charge *senderCharge, item *contracts.Envelope, sender requestSender, request listenerwire.SendRequest, target, keyed string, keep bus.Keep) (roles.Resolution, *keyedRepeat, bool) {
	result, err := resolveHere(ctx, d, item.Role, false)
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
		return roles.Resolution{}, handOffOrKeepRoleSend(ctx, r, w, d, record, charge, item, sender, request, target, keyed, keep, result), false
	}
	return roles.Resolution{}, nil, false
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

func handOffOrKeepRoleSend(ctx context.Context, r *http.Request, w http.ResponseWriter, d *listenerDeps, record *requestRecord, charge *senderCharge, item *contracts.Envelope, sender requestSender, request listenerwire.SendRequest, target, keyed string, keep bus.Keep, result roles.Resolution) *keyedRepeat {
	if result.State != roles.Live {
		handed, repeat, err := d.handoff.handOffForRequest(ctx, legionHandoffTarget{
			roleToken: item.Role, stampSender: true,
			checkFinishedBody: d.stampedTooLarge,
			optedOut:          optedOutOfHandoff(request.MessageBody), msgID: keyed,
		}, record, sender, item)
		if err != nil {
			record.refuseBusUnavailable(w, err)
			return nil
		}
		if answerStoredHandoff(ctx, r, w, d, record, item, sender, request.ExpectsReply, repeat) {
			return nil
		}
		if repeat != nil {
			return repeat
		}
		if handed != nil {
			record.accept(w, handoffSendResponse(*item, request.ExpectsReply, handed.TargetSession, false))
			return nil
		}
		if !roleKeepable(item.Role, result) {
			record.refuse(w, http.StatusBadRequest, outcomeInvalidRequest,
				"no session holds the role, and no session can claim it: "+roles.ClaimRefusal(item.Role), "role")
			return nil
		}
		if bus.ClassifyKeptCopyFor(*item, keep.For) == bus.KeptCopyUnanswered {
			reportRoleWake(d, d.delivery.logger, item.Role, false)
			charge.woke()
			record.refuseRoleSendNoSourceSession(w, item.Role, result)
			return nil
		}
	}
	if err := d.keptForwardTooLarge(*item); err != nil {
		record.refuseBusUnavailable(w, err)
		return nil
	}
	if refusal := keptLaneRefusal(ctx, *d.delivery, item.Role, keep.For); refusal != nil {
		record.refuseBusUnavailable(w, refusal)
		return nil
	}
	keepRoleSend(w, d, record, charge, item, sender, target, result.Holder, request.ExpectsReply, keep)
	return nil
}

func keepRoleSend(w http.ResponseWriter, d *listenerDeps, record *requestRecord, charge *senderCharge, item *contracts.Envelope, sender requestSender, target, holder string, expectsReply json.RawMessage, keep bus.Keep) {
	if err := d.sides.serves(item.Role); err != nil {
		record.refuseBusUnavailable(w, err)
		return
	}
	keep.On = d.sides.widestCondition()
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
