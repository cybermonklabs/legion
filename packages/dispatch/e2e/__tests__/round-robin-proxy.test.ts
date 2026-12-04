import { afterAll, afterEach, beforeEach, describe, expect, test } from "bun:test";
import { tmpdir } from "node:os";
import { fileURLToPath } from "node:url";
import { gzipSync } from "node:zlib";

import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import type { Server, Subprocess } from "bun";

import type { DispatchProcess } from "../harness-processes";
import type { ProxiedRequest, ProxiedSocket } from "../round-robin-proxy";
import { eventually, rowLimit, runBounded } from "./bounded-subprocess";

// The proxy runs as the harness runs it, a `bun` process of its own, and this file answers as the
// two Dispatch processes it proxies and opens its websockets with `ws`'s client. This lane loads no
// preload, so the global `Response` the upstreams answer with, a gzipped body included, is Bun's
// own.
const { WebSocket: WsClient } = require("ws") as {
  WebSocket: new (
    url: string,
    options: { readonly headers: Record<string, string> }
  ) => {
    close(code?: number): void;
    on(event: "close", listener: (code: number) => void): void;
    on(event: "message", listener: (data: Buffer) => void): void;
    send(data: string): void;
  };
};

const proxyScript = fileURLToPath(new URL("../round-robin-proxy.ts", import.meta.url));
const harnessPortsModule = fileURLToPath(new URL("../harness-ports.ts", import.meta.url));
/** What an upstream saw of one request. */
interface Seen {
  readonly body: string;
  readonly cookie: string | null;
  readonly host: string | null;
  readonly method: string;
  readonly origin: string | null;
  readonly path: string;
  readonly pin: string | null;
}

/** The comments `/compressed` answers: a kibibyte and more of JSON, as an issue's comment list
 *  is, so the answer is one Dispatch's own layer compresses. */
const compressedComments = Array.from({ length: 200 }, (_, index) => ({
  body: `comment ${index} says the deploy is green and the migration has landed.`,
}));

/** A Bun server standing in for one Dispatch process: it records every request it is sent and
 *  answers with its own name; a test hook answers the status the test sets, `/events` is an event
 *  stream the test writes to, and `/socket` a websocket that names the process, echoes, and
 *  closes with 1012 when asked to. */
function startUpstream(name: DispatchProcess) {
  const encoder = new TextEncoder();
  const upstream = {
    hookStatus: 200,
    seen: [] as Seen[],
    server: undefined as unknown as Server<undefined>,
    /** The open event stream's writer and its end, once a request opened it. */
    stream: undefined as { write: (text: string) => void; end: () => void } | undefined,
  };
  upstream.server = Bun.serve({
    hostname: "127.0.0.1",
    idleTimeout: 0,
    port: 0,
    async fetch(request, server) {
      const url = new URL(request.url);
      upstream.seen.push({
        body: await request.text(),
        cookie: request.headers.get("cookie"),
        host: request.headers.get("host"),
        method: request.method,
        origin: request.headers.get("origin"),
        path: `${url.pathname}${url.search}`,
        pin: request.headers.get("x-dispatch-e2e-process"),
      });
      if (url.pathname === "/socket") {
        return server.upgrade(request, { data: undefined })
          ? undefined
          : new Response("no upgrade", { status: 400 });
      }
      if (url.pathname.includes("/_test/")) {
        return new Response(`hook on ${name}`, { status: upstream.hookStatus });
      }
      if (url.pathname === "/compressed") {
        // Dispatch gzips an answer for a caller that takes gzip
        // (api/response_compression.go), so the proxy must forward one.
        const body = JSON.stringify({ comments: compressedComments, from: name });
        if (!(request.headers.get("accept-encoding") ?? "").includes("gzip")) {
          return new Response(body, { headers: { "Content-Type": "application/json" } });
        }
        return new Response(gzipSync(Buffer.from(body)), {
          headers: {
            "Content-Encoding": "gzip",
            "Content-Type": "application/json",
            Vary: "Accept-Encoding",
          },
        });
      }
      if (url.pathname === "/events") {
        const body = new ReadableStream<Uint8Array>({
          start(controller) {
            controller.enqueue(encoder.encode(`data: opened on ${name}\n\n`));
            upstream.stream = {
              end: () => controller.close(),
              write: (text) => controller.enqueue(encoder.encode(text)),
            };
          },
        });
        return new Response(body, { headers: { "Content-Type": "text/event-stream" } });
      }
      return new Response(name);
    },
    websocket: {
      message(ws, message) {
        if (message === "close 1012") ws.close(1012, "restarting");
        else ws.send(`${name} echoes ${String(message)}`);
      },
      open(ws) {
        ws.send(`opened on ${name}`);
      },
    },
  });
  return upstream;
}

