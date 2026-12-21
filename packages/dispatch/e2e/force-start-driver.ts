/** `bun packages/dispatch/e2e/force-start-driver.ts <config.json>`: the browser and command driver
 *  of TestForceStartRunningStack (packages/daemon/internal/daemon/force_start_stack_live_test.go).
 *  It reads one JSON order a line on stdin and answers each with one JSON line on stdout. It lives
 *  in @legion/dispatch-e2e, so @playwright/test, the broker client and the page helpers resolve
 *  from its own directory. It uses no Playwright reset fixture.
 *
 *  The configuration and every credential file are private. Only allowlisted, non-secret evidence
 *  reaches `out`. Each error the driver reports is its real one, with each credential it holds,
 *  any signed token and any private key withheld: a failed start and an order's failure are
 *  answered on stdout, and an error no order caught is on stderr as well. */
import { execFile } from "node:child_process";
import { randomUUID } from "node:crypto";
import { writeSync } from "node:fs";
import { appendFile, mkdir, readFile, writeFile } from "node:fs/promises";
import { request as httpRequest } from "node:http";
import { join, resolve } from "node:path";
import { createInterface } from "node:readline";
import { setTimeout as later } from "node:timers";
import { promisify } from "node:util";
import { finishDeviceLogin, startDeviceLogin } from "@legion/cipher-client/device-login";
import { dpopKeyOf, importDpopKey } from "@legion/cipher-client/dpop";
import { type Browser, chromium, expect, type Response } from "@playwright/test";
import { z } from "zod";
import { expectTimeout } from "./expect-timeout";
import { issueDetailsButton, openIssueDetails } from "./issue-details";
import { withIssuePage } from "./issue-page-option";

const exec = promisify(execFile);
interface Config {
  url: string;
  broker: string;
  owner: string;
  private: string;
  out: string;
  root: string;
  legion: string;
  browser: string;
  sharedFile: string;
  podFile: string;
}
/** A dev sign-in's session cookie: the issue page's and the API's credential. */
interface CookieCredential {
  kind: "cookie";
  owner: string;
  cookie: string;
}
/** A personal agent token minted under a cookie, in its own private file. */
interface PersonalCredential {
  kind: "personal_token";
  owner: string;
  token: string;
  tokenFile: string;
  id: string;
  name: string;
}
/** A broker access token and the PKCS#8 key it is bound to, each in its own private file. */
interface BrokerCredential {
  kind: "broker_token";
  owner: string;
  token: string;
  tokenFile: string;
  keyFile: string;
  session: string;
}
/** A bearer the rig hands over in a private file: the shared agent token or a pod's token. */
interface HandedCredential {
  kind: "shared" | "pod";
  owner: string;
  token: string;
  tokenFile: string;
}
type Credential = CookieCredential | PersonalCredential | BrokerCredential | HandedCredential;
const ConfigSchema = z.object({
  url: z.url(),
  broker: z.url(),
  owner: z.string(),
  private: z.string(),
  out: z.string(),
  root: z.string(),
  legion: z.string(),
  browser: z.string(),
  sharedFile: z.string(),
  podFile: z.string(),
});
// One schema per order the rig sends, keyed by `op`: a field an order needs is required, so an
// order without it is refused naming the field, and the driver never reads an absent one.
const RequestOrderSchema = z.object({
  op: z.literal("request"),
  as: z.string(),
  method: z.string(),
  path: z.string(),
  body: z.unknown().optional(),
  key: z.string().optional(),
});
const CommandOrderSchema = z.object({
  op: z.literal(["dispatch", "legion"]),
  as: z.string(),
  issue: z.string(),
});
const ProjectSurfaceSchema = z.object({
  key: z.string(),
  view: z.enum(["Board", "List"]),
  filter: z.string(),
  neighbor: z.string(),
});
const BrowserOrderSchema = z.object({
  op: z.literal("browser"),
  as: z.string(),
  issue: z.string(),
  visible: z.boolean(),
  newPage: z.boolean(),
  project: ProjectSurfaceSchema.optional(),
  conversation: z.boolean().optional(),
  permission: z.enum(["absent-field", "failed-read"]).optional(),
  click: z.boolean().optional(),
  state: z.string().optional(),
  code: z.string().optional(),
});
const BeginBrowserOrderSchema = z.object({
  op: z.literal("begin-browser"),
  name: z.string(),
  as: z.string(),
  issue: z.string(),
  newPage: z.boolean(),
  project: ProjectSurfaceSchema.optional(),
  conversation: z.boolean().optional(),
  click: z.boolean().optional(),
  state: z.string().optional(),
});
const MintOrderSchema = z.object({
  op: z.literal("mint"),
  name: z.string(),
  as: z.string(),
  scopes: z.array(z.string()).optional(),
});
const BrokerOrderSchema = z.object({
  op: z.literal("broker"),
  name: z.string(),
  scopes: z.array(z.string()),
});
const ConsentOrderSchema = z.object({ op: z.literal("consent"), as: z.string() });
const OrderSchema = z.discriminatedUnion("op", [
  RequestOrderSchema,
  CommandOrderSchema,
  BrowserOrderSchema,
  BeginBrowserOrderSchema,
  MintOrderSchema,
  BrokerOrderSchema,
  ConsentOrderSchema,
  z.object({ op: z.literal("signin"), name: z.string(), login: z.string() }),
  z.object({
    op: z.literal("import-broker"),
    name: z.string(),
    path: z.string(),
    key: z.string(),
    login: z.string(),
  }),
  z.object({
    op: z.literal(["begin-dispatch", "begin-legion"]),
    name: z.string(),
    as: z.string(),
    issue: z.string(),
  }),
  z.object({
    op: z.literal("begin"),
    name: z.string(),
    as: z.string(),
    method: z.string(),
    path: z.string(),
    body: z.unknown().optional(),
    key: z.string(),
  }),
  z.object({ op: z.literal(["disconnect", "end"]), name: z.string() }),
  z.object({ op: z.literal("close") }),
]);
type Order = z.output<typeof OrderSchema>;
type RequestOrder = z.output<typeof RequestOrderSchema>;
type CommandOrder = z.output<typeof CommandOrderSchema>;
type BrowserOrder = z.output<typeof BrowserOrderSchema>;
type MintOrder = z.output<typeof MintOrderSchema>;
type BrokerOrder = z.output<typeof BrokerOrderSchema>;
type ConsentOrder = z.output<typeof ConsentOrderSchema>;
/** `value`, a process input the driver cannot run without, or an error naming it as `what`. */
function processInput(what: string, value: string | undefined): string {
  if (value === undefined) throw new Error(`${what} is missing`);
  return value;
}
const object = (value: unknown) => z.record(z.string(), z.unknown()).parse(value);
interface HTTPAnswer {
  status: number;
  body: Record<string, unknown>;
}
/** Every credential this driver has read, minted or been answered, and every code of a sign-in. */
const secrets = new Set<string>();
/** The first line of a private key's PEM block. */
const PRIVATE_KEY = /-----BEGIN [A-Z ]*PRIVATE KEY/;
/** A compact signed token: a pod token, a DPoP proof, or a broker token this driver never held. */
const SIGNED_TOKEN = /\beyJ[\w-]+\.[\w-]+\.[\w-]+/g;
/** `text` with each held credential, any signed token and any private key withheld, for an error
 *  the rig logs. */
