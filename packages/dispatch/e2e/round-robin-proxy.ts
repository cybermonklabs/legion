/** Two-process mode's origin (e2e/harness-processes.ts): the one listener on `DISPATCH_E2E_PORT`,
 *  in front of Dispatch A on `DISPATCH_E2E_PORT_A` and B on `DISPATCH_E2E_PORT_B`, as a load
 *  balancer stands in front of a deployment's two pods.
 *
 *  - Each HTTP request and each websocket upgrade goes to the other process from the last one of
 *    its kind, starting with A, so a page's document, its assets, its API calls and its sockets
 *    (its live socket among them) land on both. Its response streams back as it arrives, unless
 *    the answer capture below is armed, and its `Host` and `Origin` reach the process unchanged:
 *    both processes serve the proxy's origin as their dashboard origin (`DISPATCH_SERVER_URL`),
 *    which the dev sign-in host fence and the CSRF guard compare against.
 *  - A request carrying `X-Dispatch-E2E-Process: a|b` goes to that process; failing that, one
 *    carrying the cookie of its kind goes to the process it names: `dispatch-e2e-page=a|b` for a
 *    page request (a navigation outside `/api/`, `/auth/` and `/ws/`, `/index.html`, `/assets/*`)
 *    and `dispatch-e2e-api=a|b` for every other request (the API, its live socket and websockets,
 *    `/auth`), so a browser context runs one process's page against the other's server; failing
 *    that, one carrying the cookie `dispatch-e2e-process=a|b` does, which pins every request of a
 *    browser context, websocket upgrades included. The header wins. Any other value of any of
 *    them is refused (400), never read as no pin. A pinned request takes no turn from the
 *    alternation.
 *  - An HTTP request whose path contains `/_test/` (a `DISPATCH_TEST_HOOKS` route: close every
 *    live socket, quiesce every document) goes to both processes whatever its pin, since each
 *    holds its own connections and rooms, or to the remaining process alone while the other is
 *    stopped. The answer is A's, or the first non-2xx of A's and B's.
 *  - A path containing `/_proxy/` is the proxy's own and never forwarded: `GET /_proxy/requests`
 *    lists every HTTP request forwarded (`[{id, path, method, upstream}]`, path with its query), `GET
 *    /_proxy/sockets` every websocket relayed (`[{id, path, upstream, open, openedAt, closed}]` in
 *    the order they opened, `openedAt` in epoch milliseconds, `open` false once either side
 *    closed, `closed` the `{code, reason}` the upstream closed the page's side with, if it did),
 *    `POST /_proxy/stopped/{a|b}` and `POST /_proxy/started/{a|b}` mark a process stopped or
 *    serving again (while a process is stopped, every pinned or unpinned request and websocket
 *    upgrade that would go to it goes to the other, and logs name the process that answered),
 *    and `POST /_proxy/reset` empties every list, disarms the answer capture below, puts the
 *    handshake back to eager and starts both alternations over at A while leaving the stopped
 *    set as it is.
 *  - A websocket upgrade is answered eagerly by default: the proxy accepts the browser's upgrade
 *    and then opens the upstream, so an upgrade the upstream refuses reaches the page as a socket
 *    that opened and closed 1011. `POST /_proxy/handshake/passthrough` makes it open the upstream
 *    first, as a load balancer does: an upgrade the upstream refuses is answered with the
 *    upstream's own status, `Content-Type` and body, a failed handshake in the browser, and is
 *    listed by `GET /_proxy/refused-upgrades` (`[{at, path, upstream, status, body}]`, `at` in
 *    epoch milliseconds); `POST /_proxy/handshake/eager` puts the default back.
 *  - `POST /_proxy/answers/start` arms the answer capture and empties it. From then on the proxy
 *    reads each HTTP answer an upstream gives whole before it answers with it, and records it:
 *    the upstream request no longer ends when its client leaves, so the record does not depend on
 *    the client reading the answer. `GET /_proxy/answers` lists them (`{answers, waiting}`:
 *    `answers` in the order the proxy finished reading them, each `{id, method, path, upstream,
 *    status, text, bytes}`, the body decoded from UTF-8 and its length in bytes, or `{id, method,
 *    path, upstream, status, unread}` with why its body could not be read, `status` null where
 *    the upstream gave none; `waiting` the `{id, method, path, upstream}` of each request whose
 *    whole answer has not come yet, `id` the one `/_proxy/requests` and the answer's
 *    `responseAttributionHeader` give it), and refuses with 409 while no capture is armed. `POST
 *    /_proxy/answers/stop` disarms it and drops what it held. A request records into the capture
 *    armed when it was forwarded. While armed, an answer reaches its client only once the
 *    upstream has ended it, so an event stream does not stream, and an answer whose body broke
 *    off is answered 502. A websocket upgrade is not captured.
 *  - In the local RUM fixture, `POST /api/v2/rum` receives batches from Dispatch itself.
 *  The relay is e2e/http-relay.ts, which e2e/plain-http-proxy.ts shares. A spec reads the lists'
 *  rows as `ProxiedRequest`, `ProxiedSocket` and `CapturedAnswers`, imported as types only:
 *  importing this file's values starts the listener. */
