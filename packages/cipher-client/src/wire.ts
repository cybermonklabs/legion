// packages/cipher-client/src/wire.ts
//
// The names the secrets broker's RFC 8693 token exchange is spoken in, as both clients spell them:
// the Go client's `internal/cipher/oauthwire` holds the same constants, and
// `packages/envoy/internal/cipherclient/testdata/wire.json` is the corpus that holds the two to
// one wire. A value here that drifts from that file fails this package's own suite.

/** The broker's token endpoint, where every trade is posted. */
export const TOKEN_PATH = "/v1/oauth/token";

/** RFC 8693's own grant name. */
export const GRANT_TYPE_TOKEN_EXCHANGE = "urn:ietf:params:oauth:grant-type:token-exchange";

/** The OAuth client every caller of the exchange asks as (`oauthwire.ExchangeClientID`). */
export const EXCHANGE_CLIENT_ID = "dispatch-token-exchange";

/** The broker's own form parameter: the session name the minted token carries. RFC 8693 has
 *  none, and an entry that fixes no session requires it. */
export const FORM_SESSION = "session";

/** The broker's second form parameter: whether this trade wants the launcher credential its
 *  identity holds minted or moved onto the key it proved. An absent parameter asks, which is what
 *  every client written before the parameter sends and what `agent-secrets` and the helper want;
 *  {@link FORM_LAUNCHER_CREDENTIAL_DECLINED} is the one value that declines, and the broker
 *  refuses any other spelling. */
export const FORM_LAUNCHER_CREDENTIAL = "launcher_credential";

/** The one value of {@link FORM_LAUNCHER_CREDENTIAL} that declines the credential. */
export const FORM_LAUNCHER_CREDENTIAL_DECLINED = "false";

/** The broker's third form parameter: the projects the minted token names, project keys
 *  separated by one space, sorted and each once (`oauthwire.FormProjects`). Only a trade that acts
 *  as its person sends it, and the broker names only projects that person may see; absent is no
 *  projects. */
export const FORM_PROJECTS = "projects";

/** RFC 6749's own form parameter, the scope a trade asks for: {@link SCOPE_READ} alone is the one
 *  a client of this package asks for, and a trade that asks for none sends no parameter. */
export const FORM_SCOPE = "scope";

/** The scope that narrows a trade to reading (`oauthwire.ScopeRead`): the minted token keeps the
 *  identity the same trade would have had, and Dispatch refuses every write it makes. */
export const SCOPE_READ = "read";

/** The OAuth scope a confirmed box sign-in holds alongside `person` (`oauthwire.ScopeApprove`). */
export const SCOPE_APPROVE = "approve";

/** The broker's fourth form parameter: the cut, the past time a read trade's token reads at, as
 *  an RFC 3339 time with at most six fractional digits (`oauthwire.FormAsOf`). Only a trade that
 *  asks for {@link SCOPE_READ} sends it, and the broker refuses a cut later than the trade. */
export const FORM_AS_OF = "as_of";

/** `true` on the opening trade of a box sign-in that requests approve, absent otherwise. */
export const FORM_APPROVE = "approve";

/** The header of a read trade's second proof (`oauthwire.HeaderDPoPHolder`): a DPoP proof of the
 *  same request signed with a key made for the token's holder, which the broker binds the token
 *  to in place of the DPoP proof's key. A person's read trade and a device login's send it, since
 *  the key each proves its trade with, the box key or the login's key, signs no read token. */
export const HEADER_DPOP_HOLDER = "DPoP-Holder";

/** The `subject_token_type` a pod presents its projected Kubernetes service-account token under. */
export const SUBJECT_TOKEN_TYPE_KUBERNETES =
  "urn:envoy:params:oauth:token-type:kubernetes-service-account";

/** The `subject_token_type` a machine presents its own Google identity token under. */
export const SUBJECT_TOKEN_TYPE_GOOGLE = "urn:envoy:params:oauth:token-type:google-identity";

/** The `subject_token_type` a GitHub Actions run presents the OIDC token GitHub minted for it
 *  under (`oauthwire.SubjectTokenTypeGitHub`), which the broker answers from the workflow's entry. */
export const SUBJECT_TOKEN_TYPE_GITHUB = "urn:envoy:params:oauth:token-type:github-workflow-run";

/** The `subject_token_type` a person presents their own Google identity token under, which only a
 *  sign-in carries. */
export const SUBJECT_TOKEN_TYPE_PERSON = "urn:envoy:params:oauth:token-type:person-google-identity";

/** The `subject_token_type` a session in a box presents its enrollment under
 *  (`oauthwire.SubjectTokenTypeEnrollment`): a short-lived assertion signed with the key the box
 *  is enrolled with (`enrollment-identity.ts`), which the broker answers as the person the
 *  enrollment's launcher credential acts for, under the session the enrollment names. */
export const SUBJECT_TOKEN_TYPE_ENROLLMENT = "urn:envoy:params:oauth:token-type:enrollment";

