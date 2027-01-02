import { createHash, generateKeyPairSync, randomUUID, sign } from "node:crypto";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { type DpopKey, importDpopKey, newDpopKey } from "@legion/cipher-client/dpop";
import type { ReadTrade } from "@legion/cipher-client/environment";
import type { TokenSource } from "@legion/cipher-client/source";
import { type BrokerToken, BrokerTokenClient } from "@legion/cipher-client/token-client";
import { SCOPE_READ } from "@legion/cipher-client/wire";
import {
  DISPATCH_AS_OF_TOKEN_NOT_SERVED,
  DISPATCH_READ_ONLY_TOKEN,
  IDEMPOTENCY_KEY_HEADER,
} from "@legion/contracts";
import { decodeSignInAuthority } from "@legion/contracts/envoy-native";
import { credentialDeadline } from "@legion/envoy-client/bearer";
import { brokerCredential } from "@legion/envoy-client/broker-credential";
import { baseUrl, createIssue, createProject, listComments } from "./api";
import { harnessPorts } from "./harness-ports";

const project = "EXAMPLE";
const readSession = "example-reader-session";
const namedSession = "example-worker-session";
const approver = "ada@example.com";
const machineSession = `read-token-live-${randomUUID()}`;
const goldenCut = "2026-11-18T09:30:00.123456Z";
const goldenFile = fileURLToPath(
  new URL("../../envoy/internal/ciphertoken/testdata/narrowed-answers.json", import.meta.url)
);
const commentBody = `Written by read-token-live.ts, run ${randomUUID()}.`;

const machineClientId = "agent-secrets-helper";
const machineScope = "machine";
const deviceCodeGrant = "urn:ietf:params:oauth:grant-type:device_code";
const requestTyp = "agent-secrets-request+jwt";
const requestLifetimeS = 600;
const accessTokenType = "urn:ietf:params:oauth:token-type:access_token";
const expirySlackS = 5;
const credentialTimeSlackS = 60;

function required(name: string, from: string): string {
  const value = (process.env[name] ?? "").trim();
  if (value === "") throw new Error(`${name} is required: ${from}`);
  return value;
}

const REQUEST_DEADLINE_MS = 30_000;

type Presenter = (
  method: string,
  url: string,
  deadline: AbortSignal
) => Promise<Readonly<Record<string, string>>>;

function podCredential(
  brokerUrl: string,
  tokenFile: string,
  session: string,
  read?: ReadTrade
): Presenter {
  const credential = brokerCredential(
    {
      AGENT_SECRETS_URL: brokerUrl,
      AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
      AGENT_SECRETS_MACHINE_TOKEN_FILE: tokenFile,
      PERSON_SIGNIN_TRADE: "off",
    },
    session,
    read
  );
  return async (method, url, deadline) =>
    await credential.headers(
      method,
      url,
      undefined,
      credentialDeadline(deadline, REQUEST_DEADLINE_MS)
    );
}

function heldToken(token: BrokerToken, key: DpopKey): Presenter {
  return async (method, url) => ({
    Authorization: `DPoP ${token.accessToken}`,
    DPoP: await key.proof({ accessToken: token.accessToken, method, url }),
  });
}

interface Answer {
  readonly status: number;
  readonly code: string;
  readonly body: Readonly<Record<string, unknown>>;
}

function asObject(value: unknown): Readonly<Record<string, unknown>> | undefined {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? Object.fromEntries(Object.entries(value))
    : undefined;
}

function jsonObject(text: string): Readonly<Record<string, unknown>> | undefined {
  try {
    return asObject(JSON.parse(text));
  } catch {
    return undefined;
  }
}

