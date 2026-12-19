package main

// The load harness's refusal faults (packages/envoy/loadtest/envoyload/refusal_events.go): the
// causes of a refused registration that the harness reaches with no request, broker stand-in answer
// or reload of its own. Each is a hook here, called at the site that decides its cause, whose value
// in every build refuses nothing. A build with the tag envoyharnessrefusal replaces each in the
// init of its fault_refusal_<cause>.go, so that it plants its cause at its site for a registration
// that names it in the header faultRefusalHeader, and for no other. The tag is its own, never
// envoyharnessfault, whose count_at_send fault counts every frame received at its send. No build a
// deployment runs carries the tag, and every build ignores the header otherwise.

import (
	"net/http"
)

// faultRefusalHeader names, on a registration, the cause a fault build plants for it.
const faultRefusalHeader = "Envoy-Harness-Fault"

// faultRefusalNamed reports whether r names cause in faultRefusalHeader.
func faultRefusalNamed(r *http.Request, cause registrationRefusal) bool {
	return r.Header.Get(faultRefusalHeader) == string(cause)
}

var (
	// faultRefusalTokensOpening answers whether apiAuth refuses r's broker token as presented while
	// the listener's broker token check is still opening (tokens_opening).
	faultRefusalTokensOpening = func(*http.Request) bool { return false }
	// faultRefusalCallerAddressMissing answers whether apiAuth reads r as a request from the load
	// balancer's proxies, whose forwarded caller address it then requires (caller_address_missing).
	faultRefusalCallerAddressMissing = func(*http.Request) bool { return false }
	// faultRefusalIdentityToken is the verifier's refusal of r's identity token that apiAuth answers
	// before it judges the token, nil for none (identity_token_refused).
	faultRefusalIdentityToken = func(*http.Request) error { return nil }
	// faultRefusalEdgeRelease is the store's answered failure of r's release of the session's claims
	// of other projects' roles, nil for none (edge_release_failed).
	faultRefusalEdgeRelease = func(*http.Request) error { return nil }
	// faultRefusalConsumerError and faultRefusalConsumerLimit are the session consumer's refusal of
	// r's registration of sessionID, before the registration's store work, nil for none
	// (consumer_error, consumer_limit).
	faultRefusalConsumerError = func(*http.Request, string) *deliveryRefusal { return nil }
	faultRefusalConsumerLimit = func(*http.Request, string) *deliveryRefusal { return nil }
	// faultRefusalInterestPlanConflict is the interest store's conflict that refuses r's
	// registration before its store work, nil for none (interest_plan_conflict).
	faultRefusalInterestPlanConflict = func(*http.Request) error { return nil }
	// faultRefusalAnswerUnrecorded is the known-session record's write err as r's answer reads it:
	// err itself, or a write lost to a record written since (answer_unrecorded).
	faultRefusalAnswerUnrecorded = func(_ *http.Request, err error) error { return err }
)

// faultRefusalBeforeRegistration is the refusal a fault plants for r's registration of sessionID
// before its store work: a session consumer's refusal or the interest store's conflict, nil and nil
// for none.
func faultRefusalBeforeRegistration(r *http.Request, sessionID string) (*deliveryRefusal, error) {
	if refusal := faultRefusalConsumerError(r, sessionID); refusal != nil {
		return refusal, nil
	}
	if refusal := faultRefusalConsumerLimit(r, sessionID); refusal != nil {
		return refusal, nil
	}
	return nil, faultRefusalInterestPlanConflict(r)
}
