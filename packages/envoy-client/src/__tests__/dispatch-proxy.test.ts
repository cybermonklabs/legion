import { afterEach, beforeEach, expect, setSystemTime, spyOn, test } from "bun:test";
import { createHash, randomBytes, randomUUID } from "node:crypto";
import { existsSync, lstatSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { ServerResponse } from "node:http";
import { connect, createServer, type Socket } from "node:net";
import { dirname, join, posix } from "node:path";
import { gzipSync } from "node:zlib";
import {
  dispatchToolSpecs,
  IDEMPOTENCY_KEY_HEADER,
  NO_ROUTE_MESSAGE_PREFIX,
} from "@legion/contracts";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, timeLeft, until } from "@legion/test-fixtures/wait";
import { spendsEachProof } from "../../test/spent-proofs";
import { bearerCredential } from "../bearer";
import { cliRefusals, runDispatchCli } from "../dispatch-cli";
import { commandName, commandNamePattern, retiredCommand } from "../dispatch-command";
import { DispatchClient } from "../dispatch-http";
import { brokerStandIns } from "./broker-stand-ins";
import { CALLS, type ClientMethod, clientMethodNames } from "./dispatch-client-calls";

interface ProxyRun {
  readonly socket: string;
  readonly done: string;
  readonly exited: Promise<number>;
  readonly printed: { stdout: string; stderr: string };
}

const running = new Set<ProxyRun>();
let spies: { mockRestore(): void }[] = [];

afterEach(async () => {
  setSystemTime();
  const runs = [...running];
  running.clear();
  for (const run of runs) {
    if (run.done !== "") writeFileSync(run.done, "");
  }
  await settled(
    "every proxy run this row started exited",
    Promise.allSettled(runs.map((run) => run.exited))
  ).catch(() => undefined);
  for (const spy of spies) spy.mockRestore();
  spies = [];
});

const makeDirectory = temporaryDirectories("dp");

const { podEnvironment, servers, stubBroker, projectedToken } = brokerStandIns("dispatch-proxy");

const SESSION = "ses-1";

const DONE_LOOP = 'while [ ! -e "$0" ]; do sleep 0.02; done';

const DEAD = {
  code: "BROKER_TOKEN_NOT_ACTIVE",
  error: "the secrets broker does not hold this access token as live",
};
const AMBIGUOUS_401 = '{"code":"NO_IDENTITY","code":"BROKER_TOKEN_NOT_ACTIVE"}';

const BROKER_REFUSAL = "no entry lists the account this token names";

const COMMANDS = new Set(dispatchToolSpecs.map((spec) => commandName(spec.name)));
const ISSUE_PATCH_COMMANDS = [
  "issue-update",
  "issue blocker add",
  "issue blocker remove",
  "milestone",
];

const COMMENTS = "/api/v2/issues/DSP-1/comments";
const COMMENTS_FLAT = "/api/v2/comments";
const COMMENTS_V1 = "/api/v1/issues/DSP-1/comments";
const SOURCE_MAP = "/assets/index-DLtac49P.js.map";
const BLOB_PATH = "/api/v1/artifacts/a-1/versions/1";
const DEAD_FIRST = "/api/v1/dead-first";
const BLOB_BYTES = 1024 * 1024 + 7;

function exitLine(requests: number, trades: number, renewed: number): string {
  return `dispatch proxy: ${requests} requests, ${trades} trades, ${renewed} after BROKER_TOKEN_NOT_ACTIVE`;
}

const ANY_EXIT_LINE =
  /^dispatch proxy: \d+ requests, \d+ trades, \d+ after BROKER_TOKEN_NOT_ACTIVE$/m;

function lastLine(text: string): string {
  return text.trimEnd().split("\n").at(-1) ?? "";
}

let stateDir = "";
beforeEach(() => {
  stateDir = makeDirectory("state");
  toolRead.bytes = Buffer.alloc(0);
  toolRead.watchers.clear();
  queued.headed.clear();
  queued.destroyed.clear();
  const { writeHead, destroy } = ServerResponse.prototype;
  spies = [
    spyOn(ServerResponse.prototype, "writeHead").mockImplementation(function (
      this: ServerResponse,
      ...args: unknown[]
    ) {
      noteQueued(this, queued.headed);
      return Reflect.apply(writeHead, this, args);
    }),
    spyOn(ServerResponse.prototype, "destroy").mockImplementation(function (
      this: ServerResponse,
      error?: Error
    ) {
      noteQueued(this, queued.destroyed);
      return destroy.call(this, error);
    }),
  ];
});

type Environment = Record<string, string | undefined>;

function podProxyEnvironment(brokerUrl: string, dispatchUrl: string): Environment {
  return {
    PATH: process.env["PATH"],
    ...podEnvironment(brokerUrl, dispatchUrl),
    ...bunCacheOff,
    DISPATCH_HOST: "omp",
    DISPATCH_SESSION_ID: SESSION,
    DISPATCH_TOKEN_BROKER: "1",
    DISPATCH_STATE_DIR: stateDir,
  };
}

function socketPath(): string {
  return join(makeDirectory(), "d.sock");
}

function launch(
  argv: readonly string[],
  env: Environment,
  socket = "",
  done = "",
  userAgent?: string
): ProxyRun {
  const printed = { stdout: "", stderr: "" };
  const exited = runDispatchCli(argv, env, {
    ...(userAgent === undefined ? {} : { userAgent }),
    stdout: (text) => {
      printed.stdout += text;
    },
    stderr: (text) => {
      printed.stderr += text;
    },
    readText: (path) => readFileSync(path, "utf-8"),
    cwd: stateDir,
  });
  exited.catch(() => undefined);
  const run = { socket, done, exited, printed };
  running.add(run);
  return run;
}

async function ran(
  argv: readonly string[],
  env: Environment
): Promise<{ code: number; stdout: string; stderr: string }> {
  const run = launch(argv, env);
  const code = await settled(`dispatch ${argv.join(" ")} exited`, run.exited);
  return { code, ...run.printed };
}

function accepts(path: string): Promise<boolean> {
  const { promise, resolve } = Promise.withResolvers<boolean>();
  const probe = connect(path);
  probe.once("connect", () => {
    probe.destroy();
    resolve(true);
  });
  probe.once("error", () => {
    probe.destroy();
    resolve(false);
  });
  return promise;
}

async function untilAccepting(run: ProxyRun): Promise<void> {
  let ended: number | undefined;
  run.exited.then(
    (code) => {
      ended = code;
    },
    () => {
      ended = -1;
    }
  );
  await until(`the proxy's socket ${run.socket} to accept a connection`, async () => {
    if (ended !== undefined) {
      throw new Error(
        `dispatch proxy exited ${ended} before its socket ${run.socket} accepted a connection; standard output: ${JSON.stringify(run.printed.stdout)}; standard error: ${JSON.stringify(run.printed.stderr)}`
      );
    }
    return accepts(run.socket);
  });
}

async function startedProxy(env: Environment, userAgent?: string): Promise<ProxyRun> {
  const socket = socketPath();
  const done = join(makeDirectory(), "done");
  const run = launch(
    ["proxy", "--socket", socket, "--", "bash", "-c", DONE_LOOP, done],
    env,
    socket,
    done,
    userAgent
  );
  await untilAccepting(run);
  return run;
}

async function finish(run: ProxyRun): Promise<{ code: number; stdout: string; stderr: string }> {
  writeFileSync(run.done, "");
  const code = await settled("dispatch proxy exited once its command ended", run.exited);
  return { code, ...run.printed };
}

interface Answer {
  readonly status: number;
  readonly headers: Readonly<Record<string, string>>;
  readonly body: Buffer;
}

async function viaSocket(socket: string, path: string, init: RequestInit = {}): Promise<Answer> {
  const response = await fetch(`http://dispatch${path}`, {
    ...init,
    unix: socket,
    redirect: "manual",
    signal: AbortSignal.timeout(10_000),
  });
  return {
    status: response.status,
    headers: Object.fromEntries(response.headers.entries()),
    body: Buffer.from(await response.arrayBuffer()),
  };
}

const RAW_ANSWER_MS = 3_000;

interface Framed {
  readonly answer: Answer;
  readonly after: Buffer;
}

function framedAnswer(bytes: Buffer, ended: boolean, bodiless: boolean): Framed | undefined {
  const end = bytes.indexOf("\r\n\r\n");
  if (end < 0) return undefined;
  const [statusLine = "", ...lines] = bytes.subarray(0, end).toString("latin1").split("\r\n");
  const status = Number(statusLine.split(" ")[1]);
  const headers: Record<string, string> = {};
  for (const line of lines) {
    const colon = line.indexOf(":");
    const name = line.slice(0, colon).trim().toLowerCase();
    const value = line.slice(colon + 1).trim();
    headers[name] = headers[name] === undefined ? value : `${headers[name]}, ${value}`;
  }
  const rest = bytes.subarray(end + 4);
  const toTheEnd = (body: Buffer): Framed | undefined =>
    ended ? { answer: { status, headers, body }, after: Buffer.alloc(0) } : undefined;
  if (bodiless || status === 204 || status === 304) {
    return { answer: { status, headers, body: Buffer.alloc(0) }, after: rest };
  }
  if ((headers["transfer-encoding"] ?? "").toLowerCase().includes("chunked")) {
    const chunks: Buffer[] = [];
    let at = 0;
    while (true) {
      const sizeEnd = rest.indexOf("\r\n", at);
      if (sizeEnd < 0) break;
      const size = Number.parseInt(rest.subarray(at, sizeEnd).toString("latin1"), 16);
      if (size === 0) {
        const trailerEnd = rest.indexOf("\r\n\r\n", sizeEnd);
        if (trailerEnd < 0) break;
        return {
          answer: { status, headers, body: Buffer.concat(chunks) },
          after: rest.subarray(trailerEnd + 4),
        };
      }
      if (rest.length < sizeEnd + 2 + size + 2) break;
      chunks.push(rest.subarray(sizeEnd + 2, sizeEnd + 2 + size));
      at = sizeEnd + 2 + size + 2;
    }
    return toTheEnd(Buffer.concat(chunks));
  }
  const length = headers["content-length"];
  if (length !== undefined && rest.length >= Number(length)) {
    return {
      answer: { status, headers, body: rest.subarray(0, Number(length)) },
      after: rest.subarray(Number(length)),
    };
  }
  return toTheEnd(rest);
}

function rawRequest(socket: string, request: string, bodiless = false): Promise<Answer> {
  const { promise, resolve, reject } = Promise.withResolvers<Answer>();
  const firstLine = request.slice(0, request.indexOf("\r\n"));
  const connection = connect(socket);
  let bytes = Buffer.alloc(0);
  let settled = false;
  const settle = (outcome: Answer | Error): void => {
    if (settled) return;
    settled = true;
    clearTimeout(timer);
    connection.destroy();
    if (outcome instanceof Error) reject(outcome);
    else resolve(outcome);
  };
  const timer = setTimeout(() => {
    settle(
      new Error(
        `no whole answer to ${JSON.stringify(firstLine)} within ${RAW_ANSWER_MS} ms; ${bytes.length} bytes came: ${JSON.stringify(bytes.toString("latin1").slice(0, 300))}`
      )
    );
  }, RAW_ANSWER_MS);
  connection.on("data", (chunk: Buffer) => {
    bytes = Buffer.concat([bytes, chunk]);
    const answer = framedAnswer(bytes, false, bodiless)?.answer;
    if (answer !== undefined) settle(answer);
  });
  connection.on("end", () => {
    settle(
      framedAnswer(bytes, true, bodiless)?.answer ??
        new Error(`the connection ended with no answer to ${JSON.stringify(firstLine)}`)
    );
  });
  connection.on("error", (error) => {
    settle(new Error(`${JSON.stringify(firstLine)}: ${error.message}`));
  });
  connection.write(request);
  return promise;
}

function answersIn(bytes: Buffer): { readonly answer: Answer; readonly whole: boolean }[] {
  const answers: { readonly answer: Answer; readonly whole: boolean }[] = [];
  let rest = bytes;
  while (rest.length > 0) {
    const whole = framedAnswer(rest, false, false);
    if (whole === undefined) {
      const cut = framedAnswer(rest, true, false)?.answer ?? { status: 0, headers: {}, body: rest };
      answers.push({ answer: cut, whole: false });
      break;
    }
    answers.push({ answer: whole.answer, whole: true });
    rest = whole.after;
  }
  return answers;
}

interface ToolRead {
  readonly bytes: Buffer;
  readonly arrivals: readonly { readonly at: number; readonly total: number }[];
}

interface ToolSide {
  readonly pipelined?: boolean;
  readonly hangUpAfter?: number;
}

const toolRead = { bytes: Buffer.alloc(0), watchers: new Set<() => void>() };

const queued = { headed: new Set<string>(), destroyed: new Set<string>() };

function noteQueued(response: ServerResponse, into: Set<string>): void {
  if (response.socket) return;
  into.add(response.req?.url ?? "");
  for (const watcher of [...toolRead.watchers]) watcher();
}

function untilClosed(
  socket: string,
  what: string,
  requests: readonly string[],
  side: ToolSide = {}
): Promise<ToolRead> {
  const { promise, resolve, reject } = Promise.withResolvers<ToolRead>();
  const connection = connect(socket);
  let bytes = Buffer.alloc(0);
  const arrivals: { readonly at: number; readonly total: number }[] = [];
  let written = side.pipelined === true ? requests.length : 1;
  let hungUp = false;
  const left = timeLeft();
  const timer = setTimeout(() => {
    connection.destroy();
    reject(
      new Error(
        `${what}: the connection did not close by the row's deadline, ${Math.ceil(left)} ms after the read began; ${bytes.length} bytes came: ${JSON.stringify(bytes.toString("latin1").slice(0, 300))}`
      )
    );
  }, left);
  connection.on("data", (chunk: Buffer) => {
    bytes = Buffer.concat([bytes, chunk]);
    arrivals.push({ at: Date.now(), total: bytes.length });
    toolRead.bytes = Buffer.concat([toolRead.bytes, chunk]);
    for (const watcher of [...toolRead.watchers]) watcher();
    const whole = answersIn(bytes).filter((answer) => answer.whole).length;
    if (written < requests.length && whole >= written) {
      connection.write(requests[written] ?? "");
      written += 1;
    }
    const head = bytes.indexOf("\r\n\r\n");
    const body = head < 0 ? 0 : bytes.length - head - 4;
    if (side.hangUpAfter !== undefined && !hungUp && body >= side.hangUpAfter) {
      hungUp = true;
      connection.end();
    }
  });
  connection.on("end", () => {
    clearTimeout(timer);
    connection.destroy();
    resolve({ bytes, arrivals });
  });
  connection.on("error", (error) => {
    clearTimeout(timer);
    connection.destroy();
    reject(new Error(`${what}: ${error.message}`));
  });
  connection.write(side.pipelined === true ? requests.join("") : (requests[0] ?? ""));
  return promise;
}

