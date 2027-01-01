package wire

import (
	"encoding/json"
	"time"
)

// CreateRequestBody is POST /v1/requests's exact shape: a signed request object plus optional,
// unsigned fields: session_id, github_app, replaces and fresh_grant. The v8 "secrets"/"reason"/"issue"
// top-level fields are gone — they now live inside the signed request object itself.
type CreateRequestBody struct {
	// The session's signed request: a compact ES256 JWS, signed with the session's key and
	// addressed to the broker's public URL, naming the secrets (authorization_details) and the
	// reason.
	Request string `json:"request"`
	// Optional: the agent session to notify if the request expires, and the requester's session,
	// both only where the enrollment does not record a session id, as a person's sign-in on a
	// machine does not. Where the enrollment records one, that session is notified and identifies
	// the requester, whatever this names.
	SessionID *string `json:"session_id"`
	// Optional: the narrowing of a stored github-app secret an agent-secrets of a release before
	// --target sends. The request is served as a profile of that secret the profiles file grants
	// the caller at once, narrowed to its account and repositories (requests.Machine.CreateNarrowed).
	// With BROKER_GITHUB_APP_FIELD=off, and where the broker cannot serve it, it is refused 400
	// GITHUB_APP_FIELD_REMOVED, and nothing is requested.
	GitHubApp json.RawMessage `json:"github_app,omitempty"`
	// Optional: the id of a live grant of the session's own that this request replaces before it
	// ends: a successor request, which asks for that grant's names, target and lifetime and is
	// decided under the policy in force now, as a new request of them is, but is handed back no
	// grant that does not end later than this one (requests.Machine.CreateReplacing).
	// A different lifetime is refused 400 REQUEST_INVALID before a judge-bound or max-grant
	// lifetime refusal is returned. An id that is no UUID is refused 400 GRANT_ID_INPUT,
	// and one that is no live grant of the session's own
	// (an id no grant has, another session's grant, a revoked or an expired one) 404 NOT_FOUND,
	// each alike. One of the session's own that lasts until its session ends is refused
	// 400 GRANT_NEVER_ENDS, before any grant is reused or written. A successor whose end would
	// not be later is refused 409 SUCCESSOR_NOT_LATER, naming the replaced grant's end in
	// replaced_expires_at, with no request, grant or audit row written.
	// A broker from before this field refuses it 400 INVALID_REQUEST and requests nothing.
	Replaces *string `json:"replaces,omitempty"`
	// True to create a new request without reusing a live grant or joining a pending request.
	// The broker refuses this option with replaces or github_app.
	FreshGrant bool `json:"fresh_grant,omitempty"`
}

// SecretDecision is how the policy decided one name of a request, as POST /v1/requests and
// GET /v1/requests/{id} answer it.
type SecretDecision struct {
	// The secret's name.
	Name string `json:"name"`
	// "automatic", "approval" or "deny".
	Decision string `json:"decision"`
}