import type { RumEvent } from "@datadog/browser-rum-slim";

import { harnessPorts } from "./harness-ports";
import {
  apiPinCookie,
  type DispatchProcess,
  dispatchProcesses,
  isDispatchProcess,
  pagePinCookie,
  processPinCookie,
  processPinHeader,
  responseAttributionHeader,
} from "./harness-processes";
import {
  forwardedHeaders,
  isWebSocketUpgrade,
  openUpstream,
  type RelaySocket,
  relayHttp,
  relayWebSocket,
  requestBody,
  upstreamUrl,
} from "./http-relay";

/** One HTTP request the proxy forwarded, as `GET /_proxy/requests` lists it. */
export interface ProxiedRequest {
  readonly id: string;
  readonly path: string;
  readonly method: string;
  readonly upstream: DispatchProcess;
}

/** One websocket the proxy relayed, as `GET /_proxy/sockets` lists it: `closed` is the close the
 *  upstream sent the page while the page's side was still open (1006 where the upstream failed),
 *  absent where the page's side closed first or the socket is open. */
export interface ProxiedSocket {
  readonly id: number;
  readonly path: string;
  readonly upstream: DispatchProcess;
  open: boolean;
  readonly openedAt: number;
  closed?: { readonly code: number; readonly reason: string };
}

/** One websocket upgrade the upstream refused while the handshake was passthrough, as `GET
 *  /_proxy/refused-upgrades` lists it: the upstream's status and body, which the browser got as
 *  its failed handshake. */
export interface RefusedUpgradeRecord {
  readonly at: number;
  readonly path: string;
  readonly upstream: DispatchProcess;
  readonly status: number;
  readonly body: string;
}

/** One answer an upstream gave while the answer capture was armed, as `GET /_proxy/answers` lists
 *  it: its request, the upstream's status (null where the upstream gave none), and either the
 *  whole body as UTF-8 text with its length in bytes or why the proxy could not read it. */
export type CapturedAnswer = ProxiedRequest & { readonly status: number | null } & (
    | { readonly text: string; readonly bytes: number }
    | { readonly unread: string }
  );

/** What `GET /_proxy/answers` answers: every answer captured since the capture was armed, in the
 *  order the proxy finished reading them, and every request still waiting for its whole answer. */
export interface CapturedAnswers {
  readonly answers: readonly CapturedAnswer[];
  readonly waiting: readonly ProxiedRequest[];
}

interface AnswerCapture {
  readonly answers: CapturedAnswer[];
  readonly waiting: Set<ProxiedRequest>;
}

interface RoundRobinSocket extends RelaySocket {
  readonly path: string;
  /** The process it was sent to (`upstream` is the relay's socket to it). */
  readonly target: DispatchProcess;
  /** Its row in the socket log, from the moment the browser's side opened. */
  record?: ProxiedSocket;
}

