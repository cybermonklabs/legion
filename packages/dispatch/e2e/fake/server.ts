import { STATUS_CODES } from "node:http";
import type { AgentStreamFrame } from "@legion/contracts/agent-stream";
import { DISPATCH_WEB_BUILD_HEADER } from "@legion/contracts/dispatch-api-limits";
import type { PageOfDashboardBuildV2 } from "@legion/contracts/dispatch-api-v2";
import type { Server, ServerWebSocket } from "bun";

import {
  coveredByContract,
  isJsonMediaType,
  mediaTypeOf,
  offContract,
  underRoot,
} from "./contract";
import { documentOf, joinDocument, leaveDocument, receiveFrame } from "./documents";
import { type Ask, type Endpoint, respond } from "./endpoint";
import { hiddenEndpoints } from "./hidden";
import { FAKE_TOKEN_HEADER } from "./launch";
import { answerTo, type LiveClientFrame } from "./live";
import { missingHeader } from "./required-headers";
import { type IssueDocument, person, type World } from "./world";

type SocketData = { readonly world: World; readonly spec: IssueDocument } | undefined;

const DOCUMENT_SOCKET = "/ws/doc/";

export interface FakeOptions {
  readonly agentFrames?: readonly AgentStreamFrame[];
  readonly endpoints: readonly Endpoint[];
  readonly world: World;
  readonly port?: number;
  readonly hostname?: string;
  readonly log?: (line: string) => void;
  readonly token?: string;
  readonly scenario?: string;
}

export interface Fake {
  readonly url: string;
  readonly unanswered: readonly string[];
  readonly hidden: readonly string[];
  readonly offContract: readonly string[];
  readonly checked: () => number;
  stop(): Promise<void>;
}

const SIGNED_IN_COOKIE = "dispatch_fake_login";
const SAFE_METHODS: Record<string, true> = { GET: true, HEAD: true, OPTIONS: true };
const CHECKED_METHODS: Record<string, true> = { DELETE: true, PATCH: true, POST: true, PUT: true };

function refusal(code: string, error: string, status: number): Response {
  return Response.json({ code, error }, { status });
}

interface Sending {
  readonly status: number;
  readonly body?: unknown;
  readonly headers?: HeadersInit;
}

const PROBLEM_ROOTS = ["/api/v2", "/api/internal"];
const PROBLEM_TYPE_BASE = "https://cybermonklabs.github.io/legion/dispatch/reference/problems/";

function refusalFor(path: string, code: string, error: string, status: number): Sending {
  if (!PROBLEM_ROOTS.some((root) => underRoot(path, root))) {
    return { body: { code, error }, status };
  }
  return {
    body: {
      type: `${PROBLEM_TYPE_BASE}#${code.toLowerCase()}`,
      title: STATUS_CODES[status] ?? "",
      status,
      detail: error,
      code,
      error,
    },
    headers: { "content-type": "application/problem+json" },
    status,
  };
}

function signedInLogin(request: Request): string | undefined {
  for (const part of (request.headers.get("cookie") ?? "").split(";")) {
    const [name, ...value] = part.trim().split("=");
    if (name === SIGNED_IN_COOKIE) return decodeURIComponent(value.join("="));
  }
  return undefined;
}

const FORWARDING_HEADERS = [
  "forwarded",
  "x-forwarded-for",
  "x-forwarded-host",
  "x-forwarded-proto",
  "x-real-ip",
  "via",
];

const UNSAFE_IN_PATH = /\\|\p{Cc}/u;
const SCHEME = /^([a-z][a-z0-9+.-]*):/iu;
const RAW_EXTRA = "!$&'()*+,;=:@[]%";
const PATH_SAFE = /^[A-Za-z0-9\-_.~$&+,/:;=@]$/u;
const FRAGMENT_SAFE = /^[A-Za-z0-9\-_.~$&+,/:;=?@!()*]$/u;

function unescapedBytes(text: string): Uint8Array | undefined {
  if (/%(?![0-9a-f]{2})/iu.test(text)) return undefined;
  const raw = new TextEncoder().encode(text);
  const bytes: number[] = [];
  for (let index = 0; index < raw.length; index += 1) {
    if (raw[index] === 0x25) {
      bytes.push(Number.parseInt(new TextDecoder().decode(raw.slice(index + 1, index + 3)), 16));
      index += 2;
    } else {
      bytes.push(raw[index] ?? 0);
    }
  }
  return new Uint8Array(bytes);
}

