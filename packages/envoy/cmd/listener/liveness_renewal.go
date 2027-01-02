package main

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const livenessRenewalPattern = "POST /v1/sessions/renew"

type livenessRenewalRequest struct {
	SessionID         string                  `json:"session_id"`
	ClientInstanceID  string                  `json:"client_instance_id"`
	RegistrationProof string                  `json:"registration_proof"`
	HolderEpochs      map[string]uint64       `json:"holder_epochs"`
	Dir               string                  `json:"dir"`
	Title             string                  `json:"title"`
	Capabilities      []string                `json:"capabilities"`
	Host              string                  `json:"host"`
	MachineLabel      string                  `json:"machine_label"`
	TmuxPlace         *listenerwire.TmuxPlace `json:"tmux_place"`
	Plugin            string                  `json:"plugin"`
	PluginVersion     string                  `json:"plugin_version"`
}

func livenessRenewalHandler(d *listenerDeps, machineID string, logger *logging.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body livenessRenewalRequest
		if !decodeAPIBody(w, r, &body) {
			return
		}
		body.SessionID = strings.TrimSpace(body.SessionID)
		body.ClientInstanceID = strings.TrimSpace(body.ClientInstanceID)
		if body.ClientInstanceID == "" || !native.ValidNativeSessionID(body.SessionID) {
			writeJSONError(w, http.StatusBadRequest, "a session id and client instance are required", "session_id", "client_instance_id")
			return
		}
		if _, err := native.PresenceKey(body.SessionID, body.ClientInstanceID); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error(), "client_instance_id")
			return
		}
		if refusal := sessionNotBound(r, logger, body.SessionID); refusal != "" {
			writeJSONError(w, http.StatusForbidden, refusal, "session_id")
			return
		}
		ctx, cancel := clock.WithShownTimeout(d.clk(), r.Context(), listenerSendRequestBudget)
		defer cancel()
		entry, found, err := d.sessions.ReadEntry(ctx, body.SessionID)
		if err != nil {
			writeSessionMutationError(ctx, w, err)
			return
		}
		known, recorded, err := d.known.ReadMoveRegistration(ctx, body.SessionID)
		if err != nil && !errors.Is(err, session.ErrKnownSessionsUnavailable) {
			writeSessionMutationError(ctx, w, err)
			return
		}
		if !found && err != nil {
			writeSessionMutationError(ctx, w, err)
			return
		}
		if !found && !recorded {
			writeJSONError(w, http.StatusNotFound, "the session has no registration to renew")
			return
		}
		if !renewalAuthorized(r, entry, found, known, recorded, body.RegistrationProof) {
			writeSessionMutationError(ctx, w, errRegistrationContinuity)
			return
		}
		projects := known.ScopeProjects()
		if found {
			projects = entry.Projects
		}
		caller, bound := brokerCaller(r)
		if bound && slices.ContainsFunc(projects, func(project string) bool {
			return !slices.Contains(caller.Projects, project)
		}) {
			writeJSONError(w, http.StatusForbidden, "the credential no longer admits every project in the registration. To renew it, register again with the current project scope")
			return
		}
		hidden, err := d.privateProjects.holdOf(r).hides(projects)
		if err != nil {
			writeSessionMutationError(ctx, w, err)
			return
		}
		if edge := edgeScopeOf(r, d.repositories); hidden || edge != nil && !edge.serves(projects) {
			writeJSONError(w, http.StatusNotFound, "the session has no registration to renew")
			return
		}
		var renewedAt int64
		if found {
			renewedAt, err = d.sessions.RenewWithin(ctx, body.SessionID, func(stored session.SessionEntry) bool {
				if stored.ClientInstanceID != body.ClientInstanceID || stored.AdmissionToken != entry.AdmissionToken ||
					stored.BrokerToken != entry.BrokerToken || !stored.TokenProjects().Same(entry.TokenProjects()) {
					return false
				}
				entry = stored
				return true
			}, nil)
			if err != nil {
				writeSessionMutationError(ctx, w, err)
				return
			}
			if renewedAt == 0 {
				writeJSONError(w, http.StatusNotFound, "this process has no registration to renew")
				return
			}
		}
		matched, serviceHolder, superseded, err := d.renewClaimLiveness(ctx, r, body, renewedAt)
		if err != nil {
			writeSessionMutationError(ctx, w, err)
			return
		}
		if len(superseded) != 0 {
			writeJSON(w, http.StatusConflict, struct {
				Error        string                           `json:"error"`
				RoleRefusals []listenerwire.RoleEffectRefusal `json:"role_refusals"`
			}{
				Error:        store.ErrLivenessSuperseded.Error(),
				RoleRefusals: superseded,
			})
			return
		}
		if serviceHolder && !found {
			entry = presentEntry(listenerwire.SubscribeRequest{
				SessionID: body.SessionID, ClientInstanceID: body.ClientInstanceID, Dir: body.Dir, Title: body.Title,
				Capabilities: body.Capabilities, Host: body.Host, MachineLabel: body.MachineLabel,
				TmuxPlace: body.TmuxPlace, Plugin: body.Plugin, PluginVersion: body.PluginVersion,
			}, machineID)
		}
		if found || serviceHolder {
			err := d.presence.renewed(ctx, entry)
			if errors.Is(err, errNoPresenceToRenew) {
				if serviceHolder {
					writeJSONError(w, http.StatusNotFound, err.Error())
					return
				}
			} else if err != nil {
				writeSessionMutationError(ctx, w, err)
				return
			}
		}
		if !found && !matched && !serviceHolder {
			writeJSONError(w, http.StatusNotFound, "this process has no registration or role to renew")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func renewalAuthorized(r *http.Request, entry session.SessionEntry, found bool, known session.KnownSession, recorded bool, proof string) bool {
	caller, bound := brokerCaller(r)
	principal := requestPrincipal(r)
	if found && entry.BrokerToken != bound {
		return false
	}
	if !recorded {
		return found && bound && entry.NamesKey(caller.KeyThumbprint)
	}
	if !known.ScopeRecorded() || known.Principal != principal {
		return false
	}
	broker, credentialRecorded := known.ScopeCredential()
	if credentialRecorded && broker != bound || !bound && known.KeyThumbprint != "" {
		return false
	}
	if !found && !credentialRecorded && known.KeyThumbprint == "" {
		return false
	}
	if !bound {
		return !found || entry.OwnerFor(principal, "") == session.OwnerCaller || entry.OwnerFor(principal, "") == session.OwnerNone
	}
	return caller.KeyThumbprint != "" && known.KeyThumbprint != "" &&
		(caller.KeyThumbprint == known.KeyThumbprint || known.ProvesRegistration(proof)) &&
		(!found || entry.NamesKey(known.KeyThumbprint))
}

func (d *listenerDeps) renewClaimLiveness(ctx context.Context, r *http.Request, body livenessRenewalRequest, renewedAt int64) (matched, serviceHolder bool, superseded []listenerwire.RoleEffectRefusal, err error) {
	epochs, names := statedEpochs(body.HolderEpochs)
	rule := d.roleRuleOf(r)
	if err := epochs.JudgeableBy(rule); err != nil {
		return false, false, nil, err
	}
	var replaced []string
	for _, role := range slices.Sorted(maps.Keys(epochs)) {
		if rule != nil {
			allowed, err := rule(role)
			if err != nil {
				return false, false, nil, err
			}
			if !allowed {
				continue
			}
		}
		var renewed bool
		var err error
		side := d.sides.of(role)
		if side.listener() {
			renewed, err = d.registry.RenewClaimLiveness(ctx, role, body.SessionID, body.ClientInstanceID, epochs[role], renewedAt)
			matched = matched || renewed
		} else {
			renewed, err = d.serviceHoldsRenewedRole(ctx, r, side, role, body.SessionID, body.ClientInstanceID, epochs[role])
			serviceHolder = serviceHolder || renewed
		}
		switch {
		case errors.Is(err, store.ErrLivenessSuperseded):
			replaced = append(replaced, role)
		case err != nil:
			return false, false, nil, err
		}
	}
	return matched, serviceHolder, roleEffectRefusals(replaced, names), nil
}

func (d *listenerDeps) serviceHoldsRenewedRole(ctx context.Context, r *http.Request, side roleSide, role, sessionID, process string, epoch uint64) (bool, error) {
	caller, err := d.callerFor(r, role, side, sessionID, process)
	if err != nil {
		return false, err
	}
	read, err := d.leaseAtService(ctx, &caller, role)
	if errors.Is(err, errRoleNotAllowed) {
		return false, nil
	}
	if err != nil || read.Holder == nil || read.Holder.HandedBack ||
		read.Holder.Session != sessionID || read.Holder.ClientInstanceID != process {
		return false, err
	}
	if read.HolderEpoch != epoch {
		return false, store.ErrLivenessSuperseded
	}
	return true, nil
}
