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
	BrokerRefusal      Op = "broker_refusal"
	BrokerRoute        Op = "read_broker_route"
	BrokerLogin        Op = "broker_login"
	BrokerEnroll       Op = "enroll_pod"
	BrokerRevoke       Op = "revoke_enrollment"
	BrokerProof        Op = "use_launcher_proof"
	BrokerRead         Op = "read_broker_answer"
	BrokerRateLimit    Op = "read_broker_retry_after"
	BrokerTokenExpired Op = "read_pod_token_expiry"
	BrokerRegistrar    Op = "read_pod_registrar"
)

// Broker returns zero for an accepted answer. Login and established launcher
// operations do not take the same answers as success.
func Broker(op Op, status int, code, message string) Class {
	switch op {
	case BrokerRefusal:
		// A missing launcher credential is manufactured locally (status 0).
		// An expired pod token can be replaced under the same key. A registrar
		// not yet listed can be added without changing the daemon's request.
		if status >= 400 && status < 500 && !httpoutage.Is(status) &&
			Broker(BrokerTokenExpired, status, code, message) == 0 && Broker(BrokerRegistrar, status, code, message) == 0 {
			return Permanent
		}
		return Transient
	case BrokerRoute:
		// A 404/405 on a route that does not name a row may be an older broker.
		if status == http.StatusNotFound || status == http.StatusMethodNotAllowed {
			return Gone
		}
		return 0
	case BrokerTokenExpired:
		if code == "POD_TOKEN_EXPIRED" {
			return Transient
		}
		return 0
	case BrokerRegistrar:
		if status == http.StatusForbidden && code == "POD_REGISTRAR_NOT_LISTED" {
			return Transient
		}
		return 0
	case BrokerRateLimit:
		// Only a 429's Retry-After governs launcher login.
		if status == http.StatusTooManyRequests {
			return Transient
		}
		return 0
	case BrokerLogin:
		if httpoutage.Is(status) {
			return Transient
		}
	case BrokerProof:
		// A 401 clears the credential and starts login again, even if the
		// broker gives no code. The failed credential may already be replaced.
		if status == http.StatusUnauthorized {
			return Transient
		}
		return 0
	case BrokerRevoke:
		if status == http.StatusNoContent {
			return 0
		}
		if status == http.StatusNotFound {
			return Gone
		}
		return Permanent
	case BrokerEnroll:
		if status == http.StatusCreated {
			return 0
		}
		// Older brokers refuse the new claim field by name. The caller can
		// repeat once with the old body, not for another INVALID_ENROLLMENT.
		if BrokerEnrollmentRefused(status) && code == "INVALID_ENROLLMENT" && strings.Contains(message, "unknown field") {
			return Transient
		}
	}
	if status == http.StatusOK {
		return 0
	}
	return Permanent
}

// BrokerEnrollmentRefused says whether to inspect an enrollment's refusal
// for a field that the broker does not know.
func BrokerEnrollmentRefused(status int) bool {
	return status == http.StatusBadRequest
}

// BrokerTrade centralizes the permanence rule the broker client provides for
// its separate credential exchange protocol.
func BrokerTrade(err error) *Error {
	const op Op = "broker_trade"
	var refused *cipherclient.RefusedError
	if errors.As(err, &refused) && refused.Permanent() {
		return &Error{BrokerBoundary, op, Permanent, refused.Code, err}
	}
	return Unknown(BrokerBoundary, op, err)
}

func brokerOperations() []Operation {
	return []Operation{
		{BrokerBoundary, BrokerRefusal, Controller, []KnownError{{"4xx except outage, expired pod token or unlisted registrar", Permanent}, {"credential absent, outage, expiry or registrar absent", Transient}}},
		{BrokerBoundary, BrokerRoute, Controller, []KnownError{{"404 or 405", Gone}}},
		{BrokerBoundary, BrokerLogin, Log, []KnownError{{"outage", Transient}, {"other non-200 answer", Permanent}}},
		{BrokerBoundary, BrokerEnroll, Controller, []KnownError{{"400 INVALID_ENROLLMENT naming an unknown field", Transient}, {"other non-200/201 answer", Permanent}}},
		{BrokerBoundary, BrokerRevoke, Controller, []KnownError{{"404", Gone}, {"other refusal", Permanent}}},
		{BrokerBoundary, BrokerProof, Log, []KnownError{{"401", Transient}}},
		{BrokerBoundary, BrokerRead, Controller, []KnownError{{"non-200 answer", Permanent}}},
		{BrokerBoundary, BrokerRateLimit, Log, []KnownError{{"429", Transient}}},
		{BrokerBoundary, BrokerTokenExpired, Controller, []KnownError{{"POD_TOKEN_EXPIRED", Transient}}},
		{BrokerBoundary, BrokerRegistrar, Controller, []KnownError{{"403 POD_REGISTRAR_NOT_LISTED", Transient}}},
		{BrokerBoundary, "broker_trade", Log, []KnownError{{"exchange client reports a permanent refusal", Permanent}}},
	}
}
