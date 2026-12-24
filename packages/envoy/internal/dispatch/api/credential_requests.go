package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"

	"github.com/sjawhar/envoy/fileerr"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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
	accesslog.Note(r.Context(), accesslog.KindToken, actor.ID)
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

func relayBrokerResponse(w http.ResponseWriter, r *http.Request, body json.RawMessage, err error) {
	if err != nil {
		var brokerErr *cipher.Error
		if errors.As(err, &brokerErr) {
			w.Header().Set("Content-Type", "application/json")
			if brokerErr.Status == http.StatusServiceUnavailable && brokerErr.RetryAfter != "" {
				w.Header().Set("Retry-After", brokerErr.RetryAfter)
			}
			w.WriteHeader(brokerErr.Status)
			_, _ = w.Write(brokerErr.Body)
			return
		}
		writeBrokerUnanswered(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

func writeBrokerUnanswered(w http.ResponseWriter, r *http.Request, err error) {
	var tokenErr *cipher.AccountTokenError
	if errors.As(err, &tokenErr) {
		reason := tokenErr.Err.Error()
		var pathErr *fs.PathError
		if errors.As(tokenErr.Err, &pathErr) {
			reason = fileerr.Class(tokenErr.Err)
		}
		slog.Error("dispatch: cannot read its ServiceAccount token for the secrets broker", "setting", tokenErr.Setting, "reason", reason)
		writeError(w, r, apicode.AgentSecretsAccountTokenUnreadable, "Dispatch cannot read its own ServiceAccount token for the secrets broker")
		return
	}
	writeError(w, r, apicode.AgentSecretsUnavailable, "the secrets broker is unreachable")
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

// checkCredentialDecision releases the final local check before contacting the
// broker. The returned context keeps the broker token's action budget through the
// outgoing call. This transaction must never mark the external decision committed.
func (s *server) checkCredentialDecision(w http.ResponseWriter, r *http.Request, actor model.Actor) (personCredentialWrite, bool) {
	write, err := s.beginPersonCredentialWrite(r, actor, nil, "", true)
	if err != nil {
		s.writeCredentialGuardError(w, r, err)
		return personCredentialWrite{}, false
	}
	if err := write.tx.Commit(write.ctx); err != nil {
		write.close()
		s.writeAuthenticationError(w, r, err)
		return personCredentialWrite{}, false
	}
	return write, true
}

func (s *server) refuseDecisionDeadline(w http.ResponseWriter, r *http.Request, write personCredentialWrite, err error) bool {
	if err != nil && write.cancel != nil && errors.Is(write.ctx.Err(), context.DeadlineExceeded) {
		s.writeHandlerError(w, r, err)
		return true
	}
	return false
}

func (s *server) refuseDecisionRelay(w http.ResponseWriter, r *http.Request, write personCredentialWrite, err error) bool {
	if s.refuseDecisionDeadline(w, r, write, err) {
		return true
	}
	var refused *cipher.Error
	if !errors.As(err, &refused) {
		return false
	}
	switch refused.Code {
	case "MEMBERSHIP_HELD":
		writeError(w, r, apicode.MembershipHeld, brokerDecisionMessage(refused.Body, "Dispatch holds the approver's credentials"))
	case "HOLD_UNCHECKABLE":
		writeError(w, r, apicode.IdentityUnavailable, brokerDecisionMessage(refused.Body, "whether Dispatch holds the approver cannot be read"))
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

// --- GET /api/v1/credential-requests ---

// listCredentialPending answers the viewer's list, the requests still pending and then the expired
// ones nobody has dismissed (cipher.Client.Pending asks the broker for both), or null when
// this Dispatch has no broker. Every page reads this list (the Needs-you badge counts it), and a
// deployment without a broker is an ordinary one, so "no broker" is an answer here rather than the
// 404 FEATURE_OFF the other credential routes give: a 404 made every page of such a deployment log
// a failed request.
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
	relayBrokerResponse(w, r, body, err)
}

func brokerApproverAtBrowser(r *http.Request) bool {
	caller, _ := r.Context().Value(resolvedCallerKey{}).(resolvedCaller)
	return caller.human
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
	write, ok := s.checkCredentialDecision(w, r, actor)
	if !ok {
		return
	}
	defer write.stop()
	body, err := client.Approve(write.ctx, r.PathValue("id"), decision, brokerApproverAtBrowser(r))
	if !s.refuseDecisionRelay(w, r, write, err) {
		relayBrokerResponse(w, r, body, err)
	}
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
	write, ok := s.checkCredentialDecision(w, r, actor)
	if !ok {
		return
	}
	defer write.stop()
	body, err := client.Deny(write.ctx, r.PathValue("id"), decision, brokerApproverAtBrowser(r))
	if !s.refuseDecisionRelay(w, r, write, err) {
		relayBrokerResponse(w, r, body, err)
	}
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
	relayBrokerResponse(w, r, body, err)
}

func (s *server) dismissCredentialRecord(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.decidingBrokerCaller(w, r)
	if !ok {
		return
	}
	body, err := client.Dismiss(r.Context(), r.PathValue("id"), model.CanonicalLogin(actor.ID))
	relayBrokerResponse(w, r, body, err)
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
	relayBrokerResponse(w, r, body, err)
}

func (s *server) revokeCredentialGrant(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.decidingBrokerCaller(w, r)
	if !ok {
		return
	}
	body, err := client.RevokeByApprover(r.Context(), r.PathValue("id"), model.CanonicalLogin(actor.ID))
	relayBrokerResponse(w, r, body, err)
}

func (s *server) listMachineLogins(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.readingBrokerCaller(w, r)
	if !ok {
		return
	}
	body, err := client.MachineLogins(r.Context(), model.CanonicalLogin(actor.ID))
	relayBrokerResponse(w, r, body, err)
}

func (s *server) revokeMachineLogin(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.decidingBrokerCaller(w, r)
	if !ok {
		return
	}
	body, err := client.RevokeMachineLogin(r.Context(), r.PathValue("id"), model.CanonicalLogin(actor.ID))
	relayBrokerResponse(w, r, body, err)
}

func (s *server) listSignIns(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.readingBrokerCaller(w, r)
	if !ok {
		return
	}
	body, err := client.SignIns(r.Context(), model.CanonicalLogin(actor.ID))
	relayBrokerResponse(w, r, body, err)
}

func (s *server) revokeSignIn(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.decidingBrokerCaller(w, r)
	if !ok {
		return
	}
	body, err := client.RevokeSignIn(r.Context(), r.PathValue("id"), model.CanonicalLogin(actor.ID))
	relayBrokerResponse(w, r, body, err)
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
