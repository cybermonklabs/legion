/** The secrets broker's pod-session routes and a pod's token exchange, as e2e/fake-broker.ts serves
 *  them for a Legion daemon whose runtime.kubernetes.agent_secrets names an exchange_audience, and
 *  for the roles of its pods (scripts/e2e/lib/kind-broker.sh starts the fake so in a kind cluster):
 *
 *  - `POST /v1/oauth/exchange/pod-sessions`: the daemon's registration of one pod for one session
 *    name, under the daemon's own ServiceAccount token as the bearer
 *    (packages/envoy/internal/cipher/api/handlers_pod_sessions.go, registerPodSession);
 *  - `POST /v1/oauth/exchange/pod-sessions/release`: the daemon's release of the names it
 *    registered (releasePodSessions there);
 *  - `POST /v1/oauth/token` with a Kubernetes ServiceAccount token as the subject: a pod's RFC 8693
 *    trade, admitted only under a live registration of that pod and session bound to the key the
 *    trade's DPoP proof carries, or under the one session the account's entry fixes
 *    (packages/envoy/internal/cipher/oauth/exchange.go, registeredPodSession).
 *
 *  The fake keeps the real broker's order of refusals, codes and the words a client reads
 *  (`pod_session_not_registered:` opening the one invalid_grant a later trade cures), and it mints
 *  the token shapes e2e/fake-broker-token.ts mints. It verifies no signature, as the rest of the
 *  fake verifies no caller: it reads each token's claims (sub, aud, exp and the kubernetes.io pod
 *  uid) as the real broker reads them once a token verifies, so a token a cluster issued and one a
 *  test wrote are read alike.
 *
 *  It is configured by variables named after the real broker's, read at start:
 *  FAKE_BROKER_EXCHANGE_AUDIENCE (BROKER_EXCHANGE_K8S_AUDIENCE, the audience of the token a pod
 *  trades), FAKE_BROKER_POD_AUDIENCE (BROKER_K8S_OIDC_AUDIENCE, the audience of the registrar's own
 *  token and of the pod token a registration carries), FAKE_BROKER_POD_REGISTRARS
 *  (BROKER_POD_REGISTRARS: `registrar=account` pairs, space-separated) and
 *  FAKE_BROKER_EXCHANGE_ACCOUNTS (BROKER_EXCHANGE_ACCOUNTS: `account=PROJECT=person[=session]`
 *  entries, space-separated; an entry naming a session fixes it, one naming none trades only under
 *  a registration). With FAKE_BROKER_EXCHANGE_AUDIENCE unset the fake serves no pod and the routes
 *  answer 404, as a broker with no pod provider does. */

import { fakeBrokerToken, jwkThumbprint } from "./fake-broker-token";

/** The subject token type of a Kubernetes ServiceAccount token (oauthwire's
 *  SubjectTokenTypeKubernetes), which a pod's broker client sends. */
export const subjectTokenTypeKubernetes =
  "urn:envoy:params:oauth:token-type:kubernetes-service-account";

/** What opens the error_description of the exchange's invalid_grant for a pod whose session no
 *  registration names yet (oauthwire's PodSessionNotRegistered): both clients trade again on it. */
export const podSessionNotRegistered = "pod_session_not_registered";

/** The client every token issued for acting as a session is issued to (oauthwire's
 *  ExchangeClientID). */
export const exchangeClientID = "dispatch-token-exchange";

/** What starts the session a Legion daemon writes its project's issues under (oauthwire's
 *  LegionDaemonSessionPrefix), and the scope the broker grants that session's token alone
 *  (ScopeLegionStatus). */
export const legionDaemonSessionPrefix = "legion-daemon:";
export const legionStatusScope = "legion-status";

/** How long a registration is honoured after its last write (oauthstore.PodSessionRetention). */
const podSessionRetentionMs = 24 * 60 * 60 * 1000;

/** The most entries one release names (the broker's maxReleasedSessions). */
const maxReleasedSessions = 4096;

/** An RFC 7638 SHA-256 thumbprint as a registrar sends it (the broker's thumbprintShape). */
const thumbprintShape = /^[A-Za-z0-9_-]{43}$/;

