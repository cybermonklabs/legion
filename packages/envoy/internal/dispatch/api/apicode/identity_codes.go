package apicode

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
)

var (
	ActorKind            = both("ACTOR_KIND", http.StatusBadRequest, "A bearer caller's body names no actor of kind session with an id, or the id of a session that writes in its own name is over 1,024 bytes.")
	ActorSessionMismatch = both("ACTOR_SESSION_MISMATCH", http.StatusForbidden, "The session or actor the request names does not match its authority: for example a credential or request already acting for one session names another writer or session, a notice actor does not equal the credential-proven session, or a credential acting for a person names a Legion daemon's session or one that another person's credential proved theirs.")
)

var (
	AgentSecretsAccountTokenUnreadable = both("AGENT_SECRETS_ACCOUNT_TOKEN_UNREADABLE", http.StatusInternalServerError, "Dispatch cannot read its own ServiceAccount token for the secrets broker.")
	AgentSecretsUnavailable            = both("AGENT_SECRETS_UNAVAILABLE", http.StatusServiceUnavailable, "The secrets broker is unreachable.")
	AgentTokenInput                    = both("AGENT_TOKEN_INPUT", http.StatusBadRequest, "An agent token names no name, or an expiry that is not after now or is more than 366 days after it.")
)

var (
	ApproverMeOnly = both("APPROVER_ME_ONLY", http.StatusBadRequest, "A v1 list of credential requests or of credential grants names no approver, or one other than the literal me: each list reads only the caller's own.")
)

var (
	BrokerTokenKeyMismatch = both("BROKER_TOKEN_KEY_MISMATCH", http.StatusUnauthorized, "The DPoP proof is signed by another key than the one the access token is bound to.")
	BrokerTokenNotASession = both("BROKER_TOKEN_NOT_A_SESSION", http.StatusUnauthorized, "The secrets broker does not attest the required session authority: for example it names no session for the access token, did not attest the pod's token to the session's current owner and Sandbox, or a recheck no longer attests the same authority.")

	BrokerTokenNotActive = both("BROKER_TOKEN_NOT_ACTIVE", http.StatusUnauthorized, "The secrets broker does not hold the access token as live.")

	BrokerTokenProofInvalid = both("BROKER_TOKEN_PROOF_INVALID", http.StatusUnauthorized, "The DPoP proof is missing or did not verify.")
	// BrokerTokenRateLimited asks the caller to wait for Retry-After before trying again.
	BrokerTokenRateLimited = both("BROKER_TOKEN_RATE_LIMITED", http.StatusTooManyRequests, "Too many access tokens were checked from the caller's address. Retry after the seconds Retry-After gives.")

	BrokerUnavailable = both("BROKER_UNAVAILABLE", http.StatusServiceUnavailable, "The secrets broker could not be reached to judge the access token. Try again, after Retry-After where the broker gave a wait.")
)

var (
	DeploysOnlyToken = both("DEPLOYS_ONLY_TOKEN", http.StatusForbidden, "A deploy-only credential is used on a route that does not take deploy tokens, or records a deploy outside the repository and program it was granted.")
)

var (
	InvalidDecision = both("INVALID_DECISION", http.StatusBadRequest, "A decision on a credential request is not a JSON object, or the secrets broker refused it as invalid.")
)

var (
	OAuthScopeRequired    = both("OAUTH_SCOPE_REQUIRED", http.StatusForbidden, "The credential does not hold the scope the request needs, such as the person scope, the p0 scope for priority 0, or the person's own current sign-in to review a run.")
	OIDCIssuerUnavailable = both("OIDC_ISSUER_UNAVAILABLE", http.StatusServiceUnavailable, "Dispatch could not reach the issuer of the Kubernetes service-account token to judge it. The token is not refused; try again in a minute.")
	OIDCTokenInvalid      = both("OIDC_TOKEN_INVALID", http.StatusUnauthorized, "Dispatch verified the Kubernetes service-account token and refused it; the error gives the reason.")
)

var (
	BrowserSignInRequired = both("BROWSER_SIGN_IN_REQUIRED", http.StatusForbidden, "The operation needs a person's verified browser sign-in, and the request's credential is none, such as for linking a GitHub account or deciding a credential request.")
)