async function present(
  presenter: Presenter,
  method: string,
  path: string,
  body?: object,
  headers: Readonly<Record<string, string>> = {}
): Promise<Answer> {
  const url = new URL(path, baseUrl).toString();
  const deadline = AbortSignal.timeout(REQUEST_DEADLINE_MS);
  const response = await fetch(url, {
    body: body === undefined ? undefined : JSON.stringify(body),
    headers: {
      ...(body === undefined ? {} : { "Content-Type": "application/json" }),
      ...headers,
      ...(await presenter(method, url, deadline)),
    },
    method,
    signal: deadline,
  });
  const answer = jsonObject(await response.text()) ?? {};
  const code = typeof answer.code === "string" ? answer.code : "";
  return { body: answer, code, status: response.status };
}

interface Want {
  readonly status: number | "2xx";
  readonly code?: string;
  readonly says?: string;
}

let mismatches = 0;

function report(what: string, ok: boolean, got: string, wanted: string): void {
  if (!ok) mismatches++;
  console.log(`${ok ? "ok  " : "FAIL"} ${what}: ${got} (want ${wanted})`);
}

function answered(what: string, answer: Answer, want: Want): void {
  const statusOk =
    want.status === "2xx"
      ? answer.status >= 200 && answer.status < 300
      : answer.status === want.status;
  const message = typeof answer.body.error === "string" ? answer.body.error : "";
  const saysOk = want.says === undefined || message.includes(want.says);
  report(
    what,
    statusOk && (want.code === undefined || answer.code === want.code) && saysOk,
    `${answer.status} ${answer.code || "-"}${want.says === undefined ? "" : ` "${message}"`}`,
    `${want.status}${want.code === undefined ? "" : ` ${want.code}`}${want.says === undefined ? "" : ` saying "${want.says}"`}`
  );
}

function thumbprint(jwk: DpopKey["publicJwk"]): string {
  const members = JSON.stringify({ crv: jwk.crv, kty: jwk.kty, x: jwk.x, y: jwk.y });
  return createHash("sha256").update(members).digest("base64url");
}

async function brokerJson(
  what: string,
  response: Response
): Promise<Readonly<Record<string, unknown>>> {
  const answer = jsonObject(await response.text());
  if (answer === undefined) {
    throw new Error(`${what}: ${response.status}, an answer that is not a JSON object`);
  }
  return answer;
}

interface MachineLogin {
  readonly key: DpopKey;
  readonly accessToken: string;
}

