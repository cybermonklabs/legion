import { expect, spyOn, test } from "bun:test";
import { mkdirSync, readdirSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { z } from "zod";
import { createHandler, defineRoute, routeRunner } from "./http";
import { mainProcessRoutes, start } from "./index";
import { openModel } from "./model";
import { startReadPool } from "./read-pool";
import { type FixtureConfig, fixtureReader, fixtureRoutes } from "./read-pool.fixture";
import { createReader } from "./sources/store";
import type { Sources } from "./sources/types";
import { loadSurfaceModules, type SurfaceModule } from "./surface-modules";
import { registerSurfaces } from "./surface-registry";
import * as timeline from "./surfaces/timeline";

const temp = temporaryDirectories("activity-read-pool");
const headers = { "Tailscale-User-Login": "operator@example.com" };
const empty: Sources = {
  async *issues() {},
  async *memberships() {},
  async *activity() {},
  async *intervals() {},
  async *markers() {},
  async coverage() {
    return [];
  },
  async transcript() {
    return [];
  },
};

async function serveFixture(mode: "pool" | "inline", config: FixtureConfig) {
  const server = Bun.spawn({
    cmd: [
      process.execPath,
      join(import.meta.dir, "read-pool.fixture.ts"),
      mode,
      JSON.stringify(config),
    ],
    stdout: "pipe",
    stderr: "inherit",
  });
  const lines = server.stdout.getReader();
  const decoder = new TextDecoder();
  let printed = "";
  while (!printed.includes("\n")) {
    const chunk = await lines.read();
    if (chunk.done) throw new Error("The fixture server stopped before it listened.");
    printed += decoder.decode(chunk.value, { stream: true });
  }
  lines.releaseLock();
  return {
    url: new URL(printed.trim()),
    pid: server.pid,
    async stop() {
      server.kill("SIGKILL");
      await server.exited;
    },
  };
}

async function timed(url: URL) {
  const begun = performance.now();
  const response = await fetch(url, { headers });
  const body = await response.json();
  return { ms: performance.now() - begun, status: response.status, body };
}

async function probeStall(mode: "pool" | "inline") {
  const directory = temp();
  const server = await serveFixture(mode, { directory });
  try {
    const slow = fetch(new URL("/api/fixture/slow", server.url), { headers });
    await until("the slow read to start", () =>
      readdirSync(directory).some((name) => name.startsWith("slow-"))
    );
    const fast = await timed(new URL("/api/fixture/fast", server.url));
    const preview = await timed(new URL("/api/preview", server.url));
    const finished = await slow;
    return { fast, preview, slow: { status: finished.status, body: await finished.json() } };
  } finally {
    await server.stop();
  }
}

test("a read that blocks its worker for two seconds leaves data reads and the preview answering", async () => {
  const { fast, preview, slow } = await probeStall("pool");
  expect(fast.status).toBe(200);
  expect(fast.ms).toBeLessThan(300);
  expect(preview.status).toBe(200);
  expect(preview.ms).toBeLessThan(300);
  expect(slow.status).toBe(200);
  expect(fast.body.pid).not.toBe(slow.body.pid);
}, 20_000);

test("the stall probe measures the wait when the slow read runs on the server's event loop", async () => {
  const { fast, slow } = await probeStall("inline");
  expect(fast.status).toBe(200);
  expect(fast.ms).toBeGreaterThan(1_000);
  expect(fast.body.pid).toBe(slow.body.pid);
}, 20_000);

test("a route that keeps state runs in the service's main process, so every request reaches that state", async () => {
  const server = await serveFixture("pool", { directory: temp() });
  try {
    const calls = [];
    for (let call = 0; call < 4; call++)
      calls.push((await timed(new URL("/api/fixture/main", server.url))).body);
    expect(calls).toEqual([1, 2, 3, 4].map((count) => ({ pid: server.pid, calls: count })));
    const worker = await timed(new URL("/api/fixture/fast", server.url));
    expect(worker.body.pid).not.toBe(server.pid);
    const openApi = await timed(new URL("/api/openapi.json", server.url));
    expect(Object.keys(openApi.body.paths)).toContain("/api/fixture/main");
  } finally {
    await server.stop();
  }
}, 20_000);

test("a main-process route gets no read model, sources or store, and the workers keep the rest", async () => {
  const used: string[] = [];
  const probe = {
    routes: ({ model, sources, store }: Parameters<SurfaceModule["routes"]>[0]) => [
      defineRoute({
        path: "/api/probe/model",
        process: "main",
        schema: z.string(),
        handle: () => model.current()?.id ?? "none",
      }),
      defineRoute({
        path: "/api/probe/store",
        process: "main",
        schema: z.string(),
        handle: async () => {
          await sources.coverage(
            { from: 0, to: 1, observedAt: 1, previous: null },
            new AbortController().signal
          );
          return "read";
        },
      }),
      defineRoute({
        path: "/api/probe/state",
        process: "main",
        schema: z.int(),
        handle: () => used.push("state"),
      }),
      defineRoute({ path: "/api/probe/worker", schema: z.string(), handle: () => typeof store }),
    ],
  };
  const main = mainProcessRoutes([probe, timeline]);
  expect(main.operations.map(({ path }) => path)).toEqual([
    "/api/probe/model",
    "/api/probe/store",
    "/api/probe/state",
  ]);
  const handle = createHandler([main]);
  const get = (path: string) => handle(new Request(`http://localhost${path}`, { headers }));
  const errors = spyOn(console, "error").mockImplementation(() => undefined);
  try {
    expect((await get("/api/probe/model")).status).toBe(500);
    expect((await get("/api/probe/store")).status).toBe(500);
    expect(errors).toHaveBeenCalledTimes(2);
  } finally {
    errors.mockRestore();
  }
  expect(await (await get("/api/probe/state")).json()).toBe(1);
}, 20_000);

async function recordedPool(size: number, config: FixtureConfig) {
  const spawn = fixtureReader(config);
  const spawned: Bun.Subprocess[] = [];
  const pool = await startReadPool({
    size,
    spawn(receive) {
      const reader = spawn(receive);
      spawned.push(reader);
      return reader;
    },
  });
  return { pool, spawned };
}

test("a read past its deadline gets 504, its worker process is killed, and a warm worker answers the next read", async () => {
  const directory = temp();
  const { pool, spawned } = await recordedPool(1, { directory, startupMs: 1_000 });
  try {
    const handle = createHandler(pool, { deadlineMs: 1_000 });
    const warm = spawned.map(({ pid }) => pid);
    expect(warm).toHaveLength(2);
    const stuck = await handle(new Request("http://localhost/api/fixture/stuck", { headers }));
    expect(stuck.status).toBe(504);
    expect(await stuck.json()).toEqual({
      error: { code: "deadline", message: "The activity request took too long." },
    });
    const marker = readdirSync(directory).find((name) => name.startsWith("stuck-")) ?? "";
    const killed = spawned.find(({ pid }) => `stuck-${pid}` === marker);
    if (!killed) throw new Error("No worker ran the stuck read.");
    await settled("the stuck worker to exit", killed.exited);
    expect(killed.signalCode).toBe("SIGKILL");

    const begun = performance.now();
    const next = await handle(new Request("http://localhost/api/fixture/fast", { headers }));
    expect(performance.now() - begun).toBeLessThan(300);
    expect(next.status).toBe(200);
    const { pid } = await next.json();
    expect(warm.filter((warmPid) => warmPid !== killed.pid)).toEqual([pid]);
    expect(spawned).toHaveLength(3);
  } finally {
    await pool.close();
  }
  expect(spawned.every(({ killed }) => killed)).toBe(true);
}, 20_000);

test("a read waits in the queue while every worker is busy, and the wait counts against its deadline", async () => {
  const directory = temp();
  const { pool, spawned } = await recordedPool(1, { directory });
  const started = (route: string) =>
    readdirSync(directory).filter((name) => name.startsWith(`${route}-`));
  try {
    const patient = createHandler(pool, { deadlineMs: 10_000 });
    const slow = patient(new Request("http://localhost/api/fixture/slow", { headers }));
    await until("the slow read to start", () => started("slow").length === 1);
    const begun = performance.now();
    const fast = await patient(new Request("http://localhost/api/fixture/fast", { headers }));
    const fastMs = performance.now() - begun;
    expect((await slow).status).toBe(200);
    expect(fast.status).toBe(200);
    expect(fastMs).toBeGreaterThan(1_000);

    const stuck = (deadlineMs: number) =>
      createHandler(pool, { deadlineMs })(
        new Request("http://localhost/api/fixture/stuck", { headers })
      );
    const first = stuck(1_000);
    await until("the first stuck read to start", () => started("stuck").length === 1);
    const [firstMarker] = started("stuck");
    const queuedAt = performance.now();
    const second = await stuck(1_600);
    expect(performance.now() - queuedAt).toBeLessThan(2_000);
    expect((await first).status).toBe(504);
    expect(second.status).toBe(504);
    await until("the queued stuck read to start", () => started("stuck").length === 2);
    const queuedReader = spawned.find(
      ({ pid }) => started("stuck").includes(`stuck-${pid}`) && `stuck-${pid}` !== firstMarker
    );
    if (!queuedReader) throw new Error("No second worker ran the queued read.");
    await settled("the queued read's worker to exit", queuedReader.exited);
    expect(queuedReader.signalCode).toBe("SIGKILL");
    // Counted from dispatch, the kill would come about 2,700 ms after the read arrived.
    expect(performance.now() - queuedAt).toBeLessThan(2_200);
  } finally {
    await pool.close();
  }
}, 20_000);

test("a worker receives the request body and headers and returns the response the in-process route gives", async () => {
  const config = { directory: temp() };
  const pool = await startReadPool({ size: 1, spawn: fixtureReader(config) });
  try {
    const requests = () => [
      new Request("http://localhost/api/fixture/echo", {
        method: "POST",
        headers: { ...headers, "Content-Type": "application/json", "X-Fixture": "kept" },
        body: JSON.stringify({ changeAt: "2026-01-01T00:00:00.000Z" }),
      }),
      new Request("http://localhost/api/fixture/fast?unknown=1", { headers }),
      new Request("http://localhost/api/openapi.json", { headers }),
    ];
    const viaPool = createHandler([
      routeRunner(fixtureRoutes(config).filter((route) => route.process === "main")),
      pool,
    ]);
    const inProcess = createHandler(fixtureRoutes(config));
    const expected = requests();
    for (const [index, request] of requests().entries()) {
      const [actual, wanted] = [
        await viaPool(request),
        await inProcess(expected[index] as Request),
      ];
      expect(actual.status).toBe(wanted.status);
      expect([...actual.headers]).toEqual([...wanted.headers]);
      expect(await actual.text()).toBe(await wanted.text());
    }
    const echoed = await viaPool(requests()[0] as Request);
    expect(await echoed.json()).toEqual({
      body: { changeAt: "2026-01-01T00:00:00.000Z" },
      header: "kept",
    });
  } finally {
    await pool.close();
  }
}, 20_000);

test("every worker reads a generation the writer publishes after the worker loaded the saved one", async () => {
  const directory = temp();
  const database = join(directory, "model.sqlite");
  const writer = openModel(database);
  const signal = new AbortController().signal;
  const first = await writer.refresh(empty, { from: 1, to: 2, observedAt: 3 }, signal);
  const pool = await startReadPool({ size: 2, spawn: fixtureReader({ directory, database }) });
  const handle = createHandler(pool);
  const round = async (name: string) => {
    mkdirSync(join(directory, name));
    const responses = await Promise.all(
      [0, 1].map(() =>
        handle(new Request(`http://localhost/api/fixture/generation?round=${name}`, { headers }))
      )
    );
    return Promise.all(responses.map((response) => response.json()));
  };
  try {
    const before = await round("before");
    expect(new Set(before.map(({ pid }) => pid)).size).toBe(2);
    expect(before.map(({ generation }) => generation)).toEqual([first.id, first.id]);
    const second = await writer.refresh(empty, { from: 2, to: 3, observedAt: 4 }, signal);
    const after = await round("after");
    expect(new Set(after.map(({ pid }) => pid))).toEqual(new Set(before.map(({ pid }) => pid)));
    expect(after.map(({ generation }) => generation)).toEqual([second.id, second.id]);
  } finally {
    await pool.close();
    writer.close();
  }
}, 20_000);

test("the service answers surface reads from read worker processes it starts from its own entry file", async () => {
  const directory = temp();
  const web = join(directory, "web");
  await Bun.write(join(web, "index.html"), "<!doctype html>");
  const store = Bun.serve({ hostname: "127.0.0.1", port: 0, fetch: () => new Response("") });
  const database = join(directory, "data", "model.sqlite");
  mkdirSync(join(directory, "data"), { mode: 0o700 });
  const writer = registerSurfaces(
    await loadSurfaceModules(),
    createReader({ ACTIVITY_TRANSCRIPT_STORE_URL: store.url.href })
  ).openWriter(database);
  const to = Date.now();
  const saved = await writer.refresh(
    empty,
    { from: to - 3_600_000, to },
    new AbortController().signal
  );
  writer.close();
  const service = await start({
    ACTIVITY_WEB_DIST: web,
    ACTIVITY_DB_PATH: database,
    ACTIVITY_PORT: "0",
    ACTIVITY_TRANSCRIPT_STORE_URL: store.url.href,
    ACTIVITY_REFRESH_SECONDS: "3600",
    ACTIVITY_READ_WORKERS: "1",
  });
  try {
    const summary = await fetch(
      new URL("/api/timeline/summary?scope=all&hours=24", service.server.url),
      { headers }
    );
    expect(summary.status).toBe(200);
    const body = await summary.json();
    expect(typeof body.receipt.generation).toBe("string");
    expect([saved.id, body.receipt.generation]).toContain(body.receipt.generation);
    const preview = await fetch(new URL("/api/preview", service.server.url), { headers });
    expect(await preview.json()).toEqual({
      revision: "unversioned",
      caller: headers["Tailscale-User-Login"],
    });
  } finally {
    await service.stop();
    await store.stop(true);
  }
}, 20_000);

test("the service process exits on SIGTERM with its writer and read workers", async () => {
  const directory = temp();
  const web = join(directory, "web");
  await Bun.write(join(web, "index.html"), "<!doctype html>");
  // A failing store leaves the writer alive, waiting for its next refresh.
  const store = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: () => new Response("", { status: 500 }),
  });
  const service = Bun.spawn({
    cmd: [process.execPath, join(import.meta.dir, "index.ts")],
    env: {
      ...process.env,
      ACTIVITY_WEB_DIST: web,
      ACTIVITY_DB_PATH: join(directory, "data", "model.sqlite"),
      ACTIVITY_PORT: "0",
      ACTIVITY_TRANSCRIPT_STORE_URL: store.url.href,
      ACTIVITY_REFRESH_SECONDS: "3600",
    },
    stdout: "pipe",
    stderr: "ignore",
  });
  const children = () =>
    Bun.spawnSync(["pgrep", "-P", String(service.pid), "-a"])
      .stdout.toString()
      .trim();
  try {
    const lines = service.stdout.getReader();
    let printed = "";
    while (!printed.includes("Activity listening")) {
      const chunk = await lines.read();
      if (chunk.done) throw new Error("The service stopped before it listened.");
      printed += new TextDecoder().decode(chunk.value);
    }
    await until("the writer to start", () => children().includes("--refresh"));
    expect(children()).toContain("--read");
    service.kill("SIGTERM");
    expect(await settled("the service to exit", service.exited)).toBe(0);
    expect(children()).toBe("");
  } finally {
    service.kill("SIGKILL");
    await store.stop(true);
  }
}, 20_000);
