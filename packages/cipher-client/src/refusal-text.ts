import { COMMIT_ID_RULE_WORDS } from "@legion/contracts/dispatch-tools-constants";
import { POD_SESSION_NOT_REGISTERED, SESSION_NAME_NOT_THIS_REGISTRARS } from "./wire";

export const KNOWN_BROKER_REFUSALS: ReadonlySet<string> = new Set([
  "too many token requests; try again later",
  "Token is not valid or has expired.",
  "No live pane session registration admits this trade's session for this machine and the key this trade proved: a pane trades only under the session its box's daemon registered for its key.",
]);

const PERSON_SLOT =
  "(?<person>[A-Za-z0-9._+-]{1,64}@[A-Za-z0-9-]{1,63}(?:\\.[A-Za-z0-9-]{1,63}){1,3})";
const PROJECT_SLOT = "[A-Z][A-Z0-9]{1,15}";
const SESSION_SLOT = "(?<session>[^'\\s]{1,128})";

const EMAIL = "[A-Za-z0-9._+-]{1,64}@[A-Za-z0-9-]{1,63}(?:\\.[A-Za-z0-9-]{1,63}){1,3}";
/** One whole email address of the shape the broker's sentences name a person by: what a text this
 *  package writes may name a signed-in person as. A sign-in record's `person` that is not one is
 *  file content of unknown kind, which a text must not quote (`personNamed` in `signins.ts`). */
export const PERSON_ADDRESS = new RegExp(`^${EMAIL}$`);
const K8S_ACCOUNT = "system:serviceaccount:[a-z0-9][a-z0-9.-]{0,62}:[a-z0-9][a-z0-9.-]{0,252}";
const REPOSITORY = "[A-Za-z0-9_.-]{1,100}/[A-Za-z0-9_.-]{1,100}";
const WORKFLOW_PATH = "[A-Za-z0-9_./-]{1,200}";
const GIT_REF = "refs/[A-Za-z0-9_./-]{1,200}";
const WORKFLOW_REF = "[A-Za-z0-9_./@-]{1,400}";
const REF_PATTERN = "refs/[A-Za-z0-9_./*?\\[\\]-]{1,200}";
const REF_PATTERN_LIST = `${REF_PATTERN}(?:, ${REF_PATTERN}){0,31}`;
const CLAIM_FORM = `(?:${escapeRegExp(COMMIT_ID_RULE_WORDS)}|a positive decimal number a signed 64-bit integer holds)`;
const IDENTITY = `(?:${K8S_ACCOUNT}|${REPOSITORY}/${WORKFLOW_PATH}|${EMAIL})`;
const FIXED_NAME = "[^\\s*>]{1,200}";
const FIXED_SESSION = `(?<fixedSessions>${FIXED_NAME})`;
const FIXED_SESSIONS = `(?<fixedSessions>${FIXED_NAME}(?: or ${FIXED_NAME}){0,31})`;
const PROJECT_LIST = `${PROJECT_SLOT}(?: ${PROJECT_SLOT}){0,31}`;
const JOB_LIST = `(?:public(?:,${PROJECT_SLOT}){0,16}|${PROJECT_SLOT})`;
const SERVICE = "[A-Za-z0-9._-]{1,100}";
const CLOUD_PROJECT = "[a-z][a-z0-9-]{4,29}";
const INSTANCE = "[a-z0-9][a-z0-9-]{0,62}";
const INSTANCE_PATTERN = "[A-Za-z0-9*?._\\[\\]-]{1,100}";
const NUMBER = "[0-9]{1,6}";
const CLAIM = "[A-Za-z0-9_.:-]{1,64}";
const URI = "[A-Za-z0-9:/._-]{1,200}";
const ISSUER_NAME = "'[a-z0-9-]{1,64}'";
const ISSUER_LIST = `\\[${ISSUER_NAME}(?: ${ISSUER_NAME}){0,31}\\]`;
const DURATION = "[0-9]{1,7}h[0-5]?[0-9]m[0-5]?[0-9](?:\\.[0-9]{1,9})?s";
const GOOGLE_TOKEN_TIMES = `the Google token(?: names no issue time \\(iat\\)| names no expiry \\(exp\\)|'s issue time \\(iat\\) is still to come| lives ${DURATION} from its issue, and Google issues tokens for ${DURATION} at most)`;
const SCOPE_WORD = "[a-z][a-z0-9_-]{0,63}";
const SCOPE_LIST = `${SCOPE_WORD}(?:, ${SCOPE_WORD}){0,7}`;
const SESSION_RULE =
  "a session name is printable, carries no whitespace, '\\*' or '>', and is at most [0-9]{1,4} bytes";
