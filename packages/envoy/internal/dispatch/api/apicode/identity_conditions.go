package apicode

var (
	AgentTokenMissing = shared("agent token missing", AgentTokenNotFound)
)

var (
	CredentialRequestMissing = shared("credential request missing", CredentialRequestNotFound)
	CredentialGrantMissing   = shared("credential grant missing", CredentialGrantNotFound)
	MachineLoginMissing      = shared("machine login missing", MachineLoginNotFound)
	SigninMissing            = shared("sign-in missing", SigninNotFound)
)

var (
	// PersonPodDecision is a person's own decision on an ask, an answer, an approval, a decline, a
	// hand-on to another person or the close of another session's approval request, made under a
	// person's pod's broker token: an agent in that person's pod, which acts for them but is not
	// the person deciding.
	PersonPodDecision = Condition{"a person's decision on an ask made under a person's pod's token"}
)

var (
	// AgentTokenNameBlank is a personal token's name given blank.
	AgentTokenNameBlank = Condition{"agent token name blank"}
	// AgentTokenExpiryOutOfBounds is a personal token's expires_at given at or before the
	// database's now, or more than 366 days after it.
	AgentTokenExpiryOutOfBounds = Condition{"agent token expiry out of bounds"}
	// TokenScopesInvalid is a personal token's scopes left out of a change of them, or naming a
	// scope the deployment does not know or the caller does not hold.
	TokenScopesInvalid = Condition{"token scopes invalid"}
)

var (
	// ActingSessionMismatch is a request naming, in its body's actor, its session parameter or
	// its path, a session other than the one its credential proved, or, where the credential does
	// not prove the session, one that now acts for a person other than the one it names or that is a Legion
	// daemon's.
	ActingSessionMismatch = shared("acting session other than the one the credential proved, another person's, or a Legion daemon's", ActorSessionMismatch)
)

var (
	// BrokerUnreachable is a credential route's call the secrets broker did not answer.
	BrokerUnreachable = Condition{"secrets broker unreachable"}
	// ServiceAccountTokenUnreadable is a credential route's call that stopped at Dispatch's own
	// ServiceAccount token, which it cannot read or which is at its expiry.
	ServiceAccountTokenUnreadable = Condition{"service account token unreadable"}
	// BrokerRefusalUndeclared is a credential route's call the secrets broker refused under a
	// code, or at a status, that the call does not declare (brokerCall in the api package).
	BrokerRefusalUndeclared = Condition{"secrets broker refusal undeclared"}
)

var (
	// EnvoyTokenWithoutAgentToken is a request for a session's Envoy token under a credential that is no
	// personal agent token.
	EnvoyTokenWithoutAgentToken = Condition{"Envoy token asked without a personal agent token"}
	// SessionProofMissing is a request for a session's Envoy token with no DPoP header or with several.
	SessionProofMissing = Condition{"no single proof of the session's key"}
	// AgentTokenReachesNoProject is a request for a session's Envoy token under an agent token that has
	// to be held to projects and has none that its person sees.
	AgentTokenReachesNoProject = Condition{"agent token with no project that its person sees"}
)

// The condition of the routes that read a person's linked GitHub account, which belongs to the
// immutable account a verified browser sign-in named.
var (
	// BrowserPrincipalMissing is a request whose credential names no verified browser principal: a
	// machine credential (a personal or broker-issued token, the shared token), a header identity,
	// or a session cookie no verified sign-in bound a principal to.
	BrowserPrincipalMissing = Condition{"no verified browser principal"}
)