/** The library's own description of every invalid_grant, which the broker's hints follow. */
const invalidGrantDescription =
  "The provided authorization grant (e.g., authorization code, resource owner credentials) or refresh token is invalid, expired, revoked, does not match the redirection URI used in the authorization request, or was issued to another client.";

/** How long a minted token lives, as the daemon's trade answers it. */
const tokenSeconds = 3600;

/** One entry of FAKE_BROKER_EXCHANGE_ACCOUNTS: the project and person a token of the account's
 *  pods names, and the session the entry fixes, if it fixes one. */
export interface ExchangeAccount {
  readonly project: string;
  readonly person: string;
  readonly session?: string;
}

/** The fake's pod exchange as its variables configure it. */
export interface ExchangeConfig {
  readonly exchangeAudience: string;
  readonly podAudience: string;
  readonly registrars: readonly (readonly [registrar: string, account: string])[];
  readonly accounts: ReadonlyMap<string, ExchangeAccount>;
}

/** The pod exchange env configures, undefined when FAKE_BROKER_EXCHANGE_AUDIENCE is unset. A
 *  malformed variable throws, naming it, so the fake does not start on a configuration the real
 *  broker would refuse. */
export function readExchangeConfig(
  env: Record<string, string | undefined>
): ExchangeConfig | undefined {
  const exchangeAudience = (env.FAKE_BROKER_EXCHANGE_AUDIENCE ?? "").trim();
  if (exchangeAudience === "") return undefined;
  const podAudience = (env.FAKE_BROKER_POD_AUDIENCE ?? "").trim();
  if (podAudience === "") {
    throw new Error("FAKE_BROKER_POD_AUDIENCE is required beside FAKE_BROKER_EXCHANGE_AUDIENCE");
  }
  if (podAudience === exchangeAudience) {
    throw new Error("FAKE_BROKER_POD_AUDIENCE must differ from FAKE_BROKER_EXCHANGE_AUDIENCE");
  }
  const words = (name: string) => (env[name] ?? "").split(/\s+/).filter((word) => word !== "");
  const notDefault = (name: string, entry: string, account: string) => {
    if (account.endsWith(":default")) {
      throw new Error(
        `${name} entry ${entry} names a namespace's default account, which every pod of the namespace that names no account runs as; the real broker refuses it`
      );
    }
  };
  const registrars = words("FAKE_BROKER_POD_REGISTRARS").map((pair) => {
    const parts = pair.split("=");
    if (parts.length !== 2 || parts.some((part) => part === "")) {
      throw new Error(`FAKE_BROKER_POD_REGISTRARS entry ${pair} is not registrar=account`);
    }
    notDefault("FAKE_BROKER_POD_REGISTRARS", pair, parts[0]);
    notDefault("FAKE_BROKER_POD_REGISTRARS", pair, parts[1]);
    return [parts[0], parts[1]] as const;
  });
  const accounts = new Map<string, ExchangeAccount>();
  for (const entry of words("FAKE_BROKER_EXCHANGE_ACCOUNTS")) {
    const [account, project, person, session, ...rest] = entry.split("=");
    if (
      account === undefined ||
      project === undefined ||
      person === undefined ||
      [account, project, person].some((part) => part === "") ||
      session === "" ||
      rest.length > 0
    ) {
      throw new Error(
        `FAKE_BROKER_EXCHANGE_ACCOUNTS entry ${entry} is not account=PROJECT=person[=session]`
      );
    }
    notDefault("FAKE_BROKER_EXCHANGE_ACCOUNTS", entry, account);
    if (accounts.has(account)) {
      throw new Error(`FAKE_BROKER_EXCHANGE_ACCOUNTS lists ${account} twice`);
    }
    accounts.set(account, { project, person, ...(session === undefined ? {} : { session }) });
  }
  return { exchangeAudience, podAudience, registrars, accounts };
}

/** One registration as the broker's oauth_pod_sessions row holds it. */
interface PodSessionRow {
  readonly podUID: string;
  readonly session: string;
  readonly registrar: string;
  thumbprint: string;
  generation: number;
  expiresAt: number;
  released: boolean;
}

/** The registrations the fake holds and the registrar each session name is bound to for good. */
export interface ExchangeState {
  readonly rows: Map<string, PodSessionRow>;
  readonly holders: Map<string, string>;
}

export function emptyExchangeState(): ExchangeState {
  return { rows: new Map(), holders: new Map() };
}

