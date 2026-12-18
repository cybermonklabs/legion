/** The relay both harness proxies forward through: e2e/plain-http-proxy.ts (the plain-HTTP
 *  project's origin, one upstream) and e2e/round-robin-proxy.ts (two-process mode, two). It
 *  forwards an HTTP request with its response streamed back as it arrives, so a long download
 *  flows through it, and a websocket (the page's live socket among them) both ways. Which upstream a request goes to, and the `Host`
 *  and `Origin` it carries there, are each proxy's own. Nothing here runs on import. */
import { randomBytes } from "node:crypto";
import { request as httpRequest } from "node:http";

import type { ServerWebSocket, WebSocketHandler } from "bun";

type Message = ArrayBuffer | string | Uint8Array;

/** One relayed websocket: the upstream URL and headers it opens with, what the browser sent
 *  before the upstream opened, the upstream once it exists, and the upstream a proxy opened
 *  before it upgraded the browser's side (`openUpstream`), which `relayWebSocket` takes over. */
export interface RelaySocket {
  readonly headers: Record<string, string>;
  readonly pending: Message[];
  upstream?: WebSocket;
  opened?: OpenedUpstream;
  readonly url: string;
}

// Bun's WebSocket client accepts request headers; the repository's DOM WebSocket type does not.
const BunWebSocket = WebSocket as unknown as new (
  url: string,
  options: { readonly headers: Record<string, string> }
) => WebSocket;

const hopByHopHeaders: Record<string, true> = {
  connection: true,
  host: true,
  "keep-alive": true,
  "proxy-authenticate": true,
  "proxy-authorization": true,
  te: true,
  trailer: true,
  "transfer-encoding": true,
  upgrade: true,
};

/** `source` without its hop-by-hop headers, nor a websocket handshake's own, which the upstream
 *  client makes anew. `Host` is among those dropped: each proxy sets the one its upstream sees. */
export function forwardedHeaders(source: Headers, websocket: boolean): Headers {
  const headers = new Headers();
  for (const [name, value] of source) {
    const key = name.toLowerCase();
    if (Object.hasOwn(hopByHopHeaders, key) || (websocket && key.startsWith("sec-websocket-"))) {
      continue;
    }
    headers.set(name, value);
  }
  return headers;
}

export function isWebSocketUpgrade(request: Request): boolean {
  return request.headers.get("upgrade")?.toLowerCase() === "websocket";
}

/** `request`'s path and query on `origin`, as `ws:` for a websocket. The upstreams are plain
 *  HTTP: the harness serves no https target. */
export function upstreamUrl(request: Request, origin: string | URL, websocket: boolean): URL {
  const incoming = new URL(request.url);
  const url = new URL(`${incoming.pathname}${incoming.search}`, origin);
  if (websocket) url.protocol = "ws:";
  return url;
}

/** `request`'s body, read once, so a request sent to two upstreams carries it to both. */
export async function requestBody(request: Request): Promise<ArrayBuffer | undefined> {
  return request.method === "GET" || request.method === "HEAD"
    ? undefined
    : await request.arrayBuffer();
}

/** The content codings `fetch` decodes as it reads an answer: it inflates the body and hands
 *  back a Response that still carries `content-encoding` and the encoded `content-length`. A
 *  coding it does not know arrives as the upstream wrote it and keeps both headers, so only
 *  these are stripped. */
const decodedEncodings: Record<string, true> = {
  br: true,
  deflate: true,
  gzip: true,
  "x-gzip": true,
  zstd: true,
};

/** Whether `fetch` decoded the body of an answer carrying `encoding`, so neither the encoding
 *  nor the length the upstream sent describes the bytes this relay forwards. */
function bodyWasDecoded(encoding: string | null): boolean {
  if (encoding === null) return false;
  const codings = encoding.split(",");
  return codings.every((coding) => decodedEncodings[coding.trim().toLowerCase()] === true);
}

/** Forwards one HTTP request to `url`. The response is the upstream's own, redirects included,
 *  and its body streams back as the upstream writes it. `signal` ends the upstream request: the
 *  request's own unless the caller gives another, or null for an upstream request that outlives
 *  its client.
 *
 *  Dispatch gzips an answer for a caller that takes gzip
 *  (packages/envoy/internal/dispatch/api/response_compression.go), and `fetch` inflates it here
 *  while leaving `content-encoding: gzip` and the compressed `content-length` on the Response.
 *  Handing those on with the inflated body describes bytes that are no longer the body, and the
 *  browser's own inflate fails with `incorrect header check`. The relay drops both headers
 *  rather than compressing the body again: what it forwards is a plain body, saying so costs one
 *  Response, and re-encoding would spend CPU on every answer to restore a header no caller of a
 *  loopback proxy needs. The upstream still compresses, since the request's `Accept-Encoding`
 *  goes through untouched, so the server's compression layer is exercised as it is in
 *  production. */
