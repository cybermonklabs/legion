import type { ServerWebSocket } from "bun";

const LIVE_PATH = "/ws/live";

export interface FakeDispatchCall {
  readonly url: URL;
  readonly method: string;
  readonly headers: Headers;
  readonly body: string;
  readonly signal: AbortSignal | undefined;
}

export type FakeDispatchRoutes = Readonly<Record<string, unknown>>;

export interface FakeDispatchOptions {
  readonly handler?: (call: FakeDispatchCall) => Response | Promise<Response>;
  readonly routes?: FakeDispatchRoutes;
}

export interface FakeDispatchFetch {
  readonly calls: readonly FakeDispatchCall[];
  readonly paths: readonly string[];
  readonly fetchImpl: typeof fetch;
}

export type FetchInput = string | URL | Request;

function bodyText(body: RequestInit["body"]): string {
  if (typeof body === "string") return body;
  if (body instanceof URLSearchParams) return body.toString();
  return "";
}

export function callOf(input: FetchInput, init?: RequestInit): FakeDispatchCall {
  const request = input instanceof Request ? input : undefined;
  return {
    body: bodyText(init?.body),
    headers: new Headers(init?.headers ?? request?.headers),
    method: (init?.method ?? request?.method ?? "GET").toUpperCase(),
    signal: init?.signal ?? request?.signal ?? undefined,
    url: new URL(request?.url ?? String(input)),
  };
}

async function answerFor(options: FakeDispatchOptions, call: FakeDispatchCall): Promise<Response> {
  if (options.handler !== undefined) return await options.handler(call);
  const body = options.routes?.[call.url.pathname];
  return body === undefined
    ? Response.json({ code: "NOT_FOUND", error: call.url.pathname }, { status: 404 })
    : Response.json(body);
}

export function fakeDispatchFetch(options: FakeDispatchOptions = {}): FakeDispatchFetch {
  const calls: FakeDispatchCall[] = [];
  const paths: string[] = [];
  const fetchImpl = (async (input: FetchInput, init?: RequestInit) => {
    const call = callOf(input, init);
    calls.push(call);
    paths.push(call.url.pathname + call.url.search);
    return await answerFor(options, call);
  }) as typeof fetch;
  return { calls, fetchImpl, paths };
}

export interface FakeDispatchServerOptions<Frame> extends FakeDispatchOptions {
  readonly token?: string;
  readonly live?: (socket: ServerWebSocket<undefined>, frame: Frame, nth: number) => void;
}

export interface FakeDispatchServer<Frame> {
  readonly url: string;
  readonly wsUrl: string;
  readonly port: number;
  readonly reads: readonly URL[];
  readonly upgrades: readonly (string | null)[];
  readonly cookies: readonly (string | null)[];
  readonly received: readonly Frame[];
  stop(): void;
}

export function startFakeDispatch<Frame = unknown>(
  options: FakeDispatchServerOptions<Frame> = {}
): FakeDispatchServer<Frame> {
  const reads: URL[] = [];
  const upgrades: (string | null)[] = [];
  const cookies: (string | null)[] = [];
  const received: Frame[] = [];
  const counts = new Map<string, number>();

  const read = async (request: Request, url: URL): Promise<Response> => {
    const call: FakeDispatchCall = {
      body: await request.text(),
      headers: request.headers,
      method: request.method,
      signal: request.signal,
      url,
    };
    reads.push(url);
    return await answerFor(options, call);
  };

  const server = Bun.serve({
    fetch(request, srv) {
      const url = new URL(request.url);
      if (url.pathname !== LIVE_PATH) return read(request, url);
      const authorization = request.headers.get("authorization");
      upgrades.push(authorization);
      cookies.push(request.headers.get("cookie"));
      if (options.token !== undefined && authorization !== `Bearer ${options.token}`) {
        return Response.json(
          { code: "UNAUTHORIZED", error: "invalid bearer token" },
          { status: 401 }
        );
      }
      if (srv.upgrade(request)) return undefined;
      return new Response("upgrade failed", { status: 400 });
    },
    hostname: "127.0.0.1",
    port: 0,
    websocket: {
      message(socket, raw) {
        const parsed: unknown = JSON.parse(String(raw));
        const frame = parsed as Frame;
        received.push(frame);
        const type =
          typeof parsed === "object" && parsed !== null && "type" in parsed
            ? String(parsed.type)
            : "";
        const nth = (counts.get(type) ?? 0) + 1;
        counts.set(type, nth);
        options.live?.(socket, frame, nth);
      },
    },
  });
  const { port } = server;
  if (port === undefined) throw new Error("the fake Dispatch bound no port");

  return {
    cookies,
    port,
    reads,
    received,
    stop() {
      server.stop(true);
    },
    upgrades,
    url: `http://127.0.0.1:${port}`,
    wsUrl: `ws://127.0.0.1:${port}${LIVE_PATH}`,
  };
}