function rowKey(podUID: string, session: string): string {
  return `${podUID}\u0000${session}`;
}

/** What the fake reads of a ServiceAccount token: its subject (the account), its audiences, its
 *  expiry, its issue and expiry times in seconds where it names them, and the uid of the pod it is
 *  bound to, "" when it is bound to none. */
export interface AccountClaims {
  readonly subject: string;
  readonly audiences: readonly string[];
  readonly podUID: string;
  readonly expired: boolean;
  readonly issuedAt?: number;
  readonly expiresAt?: number;
}

/** The claims of a JWT, or undefined for a token that is no JWT naming a subject. */
export function accountClaims(token: string): AccountClaims | undefined {
  const parts = token.split(".");
  if (parts.length !== 3 || parts[1] === undefined || parts[1] === "") return undefined;
  let claims: unknown;
  try {
    claims = JSON.parse(Buffer.from(parts[1], "base64url").toString("utf8"));
  } catch {
    return undefined;
  }
  if (typeof claims !== "object" || claims === null) return undefined;
  const record = claims as Record<string, unknown>;
  if (typeof record.sub !== "string" || record.sub === "") return undefined;
  const aud = record.aud;
  const audiences =
    typeof aud === "string"
      ? [aud]
      : Array.isArray(aud)
        ? aud.filter((entry): entry is string => typeof entry === "string")
        : [];
  const kubernetes = record["kubernetes.io"];
  const pod =
    typeof kubernetes === "object" && kubernetes !== null
      ? (kubernetes as Record<string, unknown>).pod
      : undefined;
  const uid = typeof pod === "object" && pod !== null ? (pod as Record<string, unknown>).uid : "";
  return {
    subject: record.sub,
    audiences,
    podUID: typeof uid === "string" ? uid : "",
    expired: typeof record.exp === "number" && record.exp * 1000 <= Date.now(),
    ...(typeof record.iat === "number" ? { issuedAt: record.iat } : {}),
    ...(typeof record.exp === "number" ? { expiresAt: record.exp } : {}),
  };
}

export function brokerError(status: number, code: string, error: string): Response {
  return Response.json({ code, error }, { status });
}

/** An OAuth refusal of the token endpoint, as the broker writes one. */
function oauthError(error: string, description: string): Response {
  return Response.json({ error, error_description: description }, { status: 400 });
}

function invalidGrant(hint: string): Response {
  return oauthError("invalid_grant", `${invalidGrantDescription} ${hint}`);
}

/** Whether a name is one a request could name back (exchange.ValidSession): 1 to 200 bytes, with
 *  no white space and no unprintable character. */
function validSession(session: string): boolean {
  return (
    session !== "" &&
    new TextEncoder().encode(session).length <= 200 &&
    !/[\s\p{Cc}\p{Cf}]/u.test(session)
  );
}

/** The registrar a pod-session route's bearer names, or the refusal of it (serviceCaller): the
 *  daemon's own ServiceAccount token, for the broker's own audience, living at most an hour (and
 *  the proof skew, 60 s) from its issue. */
function registrarOf(config: ExchangeConfig, request: Request): AccountClaims | Response {
  const header = request.headers.get("Authorization") ?? "";
  const claims = header.startsWith("Bearer ") ? accountClaims(header.slice(7)) : undefined;
  if (claims === undefined || !claims.audiences.includes(config.podAudience)) {
    return brokerError(401, "ACCOUNT_TOKEN_INVALID", "the ServiceAccount token does not verify");
  }
  if (claims.expired) {
    return brokerError(401, "ACCOUNT_TOKEN_EXPIRED", "the ServiceAccount token has expired");
  }
  if (
    claims.issuedAt === undefined ||
    claims.expiresAt === undefined ||
    claims.expiresAt - claims.issuedAt > 3600 + 60
  ) {
    return brokerError(
      401,
      "ACCOUNT_TOKEN_TOO_LONG_LIVED",
      "the ServiceAccount token lives longer than an hour from its issue"
    );
  }
  return claims;
}

/** A JSON body holding no member but those named, or undefined: the broker's readJSON refuses an
 *  unknown field and a body that is no object. */