async function machineLogin(brokerUrl: string, brokerDir: string): Promise<MachineLogin> {
  const { privateKey } = generateKeyPairSync("ec", { namedCurve: "P-256" });
  const key = await importDpopKey(
    privateKey.export({ format: "pem", type: "pkcs8" }).toString(),
    "this run's machine key"
  );
  const jkt = thumbprint(key.publicJwk);
  const iat = Math.floor(Date.now() / 1000);
  const encode = (part: object) => Buffer.from(JSON.stringify(part)).toString("base64url");
  const signingInput = `${encode({ alg: "ES256", jwk: key.publicJwk, typ: requestTyp })}.${encode({
    aud: brokerUrl,
    authorization_details: [{ identifier: "read-token-live", type: "launcher_credential" }],
    exp: iat + requestLifetimeS,
    iat,
    iss: jkt,
    jti: randomUUID(),
    login_hint: approver,
  })}`;
  const signature = sign("sha256", Buffer.from(signingInput), {
    dsaEncoding: "ieee-p1363",
    key: privateKey,
  });
  const authorization = await brokerJson(
    "POST /v1/oauth/device_authorization",
    await fetch(`${brokerUrl}/v1/oauth/device_authorization`, {
      body: new URLSearchParams({
        client_id: machineClientId,
        dpop_jkt: jkt,
        request: `${signingInput}.${signature.toString("base64url")}`,
        scope: machineScope,
      }),
      method: "POST",
      signal: AbortSignal.timeout(REQUEST_DEADLINE_MS),
    })
  );
  const { device_code: deviceCode, interval, user_code: userCode } = authorization;
  if (typeof deviceCode !== "string" || typeof userCode !== "string") {
    throw new Error(
      `POST /v1/oauth/device_authorization answered no device code and user code: ${JSON.stringify(authorization.error ?? authorization)}`
    );
  }

  const devrelay = Bun.spawn(
    [
      join(brokerDir, "bin", "agent-secrets-devrelay"),
      "machine-approve",
      "--code",
      userCode,
      "--login",
      approver,
      "--broker",
      brokerUrl,
      "--account-token-file",
      join(brokerDir, "account-token"),
    ],
    { env: { PATH: process.env.PATH ?? "" }, stderr: "pipe", stdout: "pipe" }
  );
  const [approved, refused, exit] = await Promise.all([
    new Response(devrelay.stdout).text(),
    new Response(devrelay.stderr).text(),
    devrelay.exited,
  ]);
  if (exit !== 0 || jsonObject(approved)?.state !== "approved") {
    throw new Error(`agent-secrets-devrelay machine-approve exited ${exit}: ${refused}${approved}`);
  }

  const tokenUrl = `${brokerUrl}/v1/oauth/token`;
  const waitMs = (typeof interval === "number" && interval > 0 ? interval : 1) * 1000;
  const until = Date.now() + 60_000;
  let nonce: string | undefined;
  for (;;) {
    const response = await fetch(tokenUrl, {
      body: new URLSearchParams({
        client_id: machineClientId,
        device_code: deviceCode,
        grant_type: deviceCodeGrant,
      }),
      headers: { DPoP: await key.proof({ method: "POST", nonce, url: tokenUrl }) },
      method: "POST",
      signal: AbortSignal.timeout(REQUEST_DEADLINE_MS),
    });
    nonce = response.headers.get("DPoP-Nonce") ?? nonce;
    const answer = await brokerJson("the machine login's token poll", response);
    if (response.ok && typeof answer.access_token === "string") {
      return { accessToken: answer.access_token, key };
    }
    const again = ["use_dpop_nonce", "authorization_pending", "slow_down"].includes(
      String(answer.error)
    );
    if (!again || Date.now() > until) {
      throw new Error(
        `the machine login's token poll: ${response.status} ${String(answer.error)} ${String(answer.error_description ?? "")}`
      );
    }
    if (answer.error !== "use_dpop_nonce") await Bun.sleep(waitMs);
  }
}

async function machineReadToken(
  brokerUrl: string,
  login: MachineLogin,
  asOf?: string
): Promise<{ readonly token: BrokerToken; readonly key: DpopKey }> {
  const subject: TokenSource = {
    describe: () => "this run's machine login",
    read: async () => ({ token: login.accessToken, tokenType: accessTokenType }),
  };
  const client = new BrokerTokenClient({
    asOf,
    brokerUrl,
    holderKey: await newDpopKey(),
    key: login.key,
    scope: SCOPE_READ,
    session: machineSession,
    subject,
  });
  try {
    return { key: client.key, token: await client.token(AbortSignal.timeout(REQUEST_DEADLINE_MS)) };
  } finally {
    client.close();
  }
}

