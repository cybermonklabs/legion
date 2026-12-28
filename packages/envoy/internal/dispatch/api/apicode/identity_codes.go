package apicode

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
)

var (
	ActorKind            = both("ACTOR_KIND", http.StatusBadRequest)
	ActorSessionMismatch = both("ACTOR_SESSION_MISMATCH", http.StatusForbidden)
)

var (
	AgentSecretsAccountTokenUnreadable = both("AGENT_SECRETS_ACCOUNT_TOKEN_UNREADABLE", http.StatusInternalServerError)
	AgentSecretsUnavailable            = both("AGENT_SECRETS_UNAVAILABLE", http.StatusServiceUnavailable)
	AgentTokenInput                    = both("AGENT_TOKEN_INPUT", http.StatusBadRequest)
)

var (
	// ApproverMeOnly refuses a list of credential requests whose approver is anything but the
	// literal `me`: the list reads only the caller's own requests to approve.
	ApproverMeOnly = both("APPROVER_ME_ONLY", http.StatusBadRequest)
)

var (
	// BrokerTokenKeyMismatch refuses a DPoP proof signed by a key other than the one bound to the token.
	BrokerTokenKeyMismatch = both("BROKER_TOKEN_KEY_MISMATCH", http.StatusUnauthorized)
	// BrokerTokenNotASession refuses an access token the secrets broker did not associate with a session.
	BrokerTokenNotASession = both("BROKER_TOKEN_NOT_A_SESSION", http.StatusUnauthorized)
	// BrokerTokenNotActive means the secrets broker does not hold the access token as live.
	BrokerTokenNotActive = both("BROKER_TOKEN_NOT_ACTIVE", http.StatusUnauthorized)
	// BrokerTokenProofInvalid refuses a missing or invalid DPoP proof.
	BrokerTokenProofInvalid = both("BROKER_TOKEN_PROOF_INVALID", http.StatusUnauthorized)
	// BrokerTokenRateLimited means too many access tokens were checked from the caller's address.
	// Retry-After tells the caller when to try again.
	BrokerTokenRateLimited = both("BROKER_TOKEN_RATE_LIMITED", http.StatusTooManyRequests)
	// BrokerUnavailable means the broker supplied no token judgment. brokerTokenActor carries
	// a broker-provided wait in Retry-After, rounded up to whole seconds; otherwise none.
	BrokerUnavailable = both("BROKER_UNAVAILABLE", http.StatusServiceUnavailable)
)

var (
	// DeploysOnlyToken refuses a deploy-only credential on a route that does not accept deploy
	// tokens, or a deploy recording outside the repository and program rows granted to that credential.
	DeploysOnlyToken = both("DEPLOYS_ONLY_TOKEN", http.StatusForbidden)
)

var (
	InvalidDecision = both("INVALID_DECISION", http.StatusBadRequest)
)

var (
	OAuthScopeRequired = both("OAUTH_SCOPE_REQUIRED", http.StatusForbidden)
	// OIDCIssuerUnavailable is a Kubernetes service-account token Dispatch could not judge, since
	// it has not yet discovered the token's issuer: the token is not refused, and the caller tries
	// again.
	OIDCIssuerUnavailable = both("OIDC_ISSUER_UNAVAILABLE", http.StatusServiceUnavailable)
	// OIDCTokenInvalid is a Kubernetes service-account token Dispatch verified and refused; the
	// message gives the reason.
	OIDCTokenInvalid = both("OIDC_TOKEN_INVALID", http.StatusUnauthorized)
)

var (
	// BrowserSignInRequired refuses a token on an operation restricted to a person signed in at a
	// browser: a confirmed box sign-in's token on any route whose declaration carries
	// CreatesCredential or CreatesCredentialStates (so only a human browser caller looks up or
	// decides a credential request or mints or changes a personal token).
	BrowserSignInRequired = both("BROWSER_SIGN_IN_REQUIRED", http.StatusForbidden)
)

