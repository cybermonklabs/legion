package access

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/cipherwire"
	"github.com/sjawhar/envoy/dispatchops/credentialrequests"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/brokercall"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const scopesWithoutApprovalMessage = "scopes are what an approval grants: send them with state approved alone"

var scopesWithoutApprovalRefusal = apicode.Refusal{Condition: apicode.ScopesWithoutApproval, Code: apicode.InvalidBody}

type credentialRequestApproveV2Input struct {
	State  string    `json:"state" enum:"approved"`
	Code   *string   `json:"code"`
	Scopes *[]string `json:"scopes" description:"The scopes a Dispatch sign-in's approval grants, of those the sign-in asked for; [] grants none. The approval of a box-approve request names approve alone. A machine login takes none."`
}

type credentialRequestDenyV2Input struct {
	State string  `json:"state" enum:"denied"`
	Code  *string `json:"code"`
}

type credentialRequestDismissV2Input struct {
	State string `json:"state" enum:"dismissed"`
}

type signInRevokedV2 struct {
	TokensEnded int `json:"tokens_ended"`
}

func (s *Server) listCredentialGrantsV2(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.BrokerCaller(w, r)
	if !ok {
		return
	}
	body, err := client.Grants(r.Context(), model.CanonicalLogin(actor.ID))
	WriteBrokerPage(s.Server, w, r, body, err, brokercall.Grants, func(answer cipherwire.ApproverGrantsResponse) []cipherwire.ApproverGrantResp { return answer.Grants })
}

func (s *Server) revokeCredentialGrantV2(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.BrokerCaller(w, r)
	if !ok {
		return
	}
	if err := s.BeforeOutsideWrite(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if _, err := client.RevokeByApprover(r.Context(), r.PathValue("id"), model.CanonicalLogin(actor.ID)); err != nil {
		s.RelayBrokerRefusalV2(w, r, err, brokercall.RevokeGrant)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) listCredentialRequestsV2(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.BrokerCaller(w, r)
	if !ok {
		return
	}
	body, err := client.Pending(r.Context(), model.CanonicalLogin(actor.ID))
	WriteBrokerPage(s.Server, w, r, body, err, brokercall.Pending, func(answer cipherwire.PendingResponse) []cipherwire.PendingEntry { return answer.Pending })
}

func (s *Server) putCredentialRequestStateV2(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.BrokerCaller(w, r)
	if !ok {
		return
	}
	asked := credentialDecision{
		Decision: cipher.Decision{Approver: model.CanonicalLogin(actor.ID)},
		RecordID: r.PathValue("id"), Browser: BrokerApproverAtBrowser(r),
	}
	switch body := core.V2BodyArm(r).(type) {
	case credentialRequestApproveV2Input:
		asked.Code, asked.Scopes, asked.State = body.Code, body.Scopes, body.State
	case credentialRequestDenyV2Input:
		asked.Code, asked.State = body.Code, body.State
	case credentialRequestDismissV2Input:
		asked.State = body.State
	default:
		s.WriteHandlerError(w, r, fmt.Errorf("PUT %s: the state body was decoded as %T, which no state of a credential request is", r.URL.Path, body))
		return
	}
	if asked.State != credentialrequests.Approved && namesMember(r, "scopes") {
		core.WriteError(w, r, apicode.InvalidBody, scopesWithoutApprovalMessage)
		return
	}
	said, err := s.settleCredentialRequest(r.Context(), client, asked)
	if err != nil {
		s.WriteBrokerLookupError(w, r, err)
		return
	}
	s.RelayBrokerResponse(w, r, said, nil)
}

func namesMember(r *http.Request, name string) bool {
	decoded, _ := core.DecodedV2(r)
	for member, raw := range decoded.Members {
		if strings.EqualFold(member, name) && string(raw) != "null" {
			return true
		}
	}
	return false
}

// brokerCallError is a call of the secrets broker that failed.
type brokerCallError struct {
	call brokercall.Call
	err  error
}

func (e *brokerCallError) Error() string { return e.err.Error() }
func (e *brokerCallError) Unwrap() error { return e.err }

func (s *Server) WriteBrokerLookupError(w http.ResponseWriter, r *http.Request, err error) {
	if !s.AnswersBrokerLookup(w, r, err) {
		s.WriteHandlerError(w, r, err)
	}
}

// AnswersBrokerLookup answers err with the broker's refusal and reports true where a call of the broker
// failed.
func (s *Server) AnswersBrokerLookup(w http.ResponseWriter, r *http.Request, err error) bool {
	failed, ok := errors.AsType[*brokerCallError](err)
	if !ok {
		return false
	}
	s.RelayBrokerRefusalV2(w, r, failed.err, failed.call)
	return true
}

func lookupMachineRecord(ctx context.Context, client *cipher.Client, code string, browser bool) (cipherwire.RecordResponse, json.RawMessage, error) {
	request, err := json.Marshal(cipherwire.MachineLookupRequest{Code: code})
	if err != nil {
		return cipherwire.RecordResponse{}, nil, fmt.Errorf("encode a machine-login lookup: %w", err)
	}
	raw, err := client.MachineLookup(ctx, request, browser)
	var brokerErr *cipher.Error
	if errors.As(err, &brokerErr) && brokerErr.Status == apicode.NoSuchCode.Status() && brokerErr.Code == apicode.NoSuchCode.Name() {
		return cipherwire.RecordResponse{}, nil, nil
	}
	if err != nil {
		return cipherwire.RecordResponse{}, nil, &brokerCallError{call: brokercall.MachineLookup, err: err}
	}
	var record cipherwire.RecordResponse
	if err := json.Unmarshal(raw, &record); err != nil {
		return cipherwire.RecordResponse{}, nil, fmt.Errorf("read the secrets broker's machine login: %w", err)
	}
	return record, raw, nil
}

func recordSetter(stored cipherwire.RecordResponse, login string) apiform.Setter {
	service := ""
	if stored.Service != nil {
		service = *stored.Service
	}
	if cipherclient.MayDecide(stored.Kind, stored.Approver, service, login) {
		return apiform.SetBy(login)
	}
	return apiform.SetBy("")
}

func (s *Server) lookupMachineLoginV2(w http.ResponseWriter, r *http.Request) {
	_, client, ok := s.BrokerCaller(w, r)
	if !ok {
		return
	}
	request, err := json.Marshal(core.V2Body[cipherwire.MachineLookupRequest](r))
	if err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("encode a machine-login lookup: %w", err))
		return
	}
	body, err := client.MachineLookup(r.Context(), request, BrokerApproverAtBrowser(r))
	if err != nil {
		s.RelayBrokerRefusalV2(w, r, err, brokercall.MachineLookup)
		return
	}
	s.RelayBrokerResponse(w, r, body, nil)
}

