import { afterAll, afterEach, beforeAll, beforeEach, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { request as httpRequest } from "node:http";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import type { Server, Subprocess } from "bun";

import { rowLimit, runBounded } from "./bounded-subprocess";

// e2e/main-bundle.ts serves the dashboard built at the merge base beside the row's own Dispatch
// server, so a row of `*.main-bundle.e2e.ts` reads one surface on both dashboards against one
// server. What it answers is this file's subject: the bundle's files as the Go router answers its
// own, and every path the server answers relayed to that server with the server's `Host` and, for
// the page's own `Origin`, the server's origin. A stand-in upstream of this file's own records what
// the server would have seen. The program runs as a row runs it, a `bun` process of its own, and
// each row starts one and stops it after, since Bun's runner ends a process a slow row left
// running (e2e/__tests__/plain-http-proxy.test.ts says why).

const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));
const bundleModule = fileURLToPath(new URL("../main-bundle.ts", import.meta.url));

/** One request the stand-in upstream saw. */
interface Seen {
  readonly method: string;
  readonly path: string;
  readonly host: string | null;
  readonly origin: string | null;
  readonly body: string;
}

const seen: Seen[] = [];
let upstream: Server<undefined>;
let scratch: string;
let dist: string;
let bundle: Subprocess<"ignore", "pipe", "inherit"> | undefined;
let bundleOrigin = "";

const INDEX = "<!doctype html><title>the merge base's dashboard</title>\n";
const ASSET = 'console.log("the merge base\'s entry chunk");\n';

beforeAll(() => {
  scratch = mkdtempSync(join(tmpdir(), "main-bundle-"));
  dist = join(scratch, "dist");
  mkdirSync(join(dist, "assets"), { recursive: true });
  writeFileSync(join(dist, "index.html"), INDEX);
  writeFileSync(join(dist, "assets", "index-0a1b2c.js"), ASSET);
  writeFileSync(join(dist, "favicon.svg"), "<svg/>");
  // A file beside the bundle, which no path the program answers may reach.
  writeFileSync(join(scratch, "outside.txt"), "outside the bundle\n");
  upstream = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request, server) {
      const url = new URL(request.url);
      if (url.pathname === "/ws/live" && server.upgrade(request)) return undefined;
      seen.push({
        body: await request.text(),
        host: request.headers.get("host"),
        method: request.method,
        origin: request.headers.get("origin"),
        path: `${url.pathname}${url.search}`,
      });
      return Response.json({ answered: url.pathname }, { status: 201 });
    },
    websocket: {
      message(ws, message) {
        ws.send(`the server heard ${String(message)}`);
      },
    },
  });
});

afterAll(() => {
  upstream.stop(true);
  rmSync(scratch, { force: true, recursive: true });
});

beforeEach(async () => {
  seen.length = 0;
  const started = Bun.spawn(["bun", bundleModule], {
    cwd: dispatchPackage,
    env: {
      DISPATCH_E2E_MAIN_TARGET: upstream.url.origin,
      DISPATCH_E2E_MAIN_WEB_DIST: dist,
      HOME: process.env.HOME ?? "",
      PATH: process.env.PATH ?? "",
    },
    stderr: "inherit",
    stdout: "pipe",
  });
  bundle = started;
  // The program prints one line once it listens, naming the origin it bound.
  const listens = /^main bundle on (http:\/\/127\.0\.0\.1:\d+) for (\S+) over (.+)$/mu;
  const decoder = new TextDecoder();
  const reader = started.stdout.getReader();
  let logged = "";
  let listening: RegExpExecArray | null = null;
  while (listening === null) {
    const { done, value } = await reader.read();
    if (done) throw new Error(`the main bundle exited before it listened: ${logged}`);
    logged += decoder.decode(value);
    listening = listens.exec(logged);
  }
  reader.releaseLock();
  expect(listening[2]).toBe(upstream.url.origin);
  expect(listening[3]).toBe(dist);
  bundleOrigin = listening[1] as string;
});

afterEach(async () => {
  bundle?.kill();
  await bundle?.exited;
  bundle = undefined;
});

/** What the program answered `path`: its status, its two headers a page's load reads, and its
 *  body. */
async function served(path: string): Promise<{
  status: number;
  type: string | null;
  cache: string | null;
  body: string;
}> {
  const response = await fetch(`${bundleOrigin}${path}`, { redirect: "manual" });
  return {
    body: await response.text(),
    cache: response.headers.get("cache-control"),
    status: response.status,
    type: response.headers.get("content-type"),
  };
}

