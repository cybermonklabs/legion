import { accountClaims, brokerError, strictBody } from "./fake-broker-exchange";
import { jwkThumbprint } from "./fake-broker-token";

const requestTyp = "agent-secrets-request+jwt";
const proofTyp = "agent-secrets-proof+jwt";

const skewSeconds = 60;
const requestLifetimeSeconds = 600;
const maxTokenLifetimeSeconds = 3600;
const leaseSeconds = 900;
const maxCarriedSessionIDs = 4096;
const maxCarriedSessionIDBytes = 255;
const claimPattern = /^[a-z][a-z0-9-]{0,127}$/;
export const uuidShape = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;
const serviceShape = /^[a-z0-9-]{1,64}$/;
const accountShape =
  /^system:serviceaccount:[a-z0-9]([-a-z0-9]*[a-z0-9])?:[a-z0-9]([-.a-z0-9]*[a-z0-9])?$/;

export interface LauncherConfig {
  readonly podAudience: string;
  readonly serviceLogins: ReadonlyMap<string, string>;
  readonly services: ReadonlyMap<string, string>;
  readonly enrollers: ReadonlyMap<string, readonly string[]>;
}

function serviceAccounts(name: string, value: string | undefined): Map<string, string> {
  const byAccount = new Map<string, string>();
  for (const entry of (value ?? "").split(/\s+/).filter((word) => word !== "")) {
    const cut = entry.indexOf("=");
    const service = entry.slice(0, cut);
    const account = entry.slice(cut + 1);
    if (cut < 0 || !serviceShape.test(service) || !accountShape.test(account)) {
      throw new Error(
        `${name} entry ${entry} is not service=system:serviceaccount:<namespace>:<name>`
      );
    }
    if (account.endsWith(":default")) {
      throw new Error(
        `${name} entry ${entry} names a namespace's default account, which every pod of the namespace that names no account runs as; the real broker refuses it`
      );
    }
    if (byAccount.has(account)) throw new Error(`${name} names ${account} twice`);
    byAccount.set(account, service);
  }
  return byAccount;
}

export function readLauncherConfig(env: Record<string, string | undefined>): LauncherConfig {
  const serviceLogins = serviceAccounts(
    "FAKE_BROKER_SERVICE_LOGINS",
    env.FAKE_BROKER_SERVICE_LOGINS
  );
  const services = serviceAccounts("FAKE_BROKER_SERVICES", env.FAKE_BROKER_SERVICES);
  const loginServices = new Set(serviceLogins.values());
  const podServices = new Set(services.values());
  const enrollers = new Map<string, string[]>();
  for (const entry of (env.FAKE_BROKER_SERVICE_ENROLLERS ?? "")
    .split(/\s+/)
    .filter((word) => word !== "")) {
    const [enroller, pod, ...rest] = entry.split("=");
    if (
      enroller === undefined ||
      pod === undefined ||
      rest.length > 0 ||
      !serviceShape.test(enroller) ||
      !serviceShape.test(pod)
    ) {
      throw new Error(`FAKE_BROKER_SERVICE_ENROLLERS entry ${entry} is not enroller=pod-service`);
    }
    if (!loginServices.has(enroller)) {
      throw new Error(
        `FAKE_BROKER_SERVICE_ENROLLERS names ${enroller}, which no FAKE_BROKER_SERVICE_LOGINS entry logs in as`
      );
    }
    if (!podServices.has(pod)) {
      throw new Error(
        `FAKE_BROKER_SERVICE_ENROLLERS names ${pod}, which no FAKE_BROKER_SERVICES entry binds an account to`
      );
    }
    const launched = enrollers.get(enroller) ?? [];
    if (!launched.includes(pod)) launched.push(pod);
    enrollers.set(enroller, launched);
  }
  return {
    podAudience: (env.FAKE_BROKER_POD_AUDIENCE ?? "").trim(),
    serviceLogins,
    services,
    enrollers,
  };
}

interface LauncherCredential {
  readonly id: string;
  readonly account: string;
  readonly service: string;
  jkt: string;
  expiresMs: number;
}

interface Enrollment {
  readonly id: string;
  readonly kind: "pod" | "session";
  readonly runtimeID: string;
  readonly slot: string;
  readonly thumbprint: string;
  readonly sessionID: string | null;
  readonly claim: string;
  readonly credentialID: string;
  leaseMs: number;
  revoked: boolean;
}