func (s *Server) listMachineLoginsV2(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.BrokerCaller(w, r)
	if !ok {
		return
	}
	body, err := client.MachineLogins(r.Context(), model.CanonicalLogin(actor.ID))
	WriteBrokerPage(s.Server, w, r, body, err, brokercall.MachineLogins, func(answer cipherwire.LauncherCredentialsResponse) []cipherwire.LauncherCredentialResp {
		return answer.Credentials
	})
}

func (s *Server) revokeMachineLoginV2(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.BrokerCaller(w, r)
	if !ok {
		return
	}
	if err := s.BeforeOutsideWrite(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if _, err := client.RevokeMachineLogin(r.Context(), r.PathValue("id"), model.CanonicalLogin(actor.ID)); err != nil {
		s.RelayBrokerRefusalV2(w, r, err, brokercall.RevokeMachineLogin)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) listSignInsV2(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.BrokerCaller(w, r)
	if !ok {
		return
	}
	body, err := client.SignIns(r.Context(), model.CanonicalLogin(actor.ID))
	WriteBrokerPage(s.Server, w, r, body, err, brokercall.SignIns, func(answer cipherwire.PersonSignInsResponse) []cipherwire.PersonSignInResp { return answer.SignIns })
}

func (s *Server) revokeSignInV2(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.BrokerCaller(w, r)
	if !ok {
		return
	}
	if err := s.BeforeOutsideWrite(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	body, err := client.RevokeSignIn(r.Context(), r.PathValue("id"), model.CanonicalLogin(actor.ID))
	if err != nil {
		s.RelayBrokerRefusalV2(w, r, err, brokercall.RevokeSignIn)
		return
	}
	var revoked cipherwire.PersonSignInRevokedResponse
	if err := json.Unmarshal(body, &revoked); err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read the secrets broker's sign-in revoke: %w", err))
		return
	}
	routing.WriteJSON(w, http.StatusOK, signInRevokedV2{TokensEnded: revoked.TokensEnded})
}

const BrokerPageText = "limit 1 to 200 (default 50) and offset over what the broker answers, which Dispatch slices"

type BrokerListV2Query struct {
	core.PageQuery `dispatch:"private"`
}

func (s *Server) RelayBrokerRefusalV2(w http.ResponseWriter, r *http.Request, err error, call brokercall.Call) {
	var brokerErr *cipher.Error
	if !errors.As(err, &brokerErr) {
		s.WriteBrokerUnanswered(w, r, err)
		return
	}
	kept := brokercall.KeptMembers(brokerErr.Body)
	code, declared := call.Code(brokerErr.Status, brokerErr.Code)
	message := brokercall.FixedMessages[code]
	if !declared {
		code = apicode.AgentSecretsRefusalUndeclared
		message = brokercall.UndeclaredMessage(brokerErr.Status, brokerErr.Code)
	}
	name, status, _ := apirefusal.VersionPair(core.RequestRefusalForm(r), code)
	s.Log().WarnContext(r.Context(), "dispatch: converted the secrets broker's refusal", core.RefusalConversionFields(r, err, name, status)...)
	if code.Status() == http.StatusServiceUnavailable && brokerErr.RetryAfter != "" {
		w.Header().Set("Retry-After", brokerErr.RetryAfter)
	}
	core.WriteBody(w, r, code, 0, func(name string) any {
		return kept.Refusal(name, message)
	})
}

func WriteBrokerPage[Answer, Item any](s *core.Server, w http.ResponseWriter, r *http.Request, body json.RawMessage, err error, call brokercall.Call, items func(Answer) []Item) {
	if err != nil {
		Of(s).RelayBrokerRefusalV2(w, r, err, call)
		return
	}
	var answer Answer
	if err := json.Unmarshal(body, &answer); err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read the secrets broker's list: %w", err))
		return
	}
	routing.WriteJSON(w, http.StatusOK, core.PageOf(items(answer), core.V2Query[BrokerListV2Query](r).PageQuery))
}
