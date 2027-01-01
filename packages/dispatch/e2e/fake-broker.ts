import { awaitsDecision, type DismissResponse } from "@legion/contracts";
import type {
  ApproverGrantResp,
  ApproverGrantsResponse,
  CredentialPendingResponse,
  CredentialPendingRow,
  DecisionResponse,
  LauncherCredentialResp,
  LauncherCredentialsResponse,
  PersonSignInResp,
  PersonSignInsResponse,
  RecordResponse,
  StateResponse,
} from "../web/src/api/types";
import {
  type ExchangeState,
  emptyExchangeState,
  exchangePerson,
  podTrade,
  readExchangeConfig,
  registerPodSession,
  releasePodSessions,
} from "./fake-broker-exchange";
import {
  carriedEnrollments,
  createEnrollment,
  deleteEnrollment,
  emptyLauncherState,
  type LauncherState,
  readLauncherConfig,
  readSelf,
  renewEnrollment,
  tokenLogin,
  uuidShape,
} from "./fake-broker-launcher";
import {
  emptyPaneState,
  type PaneState,
  paneTradeRefusal,
  registerPaneSession,
  releasePaneSession,
  subjectTokenTypePaneSession,
} from "./fake-broker-pane";
import { fakeBrokerAnswer, fakeBrokerToken, jwkThumbprint } from "./fake-broker-token";
import { harnessPorts } from "./harness-ports";

export type FakePendingRequest = CredentialPendingRow & { readonly approver: string };

export interface FakeMachineLogin {
  readonly code: string;
  record: RecordResponse;
  readonly signInId?: string;
}

export type FakeSignIn = PersonSignInResp & { readonly person: string };

export type FakeGrant = ApproverGrantResp & { readonly listedFor: string };

export type FakeLauncherCredential = LauncherCredentialResp & { readonly listedFor: string };

export interface FakeDecision {
  action: "approve" | "deny";
  browserHeader: string | null;
  recordId: string;
  scopes: string[] | null;
}

interface FakeBrokerState {
  decisions: FakeDecision[];
  deviceGrant: boolean;
  dismissals: DismissResponse[];
  grants: FakeGrant[];
  launcherCredentials: FakeLauncherCredential[];
  machineLogins: FakeMachineLogin[];
  pending: FakePendingRequest[];
  revokedLauncherCredentials: readonly string[];
  revokedSignIns: readonly string[];
  signIns: FakeSignIn[];
  exchange: ExchangeState;
  pane: PaneState;
  launcher: LauncherState;
}

function emptyState(): FakeBrokerState {
  return {
    decisions: [],
    deviceGrant: true,
    dismissals: [],
    grants: [],
    launcherCredentials: [],
    machineLogins: [],
    pending: [],
    revokedLauncherCredentials: [],
    revokedSignIns: [],
    signIns: [],
    exchange: emptyExchangeState(),
    pane: emptyPaneState(),
    launcher: emptyLauncherState(),
  };
}

let state = emptyState();

function normalizeCode(code: string): string {
  const bare = code.replaceAll(/[ -]/g, "").toUpperCase();
  return bare.length === 8 ? `${bare.slice(0, 4)}-${bare.slice(4)}` : bare;
}

function brokerError(status: number, code: string, error: string): Response {
  return Response.json({ code, error }, { status });
}

function rowState(row: FakePendingRequest): NonNullable<FakePendingRequest["state"]> {
  return awaitsDecision(row) ? "pending" : "expired";
}

const BROWSER_HEADER = "Dispatch-Approver-Browser";

function liveSignIns(): FakeSignIn[] {
  return state.signIns.filter((row) => !state.revokedSignIns.includes(row.signin_id));
}

function boxSignIn(login: FakeMachineLogin): FakeSignIn | undefined {
  return liveSignIns().find(
    (row) =>
      row.signin_id === login.signInId &&
      row.person === login.record.approver &&
      row.thumbprint === login.record.thumbprint
  );
}

function browserSignInRequired(): Response {
  return brokerError(403, "BROWSER_SIGN_IN_REQUIRED", "sign in to Dispatch in your browser");
}

function currentRecord(login: FakeMachineLogin): RecordResponse {
  const { record } = login;
  if (record.decided === null && Date.parse(record.expires_at) <= Date.now()) {
    return { ...record, state: "expired" };
  }
  if (record.state === "pending" && record.kind === "person_signin_approve" && !boxSignIn(login)) {
    return { ...record, state: "revoked" };
  }
  return record;
}