const a = startUpstream("a");
const b = startUpstream("b");
/** The proxy of the row that runs, its port, and its origin, which `beforeEach` of the
 *  "round-robin proxy" block below sets. */
let proxy: Subprocess<"ignore", "pipe", "inherit"> | undefined;
let proxyPort = 0;
let origin = "";
/** A home for every child this file starts, so none of them reads the caller's. */
const childHome = temporaryDirectory("round-robin-proxy-home");
afterAll(() => {
  a.server.stop(true);
  b.server.stop(true);
});

const get = (path: string, headers: Record<string, string> = {}) =>
  Bun.fetch(`${origin}${path}`, { headers });
const answeredBy = async (path: string, headers: Record<string, string> = {}) =>
  (await get(path, headers)).text();
const proxyRequests = async () =>
  (await (await get("/_proxy/requests")).json()) as ProxiedRequest[];
const proxySockets = async () => (await (await get("/_proxy/sockets")).json()) as ProxiedSocket[];

/** A websocket to the proxy, the messages it has received, and its close code once it closes. */
function openSocket(headers: Record<string, string>) {
  const socket = new WsClient(`ws://127.0.0.1:${proxyPort}/socket`, { headers });
  const messages: string[] = [];
  const waiters: { count: number; resolve: () => void }[] = [];
  socket.on("message", (data) => {
    messages.push(String(data));
    for (const waiter of waiters) if (messages.length >= waiter.count) waiter.resolve();
  });
  const closed = new Promise<number>((resolve) => socket.on("close", resolve));
  const received = (count: number) =>
    new Promise<string[]>((resolve) => {
      if (messages.length >= count) resolve(messages);
      else waiters.push({ count, resolve: () => resolve(messages) });
    });
  return { closed, received, socket };
}