export async function strictBody(
  request: Request,
  members: readonly string[]
): Promise<Record<string, unknown> | undefined> {
  let body: unknown;
  try {
    body = await request.json();
  } catch {
    return undefined;
  }
  if (typeof body !== "object" || body === null || Array.isArray(body)) return undefined;
  return Object.keys(body).every((key) => members.includes(key))
    ? (body as Record<string, unknown>)
    : undefined;
}

/** `POST /v1/oauth/exchange/pod-sessions` (registerPodSession), refusing in the broker's order:
 *  the bearer; the body; the pod token; the registrar list (403 POD_REGISTRAR_NOT_LISTED); the
 *  caller's own pod (403 POD_CALLER_IS_THE_POD); the thumbprint (400 THUMBPRINT_INVALID); the
 *  generation (400 GENERATION_INVALID); the policy (400 POD_NOT_BOUND, 403
 *  POD_ACCOUNT_NOT_LISTED, 409 SESSION_FIXED, 400 SESSION_INVALID); and the name's binding (409
 *  SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR). A write applies when it is the first of its pod and
 *  name, or its generation is at least the live row's; a write naming no key keeps the live row's.
 *  The answer is the registration as it stands after the write. */
export async function registerPodSession(
  config: ExchangeConfig,
  exchange: ExchangeState,
  request: Request
): Promise<Response> {
  const registrar = registrarOf(config, request);
  if (registrar instanceof Response) return registrar;
  const body = await strictBody(request, ["pod_token", "session", "thumbprint", "generation"]);
  if (
    body === undefined ||
    typeof body.pod_token !== "string" ||
    typeof body.session !== "string" ||
    (body.thumbprint !== undefined && typeof body.thumbprint !== "string") ||
    (body.generation !== undefined && !Number.isInteger(body.generation))
  ) {
    return brokerError(
      400,
      "INVALID_REQUEST",
      "the body is not POST /v1/oauth/exchange/pod-sessions's shape"
    );
  }
  const session = body.session;
  const thumbprint = (body.thumbprint as string | undefined) ?? "";
  const generation = (body.generation as number | undefined) ?? 0;
  const pod = accountClaims(body.pod_token);
  if (pod !== undefined && pod.audiences.includes(config.podAudience) && pod.expired) {
    return brokerError(401, "POD_TOKEN_EXPIRED", "the pod's ServiceAccount token has expired");
  }
  if (pod === undefined || !pod.audiences.includes(config.podAudience)) {
    return brokerError(401, "POD_TOKEN_INVALID", "the pod's ServiceAccount token does not verify");
  }
  if (!config.registrars.some(([from, to]) => from === registrar.subject && to === pod.subject)) {
    return brokerError(
      403,
      "POD_REGISTRAR_NOT_LISTED",
      `${registrar.subject} is not listed to register pods of ${pod.subject} (BROKER_POD_REGISTRARS)`
    );
  }
  if (
    pod.subject === registrar.subject &&
    registrar.podUID !== "" &&
    pod.podUID === registrar.podUID
  ) {
    return brokerError(
      403,
      "POD_CALLER_IS_THE_POD",
      `this is the caller's own pod, ${pod.podUID} of ${pod.subject}, and a registrar registers a pod other than the one it runs in`
    );
  }
  if (thumbprint !== "" && !thumbprintShape.test(thumbprint)) {
    return brokerError(
      400,
      "THUMBPRINT_INVALID",
      "the thumbprint must be a key's RFC 7638 SHA-256 thumbprint: 43 base64url characters, unpadded"
    );
  }
  if (generation < 0) {
    return brokerError(
      400,
      "GENERATION_INVALID",
      `the generation must be 0 or more, not ${generation}`
    );
  }
  if (pod.podUID === "") {
    return brokerError(400, "POD_NOT_BOUND", `the token of ${pod.subject} is bound to no pod`);
  }
  const account = config.accounts.get(pod.subject);
  if (account === undefined) {
    return brokerError(
      403,
      "POD_ACCOUNT_NOT_LISTED",
      `${pod.subject} is not listed for the exchange (BROKER_EXCHANGE_ACCOUNTS)`
    );
  }
  if (account.session !== undefined) {
    return brokerError(
      409,
      "SESSION_FIXED",
      `the entry of ${pod.subject} fixes the session ${account.session}, so its pods need no registration`
    );
  }
  if (!validSession(session)) {
    return brokerError(
      400,
      "SESSION_INVALID",
      `the session name ${JSON.stringify(session)} is not one a request could name`
    );
  }
  const holder = exchange.holders.get(session);
  if (holder !== undefined && holder !== registrar.subject) {
    console.log(
      `fake broker: refused a registration of ${pod.podUID} for ${session} by ${registrar.subject}: ${holder} holds the name`
    );
    return brokerError(
      409,
      "SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR",
      `the session name ${session} is bound to another registrar, ${holder}, which registered it first and holds it for good`
    );
  }
  exchange.holders.set(session, registrar.subject);
  const key = rowKey(pod.podUID, session);
  const now = Date.now();
  const existing = exchange.rows.get(key);
  const live = existing !== undefined && existing.expiresAt > now;
  let row: PodSessionRow;
  if (live && generation < existing.generation) {
    row = existing;
    console.log(
      `fake broker: did not write the registration of ${pod.podUID} for ${session}: it holds generation ${existing.generation}, above ${generation}`
    );
  } else {
    row = {
      podUID: pod.podUID,
      session,
      registrar: registrar.subject,
      thumbprint: thumbprint !== "" ? thumbprint : live ? existing.thumbprint : "",
      generation,
      expiresAt: now + podSessionRetentionMs,
      released: false,
    };
    exchange.rows.set(key, row);
    console.log(
      `fake broker: registered pod ${pod.podUID} of ${pod.subject} for session ${session} by ${registrar.subject}, thumbprint ${row.thumbprint || "(none)"}, generation ${row.generation}`
    );
  }
  return Response.json({
    pod_uid: row.podUID,
    session: row.session,
    ...(row.thumbprint === "" ? {} : { thumbprint: row.thumbprint }),
    ...(row.generation === 0 ? {} : { generation: row.generation }),
    expires_at: new Date(row.expiresAt).toISOString(),
  });
}