async function decide(recordID: string, approve: boolean, request: Request): Promise<Response> {
  const login = state.machineLogins.find((entry) => entry.record.record_id === recordID);
  if (login === undefined) {
    return brokerError(404, "NOT_FOUND", "no such credential request");
  }
  const body = (await request.json()) as { approver?: string; code?: string; scopes?: string[] };
  const browserHeader = request.headers.get(BROWSER_HEADER);
  state.decisions.push({
    action: approve ? "approve" : "deny",
    browserHeader,
    recordId: recordID,
    scopes: body.scopes ?? null,
  });
  const { record } = login;
  const boxApprove = record.kind === "person_signin_approve";
  if (boxApprove) {
    if (browserHeader !== "true") return browserSignInRequired();
    if (!body.code) return brokerError(400, "CODE_REQUIRED", "code is required");
    if (normalizeCode(body.code) !== normalizeCode(login.code)) {
      return brokerError(403, "CODE_MISMATCH", "the code does not match this request");
    }
  }
  if (record.approver !== "anyone" && record.approver !== body.approver) {
    return brokerError(403, "NOT_APPROVER", `${body.approver} may not decide this request`);
  }
  const current = currentRecord(login).state;
  if (boxApprove && current !== "pending") {
    return brokerError(409, "RECORD_TERMINAL", `this box-approve request is ${current}`);
  }
  if (current === "expired") {
    return brokerError(
      409,
      "RECORD_TERMINAL",
      "this machine login expired before its approver acted on it"
    );
  }
  if (boxApprove && approve) {
    if (body.scopes?.length !== 1 || body.scopes[0] !== "approve") {
      return brokerError(
        400,
        "SCOPES_REQUIRED",
        'a box-approve approval requires scopes: ["approve"]'
      );
    }
    const signIn = boxSignIn(login);
    state.signIns = state.signIns.map((row) => (row === signIn ? { ...row, approve: true } : row));
  }
  const credentialID = approve && !boxApprove ? `cred-${record.record_id}` : null;
  login.record = {
    ...record,
    decided: {
      at: new Date().toISOString(),
      credential_id: credentialID,
      event: approve ? "approved" : "denied",
    },
    state: approve ? "approved" : "denied",
  };
  const answer: DecisionResponse | StateResponse = approve
    ? { credential_id: credentialID, state: "approved" }
    : { state: "denied" };
  return Response.json(answer);
}

async function dismiss(recordID: string, request: Request): Promise<Response> {
  const { approver = "" } = (await request.json()) as { approver?: string };
  if (approver === "") {
    return brokerError(400, "APPROVER_REQUIRED", "approver is required");
  }
  const row = state.pending.find((entry) => entry.record_id === recordID);
  if (row === undefined) {
    return brokerError(404, "NOT_FOUND", "no such credential request");
  }
  if (row.approver !== "anyone" && row.approver !== approver) {
    return brokerError(
      403,
      "NOT_APPROVER",
      "only the record's approver, a member of the group that is its approver, or anyone signed in for a request whose approver is anyone, may dismiss it"
    );
  }
  if (rowState(row) === "pending") {
    return brokerError(409, "RECORD_PENDING", "request has not expired; it can still be decided");
  }
  const earlier = state.dismissals.find((dismissal) => dismissal.record_id === recordID);
  if (earlier !== undefined) {
    return Response.json(earlier);
  }
  const dismissal: DismissResponse = {
    dismissed_at: new Date().toISOString(),
    dismissed_by: approver,
    record_id: recordID,
  };
  state = { ...state, dismissals: [...state.dismissals, dismissal] };
  return Response.json(dismissal);
}

const fakeBrokerOperator = "fake-broker-operator@example.com";

const legionDaemonSessionPrefix = "legion-daemon:";

function proofKey(proof: string | null): JsonWebKey | undefined {
  const header = proof?.split(".")[0];
  if (header === undefined || header === "") return undefined;
  try {
    const decoded: unknown = JSON.parse(Buffer.from(header, "base64url").toString("utf8"));
    if (typeof decoded !== "object" || decoded === null || !("jwk" in decoded)) return undefined;
    const jwk = decoded.jwk;
    return typeof jwk === "object" && jwk !== null ? (jwk as JsonWebKey) : undefined;
  } catch {
    return undefined;
  }
}

