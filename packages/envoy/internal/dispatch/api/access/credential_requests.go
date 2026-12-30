package access

import (
	"encoding/json"

	"io"

	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func resolveApproverMe(w http.ResponseWriter, r *http.Request, actor model.Actor) (string, bool) {
	if approver := r.URL.Query().Get("approver"); approver != "me" {
		core.WriteError(w, r, apicode.ApproverMeOnly, `approver must be the literal value "me"`)
		return "", false
	}
	return model.CanonicalLogin(actor.ID), true
}

func (s *Server) readRelayBody(w http.ResponseWriter, r *http.Request) (json.RawMessage, bool) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, core.MaxJSONRequestBytes))
	if err != nil {
		core.WriteError(w, r, apicode.RequestTooLarge, "request body exceeds the size limit")
		return nil, false
	}
	if refusal := core.UnstorableJSON("", body); refusal != nil {
		s.WriteHandlerError(w, r, refusal)
		return nil, false
	}
	return json.RawMessage(body), true
}

type credentialDecisionInput struct {
	Code   *string   `json:"code"`
	Scopes *[]string `json:"scopes,omitempty"`
}

func (s *Server) decisionFor(w http.ResponseWriter, r *http.Request, actor model.Actor, approve bool) (cipher.Decision, bool) {
	body, ok := s.readRelayBody(w, r)
	if !ok {
		return cipher.Decision{}, false
	}
	var input credentialDecisionInput
	if len(body) > 0 {
		if err := json.Unmarshal(body, &input); err != nil {
			core.WriteError(w, r, apicode.InvalidDecision, "request body must be a JSON object")
			return cipher.Decision{}, false
		}
	}
	decision := cipher.Decision{Approver: model.CanonicalLogin(actor.ID), Code: input.Code}
	if approve {
		decision.Scopes = input.Scopes
	}
	return decision, true
}

func (s *Server) listCredentialPending(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	login, ok := resolveApproverMe(w, r, actor)
	if !ok {
		return
	}
	if s.Deps.AgentSecrets == nil {
		core.WriteJSON(w, http.StatusOK, nil)
		return
	}
	body, err := s.Deps.AgentSecrets.Pending(r.Context(), login)
	core.RelayBrokerResponse(w, r, body, err)
}

func (s *Server) approveCredentialRecord(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.DecidingBrokerCaller(w, r)
	if !ok {
		return
	}
	decision, ok := s.decisionFor(w, r, actor, true)
	if !ok {
		return
	}
	body, err := client.Approve(r.Context(), r.PathValue("id"), decision, core.BrokerApproverAtBrowser(r))
	core.RelayBrokerResponse(w, r, body, err)
}

func (s *Server) denyCredentialRecord(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.DecidingBrokerCaller(w, r)
	if !ok {
		return
	}
	decision, ok := s.decisionFor(w, r, actor, false)
	if !ok {
		return
	}
	body, err := client.Deny(r.Context(), r.PathValue("id"), decision, core.BrokerApproverAtBrowser(r))
	core.RelayBrokerResponse(w, r, body, err)
}

func (s *Server) lookupMachineCredential(w http.ResponseWriter, r *http.Request) {
	_, client, ok := s.DecidingBrokerCaller(w, r)
	if !ok {
		return
	}
	relayBody, ok := s.readRelayBody(w, r)
	if !ok {
		return
	}
	body, err := client.MachineLookup(r.Context(), relayBody, core.BrokerApproverAtBrowser(r))
	core.RelayBrokerResponse(w, r, body, err)
}

func (s *Server) dismissCredentialRecord(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.DecidingBrokerCaller(w, r)
	if !ok {
		return
	}
	body, err := client.Dismiss(r.Context(), r.PathValue("id"), model.CanonicalLogin(actor.ID))
	core.RelayBrokerResponse(w, r, body, err)
}

func (s *Server) listCredentialGrants(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.ReadingBrokerCaller(w, r)
	if !ok {
		return
	}
	login, ok := resolveApproverMe(w, r, actor)
	if !ok {
		return
	}
	body, err := client.Grants(r.Context(), login)
	core.RelayBrokerResponse(w, r, body, err)
}

func (s *Server) revokeCredentialGrant(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.DecidingBrokerCaller(w, r)
	if !ok {
		return
	}
	body, err := client.RevokeByApprover(r.Context(), r.PathValue("id"), model.CanonicalLogin(actor.ID))
	core.RelayBrokerResponse(w, r, body, err)
}

func (s *Server) listMachineLogins(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.ReadingBrokerCaller(w, r)
	if !ok {
		return
	}
	body, err := client.MachineLogins(r.Context(), model.CanonicalLogin(actor.ID))
	core.RelayBrokerResponse(w, r, body, err)
}

func (s *Server) revokeMachineLogin(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.DecidingBrokerCaller(w, r)
	if !ok {
		return
	}
	body, err := client.RevokeMachineLogin(r.Context(), r.PathValue("id"), model.CanonicalLogin(actor.ID))
	core.RelayBrokerResponse(w, r, body, err)
}

func (s *Server) listSignIns(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.ReadingBrokerCaller(w, r)
	if !ok {
		return
	}
	body, err := client.SignIns(r.Context(), model.CanonicalLogin(actor.ID))
	core.RelayBrokerResponse(w, r, body, err)
}

func (s *Server) revokeSignIn(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.DecidingBrokerCaller(w, r)
	if !ok {
		return
	}
	body, err := client.RevokeSignIn(r.Context(), r.PathValue("id"), model.CanonicalLogin(actor.ID))
	core.RelayBrokerResponse(w, r, body, err)
}
