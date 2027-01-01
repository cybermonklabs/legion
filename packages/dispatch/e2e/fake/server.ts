import { STATUS_CODES } from "node:http";
import type { AgentStreamFrame } from "@legion/contracts/agent-stream";
import {
  DISPATCH_LOGIN_CHANGED,
  DISPATCH_LOGIN_HEADER,
  IDEMPOTENCY_ANSWER_NOT_KEPT,
  IDEMPOTENCY_KEY_COMMITTED,
  IDEMPOTENCY_KEY_HEADER,
  IDEMPOTENCY_KEY_IN_FLIGHT,
  IDEMPOTENCY_REPLAYED_HEADER,
} from "@legion/contracts/dispatch-api-constants";
import {
  DISPATCH_WEB_BUILD_HEADER,
  IDEMPOTENCY_KEY_INVALID,
  IDEMPOTENCY_KEY_MAX,
  IDEMPOTENCY_KEY_REUSED,
} from "@legion/contracts/dispatch-api-limits";
import type { PageOfDashboardBuildV2 } from "@legion/contracts/dispatch-api-v2";
import type { Server, ServerWebSocket } from "bun";

import { ANSWER_RULES_PATH, AnswerRules, ruleOf } from "./answer-rules";
import {
  contractReader,
  coveredByContract,
  isJsonMediaType,
  mediaTypeOf,
  offContract,
  readDocument,
} from "./contract";
import { documentOf, joinDocument, leaveDocument, receiveFrame } from "./documents";
import {
  type Ask,
  type Endpoint,
  isJsonObject,
  respond,
  segmentOf,
  segmentsOf,
  taken,
} from "./endpoint";
import { hiddenEndpoints } from "./hidden";
import { shareIssueState } from "./issue-state";
import { FAKE_TOKEN_HEADER } from "./launch";
import { answerTo, type LiveClientFrame } from "./live";
import {
  fingerprint,
  keyOf,
  type MountedRoute,
  mountedRoute,
  RequestKeys,
  storedAnswer,
} from "./request-keys";
import { missingHeader } from "./required-headers";
import { canonicalLogin, type IssueDocument, person, shareReplyState, type World } from "./world";

type SocketData = { readonly world: World; readonly spec: IssueDocument } | undefined;

const DOCUMENT_SOCKET = "/ws/doc/";

