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
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
)

var (
	credentialRequestMissingRefusal = apicode.Refusal{Condition: apicode.CredentialRequestMissing, Code: apicode.CredentialRequestNotFound}
	credentialGrantMissingRefusal   = apicode.Refusal{Condition: apicode.CredentialGrantMissing, Code: apicode.CredentialGrantNotFound}
	machineLoginMissingRefusal      = apicode.Refusal{Condition: apicode.MachineLoginMissing, Code: apicode.MachineLoginNotFound}
	signinMissingRefusal            = apicode.Refusal{Condition: apicode.SigninMissing, Code: apicode.SigninNotFound}
	scopesWithoutApprovalRefusal    = apicode.Refusal{Condition: apicode.ScopesWithoutApproval, Code: apicode.InvalidBody}
)

var (
	brokerApproverAccountInputRefusal = apicode.Refusal{Condition: apicode.BrokerApproverAccountInput, Code: apicode.ApproverAccountInput}
	brokerApproverIsGroupRefusal      = apicode.Refusal{Condition: apicode.BrokerApproverIsGroup, Code: apicode.ApproverIsGroup}
	brokerApproverReplacedRefusal     = apicode.Refusal{Condition: apicode.BrokerApproverReplaced, Code: apicode.ApproverReplaced}
	brokerApproverRequiredRefusal     = apicode.Refusal{Condition: apicode.BrokerApproverRequired, Code: apicode.ApproverRequired}

	brokerCodeMismatchRefusal = apicode.Refusal{Condition: apicode.BrokerCodeMismatch, Code: apicode.CodeMismatch}

	brokerCredentialIDInputRefusal   = apicode.Refusal{Condition: apicode.BrokerCredentialIDInput, Code: apicode.CredentialIDInput}
	brokerDatabaseUnavailableRefusal = apicode.Refusal{Condition: apicode.BrokerDatabaseUnavailable, Code: apicode.DatabaseUnavailable}
	brokerDecideOnBrokerPageRefusal  = apicode.Refusal{Condition: apicode.BrokerDecideOnBrokerPage, Code: apicode.DecideOnBrokerPage}
	brokerDispatchSigninOffRefusal   = apicode.Refusal{Condition: apicode.BrokerDispatchSigninOff, Code: apicode.DispatchSigninOff}
	brokerGrantIDInputRefusal        = apicode.Refusal{Condition: apicode.BrokerGrantIDInput, Code: apicode.GrantIDInput}
	brokerGrantMovingRefusal         = apicode.Refusal{Condition: apicode.BrokerGrantMoving, Code: apicode.GrantMoving}

	brokerInvalidDecisionRefusal  = apicode.Refusal{Condition: apicode.BrokerInvalidDecision, Code: apicode.InvalidDecision}
	brokerInvalidDismissalRefusal = apicode.Refusal{Condition: apicode.BrokerInvalidDismissal, Code: apicode.InvalidDismissal}

	brokerJudgeDecidesRefusal           = apicode.Refusal{Condition: apicode.BrokerJudgeDecides, Code: apicode.JudgeDecides}
	brokerKeyBindsReadTokenRefusal      = apicode.Refusal{Condition: apicode.BrokerKeyBindsReadToken, Code: apicode.KeyBindsReadToken}
	brokerKeyHoldsLiveCredentialRefusal = apicode.Refusal{Condition: apicode.BrokerKeyHoldsLiveCredential, Code: apicode.KeyHoldsLiveCredential}
	brokerMemberKindUncheckableRefusal  = apicode.Refusal{Condition: apicode.BrokerMemberKindUncheckable, Code: apicode.MemberKindUncheckable}

	brokerNotApproverRefusal              = apicode.Refusal{Condition: apicode.BrokerNotApprover, Code: apicode.NotApprover}
	brokerPersonRequiredRefusal           = apicode.Refusal{Condition: apicode.BrokerPersonRequired, Code: apicode.PersonRequired}
	brokerProjectAccessUnavailableRefusal = apicode.Refusal{Condition: apicode.BrokerProjectAccessUnavailable, Code: apicode.ProjectAccessUnavailable}
	brokerRecordIDInputRefusal            = apicode.Refusal{Condition: apicode.BrokerRecordIDInput, Code: apicode.RecordIDInput}
	brokerRecordPendingRefusal            = apicode.Refusal{Condition: apicode.BrokerRecordPending, Code: apicode.RecordPending}
	brokerRecordTerminalRefusal           = apicode.Refusal{Condition: apicode.BrokerRecordTerminal, Code: apicode.RecordTerminal}
	brokerRequestEndedRefusal             = apicode.Refusal{Condition: apicode.BrokerRequestEnded, Code: apicode.RequestEnded}

	brokerScopeNotAskedRefusal          = apicode.Refusal{Condition: apicode.BrokerScopeNotAsked, Code: apicode.ScopeNotAsked}
	brokerScopeNotConsentableRefusal    = apicode.Refusal{Condition: apicode.BrokerScopeNotConsentable, Code: apicode.ScopeNotConsentable}
	brokerScopesOnDenialRefusal         = apicode.Refusal{Condition: apicode.BrokerScopesOnDenial, Code: apicode.ScopesOnDenial}
	brokerScopesRequiredRefusal         = apicode.Refusal{Condition: apicode.BrokerScopesRequired, Code: apicode.ScopesRequired}
	brokerServiceLogsInWithTokenRefusal = apicode.Refusal{Condition: apicode.BrokerServiceLogsInWithToken, Code: apicode.ServiceLogsInWithToken}
	brokerSigninIDInputRefusal          = apicode.Refusal{Condition: apicode.BrokerSigninIDInput, Code: apicode.SigninIDInput}
	brokerStateInputRefusal             = apicode.Refusal{Condition: apicode.BrokerStateInput, Code: apicode.StateInput}
)

