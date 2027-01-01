/**
 * The fake Dispatch API as an HTTP server, for `bun run ui` (Vite proxies `/api`, `/auth` and `/ws`
 * here through `DISPATCH_API`). It answers from the same endpoints and world as the Playwright
 * stub rows (`respond` in `endpoint.ts`), so a page drawn in the dev loop and a stub row see the
 * same answers.
 *
 * It guards like a Dispatch server started with dev sign-in (`packages/envoy/internal/dispatch/
 * routes`): a `Host` other than its own gets 421 HOST_MISMATCH; a signed-in write whose `Origin`
 * is not its own, or that has no `Origin` and no `Sec-Fetch-Site: same-origin`, gets 403
 * ORIGIN_REFUSED (`enforceCookieOrigin`); a live socket needs `web_build` (400
 * WEB_BUILD_REQUIRED) and an `Origin` on its own host, if any (403); and dev sign-in serves
 * loopback peers without a forwarding header only (403 DEV_SIGNIN_FORBIDDEN). So a proxy that
 * forwards the wrong `Host` or `Origin` fails here as it fails against Dispatch.
 *
 * A request no endpoint models gets 501 and joins `unanswered`: the routes the page needs that the
 * scenario does not answer yet. An answer the API contract does not hold still reaches the page
 * and joins `offContract`: a draft route Dispatch does not serve yet, or an answer that breaks its
 * route's schema. `GET /__fake/report` returns both lists.
 *
 * `/__fake/answer` holds answer rules (`answer-rules.ts`): a request a rule takes waits its delay
 * and, if the rule refuses it, gets that refusal in Dispatch's form, checked like any answer.
 */

import { STATUS_CODES } from "node:http";
import { DISPATCH_WEB_BUILD_HEADER } from "@legion/contracts/dispatch-api-limits";
import type { PageOfDashboardBuildV2 } from "@legion/contracts/dispatch-api-v2";
import type { Server, ServerWebSocket } from "bun";

import { ANSWER_RULES_PATH, AnswerRules, ruleOf } from "./answer-rules";
import { coveredByContract, isJsonMediaType, mediaTypeOf, offContract } from "./contract";
import { type Ask, type Endpoint, respond } from "./endpoint";
import { FAKE_TOKEN_HEADER } from "./launch";
import { answerTo, type LiveClientFrame } from "./live";
import { person, type World } from "./world";

export interface FakeOptions {
  readonly endpoints: readonly Endpoint[];
  readonly world: World;
  /** 0, the default, lets the OS choose. */
  readonly port?: number;
  readonly hostname?: string;
  /** Where the fake reports each unanswered request; standard error by default. */
  readonly log?: (line: string) => void;
  /** The launch token `GET /__fake/report` carries back (`ready.ts`). */
  readonly token?: string;
}

export interface Fake {
  readonly url: string;
  /** Each request no endpoint answers, once. */
  readonly unanswered: readonly string[];
  /** Each answer the API contract does not hold, once: a draft route, or an answer that breaks
   *  its route's schema (`offContract` in `contract.ts`). */
  readonly offContract: readonly string[];
  /** How many answers the fake read against the contract, so an empty `offContract` can be told
   *  from a check that read nothing. */
  readonly checked: () => number;
  stop(): Promise<void>;
}

const SIGNED_IN_COOKIE = "dispatch_fake_login";
const SAFE_METHODS: Record<string, true> = { GET: true, HEAD: true, OPTIONS: true };
/** The methods whose signed-in calls Dispatch checks the `Origin` of (`unsafeMethod`). */
const CHECKED_METHODS: Record<string, true> = { DELETE: true, PATCH: true, POST: true, PUT: true };

function refusal(code: string, error: string, status: number): Response {
  return Response.json({ code, error }, { status });
}

/** An answer before it is written: its status, its body as the fake holds it, and its headers. */
interface Sending {
  readonly status: number;
  readonly body?: unknown;
  readonly headers?: HeadersInit;
}

/** The roots whose refusals Dispatch writes as RFC 9457 problems (`routeRefusalForm`). */
const PROBLEM_ROOTS = ["/api/v2", "/api/internal"];
const PROBLEM_TYPE_BASE = "https://cybermonklabs.github.io/legion/dispatch/reference/problems/";

/** A refusal of a request for `path` in the form Dispatch writes it (`apirefusal.Write`): `code`
 *  and `error` as JSON, or under an /api/v2 root a problem whose title is the status's text. */
