package main

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire"
)

type registrationRefusal string

const (
	refusedNotReady                  registrationRefusal = "not_ready"
	refusedHostNotAllowed            registrationRefusal = "host_not_allowed"
	refusedContentTypeNotJSON        registrationRefusal = "content_type_not_json"
	refusedCallerAddressMissing      registrationRefusal = "caller_address_missing"
	refusedProxiedWithoutBrokerToken registrationRefusal = "proxied_without_broker_token"
	refusedTokensOpening             registrationRefusal = "tokens_opening"
	refusedBrokerUnreachable         registrationRefusal = "broker_unreachable"
	refusedRateLimited               registrationRefusal = "rate_limited"
	refusedTokenCheckFailed          registrationRefusal = "token_check_failed"
	refusedTokenNotActive            registrationRefusal = "token_not_active"
	refusedTokenRefused              registrationRefusal = "token_refused"
	refusedMembershipHeld            registrationRefusal = "membership_held"
	refusedMembershipLapsed          registrationRefusal = "membership_lapsed"
	refusedDelegationOnly            registrationRefusal = "delegation_only"
	refusedTokenNotAdmitted          registrationRefusal = edgeTokenNotAdmitted
	refusedEdgeCredential            registrationRefusal = "edge_credential_refused"
	refusedIdentityIssuerUnavailable registrationRefusal = "identity_issuer_unavailable"
	refusedIdentityToken             registrationRefusal = "identity_token_refused"
	refusedBrokerTokenRequired       registrationRefusal = "broker_token_required"
	refusedUnauthorized              registrationRefusal = "unauthorized"
	refusedMethod                    registrationRefusal = "method"
	refusedBodyTooLarge              registrationRefusal = "body_too_large"
	refusedInvalidJSON               registrationRefusal = "invalid_json"
	refusedSessionIDMissing          registrationRefusal = "session_id_missing"
	refusedSessionIDReserved         registrationRefusal = "session_id_reserved"
	refusedSessionNotBound           registrationRefusal = "session_not_bound"
	refusedPort                      registrationRefusal = "port"
	refusedTopicNotInProject         registrationRefusal = edgeTopicNotInProject
	refusedRepositoryNotInProject    registrationRefusal = edgeRepositoryNotInProject
	refusedRepositoriesUnknown       registrationRefusal = edgeRepositoriesUnknown
	refusedPrivateProjectsUnknown    registrationRefusal = privateProjectsUnknown
	refusedRegistrationNotProven     registrationRefusal = "registration_not_proven"
	refusedRegistrationMoveRefused   registrationRefusal = "registration_move_refused"
	refusedKnownRecordUnreadable     registrationRefusal = listenerwire.CodeKnownRecordUnreadable
	refusedEdgeBusUnavailable        registrationRefusal = "edge_bus_unavailable"
	refusedEdgeReleaseFailed         registrationRefusal = listenerwire.CodeEdgeReleaseFailed
	refusedRegistrationRepairFailed  registrationRefusal = registrationRepairFailed
	refusedNotRequested              registrationRefusal = "not_requested"
	refusedInvalidSessionID          registrationRefusal = "invalid_session_id"
	refusedConsumerError             registrationRefusal = listenerwire.CodeConsumerError
	refusedNoGrant                   registrationRefusal = listenerwire.CodeNoGrant
	refusedTooLarge                  registrationRefusal = "too_large"
	refusedConsumerLimit             registrationRefusal = listenerwire.CodeConsumerLimit
	refusedPathTooOld                registrationRefusal = "path_too_old"
	refusedPathElsewhere             registrationRefusal = listenerwire.CodePathElsewhere
	refusedPathUnknown               registrationRefusal = listenerwire.CodePathUnknown

	refusedRegistryUnavailable  registrationRefusal = "registry_unavailable"
	refusedStoreUnavailable     registrationRefusal = "store_unavailable"
	refusedInterestPlanConflict registrationRefusal = "interest_plan_conflict"
	refusedAnswerUnrecorded     registrationRefusal = listenerwire.CodeAnswerUnrecorded
	refusedAnswerStoreError     registrationRefusal = "answer_store_error"
)

