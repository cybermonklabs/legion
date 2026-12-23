/** The secrets broker's pane-session routes and a tmux pane's token exchange, as e2e/fake-broker.ts
 *  serves them for a Legion daemon under the tmux runtime and dispatch_token_broker
 *  (packages/daemon/internal/cipher/pane.go and internal/runtime/tmux/paneidentity.go there), which
 *  gives each Oh My Pi pane a Dispatch session of its own:
 *
 *  - `POST /v1/oauth/exchange/pane-sessions`: the daemon's registration, before a pane opens, that
 *    the pane proving one key may trade under its role's session, under the box's machine subject
 *    token as the bearer and that token's type in X-Subject-Token-Type
 *    (packages/envoy/internal/cipher/api/handlers_pane_sessions.go, registerPaneSession);
 *  - `POST /v1/oauth/exchange/pane-sessions/release`: the daemon's release of that registration as
 *    the pane ends (releasePaneSession there);
 *  - `POST /v1/oauth/token` with the pane-session subject token type: the pane's RFC 8693 trade,
 *    whose subject_token is the machine the registration answered and no token, admitted only under
 *    a live registration of that machine and session, not released, bound to the key the trade's
 *    DPoP proof carries (packages/envoy/internal/cipher/oauth/pane_sessions.go, paneDecision).
 *
 *  The routes are served with no configuration. The real broker verifies the bearer as its exchange
 *  verifies a subject token, and registers only for a machine BROKER_PANE_REGISTRARS lists whose
 *  exchange entry names a person. The fake verifies no caller, as the rest of it verifies none: any
 *  bearer registers, and the machine it is answered is one the fake derives from the bearer, which
 *  never holds the bearer's text (registrarOf), so a bearer that changes is another machine. Past
 *  the caller it keeps the broker's order of refusals, its codes, the generation rule, a name's
 *  binding for good to the machine that registered it first, and the retention of 24 hours. A body
 *  outside a route's shape is 400 INVALID_REQUEST in the words the broker's readJSON refuses any
 *  malformed body in. An admitted trade is answered by e2e/fake-broker.ts's tradeAnswer, as any
 *  session but a Legion daemon's is: a pane's trade of a legion-daemon: name is refused here, so
 *  no pane's token holds legion-status. */

import { createHash } from "node:crypto";

import { brokerError, legionDaemonSessionPrefix, strictBody } from "./fake-broker-exchange";
import { jwkThumbprint } from "./fake-broker-token";

/** The subject token type of a pane's trade (oauthwire's SubjectTokenTypePaneSession), which the
 *  pane's broker client sends (cipher-client's SUBJECT_TOKEN_TYPE_PANE). */
export const subjectTokenTypePaneSession = "urn:envoy:params:oauth:token-type:pane-session";

/** The header that names the type of the machine subject token a pane route's bearer is. */
const subjectTokenTypeHeader = "X-Subject-Token-Type";

/** What opens a person's pod's session name (oauthwire's PersonPodSessionPrefix), which no
 *  registration names. */
const personPodSessionPrefix = "pod/";

/** How long a registration is honoured after its last write (oauthstore.PodSessionRetention). */
const paneSessionRetentionMs = 24 * 60 * 60 * 1000;

/** An RFC 7638 SHA-256 thumbprint as a registrar sends it (the broker's thumbprintShape). */
const thumbprintShape = /^[A-Za-z0-9_-]{43}$/;

/** The rule a session name is held to (exchange.SessionRule), in the broker's words. */
const sessionRule =
  "a session name is printable, carries no whitespace, '*' or '>', and is at most 200 bytes";

/** The one sentence of every invalid_grant a pane's trade gets, so a caller cannot tell an
 *  unregistered session, a released one and another key apart (paneDecision's hint). */
const paneTradeRefused =
  "No live pane session registration admits this trade's session for this machine and the key this trade proved: a pane trades only under the session its box's daemon registered for its key.";

/** One registration as the broker's oauth_pane_sessions row holds it. */
interface PaneSessionRow {
  readonly thumbprint: string;
  readonly generation: number;
  readonly expiresAt: number;
  released: boolean;
}

/** The registrations the fake holds, by machine and session, and the machine each session name is
 *  bound to for good (pane_session_registrars). */
export interface PaneState {
  readonly rows: Map<string, PaneSessionRow>;
  readonly holders: Map<string, string>;
}

export function emptyPaneState(): PaneState {
  return { rows: new Map(), holders: new Map() };
}

function rowKey(machine: string, session: string): string {
  return `${machine}\u0000${session}`;
}

/** Whether session has the shape of a name a trade could carry, which a registration's body is
 *  held to (the broker's paneSessionNamed, exchange.SessionRule): 1 to 200 bytes of printable
 *  characters with no white space, '*' or '>', and not a person's pod's prefix with no pod after
 *  it. A person's pod's name and a Legion daemon's have that shape too: the registration refuses
 *  them after the body (reservedSession). */