var (
	// RestrictedMember refuses a restricted member a route that holds rows of projects it may not
	// see and no rule of its own for them, among them every route whose rows are not yet held to
	// what its caller sees (holdToSight, sightUntilPrivate), which admits every full member.
	RestrictedMember = both("RESTRICTED_MEMBER", http.StatusForbidden)
	// ProofStoreUnavailable is Dispatch's own DPoP proof store (dpopreplay.DPoPProofs) failing to
	// record a broker token's proof, or not answering within its bound: the request was never
	// judged and nothing ran, so it is a 503 that asks the caller to come back, and it names the
	// proof store rather than the secrets broker, whose answer about the token was already in
	// hand (brokerTokenActor).
	ProofStoreUnavailable = both("PROOF_STORE_UNAVAILABLE", http.StatusServiceUnavailable)
)

var (
	// ResultsOnlyToken refuses a CI job's results token on a route that states neither
	// ResultsScope nor CallerIntrospection (refuseLimitedToken).
	ResultsOnlyToken = both("RESULTS_ONLY_TOKEN", http.StatusForbidden)
)

var (
	// SessionScope refuses a caller whose credential proved one session a write addressed to
	// another session's own rows.
	SessionScope = both("SESSION_SCOPE", http.StatusForbidden)
)

var (
	// TokenIDInput refuses an agent token's {id} in a path that is no whole uuid.
	TokenIDInput = both("TOKEN_ID_INPUT", http.StatusBadRequest)
	// TokenExpired is a personal agent token used at or after its expiry: its owner mints a new one
	// in Settings.
	TokenExpired = both("TOKEN_EXPIRED", http.StatusUnauthorized)
	// TokenRevoked is a personal agent token that has been revoked.
	TokenRevoked     = both("TOKEN_REVOKED", http.StatusUnauthorized)
	TokenScopesInput = both("TOKEN_SCOPES_INPUT", http.StatusBadRequest)
)

var (
	// Unauthorized is a credential Dispatch does not know: an Authorization header with no bearer
	// token, a bearer that names no token Dispatch holds, a DPoP token to a Dispatch with no
	// secrets broker, or a service-account token outside the one route it may call.
	Unauthorized = both("UNAUTHORIZED", http.StatusUnauthorized)
)

var (
	// SignInRequired refuses a write by a credential that acts for a service and no person, such
	// as an access token the secrets broker issued to a machine nobody has signed in on: nobody
	// would stand behind the write. `agent-secrets login` on that machine signs a person in.
	SignInRequired = both(contracts.DispatchSignInRequired, http.StatusForbidden)
	// LoginChanged refuses a write whose Dispatch-Login header names a person the request is not
	// signed in as: the page sent the login of whoever pressed the write, and another tab has
	// signed someone else in since. Nothing runs, and the request's Idempotency-Key is untouched.
	LoginChanged = both(contracts.DispatchLoginChanged, http.StatusConflict)
	// ReadOnlyToken is a read-only token's call of a route outside the read class and
	// caller-introspection routes (refuseLimitedToken).
	ReadOnlyToken = both(contracts.DispatchReadOnlyToken, http.StatusForbidden)
	// ApproveOnlyToken is an approve-only token's call outside the approve list and
	// caller-introspection routes (refuseLimitedToken), its send of a state of a route that takes
	// several by state that the list does not give it (gateApproveOnlyStates), or its answer of
	// an ask that is no approval request (approveOnlyAnswerRefusal, gateApproveOnlyAskAnswer).
	ApproveOnlyToken = both(contracts.DispatchApproveOnlyToken, http.StatusForbidden)
	// DelegationOnlyToken is a delegated token's call of a route its delegation does not admit
	// (delegationAdmits, refuseLimitedToken), or its write of a body, anchor, target or delivery
	// outside its operation and project (gateDelegatedWrite, projectScopeRefusal); the message
	// names the reason (delegationRefusal in api/delegation_policy.go).
	DelegationOnlyToken = both(contracts.DispatchDelegationOnlyToken, http.StatusForbidden)
	// PersonPodToken is a decision on a person's ask, an answer, an approval, a decline, a hand-on
	// to another person or the close of another session's approval request, under a token the
	// secrets broker minted for a person's pod (model.Credential.PersonPod): the pod's agent acts
	// for its person, and the decision is that person's own, so nothing is recorded (recordAnswer,
	// recordDecline, handAskOn, recordResolution).
	PersonPodToken = both("PERSON_POD_TOKEN", http.StatusForbidden)
	// AsOfTokenNotServed refuses a read-only token that reads Dispatch as of a past time (a cut) on
	// a route that holds no past answer: the live socket, and a read that holds no history.
	AsOfTokenNotServed = both(contracts.DispatchAsOfTokenNotServed, http.StatusForbidden)
)