function redact(text: string): string {
  const key = PRIVATE_KEY.exec(text);
  let shown = key === null ? text : `${text.slice(0, key.index)}[private key withheld]`;
  for (const secret of [...secrets].sort((a, b) => b.length - a.length))
    if (secret.length > 3) shown = shown.replaceAll(secret, "[withheld]");
  return shown.replace(SIGNED_TOKEN, "[signed token withheld]");
}
/** `error`'s name, message, stack and causes. */
function describe(error: unknown): string {
  if (!(error instanceof Error)) return String(error);
  const stack = error.stack ?? "";
  const head = stack.includes(error.message) ? "" : `${error.name}: ${error.message}\n`;
  const cause = error.cause === undefined ? "" : `\ncaused by: ${describe(error.cause)}`;
  return `${head}${stack}${cause}`;
}
/** How long the order then running may go on after an error no order caught. */
const STRAY_GRACE_MS = 120_000;
/** Each error no order caught, redacted: a wait the page's close rejected, a route handler's
 *  refusal, a pending request that failed before its `end`. The order then running fails with
 *  them once it settles, so its own error is answered first, and the driver ends; one that does
 *  not settle ends with the driver, `STRAY_GRACE_MS` after the first. Each is on stderr as well,
 *  which the rig prints for a driver that ended with no answer. */
const stray: string[] = [];
function keepStray(error: unknown) {
  const text = redact(describe(error));
  if (stray.length === 0) later(() => process.exit(1), STRAY_GRACE_MS).unref();
  stray.push(text);
  writeSync(2, `${text}\n`);
  process.exitCode = 1;
}
process.on("uncaughtException", keepStray);
process.on("unhandledRejection", keepStray);
const configPath = processInput(
  "the driver's configuration path, its first argument",
  process.argv[2]
);
const config: Config = ConfigSchema.parse(JSON.parse(await readFile(configPath, "utf8")));
if (
  resolve(config.private) === resolve(config.out) ||
  resolve(config.private).startsWith(`${resolve(config.out)}/`)
)
  throw new Error("private directory must not be uploaded");
await mkdir(config.out, { recursive: true });
await mkdir(config.private, { recursive: true, mode: 0o700 });
const credentials = new Map<string, Credential>();
const pending = new Map<string, Promise<unknown>>();
const controllers = new Map<string, AbortController>();
const browserRefreshes = new Map<string, () => void>();
let browser: Browser | undefined;
let serial = 0;
let failure = "standalone driver response";
/** `expect` for what the page shows, at the browser suite's wait for the server and the page
 *  (`expectTimeout`): no test runner sets one here, and Playwright's own default is 5 s. */
