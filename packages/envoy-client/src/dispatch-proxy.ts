import { lstatSync, rmSync } from "node:fs";
import {
  createServer,
  type IncomingHttpHeaders,
  type IncomingMessage,
  type Server,
  type ServerResponse,
} from "node:http";
import { constants } from "node:os";
import type { Duplex } from "node:stream";
import {
  API_ROUTE_PATTERN,
  DISPATCH_API_METHODS,
  isSessionMoveRoute,
  sessionMoveReservationMethod,
} from "@legion/contracts/dispatch-tools";
import { withoutTrailingSlashes } from "@legion/contracts/trailing-slash";
import { brokerTokenFor } from "./broker-credential";
import { writeRoute } from "./dispatch-commands/api";
import type { ActiveDispatchConfig } from "./dispatch-config";
import { DISPATCH_TOOL_DEADLINE_MS, tokenNotLive } from "./dispatch-http";
import { proxyExitLine } from "./dispatch-proxy-command";
import { hasErrnoCode, messageFor } from "./errors";
import { tradeFailureReason } from "./trade-failure";

export interface DispatchProxyRun {
  readonly socket: string;
  readonly command: readonly string[];
  readonly env: Readonly<Record<string, string>>;
  readonly commandEnv: Readonly<Record<string, string>>;
  readonly cwd: string;
  readonly config: ActiveDispatchConfig;
  readonly sessionId: string;
  readonly userAgent?: string | undefined;
  readonly stderr: (text: string) => void;
}

const CANNOT_START = 2;
const COMMAND_NOT_FOUND = 127;
const COMMAND_CANNOT_RUN = 126;

const FORWARDED = ["SIGTERM", "SIGINT", "SIGHUP"] as const;
type Forwarded = (typeof FORWARDED)[number];

type ProxyRefusal =
  | { readonly status: 400; readonly code: "PROXY_TARGET_REFUSED" }
  | { readonly status: 405; readonly code: "PROXY_METHOD_REFUSED" }
  | { readonly status: 502; readonly code: "PROXY_TRADE_REFUSED" | "PROXY_DISPATCH_UNREACHABLE" };

const TARGET_REFUSED = { status: 400, code: "PROXY_TARGET_REFUSED" } as const;
const METHOD_REFUSED = { status: 405, code: "PROXY_METHOD_REFUSED" } as const;
const TRADE_REFUSED = { status: 502, code: "PROXY_TRADE_REFUSED" } as const;
const DISPATCH_UNREACHABLE = { status: 502, code: "PROXY_DISPATCH_UNREACHABLE" } as const;

const SENDS =
  "The proxy sends a GET whose path starts with /api/, a GET whose path is /metrics, a GET whose path is /assets/<name>.js.map, and a POST to /api/v2/comments, /api/v2/issues/<key>/comments or /api/v1/issues/<key>/comments that carries an Idempotency-Key header, and nothing else.";

const HOP_BY_HOP = new Set([
  "connection",
  "keep-alive",
  "proxy-connection",
  "proxy-authenticate",
  "proxy-authorization",
  "te",
  "trailer",
  "transfer-encoding",
  "upgrade",
]);

const NOT_COPIED = new Set([
  ...HOP_BY_HOP,
  "host",
  "expect",
  "authorization",
  "dpop",
  "accept-encoding",
  "content-length",
]);

const COMMENT_PATH = /^\/api\/(?:v2\/comments|v[12]\/issues\/[^/]+\/comments)$/;

const SOURCE_MAP_PATH = /^\/assets\/[A-Za-z0-9._-]+\.js\.map$/;

class Tally {
  requests = 0;
  readonly tokens = new Set<string>();
  renewed = 0;

  line(): string {
    return proxyExitLine(this.requests, this.tokens.size, this.renewed);
  }
}

export function socketPathTaken(socket: string): string | undefined {
  try {
    lstatSync(socket);
  } catch (error) {
    if (hasErrnoCode(error, "ENOENT")) return undefined;
    return `dispatch proxy: the socket path ${socket} cannot be read: ${messageFor(error)}`;
  }
  return `dispatch proxy: the socket path ${socket} exists. The proxy makes its socket new and refuses a path that exists, a socket a killed proxy left behind included. Give it a path in a new directory (mktemp -d).`;
}