// The identity layer's codes, which an authenticated route answers a caller that does not
// resolve with (identity.Refusal): no person, a sign-in issuer that cannot be reached, and any
// other failure of the identity itself.
var (
	// NoIdentity is a request that proves no person: no sign-in cookie or header, a session that
	// has ended, or a person whose membership could not be confirmed.
	NoIdentity = both("NO_IDENTITY", http.StatusUnauthorized)
	// SigninUnavailable is a request whose sign-in needed the sign-in issuer while it could not be
	// reached: the person stays signed in, and the first request after the issuer answers is
	// served.
	SigninUnavailable = both("SIGNIN_UNAVAILABLE", http.StatusServiceUnavailable)
	// IdentityError is any other failure to resolve the person a request comes from, such as a
	// server with no identity service.
	IdentityError = both("IDENTITY_ERROR", http.StatusInternalServerError)
)

var (
	// HostMismatch is dev sign-in mode's 421 for a request whose Host is not the dashboard's
	// origin.
	HostMismatch = both("HOST_MISMATCH", http.StatusMisdirectedRequest)
)

var (
	// TokenProjectsInput refuses a personal token's list of projects: more than the most a token
	// lists, a project the minting credential does not see or no project holds, or a list on a
	// read-only token.
	TokenProjectsInput = both("TOKEN_PROJECTS_INPUT", http.StatusBadRequest)
	// ProjectsRequired refuses a restricted member's personal token that lists no project.
	ProjectsRequired = both("PROJECTS_REQUIRED", http.StatusBadRequest)
)

var (
	// ServiceCallerRequired refuses a read that only a service may make to an authenticated caller
	// whose credential its rule does not admit: GET /api/v2/covered-repositories and its /api/v1
	// path, whose set holds the repositories of private projects, by the api package's
	// provesServiceAlone (covered_repositories.go); and GET /api/v2/projects/{key}/exclusion-roster,
	// which only the read-only broker service configured for the project reads.
	ServiceCallerRequired = both("SERVICE_CALLER_REQUIRED", http.StatusForbidden)
)

var (
	// SessionMoveConsumerRequired refuses POST /api/v2/session-moves/consume and /assign
	// to an authenticated caller other than a verified service account in DISPATCH_SESSION_MOVE_CONSUMERS.
	// The session watch uses both routes to retain a session's id on its Sandbox.
	SessionMoveConsumerRequired = v2Only("SESSION_MOVE_CONSUMER_REQUIRED", http.StatusForbidden)
	// SessionMoveNonPerson refuses a move whose confirmed registration names a service, not a person.
	SessionMoveNonPerson = v2Only("SESSION_MOVE_NON_PERSON", http.StatusForbidden)
	// SessionMoveNotFound is a consume of a Sandbox uid no reservation holds unconsumed and
	// unexpired: none was made for it, it expired, or it was consumed already, once being all a
	// reservation serves.
	SessionMoveNotFound = v2Only("SESSION_MOVE_NOT_FOUND", http.StatusNotFound)
)

var (
	AgentTokenNotFound = v2Only("AGENT_TOKEN_NOT_FOUND", http.StatusNotFound)
)

var (
	CredentialRequestNotFound = v2Only("CREDENTIAL_REQUEST_NOT_FOUND", http.StatusNotFound)
	CredentialGrantNotFound   = v2Only("CREDENTIAL_GRANT_NOT_FOUND", http.StatusNotFound)
	MachineLoginNotFound      = v2Only("MACHINE_LOGIN_NOT_FOUND", http.StatusNotFound)
	SigninNotFound            = v2Only("SIGNIN_NOT_FOUND", http.StatusNotFound)
)

