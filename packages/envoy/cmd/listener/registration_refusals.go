package main

// registration_refusals.go counts each refused registration (POST /v1/interests/subscribe) by its
// cause: the causes, which of them no listener process makes without a fault, the counter
// envoy_registrations_refused_total, and the writers every refusal site of the route answers
// through, each taking the cause of the refusal it writes. docs/architecture.md's "Registration
// refusals" lists the same causes between its markers (TestTheRefusalCausesAreTheDocsList).

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/metrics"
)

// registrationRefusal is why a registration was refused: the cause label of
// envoy_registrations_refused_total. A delivery refusal carries it on the wire as its reason
// (deliveryRefusal.Reason), and so do the edge's refusals of a registration's topics
// (listenerwire.EdgeRefusal.Reason), in the same words.
type registrationRefusal string

// The causes of a refused registration, one for each refusal site of the route, in the order the
// route reaches them: the startup gate, the API auth middleware (apiAuth), subscribeHandler and
// its body read, the edge's hold of its topics and release of its roles, and the private rule's
// on a listener that is not an edge with its repair of a refused registration's stored interests
// (dropRefusedStored), the unchanged path's wait for the session's lock and its entry write
// (listenerDeps.registerUnchanged), the session consumer's call (sessionDelivery.consumerFor), the
// registration's store work (registerSession, registerPass) and the known-session record's write
// (answerRegistration).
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
	refusedKnownRecordUnreadable     registrationRefusal = "known_record_unreadable"
	refusedEdgeBusUnavailable        registrationRefusal = "edge_bus_unavailable"
	refusedEdgeReleaseFailed         registrationRefusal = "edge_release_failed"
	refusedRegistrationRepairFailed  registrationRefusal = registrationRepairFailed
	// The six a delivery refusal names (deliveryRefusal.Reason), the reasons its answer has
	// carried since before this counter: short and machine-readable, which a plugin reads.
	//
	// refusedNotRequested: the registration asked for no consumer, registered no serving port,
	// and came from no client this listener gives a consumer unasked (readsUnaskedRelay), so
	// nothing would deliver to the session it describes.
	refusedNotRequested registrationRefusal = "not_requested"
	// refusedInvalidSessionID: the session id names no consumer (bus.SessionConsumerName).
	refusedInvalidSessionID registrationRefusal = "invalid_session_id"
	// refusedConsumerError: the consumer could not be read, created or updated, or this listener
	// has no session-consumer connection.
	refusedConsumerError registrationRefusal = "consumer_error"
	// refusedNoGrant: the listener's NATS user may not manage session consumers (a hub whose
	// grant predates them, bus.ErrConsumerNotGranted).
	refusedNoGrant registrationRefusal = "no_grant"
	// refusedTooLarge: the consumer's filter makes a create or update request past the server's
	// max payload, which the bus refuses at every retry (bus.ErrTooLarge).
	refusedTooLarge registrationRefusal = "too_large"
	// refusedConsumerLimit: the stream holds as many consumers as its max_consumers allows, so
	// the server refuses to create this session's (bus.ErrConsumerLimitReached).
	refusedConsumerLimit registrationRefusal = "consumer_limit"

	refusedRegistryUnavailable  registrationRefusal = "registry_unavailable"
	refusedStoreUnavailable     registrationRefusal = "store_unavailable"
	refusedInterestPlanConflict registrationRefusal = "interest_plan_conflict"
	refusedAnswerUnrecorded     registrationRefusal = "answer_unrecorded"
	refusedAnswerStoreError     registrationRefusal = "answer_store_error"
)

// registrationRefusalCauses is every cause, in the order docs/architecture.md lists them: the
// fixed list of envoy_registrations_refused_total's cause label, beside metrics.Other.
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
	refusedRegistryUnavailable,
	refusedStoreUnavailable,
	refusedInterestPlanConflict,
	refusedAnswerUnrecorded,
	refusedAnswerStoreError,
}

