// One stand-in Dispatch for every test that needs one, in place of the copy each package grew of
// its own (INFRA-1414). Two entry points share one route table and one request recorder:
//
//   * `fakeDispatchFetch` — a `fetch`-shaped handler for an injected `fetchImpl` or a
//     `globalThis.fetch` override, recording every call;
//   * `startFakeDispatch` — a real loopback server over that same handler, with the `/ws/live`
//     upgrade the live socket opens.
//
// One stand-in of its own sits beside them, for one call a package makes of Dispatch and not over
// the route table:
//
//   * `fakeLatestHandoff` — the one call `findHandoffReport` makes of Dispatch.
//
// `LatestOwnHandoff` lives in a package that depends on this one, so the shape it needs is declared
// here structurally rather than imported back.
import type { ServerWebSocket } from "bun";

/** The path the live socket is opened on, the one route `startFakeDispatch` upgrades. */
const LIVE_PATH = "/ws/live";

/** One request a fake Dispatch was given. */
export interface FakeDispatchCall {
  /** The URL asked for. */
  readonly url: URL;
  /** The method, upper case; `GET` where the caller named none. */
  readonly method: string;
  /** The request's headers. */
  readonly headers: Headers;
  /**
   * The request's body as text, empty where it carried none. `fakeDispatchFetch` reads a string
   * and a `URLSearchParams`; it records any other body as empty too.
   */
  readonly body: string;
  /** The signal the caller passed, which a test reads to see whether its request was aborted. */
  readonly signal: AbortSignal | undefined;
}

/** Each route's body, by pathname, answered as JSON; a pathname no route names is a 404. */
export type FakeDispatchRoutes = Readonly<Record<string, unknown>>;

/** What a caller may change about the requests a fake Dispatch answers. */
export interface FakeDispatchOptions {
  /**
   * One catch-all for every request, consulted before `routes`. Its throw is the caller's: the
   * wrapper never catches, so a handler that throws `TypeError("Unable to connect")` reaches the
   * code under test as a dead connection does.
   */
  readonly handler?: (call: FakeDispatchCall) => Response | Promise<Response>;
  /**
   * Each route's body by pathname, answered as JSON with 200. A pathname no route names is
   * `404 {code:"NOT_FOUND", error:<pathname>}`, as Dispatch's own router answers one.
   */
  readonly routes?: FakeDispatchRoutes;
}

/** A `fetch` that answers as a fake Dispatch, and every call it was given. */
export interface FakeDispatchFetch {
  /** Every call, in order. */
  readonly calls: readonly FakeDispatchCall[];
  /** Each call's `pathname + search`, in order: the shape most assertions compare. */
  readonly paths: readonly string[];
  /** The handler itself, for a `fetchImpl` option or a `globalThis.fetch` override. */
  readonly fetchImpl: typeof fetch;
}

/** What `fetch` takes as its first argument, named without the DOM lib's `RequestInfo`: a
 *  package that compiles this file need not hold it. */
export type FetchInput = string | URL | Request;

/** `body` as text: the string bodies these fakes are given, and "" for anything else. */
function bodyText(body: RequestInit["body"]): string {
  if (typeof body === "string") return body;
  if (body instanceof URLSearchParams) return body.toString();
  return "";
}

/** What `fetch(input, init)` asked for, as this module records it: the fake Dispatch here, and
 *  pi-envoy's listener stand-in, which reads a call's URL and method by it. */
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

/** `call`'s answer: the catch-all, else the route table, else Dispatch's own no-route 404. */
async function answerFor(options: FakeDispatchOptions, call: FakeDispatchCall): Promise<Response> {
  if (options.handler !== undefined) return await options.handler(call);
  const body = options.routes?.[call.url.pathname];
  return body === undefined
    ? Response.json({ code: "NOT_FOUND", error: call.url.pathname }, { status: 404 })
    : Response.json(body);
}

/**
 * A fake Dispatch as a `fetch`: every call recorded, every answer the options' own. No request
 * leaves the process, so the URLs a test names need not resolve.
 */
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