export interface LauncherState {
  readonly credentials: Map<string, LauncherCredential>;
  readonly byAccount: Map<string, string>;
  readonly enrollments: Map<string, Enrollment>;
  readonly jtis: Map<string, number>;
}

export function emptyLauncherState(): LauncherState {
  return { credentials: new Map(), byAccount: new Map(), enrollments: new Map(), jtis: new Map() };
}

interface Signed {
  readonly header: Record<string, unknown>;
  readonly claims: Record<string, unknown>;
  readonly jwk: JsonWebKey;
  readonly jkt: string;
}

function decodeJSON(part: string): Record<string, unknown> | undefined {
  try {
    const value: unknown = JSON.parse(Buffer.from(part, "base64url").toString("utf8"));
    return typeof value === "object" && value !== null && !Array.isArray(value)
      ? (value as Record<string, unknown>)
      : undefined;
  } catch {
    return undefined;
  }
}

async function verified(compact: string, typ: string): Promise<Signed | undefined> {
  const parts = compact.split(".");
  if (parts.length !== 3) return undefined;
  const [head, body, signature] = parts as [string, string, string];
  const header = decodeJSON(head);
  const claims = decodeJSON(body);
  if (header === undefined || claims === undefined || header.alg !== "ES256" || header.typ !== typ)
    return undefined;
  const embedded = header.jwk as Record<string, unknown> | undefined;
  if (
    typeof embedded !== "object" ||
    embedded === null ||
    embedded.kty !== "EC" ||
    embedded.crv !== "P-256" ||
    typeof embedded.x !== "string" ||
    typeof embedded.y !== "string"
  ) {
    return undefined;
  }
  const jwk: JsonWebKey = { kty: "EC", crv: "P-256", x: embedded.x, y: embedded.y };
  try {
    const key = await crypto.subtle.importKey(
      "jwk",
      jwk,
      { name: "ECDSA", namedCurve: "P-256" },
      false,
      ["verify"]
    );
    const good = await crypto.subtle.verify(
      { name: "ECDSA", hash: "SHA-256" },
      key,
      Buffer.from(signature, "base64url"),
      new TextEncoder().encode(`${head}.${body}`)
    );
    if (!good) return undefined;
  } catch {
    return undefined;
  }
  return { header, claims, jwk, jkt: await jwkThumbprint(jwk) };
}

function freshJTI(state: LauncherState, jti: unknown, expiresMs: number): boolean {
  const now = Date.now();
  for (const [seen, until] of state.jtis) if (until <= now) state.jtis.delete(seen);
  if (typeof jti !== "string" || jti === "" || state.jtis.has(jti)) return false;
  state.jtis.set(jti, expiresMs);
  return true;
}

function nearNow(iat: unknown): boolean {
  return typeof iat === "number" && Math.abs(Date.now() / 1000 - iat) <= skewSeconds;
}