function rawGet(target: string, extra = ""): string {
  return `GET ${target} HTTP/1.1\r\nHost: dispatch\r\n${extra}Connection: close\r\n\r\n`;
}

function keptGet(target: string): string {
  return `GET ${target} HTTP/1.1\r\nHost: dispatch\r\n\r\n`;
}

function refusalOf(answer: Answer): { readonly code: string; readonly error: string } {
  const text = answer.body.toString("utf8");
  let parsed: unknown;
  try {
    parsed = JSON.parse(text);
  } catch {
    throw new Error(
      `the ${answer.status} answer is not JSON: ${JSON.stringify(text.slice(0, 300))}`
    );
  }
  if (
    parsed === null ||
    typeof parsed !== "object" ||
    !("code" in parsed) ||
    !("error" in parsed)
  ) {
    throw new Error(`the ${answer.status} answer holds no {code, error}: ${text.slice(0, 300)}`);
  }
  return { code: String(parsed.code), error: String(parsed.error) };
}

function namedCommands(text: string): string[] {
  return [...text.matchAll(new RegExp(`\\bdispatch (${commandNamePattern(" ")})`, "g"))]
    .map((match) => match[1] ?? "")
    .filter((word) => COMMANDS.has(word));
}

function jwtPart(compact: string, index: number): Record<string, unknown> {
  const part = compact.split(".")[index] ?? "";
  const parsed: unknown = JSON.parse(Buffer.from(part, "base64url").toString("utf8") || "{}");
  return parsed !== null && typeof parsed === "object" ? { ...parsed } : {};
}

function accessTokenHash(token: string): string {
  return createHash("sha256").update(token).digest("base64url");
}

type BrokerAnswer =
  | { readonly kind: "token"; readonly seconds: number }
  | { readonly kind: "unavailable" }
  | { readonly kind: "refused" };

interface BrokerTrade {
  readonly form: URLSearchParams;
  readonly jwk: unknown;
  readonly status: number;
  readonly token: string | undefined;
  readonly at: number;
}

function standInBroker(first: BrokerAnswer) {
  const broker = {
    url: "",
    answer: first,
    trades: [] as BrokerTrade[],
    tokens: (): string[] =>
      broker.trades.flatMap((trade) => (trade.token === undefined ? [] : [trade.token])),
  };
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: async (request) => {
      const form = new URLSearchParams(await request.text());
      const jwk = jwtPart(request.headers.get("DPoP") ?? "", 0)["jwk"];
      const answer = broker.answer;
      if (answer.kind === "unavailable") {
        broker.trades.push({ form, jwk, status: 503, token: undefined, at: Date.now() });
        return Response.json({ error: "temporarily_unavailable" }, { status: 503 });
      }
      if (answer.kind === "refused") {
        broker.trades.push({ form, jwk, status: 400, token: undefined, at: Date.now() });
        return Response.json(
          { error: "invalid_grant", error_description: BROKER_REFUSAL },
          { status: 400 }
        );
      }
      const minted = fixtureSecret("access");
      broker.trades.push({ form, jwk, status: 200, token: minted, at: Date.now() });
      return Response.json({
        access_token: minted,
        issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
        token_type: "DPoP",
        expires_in: answer.seconds,
        credential_id: "cred-1",
      });
    },
  });
  servers.push(server);
  broker.url = `http://127.0.0.1:${server.port}`;
  return broker;
}

interface Received {
  readonly method: string;
  readonly path: string;
  readonly query: string;
  readonly headers: Readonly<Record<string, string>>;
  readonly body: Buffer;
}

interface Answered {
  readonly path: string;
  readonly headers: Readonly<Record<string, string>>;
}

function jsonAnswer(value: unknown, status = 200, headers: Record<string, string> = {}): Response {
  const text = JSON.stringify(value);
  return new Response(text, {
    status,
    headers: {
      "Content-Type": "application/json",
      "Content-Length": String(Buffer.byteLength(text)),
      "X-Dispatch-Test": "kept",
      ...headers,
    },
  });
}

const ISSUES = [{ key: "DSP-1", title: "Native workspace", status: "in_progress" }];
const METRICS = `# HELP dispatch_requests_total Requests served by Dispatch.
# TYPE dispatch_requests_total counter
dispatch_requests_total 7
`;
const FORBIDDEN = {
  code: "PROJECT_SCOPE",
  error: "this request's credential may not read issue DSP-403",
};
const NOT_FOUND = { code: "NOT_FOUND", error: "issue DSP-404 not found" };

function standInDispatch() {
  const received: Received[] = [];
  const answered: Answered[] = [];
  const blob = randomBytes(BLOB_BYTES);
  const deadPresented: string[] = [];
  let url = "";
  const answerTo = (method: string, path: string, headers: Record<string, string>): Response => {
    if (path === DEAD_FIRST) {
      const token = (headers["authorization"] ?? "").replace(/^DPoP /, "");
      deadPresented.push(token);
      if (deadPresented.length === 1 || token === deadPresented[0]) {
        return Response.json(DEAD, { status: 401 });
      }
      return jsonAnswer({ served: true });
    }
    if (path === "/api/v1/ambiguous-401") {
      return new Response(AMBIGUOUS_401, {
        status: 401,
        headers: { "Content-Type": "application/json" },
      });
    }
    if (method === "POST" && [COMMENTS, COMMENTS_V1, COMMENTS_FLAT].includes(path)) {
      return jsonAnswer({ comment: { id: "c-1", issue_key: "DSP-1" } }, 201, {
        "Idempotency-Key": headers["idempotency-key"] ?? "",
      });
    }
    if (method === "GET" && path === "/metrics") {
      return new Response(METRICS, {
        headers: {
          "Content-Type": "text/plain; version=0.0.4; charset=utf-8",
          "X-Dispatch-Test": "kept",
        },
      });
    }
    if (path === "/api/v1/issues") return jsonAnswer(ISSUES);
    if (path === BLOB_PATH) {
      return new Response(blob, {
        headers: {
          "Content-Type": "application/octet-stream",
          "Content-Length": String(blob.length),
          "Content-Disposition": 'attachment; filename="blob.bin"',
          ETag: '"v1"',
          "X-Dispatch-Test": "kept",
        },
      });
    }
    if (path === "/api/v1/moved") {
      return new Response(null, {
        status: 302,
        headers: { Location: "http://elsewhere.invalid/x" },
      });
    }
    if (path === "/api/v1/moved-here") {
      return new Response(null, { status: 302, headers: { Location: `${url}/api/v1/issues` } });
    }
    if (path === "/api/v1/issues/DSP-403") return jsonAnswer(FORBIDDEN, 403);
    if (path === "/api/v1/issues/DSP-404") return jsonAnswer(NOT_FOUND, 404);
    return jsonAnswer({ code: "NOT_FOUND", error: `no route for ${method} ${path}` }, 404);
  };
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: async (request) => {
      const { pathname, search } = new URL(request.url);
      const headers = Object.fromEntries(request.headers.entries());
      received.push({
        method: request.method,
        path: pathname,
        query: search,
        headers,
        body: Buffer.from(await request.arrayBuffer()),
      });
      const answer = answerTo(request.method, pathname, headers);
      answered.push({ path: pathname, headers: Object.fromEntries(answer.headers.entries()) });
      return answer;
    },
  });
  servers.push(server);
  url = `http://127.0.0.1:${server.port}`;
  return { url, port: server.port, received, answered, blob };
}

function onTheWire(
  statusLine: string,
  headerLines: readonly string[],
  body: Buffer | string = ""
): Buffer {
  const head = [statusLine, ...headerLines, "Connection: close", "", ""].join("\r\n");
  return Buffer.concat([Buffer.from(head, "latin1"), Buffer.from(body)]);
}

type Gate =
  | { readonly toolRead: Buffer | string }
  | { readonly asked: string }
  | { readonly ended: string }
  | { readonly headedQueued: string }
  | { readonly destroyedQueued: string }
  | { readonly hungUp: true };

type Step = Buffer | string | number | Gate;

async function rawDispatch(answers: Readonly<Record<string, readonly Step[]>>) {
  const targets: string[] = [];
  const ended = new Map<string, number>();
  const cutShort: string[] = [];
  const closings: Promise<void>[] = [];
  const sockets = new Set<Socket>();
  const closedTargets = new Set<string>();
  const passed = (socket: Socket, gate: Gate): Promise<void> => {
    const { promise, resolve } = Promise.withResolvers<void>();
    const check = () => {
      const holds =
        socket.destroyed ||
        ("toolRead" in gate
          ? toolRead.bytes.includes(gate.toolRead)
          : "asked" in gate
            ? targets.includes(gate.asked)
            : "ended" in gate
              ? closedTargets.has(gate.ended)
              : "headedQueued" in gate
                ? queued.headed.has(gate.headedQueued)
                : "destroyedQueued" in gate && queued.destroyed.has(gate.destroyedQueued));
      if (!holds) return;
      toolRead.watchers.delete(check);
      resolve();
    };
    toolRead.watchers.add(check);
    check();
    return promise;
  };
  const write = async (socket: Socket, steps: readonly Step[]): Promise<void> => {
    for (const step of steps) {
      if (socket.destroyed) return;
      if (typeof step === "number") await Bun.sleep(step);
      else if (typeof step === "string" || Buffer.isBuffer(step)) socket.write(step);
      else await passed(socket, step);
    }
  };
  const server = createServer((socket) => {
    sockets.add(socket);
    socket.on("error", () => undefined);
    const closing = Promise.withResolvers<void>();
    closings.push(closing.promise);
    let head = Buffer.alloc(0);
    let target: string | undefined;
    let done = false;
    socket.on("close", () => {
      if (target !== undefined && !done) cutShort.push(target);
      if (target !== undefined) closedTargets.add(target);
      closing.resolve();
      for (const watcher of [...toolRead.watchers]) watcher();
    });
    socket.on("data", (chunk: Buffer) => {
      if (target !== undefined) return;
      head = Buffer.concat([head, chunk]);
      const end = head.indexOf("\r\n\r\n");
      if (end < 0) return;
      const asked = head.subarray(0, end).toString("latin1").split(" ")[1] ?? "";
      target = asked;
      targets.push(asked);
      const writing = write(socket, answers[asked] ?? []);
      for (const watcher of [...toolRead.watchers]) watcher();
      void writing.then(() => {
        if (socket.destroyed) return;
        done = true;
        ended.set(asked, Date.now());
        socket.end();
      });
    });
  });
  const listening = Promise.withResolvers<void>();
  server.once("error", listening.reject);
  server.listen(0, "127.0.0.1", () => listening.resolve());
  await listening.promise;
  servers.push({
    stop: () => {
      server.close();
      for (const socket of sockets) socket.destroy();
    },
  });
  const address = server.address();
  const port = address !== null && typeof address === "object" ? address.port : 0;
  const closed = async (): Promise<void> => {
    await Promise.all(closings);
  };
  return { url: `http://127.0.0.1:${port}`, targets, ended, cutShort, closed };
}

function unreachableUrl(): string {
  const gone = Bun.serve({ port: 0, hostname: "127.0.0.1", fetch: () => new Response("") });
  const url = `http://127.0.0.1:${gone.port}`;
  gone.stop(true);
  return url;
}

function leftBehindSocket(path: string): void {
  Bun.spawnSync(
    [
      process.execPath,
      "-e",
      'require("node:net").createServer().listen(process.argv[1], () => process.kill(process.pid, "SIGKILL"))',
      path,
    ],
    { timeout: 10_000 }
  );
  if (!lstatSync(path).isSocket()) throw new Error(`no socket was left at ${path}`);
}

test("makes its socket at the path it is given, with mode 0600", async () => {
  useRowGuard(15_000);
  const broker = standInBroker({ kind: "token", seconds: 3600 });
  const dispatch = standInDispatch();
  const run = await startedProxy(podProxyEnvironment(broker.url, dispatch.url));

  const made = lstatSync(run.socket);
  expect(made.isSocket()).toBe(true);
  expect((made.mode & 0o777).toString(8)).toBe("600");

  const { code } = await finish(run);
  expect(code).toBe(0);
  expect(existsSync(run.socket)).toBe(false);
}, 15_000);

test("refuses a socket path that exists, a regular file and a socket a killed proxy left, with exit 2, and runs no command", async () => {
  useRowGuard(15_000);
  const broker = standInBroker({ kind: "token", seconds: 3600 });
  const dispatch = standInDispatch();
  const env = podProxyEnvironment(broker.url, dispatch.url);
  const file = socketPath();
  writeFileSync(file, "kept\n");
  const left = socketPath();
  leftBehindSocket(left);

  for (const [what, path] of [
    ["a regular file", file],
    ["a socket a killed proxy left", left],
  ] as const) {
    const marker = join(makeDirectory(), "ran");
    const { code, stdout, stderr } = await ran(
      ["proxy", "--socket", path, "--", "touch", marker],
      env
    );
    expect({ what, code, stdout }).toEqual({ what, code: 2, stdout: "" });
    expect(existsSync(marker), what).toBe(false);
    expect(stderr, what).toContain(path);
  }
  expect(readFileSync(file, "utf-8")).toBe("kept\n");
  expect(lstatSync(left).isSocket()).toBe(true);
  expect(dispatch.received).toEqual([]);
}, 15_000);