async function introspects(
  what: string,
  brokerUrl: string,
  brokerDir: string,
  traded: { readonly token: BrokerToken; readonly key: DpopKey },
  kind: string
): Promise<void> {
  const accountToken = readFileSync(join(brokerDir, "account-token"), "utf8").trim();
  const sent = Date.now();
  const response = await fetch(`${brokerUrl}/v1/oauth/introspect`, {
    body: new URLSearchParams({ token: traded.token.accessToken }),
    headers: { Authorization: `Bearer ${accountToken}` },
    method: "POST",
    signal: AbortSignal.timeout(REQUEST_DEADLINE_MS),
  });
  const text = await response.clone().text();
  const answer = await brokerJson("POST /v1/oauth/introspect", response);
  const received = Date.now() + 1;
  const validityAt = (now: number): number => {
    if (typeof answer.exp !== "number" || !Number.isInteger(answer.exp)) return 0;
    const until =
      typeof answer.not_held_until === "number" ? answer.not_held_until - now / 1000 : Infinity;
    return Math.max(0, Math.floor(Math.min(6, answer.exp - 1 - now / 1000, until)));
  };
  const validFor = answer.valid_for;
  const validityMatches =
    typeof validFor === "number" &&
    Number.isInteger(validFor) &&
    validFor >= validityAt(received) &&
    validFor <= validityAt(sent);
  report(
    `POST /v1/oauth/introspect [${what}] validity`,
    validityMatches,
    `valid_for=${String(validFor)}`,
    `${validityAt(received)} to ${validityAt(sent)} whole seconds`
  );
  const golden = asObject(asObject(jsonObject(readFileSync(goldenFile, "utf8"))?.answers)?.[kind]);
  if (golden === undefined) throw new Error(`${goldenFile} holds no answer ${kind}`);
  const tradedExp = traded.token.expiresAt.getTime() / 1000;
  const values: Record<string, unknown> = {
    exp:
      typeof answer.exp === "number" && Math.abs(answer.exp - tradedExp) <= expirySlackS
        ? answer.exp
        : Math.round(tradedExp),
    jkt: thumbprint(traded.key.publicJwk),
    session: machineSession,
  };
  const want = Object.fromEntries(
    Object.entries(golden).map(([name, value]) => {
      const placeholder = typeof value === "string" ? /^\$\{(\w+)\}$/.exec(value) : null;
      return [name, placeholder === null ? value : values[placeholder[1] ?? ""]];
    })
  );
  if (validityMatches) want.valid_for = validFor;
  const authority = decodeSignInAuthority(text);
  const projects = JSON.stringify(golden.projects ?? []);
  const authorityMatches =
    authority?.read_only === true && JSON.stringify(authority.projects) === projects;
  report(
    `POST /v1/oauth/introspect [${what}] authority`,
    authorityMatches,
    authority === undefined
      ? "authority is missing or not in its form"
      : `read_only=${String(authority.read_only)} projects=${JSON.stringify(authority.projects)}`,
    `read_only=true projects=${projects}`
  );
  if (authorityMatches) want.authority = answer.authority;
  if (kind === "machine-login" || kind === "machine-login-with-a-cut") {
    const made = answer.credential_created_at;
    const madeMatches =
      typeof made === "number" &&
      Number.isInteger(made) &&
      Math.abs(made - Date.now() / 1000) <= credentialTimeSlackS;
    report(
      `POST /v1/oauth/introspect [${what}] credential time`,
      madeMatches,
      `credential_created_at=${String(made)}`,
      `an integer within ${credentialTimeSlackS} seconds of now`
    );
    if (madeMatches) want.credential_created_at = made;
  }
  const differ = [...new Set([...Object.keys(want), ...Object.keys(answer)])]
    .filter((name) => JSON.stringify(want[name]) !== JSON.stringify(answer[name]))
    .sort();
  report(
    `POST /v1/oauth/introspect [${what}]`,
    differ.length === 0,
    differ.length === 0 ? `the answer ${kind}` : `an answer that differs at ${differ.join(", ")}`,
    kind
  );
}

