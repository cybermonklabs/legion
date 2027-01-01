package wire

import "time"

// CreateEnrollmentBody is POST /v1/enrollments's body (the shared broker contract's
// enrollment route). It names no approver: the policy picks a request's approver at request time,
// never at enrollment. slot is optional and pod-only: omitted or "" is the runtime's one
// enrollment, and a slot names one of several independent enrollments of the same pod
// (enroll.Enrollment.Slot), chosen by the launcher whose proof authenticates the call.
type CreateEnrollmentBody struct {
	// What the session is: "session" (an agent session on a machine its person logged in, or a
	// machine enrolling under the launcher credential its token exchange minted, which acts for
	// that machine's fleet rather than for a person) or "pod".
	Kind string `json:"kind"`
	// The session's runtime: a pod's UID, or whatever names the session on its machine (the
	// helper's host:pid:start time, a container's id). A launcher enrolls one live session per
	// runtime id (and slot).
	RuntimeID string `json:"runtime_id"`
	// A pod only, optional: which of the pod's independent enrollments this is.
	Slot string `json:"slot,omitempty"`
	// Optional: the operator the session runs for. The broker records the machine credential's own
	// operator whatever is sent, and refuses any other login. Absent or null for a service's pod.
	// A pod that a person's pod login (enroll.Service.PersonPodLogin) enrols records that person, sent or
	// not. A stated "" is an operator that matches no credential, which the broker refuses, so a
	// caller with none sends no field at all.
	Operator *string `json:"operator,omitempty"`
	// The RFC 7638 JWK thumbprint of the session's P-256 signing key.
	Thumbprint string `json:"thumbprint"`
	// Optional: the Envoy session the broker notifies when one of this session's pending requests
	// expires.
	SessionID *string `json:"session_id,omitempty"`
	// A pod only: its projected service-account token, which proves the runtime id is its UID.
	PodToken *string `json:"pod_token,omitempty"`
	// Optional, a session or a pod acting for a person only (a person's pod,
	// enroll.Service.PersonPodLogin): the Dispatch projects the session names, at most 16 project keys,
	// each once, in any order. The broker takes the list only when Dispatch says the session's
	// person may see every project on it, and releases a private project's secret only to a
	// session whose list names that project. Absent or empty names none.
	Projects []string `json:"projects,omitempty"`
	// A pod a launcher enrols only, optional: what the pod runs for, which every later process of
	// it states again (the Legion daemon sends the role claim token, legion-<project>-<issue>-<role>,
	// matching ^[a-z][a-z0-9-]{0,127}$, else 400 INVALID_CLAIM). A request the pod makes belongs to
	// that claim, so the next pod of the claim reads and cancels it and takes the grants a dormant
	// pod of it left (enroll.Service.ownerKey).
	Claim string `json:"claim,omitempty"`
}

// EnrollmentResponse is POST /v1/enrollments's answer: 201 for a new enrollment, 200 when the same
// key is already enrolled in that runtime and slot.
type EnrollmentResponse struct {
	// The enrollment's id, which the session's Proof headers name.
	EnrollmentID string `json:"enrollment_id"`
	// When the enrollment's lease lapses unless the session renews it.
	LeaseExpiresAt time.Time `json:"lease_expires_at"`
	// The pod slot it holds; null for every enrollment without one.
	Slot *string `json:"slot"`
}

// RenewEnrollmentBody is POST /v1/enrollments/{id}/renew's optional body: no body at all is a
// renewal carrying no token.
type RenewEnrollmentBody struct {
	// A pod only: its current projected service-account token, which must name the pod UID and
	// service account the enrollment was made for. Required once the enrollment has renewed with
	// it (enroll.Service.Renew).
	PodToken *string `json:"pod_token"`
}

// LeaseResponse is POST /v1/enrollments/{id}/renew's answer.
type LeaseResponse struct {
	// When the renewed lease lapses.
	LeaseExpiresAt time.Time `json:"lease_expires_at"`
}

