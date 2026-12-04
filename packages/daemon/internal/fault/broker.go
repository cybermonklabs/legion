package fault

import (
	"errors"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/httpoutage"
)

const BrokerBoundary Boundary = "broker"

const (
	BrokerRefusal            Op = "broker_refusal"
	BrokerRoute              Op = "read_broker_route"
	BrokerLogin              Op = "broker_login"
	BrokerEnroll             Op = "enroll_pod"
	BrokerRevoke             Op = "revoke_enrollment"
	BrokerProof              Op = "use_launcher_proof"
	BrokerRead               Op = "read_broker_answer"
	BrokerRegisterPodSession Op = "register_pod_session"
	BrokerReleasePodSessions Op = "release_pod_sessions"
	BrokerRateLimit          Op = "read_broker_retry_after"
	BrokerRouteUnavailable   Op = "read_broker_route_unavailable"
	BrokerTokenExpired       Op = "read_pod_token_expiry"
	BrokerRegistrar          Op = "read_pod_registrar"
	BrokerTradeOp            Op = "broker_trade"
)

type brokerInput struct {
	status        int
	code, message string
}

// Broker sorts the answer according to what the operation accepts.
func Broker(op Op, status int, code, message string) Class {
	input := brokerInput{status, code, message}
	if r := matchRule(op, brokerRows[:], input); r != nil {
		return r.class
	}
	if brokerOK.matches(input) {
		return brokerOK.class
	}
	return brokerRefusal.class
}

var (
	brokerOK      = rule[brokerInput]{matches: func(a brokerInput) bool { return a.status == http.StatusOK }}
	brokerRefusal = rule[brokerInput]{input: "other non-200 answer", class: Permanent}
	brokerOutage  = rule[brokerInput]{input: "outage", class: Transient, matches: func(a brokerInput) bool {
		return httpoutage.Is(a.status)
	}}
	brokerTokenExpired = rule[brokerInput]{input: "POD_TOKEN_EXPIRED", class: Transient, matches: func(a brokerInput) bool {
		return a.code == "POD_TOKEN_EXPIRED"
	}}
	brokerRegistrar = rule[brokerInput]{input: "403 POD_REGISTRAR_NOT_LISTED", class: Transient, matches: func(a brokerInput) bool {
		return a.status == http.StatusForbidden && a.code == "POD_REGISTRAR_NOT_LISTED"
	}}
	// A 404/405 on a route that does not name a row may be an older broker.
	brokerRoute = rule[brokerInput]{input: "404 or 405", class: Gone, matches: func(a brokerInput) bool {
		return a.status == http.StatusNotFound || a.status == http.StatusMethodNotAllowed
	}}
	brokerRefresh = rule[brokerInput]{input: "pod token expiry or unlisted registrar", class: Transient, matches: func(a brokerInput) bool {
		return brokerTokenExpired.matches(a) || brokerRegistrar.matches(a)
	}}
	brokerReadRules = []rule[brokerInput]{brokerOutage, brokerOK, brokerRefusal}
)

var brokerRows = [...]ruleRow[brokerInput]{
	{BrokerRefusal, Controller, []rule[brokerInput]{
		// An absent credential has no HTTP status. Expiry and an unlisted
		// registrar can clear without changing the request.
		{input: "4xx except outage, expired pod token or unlisted registrar", class: Permanent, matches: func(a brokerInput) bool {
			return a.status >= 400 && a.status < 500 && !brokerOutage.matches(a) && !brokerRefresh.matches(a)
		}},
		{input: "other answer or no credential", class: Transient},
	}},
	{BrokerRoute, Controller, []rule[brokerInput]{brokerRoute, {class: NoFault}}},
	{BrokerLogin, Controller, brokerReadRules},
	{BrokerEnroll, Controller, []rule[brokerInput]{
		brokerOutage, brokerOK,
		{matches: func(a brokerInput) bool { return a.status == http.StatusCreated }},
		{input: "400 INVALID_ENROLLMENT naming an unknown field", class: Transient, matches: func(a brokerInput) bool {
			return BrokerEnrollUnknownField(a.status, a.code, a.message)
		}},
		brokerRefresh,
		{input: "other non-200/201 answer", class: Permanent},
	}},
	{BrokerRevoke, Controller, []rule[brokerInput]{
		brokerOutage,
		{matches: func(a brokerInput) bool { return a.status == http.StatusNoContent }},
		{input: "404", class: Gone, matches: func(a brokerInput) bool { return a.status == http.StatusNotFound }},
		{input: "other refusal", class: Permanent},
	}},
	{BrokerProof, Log, []rule[brokerInput]{
		// Even a codeless 401 clears the credential and starts login again.
		{input: "401", class: Transient, matches: func(a brokerInput) bool { return a.status == http.StatusUnauthorized }},
		{class: NoFault},
	}},
	{BrokerRead, Controller, brokerReadRules},
	{BrokerRegisterPodSession, Controller, []rule[brokerInput]{brokerOutage, brokerOK, brokerRefresh, brokerRefusal}},
	{BrokerReleasePodSessions, Controller, []rule[brokerInput]{
		brokerOutage,
		// A broker upgrade can serve the same release.
		{input: "unserved route", class: Transient, matches: brokerRoute.matches},
		brokerOK, brokerRefusal,
	}},
	{BrokerRateLimit, Log, []rule[brokerInput]{
		// Only a 429's Retry-After governs launcher login.
		{input: "429", class: Transient, matches: func(a brokerInput) bool { return a.status == http.StatusTooManyRequests }},
		{class: NoFault},
	}},
	{BrokerRouteUnavailable, Log, []rule[brokerInput]{
		// A 503's Retry-After closes a gated route while the broker cannot read its issuer key set.
		{input: "503", class: Transient, matches: func(a brokerInput) bool { return a.status == http.StatusServiceUnavailable }},
		{class: NoFault},
	}},
	{BrokerTokenExpired, Controller, []rule[brokerInput]{brokerTokenExpired, {class: NoFault}}},
	{BrokerRegistrar, Controller, []rule[brokerInput]{brokerRegistrar, {class: NoFault}}},
}

// BrokerEnrollUnknownField identifies the one refusal that allows retrying
// immediately with the old request body. An outage does not justify that retry.
func BrokerEnrollUnknownField(status int, code, message string) bool {
	return status == http.StatusBadRequest && code == "INVALID_ENROLLMENT" && strings.Contains(message, "unknown field")
}

// BrokerTrade centralizes the permanence rule the broker client provides for
// its separate credential exchange protocol.
func BrokerTrade(err error) *Error {
	var refused *cipherclient.RefusedError
	if errors.As(err, &refused) {
		if r := matchRule(BrokerTradeOp, brokerTradeRows[:], error(refused)); r != nil {
			return &Error{BrokerBoundary, BrokerTradeOp, r.class, refused.Code, err}
		}
	}
	return Unknown(BrokerBoundary, BrokerTradeOp, err)
}

var brokerTradeRows = [...]ruleRow[error]{
	{BrokerTradeOp, Controller, []rule[error]{
		{input: "exchange client reports a permanent refusal", class: Permanent, matches: func(err error) bool {
			refused, ok := err.(*cipherclient.RefusedError)
			return ok && refused.Permanent()
		}},
	}},
}

func brokerOperations() []Operation {
	return append(ruleOperations(BrokerBoundary, brokerRows[:]), ruleOperations(BrokerBoundary, brokerTradeRows[:])...)
}
