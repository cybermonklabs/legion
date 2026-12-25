import { expect, spyOn, test } from "bun:test";
import { mkdirSync, readdirSync } from "node:fs";
import { join } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { createHandler, routeRunner } from "./http";
import { runService, start } from "./index";
import { openModel } from "./model";
import { processRow } from "./process-row";
import { restartDelayMs, startReadPool } from "./read-pool";
import {
  type FixtureConfig,
  fixtureMainRoutes,
  fixtureReader,
  fixtureRoutes,
  recordedPool,
} from "./read-pool.fixture";
import * as residency from "./residency";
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

processRow(
  "a read past its deadline gets 503 busy, its worker process is killed, and a warm worker answers the next read",
  async () => {
    const directory = temp();
    const { pool, spawned } = await recordedPool(1, { directory, startupMs: 1_000 });
    try {
      const handle = createHandler(pool, { deadlineMs: 1_000 });
      const warm = spawned.map(({ pid }) => pid);
      expect(warm).toHaveLength(2);
      const stuck = await handle(new Request("http://localhost/api/fixture/stuck", { headers }));
      expect([
        stuck.status,
        stuck.headers.get("Retry-After"),
        (await stuck.json()).error.code,
      ]).toEqual([503, "2", "busy"]);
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

processRow(
  "while the spare still loads, a read that ran past its deadline answers 503 busy, the next read waits and answers 503 warming, never 504, and readiness waits for the spare",
  async () => {
    const directory = temp();
    const [spare, later] = [join(directory, "spare"), join(directory, "later")];
    const loaded = fixtureReader({ directory });
    // The second model-lane worker (the spare) and the stuck worker's replacement wait for
    // `spare`; workers after them wait for `later`.
    const [early, late] = [
      fixtureReader({ directory, gate: spare }),
      fixtureReader({ directory, gate: later }),
    ];
    const model: Bun.Subprocess[] = [];
    const pool = await startReadPool({
      size: 1,
      spawn(receive, lane) {
        if (lane === "store") return loaded(receive, lane);
        const reader = (model.length === 0 ? loaded : model.length < 3 ? early : late)(
          receive,
          lane
        );
        model.push(reader);
        return reader;
      },
    });
    try {
      const handle = createHandler(pool, {
        deadlineMs: 1_000,
        health: () => pool.health(),
        overdue: (request) => pool.overdue(request),
      });
      const get = (path: string) => handle(new Request(`http://localhost${path}`, { headers }));
      const answer = async (response: Response) => [
        response.status,
        response.headers.get("Retry-After"),
        (await response.json()).error.code,
      ];
      await until("the first model-lane and the store-lane worker to load", () => {
        const health = pool.health();
        return "readWorkers" in health && health.readWorkers.loaded === 2;
      });
      const notReady = await get("/healthz");
      expect([notReady.status, (await notReady.json()).state]).toEqual([503, "warming"]);
      // The only loaded model-lane worker ran the read and was slow, so the answer is busy,
      // although the spare still loads; the worker is killed after the deadline.
      expect(await answer(await get("/api/fixture/stuck"))).toEqual([503, "2", "busy"]);
      const [stuckWorker] = model;
      if (!stuckWorker) throw new Error("No model-lane worker started.");
      await settled("the stuck worker to exit", stuckWorker.exited);
      // No model-lane worker is loaded now, so this read waits in the queue: warming.
      expect(await answer(await get("/api/fixture/fast"))).toEqual([503, "5", "warming"]);

      await Bun.write(spare, "");
      await until("every worker to load", () => pool.health().state === "ready");
      expect((await get("/api/fixture/fast")).status).toBe(200);
      // Once every worker has loaded, a lost worker leaves the pod serving: degraded, not warming.
      model[1]?.kill("SIGKILL");
      await until("the killed worker to leave", () => pool.health().state !== "ready");
      const degraded = await get("/healthz");
      expect([degraded.status, (await degraded.json()).state]).toEqual([200, "degraded"]);
      await Bun.write(later, "");
      await until("its replacement to load", () => pool.health().state === "ready");
    } finally {
      await pool.close();
    }
  }
);

processRow(
  "readiness waits for a store-lane worker after every model-lane worker has loaded",
  async () => {
    const directory = temp();
    const release = join(directory, "release");
    const loaded = fixtureReader({ directory });
    const gated = fixtureReader({ directory, gate: release });
    const pool = await startReadPool({
      size: 1,
      spawn: (receive, lane) => (lane === "store" ? gated : loaded)(receive, lane),
    });
    try {
      await until("both model-lane workers to load", () => {
        const health = pool.health();
        return "readWorkers" in health && health.readWorkers.loaded === 2;
      });
      expect(pool.health()).toMatchObject({
        state: "warming",
        readWorkers: { loaded: 2, expected: 3 },
      });
      await Bun.write(release, "");
      await until("the store-lane worker to load", () => pool.health().state === "ready");
    } finally {
      await pool.close();
    }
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
      spawn(receive, lane) {
        // The store lane's worker loads at once; the plan is for the model lane.
        if (lane === "store") return fixture(receive, lane);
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
      // Each wait is at least its delay; the logged delays below show it doubles and resets. An
      // upper bound would measure the machine's load, not the pool.
      expect(gap(3)).toBeGreaterThanOrEqual(1_000);
      expect(gap(4)).toBeGreaterThanOrEqual(2_000);
      expect(gap(6)).toBeGreaterThanOrEqual(1_000);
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
  "a worker that cannot load the read model at start leaves the others serving, and readiness says warming until its restart loads",
  async () => {
    const directory = temp();
    const release = join(directory, "release");
    const fixture = fixtureReader({ directory });
    // The restart waits for `release`, so the health check reads the warming state however long
    // the first worker takes to load on a busy machine.
    const restart = fixtureReader({ directory, gate: release });
    let spawns = 0;
    const errors = spyOn(console, "error").mockImplementation(() => undefined);
    const pool = await startReadPool({
      size: 1,
      spawn(receive, lane) {
        if (lane === "store") return fixture(receive, lane);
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
      await until("the store lane's worker to load", () => {
        const health = pool.health();
        return "readWorkers" in health && health.readWorkers.loaded === 2;
      });
      // Until every model-lane worker has loaded once, the pod is not ready: a killed read would
      // have no spare.
      const warming = await handle(new Request("http://localhost/healthz"));
      expect([warming.status, warming.headers.get("Retry-After"), await warming.json()]).toEqual([
        503,
        "5",
        {
          state: "warming",
          readWorkers: { loaded: 2, expected: 3 },
          detail:
            "2 of 3 read workers have loaded the read model. The service is starting the others.",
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
    const { pool, spawned, store } = await recordedPool(1, { directory }, release);
    const errors = spyOn(console, "error").mockImplementation(() => undefined);
    try {
      const handle = createHandler(pool, { health: () => pool.health() });
      for (const reader of [...spawned, ...store]) reader.kill("SIGKILL");
      await until(
        "every worker to stop and start again",
        () => spawned.length === 4 && store.length === 2
      );
      const down = await handle(new Request("http://localhost/healthz"));
      expect([down.status, down.headers.get("Retry-After"), await down.json()]).toEqual([
        503,
        "1",
        {
          state: "unavailable",
          readWorkers: { loaded: 0, expected: 3 },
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
      expect((await first).status).toBe(503);
      expect(second.status).toBe(503);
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
  "one worker that stops at start does not report a failing start while others load",
  async () => {
    const fixture = fixtureReader({ directory: temp(), startupMs: 1_000 });
    let spawns = 0;
    const failures: number[] = [];
    const errors = spyOn(console, "error").mockImplementation(() => undefined);
    const pool = await startReadPool({
      size: 2,
      spawn(receive, lane) {
        spawns++;
        if (spawns > 1) return fixture(receive, lane);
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

const exitAtStart = () =>
  Bun.spawn({
    cmd: [process.execPath, "-e", "process.exit(3)"],
    stdio: ["ignore", "ignore", "ignore"],
    ipc: () => undefined,
  });

test("a read worker refuses a lane other than model or store", async () => {
  await expect(
    runService(await serviceEntry(), [process.execPath, "entry.ts", "--read", "modle"], {})
  ).rejects.toThrow('A read worker\'s lane is "model" or "store", not "modle".');
});

processRow(
  "the start waits for a model-lane worker, and reports a failing start when only the model lane cannot load",
  async () => {
    const directory = temp();
    const fixture = fixtureReader({ directory });
    const failures: number[] = [];
    const controller = new AbortController();
    const errors = spyOn(console, "error").mockImplementation(() => undefined);
    let storeReady = false;
    // The store lane loads at once; every model-lane worker stops before it loads.
    const starting = startReadPool({
      size: 1,
      signal: controller.signal,
      spawn: (receive, lane) =>
        lane === "store"
          ? fixture((message) => {
              receive(message);
              if ((message as { type?: string }).type === "ready") storeReady = true;
            }, lane)
          : exitAtStart(),
      onLoadFailure: (count) => failures.push(count),
    });
    try {
      await until(
        "the pool to get the store-lane worker's ready and a failing start",
        () => storeReady && failures.length > 0
      );
      // A store-lane worker cannot read the read model, so the start has not gone through, also
      // after the event loop turns.
      const turn = new Promise((resolve) => setImmediate(() => resolve("waiting")));
      const outcome = starting.then(
        () => "started",
        () => "stopped"
      );
      expect(await Promise.race([outcome, turn])).toBe("waiting");
      controller.abort();
      expect(
        await starting.then(
          () => "started",
          () => "stopped"
        )
      ).toBe("stopped");
    } finally {
      controller.abort();
      errors.mockRestore();
      await starting.then((pool) => pool.close()).catch(() => undefined);
    }
  }
);

processRow(
  "when the store lane cannot load, health and its reads say unavailable at once, while reads of the read model are served",
  async () => {
    const fixture = fixtureReader({ directory: temp() });
    const errors = spyOn(console, "error").mockImplementation(() => undefined);
    const model: Bun.Subprocess[] = [];
    let storeStarts = 0;
    const pool = await startReadPool({
      size: 1,
      spawn(receive, lane) {
        if (lane === "store") {
          storeStarts++;
          return exitAtStart();
        }
        const reader = fixture(receive, lane);
        model.push(reader);
        return reader;
      },
    });
    try {
      const handle = createHandler(pool, {
        deadlineMs: 1_000,
        health: () => pool.health(),
        overdue: (request) => pool.overdue(request),
      });
      await until("the store lane's start to fail with both model-lane workers loaded", () => {
        const health = pool.health();
        return (
          health.state === "unavailable" &&
          "readWorkers" in health &&
          health.readWorkers.loaded === 2
        );
      });
      const health = await handle(new Request("http://localhost/healthz"));
      expect([health.status, await health.json()]).toEqual([
        503,
        {
          state: "unavailable",
          readWorkers: { loaded: 2, expected: 3 },
          detail:
            "No store-lane read worker has loaded the read model, and the last start failed. The service is starting them again.",
        },
      ]);
      // The store read answers at once, before the lane's next start: a read that waited in the
      // queue would answer only when that start failed too, or at its deadline, which is past the
      // row's guard.
      const starts = storeStarts;
      const store = await createHandler(pool, { deadlineMs: 60_000 })(
        new Request("http://localhost/api/fixture/store?id=a&ms=10", { headers })
      );
      expect(storeStarts).toBe(starts);
      expect([
        store.status,
        store.headers.get("Retry-After"),
        (await store.json()).error.code,
      ]).toEqual([503, "1", "unavailable"]);
      const read = await handle(new Request("http://localhost/api/fixture/fast", { headers }));
      expect(read.status).toBe(200);
      // A model-lane worker that loads again does not clear the store lane's failed starts.
      model[0]?.kill("SIGKILL");
      await until("the killed model-lane worker's replacement to load", () => {
        const health = pool.health();
        return model.length === 3 && "readWorkers" in health && health.readWorkers.loaded === 2;
      });
      expect(pool.health().state).toBe("unavailable");
    } finally {
      errors.mockRestore();
      await pool.close();
    }
  }
);

const stopsBeforeLoading = "An Activity read worker stopped before it loaded the read model.";

/** A worker that stops before it loads, once `fail` exists. */
const exitWhen = (fail: string) =>
  Bun.spawn({
    cmd: [
      process.execPath,
      "-e",
      `const { existsSync } = require("node:fs");
setInterval(() => existsSync(${JSON.stringify(fail)}) && process.exit(3), 10);`,
    ],
    stdio: ["ignore", "ignore", "ignore"],
    ipc: () => undefined,
  });

processRow(
  "a lane whose start failed waits for its other worker that still loads, instead of answering unavailable",
  async () => {
    const directory = temp();
    const [fail, release] = [join(directory, "fail"), join(directory, "release")];
    const loaded = fixtureReader({ directory });
    const gated = fixtureReader({ directory, gate: release });
    const errors = spyOn(console, "error").mockImplementation(() => undefined);
    // Size 3: the store lane has two workers. The first stops before it loads once `fail`
    // exists; the second waits for `release` before it loads.
    let storeStarts = 0;
    const pool = await startReadPool({
      size: 3,
      spawn(receive, lane) {
        if (lane === "model") return loaded(receive, lane);
        return ++storeStarts === 1 ? exitWhen(fail) : gated(receive, lane);
      },
    });
    try {
      const handle = createHandler(pool, {
        deadlineMs: 15_000,
        health: () => pool.health(),
        overdue: (request) => pool.overdue(request),
      });
      // The store read waits in the queue; the first store-lane start then fails.
      const read = handle(
        new Request("http://localhost/api/fixture/store?id=a&ms=10", { headers })
      );
      await Bun.write(fail, "");
      await until("the first store-lane start to fail", () =>
        (errors.mock.calls as unknown[][]).some(([message]) => message === stopsBeforeLoading)
      );
      // The other store-lane worker still loads, so the lane is not failing.
      const health = await handle(new Request("http://localhost/healthz"));
      expect([health.status, (await health.json()).state]).toEqual([503, "warming"]);
      await Bun.write(release, "");
      // The read waited for that worker, then ran on it.
      expect((await read).status).toBe(200);
    } finally {
      errors.mockRestore();
      await pool.close();
    }
  }
);

/** A spawn wrapper that counts the `ready` messages the pool gets from each lane's workers. */
function readyCounter() {
  const ready = { model: 0, store: 0 };
  const count =
    (receive: (message: unknown) => void, lane: "model" | "store") => (message: unknown) => {
      receive(message);
      if ((message as { type?: string }).type === "ready") ready[lane]++;
    };
  return { ready, count };
}

processRow(
  "a read that waits behind busy workers while a worker waits to restart answers busy, not warming",
  async () => {
    const directory = temp();
    const fail = join(directory, "fail");
    const loaded = fixtureReader({ directory });
    const { ready, count } = readyCounter();
    // Size 2: the model lane has three workers, at most two busy. The third stops before it
    // loads once `fail` exists, after the other two have loaded; for the next second it waits to
    // restart, so no model-lane worker is starting.
    let modelStarts = 0;
    const pool = await startReadPool({
      size: 2,
      spawn(receive, lane) {
        if (lane === "model" && ++modelStarts === 3) return exitWhen(fail);
        return loaded(count(receive, lane), lane);
      },
    });
    const handle = (deadlineMs: number, path: string) =>
      createHandler(pool, { deadlineMs, overdue: (request) => pool.overdue(request) })(
        new Request(`http://localhost${path}`, { headers })
      );
    // The reads are sent while the pool logs the failed start, so the restart (after 1 s) comes
    // after the waiting read's 300 ms deadline, whatever the machine's load.
    let reads: { slow: Promise<Response>[]; waiting: Promise<Response> } | undefined;
    const errors = spyOn(console, "error").mockImplementation((message) => {
      if (message !== stopsBeforeLoading || reads !== undefined) return;
      // Two slow reads hold the busy limit; the third waits in the queue past its deadline.
      const slow = [handle(10_000, "/api/fixture/slow"), handle(10_000, "/api/fixture/slow")];
      reads = { slow, waiting: handle(300, "/api/fixture/fast") };
    });
    try {
      await until("both loaded model-lane workers to be ready", () => ready.model === 2);
      await Bun.write(fail, "");
      const sent = await until("the third model-lane start to fail", () => reads);
      const waiting = await sent.waiting;
      expect([waiting.status, (await waiting.json()).error.code]).toEqual([503, "busy"]);
      expect((await Promise.all(sent.slow)).map(({ status }) => status)).toEqual([200, 200]);
    } finally {
      errors.mockRestore();
      await pool.close();
    }
  }
);

processRow(
  "a read that waits behind busy workers while only the spare starts answers busy, not warming",
  async () => {
    const directory = temp();
    const release = join(directory, "release");
    const loaded = fixtureReader({ directory });
    const gated = fixtureReader({ directory, gate: release });
    const { ready, count } = readyCounter();
    // Size 2: three model-lane workers, at most two busy. The third waits for `release`: it is
    // starting, but once two loaded workers hold the busy limit it could not take a read.
    let modelStarts = 0;
    const pool = await startReadPool({
      size: 2,
      spawn(receive, lane) {
        const reader = lane === "model" && ++modelStarts === 3 ? gated : loaded;
        return reader(count(receive, lane), lane);
      },
    });
    try {
      await until("two model-lane workers to be ready", () => ready.model === 2);
      const handle = (deadlineMs: number, path: string) =>
        createHandler(pool, { deadlineMs, overdue: (request) => pool.overdue(request) })(
          new Request(`http://localhost${path}`, { headers })
        );
      const slow = [handle(10_000, "/api/fixture/slow"), handle(10_000, "/api/fixture/slow")];
      const waiting = await handle(300, "/api/fixture/fast");
      expect([waiting.status, (await waiting.json()).error.code]).toEqual([503, "busy"]);
      expect((await Promise.all(slow)).map(({ status }) => status)).toEqual([200, 200]);
    } finally {
      await Bun.write(release, "");
      await pool.close();
    }
  }
);

processRow(
  "a lane with a loaded worker serves its reads after another of its starts failed",
  async () => {
    const directory = temp();
    const fail = join(directory, "fail");
    const loaded = fixtureReader({ directory });
    const { ready, count } = readyCounter();
    // Size 3: the store lane has two workers; the first loads, the second stops before it loads
    // once `fail` exists, which the test writes after the pool has the first one's ready.
    let storeStarts = 0;
    const pool = await startReadPool({
      size: 3,
      spawn(receive, lane) {
        if (lane === "store" && ++storeStarts === 2) return exitWhen(fail);
        return loaded(count(receive, lane), lane);
      },
    });
    const handle = createHandler(pool, { overdue: (request) => pool.overdue(request) });
    // The read is sent while the pool logs the failed start: then the failed worker is gone and
    // its restart waits a second, so no store-lane worker starts, whatever the machine's load.
    let read: Promise<Response> | undefined;
    const errors = spyOn(console, "error").mockImplementation((message) => {
      if (message === stopsBeforeLoading && read === undefined)
        read = handle(new Request("http://localhost/api/fixture/store?id=a&ms=10", { headers }));
    });
    try {
      await until("the first store-lane worker to be ready", () => ready.store === 1);
      await Bun.write(fail, "");
      const sent = await until("the second store-lane start to fail", () => read);
      expect((await sent).status).toBe(200);
    } finally {
      errors.mockRestore();
      await pool.close();
    }
  }
);

processRow("a lane fails by its own workers, whatever the other lane is starting", async () => {
  const directory = temp();
  const [fail, release] = [join(directory, "fail"), join(directory, "release")];
  const loaded = fixtureReader({ directory });
  const gated = fixtureReader({ directory, gate: release });
  const errors = spyOn(console, "error").mockImplementation(() => undefined);
  // Size 1: two model-lane workers, the first loads and the second waits for `release`, so the
  // model lane is starting. The store lane's worker stops before it loads once `fail` exists.
  let modelStarts = 0;
  const store: Bun.Subprocess[] = [];
  const pool = await startReadPool({
    size: 1,
    spawn(receive, lane) {
      if (lane === "store") {
        const reader = exitWhen(fail);
        store.push(reader);
        return reader;
      }
      return (++modelStarts === 1 ? loaded : gated)(receive, lane);
    },
  });
  try {
    const [first] = store;
    if (!first) throw new Error("No store-lane worker started.");
    await Bun.write(fail, "");
    // The pool handles the exit before this wait ends, as it subscribed to it first; its
    // restart then waits a second, so the store lane has no starting worker.
    await settled("the store-lane worker to stop", first.exited);
    expect(pool.health()).toMatchObject({ state: "unavailable" });
    const read = await createHandler(pool, { deadlineMs: 60_000 })(
      new Request("http://localhost/api/fixture/store?id=a&ms=10", { headers })
    );
    expect([read.status, (await read.json()).error.code]).toEqual([503, "unavailable"]);
  } finally {
    await Bun.write(release, "");
    errors.mockRestore();
    await pool.close();
  }
});

processRow(
  "a store read waiting for a store-lane worker answers unavailable when that worker's start fails, not at its deadline",
  async () => {
    const directory = temp();
    const fail = join(directory, "fail");
    const fixture = fixtureReader({ directory });
    const errors = spyOn(console, "error").mockImplementation(() => undefined);
    // The store-lane worker stops before it loads, once the test writes `fail`.
    const pool = await startReadPool({
      size: 1,
      spawn: (receive, lane) =>
        lane === "model"
          ? fixture(receive, lane)
          : Bun.spawn({
              cmd: [
                process.execPath,
                "-e",
                `const { existsSync } = require("node:fs");
setInterval(() => existsSync(${JSON.stringify(fail)}) && process.exit(3), 10);`,
              ],
              stdio: ["ignore", "ignore", "ignore"],
              ipc: () => undefined,
            }),
    });
    try {
      // Its deadline is past the row's guard, so a read that waited for it would fail the row.
      const read = createHandler(pool, { deadlineMs: 60_000 })(
        new Request("http://localhost/api/fixture/store?id=a&ms=10", { headers })
      );
      await Bun.write(fail, "");
      const answer = await read;
      expect([
        answer.status,
        answer.headers.get("Retry-After"),
        (await answer.json()).error.code,
      ]).toEqual([503, "1", "unavailable"]);
    } finally {
      errors.mockRestore();
      await pool.close();
    }
  }
);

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
  "a read worker that cannot open the read model leaves the service serving, and readiness says warming until it loads",
  async () => {
    const directory = temp();
    const release = join(directory, "release");
    const entryPath = join(await entries(), "entry.ts");
    // serviceSettings starts one read of the read model at once: two model-lane workers and one
    // store-lane worker. The first model-lane worker to start stops as one that cannot open the
    // read model does; its restart waits for `release`, so the health check reads the warming
    // state however long the starts take on a busy machine. The store lane loads at once.
    await Bun.write(
      entryPath,
      `import { existsSync, openSync } from "node:fs";
import { runService } from ${JSON.stringify(join(import.meta.dir, "index.ts"))};
import { serviceEntry } from ${JSON.stringify(join(import.meta.dir, "service.fixture.ts"))};
if (process.argv[2] === "--read" && process.argv[3] === "model") {
  let start = 1;
  for (;; start++) {
    try {
      openSync(${JSON.stringify(join(directory, "start-model-"))} + start, "wx");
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
      expect([health.status, (await health.json()).state]).toEqual([503, "warming"]);
      await Bun.write(release, "");
      await until(
        "the restarted worker to load",
        async () => (await (await service.get("/healthz")).json()).state === "ready"
      );
      expect(readdirSync(directory).filter((name) => name.startsWith("start-model-"))).toHaveLength(
        3
      );
    } finally {
      errors.mockRestore();
      await service.stop();
    }
  }
);

processRow(
  "in the service, a read that ran past its deadline answers busy, and a read that waited for a loading worker answers warming",
  async () => {
    const directory = temp();
    const release = join(directory, "release");
    const entryPath = join(await entries(), "entry.ts");
    // The first model-lane worker loads at once; every later one waits for `release`, as a
    // worker that still loads its points does. `/api/hold` keeps its worker past the deadline.
    await Bun.write(
      entryPath,
      `import { closeSync, existsSync, openSync } from "node:fs";
import { z } from ${JSON.stringify(Bun.resolveSync("zod", import.meta.dir))};
import { defineRoute } from ${JSON.stringify(join(import.meta.dir, "http.ts"))};
import { runService } from ${JSON.stringify(join(import.meta.dir, "index.ts"))};
import { serviceEntry } from ${JSON.stringify(join(import.meta.dir, "service.fixture.ts"))};
if (process.argv[2] === "--read" && process.argv[3] === "model") {
  try {
    closeSync(openSync(${JSON.stringify(join(directory, "first-model"))}, "wx"));
  } catch {
    while (!existsSync(${JSON.stringify(release)})) await Bun.sleep(10);
  }
}
function hold() {
  const end = performance.now() + 6_000;
  while (performance.now() < end);
  return 1;
}
const held = { routes: () => [defineRoute({ path: "/api/hold", schema: z.int(), handle: hold })] };
const entry = await serviceEntry();
await runService({ path: import.meta.path, surfaces: [...entry.surfaces, held] });
`
    );
    const store = Bun.serve({ hostname: "127.0.0.1", port: 0, fetch: () => new Response("") });
    // The read model is in memory, so the residency gives no reason of its own.
    const resident = spyOn(residency, "fileResidency").mockImplementation(() => 1);
    const quiet = [spyOn(console, "error"), spyOn(console, "warn")].map((spy) =>
      spy.mockImplementation(() => undefined)
    );
    const service = await start(await serviceSettings(directory, store.url), {
      ...(await serviceEntry()),
      path: entryPath,
    });
    const get = async (path: string) => {
      const answer = await fetch(new URL(path, service.server.url), { headers });
      return [answer.status, answer.headers.get("Retry-After"), (await answer.json()).error?.code];
    };
    try {
      await service.ready;
      // It ran on the only loaded model-lane worker and was slow: busy.
      expect(await get("/api/hold")).toEqual([503, "2", "busy"]);
      // Its worker is killed, so this read waits in the queue while the others load: warming.
      expect(await get("/api/eager")).toEqual([503, "5", "warming"]);
    } finally {
      await Bun.write(release, "");
      resident.mockRestore();
      for (const spy of quiet) spy.mockRestore();
      await service.stop();
      await store.stop(true);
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