const expectPage = expect.configure({ timeout: expectTimeout });
function safe(text: string): string {
  if ([...secrets].some((secret) => secret.length > 3 && text.includes(secret)))
    throw new Error("credential appeared in evidence; output withheld");
  if (PRIVATE_KEY.test(text)) throw new Error("private key appeared in evidence; output withheld");
  return text;
}
// A faulty credential endpoint must still fail without printing its credential.
// Keep the field names so audit-field assertions can reject a faulty response.
function publicValue(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(publicValue);
  if (value === null || typeof value !== "object") return value;
  return Object.fromEntries(
    Object.entries(value).map(([name, field]) => {
      if (
        /^(token|access_token|refresh_token|token_hash|private_key|cookie)$/.test(name) &&
        typeof field === "string"
      ) {
        secrets.add(field);
        return [name, "[withheld]"];
      }
      return [name, publicValue(field)];
    })
  );
}
async function evidence(name: string, value: unknown) {
  await writeFile(join(config.out, name), `${safe(JSON.stringify(value, null, 2))}\n`);
}
function credential(name: string): Credential {
  const found = credentials.get(name);
  if (!found) throw new Error(`unknown test credential ${name}`);
  return found;
}
/** `name`'s credential, which must be a dev sign-in's cookie. */
function cookieCredential(name: string): CookieCredential {
  const found = credential(name);
  if (found.kind !== "cookie") throw new Error(`test credential ${name} is no cookie`);
  return found;
}
async function headers(
  c: Credential,
  method: string,
  url: string
): Promise<Record<string, string>> {
  if (c.kind === "cookie") return { Cookie: c.cookie, Origin: new URL(config.url).origin };
  if (c.kind === "broker_token") {
    // As the `dispatch` command's DISPATCH_BROKER_TOKEN_FILE credential does: both files are read
    // for each request, the token goes to Dispatch's origin alone, and the proof names this
    // request's method, URL and token.
    if (new URL(url).origin !== new URL(config.url).origin)
      throw new Error("a broker token goes to Dispatch's origin alone");
    const token = (await readFile(c.tokenFile, "utf8")).trim();
    const key = await importDpopKey(await readFile(c.keyFile, "utf8"), "acceptance key file");
    return {
      Authorization: `DPoP ${token}`,
      DPoP: await key.proof({ method, url, accessToken: token }),
    };
  }
  return { Authorization: `Bearer ${c.token}` };
}
async function request(order: RequestOrder, signal?: AbortSignal): Promise<HTTPAnswer> {
  const method = order.method;
  const url = config.url + order.path;
  const c = credential(order.as);
  const h = await headers(c, method, url);
  if (order.body !== undefined) h["Content-Type"] = "application/json";
  if (method !== "GET" && method !== "HEAD") h["Idempotency-Key"] = order.key ?? randomUUID();
  const encoded = order.body === undefined ? undefined : JSON.stringify(order.body);
  if (encoded !== undefined) h["Content-Length"] = String(Buffer.byteLength(encoded));
  const { promise, resolve: done } = Promise.withResolvers<{ status: number; text: string }>();
  const req = httpRequest(url, { method, headers: h, signal }, (res) => {
    const chunks: Buffer[] = [];
    res.on("data", (chunk: Buffer) => chunks.push(chunk));
    res.on("end", () =>
      done({ status: res.statusCode ?? 0, text: Buffer.concat(chunks).toString("utf8") })
    );
    res.on("error", () => done({ status: 0, text: JSON.stringify({ transport_error: true }) }));
  });
  req.on("error", () =>
    done({
      status: 0,
      text: JSON.stringify({ disconnected: signal?.aborted === true, transport_error: true }),
    })
  );
  req.end(encoded);
  const answer = await promise;
  let parsed: unknown;
  try {
    parsed = JSON.parse(answer.text);
  } catch {
    parsed = { text: answer.text };
  }
  const body: Record<string, unknown> = Array.isArray(parsed) ? { items: parsed } : object(parsed);
  const nested = body.request === undefined ? undefined : object(body.request);
  await appendFile(
    join(config.out, "http-trace.ndjson"),
    `${JSON.stringify({ at: new Date().toISOString(), as: order.as, kind: c.kind, method, path: new URL(url).pathname, status: answer.status, state: body.state, code: body.code, request_id: body.request_id ?? nested?.request_id })}\n`
  );
  if (
    new URL(url).pathname.includes("/force-start-requests") ||
    new URL(url).pathname === "/api/v2/force-start-grants"
  ) {
    await evidence(`${++serial}-api-${order.as}-${method}.json`, {
      method,
      path: new URL(url).pathname,
      status: answer.status,
      body: publicValue(body),
    });
  }
  return { status: answer.status, body };
}
async function signIn(name: string, login: string) {
  const response = await fetch(
    `${config.url}/auth/_dev/signin?login=${encodeURIComponent(login)}`,
    { redirect: "manual" }
  );
  const cookie = response.headers
    .getSetCookie()
    .find((value) => value.startsWith("dsession="))
    ?.split(";")[0];
  if (response.status !== 302 || !cookie) throw new Error("real dev sign-in issued no cookie");
  secrets.add(cookie);
  secrets.add(cookie.split("=").slice(1).join("="));
  credentials.set(name, { kind: "cookie", cookie, owner: login });
  return { owner: login, kind: "cookie" };
}
async function mint(order: MintOrder) {
  const answer = await request({
    op: "request",
    as: order.as,
    method: "POST",
    path: "/api/v1/me/agent-tokens",
    body: { name: order.name, ...(order.scopes === undefined ? {} : { scopes: order.scopes }) },
  });
  if (answer.status !== 201) return answer;
  const token = z.string().min(1).parse(answer.body.token);
  if (!token) throw new Error("real mint issued no token");
  secrets.add(token);
  const tokenFile = join(config.private, `${order.name}.token`);
  await writeFile(tokenFile, `${token}\n`, { mode: 0o600 });
  const c: PersonalCredential = {
    kind: "personal_token",
    token,
    tokenFile,
    owner: credential(order.as).owner,
    id: z.string().parse(answer.body.id),
    name: z.string().parse(answer.body.name),
  };
  credentials.set(order.name, c);
  return {
    status: answer.status,
    body: { id: c.id, name: c.name, owner: c.owner, kind: c.kind, scopes: answer.body.scopes },
  };
}
async function brokerSignIn(order: BrokerOrder) {
  const scopes = order.scopes;
  const started = await startDeviceLogin({
    brokerUrl: config.broker,
    person: config.owner,
    host: "force-start-proof",
    dispatchScopes: scopes,
    reason: "isolated acceptance",
  });
  secrets.add(started.deviceCode);
  secrets.add(started.userCode);
  const looked = await request({
    op: "request",
    as: "owner",
    method: "POST",
    path: "/api/v1/credential-requests/machine-lookup",
    body: { code: started.userCode },
  });
  const id = z.string().parse(looked.body.record_id ?? object(looked.body.record).record_id);
  if (looked.status !== 200 || !id) throw new Error("real Dispatch did not find the sign-in");
  const approved = await request({
    op: "request",
    as: "owner",
    method: "POST",
    path: `/api/v1/credential-requests/${id}/approve`,
    body: { code: started.userCode, scopes },
  });
  if (approved.status !== 200)
    throw new Error("configured owner could not consent the broker sign-in");
  const login = await finishDeviceLogin(started, {
    path: join(config.private, `${order.name}.login`),
  });
  secrets.add(login.accessToken);
  secrets.add(login.refreshToken);
  const key = dpopKeyOf(login.key, "acceptance key");
  const session = `force-proof-${randomUUID()}`;
  const url = `${config.broker}/v1/oauth/token`;
  const form = new URLSearchParams({
    grant_type: "urn:ietf:params:oauth:grant-type:token-exchange",
    client_id: "dispatch-token-exchange",
    subject_token: login.accessToken,
    subject_token_type: "urn:ietf:params:oauth:token-type:access_token",
    session,
    launcher_credential: "false",
  });
  const response = await fetch(url, {
    method: "POST",
    headers: {
      "Content-Type": "application/x-www-form-urlencoded",
      DPoP: await key.proof({ method: "POST", url }),
    },
    body: form,
  });
  const traded = z.object({ access_token: z.string().min(1) }).parse(await response.json());
  if (response.status !== 200 || !traded.access_token)
    throw new Error("real broker refused the consented session trade");
  secrets.add(traded.access_token);
  const tokenFile = join(config.private, `${order.name}.token`);
  const keyFile = join(config.private, `${order.name}.pem`);
  await writeFile(tokenFile, `${traded.access_token}\n`, { mode: 0o600 });
  await writeFile(keyFile, login.key.export({ type: "pkcs8", format: "pem" }), { mode: 0o600 });
  credentials.set(order.name, {
    kind: "broker_token",
    token: traded.access_token,
    tokenFile,
    keyFile,
    owner: config.owner,
    session,
  });
  return { kind: "broker_token", owner: config.owner, session, scopes };
}
async function refuseConsent(order: ConsentOrder) {
  const started = await startDeviceLogin({
    brokerUrl: config.broker,
    person: credential(order.as).owner,
    host: "force-start-denied-consent",
    dispatchScopes: ["force-start"],
  });
  secrets.add(started.deviceCode);
  secrets.add(started.userCode);
  const looked = await request({
    op: "request",
    as: order.as,
    method: "POST",
    path: "/api/v1/credential-requests/machine-lookup",
    body: { code: started.userCode },
  });
  if (looked.status !== 200) throw new Error("real pending consent lookup failed");
  const id = z.string().parse(looked.body.record_id ?? object(looked.body.record).record_id);
  const answer = await request({
    op: "request",
    as: order.as,
    method: "POST",
    path: `/api/v1/credential-requests/${id}/approve`,
    body: { code: started.userCode, scopes: ["force-start"] },
  });
  await evidence(`${++serial}-consent-${order.as}.json`, {
    status: answer.status,
    body: publicValue(answer.body),
  });
  return answer;
}
async function command(order: CommandOrder) {
  const c = credential(order.as);
  if (c.kind === "cookie") throw new Error("neither command presents cookies");
  const home = join(config.private, `home-${order.as}`);
  await mkdir(home, { recursive: true, mode: 0o700 });
  const env: Record<string, string> = {
    HOME: home,
    PATH: processInput("PATH", process.env.PATH),
    TMPDIR: processInput("TMPDIR", process.env.TMPDIR),
    DISPATCH_URL: config.url,
    DISPATCH_SESSION_ID: "force-cli-named-session",
    DISPATCH_HOST: "omp",
  };
  if (c.kind === "broker_token") {
    env.DISPATCH_BROKER_TOKEN_FILE = c.tokenFile;
    env.DISPATCH_BROKER_DPOP_KEY_FILE = c.keyFile;
  } else env.DISPATCH_TOKEN_FILE = c.tokenFile;
  const args =
    order.op === "dispatch"
      ? [
          join(config.root, "packages/envoy-client/bin/dispatch.ts"),
          "force-start",
          "--issue",
          order.issue,
        ]
      : ["issue", "force-start", order.issue];
  const binary = order.op === "dispatch" ? "bun" : config.legion;
  let code = 0,
    stdout = "",
    stderr = "";
  try {
    ({ stdout, stderr } = await exec(binary, args, { cwd: home, env, maxBuffer: 1 << 20 }));
  } catch (error: unknown) {
    const failed = z
      .object({ code: z.number(), stdout: z.string().optional(), stderr: z.string().optional() })
      .parse(error);
    code = failed.code;
    stdout = failed.stdout ?? "";
    stderr = failed.stderr ?? "";
  }
  const answer = {
    command: order.op,
    issue: order.issue,
    as: order.as,
    code,
    stdout: safe(stdout),
    stderr: safe(stderr),
  };
  await evidence(`${++serial}-${order.op}-${order.as}-${order.issue}.json`, answer);
  return answer;
}
class MissingProjectForceStart extends Error {}