// RequestResult is POST /v1/requests's exact wire shape: request_id, state, secrets,
// grant_id, record_id, approver, lifetime_seconds, coalesced, fresh_grant, detail, approve_url,
// judge_deciding.
type RequestResult struct {
	// The request's id, which GET /v1/requests/{id} and its cancel route take.
	RequestID string `json:"request_id"`
	// "granted", "pending" (a person must decide it) or "denied".
	State string `json:"state"`
	// How the policy decided each name asked for.
	Secrets []SecretDecision `json:"secrets"`
	// Once granted, the grant to read the values from; null otherwise.
	GrantID *string `json:"grant_id"`
	// The credential-request record the approver decides; null when nobody needs to.
	RecordID *string `json:"record_id"`
	// Who decides it, as its record names them: a person's login (their lowercase email), or
	// "anyone" for a shared secret, which anyone signed in to the broker's approval page may
	// decide. While it is pending it is listed in that person's Dispatch Inbox, linking
	// approve_url; for "anyone", in the Inbox of the person responsible for the agent that asked
	// (the session's operator, a fleet machine's person, or a Legion pod's issue assignee), or in
	// everyone's when no such person is found. Null when the policy decided it at once, so no
	// record names one.
	Approver *string `json:"approver"`
	// How many seconds its grant lasts, as the signed request asked; or, when it asked for none, 12
	// hours; null when every name is tagged default-grant=session and the grant lasts until the
	// session ends. A reused or coalesced request answers
	// its own, which equals the one asked for. A client that asked for a lifetime and reads null,
	// or no such field from a broker before it, was not given that lifetime.
	LifetimeSeconds *int `json:"lifetime_seconds"`
	// True when the request joined an identical pending request of the same session.
	Coalesced bool `json:"coalesced,omitempty"`
	// True when the broker committed a new request in response to fresh_grant.
	FreshGrant bool `json:"fresh_grant,omitempty"`
	// The broker's one sentence about why it denied the request: the secret that refused it and
	// the rule that did, as "GCLOUD_DEMO: requester-not-listed", several joined with "; ". Null
	// when the broker recorded none — every request it did not deny, and a denial whose rule it
	// cannot name. A session reads it to learn that asking for that secret again will not help.
	Detail *string `json:"detail"`
	// While it is pending, its record's page on the broker, <BROKER_PUBLIC_URL>/approve/<record>,
	// where a person signed in to the broker decides it; absent when the policy decided it at once,
	// on a broker with BROKER_SIGNIN=off, which serves no page, and while the model judge holds
	// it, which judge_deciding says instead.
	ApproveURL string `json:"approve_url,omitempty"`
	// True while the model judge holds the request: its keys are ones the judge decides, and no
	// person is asked unless the judge cannot decide it, when the request comes back with its
	// approve_url. Absent for every other request.
	JudgeDeciding bool `json:"judge_deciding,omitempty"`
}

// RequestDecision is GET /v1/requests/{id}'s nested "decision" object: who decided the request
// and when.
type RequestDecision struct {
	// Who decided it: the approver's login, "session:<enrollment id>" (the session cancelled it),
	// "launcher:<credential id>" (its launcher ended the session, or its operator ended its machine
	// login from one of their machines), "operator:<account>" (the operator of the NATS auth service
	// ended the sign-in or the machine login that the session came from) or "broker" (the session's
	// lease lapsed).
	By string `json:"by"`
	// When it was decided.
	At time.Time `json:"at"`
}

// RequestStatus is GET /v1/requests/{id}'s answer: state, grant_id, record_id, approver,
// lifetime_seconds, decided_at, decision, detail, while it is pending approve_url, and who made the
// request, for what and when: session_id, session_id_escaped, reason, secrets and created_at. The read
// answers only a caller of the request's own owner that the request's private project does not
// hide it from, so who made it goes to nobody else.
type RequestStatus struct {
	// "pending", "granted", "denied", "expired" or "cancelled".
	State string `json:"state"`
	// Once granted, the grant to read the values from; null otherwise.
	GrantID *string `json:"grant_id"`
	// The credential-request record the approver decides; null when nobody needs to.
	RecordID *string `json:"record_id"`
	// Who decides it, as its record names them: a person's login (their lowercase email), or
	// "anyone" for a shared secret, which anyone signed in to the broker's approval page may
	// decide. The record fixes it when the request is made, so a later change to the secret's
	// owner does not move it, and it stays once the request is decided. Null when the policy
	// decided it at once, so no record names one.
	Approver *string `json:"approver"`
	// How many seconds its grant lasts: as the signed request asked, else 15 minutes when any name
	// is human tier and 12 hours otherwise; null for a
	// grant that lasts until the session ends (every name tagged default-grant=session).
	LifetimeSeconds *int `json:"lifetime_seconds"`
	// When it left "pending"; null while pending.
	DecidedAt *time.Time `json:"decided_at"`
	// Who decided it and when; null while pending, when the policy decided it at once, and when it
	// expired.
	Decision *RequestDecision `json:"decision"`
	// The broker's one sentence about why it denied the request, as POST /v1/requests answers it:
	// the secret that refused it and the rule that did, as "GCLOUD_DEMO: requester-not-listed".
	// Null when the broker recorded none, a request it did not deny among them.
	Detail *string `json:"detail"`
	// While it is pending, its record's page on the broker, <BROKER_PUBLIC_URL>/approve/<record>,
	// where a person signed in to the broker decides it; absent once it is no longer pending, when
	// the policy decided it at once, on a broker with BROKER_SIGNIN=off, which serves no page, and
	// while the model judge holds it.
	ApproveURL string `json:"approve_url,omitempty"`
	// True while the model judge holds the request, as POST /v1/requests answers it; absent for
	// every other request.
	JudgeDeciding bool `json:"judge_deciding,omitempty"`
	// The enrollment's session id, or the request body's id if the enrollment names none.
	SessionID *string `json:"session_id"`
	// True when session_id is a Go-quoted ASCII representation, not the stored ID itself.
	SessionIDEscaped bool `json:"session_id_escaped,omitempty"`
	// The reason the request's signed request object gave.
	Reason string `json:"reason"`
	// Each name the request asked for, with how the policy decided it ("automatic", "approval"
	// or "deny"), as POST /v1/requests answers them.
	Secrets []SecretDecision `json:"secrets"`
	// When the broker wrote the request.
	CreatedAt time.Time `json:"created_at"`
}

