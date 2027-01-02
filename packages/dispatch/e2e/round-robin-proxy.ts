/**
 *
 */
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
import { serveOnLoopbacks } from "./loopback-listener";

export interface ProxiedRequest {
  readonly id: string;
  readonly path: string;
  readonly method: string;
  readonly accept: string | null;
  readonly upstream: DispatchProcess;
}

export interface ProxiedSocket {
  readonly id: number;
  readonly path: string;
  readonly upstream: DispatchProcess;
  open: boolean;
  readonly openedAt: number;
  closed?: { readonly code: number; readonly reason: string };
}

export interface RefusedUpgradeRecord {
  readonly at: number;
  readonly path: string;
  readonly upstream: DispatchProcess;
  readonly status: number;
  readonly body: string;
}

export type CapturedAnswer = ProxiedRequest & { readonly status: number | null } & (
    | { readonly text: string; readonly bytes: number }
    | { readonly unread: string }
  );

export interface CapturedAnswers {
  readonly answers: readonly CapturedAnswer[];
  readonly waiting: readonly ProxiedRequest[];
}

interface AnswerCapture {
  readonly answers: CapturedAnswer[];
  readonly waiting: Set<ProxiedRequest>;
}

export interface WithheldAnswer extends ProxiedRequest {
  readonly at: number;
  readonly status: number;
}

interface Withholding {
  readonly method: string | null;
  readonly path: string | null;
  readonly answers: WithheldAnswer[];
  readonly ended: ReturnType<typeof Promise.withResolvers<void>>;
}

interface RoundRobinSocket extends RelaySocket {
  readonly path: string;
  readonly target: DispatchProcess;
  record?: ProxiedSocket;
}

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
const unanswered: Record<DispatchProcess, Set<Promise<void>>> = { a: new Set(), b: new Set() };
let capture: AnswerCapture | undefined;
let withholding: Withholding | undefined;
const captureRum = process.env.DISPATCH_E2E_RUM_FIXTURE === "1";

function takeTurn(kind: keyof typeof turns): DispatchProcess {
  return dispatchProcesses[turns[kind]++ % dispatchProcesses.length] as DispatchProcess;
}

function runningProcesses(): readonly DispatchProcess[] {
  return dispatchProcesses.filter((process) => !stopped.has(process));
}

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

function isPageRequest(request: Request, pathname: string): boolean {
  if (/^\/(api|auth|ws)\//.test(pathname)) return false;
  return (
    pathname === "/index.html" ||
    pathname.startsWith("/assets/") ||
    request.headers.get("sec-fetch-mode") === "navigate"
  );
}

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
    accept: request.headers.get("accept"),
    path: `${url.pathname}${url.search}`,
    upstream,
  };
  requests.push(forwarded);
  const answered = Promise.withResolvers<void>();
  unanswered[upstream].add(answered.promise);
  try {
    if (capture !== undefined) {
      return await forwardWhole(request, forwarded, capture, url, headers, body);
    }
    const response = await relayHttp(request, url, headers, body);
    const held = withholding;
    if (held?.method === forwarded.method && held.path === forwarded.path) {
      held.answers.push({ ...forwarded, at: Date.now(), status: response.status });
      await held.ended.promise;
      return unreachable(upstream, "E2E_ANSWER_WITHHELD", "answered, and the proxy withheld it");
    }
    return attributed(response, response.body, forwarded);
  } catch (error) {
    const why = error instanceof Error ? error.message : String(error);
    return unreachable(upstream, "E2E_PROCESS_UNREACHABLE", `did not answer: ${why}`);
  } finally {
    unanswered[upstream].delete(answered.promise);
    answered.resolve();
  }
}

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

function endWithholding(): void {
  withholding?.ended.resolve();
  withholding = undefined;
}

const ownRoutes: Record<
  string,
  { readonly method: string; readonly answer: (request: Request) => Response }
> = {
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
      endWithholding();
      turns.http = 0;
      turns.websocket = 0;
      return new Response(null, { status: 204 });
    },
    method: "POST",
  },
  "/_proxy/sockets": { answer: () => Response.json(sockets), method: "GET" },
  "/_proxy/withheld": { answer: () => Response.json(withholding?.answers ?? []), method: "GET" },
  "/_proxy/withheld/start": {
    answer: (request) => {
      endWithholding();
      const { searchParams } = new URL(request.url);
      withholding = {
        answers: [],
        ended: Promise.withResolvers(),
        method: searchParams.get("method"),
        path: searchParams.get("path"),
      };
      return new Response(null, { status: 204 });
    },
    method: "POST",
  },
  "/_proxy/withheld/stop": {
    answer: () => {
      endWithholding();
      return new Response(null, { status: 204 });
    },
    method: "POST",
  },
};

type ProcessAction = "stopped" | "drained" | "started";

async function answerProcessAction(
  request: Request,
  path: string,
  action: ProcessAction
): Promise<Response> {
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
  else if (action === "started") stopped.delete(target);
  else await Promise.all(unanswered[target]);
  return new Response(null, { status: 204 });
}

function answerOwn(request: Request, path: string): Response | Promise<Response> {
  const action = /^\/_proxy\/(stopped|drained|started)(?:\/|$)/.exec(path);
  if (action !== null) {
    return answerProcessAction(request, path, action[1] as ProcessAction);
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
  return route.answer(request);
}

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

function serveOn(hostname: string, port: number) {
  return Bun.serve<RoundRobinSocket>({
    hostname,
    idleTimeout: 0,
    port,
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
            refusedUpgrades.push({
              at: Date.now(),
              body,
              path: data.path,
              status,
              upstream: target,
            });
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
}

const listener = serveOnLoopbacks("round-robin proxy", ports.dispatch, serveOn).v4;

console.log(
  `round-robin proxy on ${listener.url.origin} for ${upstreams.a.name} at ${upstreams.a.origin} ` +
    `and ${upstreams.b.name} at ${upstreams.b.origin}`
);
