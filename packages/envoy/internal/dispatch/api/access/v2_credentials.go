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
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"slices"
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

	brokerCredentialIDInputRefusal  = apicode.Refusal{Condition: apicode.BrokerCredentialIDInput, Code: apicode.CredentialIDInput}
	brokerDecideOnBrokerPageRefusal = apicode.Refusal{Condition: apicode.BrokerDecideOnBrokerPage, Code: apicode.DecideOnBrokerPage}
	brokerDispatchSigninOffRefusal  = apicode.Refusal{Condition: apicode.BrokerDispatchSigninOff, Code: apicode.DispatchSigninOff}
	brokerGrantIDInputRefusal       = apicode.Refusal{Condition: apicode.BrokerGrantIDInput, Code: apicode.GrantIDInput}
	brokerGrantMovingRefusal        = apicode.Refusal{Condition: apicode.BrokerGrantMoving, Code: apicode.GrantMoving}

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
	brokerGrantsCall = BrokerCall{
		Routes:   []string{"GET /v1/grants"},
		Refusals: []apicode.Refusal{brokerApproverIsGroupRefusal, brokerApproverRequiredRefusal, BrokerInternalRefusal},
	}
	brokerRevokeGrantCall = BrokerCall{
		Routes: []string{"POST /v1/grants/{id}/revoke-by-approver"},
		Refusals: []apicode.Refusal{
			brokerApproverIsGroupRefusal, brokerApproverRequiredRefusal, brokerGrantIDInputRefusal, brokerGrantMovingRefusal,
			BrokerInternalRefusal, BrokerInvalidRevokeRefusal, brokerMemberKindUncheckableRefusal, brokerNotApproverRefusal,
			brokerProjectAccessUnavailableRefusal, brokerRequestEndedRefusal, BrokerRequestTooLargeRefusal,
		},
		Missing: credentialGrantMissingRefusal,
	}
	brokerPendingCall = BrokerCall{
		Routes: []string{"GET /v1/pending"},
		Refusals: []apicode.Refusal{
			brokerApproverIsGroupRefusal, brokerApproverRequiredRefusal, BrokerInternalRefusal, brokerRequestEndedRefusal,
			brokerStateInputRefusal,
		},
	}
	brokerDecisionCall = BrokerCall{
		Routes: []string{"POST /v1/credential-requests/{record}/approve", "POST /v1/credential-requests/{record}/deny"},
		Refusals: []apicode.Refusal{
			brokerApproverAccountInputRefusal, brokerApproverIsGroupRefusal, brokerApproverReplacedRefusal, brokerApproverRequiredRefusal,
			BrokerBrowserSignInRequiredRefusal,
			brokerCodeMismatchRefusal, BrokerCodeRequiredRefusal,
			brokerDecideOnBrokerPageRefusal, brokerDispatchSigninOffRefusal, BrokerInternalRefusal, brokerInvalidDecisionRefusal,
			brokerJudgeDecidesRefusal, brokerKeyBindsReadTokenRefusal, brokerKeyHoldsLiveCredentialRefusal,
			brokerMemberKindUncheckableRefusal, brokerNotApproverRefusal, brokerProjectAccessUnavailableRefusal,
			brokerRecordIDInputRefusal, brokerRecordTerminalRefusal, BrokerRequestTooLargeRefusal, brokerScopeNotAskedRefusal,
			brokerScopeNotConsentableRefusal, brokerScopesOnDenialRefusal, brokerScopesRequiredRefusal,
			brokerServiceLogsInWithTokenRefusal,
		},
		Missing: credentialRequestMissingRefusal,
	}
	brokerDismissalCall = BrokerCall{
		Routes: []string{"POST /v1/credential-requests/{record}/dismiss"},
		Refusals: []apicode.Refusal{
			brokerApproverIsGroupRefusal, brokerApproverRequiredRefusal, BrokerInternalRefusal, brokerInvalidDismissalRefusal,
			brokerMemberKindUncheckableRefusal, brokerNotApproverRefusal, brokerProjectAccessUnavailableRefusal,
			brokerRecordIDInputRefusal, brokerRecordPendingRefusal, brokerRecordTerminalRefusal, BrokerRequestTooLargeRefusal,
		},
		Missing: credentialRequestMissingRefusal,
	}

	brokerMachineLoginsCall = BrokerCall{
		Routes:   []string{"GET /v1/launcher-credentials"},
		Refusals: []apicode.Refusal{brokerApproverIsGroupRefusal, brokerApproverRequiredRefusal, BrokerInternalRefusal},
	}
	brokerRevokeMachineLoginCall = BrokerCall{
		Routes: []string{"POST /v1/launcher-credentials/{id}/revoke-by-approver"},
		Refusals: []apicode.Refusal{
			brokerApproverIsGroupRefusal, brokerApproverRequiredRefusal, brokerCredentialIDInputRefusal, BrokerInternalRefusal,
			BrokerInvalidRevokeRefusal, brokerNotApproverRefusal, BrokerRequestTooLargeRefusal,
		},
		Missing: machineLoginMissingRefusal,
	}
	brokerSignInsCall = BrokerCall{
		Routes:   []string{"GET /v1/person-signins"},
		Refusals: []apicode.Refusal{BrokerInternalRefusal, brokerPersonRequiredRefusal},
	}
	brokerRevokeSignInCall = BrokerCall{
		Routes: []string{"POST /v1/person-signins/{id}/revoke"},
		Refusals: []apicode.Refusal{
			BrokerInternalRefusal, BrokerInvalidRevokeRefusal, brokerPersonRequiredRefusal, BrokerRequestTooLargeRefusal,
			brokerSigninIDInputRefusal,
		},
		Missing: signinMissingRefusal,
	}
)

