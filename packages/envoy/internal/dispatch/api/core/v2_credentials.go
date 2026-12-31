package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
)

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

	BrokerRequestTooLargeRefusal = apicode.Refusal{Condition: apicode.BrokerRequestTooLarge, Code: apicode.RequestTooLarge}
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
	{http.StatusServiceUnavailable, apicode.Refusal{Condition: apicode.BrokerIssuerUnavailable, Code: apicode.IssuerUnavailable}},
	{http.StatusTooManyRequests, apicode.Refusal{Condition: apicode.BrokerRateLimited, Code: apicode.RateLimited}},
}

type BrokerCall struct {
	Routes   []string
	Refusals []apicode.Refusal
	Mapped   []BrokerMappedRefusal
	Missing  apicode.Refusal
}

type BrokerMappedRefusal struct {
	Status int
	Name   string
	Code   apicode.Code
}

func (call BrokerCall) Code(status int, name string) (code apicode.Code, declared bool) {
	if status == http.StatusNotFound && name == apicode.NotFound.Name() && !call.Missing.Code.IsZero() {
		return call.Missing.Code, true
	}
	for _, refusal := range call.Mapped {
		if refusal.Status == status && refusal.Name == name {
			return refusal.Code, true
		}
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
	apicode.InternalError:             "the secrets broker failed while it answered this call",
	apicode.InvalidDecision:           "the decision is not one the secrets broker accepts",
	apicode.InvalidDismissal:          "the dismissal is not one the secrets broker accepts",
	apicode.InvalidLookup:             "the machine login lookup is not one the secrets broker accepts",
	apicode.InvalidRevoke:             "the revoke is not one the secrets broker accepts",
	apicode.JudgeDecides:              "the model judge is deciding this secret request: no person approves or denies it unless the judge cannot decide it",
	apicode.KeyBindsReadToken:         "a live read token is bound to this machine login's key: make a new key and log in with it",
	apicode.KeyHoldsLiveCredential:    "this machine login's key already holds a live launcher credential",
	apicode.MemberKindUncheckable:     "the secrets broker could not check what kind of member the person is, so nothing was decided: ask again in a minute",
	apicode.NoSuchCode:                "no pending machine login has this code",
	apicode.NotApprover:               "you may not decide or manage this credential record",
	apicode.PersonRequired:            "a person is required",
	apicode.ProjectAccessUnavailable:  "the secrets broker could not ask Dispatch about the project of a requested secret, so nothing was decided or released: ask again once Dispatch answers",
	apicode.RecordIDInput:             "the credential request id is not one the secrets broker accepts",
	apicode.RecordPending:             "this credential request is still pending, so it cannot be dismissed",
	apicode.RecordTerminal:            "this credential request has already ended, so it cannot be decided or dismissed again",
	apicode.RequestEnded:              "the request ended before the secrets broker finished the read: send it again",
	apicode.RequestTooLarge:           "the request body is larger than the secrets broker accepts",
	apicode.ScopeNotAsked:             "the decision names a scope the sign-in did not ask for",
	apicode.ScopeNotConsentable:       "the decision names a scope that cannot be consented to",
	apicode.ScopesOnDenial:            "a denial grants no scope, so it names none",
	apicode.ScopesRequired:            "a Dispatch sign-in approval requires scopes",
	apicode.ServiceLogsInWithToken:    "a service logs in with its own ServiceAccount token, never through a code a person approves",
	apicode.SigninIDInput:             "the sign-in id is not one the secrets broker accepts",
	apicode.StateInput:                `the state is "pending" or "expired", repeated to list both`,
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

func BrokerRefusalAnswers(calls ...BrokerCall) []RouteAnswer {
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
	answers := make([]RouteAnswer, 0, len(statuses))
	for _, status := range slices.Compact(statuses) {
		answers = append(answers, RouteAnswer{Status: status, Body: BrokerRefusalV2{}})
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
	PageQuery `dispatch:"private"`
}

type BrokerRefusalV2 struct {
	Code       string `json:"code"`
	Error      string `json:"error"`
	AnswerID   string `json:"answer_id,omitempty"`
	ApproveURL string `json:"approve_url,omitempty"`
}

func (s *Server) RelayBrokerRefusalV2(w http.ResponseWriter, r *http.Request, err error, call BrokerCall) {
	var brokerErr *cipher.Error
	if !errors.As(err, &brokerErr) {
		s.WriteBrokerUnanswered(w, r, err)
		return
	}
	kept := KeptBrokerMembers(brokerErr.Body)
	code, declared := call.Code(brokerErr.Status, brokerErr.Code)
	message := BrokerFixedMessages[code]
	if !declared {
		code = apicode.AgentSecretsRefusalUndeclared
		message = BrokerUndeclaredMessage(brokerErr.Status, brokerErr.Code)
	}
	name, status, _ := apirefusal.VersionPair(RequestRefusalForm(r), code)
	s.Log().WarnContext(r.Context(), "dispatch: converted the secrets broker's refusal", RefusalConversionFields(r, err, name, status)...)
	if code.Status() == http.StatusServiceUnavailable && brokerErr.RetryAfter != "" {
		w.Header().Set("Retry-After", brokerErr.RetryAfter)
	}
	WriteBody(w, r, code, 0, func(name string) any {
		return kept.Refusal(name, message)
	})
}

func WriteBrokerPage[Answer, Item any](s *Server, w http.ResponseWriter, r *http.Request, body json.RawMessage, err error, call BrokerCall, items func(Answer) []Item) {
	if err != nil {
		s.RelayBrokerRefusalV2(w, r, err, call)
		return
	}
	var answer Answer
	if err := json.Unmarshal(body, &answer); err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read the secrets broker's list: %w", err))
		return
	}
	WriteJSON(w, http.StatusOK, PageOf(items(answer), V2Query[BrokerListV2Query](r).PageQuery))
}