// The conditions of the refusals the secrets broker answers on the routes Dispatch's credential
// routes call. Its
// 404 NOT_FOUND is the condition of the object the route's path names.
var (
	BrokerAccountLacksPower        = Condition{"ACCOUNT_LACKS_POWER relayed from the secrets broker"}
	BrokerAccountNotListed         = Condition{"ACCOUNT_NOT_LISTED relayed from the secrets broker"}
	BrokerAccountTokenExpired      = Condition{"ACCOUNT_TOKEN_EXPIRED relayed from the secrets broker"}
	BrokerAccountTokenInvalid      = Condition{"ACCOUNT_TOKEN_INVALID relayed from the secrets broker"}
	BrokerAccountTokenTooLongLived = Condition{"ACCOUNT_TOKEN_TOO_LONG_LIVED relayed from the secrets broker"}
	BrokerAccountTokensOff         = Condition{"ACCOUNT_TOKENS_OFF relayed from the secrets broker"}
	BrokerAgentTokenEnded          = Condition{"AGENT_TOKEN_ENDED relayed from the secrets broker"}
	BrokerApproverAccountInput     = Condition{"APPROVER_ACCOUNT_INPUT relayed from the secrets broker"}
	BrokerApproverIsGroup          = Condition{"APPROVER_IS_GROUP relayed from the secrets broker"}
	BrokerApproverReplaced         = Condition{"APPROVER_REPLACED relayed from the secrets broker"}
	BrokerApproverRequired         = Condition{"APPROVER_REQUIRED relayed from the secrets broker"}
	BrokerBrowserSignInRequired    = Condition{"BROWSER_SIGN_IN_REQUIRED relayed from the secrets broker"}
	BrokerCodeMismatch             = Condition{"CODE_MISMATCH relayed from the secrets broker"}
	BrokerCodeRequired             = Condition{"CODE_REQUIRED relayed from the secrets broker"}
	BrokerCredentialIDInput        = Condition{"CREDENTIAL_ID_INPUT relayed from the secrets broker"}
	BrokerDatabaseUnavailable      = Condition{"DATABASE_UNAVAILABLE relayed from the secrets broker"}
	BrokerDecideOnBrokerPage       = Condition{"DECIDE_ON_BROKER_PAGE relayed from the secrets broker"}
	BrokerDispatchSigninOff        = Condition{"DISPATCH_SIGNIN_OFF relayed from the secrets broker"}
	BrokerGrantIDInput             = Condition{"GRANT_ID_INPUT relayed from the secrets broker"}
	BrokerGrantMoving              = Condition{"GRANT_MOVING relayed from the secrets broker"}
	BrokerHoldUncheckable          = Condition{"HOLD_UNCHECKABLE relayed from the secrets broker"}
	BrokerInternal                 = Condition{"INTERNAL relayed from the secrets broker"}
	BrokerInvalidDecision          = Condition{"INVALID_DECISION relayed from the secrets broker"}
	BrokerInvalidDismissal         = Condition{"INVALID_DISMISSAL relayed from the secrets broker"}
	BrokerInvalidLookup            = Condition{"INVALID_LOOKUP relayed from the secrets broker"}
	BrokerInvalidRevoke            = Condition{"INVALID_REVOKE relayed from the secrets broker"}
	BrokerIssuerUnavailable        = Condition{"ISSUER_UNAVAILABLE relayed from the secrets broker"}
	BrokerJudgeDecides             = Condition{"JUDGE_DECIDES relayed from the secrets broker"}
	BrokerKeyBindsReadToken        = Condition{"KEY_BINDS_READ_TOKEN relayed from the secrets broker"}
	BrokerKeyHoldsLiveCredential   = Condition{"KEY_HOLDS_LIVE_CREDENTIAL relayed from the secrets broker"}
	BrokerMemberKindUncheckable    = Condition{"MEMBER_KIND_UNCHECKABLE relayed from the secrets broker"}
	BrokerMembershipHeld           = Condition{"MEMBERSHIP_HELD relayed from the secrets broker"}
	BrokerNativePathRequired       = Condition{"NATIVE_PATH_REQUIRED relayed from the secrets broker"}
	BrokerNoSuchCode               = Condition{"NO_SUCH_CODE relayed from the secrets broker"}
	BrokerNotApprover              = Condition{"NOT_APPROVER relayed from the secrets broker"}
	BrokerPersonRequired           = Condition{"PERSON_REQUIRED relayed from the secrets broker"}
	BrokerProjectAccessUnavailable = Condition{"PROJECT_ACCESS_UNAVAILABLE relayed from the secrets broker"}
	BrokerProjectNotVisible        = Condition{"PROJECT_NOT_VISIBLE relayed from the secrets broker"}
	BrokerProjectsRequired         = Condition{"PROJECTS_REQUIRED relayed from the secrets broker"}
	BrokerRateLimited              = Condition{"RATE_LIMITED relayed from the secrets broker"}
	BrokerRecordIDInput            = Condition{"RECORD_ID_INPUT relayed from the secrets broker"}
	BrokerRecordPending            = Condition{"RECORD_PENDING relayed from the secrets broker"}
	BrokerRecordTerminal           = Condition{"RECORD_TERMINAL relayed from the secrets broker"}
	BrokerRequestEnded             = Condition{"REQUEST_ENDED relayed from the secrets broker"}
	BrokerScopeNotAsked            = Condition{"SCOPE_NOT_ASKED relayed from the secrets broker"}
	BrokerScopeNotConsentable      = Condition{"SCOPE_NOT_CONSENTABLE relayed from the secrets broker"}
	BrokerScopesOnDenial           = Condition{"SCOPES_ON_DENIAL relayed from the secrets broker"}
	BrokerScopesRequired           = Condition{"SCOPES_REQUIRED relayed from the secrets broker"}
	BrokerServiceEnded             = Condition{"service_ended relayed from the secrets broker"}
	BrokerServiceLogsInWithToken   = Condition{"SERVICE_LOGS_IN_WITH_TOKEN relayed from the secrets broker"}
	BrokerSessionProofInvalid      = Condition{"SESSION_PROOF_INVALID relayed from the secrets broker"}
	BrokerSessionTaken             = Condition{"SESSION_TAKEN relayed from the secrets broker"}
	BrokerSessionTokenInvalid      = Condition{"SESSION_TOKEN_INVALID relayed from the secrets broker"}
	BrokerSigninIDInput            = Condition{"SIGNIN_ID_INPUT relayed from the secrets broker"}
	BrokerStateInput               = Condition{"STATE_INPUT relayed from the secrets broker"}
	BrokerTryAgain                 = Condition{"TRY_AGAIN relayed from the secrets broker"}
)

