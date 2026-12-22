// packages/envoy-client/src/__tests__/dispatch-proxy.test.ts
//
// `dispatch proxy --socket <path> -- <command>`, run in this test's own process through
// `runDispatchCli(["proxy", …])`, in a pod's environment under `DISPATCH_TOKEN_BROKER=1`, against
// a stand-in secrets broker and a stand-in Dispatch. A row starts the proxy with a command that
// waits for a file the row makes (`DONE_LOOP`), makes its requests over the socket, then makes
// that file and reads the proxy's exit status and its standard error. A request `fetch` sends as
// it stands goes through `fetch(url, {unix})`; one `fetch` would rewrite (a target in absolute
// form or one that starts with `//`, a dot segment, a backslash, the asterisk form, `CONNECT` and
// `Upgrade`) is written by hand over `node:net`. The framing table's stand-in Dispatch is written
// by hand over `node:net` too, so it sends exact bytes, a cut included, and each of its rows
// reads the tool's side byte for byte. `dispatch-proxy-process.test.ts` runs the real entry as
// its own process for what a call in this process cannot hold: its standard streams, a signal,
// and its sockets.
//
// Each wait is bounded and says what it waited for, so a proxy that never makes its socket fails
// its row and leaves nothing behind. The proxy's start (`startedProxy`), a read up to a
// connection's close (`untilClosed`), the close of Dispatch's connections and the proxy's exit
// (`finish`) end at the row's deadline (`@legion/test-fixtures/wait`); a row that keeps a guard of
// its own, `test`'s third argument, declares it first with `useRowGuard`, so each of those waits
// fails by name before Bun ends the row.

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
import { bearerCredential } from "../bearer";
import { cliRefusals, runDispatchCli } from "../dispatch-cli";
import { commandName } from "../dispatch-command";
import { DispatchClient } from "../dispatch-http";
import { brokerStandIns } from "./broker-stand-ins";
import { CALLS, type ClientMethod, clientMethodNames } from "./dispatch-client-calls";

/** One proxy run of this file, in this process: what it printed so far, and its exit. */
interface ProxyRun {
  readonly socket: string;
  /** The file whose making ends the run's `DONE_LOOP` command; "" where its command is another. */
  readonly done: string;
  readonly exited: Promise<number>;
  readonly printed: { stdout: string; stderr: string };
}

/** Every run a row started, ended by the hook below whatever the row's outcome. */
const running = new Set<ProxyRun>();
// The call-through spies that record what the proxy does to each queued response (queued), made
// for each row and taken off once its proxy runs exited, so no other file's server meets them.
let spies: { mockRestore(): void }[] = [];

// Registered before the directories' removal and the stand-ins' cleanup, so it runs first: each
// run's command ends while the file it waits for can still be made, and the proxy exits before
// the stand-ins it talks to stop.
afterEach(async () => {
  // A row that moved the clock the token client reads puts it back, whatever it asserted.
  setSystemTime();
  const runs = [...running];
  running.clear();
  for (const run of runs) {
    if (run.done !== "") writeFileSync(run.done, "");
  }
  await within(
    Promise.allSettled(runs.map((run) => run.exited)),
    4_000,
    "every proxy run this row started exited"
  ).catch(() => undefined);
  for (const spy of spies) spy.mockRestore();
  spies = [];
});

/** Each directory is `mkdtemp` under `os.tmpdir()`: a socket at `<it>/d.sock` is short of the
 *  107 bytes a unix socket's path may hold. */
const makeDirectory = temporaryDirectories("dp");

const { podEnvironment, servers, stubBroker, projectedToken } = brokerStandIns("dispatch-proxy");

/** The session every row's proxy acts as (`DISPATCH_SESSION_ID`). */
const SESSION = "ses-1";

/** The command a row's proxy runs: it waits for the file its first argument names. */
const DONE_LOOP = 'while [ ! -e "$0" ]; do sleep 0.02; done';

/** What Dispatch answers a token its broker no longer holds live (`brokerTokenActor`). */
const DEAD = {
  code: "BROKER_TOKEN_NOT_ACTIVE",
  error: "the secrets broker does not hold this access token as live",
};

/** The broker's final refusal, a text `KNOWN_BROKER_REFUSALS` lists verbatim. */
const BROKER_REFUSAL = "no entry lists the account this token names";

/** Every command the `dispatch` command line has for a Dispatch tool. */
const COMMANDS = new Set(dispatchToolSpecs.map((spec) => commandName(spec.name)));

const COMMENTS = "/api/v1/issues/DSP-1/comments";
const BLOB_PATH = "/api/v1/artifacts/a-1/versions/1";
const DEAD_FIRST = "/api/v1/dead-first";
/** 1 MiB and 7 bytes, so a body cut at a power of two fails the length. */
const BLOB_BYTES = 1024 * 1024 + 7;

/** The proxy's exit line, in its fixed form. */
function exitLine(requests: number, trades: number, renewed: number): string {
  return `dispatch proxy: ${requests} requests, ${trades} trades, ${renewed} after BROKER_TOKEN_NOT_ACTIVE`;
}

/** Any exit line, wherever it stands in `text`. */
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

/** A pod's environment under `DISPATCH_TOKEN_BROKER=1`, as a role's `dispatch` command reads it:
 *  the host and session the plugin sets, the broker to trade at with the pod's projected token,
 *  the Dispatch server, and this row's own state directory. The proxy hands it to its command, a
 *  Bun child under the stand-ins' fresh HOME, so it carries `bunCacheOff`. */
function podProxyEnvironment(brokerUrl: string, dispatchUrl: string): Environment {
  return {
    PATH: process.env.PATH,
    ...podEnvironment(brokerUrl, dispatchUrl),
    ...bunCacheOff,
    DISPATCH_HOST: "omp",
    DISPATCH_SESSION_ID: SESSION,
    DISPATCH_TOKEN_BROKER: "1",
    DISPATCH_STATE_DIR: stateDir,
  };
}

/** `promise`, or a failure naming `what` once `ms` have passed. */
async function within<T>(promise: Promise<T>, ms: number, what: string): Promise<T> {
  const late = Promise.withResolvers<never>();
  const timer = setTimeout(() => late.reject(new Error(`not done within ${ms} ms: ${what}`)), ms);
  try {
    return await Promise.race([promise, late.promise]);
  } finally {
    clearTimeout(timer);
  }
}

/** A fresh socket path: `d.sock` in a new directory. */
function socketPath(): string {
  return join(makeDirectory(), "d.sock");
}

/** Runs `dispatch <argv>` in this process as the entry would, and keeps it for the cleanup. */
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
  // A run that throws fails the row that awaits it; one no row awaits is still handled.
  exited.catch(() => undefined);
  const run = { socket, done, exited, printed };
  running.add(run);
  return run;
}

/** `dispatch <argv>` to its end: its exit status and what it printed. */
async function ran(
  argv: readonly string[],
  env: Environment
): Promise<{ code: number; stdout: string; stderr: string }> {
  const run = launch(argv, env);
  const code = await within(run.exited, 10_000, `dispatch ${argv.join(" ")} exited`);
  return { code, ...run.printed };
}

/** Whether something accepts a connection at the unix socket `path` now. */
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

/** Waits until the run's socket accepts a connection, up to the row's deadline; fails at once,
 *  naming what it printed, where the run ends first. */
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

/** A proxy whose command waits for its done file, once its socket accepts. */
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

/** Ends the run's command, and answers the proxy's exit status and what it printed. The wait for
 *  the exit ends at the row's deadline. */
async function finish(run: ProxyRun): Promise<{ code: number; stdout: string; stderr: string }> {
  writeFileSync(run.done, "");
  const code = await settled("dispatch proxy exited once its command ended", run.exited);
  return { code, ...run.printed };
}