function escapedPart(raw: string, bytes: Uint8Array, safe: RegExp): string {
  if ([...raw].every((char) => RAW_EXTRA.includes(char) || safe.test(char))) return raw;
  let escaped = "";
  for (const byte of bytes) {
    const char = String.fromCharCode(byte);
    escaped +=
      byte < 0x80 && safe.test(char)
        ? char
        : `%${byte.toString(16).toUpperCase().padStart(2, "0")}`;
  }
  return escaped;
}

export function returnPage(next: string | null, origin: string): string | undefined {
  if (next === null || next === "") return "/";
  if (next.startsWith("//") || UNSAFE_IN_PATH.test(next)) return undefined;
  const hashAt = next.indexOf("#");
  const rawFragment = hashAt === -1 ? "" : next.slice(hashAt + 1);
  const fragment = unescapedBytes(rawFragment);
  let rest = hashAt === -1 ? next : next.slice(0, hashAt);
  let query = "";
  if (rest.endsWith("?") && rest.indexOf("?") === rest.length - 1) {
    rest = rest.slice(0, -1);
  } else if (rest.includes("?")) {
    query = rest.slice(rest.indexOf("?") + 1);
    rest = rest.slice(0, rest.indexOf("?"));
  }
  const scheme = SCHEME.exec(rest);
  if (scheme !== null) {
    const after = rest.slice(scheme[0].length);
    if (!after.startsWith("//")) return undefined;
    const slash = after.indexOf("/", 2);
    const authority = slash === -1 ? after.slice(2) : after.slice(2, slash);
    if (`${scheme[1]}://${authority}`.toLowerCase() !== origin.toLowerCase()) return undefined;
    rest = slash === -1 ? "" : after.slice(slash);
  }
  const path = unescapedBytes(rest);
  if (path === undefined || fragment === undefined) return undefined;
  let page = escapedPart(rest, path, PATH_SAFE);
  if (scheme !== null && page === "") page = "/";
  const decoded = new TextDecoder().decode(path);
  if (!page.startsWith("/") || decoded.startsWith("//") || UNSAFE_IN_PATH.test(decoded)) {
    return undefined;
  }
  if (query !== "") page += `?${query}`;
  if (rawFragment !== "") page += `#${escapedPart(rawFragment, fragment, FRAGMENT_SAFE)}`;
  return page;
}

function hexEscapeNonAscii(text: string): string {
  let escaped = "";
  for (const byte of new TextEncoder().encode(text)) {
    escaped += byte < 0x80 ? String.fromCharCode(byte) : `%${byte.toString(16)}`;
  }
  return escaped;
}

const LOOPBACK_PEER = /^(127\.\d+\.\d+\.\d+|::1)$/u;

export function devSignIn(
  request: Request,
  url: URL,
  origin: string,
  peer: string | undefined
): Response {
  if (peer === undefined || !LOOPBACK_PEER.test(peer)) {
    return refusal(
      "DEV_SIGNIN_FORBIDDEN",
      `dev sign-in serves loopback peers only, not ${peer}`,
      403
    );
  }
  if (FORWARDING_HEADERS.some((name) => request.headers.has(name))) {
    return refusal("DEV_SIGNIN_FORBIDDEN", "dev sign-in refuses a forwarded request", 403);
  }
  const login = (url.searchParams.get("login") ?? "").trim().toLowerCase();
  if (login === "") return refusal("DEV_SIGNIN_INPUT", "login query parameter required", 400);
  const page = returnPage(url.searchParams.get("next"), origin);
  if (page === undefined) {
    return refusal(
      "DEV_SIGNIN_INPUT",
      `next must name a page of the dashboard origin ${origin}`,
      400
    );
  }
  return new Response(null, {
    headers: {
      "cache-control": "no-store",
      location: hexEscapeNonAscii(`${origin}/${page.replace(/^\//u, "")}`),
      "set-cookie": `${SIGNED_IN_COOKIE}=${encodeURIComponent(login)}; Path=/; HttpOnly; SameSite=Lax`,
    },
    status: 302,
  });
}

function requestName(method: string, url: URL): string {
  return `${method} ${url.pathname}${url.search}`;
}

const PERSON_WRITES = new Set([
  "/api/v2/rum/forward",
  "/auth/github/start",
  "/auth/github/complete",
]);
const CSP_REPORTS = "/api/csp-reports";

export function originAdmitted(request: Request, path: string, origin: string): boolean {
  const bearer = (request.headers.get("authorization") ?? "").trim() !== "";
  const personRoute = request.method === "POST" && PERSON_WRITES.has(path);
  const unchecked =
    !Object.hasOwn(CHECKED_METHODS, request.method) ||
    bearer ||
    (request.method === "POST" && path === CSP_REPORTS);
  if (!personRoute && unchecked) return true;
  if (bearer && signedInLogin(request) === undefined) return true;
  const from = request.headers.get("origin");
  if (from !== null && from !== "") return from === origin;
  return request.headers.get("sec-fetch-site") === "same-origin";
}

