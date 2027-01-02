package access

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/ciphercontrol"
	"github.com/sjawhar/envoy/cipherwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/brokercall"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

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
	answer, err := client.Grants(r.Context(), model.CanonicalLogin(actor.ID))
	WriteBrokerPage(s.Server, w, r, answer, err, brokercall.Grants, func(list cipherwire.ApproverGrantsResponse) []cipherwire.ApproverGrantResp { return list.Grants })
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
	answer, err := client.Pending(r.Context(), model.CanonicalLogin(actor.ID))
	WriteBrokerPage(s.Server, w, r, answer, err, brokercall.Pending, func(list cipherwire.PendingResponse) []cipherwire.PendingEntry { return list.Pending })
}

func (s *Server) putCredentialRequestStateV2(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.BrokerCaller(w, r)
	if !ok {
		return
	}
	id, login := r.PathValue("id"), model.CanonicalLogin(actor.ID)
	decision, state := cipherwire.DecideRequest{Approver: login}, ""
	switch body := core.V2BodyArm(r).(type) {
	case credentialRequestApproveV2Input:
		decision.Code, decision.Scopes, state = body.Code, body.Scopes, body.State
	case credentialRequestDenyV2Input:
		decision.Code, state = body.Code, body.State
	case credentialRequestDismissV2Input:
		state = body.State
	default:
		s.WriteHandlerError(w, r, fmt.Errorf("PUT %s: the state body was decoded as %T, which no state of a credential request is", r.URL.Path, body))
		return
	}
	if state != "approved" && namesMember(r, "scopes") {
		core.WriteError(w, r, apicode.InvalidBody, "scopes are what an approval grants: send them with state approved alone")
		return
	}
	if state == "dismissed" {
		s.dismissCredentialRequestV2(w, r, client, login)
		return
	}
	browser := BrokerApproverAtBrowser(r)
	var standing json.RawMessage
	if decision.Code != nil {
		record, raw, err := lookupMachineRecord(r.Context(), client, *decision.Code, browser)
		if err != nil {
			s.WriteBrokerLookupError(w, r, err)
			return
		}
		switch {
		case raw == nil || record.RecordID != id:
		case state == "denied" && record.Service != nil && *record.Service != "":
			if record.State == state {
				standing = raw
			}
		case decision.Scopes == nil && apiform.ChangesNothing(state, record.State, recordSetter(record, login), login):
			s.RelayBrokerResponse(w, r, raw, nil)
			return
		}
	}
	if err := s.BeforeOutsideWrite(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	decided, err := decideCredentialRequest(r.Context(), client, state == "approved", id, decision, browser)
	if err != nil {
		var brokerErr *ciphercontrol.RefusedError
		if standing != nil && errors.As(err, &brokerErr) &&
			brokerErr.Status == apicode.RecordTerminal.Status() && brokerErr.Refusal.Code == apicode.RecordTerminal.Name() {
			s.RelayBrokerResponse(w, r, standing, nil)
			return
		}
		s.RelayBrokerRefusalV2(w, r, err, brokercall.Decision)
		return
	}
	core.OutsideWriteMayStand(r.Context())
	if decision.Code == nil {
		s.RelayBrokerResponse(w, r, decided, nil)
		return
	}
	record, raw, err := lookupMachineRecord(r.Context(), client, *decision.Code, browser)
	switch {
	case err != nil:
		s.WriteBrokerLookupError(w, r, err)
	case raw == nil:
		s.WriteHandlerError(w, r, fmt.Errorf("the secrets broker decided credential request %s and then read no record by its code", id))
	case record.RecordID != id:
		s.WriteHandlerError(w, r, fmt.Errorf("the secrets broker decided credential request %s, and its code now reads record %s", id, record.RecordID))
	default:
		s.RelayBrokerResponse(w, r, raw, nil)
	}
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

func decideCredentialRequest(ctx context.Context, client *ciphercontrol.Approver, approve bool, id string, decision cipherwire.DecideRequest, browser bool) (json.RawMessage, error) {
	if approve {
		answer, err := client.Approve(ctx, id, decision, browser)
		return answer.Body, err
	}
	answer, err := client.Deny(ctx, id, decision, browser)
	return answer.Body, err
}

func (s *Server) dismissCredentialRequestV2(w http.ResponseWriter, r *http.Request, client *ciphercontrol.Approver, login string) {
	if err := s.BeforeOutsideWrite(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	dismissed, err := client.Dismiss(r.Context(), r.PathValue("id"), login)
	if err != nil {
		s.RelayBrokerRefusalV2(w, r, err, brokercall.Dismissal)
		return
	}
	s.RelayBrokerResponse(w, r, dismissed.Body, nil)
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

func lookupMachineRecord(ctx context.Context, client *ciphercontrol.Approver, code string, browser bool) (cipherwire.RecordResponse, json.RawMessage, error) {
	answer, err := client.MachineLookup(ctx, cipherwire.MachineLookupRequest{Code: code}, browser)
	var brokerErr *ciphercontrol.RefusedError
	if errors.As(err, &brokerErr) && brokerErr.Status == apicode.NoSuchCode.Status() && brokerErr.Refusal.Code == apicode.NoSuchCode.Name() {
		return cipherwire.RecordResponse{}, nil, nil
	}
	if err != nil {
		return cipherwire.RecordResponse{}, nil, &brokerCallError{call: brokercall.MachineLookup, err: err}
	}
	record, err := answer.Read()
	if err != nil {
		return cipherwire.RecordResponse{}, nil, err
	}
	return record, answer.Body, nil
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
	answer, err := client.MachineLookup(r.Context(), core.V2Body[cipherwire.MachineLookupRequest](r), BrokerApproverAtBrowser(r))
	if err != nil {
		s.RelayBrokerRefusalV2(w, r, err, brokercall.MachineLookup)
		return
	}
	s.RelayBrokerResponse(w, r, answer.Body, nil)
}

func (s *Server) listMachineLoginsV2(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.BrokerCaller(w, r)
	if !ok {
		return
	}
	answer, err := client.MachineLogins(r.Context(), model.CanonicalLogin(actor.ID))
	WriteBrokerPage(s.Server, w, r, answer, err, brokercall.MachineLogins, func(list cipherwire.LauncherCredentialsResponse) []cipherwire.LauncherCredentialResp {
		return list.Credentials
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
	answer, err := client.SignIns(r.Context(), model.CanonicalLogin(actor.ID))
	WriteBrokerPage(s.Server, w, r, answer, err, brokercall.SignIns, func(list cipherwire.PersonSignInsResponse) []cipherwire.PersonSignInResp { return list.SignIns })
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
	answer, err := client.RevokeSignIn(r.Context(), r.PathValue("id"), model.CanonicalLogin(actor.ID))
	if err != nil {
		s.RelayBrokerRefusalV2(w, r, err, brokercall.RevokeSignIn)
		return
	}
	revoked, err := answer.Read()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, signInRevokedV2{TokensEnded: revoked.TokensEnded})
}

const BrokerPageText = "limit 1 to 200 (default 50) and offset over what the broker answers, which Dispatch slices"

type BrokerListV2Query struct {
	core.PageQuery `dispatch:"private"`
}

func (s *Server) RelayBrokerRefusalV2(w http.ResponseWriter, r *http.Request, err error, call brokercall.Call) {
	var brokerErr *ciphercontrol.RefusedError
	if !errors.As(err, &brokerErr) {
		s.WriteBrokerUnanswered(w, r, err)
		return
	}
	kept := brokercall.KeptMembers(brokerErr.Body)
	code, declared := call.Code(brokerErr.Status, brokerErr.Refusal.Code)
	message := brokercall.FixedMessages[code]
	if !declared {
		code = apicode.AgentSecretsRefusalUndeclared
		message = brokercall.UndeclaredMessage(brokerErr.Status, brokerErr.Refusal.Code)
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

func WriteBrokerPage[List, Item any](s *core.Server, w http.ResponseWriter, r *http.Request, answer ciphercontrol.Answer[List], err error, call brokercall.Call, items func(List) []Item) {
	if err != nil {
		Of(s).RelayBrokerRefusalV2(w, r, err, call)
		return
	}
	list, err := answer.Read()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, core.PageOf(items(list), core.V2Query[BrokerListV2Query](r).PageQuery))
}