/** One answer as the tool reads it. */
interface Answer {
  readonly status: number;
  readonly headers: Readonly<Record<string, string>>;
  readonly body: Buffer;
}

/** A request through the proxy's socket as `fetch` sends it; a redirect is not followed. */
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

/** How long a request written by hand waits for its whole answer. */
const RAW_ANSWER_MS = 3_000;

/** An answer as its own framing bounds it in the bytes a tool read, and the bytes after it: a
 *  tool reads those as the start of its next answer on the connection. */
interface Framed {
  readonly answer: Answer;
  readonly after: Buffer;
}

/** The answer `bytes` holds once its framing says it is whole (or once the connection `ended`),
 *  and the bytes after it; else undefined. `bodiless` is a HEAD's answer, which carries no body
 *  whatever its headers say. */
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
  // A body that runs to the connection's end, as far as it came, once the connection `ended`:
  // nothing follows it.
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
        // The last chunk, then the trailer section, which ends at an empty line.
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

/** `request`, written as it stands over a connection to the proxy's socket, and its answer. */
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

/** Each answer `bytes` holds, in order, as a tool frames them once the connection has closed, and
 *  whether its framing says it is whole: a cut one is the last, its body as far as it came. */
function answersIn(bytes: Buffer): { readonly answer: Answer; readonly whole: boolean }[] {
  const answers: { readonly answer: Answer; readonly whole: boolean }[] = [];
  let rest = bytes;
  while (rest.length > 0) {
    const whole = framedAnswer(rest, false, false);
    if (whole === undefined) {
      // Bytes with no whole head read as no status at all.
      const cut = framedAnswer(rest, true, false)?.answer ?? { status: 0, headers: {}, body: rest };
      answers.push({ answer: cut, whole: false });
      break;
    }
    answers.push({ answer: whole.answer, whole: true });
    rest = whole.after;
  }
  return answers;
}

/** What a tool read on one connection to the proxy's socket, up to the connection's close. */
interface ToolRead {
  readonly bytes: Buffer;
  /** When each read came, and how many bytes had come by then. */
  readonly arrivals: readonly { readonly at: number; readonly total: number }[];
}

/** How a tool writes on the connection {@link untilClosed} reads. */
interface ToolSide {
  /** Whether it writes every request at once, as a tool that pipelines does; else it writes each
   *  once the answers before it are whole. */
  readonly pipelined?: boolean;
  /** It hangs up, ending its side of the connection, once this many bytes past the first
   *  answer's head came. */
  readonly hangUpAfter?: number;
}

/** Everything the tools of the running row read from the proxy's socket ({@link untilClosed}), and
 *  the gates of the hand-written Dispatch ({@link Gate}) that watch it, each called once more bytes
 *  came, a Dispatch connection closed or the proxy acted on a queued response. */
const toolRead = { bytes: Buffer.alloc(0), watchers: new Set<() => void>() };

/** What the proxy did to each response that still waited behind an earlier answer on its
 *  connection for a socket, by request target: the heads it wrote once Dispatch answered, and the
 *  responses it destroyed, its catch's act on a queued answer that broke off. No byte on any
 *  connection shows either while the response waits. */
const queued = { headed: new Set<string>(), destroyed: new Set<string>() };

/** Adds the target of `response` to `into` while the response still waits for its socket, and
 *  wakes the gates that watch it. */
function noteQueued(response: ServerResponse, into: Set<string>): void {
  if (response.socket) return;
  into.add(response.req?.url ?? "");
  for (const watcher of [...toolRead.watchers]) watcher();
}

/**
 * The bytes the proxy writes on one connection up to the connection's close, for `requests`
 * written as they stand: what a tool reads past an answer's own framing, a cut body included. A
 * connection that does not close by the row's deadline (`timeLeft`) fails, naming `what` and the
 * bytes that came.
 */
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

/** A GET written by hand for `target`, which asks the proxy to close the connection after it. */
function rawGet(target: string, extra = ""): string {
  return `GET ${target} HTTP/1.1\r\nHost: dispatch\r\n${extra}Connection: close\r\n\r\n`;
}

/** A GET written by hand for `target`, which keeps its connection, as curl and Python's
 *  `http.client` do by default. */
function keptGet(target: string): string {
  return `GET ${target} HTTP/1.1\r\nHost: dispatch\r\n\r\n`;
}

/** The `{code, error}` body of an answer, as Dispatch's refusals and the proxy's own are shaped. */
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

/** The `dispatch` commands `text` names, among those the command line has. */
function namedCommands(text: string): string[] {
  return [...text.matchAll(/\bdispatch ([a-z][a-z-]*)/g)]
    .map((match) => match[1] ?? "")
    .filter((word) => COMMANDS.has(word));
}

/** A JSON object of a JWT's part `index` (0, the header; 1, the claims). */
function jwtPart(compact: string, index: number): Record<string, unknown> {
  const part = compact.split(".")[index] ?? "";
  const parsed: unknown = JSON.parse(Buffer.from(part, "base64url").toString("utf8") || "{}");
  return parsed !== null && typeof parsed === "object" ? { ...parsed } : {};
}

/** `ath` of a proof presented beside `token`. */
function accessTokenHash(token: string): string {
  return createHash("sha256").update(token).digest("base64url");
}

/** What the stand-in broker answers its next trade. */
type BrokerAnswer =
  | { readonly kind: "token"; readonly seconds: number }
  | { readonly kind: "unavailable" }
  | { readonly kind: "refused" };

/** One trade the stand-in broker was asked, and what it answered. */
interface BrokerTrade {
  readonly form: URLSearchParams;
  /** The public key of the trade's proof, which the token it answers is bound to. */
  readonly jwk: unknown;
  readonly status: number;
  /** The access token it answered; undefined for a 503 or a refusal. */
  readonly token: string | undefined;
  /** When it answered. */
  readonly at: number;
}

/**
 * A secrets broker whose `answer` a row may change between trades: a random token good for a
 * given number of seconds, a 503, or the final refusal of "Fixtures from the real system".
 */