test("exits 2, runs no command and names the cause", async () => {
  useRowGuard(20_000);
  const broker = standInBroker({ kind: "token", seconds: 3600 });
  const refusing = standInBroker({ kind: "refused" });
  const dispatch = standInDispatch();
  const pod = podProxyEnvironment(broker.url, dispatch.url);
  const tokenFile = join(makeDirectory(), "dispatch-token");
  writeFileSync(tokenFile, `${fixtureSecret("dsp")}\n`, { mode: 0o600 });
  const causes: readonly (readonly [string, Environment, string])[] = [
    [
      "no DISPATCH_TOKEN_BROKER",
      { ...pod, DISPATCH_TOKEN_BROKER: undefined },
      "DISPATCH_TOKEN_BROKER",
    ],
    ["DISPATCH_TOKEN_BROKER empty", { ...pod, DISPATCH_TOKEN_BROKER: "" }, "DISPATCH_TOKEN_BROKER"],
    [
      "a DISPATCH_TOKEN_FILE and no DISPATCH_TOKEN_BROKER",
      { ...pod, DISPATCH_TOKEN_BROKER: undefined, DISPATCH_TOKEN_FILE: tokenFile },
      "DISPATCH_TOKEN_BROKER",
    ],
    ["no DISPATCH_HOST", { ...pod, DISPATCH_HOST: undefined }, "DISPATCH_HOST"],
    ["no DISPATCH_SESSION_ID", { ...pod, DISPATCH_SESSION_ID: undefined }, "DISPATCH_SESSION_ID"],
    [
      "no AGENT_SECRETS_URL, so Dispatch is off",
      { ...pod, AGENT_SECRETS_URL: undefined },
      "AGENT_SECRETS_URL",
    ],
    [
      "a first trade the broker refuses for good",
      podProxyEnvironment(refusing.url, dispatch.url),
      BROKER_REFUSAL,
    ],
  ];

  for (const [what, env, cause] of causes) {
    const socket = socketPath();
    const marker = join(makeDirectory(), "ran");
    const { code, stdout, stderr } = await ran(
      ["proxy", "--socket", socket, "--", "touch", marker],
      env
    );
    expect({ what, code, stdout }).toEqual({ what, code: 2, stdout: "" });
    expect(stderr, what).toContain(cause);
    expect(existsSync(marker), what).toBe(false);
    expect(existsSync(socket), what).toBe(false);
  }
  expect(broker.trades).toEqual([]);
  expect(refusing.trades.length).toBeGreaterThan(0);
  expect(dispatch.received).toEqual([]);
}, 20_000);

test("checkout warnings stay on stderr before a proxy configuration refusal", async () => {
  const broker = standInBroker({ kind: "token", seconds: 3600 });
  const dispatch = standInDispatch();
  const pod = podProxyEnvironment(broker.url, dispatch.url);
  const old = join(stateDir, ".opencode", "envoy.json");
  mkdirSync(dirname(old), { recursive: true });
  writeFileSync(old, "{}");
  const socket = socketPath();
  const home = makeDirectory("home");
  const chosen = join(home, "envoy.json");
  writeFileSync(chosen, JSON.stringify({ dispatch: { enabled: false } }));
  const { code, stdout, stderr } = await ran(["proxy", "--socket", socket, "--", "true"], {
    ...pod,
    DISPATCH_URL: undefined,
    ENVOY_CONFIG_FILE: chosen,
    HOME: home,
  });

  expect(code, stderr).toBe(2);
  expect(stdout).toBe("");
  expect(stderr).toStartWith(`dispatch: warning: ${old} is not read: mkdir -p `);
  const problem = `dispatch: ${chosen} sets dispatch.enabled to false: Dispatch is off`;
  expect(stderr.split("\n")).toEqual([
    expect.stringMatching(/^dispatch: warning: /),
    problem,
    exitLine(0, 0, 0),
    "",
  ]);
  expect(stderr.split("\n")[1]).not.toStartWith("dispatch: warning: ");
  expect(cliRefusals(stderr)).toEqual([{ line: problem, command: null }]);
  expect(existsSync(socket)).toBe(false);
  expect(broker.trades).toEqual([]);
  expect(dispatch.received).toEqual([]);
});

test("trades once for 500 requests under a token that lives an hour, for the session DISPATCH_SESSION_ID names, and counts them in its exit line", async () => {
  useRowGuard(30_000);
  const broker = stubBroker(3600);
  const dispatch = standInDispatch();
  const run = await startedProxy(podProxyEnvironment(broker.url, dispatch.url));

  const statuses: number[] = [];
  for (let batch = 0; batch < 20; batch += 1) {
    const answers = await Promise.all(
      Array.from({ length: 25 }, (_, index) =>
        viaSocket(run.socket, `/api/v1/issues?page=${batch * 25 + index}`)
      )
    );
    statuses.push(...answers.map((answer) => answer.status));
  }

  expect(statuses).toEqual(Array.from({ length: 500 }, () => 200));
  expect(broker.trades).toHaveLength(1);
  expect(broker.trades[0]?.form.get("session")).toBe(SESSION);
  expect(dispatch.received).toHaveLength(500);
  const token = broker.trades[0]?.token ?? "no trade";
  expect(new Set(dispatch.received.map((asked) => asked.headers["authorization"]))).toEqual(
    new Set([`DPoP ${token}`])
  );
  const jtis = dispatch.received.map((asked) => jwtPart(asked.headers["dpop"] ?? "", 1)["jti"]);
  expect(new Set(jtis).size).toBe(500);

  const { code, stderr } = await finish(run);
  expect(code).toBe(0);
  expect(lastLine(stderr)).toBe(exitLine(500, 1, 0));
}, 30_000);

test("sends a GET under /api/ with its method, path, query and end-to-end headers, the broker token and a new proof in place of the tool's, no Host or hop-by-hop header, and Accept-Encoding: identity", async () => {
  useRowGuard(15_000);
  const broker = standInBroker({ kind: "token", seconds: 3600 });
  const dispatch = standInDispatch();
  const run = await startedProxy(podProxyEnvironment(broker.url, dispatch.url));
  const toolBearer = fixtureSecret("tool");
  const toolProof = fixtureSecret("proof");
  const proxyBasic = fixtureSecret("basic");

  const answer = await rawRequest(
    run.socket,
    [
      "GET /api/v1/issues?project=DSP&limit=2 HTTP/1.1",
      "Host: dispatch.example",
      "Connection: close, X-Hop",
      "X-Hop: dropped",
      "Keep-Alive: timeout=5",
      "Proxy-Connection: keep-alive",
      `Proxy-Authorization: Basic ${proxyBasic}`,
      "TE: trailers",
      "Trailer: X-Trail",
      `Authorization: Bearer ${toolBearer}`,
      `DPoP: ${toolProof}`,
      "Accept-Encoding: gzip, br",
      "Accept: application/json",
      "User-Agent: work-cost/1",
      "X-Tool-Header: kept",
      'If-None-Match: "v0"',
      "",
      "",
    ].join("\r\n")
  );
  const again = await viaSocket(run.socket, "/api/v1/issues?project=DSP");

  expect(answer.status).toBe(200);
  expect(JSON.parse(answer.body.toString("utf8"))).toEqual(ISSUES);
  expect(answer.headers["x-dispatch-test"]).toBe("kept");
  expect(again.status).toBe(200);
  expect(dispatch.received).toHaveLength(2);
  const [asked, second] = dispatch.received;
  const token = broker.tokens()[0] ?? "no trade";
  expect(asked?.method).toBe("GET");
  expect(asked?.path).toBe("/api/v1/issues");
  expect(asked?.query).toBe("?project=DSP&limit=2");
  const headers = asked?.headers ?? {};
  expect(headers["accept"]).toBe("application/json");
  expect(headers["user-agent"]).toBe("work-cost/1");
  expect(headers["x-tool-header"]).toBe("kept");
  expect(headers["if-none-match"]).toBe('"v0"');
  expect(headers["accept-encoding"]).toBe("identity");
  expect(headers["authorization"]).toBe(`DPoP ${token}`);
  const proof = headers["dpop"] ?? "";
  expect(proof).not.toBe(toolProof);
  expect(jwtPart(proof, 0)["jwk"]).toEqual(broker.trades[0]?.jwk);
  const claims = jwtPart(proof, 1);
  expect(claims["htm"]).toBe("GET");
  expect(claims["htu"]).toBe(`${dispatch.url}/api/v1/issues`);
  expect(claims["ath"]).toBe(accessTokenHash(token));
  expect(typeof claims["jti"]).toBe("string");
  expect(jwtPart(second?.headers["dpop"] ?? "", 1)["jti"]).not.toBe(claims["jti"]);
  expect(headers["host"]).toBe(`127.0.0.1:${dispatch.port}`);
  for (const name of [
    "x-hop",
    "keep-alive",
    "proxy-connection",
    "proxy-authorization",
    "te",
    "trailer",
  ]) {
    expect(headers[name], name).toBeUndefined();
  }
  expect((headers["connection"] ?? "").toLowerCase()).not.toContain("x-hop");
  const sent = JSON.stringify(dispatch.received.map((request) => request.headers));
  for (const secret of [toolBearer, toolProof, proxyBasic]) expect(sent).not.toContain(secret);
  expect(broker.trades[0]?.form.get("session")).toBe(SESSION);

  expect((await finish(run)).code).toBe(0);
}, 15_000);

test("sends GET /metrics, with and without a query, with the broker token and a new proof for /metrics, and gives back Dispatch's answer unchanged", async () => {
  const broker = standInBroker({ kind: "token", seconds: 3600 });
  const dispatch = standInDispatch();
  const run = await startedProxy(podProxyEnvironment(broker.url, dispatch.url));
  const query = "?name[]=dispatch_requests_total";

  for (const search of ["", query]) {
    const answer = await rawRequest(run.socket, rawGet(`/metrics${search}`));
    expect(answer.status).toBe(200);
    expect(answer.body).toEqual(Buffer.from(METRICS));
    expect(answer.headers["content-type"]).toBe("text/plain; version=0.0.4; charset=utf-8");
    expect(answer.headers["x-dispatch-test"]).toBe("kept");
  }

  expect(dispatch.received.map((asked) => [asked.method, asked.path, asked.query])).toEqual([
    ["GET", "/metrics", ""],
    ["GET", "/metrics", query],
  ]);
  const token = broker.tokens()[0] ?? "no trade";
  const jtis = dispatch.received.map((asked) => {
    expect(asked.headers["authorization"]).toBe(`DPoP ${token}`);
    const claims = jwtPart(asked.headers["dpop"] ?? "", 1);
    expect(claims["htm"]).toBe("GET");
    expect(claims["htu"]).toBe(`${dispatch.url}/metrics`);
    expect(claims["ath"]).toBe(accessTokenHash(token));
    expect(typeof claims["jti"]).toBe("string");
    return claims["jti"];
  });
  expect(jtis[0]).not.toBe(jtis[1]);
  expect((await finish(run)).code).toBe(0);
});

test("names the command in the User-Agent of a request whose tool names none, and sends a tool's own on", async () => {
  useRowGuard(15_000);
  const broker = standInBroker({ kind: "token", seconds: 3600 });
  const dispatch = standInDispatch();
  const run = await startedProxy(
    podProxyEnvironment(broker.url, dispatch.url),
    "dispatch/1.2.3 (omp)"
  );

  const unnamed = await rawRequest(
    run.socket,
    ["GET /api/v1/issues HTTP/1.1", "Host: dispatch.example", "Connection: close", "", ""].join(
      "\r\n"
    )
  );
  const named = await rawRequest(
    run.socket,
    [
      "GET /api/v1/issues HTTP/1.1",
      "Host: dispatch.example",
      "Connection: close",
      "User-Agent: work-cost/1",
      "",
      "",
    ].join("\r\n")
  );

  expect(unnamed.status).toBe(200);
  expect(named.status).toBe(200);
  expect(dispatch.received.map((request) => request.headers["user-agent"])).toEqual([
    "dispatch/1.2.3 (omp)",
    "work-cost/1",
  ]);
  expect((await finish(run)).code).toBe(0);
}, 15_000);

test("sends a comment POST that carries an Idempotency-Key, with its body and that header", async () => {
  useRowGuard(15_000);
  const broker = standInBroker({ kind: "token", seconds: 3600 });
  const dispatch = standInDispatch();
  const run = await startedProxy(podProxyEnvironment(broker.url, dispatch.url));
  const paths = [COMMENTS, COMMENTS_V1, COMMENTS_FLAT];
  const keys = paths.map(() => randomUUID());
  const body = JSON.stringify({
    body: "Shipped, café 😀.",
    actor: { kind: "session", id: SESSION },
  });

  const answers: Answer[] = [];
  for (const [index, key] of keys.entries()) {
    answers.push(
      await viaSocket(run.socket, paths[index] ?? "", {
        method: "POST",
        headers: {
          "Content-Type": "application/json",
          "Idempotency-Key": key,
          Authorization: `Bearer ${fixtureSecret("tool")}`,
        },
        body,
      })
    );
  }

  expect(answers.map((answer) => answer.status)).toEqual([201, 201, 201]);
  expect(answers.map((answer) => answer.headers["idempotency-key"])).toEqual(keys);
  expect(JSON.parse(answers[0]?.body.toString("utf8") ?? "")).toEqual({
    comment: { id: "c-1", issue_key: "DSP-1" },
  });
  const token = broker.tokens()[0] ?? "no trade";
  expect(dispatch.received.map((asked) => [asked.method, asked.path])).toEqual([
    ["POST", COMMENTS],
    ["POST", COMMENTS_V1],
    ["POST", COMMENTS_FLAT],
  ]);
  for (const [index, asked] of dispatch.received.entries()) {
    expect(asked.body.equals(Buffer.from(body))).toBe(true);
    expect(asked.headers["idempotency-key"]).toBe(keys[index] ?? "");
    expect(asked.headers["content-type"]).toBe("application/json");
    expect(asked.headers["authorization"]).toBe(`DPoP ${token}`);
    const claims = jwtPart(asked.headers["dpop"] ?? "", 1);
    expect(claims["htm"]).toBe("POST");
    expect(claims["htu"]).toBe(`${dispatch.url}${paths[index]}`);
    expect(claims["ath"]).toBe(accessTokenHash(token));
  }
  const jtis = dispatch.received.map((asked) => jwtPart(asked.headers["dpop"] ?? "", 1)["jti"]);
  expect(new Set(jtis).size).toBe(3);

  expect((await finish(run)).code).toBe(0);
}, 15_000);