var (
	RestrictedMember = both("RESTRICTED_MEMBER", http.StatusForbidden, "The caller is a restricted member, and the route is served to full members only, such as the GitHub proxy, a route that would answer rows of projects the caller may not see, creating an issue or a project, or a change of a project's or the deployment's settings.")
	// ProofStoreUnavailable is Dispatch's own DPoP proof store (dpopreplay.DPoPProofs) failing to
	// record a broker token's proof, or not answering within its bound: the request was never
	// judged and nothing ran, so it is a 503 that asks the caller to come back, and it names the
	// proof store rather than the secrets broker, whose answer about the token was already in
	// hand (brokerTokenActor).
	ProofStoreUnavailable = both("PROOF_STORE_UNAVAILABLE", http.StatusServiceUnavailable, "Dispatch's own DPoP proof store could not record the request's proof in time, so the request did nothing. Try again in a second.")
)

var (
	ResultsOnlyToken = both("RESULTS_ONLY_TOKEN", http.StatusForbidden, "A CI job's results token is used on a route that does not take it.")
)

var (
	SessionScope = both("SESSION_SCOPE", http.StatusForbidden, "The request is not acting as the session whose own rows it addresses: for example a credential acts for another session, a read's named session differs from its addressed session, or a person's cookie calls a route that only the session itself reads or writes.")
)

var (
	TokenIDInput     = both("TOKEN_ID_INPUT", http.StatusBadRequest, "The agent token id in the path is not a whole UUID.")
	TokenExpired     = both("TOKEN_EXPIRED", http.StatusUnauthorized, "The personal agent token is past its expiry; its owner mints a new one in Settings.")
	TokenRevoked     = both("TOKEN_REVOKED", http.StatusUnauthorized, "The personal agent token has been revoked.")
	TokenScopesInput = both("TOKEN_SCOPES_INPUT", http.StatusBadRequest, "The token's scopes are invalid: for example a change omits scopes, names read, or changes a read-only token, whose scopes never change; one is no scope this deployment knows; approve is named without person; or read is named beside a scope that writes.")
)

var (
	Unauthorized = both("UNAUTHORIZED", http.StatusUnauthorized, "Dispatch does not take the credential: for example a bearer that names no token Dispatch holds, a DPoP token on a Dispatch with no secrets broker, the Dispatch judge's token off the reads it is admitted to, a service-account token on a route its list does not admit, or a credential with no person scope where a page needs one.")
)

var (
	SignInRequired = both(contracts.DispatchSignInRequired, http.StatusForbidden, "The credential acts for a service and no person, so nobody would stand behind the write. Run agent-secrets login on that machine to sign a person in.")
	LoginChanged   = both(contracts.DispatchLoginChanged, http.StatusConflict, "The Dispatch-Login header names a person the request is not signed in as: another tab signed someone else in since the write was pressed. Nothing ran.")

	ReadOnlyToken = both(contracts.DispatchReadOnlyToken, http.StatusForbidden, "A read-only token calls a route outside the reads and the caller-introspection routes, or a read it may not make.")
	// ApproveOnlyToken is checked before keyed replay so a limited token cannot receive the
	// stored answer of a request that it may not make itself.
	ApproveOnlyToken = both(contracts.DispatchApproveOnlyToken, http.StatusForbidden, "An approve-only token calls a route outside its list, sends a state the list does not give it, or answers an ask that is no approval request. Nothing ran.")

	DelegationOnlyToken = both(contracts.DispatchDelegationOnlyToken, http.StatusForbidden, "A delegation-only token calls a route its delegation does not admit, or writes outside its operation and project; the error names the reason.")
	// PersonPodToken is a decision on a person's ask, an answer, an approval, a decline, a hand-on
	// to another person or the close of another session's approval request, under a token the
	// secrets broker minted for a person's pod (model.Credential.PersonPod): the pod's agent acts
	// for its person, and the decision is that person's own, so nothing is recorded.
	PersonPodToken     = both("PERSON_POD_TOKEN", http.StatusForbidden, "A token the secrets broker minted for a person's pod makes a decision that is the person's own, such as an answer, an approval, a decline, a hand-on or the close of another session's approval request, so nothing is recorded.")
	AsOfTokenNotServed = both(contracts.DispatchAsOfTokenNotServed, http.StatusForbidden, "A read-only token that reads Dispatch as of a past time calls a route that holds no past answer, such as the live socket or a read with no history.")
)