/** The `actor_token_type` a machine's Google identity token takes beside a person's, under a type
 *  of its own because what it proves there is not who is asking but which box they ask from. */
export const ACTOR_TOKEN_TYPE_MACHINE = "urn:envoy:params:oauth:token-type:machine-google-identity";

/** The only `token_type` this grant mints: every token it answers is bound to the key the caller
 *  proved, and is presented as `Authorization: DPoP <token>` beside a proof of that key. */
export const TOKEN_TYPE_DPOP = "DPoP";

/** RFC 8693's form parameter naming the type of token the caller asks for; absent, the broker
 *  answers an access token. */
export const FORM_REQUESTED_TOKEN_TYPE = "requested_token_type";

/** The `requested_token_type` a person's sign-in is traded under for a placeholder of Cipher's
 *  proxy, and the `issued_token_type` the broker answers it with
 *  (`oauthwire.TokenTypeProxyPlaceholder`): no access token, but the string the broker's proxy
 *  swaps a token of its own in for, on the requests its rule allows. */
export const TOKEN_TYPE_PROXY_PLACEHOLDER = "urn:envoy:params:oauth:token-type:proxy-placeholder";

/** The `token_type` of an answer whose token is no access token (RFC 8693 Section 2.2.1), which
 *  the broker answers a placeholder trade with. */
export const TOKEN_TYPE_NOT_APPLICABLE = "N_A";

/** The prefix every placeholder of Cipher's proxy opens with (`placeholder.Prefix`): what the
 *  client checks a placeholder by before it sends it anywhere. */
export const PLACEHOLDER_PREFIX = "agent-secrets-placeholder-";

/** The name a person's approve capability is held under behind Cipher's proxy
 *  (`oauth.ApproveName`): the dpop block that binds Dispatch's host, which a placeholder trade's
 *  release names with the hosts it reaches. */
export const PROXY_APPROVE_NAME = "DISPATCH_APPROVE_TOKEN";

/** The `subject_token_type` a machine login's own access token is traded under: RFC 8693's own
 *  name for an access token (`oauthwire.SubjectTokenTypeAccessToken`), which a device login
 *  presents with no actor, since the login already names the person who approved it. */
export const SUBJECT_TYPE_ACCESS = "urn:ietf:params:oauth:token-type:access_token";

/** The broker's RFC 8628 device authorization endpoint, where a machine login starts. */
export const DEVICE_AUTHORIZATION_PATH = "/v1/oauth/device_authorization";

/** RFC 8628's own grant name, under which a machine polls its device code. */
export const GRANT_TYPE_DEVICE_CODE = "urn:ietf:params:oauth:grant-type:device_code";

/** RFC 6749's refresh grant, under which a machine login's refresh token mints its next access
 *  token and is rotated. */
export const GRANT_TYPE_REFRESH = "refresh_token";

/** The OAuth client a machine logs in as, and refreshes its login as (`oauthwire.ClientID`). */
export const MACHINE_LOGIN_CLIENT_ID = "agent-secrets-helper";

/** The one scope a machine login asks for and is granted (`oauthwire.Scope`). */
export const MACHINE_LOGIN_SCOPE = "machine";

/** The one scope a Dispatch sign-in asks for and is granted, which marks a device login as one
 *  (`oauthwire.ScopeDispatch`). The Dispatch scopes its person may approve are contracts'
 *  `DISPATCH_SIGN_IN_SCOPES`, the list the broker reads as `oauthwire.ConsentableScopes`. */
export const DISPATCH_LOGIN_SCOPE = "dispatch";

/** The `typ` of the credential-request object a machine login signs (`record.RequestTyp`), which
 *  the broker's verifier refuses under any other `typ`. */
export const REQUEST_OBJECT_TYPE = "agent-secrets-request+jwt";

/** The one authorization detail a machine login's request object carries
 *  (`record.KindLauncherCredential`), naming the machine's host. */
export const LAUNCHER_CREDENTIAL_DETAIL = "launcher_credential";

/** How long past its `iat` a request object may be good for (`record.maxRequestLifetime`). */
export const REQUEST_OBJECT_LIFETIME_SECONDS = 600;

/** Followed by a colon, begins the `error_description` of the broker's `invalid_grant` for a pod
 *  whose session no registration names yet (`oauthwire.PodSessionNotRegistered`): a refusal of
 *  the broker's state that a later trade cures, which a client trades again on rather than stop. */
export const POD_SESSION_NOT_REGISTERED = "pod_session_not_registered";

/** Followed by a colon, begins the `error_description` of the broker's final `invalid_grant` for
 *  a pod a daemon other than the one its session name is bound to registered, or that a daemon
 *  registered under a name bound to none (`oauthwire.SessionNameNotThisRegistrars`): a name
 *  belongs for good to the daemon that first registered it, and only a registration, never a
 *  later trade, binds a name bound to none, so no later trade cures the refusal, and a client
 *  stops on it rather than trade again. */
export const SESSION_NAME_NOT_THIS_REGISTRARS = "session_name_not_this_registrars";
