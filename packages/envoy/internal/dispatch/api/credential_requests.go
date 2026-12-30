package api

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/fileerr"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func noteActingAgent(r *http.Request, actor model.Actor) {
	if actor.Act == nil {
		return
	}
	if actor.Act.Session != "" {
		accesslog.Note(r.Context(), accesslog.KindSession, actor.Act.Session)
		return
	}
	accesslog.NoteToken(r.Context(), accesslog.KindToken, actor.ID, actor.Act.TokenID)
}

func (s *server) requireAgentSecrets(w http.ResponseWriter, r *http.Request) (*cipher.Client, bool) {
	if s.deps.AgentSecrets == nil {
		writeError(w, r, apicode.FeatureOff, "agent-secrets is not configured on this Dispatch")
		return nil, false
	}
	return s.deps.AgentSecrets, true
}

func (s *server) decidingBrokerCaller(w http.ResponseWriter, r *http.Request) (model.Actor, *cipher.Client, bool) {
	return s.brokerCaller(w, r, true)
}

func (s *server) readingBrokerCaller(w http.ResponseWriter, r *http.Request) (model.Actor, *cipher.Client, bool) {
	return s.brokerCaller(w, r, false)
}

func (s *server) brokerCaller(w http.ResponseWriter, r *http.Request, deciding bool) (model.Actor, *cipher.Client, bool) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return model.Actor{}, nil, false
	}
	if deciding {
		noteActingAgent(r, actor)
	}
	client, ok := s.requireAgentSecrets(w, r)
	return actor, client, ok
}