// SessionActionBody is the optional body of a request cancel (POST /v1/requests/{id}/cancel) or
// a grant revoke (POST /v1/grants/{id}/revoke).
type SessionActionBody struct {
	// The calling session's id, used when the enrollment names none. With no body, or if
	// neither names a session, only the owner check applies.
	SessionID string `json:"session_id"`
}

// GrantValuesBody is POST /v1/grants/{id}/values's optional body: no body at all releases every
// value as the grant holds it, and so does one naming only what the session says of the release.
// One the route cannot read is refused 400 INVALID_RELEASE.
type GrantValuesBody struct {
	// Optional: the command this release starts, as its argument vector. The broker logs it with
	// the grant's reason: its first 32 arguments, each cut to 256 bytes, with `[redacted]` in place
	// of each value of 8 bytes or more that the release hands out, each string of 8 bytes or more
	// in a stored JSON value, and each credential of a well-known shape. Any other secret in it is
	// logged as sent. It decides nothing about the release. A broker from before this field
	// refuses a body that holds it, as INVALID_NARROWING naming the unknown field, and releases
	// nothing.
	Command []string `json:"command,omitempty"`
	// Optional: the reason this call of the session gave, which can differ from the reason of the
	// request the grant came of when the call got a live grant back. The broker logs it beside the
	// grant's reason where the two differ, held to a request's rules: the runes a request's
	// reason may not carry dropped and the rest cut to 400 runes. It decides nothing about the
	// release. A broker from before this field refuses a body that holds it, as
	// INVALID_NARROWING naming the unknown field, and releases nothing.
	Reason string `json:"reason,omitempty"`
	// Optional: the narrowing of a stored github-app secret an agent-secrets of a release before
	// --target sends. The grant's one GitHub profile, whose target must be this narrowing's, is
	// released in the installations form under the stored secret's name, outside the airlock, and
	// the answer echoes it in github_app (requests.Machine.ValuesNarrowed). With
	// BROKER_GITHUB_APP_FIELD=off, and for a grant of another shape, it is refused 400
	// GITHUB_APP_FIELD_REMOVED, and nothing is released.
	GitHubApp json.RawMessage `json:"github_app,omitempty"`
}

