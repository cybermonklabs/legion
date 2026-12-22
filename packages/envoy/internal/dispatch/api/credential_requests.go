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
	"bytes"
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

// noteActingAgent names the agent behind a decision on this request's access-log line: the
// session the act names, and otherwise the personal token, by its owner, which is what the line
// already says of a token that named no session (accesslog.KindToken). A browser's actor names
// no agent, so its line keeps the person optionalActor noted. The last Note wins and a session
// noted after a token keeps that token as the line's credential, so one line still carries both
// who acted and what they presented.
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

// requireAgentSecrets answers 404 FEATURE_OFF when this Dispatch has no broker configured
// (DISPATCH_AGENT_SECRETS_URL unset); every credential route of both versions needs it after
// actingPerson but /api/v1's pending list, which answers null, and the capabilities read, which
// answers for a Dispatch with no broker (getCredentialCapabilities).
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

// relayBrokerResponse writes the broker's answer as /api/v1 relays it: its raw JSON body on
// success, and for a *cipher.Error the broker's status and code with Dispatch's own message, and
// a call the broker never answered as writeBrokerUnanswered answers it. The browser sees the
// broker's own status and code, e.g. 409 RECORD_TERMINAL, but none of its words: the message is
// the fixed one /api/v2 answers the code with
// (brokerMessageOnWire), or one that names the status and code where no call declares it
// (brokerUndeclaredMessage), and the body carries answer_id and approve_url beside code and error,
// each member where the broker's body holds it (brokerRefusalV1), and no other member of the
// broker's. A code that does not have a code's shape
// (apicode.IsValidCodeShape), as a gateway's page or a body that is no JSON object holds, is no
// code the browser may read: the answer keeps the status and is AGENT_SECRETS_UNAVAILABLE. A 503
// keeps the broker's Retry-After. /api/v2 writes a broker's success body through it too, and a
// refusal through relayBrokerRefusalV2 (v2_credentials.go), which writes it under the code the
// call declares. A kept refusal of an earlier build is answered through it again
// (replayedBrokerRefusal).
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
			kept, order := keptBrokerMembers(brokerErr.Body), objectMemberNames(brokerErr.Body)
			apirefusal.WriteBody(w, r, apirefusal.V1, apicode.Relayed(brokerErr.Code, brokerErr.Status), 0, func(name string) any {
				return brokerRefusalV1{refusal: kept.refusal(name, message), order: order}
			})
			return
		}
		writeBrokerUnanswered(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

// brokerRefusalV1 is the body /api/v1 relays a refusal of the secrets broker with: the members of
// brokerRefusalV2 in the order the broker's body names them, so each member /api/v1 keeps stands
// where the broker wrote it, as deployed clients of /api/v1 read the broker's bytes. A member the
// broker's body does not name follows, in brokerRefusalV2's order.
type brokerRefusalV1 struct {
	refusal brokerRefusalV2
	// order is the names of the members of the broker's body, in its order (objectMemberNames).
	order []string
}

func (body brokerRefusalV1) MarshalJSON() ([]byte, error) {
	encoded, err := json.Marshal(body.refusal)
	if err != nil {
		return nil, err
	}
	var values map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &values); err != nil {
		return nil, err
	}
	var object bytes.Buffer
	object.WriteByte('{')
	for _, name := range slices.Concat(body.order, objectMemberNames(encoded)) {
		value, held := values[name]
		if !held {
			continue
		}
		delete(values, name)
		if object.Len() > 1 {
			object.WriteByte(',')
		}
		key, _ := json.Marshal(name) // a string always encodes
		object.Write(key)
		object.WriteByte(':')
		object.Write(value)
	}
	object.WriteByte('}')
	return object.Bytes(), nil
}

// objectMemberNames is the names of the members of the JSON object data, in their order: none for
// data that is no JSON object, and those before the first member that does not decode.
func objectMemberNames(data []byte) []string {
	decoder := json.NewDecoder(bytes.NewReader(data))
	if open, err := decoder.Token(); err != nil || open != json.Delim('{') {
		return nil
	}
	var names []string
	for decoder.More() {
		key, err := decoder.Token()
		var value json.RawMessage
		if err != nil || decoder.Decode(&value) != nil {
			return names
		}
		names = append(names, key.(string))
	}
	return names
}