const exchangeConfig = readExchangeConfig(process.env);
const launcherConfig = readLauncherConfig(process.env);

async function tradeAnswer(request: Request): Promise<Response> {
  const form = new URLSearchParams(await request.text());
  const key = proofKey(request.headers.get("DPoP"));
  if (key === undefined) {
    return Response.json(
      {
        error: "invalid_dpop_proof",
        error_description: "the trade carries no DPoP proof whose header holds a key",
      },
      { status: 400 }
    );
  }
  const paneRefused = await paneTradeRefusal(state.pane, form, key);
  if (paneRefused !== undefined) return paneRefused;
  const pod = await podTrade(exchangeConfig, state.exchange, form, key);
  if (pod !== undefined) return pod;
  const session = form.get("session") ?? "";
  if (session === "") {
    return Response.json(
      { error: "invalid_request", error_description: "the trade names no session" },
      { status: 400 }
    );
  }
  const expiresIn = 3600;
  const project = session.startsWith(legionDaemonSessionPrefix)
    ? session.slice(legionDaemonSessionPrefix.length)
    : "";
  const token = fakeBrokerToken({
    active: true,
    client_id: "dispatch-token-exchange",
    exp: Math.floor(Date.now() / 1000) + expiresIn,
    jkt: await jwkThumbprint(key),
    person: fakeBrokerOperator,
    project_scope: "named",
    session,
    valid_for: 8,
    ...(project === "" ? {} : { projects: [project], scope: "legion-status" }),
  });
  return Response.json({
    access_token: token,
    token_type: "DPoP",
    expires_in: expiresIn,
    issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
  });
}