// DISPATCH_E2E_PORT, or with it unset port 0, so the OS chooses; the line at the end reports the
// port bound, which e2e/harness-start.ts reads. A's and B's ports are set by then: the harness
// holds them before it starts this proxy (`heldAhead` in e2e/harness-listeners.ts).
const ports = harnessPorts();
for (const upstream of [ports.dispatchA, ports.dispatchB]) {
  if (upstream.port === 0) {
    throw new Error(
      `The round-robin proxy cannot start: ${upstream.variable} is unset, so it has no process ` +
        "to forward to. e2e/harness-start.ts sets it before it starts this proxy."
    );
  }
}
const upstreams: Record<DispatchProcess, { readonly name: string; readonly origin: string }> = {
  a: { name: "Dispatch A", origin: `http://127.0.0.1:${ports.dispatchA.port}` },
  b: { name: "Dispatch B", origin: `http://127.0.0.1:${ports.dispatchB.port}` },
};

let requests: ProxiedRequest[] = [];
let sockets: ProxiedSocket[] = [];
let nextSocketId = 1;
const turns = { http: 0, websocket: 0 };
let handshake: "eager" | "passthrough" = "eager";
let refusedUpgrades: RefusedUpgradeRecord[] = [];
const stopped = new Set<DispatchProcess>();
/** The answer capture `POST /_proxy/answers/start` armed, until it is disarmed. A request records
 *  into the capture armed when it was forwarded, so a capture armed or disarmed since then is not
 *  given its answer. */
let capture: AnswerCapture | undefined;
const captureRum = process.env.DISPATCH_E2E_RUM_FIXTURE === "1";

function takeTurn(kind: keyof typeof turns): DispatchProcess {
  return dispatchProcesses[turns[kind]++ % dispatchProcesses.length] as DispatchProcess;
}

function runningProcesses(): readonly DispatchProcess[] {
  return dispatchProcesses.filter((process) => !stopped.has(process));
}

/** The running process to send a request or websocket upgrade to, routing around a stopped
 *  process to the other. Returns undefined when both processes are stopped. */
function chooseTarget(
  kind: keyof typeof turns,
  pin: DispatchProcess | undefined
): DispatchProcess | undefined {
  const live = runningProcesses();
  if (live.length === 0) return undefined;
  if (pin !== undefined) return stopped.has(pin) ? live[0] : pin;
  if (live.length === 1) return live[0];
  return takeTurn(kind);
}

function noProcessRunning(): Response {
  return Response.json(
    { code: "E2E_NO_PROCESS_RUNNING", error: "both Dispatch processes are stopped" },
    { status: 503 }
  );
}

/** Whether `request` loads the page rather than talking to the server behind it: a navigation to
 *  an app route, `index.html`, or one of the build's `/assets/`. */