test("answers a file of the bundle as it is, each route of the app with its document, and a missing asset with a 404", async () => {
  const documentAnswer = {
    body: INDEX,
    cache: "no-cache",
    status: 200,
    type: "text/html; charset=utf-8",
  };
  expect(await served("/")).toEqual(documentAnswer);
  expect(await served("/assets/index-0a1b2c.js")).toEqual({
    body: ASSET,
    cache: "public, max-age=31536000, immutable",
    status: 200,
    type: "text/javascript; charset=utf-8",
  });
  expect((await served("/favicon.svg")).type).toBe("image/svg+xml");
  // An issue's key and a person's login may hold a dot, and still name a route of the app.
  for (const route of ["/issues/CORE-1", "/issues/CORE-1/conversation", "/people/alice.smith"]) {
    expect(await served(route), route).toEqual(documentAnswer);
  }
  expect(await served("/projects/CORE/documents/notes"), "a route of no dot").toEqual(
    documentAnswer
  );
  // A hashed asset gone from the bundle, and a file name the bundle holds no file for, are 404s:
  // the document in their place would run as the asset the page asked for.
  for (const missing of ["/assets/index-ffffff.js", "/assets/gone", "/missing.png"]) {
    const answer = await served(missing);
    expect({ status: answer.status, type: answer.type }, missing).toEqual({
      status: 404,
      type: "text/plain; charset=utf-8",
    });
  }
  // No path the bundle serves leaves it: a climb out of it is read inside it.
  const climbed = Promise.withResolvers<number>();
  httpRequest(
    { host: "127.0.0.1", path: "/../outside.txt", port: Number(new URL(bundleOrigin).port) },
    (response) => {
      response.resume();
      climbed.resolve(response.statusCode ?? 0);
    }
  )
    .on("error", climbed.reject)
    .end();
  expect(await climbed.promise).toBe(404);
  expect(seen, "a path of the bundle reached the server").toEqual([]);
});

test("relays every path under the server's roots to the server, with its Host and the page's Origin made the server's", async () => {
  const target = new URL(upstream.url.origin);
  const read = await fetch(`${bundleOrigin}/api/v1/references?to=dispatch%3A%2F%2FCORE-1`, {
    headers: { Origin: bundleOrigin },
  });
  expect(read.status).toBe(201);
  expect(await read.json()).toEqual({ answered: "/api/v1/references" });
  const write = await fetch(`${bundleOrigin}/api/v1/issues/CORE-1/comments`, {
    body: JSON.stringify({ body: "a written comment" }),
    headers: { "Content-Type": "application/json", Origin: bundleOrigin },
    method: "POST",
  });
  expect(write.status).toBe(201);
  // Another page's Origin is the server's to refuse, so it reaches the server as it is.
  await fetch(`${bundleOrigin}/auth/whoami`, { headers: { Origin: "https://elsewhere.example" } });
  for (const path of ["/v1/agents", "/healthz"]) await fetch(`${bundleOrigin}${path}`);
  expect(seen).toEqual([
    {
      body: "",
      host: target.host,
      method: "GET",
      origin: target.origin,
      path: "/api/v1/references?to=dispatch%3A%2F%2FCORE-1",
    },
    {
      body: JSON.stringify({ body: "a written comment" }),
      host: target.host,
      method: "POST",
      origin: target.origin,
      path: "/api/v1/issues/CORE-1/comments",
    },
    {
      body: "",
      host: target.host,
      method: "GET",
      origin: "https://elsewhere.example",
      path: "/auth/whoami",
    },
    { body: "", host: target.host, method: "GET", origin: null, path: "/v1/agents" },
    { body: "", host: target.host, method: "GET", origin: null, path: "/healthz" },
  ]);
});

test("relays the live socket to the server and its answers back", async () => {
  const socket = new WebSocket(`${bundleOrigin.replace("http:", "ws:")}/ws/live`);
  const answered = Promise.withResolvers<string>();
  socket.addEventListener("open", () => socket.send("a frame"));
  socket.addEventListener("message", (event) => answered.resolve(String(event.data)));
  socket.addEventListener("error", () => answered.reject(new Error("the live socket failed")));
  try {
    expect(await answered.promise).toBe("the server heard a frame");
  } finally {
    socket.close();
  }
});

test(
  "refuses a bundle that holds no index.html before it listens",
  async () => {
    const empty = join(scratch, "no-build");
    mkdirSync(empty, { recursive: true });
    const run = await runBounded({
      argv: ["bun", bundleModule],
      bound: "short",
      cwd: dispatchPackage,
      env: {
        DISPATCH_E2E_MAIN_TARGET: upstream.url.origin,
        DISPATCH_E2E_MAIN_WEB_DIST: empty,
        HOME: process.env.HOME ?? "",
        PATH: process.env.PATH ?? "",
      },
      from: import.meta.url,
    });
    expect(run.code).not.toBe(0);
    expect(run.stderr).toContain(
      `DISPATCH_E2E_MAIN_WEB_DIST names ${empty}, which holds no index.html`
    );
    expect(run.stdout).not.toContain("main bundle on");
  },
  rowLimit("short")
);