/** `POST /v1/oauth/exchange/pod-sessions/release` (releasePodSessions): exactly
 *  `{"sessions": [...]}`, each entry a string (400 INVALID_REQUEST otherwise, a null entry naming
 *  its index), 1 to 4096 of them (400 SESSIONS_INVALID). Every live registration of each named
 *  session that the caller wrote is released, and the answer counts the distinct names asked and
 *  the caller's live registrations of them that stand released after the call. */
export async function releasePodSessions(
  config: ExchangeConfig,
  exchange: ExchangeState,
  request: Request
): Promise<Response> {
  const registrar = registrarOf(config, request);
  if (registrar instanceof Response) return registrar;
  const body = await strictBody(request, ["sessions"]);
  if (
    body === undefined ||
    (body.sessions !== undefined && body.sessions !== null && !Array.isArray(body.sessions))
  ) {
    return brokerError(
      400,
      "INVALID_REQUEST",
      "the body is not POST /v1/oauth/exchange/pod-sessions/release's shape"
    );
  }
  const sent: unknown[] = Array.isArray(body.sessions) ? body.sessions : [];
  const nulled = sent.findIndex((entry) => entry === null);
  if (nulled >= 0) {
    return brokerError(
      400,
      "INVALID_REQUEST",
      `sessions[${nulled}] is null, and each session name is a string`
    );
  }
  if (sent.some((entry) => typeof entry !== "string")) {
    return brokerError(400, "INVALID_REQUEST", "each session name is a string");
  }
  if (sent.length === 0 || sent.length > maxReleasedSessions) {
    return brokerError(
      400,
      "SESSIONS_INVALID",
      `sessions holds ${sent.length} names; a release names 1 to ${maxReleasedSessions}, and a caller with more sends them in more than one call`
    );
  }
  const names = new Set(sent as string[]);
  const now = Date.now();
  let released = 0;
  for (const row of exchange.rows.values()) {
    if (row.registrar === registrar.subject && names.has(row.session) && row.expiresAt > now) {
      row.released = true;
      released++;
    }
  }
  console.log(
    `fake broker: released ${names.size} session names of ${registrar.subject}: ${released} registrations`
  );
  return Response.json({ sessions: names.size, released });
}