// The codes of the identity layer.
var (
	NoIdentity        = both("NO_IDENTITY", http.StatusUnauthorized, "The request proves no person: for example no valid sign-in cookie or header, a session that has ended, or a person whose membership has ended or was never recorded.")
	SigninUnavailable = both("SIGNIN_UNAVAILABLE", http.StatusServiceUnavailable, "Dispatch could not complete a sign-in, or confirm one the person holds, with the sign-in issuer when the request needed it, for example to start or finish a sign-in, to confirm a lapsed membership, or, under IAP, to read the keys that verify the request's assertion. A sign-in the person already holds is kept; send the request again once the issuer answers, and start an unfinished sign-in again.")
	IdentityError     = both("IDENTITY_ERROR", http.StatusInternalServerError, "Dispatch failed to resolve the person the request comes from for another reason, such as a server with no identity service.")
)

var (
	HostMismatch = both("HOST_MISMATCH", http.StatusMisdirectedRequest, "In dev sign-in mode, the request's Host is not the dashboard's origin.")
)

var (
	TokenProjectsInput = both("TOKEN_PROJECTS_INPUT", http.StatusBadRequest, "A personal token's list of projects is longer than a token lists, names a project the minting credential does not see, or is given for a read-only token.")

	ProjectsRequired = both("PROJECTS_REQUIRED", http.StatusBadRequest, "The personal token lists no project and has to: a restricted member's token reads only the projects it lists, a personal token that lists projects makes no writing token without a list and gives such a token no scope it does not hold, and a session gets no Envoy token for a token whose person sees none of its projects any more.")
)

var (
	ServiceCallerRequired = both("SERVICE_CALLER_REQUIRED", http.StatusForbidden, "The read is a service's alone and the credential is not one it admits: only a verified service account, or a broker token that names no person and no project, reads the covered repositories, and only the project's read-only broker service reads its exclusion roster.")
)

var (
	SessionMoveConsumerRequired = v2Only("SESSION_MOVE_CONSUMER_REQUIRED", http.StatusForbidden, "Only a verified service-account token that DISPATCH_SESSION_MOVE_CONSUMERS lists records or reads a session move assignment.")

	SessionMoveNonPerson = v2Only("SESSION_MOVE_NON_PERSON", http.StatusForbidden, "The session's confirmed registration names a service, not a person, so the session does not move.")

	SessionMoveNotFound = v2Only("SESSION_MOVE_NOT_FOUND", http.StatusNotFound, "No live reservation or assignment names the Sandbox: none was made, or the reservation expired before it was consumed.")

	SessionMoveSourceRegistered = v2Only("SESSION_MOVE_SOURCE_REGISTERED", http.StatusConflict, "The legacy move's source session still has an Envoy registration: its registry entry may be live, unresponsive, or gone but not yet removed. The same assignment can succeed once the listener removes it.")
)

var (
	AgentTokenNotFound = v2Only("AGENT_TOKEN_NOT_FOUND", http.StatusNotFound, "The caller holds no agent token with that id.")
)

var (
	CredentialRequestNotFound = v2Only("CREDENTIAL_REQUEST_NOT_FOUND", http.StatusNotFound, "The secrets broker holds no credential request with the id the path names that the caller may see.")
	CredentialGrantNotFound   = v2Only("CREDENTIAL_GRANT_NOT_FOUND", http.StatusNotFound, "The secrets broker holds no credential grant with the id the path names that the caller may see.")
	MachineLoginNotFound      = v2Only("MACHINE_LOGIN_NOT_FOUND", http.StatusNotFound, "The secrets broker holds no machine login with the id the path names, or hides it from the caller: a Dispatch sign-in's login, or a service's while the caller is a restricted member or Dispatch cannot say what kind of member they are.")
	SigninNotFound            = v2Only("SIGNIN_NOT_FOUND", http.StatusNotFound, "The secrets broker holds no sign-in of the caller with the id the path names.")
)