test("refuses a target in absolute form and one that starts with // with 400 PROXY_TARGET_REFUSED, and sends nothing", async () => {
  useRowGuard(15_000);
  const broker = standInBroker({ kind: "token", seconds: 3600 });
  const dispatch = standInDispatch();
  const elsewhere = standInDispatch();
  const run = await startedProxy(podProxyEnvironment(broker.url, dispatch.url));
  const body = JSON.stringify({ body: "To the wrong host." });
  const elsewhereHost = `127.0.0.1:${elsewhere.port}`;

  const targets = [
    `GET ${dispatch.url}/api/v1/issues HTTP/1.1\r\nHost: 127.0.0.1:${dispatch.port}\r\nConnection: close\r\n\r\n`,
    `GET ${elsewhere.url}/api/v1/issues HTTP/1.1\r\nHost: ${elsewhereHost}\r\nConnection: close\r\n\r\n`,
    rawGet(`//${elsewhereHost}/api/v1/issues`),
    rawGet("//evil.example/api/v1/issues"),
    [
      `POST ${elsewhere.url}${COMMENTS} HTTP/1.1`,
      `Host: ${elsewhereHost}`,
      "Content-Type: application/json",
      `Idempotency-Key: ${randomUUID()}`,
      `Content-Length: ${Buffer.byteLength(body)}`,
      "Connection: close",
      "",
      body,
    ].join("\r\n"),
    [
      `POST //${elsewhereHost}${COMMENTS} HTTP/1.1`,
      "Host: dispatch",
      "Content-Type: application/json",
      `Idempotency-Key: ${randomUUID()}`,
      `Content-Length: ${Buffer.byteLength(body)}`,
      "Connection: close",
      "",
      body,
    ].join("\r\n"),
  ];
  for (const request of targets) {
    const line = request.slice(0, request.indexOf("\r\n"));
    const answer = await rawRequest(run.socket, request);
    expect({ line, status: answer.status }).toEqual({ line, status: 400 });
    expect(answer.headers["content-type"] ?? "", line).toStartWith("application/json");
    const { code, error } = refusalOf(answer);
    expect({ line, code }).toEqual({ line, code: "PROXY_TARGET_REFUSED" });
    expect(error.length, line).toBeGreaterThan(0);
  }

  expect(dispatch.received).toEqual([]);
  expect(elsewhere.received).toEqual([]);
  expect((await finish(run)).code).toBe(0);
}, 15_000);

function routedPath(path: string): string {
  return posix.normalize(decodeURIComponent(path));
}

test("sends no request whose target names a route its raw form does not: a # and a percent-encoded slash, in each case", async () => {
  useRowGuard(15_000);
  const broker = standInBroker({ kind: "token", seconds: 3600 });
  const dispatch = standInDispatch();
  const run = await startedProxy(podProxyEnvironment(broker.url, dispatch.url));
  const body = JSON.stringify({ body: "Posted under a target that names another route." });

  const hashed = "/api/v1/issues/DSP-1#/comments";
  const requests = [
    [
      `POST ${hashed} HTTP/1.1`,
      "Host: dispatch",
      "Content-Type: application/json",
      `Idempotency-Key: ${randomUUID()}`,
      `Content-Length: ${Buffer.byteLength(body)}`,
      "Connection: close",
      "",
      body,
    ].join("\r\n"),
    rawGet("/api/%2F..%2F..%2Fassets/app.js"),
    rawGet("/api/%2f..%2f..%2fassets/app.js"),
    rawGet("/api/%2F..%2f..%2Fassets/app.js"),
    rawGet("/api/..%2Fmetrics"),
    rawGet("/api/v1/..%2F..%2Fmetrics"),
    rawGet("/api/%2e%2e%2fmetrics"),
  ];
  for (const request of requests) await rawRequest(run.socket, request);

  const outside = dispatch.received
    .filter((asked) =>
      asked.method === "POST"
        ? !/^\/api\/v[12]\/issues\/[^/]+\/comments$/.test(asked.path)
        : !routedPath(asked.path).startsWith("/api/")
    )
    .map((asked) => `${asked.method} ${asked.path} (served at ${routedPath(asked.path)})`);
  expect(outside).toEqual([]);
  expect((await finish(run)).code).toBe(0);
}, 15_000);

test("sends each target under the path of the Dispatch URL to that server, an @ and a // as data, and refuses a #, a percent-encoded / or \\ and a control character with 405 PROXY_METHOD_REFUSED", async () => {
  useRowGuard(15_000);
  const broker = standInBroker({ kind: "token", seconds: 3600 });
  const dispatch = standInDispatch();
  const run = await startedProxy(podProxyEnvironment(broker.url, `${dispatch.url}/dispatch`));
  const body = JSON.stringify({ body: "Posted under the path of the Dispatch URL." });
  function keyedComment(target: string): string {
    return [
      `POST ${target} HTTP/1.1`,
      "Host: dispatch",
      "Content-Type: application/json",
      `Idempotency-Key: ${randomUUID()}`,
      `Content-Length: ${Buffer.byteLength(body)}`,
      "Connection: close",
      "",
      body,
    ].join("\r\n");
  }

  const sent = [
    rawGet("/api/v1/issues?project=DSP&q=a%2Fb"),
    rawGet("/api/@evil.example/v1?next=//evil.example/x&at=user@evil.example"),
    rawGet("/metrics"),
    rawGet(SOURCE_MAP),
    keyedComment(COMMENTS),
    keyedComment(COMMENTS_V1),
  ];
  for (const request of sent) {
    expect(refusalOf(await rawRequest(run.socket, request)).code).toBe("NOT_FOUND");
  }
  expect(dispatch.received.map((asked) => [asked.method, asked.path, asked.query])).toEqual([
    ["GET", "/dispatch/api/v1/issues", "?project=DSP&q=a%2Fb"],
    ["GET", "/dispatch/api/@evil.example/v1", "?next=//evil.example/x&at=user@evil.example"],
    ["GET", "/dispatch/metrics", ""],
    ["GET", `/dispatch${SOURCE_MAP}`, ""],
    ["POST", `/dispatch${COMMENTS}`, ""],
    ["POST", `/dispatch${COMMENTS_V1}`, ""],
  ]);
  for (const asked of dispatch.received) {
    expect(asked.headers["host"]).toBe(`127.0.0.1:${dispatch.port}`);
    expect(jwtPart(asked.headers["dpop"] ?? "", 1)["htu"]).toBe(`${dispatch.url}${asked.path}`);
  }

  const refused = [
    rawGet("/api/v1/issues#"),
    rawGet("/api/v1/issues?project=DSP#top"),
    rawGet("/api/v1/issues%5CDSP-1"),
    rawGet("/api/v1/issues%5cDSP-1"),
    keyedComment("/api/v1/issues/DSP-1%2Fx/comments"),
    keyedComment("/api/v2/issues/DSP-1%2Fx/comments"),
    rawGet("/api/v1/is\tsues"),
    rawGet("/api/v1/issues\x7f"),
    rawGet("/api/v1/issues?project=DSP\x7f"),
  ];
  for (const request of refused) {
    const line = request.slice(0, request.indexOf("\r\n"));
    const answer = await rawRequest(run.socket, request);
    expect({ line, status: answer.status, code: refusalOf(answer).code }).toEqual({
      line,
      status: 405,
      code: "PROXY_METHOD_REFUSED",
    });
  }
  expect(dispatch.received).toHaveLength(sent.length);
  expect((await finish(run)).code).toBe(0);
}, 15_000);

test("gives back a 302 as it is and follows no redirect", async () => {
  useRowGuard(15_000);
  const broker = standInBroker({ kind: "token", seconds: 3600 });
  const dispatch = standInDispatch();
  const run = await startedProxy(podProxyEnvironment(broker.url, dispatch.url));

  const away = await viaSocket(run.socket, "/api/v1/moved");
  const here = await viaSocket(run.socket, "/api/v1/moved-here");

  expect(away.status).toBe(302);
  expect(away.headers["location"]).toBe("http://elsewhere.invalid/x");
  expect(here.status).toBe(302);
  expect(here.headers["location"]).toBe(`${dispatch.url}/api/v1/issues`);
  expect(dispatch.received.map((asked) => asked.path)).toEqual([
    "/api/v1/moved",
    "/api/v1/moved-here",
  ]);
  expect((await finish(run)).code).toBe(0);
}, 15_000);

test("gives back the status, the end-to-end headers and a binary body of 1 MiB and more with the same bytes", async () => {
  useRowGuard(15_000);
  const broker = standInBroker({ kind: "token", seconds: 3600 });
  const dispatch = standInDispatch();
  const run = await startedProxy(podProxyEnvironment(broker.url, dispatch.url));

  const blob = await viaSocket(run.socket, BLOB_PATH);
  expect(blob.status).toBe(200);
  expect(blob.headers["content-type"]).toBe("application/octet-stream");
  expect(blob.headers["content-disposition"]).toBe('attachment; filename="blob.bin"');
  expect(blob.headers["etag"]).toBe('"v1"');
  expect(blob.headers["x-dispatch-test"]).toBe("kept");
  expect(blob.body.length).toBe(BLOB_BYTES);
  expect(blob.body.equals(dispatch.blob)).toBe(true);

  const forbidden = await viaSocket(run.socket, "/api/v1/issues/DSP-403");
  expect(forbidden.status).toBe(403);
  expect(JSON.parse(forbidden.body.toString("utf8"))).toEqual(FORBIDDEN);
  expect(forbidden.headers["x-dispatch-test"]).toBe("kept");
  const missing = await viaSocket(run.socket, "/api/v1/issues/DSP-404");
  expect(missing.status).toBe(404);
  expect(JSON.parse(missing.body.toString("utf8"))).toEqual(NOT_FOUND);
  expect(dispatch.received.map((asked) => asked.path)).toEqual([
    BLOB_PATH,
    "/api/v1/issues/DSP-403",
    "/api/v1/issues/DSP-404",
  ]);
  expect((await finish(run)).code).toBe(0);
}, 15_000);

test("gives back Dispatch's Content-Length with a binary body and with its 403 and 404 refusals, unchunked", async () => {
  useRowGuard(15_000);
  const broker = standInBroker({ kind: "token", seconds: 3600 });
  const dispatch = standInDispatch();
  const run = await startedProxy(podProxyEnvironment(broker.url, dispatch.url));

  const paths = [BLOB_PATH, "/api/v1/issues/DSP-403", "/api/v1/issues/DSP-404"];
  const answers = new Map<string, Answer>();
  for (const path of paths) answers.set(path, await rawRequest(run.socket, rawGet(path)));

  expect(dispatch.answered.map((answered) => answered.path)).toEqual(paths);
  for (const { path, headers: sent } of dispatch.answered) {
    const answer = answers.get(path);
    expect(sent["content-length"], path).toBeDefined();
    expect(sent["content-encoding"], path).toBeUndefined();
    expect(answer?.headers["content-length"], path).toBe(sent["content-length"]);
    expect(answer?.headers["transfer-encoding"], path).toBeUndefined();
    expect(answer?.body.length, path).toBe(Number(sent["content-length"]));
  }
  expect(answers.get(BLOB_PATH)?.body.equals(dispatch.blob)).toBe(true);
  expect(JSON.parse(answers.get("/api/v1/issues/DSP-403")?.body.toString("utf8") ?? "")).toEqual(
    FORBIDDEN
  );
  expect(JSON.parse(answers.get("/api/v1/issues/DSP-404")?.body.toString("utf8") ?? "")).toEqual(
    NOT_FOUND
  );
  expect((await finish(run)).code).toBe(0);
}, 15_000);

interface Expected {
  readonly status: number;
  readonly length?: string;
  readonly chunked: boolean;
  readonly headers?: Readonly<Record<string, string>>;
  readonly body: Buffer | string;
  readonly cut: false | "exact" | "anyStart";
}

interface FramingRow {
  readonly name: string;
  readonly dispatch: Readonly<Record<string, readonly Step[]>>;
  readonly requests: readonly string[];
  readonly side?: ToolSide;
  readonly answers: readonly Expected[];
  readonly streamed?: string;
  readonly cutShort?: readonly string[];
}

const FRAMED = "/api/v1/issues";
const SLOW = "/api/v1/slow";
const SECOND = "/api/v1/second";
const NEXT = "/api/v1/next";

const LISTING = JSON.stringify(ISSUES);
const SECOND_BODY = JSON.stringify({ second: true });
const GZIP = gzipSync(LISTING);
const TEN_OF_100 = '[{"key":"D';
const MIB = 1024 * 1024;
const FIRST_64_KIB = randomBytes(64 * 1024);

function chunk(text: string): string {
  return `${Buffer.byteLength(text).toString(16)}\r\n${text}\r\n`;
}
const LAST_CHUNK = "0\r\n\r\n";

const LISTING_STEPS: readonly Step[] = [
  onTheWire(
    "HTTP/1.1 200 OK",
    ["Content-Type: application/json", `Content-Length: ${LISTING.length}`],
    LISTING
  ),
];

const SECOND_STEPS: readonly Step[] = [
  onTheWire("HTTP/1.1 200 OK", ["Content-Type: application/json", "Transfer-Encoding: chunked"]),
  chunk(SECOND_BODY) + LAST_CHUNK,
];

const SLOW_STEPS: readonly Step[] = [
  onTheWire("HTTP/1.1 200 OK", ["Content-Type: text/plain", "Content-Length: 15"]),
  { asked: FRAMED },
  "aaa",
  { toolRead: "aaa" },
  "bbb",
  { toolRead: "aaabbb" },
  "ccc",
  { destroyedQueued: FRAMED },
  "ddd",
  "eee",
];

const SLOW_STEPS_TO_CLOSE: readonly Step[] = [
  onTheWire("HTTP/1.1 200 OK", ["Content-Type: text/plain", "Content-Length: 15"]),
  { asked: FRAMED },
  "aaa",
  { toolRead: "aaa" },
  "bbb",
  { toolRead: "aaabbb" },
  "ccc",
  { ended: FRAMED },
  "ddd",
  "eee",
];