var brokerCalls = []BrokerCall{
	brokerGrantsCall, brokerRevokeGrantCall, brokerPendingCall, brokerDecisionCall, brokerDismissalCall,
	BrokerLookupCall, brokerMachineLoginsCall, brokerRevokeMachineLoginCall, brokerSignInsCall, brokerRevokeSignInCall,
	brokerEnvoyTokenCall,
}

const (
	brokerUnreadableMessage = "the secrets broker returned an unreadable error"

	brokerRecordMissingMessage = "the secrets broker holds no record with this id"
)

func BrokerFixedCode(status int, name string) (apicode.Code, string, bool) {
	for code, message := range BrokerFixedMessages {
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
			return BrokerUnreachableMessage, true
		}
		return brokerUnreadableMessage, true
	}
	if status == http.StatusNotFound && name == apicode.NotFound.Name() {
		return brokerRecordMissingMessage, true
	}
	for _, call := range brokerCalls {
		if code, declared := call.Code(status, name); declared {
			return BrokerFixedMessages[code], true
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
	answer, err := client.Grants(r.Context(), model.CanonicalLogin(actor.ID))
	WriteBrokerPage(s.Server, w, r, answer, err, brokerGrantsCall, func(list cipherwire.ApproverGrantsResponse) []cipherwire.ApproverGrantResp { return list.Grants })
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
	answer, err := client.Pending(r.Context(), model.CanonicalLogin(actor.ID))
	WriteBrokerPage(s.Server, w, r, answer, err, brokerPendingCall, func(list cipherwire.PendingResponse) []cipherwire.PendingEntry { return list.Pending })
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
		s.RelayBrokerRefusalV2(w, r, err, brokerDismissalCall)
		return
	}
	s.RelayBrokerResponse(w, r, dismissed.Body, nil)
}

type brokerLookupError struct{ err error }

func (e *brokerLookupError) Error() string { return e.err.Error() }
func (e *brokerLookupError) Unwrap() error { return e.err }

func (s *Server) WriteBrokerLookupError(w http.ResponseWriter, r *http.Request, err error) {
	if !s.AnswersBrokerLookup(w, r, err) {
		s.WriteHandlerError(w, r, err)
	}
}

// AnswersBrokerLookup answers err with the broker's refusal and reports true where a machine lookup
// failed at the broker.
func (s *Server) AnswersBrokerLookup(w http.ResponseWriter, r *http.Request, err error) bool {
	call, ok := errors.AsType[*brokerLookupError](err)
	if !ok {
		return false
	}
	s.RelayBrokerRefusalV2(w, r, call.err, BrokerLookupCall)
	return true
}