var (
	brokerGrantsCall = core.BrokerCall{
		Routes:   []string{"GET /v1/grants"},
		Refusals: []apicode.Refusal{brokerApproverIsGroupRefusal, brokerApproverRequiredRefusal, core.BrokerInternalRefusal},
	}
	brokerRevokeGrantCall = core.BrokerCall{
		Routes: []string{"POST /v1/grants/{id}/revoke-by-approver"},
		Refusals: []apicode.Refusal{
			brokerApproverIsGroupRefusal, brokerApproverRequiredRefusal, brokerGrantIDInputRefusal, brokerGrantMovingRefusal,
			core.BrokerInternalRefusal, core.BrokerInvalidRevokeRefusal, brokerMemberKindUncheckableRefusal, brokerNotApproverRefusal,
			brokerProjectAccessUnavailableRefusal, brokerRequestEndedRefusal, core.BrokerRequestTooLargeRefusal,
		},
		Missing: credentialGrantMissingRefusal,
	}
	brokerPendingCall = core.BrokerCall{
		Routes: []string{"GET /v1/pending"},
		Refusals: []apicode.Refusal{
			brokerApproverIsGroupRefusal, brokerApproverRequiredRefusal, core.BrokerInternalRefusal, brokerRequestEndedRefusal,
			brokerStateInputRefusal,
		},
	}
	brokerDecisionCall = core.BrokerCall{
		Routes: []string{"POST /v1/credential-requests/{record}/approve", "POST /v1/credential-requests/{record}/deny"},
		Refusals: []apicode.Refusal{
			brokerApproverAccountInputRefusal, brokerApproverIsGroupRefusal, brokerApproverReplacedRefusal, brokerApproverRequiredRefusal,
			core.BrokerBrowserSignInRequiredRefusal,
			brokerCodeMismatchRefusal, core.BrokerCodeRequiredRefusal,
			brokerDatabaseUnavailableRefusal,
			brokerDecideOnBrokerPageRefusal, brokerDispatchSigninOffRefusal, core.BrokerInternalRefusal, brokerInvalidDecisionRefusal,
			brokerJudgeDecidesRefusal, brokerKeyBindsReadTokenRefusal, brokerKeyHoldsLiveCredentialRefusal,
			brokerMemberKindUncheckableRefusal, brokerNotApproverRefusal, brokerProjectAccessUnavailableRefusal,
			brokerRecordIDInputRefusal, brokerRecordTerminalRefusal, core.BrokerRequestTooLargeRefusal, brokerScopeNotAskedRefusal,
			brokerScopeNotConsentableRefusal, brokerScopesOnDenialRefusal, brokerScopesRequiredRefusal,
			brokerServiceLogsInWithTokenRefusal,
		},
		Mapped: []core.BrokerMappedRefusal{
			{Status: http.StatusForbidden, Name: "MEMBERSHIP_HELD", Code: apicode.MembershipHeld},
			{Status: http.StatusServiceUnavailable, Name: "HOLD_UNCHECKABLE", Code: apicode.IdentityUnavailable},
		},
		Missing: credentialRequestMissingRefusal,
	}
	brokerDismissalCall = core.BrokerCall{
		Routes: []string{"POST /v1/credential-requests/{record}/dismiss"},
		Refusals: []apicode.Refusal{
			brokerApproverIsGroupRefusal, brokerApproverRequiredRefusal, core.BrokerInternalRefusal, brokerInvalidDismissalRefusal,
			brokerMemberKindUncheckableRefusal, brokerNotApproverRefusal, brokerProjectAccessUnavailableRefusal,
			brokerRecordIDInputRefusal, brokerRecordPendingRefusal, brokerRecordTerminalRefusal, core.BrokerRequestTooLargeRefusal,
		},
		Missing: credentialRequestMissingRefusal,
	}

	brokerMachineLoginsCall = core.BrokerCall{
		Routes:   []string{"GET /v1/launcher-credentials"},
		Refusals: []apicode.Refusal{brokerApproverIsGroupRefusal, brokerApproverRequiredRefusal, core.BrokerInternalRefusal},
	}
	brokerRevokeMachineLoginCall = core.BrokerCall{
		Routes: []string{"POST /v1/launcher-credentials/{id}/revoke-by-approver"},
		Refusals: []apicode.Refusal{
			brokerApproverIsGroupRefusal, brokerApproverRequiredRefusal, brokerCredentialIDInputRefusal, core.BrokerInternalRefusal,
			core.BrokerInvalidRevokeRefusal, brokerNotApproverRefusal, core.BrokerRequestTooLargeRefusal,
		},
		Missing: machineLoginMissingRefusal,
	}
	brokerSignInsCall = core.BrokerCall{
		Routes:   []string{"GET /v1/person-signins"},
		Refusals: []apicode.Refusal{core.BrokerInternalRefusal, brokerPersonRequiredRefusal},
	}
	brokerRevokeSignInCall = core.BrokerCall{
		Routes: []string{"POST /v1/person-signins/{id}/revoke"},
		Refusals: []apicode.Refusal{
			core.BrokerInternalRefusal, core.BrokerInvalidRevokeRefusal, brokerPersonRequiredRefusal, core.BrokerRequestTooLargeRefusal,
			brokerSigninIDInputRefusal,
		},
		Missing: signinMissingRefusal,
	}
)