function tokenListHas(request: Request, header: string, token: string): boolean {
  return (request.headers.get(header) ?? "")
    .split(",")
    .some((part) => part.trim().toLowerCase() === token);
}

function upgraderRefusal(
  status: number,
  text: string,
  extra: Record<string, string> = {}
): Response {
  return new Response(`${text}\n`, {
    headers: {
      "content-type": "text/plain; charset=utf-8",
      "sec-websocket-version": "13",
      "x-content-type-options": "nosniff",
      ...extra,
    },
    status,
  });
}

export function handshakeRefusal(request: Request, host: string): Response | undefined {
  if (!tokenListHas(request, "connection", "upgrade")) return upgraderRefusal(400, "Bad Request");
  if (!tokenListHas(request, "upgrade", "websocket")) {
    return upgraderRefusal(426, "Upgrade Required", { upgrade: "websocket" });
  }
  if (request.method !== "GET") return upgraderRefusal(405, "Method Not Allowed");
  if (!tokenListHas(request, "sec-websocket-version", "13")) {
    return upgraderRefusal(400, "Bad Request");
  }
  const from = request.headers.get("origin");
  const sameHost =
    from === null ||
    (URL.canParse(from) && new URL(from).host.toLowerCase() === host.toLowerCase());
  if (!sameHost) return upgraderRefusal(403, "Forbidden");
  const key = request.headers.get("sec-websocket-key") ?? "";
  if (Buffer.from(key, "base64").length !== 16 || !/^[A-Za-z0-9+/]{22}==$/u.test(key)) {
    return upgraderRefusal(400, "Bad Request");
  }
  return undefined;
}

