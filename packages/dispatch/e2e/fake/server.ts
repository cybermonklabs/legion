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
 */

import { DISPATCH_WEB_BUILD_HEADER } from "@legion/contracts/dispatch-api-limits";
import type { PageOfDashboardBuildV2 } from "@legion/contracts/dispatch-api-v2";
import type { Server, ServerWebSocket } from "bun";

import { offContract } from "./contract";
import { type Ask, type Endpoint, respond } from "./endpoint";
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
}

export interface Fake {
  readonly url: string;
  /** Each request no endpoint answers, once. */
  readonly unanswered: readonly string[];
  /** Each answer the API contract does not hold, once: a draft route, or an answer that breaks
   *  its route's schema (`offContract` in `contract.ts`). */
  readonly offContract: readonly string[];
  stop(): Promise<void>;
}

const SIGNED_IN_COOKIE = "dispatch_fake_login";
const SAFE_METHODS: Record<string, true> = { GET: true, HEAD: true, OPTIONS: true };
/** The methods whose signed-in calls Dispatch checks the `Origin` of (`unsafeMethod`). */
const CHECKED_METHODS: Record<string, true> = { DELETE: true, PATCH: true, POST: true, PUT: true };

function refusal(code: string, error: string, status: number): Response {
  return Response.json({ code, error }, { status });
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

/** The decoded form of an escaped path, or undefined where an escape is malformed. */
function decodedPath(path: string): string | undefined {
  try {
    return decodeURIComponent(path);
  } catch {
    return undefined;
  }
}

/** The page `next` names on `origin`, or undefined where it names none: the rule of Dispatch's
 *  `devSignInReturn` (`packages/envoy/internal/dispatch/routes/devsignin.go`). A leading `//`, a
 *  backslash or a control character, raw or escaped, user info, or another origin names none. */
export function returnPage(next: string | null, origin: string): string | undefined {
  if (next === null || next === "") return "/";
  if (next.startsWith("//") || UNSAFE_IN_PATH.test(next)) return undefined;
  let page: string;
  if (/^[a-z][a-z0-9+.-]*:/iu.test(next)) {
    const parsed = URL.canParse(next) ? new URL(next) : undefined;
    if (parsed === undefined || parsed.username !== "" || parsed.password !== "") return undefined;
    if (`${parsed.protocol}//${parsed.host}`.toLowerCase() !== origin.toLowerCase()) {
      return undefined;
    }
    page = `${parsed.pathname}${parsed.search}${parsed.hash}`;
  } else {
    page = next;
  }
  const path = page.split(/[?#]/u, 1)[0] ?? "";
  const decoded = decodedPath(path);
  if (!path.startsWith("/") || decoded === undefined) return undefined;
  if (decoded.startsWith("//") || UNSAFE_IN_PATH.test(decoded)) return undefined;
  return page;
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
      location: `${origin}/${page.replace(/^\//u, "")}`,
      "set-cookie": `${SIGNED_IN_COOKIE}=${encodeURIComponent(login)}; Path=/; HttpOnly; SameSite=Lax`,
    },
    status: 302,
  });
}

function requestName(method: string, url: URL): string {
  return `${method} ${url.pathname}${url.search}`;
}

/** Whether Dispatch's `enforceCookieOrigin` lets this call through. The fake answers every call
 *  as signed in, so each write without an `Authorization` header takes the check. */
function originAdmitted(request: Request, origin: string): boolean {
  if (!Object.hasOwn(CHECKED_METHODS, request.method)) return true;
  if ((request.headers.get("authorization") ?? "").trim() !== "") return true;
  const from = request.headers.get("origin");
  if (from !== null && from !== "") return from === origin;
  return request.headers.get("sec-fetch-site") === "same-origin";
}

/** Whether a live socket's `Origin` passes the WebSocket upgrader Dispatch uses: absent, or
 *  naming the request's own host, in any case and on any scheme. */
function socketOriginAdmitted(request: Request, host: string): boolean {
  const from = request.headers.get("origin");
  if (from === null) return true;
  return URL.canParse(from) && new URL(from).host.toLowerCase() === host.toLowerCase();
}

export function startFake(options: FakeOptions): Fake {
  const hostname = options.hostname ?? "127.0.0.1";
  const log = options.log ?? ((line: string) => process.stderr.write(`${line}\n`));
  const unanswered: string[] = [];
  const offContractAnswers: string[] = [];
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

  const server: Server<undefined> = Bun.serve<undefined>({
    async fetch(request, serving) {
      const url = new URL(request.url);
      const host = `${hostname}:${serving.port}`;
      const origin = `http://${host}`;
      const given = request.headers.get("host") ?? "";
      if (given.toLowerCase() !== host.toLowerCase()) {
        return refusal("HOST_MISMATCH", `request Host ${given} is not ${host}`, 421);
      }
      if (url.pathname === "/ws/live") {
        if ((url.searchParams.get("web_build") ?? "") === "") {
          return refusal(
            "WEB_BUILD_REQUIRED",
            "a signed-in page must name its build in web_build",
            400
          );
        }
        if (!socketOriginAdmitted(request, given)) {
          return refusal("ORIGIN_REFUSED", "request origin not allowed", 403);
        }
        return serving.upgrade(request)
          ? undefined
          : refusal("UPGRADE_REQUIRED", "open /ws/live as a WebSocket", 426);
      }
      if (!originAdmitted(request, origin)) {
        return refusal("ORIGIN_REFUSED", "invalid request origin", 403);
      }
      if (request.method === "GET" && url.pathname === "/__fake/report") {
        return Response.json({ offContract: offContractAnswers, unanswered });
      }
      if (request.method === "GET" && url.pathname === "/auth/_dev/signin") {
        return devSignIn(request, url, origin, serving.requestIP(request)?.address);
      }
      if (request.method === "GET" && url.pathname === "/api/v2/dashboard-builds") {
        const entry = request.headers.get(DISPATCH_WEB_BUILD_HEADER) ?? "";
        return Response.json({
          items: [{ entry, serving: true }],
          limit: 50,
          offset: 0,
          total: 1,
        } satisfies PageOfDashboardBuildV2);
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
        return refusal("FAKE_UNANSWERED", name, 501);
      }
      const bodyless = answer.body === undefined || answer.status === 204 || answer.status === 304;
      const headers = new Headers(answer.headers);
      if (!bodyless && !headers.has("content-type"))
        headers.set("content-type", "application/json");
      const sent = bodyless ? undefined : answer.body;
      const contentType = headers.get("content-type") ?? undefined;
      const off = offContract(request.method, url.pathname, answer.status, sent, contentType);
      if (off !== undefined) note(offContractAnswers, "off contract", off);
      return new Response(bodyless ? null : JSON.stringify(answer.body), {
        headers,
        status: answer.status,
      });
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
    offContract: offContractAnswers,
    unanswered,
    url: `http://${hostname}:${server.port}`,
    async stop() {
      await server.stop(true);
    },
  };
}
