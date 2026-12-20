import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, test } from "bun:test";
import { mkdtempSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { delimiter, join } from "node:path";
import { fileURLToPath } from "node:url";
import { gunzipSync, gzipSync } from "node:zlib";

import { hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import type { Server, Subprocess } from "bun";

import { type DispatchProcess, responseAttributionHeader } from "../harness-processes";
import { COMMENT_READ, readProxyBody } from "../inbox-open-press-record";
import type { CapturedAnswers, ProxiedRequest, ProxiedSocket } from "../round-robin-proxy";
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
const harnessProcessesModule = fileURLToPath(new URL("../harness-processes.ts", import.meta.url));
const runServer = fileURLToPath(new URL("../run-server.sh", import.meta.url));
// run-server.sh runs the server from packages/envoy, without the trailing slash `pwd` drops.
const envoyDirectory = fileURLToPath(new URL("../../../envoy", import.meta.url));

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
 *  stream the test writes to, ends or breaks off, `/moved` a redirect with a body, `/empty` a 204,
 *  and `/socket` a websocket that names the process, echoes, and closes with 1012 when asked to. */
function startUpstream(name: DispatchProcess) {
  const encoder = new TextEncoder();
  const upstream = {
    hookStatus: 200,
    seen: [] as Seen[],
    server: undefined as unknown as Server<undefined>,
    /** The open event stream's writer, its end and its break, once a request opened it. */
    stream: undefined as
      | { write: (text: string) => void; end: () => void; fail: () => void }
      | undefined,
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
      if (url.pathname === "/api/v1/issues/CORE-1/comments") {
        const body = JSON.stringify(
          compressedComments.map((entry, index) => ({ ...entry, id: `c-${index}` }))
        );
        if (!(request.headers.get("accept-encoding") ?? "").includes("gzip")) {
          return new Response(body, { headers: { "Content-Type": "application/json" } });
        }
        const wire = gzipSync(Buffer.from(body));
        return new Response(wire, {
          headers: {
            "Content-Encoding": "gzip",
            "Content-Length": String(wire.byteLength),
            "Content-Type": "application/json",
          },
        });
      }
      if (url.pathname === "/moved") {
        return new Response("moved to /who", { headers: { Location: "/who" }, status: 302 });
      }
      if (url.pathname === "/empty") return new Response(null, { status: 204 });
      if (url.pathname === "/events") {
        const body = new ReadableStream<Uint8Array>({
          start(controller) {
            controller.enqueue(encoder.encode(`data: opened on ${name}\n\n`));
            upstream.stream = {
              end: () => controller.close(),
              fail: () => controller.error(new Error(`the event stream of ${name} broke off`)),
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
/** One link, `python3`, to python3 itself, first on the PATH of each run-server.sh run below:
 *  run-server.sh starts held-port.py with the python3 on PATH, and a mise shim there would read
 *  `childHome` for its config, refuse the caller's mise config above the checkout as untrusted
 *  or find no version, and exit 1 before the server starts (`hostTool`). */
const realPython = temporaryDirectory("round-robin-proxy-python");
const python3 = hostTool("python3");
beforeAll(() => {
  if (python3 !== null) symlinkSync(python3, join(realPython, "python3"));
});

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
const post = (path: string) => Bun.fetch(`${origin}${path}`, { method: "POST" });
/** The proxy's answer capture, which the row armed. */
const proxyAnswers = async () => {
  const response = await get("/_proxy/answers");
  expect(response.status).toBe(200);
  return (await response.json()) as CapturedAnswers;
};

/** Reads `/events` of `name` through the proxy, whose upstream writes the second event only once
 *  the first has come through, so a proxy that held an answer until it ended would never answer
 *  this read. */
async function expectStreamed(name: DispatchProcess): Promise<void> {
  const response = await get("/events", { "X-Dispatch-E2E-Process": name });
  expect(response.headers.get("content-type")).toBe("text/event-stream");
  const reader = (response.body as ReadableStream<Uint8Array>).getReader();
  const decoder = new TextDecoder();
  const next = async () => decoder.decode((await reader.read()).value);
  expect(await next()).toBe(`data: opened on ${name}\n\n`);
  const upstream = name === "a" ? a : b;
  upstream.stream?.write("data: second\n\n");
  expect(await next()).toBe("data: second\n\n");
  upstream.stream?.end();
  expect((await reader.read()).done).toBe(true);
}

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
    a.stream = undefined;
    b.stream = undefined;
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
      { id: expect.any(String), method: "GET", path: "/who?n=1", upstream: "a" },
      { id: expect.any(String), method: "GET", path: "/who?n=1", upstream: "b" },
      { id: expect.any(String), method: "GET", path: "/who?n=1", upstream: "a" },
      { id: expect.any(String), method: "GET", path: "/who?n=1", upstream: "b" },
    ]);
    for (const seen of [...a.seen, ...b.seen]) {
      expect([seen.host, seen.origin]).toEqual([`127.0.0.1:${proxyPort}`, origin]);
    }
  });

  test("attributes each response to its answering upstream and one fresh request log entry", async () => {
    const ids: string[] = [];
    for (const upstream of ["a", "b", "a"] as const) {
      const response = await get("/who", { "X-Dispatch-E2E-Process": upstream });
      expect(await response.text()).toBe(upstream);
      const attribution = JSON.parse(response.headers.get(responseAttributionHeader) ?? "null");
      expect(attribution).toEqual({
        id: expect.any(String),
        origin: (upstream === "a" ? a : b).server.url.origin,
        process: upstream,
      });
      expect((await proxyRequests()).at(-1)).toEqual({
        id: attribution.id,
        method: "GET",
        path: "/who",
        upstream,
      });
      ids.push(attribution.id);
    }
    expect(new Set(ids).size).toBe(ids.length);
    expect((await get("/_proxy/requests")).headers.get(responseAttributionHeader)).toBeNull();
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

  test("a process-local room hook goes to both processes and answers A's, or a non-2xx of either", async () => {
    const hook = (headers: Record<string, string> = {}) =>
      Bun.fetch(`${origin}/api/v1/artifacts/document/_test/hold-persistence`, {
        body: "payload",
        headers,
        method: "POST",
      });
    const pinned = await hook({ "X-Dispatch-E2E-Process": "b" });
    expect([pinned.status, await pinned.text()]).toEqual([200, "hook on a"]);
    for (const upstream of [a, b]) {
      expect(upstream.seen.map((seen) => [seen.method, seen.path, seen.body])).toEqual([
        ["POST", "/api/v1/artifacts/document/_test/hold-persistence", "payload"],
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

  for (const path of [
    "/api/v1/live/_test/disconnect",
    "/api/v1/live/_test/rotate",
    "/api/v1/artifacts/_test/quiesce",
    "/api/v1/agents/session/stream/_test/publish?as=interrupt",
  ]) {
    test(`a server-fan-out hook enters A once without duplicating its key: ${path}`, async () => {
      b.hookStatus = 409;
      const response = await Bun.fetch(`${origin}${path}`, {
        method: "POST",
        body: "payload",
        headers: { "X-Dispatch-E2E-Process": "b", "Idempotency-Key": "one-logical-hook" },
      });
      expect([response.status, await response.text()]).toEqual([200, "hook on a"]);
      expect(a.seen.map((request) => [request.method, request.path, request.body])).toEqual([
        ["POST", path, "payload"],
      ]);
      expect(b.seen).toEqual([]);
      expect((await proxyRequests()).map((entry) => entry.upstream)).toEqual(["a"]);
      a.hookStatus = 503;
      const failed = await Bun.fetch(`${origin}${path}`, { method: "POST" });
      expect([failed.status, await failed.text()]).toEqual([503, "hook on a"]);
      expect(b.seen).toEqual([]);
      expect(await answeredBy("/who")).toBe("a");
    });
  }

  test("an interrupt fixture does not enter an older B when A is stopped", async () => {
    await Bun.fetch(`${origin}/_proxy/stopped/a`, { method: "POST" });
    const response = await Bun.fetch(
      `${origin}/api/v1/agents/session/stream/_test/publish?as=interrupt`,
      { method: "POST", body: '{"v":1,"outcome":"stopped","withdrawn":[]}' }
    );
    expect(response.status).toBe(503);
    expect(await response.json()).toMatchObject({ code: "TEST_HOOK_UNAVAILABLE" });
    expect(a.seen).toEqual([]);
    expect(b.seen).toEqual([]);
  });

  test("a /_proxy/ path is answered by the proxy and never forwarded", async () => {
    expect(await answeredBy("/who")).toBe("a");
    expect((await get("/_proxy/elsewhere")).status).toBe(404);
    expect((await get("/api/v1/_proxy/requests")).status).toBe(404);
    expect((await Bun.fetch(`${origin}/_proxy/requests`, { method: "DELETE" })).status).toBe(405);
    expect((await get("/_proxy/reset")).status).toBe(405);
    expect(await proxyRequests()).toEqual([
      { id: expect.any(String), method: "GET", path: "/who", upstream: "a" },
    ]);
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
    await expectStreamed("b");
    expect(a.seen).toEqual([]);
  });

  test(
    "an armed answer capture reads each answer whole, also one whose client left before it ended",
    async () => {
      expect((await post("/_proxy/answers/start")).status).toBe(204);
      // A client that leaves while the upstream still writes, as a browser leaves a page: the
      // request waits in the capture until the upstream has ended its answer.
      const leaving = new AbortController();
      const left = Bun.fetch(`${origin}/events`, {
        headers: { "X-Dispatch-E2E-Process": "b" },
        signal: leaving.signal,
      }).then(
        () => "answered",
        () => "left"
      );
      await eventually("b to open the event stream", () => b.stream !== undefined);
      expect(await proxyAnswers()).toEqual({
        answers: [],
        waiting: [{ id: expect.any(String), method: "GET", path: "/events", upstream: "b" }],
      });
      leaving.abort();
      expect(await left).toBe("left");
      b.stream?.write("data: second\n\n");
      b.stream?.end();
      await eventually(
        "the proxy to read the rest of the event stream its client left",
        async () => (await proxyAnswers()).waiting.length === 0
      );

      // A client that reads the headers alone, one that reads the body the upstream gzipped, a
      // redirect's body, and an answer with none.
      const pinned = { "Accept-Encoding": "gzip", "X-Dispatch-E2E-Process": "a" };
      await (await get("/compressed", pinned)).body?.cancel();
      expect(await (await get("/compressed", pinned)).json()).toEqual({
        comments: compressedComments,
        from: "a",
      });
      const moved = await Bun.fetch(`${origin}/moved`, { headers: pinned, redirect: "manual" });
      expect([moved.status, moved.headers.get("location"), await moved.text()]).toEqual([
        302,
        "/who",
        "moved to /who",
      ]);
      const empty = await get("/empty", pinned);
      expect(empty.status).toBe(204);

      const read = (upstream: DispatchProcess, path: string, status: number, text: string) => ({
        bytes: Buffer.byteLength(text),
        id: expect.any(String),
        method: "GET",
        path,
        status,
        text,
        upstream,
      });
      const comments = JSON.stringify({ comments: compressedComments, from: "a" });
      const captured = await proxyAnswers();
      expect(captured).toEqual({
        answers: [
          read("b", "/events", 200, "data: opened on b\n\ndata: second\n\n"),
          read("a", "/compressed", 200, comments),
          read("a", "/compressed", 200, comments),
          read("a", "/moved", 302, "moved to /who"),
          read("a", "/empty", 204, ""),
        ],
        waiting: [],
      });
      // A captured answer is attributed as a streamed one is: to its own request log entry.
      expect(JSON.parse(empty.headers.get(responseAttributionHeader) ?? "null")).toEqual({
        id: captured.answers.at(-1)?.id,
        origin: a.server.url.origin,
        process: "a",
      });
    },
    rowLimit("short", "short")
  );

  test(
    "an armed capture records an answer whose body broke off as unread, and answers 502",
    async () => {
      expect((await post("/_proxy/answers/start")).status).toBe(204);
      const answered = get("/events", { "X-Dispatch-E2E-Process": "a" });
      await eventually("a to open the event stream", () => a.stream !== undefined);
      expect((await proxyAnswers()).waiting).toEqual([
        { id: expect.any(String), method: "GET", path: "/events", upstream: "a" },
      ]);
      a.stream?.fail();
      const response = await answered;
      expect(response.status).toBe(502);
      expect(await response.json()).toMatchObject({ code: "E2E_ANSWER_UNREAD" });
      expect(await proxyAnswers()).toEqual({
        answers: [
          {
            id: expect.any(String),
            method: "GET",
            path: "/events",
            status: 200,
            unread: expect.any(String),
            upstream: "a",
          },
        ],
        waiting: [],
      });
    },
    rowLimit("short")
  );

  test("with no capture armed the proxy lists no answers, and streams each as it arrives", async () => {
    const unarmed = await get("/_proxy/answers");
    expect(unarmed.status).toBe(409);
    expect(await unarmed.json()).toMatchObject({
      error: expect.stringContaining("POST /_proxy/answers/start"),
    });
    expect((await get("/_proxy/answers/start")).status).toBe(405);

    expect((await post("/_proxy/answers/start")).status).toBe(204);
    expect(await answeredBy("/who")).toBe("a");
    expect((await proxyAnswers()).answers.map(({ path }) => path)).toEqual(["/who"]);
    expect((await post("/_proxy/answers/stop")).status).toBe(204);
    expect((await get("/_proxy/answers")).status).toBe(409);
    await expectStreamed("b");
    // Armed again, the capture holds nothing from before.
    expect((await post("/_proxy/answers/start")).status).toBe(204);
    expect(await proxyAnswers()).toEqual({ answers: [], waiting: [] });
  });

  test("/_proxy/reset disarms the answer capture", async () => {
    expect((await post("/_proxy/answers/start")).status).toBe(204);
    expect(await answeredBy("/who")).toBe("a");
    expect((await post("/_proxy/reset")).status).toBe(204);
    expect((await get("/_proxy/answers")).status).toBe(409);
    await expectStreamed("b");
  });

  test("a request pinned to a stopped process goes to the other, and the log names the other", async () => {
    expect((await Bun.fetch(`${origin}/_proxy/stopped/a`, { method: "POST" })).status).toBe(204);
    expect(await answeredBy("/who", { "X-Dispatch-E2E-Process": "a" })).toBe("b");
    expect(await answeredBy("/who", { Cookie: "dispatch-e2e-process=a" })).toBe("b");
    expect(await answeredBy("/assets/index-1.js", { Cookie: "dispatch-e2e-page=a" })).toBe("b");
    expect(await answeredBy("/api/v1/issues", { Cookie: "dispatch-e2e-api=a" })).toBe("b");
    expect(await answeredBy("/unpinned")).toBe("b");
    expect(a.seen).toEqual([]);
    expect(b.seen.map((seen) => seen.path)).toEqual([
      "/who",
      "/who",
      "/assets/index-1.js",
      "/api/v1/issues",
      "/unpinned",
    ]);
    expect(await proxyRequests()).toEqual([
      { id: expect.any(String), method: "GET", path: "/who", upstream: "b" },
      { id: expect.any(String), method: "GET", path: "/who", upstream: "b" },
      { id: expect.any(String), method: "GET", path: "/assets/index-1.js", upstream: "b" },
      { id: expect.any(String), method: "GET", path: "/api/v1/issues", upstream: "b" },
      { id: expect.any(String), method: "GET", path: "/unpinned", upstream: "b" },
    ]);
  });

  test("a websocket upgrade pinned to a stopped process opens on the other", async () => {
    expect((await Bun.fetch(`${origin}/_proxy/stopped/b`, { method: "POST" })).status).toBe(204);
    const pinned = openSocket({ Cookie: "dispatch-e2e-process=b" });
    expect(await pinned.received(1)).toEqual(["opened on a"]);
    const unpinned = openSocket({});
    expect(await unpinned.received(1)).toEqual(["opened on a"]);
    expect(b.seen).toEqual([]);
    expect((await proxySockets()).map((entry) => entry.upstream)).toEqual(["a", "a"]);
    pinned.socket.close();
    unpinned.socket.close();
    await Promise.all([pinned.closed, unpinned.closed]);
  });

  test("a /_test/ request while a process is stopped goes to the other alone and answers its status", async () => {
    expect((await Bun.fetch(`${origin}/_proxy/stopped/a`, { method: "POST" })).status).toBe(204);
    a.hookStatus = 500;
    b.hookStatus = 200;
    const ok = await Bun.fetch(`${origin}/api/v1/live/_test/disconnect`, { method: "POST" });
    expect([ok.status, await ok.text()]).toEqual([200, "hook on b"]);
    b.hookStatus = 503;
    const failed = await Bun.fetch(`${origin}/api/v1/live/_test/disconnect`, { method: "POST" });
    expect([failed.status, await failed.text()]).toEqual([503, "hook on b"]);
    expect(a.seen).toEqual([]);
    expect(await proxyRequests()).toEqual([
      {
        id: expect.any(String),
        method: "POST",
        path: "/api/v1/live/_test/disconnect",
        upstream: "b",
      },
      {
        id: expect.any(String),
        method: "POST",
        path: "/api/v1/live/_test/disconnect",
        upstream: "b",
      },
    ]);
  });

  test("a started process takes its pins and its turns again", async () => {
    expect((await Bun.fetch(`${origin}/_proxy/stopped/a`, { method: "POST" })).status).toBe(204);
    expect(await answeredBy("/who", { "X-Dispatch-E2E-Process": "a" })).toBe("b");
    expect(await answeredBy("/who")).toBe("b");

    expect((await Bun.fetch(`${origin}/_proxy/started/a`, { method: "POST" })).status).toBe(204);
    expect(await answeredBy("/who", { "X-Dispatch-E2E-Process": "a" })).toBe("a");
    expect(await answeredBy("/who", { "X-Dispatch-E2E-Process": "b" })).toBe("b");
    const turns = [await answeredBy("/who"), await answeredBy("/who")];
    expect(turns.sort()).toEqual(["a", "b"]);
  });

  test("a stop or start that names no process is refused 400, and changes nothing", async () => {
    expect((await Bun.fetch(`${origin}/_proxy/stopped/b`, { method: "POST" })).status).toBe(204);
    for (const path of [
      "/_proxy/stopped/c",
      "/_proxy/stopped/",
      "/_proxy/stopped",
      "/_proxy/stopped/A",
      "/_proxy/started/c",
      "/_proxy/started/",
      "/_proxy/started",
    ]) {
      const response = await Bun.fetch(`${origin}${path}`, { method: "POST" });
      expect(response.status, path).toBe(400);
      expect(await response.json()).toMatchObject({
        error: expect.stringContaining('the processes are "a" and "b"'),
      });
    }
    expect(await answeredBy("/who", { "X-Dispatch-E2E-Process": "b" })).toBe("a");
    expect(await answeredBy("/who", { "X-Dispatch-E2E-Process": "a" })).toBe("a");
  });

  test("/_proxy/reset leaves a stopped process stopped", async () => {
    expect((await Bun.fetch(`${origin}/_proxy/stopped/a`, { method: "POST" })).status).toBe(204);
    expect(await answeredBy("/who", { "X-Dispatch-E2E-Process": "a" })).toBe("b");
    expect((await Bun.fetch(`${origin}/_proxy/reset`, { method: "POST" })).status).toBe(204);
    expect(await proxyRequests()).toEqual([]);
    expect(await proxySockets()).toEqual([]);
    expect(await answeredBy("/who", { "X-Dispatch-E2E-Process": "a" })).toBe("b");
    expect(await answeredBy("/who")).toBe("b");
    expect(a.seen).toEqual([]);
  });

  test("body capture stays disarmed by default and relays byte-identical gzipped bytes when armed", async () => {
    const wire = async (path: string) => {
      const response = await Bun.fetch(`${origin}${path}`, {
        decompress: false,
        headers: { "Accept-Encoding": "gzip", "X-Dispatch-E2E-Process": "a" },
      });
      const bytes = new Uint8Array(await response.arrayBuffer());
      const attribution = JSON.parse(response.headers.get(responseAttributionHeader) ?? "null") as {
        id: string;
      };
      return {
        status: response.status,
        contentType: response.headers.get("content-type"),
        bytes,
        encoding: response.headers.get("content-encoding"),
        id: attribution.id,
        length: response.headers.get("content-length"),
      };
    };

    const disarmed = await wire("/api/v1/issues/CORE-1/comments");
    expect((await get(`/_proxy/bodies/${disarmed.id}`)).status).toBe(404);

    expect(
      (
        await Bun.fetch(`${origin}/_proxy/bodies/arm`, {
          body: JSON.stringify({ maxBytes: 1024 * 1024, pattern: COMMENT_READ.source }),
          headers: { "Content-Type": "application/json" },
          method: "POST",
        })
      ).status
    ).toBe(204);

    const armed = await wire("/api/v1/issues/CORE-1/comments");
    expect(armed.status).toBe(200);
    expect(armed.status).toBe(disarmed.status);
    expect(armed.contentType).toBe("application/json");
    expect(armed.contentType).toBe(disarmed.contentType);
    expect(armed.encoding).toBe("gzip");
    expect(armed.encoding).toBe(disarmed.encoding);
    expect(armed.length).toBe(disarmed.length);
    expect(Buffer.compare(Buffer.from(armed.bytes), Buffer.from(disarmed.bytes))).toBe(0);

    const decoded = (await readProxyBody(origin, armed.id)) as { id: string }[];
    expect(decoded.map(({ id }) => id)).toEqual(compressedComments.map((_, index) => `c-${index}`));
    expect((await get(`/_proxy/bodies/${armed.id}`)).status).toBe(404);

    const unmatched = await get("/who");
    await unmatched.text();
    const unmatchedId = (
      JSON.parse(unmatched.headers.get(responseAttributionHeader) ?? "null") as { id: string }
    ).id;
    expect((await get(`/_proxy/bodies/${unmatchedId}`)).status).toBe(404);

    expect((await Bun.fetch(`${origin}/_proxy/bodies/disarm`, { method: "POST" })).status).toBe(
      204
    );
    const afterDisarm = await wire("/api/v1/issues/CORE-1/comments");
    expect((await get(`/_proxy/bodies/${afterDisarm.id}`)).status).toBe(404);
  });

  test("an over-bound or cancelled armed body still reaches the browser whole but fails proxy fetch", async () => {
    expect(
      (
        await Bun.fetch(`${origin}/_proxy/bodies/arm`, {
          body: JSON.stringify({ maxBytes: 64, pattern: COMMENT_READ.source }),
          headers: { "Content-Type": "application/json" },
          method: "POST",
        })
      ).status
    ).toBe(204);
    const response = await Bun.fetch(`${origin}/api/v1/issues/CORE-1/comments`, {
      headers: { "Accept-Encoding": "gzip", "X-Dispatch-E2E-Process": "a" },
    });
    const comments = (await response.json()) as { id: string }[];
    expect(comments).toHaveLength(compressedComments.length);
    const id = (
      JSON.parse(response.headers.get(responseAttributionHeader) ?? "null") as { id: string }
    ).id;
    await expect(readProxyBody(origin, id)).rejects.toThrow(/exceeded 64/);
    expect((await get(`/_proxy/bodies/${id}`)).status).toBe(404);

    expect(
      (
        await Bun.fetch(`${origin}/_proxy/bodies/arm`, {
          body: JSON.stringify({ maxBytes: 1024 * 1024, pattern: "^/events$" }),
          headers: { "Content-Type": "application/json" },
          method: "POST",
        })
      ).status
    ).toBe(204);
    const events = await Bun.fetch(`${origin}/events`, {
      headers: { "X-Dispatch-E2E-Process": "a" },
    });
    const reader = events.body?.getReader();
    await reader?.read();
    await reader?.cancel();
    const eventsId = (
      JSON.parse(events.headers.get(responseAttributionHeader) ?? "null") as { id: string }
    ).id;
    const unavailable = await get(`/_proxy/bodies/${eventsId}`);
    expect(unavailable.status).toBe(409);
    expect(await unavailable.json()).toMatchObject({
      code: "BODY_UNAVAILABLE",
      error: expect.stringMatching(
        /did not reach the end|upstream body failed:.*connection.*closed/i
      ),
    });
    await expect(readProxyBody(origin, eventsId)).rejects.toThrow(/no retained body/);
  });

  test("an armed answer capture and an armed body retention each keep one answer their own way, and a reset clears both", async () => {
    expect(
      (
        await Bun.fetch(`${origin}/_proxy/bodies/arm`, {
          body: JSON.stringify({ maxBytes: 1024 * 1024, pattern: COMMENT_READ.source }),
          headers: { "Content-Type": "application/json" },
          method: "POST",
        })
      ).status
    ).toBe(204);
    expect((await post("/_proxy/answers/start")).status).toBe(204);
    const path = "/api/v1/issues/CORE-1/comments";
    const pinned = { "Accept-Encoding": "gzip", "X-Dispatch-E2E-Process": "a" };
    const idOf = (response: Response) =>
      (JSON.parse(response.headers.get(responseAttributionHeader) ?? "null") as { id: string }).id;
    const comments = compressedComments.map((entry, index) => ({ ...entry, id: `c-${index}` }));

    // The client is answered the upstream's gzipped bytes, the capture records them decoded, and
    // the retention keeps them as sent.
    const response = await Bun.fetch(`${origin}${path}`, { decompress: false, headers: pinned });
    expect(response.headers.get("content-encoding")).toBe("gzip");
    const wire = Buffer.from(await response.arrayBuffer());
    expect(JSON.parse(gunzipSync(wire).toString("utf8"))).toEqual(comments);
    const text = JSON.stringify(comments);
    expect(await proxyAnswers()).toEqual({
      answers: [
        {
          bytes: Buffer.byteLength(text),
          id: idOf(response),
          method: "GET",
          path,
          status: 200,
          text,
          upstream: "a",
        },
      ],
      waiting: [],
    });
    expect(await readProxyBody(origin, idOf(response))).toEqual(comments);

    const kept = await get(path, pinned);
    await kept.arrayBuffer();
    expect((await post("/_proxy/reset")).status).toBe(204);
    expect((await get("/_proxy/answers")).status).toBe(409);
    expect((await get(`/_proxy/bodies/${idOf(kept)}`)).status).toBe(404);
  });
});

describe("DISPATCH_E2E_PROCESSES", () => {
  const run = (argv: string[], env: Record<string, string>) =>
    runBounded({
      argv,
      bound: "short",
      env: {
        PATH: `${realPython}${delimiter}${process.env.PATH ?? ""}`,
        HOME: childHome,
        TMPDIR: tmpdir(),
        ...env,
      },
      from: import.meta.url,
    });
  // A process of its own per import: the refusal is the module's evaluation, which runs once.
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
    "run-server.sh refuses it too, and two processes without one cookie key",
    async () => {
      const database = { DATABASE_URL: "postgres://postgres@127.0.0.1:1/never-opened" };
      const unknown = await run(["bash", runServer], { ...database, DISPATCH_E2E_PROCESSES: "3" });
      expect(unknown.code).toBe(1);
      expect(unknown.stderr).toContain("DISPATCH_E2E_PROCESSES must be 1, 2 or unset, not '3'");
      const keyless = await run(["bash", runServer], { ...database, DISPATCH_E2E_PROCESSES: "2" });
      expect(keyless.code).not.toBe(0);
      expect(keyless.stderr).toContain(
        "DISPATCH_E2E_DEV_SIGNIN_SHARED_KEY must give both processes"
      );
    },
    rowLimit("short", "short")
  );

  test(
    "run-server.sh runs DISPATCH_E2E_SERVER_BIN, when set, as it runs the one it builds",
    async () => {
      const directory = mkdtempSync(join(tmpdir(), "run-server-binary-"));
      try {
        const binary = join(directory, "envoy-dispatch");
        // The binary reports the directory it runs in, the settings run-server.sh sweeps the
        // environment down to, and how it was told to listen: the socket it inherited, or the
        // port it was handed.
        writeFileSync(
          binary,
          [
            "#!/usr/bin/env bash",
            'fd="$DISPATCH_LISTEN_FD"',
            "socket=none",
            'if [ -n "$fd" ] && [ -S "/dev/fd/$fd" ]; then',
            "  socket=listening",
            "fi",
            '[ -n "$fd" ] || fd=none',
            'echo "given binary in $PWD with DISPATCH_TEST_HOOKS=$DISPATCH_TEST_HOOKS' +
              " DISPATCH_WEB_DIST=$DISPATCH_WEB_DIST DISPATCH_LISTEN_FD=$fd socket=$socket" +
              ' DISPATCH_PORT=$DISPATCH_PORT DISPATCH_SERVER_URL=$DISPATCH_SERVER_URL"',
            "",
          ].join("\n"),
          { mode: 0o755 }
        );
        // run-server.sh reads the fakes' ports, and binds the port it is given.
        const environment = {
          DATABASE_URL: "postgres://postgres@127.0.0.1:1/never-opened",
          DISPATCH_E2E_PORT: "8777",
          DISPATCH_E2E_SERVER_BIN: binary,
          DISPATCH_E2E_SERVER_WEB_DIST: "/given/web",
          DISPATCH_E2E_WEB_DIST: "/tree/web",
          FAKE_BROKER_PORT: "9024",
          FAKE_ENVOY_PORT: "9021",
          FAKE_GITHUB_PORT: "9022",
        };
        const { code, stdout } = await run(["bash", runServer], environment);
        expect(code).toBe(0);
        expect(stdout).toBe(
          `given binary in ${envoyDirectory} with DISPATCH_TEST_HOOKS=1 DISPATCH_WEB_DIST=/given/web ` +
            "DISPATCH_LISTEN_FD=none socket=none DISPATCH_PORT=8777 " +
            "DISPATCH_SERVER_URL=http://127.0.0.1:8777\n"
        );

        // The dist the harness names this server comes first, then this tree's, which a Bazel
        // browser target names in DISPATCH_E2E_WEB_DIST, then the web/dist a local run builds.
        const { DISPATCH_E2E_SERVER_WEB_DIST: _given, ...unnamed } = environment;
        const tree = await run(["bash", runServer], unnamed);
        expect(tree.code, tree.stderr).toBe(0);
        expect(tree.stdout).toContain(" DISPATCH_WEB_DIST=/tree/web ");
        const { DISPATCH_E2E_WEB_DIST: _tree, ...local } = unnamed;
        const built = await run(["bash", runServer], local);
        expect(built.code, built.stderr).toBe(0);
        expect(built.stdout).toContain(" DISPATCH_WEB_DIST=../dispatch/web/dist ");

        const missing = await run(["bash", runServer], {
          ...environment,
          DISPATCH_E2E_SERVER_BIN: join(directory, "absent"),
        });
        expect(missing.code).not.toBe(0);
        expect(missing.stderr).toContain(
          `DISPATCH_E2E_SERVER_BIN=${join(directory, "absent")} is not an executable file`
        );

        // With no port of its own the given binary serves on the socket held for it, as a build
        // from this tree does: held-port.py hands it the listening socket as DISPATCH_LISTEN_FD
        // and names its port. A previous release adopts it (legion-envoy-v20.1.0 and later), so a
        // two-build run holds B's port like A's and sets none.
        const { DISPATCH_E2E_PORT: _, ...portless } = environment;
        if (python3 === null)
          throw new Error("this host has no python3 on PATH that is no mise shim");
        const held = await run(["bash", runServer], portless);
        expect(held.code, held.stderr).toBe(0);
        const port = /DISPATCH_PORT=([1-9][0-9]*) /.exec(held.stdout)?.[1];
        expect(port).toBeDefined();
        expect(held.stdout).toBe(
          `given binary in ${envoyDirectory} with DISPATCH_TEST_HOOKS=1 DISPATCH_WEB_DIST=/given/web ` +
            `DISPATCH_LISTEN_FD=3 socket=listening DISPATCH_PORT=${port} ` +
            `DISPATCH_SERVER_URL=http://127.0.0.1:${port}\n`
        );
      } finally {
        rmSync(directory, { force: true, recursive: true });
      }
    },
    rowLimit("short", "short", "short", "short", "short")
  );

  test(
    "webDistOf names DISPATCH_E2E_WEB_DIST as A's dist, and B's where nothing names B's own",
    async () => {
      // A child per environment, which imports the module itself: `binaryB` is read at its load.
      const dists = async (env: Record<string, string>) => {
        const { code, stderr, stdout } = await run(
          [
            "bun",
            "-e",
            `const { webDistOf } = await import(${JSON.stringify(harnessProcessesModule)});` +
              'console.log(JSON.stringify({ a: webDistOf("a"), b: webDistOf("b") }));',
          ],
          { BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0", ...env }
        );
        expect(code, stderr).toBe(0);
        return JSON.parse(stdout) as { a: string; b: string };
      };
      const local = fileURLToPath(new URL("../../web/dist", import.meta.url));
      expect(await dists({})).toEqual({ a: local, b: local });
      expect(await dists({ DISPATCH_E2E_WEB_DIST: "" })).toEqual({ a: local, b: local });
      expect(await dists({ DISPATCH_E2E_WEB_DIST: "/bazel/web_dist" })).toEqual({
        a: "/bazel/web_dist",
        b: "/bazel/web_dist",
      });
      // A relative path is read from packages/envoy, where the server runs.
      const fromEnvoy = fileURLToPath(new URL("../../../out/web", import.meta.url));
      expect(await dists({ DISPATCH_E2E_WEB_DIST: "../out/web" })).toEqual({
        a: fromEnvoy,
        b: fromEnvoy,
      });
      expect(
        await dists({ DISPATCH_E2E_WEB_DIST: "/bazel/web_dist", DISPATCH_E2E_WEB_DIST_B: "/b/web" })
      ).toEqual({ a: "/bazel/web_dist", b: "/b/web" });
    },
    rowLimit("short", "short", "short", "short", "short")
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