function isPageRequest(request: Request, pathname: string): boolean {
  if (/^\/(api|auth|ws)\//.test(pathname)) return false;
  return (
    pathname === "/index.html" ||
    pathname.startsWith("/assets/") ||
    request.headers.get("sec-fetch-mode") === "navigate"
  );
}

/** The process `request` is pinned to, undefined when it names none, or the refusal of a pin
 *  that names no process: the header, else the cookie of the request's kind, else the context's
 *  cookie. Every pin cookie is read, so one of the other kind that names no process is refused
 *  too. */
function pinOf(request: Request, pathname: string): DispatchProcess | undefined | Response {
  const refuse = (source: string, value: string) =>
    Response.json(
      {
        code: "E2E_PROCESS_UNKNOWN",
        error: `${source} names process ${JSON.stringify(value)}; the processes are "a" and "b"`,
      },
      { status: 400 }
    );
  const header = request.headers.get(processPinHeader);
  if (header !== null) return isDispatchProcess(header) ? header : refuse(processPinHeader, header);
  const cookies = new Map<string, DispatchProcess>();
  for (const pair of (request.headers.get("cookie") ?? "").split(";")) {
    const separator = pair.indexOf("=");
    const name = separator === -1 ? "" : pair.slice(0, separator).trim();
    if (![processPinCookie, pagePinCookie, apiPinCookie].includes(name) || cookies.has(name)) {
      continue;
    }
    const value = pair.slice(separator + 1).trim();
    if (!isDispatchProcess(value)) return refuse(`cookie ${name}`, value);
    cookies.set(name, value);
  }
  return (
    cookies.get(isPageRequest(request, pathname) ? pagePinCookie : apiPinCookie) ??
    cookies.get(processPinCookie)
  );
}

function unreachable(upstream: DispatchProcess, code: string, why: string): Response {
  const { name, origin } = upstreams[upstream];
  return Response.json({ code, error: `${name} (${origin}) ${why}` }, { status: 502 });
}

async function forward(
  request: Request,
  upstream: DispatchProcess,
  headers: Headers,
  body: ArrayBuffer | undefined
): Promise<Response> {
  const url = upstreamUrl(request, upstreams[upstream].origin, false);
  const forwarded = {
    id: crypto.randomUUID(),
    method: request.method,
    path: `${url.pathname}${url.search}`,
    upstream,
  };
  requests.push(forwarded);
  if (capture !== undefined) return forwardWhole(request, forwarded, capture, url, headers, body);
  try {
    const response = await relayHttp(request, url, headers, body);
    return attributed(response, response.body, forwarded);
  } catch (error) {
    const why = error instanceof Error ? error.message : String(error);
    return unreachable(upstream, "E2E_PROCESS_UNREACHABLE", `did not answer: ${why}`);
  }
}

/** `response` with `body` in place of its own, naming in `responseAttributionHeader` the request
 *  log entry `forwarded` and the upstream that answered it. */
function attributed(
  response: Response,
  body: BodyInit | null,
  forwarded: ProxiedRequest
): Response {
  const headers = new Headers(response.headers);
  headers.set(
    responseAttributionHeader,
    JSON.stringify({
      id: forwarded.id,
      origin: upstreams[forwarded.upstream].origin,
      process: forwarded.upstream,
    })
  );
  return new Response(body, { headers, status: response.status, statusText: response.statusText });
}

/** Forwards `request` as `forward` does, but reads the upstream's whole answer before answering
 *  with it, and records it in `into`. The upstream request does not end with the client's, so the
 *  record is whole whatever the client does: the GitHub link's relay page, for one, leaves as soon
 *  as it has the completion's headers. */
async function forwardWhole(
  request: Request,
  forwarded: ProxiedRequest,
  into: AnswerCapture,
  url: URL,
  headers: Headers,
  body: ArrayBuffer | undefined
): Promise<Response> {
  into.waiting.add(forwarded);
  let status: number | null = null;
  try {
    const response = await relayHttp(request, url, headers, body, null);
    status = response.status;
    if (response.body === null) {
      into.answers.push({ ...forwarded, bytes: 0, status, text: "" });
      return attributed(response, null, forwarded);
    }
    // The client's copy is the upstream's body as relayHttp would hand it on, held until the
    // record's copy has been read to its end.
    const [relayed, recorded] = response.body.tee();
    const bytes = new Uint8Array(await new Response(recorded).arrayBuffer());
    const text = new TextDecoder().decode(bytes);
    into.answers.push({ ...forwarded, bytes: bytes.byteLength, status, text });
    return attributed(response, relayed, forwarded);
  } catch (error) {
    const why = error instanceof Error ? error.message : String(error);
    into.answers.push({ ...forwarded, status, unread: why });
    return status === null
      ? unreachable(forwarded.upstream, "E2E_PROCESS_UNREACHABLE", `did not answer: ${why}`)
      : unreachable(
          forwarded.upstream,
          "E2E_ANSWER_UNREAD",
          `answered ${status}, and its body could not be read: ${why}`
        );
  } finally {
    into.waiting.delete(forwarded);
  }
}

const ownRoutes: Record<string, { readonly method: string; readonly answer: () => Response }> = {
  "/_proxy/answers": {
    answer: () =>
      capture === undefined
        ? Response.json(
            {
              code: "E2E_ANSWERS_NOT_CAPTURED",
              error: "no answer capture is armed; POST /_proxy/answers/start arms one",
            },
            { status: 409 }
          )
        : Response.json({
            answers: capture.answers,
            waiting: [...capture.waiting],
          } satisfies CapturedAnswers),
    method: "GET",
  },
  "/_proxy/answers/start": {
    answer: () => {
      capture = { answers: [], waiting: new Set() };
      return new Response(null, { status: 204 });
    },
    method: "POST",
  },
  "/_proxy/answers/stop": {
    answer: () => {
      capture = undefined;
      return new Response(null, { status: 204 });
    },
    method: "POST",
  },
  "/_proxy/handshake/eager": {
    answer: () => {
      handshake = "eager";
      return new Response(null, { status: 204 });
    },
    method: "POST",
  },
  "/_proxy/handshake/passthrough": {
    answer: () => {
      handshake = "passthrough";
      return new Response(null, { status: 204 });
    },
    method: "POST",
  },
  "/_proxy/refused-upgrades": { answer: () => Response.json(refusedUpgrades), method: "GET" },
  "/_proxy/requests": { answer: () => Response.json(requests), method: "GET" },
  "/_proxy/reset": {
    answer: () => {
      requests = [];
      sockets = [];
      refusedUpgrades = [];
      handshake = "eager";
      capture = undefined;
      turns.http = 0;
      turns.websocket = 0;
      return new Response(null, { status: 204 });
    },
    method: "POST",
  },
  "/_proxy/sockets": { answer: () => Response.json(sockets), method: "GET" },
};

function answerStoppedToggle(
  request: Request,
  path: string,
  action: "stopped" | "started"
): Response {
  if (request.method !== "POST") {
    return Response.json(
      { code: "METHOD_NOT_ALLOWED", error: `${path} answers POST only` },
      { headers: { Allow: "POST" }, status: 405 }
    );
  }
  const prefix = `/_proxy/${action}`;
  const target = path.startsWith(`${prefix}/`) ? path.slice(prefix.length + 1) : "";
  if (!isDispatchProcess(target)) {
    return Response.json(
      {
        code: "E2E_PROCESS_UNKNOWN",
        error: `${path} names process ${JSON.stringify(target)}; the processes are "a" and "b"`,
      },
      { status: 400 }
    );
  }
  if (action === "stopped") stopped.add(target);
  else stopped.delete(target);
  return new Response(null, { status: 204 });
}

function answerOwn(request: Request, path: string): Response {
  const toggle = /^\/_proxy\/(stopped|started)(?:\/|$)/.exec(path);
  if (toggle !== null) {
    return answerStoppedToggle(request, path, toggle[1] as "stopped" | "started");
  }
  const route = Object.hasOwn(ownRoutes, path) ? ownRoutes[path] : undefined;
  if (route === undefined) {
    return Response.json(
      { code: "NOT_FOUND", error: `the round-robin proxy has no route ${path}` },
      { status: 404 }
    );
  }
  if (request.method !== route.method) {
    return Response.json(
      { code: "METHOD_NOT_ALLOWED", error: `${path} answers ${route.method} only` },
      { headers: { Allow: route.method }, status: 405 }
    );
  }
  return route.answer();
}

// A status only this receiver returns for the SDK's app-created Inbox view. That status travels
// back through Dispatch's forward and tells the walk that the beacon arrived, without retaining it.
async function receiveRum(request: Request): Promise<Response> {
  if (request.method !== "POST") {
    return new Response(null, { headers: { Allow: "POST" }, status: 405 });
  }
  if (["origin", "sec-fetch-mode", "cookie", "authorization"].some((h) => request.headers.has(h))) {
    return new Response(null, { status: 403 });
  }
  try {
    const hasInboxView = (await request.text()).split("\n").some((line) => {
      if (!line) return false;
      const event = JSON.parse(line) as RumEvent;
      const view = event?.type === "view" ? event.view : undefined;
      return view?.name === "/" && typeof view.id === "string";
    });
    return new Response(null, { status: hasInboxView ? 202 : 204 });
  } catch {
    return new Response(null, { status: 400 });
  }
}

const listener = Bun.serve<RoundRobinSocket>({
  hostname: "127.0.0.1",
  // A request the server under test is slow to answer sends nothing while it waits, and Bun's
  // default 10 s idle timeout would cut it; the browser and the server keep their own deadlines.
  idleTimeout: 0,
  port: ports.dispatch.port,
  async fetch(request, server) {
    const { pathname } = new URL(request.url);
    if (pathname.includes("/_proxy/")) return answerOwn(request, pathname);
    if (captureRum && pathname === "/api/v2/rum") return receiveRum(request);
    const pin = pinOf(request, pathname);
    if (pin instanceof Response) return pin;
    const websocket = isWebSocketUpgrade(request);
    const headers = forwardedHeaders(request.headers, websocket);
    headers.delete(processPinHeader);
    const host = request.headers.get("host");
    if (host !== null) headers.set("host", host);
    if (websocket) {
      const target = chooseTarget("websocket", pin);
      if (target === undefined) return noProcessRunning();
      const url = upstreamUrl(request, upstreams[target].origin, true);
      const data: RoundRobinSocket = {
        headers: Object.fromEntries(headers),
        path: `${url.pathname}${url.search}`,
        pending: [],
        target,
        url: url.href,
      };
      if (handshake === "passthrough") {
        const answer = await openUpstream(data.url, data.headers).catch((error: unknown) =>
          unreachable(target, "E2E_UPGRADE_UNANSWERED", `answered no upgrade: ${String(error)}`)
        );
        if (answer instanceof Response) return answer;
        if ("refused" in answer) {
          const { body, contentType, status } = answer.refused;
          refusedUpgrades.push({ at: Date.now(), body, path: data.path, status, upstream: target });
          return new Response(body, {
            headers: contentType === undefined ? {} : { "Content-Type": contentType },
            status,
          });
        }
        data.opened = answer.opened;
      }
      if (server.upgrade(request, { data })) return undefined;
      data.opened?.socket.close();
      return new Response("WebSocket upgrade failed", { status: 400 });
    }
    const body = await requestBody(request);
    if (!pathname.includes("/_test/")) {
      const target = chooseTarget("http", pin);
      if (target === undefined) return noProcessRunning();
      return forward(request, target, headers, body);
    }
    const targets = runningProcesses();
    if (targets.length === 0) return noProcessRunning();
    if (targets.length === 1) return forward(request, targets[0], headers, body);
    const [a, b] = await Promise.all([
      forward(request, "a", headers, body),
      forward(request, "b", headers, body),
    ]);
    if (a.ok && !b.ok) {
      await a.body?.cancel();
      return b;
    }
    await b.body?.cancel();
    return a;
  },
  websocket: relayWebSocket<RoundRobinSocket>({
    closed(ws) {
      if (ws.data.record) ws.data.record.open = false;
    },
    upstreamClosed(ws, code, reason) {
      if (ws.data.record?.open === true && ws.data.record.closed === undefined) {
        ws.data.record.closed = { code, reason };
      }
    },
    opened(ws) {
      const { path, target } = ws.data;
      ws.data.record = {
        id: nextSocketId++,
        open: true,
        openedAt: Date.now(),
        path,
        upstream: target,
      };
      sockets.push(ws.data.record);
    },
  }),
});

console.log(
  `round-robin proxy on ${listener.url.origin} for ${upstreams.a.name} at ${upstreams.a.origin} ` +
    `and ${upstreams.b.name} at ${upstreams.b.origin}`
);