func (s *server) relayBrokerResponse(w http.ResponseWriter, r *http.Request, body json.RawMessage, err error) {
	if err != nil {
		var brokerErr *cipher.Error
		if errors.As(err, &brokerErr) {
			if brokerErr.Status == http.StatusServiceUnavailable && brokerErr.RetryAfter != "" {
				w.Header().Set("Retry-After", brokerErr.RetryAfter)
			}
			code, refusal := brokerRefusalOnV1(brokerErr)
			s.log().WarnContext(r.Context(), "dispatch: converted the secrets broker's refusal",
				refusalConversionFields(r, err, code.RelayedName(), brokerErr.Status)...)
			apirefusal.WriteBody(w, r, apirefusal.V1, code, 0, func(string) any { return refusal })
			return
		}
		s.writeBrokerUnanswered(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

func brokerRefusalOnV1(brokerErr *cipher.Error) (apicode.Code, brokerRefusalV1) {
	name := brokerErr.Code
	message := brokerUnreadableMessage
	if !apicode.IsValidCodeShape(name) {
		name = apicode.AgentSecretsUnavailable.V1Name()
	} else {
		var declared bool
		message, declared = brokerMessageOnWire(brokerErr.Status, name)
		if !declared {
			message = brokerUndeclaredMessage(brokerErr.Status, name)
		}
	}
	kept := keptBrokerMembers(brokerErr.Body)
	return apicode.Relayed(name, brokerErr.Status), brokerRefusalV1{
		refusal: kept.refusal(name, message), order: brokerMemberNames(brokerErr.Body),
	}
}

func refusalConversionFields(r *http.Request, err error, code string, status int) []any {
	return append([]any{"code", code, "status", status, "operation", routeName(r.Context())}, apirefusal.LogFields(err)...)
}

type brokerRefusalV1 struct {
	refusal brokerRefusalV2
	order   []string
}

func (body brokerRefusalV1) MarshalJSON() ([]byte, error) {
	encoded, err := json.Marshal(body.refusal)
	if err != nil {
		return nil, err
	}
	members, err := apirefusal.ObjectMembers(encoded)
	if err != nil {
		return nil, err
	}
	ordered := make([]apirefusal.Member, 0, len(members))
	for _, name := range body.order {
		if at := slices.IndexFunc(members, func(member apirefusal.Member) bool { return member.Name == name }); at >= 0 {
			ordered = append(ordered, members[at])
			members = slices.Delete(members, at, at+1)
		}
	}
	return apirefusal.JoinMembers(append(ordered, members...)), nil
}

func brokerMemberNames(body []byte) []string {
	members, _ := apirefusal.ObjectMembers(body)
	names := make([]string, len(members))
	for i, member := range members {
		names[i] = member.Name
	}
	return names
}

func (s *server) writeBrokerUnanswered(w http.ResponseWriter, r *http.Request, err error) {
	var tokenErr *cipher.AccountTokenError
	if errors.As(err, &tokenErr) {
		fields := []any{"setting", tokenErr.Setting}
		var pathErr *fs.PathError
		if errors.As(tokenErr.Err, &pathErr) {
			fields = append(fields, "reason", fileerr.Class(tokenErr.Err))
		}
		name, status, _ := apirefusal.VersionPair(requestRefusalForm(r), apicode.AgentSecretsAccountTokenUnreadable)
		s.log().ErrorContext(r.Context(), "dispatch: cannot read its ServiceAccount token for the secrets broker",
			append(fields, refusalConversionFields(r, err, name, status)...)...)
		writeError(w, r, apicode.AgentSecretsAccountTokenUnreadable, "Dispatch cannot read its own ServiceAccount token for the secrets broker")
		return
	}
	name, status, _ := apirefusal.VersionPair(requestRefusalForm(r), apicode.AgentSecretsUnavailable)
	s.log().WarnContext(r.Context(), "dispatch: the secrets broker did not answer", refusalConversionFields(r, err, name, status)...)
	writeError(w, r, apicode.AgentSecretsUnavailable, brokerUnreachableMessage)
}

func resolveApproverMe(w http.ResponseWriter, r *http.Request, actor model.Actor) (string, bool) {
	if approver := r.URL.Query().Get("approver"); approver != "me" {
		writeError(w, r, apicode.ApproverMeOnly, `approver must be the literal value "me"`)
		return "", false
	}
	return model.CanonicalLogin(actor.ID), true
}

func (s *server) readRelayBody(w http.ResponseWriter, r *http.Request) (json.RawMessage, bool) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxJSONRequestBytes))
	if err != nil {
		writeError(w, r, apicode.RequestTooLarge, "request body exceeds the size limit")
		return nil, false
	}
	if refusal := unstorableJSON("", body); refusal != nil {
		s.writeHandlerError(w, r, refusal)
		return nil, false
	}
	return json.RawMessage(body), true
}

type credentialDecisionInput struct {
	Code   *string   `json:"code"`
	Scopes *[]string `json:"scopes,omitempty"`
}

func (s *server) decisionFor(w http.ResponseWriter, r *http.Request, actor model.Actor, approve bool) (cipher.Decision, bool) {
	body, ok := s.readRelayBody(w, r)
	if !ok {
		return cipher.Decision{}, false
	}
	var input credentialDecisionInput
	if len(body) > 0 {
		if err := json.Unmarshal(body, &input); err != nil {
			writeError(w, r, apicode.InvalidDecision, "request body must be a JSON object")
			return cipher.Decision{}, false
		}
	}
	decision := cipher.Decision{Approver: model.CanonicalLogin(actor.ID), Code: input.Code}
	if approve {
		decision.Scopes = input.Scopes
	}
	return decision, true
}

func (s *server) listCredentialPending(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	login, ok := resolveApproverMe(w, r, actor)
	if !ok {
		return
	}
	if s.deps.AgentSecrets == nil {
		WriteJSON(w, http.StatusOK, nil)
		return
	}
	body, err := s.deps.AgentSecrets.Pending(r.Context(), login)
	s.relayBrokerResponse(w, r, body, err)
}

func brokerApproverAtBrowser(r *http.Request) bool {
	_, human, _ := admittedCallerOf(r)
	return human
}