export async function tokenLogin(
  config: LauncherConfig,
  state: LauncherState,
  request: Request
): Promise<Response> {
  const body = await strictBody(request, ["token", "request"]);
  if (body === undefined || typeof body.token !== "string" || typeof body.request !== "string") {
    return brokerError(
      400,
      "INVALID_REQUEST",
      "the body is not POST /v1/launcher-credentials/token's shape"
    );
  }
  if (config.podAudience === "") {
    return brokerError(404, "TOKEN_LOGIN_OFF", "this broker trusts no Kubernetes token issuer");
  }
  const account = accountClaims(body.token);
  if (account === undefined || !account.audiences.includes(config.podAudience)) {
    return brokerError(401, "TOKEN_INVALID", "the ServiceAccount token does not verify");
  }
  if (account.expired)
    return brokerError(401, "TOKEN_EXPIRED", "the ServiceAccount token has expired");
  if (
    account.issuedAt === undefined ||
    account.expiresAt === undefined ||
    account.expiresAt - account.issuedAt > maxTokenLifetimeSeconds + skewSeconds
  ) {
    return brokerError(
      401,
      "TOKEN_TOO_LONG_LIVED",
      "the ServiceAccount token lives longer than an hour from its issue"
    );
  }
  const origin = new URL(request.url).origin;
  const object = await verified(body.request, requestTyp);
  const details = object?.claims.authorization_details;
  const detail =
    Array.isArray(details) && details.length === 1
      ? (details[0] as Record<string, unknown>)
      : undefined;
  if (
    object === undefined ||
    object.claims.aud !== origin ||
    object.claims.iss !== object.jkt ||
    !nearNow(object.claims.iat) ||
    typeof object.claims.exp !== "number" ||
    object.claims.exp <= Date.now() / 1000 ||
    object.claims.exp - (object.claims.iat as number) > requestLifetimeSeconds ||
    detail?.type !== "launcher_credential" ||
    typeof detail.service !== "string" ||
    !freshJTI(state, object.claims.jti, object.claims.exp * 1000)
  ) {
    return brokerError(
      400,
      "REQUEST_INVALID",
      "the request object does not verify, or repeats a jti"
    );
  }
  const service = config.serviceLogins.get(account.subject);
  if (service === undefined || service !== detail.service) {
    return brokerError(
      403,
      "ACCOUNT_NOT_LISTED",
      `${account.subject} is not in BROKER_SERVICE_LOGINS for the service ${detail.service}`
    );
  }
  const now = Date.now();
  for (const held of state.credentials.values()) {
    if (held.account !== account.subject && held.jkt === object.jkt && held.expiresMs > now) {
      return brokerError(
        409,
        "KEY_HOLDS_LIVE_CREDENTIAL",
        "another live launcher credential holds this key"
      );
    }
  }
  const id = state.byAccount.get(account.subject) ?? crypto.randomUUID();
  const expiresMs = Math.min(account.expiresAt * 1000, now + maxTokenLifetimeSeconds * 1000);
  const credential = state.credentials.get(id) ?? {
    id,
    account: account.subject,
    service,
    jkt: object.jkt,
    expiresMs,
  };
  credential.jkt = object.jkt;
  credential.expiresMs = expiresMs;
  state.credentials.set(id, credential);
  state.byAccount.set(account.subject, id);
  console.log(`fake broker: launcher credential ${id} for ${account.subject} as ${service}`);
  return Response.json({ credential_id: id, expires_at: new Date(expiresMs).toISOString() });
}

async function launcherOf(
  state: LauncherState,
  request: Request
): Promise<LauncherCredential | Response> {
  const url = new URL(request.url);
  const proof = await verified(request.headers.get("Proof") ?? "", proofTyp);
  const refused = brokerError(401, "LAUNCHER_INVALID", "the launcher credential is not valid");
  if (
    proof === undefined ||
    proof.claims.htm !== request.method ||
    proof.claims.htu !== url.origin + url.pathname ||
    !nearNow(proof.claims.iat)
  ) {
    return refused;
  }
  if (typeof proof.claims.lid !== "string" || proof.claims.lid === "") {
    return brokerError(
      401,
      "LAUNCHER_INVALID",
      "this route needs a launcher proof, not a session proof"
    );
  }
  const credential = state.credentials.get(proof.claims.lid);
  if (
    credential === undefined ||
    credential.jkt !== proof.jkt ||
    credential.expiresMs <= Date.now() ||
    !freshJTI(state, proof.claims.jti, Date.now() + 2 * skewSeconds * 1000)
  ) {
    return refused;
  }
  return credential;
}

function live(enrollment: Enrollment): boolean {
  return !enrollment.revoked && enrollment.leaseMs > Date.now();
}

