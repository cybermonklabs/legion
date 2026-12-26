package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fold"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

type reportedReceivingKey struct{}

type reportedReceiving struct {
	credential session.ReceivingCredential
	prior      session.SessionEntry
}

func receivingCredential(r *http.Request) listenerwire.SessionCredential {
	caller, broker := brokerCaller(r)
	credential := listenerwire.SessionCredential{Person: fold.Login(caller.Person), Projects: registeringProjects(r), Broker: broker}
	if (caller.ProjectScope == ciphertoken.ProjectScopeNamed || caller.ResultsOnly) && len(caller.Projects) == 1 {
		credential.HeldTo = caller.Projects[0]
	}
	return credential
}

func (d *listenerDeps) reportReceiving(ctx context.Context, sessionID string, credential listenerwire.SessionCredential) (context.Context, error) {
	if d.sessionAccess == nil {
		return ctx, nil
	}
	prior, found, err := d.sessions.StoredByWriter(ctx, sessionID)
	if err != nil {
		return ctx, err
	}
	reported := reportedReceiving{credential: session.ReceivingCredential{Credential: credential.Clone()}, prior: prior}
	if held, known := prior.ReceivingCredential(); found && known && prior.Receiving.Settled && held.Equal(credential) {
		reported.credential.Settled = true
	} else {
		answer, err := d.sessionAccess.Request(ctx, bus.DispatchSessionAccessRequest{Session: sessionID, Credential: &credential})
		if err != nil {
			return ctx, err
		}
		if !answer.Allowed {
			return ctx, errors.New("the session's credential use was not committed")
		}
		reported.credential.Settled = answer.Settled
	}
	ctx = session.WithReceivingRegistration(ctx, prior, found)
	return context.WithValue(ctx, reportedReceivingKey{}, reported), nil
}

func receivingFromContext(ctx context.Context) *session.ReceivingCredential {
	reported, ok := ctx.Value(reportedReceivingKey{}).(reportedReceiving)
	if !ok {
		return nil
	}
	credential := reported.credential
	return &credential
}

func receivingChanged(ctx context.Context) bool {
	reported, ok := ctx.Value(reportedReceivingKey{}).(reportedReceiving)
	if !ok {
		return false
	}
	prior, known := reported.prior.ReceivingCredential()
	return !known || !prior.Equal(reported.credential.Credential)
}

func (d *listenerDeps) knownReceivingCredential(r *http.Request) []listenerwire.SessionCredential {
	if d.sessionAccess == nil {
		return nil
	}
	return []listenerwire.SessionCredential{receivingCredential(r)}
}

func (cfg listenerDeliveryHandlerConfig) recipientAllows(ctx context.Context, sessionID string, item contracts.Envelope) (bool, error) {
	if cfg.sessionAccess == nil || item.Source != "dispatch" {
		return true, nil
	}
	entry, found, err := cfg.sessions.StoredByWriter(ctx, sessionID)
	if err != nil || !found {
		return false, err
	}
	credential, _ := entry.ReceivingCredential()
	status, statusErr := cfg.sessionAccess.Status(ctx)
	public := statusErr == nil && status.Public()
	if !public {
		answer, err := cfg.sessionAccess.Request(ctx, bus.DispatchSessionAccessRequest{Session: sessionID, Credential: credential, Item: &item})
		if err != nil || !answer.Allowed {
			return false, err
		}
	}
	current, found, err := cfg.sessions.StoredByWriter(ctx, sessionID)
	if err != nil || !found || !entry.SameReceivingRegistration(current) {
		return false, err
	}
	if public && !cfg.sessionAccess.StatusCurrent(status) {
		return false, nil
	}
	role, lane := roleOfLaneTopic(item.Topic)
	if !lane {
		role = item.Role
	}
	if role == "" {
		return true, nil
	}
	holder, _, err := readRoleClaimHolder(ctx, cfg, role)
	return err == nil && holder == sessionID, err
}

func (cfg listenerDeliveryHandlerConfig) keptRecipientAllows(ctx context.Context, sessionID string, item contracts.Envelope) (bool, error) {
	if allowed, err := cfg.recipientAllows(ctx, sessionID, item); err != nil || !allowed {
		return false, err
	}
	if cfg.private == nil {
		return true, nil
	}
	data, err := json.Marshal(item)
	if err != nil {
		return false, err
	}
	relays := &sessionRelays{sessions: cfg.sessions, private: cfg.private}
	verdict := relays.privateWithholds(sessionID, bus.SessionMessage{Subject: contracts.LegacyAgentSubject(sessionID), Data: data})
	return verdict.action == framePass, nil
}

func (m *sessionRelays) recipientWithholds(ctx context.Context, sessionID string, msg bus.SessionMessage) frameVerdict {
	if m.cfg.sessionAccess == nil {
		return framePasses()
	}
	var item contracts.Envelope
	if err := json.Unmarshal(msg.Data, &item); err != nil {
		source, _, sourceErr := exactFrameField(msg.Data, "source")
		if sourceErr != nil || source == "dispatch" || strings.HasPrefix(msg.Subject, bus.DispatchTopicPrefix) {
			return frameGivesBack()
		}
		return framePasses()
	}
	if allowed, err := m.cfg.recipientAllows(ctx, sessionID, item); err != nil || !allowed {
		return frameGivesBack()
	}
	return framePasses()
}

func writeSessionAccessRegistration(ctx context.Context, w http.ResponseWriter, r *http.Request, d *listenerDeps, sessionID string) {
	if d.dispatchPrincipal == "" || verifiedPrincipal(r) != d.dispatchPrincipal {
		writeJSONError(w, http.StatusForbidden, "only Dispatch can read a session's receiving credential")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	entry, found, err := d.sessions.StoredByWriter(ctx, sessionID)
	if err != nil {
		writeBusUnavailable(w, err)
		return
	}
	if found && d.sessions.EntryState(entry) != session.Gone {
		credential, _ := entry.ReceivingCredential()
		if entry.AdmissionToken == "" {
			credential = nil
		}
		writeJSON(w, http.StatusOK, listenerwire.SessionAccessRegistration{SessionID: sessionID, Credential: credential, Registration: entry.AdmissionToken})
		return
	}
	_, known, err := d.known.Read(ctx, sessionID)
	if err != nil {
		writeBusUnavailable(w, err)
		return
	}
	if !known {
		writeJSON(w, http.StatusNotFound, unknownSession(sessionID))
		return
	}
	writeJSON(w, http.StatusOK, listenerwire.SessionAccessRegistration{SessionID: sessionID})
}