export interface FakeOptions {
  readonly agentFrames?: readonly AgentStreamFrame[];
  readonly endpoints: readonly Endpoint[];
  readonly world: World;
  readonly port?: number;
  readonly hostname?: string;
  readonly idleTimeout?: number;
  readonly log?: (line: string) => void;
  readonly token?: string;
  readonly sleep?: (ms: number) => Promise<void>;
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

interface WrittenAnswer {
  readonly status: number;
  readonly headers: Headers;
  readonly payload: string | Uint8Array<ArrayBuffer> | null;
  readonly read: unknown;
  readonly responseCode?: "default";
}

const KEPT_ANSWER_MAX_BYTES = 1 << 20;

const INTERNAL_API_ROOT = "/api/internal";
const PROBLEM_ROOTS = ["/api/v2", INTERNAL_API_ROOT];
const PROBLEM_TYPE_BASE = "https://cybermonklabs.github.io/legion/dispatch/reference/problems/";

const GO_STATUS_TEXT: Readonly<Record<number, string>> = {
  413: "Request Entity Too Large",
  414: "Request URI Too Long",
  416: "Requested Range Not Satisfiable",
  418: "I'm a teapot",
  509: "",
};

let internalOffContract: typeof offContract | undefined;

function internalCheck(): typeof offContract {
  internalOffContract ??= contractReader([
    {
      document: readDocument("dispatch-openapi-internal.json"),
      id: "dispatch-internal",
      root: INTERNAL_API_ROOT,
    },
  ]);
  return internalOffContract;
}

function contractPathOf(path: string): string {
  const [, namespace, version, ...tail] = path.split("/");
  if (namespace === undefined || version === undefined || segmentOf(namespace) !== "api") {
    return path;
  }
  const decoded = segmentOf(version);
  if (decoded.includes("/")) return path;
  return ["", "api", decoded, ...tail].join("/");
}

function refusalFor(
  method: string,
  path: string,
  code: string,
  error: string,
  status: number
): Sending {
  const contractPath = contractPathOf(path);
  const problem =
    mountedRoute(method, contractPath)?.problem ??
    PROBLEM_ROOTS.some((root) => contractPath === root || contractPath.startsWith(`${root}/`));
  if (!problem) return { body: { code, error }, status };
  return {
    body: {
      type: `${PROBLEM_TYPE_BASE}#${code.toLowerCase()}`,
      title:
        code === IDEMPOTENCY_ANSWER_NOT_KEPT
          ? "Answer Not Kept"
          : (GO_STATUS_TEXT[status] ?? STATUS_CODES[status] ?? ""),
      status,
      detail: error,
      code,
      error,
    },
    headers: { "content-type": "application/problem+json" },
    status,
  };
}

function parsesAsJson(body: Buffer): boolean {
  try {
    JSON.parse(body.toString("utf8"));
    return true;
  } catch {
    return false;
  }
}

function withHeaders(sending: Sending, extra: Readonly<Record<string, string>>): Sending {
  const headers = new Headers(sending.headers);
  for (const [name, value] of Object.entries(extra)) headers.set(name, value);
  return { ...sending, headers };
}

function codeOf(body: unknown): string | undefined {
  return isJsonObject(body) && typeof body.code === "string" ? body.code : undefined;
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
  const root = { ...options.world };
  shareIssueState(options.world, root);
  const worlds = new Map<string, World>();
  const rules = new AnswerRules();
  const keys = new RequestKeys<WrittenAnswer>();

  function worldOf(request: Request): World {
    const login = signedInLogin(request);
    if (login === undefined || login === root.signedInAs.login) return root;
    let held = worlds.get(login);
    if (held === undefined) {
      held = { ...root, signedInAs: person(login) };
      shareIssueState(root, held);
      shareReplyState(root, held);
      worlds.set(login, held);
    }
    return held;
  }

  function note(list: string[], label: string, name: string): void {
    if (list.includes(name)) return;
    list.push(name);
    log(`fake: ${label} ${name}`);
  }

  function endpointMethod(request: Request, path: string): string {
    const { method } = request;
    if (
      method === "HEAD" &&
      !options.endpoints.some((endpoint) => taken(endpoint, { method, path }))
    ) {
      return "GET";
    }
    return method;
  }

  function written(sending: Sending): WrittenAnswer {
    const bodyless = sending.body === undefined || sending.status === 204 || sending.status === 304;
    const headers = new Headers(sending.headers);
    if (!bodyless && !headers.has("content-type")) headers.set("content-type", "application/json");
    const json = isJsonMediaType(mediaTypeOf(headers.get("content-type") ?? ""));
    let payload: string | Uint8Array<ArrayBuffer> | null = null;
    let read: unknown;
    if (!bodyless && !json && typeof sending.body === "string") {
      payload = sending.body;
      read = sending.body;
    } else if (!bodyless && !json && sending.body instanceof Uint8Array) {
      payload = sending.body.slice();
      read = payload;
    } else if (!bodyless) {
      const text = JSON.stringify(sending.body);
      payload = text ?? null;
      read = text === undefined ? undefined : JSON.parse(text);
    }
    return { headers, payload, read, status: sending.status };
  }

  function responseOf(request: Request, answer: WrittenAnswer): Response {
    if (request.method !== "HEAD") {
      return new Response(answer.payload, { headers: answer.headers, status: answer.status });
    }
    const headers = new Headers(answer.headers);
    if (answer.payload !== null && !headers.has("content-length")) {
      headers.set("content-length", String(Buffer.byteLength(answer.payload)));
    }
    return new Response(null, { headers, status: answer.status });
  }

  function send(request: Request, path: string, sending: Sending): Response {
    return deliver(request, path, written(sending));
  }

  function deliver(request: Request, path: string, answer: WrittenAnswer): Response {
    const response = responseOf(request, answer);
    const contractPath = contractPathOf(path);
    const internal =
      contractPath === INTERNAL_API_ROOT || contractPath.startsWith(`${INTERNAL_API_ROOT}/`);
    if (internal || coveredByContract(contractPath)) {
      checked += 1;
      const check = internal ? internalCheck() : offContract;
      const contentType = response.headers.get("content-type") ?? undefined;
      const off = check(
        endpointMethod(request, path),
        contractPath,
        answer.status,
        answer.read,
        contentType,
        answer.responseCode
      );
      if (off !== undefined) note(offContractAnswers, "off contract", off);
    }
    const lacking = missingHeader(request.method, path, answer.status, response.headers);
    if (lacking !== undefined) note(offContractAnswers, "off contract", lacking);
    return response;
  }

  async function ruleControl(request: Request): Promise<Response> {
    const listed = (status = 200) => Response.json({ rules: rules.list }, { status });
    if (request.method === "GET") return listed();
    if (request.method === "DELETE") {
      rules.clear();
      log("fake: answer rules removed");
      return listed();
    }
    if (request.method !== "POST") {
      return new Response(null, { headers: { allow: "GET, POST, DELETE" }, status: 405 });
    }
    if (mediaTypeOf(request.headers.get("content-type") ?? "") !== "application/json") {
      return refusal("FAKE_RULE_INPUT", "Content-Type must be application/json", 415);
    }
    let input: unknown;
    try {
      input = await request.json();
    } catch {
      return refusal("FAKE_RULE_INPUT", "expected a JSON body", 400);
    }
    const rule = ruleOf(input);
    if (typeof rule === "string") return refusal("FAKE_RULE_INPUT", rule, 400);
    rules.add(rule);
    const refused = rule.refuse === null ? "" : `, then ${rule.refuse.status} ${rule.refuse.code}`;
    log(`fake: answer rule ${rule.method} ${rule.path}: wait ${rule.delay_ms} ms${refused}`);
    return listed(201);
  }

  function loginChange(request: Request): string | undefined {
    const pressed = request.headers.get(DISPATCH_LOGIN_HEADER);
    if (pressed === null) return undefined;
    const login = pressed.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, "");
    const caller = canonicalLogin(worldOf(request).signedInAs.login);
    if (login !== "" && canonicalLogin(login) === caller) return undefined;
    return `this write was pressed by ${JSON.stringify(login)} and its request is not signed in as them: nothing ran; it goes only as the person who pressed it`;
  }

