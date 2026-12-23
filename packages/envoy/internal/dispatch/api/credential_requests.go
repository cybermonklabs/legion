// credential_requests.go relays Dispatch's credential pages to the secrets broker (its account
// routes). Dispatch lists the credential requests waiting on the signed-in person, and the expired
// ones nobody has dismissed, each secret request carrying the broker's approve_url, the page where
// that person, signed in to the broker, decides it; it relays a machine login's approve or deny
// with the code the person typed; it relays a person's dismissal of an expired request; and it
// relays a person's revoke of a grant or a machine login. Every handler does the same five things:
// require a human caller, require the broker to be configured, resolve or read its input, call
// the matching cipher.Client method, and forward the broker's exact status and body — the
// broker decides. Without a broker, /api/v1's pending list answers null and the capabilities read
// of both versions answers machine_code_page false (getCredentialCapabilities), rather than 404
// FEATURE_OFF.
// The one thing Dispatch supplies is who acts: a machine login's approve and deny, a dismissal, a
// revoke and the machine-login list send the login actingPerson resolved, in Dispatch's canonical
// lowercase form, as the approver, which the broker takes on Dispatch's word, and never forward
// the browser's body, so nothing a browser sends can name the approver.
//
// These decisions write no Dispatch event - the broker records the decision itself - so the agent
// that made one for its person is recorded on Dispatch's own access-log line instead
// (noteActingAgent), which is the only record of the decision Dispatch keeps.
package api

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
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
			if brokerErr.Status == http.StatusServiceUnavailable && brokerErr.RetryAfter != "" {
				w.Header().Set("Retry-After", brokerErr.RetryAfter)
			}
			if !apicode.IsValidCodeShape(brokerErr.Code) {
				apirefusal.Write(w, r, apirefusal.V1, apicode.Relayed(apicode.AgentSecretsUnavailable.V1Name(), brokerErr.Status), brokerUnreadableMessage)
				return
			}
			message, declared := brokerMessageOnWire(brokerErr.Status, brokerErr.Code)
			if !declared {
				message = brokerUndeclaredMessage(brokerErr.Status, brokerErr.Code)
			}
			kept := keptBrokerMembers(brokerErr.Body)
			apirefusal.WriteBody(w, r, apirefusal.V1, apicode.Relayed(brokerErr.Code, brokerErr.Status), 0, func(name string) any {
				return brokerRefusalV1{refusal: kept.refusal(name, message), order: brokerMemberNames(brokerErr.Body)}
			})
			return
		}
		writeBrokerUnanswered(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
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

func writeBrokerUnanswered(w http.ResponseWriter, r *http.Request, err error) {
	var tokenErr *cipher.AccountTokenError
	if errors.As(err, &tokenErr) {
		fields := []any{"setting", tokenErr.Setting}
		var pathErr *fs.PathError
		if errors.As(tokenErr.Err, &pathErr) {
			fields = append(fields, "reason", fileerr.Class(tokenErr.Err))
		}
		slog.Error("dispatch: cannot read its ServiceAccount token for the secrets broker", append(fields, apirefusal.LogFields(tokenErr.Err)...)...)
		writeError(w, r, apicode.AgentSecretsAccountTokenUnreadable, "Dispatch cannot read its own ServiceAccount token for the secrets broker")
		return
	}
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
	body, err := client.Approve(r.Context(), r.PathValue("id"), decision, brokerApproverAtBrowser(r))
	relayBrokerResponse(w, r, body, err)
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
	relayBrokerResponse(w, r, body, err)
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
