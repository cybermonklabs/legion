import { expect, spyOn, test } from "bun:test";
import { mkdirSync, readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { createHandler, routeRunner } from "./http";
import { start } from "./index";
import { openModel } from "./model";
import { processRow } from "./process-row";
import { restartDelayMs, startReadPool } from "./read-pool";
import {
  type FixtureConfig,
  fixtureMainRoutes,
  fixtureReader,
  fixtureRoutes,
} from "./read-pool.fixture";
import { childProcesses, serviceEntry, serviceSettings, startService } from "./service.fixture";
import { createReader } from "./sources/store";
import type { Sources } from "./sources/types";
import {
  loadSurfaceModules,
  type MainRouteDependencies,
  type SurfaceModule,
} from "./surface-modules";
import { registerSurfaces } from "./surface-registry";

const temp = temporaryDirectories("activity-read-pool");
const entries = temporaryDirectories("activity-read-pool-entry", { root: bunModuleRoot() });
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

processRow(
  "a read that blocks its worker for two seconds leaves data reads and the preview answering",
  async () => {
    const { fast, preview, slow } = await probeStall("pool");
    expect(fast.status).toBe(200);
    expect(fast.ms).toBeLessThan(300);
    expect(preview.status).toBe(200);
    expect(preview.ms).toBeLessThan(300);
    expect(slow.status).toBe(200);
    expect(fast.body.pid).not.toBe(slow.body.pid);
  }
);

processRow(
  "the stall probe measures the wait when the slow read runs on the server's event loop",
  async () => {
    const { fast, slow } = await probeStall("inline");
    expect(fast.status).toBe(200);
    expect(fast.ms).toBeGreaterThan(1_000);
    expect(fast.body.pid).toBe(slow.body.pid);
  }
);

processRow(
  "a route that keeps state runs in the service's main process, so every request reaches that state",
  async () => {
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
  }
);

test("main routes take no read model, sources or store in their dependency type", () => {
  const deps: MainRouteDependencies = {
    spawnSurface() {
      throw new Error("Not used");
    },
  };
  // @ts-expect-error A main route gets no read model.
  expect(deps.model).toBeUndefined();
  // @ts-expect-error A main route gets no transcript sources.
  expect(deps.sources).toBeUndefined();
  // @ts-expect-error A main route gets no store.
  expect(deps.store).toBeUndefined();
});

processRow(
  "the service serves main routes from its own process with only the Dispatch origin and spawnSurface",
  async () => {
    const service = await startService(temp());
    try {
      const main = await service.get("/api/probe/main");
      expect(await main.json()).toEqual({
        pid: process.pid,
        dependencies: ["dispatchOrigin", "spawnSurface"],
      });
    } finally {
      await service.stop();
    }
  }
);

processRow(
  "a surface that reads its read model while it builds routes leaves the service starting and serving",
  async () => {
    const service = await startService(temp());
    try {
      const eager = await service.get("/api/eager");
      expect(eager.status).toBe(200);
      expect(await eager.json()).toBe(1);
    } finally {
      await service.stop();
    }
  }
);

processRow(
  "main routes that fail to build stop the start before any read worker starts",
  async () => {
    const entry = await serviceEntry();
    const failing: SurfaceModule = {
      routes: () => [],
      mainRoutes() {
        throw new Error("The probe main routes failed.");
      },
    };
    const settings = await serviceSettings(temp(), new URL("http://127.0.0.1:9/"));
    await expect(
      start(settings, { ...entry, surfaces: [...entry.surfaces, failing] })
    ).rejects.toThrow("The probe main routes failed.");
    const workers = childProcesses(process.pid)
      .split("\n")
      .filter((line) => line.includes(`${entry.path} --read`));
    expect(workers).toEqual([]);
  }
);

// `restartGate`: workers started after the first `size + 1` wait for this file before they load.
async function recordedPool(size: number, config: FixtureConfig, restartGate?: string) {
  const spawn = fixtureReader(config);
  const restart = fixtureReader({ ...config, gate: restartGate });
  const spawned: Bun.Subprocess[] = [];
  const pool = await startReadPool({
    size,
    spawn(receive) {
      const reader = (spawned.length > size && restartGate ? restart : spawn)(receive);
      spawned.push(reader);
      return reader;
    },
  });
  // The pool serves once one worker loads; these tests count on every worker being warm.
  await until("every worker to load", () => pool.health().state === "ready");
  return { pool, spawned };
}

processRow(
  "a read past its deadline gets 504, its worker process is killed, and a warm worker answers the next read",
  async () => {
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
  }
);

test("the wait before restarting a worker that stopped before it loaded doubles from 1 s to at most 30 s", () => {
  expect([1, 2, 3, 4, 5, 6, 7, 40].map(restartDelayMs)).toEqual([
    1_000, 2_000, 4_000, 8_000, 16_000, 30_000, 30_000, 30_000,
  ]);
});

processRow(
  "a worker that keeps stopping before it loads starts again after a doubling delay, each stop logged, and a loaded worker resets the delay",
  async () => {
    const fixture = fixtureReader({ directory: temp() });
    // After the two warm workers, each start follows this plan.
    const plan = ["fails", "fails", "loads", "fails", "loads"];
    const starts: { at: number; kind: string; pid: number }[] = [];
    const ready: number[] = [];
    const errors = spyOn(console, "error").mockImplementation(() => undefined);
    const pool = await startReadPool({
      size: 1,
      spawn(receive) {
        const kind = starts.length < 2 ? "warm" : (plan.shift() ?? "loads");
        const reader =
          kind === "fails"
            ? Bun.spawn({
                cmd: [process.execPath, "-e", "process.exit(3)"],
                stdio: ["ignore", "ignore", "ignore"],
                ipc: () => undefined,
              })
            : fixture((message) => {
                if (
                  typeof message === "object" &&
                  message !== null &&
                  "type" in message &&
                  message.type === "ready"
                )
                  ready.push(reader.pid);
                receive(message);
              });
        starts.push({ at: performance.now(), kind, pid: reader.pid });
        return reader;
      },
    });
    const loaded = (index: number) => {
      const start = starts[index];
      return start !== undefined && ready.includes(start.pid);
    };
    const gap = (index: number) => (starts[index]?.at ?? Infinity) - (starts[index - 1]?.at ?? 0);
    try {
      // The pool serves once one worker loads; kill a worker only after both have loaded.
      await until("both warm workers to load", () => loaded(0) && loaded(1));
      process.kill(starts[0]?.pid ?? 0, "SIGKILL");
      await until("the second failed start", () => starts.length > 3);
      await until("the planned worker to load after two failures", () => loaded(4));
      process.kill(starts[4]?.pid ?? 0, "SIGKILL");
      await until("the last planned worker to load", () => loaded(6));
      expect(starts.map(({ kind }) => kind)).toEqual([
        "warm",
        "warm",
        "fails",
        "fails",
        "loads",
        "fails",
        "loads",
      ]);
      expect(gap(3)).toBeGreaterThanOrEqual(1_000);
      expect(gap(3)).toBeLessThan(1_700);
      expect(gap(4)).toBeGreaterThanOrEqual(2_000);
      expect(gap(4)).toBeLessThan(2_700);
      expect(gap(6)).toBeGreaterThanOrEqual(1_000);
      expect(gap(6)).toBeLessThan(1_700);
      expect(
        errors.mock.calls.filter(
          ([message]) =>
            message === "An Activity read worker stopped before it loaded the read model."
        )
      ).toEqual(
        [1_000, 2_000, 1_000].map((restartInMs) => [
          "An Activity read worker stopped before it loaded the read model.",
          { code: 3, restartInMs },
        ])
      );
    } finally {
      errors.mockRestore();
      await pool.close();
    }
  }
);

processRow(
  "a worker that cannot load the read model at start leaves the others serving, with degraded health until its restart loads",
  async () => {
    const directory = temp();
    const release = join(directory, "release");
    const fixture = fixtureReader({ directory });
    // The restart waits for `release`, so the health check reads the degraded state however long
    // the first worker takes to load on a busy machine.
    const restart = fixtureReader({ directory, gate: release });
    let spawns = 0;
    const errors = spyOn(console, "error").mockImplementation(() => undefined);
    const pool = await startReadPool({
      size: 1,
      spawn(receive) {
        spawns++;
        if (spawns === 2) return fixture(receive);
        if (spawns > 2) return restart(receive);
        return Bun.spawn({
          cmd: [process.execPath, "-e", "process.exit(3)"],
          stdio: ["ignore", "ignore", "ignore"],
          ipc: () => undefined,
        });
      },
    });
    try {
      const handle = createHandler(pool, { health: () => pool.health() });
      for (const _ of [1, 2]) {
        const answer = await handle(new Request("http://localhost/api/fixture/fast", { headers }));
        expect(answer.status).toBe(200);
      }
      const degraded = await handle(new Request("http://localhost/healthz"));
      expect([degraded.status, await degraded.json()]).toEqual([
        200,
        {
          state: "degraded",
          readWorkers: { loaded: 1, expected: 2 },
          detail:
            "1 of 2 read workers have loaded the read model. The service is starting the others again.",
        },
      ]);
      await Bun.write(release, "");
      await until("the restarted worker to load", () => pool.health().state === "ready");
      const ready = await handle(new Request("http://localhost/healthz"));
      expect([ready.status, await ready.json()]).toEqual([200, { state: "ready" }]);
      expect(errors.mock.calls).toEqual([
        [
          "An Activity read worker stopped before it loaded the read model.",
          { code: 3, restartInMs: 1_000 },
        ],
      ]);
    } finally {
      errors.mockRestore();
      await pool.close();
    }
  }
);

processRow(
  "a request whose worker stops gets 503 with Retry-After, and the next request answers",
  async () => {
    const { pool } = await recordedPool(1, { directory: temp() });
    const errors = spyOn(console, "error").mockImplementation(() => undefined);
    try {
      const handle = createHandler(pool);
      const stopped = await handle(new Request("http://localhost/api/fixture/exit", { headers }));
      expect([stopped.status, stopped.headers.get("Retry-After"), await stopped.json()]).toEqual([
        503,
        "1",
        {
          error: {
            code: "unavailable",
            message: "The read worker for this request stopped. Try again in a few seconds.",
          },
        },
      ]);
      const next = await handle(new Request("http://localhost/api/fixture/fast", { headers }));
      expect(next.status).toBe(200);
    } finally {
      errors.mockRestore();
      await pool.close();
    }
  }
);

processRow(
  "health is unavailable with Retry-After while no worker has loaded the read model",
  async () => {
    const directory = temp();
    const release = join(directory, "release");
    // The restarted workers wait for `release`, so no worker is loaded however long the check takes.
    const { pool, spawned } = await recordedPool(1, { directory }, release);
    const errors = spyOn(console, "error").mockImplementation(() => undefined);
    try {
      const handle = createHandler(pool, { health: () => pool.health() });
      for (const reader of spawned) reader.kill("SIGKILL");
      await until("both workers to stop", () => spawned.length === 4);
      const down = await handle(new Request("http://localhost/healthz"));
      expect([down.status, down.headers.get("Retry-After"), await down.json()]).toEqual([
        503,
        "1",
        {
          state: "unavailable",
          readWorkers: { loaded: 0, expected: 2 },
          detail: "No read worker has loaded the read model. The service is starting them again.",
        },
      ]);
      await Bun.write(release, "");
      await until("a restarted worker to load", () => pool.health().state !== "unavailable");
    } finally {
      errors.mockRestore();
      await pool.close();
    }
  }
);

processRow(
  "a read waits in the queue while every worker is busy, and the wait counts against its deadline",
  async () => {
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
  }
);

processRow(
  "reads that wait on a slow store share one worker and leave another for reads of the read model",
  async () => {
    const directory = temp();
    const { pool } = await recordedPool(2, { directory });
    const started = () => readdirSync(directory).filter((name) => name.startsWith("store-"));
    try {
      const handle = createHandler(pool, { deadlineMs: 10_000 });
      const store = (id: string) =>
        handle(new Request(`http://localhost/api/fixture/store?id=${id}`, { headers }));
      const begunStore = performance.now();
      const reads = [store("a"), store("b")];
      await until("both store reads to start", () => started().length === 2);
      const begun = performance.now();
      const fast = await handle(new Request("http://localhost/api/fixture/fast", { headers }));
      expect(fast.status).toBe(200);
      expect(performance.now() - begun).toBeLessThan(300);
      expect((await Promise.all(reads)).map(({ status }) => status)).toEqual([200, 200]);
      // Both 2 s store reads ran at once, on one worker, so neither waited for the other.
      expect(performance.now() - begunStore).toBeLessThan(3_500);
      expect(new Set(started().map((name) => name.split("-").at(-1))).size).toBe(1);
    } finally {
      await pool.close();
    }
  }
);

// The most periods of `prefix` files in `directory` that overlap at one moment. Each file holds
// its start and end, `<start>,<end>` in epoch milliseconds.
function mostAtOnce(directory: string, prefix: string): number {
  const periods = readdirSync(directory)
    .filter((name) => name.startsWith(prefix))
    .map((name) => readFileSync(join(directory, name), "utf8").split(",").map(Number));
  return Math.max(
    0,
    ...periods.map(
      ([start = 0]) =>
        periods.filter(([from = 0, to = Infinity]) => from <= start && start < to).length
    )
  );
}

processRow(
  "a worker loads a new generation's points between requests, while another worker answers",
  async () => {
    const directory = temp();
    // Each of the two workers has points to load, and the load blocks it for 2 s.
    const { pool } = await recordedPool(1, { directory, preloadMs: 2_000 });
    const loads = () => readdirSync(directory).filter((name) => name.startsWith("preload-"));
    const done = () =>
      loads().filter((name) => readFileSync(join(directory, name), "utf8").includes(","));
    try {
      const handle = createHandler(pool, { deadlineMs: 10_000 });
      // Read during each worker's load: each read answers at once from the worker that is not
      // loading.
      const times: number[] = [];
      for (const started of [1, 2]) {
        await until(`load ${started} to start`, () => loads().length >= started);
        for (let read = 0; read < 20; read++) {
          const begun = performance.now();
          const fast = await handle(new Request("http://localhost/api/fixture/fast", { headers }));
          expect(fast.status).toBe(200);
          times.push(performance.now() - begun);
        }
      }
      await until("both loads to end", () => done().length === 2);
      expect(Math.max(...times)).toBeLessThan(300);
      // One worker loads at a time.
      expect(mostAtOnce(directory, "preload-")).toBe(1);
    } finally {
      await pool.close();
    }
  }
);

processRow(
  "store reads fill one worker before the next, and use no more workers than the store limit",
  async () => {
    const directory = temp();
    // Four workers serve three reads at once, so the store limit is two workers; each worker
    // holds at most eight store reads.
    const { pool } = await recordedPool(3, { directory });
    const started = () => readdirSync(directory).filter((name) => name.startsWith("store-"));
    const workers = () => new Set(started().map((name) => name.split("-").at(-1))).size;
    try {
      const handle = createHandler(pool, { deadlineMs: 20_000 });
      // Each read waits 6 s, so the first sixteen are all in flight however slowly they start.
      const reads = Array.from({ length: 20 }, (_, id) =>
        handle(new Request(`http://localhost/api/fixture/store?id=${id}&ms=6000`, { headers }))
      );
      await until("the first sixteen store reads to start", () => started().length >= 16);
      expect(workers()).toBe(2);
      // Two workers stay free for reads of the read model.
      const begun = performance.now();
      const fast = await handle(new Request("http://localhost/api/fixture/fast", { headers }));
      expect(fast.status).toBe(200);
      expect(performance.now() - begun).toBeLessThan(300);
      expect((await Promise.all(reads)).every(({ status }) => status === 200)).toBe(true);
      expect(mostAtOnce(directory, "store-")).toBe(16);
      expect(workers()).toBe(2);
    } finally {
      await pool.close();
    }
  }
);

processRow(
  "one worker that stops at start does not report a failing start while others load",
  async () => {
    const fixture = fixtureReader({ directory: temp(), startupMs: 1_000 });
    let spawns = 0;
    const failures: number[] = [];
    const errors = spyOn(console, "error").mockImplementation(() => undefined);
    const pool = await startReadPool({
      size: 2,
      spawn(receive) {
        spawns++;
        if (spawns > 1) return fixture(receive);
        return Bun.spawn({
          cmd: [process.execPath, "-e", "process.exit(3)"],
          stdio: ["ignore", "ignore", "ignore"],
          ipc: () => undefined,
        });
      },
      onLoadFailure: (count) => failures.push(count),
    });
    try {
      // The first worker stopped long before the others loaded, and the start still went through.
      expect(errors.mock.calls.length).toBeGreaterThan(0);
      expect(failures).toEqual([]);
    } finally {
      errors.mockRestore();
      await pool.close();
    }
  }
);

processRow(
  "a read of the read model does not wait for a worker that holds only store reads",
  async () => {
    const directory = temp();
    // Three workers serve two reads of the read model at once; one holds a store read.
    const { pool } = await recordedPool(2, { directory });
    const started = (prefix: string) =>
      readdirSync(directory).filter((name) => name.startsWith(prefix));
    try {
      const handle = createHandler(pool, { deadlineMs: 10_000 });
      const store = handle(
        new Request("http://localhost/api/fixture/store?id=a&ms=3000", { headers })
      );
      await until("the store read to start", () => started("store-").length === 1);
      const slow = handle(new Request("http://localhost/api/fixture/slow", { headers }));
      await until("the slow read to start", () => started("slow-").length === 1);
      const begun = performance.now();
      const fast = await handle(new Request("http://localhost/api/fixture/fast", { headers }));
      expect(fast.status).toBe(200);
      expect(performance.now() - begun).toBeLessThan(300);
      expect([(await store).status, (await slow).status]).toEqual([200, 200]);
    } finally {
      await pool.close();
    }
  }
);

processRow("a client that hangs up cancels its read in the worker", async () => {
  const directory = temp();
  const { pool } = await recordedPool(1, { directory });
  const files = (prefix: string) =>
    readdirSync(directory).filter((name) => name.startsWith(prefix));
  try {
    const handle = createHandler(pool, { deadlineMs: 15_000 });
    const client = new AbortController();
    const read = handle(
      new Request("http://localhost/api/fixture/store?id=hung-up&ms=10000", {
        headers,
        signal: client.signal,
      })
    );
    await until("the store read to start", () => files("store-").length === 1);
    client.abort();
    await settled("the hung-up request", read);
    await until("the worker to cancel the read", () => files("cancelled-hung-up").length === 1);
  } finally {
    await pool.close();
  }
});

processRow("a worker that stops answers every store read it held with 503", async () => {
  const directory = temp();
  const { pool } = await recordedPool(2, { directory });
  const started = () => readdirSync(directory).filter((name) => name.startsWith("store-"));
  const errors = spyOn(console, "error").mockImplementation(() => undefined);
  try {
    const handle = createHandler(pool, { deadlineMs: 10_000 });
    const reads = ["a", "b"].map((id) =>
      handle(new Request(`http://localhost/api/fixture/store?id=${id}&ms=5000`, { headers }))
    );
    await until("both store reads to start", () => started().length === 2);
    const pids = new Set(started().map((name) => Number(name.split("-").at(-1))));
    expect(pids.size).toBe(1);
    for (const pid of pids) process.kill(pid, "SIGKILL");
    const answers = await Promise.all(reads);
    expect(answers.map(({ status }) => status)).toEqual([503, 503]);
    expect(answers.map((answer) => answer.headers.get("Retry-After"))).toEqual(["1", "1"]);
  } finally {
    errors.mockRestore();
    await pool.close();
  }
});

processRow("a worker loads new points only while another loaded worker can serve", async () => {
  const directory = temp();
  const release = join(directory, "release");
  // Worker A loads at once and has points to load; worker B waits for `release`.
  const loaded = fixtureReader({ directory, preloadMs: 1_000 });
  const held = fixtureReader({ directory, gate: release });
  let spawns = 0;
  const pool = await startReadPool({
    size: 1,
    spawn(receive) {
      spawns++;
      return spawns === 1 ? loaded(receive) : held(receive);
    },
  });
  const files = (prefix: string) =>
    readdirSync(directory).filter((name) => name.startsWith(prefix));
  try {
    // A asks for a turn on each check, and the pool refuses while B has not loaded.
    await until("worker A to ask twice", () => {
      const asked = files("asked-")[0];
      return asked !== undefined && readFileSync(join(directory, asked), "utf8").length >= 2;
    });
    expect(files("preload-")).toEqual([]);
    await Bun.write(release, "");
    await until("worker A to load its points once B serves", () => files("preload-").length === 1);
  } finally {
    await pool.close();
  }
});

processRow(
  "a worker receives the request body and headers and returns the response the in-process route gives",
  async () => {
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
      const viaPool = createHandler([routeRunner(fixtureMainRoutes()), pool]);
      const inProcess = createHandler([...fixtureMainRoutes(), ...fixtureRoutes(config)]);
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
  }
);

processRow(
  "every worker reads a generation the writer publishes after the worker loaded the saved one",
  async () => {
    const directory = temp();
    const database = join(directory, "model.sqlite");
    const writer = openModel(database);
    const signal = new AbortController().signal;
    const first = await writer.refresh(empty, { from: 1, to: 2, observedAt: 3 }, signal);
    const pool = await startReadPool({ size: 2, spawn: fixtureReader({ directory, database }) });
    await until("every worker to load", () => pool.health().state === "ready");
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
  }
);

processRow(
  "the service answers surface reads from read worker processes it starts from its own entry file",
  async () => {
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
      await service.ready;
      // The service serves once one worker has loaded; health says ready once all have.
      const health = await until("every read worker to load", async () => {
        const answer = await fetch(new URL("/healthz", service.server.url));
        const body = await answer.json();
        return body.state === "ready" && { status: answer.status, body };
      });
      expect(health).toEqual({ status: 200, body: { state: "ready" } });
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
  }
);

processRow(
  "a read worker that cannot open the read model leaves the service serving, with degraded health until it loads",
  async () => {
    const directory = temp();
    const release = join(directory, "release");
    const entryPath = join(await entries(), "entry.ts");
    // serviceSettings starts two read workers. The first to start stops as one that cannot open the
    // read model does; its restart waits for `release`, so the health check reads the degraded
    // state however long the starts take on a busy machine.
    await Bun.write(
      entryPath,
      `import { existsSync, openSync } from "node:fs";
import { runService } from ${JSON.stringify(join(import.meta.dir, "index.ts"))};
import { serviceEntry } from ${JSON.stringify(join(import.meta.dir, "service.fixture.ts"))};
if (process.argv[2] === "--read") {
  let start = 1;
  for (;; start++) {
    try {
      openSync(${JSON.stringify(join(directory, "start-"))} + start, "wx");
      break;
    } catch {}
  }
  if (start === 1) process.exit(3);
  if (start > 2) while (!existsSync(${JSON.stringify(release)})) await Bun.sleep(10);
}
await runService({ ...(await serviceEntry()), path: import.meta.path });
`
    );
    const errors = spyOn(console, "error").mockImplementation(() => undefined);
    const service = await startService(directory, { ...(await serviceEntry()), path: entryPath });
    try {
      for (const _ of [1, 2]) {
        const answer = await service.get("/api/eager");
        expect([answer.status, await answer.json()]).toEqual([200, 1]);
      }
      const health = await service.get("/healthz");
      expect([health.status, (await health.json()).state]).toEqual([200, "degraded"]);
      await Bun.write(release, "");
      await until(
        "the restarted worker to load",
        async () => (await (await service.get("/healthz")).json()).state === "ready"
      );
      expect(readdirSync(directory).filter((name) => name.startsWith("start-"))).toHaveLength(3);
    } finally {
      errors.mockRestore();
      await service.stop();
    }
  }
);

processRow(
  "when no read worker can load the read model, health and data requests say unavailable, not warming",
  async () => {
    const directory = temp();
    const entryPath = join(await entries(), "entry.ts");
    // Every read worker stops as one that cannot open the read model does.
    await Bun.write(
      entryPath,
      `import { runService } from ${JSON.stringify(join(import.meta.dir, "index.ts"))};
import { serviceEntry } from ${JSON.stringify(join(import.meta.dir, "service.fixture.ts"))};
if (process.argv[2] === "--read") process.exit(3);
await runService({ ...(await serviceEntry()), path: import.meta.path });
`
    );
    const store = Bun.serve({ hostname: "127.0.0.1", port: 0, fetch: () => new Response("") });
    const errors = spyOn(console, "error").mockImplementation(() => undefined);
    const service = await start(await serviceSettings(directory, store.url), {
      ...(await serviceEntry()),
      path: entryPath,
    });
    const get = (path: string) => fetch(new URL(path, service.server.url), { headers });
    try {
      const health = await until("the health check to report the failing start", async () => {
        const answer = await get("/healthz");
        const body = await answer.json();
        return body.state === "unavailable" && { status: answer.status, body };
      });
      expect(health).toEqual({
        status: 503,
        body: {
          state: "unavailable",
          detail: expect.stringMatching(
            /^No read worker could load the read model \(\d+ tries\)\. The service is starting them again\.$/
          ),
        },
      });
      const data = await get("/api/eager");
      expect([
        data.status,
        data.headers.get("Retry-After"),
        (await data.json()).error.code,
      ]).toEqual([503, "1", "unavailable"]);
    } finally {
      errors.mockRestore();
      await service.stop();
      await store.stop(true);
    }
  }
);

processRow("the service process exits on SIGTERM with its writer and read workers", async () => {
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
  const children = () => childProcesses(service.pid);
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
});
