import type { ServerWebSocket, WebSocketHandler } from "bun";

type Message = ArrayBuffer | string | Uint8Array<ArrayBuffer>;

export interface RelaySocket {
  readonly headers: Record<string, string>;
  readonly pending: Message[];
  upstream?: WebSocket;
  readonly url: string;
}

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

export function upstreamUrl(request: Request, origin: string | URL, websocket: boolean): URL {
  const incoming = new URL(request.url);
  const url = new URL(`${incoming.pathname}${incoming.search}`, origin);
  if (websocket) url.protocol = "ws:";
  return url;
}

export async function requestBody(request: Request): Promise<ArrayBuffer | undefined> {
  return request.method === "GET" || request.method === "HEAD"
    ? undefined
    : await request.arrayBuffer();
}

const decodedEncodings: Record<string, true> = {
  br: true,
  deflate: true,
  gzip: true,
  "x-gzip": true,
  zstd: true,
};

function bodyWasDecoded(encoding: string | null): boolean {
  if (encoding === null) return false;
  const codings = encoding.split(",");
  return codings.every((coding) => decodedEncodings[coding.trim().toLowerCase()] === true);
}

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
    signal,
  });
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

export function withPolicyAt(asked: string, served: string, answer: Response): Response {
  const policy = answer.headers.get("content-security-policy");
  if (policy === null) return answer;
  const headers = new Headers(answer.headers);
  headers.set("content-security-policy", policy.replaceAll(served, asked));
  return new Response(answer.body, {
    headers,
    status: answer.status,
    statusText: answer.statusText,
  });
}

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

export interface RelaySocketHooks<T extends RelaySocket> {
  readonly opened?: (ws: ServerWebSocket<T>) => void;
  readonly upstreamClosed?: (ws: ServerWebSocket<T>, code: number, reason: string) => void;
  readonly closed?: (ws: ServerWebSocket<T>) => void;
}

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