var (
	// ScopesWithoutApproval is a write of a credential request's state that names scopes and does
	// not approve the request.
	ScopesWithoutApproval = Condition{"scopes named by a state other than approved"}
)

var (
	// CallerProvesNoService is a read only a service may make, from an authenticated caller whose
	// credential its rule does not admit: GET /api/v2/covered-repositories, whose set holds the
	// repositories of private projects. The route's caller rule (callerServiceAlone) decides it
	// in front of every layer that reads the request.
	CallerProvesNoService = Condition{"caller proves no service"}
)

var (
	// CallerConsumesNoSessionMoves is a move assignment or consume by an authenticated caller
	// that is not a listed session watch.
	CallerConsumesNoSessionMoves = Condition{"caller consumes no session moves"}
	// SessionMoveUnheld is a consume with neither a live reservation nor an assignment for the Sandbox.
	SessionMoveUnheld = shared("no live session move or assignment names the Sandbox", SessionMoveNotFound)
	// SessionMoveSandboxHeld is an assignment for a Sandbox already reserved or assigned elsewhere.
	SessionMoveSandboxHeld = Condition{"the Sandbox is already reserved or assigned"}
	// SessionMoveOwnerConflict is a move that does not match a recorded owner.
	SessionMoveOwnerConflict = Condition{"the move does not match the session's recorded owner"}
	// SessionMoveSessionMismatch is a consume that expects a different session than the reservation names.
	SessionMoveSessionMismatch = Condition{"the expected session id does not match the reservation"}
	// SessionMoveRegistrationNonPerson is an authenticated registration whose principal is a service.
	SessionMoveRegistrationNonPerson = Condition{"the authenticated registration names a service principal"}
	// SessionMoveRegistrationUnsupported is an authenticated registration that is neither person nor service.
	SessionMoveRegistrationUnsupported = Condition{"the authenticated registration uses an unsupported principal type"}
	// SessionMoveRegistrationUnavailable is a first assignment whose Envoy owner cannot yet be confirmed.
	SessionMoveRegistrationUnavailable = Condition{"Dispatch could not confirm the session's Envoy registration owner"}
	// SessionMoveStale is a report or retry superseded by a more recent assignment.
	SessionMoveStale                      = Condition{"the current assignment supersedes the report, reservation, or retry"}
	SessionMoveLegacyWatchRequired        = Condition{"the caller is not the configured legacy move watch"}
	SessionMoveLegacyRegistryUnavailable  = Condition{"Dispatch cannot confirm the stopped Envoy registration for a legacy move"}
	SessionMoveLegacySourceRegistered     = Condition{"the legacy source session still has an Envoy registration"}
	SessionMoveLegacyRegistrationConflict = Condition{"the stopped registration is neither keyless and untagged nor keyed to the configured legacy account"}
	SessionMoveLegacyBoxReserved          = Condition{"the session has a live box reservation"}
)

var (
	// BrokerUnconfigured is a request to a route that relays to the secrets broker, on a Dispatch
	// configured with none (DISPATCH_AGENT_SECRETS_URL unset).
	BrokerUnconfigured = Condition{"secrets broker unconfigured"}
)

var (
	// TokenProjectsInvalid is a personal token's list of projects past its bound, naming a project
	// the minting credential does not see, or on a read-only token.
	TokenProjectsInvalid = Condition{"token projects invalid"}
	// TokenProjectsMissing is a personal token that lists no project and has to: a restricted
	// member's, or a writing one that a personal token that lists projects makes or widens.
	TokenProjectsMissing = Condition{"token has to list a project and lists none"}
)
