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
	BrokerTokenExpired       Op = "read_pod_token_expiry"
	BrokerRegistrar          Op = "read_pod_registrar"
	BrokerTradeOp            Op = "broker_trade"
)

// Broker returns NoFault for an accepted answer. Login and established launcher
// operations do not take the same answers as success.
func Broker(op Op, status int, code, message string) Class {
	switch op {
	case BrokerLogin, BrokerEnroll, BrokerRevoke, BrokerRead, BrokerRegisterPodSession, BrokerReleasePodSessions:
		if httpoutage.Is(status) {
			return Transient
		}
	}
	switch op {
	case BrokerRefusal:
		// A missing launcher credential is manufactured locally (status 0).
		// An expired pod token can be replaced under the same key. A registrar
		// not yet listed can be added without changing the daemon's request.
		if status >= 400 && status < 500 && !httpoutage.Is(status) &&
			Broker(BrokerTokenExpired, status, code, message) == NoFault && Broker(BrokerRegistrar, status, code, message) == NoFault {
			return Permanent
		}
		return Transient
	case BrokerRoute:
		// A 404/405 on a route that does not name a row may be an older broker.
		if status == http.StatusNotFound || status == http.StatusMethodNotAllowed {
			return Gone
		}
		return NoFault
	case BrokerTokenExpired:
		if code == "POD_TOKEN_EXPIRED" {
			return Transient
		}
		return NoFault
	case BrokerRegistrar:
		if status == http.StatusForbidden && code == "POD_REGISTRAR_NOT_LISTED" {
			return Transient
		}
		return NoFault
	case BrokerRateLimit:
		// Only a 429's Retry-After governs launcher login.
		if status == http.StatusTooManyRequests {
			return Transient
		}
		return NoFault
	case BrokerProof:
		// A 401 clears the credential and starts login again, even if the
		// broker gives no code. The failed credential may already be replaced.
		if status == http.StatusUnauthorized {
			return Transient
		}
		return NoFault
	case BrokerRevoke:
		if status == http.StatusNoContent {
			return NoFault
		}
		if status == http.StatusNotFound {
			return Gone
		}
		return Permanent
	case BrokerEnroll, BrokerRegisterPodSession:
		if op == BrokerEnroll {
			if status == http.StatusCreated {
				return NoFault
			}
			if BrokerEnrollUnknownField(status, code, message) {
				return Transient
			}
		}
		// A new pod token or a listed registrar can serve the same request.
		if status != http.StatusOK &&
			(Broker(BrokerTokenExpired, status, code, message) == Transient ||
				Broker(BrokerRegistrar, status, code, message) == Transient) {
			return Transient
		}
	case BrokerReleasePodSessions:
		// A broker upgrade can serve the same release.
		if Broker(BrokerRoute, status, code, message) == Gone {
			return Transient
		}
	}
	if status == http.StatusOK {
		return NoFault
	}
	return Permanent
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
	if errors.As(err, &refused) && refused.Permanent() {
		return &Error{BrokerBoundary, BrokerTradeOp, Permanent, refused.Code, err}
	}
	return Unknown(BrokerBoundary, BrokerTradeOp, err)
}

func brokerOperations() []Operation {
	return []Operation{
		{BrokerBoundary, BrokerRefusal, Controller, []KnownError{{"4xx except outage, expired pod token or unlisted registrar", Permanent}, {"credential absent, outage, expiry or registrar absent", Transient}}},
		{BrokerBoundary, BrokerRoute, Controller, []KnownError{{"404 or 405", Gone}}},
		{BrokerBoundary, BrokerLogin, Controller, []KnownError{{"outage", Transient}, {"other non-200 answer", Permanent}}},
		{BrokerBoundary, BrokerEnroll, Controller, []KnownError{{"outage, pod token expiry, unlisted registrar or 400 INVALID_ENROLLMENT naming an unknown field", Transient}, {"other non-200/201 answer", Permanent}}},
		{BrokerBoundary, BrokerRevoke, Controller, []KnownError{{"404", Gone}, {"outage", Transient}, {"other refusal", Permanent}}},
		{BrokerBoundary, BrokerProof, Log, []KnownError{{"401", Transient}}},
		{BrokerBoundary, BrokerRead, Controller, []KnownError{{"outage", Transient}, {"other non-200 answer", Permanent}}},
		{BrokerBoundary, BrokerRegisterPodSession, Controller, []KnownError{{"outage, pod token expiry or unlisted registrar", Transient}, {"other non-200 answer", Permanent}}},
		{BrokerBoundary, BrokerReleasePodSessions, Controller, []KnownError{{"outage or unserved route", Transient}, {"other non-200 answer", Permanent}}},
		{BrokerBoundary, BrokerRateLimit, Log, []KnownError{{"429", Transient}}},
		{BrokerBoundary, BrokerTokenExpired, Controller, []KnownError{{"POD_TOKEN_EXPIRED", Transient}}},
		{BrokerBoundary, BrokerRegistrar, Controller, []KnownError{{"403 POD_REGISTRAR_NOT_LISTED", Transient}}},
		{BrokerBoundary, BrokerTradeOp, Controller, []KnownError{{"exchange client reports a permanent refusal", Permanent}}},
	}
}