// faultOnlyRefusals are the causes no listener process makes without a fault of its store, its
// connection or its start: a broker token presented before the spent-proof bucket opens (main
// opens the bucket before the /v1 gate, which answers first), an edge release the bus did not
// answer, a listener that is not an edge holding no list of private projects it may act on, a
// refused registration's repair of the session's stored interests that failed, a listener without
// its session-consumer connection (whose start ends), a stream at its consumer cap (which a shared
// listener's start raises), and the store failures of the registration's own writes. The docs mark
// each "fault-only".
//
// A listener holds a list of private projects from before its /v1 gate opens (main reads it
// first): a missing or unsynced bucket before its first synced listing is a list naming none, a
// static NATS user reads none, and every other listener's grant reads the bucket. It holds none
// only after reads that failed, or after the bucket or its completion marker, which Dispatch's
// writer never deletes, went missing after a synced listing. The repair fails only where a store
// read or write fails, a filter write waits past its budget for a session lock another call holds,
// or the grant denies a filter update, which the grant of every listener that reads the private
// projects allows.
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

// faultOnly reports whether no listener process makes the cause without a fault (faultOnlyRefusals).
func (c registrationRefusal) faultOnly() bool { return slices.Contains(faultOnlyRefusals, c) }

// registrationsRefusedMetric counts each refused registration once, by cause.
const registrationsRefusedMetric = "envoy_registrations_refused_total"

// subscribeRoute is the registration route, POST /v1/interests/subscribe.
const subscribeRoute = "/v1/interests/subscribe"

// registrationRefusals is envoy_registrations_refused_total and the writers that count it. Every
// refusal site of the registration route answers through one of them, naming its cause, so no
// refusal of the route is written uncounted. The startup gate and the auth middleware serve every
// /v1 route, and their writers count a request of the registration route alone (isRegistration).
// A nil registrationRefusals counts nothing and writes what its writers write: the webhook gate's,
// and a test's handlers that read no count.
type registrationRefusals struct {
	refused *metrics.FixedCounter
}

// newRegistrationRefusals registers envoy_registrations_refused_total on met, every cause of
// registrationRefusalCauses written at 0 from the start, and other for a cause outside the list.
func newRegistrationRefusals(met *metrics.Registry) *registrationRefusals {
	causes := make([]string, len(registrationRefusalCauses))
	for i, cause := range registrationRefusalCauses {
		causes[i] = string(cause)
	}
	return &registrationRefusals{refused: met.NewFixedCounter(registrationsRefusedMetric,
		"Registrations (POST /v1/interests/subscribe) refused, once each where the refusal is written, by its cause: each cause of docs/architecture.md's Registration refusals, and other for one outside that list",
		metrics.Label{Name: "cause", Values: causes})}
}

// isRegistration reports whether r is a request of the registration route: its path is
// subscribeRoute, and no escaped slash makes it another route's, as recordMessageRequests reads a
// route (ServeMux splits the escaped path before it decodes each segment).
func isRegistration(r *http.Request) bool {
	return r.URL.Path == subscribeRoute &&
		(r.URL.RawPath == "" || strings.Count(r.URL.EscapedPath(), "/") == strings.Count(subscribeRoute, "/"))
}

// count counts one refusal of r under cause when r is a registration.
func (c *registrationRefusals) count(r *http.Request, cause registrationRefusal) {
	if c == nil || !isRegistration(r) {
		return
	}
	c.refused.Inc(string(cause))
}

// writeError is writeJSONError for a refusal of r for cause.
func (c *registrationRefusals) writeError(w http.ResponseWriter, r *http.Request, cause registrationRefusal, status int, message string, expected ...string) {
	c.count(r, cause)
	writeJSONError(w, status, message, expected...)
}

// writeJSON is writeJSON for a refusal of r for cause whose body says more than writeJSONError's.
func (c *registrationRefusals) writeJSON(w http.ResponseWriter, r *http.Request, cause registrationRefusal, status int, value any) {
	c.count(r, cause)
	writeJSON(w, status, value)
}

// writeStoreError is writeStoreError for a refusal of r for cause.
func (c *registrationRefusals) writeStoreError(ctx context.Context, w http.ResponseWriter, r *http.Request, cause registrationRefusal, err error, status int) {
	c.count(r, cause)
	writeStoreError(ctx, w, err, status)
}

// writeBusUnavailable is writeBusUnavailable for a refusal of r for cause.
func (c *registrationRefusals) writeBusUnavailable(w http.ResponseWriter, r *http.Request, cause registrationRefusal, err error) {
	c.count(r, cause)
	writeBusUnavailable(w, err)
}