function longSteps(fill: string, hold?: Gate): readonly Step[] {
  return [
    onTheWire("HTTP/1.1 200 OK", ["Content-Type: text/plain", "Content-Length: 100000"]),
    fill.repeat(100),
    { toolRead: fill.repeat(100) },
    ...(hold === undefined ? [] : [hold]),
    fill.repeat(100),
    { hungUp: true },
  ];
}

function cutBeforeBody(statusLine: string, length: number): readonly Step[] {
  return [onTheWire(statusLine, ["Content-Type: application/json", `Content-Length: ${length}`])];
}

const JSON_401_CUT_AFTER_10: readonly Step[] = [
  onTheWire("HTTP/1.1 401 Unauthorized", ["Content-Type: application/json", "Content-Length: 100"]),
  TEN_OF_100,
  300,
];

const SECOND_ANSWER: Expected = { status: 200, chunked: true, body: SECOND_BODY, cut: false };
const SLOW_ANSWER: Expected = {
  status: 200,
  length: "15",
  chunked: false,
  body: "aaabbbcccdddeee",
  cut: false,
};
const JSON_TYPE = { "content-type": "application/json" };

function framingRows(): readonly FramingRow[] {
  return [
    {
      name: "a whole answer with Content-Length, on a connection that asks for a close",
      dispatch: { [FRAMED]: LISTING_STEPS },
      requests: [rawGet(FRAMED)],
      answers: [
        { status: 200, length: String(LISTING.length), chunked: false, body: LISTING, cut: false },
      ],
    },
    {
      name: "a whole answer with Content-Length, on a keep-alive connection, then a second request on it",
      dispatch: { [FRAMED]: LISTING_STEPS },
      requests: [keptGet(FRAMED), rawGet(SECOND)],
      answers: [
        { status: 200, length: String(LISTING.length), chunked: false, body: LISTING, cut: false },
        SECOND_ANSWER,
      ],
    },
    {
      name: "a chunked answer with its last chunk, on a keep-alive connection, then a second request on it",
      dispatch: {
        [FRAMED]: [
          onTheWire("HTTP/1.1 200 OK", ["Content-Type: text/plain", "Transfer-Encoding: chunked"]),
          chunk("hello "),
          { toolRead: "hello " },
          chunk("world"),
          LAST_CHUNK,
        ],
      },
      requests: [keptGet(FRAMED), rawGet(SECOND)],
      answers: [{ status: 200, chunked: true, body: "hello world", cut: false }, SECOND_ANSWER],
    },
    {
      name: "a gzip answer with Content-Length, on a connection that asks for a close",
      dispatch: {
        [FRAMED]: [
          onTheWire(
            "HTTP/1.1 200 OK",
            [
              "Content-Type: application/json",
              "Content-Encoding: gzip",
              `Content-Length: ${GZIP.length}`,
            ],
            GZIP
          ),
        ],
      },
      requests: [rawGet(FRAMED)],
      answers: [
        {
          status: 200,
          length: String(GZIP.length),
          chunked: false,
          headers: { "content-encoding": "gzip" },
          body: GZIP,
          cut: false,
        },
      ],
    },
    {
      name: "an answer with Content-Length beside Transfer-Encoding, on a keep-alive connection, then a second request on it",
      dispatch: {
        [FRAMED]: [
          onTheWire(
            "HTTP/1.1 200 OK",
            ["Content-Type: text/plain", "Content-Length: 5", "Transfer-Encoding: chunked"],
            chunk("hello world") + LAST_CHUNK
          ),
        ],
      },
      requests: [keptGet(FRAMED), rawGet(SECOND)],
      answers: [{ status: 200, chunked: true, body: "hello world", cut: false }, SECOND_ANSWER],
    },
    {
      name: "a 204, on a keep-alive connection, then a second request on it",
      dispatch: { [FRAMED]: [onTheWire("HTTP/1.1 204 No Content", ["X-Dispatch-Test: kept"])] },
      requests: [keptGet(FRAMED), rawGet(SECOND)],
      answers: [
        {
          status: 204,
          chunked: false,
          headers: { "x-dispatch-test": "kept" },
          body: "",
          cut: false,
        },
        SECOND_ANSWER,
      ],
    },
    {
      name: "a 304 with a Content-Length, on a keep-alive connection, then a second request on it",
      dispatch: {
        [FRAMED]: [onTheWire("HTTP/1.1 304 Not Modified", ['ETag: "v1"', "Content-Length: 11"])],
      },
      requests: [keptGet(FRAMED), rawGet(SECOND)],
      answers: [
        {
          status: 304,
          length: "11",
          chunked: false,
          headers: { etag: '"v1"' },
          body: "",
          cut: false,
        },
        SECOND_ANSWER,
      ],
    },
    {
      name: "a 503 cut before its first body byte, on a connection that asks for a close",
      dispatch: { [FRAMED]: cutBeforeBody("HTTP/1.1 503 Service Unavailable", 64) },
      requests: [rawGet(FRAMED)],
      answers: [
        { status: 503, length: "64", chunked: false, headers: JSON_TYPE, body: "", cut: "exact" },
      ],
    },
    {
      name: "a 503 cut before its first body byte, on a keep-alive connection",
      dispatch: { [FRAMED]: cutBeforeBody("HTTP/1.1 503 Service Unavailable", 64) },
      requests: [keptGet(FRAMED)],
      answers: [
        { status: 503, length: "64", chunked: false, headers: JSON_TYPE, body: "", cut: "exact" },
      ],
    },
    {
      name: "a 401 cut before its first body byte, on a connection that asks for a close",
      dispatch: { [FRAMED]: cutBeforeBody("HTTP/1.1 401 Unauthorized", 100) },
      requests: [rawGet(FRAMED)],
      answers: [
        { status: 401, length: "100", chunked: false, headers: JSON_TYPE, body: "", cut: "exact" },
      ],
    },
    {
      name: "a 401 cut before its first body byte, on a keep-alive connection",
      dispatch: { [FRAMED]: cutBeforeBody("HTTP/1.1 401 Unauthorized", 100) },
      requests: [keptGet(FRAMED)],
      answers: [
        { status: 401, length: "100", chunked: false, headers: JSON_TYPE, body: "", cut: "exact" },
      ],
    },
    {
      name: "a JSON 401 cut after 10 of its 100 bytes, on a connection that asks for a close",
      dispatch: { [FRAMED]: JSON_401_CUT_AFTER_10 },
      requests: [rawGet(FRAMED)],
      answers: [
        { status: 401, length: "100", chunked: false, headers: JSON_TYPE, body: "", cut: "exact" },
      ],
    },
    {
      name: "a JSON 401 cut after 10 of its 100 bytes, on a keep-alive connection",
      dispatch: { [FRAMED]: JSON_401_CUT_AFTER_10 },
      requests: [keptGet(FRAMED)],
      answers: [
        { status: 401, length: "100", chunked: false, headers: JSON_TYPE, body: "", cut: "exact" },
      ],
    },
    {
      name: "a 503 cut before its first body byte, pipelined behind a slow answer on the same connection",
      dispatch: {
        [SLOW]: SLOW_STEPS,
        [FRAMED]: cutBeforeBody("HTTP/1.1 503 Service Unavailable", 64),
      },
      requests: [keptGet(SLOW), keptGet(FRAMED)],
      side: { pipelined: true },
      answers: [SLOW_ANSWER],
    },
    {
      name: "an answer cut after 10 of its 100 bytes, on a connection that asks for a close",
      dispatch: {
        [FRAMED]: [
          onTheWire("HTTP/1.1 200 OK", ["Content-Type: application/json", "Content-Length: 100"]),
          TEN_OF_100,
          { toolRead: TEN_OF_100 },
        ],
      },
      requests: [rawGet(FRAMED)],
      answers: [{ status: 200, length: "100", chunked: false, body: TEN_OF_100, cut: "exact" }],
    },
    {
      name: "an answer cut after 10 of its 100 bytes, in the same read as its close, on a keep-alive connection",
      dispatch: {
        [FRAMED]: [
          onTheWire(
            "HTTP/1.1 200 OK",
            ["Content-Type: application/json", "Content-Length: 100"],
            TEN_OF_100
          ),
        ],
      },
      requests: [keptGet(FRAMED)],
      answers: [
        {
          status: 200,
          length: "100",
          chunked: false,
          body: TEN_OF_100,
          cut: "anyStart",
        },
      ],
    },
    {
      name: "a chunked answer with no last chunk, on a keep-alive connection",
      dispatch: {
        [FRAMED]: [
          onTheWire("HTTP/1.1 200 OK", ["Content-Type: text/plain", "Transfer-Encoding: chunked"]),
          chunk("hello "),
          { toolRead: "hello " },
        ],
      },
      requests: [keptGet(FRAMED)],
      answers: [{ status: 200, chunked: true, body: "hello ", cut: "exact" }],
    },
    {
      name: "SSE frames, then a drop, on a keep-alive connection",
      dispatch: {
        [FRAMED]: [
          onTheWire("HTTP/1.1 200 OK", [
            "Content-Type: text/event-stream",
            "Cache-Control: no-store",
            "Transfer-Encoding: chunked",
          ]),
          chunk("data: one\n\n"),
          { toolRead: "data: one\n\n" },
          chunk("data: two\n\n"),
          { toolRead: "data: two\n\n" },
          chunk("data: three\n\n"),
          { toolRead: "data: three\n\n" },
        ],
      },
      requests: [keptGet(FRAMED)],
      answers: [
        {
          status: 200,
          chunked: true,
          headers: { "content-type": "text/event-stream" },
          body: "data: one\n\ndata: two\n\ndata: three\n\n",
          cut: "exact",
        },
      ],
      streamed: "data: one\n\n",
    },
    {
      name: "a 1 MiB answer cut after 64 KiB, on a keep-alive connection",
      dispatch: {
        [FRAMED]: [
          onTheWire("HTTP/1.1 200 OK", [
            "Content-Type: application/octet-stream",
            `Content-Length: ${MIB}`,
          ]),
          FIRST_64_KIB,
          { toolRead: FIRST_64_KIB },
        ],
      },
      requests: [keptGet(FRAMED)],
      answers: [
        { status: 200, length: String(MIB), chunked: false, body: FIRST_64_KIB, cut: "exact" },
      ],
    },
    {
      name: "an answer cut after 10 of its 100 bytes, pipelined behind a slow answer on the same connection",
      dispatch: {
        [SLOW]: SLOW_STEPS,
        [FRAMED]: [
          onTheWire("HTTP/1.1 200 OK", ["Content-Type: application/json", "Content-Length: 100"]),
          TEN_OF_100,
          { toolRead: "aaabbb" },
        ],
      },
      requests: [keptGet(SLOW), keptGet(FRAMED)],
      side: { pipelined: true },
      answers: [SLOW_ANSWER],
    },
    {
      name: "a tool that hangs up mid-body, on a keep-alive connection",
      dispatch: { [FRAMED]: longSteps("x") },
      requests: [keptGet(FRAMED)],
      side: { hangUpAfter: 150 },
      answers: [
        { status: 200, length: "100000", chunked: false, body: "x".repeat(200), cut: "exact" },
      ],
      cutShort: [FRAMED],
    },
    {
      name: "a tool that hangs up mid-body of the first of two requests pipelined on one connection",
      dispatch: { [FRAMED]: longSteps("x", { headedQueued: NEXT }), [NEXT]: longSteps("y") },
      requests: [keptGet(FRAMED), keptGet(NEXT)],
      side: { pipelined: true, hangUpAfter: 150 },
      answers: [
        { status: 200, length: "100000", chunked: false, body: "x".repeat(200), cut: "exact" },
      ],
      cutShort: [FRAMED, NEXT],
    },
  ];
}

interface Seen {
  readonly status: number;
  readonly length: string | undefined;
  readonly chunked: boolean;
  readonly headers: Readonly<Record<string, string | undefined>>;
  readonly whole: boolean;
  readonly body: string;
}

function seenAs(
  seen: { readonly answer: Answer; readonly whole: boolean },
  expected?: Expected
): Seen {
  const { answer, whole } = seen;
  const rule = readRule(expected);
  return {
    status: answer.status,
    length: answer.headers["content-length"],
    chunked: (answer.headers["transfer-encoding"] ?? "").toLowerCase().includes("chunked"),
    headers: Object.fromEntries(
      Object.keys(expected?.headers ?? {}).map((name) => [name, answer.headers[name]])
    ),
    whole,
    body: rule.matches(answer.body)
      ? rule.body
      : `${answer.body.length} other bytes: ${JSON.stringify(answer.body.toString("latin1").slice(0, 120))}`,
  };
}

function expectedAs(expected: Expected): Seen {
  const rule = readRule(expected);
  return {
    status: expected.status,
    length: expected.length,
    chunked: expected.chunked,
    headers: { ...expected.headers },
    whole: rule.whole,
    body: rule.body,
  };
}

function readRule(expected?: Expected): {
  readonly whole: boolean;
  readonly body: string;
  readonly matches: (read: Buffer) => boolean;
} {
  const body = Buffer.from(expected?.body ?? "");
  switch (expected?.cut ?? false) {
    case false:
      return { whole: true, body: "Dispatch's body", matches: (read) => read.equals(body) };
    case "exact":
      return {
        whole: false,
        body: "the bytes the row expects before the cut",
        matches: (read) => read.equals(body),
      };
    case "anyStart":
      return {
        whole: false,
        body: "a start of the bytes the row expects before the cut",
        matches: (read) => body.subarray(0, read.length).equals(read),
      };
  }
}

