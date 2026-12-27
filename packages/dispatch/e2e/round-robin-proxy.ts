import { brotliDecompressSync, gunzipSync, inflateSync } from "node:zlib";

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
let rumActions: RumEvent[] = [];
let nextSocketId = 1;
const turns = { http: 0, websocket: 0 };
let handshake: "eager" | "passthrough" = "eager";
let refusedUpgrades: RefusedUpgradeRecord[] = [];
const stopped = new Set<DispatchProcess>();
let capture: AnswerCapture | undefined;
const captureRum = process.env.DISPATCH_E2E_RUM_FIXTURE === "1";
const BODY_WAIT_MS = 5_000;
const MAX_RETAINED_BYTES = 512 * 1024 * 1024;
let bodyCapture: { readonly pattern: RegExp; readonly maxBytes: number } | undefined;
let retainedBytes = 0;
const retainedBodies = new Map<
  string,
  {
    readonly chunks: Uint8Array<ArrayBuffer>[];
    readonly encoding: string;
    readonly expectedBytes: number | null;
    bytes: number;
    error: string | null;
    ended: boolean;
    readonly done: Promise<void>;
    readonly reader: ReadableStreamDefaultReader<Uint8Array>;
  }
>();

function releaseBody(id: string): void {
  const body = retainedBodies.get(id);
  if (body === undefined) return;
  retainedBytes -= body.bytes;
  body.chunks.length = 0;
  body.bytes = 0;
  retainedBodies.delete(id);
  void body.reader.cancel().catch(() => undefined);
}

function retainBody(
  id: string,
  response: Response,
  maxBytes: number
): ReadableStream<Uint8Array<ArrayBuffer>> | null {
  if (response.body === null) return null;
  const retained = response.clone().body;
  if (retained === null) return response.body;
  const reader = retained.getReader();
  const length = response.headers.get("content-length");
  const entry = {
    bytes: 0,
    chunks: [] as Uint8Array<ArrayBuffer>[],
    done: Promise.resolve(),
    encoding: response.headers.get("content-encoding") ?? "identity",
    ended: false,
    error: null as string | null,
    expectedBytes: length !== null && /^\d+$/.test(length) ? Number(length) : null,
    reader,
  };
  retainedBodies.set(id, entry);
  Object.assign(entry, {
    done: (async () => {
      try {
        for (;;) {
          const { done, value } = await reader.read();
          if (done) break;
          if (entry.error !== null) continue;
          if (entry.bytes + value.byteLength > maxBytes) {
            entry.error = `the retained body exceeded ${maxBytes} bytes`;
          } else if (retainedBytes + value.byteLength > MAX_RETAINED_BYTES) {
            entry.error = `retained bodies exceeded ${MAX_RETAINED_BYTES} bytes`;
          } else {
            entry.chunks.push(value);
            entry.bytes += value.byteLength;
            retainedBytes += value.byteLength;
            continue;
          }
          retainedBytes -= entry.bytes;
          entry.chunks.length = 0;
          entry.bytes = 0;
        }
        entry.ended = true;
      } catch (error) {
        entry.error = `the upstream body failed: ${error instanceof Error ? error.message : String(error)}`;
      }
    })(),
  });
  return response.body;
}

async function answerBody(id: string): Promise<Response> {
  const body = retainedBodies.get(id);
  if (body === undefined) {
    return Response.json(
      { code: "BODY_NOT_RETAINED", error: `no retained body ${id}` },
      { status: 404 }
    );
  }
  const { promise: waited, resolve } = Promise.withResolvers<void>();
  const timer = setTimeout(resolve, BODY_WAIT_MS);
  await Promise.race([body.done, waited]);
  clearTimeout(timer);
  const error =
    body.error ??
    (!body.ended
      ? "the retained body did not reach the end"
      : body.expectedBytes !== null && body.expectedBytes !== body.bytes
        ? `the retained body held ${body.bytes} of ${body.expectedBytes} bytes`
        : null);
  const bytes = error === null ? body.bytes : null;
  const blob = error === null ? new Blob(body.chunks) : null;
  const encoding = body.encoding;
  releaseBody(id);
  if (blob === null || bytes === null) {
    return Response.json({ code: "BODY_UNAVAILABLE", error }, { status: 409 });
  }
  return new Response(blob, {
    headers: {
      "Content-Type": "application/octet-stream",
      "X-Proxy-Body-Bytes": String(bytes),
      "X-Proxy-Body-Encoding": encoding,
    },
  });
}