// The codes of the route that gives a session its Envoy token. All but AgentTokenRequired are the secrets broker's.
var (
	AgentTokenRequired = v2Only("AGENT_TOKEN_REQUIRED", http.StatusForbidden, "A session gets its Envoy token only for a personal agent token that may write, and the request's credential is another one, such as the shared token, a service's token or a token of the secrets broker.")

	AgentTokenEnded     = v2Only("AGENT_TOKEN_ENDED", http.StatusForbidden, "The secrets broker gave no Envoy token, because the agent token has ended.")
	HoldUncheckable     = v2Only("HOLD_UNCHECKABLE", http.StatusServiceUnavailable, "The secrets broker could not read whether Dispatch holds the person, so it gave no Envoy token. Send the request again with a new proof.")
	MembershipHeld      = v2Only("MEMBERSHIP_HELD", http.StatusForbidden, "Dispatch holds the person until they sign in to it again, so the secrets broker gave no Envoy token.")
	NativePathRequired  = v2Only("NATIVE_PATH_REQUIRED", http.StatusConflict, "The session cannot get its messages from the Envoy hub itself: the deployment does not offer that yet, or the session gets them from a listener.")
	ProjectNotVisible   = v2Only("PROJECT_NOT_VISIBLE", http.StatusForbidden, "The secrets broker gave no Envoy token, because the person does not see a project that the agent token lists.")
	SessionProofInvalid = v2Only("SESSION_PROOF_INVALID", http.StatusBadRequest, "The request carries no DPoP proof or several, or its proof is not for this request, this session and this agent token, is too old, or was used before. Sign a new one.")
	SessionTaken        = v2Only("SESSION_TAKEN", http.StatusConflict, "The session's name belongs to somebody else, or to a pod or a pane, which get their tokens in another way, or another key of the session still has a live token.")
	SessionTokenInvalid = v2Only("SESSION_TOKEN_INVALID", http.StatusBadRequest, "The secrets broker gives no Envoy token to a session of this name.")
	TryAgain            = v2Only("TRY_AGAIN", http.StatusServiceUnavailable, "What the Envoy token rests on changed or could not be read while the secrets broker decided. Send the request again with a new proof.")
)