function standInBroker(first: BrokerAnswer) {
  const broker = {
    url: "",
    answer: first,
    trades: [] as BrokerTrade[],
    /** The access tokens it handed out, in order. */
    tokens: (): string[] =>
      broker.trades.flatMap((trade) => (trade.token === undefined ? [] : [trade.token])),
  };
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: async (request) => {
      const form = new URLSearchParams(await request.text());
      const jwk = jwtPart(request.headers.get("DPoP") ?? "", 0).jwk;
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

/** One request the stand-in Dispatch was sent. */
interface Received {
  readonly method: string;
  readonly path: string;
  readonly query: string;
  /** By lower-case name, as `Headers` keeps them. */
  readonly headers: Readonly<Record<string, string>>;
  readonly body: Buffer;
}

/** One answer the stand-in Dispatch gave: the path it answered and the headers it sent. */
interface Answered {
  readonly path: string;
  /** By lower-case name, as `Headers` keeps them. */
  readonly headers: Readonly<Record<string, string>>;
}

/** A JSON answer with the headers the stand-in sends beside each, its `Content-Length` among
 *  them. */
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

/** The issue list the stand-in answers. */
const ISSUES = [{ key: "DSP-1", title: "Native workspace", status: "in_progress" }];
/** The Prometheus text the stand-in answers for `/metrics`. */
const METRICS = `# HELP dispatch_requests_total Requests served by Dispatch.
# TYPE dispatch_requests_total counter
dispatch_requests_total 7
`;
/** Dispatch's own refusals of a read, with its own codes. */
const FORBIDDEN = {
  code: "PROJECT_SCOPE",
  error: "this request's credential may not read issue DSP-403",
};
const NOT_FOUND = { code: "NOT_FOUND", error: "issue DSP-404 not found" };

/**
 * A Dispatch that records each request (method, path, query, headers and body bytes) and each
 * answer it gives (the path and the headers it sent), and answers by path: the issue list,
 * Prometheus text for GET `/metrics`, a binary document version of 1 MiB and 7 bytes, a 302 to a
 * host that does not resolve and one to its own issue list, its own 403 and 404, a 201 for the
 * comment POST, and on `DEAD_FIRST` a 401 `BROKER_TOKEN_NOT_ACTIVE` for the first request and for
 * any request that presents that request's token again (`dispatch-dead-token.test.ts`'s `deadFirst`).
 */
function standInDispatch() {
  const received: Received[] = [];
  const answered: Answered[] = [];
  const blob = randomBytes(BLOB_BYTES);
  const deadPresented: string[] = [];
  let url = "";
  const answerTo = (method: string, path: string, headers: Record<string, string>): Response => {
    if (path === DEAD_FIRST) {
      const token = (headers.authorization ?? "").replace(/^DPoP /, "");
      deadPresented.push(token);
      if (deadPresented.length === 1 || token === deadPresented[0]) {
        return Response.json(DEAD, { status: 401 });
      }
      return jsonAnswer({ served: true });
    }
    if (method === "POST" && path === COMMENTS) {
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

/** An answer as a Dispatch writes it on the wire: its status line, its header lines and
 *  `Connection: close`, an empty line, then `body` as it stands. */
function onTheWire(
  statusLine: string,
  headerLines: readonly string[],
  body: Buffer | string = ""
): Buffer {
  const head = [statusLine, ...headerLines, "Connection: close", "", ""].join("\r\n");
  return Buffer.concat([Buffer.from(head, "latin1"), Buffer.from(body)]);
}

/** A wait in a hand-written answer for a fact rather than for time: until the tools of the row
 *  have read `toolRead` from the proxy's socket ({@link untilClosed}), until Dispatch's request
 *  for the target `asked` has come and its answer's steps up to their first wait are written,
 *  until Dispatch's connection for the target `ended` has closed, until the proxy has written the
 *  head of its response to the target `headedQueued`, or destroyed its response to the target
 *  `destroyedQueued`, while that response still waited for its socket ({@link queued}), or until
 *  the proxy hangs up the connection it waits on. */
type Gate =
  | { readonly toolRead: Buffer | string }
  | { readonly asked: string }
  | { readonly ended: string }
  | { readonly headedQueued: string }
  | { readonly destroyedQueued: string }
  | { readonly hungUp: true };

/** One step of an answer the hand-written Dispatch writes: bytes as they stand, a {@link Gate}, or
 *  a wait of that many milliseconds. A wait in milliseconds is kept only where the span itself is
 *  what the row reads: JSON_401_CUT_AFTER_10's silence, during which the proxy reads a body that
 *  never comes and gives the tool nothing, so no fact on the tool's side marks its end. */
type Step = Buffer | string | number | Gate;

/**
 * A Dispatch written by hand over `node:net`, for answers `Bun.serve` does not send as they
 * stand: once a request's head has come, it records the request's target, writes the steps
 * `answers` holds for that target, byte for byte with each wait between, and ends the connection.
 * Each answer says `Connection: close` ({@link onTheWire}), so the proxy's fetch sends each request
 * on a connection of its own. `ended` holds when it ended each target's connection, `cutShort`
 * each target whose connection the proxy closed before the steps were done, and `closed` resolves
 * once every connection it took so far has closed.
 */
async function rawDispatch(answers: Readonly<Record<string, readonly Step[]>>) {
  const targets: string[] = [];
  const ended = new Map<string, number>();
  const cutShort: string[] = [];
  const closings: Promise<void>[] = [];
  const sockets = new Set<Socket>();
  const closedTargets = new Set<string>();
  /** Settles once `gate` holds for the connection `socket`, or once the proxy hangs it up. */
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
  // The proxy reads each answer over a real connection, as its bytes arrive.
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

/** A Dispatch URL nothing listens at: a server's port, once that server has stopped. */
function unreachableUrl(): string {
  const gone = Bun.serve({ port: 0, hostname: "127.0.0.1", fetch: () => new Response("") });
  const url = `http://127.0.0.1:${gone.port}`;
  gone.stop(true);
  return url;
}

/** Leaves a socket at `path` with nothing listening on it: a process that listened there and was
 *  killed before it could remove it, as a killed proxy leaves its socket. */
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

// The hang guards below are limits on a row's waits, not budgets: each row fails at once where
// the proxy never makes its socket.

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
  // What stood at each path is left as it was.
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
  expect(new Set(dispatch.received.map((asked) => asked.headers.authorization))).toEqual(
    new Set([`DPoP ${token}`])
  );
  // Each request carries a proof of its own.
  const jtis = dispatch.received.map((asked) => jwtPart(asked.headers.dpop ?? "", 1).jti);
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

  // Written by hand, since `fetch` sets its own Host, Connection and Accept-Encoding.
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
  // A second read, so two requests carry two proofs.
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
  // The end-to-end headers, as the tool sent them.
  expect(headers.accept).toBe("application/json");
  expect(headers["user-agent"]).toBe("work-cost/1");
  expect(headers["x-tool-header"]).toBe("kept");
  expect(headers["if-none-match"]).toBe('"v0"');
  expect(headers["accept-encoding"]).toBe("identity");
  // The broker token in place of the tool's, with a proof of its own bound to the trade's key.
  expect(headers.authorization).toBe(`DPoP ${token}`);
  const proof = headers.dpop ?? "";
  expect(proof).not.toBe(toolProof);
  expect(jwtPart(proof, 0).jwk).toEqual(broker.trades[0]?.jwk);
  const claims = jwtPart(proof, 1);
  expect(claims.htm).toBe("GET");
  expect(claims.htu).toBe(`${dispatch.url}/api/v1/issues`);
  expect(claims.ath).toBe(accessTokenHash(token));
  expect(typeof claims.jti).toBe("string");
  expect(jwtPart(second?.headers.dpop ?? "", 1).jti).not.toBe(claims.jti);
  // No Host of the tool's, and no hop-by-hop header.
  expect(headers.host).toBe(`127.0.0.1:${dispatch.port}`);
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
  expect((headers.connection ?? "").toLowerCase()).not.toContain("x-hop");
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
    expect(asked.headers.authorization).toBe(`DPoP ${token}`);
    const claims = jwtPart(asked.headers.dpop ?? "", 1);
    expect(claims.htm).toBe("GET");
    expect(claims.htu).toBe(`${dispatch.url}/metrics`);
    expect(claims.ath).toBe(accessTokenHash(token));
    expect(typeof claims.jti).toBe("string");
    return claims.jti;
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

  // Written by hand, since `fetch` sets a User-Agent of its own.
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
  const keys = [randomUUID(), randomUUID()];
  const body = JSON.stringify({
    body: "Shipped, café 😀.",
    actor: { kind: "session", id: SESSION },
  });

  const answers: Answer[] = [];
  for (const key of keys) {
    answers.push(
      await viaSocket(run.socket, COMMENTS, {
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

  expect(answers.map((answer) => answer.status)).toEqual([201, 201]);
  expect(answers.map((answer) => answer.headers["idempotency-key"])).toEqual(keys);
  expect(JSON.parse(answers[0]?.body.toString("utf8") ?? "")).toEqual({
    comment: { id: "c-1", issue_key: "DSP-1" },
  });
  const token = broker.tokens()[0] ?? "no trade";
  expect(dispatch.received.map((asked) => [asked.method, asked.path])).toEqual([
    ["POST", COMMENTS],
    ["POST", COMMENTS],
  ]);
  for (const [index, asked] of dispatch.received.entries()) {
    expect(asked.body.equals(Buffer.from(body))).toBe(true);
    expect(asked.headers["idempotency-key"]).toBe(keys[index] ?? "");
    expect(asked.headers["content-type"]).toBe("application/json");
    expect(asked.headers.authorization).toBe(`DPoP ${token}`);
    const claims = jwtPart(asked.headers.dpop ?? "", 1);
    expect(claims.htm).toBe("POST");
    expect(claims.htu).toBe(`${dispatch.url}${COMMENTS}`);
    expect(claims.ath).toBe(accessTokenHash(token));
  }
  const jtis = dispatch.received.map((asked) => jwtPart(asked.headers.dpop ?? "", 1).jti);
  expect(new Set(jtis).size).toBe(2);

  expect((await finish(run)).code).toBe(0);
}, 15_000);

test("refuses a target in absolute form and one that starts with // with 400 PROXY_TARGET_REFUSED, and sends nothing", async () => {
  useRowGuard(15_000);
  const broker = standInBroker({ kind: "token", seconds: 3600 });
  const dispatch = standInDispatch();
  // A host a credential carried there would reach.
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

/**
 * The path Dispatch's server serves a request at when no API route takes it: Go's `url.URL.Path`,
 * the raw path percent-decoded once, joined and cleaned by `staticHandler` (`filepath.Clean` in
 * packages/envoy/internal/dispatch/routes/router.go), which resolves `..` and collapses `//`.
 */
function routedPath(path: string): string {
  return posix.normalize(decodeURIComponent(path));
}

test("sends no request whose target names a route its raw form does not: a # and a percent-encoded slash, in each case", async () => {
  useRowGuard(15_000);
  const broker = standInBroker({ kind: "token", seconds: 3600 });
  const dispatch = standInDispatch();
  const run = await startedProxy(podProxyEnvironment(broker.url, dispatch.url));
  const body = JSON.stringify({ body: "Posted under a target that names another route." });

  // A keyed comment POST whose fragment holds the /comments: the URL the proxy sends drops it.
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
    // GETs whose %2F, in either case, Dispatch decodes to a / that a .. then climbs out of /api/.
    rawGet("/api/%2F..%2F..%2Fassets/app.js"),
    rawGet("/api/%2f..%2f..%2fassets/app.js"),
    rawGet("/api/%2F..%2f..%2Fassets/app.js"),
    rawGet("/api/..%2Fmetrics"),
    rawGet("/api/v1/..%2F..%2Fmetrics"),
    rawGet("/api/%2e%2e%2fmetrics"),
  ];
  // Each answer is the proxy's own refusal or Dispatch's; which it is, the received list says.
  for (const request of requests) await rawRequest(run.socket, request);

  // What reached Dispatch is a GET that Dispatch serves under /api/, or the keyed comment POST
  // at the comment route itself; never a POST at another route, nor a GET outside /api/.
  const outside = dispatch.received
    .filter((asked) =>
      asked.method === "POST"
        ? !/^\/api\/v1\/issues\/[^/]+\/comments$/.test(asked.path)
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
  // A Dispatch URL with a path of its own: the proxy sends the path of each request under it.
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

  // A read whose query holds a %2F, a read whose @ and // are data in its path and its query, and
  // GET /metrics and the keyed comment POST. The stand-in serves no route under /dispatch, so
  // each answer is its own 404.
  const sent = [
    rawGet("/api/v1/issues?project=DSP&q=a%2Fb"),
    rawGet("/api/@evil.example/v1?next=//evil.example/x&at=user@evil.example"),
    rawGet("/metrics"),
    keyedComment(COMMENTS),
  ];
  for (const request of sent) {
    expect(refusalOf(await rawRequest(run.socket, request)).code).toBe("NOT_FOUND");
  }
  expect(dispatch.received.map((asked) => [asked.method, asked.path, asked.query])).toEqual([
    ["GET", "/dispatch/api/v1/issues", "?project=DSP&q=a%2Fb"],
    ["GET", "/dispatch/api/@evil.example/v1", "?next=//evil.example/x&at=user@evil.example"],
    ["GET", "/dispatch/metrics", ""],
    ["POST", `/dispatch${COMMENTS}`, ""],
  ]);
  // Each reached the stand-in's own host, with a proof for the URL it was sent to.
  for (const asked of dispatch.received) {
    expect(asked.headers.host).toBe(`127.0.0.1:${dispatch.port}`);
    expect(jwtPart(asked.headers.dpop ?? "", 1).htu).toBe(`${dispatch.url}${asked.path}`);
  }

  const refused = [
    // A fragment: a bare #, and one after the query.
    rawGet("/api/v1/issues#"),
    rawGet("/api/v1/issues?project=DSP#top"),
    // A percent-encoded backslash in either case, and a percent-encoded slash in the comment POST.
    rawGet("/api/v1/issues%5CDSP-1"),
    rawGet("/api/v1/issues%5cDSP-1"),
    keyedComment("/api/v1/issues/DSP-1%2Fx/comments"),
    // A control character: a tab in the path, and U+007F in the path and in the query.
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
  // None of them reached Dispatch.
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
  expect(away.headers.location).toBe("http://elsewhere.invalid/x");
  expect(here.status).toBe(302);
  expect(here.headers.location).toBe(`${dispatch.url}/api/v1/issues`);
  // Each was asked once, and the Location of neither was asked after it.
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
  expect(blob.headers.etag).toBe('"v1"');
  expect(blob.headers["x-dispatch-test"]).toBe("kept");
  expect(blob.body.length).toBe(BLOB_BYTES);
  expect(blob.body.equals(dispatch.blob)).toBe(true);

  // Dispatch's own refusals come back with its own status and code.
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

  // Written by hand, so the row reads the proxy's header lines and its body's framing as they
  // came over the socket.
  const paths = [BLOB_PATH, "/api/v1/issues/DSP-403", "/api/v1/issues/DSP-404"];
  const answers = new Map<string, Answer>();
  for (const path of paths) answers.set(path, await rawRequest(run.socket, rawGet(path)));

  expect(dispatch.answered.map((answered) => answered.path)).toEqual(paths);
  for (const { path, headers: sent } of dispatch.answered) {
    const answer = answers.get(path);
    // Dispatch sent a length, and no content encoding.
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

/** One answer a row of the framing table must read, in order, on its connection. */
interface Expected {
  readonly status: number;
  /** The `Content-Length` it must carry, as Dispatch sent it; undefined where it must carry
   *  none. */
  readonly length?: string;
  /** Whether it must come under `Transfer-Encoding: chunked`. */
  readonly chunked: boolean;
  /** Headers it must carry as Dispatch sent them, by lower-case name. */
  readonly headers?: Readonly<Record<string, string>>;
  /** The body bytes the tool must read, its chunks decoded, as `cut` says it reads them. Of a
   *  whole answer they are Dispatch's body; of a cut one they are not always the bytes Dispatch
   *  sent before the cut: of a JSON 401 that breaks off after 10 bytes, the tool reads none. */
  readonly body: Buffer | string;
  /**
   * Whether the answer is cut, Dispatch's broken off or the tool's hung up on, and how the tool
   * must read its body. `false`: the answer is whole, its body exactly `body`. `"exact"`: the tool
   * must read exactly `body`, fewer bytes than its `Content-Length` or chunks with no last chunk,
   * then the close. `"anyStart"`: the tool must read any start of `body`, the empty one included,
   * then the close; this is for bytes that came in the same read as Dispatch's close, of which
   * Bun's fetch most often yields none. The tool never reads a cut answer whole.
   */
  readonly cut: false | "exact" | "anyStart";
}

/** One row of the framing table. */
interface FramingRow {
  /** The case, as the row's name and each of its failures say it. */
  readonly name: string;
  /** The steps the stand-in Dispatch writes for each target it is asked. */
  readonly dispatch: Readonly<Record<string, readonly Step[]>>;
  /** The requests the tool writes on its one connection, in order. */
  readonly requests: readonly string[];
  readonly side?: ToolSide;
  /** The answers the tool must read on that connection up to its close. */
  readonly answers: readonly Expected[];
  /** A start of the body of the answer to `FRAMED` that the tool must read before Dispatch ends
   *  that answer: the proxy streams a body as it comes. */
  readonly streamed?: string;
  /** The targets whose connection the proxy must close before Dispatch ends it, the answers it
   *  stops reading once the tool hung up; it reads every other answer to Dispatch's end. */
  readonly cutShort?: readonly string[];
}

/** The targets the framing rows ask for: the answer each row is about, a slow answer that a
 *  pipelined request waits behind, a second answer, and a second long one. */
const FRAMED = "/api/v1/issues";
const SLOW = "/api/v1/slow";
const SECOND = "/api/v1/second";
const NEXT = "/api/v1/next";

const LISTING = JSON.stringify(ISSUES);
const SECOND_BODY = JSON.stringify({ second: true });
const GZIP = gzipSync(LISTING);
/** The first 10 bytes of an answer of 100. */
const TEN_OF_100 = '[{"key":"D';
const MIB = 1024 * 1024;
const FIRST_64_KIB = randomBytes(64 * 1024);

/** One chunk of the chunked coding, and the last chunk with no trailer. */
function chunk(text: string): string {
  return `${Buffer.byteLength(text).toString(16)}\r\n${text}\r\n`;
}
const LAST_CHUNK = "0\r\n\r\n";

/** Dispatch's issue list, whole, with its `Content-Length`. */
const LISTING_STEPS: readonly Step[] = [
  onTheWire(
    "HTTP/1.1 200 OK",
    ["Content-Type: application/json", `Content-Length: ${LISTING.length}`],
    LISTING
  ),
];

/** The second answer each row asks for. It is chunked, so it reads the same whatever a proxy does
 *  with a `Content-Length`, and a row fails only on its own case. */
const SECOND_STEPS: readonly Step[] = [
  onTheWire("HTTP/1.1 200 OK", ["Content-Type: application/json", "Transfer-Encoding: chunked"]),
  chunk(SECOND_BODY) + LAST_CHUNK,
];

/** A slow answer of 15 bytes in five writes, which a pipelined request's answer queues behind: it
 *  starts once the queued request has reached Dispatch, writes each three bytes once the tool has
 *  read the ones before them, and holds its last six until the proxy has destroyed the queued
 *  answer for its break-off. Dispatch's close of the queued request's connection comes before
 *  that, and a slow answer that ended in between would hand the queued answer its socket, so the
 *  queued answer would break off no longer queued. */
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

/** {@link SLOW_STEPS} with its last six held only until Dispatch's connection for the queued
 *  request has closed. A queued answer whose bytes reach the response's high water mark is read no
 *  further until its turn (`HeldWhileQueued` in dispatch-proxy.ts), so the proxy meets its
 *  break-off only after the slow answer ends, and never destroys it while it is queued. */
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

/** An answer of 100000 bytes still on its way when the tool hangs up: 100 bytes, 100 more once the
 *  tool has read them and `hold` holds, then nothing until the proxy hangs up Dispatch's
 *  connection. */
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

/** Dispatch's answer with its status line and headers, cut before the first byte of the body
 *  its head promises. */
function cutBeforeBody(statusLine: string, length: number): readonly Step[] {
  return [onTheWire(statusLine, ["Content-Type: application/json", `Content-Length: ${length}`])];
}

/** Dispatch's JSON 401 of 100 bytes, cut after its first 10: they come in a write of their own
 *  after the head, and the close 300 ms after them. */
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

/**
 * The framing table: each kind of answer Dispatch gives, whole or cut, on a connection that asks
 * for a close, one kept alive, and one that pipelines a request behind a slow answer, and a tool
 * that hangs up mid-body. A whole answer on a pipelined connection is the slow answer of each
 * pipelined row, and a hang-up on a connection that asks for a close is the keep-alive one's case:
 * the proxy does nothing else for either. Above each row, what it guards.
 */
function framingRows(): readonly FramingRow[] {
  return [
    // A proxy that drops Dispatch's Content-Length and sends the body chunked.
    {
      name: "a whole answer with Content-Length, on a connection that asks for a close",
      dispatch: { [FRAMED]: LISTING_STEPS },
      requests: [rawGet(FRAMED)],
      answers: [
        { status: 200, length: String(LISTING.length), chunked: false, body: LISTING, cut: false },
      ],
    },
    // The same on a kept connection, and a proxy that closes it after a whole answer.
    {
      name: "a whole answer with Content-Length, on a keep-alive connection, then a second request on it",
      dispatch: { [FRAMED]: LISTING_STEPS },
      requests: [keptGet(FRAMED), rawGet(SECOND)],
      answers: [
        { status: 200, length: String(LISTING.length), chunked: false, body: LISTING, cut: false },
        SECOND_ANSWER,
      ],
    },
    // A proxy that sends no last chunk.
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
    // A proxy that drops Content-Length under a Content-Encoding other than identity.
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
    // A proxy that keeps Content-Length beside Transfer-Encoding, so the tool misreads the rest.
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
    // A proxy that adds a Content-Length to a 204.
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
    // A proxy that drops Dispatch's Content-Length, here a 304's, which frames no body.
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
    // A proxy that sends no head before the first body byte: the tool reads Bun's stock 200.
    {
      name: "a 503 cut before its first body byte, on a connection that asks for a close",
      dispatch: { [FRAMED]: cutBeforeBody("HTTP/1.1 503 Service Unavailable", 64) },
      requests: [rawGet(FRAMED)],
      answers: [
        { status: 503, length: "64", chunked: false, headers: JSON_TYPE, body: "", cut: "exact" },
      ],
    },
    // The same, on a connection the tool keeps.
    {
      name: "a 503 cut before its first body byte, on a keep-alive connection",
      dispatch: { [FRAMED]: cutBeforeBody("HTTP/1.1 503 Service Unavailable", 64) },
      requests: [keptGet(FRAMED)],
      answers: [
        { status: 503, length: "64", chunked: false, headers: JSON_TYPE, body: "", cut: "exact" },
      ],
    },
    // The same for a JSON 401, whose body the proxy reads for BROKER_TOKEN_NOT_ACTIVE first.
    {
      name: "a 401 cut before its first body byte, on a connection that asks for a close",
      dispatch: { [FRAMED]: cutBeforeBody("HTTP/1.1 401 Unauthorized", 100) },
      requests: [rawGet(FRAMED)],
      answers: [
        { status: 401, length: "100", chunked: false, headers: JSON_TYPE, body: "", cut: "exact" },
      ],
    },
    // The same, on a connection the tool keeps.
    {
      name: "a 401 cut before its first body byte, on a keep-alive connection",
      dispatch: { [FRAMED]: cutBeforeBody("HTTP/1.1 401 Unauthorized", 100) },
      requests: [keptGet(FRAMED)],
      answers: [
        { status: 401, length: "100", chunked: false, headers: JSON_TYPE, body: "", cut: "exact" },
      ],
    },
    // A proxy that gives back a JSON 401 before it reads the 401's body for
    // BROKER_TOKEN_NOT_ACTIVE. Where that body breaks off, the proxy's read of it reaches the
    // break-off first, and on Bun 1.4.4 the body it then gives back yields none of the 10 bytes
    // Dispatch sent: the tool reads the 401's status line and headers, no body byte, then the
    // close.
    {
      name: "a JSON 401 cut after 10 of its 100 bytes, on a connection that asks for a close",
      dispatch: { [FRAMED]: JSON_401_CUT_AFTER_10 },
      requests: [rawGet(FRAMED)],
      answers: [
        { status: 401, length: "100", chunked: false, headers: JSON_TYPE, body: "", cut: "exact" },
      ],
    },
    // The same, on a connection the tool keeps.
    {
      name: "a JSON 401 cut after 10 of its 100 bytes, on a keep-alive connection",
      dispatch: { [FRAMED]: JSON_401_CUT_AFTER_10 },
      requests: [keptGet(FRAMED)],
      answers: [
        { status: 401, length: "100", chunked: false, headers: JSON_TYPE, body: "", cut: "exact" },
      ],
    },
    // A catch that destroys only the response's socket, which a queued response does not have. The
    // tool reads the slow answer whole, then the close, and nothing of the queued 503.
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
    // A proxy that drops Dispatch's Content-Length from an answer that breaks off, or drops the
    // bytes it had at the break-off.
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
    // A proxy that ends an answer whole where its last bytes come in the same read as Dispatch's
    // close. Bun's fetch most often yields none of the bytes in that read, so the tool may read
    // any start of the 10, the empty one included; it still reads the answer as cut.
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
    // A proxy that ends a cut chunked answer, or drops the chunk it had at the break-off.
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
    // A proxy that holds a body until it is whole.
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
    // A proxy that drops Dispatch's Content-Length, or the bytes it had at the break-off, on a body
    // of many reads.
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
    // The same catch, for a queued response that took body bytes before its break-off. The tool
    // reads the slow answer whole, then the close, and nothing of the queued one.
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
    // A proxy that reads on, fails or stops serving after a hang-up.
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
    // The same for the queued response, which has no socket. The tool reads the first answer cut,
    // then the close, and nothing of the queued one. The proxy counts a request once Dispatch has
    // answered it, and the tool's hang-up stops the queued request's fetch, so the bytes that let
    // the tool hang up wait until the proxy has written the queued answer's head.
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

/** What a framing row asserts of one answer, in a shape `toEqual` prints whole on a failure. */
interface Seen {
  readonly status: number;
  readonly length: string | undefined;
  readonly chunked: boolean;
  readonly headers: Readonly<Record<string, string | undefined>>;
  readonly whole: boolean;
  /** The name {@link readRule} gives the body the row expects, where the tool read that body; else
   *  the bytes the tool read in its place. */
  readonly body: string;
}

/** {@link Seen} of an answer the tool read, set against the one the row expects there. */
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

/** {@link Seen} of the answer a framing row expects. */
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

/** How the tool must read the answer a framing row expects, by its `cut`: whether whole, the name
 *  {@link Seen} gives its body, and whether a body the tool read is that body. Where the row
 *  expects no answer, the rule is a whole one's with an empty body. */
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

// Each row reads the tool's side byte for byte up to the connection's close, then asks for a
// second answer on a new connection, so every row also shows that the proxy serves on. Each read
// fails before the row's guard, naming the row, where the connection does not close; and Bun's test
// runner fails a row in which the proxy leaves an unhandled rejection.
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
  expect(dispatch.received.map((asked) => [asked.path, asked.headers.authorization])).toEqual([
    [DEAD_FIRST, `DPoP ${tokens[0]}`],
    [DEAD_FIRST, `DPoP ${tokens[1]}`],
  ]);
  const { code, stderr } = await finish(run);
  expect(code).toBe(0);
  expect(lastLine(stderr)).toBe(exitLine(2, 2, 1));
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
  // The proxy starts its command with Bun.spawn in this process; each call goes through to it,
  // and what had happened by then is kept, so the order is read rather than raced.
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
    const code = await within(run.exited, 10_000, "dispatch proxy exited once its command ended");
    expect({ code, stderr: run.printed.stderr }).toMatchObject({ code: 0 });
    expect(lastLine(run.printed.stderr)).toBe(exitLine(1, 1, 0));
  } finally {
    spawned.mockRestore();
  }
  expect(atSpawn).toEqual([{ trades: 1, socketMade: true }]);

  const seen: unknown = JSON.parse(readFileSync(report, "utf-8"));
  // The command's one connection, made as it started, was accepted and answered.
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
  // The token's life is the broker's `expires_in`, counted on the token client's clock, which
  // reads Date.now: the row moves that clock past the lapse rather than wait it out. Only the
  // date moves; every timer still runs on the real clock.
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
  // An hour's token renews at its half life, 30 min after its trade, on the token client's clock
  // (Date.now, which setSystemTime moves): the row moves the clock past that half life, where the
  // token has half an hour left, so the renewal is due but the token is live for the whole row.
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
  // The renewal was asked for and answered 503, so the broker saw a trade after the first.
  expect(broker.trades.length).toBeGreaterThan(1);
  expect(broker.trades.some((trade) => trade.status === 503)).toBe(true);
  const tokens = broker.tokens();
  expect(tokens).toHaveLength(1);
  expect(dispatch.received.map((asked) => asked.headers.authorization)).toEqual(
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

/** A request the proxy refuses with 405, how it is sent, and the one command its answer names;
 *  its answer names no command where `names` is not set. */
interface RefusedRequest {
  readonly what: string;
  readonly send: (socket: string) => Promise<Answer>;
  readonly names?: string;
  /** A HEAD's answer, which carries no body. */
  readonly bodiless?: boolean;
}

/** The methods and paths the proxy does not send, each one of the 405 table's rows. */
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
      what: "POST /api/v1/issues/DSP-1/comments with no Idempotency-Key",
      send: sent("POST", COMMENTS, json, body),
      names: "comment",
    },
    {
      what: "POST /api/v1/issues/DSP-1/messages with an Idempotency-Key",
      send: sent("POST", "/api/v1/issues/DSP-1/messages", keyed(), body),
      names: "message",
    },
    {
      what: "POST /api/v1/issues/DSP-1/comments/x with an Idempotency-Key",
      send: sent("POST", `${COMMENTS}/x`, keyed(), body),
      names: "api",
    },
    {
      what: "POST /api/v1/issues/DSP-1/artifacts/spec/edits with an Idempotency-Key",
      send: sent("POST", "/api/v1/issues/DSP-1/artifacts/spec/edits", keyed(), body),
      names: "api",
    },
    // A write outside /api/v1, which dispatch api does not send either.
    { what: "POST /healthz", send: sent("POST", "/healthz", json, body) },
    { what: "POST /metrics", send: sent("POST", "/metrics", json, body) },
    { what: "GET /metrics/x", send: sent("GET", "/metrics/x"), names: "api" },
    { what: "GET /metrics/", send: sent("GET", "/metrics/"), names: "api" },
    { what: "GET /livez", send: sent("GET", "/livez"), names: "api" },
    { what: "GET /healthz", send: sent("GET", "/healthz"), names: "api" },
    { what: "GET /", send: sent("GET", "/"), names: "api" },
    { what: "GET /apix", send: sent("GET", "/apix"), names: "api" },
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

  for (const { what, send, names, bodiless } of refusedRequests()) {
    const answer = await send(run.socket);
    expect({ what, status: answer.status }).toEqual({ what, status: 405 });
    if (bodiless === true) continue;
    expect(answer.headers["content-type"] ?? "", what).toStartWith("application/json");
    const { code, error } = refusalOf(answer);
    expect({ what, code }).toEqual({ what, code: "PROXY_METHOD_REFUSED" });
    expect(error, what).toContain("/api/");
    expect(error, what).toContain("/metrics");
    // The command to use where a dispatch command sends the request, and none where none does.
    expect({ what, error, commands: namedCommands(error) }).toEqual({
      what,
      error,
      commands: names === undefined ? [] : [names],
    });
  }

  expect(dispatch.received).toEqual([]);
  expect((await finish(run)).code).toBe(0);
}, 20_000);

/** One request but a GET that a DispatchClient method sends, as the client sends it. */
interface ClientWrite {
  readonly call: ClientMethod;
  readonly method: string;
  /** The path and the query. */
  readonly target: string;
  /** Its `Idempotency-Key`; null for a request that carries none, a PUT or a DELETE. */
  readonly key: string | null;
}

/** Dispatch's answer to a request it has no route for, as a build older than the route answers
 *  it (`isNoRoute` in dispatch-http.ts). */
function noRouteAnswer(method: string, path: string): Response {
  const error = `${NO_ROUTE_MESSAGE_PREFIX}${method} ${path}`;
  return Response.json({ code: "NOT_FOUND", error }, { status: 404 });
}

/**
 * Each request but a GET that each call of `CALLS` sends, as DispatchClient sends it. The calls run
 * twice: first with each request answered `{}`, then with each request answered as a Dispatch
 * answers a route it does not have. So a call that asks an older route when Dispatch has no route
 * for the newer one (`DispatchNoRouteError`) sends the older route too, as
 * `syncArchitectureSources` sends `POST /api/v1/projects/{key}/architecture-source/sync`. A
 * request that a call sends more than once is kept once.
 */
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

/**
 * The command that the refusal of each request but a GET of each DispatchClient method names: the
 * `dispatch` command that sends that request (`dispatch-commands/`), or `api` where no named
 * command sends it, since `dispatch api --method` sends it. A method that sends such a request and
 * has no entry fails the walk below, and so does an entry for a method that sends none.
 */
const COMMAND_OF: Partial<Record<ClientMethod, string>> = {
  issue: "issue",
  updateIssue: "issue-update",
  // `dispatch issue-update` with --include-children or --unlink-children.
  changeIssueStatus: "issue-update",
  // Its dry run, which `dispatch issue-update` asks before a close with one of them posts its reason.
  dryRunStatusChange: "issue-update",
  claimIssue: "claim",
  releaseIssueClaim: "claim",
  ask: "ask",
  artifactAsk: "ask",
  editAsk: "edit-ask",
  resolveAsk: "resolve-ask",
  answerAsk: "answer",
  followAsk: "follow",
  unfollowAsk: "unfollow",
  followCommentThread: "follow",
  unfollowCommentThread: "unfollow",
  comment: "comment",
  // `dispatch suggest` sends the requests that `dispatch comment` sends.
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
  // `dispatch message` that answers a direct message, and the pictures of that answer.
  messageReply: "message",
  agentArtifact: "message",
  editMessage: "edit-message",
  deleteMessage: "delete-message",
  agentMessage: "send-to-agent",
  artifact: "artifact",
  projectArtifact: "artifact",
  deleteArtifact: "artifact-delete",
  restoreArtifact: "artifact-restore",
  // `dispatch artifact` checks an inline text before it uploads the text.
  markdownRoundTrip: "artifact",
  // And a Markdown `--path` file's bytes, the same check of a file.
  fileRoundTrip: "artifact",
  docEdit: "doc-edit",
  renameArtifact: "artifact-rename",
  requestApproval: "request-approval",
  planApprove: "plan-approve",
  reviewArtifact: "review",
  recordResult: "result",
  dryRunResult: "result",
  retractResult: "result",
  // A CI job's record of its result of a check of the spec files (`dispatch result --project`).
  recordSpecCheckResult: "result",
  recordDeploy: "deploy",
  writeHandoff: "handoff-write",
  // The reasoning nodes' writes, each sent by its own command.
  invokeLens: "lens",
  addLensFinding: "finding",
  writeRisk: "risk",
  writeConstraint: "constraint",
  writePointer: "pointer",
  writeNodeState: "state",
  settleNode: "settle",
  convertPremortem: "premortem-convert",
  createProject: "project",
  turnOnProvenSessions: "project-update",
  turnOffProvenSessions: "project-update",
  related: "related",
  deliveryRankAcross: "delivery-rank",
  deliveryRank: "delivery-rank",
  // The route, and the older route where Dispatch has no route for the newer one.
  syncArchitectureSources: "architecture-sync",
  syncArchitectureSource: "architecture-sync",
  // `dispatch architecture-source --action add` and `--action remove`.
  putArchitectureSource: "architecture-source",
  deleteArchitectureSource: "architecture-source",
  // `dispatch spec-source --action add` and `--action remove`.
  putSpecSource: "spec-source",
  deleteSpecSource: "spec-source",
  // The host plugins' reply to a delivery. No command calls it, but its reply to a message is the
  // request that `messageReply` sends.
  deliveryReply: "message",
  // `dispatch api --method` sends the route its caller names, with no key; the walk's call names
  // the issue comment route, whose refusal without a key names `dispatch comment`.
  sendRoute: "comment",
  // No named command sends these requests, so `dispatch api --method` is the one to use.
  acceptMessageDelivery: "api",
  nameArtifactVersion: "api",
};

/** The methods whose request is the one write that the proxy sends with its key, a comment
 *  POST on an issue: the walk sends their request with no key, which the proxy refuses. */
const SENT_WITH_A_KEY: Partial<Record<ClientMethod, true>> = { comment: true, suggest: true };

test("refuses each write DispatchClient sends with 405 PROXY_METHOD_REFUSED, names the dispatch command that sends it, else dispatch api with the write's method, and sends nothing", async () => {
  useRowGuard(20_000);
  // `CALLS` calls each method of the client.
  expect(clientMethodNames().sort()).toEqual(Object.keys(CALLS).sort());
  const writes = await clientWrites();
  // Each method that sends a request but a GET has its entry, and each entry's method sends one.
  const calls = [...new Set<string>(writes.map(({ call }) => call))].sort();
  expect(calls).toEqual(Object.keys(COMMAND_OF).sort());
  // The older sync route, which the client asks only where Dispatch has no route for the newer one.
  const shapes = writes.map(({ method, target }) => `${method} ${target}`);
  expect(shapes).toContain("POST /api/v1/projects/DSP/architecture-source/sync");

  const broker = standInBroker({ kind: "token", seconds: 3600 });
  const dispatch = standInDispatch();
  const run = await startedProxy(podProxyEnvironment(broker.url, dispatch.url));
  for (const { call, method, target, key } of writes) {
    const headers: Record<string, string> = {};
    if (key !== null && SENT_WITH_A_KEY[call] !== true) headers[IDEMPOTENCY_KEY_HEADER] = key;
    const answer = await viaSocket(run.socket, target, { method, headers });
    const { code, error } = refusalOf(answer);
    // Each call has its entry (above); "" is no command, so a refusal never matches it.
    const command = COMMAND_OF[call] ?? "";
    // `dispatch api` is named with the method that sends the write, not as the GET it sends alone.
    const methodNamed = command !== "api" || error.includes(`dispatch api --method ${method} `);
    const seen = { status: answer.status, code, commands: namedCommands(error), methodNamed };
    expect({ call, method, target, ...seen }).toEqual({
      call,
      method,
      target,
      status: 405,
      code: "PROXY_METHOD_REFUSED",
      commands: [command],
      methodNamed: true,
    });
  }

  expect(dispatch.received).toEqual([]);
  const exit = await finish(run);
  expect(exit.code).toBe(0);
  expect(lastLine(exit.stderr)).toBe(exitLine(0, 1, 0));
}, 20_000);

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

  // `--socket=<path>` is the same flag, and every word after `--` is the command's, flags or not.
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

  // Its refusals: the checks of the run itself, each exit 2, with nothing started.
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
  // The projected token is the pod's identity: a dry run reads nothing a trade would send.
  expect(`${dry.stdout}${dry.stderr}`).not.toContain(projectedToken);
});

// An answer queued behind another on a pipelined connection, and not cut, streams as an answer
// that is not queued does, two setImmediate turns after its turn comes (`HeldWhileQueued` in
// dispatch-proxy.ts): the tool reads its first frame before Dispatch writes the second, which
// Dispatch writes only once the tool has read the first. A proxy that held a queued answer until it
// was whole would hold this row until its read fails.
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

// The bound of the queued answer's hold (`HeldWhileQueued` in dispatch-proxy.ts): a queued answer
// whose bytes reach the response's high water mark is read no further until its turn, so the proxy
// meets a break-off behind them only after it wrote what it held. Which of the two the proxy meets
// first turns on how Bun's fetch splits the bytes and when it hands on the break-off, so the tool
// reads either nothing of the queued answer or its head and a start of the bytes Dispatch sent;
// never more than Dispatch sent, and never the answer whole.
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
  // The slow answer, then at most one more: the queued answer, if the proxy wrote any of it.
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

/** A worker of task-order-worker.ts in `role`, the two cells it shares with this thread, and each
 *  message it posts this thread handed to `onMessage`. */
function taskOrderWorker(
  role: "post" | "serve",
  onMessage: (data: unknown) => void
): { readonly worker: Worker; readonly cells: Int32Array } {
  const worker = new Worker(new URL("./task-order-worker.ts", import.meta.url).href);
  const cells = new Int32Array(new SharedArrayBuffer(8));
  worker.onmessage = (event: MessageEvent) => onMessage(event.data);
  worker.postMessage({ role, cells: cells.buffer });
  return { worker, cells };
}

/** Holds this thread, so its event loop runs nothing, until the worker stores `value` or more in
 *  cell 1 of `cells`; fails at the row's deadline (`timeLeft`), naming `what`. */
function heldUntil(cells: Int32Array, value: number, what: string): void {
  for (let seen = Atomics.load(cells, 1); seen < value; seen = Atomics.load(cells, 1)) {
    const left = timeLeft();
    if (left === 0) throw new Error(`gave up waiting for ${what} at the row's deadline`);
    Atomics.wait(cells, 1, seen, left);
  }
}

/** Workers of task-order-worker.ts, once each has started: `post(index)` has the worker at `index`
 *  post this thread its one task, and holds this thread until it has; this thread then hands that
 *  task's message to `onPosted`. */
async function taskPosters(
  count: number,
  onPosted: (index: number) => void
): Promise<{ readonly post: (index: number) => void; readonly stop: () => void }> {
  let stopped = false;
  const posters = Array.from({ length: count }, (_, index) => {
    const started = Promise.withResolvers<void>();
    const { worker, cells } = taskOrderWorker("post", (data) => {
      if (data === "ready") started.resolve();
      else if (!stopped) onPosted(index);
    });
    return { worker, cells, started: started.promise };
  });
  const stop = (): void => {
    stopped = true;
    for (const { worker, cells } of posters) {
      Atomics.store(cells, 0, 1);
      Atomics.notify(cells, 0);
      worker.terminate();
    }
  };
  try {
    await settled(
      `${count} posting workers started`,
      Promise.all(posters.map(({ started }) => started))
    );
  } catch (error) {
    stop();
    throw error;
  }
  const cellsAt = (index: number): Int32Array => {
    const poster = posters[index];
    if (poster === undefined) throw new Error(`no posting worker ${index}`);
    return poster.cells;
  };
  return {
    post: (index) => {
      const cells = cellsAt(index);
      Atomics.store(cells, 0, 1);
      Atomics.notify(cells, 0);
      heldUntil(cells, 1, `posting worker ${index} posted its task`);
    },
    stop,
  };
}

// `HeldWhileQueued` (dispatch-proxy.ts) lets go of a queued answer's bytes two setImmediate turns
// after the answer's turn comes. It rests on this order of Bun 1.4.4's event loop: a task posted
// before the first setImmediate is set runs before the second, also where the tick that set it
// took posted tasks the most times a tick does (once at its start, and eight times more,
// `CONCURRENT_REFILLS_PER_TICK`), so that the task stays posted past that tick and one setImmediate
// runs before it. Ten workers each post one task. Each of the first nine tasks has the next worker
// post while this thread is held in it, so the tick takes the first at its start and one at each
// refill; the ninth has the tenth post the task the row watches, and sets both turns. A Bun whose
// loop takes tasks otherwise fails the row.
test("Bun's order that a queued answer's hold rests on: a task posted before two setImmediate turns runs before them, also where it runs after one", async () => {
  const order: string[] = [];
  const turns = Promise.withResolvers<void>();
  const posters = await taskPosters(10, (index) => {
    if (index < 8) {
      posters.post(index + 1);
      return;
    }
    if (index === 8) {
      posters.post(9);
      setImmediate(() => order.push("one turn"));
      setImmediate(() =>
        setImmediate(() => {
          order.push("two turns");
          turns.resolve();
        })
      );
      return;
    }
    order.push("the task posted in the tick's last run");
  });
  try {
    // From a setImmediate, which runs between two ticks: the next tick takes the first task at its
    // start.
    setImmediate(() => posters.post(0));
    await settled("two setImmediate turns after the ninth task", turns.promise);
  } finally {
    posters.stop();
  }
  expect(order).toEqual(["one turn", "the task posted in the tick's last run", "two turns"]);
});

// The other half of that order, in Bun 1.4.4's fetch: its HTTP thread posts one task per fetch and
// folds each later chunk, and the end, into that fetch's task while the task waits
// (`FetchTasklet::callback`). So an answer's task, posted for bytes that came before another answer
// broke off, carries the bytes and the end that came after, as the slow answer's task does in the
// pipelined row of the framing table; and the break-off, posted before this thread runs either,
// runs before two setImmediate turns set at that end. The worker writes while this thread is held,
// and lets it go only once its fetch of /c has reached its server: Bun's HTTP thread starts a
// request only between two whole passes of its loop (`drain_events` in src/http/HTTPThread.rs), so
// by then the pass that closed /a has also folded /a's end into /a's task. Which of the two
// fetches' tasks Bun posts first turns on which socket its HTTP thread reads first, so the row asks
// nothing of that order.
test("Bun's fetch folds later bytes and the end into an answer's waiting task, and a break-off posted before them runs before two setImmediate turns", async () => {
  const port = Promise.withResolvers<number>();
  const { worker, cells } = taskOrderWorker("serve", (data) => {
    if (typeof data === "object" && data !== null && "port" in data)
      port.resolve(Number(data.port));
  });
  try {
    const at = `http://127.0.0.1:${await settled("the worker's server port", port.promise)}`;
    const [a, b] = await settled(
      "the heads of the answers to /a and /b",
      Promise.all([fetch(`${at}/a`), fetch(`${at}/b`)])
    );
    const aBody = a.body?.getReader();
    const bBody = b.body?.getReader();
    if (aBody === undefined || bBody === undefined) throw new Error("an answer came with no body");
    // A read's value, or "(end)" where the read found the body's end and so carries none.
    const text = (value: Uint8Array | undefined): string =>
      value === undefined ? "(end)" : Buffer.from(value).toString("latin1");
    expect(text((await settled("/a's first bytes", aBody.read())).value)).toBe("aaa");
    expect(text((await settled("/b's first bytes", bBody.read())).value)).toBe(TEN_OF_100);

    const order: string[] = [];
    const turns = Promise.withResolvers<void>();
    bBody.read().then(
      (part) => order.push(`b: ${text(part.value)}`),
      () => order.push("b: broke off")
    );
    void (async () => {
      for (let part = await aBody.read(); !part.done; part = await aBody.read()) {
        order.push(`a: ${text(part.value)}`);
      }
      order.push("a: end");
      setImmediate(() =>
        setImmediate(() => {
          order.push("two turns");
          turns.resolve();
        })
      );
    })().catch(() => {
      order.push("a: broke off");
      turns.resolve();
    });
    worker.postMessage("go");
    heldUntil(cells, 1, "the worker wrote /a's last bytes, the fetch closed /a, and /c reached it");
    await settled("two setImmediate turns after /a's end", turns.promise);
    const fetchA = order.filter((step) => step.startsWith("a: "));
    expect(fetchA, `${order}`).toEqual(["a: bbbccc", "a: end"]);
    expect(order.indexOf("b: broke off"), `${order}`).toBeGreaterThan(-1);
    expect(order.indexOf("b: broke off"), `${order}`).toBeLessThan(order.indexOf("two turns"));
  } finally {
    worker.terminate();
  }
});