const tlsCert = process.env.FAKE_BROKER_TLS_CERT ?? "";
const tlsKey = process.env.FAKE_BROKER_TLS_KEY ?? "";
if ((tlsCert === "") !== (tlsKey === "")) {
  throw new Error("FAKE_BROKER_TLS_CERT and FAKE_BROKER_TLS_KEY are set together or not at all");
}
const hostname = process.env.FAKE_BROKER_HOSTNAME || "127.0.0.1";
const server = Bun.serve({
  hostname,
  port: harnessPorts().fakeBroker.port,
  ...(tlsCert === "" ? {} : { tls: { cert: Bun.file(tlsCert), key: Bun.file(tlsKey) } }),
  async fetch(request) {
    const url = new URL(request.url);
    if (request.method === "GET" && url.pathname === "/v1/pending") {
      const approver = url.searchParams.get("approver");
      const states = url.searchParams.getAll("state");
      const listed = state.pending.filter(
        (row) =>
          row.approver === approver &&
          (states.length === 0 || states.includes(rowState(row))) &&
          !state.dismissals.some((dismissal) => dismissal.record_id === row.record_id)
      );
      const body: CredentialPendingResponse = {
        pending: [
          ...listed.filter((row) => rowState(row) === "pending"),
          ...listed.filter((row) => rowState(row) === "expired"),
        ].map(({ approver: _, ...row }) => row),
      };
      return Response.json(body);
    }
    if (request.method === "GET" && url.pathname === "/v1/grants") {
      const approver = url.searchParams.get("approver");
      const body: ApproverGrantsResponse = {
        grants: state.grants
          .filter((row) => row.listedFor === approver)
          .map(({ listedFor: _, ...row }) => row),
      };
      return Response.json(body);
    }
    if (request.method === "GET" && url.pathname === "/v1/launcher-credentials") {
      const approver = url.searchParams.get("approver");
      const body: LauncherCredentialsResponse = {
        credentials: state.launcherCredentials
          .filter(
            (row) =>
              row.listedFor === approver &&
              !state.revokedLauncherCredentials.includes(row.credential_id)
          )
          .map(({ listedFor: _, ...row }) => row),
      };
      return Response.json(body);
    }
    const launcherRevoke = /^\/v1\/launcher-credentials\/([^/]+)\/revoke-by-approver$/.exec(
      url.pathname
    );
    if (request.method === "POST" && launcherRevoke?.[1] !== undefined) {
      const credentialID = decodeURIComponent(launcherRevoke[1]);
      if (!uuidShape.test(credentialID)) {
        return brokerError(400, "CREDENTIAL_ID_INPUT", "launcher credential ids are UUIDs");
      }
      const { approver } = (await request.json()) as { approver?: string };
      if (
        !state.launcherCredentials.some(
          (row) => row.credential_id === credentialID && row.listedFor === approver
        )
      ) {
        return brokerError(404, "NOT_FOUND", "no machine login of that approver has that id");
      }
      state = {
        ...state,
        revokedLauncherCredentials: [...state.revokedLauncherCredentials, credentialID],
      };
      const revoked: StateResponse = { state: "revoked" };
      return Response.json(revoked);
    }
    if (request.method === "GET" && url.pathname === "/.well-known/oauth-authorization-server") {
      const issuer = url.origin;
      return Response.json({
        issuer,
        token_endpoint: `${issuer}/v1/oauth/token`,
        ...(state.deviceGrant
          ? { device_authorization_endpoint: `${issuer}/v1/oauth/device_authorization` }
          : {}),
        introspection_endpoint: `${issuer}/v1/oauth/introspect`,
        revocation_endpoint: `${issuer}/v1/oauth/revoke`,
        grant_types_supported: [
          "refresh_token",
          "urn:ietf:params:oauth:grant-type:token-exchange",
          ...(state.deviceGrant ? ["urn:ietf:params:oauth:grant-type:device_code"] : []),
        ],
        response_types_supported: [],
        token_endpoint_auth_methods_supported: ["none"],
        dpop_signing_alg_values_supported: ["ES256"],
        subject_token_types_supported: [
          subjectTokenTypePaneSession,
          "urn:ietf:params:oauth:token-type:access_token",
        ],
      });
    }
    if (request.method === "POST" && url.pathname === "/v1/oauth/introspect") {
      const form = new URLSearchParams(await request.text());
      return Response.json(fakeBrokerAnswer(form.get("token") ?? ""));
    }
    if (request.method === "POST" && url.pathname === "/v1/oauth/token") {
      return tradeAnswer(request);
    }
    if (request.method === "POST" && url.pathname === "/v1/oauth/exchange/pane-sessions") {
      return registerPaneSession(
        state.pane,
        request,
        (bearer) => exchangePerson(exchangeConfig, bearer) ?? fakeBrokerOperator
      );
    }
    if (request.method === "POST" && url.pathname === "/v1/oauth/exchange/pane-sessions/release") {
      return releasePaneSession(state.pane, request);
    }
    if (
      exchangeConfig !== undefined &&
      request.method === "POST" &&
      url.pathname === "/v1/oauth/exchange/pod-sessions"
    ) {
      return registerPodSession(exchangeConfig, state.exchange, request);
    }
    if (
      exchangeConfig !== undefined &&
      request.method === "POST" &&
      url.pathname === "/v1/oauth/exchange/pod-sessions/release"
    ) {
      return releasePodSessions(exchangeConfig, state.exchange, request);
    }
    if (request.method === "POST" && url.pathname === "/v1/launcher-credentials/token") {
      return tokenLogin(launcherConfig, state.launcher, request);
    }
    if (request.method === "POST" && url.pathname === "/v1/enrollments") {
      return createEnrollment(launcherConfig, state.launcher, request);
    }
    if (request.method === "POST" && url.pathname === "/v1/enrollments/carried") {
      return carriedEnrollments(state.launcher, request);
    }
    if (request.method === "GET" && url.pathname === "/v1/enrollments/self") {
      return readSelf(state.launcher, request);
    }
    const enrollment = /^\/v1\/enrollments\/([^/]+)(\/renew)?$/.exec(url.pathname);
    if (
      enrollment?.[1] !== undefined &&
      request.method === "DELETE" &&
      enrollment[2] === undefined
    ) {
      return deleteEnrollment(state.launcher, request, decodeURIComponent(enrollment[1]));
    }
    if (enrollment?.[1] !== undefined && request.method === "POST" && enrollment[2] !== undefined) {
      return renewEnrollment(
        launcherConfig,
        state.launcher,
        request,
        decodeURIComponent(enrollment[1])
      );
    }
    if (request.method === "GET" && url.pathname === "/v1/person-signins") {
      const person = url.searchParams.get("person");
      if ((person ?? "") === "") {
        return brokerError(400, "PERSON_REQUIRED", "person is required");
      }
      const body: PersonSignInsResponse = {
        signins: liveSignIns()
          .filter((row) => row.person === person)
          .map(({ person: _, ...row }) => row),
      };
      return Response.json(body);
    }
    if (request.method === "POST" && url.pathname.startsWith("/v1/person-signins/")) {
      const rest = url.pathname.slice("/v1/person-signins/".length);
      if (rest.endsWith("/revoke")) {
        const signInID = decodeURIComponent(rest.slice(0, -"/revoke".length));
        if (!uuidShape.test(signInID)) {
          return brokerError(400, "SIGNIN_ID_INPUT", "sign-in ids are UUIDs");
        }
        const { person } = (await request.json()) as { person?: string };
        if (!state.signIns.some((row) => row.signin_id === signInID && row.person === person)) {
          return brokerError(404, "NOT_FOUND", "no sign-in of that person has that id");
        }
        const ended = state.revokedSignIns.includes(signInID) ? 0 : 1;
        state = { ...state, revokedSignIns: [...state.revokedSignIns, signInID] };
        return Response.json({ state: "revoked", tokens_ended: ended });
      }
    }
    if (request.method === "POST" && url.pathname === "/v1/machine-logins/lookup") {
      const { code } = (await request.json()) as { code?: string };
      if ((code ?? "") === "") {
        return brokerError(400, "CODE_REQUIRED", "code is required");
      }
      const login = state.machineLogins.find(
        (entry) => normalizeCode(entry.code) === normalizeCode(code ?? "")
      );
      if (login === undefined) {
        return brokerError(404, "NO_SUCH_CODE", "no pending machine login has this code");
      }
      if (
        login.record.kind === "person_signin_approve" &&
        request.headers.get(BROWSER_HEADER) !== "true"
      ) {
        return browserSignInRequired();
      }
      return Response.json(currentRecord(login));
    }
    if (request.method === "POST" && url.pathname.startsWith("/v1/credential-requests/")) {
      const rest = url.pathname.slice("/v1/credential-requests/".length);
      const slash = rest.lastIndexOf("/");
      const action = rest.slice(slash + 1);
      const recordID = decodeURIComponent(rest.slice(0, slash));
      if (action === "approve" || action === "deny") {
        return decide(recordID, action === "approve", request);
      }
      if (action === "dismiss") {
        return dismiss(recordID, request);
      }
    }
    if (request.method === "PUT" && url.pathname === "/__fixture/pending") {
      const pending = (await request.json()) as FakePendingRequest[];
      state = { ...state, dismissals: [], pending };
      return Response.json({ ok: true });
    }
    if (request.method === "PUT" && url.pathname === "/__fixture/grants") {
      const grants = (await request.json()) as FakeGrant[];
      state = { ...state, grants };
      return Response.json({ ok: true });
    }
    if (request.method === "PUT" && url.pathname === "/__fixture/launcher-credentials") {
      const launcherCredentials = (await request.json()) as FakeLauncherCredential[];
      state = { ...state, launcherCredentials, revokedLauncherCredentials: [] };
      return Response.json({ ok: true });
    }
    if (request.method === "PUT" && url.pathname === "/__fixture/machine-logins") {
      const machineLogins = (await request.json()) as FakeMachineLogin[];
      state = { ...state, machineLogins };
      return Response.json({ ok: true });
    }
    if (request.method === "PUT" && url.pathname === "/__fixture/signins") {
      const signIns = (await request.json()) as FakeSignIn[];
      state = { ...state, revokedSignIns: [], signIns };
      return Response.json({ ok: true });
    }
    if (request.method === "GET" && url.pathname === "/__fixture/decisions") {
      return Response.json(state.decisions);
    }
    if (request.method === "PUT" && url.pathname === "/__fixture/device-grant") {
      const { served } = (await request.json()) as { served: boolean };
      state = { ...state, deviceGrant: served };
      return Response.json({ ok: true });
    }
    if (request.method === "PUT" && url.pathname === "/__fixture/reset") {
      state = emptyState();
      return Response.json({ ok: true });
    }
    if (request.method === "GET" && url.pathname === "/v1/person-access") {
      const person = url.searchParams.get("person") ?? "";
      if (person === "") return brokerError(400, "PERSON_REQUIRED", "person is required");
      const counts = {
        exchange_entries: 0,
        machine_logins: 0,
        pod_operator_mappings: 0,
        signins: 0,
      };
      return Response.json({ ...counts, person });
    }
    if (url.pathname === "/healthz") return Response.json({ ok: true });
    return brokerError(404, "NOT_FOUND", "not found");
  },
});

console.log(
  `fake broker listener on ${hostname}:${server.port}${tlsCert === "" ? "" : " (https)"}`
);