function sessionShaped(session: string): boolean {
  return (
    session !== personPodSessionPrefix &&
    new TextEncoder().encode(session).length <= 200 &&
    /^[\p{L}\p{M}\p{N}\p{P}\p{S}]+$/u.test(session) &&
    !/[*>]/.test(session)
  );
}

/** Whether session is another caller's own, which no pane registers or trades under: a person's
 *  pod's or a Legion daemon's (exchange.PersonPodNamed and DaemonNamed). The fake holds no
 *  exchange entry, so no session a machine's own entry fixes is among them. */
function reservedSession(session: string): boolean {
  return (
    session.startsWith(personPodSessionPrefix) || session.startsWith(legionDaemonSessionPrefix)
  );
}

/** A body outside a route's shape, refused 400 INVALID_REQUEST as the broker's readJSON refuses
 *  any malformed body, why after its words. */
function invalidBody(why: string): Response {
  return brokerError(400, "INVALID_REQUEST", `body must be one valid JSON object: ${why}`);
}

/** The machine a pane route's caller is, or the refusal of it (paneMachine): a bearer and a token
 *  type, unverified. The machine is `account:fake-machine-` and the first 16 hex digits of the
 *  bearer's SHA-256, so the same bearer is always the same machine and the answer, which a pane
 *  is told and sends back as its subject, never holds the bearer. */
function registrarOf(request: Request): string | Response {
  const header = request.headers.get("Authorization") ?? "";
  const token = header.startsWith("Bearer ") ? header.slice("Bearer ".length) : "";
  if (token === "" || (request.headers.get(subjectTokenTypeHeader) ?? "") === "") {
    return brokerError(
      401,
      "MACHINE_TOKEN_INVALID",
      `the machine subject token does not verify as the token exchange verifies the subject token of the type ${subjectTokenTypeHeader} names`
    );
  }
  return `account:fake-machine-${createHash("sha256").update(token).digest("hex").slice(0, 16)}`;
}

/** `POST /v1/oauth/exchange/pane-sessions` (registerPaneSession): exactly
 *  `{"session", "thumbprint", "generation"}`, refusing in the broker's order: the caller (401
 *  MACHINE_TOKEN_INVALID); the body, 400 INVALID_REQUEST for any body outside the route's shape:
 *  an unknown member, a member of another type, no session or one no trade could carry
 *  (sessionShaped), no thumbprint or one that is not 43 base64url characters, or a negative
 *  generation; the session, 400 SESSION_INVALID for another caller's own (reservedSession); and
 *  the name's binding (409 SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR). An absent or null generation
 *  is 0. A write of a lower generation than the live, unreleased row's changes nothing; every
 *  other sets the row whole and clears its release. The answer is the row as it stands after the
 *  write, beside the machine. */
export async function registerPaneSession(pane: PaneState, request: Request): Promise<Response> {
  const machine = registrarOf(request);
  if (machine instanceof Response) return machine;
  const body = await strictBody(request, ["session", "thumbprint", "generation"]);
  // A member that is absent or null decodes as encoding/json reads it into the broker's body: a
  // missing session or thumbprint, and generation 0.
  if (
    body === undefined ||
    !(body.session == null || typeof body.session === "string") ||
    !(body.thumbprint == null || typeof body.thumbprint === "string") ||
    !(body.generation == null || Number.isSafeInteger(body.generation))
  ) {
    return invalidBody("the body is not POST /v1/oauth/exchange/pane-sessions's shape");
  }
  const session = (body.session as string | null | undefined) ?? "";
  const thumbprint = (body.thumbprint as string | null | undefined) ?? "";
  const generation = (body.generation as number | null | undefined) ?? 0;
  if (!sessionShaped(session)) {
    return invalidBody(`session is required, and ${sessionRule}`);
  }
  if (!thumbprintShape.test(thumbprint)) {
    return invalidBody(
      "thumbprint is required, and is a key's RFC 7638 SHA-256 thumbprint: 43 base64url characters, unpadded"
    );
  }
  if (generation < 0) {
    return invalidBody(`generation is 0 or more, not ${generation}`);
  }
  if (reservedSession(session)) {
    const opens = session.startsWith(personPodSessionPrefix)
      ? `${personPodSessionPrefix}, which the broker gives a person's pod alone, named for that pod's UID, so no caller states one for itself`
      : `${legionDaemonSessionPrefix}, which only a Legion daemon's own entry fixes, so no request names one for itself`;
    return brokerError(
      400,
      "SESSION_INVALID",
      `exchange: the request names an unusable session: the registration of ${machine} names a session that opens ${opens}`
    );
  }
  const holder = pane.holders.get(session);
  if (holder !== undefined && holder !== machine) {
    console.log(
      `fake broker: refused ${machine}'s registration of the pane session ${session}: ${holder} holds the name`
    );
    return brokerError(
      409,
      "SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR",
      `the session name ${session} is bound to another registrar, ${holder}, which registered it first and holds it for good`
    );
  }
  pane.holders.set(session, machine);
  const key = rowKey(machine, session);
  const now = Date.now();
  const existing = pane.rows.get(key);
  const live = existing !== undefined && existing.expiresAt > now && !existing.released;
  let row: PaneSessionRow;
  if (live && generation < existing.generation) {
    row = existing;
    console.log(
      `fake broker: did not write ${machine}'s registration of the pane session ${session}: it holds generation ${existing.generation}, above ${generation}`
    );
  } else {
    row = {
      thumbprint,
      generation,
      expiresAt: Math.max(existing?.expiresAt ?? 0, now + paneSessionRetentionMs),
      released: false,
    };
    pane.rows.set(key, row);
    console.log(
      `fake broker: registered a pane of ${machine} for session ${session}, thumbprint ${thumbprint}, generation ${generation}${live && existing.thumbprint !== thumbprint ? `, replacing thumbprint ${existing.thumbprint}` : ""}`
    );
  }
  return Response.json({
    machine,
    session,
    thumbprint: row.thumbprint,
    generation: row.generation,
    expires_at: new Date(row.expiresAt).toISOString(),
  });
}