var registrationRefusalCauses = []registrationRefusal{
	refusedNotReady,
	refusedHostNotAllowed,
	refusedContentTypeNotJSON,
	refusedCallerAddressMissing,
	refusedProxiedWithoutBrokerToken,
	refusedTokensOpening,
	refusedBrokerUnreachable,
	refusedRateLimited,
	refusedTokenCheckFailed,
	refusedTokenNotActive,
	refusedTokenRefused,
	refusedMembershipHeld,
	refusedMembershipLapsed,
	refusedDelegationOnly,
	refusedTokenNotAdmitted,
	refusedEdgeCredential,
	refusedIdentityIssuerUnavailable,
	refusedIdentityToken,
	refusedBrokerTokenRequired,
	refusedUnauthorized,
	refusedMethod,
	refusedBodyTooLarge,
	refusedInvalidJSON,
	refusedSessionIDMissing,
	refusedSessionIDReserved,
	refusedSessionNotBound,
	refusedPort,
	refusedTopicNotInProject,
	refusedRepositoryNotInProject,
	refusedRepositoriesUnknown,
	refusedPrivateProjectsUnknown,
	refusedRegistrationNotProven,
	refusedRegistrationMoveRefused,
	refusedKnownRecordUnreadable,
	refusedEdgeBusUnavailable,
	refusedEdgeReleaseFailed,
	refusedRegistrationRepairFailed,
	refusedNotRequested,
	refusedInvalidSessionID,
	refusedConsumerError,
	refusedNoGrant,
	refusedTooLarge,
	refusedConsumerLimit,
	refusedPathTooOld,
	refusedPathElsewhere,
	refusedPathUnknown,
	refusedRegistryUnavailable,
	refusedStoreUnavailable,
	refusedInterestPlanConflict,
	refusedAnswerUnrecorded,
	refusedAnswerStoreError,
}

var faultOnlyRefusals = []registrationRefusal{
	refusedTokensOpening,
	refusedPrivateProjectsUnknown,
	refusedEdgeBusUnavailable,
	refusedRegistrationRepairFailed,
	refusedConsumerError,
	refusedConsumerLimit,
	refusedRegistryUnavailable,
	refusedStoreUnavailable,
	refusedInterestPlanConflict,
	refusedAnswerUnrecorded,
	refusedAnswerStoreError,
}

func (c registrationRefusal) faultOnly() bool { return slices.Contains(faultOnlyRefusals, c) }

const registrationsRefusedMetric = "envoy_registrations_refused_total"

const subscribeRoute = "/v1/interests/subscribe"

type registrationRefusals struct {
	refused *metrics.FixedCounter
}

func newRegistrationRefusals(met *metrics.Registry) *registrationRefusals {
	causes := make([]string, len(registrationRefusalCauses))
	for i, cause := range registrationRefusalCauses {
		causes[i] = string(cause)
	}
	return &registrationRefusals{refused: met.NewFixedCounter(registrationsRefusedMetric,
		"Registrations (POST /v1/interests/subscribe) refused, once each where the refusal is written, by its cause: each cause of docs/architecture.md's Registration refusals, and other for one outside that list",
		metrics.Label{Name: "cause", Values: causes})}
}

func isRegistration(r *http.Request) bool {
	return r.URL.Path == subscribeRoute &&
		(r.URL.RawPath == "" || strings.Count(r.URL.EscapedPath(), "/") == strings.Count(subscribeRoute, "/"))
}

func (c *registrationRefusals) count(r *http.Request, cause registrationRefusal) {
	if c == nil || !isRegistration(r) {
		return
	}
	c.refused.Inc(string(cause))
}

func (c *registrationRefusals) writeError(w http.ResponseWriter, r *http.Request, cause registrationRefusal, status int, message string, expected ...string) {
	c.count(r, cause)
	writeJSONError(w, status, message, expected...)
}

func (c *registrationRefusals) writeJSON(w http.ResponseWriter, r *http.Request, cause registrationRefusal, status int, value any) {
	c.count(r, cause)
	writeJSON(w, status, value)
}

func (c *registrationRefusals) writeStoreError(ctx context.Context, w http.ResponseWriter, r *http.Request, cause registrationRefusal, err error, status int) {
	c.count(r, cause)
	writeStoreError(ctx, w, err, status)
}

func (c *registrationRefusals) writeBusUnavailable(w http.ResponseWriter, r *http.Request, cause registrationRefusal, err error) {
	c.count(r, cause)
	writeBusUnavailable(w, err)
}