function refusalFor(path: string, code: string, error: string, status: number): Sending {
  if (!PROBLEM_ROOTS.some((root) => path === root || path.startsWith(`${root}/`))) {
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
/** The characters Go's `validEncoded` takes in a raw path or fragment beside those `safe`. */
const RAW_EXTRA = "!$&'()*+,;=:@[]%";
/** The characters Go's `shouldEscape` leaves alone in a path (`encodePath`). */
const PATH_SAFE = /^[A-Za-z0-9\-_.~$&+,/:;=@]$/u;
/** The characters Go's `shouldEscape` leaves alone in a fragment (`encodeFragment`). */
const FRAGMENT_SAFE = /^[A-Za-z0-9\-_.~$&+,/:;=?@!()*]$/u;

/** The bytes `text` names with its percent escapes decoded, as Go's `url.Parse` decodes a path or
 *  fragment, or undefined where an escape is malformed. */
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

/** Go's `EscapedPath` or `EscapedFragment` for a part whose raw text is `raw` and whose decoded
 *  bytes are `bytes`: the raw text where it is a valid encoding, else each byte `safe` does not
 *  take written as an upper-case escape. */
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

/** The page `next` names on `origin`, or undefined where it names none: the rule and the form of
 *  Dispatch's `devSignInReturn` (`packages/envoy/internal/dispatch/routes/devsignin.go`), which
 *  reads `next` with Go's `url.Parse`. A leading `//`, a backslash or a control character, raw or
 *  escaped, a malformed escape in the path or fragment, user info, an opaque URL, or another
 *  origin names none. */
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
    // The authority keeps any user info, so a `next` with user info never names the origin.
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

/** `text` with each byte past ASCII written as a percent escape, as Go's `http.Redirect` writes
 *  its `Location` (`hexEscapeNonASCII`). */
function hexEscapeNonAscii(text: string): string {
  let escaped = "";
  for (const byte of new TextEncoder().encode(text)) {
    escaped += byte < 0x80 ? String.fromCharCode(byte) : `%${byte.toString(16)}`;
  }
  return escaped;
}

const LOOPBACK_PEER = /^(127\.\d+\.\d+\.\d+|::1)$/u;

/** Dispatch's dev sign-in (`authDevSignIn`) for a request from `peer`. */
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

/** The writes Dispatch checks the `Origin` of even with an `Authorization` header: a person's
 *  own routes (`enforceCookieOrigin`'s `personRoute`). */
const PERSON_WRITES = new Set([
  "/api/v2/rum/forward",
  "/auth/github/start",
  "/auth/github/complete",
]);
/** The write Dispatch does not check the `Origin` of (`takesCSPReport`). */
const CSP_REPORTS = "/api/csp-reports";

/** Whether Dispatch's `enforceCookieOrigin` lets this call through. The fake answers a call with
 *  no `Authorization` header as the signed-in page, so such a call counts as signed in by cookie,
 *  as does one with the fake's sign-in cookie. */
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

/** The answer of the WebSocket upgrader Dispatch uses (gorilla/websocket `Upgrade`) to a
 *  handshake it refuses, in its order, or undefined where it upgrades: an `Origin`, if any, must
 *  name the request's own host, in any case and on any scheme. */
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
  const worlds = new Map<string, World>();
  const rules = new AnswerRules();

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

  /** `sending` as the response the page gets, and the body the page reads from it: a JSON body
   *  is serialized once, and the check reads the JSON it parses back, so it reads what is sent. */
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

  /** `sending` as written, after the check of what the page reads against the contract. */
  function send(request: Request, path: string, sending: Sending): Response {
    const { read, response } = written(sending);
    if (coveredByContract(path)) {
      checked += 1;
      const contentType = response.headers.get("content-type") ?? undefined;
      const off = offContract(request.method, path, sending.status, read, contentType);
      if (off !== undefined) note(offContractAnswers, "off contract", off);
    }
    return response;
  }

  /** `/__fake/answer`: list the answer rules, add one, or remove them all. It takes no `Origin`
   *  check, so a script or a terminal can set a rule. */
  async function ruleControl(request: Request): Promise<Response> {
    if (request.method === "GET") return Response.json({ rules: rules.list });
    if (request.method === "DELETE") {
      rules.clear();
      log("fake: answer rules removed");
      return Response.json({ rules: rules.list });
    }
    if (request.method !== "POST") {
      return new Response(null, { headers: { allow: "GET, POST, DELETE" }, status: 405 });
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
    return Response.json({ rules: rules.list }, { status: 201 });
  }

  const server: Server<undefined> = Bun.serve<undefined>({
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
        return serving.upgrade(request) ? undefined : upgraderRefusal(500, "Internal Server Error");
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
        return Response.json({ checked, offContract: offContractAnswers, unanswered }, { headers });
      }
      const rule = rules.for({ method: request.method, path });
      if (rule !== undefined && rule.delay_ms > 0) await Bun.sleep(rule.delay_ms);
      if (rule?.refuse) {
        const { code, error, status } = rule.refuse;
        return send(request, path, refusalFor(path, code, error, status));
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
        method: request.method,
        path: url.pathname,
        query: url.searchParams,
      };
      const answer = respond(options.endpoints, worldOf(request), ask);
      if ("unanswered" in answer) {
        const name = `${requestName(request.method, url)}: ${answer.unanswered}`;
        note(unanswered, "unanswered", name);
        // The fake's own answer, not Dispatch's: the report lists it as unanswered, not as
        // checked against the contract.
        return written(refusalFor(path, "FAKE_UNANSWERED", name, 501)).response;
      }
      return send(request, path, answer);
    },
    hostname,
    port: options.port ?? 0,
    websocket: {
      message(socket: ServerWebSocket<undefined>, sent) {
        if (typeof sent !== "string") return;
        let frame: LiveClientFrame;
        try {
          frame = JSON.parse(sent) as LiveClientFrame;
        } catch {
          return;
        }
        const reply = answerTo(frame);
        if (reply !== undefined) socket.send(JSON.stringify(reply));
      },
    },
  });

  return {
    checked: () => checked,
    offContract: offContractAnswers,
    unanswered,
    url: `http://${hostname}:${server.port}`,
    async stop() {
      await server.stop(true);
    },
  };
}