// writeBrokerUnanswered answers, in both versions, a call of the broker that failed before the
// broker answered it: 500 AGENT_SECRETS_ACCOUNT_TOKEN_UNREADABLE for a call that stopped at
// Dispatch's own ServiceAccount token, or 503 AGENT_SECRETS_UNAVAILABLE for anything else (a
// transport failure). The token gets its own code because the broker was never asked: the fix is
// in Dispatch's deployment. The log line names the setting that holds the file,
// DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE, and why it could not be read, never the path, which
// can be a token pasted where the path goes: the operator reads the path from Dispatch's own
// configuration by that name.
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

// resolveApproverMe reads ?approver=, which the UI only ever sends as the literal string "me" —
// it asks for the viewer's own list, never a login it names itself — and resolves it to the
// caller's canonical login. Anything else is refused before it ever reaches the broker.
func resolveApproverMe(w http.ResponseWriter, r *http.Request, actor model.Actor) (string, bool) {
	if approver := r.URL.Query().Get("approver"); approver != "me" {
		writeError(w, r, apicode.ApproverMeOnly, `approver must be the literal value "me"`)
		return "", false
	}
	return model.CanonicalLogin(actor.ID), true
}

// readRelayBody reads a mutation's body verbatim, capped like every other JSON mutation, and
// hands it to the broker unparsed: Dispatch relays, it does not model these shapes. A string the
// body holds that carries U+0000 is refused as decodeJSON refuses one: the broker reads these
// strings against PostgreSQL too (a machine login's typed code is a query's parameter there), and
// Dispatch is these routes' only caller.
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

// credentialDecisionInput is the body of POST /api/v1/credential-requests/{id}/approve and
// POST /api/v1/credential-requests/{id}/deny.
type credentialDecisionInput struct {
	Code *string `json:"code"`
	// The Dispatch scopes the person approves for a Dispatch sign-in, none or more, each one the
	// sign-in asked for: required on the approval of a Dispatch sign-in, and absent on a machine
	// login's approval. A denial never forwards it, whatever the browser sends, since a denial
	// grants nothing. The broker refuses a scope the sign-in did not ask for (400
	// SCOPE_NOT_ASKED), a scope no sign-in may hold (400 SCOPE_NOT_CONSENTABLE), a Dispatch
	// sign-in's approval without this field (400 SCOPES_REQUIRED), and any sign-in's approval on a
	// broker that serves none (400 DISPATCH_SIGNIN_OFF).
	Scopes *[]string `json:"scopes,omitempty"`
}

// decisionFor builds the broker's decision body for an approve or deny: the approver is the
// caller's canonical login, and the fields read from the browser's body are a machine login's
// typed code and, on an approval alone (approve), the Dispatch scopes the person approves for a
// Dispatch sign-in. Any other field the browser sends, an approver among them, and the scopes of a
// denial, are ignored, never forwarded. An empty body is a decision with no code.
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

// --- POST .../{id}/approve, .../{id}/deny, .../machine-lookup ---

// brokerApproverAtBrowser reads the human caller resolved by the route's scope gate.
// The incoming browser header is never used to decide who made the request.
func brokerApproverAtBrowser(r *http.Request) bool {
	caller, _ := r.Context().Value(resolvedCallerKey{}).(resolvedCaller)
	return caller.human
}

// approveCredentialRecord and denyCredentialRecord decide a machine login, whose decision carries
// the code the person typed. A secret request is decided on the broker's own page alone: the broker
// answers either route for one 403 DECIDE_ON_BROKER_PAGE with its approve_url, which /api/v1 relays
// as it relays every refusal of the broker's (relayBrokerResponse).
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

// --- POST .../{id}/dismiss ---

// dismissCredentialRecord takes an expired credential request, a secret request or a machine login
// whose deadline passed before anybody decided it, off the caller's list for good, and off every
// other list that holds it. Like a revoke it needs no code, so the browser's body carries nothing
// Dispatch reads: the approver is the caller. The broker allows it only for a person whose list
// holds the record, and refuses a record that can still be decided with 409 RECORD_PENDING and
// one that was decided, or cancelled before its deadline, with 409 RECORD_TERMINAL.
func (s *server) dismissCredentialRecord(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.decidingBrokerCaller(w, r)
	if !ok {
		return
	}
	body, err := client.Dismiss(r.Context(), r.PathValue("id"), model.CanonicalLogin(actor.ID))
	relayBrokerResponse(w, r, body, err)
}

// --- GET /api/v1/credential-grants, POST .../{id}/revoke ---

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

// revokeCredentialGrant ends a grant as the caller: the broker allows it only when the caller's
// login is the grant's approver or the person its enrollment acts for (an unmapped person's pod
// acts for no one), or, for a grant the model judge approved in anyone's stead, anyone who may see
// it; and, as an approver, only for a person Dispatch does not call a restricted member. The
// browser's body carries nothing Dispatch reads.
func (s *server) revokeCredentialGrant(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.decidingBrokerCaller(w, r)
	if !ok {
		return
	}
	body, err := client.RevokeByApprover(r.Context(), r.PathValue("id"), model.CanonicalLogin(actor.ID))
	relayBrokerResponse(w, r, body, err)
}