export async function runDispatchProxy(run: DispatchProxyRun): Promise<number> {
  const say = (line: string): void => run.stderr(`${line}\n`);
  const tally = new Tally();

  const beforeStart = new AbortController();
  let caught: Forwarded | undefined;
  let child: Bun.Subprocess | undefined;
  const handlers = FORWARDED.map((signal) => {
    const handler = (): void => {
      if (child === undefined) {
        caught ??= signal;
        beforeStart.abort(new Error(`${signal} arrived before the command started`));
        return;
      }
      try {
        child.kill(signal);
      } catch {}
    };
    process.on(signal, handler);
    return [signal, handler] as const;
  });
  const endedBySignal = (signal: Forwarded): number => {
    say(`dispatch proxy: ${signal} arrived before the command started, so it runs no command.`);
    return 128 + constants.signals[signal];
  };

  const server = proxyServer(run, tally);
  let made = false;
  try {
    const taken = socketPathTaken(run.socket);
    if (taken !== undefined) {
      say(taken);
      return CANNOT_START;
    }
    try {
      const first = await brokerTokenFor(run.env, run.sessionId)(
        AbortSignal.any([AbortSignal.timeout(DISPATCH_TOOL_DEADLINE_MS), beforeStart.signal]),
        true
      );
      tally.tokens.add(first.token.accessToken);
    } catch (error) {
      if (caught !== undefined) return endedBySignal(caught);
      say(
        `dispatch proxy: the secrets broker gave session ${run.sessionId} no Dispatch token, so the proxy starts no command: ${tradeFailureReason(error)}`
      );
      return CANNOT_START;
    }
    if (caught !== undefined) return endedBySignal(caught);
    try {
      await listen(server, run.socket);
      made = true;
    } catch (error) {
      say(`dispatch proxy: it cannot listen on ${run.socket}: ${messageFor(error)}`);
      return CANNOT_START;
    }
    server.on("error", (error) => say(`dispatch proxy: its socket failed: ${messageFor(error)}`));
    if (caught !== undefined) return endedBySignal(caught);

    let started: Bun.Subprocess;
    try {
      started = Bun.spawn([...run.command], {
        cwd: run.cwd,
        env: { ...run.commandEnv, DISPATCH_PROXY_SOCKET: run.socket },
        stdin: "inherit",
        stdout: "inherit",
        stderr: "inherit",
      });
    } catch (error) {
      say(`dispatch proxy: ${run.command[0]} could not be run: ${messageFor(error)}`);
      return hasErrnoCode(error, "ENOENT") ? COMMAND_NOT_FOUND : COMMAND_CANNOT_RUN;
    }
    child = started;
    const exited = await started.exited;
    const signal = started.signalCode;
    return signal === null
      ? (started.exitCode ?? exited)
      : 128 + (typeof signal === "number" ? signal : constants.signals[signal]);
  } finally {
    for (const [signal, handler] of handlers) process.off(signal, handler);
    if (made) {
      server.close();
      server.closeAllConnections();
      rmSync(run.socket, { force: true });
    }
    say(tally.line());
  }
}

async function listen(server: Server, socket: string): Promise<void> {
  const { promise, resolve, reject } = Promise.withResolvers<void>();
  server.once("error", reject);
  const kept = process.umask(0o177);
  try {
    server.listen(socket, () => resolve());
    await promise;
  } finally {
    process.umask(kept);
    server.off("error", reject);
  }
}

function proxyServer(run: DispatchProxyRun, tally: Tally): Server {
  const dispatch = new URL(run.config.url);
  dispatch.hash = "";
  const base = withoutTrailingSlashes(dispatch.pathname);
  const server = createServer((request, response) => {
    serve(request, response, run, dispatch, base, tally).catch((error: unknown) => {
      if (!response.headersSent) {
        answerRefusal(response, DISPATCH_UNREACHABLE, messageFor(error));
        return;
      }
      if (response.socket) response.socket.destroy();
      else response.destroy();
    });
  });
  server.on("connect", (_request: IncomingMessage, socket: Duplex) => {
    refuseOnSocket(
      socket,
      `The proxy opens no tunnel (CONNECT). ${SENDS} Read a route with a GET under /api/, or with dispatch api.`
    );
  });
  server.on("upgrade", (_request: IncomingMessage, socket: Duplex) => {
    refuseOnSocket(
      socket,
      `The proxy upgrades no connection (a WebSocket, for one). ${SENDS} Read the route with a plain GET, or with dispatch api.`
    );
  });
  server.on("clientError", (_error: Error, socket: Duplex) => {
    refuseOnSocket(
      socket,
      `The proxy cannot read this request as one it sends, the asterisk form (OPTIONS *) among them. ${SENDS} Read a route with a GET under /api/, or with dispatch api.`
    );
  });
  return server;
}

