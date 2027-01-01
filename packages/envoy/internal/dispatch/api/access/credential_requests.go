package access

import (
	"context"
	"encoding/json"
	"errors"
	"io"

	"net/http"
	"slices"

	"github.com/sjawhar/envoy/fileerr"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"io/fs"
)

func (s *Server) RelayBrokerResponse(w http.ResponseWriter, r *http.Request, body json.RawMessage, err error) {
	if err != nil {
		var brokerErr *cipher.Error
		if errors.As(err, &brokerErr) {
			if brokerErr.Status == http.StatusServiceUnavailable && brokerErr.RetryAfter != "" {
				w.Header().Set("Retry-After", brokerErr.RetryAfter)
			}
			code, refusal := BrokerRefusalOnV1(brokerErr)
			s.Log().WarnContext(r.Context(), "dispatch: converted the secrets broker's refusal",
				core.RefusalConversionFields(r, err, code.RelayedName(), brokerErr.Status)...)
			apirefusal.WriteBody(w, r, apirefusal.V1, code, 0, func(string) any { return refusal })
			return
		}
		s.WriteBrokerUnanswered(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

func BrokerRefusalOnV1(brokerErr *cipher.Error) (apicode.Code, brokerRefusalV1) {
	name := brokerErr.Code
	message := brokerUnreadableMessage
	if !apicode.IsValidCodeShape(name) {
		name = apicode.AgentSecretsUnavailable.V1Name()
	} else {
		var declared bool
		message, declared = BrokerMessageOnWire(brokerErr.Status, name)
		if !declared {
			message = BrokerUndeclaredMessage(brokerErr.Status, name)
		}
	}
	kept := KeptBrokerMembers(brokerErr.Body)
	return apicode.Relayed(name, brokerErr.Status), brokerRefusalV1{
		refusal: kept.Refusal(name, message), order: brokerMemberNames(brokerErr.Body),
	}
}

type brokerRefusalV1 struct {
	refusal BrokerRefusalV2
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

func (s *Server) checkCredentialDecision(w http.ResponseWriter, r *http.Request, actor model.Actor) (personCredentialWrite, bool) {
	write, err := s.beginPersonCredentialWrite(r, actor, nil, "", true)
	if err != nil {
		s.writeCredentialGuardError(w, r, err)
		return personCredentialWrite{}, false
	}
	if err := write.tx.Commit(write.ctx); err != nil {
		write.close()
		s.WriteAuthenticationError(w, r, err)
		return personCredentialWrite{}, false
	}
	return write, true
}

func (s *Server) refuseDecisionDeadline(w http.ResponseWriter, r *http.Request, write personCredentialWrite, err error) bool {
	if err != nil && write.cancel != nil && errors.Is(write.ctx.Err(), context.DeadlineExceeded) {
		s.WriteHandlerError(w, r, err)
		return true
	}
	return false
}

func (s *Server) refuseDecisionRelay(w http.ResponseWriter, r *http.Request, write personCredentialWrite, err error) bool {
	if s.refuseDecisionDeadline(w, r, write, err) {
		return true
	}
	var refused *cipher.Error
	if !errors.As(err, &refused) {
		return false
	}
	switch refused.Code {
	case "MEMBERSHIP_HELD":
		core.WriteError(w, r, apicode.MembershipHeld, brokerDecisionMessage(refused.Body, "Dispatch holds the approver's credentials"))
	case "HOLD_UNCHECKABLE":
		core.WriteError(w, r, apicode.IdentityUnavailable, brokerDecisionMessage(refused.Body, "whether Dispatch holds the approver cannot be read"))
	default:
		return false
	}
	return true
}

func brokerDecisionMessage(body json.RawMessage, fallback string) string {
	var answer struct{ Error string }
	if json.Unmarshal(body, &answer) == nil && answer.Error != "" {
		return answer.Error
	}
	return fallback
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
	s.RelayBrokerResponse(w, r, body, err)
}

func (s *Server) approveCredentialRecord(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.BrokerCaller(w, r)
	if !ok {
		return
	}
	decision, ok := s.decisionFor(w, r, actor, true)
	if !ok {
		return
	}
	write, ok := s.checkCredentialDecision(w, r, actor)
	if !ok {
		return
	}
	defer write.stop()
	body, err := client.Approve(write.ctx, r.PathValue("id"), decision, BrokerApproverAtBrowser(r))
	if !s.refuseDecisionRelay(w, r, write, err) {
		s.RelayBrokerResponse(w, r, body, err)
	}
}

func (s *Server) denyCredentialRecord(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.BrokerCaller(w, r)
	if !ok {
		return
	}
	decision, ok := s.decisionFor(w, r, actor, false)
	if !ok {
		return
	}
	write, ok := s.checkCredentialDecision(w, r, actor)
	if !ok {
		return
	}
	defer write.stop()
	body, err := client.Deny(write.ctx, r.PathValue("id"), decision, BrokerApproverAtBrowser(r))
	if !s.refuseDecisionRelay(w, r, write, err) {
		s.RelayBrokerResponse(w, r, body, err)
	}
}

func (s *Server) lookupMachineCredential(w http.ResponseWriter, r *http.Request) {
	_, client, ok := s.BrokerCaller(w, r)
	if !ok {
		return
	}
	relayBody, ok := s.readRelayBody(w, r)
	if !ok {
		return
	}
	body, err := client.MachineLookup(r.Context(), relayBody, BrokerApproverAtBrowser(r))
	s.RelayBrokerResponse(w, r, body, err)
}

func (s *Server) dismissCredentialRecord(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.BrokerCaller(w, r)
	if !ok {
		return
	}
	body, err := client.Dismiss(r.Context(), r.PathValue("id"), model.CanonicalLogin(actor.ID))
	s.RelayBrokerResponse(w, r, body, err)
}

func (s *Server) listCredentialGrants(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.BrokerCaller(w, r)
	if !ok {
		return
	}
	login, ok := resolveApproverMe(w, r, actor)
	if !ok {
		return
	}
	body, err := client.Grants(r.Context(), login)
	s.RelayBrokerResponse(w, r, body, err)
}

func (s *Server) revokeCredentialGrant(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.BrokerCaller(w, r)
	if !ok {
		return
	}
	body, err := client.RevokeByApprover(r.Context(), r.PathValue("id"), model.CanonicalLogin(actor.ID))
	s.RelayBrokerResponse(w, r, body, err)
}

func (s *Server) listMachineLogins(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.BrokerCaller(w, r)
	if !ok {
		return
	}
	body, err := client.MachineLogins(r.Context(), model.CanonicalLogin(actor.ID))
	s.RelayBrokerResponse(w, r, body, err)
}

func (s *Server) revokeMachineLogin(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.BrokerCaller(w, r)
	if !ok {
		return
	}
	body, err := client.RevokeMachineLogin(r.Context(), r.PathValue("id"), model.CanonicalLogin(actor.ID))
	s.RelayBrokerResponse(w, r, body, err)
}

func (s *Server) listSignIns(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.BrokerCaller(w, r)
	if !ok {
		return
	}
	body, err := client.SignIns(r.Context(), model.CanonicalLogin(actor.ID))
	s.RelayBrokerResponse(w, r, body, err)
}

func (s *Server) revokeSignIn(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.BrokerCaller(w, r)
	if !ok {
		return
	}
	body, err := client.RevokeSignIn(r.Context(), r.PathValue("id"), model.CanonicalLogin(actor.ID))
	s.RelayBrokerResponse(w, r, body, err)
}

func (s *Server) requireAgentSecrets(w http.ResponseWriter, r *http.Request) (*cipher.Client, bool) {
	if s.Deps.AgentSecrets == nil {
		core.WriteError(w, r, apicode.FeatureOff, "agent-secrets is not configured on this Dispatch")
		return nil, false
	}
	return s.Deps.AgentSecrets, true
}

func (s *Server) BrokerCaller(w http.ResponseWriter, r *http.Request) (model.Actor, *cipher.Client, bool) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return model.Actor{}, nil, false
	}
	client, ok := s.requireAgentSecrets(w, r)
	return actor, client, ok
}

func (s *Server) WriteBrokerUnanswered(w http.ResponseWriter, r *http.Request, err error) {
	var tokenErr *cipher.AccountTokenError
	if errors.As(err, &tokenErr) {
		fields := []any{"setting", tokenErr.Setting}
		var pathErr *fs.PathError
		if errors.As(tokenErr.Err, &pathErr) {
			fields = append(fields, "reason", fileerr.Class(tokenErr.Err))
		}
		name, status, _ := apirefusal.VersionPair(core.RequestRefusalForm(r), apicode.AgentSecretsAccountTokenUnreadable)
		s.Log().ErrorContext(r.Context(), "dispatch: cannot read its ServiceAccount token for the secrets broker",
			append(fields, core.RefusalConversionFields(r, err, name, status)...)...)
		core.WriteError(w, r, apicode.AgentSecretsAccountTokenUnreadable, "Dispatch cannot read its own ServiceAccount token for the secrets broker")
		return
	}
	name, status, _ := apirefusal.VersionPair(core.RequestRefusalForm(r), apicode.AgentSecretsUnavailable)
	s.Log().WarnContext(r.Context(), "dispatch: the secrets broker did not answer", core.RefusalConversionFields(r, err, name, status)...)
	core.WriteError(w, r, apicode.AgentSecretsUnavailable, BrokerUnreachableMessage)
}

func BrokerApproverAtBrowser(r *http.Request) bool {
	_, human, _ := core.AdmittedCallerOf(r)
	return human
}

type CredentialCapabilities struct {
	MachineCodePage bool `json:"machine_code_page"`
	DispatchSignIn  bool `json:"dispatch_sign_in"`
}

func (s *Server) GetCredentialCapabilities(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ActingPerson(w, r); !ok {
		return
	}
	capabilities := CredentialCapabilities{}
	if s.Deps.AgentSecrets != nil {
		served := s.Deps.AgentSecrets.Capabilities(r.Context())
		capabilities.MachineCodePage, capabilities.DispatchSignIn = served.DeviceGrant, served.DispatchSignIn
	}
	core.WriteJSON(w, http.StatusOK, capabilities)
}