func (s *server) approveCredentialRecord(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.decidingBrokerCaller(w, r)
	if !ok {
		return
	}
	decision, ok := s.decisionFor(w, r, actor, true)
	if !ok {
		return
	}
	body, err := client.Approve(r.Context(), r.PathValue("id"), decision, brokerApproverAtBrowser(r))
	s.relayBrokerResponse(w, r, body, err)
}

func (s *server) denyCredentialRecord(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.decidingBrokerCaller(w, r)
	if !ok {
		return
	}
	decision, ok := s.decisionFor(w, r, actor, false)
	if !ok {
		return
	}
	body, err := client.Deny(r.Context(), r.PathValue("id"), decision, brokerApproverAtBrowser(r))
	s.relayBrokerResponse(w, r, body, err)
}

func (s *server) lookupMachineCredential(w http.ResponseWriter, r *http.Request) {
	_, client, ok := s.decidingBrokerCaller(w, r)
	if !ok {
		return
	}
	relayBody, ok := s.readRelayBody(w, r)
	if !ok {
		return
	}
	body, err := client.MachineLookup(r.Context(), relayBody, brokerApproverAtBrowser(r))
	s.relayBrokerResponse(w, r, body, err)
}

func (s *server) dismissCredentialRecord(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.decidingBrokerCaller(w, r)
	if !ok {
		return
	}
	body, err := client.Dismiss(r.Context(), r.PathValue("id"), model.CanonicalLogin(actor.ID))
	s.relayBrokerResponse(w, r, body, err)
}

func (s *server) listCredentialGrants(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.readingBrokerCaller(w, r)
	if !ok {
		return
	}
	login, ok := resolveApproverMe(w, r, actor)
	if !ok {
		return
	}
	body, err := client.Grants(r.Context(), login)
	s.relayBrokerResponse(w, r, body, err)
}

func (s *server) revokeCredentialGrant(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.decidingBrokerCaller(w, r)
	if !ok {
		return
	}
	body, err := client.RevokeByApprover(r.Context(), r.PathValue("id"), model.CanonicalLogin(actor.ID))
	s.relayBrokerResponse(w, r, body, err)
}

func (s *server) listMachineLogins(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.readingBrokerCaller(w, r)
	if !ok {
		return
	}
	body, err := client.MachineLogins(r.Context(), model.CanonicalLogin(actor.ID))
	s.relayBrokerResponse(w, r, body, err)
}

func (s *server) revokeMachineLogin(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.decidingBrokerCaller(w, r)
	if !ok {
		return
	}
	body, err := client.RevokeMachineLogin(r.Context(), r.PathValue("id"), model.CanonicalLogin(actor.ID))
	s.relayBrokerResponse(w, r, body, err)
}

func (s *server) listSignIns(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.readingBrokerCaller(w, r)
	if !ok {
		return
	}
	body, err := client.SignIns(r.Context(), model.CanonicalLogin(actor.ID))
	s.relayBrokerResponse(w, r, body, err)
}

func (s *server) revokeSignIn(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.decidingBrokerCaller(w, r)
	if !ok {
		return
	}
	body, err := client.RevokeSignIn(r.Context(), r.PathValue("id"), model.CanonicalLogin(actor.ID))
	s.relayBrokerResponse(w, r, body, err)
}

type credentialCapabilities struct {
	MachineCodePage bool `json:"machine_code_page"`
	DispatchSignIn  bool `json:"dispatch_sign_in"`
}

func (s *server) getCredentialCapabilities(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.actingPerson(w, r); !ok {
		return
	}
	capabilities := credentialCapabilities{}
	if s.deps.AgentSecrets != nil {
		served := s.deps.AgentSecrets.Capabilities(r.Context())
		capabilities.MachineCodePage, capabilities.DispatchSignIn = served.DeviceGrant, served.DispatchSignIn
	}
	WriteJSON(w, http.StatusOK, capabilities)
}