function refuseOnSocket(socket: Duplex, error: string): void {
  if (!socket.writable) {
    socket.destroy();
    return;
  }
  const body = JSON.stringify({ code: METHOD_REFUSED.code, error });
  socket.end(
    [
      "HTTP/1.1 405 Method Not Allowed",
      "Content-Type: application/json",
      `Content-Length: ${Buffer.byteLength(body)}`,
      "Connection: close",
      "",
      body,
    ].join("\r\n")
  );
}

function answerRefusal(response: ServerResponse, refusal: ProxyRefusal, error: string): void {
  const body = JSON.stringify({ code: refusal.code, error });
  response.writeHead(refusal.status, {
    "Content-Type": "application/json",
    "Content-Length": Buffer.byteLength(body),
  });
  response.end(body);
}

function namesAHost(target: string): boolean {
  return /^[A-Za-z][A-Za-z0-9+.-]*:/.test(target) || target.startsWith("//");
}

function resolvesElsewhere(path: string): boolean {
  if (path.includes("\\")) return true;
  return path.split("/").some((segment) => {
    const plain = segment.replace(/%2e/gi, ".");
    return plain === "." || plain === "..";
  });
}

const FRAGMENT_OR_CONTROL = /[#\u007f]|[^\u0020-\uffff]/;

function elsewhereRefusal(target: string, path: string): string | undefined {
  if (path.startsWith("/") && !resolvesElsewhere(path) && !FRAGMENT_OR_CONTROL.test(target)) {
    return undefined;
  }
  return `${SENDS} The target ${JSON.stringify(target)} reaches another route than the one it names (a dot segment, a backslash, a # or a control character). Name the route's own path, or read it with dispatch api.`;
}

function sendsTo(path: string): boolean {
  return path.startsWith("/api/") || path === "/metrics" || SOURCE_MAP_PATH.test(path);
}

function methodRefusal(method: string, path: string, key: string | undefined): string | undefined {
  const quoted = JSON.stringify(path);
  if (method === "GET") {
    return sendsTo(path)
      ? undefined
      : `${SENDS} ${quoted} is not under /api/, and is neither /metrics nor /assets/<name>.js.map. Read a route of /api/v1 or /api/v2 with dispatch api --path <path>.`;
  }
  if (method === "POST" && COMMENT_PATH.test(path)) {
    return (key ?? "").trim() !== ""
      ? undefined
      : `${SENDS} This comment POST carries no Idempotency-Key header. Send it with one, so a resend posts the comment once, or post the comment with dispatch comment.`;
  }
  if ((DISPATCH_API_METHODS as readonly string[]).includes(method)) {
    const row = writeRoute(method, path);
    if (row !== undefined) {
      const choices = row.showAllProxyCommands ? row.commands : row.commands.slice(0, 1);
      const commands = choices.map((command) => `dispatch ${command}`).join(" or ");
      const unwritten = row.fieldsNoCommandWrites ?? [];
      const except =
        unwritten.length === 0 ? "" : `, which does not write ${unwritten.join(" or ")}`;
      return `${SENDS} ${method} ${quoted} is another write. Send it with ${commands}${except}.`;
    }
    if (method === sessionMoveReservationMethod(path)) {
      return `${SENDS} Send this session move directly with dispatch api --method ${method} --path ${path} --body-file -.`;
    }
    if (!API_ROUTE_PATTERN.test(path) || isSessionMoveRoute(path)) {
      return `${SENDS} ${method} ${quoted} is another write, and no dispatch command sends it.`;
    }
    if (path.startsWith("/api/v2")) {
      return `${SENDS} ${method} ${quoted} is another write. Send it with its own dispatch command, if dispatch --help lists one, or with dispatch api --method ${method} --path <path>, which does not repeat a write after a lost answer.`;
    }
    return `${SENDS} ${method} ${quoted} is another write. If a dispatch command does it (dispatch --help lists them), use that command. If none does, send it with dispatch api --method ${method} --path <path>.`;
  }
  return `${SENDS} ${method} is no method it sends. Read the route with a GET, or with dispatch api.`;
}

const ENCODED_SEPARATOR = /%(?:2f|5c)/i;

function outboundRefusal(url: URL, dispatch: URL, base: string): string | undefined {
  const path = url.pathname.slice(base.length);
  if (
    url.origin === dispatch.origin &&
    url.pathname.startsWith(base) &&
    sendsTo(path) &&
    !url.href.includes("#") &&
    !ENCODED_SEPARATOR.test(url.pathname)
  ) {
    return undefined;
  }
  return `${SENDS} The URL it would send for ${JSON.stringify(path)} is none of these paths of the Dispatch server, has a fragment, or holds a percent-encoded / or \\ (%2F or %5C, in either case), which Dispatch's server can decode into another route. Name the route's own path, or read it with dispatch api.`;
}

function connectionNamed(value: string | null | undefined): Set<string> {
  return new Set(
    (value ?? "")
      .split(",")
      .map((name) => name.trim().toLowerCase())
      .filter((name) => name !== "")
  );
}

function forwardedHeaders(incoming: IncomingHttpHeaders): Record<string, string> {
  const named = connectionNamed(incoming.connection);
  const headers: Record<string, string> = {};
  for (const [name, value] of Object.entries(incoming)) {
    if (value === undefined || NOT_COPIED.has(name) || named.has(name)) continue;
    headers[name] = Array.isArray(value) ? value.join(", ") : value;
  }
  headers["accept-encoding"] = "identity";
  return headers;
}

function answeredHeaders(headers: Headers): Record<string, string | string[]> {
  const named = connectionNamed(headers.get("connection"));
  const transferCoded = headers.has("transfer-encoding");
  const kept: Record<string, string | string[]> = {};
  headers.forEach((value, name) => {
    if (HOP_BY_HOP.has(name) || named.has(name) || name === "set-cookie") return;
    if (name === "content-length" && transferCoded) return;
    kept[name] = value;
  });
  const cookies = headers.getSetCookie();
  if (cookies.length > 0) kept["set-cookie"] = cookies;
  return kept;
}

async function wholeBody(request: IncomingMessage): Promise<Uint8Array<ArrayBuffer>> {
  const chunks: Buffer[] = [];
  for await (const chunk of request) {
    chunks.push(Buffer.isBuffer(chunk) ? chunk : Buffer.from(chunk));
  }
  const body = new Uint8Array(chunks.reduce((length, chunk) => length + chunk.length, 0));
  let at = 0;
  for (const chunk of chunks) {
    body.set(chunk, at);
    at += chunk.length;
  }
  return body;
}

class TradeRefused extends Error {}

interface Sent {
  readonly presented: Readonly<Record<string, string>>;
  readonly answer: Response;
  readonly fresh: boolean;
}

async function serve(
  request: IncomingMessage,
  response: ServerResponse,
  run: DispatchProxyRun,
  dispatch: URL,
  base: string,
  tally: Tally
): Promise<void> {
  const target = request.url ?? "";
  const method = request.method ?? "";
  if (namesAHost(target)) {
    answerRefusal(
      response,
      TARGET_REFUSED,
      `The proxy sends each request to the Dispatch server ${run.config.url} alone, so a target that names a host, ${JSON.stringify(target)}, is refused. Write the path and the query alone.`
    );
    return;
  }
  const at = target.indexOf("?");
  const path = at === -1 ? target : target.slice(0, at);
  const outbound = new URL(dispatch);
  outbound.pathname = `${base}${path}`;
  outbound.search = at === -1 ? "" : target.slice(at);
  const header = request.headers["idempotency-key"];
  const key = Array.isArray(header) ? header.join(", ") : header;
  const refusal =
    elsewhereRefusal(target, path) ??
    methodRefusal(method, outbound.pathname.slice(base.length), key) ??
    outboundRefusal(outbound, dispatch, base);
  if (refusal !== undefined) {
    answerRefusal(response, METHOD_REFUSED, refusal);
    return;
  }

  const body = method === "GET" ? undefined : await wholeBody(request);
  const url = outbound.href;
  const headers = {
    ...(run.userAgent === undefined ? {} : { "user-agent": run.userAgent }),
    ...forwardedHeaders(request.headers),
  };
  const upstream = new AbortController();
  response.once("close", () => {
    if (!response.writableFinished) upstream.abort();
  });

  const send = async (): Promise<Sent> => {
    let presented: Readonly<Record<string, string>>;
    try {
      presented = await run.config.credential.headers(
        method,
        url,
        undefined,
        AbortSignal.any([AbortSignal.timeout(DISPATCH_TOOL_DEADLINE_MS), upstream.signal])
      );
    } catch (error) {
      throw new TradeRefused(tradeFailureReason(error));
    }
    const token = (presented["Authorization"] ?? "").replace(/^DPoP /, "");
    const fresh = !tally.tokens.has(token);
    tally.tokens.add(token);
    const answer = await fetch(url, {
      method,
      headers: { ...headers, ...presented },
      ...(body === undefined ? {} : { body }),
      redirect: "manual",
      keepalive: false,
      decompress: false,
      signal: upstream.signal,
    });
    tally.requests += 1;
    return { presented, answer, fresh };
  };

  let sent: Sent;
  try {
    sent = await send();
    if (await tokenNotLive(sent.answer)) {
      run.config.credential.stale?.(undefined, sent.presented);
      await sent.answer.body?.cancel();
      sent = await send();
      if (sent.fresh) tally.renewed += 1;
    }
  } catch (error) {
    if (upstream.signal.aborted) return;
    if (error instanceof TradeRefused) {
      answerRefusal(response, TRADE_REFUSED, error.message);
      return;
    }
    answerRefusal(
      response,
      DISPATCH_UNREACHABLE,
      `Dispatch at ${run.config.url} did not answer: ${messageFor(error)}`
    );
    return;
  }
  await giveBack(sent.answer, response);
}

async function giveBack(answer: Response, response: ServerResponse): Promise<void> {
  response.writeHead(answer.status, answeredHeaders(answer.headers));
  if (answer.body === null) {
    response.end();
    return;
  }
  response.flushHeaders();
  const held = response.socket === null ? new HeldWhileQueued(response) : undefined;
  try {
    for await (const chunk of answer.body) {
      if (response.destroyed) return;
      if (held?.holds(chunk)) {
        if (held.full) await held.released;
        continue;
      }
      if (!response.write(chunk)) await drained(response);
    }
  } catch (error) {
    held?.drop();
    throw error;
  }
  held?.release();
  response.end();
}

class HeldWhileQueued {
  readonly #response: ServerResponse;
  readonly #chunks: Uint8Array[] = [];
  #bytes = 0;
  #holding = true;
  readonly #settled = Promise.withResolvers<void>();

  constructor(response: ServerResponse) {
    this.#response = response;
    response.once("socket", () => setImmediate(() => setImmediate(() => this.release())));
    response.once("close", () => this.drop());
  }

  holds(chunk: Uint8Array): boolean {
    if (!this.#holding) return false;
    this.#chunks.push(chunk);
    this.#bytes += chunk.byteLength;
    return true;
  }

  get full(): boolean {
    return this.#bytes >= this.#response.writableHighWaterMark;
  }

  get released(): Promise<void> {
    return this.#settled.promise;
  }

  release(): void {
    if (!this.#holding) return;
    this.#holding = false;
    for (const chunk of this.#chunks.splice(0)) this.#response.write(chunk);
    this.#settled.resolve();
  }

  drop(): void {
    if (!this.#holding) return;
    this.#holding = false;
    this.#chunks.length = 0;
    this.#settled.resolve();
  }
}

function drained(response: ServerResponse): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  const done = (): void => {
    response.off("drain", done);
    response.off("close", done);
    resolve();
  };
  response.on("drain", done);
  response.on("close", done);
  return promise;
}