/** `POST /v1/oauth/exchange/pane-sessions/release` (releasePaneSession): exactly
 *  `{"session", "generation"}`, a generation of 0 or more, 0 when absent or null, and 400
 *  INVALID_REQUEST for any body outside that shape. Any string is a name: one no registration
 *  could take matches nothing. The caller's live registration of the name is released when its
 *  generation is at most the one named, and the answer counts it, 1, whether this call or an
 *  earlier one released it; a registration of a higher generation stays live and counts 0.
 *  Nothing is deleted, no expiry moves, and the name stays bound to the caller. */
export async function releasePaneSession(pane: PaneState, request: Request): Promise<Response> {
  const machine = registrarOf(request);
  if (machine instanceof Response) return machine;
  const body = await strictBody(request, ["session", "generation"]);
  if (
    body === undefined ||
    !(body.session == null || typeof body.session === "string") ||
    !(body.generation == null || Number.isSafeInteger(body.generation))
  ) {
    return invalidBody("the body is not POST /v1/oauth/exchange/pane-sessions/release's shape");
  }
  const session = (body.session as string | null | undefined) ?? "";
  const generation = (body.generation as number | null | undefined) ?? 0;
  if (generation < 0) {
    return invalidBody(`generation is 0 or more, not ${generation}`);
  }
  const row = pane.rows.get(rowKey(machine, session));
  let released = 0;
  if (row !== undefined && row.generation <= generation && row.expiresAt > Date.now()) {
    row.released = true;
    released = 1;
  }
  console.log(
    `fake broker: released ${machine}'s registration of the pane session ${session} at generation ${generation}: ${released}`
  );
  return Response.json({ session, released });
}

/** The refusal of a pane's trade at `POST /v1/oauth/token`, or undefined for a pane's trade the
 *  registrations admit and for a trade that is no pane's, which the caller answers as it answers
 *  any other. key is the public key of the trade's DPoP proof, which the caller has already
 *  required. A trade naming no machine, a session no registration could name (a person's pod's
 *  and a Legion daemon's among them), a session the machine holds no live, unreleased
 *  registration of, or one bound to another key, is invalid_grant, in one sentence for all of
 *  them. Nothing else is refused here: the broker narrows a trade that asks for read as it
 *  narrows every other trade, and handles an actor token beside a pane's trade as beside a pod's,
 *  and the fake, which narrows no trade and reads no actor token (podTrade neither), answers such
 *  an admitted trade as any other. */
export async function paneTradeRefusal(
  pane: PaneState,
  form: URLSearchParams,
  key: JsonWebKey
): Promise<Response | undefined> {
  if (form.get("subject_token_type") !== subjectTokenTypePaneSession) return undefined;
  const machine = form.get("subject_token") ?? "";
  const session = form.get("session") ?? "";
  const row =
    machine !== "" && sessionShaped(session) && !reservedSession(session)
      ? pane.rows.get(rowKey(machine, session))
      : undefined;
  const jkt = await jwkThumbprint(key);
  if (row === undefined || row.released || row.expiresAt <= Date.now()) {
    console.log(`fake broker: refused a pane's trade under ${session}: no live registration`);
  } else if (row.thumbprint !== jkt) {
    console.log(
      `fake broker: refused a pane's trade under ${session}: proved with ${jkt}, bound to ${row.thumbprint}`
    );
  } else {
    return undefined;
  }
  return Response.json(
    { error: "invalid_grant", error_description: paneTradeRefused },
    { status: 400 }
  );
}