for (const row of framingRows()) {
  test(`gives back each answer as Dispatch framed it, and a cut one as cut: ${row.name}`, async () => {
    useRowGuard(15_000);
    const broker = standInBroker({ kind: "token", seconds: 3600 });
    const dispatch = await rawDispatch({ [SECOND]: SECOND_STEPS, ...row.dispatch });
    const run = await startedProxy(podProxyEnvironment(broker.url, dispatch.url));

    const read = await untilClosed(run.socket, row.name, row.requests, row.side);
    expect(
      answersIn(read.bytes).map((seen, at) => seenAs(seen, row.answers[at])),
      row.name
    ).toEqual(row.answers.map(expectedAs));
    if (row.streamed !== undefined) {
      const droppedAt = dispatch.ended.get(FRAMED) ?? 0;
      const by = read.arrivals.filter((arrival) => arrival.at <= droppedAt).at(-1)?.total ?? 0;
      const before = answersIn(read.bytes.subarray(0, by))[0];
      const text = before?.answer.body.toString("latin1") ?? "";
      expect(text.startsWith(row.streamed), `${row.name}: before the drop, ${text}`).toBe(true);
    }

    const next = await untilClosed(run.socket, `${row.name}, then a new connection`, [
      rawGet(SECOND),
    ]);
    expect(
      answersIn(next.bytes).map((seen) => seenAs(seen, SECOND_ANSWER)),
      row.name
    ).toEqual([expectedAs(SECOND_ANSWER)]);

    await settled(`${row.name}: each connection to Dispatch closed`, dispatch.closed());
    expect([...dispatch.cutShort].sort(), row.name).toEqual([...(row.cutShort ?? [])].sort());
    expect([...dispatch.targets].sort(), row.name).toEqual(
      [...row.requests.map((request) => request.split(" ")[1] ?? ""), SECOND].sort()
    );
    const { code, stderr } = await finish(run);
    expect({ code, line: lastLine(stderr) }, row.name).toEqual({
      code: 0,
      line: exitLine(dispatch.targets.length, 1, 0),
    });
  }, 15_000);
}

test("drops a token Dispatch answers 401 BROKER_TOKEN_NOT_ACTIVE for, trades once more, sends the request once more, and counts r = 1", async () => {
  useRowGuard(15_000);
  const broker = standInBroker({ kind: "token", seconds: 3600 });
  const dispatch = standInDispatch();
  const run = await startedProxy(podProxyEnvironment(broker.url, dispatch.url));

  const answer = await viaSocket(run.socket, DEAD_FIRST);

  expect(answer.status).toBe(200);
  expect(JSON.parse(answer.body.toString("utf8"))).toEqual({ served: true });
  const tokens = broker.tokens();
  expect(tokens).toHaveLength(2);
  expect(dispatch.received.map((asked) => [asked.path, asked.headers["authorization"]])).toEqual([
    [DEAD_FIRST, `DPoP ${tokens[0]}`],
    [DEAD_FIRST, `DPoP ${tokens[1]}`],
  ]);
  const { code, stderr } = await finish(run);
  expect(code).toBe(0);
  expect(lastLine(stderr)).toBe(exitLine(2, 2, 1));
}, 15_000);

test("forwards an ambiguous 401 as received without trading a fresh token", async () => {
  useRowGuard(15_000);
  const broker = standInBroker({ kind: "token", seconds: 3600 });
  const dispatch = standInDispatch();
  const run = await startedProxy(podProxyEnvironment(broker.url, dispatch.url));

  const answer = await viaSocket(run.socket, "/api/v1/ambiguous-401");

  expect(answer.status).toBe(401);
  expect(answer.body.toString("utf8")).toBe(
    '{"code":"NO_IDENTITY","code":"BROKER_TOKEN_NOT_ACTIVE"}'
  );
  expect(dispatch.received).toHaveLength(1);
  expect(broker.tokens()).toHaveLength(1);
  expect((await finish(run)).code).toBe(0);
}, 15_000);

test("starts its command only once the socket accepts and its first trade is made, with DISPATCH_PROXY_SOCKET set", async () => {
  useRowGuard(15_000);
  const broker = standInBroker({ kind: "token", seconds: 3600 });
  const dispatch = standInDispatch();
  const dir = makeDirectory("command");
  const script = join(dir, "first-request.mjs");
  const report = join(dir, "report.json");
  writeFileSync(
    script,
    [
      'import { writeFileSync } from "node:fs";',
      'const socket = process.env.DISPATCH_PROXY_SOCKET ?? "";',
      'let status = "";',
      "try {",
      '  status = String((await fetch("http://dispatch/api/v1/issues", { unix: socket })).status);',
      "} catch (error) {",
      '  status = "no answer: " + String(error);',
      "}",
      "writeFileSync(process.argv[2], JSON.stringify({ socket, status }));",
      "",
    ].join("\n")
  );
  const socket = socketPath();
  const realSpawn = Bun.spawn;
  const atSpawn: { readonly trades: number; readonly socketMade: boolean }[] = [];
  const spawned = spyOn(Bun, "spawn").mockImplementation(((
    ...args: Parameters<typeof Bun.spawn>
  ) => {
    atSpawn.push({ trades: broker.trades.length, socketMade: existsSync(socket) });
    return realSpawn(...args);
  }) as typeof Bun.spawn);
  try {
    const run = launch(
      ["proxy", "--socket", socket, "--", process.execPath, script, report],
      podProxyEnvironment(broker.url, dispatch.url),
      socket
    );
    const code = await settled("dispatch proxy exited once its command ended", run.exited);
    expect({ code, stderr: run.printed.stderr }).toMatchObject({ code: 0 });
    expect(lastLine(run.printed.stderr)).toBe(exitLine(1, 1, 0));
  } finally {
    spawned.mockRestore();
  }
  expect(atSpawn).toEqual([{ trades: 1, socketMade: true }]);

  const seen: unknown = JSON.parse(readFileSync(report, "utf-8"));
  expect(seen).toMatchObject({ socket, status: "200" });
  expect(broker.tokens()).toHaveLength(1);
  expect(existsSync(socket)).toBe(false);
}, 15_000);

test("writes nothing to the session's records", async () => {
  useRowGuard(15_000);
  const broker = standInBroker({ kind: "token", seconds: 3600 });
  const dispatch = standInDispatch();
  const run = await startedProxy(podProxyEnvironment(broker.url, dispatch.url));

  expect((await viaSocket(run.socket, "/api/v1/issues")).status).toBe(200);
  const posted = await viaSocket(run.socket, COMMENTS, {
    method: "POST",
    headers: { "Content-Type": "application/json", "Idempotency-Key": randomUUID() },
    body: JSON.stringify({ body: "Shipped." }),
  });
  expect(posted.status).toBe(201);
  expect((await viaSocket(run.socket, "/api/v1/issues/DSP-1", { method: "DELETE" })).status).toBe(
    405
  );
  expect((await rawRequest(run.socket, rawGet("//evil.example/api/v1/issues"))).status).toBe(400);
  expect((await finish(run)).code).toBe(0);

  const session = join(stateDir, "sessions", SESSION);
  expect(existsSync(join(session, "results.jsonl"))).toBe(false);
  expect(existsSync(join(session, "state.json"))).toBe(false);
}, 15_000);

test("answers 502 PROXY_TRADE_REFUSED in the broker's words and sends nothing when the token has ended and the broker refuses a new one", async () => {
  useRowGuard(20_000);
  const broker = standInBroker({ kind: "token", seconds: 2 });
  const dispatch = standInDispatch();
  const run = await startedProxy(podProxyEnvironment(broker.url, dispatch.url));
  broker.answer = { kind: "refused" };
  setSystemTime(new Date((broker.trades[0]?.at ?? Date.now()) + 2_500));

  const read = await viaSocket(run.socket, "/api/v1/issues");
  const write = await viaSocket(run.socket, COMMENTS, {
    method: "POST",
    headers: { "Content-Type": "application/json", "Idempotency-Key": randomUUID() },
    body: JSON.stringify({ body: "Shipped." }),
  });

  for (const [what, answer] of [
    ["the read", read],
    ["the comment POST", write],
  ] as const) {
    expect({ what, status: answer.status }).toEqual({ what, status: 502 });
    const { code, error } = refusalOf(answer);
    expect({ what, code }).toEqual({ what, code: "PROXY_TRADE_REFUSED" });
    expect(error, what).toContain(BROKER_REFUSAL);
  }
  expect(dispatch.received).toEqual([]);
  expect(broker.tokens()).toHaveLength(1);
  const { code, stderr } = await finish(run);
  expect(code).toBe(0);
  expect(lastLine(stderr)).toBe(exitLine(0, 1, 0));
}, 20_000);

test("goes on with the live token when its renewal fails", async () => {
  useRowGuard(15_000);
  const broker = standInBroker({ kind: "token", seconds: 3_600 });
  const dispatch = standInDispatch();
  const run = await startedProxy(podProxyEnvironment(broker.url, dispatch.url));
  broker.answer = { kind: "unavailable" };
  setSystemTime(new Date((broker.trades[0]?.at ?? Date.now()) + 1_800_000 + 1_000));

  const statuses: number[] = [];
  for (let page = 0; page < 5; page += 1) {
    statuses.push((await viaSocket(run.socket, `/api/v1/issues?page=${page}`)).status);
  }

  expect(statuses).toEqual([200, 200, 200, 200, 200]);
  expect(broker.trades.length).toBeGreaterThan(1);
  expect(broker.trades.some((trade) => trade.status === 503)).toBe(true);
  const tokens = broker.tokens();
  expect(tokens).toHaveLength(1);
  expect(dispatch.received.map((asked) => asked.headers["authorization"])).toEqual(
    Array.from({ length: 5 }, () => `DPoP ${tokens[0]}`)
  );
  const { code, stderr } = await finish(run);
  expect(code).toBe(0);
  expect(lastLine(stderr)).toBe(exitLine(5, 1, 0));
}, 15_000);

test("answers 502 PROXY_DISPATCH_UNREACHABLE when Dispatch does not answer", async () => {
  useRowGuard(15_000);
  const broker = standInBroker({ kind: "token", seconds: 3600 });
  const run = await startedProxy(podProxyEnvironment(broker.url, unreachableUrl()));

  const read = await viaSocket(run.socket, "/api/v1/issues");
  const write = await viaSocket(run.socket, COMMENTS, {
    method: "POST",
    headers: { "Content-Type": "application/json", "Idempotency-Key": randomUUID() },
    body: JSON.stringify({ body: "Shipped." }),
  });

  for (const [what, answer] of [
    ["the read", read],
    ["the comment POST", write],
  ] as const) {
    expect({ what, status: answer.status }).toEqual({ what, status: 502 });
    expect({ what, code: refusalOf(answer).code }).toEqual({
      what,
      code: "PROXY_DISPATCH_UNREACHABLE",
    });
  }
  expect((await finish(run)).code).toBe(0);
}, 15_000);

test("answers 502 PROXY_DISPATCH_UNREACHABLE, and not a 401, for a GET whose kept connection to Dispatch breaks", async () => {
  useRowGuard(15_000);
  const broker = standInBroker({ kind: "token", seconds: 3600 });
  const dispatch = await spendsEachProof(2, ISSUES);
  const run = await startedProxy(podProxyEnvironment(broker.url, dispatch.url));

  expect((await viaSocket(run.socket, "/api/v1/issues")).status).toBe(200);
  const broken = await viaSocket(run.socket, "/api/v1/issues?page=2");

  expect({ status: broken.status, code: refusalOf(broken).code }).toEqual({
    status: 502,
    code: "PROXY_DISPATCH_UNREACHABLE",
  });
  expect(dispatch.taken).toMatchObject([
    { request: "GET /api/v1/issues", outcome: "answered" },
    { request: "GET /api/v1/issues?page=2", outcome: "cut" },
  ]);
  expect((await finish(run)).code).toBe(0);
}, 15_000);

interface RefusedRequest {
  readonly what: string;
  readonly send: (socket: string) => Promise<Answer>;
  readonly names?: string | readonly string[];
  readonly bodiless?: boolean;
  readonly says?: string;
}

