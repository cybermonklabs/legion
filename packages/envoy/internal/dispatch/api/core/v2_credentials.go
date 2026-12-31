package core

import (
	"cmp"

	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
)

var (
	brokerUnconfiguredRefusal      = apicode.Refusal{Condition: apicode.BrokerUnconfigured, Code: apicode.FeatureOff}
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

const brokerNotFoundCode = "NOT_FOUND"

func (call BrokerCall) code(status int, name string) (code apicode.Code, declared bool) {
	if status == http.StatusNotFound && name == brokerNotFoundCode && !call.Missing.Code.IsZero() {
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

func BrokerRefusals(own []apicode.Refusal, calls ...BrokerCall) []apicode.Refusal {
	refusals := append(own, brokerUnconfiguredRefusal, brokerUnreachableRefusal, accountTokenUnreadableRefusal, brokerRefusalUndeclaredRefusal)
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
		answers = append(answers, RouteAnswer{Status: status, Body: brokerRefusalV2{}})
	}
	return answers
}

const BrokerRelayText = "404 FEATURE_OFF without a configured secrets broker, 503 AGENT_SECRETS_UNAVAILABLE when it " +
	"cannot be reached, 500 AGENT_SECRETS_ACCOUNT_TOKEN_UNREADABLE when Dispatch cannot read its own ServiceAccount " +
	"token for it, and every other refusal the broker answers under its own code, each listed in x-refusal-codes, " +
	"with its message and, for a 4xx refusal of the broker's, its answer_id: at the broker's status, but its " +
	"refusals of Dispatch's own ServiceAccount token " +
	"at 502 and its RATE_LIMITED at 503 " +
	"with the broker's Retry-After, since the broker refused Dispatch rather than the caller; its 503 " +
	"ISSUER_UNAVAILABLE, while it cannot read the key set of the issuer of Dispatch's own ServiceAccount token, " +
	"carries the broker's Retry-After too; a refusal under a " +
	"code or at a status that is not listed is 502 AGENT_SECRETS_REFUSAL_UNDECLARED, naming the broker's status, " +
	"code and message"

const BrokerPageText = "limit 1 to 200 (default 50) and offset over what the broker answers, which Dispatch slices"

type BrokerListV2Query struct {
	PageQuery `dispatch:"private"`
}

type brokerRefusalV2 struct {
	Code       string `json:"code"`
	Error      string `json:"error"`
	AnswerID   string `json:"answer_id,omitempty"`
	ApproveURL string `json:"approve_url,omitempty"`
}

func RelayBrokerRefusalV2(w http.ResponseWriter, r *http.Request, err error, call BrokerCall) {
	var brokerErr *cipher.Error
	if !errors.As(err, &brokerErr) {
		writeBrokerUnanswered(w, r, err)
		return
	}
	var refusal brokerRefusalV2
	_ = json.Unmarshal(brokerErr.Body, &refusal)
	code, declared := call.code(brokerErr.Status, brokerErr.Code)
	if !declared {
		code = apicode.AgentSecretsRefusalUndeclared
		message := fmt.Sprintf("the secrets broker answered %d %s", brokerErr.Status, cmp.Or(brokerErr.Code, "naming no code"))
		if refusal.Error != "" {
			message += ": " + refusal.Error
		}
		refusal.Error = message
	}
	if code.Status() == http.StatusServiceUnavailable && brokerErr.RetryAfter != "" {
		w.Header().Set("Retry-After", brokerErr.RetryAfter)
	}
	WriteBody(w, r, code, 0, func(name string) any {
		refusal.Code = name
		return refusal
	})
}

func WriteBrokerPage[Answer, Item any](s *Server, w http.ResponseWriter, r *http.Request, body json.RawMessage, err error, call BrokerCall, items func(Answer) []Item) {
	if err != nil {
		RelayBrokerRefusalV2(w, r, err, call)
		return
	}
	var answer Answer
	if err := json.Unmarshal(body, &answer); err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read the secrets broker's list: %w", err))
		return
	}
	WriteJSON(w, http.StatusOK, PageOf(items(answer), V2Query[BrokerListV2Query](r).PageQuery))
}