async function browserCase(
  order: BrowserOrder,
  refresh?: { ready: () => void; wait: Promise<void> }
) {
  const c = cookieCredential(order.as);
  // Playwright itself adds --no-sandbox (chromiumSandbox is unset) and --disable-dev-shm-usage,
  // which Chromium needs as a non-root user in the Job's gVisor container.
  browser ??= await chromium.launch({ executablePath: config.browser, headless: true });
  const context = await browser.newContext({
    baseURL: config.url,
    viewport: { width: 1440, height: 1000 },
    serviceWorkers: "block",
  });
  const value = c.cookie.slice(c.cookie.indexOf("=") + 1);
  await context.addCookies([
    { name: "dsession", value, url: config.url, httpOnly: true, sameSite: "Lax" },
  ]);
  if (order.newPage) await withIssuePage(context, c.owner);
  const trace: unknown[] = [];
  const forcePosts: string[] = [];
  const project = order.project;
  if (project) {
    context.on("request", (req) => {
      const path = new URL(req.url()).pathname;
      if (req.method() === "POST" && path.endsWith("/force-start-requests")) forcePosts.push(path);
    });
  }
  let failPermissionReads = false;
  let failedPermissionReads = 0;
  await context.route("**/auth/whoami", async (route) => {
    if (failPermissionReads) {
      await route.abort("failed");
    } else if (order.permission === "absent-field") {
      const response = await route.fetch();
      if (response.status() !== 200) {
        await route.fulfill({ response });
        return;
      }
      const body = object(await response.json());
      expect(body.force_start, "older-server case begins with a real granted answer").toBe(true);
      // Model an older server's answer shape: remove only force_start and change nothing else.
      delete body.force_start;
      await route.fulfill({ response, json: body });
    } else await route.continue();
  });
  context.on("requestfailed", (req) => {
    const path = new URL(req.url()).pathname;
    if (path === "/auth/whoami") {
      failedPermissionReads++;
      trace.push({ method: req.method(), path, failure: req.failure()?.errorText });
    }
  });
  context.on("response", (response) => {
    const req = response.request();
    const path = new URL(req.url()).pathname;
    if (path.startsWith("/api/") || path === "/auth/whoami")
      trace.push({ method: req.method(), path, status: response.status() });
  });
  const page = await context.newPage();
  const surface = project?.view ?? (order.newPage ? "outline" : "classic");
  const prefix = `${++serial}-page-${order.as}-${order.issue}-${surface}${order.conversation ? "-conversation" : ""}`;
  const projectPath = project && `/projects/${project.key}/issues`;
  const issues =
    project?.view === "Board"
      ? page.getByRole("region", { name: "Project board", exact: true })
      : page.getByRole("table", { name: "Project issues table", exact: true });
  const host = (key: string) =>
    issues.locator(
      project?.view === "Board" ? `[data-board-card="${key}"]` : `tr[data-issue-row="${key}"]`
    );
  const priority = (key: string) =>
    host(key).getByRole("button", { name: `Priority of ${key} P0`, exact: true });
  const actionName = `Force start ${order.issue}`;
  const control = (project ? host(order.issue) : page).getByRole("button", {
    name: actionName,
    exact: true,
  });
  const postPath = `/api/v2/issues/${order.issue}/force-start-requests`;
  let uiError: string | undefined;
  try {
    const readPermission = async (response: Response, visible: boolean) => {
      const body = object(await response.json());
      expect(body.login, "actual browser identity answered").toBe(c.owner);
      if (order.permission === "absent-field")
        expect(body, "older-server answer omits only the permission field").not.toHaveProperty(
          "force_start"
        );
      else expect(body.force_start, "actual browser permission answer").toBe(visible);
      trace.push({ path: "/auth/whoami", login: body.login, force_start: body.force_start });
      await response.finished();
    };
    const openSurface = async () => {
      if (project) {
        failure = `${surface} preflight: view selection`;
        const toggle = page.getByRole("button", { name: project.view, exact: true });
        await toggle.click();
        await expectPage(toggle).toHaveAttribute("aria-pressed", "true");
        await expectPage(page).toHaveURL((url) => url.pathname === projectPath);
        await expectPage(issues).toBeVisible();
        return;
      }
      if (order.newPage) {
        await expectPage(page.getByTestId("issue-column")).toBeVisible();
        await expectPage(page.locator("[data-issue-page]")).toHaveCount(1);
        await page.keyboard.press("Shift+M");
        await expectPage(page.getByTestId("desktop-margin-shell")).toBeVisible();
      } else {
        // The helper waits Playwright's default, so the header is awaited here first.
        await expectPage(issueDetailsButton(page)).toBeVisible();
        await openIssueDetails(page);
        await expectPage(page.locator("[data-issue-page]")).toHaveCount(0);
      }
    };
    const shot = (suffix: string) =>
      page.screenshot({ path: join(config.out, `${prefix}${suffix}.png`), fullPage: true });
    const checkProjectRows = async () => {
      if (!project) return;
      await expectPage(host(order.issue), `${surface} target ${order.issue}`).toHaveCount(1);
      await expectPage(priority(order.issue), `${surface} target has numeric P0`).toBeVisible();
      await expectPage(priority(project.neighbor), `${surface} unrelated row has P0`).toBeVisible();
    };
    const capture = async (suffix: string, visible: boolean) => {
      await page.setViewportSize({ width: 1440, height: 1000 });
      if (project) {
        failure = `${surface} preflight: project and both numeric P0 controls`;
        await checkProjectRows();
        await priority(order.issue).scrollIntoViewIfNeeded();
        if (visible && suffix === "") {
          await evidence(`${prefix}-preflight.json`, {
            path: projectPath,
            view: project.view,
            target: order.issue,
            ordinary: project.neighbor,
            priority: 0,
          });
          await shot("-preflight-desktop");
        }
        failure = `${surface}: scoped ${actionName} visibility`;
        if (visible) {
          try {
            await expectPage(control, failure).toBeVisible();
          } catch (cause) {
            await checkProjectRows();
            await expectPage(control).toHaveCount(0);
            throw new MissingProjectForceStart(failure, { cause });
          }
          await expectPage(page.getByRole("button", { name: actionName, exact: true })).toHaveCount(
            1
          );
        } else {
          await expectPage(page.getByRole("button", { name: actionName, exact: true })).toHaveCount(
            0
          );
        }
      } else if (visible) await expectPage(control).toBeVisible();
      else await expectPage(control).toHaveCount(0);
      await page.screenshot({
        path: join(config.out, `${prefix}${suffix}-desktop.png`),
        fullPage: true,
      });
      await page.setViewportSize({ width: 390, height: 844 });
      if (project) await checkProjectRows();
      else if (order.newPage)
        await expectPage(page.getByRole("dialog", { name: "Details", exact: true })).toBeVisible();
      if (visible) await expectPage(control).toBeVisible();
      else await expectPage(control).toHaveCount(0);
      await page.screenshot({
        path: join(config.out, `${prefix}${suffix}-phone.png`),
        fullPage: true,
      });
    };
    if (order.permission === "failed-read") await page.clock.install();
    const initial = page.waitForResponse(
      (response) =>
        response.request().method() === "GET" &&
        new URL(response.url()).pathname === "/auth/whoami" &&
        response.status() === 200,
      { timeout: 60_000 }
    );
    await page.goto(
      project
        ? `${projectPath}?q=${encodeURIComponent(project.filter)}`
        : `/issues/${order.issue}${order.conversation ? "/conversation" : ""}`
    );
    await readPermission(await initial, order.visible);
    await openSurface();
    failure = "browser scoped control visibility";
    await capture("", order.visible);
    if (refresh !== undefined && !order.click) {
      // The rig deletes this signed-in person's stored grant between these two orders.
      refresh.ready();
      await refresh.wait;
      await page.setViewportSize({ width: 1440, height: 1000 });
      failure = "browser revoked grant refresh";
      const refreshed = page.waitForResponse(
        (response) =>
          response.request().method() === "GET" &&
          new URL(response.url()).pathname === "/auth/whoami" &&
          response.status() === 200,
        { timeout: 60_000 }
      );
      await page.reload();
      await readPermission(await refreshed, false);
      await openSurface();
      await capture("-revoked", false);
    }
    if (order.permission === "failed-read") {
      expect(order.visible, "failed refresh begins with granted browser authority").toBe(true);
      failPermissionReads = true;
      // Use the app's stale-query focus refetch, without reloading or replacing cached data.
      await page.evaluate(() => {
        Object.defineProperty(document, "visibilityState", {
          configurable: true,
          value: "hidden",
        });
        document.dispatchEvent(new Event("visibilitychange", { bubbles: true }));
      });
      await page.clock.fastForward(31_000);
      await page.evaluate(() => {
        Object.defineProperty(document, "visibilityState", {
          configurable: true,
          value: "visible",
        });
        document.dispatchEvent(new Event("visibilitychange", { bubbles: true }));
      });
      await expectPage.poll(() => failedPermissionReads).toBeGreaterThan(0);
      failure = "browser hides cached authority after failed permission refresh";
      await capture("-failed-read", false);
      if (project) await checkProjectRows();
      else if (order.newPage) await expectPage(page.getByTestId("issue-column")).toBeVisible();
      else await expectPage(issueDetailsButton(page)).toBeVisible();
    }
    let result: Record<string, unknown> = {},
      status: number | undefined;
    if (order.click) {
      const selection =
        project?.view === "List"
          ? host(project.neighbor).getByRole("checkbox", {
              name: `Select ${project.neighbor}`,
              exact: true,
            })
          : undefined;
      if (project) {
        await page.setViewportSize({ width: 1440, height: 1000 });
        await selection?.check();
        if (selection) await expectPage(selection).toBeChecked();
        await control.focus();
      }
      const originalHost = project ? await host(order.issue).elementHandle() : undefined;
      const answer = page
        .waitForResponse(
          (response) =>
            response.request().method() === "POST" && new URL(response.url()).pathname === postPath,
          { timeout: 90_000 }
        )
        .catch(() => null);
      if (project) await control.press("Enter");
      else await control.click();
      const response = await answer;
      if (response === null) throw new Error("Force start POST did not answer within 90s");
      status = response.status();
      result = object(await response.json());
      if (project && refresh && order.state === "pending") {
        const id = z.string().parse(result.request_id);
        expect(result, "real project-surface POST").toMatchObject({
          issue: order.issue,
          state: "pending",
        });
        await evidence(`${prefix}-pending.json`, { status, body: publicValue(result) });
        const displayed = page.getByRole("status").filter({ hasText: id });
        const checkView = async () => {
          expect(new URL(page.url()).pathname, "action stayed on the same project surface").toBe(
            projectPath
          );
          await expectPage(
            page.getByRole("button", { name: project.view, exact: true })
          ).toHaveAttribute("aria-pressed", "true");
          if (selection) await expectPage(selection).toBeChecked();
        };
        const recordUIError = async (stage: string, cause: unknown) => {
          const hostDetached =
            originalHost !== undefined && !(await originalHost.evaluate((el) => el.isConnected));
          uiError = redact(`${surface} ${stage}; hostDetached=${hostDetached}\n${describe(cause)}`);
          await evidence(`${prefix}-ui-error.json`, { stage, hostDetached, error: uiError });
          await shot("-ui-error");
        };
        try {
          await expectPage(displayed).toContainText("Pending. No outcome is known.");
          await expectPage(displayed).toBeVisible();
          await expectPage(control).toBeFocused();
          await checkView();
          await shot("-pending");
        } catch (cause) {
          await recordUIError("pending confirmation", cause);
        }
        // The test holds only publication, not admission; release it after the actual pending
        // answer so the same page can recover the stored decision, even when the row moved.
        refresh.ready();
        await refresh.wait;
        if (!uiError) {
          try {
            const check = page.getByRole("button", { name: "Check result", exact: true });
            await expectPage(check).toBeVisible();
            const recovery = page
              .waitForResponse(
                (response) =>
                  response.request().method() === "GET" &&
                  new URL(response.url()).pathname === `${postPath}/${id}`,
                { timeout: 60_000 }
              )
              .catch(() => null);
            await check.click();
            const recovered = await recovery;
            if (recovered === null) throw new Error("Check result did not read the saved request");
            expect(recovered.status()).toBe(200);
            const body = publicValue(await recovered.json());
            await evidence(`${prefix}-recovered.json`, body);
            expect(body).toMatchObject({
              result: { request_id: id, issue: order.issue, state: "started" },
            });
            await expectPage(displayed).toContainText("Started.");
            await expectPage(displayed).toBeVisible();
            await checkView();
          } catch (cause) {
            await recordUIError("terminal confirmation", cause);
          }
        }
      } else if (order.state) {
        failure = "browser displayed daemon result";
        expect(result.state, "browser real daemon result").toBe(order.state);
        const displayed = page
          .getByRole("status")
          .filter({ hasText: z.string().parse(result.request_id) });
        await expectPage(displayed).toContainText(
          order.state === "started" ? "Started." : z.string().parse(result.code)
        );
      }
      if (order.code) {
        failure = "browser named prerequisite refusal";
        expect(result.code, failure).toBe(order.code);
        if (!order.state)
          await expectPage(
            page
              .getByRole("alert")
              .filter({ hasText: z.string().parse(result.error ?? result.message) })
          ).toBeVisible();
      }
      await page.screenshot({
        path: join(config.out, `${prefix}-result-phone.png`),
        fullPage: true,
      });
      await page.setViewportSize({ width: 1440, height: 1000 });
      await page.screenshot({
        path: join(config.out, `${prefix}-result-desktop.png`),
        fullPage: true,
      });
    }
    if (project)
      expect(
        forcePosts,
        `${surface} must issue only the scoped POST, and only when clicked`
      ).toEqual(order.click ? [postPath] : []);
    if (order.click) await evidence(`${prefix}-result.json`, { status, body: publicValue(result) });
    await evidence(`${prefix}-http.json`, trace);
    return { status, body: result, stderr: uiError };
  } finally {
    await evidence(`${prefix}-http.json`, trace);
    await context.close();
  }
}
/** The request or command a `begin` order started under `name`. */
function begun(name: string): Promise<unknown> {
  const found = pending.get(name);
  if (found === undefined) throw new Error(`no request or command was begun as ${name}`);
  return found;
}
async function act(order: Order): Promise<unknown> {
  switch (order.op) {
    case "import-broker": {
      const token = (await readFile(order.path, "utf8")).trim();
      secrets.add(token);
      credentials.set(order.name, {
        kind: "broker_token",
        token,
        tokenFile: order.path,
        keyFile: order.key,
        owner: config.owner,
        session: order.login,
      });
      return { kind: "broker_token", owner: config.owner, session: order.login };
    }
    case "begin-dispatch":
    case "begin-legion": {
      const op = order.op === "begin-dispatch" ? "dispatch" : "legion";
      pending.set(order.name, command({ op, as: order.as, issue: order.issue }));
      return { begun: true };
    }
    case "signin":
      return signIn(order.name, order.login);
    case "mint":
      return mint(order);
    case "broker":
      return brokerSignIn(order);
    case "consent":
      return refuseConsent(order);
    case "request":
      return request(order);
    case "dispatch":
    case "legion":
      return command(order);
    case "browser":
      return browserCase(order);
    case "begin-browser": {
      const ready = Promise.withResolvers<void>();
      const refresh = Promise.withResolvers<void>();
      browserRefreshes.set(order.name, () => refresh.resolve());
      const result = browserCase(
        { ...order, op: "browser", visible: true },
        { ready: () => ready.resolve(), wait: refresh.promise }
      );
      pending.set(order.name, result);
      void result.then(() => ready.resolve(), ready.reject);
      try {
        await ready.promise;
      } catch (error) {
        pending.delete(order.name);
        browserRefreshes.delete(order.name);
        throw error;
      }
      return { begun: true };
    }
    case "begin": {
      const controller = new AbortController();
      controllers.set(order.name, controller);
      const { as, method, path, body, key } = order;
      pending.set(
        order.name,
        request({ op: "request", as, method, path, body, key }, controller.signal)
      );
      return { begun: true };
    }
    case "disconnect": {
      controllers.get(order.name)?.abort();
      return await begun(order.name);
    }
    case "end":
      browserRefreshes.get(order.name)?.();
      browserRefreshes.delete(order.name);
      return await begun(order.name);
    case "close":
      await browser?.close();
      return { closed: true };
  }
}
/** Signs in both people and reads both handed tokens, then says it is ready; a failure is answered
 *  as `{ready: false, error}` with every credential withheld, and the driver exits 1. */