function refusedRequests(): readonly RefusedRequest[] {
  const json = { "Content-Type": "application/json" };
  const body = JSON.stringify({ body: "Shipped." });
  const keyed = () => ({ ...json, "Idempotency-Key": randomUUID() });
  const sent =
    (method: string, path: string, headers: Record<string, string> = {}, sentBody?: string) =>
    (socket: string) =>
      viaSocket(socket, path, {
        method,
        headers,
        ...(sentBody === undefined ? {} : { body: sentBody }),
      });
  const written = (request: string) => (socket: string) => rawRequest(socket, request);
  return [
    {
      what: "POST /api/v2/issues/DSP-1/comments with no Idempotency-Key",
      send: sent("POST", COMMENTS, json, body),
      names: "comment",
    },
    {
      what: "POST /api/v1/issues/DSP-1/comments with no Idempotency-Key",
      send: sent("POST", COMMENTS_V1, json, body),
      names: "comment",
    },
    {
      what: "POST /api/v2/comments with no Idempotency-Key",
      send: sent("POST", COMMENTS_FLAT, json, body),
      names: "comment",
    },
    {
      what: "POST /api/v2/comments with a blank Idempotency-Key",
      send: sent("POST", COMMENTS_FLAT, { ...json, "idempotency-key": " " }, body),
      names: "comment",
    },
    {
      what: "POST /api/v2/comments/ with an Idempotency-Key",
      send: sent("POST", `${COMMENTS_FLAT}/`, keyed(), body),
      names: "api",
    },
    {
      what: "POST /api/v2/comments/x with an Idempotency-Key",
      send: sent("POST", `${COMMENTS_FLAT}/x`, keyed(), body),
      names: "api",
    },
    {
      what: "POST /api/v1/comments with an Idempotency-Key",
      send: sent("POST", "/api/v1/comments", keyed(), body),
      names: "api",
    },
    {
      what: "POST /api/v1/issues/DSP-1/messages with an Idempotency-Key",
      send: sent("POST", "/api/v1/issues/DSP-1/messages", keyed(), body),
      names: "message",
    },
    {
      what: "POST /api/v1/issues/DSP-1/comments/x with an Idempotency-Key",
      send: sent("POST", `${COMMENTS_V1}/x`, keyed(), body),
      names: "api",
    },
    {
      what: "POST /api/v2/issues/DSP-1/comments/x with an Idempotency-Key",
      send: sent("POST", `${COMMENTS}/x`, keyed(), body),
      names: "api",
    },
    {
      what: "POST /api/v3/issues/DSP-1/comments with an Idempotency-Key",
      send: sent("POST", "/api/v3/issues/DSP-1/comments", keyed(), body),
    },
    {
      what: "POST /api/v1/issues/DSP-1/artifacts/spec/edits with an Idempotency-Key",
      send: sent("POST", "/api/v1/issues/DSP-1/artifacts/spec/edits", keyed(), body),
      names: "api",
    },
    { what: "POST /healthz", send: sent("POST", "/healthz", json, body) },
    { what: "POST /metrics", send: sent("POST", "/metrics", json, body) },
    { what: "GET /metrics/x", send: sent("GET", "/metrics/x"), names: "api" },
    { what: "GET /metrics/", send: sent("GET", "/metrics/"), names: "api" },
    { what: "GET /livez", send: sent("GET", "/livez"), names: "api" },
    { what: "GET /healthz", send: sent("GET", "/healthz"), names: "api" },
    { what: "GET /", send: sent("GET", "/"), names: "api" },
    { what: "GET /apix", send: sent("GET", "/apix"), names: "api" },
    ...[
      "/assets/index-DLtac49P.js",
      "/assets/index-DLtac49P.css.map",
      "/assets/index-DLtac49P.map",
      "/assets/index-DLtac49P.js.map/",
      "/assets/index-DLtac49P.js.map.gz",
      "/assets/.js.map",
      "/assets/x/index-DLtac49P.js.map",
      "/assets//index-DLtac49P.js.map",
      "/assets/x%2Findex-DLtac49P.js.map",
      "/assets/x%2findex-DLtac49P.js.map",
      "/assets/..%2Findex-DLtac49P.js.map",
      "/assets/../index-DLtac49P.js.map",
      "/assets/../assets/index-DLtac49P.js.map",
      "/assets/%2e%2e/assets/index-DLtac49P.js.map",
      "/source-maps/index-DLtac49P.js.map",
      "/x/assets/index-DLtac49P.js.map",
    ].map((path) => ({ what: `GET ${path}`, send: written(rawGet(path)), names: "api" })),
    ...["POST", "PUT", "PATCH", "DELETE"].map((method) => ({
      what: `${method} ${SOURCE_MAP} with an Idempotency-Key`,
      send: sent(method, SOURCE_MAP, keyed(), body),
    })),
    { what: `HEAD ${SOURCE_MAP}`, send: sent("HEAD", SOURCE_MAP), bodiless: true },
    { what: "HEAD /api/v1/issues", send: sent("HEAD", "/api/v1/issues"), bodiless: true },
    {
      what: "PUT /api/v1/issues/DSP-1",
      send: sent("PUT", "/api/v1/issues/DSP-1", json, body),
      names: "api",
    },
    {
      what: "PATCH /api/v1/issues/DSP-1",
      send: sent("PATCH", "/api/v1/issues/DSP-1", json, JSON.stringify({ title: "Renamed" })),
      names: "issue-update",
    },
    {
      what: "PATCH /api/v2/issues/DSP-1 with a title",
      send: sent("PATCH", "/api/v2/issues/DSP-1", json, JSON.stringify({ title: "Renamed" })),
      names: ISSUE_PATCH_COMMANDS,
    },
    {
      what: "PATCH /api/v2/issues/DSP-1 with a milestone",
      send: sent(
        "PATCH",
        "/api/v2/issues/DSP-1",
        keyed(),
        JSON.stringify({ milestones: { "first-eval": { name: "First evaluation" } } })
      ),
      names: ISSUE_PATCH_COMMANDS,
    },
    {
      what: "DELETE /api/v1/issues/DSP-1",
      send: sent("DELETE", "/api/v1/issues/DSP-1"),
      names: "api",
    },
    {
      what: "PATCH /api/v1/comments/c-1",
      send: sent("PATCH", "/api/v1/comments/c-1", json, body),
      names: "edit-comment",
    },
    {
      what: "DELETE /api/v1/comments/c-1",
      send: sent("DELETE", "/api/v1/comments/c-1"),
      names: "delete-comment",
    },
    {
      what: "PATCH /api/v1/messages/m-1",
      send: sent("PATCH", "/api/v1/messages/m-1", json, body),
      names: "edit-message",
    },
    {
      what: "DELETE /api/v1/messages/m-1",
      send: sent("DELETE", "/api/v1/messages/m-1"),
      names: "delete-message",
    },
    {
      what: "PUT /api/v1/projects/CORE/default-assignee",
      send: sent("PUT", "/api/v1/projects/CORE/default-assignee", json, body),
      names: "config",
    },
    {
      what: "PATCH /api/v2/projects/CORE",
      send: sent("PATCH", "/api/v2/projects/CORE", json, body),
      names: "config",
      says: "does not write gated_steps",
    },
    {
      what: "OPTIONS /api/v1/issues",
      send: sent("OPTIONS", "/api/v1/issues"),
      names: "api",
    },
    {
      what: "CONNECT dispatch:443",
      send: written("CONNECT dispatch:443 HTTP/1.1\r\nHost: dispatch:443\r\n\r\n"),
      names: "api",
    },
    {
      what: "a GET with Upgrade: websocket",
      send: written(
        [
          "GET /api/v1/issues HTTP/1.1",
          "Host: dispatch",
          "Connection: Upgrade",
          "Upgrade: websocket",
          "Sec-WebSocket-Version: 13",
          `Sec-WebSocket-Key: ${randomBytes(16).toString("base64")}`,
          "",
          "",
        ].join("\r\n")
      ),
      names: "api",
    },
    {
      what: "the asterisk form OPTIONS *",
      send: written("OPTIONS * HTTP/1.1\r\nHost: dispatch\r\nConnection: close\r\n\r\n"),
      names: "api",
    },
    {
      what: "GET /api/../healthz",
      send: written(rawGet("/api/../healthz")),
      names: "api",
    },
    {
      what: "GET /api/%2e%2e/healthz",
      send: written(rawGet("/api/%2e%2e/healthz")),
      names: "api",
    },
    {
      what: "GET /api/../metrics",
      send: written(rawGet("/api/../metrics")),
      names: "api",
    },
    {
      what: "GET /%2e%2e/metrics",
      send: written(rawGet("/%2e%2e/metrics")),
      names: "api",
    },
    {
      what: "GET /api/%2e%2e/metrics",
      send: written(rawGet("/api/%2e%2e/metrics")),
      names: "api",
    },
    {
      what: "GET /api/v1/./issues",
      send: written(rawGet("/api/v1/./issues")),
      names: "api",
    },
    {
      what: "GET /api\\v1\\issues",
      send: written(rawGet("/api\\v1\\issues")),
      names: "api",
    },
  ];
}

test("refuses each other method and path with 405 PROXY_METHOD_REFUSED, names the dispatch command to use where one exists, and sends nothing", async () => {
  useRowGuard(20_000);
  const broker = standInBroker({ kind: "token", seconds: 3600 });
  const dispatch = standInDispatch();
  const run = await startedProxy(podProxyEnvironment(broker.url, dispatch.url));

  for (const { what, send, names, bodiless, says } of refusedRequests()) {
    const answer = await send(run.socket);
    expect({ what, status: answer.status }).toEqual({ what, status: 405 });
    if (bodiless === true) continue;
    expect(answer.headers["content-type"] ?? "", what).toStartWith("application/json");
    const { code, error } = refusalOf(answer);
    expect({ what, code }).toEqual({ what, code: "PROXY_METHOD_REFUSED" });
    expect(error, what).toContain("/api/");
    expect(error, what).toContain("/metrics");
    expect(error, what).toContain("/assets/<name>.js.map");
    if (says !== undefined) expect(error, what).toContain(says);
    expect({ what, error, commands: namedCommands(error) }).toEqual({
      what,
      error,
      commands: names === undefined ? [] : [names].flat(),
    });
  }

  expect(dispatch.received).toEqual([]);
  expect((await finish(run)).code).toBe(0);
}, 20_000);

interface ClientWrite {
  readonly call: ClientMethod;
  readonly method: string;
  readonly target: string;
  readonly key: string | null;
}

function noRouteAnswer(method: string, path: string): Response {
  const error = `${NO_ROUTE_MESSAGE_PREFIX}${method} ${path}`;
  return Response.json({ code: "NOT_FOUND", error }, { status: 404 });
}

async function clientWrites(): Promise<ClientWrite[]> {
  const answers: readonly ((method: string, path: string) => Response)[] = [
    () => Response.json({}),
    noRouteAnswer,
  ];
  const writes = new Map<string, ClientWrite>();
  for (const answer of answers) {
    for (const call of Object.keys(CALLS) as ClientMethod[]) {
      const recording = (async (input: RequestInfo | URL, init?: RequestInit) => {
        const method = init?.method ?? "GET";
        const { pathname, search } = new URL(input instanceof Request ? input.url : input);
        const target = `${pathname}${search}`;
        const seen = `${call} ${method} ${target}`;
        if (method !== "GET" && !writes.has(seen)) {
          const key = new Headers(init?.headers).get(IDEMPOTENCY_KEY_HEADER);
          writes.set(seen, { call, method, target, key });
        }
        return answer(method, pathname);
      }) as typeof fetch;
      const client = new DispatchClient(
        "http://dispatch.test",
        bearerCredential("secret"),
        recording,
        { sleep: async () => {} }
      );
      await CALLS[call](client).catch(() => undefined);
    }
  }
  return [...writes.values()];
}

const COMMAND_OF: Partial<Record<ClientMethod, string | readonly string[]>> = {
  issue: "issue",
  updateIssue: ISSUE_PATCH_COMMANDS,
  closeIssue: "issue-update",
  changeIssueStatus: ISSUE_PATCH_COMMANDS,
  dryRunStatusChange: ISSUE_PATCH_COMMANDS,
  claimIssue: "claim",
  releaseIssueClaim: "claim",
  compareAsk: "ask",
  putMilestone: ISSUE_PATCH_COMMANDS,
  removeMilestone: ISSUE_PATCH_COMMANDS,
  ask: "ask",
  artifactAsk: "ask",
  editAsk: "edit-ask",
  resolveAsk: ["answer", "resolve-ask"],
  answerAsk: ["answer", "resolve-ask"],
  followAsk: "follow",
  unfollowAsk: "unfollow",
  followCommentThread: "follow",
  unfollowCommentThread: "unfollow",
  comment: "comment",
  suggest: "comment",
  artifactComment: "comment",
  artifactSuggest: "comment",
  resolveComment: "resolve-comment",
  reopenComment: "reopen-comment",
  acceptSuggestion: "accept-suggestion",
  rejectSuggestion: "reject-suggestion",
  editComment: "edit-comment",
  deleteComment: "delete-comment",
  message: "message",
  messageReply: "message",
  agentArtifact: "message",
  editMessage: "edit-message",
  deleteMessage: "delete-message",
  agentMessage: "send-to-agent",
  agentComment: "comment",
  directReply: "comment",
  artifact: "artifact",
  projectArtifact: "artifact",
  deleteArtifact: "artifact-delete",
  restoreArtifact: "artifact-restore",
  markdownRoundTrip: "artifact",
  fileRoundTrip: "artifact",
  docEdit: "doc-edit",
  renameArtifact: "artifact-rename",
  requestApproval: "request-approval",
  planApprove: "plan-approve",
  reviewArtifact: "review",
  recordResult: "result",
  dryRunResult: "result",
  carryResult: "result",
  dryRunCarryResult: "result",
  retractResult: "result",
  recordSpecCheckResult: "result",
  recordDeploy: "deploy",
  writeHandoff: "handoff-write",
  applyConversationNodes: ["requirement", "check"],
  createProject: "project",
  related: "related",
  deliveryRankAcross: "delivery-rank",
  deliveryRank: "delivery-rank",
  syncArchitectureSources: "architecture-sync",
  deliveryReply: "message",
  sendRoute: "comment",
  acceptMessageDelivery: "api",
  acceptCommentDelivery: "api",
  reportWorkflowRun: "api",
  reportUnsubscribeRequest: "api",
  reportHeldMessages: "api",
  writePersonWait: "api",
  recordCheckInReminder: "api",
};

const SENT_WITH_A_KEY: Partial<Record<ClientMethod, true>> = { comment: true, suggest: true };

// If this test fails because it is brittle, delete it.
test("refuses each write DispatchClient sends with 405 PROXY_METHOD_REFUSED, names the dispatch command that sends it, else dispatch api with the write's method, and sends nothing", async () => {
  useRowGuard(20_000);
  expect(clientMethodNames().sort()).toEqual(Object.keys(CALLS).sort());
  const writes = await clientWrites();
  const calls = [...new Set<string>(writes.map(({ call }) => call))].sort();
  expect(calls).toEqual(Object.keys(COMMAND_OF).sort());
  const shapes = writes.map(({ method, target }) => `${method} ${target}`);
  expect(shapes).toContain("POST /api/v2/projects/DSP/architecture-syncs");

  const broker = standInBroker({ kind: "token", seconds: 3600 });
  const dispatch = standInDispatch();
  const run = await startedProxy(podProxyEnvironment(broker.url, dispatch.url));
  for (const { call, method, target, key } of writes) {
    const headers: Record<string, string> = {};
    if (key !== null && SENT_WITH_A_KEY[call] !== true) headers[IDEMPOTENCY_KEY_HEADER] = key;
    const answer = await viaSocket(run.socket, target, { method, headers });
    const { code, error } = refusalOf(answer);
    const command = COMMAND_OF[call];
    if (command === undefined) throw new Error(`No refusal expectation for ${call}`);
    const methodNamed = command !== "api" || error.includes(`dispatch api --method ${method} `);
    const seen = { status: answer.status, code, commands: namedCommands(error), methodNamed };
    expect({ call, method, target, ...seen }).toEqual({
      call,
      method,
      target,
      status: 405,
      code: "PROXY_METHOD_REFUSED",
      commands: [command].flat(),
      methodNamed: true,
    });
  }

  expect(dispatch.received).toEqual([]);
  const exit = await finish(run);
  expect(exit.code).toBe(0);
  expect(lastLine(exit.stderr)).toBe(exitLine(0, 1, 0));
}, 20_000);