// The codes of the secrets broker's refusals under /api/v2.
var (
	// AgentSecretsRefusalUndeclared is a refusal the broker answered a call with under a code, or
	// at a status, that the call does not declare: a code a broker newer than this Dispatch added
	// or renamed, or an answer that names no code, such as a gateway's page in front of the
	// broker. /api/v2 answers no code its document does not list, so it cannot pass the code on,
	// nor the status, which a client would read with that status's meaning for an answer Dispatch
	// did not understand. 502 is what a gateway answers for an upstream answer it cannot vouch for,
	// which this is, and the message names the broker's status and code, never its words.
	AgentSecretsRefusalUndeclared = v2Only("AGENT_SECRETS_REFUSAL_UNDECLARED", http.StatusBadGateway, "The secrets broker refused the call under a code, or at a status, that the call does not declare, such as a code of a newer broker or a gateway's page in front of it; the error names the broker's status and code.")

	ApproverAccountInput     = v2Only("APPROVER_ACCOUNT_INPUT", http.StatusBadRequest, "The secrets broker refused the decision: approver_issuer and approver_subject name one account, so both are given or neither is.")
	ApproverIsGroup          = v2Only("APPROVER_IS_GROUP", http.StatusBadRequest, "The secrets broker refused the request: approver names a person, not a group.")
	ApproverReplaced         = v2Only("APPROVER_REPLACED", http.StatusForbidden, "The secrets broker refused the approval: another account took the approver's address within the last 50 seconds, and an approval through Dispatch names no account.")
	ApproverRequired         = v2Only("APPROVER_REQUIRED", http.StatusBadRequest, "The secrets broker refused the request: it names no approver.")
	CodeMismatch             = v2Only("CODE_MISMATCH", http.StatusForbidden, "The secrets broker refused the decision: the confirmation code does not match.")
	CodeRequired             = v2Only("CODE_REQUIRED", http.StatusBadRequest, "The secrets broker refused the request: it names no code, which deciding a machine login or a box-approve request needs.")
	CredentialIDInput        = v2Only("CREDENTIAL_ID_INPUT", http.StatusBadRequest, "The launcher credential id in the path is not a UUID.")
	DecideOnBrokerPage       = v2Only("DECIDE_ON_BROKER_PAGE", http.StatusForbidden, "A secret request is decided only on the secrets broker's own page, by a person signed in to the broker, not through Dispatch.")
	DispatchSigninOff        = v2Only("DISPATCH_SIGNIN_OFF", http.StatusBadRequest, "The secrets broker serves no Dispatch sign-in.")
	GrantIDInput             = v2Only("GRANT_ID_INPUT", http.StatusBadRequest, "The grant id in the path is not a UUID.")
	GrantMoving              = v2Only("GRANT_MOVING", http.StatusConflict, "The grant moved to another box each time the revoke read it, so nothing was revoked; run the same revoke again.")
	InvalidDismissal         = v2Only("INVALID_DISMISSAL", http.StatusBadRequest, "The secrets broker could not read the body of the dismissal as the JSON it takes.")
	InvalidLookup            = v2Only("INVALID_LOOKUP", http.StatusBadRequest, "The secrets broker could not read the body of the machine login lookup as the JSON it takes.")
	InvalidRevoke            = v2Only("INVALID_REVOKE", http.StatusBadRequest, "The secrets broker could not read the body of the revoke as the JSON it takes.")
	JudgeDecides             = v2Only("JUDGE_DECIDES", http.StatusForbidden, "The model judge is deciding this secret request; no person approves or denies it unless the judge cannot decide it.")
	KeyBindsReadToken        = v2Only("KEY_BINDS_READ_TOKEN", http.StatusConflict, "A live read token is bound to the machine login's key, and a key that signs launcher proofs is bound to no read token. Make a new key and log in with it.")
	KeyHoldsLiveCredential   = v2Only("KEY_HOLDS_LIVE_CREDENTIAL", http.StatusConflict, "The machine login's key already holds a live launcher credential.")
	MemberKindUncheckable    = v2Only("MEMBER_KIND_UNCHECKABLE", http.StatusServiceUnavailable, "The secrets broker could not read whether Dispatch calls the person a restricted member, so it refused the request.")
	NoSuchCode               = v2Only("NO_SUCH_CODE", http.StatusNotFound, "No pending machine login has the code.")
	NotApprover              = v2Only("NOT_APPROVER", http.StatusForbidden, "The caller may not act on the record: they are not its approver or a member of the group that is its approver, or Dispatch calls them a restricted member, who approves no secret and no service's machine login.")
	PersonRequired           = v2Only("PERSON_REQUIRED", http.StatusBadRequest, "The secrets broker refused the request: it names no person.")
	ProjectAccessUnavailable = v2Only("PROJECT_ACCESS_UNAVAILABLE", http.StatusServiceUnavailable, "The secrets broker could not ask Dispatch about a project, that of a requested secret or one of an agent token's, so nothing was decided, released or issued. Ask again once Dispatch answers.")
	RecordIDInput            = v2Only("RECORD_ID_INPUT", http.StatusBadRequest, "The credential request id in the path is not one the secrets broker reads.")
	RecordPending            = v2Only("RECORD_PENDING", http.StatusConflict, "The credential request has not expired, so there is nothing to dismiss yet.")
	RecordTerminal           = v2Only("RECORD_TERMINAL", http.StatusConflict, "The credential request or machine login is already decided, cancelled or expired.")
	RequestEnded             = v2Only("REQUEST_ENDED", http.StatusServiceUnavailable, "The request ended before the secrets broker finished it; send it again.")
	ScopeNotAsked            = v2Only("SCOPE_NOT_ASKED", http.StatusBadRequest, "The decision names a scope the sign-in did not ask for, or a machine login, which takes no scopes, is given some.")
	ScopeNotConsentable      = v2Only("SCOPE_NOT_CONSENTABLE", http.StatusBadRequest, "The decision names a scope a Dispatch sign-in may not approve.")
	ScopesOnDenial           = v2Only("SCOPES_ON_DENIAL", http.StatusBadRequest, "A denial names scopes, and a denial takes none.")
	ScopesRequired           = v2Only("SCOPES_REQUIRED", http.StatusBadRequest, "The approval of a Dispatch sign-in names no scopes, or the approval of a box-approve request does not name approve alone.")
	ServiceLogsInWithToken   = v2Only("SERVICE_LOGS_IN_WITH_TOKEN", http.StatusBadRequest, "A service logs in with its own Kubernetes ServiceAccount token, never through a code a person approves.")
	SigninIDInput            = v2Only("SIGNIN_ID_INPUT", http.StatusBadRequest, "The sign-in id in the path is not a UUID.")
	StateInput               = v2Only("STATE_INPUT", http.StatusBadRequest, "The state of the list of credential requests is neither pending nor expired.")

	// AccountLacksPower is the broker's 403 to Dispatch's account, listed in its
	// BROKER_API_ACCOUNTS without the power the route needs. It is answered 502: the broker
	// Dispatch relays to refused Dispatch itself, as the deployment configures the two, which
	// nothing the caller sends changes; a 403 would tell the caller its own credential may not.
	AccountLacksPower = v2Only("ACCOUNT_LACKS_POWER", http.StatusBadGateway, "The secrets broker refused Dispatch's own account, which the broker lists without the power the route needs. Nothing the caller sends changes this.")
	// AccountNotListed is the broker's 403 to a sound token naming an account, Dispatch's own, that
	// its BROKER_API_ACCOUNTS does not list or lists for another issuer. It is answered 502 for the
	// reason AccountLacksPower is: the broker refused Dispatch's configuration, not the caller.
	AccountNotListed = v2Only("ACCOUNT_NOT_LISTED", http.StatusBadGateway, "The secrets broker does not list Dispatch's own account, or lists it for another issuer. Nothing the caller sends changes this.")
	// AccountTokenExpired is the broker's 401 to Dispatch's own ServiceAccount token, expired. It
	// is answered 502: the token that failed is the one Dispatch presented upstream, and a 401
	// would send the caller to renew a credential of its own that never failed.
	AccountTokenExpired = v2Only("ACCOUNT_TOKEN_EXPIRED", http.StatusBadGateway, "The secrets broker refused Dispatch's own ServiceAccount token as expired; the caller's credential did not fail.")
	// AccountTokenInvalid is the broker's 401 to Dispatch's own ServiceAccount token, which does
	// not verify or names no issuer the broker trusts. It is answered 502 for the reason
	// AccountTokenExpired is.
	AccountTokenInvalid = v2Only("ACCOUNT_TOKEN_INVALID", http.StatusBadGateway, "The secrets broker refused Dispatch's own ServiceAccount token, which does not verify or names no issuer the broker trusts; the caller's credential did not fail.")
	// AccountTokenTooLongLived is the broker's 401 to Dispatch's own ServiceAccount token, which
	// names no issue time or lives longer than the broker's hour from it. It is answered 502 for
	// the reason AccountTokenExpired is.
	AccountTokenTooLongLived = v2Only("ACCOUNT_TOKEN_TOO_LONG_LIVED", http.StatusBadGateway, "The secrets broker refused Dispatch's own ServiceAccount token, which names no issue time or lives longer than an hour from it; the caller's credential did not fail.")
	// AccountTokensOff is the broker's 401 when it trusts no token issuer for its API callers, so
	// no token of Dispatch's authenticates. It is answered 502 for the reason AccountLacksPower
	// is: the broker's configuration refused Dispatch, and a 401 would blame the caller's
	// credential.
	AccountTokensOff = v2Only("ACCOUNT_TOKENS_OFF", http.StatusBadGateway, "The secrets broker trusts no token issuer for its API callers, so no token of Dispatch's authenticates there.")
	// ServiceEnded is the broker's 403 to Dispatch's own ServiceAccount token, once an operator has
	// ended Dispatch's pod or account. It is answered 502 for the reason AccountTokenExpired is.
	ServiceEnded = v2Only("SERVICE_ENDED", http.StatusBadGateway, "The secrets broker takes nothing more from this pod of Dispatch, since an operator has ended the pod or its account; the caller's credential did not fail.")
	// IssuerUnavailable is an outage that the broker asks to be waited out: a 502 would carry
	// no Retry-After.
	IssuerUnavailable = v2Only("ISSUER_UNAVAILABLE", http.StatusServiceUnavailable, "The secrets broker could not read the discovery document or key set of the token's issuer, so it could not check the token. Send the request again after Retry-After.")
	// RateLimited is the broker's 429 to Dispatch's calls, whose requests, those of the callers
	// of Dispatch together, spent the broker's bucket for the address they come from, which the
	// broker spends before it verifies any token. It is answered 503 with the broker's Retry-After
	// where the broker sent one: the service Dispatch relies on cannot take the call for now, and
	// a 429 would tell the caller that it, one of Dispatch's many callers, sent too many.
	RateLimited = v2Only("RATE_LIMITED", http.StatusServiceUnavailable, "The secrets broker is rate limiting the calls Dispatch makes for all its callers. Try again after Retry-After where the broker sent one.")
)