async function start(): Promise<boolean> {
  try {
    await signIn("owner", config.owner);
    await signIn("nonholder", "nonholder@example.com");
    for (const [name, file, kind] of [
      ["shared", config.sharedFile, "shared"],
      ["pod", config.podFile, "pod"],
    ] as const) {
      const token = (await readFile(file, "utf8")).trim();
      secrets.add(token);
      credentials.set(name, { kind, token, tokenFile: file, owner: config.owner });
    }
  } catch (error) {
    process.stdout.write(`${JSON.stringify({ ready: false, error: redact(describe(error)) })}\n`);
    process.exitCode = 1;
    return false;
  }
  process.stdout.write(`${JSON.stringify({ ready: true })}\n`);
  return true;
}
/** Keep the browser running after a proved missing project control so the other surface can
 *  fail independently. Other failures still end the driver. */
async function serve() {
  try {
    for await (const line of createInterface({ input: process.stdin, crlfDelay: Infinity })) {
      try {
        const order: Order = OrderSchema.parse(JSON.parse(line));
        failure = `${order.op}: real credential or consumer-visible assertion`;
        const result = await act(order);
        // A rejection no order caught is reported on the turn after it, so one passes first.
        const turn = Promise.withResolvers<void>();
        setImmediate(turn.resolve);
        await turn.promise;
        if (stray.length > 0) throw new Error("an error no order caught ends this driver");
        process.stdout.write(
          `${safe(JSON.stringify({ ok: true, result: publicValue(result) }))}\n`
        );
        if (order.op === "close") break;
      } catch (error) {
        const detail = [redact(describe(error)), ...stray].join("\ncaught by no order: ");
        process.stdout.write(`${JSON.stringify({ ok: false, error: failure, detail })}\n`);
        if (error instanceof MissingProjectForceStart && stray.length === 0) continue;
        process.exitCode = 1;
        break;
      }
    }
  } finally {
    await browser?.close();
  }
}
if (await start()) await serve();
await browser?.close();