describe("round-robin proxy", () => {
  // Each row starts a proxy of its own and stops it after, because once a row passes its timeout
  // Bun's test runner sends SIGTERM to every process a row or hook of the file started that still
  // runs (https://github.com/oven-sh/bun/issues/46373), so a proxy the rows shared failed every
  // row after a slow one. A new proxy starts with empty logs and both alternations at A.
  beforeEach(async () => {
    a.seen.length = 0;
    b.seen.length = 0;
    a.hookStatus = 200;
    b.hookStatus = 200;
    // With DISPATCH_E2E_PORT unset the proxy binds a port the OS chooses, and names it in the
    // line it logs once it listens.
    const started = Bun.spawn(["bun", proxyScript], {
      env: {
        PATH: process.env.PATH ?? "",
        HOME: childHome,
        TMPDIR: tmpdir(),
        DISPATCH_E2E_PORT_A: String(a.server.port),
        DISPATCH_E2E_PORT_B: String(b.server.port),
        DISPATCH_E2E_PROCESSES: "2",
      },
      stderr: "inherit",
      stdout: "pipe",
    });
    proxy = started;
    const listens = /round-robin proxy on http:\/\/127\.0\.0\.1:(\d+) /;
    const decoder = new TextDecoder();
    const reader = started.stdout.getReader();
    let logged = "";
    let listening: RegExpExecArray | null = null;
    while (listening === null) {
      const { done, value } = await reader.read();
      if (done) throw new Error(`the proxy exited before it listened: ${logged}`);
      logged += decoder.decode(value);
      listening = listens.exec(logged);
    }
    reader.releaseLock();
    proxyPort = Number(listening[1]);
    origin = `http://127.0.0.1:${proxyPort}`;
  });

  // A proxy the runner killed already, as one whose row timed out, has exited, and its stop
  // returns at once.
  afterEach(async () => {
    proxy?.kill();
    await proxy?.exited;
    proxy = undefined;
  });

  test("alternates requests between A and B, forwarding Host and Origin unchanged", async () => {
    const answers = [];
    for (let index = 0; index < 4; index++) {
      answers.push(await answeredBy("/who?n=1", { Origin: origin }));
    }
    expect(answers).toEqual(["a", "b", "a", "b"]);
    expect(await proxyRequests()).toEqual([
      { method: "GET", path: "/who?n=1", upstream: "a" },
      { method: "GET", path: "/who?n=1", upstream: "b" },
      { method: "GET", path: "/who?n=1", upstream: "a" },
      { method: "GET", path: "/who?n=1", upstream: "b" },
    ]);
    for (const seen of [...a.seen, ...b.seen]) {
      expect([seen.host, seen.origin]).toEqual([`127.0.0.1:${proxyPort}`, origin]);
    }
  });

  test("an answer the upstream gzipped reaches the caller whole", async () => {
    // Dispatch compresses an answer for a caller that takes gzip, and `fetch` decodes that body
    // while leaving `content-encoding: gzip` and the compressed `content-length` on the Response
    // it answers with. A proxy that hands those headers on with the decoded body describes bytes
    // that are no longer the body, and the caller's own inflate fails.
    const read = await Bun.fetch(`${origin}/compressed`, {
      headers: { "Accept-Encoding": "gzip, deflate", "X-Dispatch-E2E-Process": "a" },
    });
    expect(read.status).toBe(200);
    expect(await read.json()).toEqual({ comments: compressedComments, from: "a" });
  });

  test("a pin header beats a pin cookie, a cookie pins on its own, and pins take no turn", async () => {
    expect(await answeredBy("/who", { Cookie: "x=1; dispatch-e2e-process=b" })).toBe("b");
    expect(await answeredBy("/who", { Cookie: "dispatch-e2e-process=b" })).toBe("b");
    expect(
      await answeredBy("/who", { Cookie: "dispatch-e2e-process=b", "X-Dispatch-E2E-Process": "a" })
    ).toBe("a");
    expect(await answeredBy("/who", { "X-Dispatch-E2E-Process": "b" })).toBe("b");
    // The alternation still starts at A: no pinned request took a turn.
    expect(await answeredBy("/who")).toBe("a");
    expect(await answeredBy("/who")).toBe("b");
    // The pin header is the proxy's and stops there; the cookie reaches the server as sent.
    expect([...a.seen, ...b.seen].map((seen) => seen.pin)).toEqual([
      null,
      null,
      null,
      null,
      null,
      null,
    ]);
    expect(b.seen[0]?.cookie).toBe("x=1; dispatch-e2e-process=b");
  });

  test("a pin that names no process is refused, never read as no pin", async () => {
    const refused: Record<string, string>[] = [
      { "X-Dispatch-E2E-Process": "c" },
      { Cookie: "dispatch-e2e-process=A" },
      { Cookie: "dispatch-e2e-process=b", "X-Dispatch-E2E-Process": "" },
      { Cookie: "dispatch-e2e-page=c" },
      // A pin of the other kind than the request's is refused too.
      { Cookie: "dispatch-e2e-api=b; dispatch-e2e-page=" },
    ];
    for (const headers of refused) {
      const response = await get("/who", headers);
      expect(response.status).toBe(400);
      expect(await response.json()).toMatchObject({
        error: expect.stringContaining('the processes are "a" and "b"'),
      });
    }
    expect([...a.seen, ...b.seen]).toEqual([]);
  });

  test("a page pin and an API pin send a context's page to one process and the rest to the other", async () => {
    const split = { Cookie: "dispatch-e2e-page=b; dispatch-e2e-api=a" };
    // The page: a navigation, index.html and every asset.
    expect(await answeredBy("/issues/CORE-1", { ...split, "Sec-Fetch-Mode": "navigate" })).toBe(
      "b"
    );
    expect(await answeredBy("/index.html", split)).toBe("b");
    expect(await answeredBy("/assets/index-abc.js", split)).toBe("b");
    // Everything else: the API, sign-in (a navigation included), a websocket.
    expect(await answeredBy("/api/v1/issues", split)).toBe("a");
    expect(
      await answeredBy("/auth/_dev/signin?login=alice", { ...split, "Sec-Fetch-Mode": "navigate" })
    ).toBe("a");
    expect(await answeredBy("/favicon.svg", split)).toBe("a");
    const socket = openSocket(split);
    expect(await socket.received(1)).toEqual(["opened on a"]);
    socket.socket.close();
    await socket.closed;
    // A pin of the request's kind beats the context pin, which still pins the other kind; the
    // header beats both.
    const both = "dispatch-e2e-process=a; dispatch-e2e-page=b";
    expect(await answeredBy("/assets/index-abc.js", { Cookie: both })).toBe("b");
    expect(await answeredBy("/api/v1/issues", { Cookie: both })).toBe("a");
    expect(await answeredBy("/api/v1/issues", { Cookie: "dispatch-e2e-api=b" })).toBe("b");
    expect(
      await answeredBy("/assets/index-abc.js", { ...split, "X-Dispatch-E2E-Process": "a" })
    ).toBe("a");
    // None of them took a turn.
    expect(await answeredBy("/who")).toBe("a");
    expect(await answeredBy("/who")).toBe("b");
  });

  test("a /_test/ request goes to both processes and answers A's, or a non-2xx of either", async () => {
    const hook = (headers: Record<string, string> = {}) =>
      Bun.fetch(`${origin}/api/v1/live/_test/disconnect`, {
        body: "payload",
        headers,
        method: "POST",
      });
    const pinned = await hook({ "X-Dispatch-E2E-Process": "b" });
    expect([pinned.status, await pinned.text()]).toEqual([200, "hook on a"]);
    for (const upstream of [a, b]) {
      expect(upstream.seen.map((seen) => [seen.method, seen.path, seen.body])).toEqual([
        ["POST", "/api/v1/live/_test/disconnect", "payload"],
      ]);
    }
    expect((await proxyRequests()).map((entry) => entry.upstream)).toEqual(["a", "b"]);

    b.hookStatus = 500;
    const bFailed = await hook();
    expect([bFailed.status, await bFailed.text()]).toEqual([500, "hook on b"]);
    a.hookStatus = 503;
    const bothFailed = await hook();
    expect([bothFailed.status, await bothFailed.text()]).toEqual([503, "hook on a"]);
    b.hookStatus = 200;
    a.hookStatus = 404;
    const aFailed = await hook();
    expect([aFailed.status, await aFailed.text()]).toEqual([404, "hook on a"]);
    // A fan-out took no turn either.
    expect(await answeredBy("/who")).toBe("a");
  });

  test("a /_proxy/ path is answered by the proxy and never forwarded", async () => {
    expect(await answeredBy("/who")).toBe("a");
    expect((await get("/_proxy/elsewhere")).status).toBe(404);
    expect((await get("/api/v1/_proxy/requests")).status).toBe(404);
    expect((await Bun.fetch(`${origin}/_proxy/requests`, { method: "DELETE" })).status).toBe(405);
    expect((await get("/_proxy/reset")).status).toBe(405);
    expect(await proxyRequests()).toEqual([{ method: "GET", path: "/who", upstream: "a" }]);
    expect([...a.seen, ...b.seen].map((seen) => seen.path)).toEqual(["/who"]);

    // The reset empties both logs and starts both alternations over at A: an unpinned socket took
    // the websocket turn before it, and the next one goes to A again.
    const before = openSocket({});
    expect(await before.received(1)).toEqual(["opened on a"]);
    before.socket.close();
    await before.closed;
    expect((await Bun.fetch(`${origin}/_proxy/reset`, { method: "POST" })).status).toBe(204);
    expect(await proxyRequests()).toEqual([]);
    expect(await proxySockets()).toEqual([]);
    expect(await answeredBy("/who")).toBe("a");
    const after = openSocket({});
    expect(await after.received(1)).toEqual(["opened on a"]);
    after.socket.close();
    await after.closed;
  });

  test(
    "relays a websocket to its pinned process both ways, and logs it",
    async () => {
      const pinned = openSocket({ Cookie: "dispatch-e2e-process=b" });
      expect(await pinned.received(1)).toEqual(["opened on b"]);
      pinned.socket.send("hello");
      expect(await pinned.received(2)).toEqual(["opened on b", "b echoes hello"]);
      const opened = await proxySockets();
      expect(opened).toEqual([
        {
          id: expect.any(Number),
          open: true,
          openedAt: expect.any(Number),
          path: "/socket",
          upstream: "b",
        },
      ]);
      expect(b.seen.at(-1)?.host).toBe(`127.0.0.1:${proxyPort}`);
      pinned.socket.close();
      await pinned.closed;
      // The proxy marks the row when its own side of the socket closes, of which this process
      // sees no event; its log is read until it says so.
      await eventually(
        `the proxy to log socket ${opened[0]?.id} (/socket, pinned to b) as closed`,
        async () => (await proxySockets())[0]?.open === false
      );

      // Unpinned upgrades alternate on a turn of their own, logged in open order, and a server's
      // close code reaches the browser.
      const first = openSocket({});
      expect(await first.received(1)).toEqual(["opened on a"]);
      const second = openSocket({ "X-Dispatch-E2E-Process": "a" });
      expect(await second.received(1)).toEqual(["opened on a"]);
      const third = openSocket({});
      expect(await third.received(1)).toEqual(["opened on b"]);
      const logged = await proxySockets();
      expect(logged.map((entry) => [entry.upstream, entry.open])).toEqual([
        ["b", false],
        ["a", true],
        ["a", true],
        ["b", true],
      ]);
      expect(logged.map((entry) => entry.id)).toEqual(
        logged.map((entry) => entry.id).sort((left, right) => left - right)
      );
      first.socket.send("close 1012");
      expect(await first.closed).toBe(1012);
      second.socket.close();
      third.socket.close();
      await Promise.all([second.closed, third.closed]);
    },
    // The one wait this row ends at a bound itself: the proxy's log marking the pinned socket
    // closed, which the short bound of `eventually` ends.
    rowLimit("short")
  );

  test("streams an event stream from its pinned process as it is written", async () => {
    const response = await get("/events", { "X-Dispatch-E2E-Process": "b" });
    expect(response.headers.get("content-type")).toBe("text/event-stream");
    const reader = (response.body as ReadableStream<Uint8Array>).getReader();
    const decoder = new TextDecoder();
    const next = async () => decoder.decode((await reader.read()).value);
    expect(await next()).toBe("data: opened on b\n\n");
    // The second event is written only once the first has come through the proxy, so a proxy
    // that buffered the stream would never answer this read.
    b.stream?.write("data: second\n\n");
    expect(await next()).toBe("data: second\n\n");
    b.stream?.end();
    expect((await reader.read()).done).toBe(true);
    expect(a.seen).toEqual([]);
  });
});