// Grant is a live grant's public summary, for GET /v1/enrollments/self.
type Grant struct {
	// The grant's id, which the values and revoke routes take.
	ID string `json:"grant_id"`
	// The request it answered.
	RequestID string `json:"request_id"`
	// The login that approved it; null for a grant the policy gave automatically.
	Approver *string `json:"approver"`
	// When it expires; null for a grant that lasts until its session ends.
	ExpiresAt *time.Time `json:"expires_at"`
	// The session that made the request, or null when it named none.
	SessionID *string `json:"session_id"`
	// The reason for the request, empty if it gave none.
	Reason string `json:"reason"`
}

// PendingRequestSummary is a pending request that the enrollment still holds for a decision.
type PendingRequestSummary struct {
	// The request's id, which status and cancel take.
	RequestID string `json:"request_id"`
	// The session that made the request, or null when it named none.
	SessionID *string `json:"session_id"`
	// The reason for the request, empty if it gave none.
	Reason string `json:"reason"`
}

// SelfResult is GET /v1/enrollments/self's answer: the calling session as the broker knows it.
type SelfResult struct {
	// The session's enrollment id.
	EnrollmentID string `json:"enrollment_id"`
	// The session's live grants, soonest to expire first.
	Grants []Grant `json:"grants"`
	// The enrollment's pending requests, oldest first; absent from a broker from before the
	// field, which a client reads as nil, where an empty array means none.
	PendingRequests []PendingRequestSummary `json:"pending_requests"`
	// "session" or "pod".
	Kind string `json:"kind"`
	// When the session's lease lapses unless it is renewed.
	LeaseExpiresAt time.Time `json:"lease_expires_at"`
	// The person the session runs for, as its enrollment row recorded it. For a pod it is the
	// person that a person's pod login (enroll.Service.PersonPodLogin) carried when it enrolled the pod,
	// and null for any other pod. The row keeps that person after BROKER_POD_OPERATORS stops
	// mapping the pod's account, while the pod then acts for no person
	// (requests.Machine.requester).
	Operator *string `json:"operator"`
	// The pod slot it holds; null for every enrollment without one.
	Slot *string `json:"slot"`
	// The Dispatch projects the session named when it enrolled, sorted; empty for none, and
	// absent from a broker from before the field.
	Projects []string `json:"projects"`
}

// TokenLoginBody is POST /v1/launcher-credentials/token's exact shape.
type TokenLoginBody struct {
	// A machine request object signed by the key the credential is bound to: a compact ES256 JWS
	// carrying that public key, with one launcher_credential detail naming the account's service.
	Request string `json:"request"`
	// The service's projected Kubernetes ServiceAccount token, whose audience is one the broker
	// takes (BROKER_K8S_OIDC_AUDIENCE lists it) and whose account BROKER_SERVICE_LOGINS names.
	Token string `json:"token"`
}

// TokenLoginResponse is POST /v1/launcher-credentials/token's answer.
type TokenLoginResponse struct {
	// The launcher credential's id, which every launcher proof the key signs names.
	CredentialID string `json:"credential_id"`
	// When the credential expires: the token's own expiry, at most an hour after the login. The
	// service logs in again before then with its current token, and no person approves it.
	ExpiresAt time.Time `json:"expires_at"`
}

// ErrorResponse is the body of every refusal the broker writes with a code and a sentence alone
// (api's writeError). The answer recorder adds answer_id to a 4xx body, and a refusal that says
// more writes its own body, beside the same code and error.
type ErrorResponse struct {
	// The refusal's code, such as NOT_FOUND or POLICY_STALE.
	Code string `json:"code"`
	// The refusal's sentence.
	Error string `json:"error"`
	// The answer's id, which the broker's logs name (X-Broker-Answer-Id); absent from a body the
	// recorder did not mark.
	AnswerID string `json:"answer_id,omitempty"`
}