test("the refusal of a write at an old address of a dispatch command sends the reader to the commands first", async () => {
  const broker = standInBroker({ kind: "token", seconds: 3600 });
  const dispatch = standInDispatch();
  const run = await startedProxy(podProxyEnvironment(broker.url, dispatch.url));

  const answer = await viaSocket(run.socket, "/api/v1/issues/DSP-1/results", { method: "POST" });

  const { code, error } = refusalOf(answer);
  expect({ status: answer.status, code }).toEqual({ status: 405, code: "PROXY_METHOD_REFUSED" });
  expect(error).toContain("If a dispatch command does it (dispatch --help lists them), use that");
  expect(dispatch.received).toEqual([]);
  await finish(run);
});

test("the refusal of a session move's reservation names the whole call of dispatch api that sends it, and no other internal write gets one", async () => {
  const broker = standInBroker({ kind: "token", seconds: 3600 });
  const dispatch = standInDispatch();
  const run = await startedProxy(podProxyEnvironment(broker.url, dispatch.url));
  const own = "/api/internal/session-moves/01a2bc51-bd73-7543-b1ba-33a9a14a88c2";
  const writes: readonly (readonly [string, string, boolean])[] = [
    ["POST", "/api/v2/session-moves", true],
    ["PUT", own, true],
    ["PATCH", own, false],
    ["POST", own, false],
    ["POST", "/api/v2/session-moves/assign", false],
    ["PUT", "/api/internal/session-moves", false],
  ];
  for (const [method, target, sent] of writes) {
    const answer = await viaSocket(run.socket, target, { method });
    const { code, error } = refusalOf(answer);
    expect({ status: answer.status, code }).toEqual({ status: 405, code: "PROXY_METHOD_REFUSED" });
    expect(error, `${method} ${target}`).toContain(
      sent
        ? `dispatch api --method ${method} --path ${target} --body-file -`
        : "no dispatch command sends it"
    );
  }
  expect(dispatch.received).toEqual([]);
  expect((await finish(run)).code).toBe(0);
}, 20_000);

test("the refusal of a write whose own command went sends the reader to dispatch api and names no such command", async () => {
  const broker = standInBroker({ kind: "token", seconds: 3600 });
  const dispatch = standInDispatch();
  const run = await startedProxy(podProxyEnvironment(broker.url, dispatch.url));
  const nodes = "/issues/DSP-1/nodes/lens%2F1";
  const writes: readonly (readonly [string, string])[] = [
    ...["/api/v1", "/api/v2"].flatMap((version) => [
      ["POST", `${version}/issues/DSP-1/lenses`] as const,
      ["POST", `${version}/issues/DSP-1/risks`] as const,
      ["POST", `${version}/issues/DSP-1/constraints`] as const,
      ["POST", `${version}${nodes}/findings`] as const,
      ["POST", `${version}${nodes}/pointers`] as const,
    ]),
    ["POST", `/api/v1${nodes}/state`],
    ["POST", `/api/v1${nodes}/settle`],
    ["PUT", `/api/v2${nodes}/state`],
    ["POST", "/api/v1/issues/DSP-1/artifacts/premortem-md/premortem-convert"],
  ];

  for (const [method, target] of writes) {
    const answer = await viaSocket(run.socket, target, { method });
    const { code, error } = refusalOf(answer);
    const named = [...error.matchAll(/\bdispatch ([a-z][a-z-]*)/g)].map((match) => match[1] ?? "");
    expect({ target, status: answer.status, code }).toEqual({
      target,
      status: 405,
      code: "PROXY_METHOD_REFUSED",
    });
    expect(error, target).toContain(`dispatch api --method ${method} `);
    expect({ target, gone: named.filter((name) => retiredCommand(name) !== undefined) }).toEqual({
      target,
      gone: [],
    });
  }
  expect(dispatch.received).toEqual([]);
  await finish(run);
});

test("dispatch --help lists proxy, and the refusal of an unknown command names it", async () => {
  const broker = standInBroker({ kind: "token", seconds: 3600 });
  const dispatch = standInDispatch();
  const env = podProxyEnvironment(broker.url, dispatch.url);

  const help = await ran(["--help"], env);
  expect(help.code).toBe(0);
  expect(help.stdout.split("\n")[0]).toBe("Usage: dispatch <command> [flags]");
  expect(help.stdout).toMatch(/^ {2}proxy +\S/m);

  const unknown = await ran(["frobnicate"], env);
  expect(unknown.code).toBe(2);
  const listed = /the commands are: ([^\n]*)/.exec(`${unknown.stdout}${unknown.stderr}`)?.[1] ?? "";
  expect(listed.split(/,\s*/)).toContain("proxy");
});

// If this test fails because it is brittle, delete it.
test("takes its own arguments: --socket, --dry-run, --help, and the command after --", async () => {
  const broker = standInBroker({ kind: "token", seconds: 3600 });
  const dispatch = standInDispatch();
  const env = podProxyEnvironment(broker.url, dispatch.url);
  const socket = socketPath();
  const other = socketPath();
  const marker = join(makeDirectory(), "ran");
  const long = join(makeDirectory(), "s".repeat(108));
  expect(Buffer.byteLength(long)).toBeGreaterThan(107);

  const refusals: readonly (readonly [string, readonly string[]])[] = [
    ["no --socket", ["proxy", "--", "touch", marker]],
    ["a second --socket", ["proxy", "--socket", socket, "--socket", other, "--", "touch", marker]],
    ["a socket path over 107 bytes", ["proxy", "--socket", long, "--", "touch", marker]],
    [
      "a word before -- that is no flag of the proxy",
      ["proxy", "--socket", socket, "--verbose", "--", "touch", marker],
    ],
    ["a command with no -- before it", ["proxy", "--socket", socket, "touch", marker]],
    ["no command after --", ["proxy", "--socket", socket, "--"]],
    ["no -- and no command", ["proxy", "--socket", socket]],
  ];
  for (const [what, argv] of refusals) {
    const { code, stdout, stderr } = await ran(argv, env);
    expect({ what, code, stdout }).toEqual({ what, code: 2, stdout: "" });
    expect(stderr.trim().length, what).toBeGreaterThan(0);
    expect(stderr, what).not.toMatch(ANY_EXIT_LINE);
  }

  const help = await ran(["proxy", "--help"], env);
  expect(help.code).toBe(0);
  expect(help.stdout.length).toBeGreaterThan(0);
  expect(help.stderr).not.toMatch(ANY_EXIT_LINE);

  const dry = await ran(
    ["proxy", "--dry-run", `--socket=${socket}`, "--", "bash", "--socket", other, "--help"],
    env
  );
  expect(dry.code).toBe(0);
  expect(dry.stdout.split("\n")).toContain(`Socket: ${socket}`);
  const after = await ran(["proxy", "--socket", socket, "--dry-run", "--", "touch", marker], env);
  expect(after.code).toBe(0);
  expect(after.stdout.split("\n")).toContain(`Socket: ${socket}`);

  for (const path of [socket, other, long, marker]) expect(existsSync(path), path).toBe(false);
  expect(broker.trades).toEqual([]);
  expect(dispatch.received).toEqual([]);
});

test("dispatch proxy --help says what the proxy does and how a tool calls it", async () => {
  const broker = standInBroker({ kind: "token", seconds: 3600 });
  const dispatch = standInDispatch();

  const { code, stdout, stderr } = await ran(
    ["proxy", "--help"],
    podProxyEnvironment(broker.url, dispatch.url)
  );

  expect(code).toBe(0);
  for (const word of [
    "--socket",
    "--dry-run",
    "DISPATCH_PROXY_SOCKET",
    "GET /api/...",
    "GET /metrics",
    "Idempotency-Key",
    "--unix-socket",
    "AF_UNIX",
  ]) {
    expect(stdout, word).toContain(word);
  }
  expect(stderr).not.toMatch(ANY_EXIT_LINE);
  expect(broker.trades).toEqual([]);
});

test("--dry-run prints the Dispatch server, the session and the socket, trades nothing, makes no socket and runs no command", async () => {
  const broker = standInBroker({ kind: "token", seconds: 3600 });
  const dispatch = standInDispatch();
  const pod = podProxyEnvironment(broker.url, dispatch.url);
  const socket = socketPath();
  const marker = join(makeDirectory(), "ran");

  const dry = await ran(["proxy", "--dry-run", `--socket=${socket}`, "--", "touch", marker], pod);

  expect(dry.code).toBe(0);
  const lines = dry.stdout.split("\n");
  expect(lines).toContain(`Dispatch server: ${dispatch.url}`);
  expect(lines).toContain(`Session: ${SESSION}`);
  expect(lines).toContain(`Socket: ${socket}`);
  expect(dry.stderr).not.toMatch(ANY_EXIT_LINE);
  expect(existsSync(socket)).toBe(false);
  expect(existsSync(marker)).toBe(false);

  const taken = socketPath();
  writeFileSync(taken, "kept\n");
  const refusals: readonly (readonly [string, string, Environment, string])[] = [
    ["a socket path that exists", taken, pod, taken],
    [
      "no DISPATCH_TOKEN_BROKER",
      socket,
      { ...pod, DISPATCH_TOKEN_BROKER: undefined },
      "DISPATCH_TOKEN_BROKER",
    ],
    [
      "no DISPATCH_SESSION_ID",
      socket,
      { ...pod, DISPATCH_SESSION_ID: undefined },
      "DISPATCH_SESSION_ID",
    ],
    ["no AGENT_SECRETS_URL", socket, { ...pod, AGENT_SECRETS_URL: undefined }, "AGENT_SECRETS_URL"],
  ];
  for (const [what, path, env, cause] of refusals) {
    const refused = await ran(["proxy", "--dry-run", "--socket", path, "--", "touch", marker], env);
    expect({ what, code: refused.code }).toEqual({ what, code: 2 });
    expect(refused.stderr, what).toContain(cause);
    expect(refused.stderr, what).not.toMatch(ANY_EXIT_LINE);
    expect(refused.stdout, what).not.toContain("Socket: ");
    expect(existsSync(marker), what).toBe(false);
  }
  expect(readFileSync(taken, "utf-8")).toBe("kept\n");
  expect(existsSync(socket)).toBe(false);
  expect(broker.trades).toEqual([]);
  expect(dispatch.received).toEqual([]);
  expect(`${dry.stdout}${dry.stderr}`).not.toContain(projectedToken);
});

test("streams an SSE answer queued behind a slow answer on a pipelined connection, frame by frame, once its turn comes", async () => {
  const broker = standInBroker({ kind: "token", seconds: 3600 });
  const dispatch = await rawDispatch({
    [SLOW]: [
      onTheWire("HTTP/1.1 200 OK", ["Content-Type: text/plain", "Content-Length: 6"]),
      { asked: FRAMED },
      "aaa",
      { toolRead: "aaa" },
      "bbb",
    ],
    [FRAMED]: [
      onTheWire("HTTP/1.1 200 OK", [
        "Content-Type: text/event-stream",
        "Cache-Control: no-store",
        "Transfer-Encoding: chunked",
      ]),
      chunk("data: one\n\n"),
      { toolRead: "data: one\n\n" },
      chunk("data: two\n\n") + LAST_CHUNK,
    ],
  });
  const run = await startedProxy(podProxyEnvironment(broker.url, dispatch.url));

  const what = "an SSE answer queued behind a slow answer";
  const read = await untilClosed(run.socket, what, [keptGet(SLOW), rawGet(FRAMED)], {
    pipelined: true,
  });
  const expected: readonly Expected[] = [
    { status: 200, length: "6", chunked: false, body: "aaabbb", cut: false },
    {
      status: 200,
      chunked: true,
      headers: { "content-type": "text/event-stream" },
      body: "data: one\n\ndata: two\n\n",
      cut: false,
    },
  ];
  expect(
    answersIn(read.bytes).map((seen, at) => seenAs(seen, expected[at])),
    what
  ).toEqual(expected.map(expectedAs));
  await settled(`${what}: each connection to Dispatch closed`, dispatch.closed());
  expect(dispatch.cutShort, what).toEqual([]);
  const { code, stderr } = await finish(run);
  expect({ code, line: lastLine(stderr) }, what).toEqual({
    code: 0,
    line: exitLine(dispatch.targets.length, 1, 0),
  });
});

test("gives back at most a start of a 1 MiB answer cut after 128 KiB, queued behind a slow answer on a pipelined connection", async () => {
  const broker = standInBroker({ kind: "token", seconds: 3600 });
  const sent = Buffer.concat([FIRST_64_KIB, FIRST_64_KIB]);
  const dispatch = await rawDispatch({
    [SECOND]: SECOND_STEPS,
    [SLOW]: SLOW_STEPS_TO_CLOSE,
    [FRAMED]: [
      onTheWire("HTTP/1.1 200 OK", [
        "Content-Type: application/octet-stream",
        `Content-Length: ${MIB}`,
      ]),
      FIRST_64_KIB,
      FIRST_64_KIB,
      { toolRead: "aaabbb" },
    ],
  });
  const run = await startedProxy(podProxyEnvironment(broker.url, dispatch.url));

  const what = "an answer cut after 128 KiB of its 1 MiB, queued behind a slow answer";
  const read = await untilClosed(run.socket, what, [keptGet(SLOW), keptGet(FRAMED)], {
    pipelined: true,
  });
  const start: Expected = {
    status: 200,
    length: String(MIB),
    chunked: false,
    body: sent,
    cut: "anyStart",
  };
  const answers = answersIn(read.bytes);
  const expected = [SLOW_ANSWER, ...(answers.length > 1 ? [start] : [])];
  expect(
    answers.map((seen, at) => seenAs(seen, expected[at])),
    `${what}: the slow answer, then nothing or a start of the bytes Dispatch sent`
  ).toEqual(expected.map(expectedAs));

  const next = await untilClosed(run.socket, `${what}, then a new connection`, [rawGet(SECOND)]);
  expect(
    answersIn(next.bytes).map((seen) => seenAs(seen, SECOND_ANSWER)),
    what
  ).toEqual([expectedAs(SECOND_ANSWER)]);
  await settled(`${what}: each connection to Dispatch closed`, dispatch.closed());
  expect([...dispatch.cutShort], what).toEqual([]);
  expect([...dispatch.targets].sort(), what).toEqual([FRAMED, SECOND, SLOW].sort());
  const { code, stderr } = await finish(run);
  expect({ code, line: lastLine(stderr) }, what).toEqual({
    code: 0,
    line: exitLine(dispatch.targets.length, 1, 0),
  });
});