export async function relayHttp(
  request: Request,
  url: URL,
  headers: Headers,
  body: ArrayBuffer | undefined,
  signal: AbortSignal | null = request.signal
): Promise<Response> {
  const response = await fetch(url, {
    body,
    headers,
    method: request.method,
    redirect: "manual",
    // With the request's own signal, a browser that leaves (a closed page, an abandoned request)
    // ends the upstream request with it, so the server under test does no work for a page that is
    // gone.
    signal,
  });
  // An answer with no body (a 204, a 304) was decoded from nothing: its headers describe the
  // entity the caller already holds, and rebuilding it would be a Response around a null body.
  if (response.body === null || !bodyWasDecoded(response.headers.get("content-encoding"))) {
    return response;
  }
  const relayed = new Headers(response.headers);
  relayed.delete("content-encoding");
  relayed.delete("content-length");
  return new Response(response.body, {
    headers: relayed,
    status: response.status,
    statusText: response.statusText,
  });
}

/** An upstream socket a proxy opened before it upgraded the browser's side. `adopt` hands what the
 *  upstream sent and how it ended, from its open on, to the browser's side, in order: the
 *  upstream can speak first, and nothing it says before the browser's side exists may be lost. */
export interface OpenedUpstream {
  readonly socket: WebSocket;
  adopt(handlers: {
    readonly message: (data: ArrayBuffer | string) => void;
    readonly closed: (code: number, reason: string) => void;
    readonly failed: () => void;
  }): void;
}

/** The upstream's own answer to an upgrade it refused: its status, its `Content-Type`, and its
 *  body, which a load balancer hands the browser as its failed handshake. */
export interface RefusedUpgrade {
  readonly status: number;
  readonly contentType: string | undefined;
  readonly body: string;
}

type UpstreamEvent =
  | { readonly kind: "message"; readonly data: ArrayBuffer | string }
  | { readonly kind: "closed"; readonly code: number; readonly reason: string }
  | { readonly kind: "failed" };

/** Opens `url` upstream before the browser's upgrade is answered, as a load balancer does: the
 *  open socket, or, where the upstream refuses the handshake, its refusal. Bun's client reports a
 *  refused handshake with no status or body, so the refusal is read by sending the same upgrade
 *  again over `node:http`, which hands a refused upgrade back as an ordinary response; an upgrade
 *  the upstream refuses before it admits the socket costs it nothing a second time. An upstream
 *  that accepts that second upgrade, or answers neither, is reported as an error. */
export function openUpstream(
  url: string,
  headers: Record<string, string>
): Promise<{ readonly opened: OpenedUpstream } | { readonly refused: RefusedUpgrade }> {
  const { promise, resolve, reject } = Promise.withResolvers<
    { readonly opened: OpenedUpstream } | { readonly refused: RefusedUpgrade }
  >();
  const socket = new BunWebSocket(url, { headers });
  socket.binaryType = "arraybuffer";
  const queued: UpstreamEvent[] = [];
  let deliver = (event: UpstreamEvent) => {
    queued.push(event);
  };
  let state: "opening" | "open" | "refused" = "opening";
  const readRefusal = () => {
    if (state !== "opening") return;
    state = "refused";
    refusalOf(url, headers).then((refused) => resolve({ refused }), reject);
  };
  socket.addEventListener("message", (event) => {
    deliver({ data: event.data as ArrayBuffer | string, kind: "message" });
  });
  socket.addEventListener("close", (event) => {
    if (state === "open") deliver({ code: event.code, kind: "closed", reason: event.reason });
    else readRefusal();
  });
  socket.addEventListener("error", () => {
    if (state === "open") deliver({ kind: "failed" });
    else readRefusal();
  });
  socket.addEventListener("open", () => {
    state = "open";
    resolve({
      opened: {
        adopt({ closed, failed, message }) {
          deliver = (event) => {
            if (event.kind === "message") message(event.data);
            else if (event.kind === "closed") closed(event.code, event.reason);
            else failed();
          };
          for (const event of queued.splice(0)) deliver(event);
        },
        socket,
      },
    });
  });
  return promise;
}