// --- GET /api/v1/machine-logins, POST .../{id}/revoke ---

// listMachineLogins answers the machine logins the caller may revoke that can still reach a
// secret: every service's login, whoever approved it, the caller's own machines', and the logins
// of the caller's own pods (pods whose Kubernetes account the broker's BROKER_POD_OPERATORS maps
// to the caller, and pods of a role namespace whose owner label named the caller at their login,
// each row's person naming them), an expired one whose sessions still run among them. Dispatch
// names the caller, so no one lists another person's machines or pods.
func (s *server) listMachineLogins(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.readingBrokerCaller(w, r)
	if !ok {
		return
	}
	body, err := client.MachineLogins(r.Context(), model.CanonicalLogin(actor.ID))
	relayBrokerResponse(w, r, body, err)
}

// revokeMachineLogin ends a machine login, expired or not, and with it every session that login
// enrolled (a service's login: every pod it started): the broker allows it for a service's login
// from anyone signed in, for a person's machine login only when the caller is the person who
// approved it, and for a person's pod login only when the caller is the login's person: the
// person the broker's BROKER_POD_OPERATORS maps the pod's account to, or, for a pod of a role
// namespace, the person its owner label named at its login. The browser's body carries nothing
// Dispatch reads.
func (s *server) revokeMachineLogin(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.decidingBrokerCaller(w, r)
	if !ok {
		return
	}
	body, err := client.RevokeMachineLogin(r.Context(), r.PathValue("id"), model.CanonicalLogin(actor.ID))
	relayBrokerResponse(w, r, body, err)
}

// --- GET /api/v1/signins, POST .../{id}/revoke ---

// listSignIns answers the sign-ins the caller made on their machines with `agent-secrets login`,
// one per box key they have not revoked. Dispatch names the person from its own session, never
// from the request, so nobody lists another person's sign-ins; the broker lists only that
// person's.
func (s *server) listSignIns(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.readingBrokerCaller(w, r)
	if !ok {
		return
	}
	body, err := client.SignIns(r.Context(), model.CanonicalLogin(actor.ID))
	relayBrokerResponse(w, r, body, err)
}

// revokeSignIn ends one of the caller's own sign-ins: that machine trades no token for them
// again and the access tokens already minted under it end with it, while their sign-ins on other
// machines keep working. Dispatch names the person, so a caller reaches none but their own: the
// broker answers a sign-in of anyone else as an unknown id. The browser's body carries nothing
// Dispatch reads.
func (s *server) revokeSignIn(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.decidingBrokerCaller(w, r)
	if !ok {
		return
	}
	body, err := client.RevokeSignIn(r.Context(), r.PathValue("id"), model.CanonicalLogin(actor.ID))
	relayBrokerResponse(w, r, body, err)
}

// --- GET /api/v1/credentials/capabilities, GET /api/v2/settings/credential-broker ---

// credentialCapabilities is what the credential pages may offer against the broker this Dispatch
// is configured with. It relays facts Dispatch reads from the broker rather than settings of its
// own: a browser reaches no broker, and a deployment that turns the device grant off turns it
// off in one place, the broker.
type credentialCapabilities struct {
	// Whether the page where a person types a machine's code is worth serving: whether, that
	// is, this broker still serves RFC 8628's device grant, read from its RFC 8414 metadata
	// (cipher.Client.Capabilities). False for a Dispatch with no broker at all,
	// where no code is ever printed for anyone to type.
	MachineCodePage bool `json:"machine_code_page"`
	// Whether this broker serves a Dispatch sign-in (BROKER_DISPATCH_SIGNIN=on), read from the
	// same metadata (its scopes_supported names the scope dispatch): the pages offer the sign-in's
	// guidance only where this and machine_code_page are both true. False for a Dispatch with no
	// broker, for a broker that serves none or predates them, and for one never read; a Dispatch
	// from before this field sends none, which a reader takes as false.
	DispatchSignIn bool `json:"dispatch_sign_in"`
}

// getCredentialCapabilities answers those facts. Unlike every other route here it answers for
// a Dispatch with no broker rather than 404 FEATURE_OFF, because the question it answers is
// exactly "what can this deployment do": a 404 would leave the page unable to tell a Dispatch
// with no broker from a route it failed to reach.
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