/** What a caller may change about the fake Dispatch it serves. */
export interface FakeDispatchServerOptions<Frame> extends FakeDispatchOptions {
  /**
   * The bearer the live socket must carry. With it set, an upgrade whose `Authorization` is not
   * `Bearer <token>` is answered `401 {code:"UNAUTHORIZED"}` rather than upgraded; with it unset
   * every upgrade is taken.
   */
  readonly token?: string;
  /**
   * Answers one frame the client sent, on the socket it came in on. `nth` counts from 1 the
   * frames of that same `type`, so a script can answer the first subscribe and ignore the
   * reconnect's.
   */
  readonly live?: (socket: ServerWebSocket<undefined>, frame: Frame, nth: number) => void;
}

/** A fake Dispatch listening on a loopback port, and what its client asked of it. */
export interface FakeDispatchServer<Frame> {
  /** Its base URL, `http://127.0.0.1:<port>`. */
  readonly url: string;
  /** Its live socket's URL, `ws://127.0.0.1:<port>/ws/live`. */
  readonly wsUrl: string;
  /** The loopback port it listens on. */
  readonly port: number;
  /** Every URL read over HTTP, in order; an upgrade is no read. */
  readonly reads: readonly URL[];
  /** The `Authorization` header of every upgrade asked for, null where it carried none. */
  readonly upgrades: readonly (string | null)[];
  /** The `Cookie` header of every upgrade asked for, null where it carried none. */
  readonly cookies: readonly (string | null)[];
  /** Every frame the client sent, in order, parsed. */
  readonly received: readonly Frame[];
  /** Stops the server, closing the connections still open. */
  stop(): void;
}

/**
 * A fake Dispatch on a loopback port of its own: the options' routes over HTTP, and the live
 * socket at `/ws/live`, which a `live` script answers. Every caller stops it when its test ends.
 */
export function startFakeDispatch<Frame = unknown>(
  options: FakeDispatchServerOptions<Frame> = {}
): FakeDispatchServer<Frame> {
  const reads: URL[] = [];
  const upgrades: (string | null)[] = [];
  const cookies: (string | null)[] = [];
  const received: Frame[] = [];
  /** How many frames of each `type` the client has sent, which is `live`'s `nth`. */
  const counts = new Map<string, number>();

  /** The answer to a request that is no upgrade: recorded, then answered from the options. */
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
    // Not async, by choice: the handler upgrades at once. Bun 1.4.4 upgrades a request after an
    // `await` in `fetch` as well, so nothing here depends on the handler being synchronous.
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
        // The client's own frame, which the assertions hold to the contract.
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
  // `Server.port` is undefined for a unix socket alone, which `port: 0` above never asks for.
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

/**
 * The newest handoff record of an issue's phase, as pi-shared's `LatestHandoffRecord` is: its id,
 * its version and `body`, the record's exact text, which names the head the phase's work was done
 * against. Declared here structurally: pi-shared depends on this package, so importing its type
 * back would invert that.
 */
export interface FakeHandoffRecord {
  readonly id: string;
  readonly version: number;
  readonly body: string;
}

/** The newest handoff record of an issue's phase that the pane's session wrote, or `undefined`
 * where it wrote none, as pi-shared's `LatestOwnHandoff` reads it. */
export type FakeLatestHandoff = (
  issue: string,
  word: string
) => Promise<FakeHandoffRecord | undefined>;

/** A Dispatch answering one thing for every phase's newest record, and every read it was asked. */
export interface FakeHandoffDispatch {
  /** `"<issue> <word>"` for every read, in order. */
  readonly reads: readonly string[];
  /** The call itself, which `findHandoffReport` is given. */
  readonly latestHandoff: FakeLatestHandoff;
}

/** A Dispatch answering `answer` for every phase's newest record, recording each read. */
export function fakeLatestHandoff(
  answer: () => Promise<FakeHandoffRecord | undefined>
): FakeHandoffDispatch {
  const reads: string[] = [];
  return {
    latestHandoff: async (issue, word) => {
      reads.push(`${issue} ${word}`);
      return await answer();
    },
    reads,
  };
}