/** The upstream's answer to the upgrade of `url` with `headers`, sent over `node:http`. */
function refusalOf(url: string, headers: Record<string, string>): Promise<RefusedUpgrade> {
  const { promise, resolve, reject } = Promise.withResolvers<RefusedUpgrade>();
  const target = new URL(url);
  const call = httpRequest({
    headers: {
      ...headers,
      Connection: "Upgrade",
      "Sec-WebSocket-Key": randomBytes(16).toString("base64"),
      "Sec-WebSocket-Version": "13",
      Upgrade: "websocket",
    },
    host: target.hostname,
    method: "GET",
    path: `${target.pathname}${target.search}`,
    port: target.port,
    timeout: 30_000,
  });
  call.on("response", (response) => {
    let body = "";
    response.setEncoding("utf8");
    response.on("data", (chunk: string) => {
      body += chunk;
    });
    response.on("end", () =>
      resolve({
        body,
        contentType: response.headers["content-type"],
        status: response.statusCode ?? 0,
      })
    );
    response.on("error", reject);
  });
  call.on("upgrade", (_response, upgraded) => {
    upgraded.destroy();
    reject(new Error(`${target.pathname} refused Bun's upgrade and then accepted the same one`));
  });
  call.on("timeout", () => call.destroy(new Error(`the upgrade of ${target.pathname} timed out`)));
  call.on("error", reject);
  call.end();
  return promise;
}

// A close code one side sent, if the other side may send it too: 1005 and 1006 only ever
// describe a close and are never sent, and a client may send only 1000 and 3000-4999.
function sendableCloseCode(code: number, client: boolean): number | undefined {
  if (code === 1000 || (code >= 3000 && code <= 4999)) return code;
  if (client) return undefined;
  return (code >= 1001 && code <= 1003) || (code >= 1007 && code <= 1014) ? code : undefined;
}

function sendUpstream(socket: RelaySocket, message: Message): void {
  if (socket.upstream?.readyState === WebSocket.OPEN) {
    socket.upstream.send(message);
  } else {
    socket.pending.push(message);
  }
}

/** What a proxy learns of each relayed websocket's life. */
export interface RelaySocketHooks<T extends RelaySocket> {
  /** The browser's side opened; its upstream is being opened. */
  readonly opened?: (ws: ServerWebSocket<T>) => void;
  /** The upstream closed with `code` and `reason`, or failed (1006), before the browser's side
   *  did; the browser's side is closed with it. */
  readonly upstreamClosed?: (ws: ServerWebSocket<T>, code: number, reason: string) => void;
  /** The browser's side closed, whichever side closed first. */
  readonly closed?: (ws: ServerWebSocket<T>) => void;
}

/** `Bun.serve`'s websocket handlers for the sockets a proxy's `fetch` upgraded with `RelaySocket`
 *  data: each opens its upstream, relays every message both ways, holding what the browser sends
 *  until the upstream opens, and closes each side with the other, passing on the close code
 *  where the other side may send it (a server's 1012 restart, say). */
export function relayWebSocket<T extends RelaySocket>(
  hooks: RelaySocketHooks<T> = {}
): WebSocketHandler<T> {
  return {
    close(ws, code, reason) {
      const forwarded = sendableCloseCode(code, true);
      if (forwarded === undefined) ws.data.upstream?.close();
      else ws.data.upstream?.close(forwarded, reason);
      hooks.closed?.(ws);
    },
    message(ws, message) {
      sendUpstream(ws.data, message);
    },
    open(ws) {
      hooks.opened?.(ws);
      const closeBrowserSide = (code: number, reason: string) => {
        hooks.upstreamClosed?.(ws, code, reason);
        const forwarded = sendableCloseCode(code, false);
        if (forwarded === undefined) ws.close();
        else ws.close(forwarded, reason);
      };
      const failBrowserSide = () => {
        hooks.upstreamClosed?.(ws, 1006, "upstream WebSocket failed");
        ws.close(1011, "upstream WebSocket failed");
      };
      const opened = ws.data.opened;
      if (opened !== undefined) {
        ws.data.upstream = opened.socket;
        for (const message of ws.data.pending.splice(0)) opened.socket.send(message);
        opened.adopt({
          closed: closeBrowserSide,
          failed: failBrowserSide,
          message: (data) => ws.send(data),
        });
        return;
      }
      const upstream = new BunWebSocket(ws.data.url, { headers: ws.data.headers });
      upstream.binaryType = "arraybuffer";
      upstream.addEventListener("open", () => {
        for (const message of ws.data.pending.splice(0)) upstream.send(message);
      });
      upstream.addEventListener("message", (event) => {
        ws.send(event.data as ArrayBuffer | string);
      });
      upstream.addEventListener("close", (event) => {
        closeBrowserSide(event.code, event.reason);
      });
      upstream.addEventListener("error", failBrowserSide);
      ws.data.upstream = upstream;
    },
  };
}