var brokerCalls = []core.BrokerCall{
	brokerGrantsCall, brokerRevokeGrantCall, brokerPendingCall, brokerDecisionCall, brokerDismissalCall,
	core.BrokerLookupCall, brokerMachineLoginsCall, brokerRevokeMachineLoginCall, brokerSignInsCall, brokerRevokeSignInCall,
}

const (
	brokerUnreadableMessage = "the secrets broker returned an unreadable error"

	brokerRecordMissingMessage = "the secrets broker holds no record with this id"
)

func BrokerFixedCode(status int, name string) (apicode.Code, string, bool) {
	for code, message := range core.BrokerFixedMessages {
		if code.Name() == name && code.Status() == status {
			return code, message, true
		}
	}
	var none apicode.Code
	return none, "", false
}

func BrokerMessageOnWire(status int, name string) (string, bool) {
	if name == apicode.AgentSecretsUnavailable.V1Name() {
		if status == http.StatusServiceUnavailable {
			return core.BrokerUnreachableMessage, true
		}
		return brokerUnreadableMessage, true
	}
	if status == http.StatusNotFound && name == apicode.NotFound.Name() {
		return brokerRecordMissingMessage, true
	}
	for _, call := range brokerCalls {
		if code, declared := call.Code(status, name); declared {
			return core.BrokerFixedMessages[code], true
		}
	}
	if _, message, fixed := BrokerFixedCode(status, name); fixed {
		return message, true
	}
	return "", false
}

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
	core.WriteBrokerPage(s.Server, w, r, body, err, brokerGrantsCall, func(answer cipherwire.ApproverGrantsResponse) []cipherwire.ApproverGrantResp { return answer.Grants })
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
		s.RelayBrokerRefusalV2(w, r, err, brokerRevokeGrantCall)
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
	core.WriteBrokerPage(s.Server, w, r, body, err, brokerPendingCall, func(answer cipherwire.PendingResponse) []cipherwire.PendingEntry { return answer.Pending })
}

