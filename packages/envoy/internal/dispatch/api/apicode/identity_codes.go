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
	BrokerTokenKeyMismatch = both("BROKER_TOKEN_KEY_MISMATCH", http.StatusUnauthorized)
	BrokerTokenNotASession = both("BROKER_TOKEN_NOT_A_SESSION", http.StatusUnauthorized)

	BrokerTokenNotActive = both("BROKER_TOKEN_NOT_ACTIVE", http.StatusUnauthorized)

	BrokerTokenProofInvalid = both("BROKER_TOKEN_PROOF_INVALID", http.StatusUnauthorized)
	// BrokerTokenRateLimited asks the caller to wait for Retry-After before trying again.
	BrokerTokenRateLimited = both("BROKER_TOKEN_RATE_LIMITED", http.StatusTooManyRequests)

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
	BrowserSignInRequired = both("BROWSER_SIGN_IN_REQUIRED", http.StatusForbidden)
)

var (
	RestrictedMember = both("RESTRICTED_MEMBER", http.StatusForbidden)
	// ProofStoreUnavailable is Dispatch's own DPoP proof store (dpopreplay.DPoPProofs) failing to
	// record a broker token's proof, or not answering within its bound: the request was never
	// judged and nothing ran, so it is a 503 that asks the caller to come back, and it names the
	// proof store rather than the secrets broker, whose answer about the token was already in
	// hand (brokerTokenActor).
	ProofStoreUnavailable = both("PROOF_STORE_UNAVAILABLE", http.StatusServiceUnavailable)
)

var (
	ResultsOnlyToken = both("RESULTS_ONLY_TOKEN", http.StatusForbidden)
)

var (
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
	LoginChanged   = both(contracts.DispatchLoginChanged, http.StatusConflict)

	ReadOnlyToken = both(contracts.DispatchReadOnlyToken, http.StatusForbidden)
	// ApproveOnlyToken is checked before keyed replay so a limited token cannot receive the
	// stored answer of a request that it may not make itself.
	ApproveOnlyToken = both(contracts.DispatchApproveOnlyToken, http.StatusForbidden)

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

// The codes of the identity layer.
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
	HostMismatch = both("HOST_MISMATCH", http.StatusMisdirectedRequest)
)

var (
	TokenProjectsInput = both("TOKEN_PROJECTS_INPUT", http.StatusBadRequest)

	ProjectsRequired = both("PROJECTS_REQUIRED", http.StatusBadRequest)
)

var (
	ServiceCallerRequired = both("SERVICE_CALLER_REQUIRED", http.StatusForbidden)
)

var (
	SessionMoveConsumerRequired = v2Only("SESSION_MOVE_CONSUMER_REQUIRED", http.StatusForbidden)

	SessionMoveNonPerson = v2Only("SESSION_MOVE_NON_PERSON", http.StatusForbidden)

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

// The codes of the secrets broker's refusals under /api/v2.
var (
	// AgentSecretsRefusalUndeclared is a refusal the broker answered a call with under a code, or
	// at a status, that the call does not declare: a code a broker newer than this Dispatch added
	// or renamed, or an answer that names no code, such as a gateway's page in front of the
	// broker. /api/v2 answers no code its document does not list, so it cannot pass the code on,
	// nor the status, which a client would read with that status's meaning for an answer Dispatch
	// did not understand. 502 is what a gateway answers for an upstream answer it cannot vouch for,
	// which this is, and the message names the broker's status and code, and none of its words.
	AgentSecretsRefusalUndeclared = v2Only("AGENT_SECRETS_REFUSAL_UNDECLARED", http.StatusBadGateway)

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
	// AccountNotListed is the broker's 403 to a sound token naming an account, Dispatch's own, that
	// its BROKER_API_ACCOUNTS does not list or lists for another issuer. It is answered 502 for the
	// reason AccountLacksPower is: the broker refused Dispatch's configuration, not the caller.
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
	// IssuerUnavailable is an outage that the broker asks to be waited out: a 502 would carry
	// no Retry-After.
	IssuerUnavailable = v2Only("ISSUER_UNAVAILABLE", http.StatusServiceUnavailable)
	// RateLimited is the broker's 429 to Dispatch's calls, whose requests, those of the callers
	// of Dispatch together, spent the broker's bucket for the address they come from, which the
	// broker spends before it verifies any token. It is answered 503 with the broker's Retry-After
	// where the broker sent one: the service Dispatch relies on cannot take the call for now, and
	// a 429 would tell the caller that it, one of Dispatch's many callers, sent too many.
	RateLimited = v2Only("RATE_LIMITED", http.StatusServiceUnavailable)
)