async function main(): Promise<void> {
  if (process.env.PLAYWRIGHT_BASE_URL) {
    throw new Error(
      "unset PLAYWRIGHT_BASE_URL: this script drives the harness `bun run dispatch:local` started"
    );
  }
  const { dispatch } = harnessPorts();
  if (dispatch.port === 0) {
    throw new Error(
      `${dispatch.variable} is required: the port \`bun run dispatch:local\` prints for it`
    );
  }
  const brokerUrl = required("AGENT_SECRETS_URL", "the broker dev-broker.sh's banner exports");
  const brokerDir = required("DEV_BROKER_DIR", "the workdir dev-broker.sh's banner exports");

  await createProject({ key: project, name: "Example" });
  const issue = await createIssue({ project, title: "Read by a read-only token" });
  console.log(`seeded ${project}: issue ${issue.key}`);

  const issuePath = `/api/v1/issues/${issue.key}`;
  const comments = `/api/v2/issues/${issue.key}/comments`;
  const comment = { body: commentBody };
  const keyed = { [IDEMPOTENCY_KEY_HEADER]: `read-token-live-${randomUUID()}` };
  const readOnly: Want = { code: DISPATCH_READ_ONLY_TOKEN, status: 403 };

  for (const [what, presenter] of [
    ["read entry's token", podCredential(brokerUrl, join(brokerDir, "read-token"), readSession)],
    [
      "example entry's read token",
      podCredential(brokerUrl, join(brokerDir, "exchange-token"), namedSession, {}),
    ],
  ] as const) {
    answered(`GET ${issuePath} [${what}]`, await present(presenter, "GET", issuePath), {
      status: 200,
    });
    answered(
      `POST ${comments} [${what}]`,
      await present(presenter, "POST", comments, comment, keyed),
      readOnly
    );
    answered(`GET /ws/live [${what}]`, await present(presenter, "GET", "/ws/live"), readOnly);
  }
  const written = (await listComments(issue.key)).filter((row) => row.body === commentBody);
  report(
    `GET ${issuePath}/comments [alice]`,
    written.length === 0,
    `${written.length} comment(s) with this run's body`,
    "0"
  );
  answered(
    `POST ${comments} [example entry's token]`,
    await present(
      podCredential(brokerUrl, join(brokerDir, "exchange-token"), namedSession),
      "POST",
      comments,
      comment,
      keyed
    ),
    { status: "2xx" }
  );

  const login = await machineLogin(brokerUrl, brokerDir);
  const reader = await machineReadToken(brokerUrl, login);
  const readerWhat = "machine login's read token";
  await introspects(readerWhat, brokerUrl, brokerDir, reader, "machine-login");
  const readerPresents = heldToken(reader.token, reader.key);
  answered(`GET ${issuePath} [${readerWhat}]`, await present(readerPresents, "GET", issuePath), {
    status: 200,
  });
  answered(
    `GET /ws/live [${readerWhat}]`,
    await present(readerPresents, "GET", "/ws/live"),
    readOnly
  );

  const cut = await machineReadToken(brokerUrl, login, goldenCut);
  const cutWhat = "machine login's read token with a cut";
  await introspects(cutWhat, brokerUrl, brokerDir, cut, "machine-login-with-a-cut");
  const cutPresents = heldToken(cut.token, cut.key);
  const whoami = await present(cutPresents, "GET", "/api/v1/whoami");
  const named = whoami.body.cut;
  report(
    `GET /api/v1/whoami [${cutWhat}]`,
    whoami.status === 200 && named === goldenCut,
    `${whoami.status} cut ${typeof named === "string" ? named : "none"}`,
    `200 cut ${goldenCut}`
  );
  answered(`GET ${issuePath} [${cutWhat}]`, await present(cutPresents, "GET", issuePath), {
    status: 404,
    code: "NOT_FOUND",
  });
  const references = `${issuePath}/references`;
  const noPastAnswer: Want = {
    code: DISPATCH_AS_OF_TOKEN_NOT_SERVED,
    status: 403,
    says: `as of ${goldenCut}`,
  };
  answered(
    `GET ${references} [${cutWhat}]`,
    await present(cutPresents, "GET", references),
    noPastAnswer
  );
  answered(
    `GET /ws/live [${cutWhat}]`,
    await present(cutPresents, "GET", "/ws/live"),
    noPastAnswer
  );
}

let exitCode = 0;
try {
  await main();
  if (mismatches > 0) {
    console.error(`read-token-live: ${mismatches} answer(s) were not the ones wanted`);
    exitCode = 1;
  }
} catch (error) {
  console.error(
    `read-token-live failed: ${error instanceof Error ? error.message : String(error)}`
  );
  exitCode = 1;
}
process.exit(exitCode);