  function oversized(
    request: Request,
    path: string,
    route: MountedRoute,
    size: number
  ): Response | undefined {
    if (route.bodyLimit === undefined || !(size > route.bodyLimit)) return undefined;
    const error = `request body exceeds ${route.bodyLimit} bytes`;
    return send(request, path, refusalFor(request.method, path, "REQUEST_TOO_LARGE", error, 413));
  }

  function beforeBody(request: Request, path: string): Response | undefined {
    if (Object.hasOwn(SAFE_METHODS, request.method)) return undefined;
    const route = mountedRoute(request.method, contractPathOf(path));
    if (route === undefined) return undefined;
    const changed = loginChange(request);
    if (changed !== undefined) {
      return send(
        request,
        path,
        refusalFor(request.method, path, DISPATCH_LOGIN_CHANGED, changed, 409)
      );
    }
    return oversized(request, path, route, Number(request.headers.get("content-length") ?? 0));
  }

  function checkedWrite(
    request: Request,
    path: string,
    url: URL,
    body: Buffer | null
  ):
    | Response
    | {
        readonly echo: Record<string, string>;
        readonly route: MountedRoute;
        settle(kept: WrittenAnswer | undefined, landed: boolean): void;
      }
    | undefined {
    if (Object.hasOwn(SAFE_METHODS, request.method)) return undefined;
    const route = mountedRoute(request.method, contractPathOf(path));
    if (route === undefined) return undefined;
    const large = oversized(request, path, route, body?.length ?? 0);
    if (large !== undefined) return large;
    if (route.decodesJson && body !== null && body.length > 0 && !parsesAsJson(body)) {
      const error = "request body is not one valid JSON value";
      return send(request, path, refusalFor(request.method, path, "INVALID_JSON", error, 400));
    }
    const sent = route.keyed ? request.headers.get(IDEMPOTENCY_KEY_HEADER) : null;
    if (sent === null && route.keyRequired) {
      const error = `${IDEMPOTENCY_KEY_HEADER} is required`;
      return send(
        request,
        path,
        refusalFor(request.method, path, IDEMPOTENCY_KEY_INVALID, error, 400)
      );
    }
    const key = sent === null ? undefined : keyOf(sent, route.keyAsSent);
    if (sent !== null && key === undefined) {
      const error = `${IDEMPOTENCY_KEY_HEADER} must be sent once, as 1 to ${IDEMPOTENCY_KEY_MAX} letters, digits, '.', '_', ':' or '-', bare or in double quotes`;
      return send(
        request,
        path,
        refusalFor(request.method, path, IDEMPOTENCY_KEY_INVALID, error, 400)
      );
    }
    if (sent === null || key === undefined) return undefined;
    const echo = { [IDEMPOTENCY_KEY_HEADER]: key.echo };
    const digest = fingerprint(
      request.method,
      route,
      url.search,
      request.headers.get("content-type") ?? "",
      body
    );
    const owner = canonicalLogin(worldOf(request).signedInAs.login);
    const decoded = segmentsOf(path).join("/");
    const claim = keys.claim(owner, key.logical, digest, request.method, decoded);
    switch (claim.kind) {
      case "reused": {
        const error = `${IDEMPOTENCY_KEY_HEADER} "${key.logical}" was already used for a different request; this request was not run: a changed request needs a new key`;
        return send(
          request,
          path,
          withHeaders(refusalFor(request.method, path, IDEMPOTENCY_KEY_REUSED, error, 422), echo)
        );
      }
      case "in flight": {
        const error = `the first request under ${IDEMPOTENCY_KEY_HEADER} "${key.logical}" is still running; this one was not run: ask again under the same key`;
        return send(
          request,
          path,
          withHeaders(refusalFor(request.method, path, IDEMPOTENCY_KEY_IN_FLIGHT, error, 409), {
            ...echo,
            "retry-after": "1",
          })
        );
      }
      case "committed": {
        const error = `the write under ${IDEMPOTENCY_KEY_HEADER} ${JSON.stringify(sent)} (${claim.method} ${claim.path}) landed, but Dispatch lost its answer, so it is not run again and has no answer to replay: read what it wrote`;
        return send(
          request,
          path,
          withHeaders(refusalFor(request.method, path, IDEMPOTENCY_KEY_COMMITTED, error, 409), echo)
        );
      }
      case "replay": {
        const headers = new Headers(claim.answer.headers);
        headers.set(IDEMPOTENCY_KEY_HEADER, key.echo);
        headers.set(IDEMPOTENCY_REPLAYED_HEADER, "?1");
        return deliver(request, path, { ...claim.answer, headers });
      }
      case "run":
        return { echo, route, settle: claim.settle };
    }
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
        return send(request, path, refusalFor(request.method, path, "HOST_MISMATCH", error, 421));
      }
      if (path === ANSWER_RULES_PATH) return await ruleControl(request);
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
          return responseOf(
            request,
            written(refusalFor(request.method, path, "FAKE_UNANSWERED", name, 501))
          );
        }
        return serving.upgrade(request, { data: { spec, world } })
          ? undefined
          : upgraderRefusal(500, "Internal Server Error");
      }
      if (!originAdmitted(request, path, origin)) {
        return send(
          request,
          path,
          refusalFor(request.method, path, "ORIGIN_REFUSED", "invalid request origin", 403)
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
      const method = endpointMethod(request, path);
      const early = beforeBody(request, path);
      if (early !== undefined) return early;
      const body = Object.hasOwn(SAFE_METHODS, request.method)
        ? null
        : Buffer.from(await request.arrayBuffer());
      const write = checkedWrite(request, path, url, body);
      if (write instanceof Response) return write;
      const echo = write?.echo ?? {};
      let kept: WrittenAnswer | undefined;
      let landed = false;
      const keep = (sending: Sending): Response => {
        let answer: WrittenAnswer;
        try {
          answer = written(withHeaders(sending, echo));
        } catch (error) {
          const name = requestName(request.method, url);
          note(offContractAnswers, "off contract", `${name}: could not serialize the answer`);
          throw error;
        }
        const response = deliver(request, path, answer);
        if (write === undefined || !storedAnswer(write.route, answer.status, codeOf(answer.read))) {
          return response;
        }
        const size = answer.payload === null ? 0 : Buffer.byteLength(answer.payload);
        if (size <= KEPT_ANSWER_MAX_BYTES) {
          kept = answer;
          return response;
        }
        const cause = `it was larger than the ${KEPT_ANSWER_MAX_BYTES} bytes a key keeps`;
        const error = landed
          ? `Dispatch ran this request and answered ${answer.status}, but that answer is not replayed, since ${cause}: read what the request wrote to see it`
          : `Dispatch answered ${answer.status} to this request, but that answer is not kept, since ${cause}: the request wrote nothing, so it may be sent again under a new ${IDEMPOTENCY_KEY_HEADER}`;
        kept = {
          ...written(
            refusalFor(request.method, path, IDEMPOTENCY_ANSWER_NOT_KEPT, error, answer.status)
          ),
          responseCode: "default",
        };
        return response;
      };
      try {
        const rule = rules.for({ method: request.method, path });
        if (rule !== undefined) {
          if (rule.delay_ms > 0) {
            serving.timeout(request, Math.ceil(rule.delay_ms / 1_000) + 10);
            log(`fake: delaying ${requestName(request.method, url)} for ${rule.delay_ms} ms`);
            await (options.sleep ?? Bun.sleep)(rule.delay_ms);
          }
          if (rule.refuse !== null) {
            const { code, error, status } = rule.refuse;
            return keep(refusalFor(request.method, path, code, error, status));
          }
        }
        if (request.method === "GET" && url.pathname === "/auth/_dev/signin") {
          return devSignIn(request, url, origin, serving.requestIP(request)?.address);
        }
        if (method === "GET" && path === "/api/v2/dashboard-builds") {
          const entry = request.headers.get(DISPATCH_WEB_BUILD_HEADER) ?? "";
          const builds: PageOfDashboardBuildV2 = {
            items: [{ entry, serving: true }],
            limit: 50,
            offset: 0,
            total: 1,
          };
          return send(request, path, { body: builds, status: 200 });
        }
        const ask: Ask = {
          body,
          headers: request.headers,
          method,
          path: url.pathname,
          query: url.searchParams,
        };
        const answer = respond(options.endpoints, worldOf(request), ask);
        if ("unanswered" in answer) {
          const name = `${requestName(request.method, url)}: ${answer.unanswered}`;
          note(unanswered, "unanswered", name);
          const own = withHeaders(
            refusalFor(request.method, path, "FAKE_UNANSWERED", name, 501),
            echo
          );
          return responseOf(request, written(own));
        }
        landed = !Object.hasOwn(SAFE_METHODS, request.method) && answer.status < 300;
        return keep(answer);
      } finally {
        write?.settle(kept, landed);
      }
    },
    error(error) {
      log(`fake: failed to answer: ${error.message}`);
      return refusal("FAKE_FAILED", `the fake failed to answer: ${error.message}`, 500);
    },
    hostname,
    ...(options.idleTimeout === undefined ? {} : { idleTimeout: options.idleTimeout }),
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
          const parsed: unknown = JSON.parse(sent);
          if (!isJsonObject(parsed)) return;
          frame = parsed as LiveClientFrame;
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