// The codes of the secrets broker's refusals on the routes Dispatch's /api/v2 credential routes
// call (brokerCall in the api package), which /api/v2 answers with Dispatch's fixed message for
// the code and the members its refusal carries, under the name its error writer gives the code
// (relayBrokerRefusalV2 and apirefusal). /api/v1 names none of
// them: it answers the broker's status and code, among them, with the same fixed message.
var (
	// AgentSecretsRefusalUndeclared is a refusal the broker answered a call with under a code, or
	// at a status, that the call does not declare: a code a broker newer than this Dispatch added
	// or renamed, or an answer that names no code, such as a gateway's page in front of the
	// broker. /api/v2 answers no code its document does not list, so it cannot pass the code on,
	// nor the status, which a client would read with that status's meaning for an answer Dispatch
	// did not understand. 502 is what a gateway answers for an upstream answer it cannot vouch for,
	// which this is, and the message names the broker's status and code, and none of its words.
	AgentSecretsRefusalUndeclared = v2Only("AGENT_SECRETS_REFUSAL_UNDECLARED", http.StatusBadGateway)

	// The broker's own codes, each under the broker's name and at the broker's status. Its
	// INTERNAL, REQUEST_TOO_LARGE and INVALID_DECISION are answered as InternalError,
	// RequestTooLarge and InvalidDecision, which carry that name and status already, and its 404
	// NOT_FOUND as the not-found code of the object the route's path names.
	ApproverAccountInput     = v2Only("APPROVER_ACCOUNT_INPUT", http.StatusBadRequest)
	ApproverIsGroup          = v2Only("APPROVER_IS_GROUP", http.StatusBadRequest)
	ApproverReplaced         = v2Only("APPROVER_REPLACED", http.StatusForbidden)
	ApproverRequired         = v2Only("APPROVER_REQUIRED", http.StatusBadRequest)
	CodeMismatch             = v2Only("CODE_MISMATCH", http.StatusForbidden)
	CodeRequired             = v2Only("CODE_REQUIRED", http.StatusBadRequest)
	CredentialIDInput        = v2Only("CREDENTIAL_ID_INPUT", http.StatusBadRequest)
	DecideOnBrokerPage       = v2Only("DECIDE_ON_BROKER_PAGE", http.StatusForbidden)
	DispatchSigninOff        = v2Only("DISPATCH_SIGNIN_OFF", http.StatusBadRequest)
	GrantIDInput             = v2Only("GRANT_ID_INPUT", http.StatusBadRequest)
	GrantMoving              = v2Only("GRANT_MOVING", http.StatusConflict)
	InvalidDismissal         = v2Only("INVALID_DISMISSAL", http.StatusBadRequest)
	InvalidLookup            = v2Only("INVALID_LOOKUP", http.StatusBadRequest)
	InvalidRevoke            = v2Only("INVALID_REVOKE", http.StatusBadRequest)
	JudgeDecides             = v2Only("JUDGE_DECIDES", http.StatusForbidden)
	KeyBindsReadToken        = v2Only("KEY_BINDS_READ_TOKEN", http.StatusConflict)
	KeyHoldsLiveCredential   = v2Only("KEY_HOLDS_LIVE_CREDENTIAL", http.StatusConflict)
	MemberKindUncheckable    = v2Only("MEMBER_KIND_UNCHECKABLE", http.StatusServiceUnavailable)
	NoSuchCode               = v2Only("NO_SUCH_CODE", http.StatusNotFound)
	NotApprover              = v2Only("NOT_APPROVER", http.StatusForbidden)
	PersonRequired           = v2Only("PERSON_REQUIRED", http.StatusBadRequest)
	ProjectAccessUnavailable = v2Only("PROJECT_ACCESS_UNAVAILABLE", http.StatusServiceUnavailable)
	RecordIDInput            = v2Only("RECORD_ID_INPUT", http.StatusBadRequest)
	RecordPending            = v2Only("RECORD_PENDING", http.StatusConflict)
	RecordTerminal           = v2Only("RECORD_TERMINAL", http.StatusConflict)
	RequestEnded             = v2Only("REQUEST_ENDED", http.StatusServiceUnavailable)
	ScopeNotAsked            = v2Only("SCOPE_NOT_ASKED", http.StatusBadRequest)
	ScopeNotConsentable      = v2Only("SCOPE_NOT_CONSENTABLE", http.StatusBadRequest)
	ScopesOnDenial           = v2Only("SCOPES_ON_DENIAL", http.StatusBadRequest)
	ScopesRequired           = v2Only("SCOPES_REQUIRED", http.StatusBadRequest)
	ServiceLogsInWithToken   = v2Only("SERVICE_LOGS_IN_WITH_TOKEN", http.StatusBadRequest)
	SigninIDInput            = v2Only("SIGNIN_ID_INPUT", http.StatusBadRequest)
	StateInput               = v2Only("STATE_INPUT", http.StatusBadRequest)

	// AccountLacksPower is the broker's 403 to Dispatch's account, listed in its
	// BROKER_API_ACCOUNTS without the power the route needs. It is answered 502: the broker
	// Dispatch relays to refused Dispatch itself, as the deployment configures the two, which
	// nothing the caller sends changes; a 403 would tell the caller its own credential may not.
	AccountLacksPower = v2Only("ACCOUNT_LACKS_POWER", http.StatusBadGateway)
	// AccountNotListed is the broker's 403 to a sound token naming an account its
	// BROKER_API_ACCOUNTS does not list, Dispatch's own. It is answered 502 for the reason
	// AccountLacksPower is: the broker refused Dispatch's configuration, not the caller.
	AccountNotListed = v2Only("ACCOUNT_NOT_LISTED", http.StatusBadGateway)
	// AccountTokenExpired is the broker's 401 to Dispatch's own ServiceAccount token, expired. It
	// is answered 502: the token that failed is the one Dispatch presented upstream, and a 401
	// would send the caller to renew a credential of its own that never failed.
	AccountTokenExpired = v2Only("ACCOUNT_TOKEN_EXPIRED", http.StatusBadGateway)
	// AccountTokenInvalid is the broker's 401 to Dispatch's own ServiceAccount token, which does
	// not verify or names no issuer the broker trusts. It is answered 502 for the reason
	// AccountTokenExpired is.
	AccountTokenInvalid = v2Only("ACCOUNT_TOKEN_INVALID", http.StatusBadGateway)
	// AccountTokenTooLongLived is the broker's 401 to Dispatch's own ServiceAccount token, which
	// names no issue time or lives longer than the broker's hour from it. It is answered 502 for
	// the reason AccountTokenExpired is.
	AccountTokenTooLongLived = v2Only("ACCOUNT_TOKEN_TOO_LONG_LIVED", http.StatusBadGateway)
	// AccountTokensOff is the broker's 401 when it trusts no token issuer for its API callers, so
	// no token of Dispatch's authenticates. It is answered 502 for the reason AccountLacksPower
	// is: the broker's configuration refused Dispatch, and a 401 would blame the caller's
	// credential.
	AccountTokensOff = v2Only("ACCOUNT_TOKENS_OFF", http.StatusBadGateway)
	// IssuerUnavailable is the broker's 503 to Dispatch's call when it could not check Dispatch's
	// own ServiceAccount token because the key set of the token's issuer could not be read: no
	// refusal of the token, which may be sound, but an outage the broker asks to be waited out.
	// It is answered at the broker's 503 with the broker's Retry-After, the spacing of its reads
	// of that set, where AccountTokenInvalid is answered 502: nothing is wrong that a deployment
	// must fix, the call succeeds once the broker reads the set again, and a 502 would carry no
	// wait, so the caller would ask again sooner than the broker asked
	// (dispatch://INFRA-6421/spec R2).
	IssuerUnavailable = v2Only("ISSUER_UNAVAILABLE", http.StatusServiceUnavailable)
	// RateLimited is the broker's 429 to Dispatch's calls, whose requests, those of the callers
	// of Dispatch together, spent the broker's bucket for the address they come from, which the
	// broker spends before it verifies any token. It is answered 503 with the broker's Retry-After
	// where the broker sent one: the service Dispatch relies on cannot take the call for now, and
	// a 429 would tell the caller that it, one of Dispatch's many callers, sent too many.
	RateLimited = v2Only("RATE_LIMITED", http.StatusServiceUnavailable)
)