func (s *Server) putCredentialRequestStateV2(w http.ResponseWriter, r *http.Request) {
	actor, client, ok := s.BrokerCaller(w, r)
	if !ok {
		return
	}
	id, login := r.PathValue("id"), model.CanonicalLogin(actor.ID)
	decision, state := cipher.Decision{Approver: login}, ""
	var decide func(ctx context.Context, recordID string, d cipher.Decision, browser bool) (json.RawMessage, error)
	switch body := core.V2BodyArm(r).(type) {
	case credentialRequestApproveV2Input:
		decision.Code, decision.Scopes, state, decide = body.Code, body.Scopes, body.State, client.Approve
	case credentialRequestDenyV2Input:
		decision.Code, state, decide = body.Code, body.State, client.Deny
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
	browser := core.BrokerApproverAtBrowser(r)
	var standing json.RawMessage
	if decision.Code != nil {
		early, ok := s.checkCredentialDecision(w, r, actor)
		if !ok {
			return
		}
		early.stop()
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
	write, ok := s.checkCredentialDecision(w, r, actor)
	if !ok {
		return
	}
	defer write.stop()
	if err := s.BeforeOutsideWrite(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	decided, err := decide(write.ctx, id, decision, browser)
	if s.refuseDecisionDeadline(w, r, write, err) {
		return
	}
	if err != nil {
		var brokerErr *cipher.Error
		if standing != nil && errors.As(err, &brokerErr) &&
			brokerErr.Status == apicode.RecordTerminal.Status() && brokerErr.Code == apicode.RecordTerminal.Name() {
			s.RelayBrokerResponse(w, r, standing, nil)
			return
		}
		s.RelayBrokerRefusalV2(w, r, err, brokerDecisionCall)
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

func (s *Server) dismissCredentialRequestV2(w http.ResponseWriter, r *http.Request, client *cipher.Client, login string) {
	if err := s.BeforeOutsideWrite(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	dismissed, err := client.Dismiss(r.Context(), r.PathValue("id"), login)
	if err != nil {
		s.RelayBrokerRefusalV2(w, r, err, brokerDismissalCall)
		return
	}
	s.RelayBrokerResponse(w, r, dismissed, nil)
}

type brokerLookupError struct{ err error }

func (e *brokerLookupError) Error() string { return e.err.Error() }
func (e *brokerLookupError) Unwrap() error { return e.err }

func (s *Server) WriteBrokerLookupError(w http.ResponseWriter, r *http.Request, err error) {
	var call *brokerLookupError
	if errors.As(err, &call) {
		s.RelayBrokerRefusalV2(w, r, call.err, core.BrokerLookupCall)
		return
	}
	s.WriteHandlerError(w, r, err)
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
		return cipherwire.RecordResponse{}, nil, &brokerLookupError{err: err}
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
	body, err := client.MachineLookup(r.Context(), request, core.BrokerApproverAtBrowser(r))
	if err != nil {
		s.RelayBrokerRefusalV2(w, r, err, core.BrokerLookupCall)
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
	core.WriteBrokerPage(s.Server, w, r, body, err, brokerMachineLoginsCall, func(answer cipherwire.LauncherCredentialsResponse) []cipherwire.LauncherCredentialResp {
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
		s.RelayBrokerRefusalV2(w, r, err, brokerRevokeMachineLoginCall)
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
	core.WriteBrokerPage(s.Server, w, r, body, err, brokerSignInsCall, func(answer cipherwire.PersonSignInsResponse) []cipherwire.PersonSignInResp { return answer.SignIns })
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
		s.RelayBrokerRefusalV2(w, r, err, brokerRevokeSignInCall)
		return
	}
	var revoked cipherwire.PersonSignInRevokedResponse
	if err := json.Unmarshal(body, &revoked); err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read the secrets broker's sign-in revoke: %w", err))
		return
	}
	core.WriteJSON(w, http.StatusOK, signInRevokedV2{TokensEnded: revoked.TokensEnded})
}