async function armBodies(request: Request): Promise<Response> {
  const input = (await request.json().catch(() => null)) as {
    pattern?: unknown;
    maxBytes?: unknown;
  } | null;
  if (
    typeof input?.pattern !== "string" ||
    !Number.isSafeInteger(input.maxBytes) ||
    Number(input.maxBytes) < 1
  ) {
    return Response.json(
      { code: "INVALID_BODY_CAPTURE", error: "arm takes a pattern string and a positive maxBytes" },
      { status: 400 }
    );
  }
  let pattern: RegExp;
  try {
    pattern = new RegExp(input.pattern);
  } catch (error) {
    return Response.json(
      {
        code: "INVALID_BODY_CAPTURE",
        error: `invalid pattern: ${error instanceof Error ? error.message : String(error)}`,
      },
      { status: 400 }
    );
  }
  for (const id of [...retainedBodies.keys()]) releaseBody(id);
  bodyCapture = { maxBytes: Number(input.maxBytes), pattern };
  return new Response(null, { status: 204 });
}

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
    path: `${url.pathname}${url.search}`,
    upstream,
  };
  requests.push(forwarded);
  if (capture !== undefined) return forwardWhole(request, forwarded, capture, url, headers, body);
  try {
    const response = await relayHttp(request, url, headers, body);
    return attributed(response, relayedBody(request, url, response, forwarded.id), forwarded);
  } catch (error) {
    const why = error instanceof Error ? error.message : String(error);
    return unreachable(upstream, "E2E_PROCESS_UNREACHABLE", `did not answer: ${why}`);
  }
}

function relayedBody(
  request: Request,
  url: URL,
  response: Response,
  id: string
): ReadableStream<Uint8Array<ArrayBuffer>> | null {
  const retention = bodyCapture;
  return retention !== undefined &&
    request.method === "GET" &&
    response.ok &&
    retention.pattern.test(url.pathname)
    ? retainBody(id, response, retention.maxBytes)
    : response.body;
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
    const stream = relayedBody(request, url, response, forwarded.id);
    if (stream === null) {
      into.answers.push({ ...forwarded, bytes: 0, status, text: "" });
      return attributed(response, null, forwarded);
    }
    const [relayed, recorded] = stream.tee();
    const wire = Buffer.from(await new Response(recorded).arrayBuffer());
    into.answers.push({
      ...forwarded,
      status,
      ...capturedBody(wire, response.headers.get("content-encoding")),
    });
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

const contentDecoders: Readonly<Record<string, (wire: Buffer) => Buffer>> = {
  br: (wire) => brotliDecompressSync(wire),
  deflate: (wire) => inflateSync(wire),
  gzip: (wire) => gunzipSync(wire),
  identity: (wire) => wire,
  "x-gzip": (wire) => gunzipSync(wire),
};

function capturedBody(
  wire: Buffer,
  encoding: string | null
): { readonly text: string; readonly bytes: number } | { readonly unread: string } {
  const coding = encoding?.trim().toLowerCase() || "identity";
  const decode = Object.hasOwn(contentDecoders, coding) ? contentDecoders[coding] : undefined;
  if (decode === undefined) return { unread: `the proxy decodes no content coding "${coding}"` };
  try {
    const decoded = decode(wire);
    return { bytes: decoded.byteLength, text: new TextDecoder().decode(decoded) };
  } catch (error) {
    const why = error instanceof Error ? error.message : String(error);
    return { unread: `its ${coding} body did not decode: ${why}` };
  }
}

const ownRoutes: Record<
  string,
  { readonly method: string; readonly answer: (request: Request) => Response | Promise<Response> }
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
  "/_proxy/bodies/arm": { answer: armBodies, method: "POST" },
  "/_proxy/bodies/disarm": {
    answer: () => {
      bodyCapture = undefined;
      for (const id of [...retainedBodies.keys()]) releaseBody(id);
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
      for (const id of [...retainedBodies.keys()]) releaseBody(id);
      rumActions = [];
      refusedUpgrades = [];
      handshake = "eager";
      capture = undefined;
      turns.http = 0;
      turns.websocket = 0;
      return new Response(null, { status: 204 });
    },
    method: "POST",
  },
  "/_proxy/rum": { answer: () => Response.json(rumActions), method: "GET" },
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

function answerOwn(request: Request, path: string): Response | Promise<Response> {
  const toggle = /^\/_proxy\/(stopped|started)(?:\/|$)/.exec(path);
  if (toggle !== null) {
    return answerStoppedToggle(request, path, toggle[1] as "stopped" | "started");
  }
  const retained = /^\/_proxy\/bodies\/([0-9a-f-]{36})$/.exec(path)?.[1];
  if (retained !== undefined) {
    return request.method === "GET"
      ? answerBody(retained)
      : Response.json(
          { code: "METHOD_NOT_ALLOWED", error: `${path} answers GET only` },
          { headers: { Allow: "GET" }, status: 405 }
        );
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
    const events = (await request.text())
      .split("\n")
      .filter((line) => line !== "")
      .map((line) => JSON.parse(line) as RumEvent);
    rumActions.push(
      ...events.filter((event) => event?.type === "action" && event.action.type === "custom")
    );
    const hasInboxView = events.some((event) => {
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
      const { pathname, searchParams } = new URL(request.url);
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
      const serverFanout =
        pathname === "/api/v1/live/_test/disconnect" ||
        pathname === "/api/v1/live/_test/rotate" ||
        pathname === "/api/v1/artifacts/_test/quiesce" ||
        /^\/api\/v1\/agents\/[^/]+\/stream\/_test\/publish$/.test(pathname);
      if (serverFanout) {
        if (searchParams.get("as") === "interrupt" && !targets.includes("a"))
          return Response.json(
            {
              code: "TEST_HOOK_UNAVAILABLE",
              error: "the interrupt fixture requires the current server on A",
            },
            { status: 503 }
          );
        return forward(request, targets.includes("a") ? "a" : targets[0], headers, body);
      }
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