describe("DISPATCH_E2E_PROCESSES", () => {
  const run = (argv: string[], env: Record<string, string>) =>
    runBounded({
      argv,
      bound: "short",
      env: {
        PATH: process.env.PATH ?? "",
        HOME: childHome,
        TMPDIR: tmpdir(),
        ...env,
      },
      from: import.meta.url,
    });
  const importPorts = (env: Record<string, string>) =>
    run(["bun", "-e", `await import(${JSON.stringify(harnessPortsModule)})`], env);

  // Each value is one import of its own, so the row's limit is read from the two lists.
  const refusedProcesses = ["3", "two", " 2", "0"];
  const acceptedProcesses = ["", "1", "2"];
  test(
    "every harness importer refuses a value other than 1, 2 or unset, naming those",
    async () => {
      for (const value of refusedProcesses) {
        const { code, stderr } = await importPorts({ DISPATCH_E2E_PROCESSES: value });
        expect(code).not.toBe(0);
        expect(stderr).toContain(
          `DISPATCH_E2E_PROCESSES must be "1", "2" or unset, not ${JSON.stringify(value)}`
        );
      }
      for (const value of acceptedProcesses) {
        expect((await importPorts({ DISPATCH_E2E_PROCESSES: value })).code).toBe(0);
      }
    },
    rowLimit(...[...refusedProcesses, ...acceptedProcesses].map(() => "short" as const))
  );

  test(
    "A's and B's ports join the collision check in two-process mode only",
    async () => {
      // The ports resolve, and a collision is refused, when `harnessPorts` is called, not on import.
      const resolve = [
        "bun",
        "-e",
        `(await import(${JSON.stringify(harnessPortsModule)})).harnessPorts()`,
      ];
      const clash = { DISPATCH_E2E_PORT_A: "9021", FAKE_ENVOY_PORT: "9021" };
      const twoProcesses = await run(resolve, { ...clash, DISPATCH_E2E_PROCESSES: "2" });
      expect(twoProcesses.code).not.toBe(0);
      expect(twoProcesses.stderr).toContain(
        "DISPATCH_E2E_PORT_A and FAKE_ENVOY_PORT name port 9021"
      );
      expect((await run(resolve, clash)).code).toBe(0);
    },
    rowLimit("short", "short")
  );
});