export function startFake(options: FakeOptions): Fake {
  const hostname = options.hostname ?? "127.0.0.1";
  const log = options.log ?? ((line: string) => process.stderr.write(`${line}\n`));
  const unanswered: string[] = [];
  const offContractAnswers: string[] = [];
  let checked = 0;
  const hidden = hiddenEndpoints(options.endpoints, options.scenario);
  for (const line of hidden) log(`fake: hidden endpoint ${line}`);
  const worlds = new Map<string, World>();

  function worldOf(request: Request): World {
    const login = signedInLogin(request);
    if (login === undefined || login === options.world.signedInAs.login) return options.world;
    let held = worlds.get(login);
    if (held === undefined) {
      held = { ...options.world, signedInAs: person(login) };
      worlds.set(login, held);
    }
    return held;
  }

  function note(list: string[], label: string, name: string): void {
    if (list.includes(name)) return;
    list.push(name);
    log(`fake: ${label} ${name}`);
  }

  function written(sending: Sending): { response: Response; read: unknown } {
    const bodyless = sending.body === undefined || sending.status === 204 || sending.status === 304;
    const headers = new Headers(sending.headers);
    if (!bodyless && !headers.has("content-type")) headers.set("content-type", "application/json");
    const json = isJsonMediaType(mediaTypeOf(headers.get("content-type") ?? ""));
    let payload: BodyInit | null = null;
    let read: unknown;
    if (!bodyless && !json && typeof sending.body === "string") {
      payload = sending.body;
      read = sending.body;
    } else if (!bodyless && !json && sending.body instanceof Uint8Array) {
      payload = sending.body.slice();
      read = sending.body;
    } else if (!bodyless) {
      const text = JSON.stringify(sending.body);
      payload = text ?? null;
      read = text === undefined ? undefined : JSON.parse(text);
    }
    return { read, response: new Response(payload, { headers, status: sending.status }) };
  }

  function send(request: Request, path: string, sending: Sending): Response {
    const { read, response } = written(sending);
    if (coveredByContract(path)) {
      checked += 1;
      const contentType = response.headers.get("content-type") ?? undefined;
      const off = offContract(request.method, path, sending.status, read, contentType);
      if (off !== undefined) note(offContractAnswers, "off contract", off);
    }
    const lacking = missingHeader(request.method, path, sending.status, response.headers);
    if (lacking !== undefined) note(offContractAnswers, "off contract", lacking);
    return response;
  }

  const server: Server<SocketData> = Bun.serve<SocketData>({
    async fetch(request, serving) {
      const url = new URL(request.url);
      const host = `${hostname}:${serving.port}`;
      const origin = `http://${host}`;
      const given = request.headers.get("host") ?? "";
      const path = url.pathname;
      if (given.toLowerCase() !== host.toLowerCase()) {
        const error = `request Host ${given} is not ${host}`;
        return send(request, path, refusalFor(path, "HOST_MISMATCH", error, 421));
      }
      if (url.pathname === "/ws/live") {
        if ((url.searchParams.get("web_build") ?? "") === "") {
          return refusal(
            "WEB_BUILD_REQUIRED",
            "a signed-in page must name its build in web_build",
            400
          );
        }
        const refused = handshakeRefusal(request, given);
        if (refused !== undefined) return refused;
        return serving.upgrade(request, { data: undefined })
          ? undefined
          : upgraderRefusal(500, "Internal Server Error");
      }
      if (path.startsWith(DOCUMENT_SOCKET)) {
        const refused = handshakeRefusal(request, given);
        if (refused !== undefined) return refused;
        const world = worldOf(request);
        const spec = documentOf(world, path.slice(DOCUMENT_SOCKET.length));
        if (spec === undefined) {
          const name = `${requestName(request.method, url)}: document absent from the fixture`;
          note(unanswered, "unanswered", name);
          return written(refusalFor(path, "FAKE_UNANSWERED", name, 501)).response;
        }
        return serving.upgrade(request, { data: { spec, world } })
          ? undefined
          : upgraderRefusal(500, "Internal Server Error");
      }
      if (!originAdmitted(request, path, origin)) {
        return send(
          request,
          path,
          refusalFor(path, "ORIGIN_REFUSED", "invalid request origin", 403)
        );
      }
      if (request.method === "GET" && url.pathname === "/__fake/report") {
        const headers =
          options.token === undefined ? undefined : { [FAKE_TOKEN_HEADER]: options.token };
        return Response.json(
          { checked, hidden, offContract: offContractAnswers, unanswered },
          { headers }
        );
      }
      if (request.method === "GET" && url.pathname === "/auth/_dev/signin") {
        return devSignIn(request, url, origin, serving.requestIP(request)?.address);
      }
      if (request.method === "GET" && url.pathname === "/api/v2/dashboard-builds") {
        const entry = request.headers.get(DISPATCH_WEB_BUILD_HEADER) ?? "";
        const builds: PageOfDashboardBuildV2 = {
          items: [{ entry, serving: true }],
          limit: 50,
          offset: 0,
          total: 1,
        };
        return send(request, path, { body: builds, status: 200 });
      }
      const body = Object.hasOwn(SAFE_METHODS, request.method)
        ? null
        : Buffer.from(await request.arrayBuffer());
      const ask: Ask = {
        body,
        headers: request.headers,
        method: request.method,
        path: url.pathname,
        query: url.searchParams,
      };
      const answer = respond(options.endpoints, worldOf(request), ask);
      if ("unanswered" in answer) {
        const name = `${requestName(request.method, url)}: ${answer.unanswered}`;
        note(unanswered, "unanswered", name);
        return written(refusalFor(path, "FAKE_UNANSWERED", name, 501)).response;
      }
      return send(request, path, answer);
    },
    hostname,
    port: options.port ?? 0,
    websocket: {
      close(socket: ServerWebSocket<SocketData>) {
        if (socket.data !== undefined) leaveDocument(socket.data.world, socket.data.spec, socket);
      },
      message(socket: ServerWebSocket<SocketData>, sent) {
        if (socket.data !== undefined) {
          if (typeof sent === "string") return;
          try {
            receiveFrame(socket.data.world, socket.data.spec, socket, new Uint8Array(sent));
          } catch (error) {
            log(`fake: document frame refused: ${String(error)}`);
            socket.close(1011, "the fake could not read this frame");
          }
          return;
        }
        if (typeof sent !== "string") return;
        let frame: LiveClientFrame;
        try {
          frame = JSON.parse(sent) as LiveClientFrame;
        } catch {
          return;
        }
        const reply = answerTo(frame);
        if (reply !== undefined) socket.send(JSON.stringify(reply));
        const frames = options.agentFrames ?? [];
        if (reply !== undefined && frame.view?.kind === "agent" && frames.length > 0) {
          const data = { frames };
          socket.send(JSON.stringify({ data, event: "replay", sub: frame.sub, type: "agent" }));
        }
      },
      open(socket: ServerWebSocket<SocketData>) {
        if (socket.data !== undefined) joinDocument(socket.data.world, socket.data.spec, socket);
      },
    },
  });

  return {
    checked: () => checked,
    hidden,
    offContract: offContractAnswers,
    unanswered,
    url: `http://${hostname}:${server.port}`,
    async stop() {
      await server.stop(true);
    },
  };
}