export async function createEnrollment(
  config: LauncherConfig,
  state: LauncherState,
  request: Request
): Promise<Response> {
  const credential = await launcherOf(state, request);
  if (credential instanceof Response) return credential;
  const body = await strictBody(request, [
    "kind",
    "runtime_id",
    "slot",
    "operator",
    "thumbprint",
    "session_id",
    "pod_token",
    "projects",
    "claim",
  ]);
  if (
    body === undefined ||
    typeof body.kind !== "string" ||
    typeof body.runtime_id !== "string" ||
    typeof body.thumbprint !== "string" ||
    (body.slot !== undefined && typeof body.slot !== "string") ||
    (body.claim !== undefined && typeof body.claim !== "string") ||
    (body.session_id !== undefined &&
      body.session_id !== null &&
      typeof body.session_id !== "string") ||
    (body.pod_token !== undefined && body.pod_token !== null && typeof body.pod_token !== "string")
  ) {
    return brokerError(400, "INVALID_ENROLLMENT", "the body is not POST /v1/enrollments's shape");
  }
  if (body.kind !== "session" && body.kind !== "pod") {
    return brokerError(400, "INVALID_KIND", 'kind must be "session" or "pod"');
  }
  const kind = body.kind;
  const slot = (body.slot as string | undefined) ?? "";
  const claim = (body.claim as string | undefined) ?? "";
  if (slot !== "" && kind !== "pod") {
    return brokerError(400, "INVALID_SLOT", "a slot is only for a pod");
  }
  if (claim !== "" && (kind !== "pod" || !claimPattern.test(claim))) {
    return brokerError(
      400,
      "INVALID_CLAIM",
      "a claim is only for a pod a launcher enrols and must match ^[a-z][a-z0-9-]{0,127}$"
    );
  }
  if (body.operator !== undefined && body.operator !== null) {
    return brokerError(
      403,
      "OPERATOR_MISMATCH",
      "this launcher credential enrols a different operator"
    );
  }
  let ownPodLogin = false;
  if (kind === "pod") {
    const pod = accountClaims((body.pod_token as string | null | undefined) ?? "");
    if (pod?.audiences.includes(config.podAudience) && pod.expired) {
      return brokerError(
        403,
        "POD_TOKEN_EXPIRED",
        `the pod's projected token expired at ${new Date((pod.expiresAt ?? 0) * 1000).toISOString()}`
      );
    }
    if (
      pod === undefined ||
      !pod.audiences.includes(config.podAudience) ||
      pod.podUID === "" ||
      pod.podUID !== body.runtime_id
    ) {
      return brokerError(
        403,
        "POD_IDENTITY_MISMATCH",
        "the projected token does not identify this pod"
      );
    }
    const podService = config.services.get(pod.subject);
    const launched = config.enrollers.get(credential.service) ?? [];
    if (
      pod.subject !== credential.account &&
      (podService === undefined ||
        (podService !== credential.service && !launched.includes(podService)))
    ) {
      return brokerError(
        403,
        "POD_NOT_LAUNCHED",
        `this machine login does not launch the pods of ${pod.subject}`
      );
    }
    ownPodLogin = pod.subject === credential.account;
  }
  const sessionID = (body.session_id as string | null | undefined) ?? null;
  for (const held of state.enrollments.values()) {
    if (
      held.credentialID === credential.id &&
      held.runtimeID === body.runtime_id &&
      held.slot === slot &&
      live(held)
    ) {
      if (held.thumbprint === body.thumbprint) {
        return Response.json({
          enrollment_id: held.id,
          lease_expires_at: new Date(held.leaseMs).toISOString(),
          slot: slot === "" ? null : slot,
        });
      }
      if (held.kind !== "pod" || !ownPodLogin) {
        return brokerError(409, "ALREADY_ENROLLED", "this runtime is already enrolled and live");
      }
      held.revoked = true;
      break;
    }
  }
  const enrollment: Enrollment = {
    id: crypto.randomUUID(),
    kind,
    runtimeID: body.runtime_id,
    slot,
    thumbprint: body.thumbprint,
    sessionID,
    claim,
    credentialID: credential.id,
    leaseMs: Date.now() + leaseSeconds * 1000,
    revoked: false,
  };
  state.enrollments.set(enrollment.id, enrollment);
  console.log(
    `fake broker: enrolled ${kind} ${enrollment.runtimeID} as ${enrollment.id} under ${credential.account}`
  );
  return Response.json(
    {
      enrollment_id: enrollment.id,
      lease_expires_at: new Date(enrollment.leaseMs).toISOString(),
      slot: slot === "" ? null : slot,
    },
    { status: 201 }
  );
}

export async function deleteEnrollment(
  state: LauncherState,
  request: Request,
  id: string
): Promise<Response> {
  const credential = await launcherOf(state, request);
  if (credential instanceof Response) return credential;
  if (!uuidShape.test(id))
    return brokerError(400, "ENROLLMENT_ID_INPUT", "the enrollment id is not a uuid");
  const enrollment = state.enrollments.get(id);
  if (enrollment !== undefined && enrollment.credentialID !== credential.id) {
    return brokerError(
      403,
      "NOT_ENROLLING_CREDENTIAL",
      "only the launcher credential that made an enrollment revokes it"
    );
  }
  if (enrollment !== undefined) enrollment.revoked = true;
  return new Response(null, { status: 204 });
}