func lookupMachineRecord(ctx context.Context, client *ciphercontrol.Approver, code string, browser bool) (cipherwire.RecordResponse, json.RawMessage, error) {
	answer, err := client.MachineLookup(ctx, cipherwire.MachineLookupRequest{Code: code}, browser)
	var brokerErr *ciphercontrol.RefusedError
	if errors.As(err, &brokerErr) && brokerErr.Status == apicode.NoSuchCode.Status() && brokerErr.Refusal.Code == apicode.NoSuchCode.Name() {
		return cipherwire.RecordResponse{}, nil, nil
	}
	if err != nil {
		return cipherwire.RecordResponse{}, nil, &brokerLookupError{err: err}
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
		s.RelayBrokerRefusalV2(w, r, err, BrokerLookupCall)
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
	WriteBrokerPage(s.Server, w, r, answer, err, brokerMachineLoginsCall, func(list cipherwire.LauncherCredentialsResponse) []cipherwire.LauncherCredentialResp {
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
	answer, err := client.SignIns(r.Context(), model.CanonicalLogin(actor.ID))
	WriteBrokerPage(s.Server, w, r, answer, err, brokerSignInsCall, func(list cipherwire.PersonSignInsResponse) []cipherwire.PersonSignInResp { return list.SignIns })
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
		s.RelayBrokerRefusalV2(w, r, err, brokerRevokeSignInCall)
		return
	}
	revoked, err := answer.Read()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, signInRevokedV2{TokensEnded: revoked.TokensEnded})
}

var (
	BrokerUnconfiguredRefusal      = apicode.Refusal{Condition: apicode.BrokerUnconfigured, Code: apicode.FeatureOff}
	brokerUnreachableRefusal       = apicode.Refusal{Condition: apicode.BrokerUnreachable, Code: apicode.AgentSecretsUnavailable}
	accountTokenUnreadableRefusal  = apicode.Refusal{Condition: apicode.ServiceAccountTokenUnreadable, Code: apicode.AgentSecretsAccountTokenUnreadable}
	brokerRefusalUndeclaredRefusal = apicode.Refusal{Condition: apicode.BrokerRefusalUndeclared, Code: apicode.AgentSecretsRefusalUndeclared}
)

var (
	BrokerBrowserSignInRequiredRefusal = apicode.Refusal{Condition: apicode.BrokerBrowserSignInRequired, Code: apicode.BrowserSignInRequired}

	BrokerCodeRequiredRefusal = apicode.Refusal{Condition: apicode.BrokerCodeRequired, Code: apicode.CodeRequired}

	BrokerInternalRefusal = apicode.Refusal{Condition: apicode.BrokerInternal, Code: apicode.InternalError}

	brokerInvalidLookupRefusal = apicode.Refusal{Condition: apicode.BrokerInvalidLookup, Code: apicode.InvalidLookup}
	BrokerInvalidRevokeRefusal = apicode.Refusal{Condition: apicode.BrokerInvalidRevoke, Code: apicode.InvalidRevoke}

	brokerNoSuchCodeRefusal = apicode.Refusal{Condition: apicode.BrokerNoSuchCode, Code: apicode.NoSuchCode}

	BrokerRequestTooLargeRefusal = apicode.Refusal{Condition: apicode.BodyTooLarge, Code: apicode.RequestTooLarge}
)

type brokerAccountRefusal struct {
	BrokerStatus int
	Refusal      apicode.Refusal
}

var brokerAccountRefusals = []brokerAccountRefusal{
	{http.StatusForbidden, apicode.Refusal{Condition: apicode.BrokerAccountLacksPower, Code: apicode.AccountLacksPower}},
	{http.StatusForbidden, apicode.Refusal{Condition: apicode.BrokerAccountNotListed, Code: apicode.AccountNotListed}},
	{http.StatusUnauthorized, apicode.Refusal{Condition: apicode.BrokerAccountTokenExpired, Code: apicode.AccountTokenExpired}},
	{http.StatusUnauthorized, apicode.Refusal{Condition: apicode.BrokerAccountTokenInvalid, Code: apicode.AccountTokenInvalid}},
	{http.StatusUnauthorized, apicode.Refusal{Condition: apicode.BrokerAccountTokenTooLongLived, Code: apicode.AccountTokenTooLongLived}},
	{http.StatusUnauthorized, apicode.Refusal{Condition: apicode.BrokerAccountTokensOff, Code: apicode.AccountTokensOff}},
	{http.StatusForbidden, apicode.Refusal{Condition: apicode.BrokerServiceEnded, Code: apicode.ServiceEnded}},
	{http.StatusServiceUnavailable, apicode.Refusal{Condition: apicode.BrokerDatabaseUnavailable, Code: apicode.DatabaseUnavailable}},
	{http.StatusServiceUnavailable, apicode.Refusal{Condition: apicode.BrokerIssuerUnavailable, Code: apicode.IssuerUnavailable}},
	{http.StatusTooManyRequests, apicode.Refusal{Condition: apicode.BrokerRateLimited, Code: apicode.RateLimited}},
}

type BrokerCall struct {
	Routes   []string
	Refusals []apicode.Refusal
	Missing  apicode.Refusal
}

// BrokerCodeName is the name that Dispatch gives the broker's code name on both API versions: the
// name itself, but for service_ended, which has no shape of a code of Dispatch
// (apicode.IsValidCodeShape).
func BrokerCodeName(name string) string {
	if name == "service_ended" {
		return apicode.ServiceEnded.Name()
	}
	return name
}

func (call BrokerCall) Code(status int, name string) (code apicode.Code, declared bool) {
	name = BrokerCodeName(name)
	if status == http.StatusNotFound && name == apicode.NotFound.Name() && !call.Missing.Code.IsZero() {
		return call.Missing.Code, true
	}
	for _, refusal := range call.Refusals {
		if refusal.Code.Name() == name && refusal.Code.Status() == status {
			return refusal.Code, true
		}
	}
	for _, account := range brokerAccountRefusals {
		if account.Refusal.Code.Name() == name && account.BrokerStatus == status {
			return account.Refusal.Code, true
		}
	}
	return code, false
}

func (call BrokerCall) Without(code apicode.Code) BrokerCall {
	call.Refusals = slices.DeleteFunc(slices.Clone(call.Refusals), func(refusal apicode.Refusal) bool { return refusal.Code == code })
	return call
}

var (
	BrokerLookupCall = BrokerCall{
		Routes: []string{"POST /v1/machine-logins/lookup"},
		Refusals: []apicode.Refusal{
			BrokerBrowserSignInRequiredRefusal,
			BrokerCodeRequiredRefusal, BrokerInternalRefusal, brokerInvalidLookupRefusal, brokerNoSuchCodeRefusal,
			BrokerRequestTooLargeRefusal,
		},
	}
)

var BrokerFixedMessages = map[apicode.Code]string{
	apicode.AccountLacksPower:         "the secrets broker refused Dispatch's own ServiceAccount token: it lacks the power this call needs",
	apicode.AccountNotListed:          "the secrets broker refused Dispatch's own ServiceAccount token: its account is not one the broker lists",
	apicode.AccountTokenExpired:       "the secrets broker refused Dispatch's own ServiceAccount token: it has expired",
	apicode.AccountTokenInvalid:       "the secrets broker refused Dispatch's own ServiceAccount token: it is not valid",
	apicode.AccountTokenTooLongLived:  "the secrets broker refused Dispatch's own ServiceAccount token: it lives longer than the broker allows",
	apicode.AccountTokensOff:          "the secrets broker accepts no ServiceAccount token from Dispatch",
	apicode.IssuerUnavailable:         "the secrets broker could not check Dispatch's own ServiceAccount token, since it could not read the key set of the token's issuer; try again after the Retry-After",
	apicode.RateLimited:               "the secrets broker is limiting the calls Dispatch makes; try again in a minute",
	apicode.AgentTokenEnded:           "the agent token has ended, so the secrets broker gives no token for it: make a new one in Dispatch's Settings",
	apicode.ApproverAccountInput:      "approver_issuer and approver_subject name one account, so both are given or neither is",
	apicode.ApproverIsGroup:           "the approver must be a person, not a group",
	apicode.ApproverReplaced:          "the account that approves this machine login no longer holds the approver's address: approve it again",
	apicode.ApproverRequired:          "an approver is required",
	apicode.BrowserSignInRequired:     "sign in to Dispatch in a browser to confirm or deny this box sign-in",
	apicode.CodeMismatch:              "the confirmation code does not match",
	apicode.CodeRequired:              "a confirmation code is required",
	apicode.CredentialIDInput:         "the credential id is not one the secrets broker accepts",
	apicode.DatabaseUnavailable:       "the secrets broker could not reach its database, so nothing was decided: ask again in a minute",
	apicode.DecideOnBrokerPage:        "a secret request is decided only on the secrets broker's own page, not through Dispatch",
	apicode.DispatchSigninOff:         "Dispatch sign-in is off on the secrets broker, so this decision cannot be made here",
	apicode.GrantIDInput:              "the grant id is not one the secrets broker accepts",
	apicode.GrantMoving:               "the grant moved to another box each time the revoke read it, so nothing was revoked: run the same revoke again",
	apicode.HoldUncheckable:           "the secrets broker could not check whether the person's sign-in is on hold, so it gave no token: ask again with a new proof",
	apicode.InternalError:             "the secrets broker failed while it answered this call",
	apicode.InvalidDecision:           "the decision is not one the secrets broker accepts",
	apicode.InvalidDismissal:          "the dismissal is not one the secrets broker accepts",
	apicode.InvalidLookup:             "the machine login lookup is not one the secrets broker accepts",
	apicode.InvalidRevoke:             "the revoke is not one the secrets broker accepts",
	apicode.JudgeDecides:              "the model judge is deciding this secret request: no person approves or denies it unless the judge cannot decide it",
	apicode.KeyBindsReadToken:         "a live read token is bound to this machine login's key: make a new key and log in with it",
	apicode.KeyHoldsLiveCredential:    "this machine login's key already holds a live launcher credential",
	apicode.MemberKindUncheckable:     "the secrets broker could not check what kind of member the person is, so nothing was decided: ask again in a minute",
	apicode.MembershipHeld:            "the person's sign-in is on hold, so the secrets broker gives no token: sign in to Dispatch again",
	apicode.NativePathRequired:        "this session cannot get its messages from the Envoy hub itself: the deployment does not offer that yet, or the session gets them from a listener",
	apicode.NoSuchCode:                "no pending machine login has this code",
	apicode.NotApprover:               "you may not decide or manage this credential record",
	apicode.PersonRequired:            "a person is required",
	apicode.ProjectAccessUnavailable:  "the secrets broker could not ask Dispatch about a project, so nothing was decided, released or issued: ask again once Dispatch answers",
	apicode.ProjectNotVisible:         "the person does not see a project that the agent token lists, so the secrets broker gives no token",
	apicode.ProjectsRequired:          agentTokenReachesNoProject,
	apicode.RecordIDInput:             "the credential request id is not one the secrets broker accepts",
	apicode.RecordPending:             "this credential request is still pending, so it cannot be dismissed",
	apicode.RecordTerminal:            "this credential request has already ended, so it cannot be decided or dismissed again",
	apicode.RequestEnded:              "the request ended before the secrets broker finished it: send it again",
	apicode.RequestTooLarge:           "the request body is larger than the secrets broker accepts",
	apicode.ScopeNotAsked:             "the decision names a scope the sign-in did not ask for",
	apicode.ScopeNotConsentable:       "the decision names a scope that cannot be consented to",
	apicode.ScopesOnDenial:            "a denial grants no scope, so it names none",
	apicode.ScopesRequired:            "a Dispatch sign-in approval requires scopes",
	apicode.ServiceEnded:              "the secrets broker refused Dispatch's own ServiceAccount token: an operator has ended this pod of Dispatch or its account",
	apicode.ServiceLogsInWithToken:    "a service logs in with its own ServiceAccount token, never through a code a person approves",
	apicode.SessionProofInvalid:       sessionProofRefusal,
	apicode.SessionTaken:              "this session's name is not free for this agent token and this key: use the session's own id, and the key of its last token",
	apicode.SessionTokenInvalid:       "the secrets broker gives no token to a session of this name",
	apicode.SigninIDInput:             "the sign-in id is not one the secrets broker accepts",
	apicode.StateInput:                `the state is "pending" or "expired", repeated to list both`,
	apicode.TryAgain:                  "what the token rests on changed or could not be read while the secrets broker decided: ask again with a new proof",
	apicode.CredentialGrantNotFound:   "the secrets broker holds no credential grant with this id",
	apicode.CredentialRequestNotFound: "the secrets broker holds no credential request with this id",
	apicode.MachineLoginNotFound:      "the secrets broker holds no machine login with this id",
	apicode.SigninNotFound:            "the secrets broker holds no sign-in with this id",
}

const (
	BrokerUnreachableMessage = "the secrets broker is unreachable"
)

func BrokerUndeclaredMessage(status int, name string) string {
	if apicode.IsValidCodeShape(name) {
		return fmt.Sprintf("the secrets broker answered %d %s", status, name)
	}
	return fmt.Sprintf("the secrets broker answered %d naming no code", status)
}

type brokerKeptMembers struct {
	AnswerID   string `json:"answer_id"`
	ApproveURL string `json:"approve_url"`
}

func KeptBrokerMembers(body []byte) brokerKeptMembers {
	var kept brokerKeptMembers
	_ = json.Unmarshal(body, &kept)
	return kept
}

func (kept brokerKeptMembers) Refusal(name, message string) BrokerRefusalV2 {
	return BrokerRefusalV2{Code: name, Error: message, AnswerID: kept.AnswerID, ApproveURL: kept.ApproveURL}
}

func BrokerRefusals(own []apicode.Refusal, calls ...BrokerCall) []apicode.Refusal {
	refusals := append(own, BrokerUnconfiguredRefusal, brokerUnreachableRefusal, accountTokenUnreadableRefusal, brokerRefusalUndeclaredRefusal)
	for _, call := range calls {
		refusals = append(refusals, call.Refusals...)
		for _, account := range brokerAccountRefusals {
			refusals = append(refusals, account.Refusal)
		}
		if !call.Missing.Code.IsZero() {
			refusals = append(refusals, call.Missing)
		}
	}
	return refusals
}

func BrokerRefusalAnswers(calls ...BrokerCall) []routing.StatusBody {
	statuses := []int{apicode.AgentSecretsRefusalUndeclared.Status()}
	for _, call := range calls {
		for _, refusal := range call.Refusals {
			if refusal.Code.Status() < http.StatusInternalServerError {
				statuses = append(statuses, refusal.Code.Status())
			}
		}
		for _, account := range brokerAccountRefusals {
			statuses = append(statuses, account.Refusal.Code.Status())
		}
		if !call.Missing.Code.IsZero() {
			statuses = append(statuses, call.Missing.Code.Status())
		}
	}
	slices.Sort(statuses)
	answers := make([]routing.StatusBody, 0, len(statuses))
	for _, status := range slices.Compact(statuses) {
		answers = append(answers, routing.StatusBody{Status: status, Body: BrokerRefusalV2{}})
	}
	return answers
}

const BrokerRelayText = "404 FEATURE_OFF without a configured secrets broker, 503 AGENT_SECRETS_UNAVAILABLE when it " +
	"cannot be reached, 500 AGENT_SECRETS_ACCOUNT_TOKEN_UNREADABLE when Dispatch cannot read its own ServiceAccount " +
	"token for it, and every other refusal the broker answers under its own code, each listed in x-refusal-codes, " +
	"with Dispatch's own message for that code, never the broker's words, and, for a 4xx refusal of the broker's, " +
	"its answer_id, and its approve_url where the refusal carries one: at the broker's status, but its " +
	"refusals of Dispatch's own ServiceAccount token " +
	"at 502 and its RATE_LIMITED at 503 " +
	"with the broker's Retry-After, since the broker refused Dispatch rather than the caller; its 503 " +
	"ISSUER_UNAVAILABLE, while it cannot read the key set of the issuer of Dispatch's own ServiceAccount token, " +
	"carries the broker's Retry-After too; a refusal under a " +
	"code or at a status that is not listed is 502 AGENT_SECRETS_REFUSAL_UNDECLARED, naming the broker's status " +
	"and code and none of its words"

const BrokerPageText = "limit 1 to 200 (default 50) and offset over what the broker answers, which Dispatch slices"

type BrokerListV2Query struct {
	core.PageQuery `dispatch:"private"`
}

type BrokerRefusalV2 struct {
	Code       string `json:"code"`
	Error      string `json:"error"`
	AnswerID   string `json:"answer_id,omitempty"`
	ApproveURL string `json:"approve_url,omitempty"`
}

func (s *Server) RelayBrokerRefusalV2(w http.ResponseWriter, r *http.Request, err error, call BrokerCall) {
	var brokerErr *ciphercontrol.RefusedError
	if !errors.As(err, &brokerErr) {
		s.WriteBrokerUnanswered(w, r, err)
		return
	}
	kept := KeptBrokerMembers(brokerErr.Body)
	code, declared := call.Code(brokerErr.Status, brokerErr.Refusal.Code)
	message := BrokerFixedMessages[code]
	if !declared {
		code = apicode.AgentSecretsRefusalUndeclared
		message = BrokerUndeclaredMessage(brokerErr.Status, brokerErr.Refusal.Code)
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

func WriteBrokerPage[List, Item any](s *core.Server, w http.ResponseWriter, r *http.Request, answer ciphercontrol.Answer[List], err error, call BrokerCall, items func(List) []Item) {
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