// GrantValues is POST /v1/grants/{id}/values's answer.
type GrantValues struct {
	// When the grant expires; the session can read the values again until then. Null for a grant
	// that lasts until the session ends.
	ExpiresAt *time.Time `json:"expires_at"`
	// Each granted name's value, read fresh from the secret store.
	Values map[string]string `json:"values"`
	// For each name in "values" whose value the broker minted, when that value stops working,
	// where the broker knows it. For a github-installations secret it is when the broker stops
	// serving the stored token, 20 minutes before that token ends. It is not the grant's
	// "expires_at": a value read before the grant ends works until its own time here. Absent when
	// no value has one.
	ValueExpiresAt map[string]time.Time `json:"value_expires_at,omitempty"`
	// For each GitHub profile whose permissions this release cut to what an installation holds,
	// by profile name and then account, every entry the cut left out: "<permission>" for a
	// permission the installation holds none of, "<permission>:<level>" for one it holds at a
	// lower level, which the token holds at that level instead. Absent when no cut left anything
	// out.
	GitHubLeftOut map[string]map[string][]string `json:"github_left_out,omitempty"`
	// The grant's target as its request signed it: one https://github.com/<account> for the
	// account form, or one https://github.com/<account>/<repository> for each repository, sorted.
	// Absent when the grant has no target. A client that signed a target compares it with this,
	// since a broker from before targets reads the signed object without refusing the field and
	// releases the whole profile.
	Locations []string `json:"locations,omitempty"`
	// How to reach the values this release did not hand over: the names the airlock holds back
	// are not in "values" at all, and this says where the proxy that holds them is. Absent when
	// no granted name is behind the airlock, which is every release of a broker with no rules
	// file.
	Airlock *AirlockRelease `json:"airlock,omitempty"`
	// The narrowing this release applied, as a body's github_app field named it; absent for a
	// body with no github_app. A released client that asked for one compares it before it runs.
	GitHubApp *GitHubAppAnswer `json:"github_app,omitempty"`
}

// GitHubAppAnswer is the github_app object a release answers for a body that carried one: the
// narrowing it applied, as the body named it, which a released client compares with what it
// asked for before it runs anything.
type GitHubAppAnswer struct {
	// The one GitHub account whose installation the token was minted for, lowercased, as the
	// body's github_app named it.
	Owner string `json:"owner"`
	// The repositories of that account the token reaches, without the account, sorted and each
	// once; absent when the body named none, which is every repository of that account the
	// profile the request was served as reaches.
	Repositories []string `json:"repositories,omitempty"`
	// True when the body's read_only asked for a token that reads alone: the broker then mints
	// each of actions, checks, contents, metadata, pull_requests and statuses at read where the
	// profile holds it, and none it does not. Absent otherwise, when the token holds the
	// profile's own permissions.
	ReadOnly bool `json:"read_only,omitempty"`
}

// AirlockRelease is how a command reaches the values the airlock holds back: the proxy it sends
// their requests through, the roots that proxy's certificates chain to, the password every
// connection to it opens with, and one entry per name held back. A release of secrets answers it
// under "airlock" (POST /v1/grants/{id}/values), and the token exchange's placeholder answer under
// oauthwire.ExtraProxy.
type AirlockRelease struct {
	// The URL the command points HTTPS_PROXY at (BROKER_AIRLOCK_PROXY_URL).
	ProxyURL string `json:"proxy_url"`
	// The PEM root certificates the command must trust to reach the proxy, one or more blocks
	// one after another, all of which the trust bundle takes: the root the proxy's chain ends at,
	// and each of BROKER_PROXY_RELEASE_ROOTS_FILE. The proxy signs a certificate for each host it
	// carries a request to.
	CACertificate string `json:"ca_certificate"`
	// Use this password to authenticate to the proxy, independently of the
	// placeholders the command presents to the service.
	ProxyPassword string `json:"proxy_password"`
	// Each name the airlock holds back, by the name the command knows it as.
	Names map[string]AirlockName `json:"names"`
}

// AirlockName is one name the airlock holds back.
type AirlockName struct {
	// What the command's environment variable of that name holds: the released shape of the
	// secret with a placeholder wherever its value would be.
	Value string `json:"value"`
	// Each slot of the secret and the placeholder standing for it, so a command that takes one
	// value of the secret apart knows which placeholder is which.
	Slots map[string]string `json:"slots"`
	// The hosts the secret's airlock entry allows, which the command keeps off its NO_PROXY so
	// their requests reach the proxy.
	Hosts []string `json:"hosts"`
	// The variables the name's kind declares, in the kind's order, which the client puts the
	// name's placeholder in: [] for a kind that declares none. It is absent from a capability's
	// name, which keeps its own variable alone, and from a broker from before the field.
	Variables []string `json:"variables,omitzero"`
}