const DAEMON_SESSION_RULE =
  "that opens legion-daemon:, which only a Legion daemon's own entry fixes, so no request names one for itself";
const PERSON_POD_SESSION_RULE =
  "that opens pod/, which the broker gives a person's pod alone, named for that pod's UID, so no caller states one for itself";

function escapeRegExp(text: string): string {
  return text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

function formatPattern(format: string, slots: readonly string[]): string {
  const words = format.split(/%[sdq]/);
  if (words.length !== slots.length + 1) {
    throw new Error(`the format ${JSON.stringify(format)} takes ${words.length - 1} slots`);
  }
  return words.map((word, at) => escapeRegExp(word) + (slots[at] ?? "")).join("");
}

const POLICY_SENTINELS = {
  noEntry: "exchange: no entry lists this identity",
  issuerNotNamed: "exchange: the identity's entry does not name the issuer of its token",
  noPodBinding: "exchange: the subject token is bound to no pod",
  sessionMismatch: "exchange: the request names a session the entry does not fix",
  sessionRequired: "exchange: the request names no session and the entry fixes none",
  sessionNotChosen: "exchange: the request names no session and the entry fixes several",
  sessionInvalid: "exchange: the request names an unusable session",
  claimMissing: "exchange: the subject token carries no such claim",
  emailNotVerified: "exchange: the subject token's email address is not verified",
  notInDomain: "exchange: the person's Google account is not in the sign-in domain",
  noActorToken: "exchange: the person's token came with no machine acting for them",
  noComputeEngine: "exchange: the subject token carries no Compute Engine claims",
  machineNotAllowed: "exchange: the machine is not one the entry allows",
  sessionFixed: "exchange: the entry fixes the session name its tokens carry",
  projectsFixed: "exchange: the request names projects other than the one its entry gives",
  projectsNoPerson: "exchange: a token that names no person names no project",
  twoEntries: "exchange: two entries list this identity",
  restrictedOneProject: "exchange: a restricted member's machine login names exactly one project",
  approverKindUnknown:
    "exchange: the machine login's approver is of no member kind the decision was told",
  restrictedSignIn: "exchange: a restricted member's Dispatch sign-in is given no token",
} as const;

function policy(sentinel: keyof typeof POLICY_SENTINELS, format: string, ...slots: string[]) {
  return `${escapeRegExp(`The subject token was refused: ${POLICY_SENTINELS[sentinel]}: `)}${formatPattern(format, slots)}\\.`;
}

const POLICY_REFUSAL_PATTERNS: readonly string[] = [
  policy(
    "noPodBinding",
    "%s presented a token bound to no pod, which proves only that the account exists",
    K8S_ACCOUNT
  ),
  policy("noEntry", "no entry lists the service account %s", K8S_ACCOUNT),
  policy(
    "issuerNotNamed",
    "the entry of %s names the issuers %q, and its token is of %q",
    K8S_ACCOUNT,
    ISSUER_LIST,
    ISSUER_NAME
  ),
  policy(
    "sessionFixed",
    "%s's tokens all name the session %s, which every pod of it may use, so its pods are registered for no name",
    K8S_ACCOUNT,
    FIXED_SESSIONS
  ),
  policy(
    "sessionInvalid",
    "the registration of %s names a session of %d bytes; %s",
    K8S_ACCOUNT,
    NUMBER,
    SESSION_RULE
  ),
  policy(
    "sessionInvalid",
    "the registration of %s names a session %s",
    K8S_ACCOUNT,
    DAEMON_SESSION_RULE
  ),
  policy(
    "sessionInvalid",
    "the registration of %s names a session %s",
    K8S_ACCOUNT,
    PERSON_POD_SESSION_RULE
  ),
  policy(
    "noEntry",
    "%s ran %s, whose job is written in %s; an entry lists the workflow a job runs in",
    REPOSITORY,
    WORKFLOW_REF,
    WORKFLOW_REF
  ),
  policy(
    "claimMissing",
    "the subject token's workflow_ref %s is not %s/<path>@%s: its repository, the path of its workflow file and its ref",
    WORKFLOW_REF,
    REPOSITORY,
    GIT_REF
  ),
  policy(
    "noEntry",
    "no entry lists the workflow %s of %s on %s",
    WORKFLOW_PATH,
    REPOSITORY,
    GIT_REF
  ),
  policy(
    "noEntry",
    "a run of %s on %s ran a job written in %s, and the result entry of that workflow takes it at %s: a copy at any other ref, the branch's own among them, is not the entry's workflow, since a push to that ref can change it",
    REPOSITORY,
    GIT_REF,
    WORKFLOW_REF,
    GIT_REF
  ),
  policy(
    "noEntry",
    "a run of %s on %s ran a job written in %s, the workflow of a result entry of %s, and a result entry takes the runs of its own repository alone",
    REPOSITORY,
    GIT_REF,
    WORKFLOW_REF,
    REPOSITORY
  ),
  policy(
    "claimMissing",
    "the subject token's repository_id claim is not a canonical positive decimal string"
  ),
  policy("noEntry", "the subject token's repository_id does not match the deploy entry"),
  policy(
    "noEntry",
    "the deploy entry of %s requires job_workflow_ref %s",
    WORKFLOW_REF,
    WORKFLOW_REF
  ),
  policy(
    "twoEntries",
    "the result entries of the workflow %s of %s under the ref patterns %s all match %s; list the workflow under patterns no ref matches two of",
    WORKFLOW_PATH,
    REPOSITORY,
    REF_PATTERN_LIST,
    GIT_REF
  ),
  policy(
    "claimMissing",
    "the subject token carries no email claim, so it names no account (ask for it with format=full)"
  ),
  policy("noEntry", "no entry lists the Google account %s", EMAIL),
  policy("emailNotVerified", "%s presented a token whose email_verified is not true", EMAIL),
  policy(
    "projectsNoPerson",
    "%s is the service %s and names no person, and the request named %s",
    EMAIL,
    SERVICE,
    PROJECT_LIST
  ),
  policy(
    "projectsNoPerson",
    "%s reads as the service %s and names no person, and the request named %s",
    K8S_ACCOUNT,
    SERVICE,
    PROJECT_LIST
  ),
  policy(
    "noComputeEngine",
    "%s presented a token carrying no Compute Engine identity, and its entry takes machines of the project %s named %s",
    EMAIL,
    CLOUD_PROJECT,
    INSTANCE_PATTERN
  ),
  policy(
    "machineNotAllowed",
    "%s presented a token minted in the project %s, and its entry takes machines of %s",
    EMAIL,
    CLOUD_PROJECT,
    CLOUD_PROJECT
  ),
  policy(
    "machineNotAllowed",
    "%s presented a token minted on the instance %s, and its entry takes the names %s",
    EMAIL,
    INSTANCE,
    INSTANCE_PATTERN
  ),
  policy(
    "noActorToken",
    "a person signs in on a machine, so the machine's own Google identity token is presented as the actor token (%s)",
    URI
  ),
  policy(
    "claimMissing",
    "the actor token carries no email claim, so it names no machine (ask for it with format=full)"
  ),
  policy(
    "noEntry",
    "no entry lists the Google account %s, which the actor token names as the machine",
    EMAIL
  ),
  policy(
    "emailNotVerified",
    "the machine %s presented an actor token whose email_verified is not true",
    EMAIL
  ),
  policy("claimMissing", "the subject token carries no sub claim, so it names no person"),
  policy(
    "claimMissing",
    "the subject token carries no email claim of an address's shape, so it names no person"
  ),
  policy(
    "notInDomain",
    "%s signed in, and this broker takes the Google Workspace domain BROKER_SIGNIN_DOMAIN names; sign in again with `agent-secrets login` as an account of that domain",
    PERSON_SLOT
  ),
  policy(
    "claimMissing",
    "the subject token names no machine credential id, so it is not a machine login's token"
  ),
  policy("claimMissing", "the machine credential records no approver to act for"),
  policy("sessionMismatch", "%s's tokens name the session %s", K8S_ACCOUNT, FIXED_SESSIONS),
  policy(
    "sessionMismatch",
    "%s's tokens name the session %s",
    `(?:${REPOSITORY}/${WORKFLOW_PATH}|${EMAIL})`,
    FIXED_SESSION
  ),
  policy("sessionNotChosen", "%s's tokens name the session %s", IDENTITY, FIXED_SESSIONS),
  policy(
    "sessionRequired",
    "%s is listed with no session of its own, so the request names one",
    IDENTITY
  ),
  policy(
    "sessionRequired",
    "%s is the account of a person's pod, whose token writes under the session its trade names, and this trade names none",
    IDENTITY
  ),
  policy("sessionInvalid", "%s named a session of %d bytes; %s", IDENTITY, NUMBER, SESSION_RULE),
  policy("sessionInvalid", "%s named a session %s", IDENTITY, DAEMON_SESSION_RULE),
  policy("sessionInvalid", "%s named a session %s", IDENTITY, PERSON_POD_SESSION_RULE),
  policy("claimMissing", "the subject token carries no %s claim", CLAIM),
  policy("claimMissing", "the subject token's %s claim is not a non-empty string", CLAIM),
  policy("claimMissing", "the subject token's %s claim is not %s", CLAIM, CLAIM_FORM),
  policy(
    "projectsFixed",
    "%s's entry names no project, and the request named %s",
    IDENTITY,
    PROJECT_LIST
  ),
  policy(
    "projectsFixed",
    "%s writes the project %s that its entry names, and the request named %s",
    IDENTITY,
    PROJECT_SLOT,
    PROJECT_LIST
  ),
  policy(
    "projectsFixed",
    "%s's entry gives its token the projects %s, and the request named %s, which that list does not name",
    IDENTITY,
    JOB_LIST,
    PROJECT_SLOT
  ),
  policy(
    "restrictedOneProject",
    "%s is a restricted member, who sees only the projects that name them, and the trade asked for %d; set AGENT_SECRETS_PROJECTS to the one project this session works on",
    PERSON_SLOT,
    NUMBER
  ),
  policy(
    "approverKindUnknown",
    "%s's machine login was decided with member kind %d",
    PERSON_SLOT,
    NUMBER
  ),
  policy(
    "restrictedSignIn",
    "%s is a restricted member, whose machine's token is held to one project, and a Dispatch sign-in acts in every project its person may reach; sign in to Dispatch in a browser instead",
    PERSON_SLOT
  ),
  `${escapeRegExp("The subject token was refused: ")}${formatPattern("the subject token was not minted for %s, which is the audience this broker accepts from %s", [URI, URI])}\\.`,
];
const KNOWN_BROKER_REFUSAL_PATTERNS: readonly RegExp[] = [
  `${PERSON_SLOT}(?:'s sign-in on this machine was revoked| revoked this machine's sign-in), so the key this proof was signed with trades nothing\\. Sign in again with \`agent-secrets login\`\\.`,
  `${PERSON_SLOT}'s sign-in on this box key was made on another machine, and a sign-in belongs to the machine it was made on\\. Sign in again with \`agent-secrets login\`\\.`,
  `${PERSON_SLOT}'s sign-in on this box key was made by another Google account, and a sign-in belongs to the account that made it\\. Sign in again with \`agent-secrets login\`\\.`,
  `The Google account this token was minted for no longer holds ${PERSON_SLOT}: another account holds that address now, and the broker takes no sign-in of the account it replaced\\.`,
  "The machine login the subject token belongs to has ended\\.",
  "The machine login has ended\\.",
  "The operator has ended the pod or the account that this trade comes from: trade from another pod, or with a token that was made since\\.",
  `The (?:subject|actor) token was refused: ${GOOGLE_TOKEN_TIMES}\\.`,
  "Another live machine login holds the key this proof was signed with\\. A (?:machine makes a key of its own|sign-in makes a box key of its own)\\.",
  "A live read token is bound to the key this proof was signed with\\. Make a new key\\.",
  `The token names a project its person cannot see: ${PROJECT_SLOT}\\.`,
  `The token names the private project ${PROJECT_SLOT}, and a restricted member's machine login names a public one; set AGENT_SECRETS_PROJECTS to a public project this session works on\\.`,
  `The subject token was refused: its entry names the project ${PROJECT_SLOT}, which its person ${PERSON_SLOT} cannot see\\.`,
  `The subject token was refused: its entry names no project, and its person ${PERSON_SLOT} is a restricted member, who sees only the projects that name them\\.`,
  "Dispatch could not be asked whether the token's person sees the projects it names; try again\\.",
  "Dispatch could not be asked whether the token's person sees every public project; try again\\.",
  "Send envoy_member=true exactly once to ask for the word member of the token's rights\\.",
  "Access to a project was lost while this request was decided; try again\\.",
  "Dispatch refused the broker's own account token \\(BROKER_PROJECT_ACCESS_TOKEN_FILE\\), or the broker could not read that file, so this broker cannot check the token's projects: its operator mounts the file and lists the broker's account as one Dispatch answers\\.",
  "Dispatch answered a member kind this broker does not know for the token's person, so this broker cannot tell whether the token must name its projects: its operator runs a broker that knows that kind\\.",
  `The sign-in names no project, and its person ${PERSON_SLOT} is a restricted member, who sees only the projects that name them: set AGENT_SECRETS_PROJECTS to those that this session works on, or send them as 'projects'\\.`,
  "Claim 'iss' from token names no issuer this broker's exchange takes\\.",
  "Dispatch could not be asked what kind of member the machine login's approver is, so this broker cannot tell whether the token is held to one project; try again\\.",
  "Dispatch could not be asked what kind of member the person who signs in is, so this broker cannot tell whether the token must name its projects; try again\\.",
  `The subject token was refused: the pod acts for ${PERSON_SLOT}, a restricted member, and a person's pod's token acts as its person, which a restricted member's token never does; run the restricted member's agents on their own machine login, held to one project\\.`,
  "The person pods' cluster could not be asked whom this pod acts for; try again\\.",
  "The pod's roster is unavailable; try again\\.",
  "Dispatch could not be asked what kind of member the person this pod acts for is, so this broker cannot tell whether a token acting as them may be minted; try again\\.",
  "Whether the machine this sign-in acts through may write under the session name could not be decided; try again\\.",
  `The session name '${SESSION_SLOT}' belongs to another identity: the one the broker's configuration fixes it for\\. Ask under a name of your own\\.`,
  `The session name '${SESSION_SLOT}' belongs to another identity: one the broker's configuration fixes it for, or one that has written under it within the last [0-9]{1,4} days\\. Ask under a name of your own\\.`,
  `The session name '${SESSION_SLOT}' belongs to another identity of ${PERSON_SLOT}: (?:one of their Dispatch sign-ins, which holds it until [0-9]{1,4} days after the last token minted under it expires\\. Trade under it with that sign-in|their sign-in on a machine or their machine login, which holds it until [0-9]{1,4} days after the last token minted under it expires\\. Trade under it as that identity), or ask under a name of your own\\.`,
  `The session name '${SESSION_SLOT}' belongs to another identity: another person, who holds it until [0-9]{1,4} days after the last token minted under it expires\\. Ask under a name of your own\\.`,
  `The session name '${SESSION_SLOT}' belongs to another identity: a machine's own Google identity, which holds it until [0-9]{1,4} days after the last token minted under it expires\\. Trade under it as that machine, or as a person signed in on that machine with \`agent-secrets login\`, or ask under a name of your own\\.`,
  `The session name '${SESSION_SLOT}' belongs to another identity: a machine's own Google identity, which holds it until [0-9]{1,4} days after the last token minted under it expires and may not trade under it now\\. Ask under a name of your own\\.`,
  `The session name '${SESSION_SLOT}' belongs to another identity(?:: a Kubernetes service account's pods, which hold|: the instances of an OIDC issuer's workload account, which hold|: a GitHub Actions workflow, which holds|, which holds) it until [0-9]{1,4} days after the last token minted under it expires\\. Ask under a name of your own\\.`,
  `No registration says this pod may write under the session name '${SESSION_SLOT}'\\. A pod writes under a session name its deployment registered for it\\.`,
  `Refused: this pod's registration for session '${SESSION_SLOT}' is bound to another key; a role trades only for its own session\\.`,
  `Refused: this pod's registration for session '${SESSION_SLOT}' was released; a pod trades only under a registration its registrar has not released\\.`,
  `The session name '${SESSION_SLOT}' belongs to another daemon: a pod trades only under a session name the daemon that registered it holds\\.`,
  `The session name '${SESSION_SLOT}' is bound to no daemon: a pod trades only under a session name the daemon that registered it holds\\.`,
  "Only a person's sign-in is traded for the approve capability's proxy placeholder, on a broker that serves it\\.",
  "A trade for the approve capability's proxy placeholder asks for the scope read, and a trade narrowed to reading approves nothing: trade for the placeholder without the scope, a cut or a DPoP-Holder proof\\.",
  `${PERSON_SLOT}'s credentials are held by Dispatch; they work again when \\k<person> signs in to Dispatch, or when Dispatch can confirm \\k<person> with Google again`,
  `Google's Workspace Directory no longer confirms ${PERSON_SLOT}; their credentials work again once it does`,
  "The 'as_of' parameter names a cut, and only a trade that asks for the scope read may name one\\.",
  "The 'as_of' parameter is not an RFC 3339 time with at most six fractional digits\\.",
  "The 'as_of' parameter names the zero time, which is no cut: a trade that reads the present names no cut\\.",
  "The 'as_of' parameter names a time later than this trade, and a cut is a time that has passed\\.",
  "The scope 'read' narrows a token to reading, and a job entry's token is minted whole, with no scope: ask for it without that scope\\.",
  "A Dispatch sign-in is minted whole with its approved scopes and cannot trade for 'read'\\.",
  "A result entry's run is granted the scope results alone, and its trade may not ask for the scope read\\.",
  "A deploy entry's run is granted the scope deploys alone, and its trade may not ask for the scope read\\.",
  "A read trade makes or moves no launcher credential, so it cannot send launcher_credential=true\\. Trade for read without the parameter\\.",
  `${PERSON_SLOT}'s sign-in on this machine holds no launcher credential yet, and a read trade makes none\\. Sign in with \`agent-secrets login\` first\\.`,
  `${PERSON_SLOT}'s sign-in on this machine holds a launcher credential that has lapsed, and a read trade renews none\\. One ordinary trade of the sign-in renews it, as \`agent-secrets\` makes; then trade for read again\\.`,
  "A person's read trade sends a DPoP-Holder proof: the box key proves the sign-in and is bound to no read token, so the token is bound to a key made for its holder\\.",
  "The DPoP-Holder header binds a read token to its holder's key, and this trade does not ask for the scope read\\. Ask for it, or send no DPoP-Holder header\\.",
  "The DPoP-Holder proof was refused: a trade sends one, a DPoP proof of this request signed with the key it embeds, spent nowhere before\\.",
  "The DPoP-Holder proof is signed with the key the DPoP proof is signed with, and the holder's key is a key of its own\\.",
  "The key this read token would be bound to signs launcher proofs: a live launcher credential is bound to it, and no read token is bound to such a key\\. Send a DPoP-Holder proof by a key made for the token's holder, and the token is bound to that key\\.",
  "The key this proof was signed with signs launcher proofs: a live launcher credential is bound to it, and no read token is bound to such a key\\. Ask for the scope read with a DPoP-Holder proof by a key made for the token's holder, or trade with a key that holds no launcher credential\\.",
  "this broker serves no Dispatch sign-in: BROKER_DISPATCH_SIGNIN is off",
  `the scope "${SCOPE_WORD}" is not consentable; a Dispatch sign-in may approve only ${SCOPE_LIST}`,
  "a machine login's launcher_credential detail carries no actions member, not even an empty list",
  "a device login names exactly one scope, machine or dispatch",
  ...POLICY_REFUSAL_PATTERNS,
].map((source) => new RegExp(`^${source}$`));

const LIBRARY_DESCRIPTIONS: readonly string[] = [
  "The provided authorization grant (e.g., authorization code, resource owner credentials) or refresh token is invalid, expired, revoked, does not match the redirection URI used in the authorization request, or was issued to another client.",
  "The request is missing a required parameter, includes an invalid parameter value, includes a parameter more than once, or is otherwise malformed.",
  "The authorization server is currently unable to handle the request due to a temporary overloading or maintenance of the server.",
  "The authorization server encountered an unexpected condition that prevented it from fulfilling the request.",
  "The requested scope is invalid, unknown, or malformed.",
];
const REFUSAL_CODE_PREFIX = /^[A-Z][A-Z_]{1,63}: /;
const CODE_PREFIXES = [POD_SESSION_NOT_REGISTERED, SESSION_NAME_NOT_THIS_REGISTRARS].map(
  (code) => `${code}: `
);

function brokerHint(text: string): string {
  for (const fixed of LIBRARY_DESCRIPTIONS) {
    if (text.startsWith(`${fixed} `)) return text.slice(fixed.length + 1);
  }
  for (const prefix of CODE_PREFIXES) {
    if (text.startsWith(prefix)) return text.slice(prefix.length);
  }
  return text.replace(REFUSAL_CODE_PREFIX, "");
}

export interface RefusalContext {
  readonly person?: string;
  readonly session?: string;
}

const PRINTABLE_FIXED_NAME = /^[\p{L}\p{M}\p{N}\p{P}\p{S}]+$/u;
const UUID_OR_IPV4_HOST =
  /[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}|^https?:\/\/[0-9]{1,3}(?:\.[0-9]{1,3}){3}(?::[0-9]{1,5})?/g;
const FIXED_NAME_CREDENTIALS =
  /:\/\/[^/?#]*@|(?:^|[?&])(?:access_token|refresh_token|id_token|token|password|client_secret|api_key)=/i;
const FIXED_NAME_USER_PASSWORD = /^[^:/@?#]+:[\p{L}\p{N}._-]*\p{N}[\p{L}\p{N}._-]*$/u;
const DAEMON_PROJECT_SESSION = new RegExp(`^legion-daemon:${PROJECT_SLOT}$`);

function printableFixedSession(value: string): boolean {
  if (
    Buffer.byteLength(value) > 200 ||
    !PRINTABLE_FIXED_NAME.test(value) ||
    value.startsWith("pod/") ||
    FIXED_NAME_CREDENTIALS.test(value) ||
    (FIXED_NAME_USER_PASSWORD.test(value) && !DAEMON_PROJECT_SESSION.test(value))
  ) {
    return false;
  }
  const rest = value.replace(UUID_OR_IPV4_HOST, "");
  if (Buffer.byteLength(rest) > 100 || (rest.match(/\p{N}/gu)?.length ?? 0) > 8) return false;
  return !value.split(/[^\p{L}\p{N}]+/u).some((word) => {
    const bytes = Buffer.byteLength(word);
    return bytes > 32 || (bytes > 12 && /\p{L}/u.test(word) && /\p{N}/u.test(word));
  });
}

export function isKnownBrokerRefusal(text: string, context: RefusalContext = {}): boolean {
  const hint = brokerHint(text);
  if (KNOWN_BROKER_REFUSALS.has(hint) || LIBRARY_DESCRIPTIONS.includes(hint)) return true;
  for (const pattern of KNOWN_BROKER_REFUSAL_PATTERNS) {
    const matched = pattern.exec(hint);
    if (matched === null || matched[0] !== hint) continue;
    const { fixedSessions, person, session } = matched.groups ?? {};
    if (fixedSessions !== undefined && !fixedSessions.split(" or ").every(printableFixedSession)) {
      return false;
    }
    if (session !== undefined && session !== context.session) return false;
    if (person !== undefined && context.person !== undefined)
      return person.toLowerCase() === context.person.toLowerCase();
    return true;
  }
  return false;
}

export const REFUSAL_TEXT_WITHHELD = "(its text is withheld)";

export const LIBRARY_OAUTH_ERROR_CODES: ReadonlySet<string> = new Set([
  "invalid_request",
  "invalid_client",
  "invalid_grant",
  "unauthorized_client",
  "unsupported_grant_type",
  "invalid_scope",
  "access_denied",
  "server_error",
  "temporarily_unavailable",
  "invalid_target",
  "invalid_dpop_proof",
  "use_dpop_nonce",
]);

export const BROKER_OAUTH_ERROR_CODES: ReadonlySet<string> = new Set(["membership_held"]);

export const KNOWN_OAUTH_ERROR_CODES: ReadonlySet<string> = new Set([
  ...LIBRARY_OAUTH_ERROR_CODES,
  ...BROKER_OAUTH_ERROR_CODES,
]);

export function shownOAuthCode(code: string): string {
  if (code === "") return "";
  return KNOWN_OAUTH_ERROR_CODES.has(code)
    ? code
    : `unrecognised error code (${code.length} chars)`;
}