/** A pod's trade at `POST /v1/oauth/token`, or undefined for a trade that is no pod's: one whose
 *  subject is no Kubernetes ServiceAccount token, or any trade where no exchange is configured,
 *  which the caller answers as it always has. key is the public key of the trade's DPoP proof,
 *  which the caller has already required.
 *
 *  The subject token must carry the exchange audience and name an account the exchange lists, and
 *  a pod. An entry that fixes a session trades under that session alone. Any other trades under a
 *  name only while a live registration of the pod and the name stands that its registrar has not
 *  released, bound to no key or to the proof's: no registration is the invalid_grant whose
 *  description opens `pod_session_not_registered:`, which a later trade cures; a released one, or
 *  one bound to another key, is a final invalid_grant; and a name another entry fixes belongs to
 *  that entry's account. The token names the entry's project and person, and holds legion-status
 *  only for the session legion-daemon:<PROJECT> an entry fixes. */
export async function podTrade(
  config: ExchangeConfig | undefined,
  exchange: ExchangeState,
  form: URLSearchParams,
  key: JsonWebKey
): Promise<Response | undefined> {
  if (config === undefined || form.get("subject_token_type") !== subjectTokenTypeKubernetes) {
    return undefined;
  }
  const claims = accountClaims(form.get("subject_token") ?? "");
  if (claims === undefined) {
    return invalidGrant("The subject token does not verify.");
  }
  if (!claims.audiences.includes(config.exchangeAudience)) {
    return invalidGrant(
      `The subject token was not minted for ${config.exchangeAudience}, which is the audience this broker accepts from the cluster.`
    );
  }
  if (claims.expired) {
    return invalidGrant("The subject token has expired.");
  }
  const account = config.accounts.get(claims.subject);
  if (account === undefined) {
    return invalidGrant(`The account ${claims.subject} is not listed for the exchange.`);
  }
  const asked = form.get("session") ?? "";
  const session = account.session ?? asked;
  if (session === "") {
    return oauthError("invalid_request", "the trade names no session");
  }
  const owned = [...config.accounts].find(
    ([other, entry]) => other !== claims.subject && entry.session === session
  );
  if (
    (account.session !== undefined && asked !== "" && asked !== account.session) ||
    owned !== undefined
  ) {
    return invalidGrant(
      `The session name '${asked}' belongs to another identity: one the broker's configuration fixes it for. Ask under a name of your own.`
    );
  }
  const jkt = await jwkThumbprint(key);
  if (account.session === undefined) {
    if (claims.podUID === "") {
      return invalidGrant(`The token of ${claims.subject} is bound to no pod.`);
    }
    const row = exchange.rows.get(rowKey(claims.podUID, session));
    if (row === undefined || row.expiresAt <= Date.now()) {
      console.log(
        `fake broker: refused pod ${claims.podUID}'s trade under ${session}: no registration`
      );
      return oauthError(
        "invalid_grant",
        `${podSessionNotRegistered}: No registration says this pod may write under the session name '${session}'. A pod writes under a session name its deployment registered for it.`
      );
    }
    if (row.released) {
      console.log(
        `fake broker: refused pod ${claims.podUID}'s trade under ${session}: released by ${row.registrar}`
      );
      return invalidGrant(
        `Refused: this pod's registration for session '${session}' was released; a pod trades only under a registration its registrar has not released.`
      );
    }
    if (row.thumbprint !== "" && row.thumbprint !== jkt) {
      console.log(
        `fake broker: refused pod ${claims.podUID}'s trade under ${session}: proved with ${jkt}, bound to ${row.thumbprint}`
      );
      return invalidGrant(
        `Refused: this pod's registration for session '${session}' is bound to another key; a role trades only for its own session.`
      );
    }
  }
  const daemon =
    account.session !== undefined && session === legionDaemonSessionPrefix + account.project;
  console.log(
    `fake broker: traded pod ${claims.podUID || "(none)"} of ${claims.subject} for a token of session ${session}, project ${account.project}${daemon ? ", legion-status" : ""}`
  );
  return Response.json({
    access_token: fakeBrokerToken({
      active: true,
      client_id: exchangeClientID,
      exp: Math.floor(Date.now() / 1000) + tokenSeconds,
      jkt,
      person: account.person,
      project_scope: "named",
      projects: [account.project],
      session,
      valid_for: 8,
      ...(daemon ? { scope: legionStatusScope } : {}),
    }),
    token_type: "DPoP",
    expires_in: tokenSeconds,
    issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
  });
}
