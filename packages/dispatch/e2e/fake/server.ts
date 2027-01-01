/**
 * The fake Dispatch API as an HTTP server, for `bun run ui` (Vite proxies `/api`, `/auth` and `/ws`
 * here through `DISPATCH_API`). It answers from the same endpoints and world as the Playwright
 * stub rows (`respond` in `endpoint.ts`), so a page drawn in the dev loop and a stub row see the
 * same answers.
 *
 * It guards like a Dispatch server started with dev sign-in: a `Host` other than its own gets
 * 421 HOST_MISMATCH, and a write or live socket from another `Origin` gets 403 ORIGIN_REFUSED.
 * So a proxy that forwards the wrong `Host` or `Origin` fails here as it fails against Dispatch.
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

/** The page `next` names on `origin`, or undefined where it names none: the rule of Dispatch's
 *  `devSignInReturn` (`packages/envoy/internal/dispatch/routes/devsignin.go`). */
function returnPage(next: string | null, origin: string): string | undefined {
  if (next === null || next === "") return "/";
  if (next.startsWith("//") || next.includes("\\") || /\p{Cc}/u.test(next)) return undefined;
  if (/^[a-z][a-z0-9+.-]*:/iu.test(next)) {
    const parsed = URL.canParse(next) ? new URL(next) : undefined;
    if (parsed?.origin.toLowerCase() !== origin.toLowerCase()) return undefined;
    return `${parsed.pathname}${parsed.search}${parsed.hash}`;
  }
  return next.startsWith("/") ? next : undefined;
}

function devSignIn(request: Request, url: URL, origin: string): Response {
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
      location: `${origin}${page}`,
      "set-cookie": `${SIGNED_IN_COOKIE}=${encodeURIComponent(login)}; Path=/; HttpOnly; SameSite=Lax`,
    },
    status: 302,
  });
}

function requestName(method: string, url: URL): string {
  return `${method} ${url.pathname}${url.search}`;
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
      const origin = `http://${hostname}:${serving.port}`;
      if (request.headers.get("host") !== `${hostname}:${serving.port}`) {
        return refusal("HOST_MISMATCH", `Host must be ${hostname}:${serving.port}`, 421);
      }
      const from = request.headers.get("origin");
      const foreign = from !== null && from !== origin;
      if (url.pathname === "/ws/live") {
        if (foreign) return refusal("ORIGIN_REFUSED", `Origin ${from} is not ${origin}`, 403);
        return serving.upgrade(request)
          ? undefined
          : refusal("UPGRADE_REQUIRED", "open /ws/live as a WebSocket", 426);
      }
      if (foreign && !Object.hasOwn(SAFE_METHODS, request.method)) {
        return refusal("ORIGIN_REFUSED", `Origin ${from} is not ${origin}`, 403);
      }
      if (request.method === "GET" && url.pathname === "/__fake/report") {
        return Response.json({ offContract: offContractAnswers, unanswered });
      }
      if (request.method === "GET" && url.pathname === "/auth/_dev/signin") {
        return devSignIn(request, url, origin);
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
      const off = offContract(request.method, url.pathname, answer.status, answer.body);
      if (off !== undefined) note(offContractAnswers, "off contract", off);
      if (answer.body === undefined || answer.status === 204 || answer.status === 304) {
        return new Response(null, { headers: answer.headers, status: answer.status });
      }
      return Response.json(answer.body, { headers: answer.headers, status: answer.status });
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