export async function carriedEnrollments(
  state: LauncherState,
  request: Request
): Promise<Response> {
  const credential = await launcherOf(state, request);
  if (credential instanceof Response) return credential;
  const body = await strictBody(request, ["session_ids"]);
  const ids = body?.session_ids;
  if (
    !Array.isArray(ids) ||
    ids.length === 0 ||
    ids.length > maxCarriedSessionIDs ||
    ids.some(
      (id) =>
        typeof id !== "string" ||
        id === "" ||
        new TextEncoder().encode(id).length > maxCarriedSessionIDBytes
    )
  ) {
    return brokerError(
      400,
      "INVALID_SESSION_IDS",
      "session_ids names 1 to 4096 ids of 1 to 255 bytes each"
    );
  }
  const asked = new Set(ids as string[]);
  const carried = [...state.enrollments.values()]
    .filter(
      (row) =>
        row.credentialID === credential.id &&
        row.sessionID !== null &&
        asked.has(row.sessionID) &&
        live(row)
    )
    .sort(
      (a, b) => (a.sessionID ?? "").localeCompare(b.sessionID ?? "") || a.id.localeCompare(b.id)
    )
    .map((row) => ({
      session_id: row.sessionID,
      enrollment_id: row.id,
      state: "live",
      ends_at: new Date(row.leaseMs).toISOString(),
    }));
  return Response.json({ carried });
}

async function sessionOf(state: LauncherState, request: Request): Promise<Enrollment | Response> {
  const url = new URL(request.url);
  const proof = await verified(request.headers.get("Proof") ?? "", proofTyp);
  if (
    proof === undefined ||
    proof.claims.htm !== request.method ||
    proof.claims.htu !== url.origin + url.pathname ||
    !nearNow(proof.claims.iat) ||
    !freshJTI(state, proof.claims.jti, Date.now() + 2 * skewSeconds * 1000)
  ) {
    return brokerError(401, "PROOF_INVALID", "proof invalid");
  }
  if (typeof proof.claims.eid !== "string" || proof.claims.eid === "") {
    return brokerError(
      401,
      "PROOF_INVALID",
      "this route needs a session proof, not a launcher proof"
    );
  }
  const enrollment = state.enrollments.get(proof.claims.eid);
  if (enrollment === undefined || enrollment.thumbprint !== proof.jkt || !live(enrollment)) {
    return brokerError(401, "PROOF_INVALID", "proof invalid: not live");
  }
  return enrollment;
}

export async function renewEnrollment(
  config: LauncherConfig,
  state: LauncherState,
  request: Request,
  id: string
): Promise<Response> {
  const enrollment = await sessionOf(state, request);
  if (enrollment instanceof Response) return enrollment;
  if (enrollment.id !== id)
    return brokerError(401, "PROOF_INVALID", "the proof names another enrollment");
  const text = await request.text();
  if (text.trim() !== "") {
    let body: unknown;
    try {
      body = JSON.parse(text);
    } catch {
      return brokerError(
        400,
        "INVALID_REQUEST",
        "the body is not POST /v1/enrollments/{id}/renew's shape"
      );
    }
    const token = (body as Record<string, unknown>).pod_token;
    if (typeof token === "string") {
      const pod = accountClaims(token);
      if (pod?.audiences.includes(config.podAudience) && pod.expired) {
        return brokerError(403, "POD_TOKEN_EXPIRED", "the pod's projected token has expired");
      }
      if (
        pod === undefined ||
        !pod.audiences.includes(config.podAudience) ||
        pod.podUID !== enrollment.runtimeID
      ) {
        return brokerError(
          403,
          "POD_IDENTITY_MISMATCH",
          "the projected token does not identify this pod"
        );
      }
    }
  }
  enrollment.leaseMs = Date.now() + leaseSeconds * 1000;
  return Response.json({ lease_expires_at: new Date(enrollment.leaseMs).toISOString() });
}

export async function readSelf(state: LauncherState, request: Request): Promise<Response> {
  const enrollment = await sessionOf(state, request);
  if (enrollment instanceof Response) return enrollment;
  return Response.json({
    enrollment_id: enrollment.id,
    grants: [],
    kind: enrollment.kind,
    lease_expires_at: new Date(enrollment.leaseMs).toISOString(),
    operator: null,
    slot: enrollment.slot === "" ? null : enrollment.slot,
    projects: [],
  });
}
