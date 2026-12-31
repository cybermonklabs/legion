import { expect, spyOn, test } from "bun:test";
import { mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { type ApiRoute, apiRoutes } from "../shared/routes";
import { createHandler, routeRunner } from "./http";
import { runService, start } from "./index";
import { openModel } from "./model";
import { holdIssueTimelineVisibility } from "./model/issue-timeline";
import { processRow, processRowWithSetup } from "./process-row";
import { restartDelayMs, startReadPool } from "./read-pool";
import {
  type FixtureConfig,
  type FixturePoolRoute,
  fixtureMainRoutes,
  fixtureReader,
  fixtureRoutes,
  recordedPool,
} from "./read-pool.fixture";
import {
  childProcesses,
  type ServiceRoute,
  serviceEntry,
  serviceEnvironment,
  serviceSettings,
  startService,
} from "./service.fixture";
import { queries } from "./sources/queries";
import { createReader } from "./sources/store";
import { storeAnswer, withReplicaFixture } from "./sources/store.fixture";
import type { Sources } from "./sources/types";
import {
  loadSurfaceModules,
  type MainRouteDependencies,
  type SurfaceModule,
} from "./surface-modules";
import { registerSurfaces } from "./surface-registry";

const temp = temporaryDirectories("activity-read-pool", {
  root: memoryRoot({ need: 1024 * 1024 }),
});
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
    const preview = await timed(new URL(apiRoutes.preview, server.url));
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
      const openApi = await timed(new URL(apiRoutes.openapi, server.url));
      expect(Object.keys(openApi.body.paths)).toContain("/api/fixture/main");
    } finally {
      await server.stop();
    }
  }
);

test("main routes take no read model, sources or store in their dependency type", () => {
  const deps: MainRouteDependencies = {
    issueTimelineVisibility: () => ({
      held: false,
      revision: "unused",
      witnesses: null,
      generation: null,
      needsRevalidation: false,
      withdrawalSequence: 0,
      witnessesMatch: false,
    }),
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

const dispatchOrigin = "http://dispatch.example.test";

// The hook guard of a setup that starts read worker processes and waits for them to load. Pinned
// to two CPUs beside other copies of this file and busy loops, such setups took up to 7.7 s (the
// service) and 2.9 s (a recorded pool) when no guard cut them. It is at least twice that.
const workerSetupMs = 16_000;

processRowWithSetup(
  "the service gives main routes only their configured origin, visibility lookup and child launcher",
  async () => {
    const directory = temp();
    mkdirSync(join(directory, "data"), { recursive: true });
    const writer = openModel(join(directory, "data", "model.sqlite"));
    try {
      const to = Date.now();
      const saved = await writer.refresh(
        {
          ...empty,
          async visibleProjects() {
            return [
              { project: "DEMO", issueKey: "DEMO-1" },
              { project: "OPEN", issueKey: "OPEN-1" },
            ];
          },
        },
        { from: to - 3_600_000, to, observedAt: to },
        new AbortController().signal
      );
      holdIssueTimelineVisibility(writer.db, saved.id, ["DEMO"]);
    } finally {
      writer.close();
    }
    return startService(
      directory,
      undefined,
      { ACTIVITY_DISPATCH_URL: dispatchOrigin },
      async (request) => {
        const query = (await request.formData()).get("query");
        return storeAnswer(
          typeof query === "string" && query.replaceAll("\r\n", "\n") === queries.visibleProjects
            ? JSON.stringify({ project: "OPEN", issueKey: "OPEN-1" })
            : ""
        );
      }
    );
  },
  async (service) => {
    try {
      const request = (route: ServiceRoute, query: string) =>
        service.get(route, query).then(async (response) => ({
          status: response.status,
          body: await response.json(),
        }));
      const question = "which process";
      // The main route starts a child process for each question. On a busy machine that start can
      // pass the service's request deadline, which answers 503 busy; the next question starts a
      // new child.
      const child = await until(
        "the probe child to answer before the request deadline",
        async () => {
          const answer = await request(
            "/api/probe/ask",
            new URLSearchParams({ question }).toString()
          );
          return (answer.status !== 503 || answer.body.error?.code !== "busy") && answer;
        }
      );
      expect(child.status).toBe(200);
      expect(child.body).toMatchObject({
        type: "answer",
        question,
        database: service.settings.ACTIVITY_DB_PATH,
        store: "function",
      });
      expect(child.body.pid).not.toBe(process.pid);
      for (const project of ["DEMO", "OPEN"]) {
        const main = await settled(
          "the main route's response",
          request("/api/probe/main", `project=${project}`)
        );
        expect(main).toEqual({
          status: 200,
          body: {
            pid: process.pid,
            hasDispatchOrigin: true,
            dispatchOrigin,
            otherDependencies: [],
            held: project === "DEMO",
            witnessIssue: project === "OPEN" ? "OPEN-1" : null,
          },
        });
      }
    } finally {
      await service.stop();
    }
  },
  (service) => service.stop(),
  { hookMs: workerSetupMs }
);

processRow(
  "a surface that reads its read model while it builds routes leaves the service starting and serving",
  async () => {
    const service = await startService(temp());
    try {
      const eager = await service.get("/api/eager");
      expect(eager.status).toBe(200);
      expect(await eager.json()).toBe(1);
      const main = await service.get("/api/probe/main", "project=DEMO");
      expect(main.status).toBe(200);
      const body = await main.json();
      expect(body.hasDispatchOrigin).toBe(true);
      expect(body.dispatchOrigin).toBeUndefined();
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
    // The killed worker's replacement waits for this file before it loads, and the row never
    // writes it, so only a worker that loaded before the stuck read can answer the next one.
    const restartGate = join(directory, "restart-gate");
    const { pool, spawned } = await recordedPool(1, { directory }, restartGate);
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

      // A pool that waited for the replacement, or started a worker for this read, would answer
      // 503 busy at this deadline, whatever the machine's speed.
      const patient = createHandler(pool, { deadlineMs: 10_000 });
      const next = await patient(new Request("http://localhost/api/fixture/fast", { headers }));
      expect(next.status).toBe(200);
      const { pid } = await next.json();
      expect(warm.filter((warmPid) => warmPid !== killed.pid)).toEqual([pid]);
      expect(spawned).toHaveLength(3);
      const replacement = spawned[2];
      if (!replacement) throw new Error("The pool did not start a replacement.");
      expect(readdirSync(directory)).not.toContain(`lane-model-${replacement.pid}`);
    } finally {
      await pool.close();
    }
    expect(spawned.every(({ killed }) => killed)).toBe(true);
  }
);

processRow(
  "while the spare still loads, reads past their deadline answer 503 busy, never 504, and readiness waits for the spare",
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
      const handle = createHandler(pool, { deadlineMs: 1_000, health: () => pool.health() });
      const get = (route: ApiRoute | FixturePoolRoute) =>
        handle(new Request(`http://localhost${route}`, { headers }));
      const answer = async (response: Response) => [
        response.status,
        response.headers.get("Retry-After"),
        (await response.json()).error.code,
      ];
      await until("the first model-lane and the store-lane worker to load", () => {
        const health = pool.health();
        return "readWorkers" in health && health.readWorkers.loaded === 2;
      });
      const notReady = await get(apiRoutes.health);
      expect([notReady.status, (await notReady.json()).state]).toEqual([503, "warming"]);
      // The only loaded model-lane worker ran the read and was slow: busy, and the worker is
      // killed after the deadline.
      expect(await answer(await get("/api/fixture/stuck"))).toEqual([503, "2", "busy"]);
      const [stuckWorker] = model;
      if (!stuckWorker) throw new Error("No model-lane worker started.");
      await settled("the stuck worker to exit", stuckWorker.exited);
      // No model-lane worker is loaded now, so this read waits in the queue past its deadline.
      expect(await answer(await get("/api/fixture/fast"))).toEqual([503, "2", "busy"]);

      await Bun.write(spare, "");
      await until("every worker to load", () => pool.health().state === "ready");
      expect((await get("/api/fixture/fast")).status).toBe(200);
      // Once every worker has loaded, a lost worker leaves the pod serving: degraded, not warming.
      model[1]?.kill("SIGKILL");
      await until("the killed worker to leave", () => pool.health().state !== "ready");
      const degraded = await get(apiRoutes.health);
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
      const warming = await handle(new Request(new URL(apiRoutes.health, "http://localhost")));
      expect([warming.status, warming.headers.get("Retry-After"), await warming.json()]).toEqual([
        503,
        "5",
        {
          state: "warming",
          started: expect.any(String),
          readWorkers: { loaded: 2, expected: 3 },
          detail:
            "2 of 3 read workers have loaded the read model. The service is starting the others.",
        },
      ]);
      await Bun.write(release, "");
      await until("the restarted worker to load", () => pool.health().state === "ready");
      const ready = await handle(new Request(new URL(apiRoutes.health, "http://localhost")));
      expect([ready.status, await ready.json()]).toEqual([
        200,
        { state: "ready", started: expect.any(String) },
      ]);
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

processRowWithSetup(
  "health is unavailable with Retry-After while no worker has loaded the read model",
  async () => {
    const directory = temp();
    const release = join(directory, "release");
    // The restarted workers wait for `release`, so no worker is loaded however long the check takes.
    const fixture = await recordedPool(1, { directory }, release);
    const errors = spyOn(console, "error").mockImplementation(() => undefined);
    let closing: Promise<void> | undefined;
    function close() {
      errors.mockRestore();
      return fixture.pool.close();
    }
    return { ...fixture, release, stop: () => (closing ??= close()) };
  },
  async ({ release, pool, spawned, store, stop }) => {
    try {
      const handle = createHandler(pool, { health: () => pool.health() });
      const before = [...spawned, ...store];
      for (const reader of before) reader.kill("SIGKILL");
      await until(
        "every worker to stop and start again",
        () => spawned.length === 4 && store.length === 2
      );
      const down = await handle(new Request(new URL(apiRoutes.health, "http://localhost")));
      const downBody = await down.json();
      expect([down.status, down.headers.get("Retry-After"), downBody]).toEqual([
        503,
        "1",
        {
          state: "unavailable",
          started: expect.any(String),
          readWorkers: { loaded: 0, expected: 3 },
          detail: "No read worker has loaded the read model. The service is starting them again.",
        },
      ]);
      await Bun.write(release, "");
      const recovered = await until("the health check to recover after replacement", async () => {
        const response = await handle(new Request(new URL(apiRoutes.health, "http://localhost")));
        const body = await response.json();
        return response.status === 200 && body.state === "ready" && { response, body };
      });
      expect(recovered.response.headers.get("Retry-After")).toBeNull();
      expect(recovered.body).toEqual({ state: "ready", started: downBody.started });
    } finally {
      await stop();
    }
  },
  ({ stop }) => stop(),
  { hookMs: workerSetupMs }
);

// The pool kills a worker 100 ms after its read's deadline. The queue row tells a kill timer that
// counts from the read's arrival from one that counts from leaving the queue only when the read
// waited longer than that; it checks that the wait was longer than this margin. In 63 runs of the
// queue row, alone and beside copies of this file on two shared CPUs, the wait was at least 988 ms.
const killMarginMs = 400;

// The queued read leaves the queue when the first read's worker is killed, and must start on the
// spare before its own deadline. Pinned to two CPUs beside other copies of this file and busy
// loops, it started up to 1.58 s after it arrived when its deadline was 6 s; under a 1.6 s
// deadline it was still queued 1.99 s after it arrived in one run. The deadline is twice that.
const queuedDeadlineMs = 4_000;

processRow(
  "a read waits in the queue while every worker is busy, and its deadline and its worker's kill count from its arrival",
  async () => {
    const directory = temp();
    const { pool, spawned, kills, onKill } = await recordedPool(1, { directory });
    const started = (route: string) =>
      readdirSync(directory).filter((name) => name.startsWith(`${route}-`));
    const epoch = () => performance.timeOrigin + performance.now();
    const killOf = (pid: number) => {
      const kill = kills.find((one) => one.pid === pid);
      if (!kill) throw new Error(`The pool never killed worker ${pid}.`);
      return kill;
    };
    try {
      const patient = createHandler(pool, { deadlineMs: 10_000 });
      const answered: string[] = [];
      const slow = patient(new Request("http://localhost/api/fixture/slow", { headers })).finally(
        () => answered.push("slow")
      );
      await until("the slow read to start", () => started("slow").length === 1);
      const fast = await patient(
        new Request("http://localhost/api/fixture/fast", { headers })
      ).finally(() => answered.push("fast"));
      expect([(await slow).status, fast.status, answered]).toEqual([200, 200, ["slow", "fast"]]);

      const stuck = (deadlineMs: number) =>
        createHandler(pool, { deadlineMs })(
          new Request("http://localhost/api/fixture/stuck", { headers })
        );
      const first = stuck(1_000);
      await until("the first stuck read to start", () => started("stuck").length === 1);
      const [firstMarker] = started("stuck");
      // A sentinel timer, armed as the pool kills the first stuck read's worker (the moment the
      // queued read leaves the queue), due after the queued read's whole deadline. It is a real
      // timer on purpose: it races the pool's own real kill timer in this event loop.
      const order: string[] = [];
      let armed = false;
      onKill.push((pid) => {
        order.push(`kill-${pid}`);
        if (armed || `stuck-${pid}` !== firstMarker) return;
        armed = true;
        setTimeout(() => order.push("sentinel"), queuedDeadlineMs);
      });
      const arrivedFrom = epoch();
      const second = stuck(queuedDeadlineMs);
      const arrivedBy = epoch();
      expect([(await first).status, (await second).status]).toEqual([503, 503]);
      await until("the queued stuck read to start", () => started("stuck").length === 2);
      const firstReader = spawned.find(({ pid }) => `stuck-${pid}` === firstMarker);
      if (!firstReader) throw new Error("No worker ran the first stuck read.");
      const queuedReader = spawned.find(
        ({ pid }) => started("stuck").includes(`stuck-${pid}`) && `stuck-${pid}` !== firstMarker
      );
      if (!queuedReader) throw new Error("No second worker ran the queued read.");
      const deadline = await until("the queued read to record its deadline", () =>
        Number(readFileSync(join(directory, `stuck-${queuedReader.pid}`), "utf8"))
      );
      expect(deadline - arrivedFrom).toBeGreaterThanOrEqual(queuedDeadlineMs);
      expect(deadline - arrivedBy).toBeLessThanOrEqual(queuedDeadlineMs);
      await settled("the queued read's worker to exit", queuedReader.exited);
      expect(queuedReader.signalCode).toBe("SIGKILL");

      // The kill timer is not the deadline: the pool arms it when the read leaves the queue, due
      // 100 ms after the read's deadline, which counts from the read's arrival. The read waited in
      // the queue for more than that, so the kill is due before the sentinel. A timer that
      // counted from leaving the queue would be due after it. Timers of one event loop fire in
      // the order they are due however late they all run, so this order holds under any load;
      // no elapsed time is compared.
      const queuedMs = killOf(firstReader.pid).at - arrivedBy;
      const queuedKill = killOf(queuedReader.pid);
      expect(queuedMs).toBeGreaterThan(killMarginMs);
      expect(queuedKill.signal).toBe("SIGKILL");
      expect(queuedKill.at).toBeGreaterThanOrEqual(deadline);
      await until("the sentinel to fire", () => order.includes("sentinel"));
      expect(order.indexOf(`kill-${queuedReader.pid}`)).toBeGreaterThanOrEqual(0);
      expect(order.indexOf(`kill-${queuedReader.pid}`)).toBeLessThan(order.indexOf("sentinel"));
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
    runService(serviceEntry, [process.execPath, "entry.ts", "--read", "modle"], {})
  ).rejects.toThrow('A read worker\'s lane is "model" or "store", not "modle".');
});

processRow(
  "each lane counts its own failed starts, so store-lane failures do not lengthen the model lane's",
  async () => {
    const gate = join(temp(), "gate");
    const controller = new AbortController();
    const failures: number[] = [];
    const errors = spyOn(console, "error").mockImplementation(() => undefined);
    // The store lane's worker stops at every start; the model lane's two workers stop once the
    // store lane has failed twice and started a third time.
    let storeStarts = 0;
    const starting = startReadPool({
      size: 1,
      signal: controller.signal,
      spawn(_receive, lane) {
        if (lane === "store") {
          if (++storeStarts === 3) writeFileSync(gate, "");
          return exitAtStart();
        }
        return Bun.spawn({
          cmd: [
            process.execPath,
            "-e",
            `const { existsSync } = require("node:fs");
setInterval(() => existsSync(${JSON.stringify(gate)}) && process.exit(3), 10);`,
          ],
          stdio: ["ignore", "ignore", "ignore"],
          ipc: () => undefined,
        });
      },
      onLoadFailure: (count) => failures.push(count),
    });
    starting.catch(() => undefined);
    try {
      await until("both model-lane workers to stop", () => failures.length > 0);
      // Two model-lane starts failed; the store lane's failures are not in that count.
      expect(failures[0]).toBe(2);
    } finally {
      controller.abort();
      errors.mockRestore();
      await starting.then((pool) => pool.close()).catch(() => undefined);
    }
  }
);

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
        new Request(`http://localhost${apiRoutes.openapi}`, { headers }),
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
    const store = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch: withReplicaFixture(() => storeAnswer("")),
    });
    const database = join(directory, "data", "model.sqlite");
    mkdirSync(join(directory, "data"), { mode: 0o700 });
    const writer = registerSurfaces(
      await loadSurfaceModules(),
      createReader({ ACTIVITY_TRANSCRIPT_STORE_URL: store.url.href })
    ).openWriter(database);
    const to = Date.now();
    // A surface reads its refresh settings from the writer's environment, as the service's
    // writer process has them.
    const before = process.env.ACTIVITY_DB_PATH;
    process.env.ACTIVITY_DB_PATH = database;
    const saved = await writer
      .refresh(empty, { from: to - 3_600_000, to }, new AbortController().signal)
      .finally(() => {
        if (before === undefined) delete process.env.ACTIVITY_DB_PATH;
        else process.env.ACTIVITY_DB_PATH = before;
      });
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
      const url = new URL(apiRoutes.health, service.server.url);
      const first = await fetch(url);
      const { started } = await first.json();
      expect(started).toEqual(expect.any(String));
      await service.ready;
      // The service serves once one worker has loaded; health says ready once all have.
      const health = await until("every read worker to load", async () => {
        const answer = await fetch(url);
        const body = await answer.json();
        return body.state === "ready" && { status: answer.status, body };
      });
      expect(health).toEqual({ status: 200, body: { state: "ready", started } });
      const summary = await fetch(
        new URL(`${apiRoutes.timelineSummary}?scope=all&hours=24`, service.server.url),
        { headers }
      );
      expect(summary.status).toBe(200);
      const body = await summary.json();
      expect(typeof body.receipt.generation).toBe("string");
      expect([saved.id, body.receipt.generation]).toContain(body.receipt.generation);
      const preview = await fetch(new URL(apiRoutes.preview, service.server.url), { headers });
      expect(await preview.json()).toEqual({
        revision: "unversioned",
        caller: headers["Tailscale-User-Login"],
        started,
        load1: expect.any(Number),
      });
    } finally {
      await service.stop();
      await store.stop(true);
    }
  }
);

processRowWithSetup(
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
      `import { closeSync, existsSync, openSync } from "node:fs";
import { runService } from ${JSON.stringify(join(import.meta.dir, "index.ts"))};
import { serviceEntry } from ${JSON.stringify(join(import.meta.dir, "service.fixture.ts"))};
if (process.argv[2] === "--read" && process.argv[3] === "model") {
  let start = 1;
  for (;; start++) {
    try {
      closeSync(openSync(${JSON.stringify(join(directory, "start-model-"))} + start, "wx"));
      break;
    } catch (cause) {
      if (cause?.code !== "EEXIST") throw cause;
    }
  }
  if (start === 1) process.exit(3);
  if (start > 2) while (!existsSync(${JSON.stringify(release)})) await Bun.sleep(10);
}
await runService(async () => ({ ...(await serviceEntry()), path: import.meta.path }));
`
    );
    const refreshHours = 1;
    const data = join(directory, "data");
    mkdirSync(data);
    const writer = openModel(join(data, "model.sqlite"));
    const to = Date.now();
    const controller = new AbortController();
    const publishing = writer.refresh(
      { ...empty, async *experiments() {} },
      { from: to - refreshHours * 3_600_000, to },
      controller.signal
    );
    try {
      await settled("the fixture's saved generation", publishing);
    } finally {
      controller.abort();
      await publishing.catch(() => undefined);
      writer.close();
    }
    const entry = { ...(await serviceEntry()), path: entryPath };
    const errors = spyOn(console, "error").mockImplementation(() => undefined);
    try {
      const service = await startService(directory, entry, {
        ACTIVITY_REFRESH_HOURS: String(refreshHours),
      });
      let closing: Promise<void> | undefined;
      function close() {
        errors.mockRestore();
        return service.stop();
      }
      return {
        directory,
        service,
        release,
        stop: () => (closing ??= close()),
      };
    } catch (cause) {
      errors.mockRestore();
      throw cause;
    }
  },
  async ({ directory, service, release, stop }) => {
    try {
      for (const _ of [1, 2]) {
        const answer = await service.get("/api/eager");
        expect([answer.status, await answer.json()]).toEqual([200, 1]);
      }
      const health = await service.get(apiRoutes.health);
      expect([health.status, (await health.json()).state]).toEqual([503, "warming"]);
      await Bun.write(release, "");
      await until(
        "the restarted worker to load",
        async () => (await (await service.get(apiRoutes.health)).json()).state === "ready"
      );
      expect(readdirSync(directory).filter((name) => name.startsWith("start-model-"))).toHaveLength(
        3
      );
    } finally {
      await stop();
    }
  },
  ({ stop }) => stop(),
  { hookMs: workerSetupMs }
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
await runService(async () => ({ ...(await serviceEntry()), path: import.meta.path }));
`
    );
    const store = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch: withReplicaFixture(() => storeAnswer("")),
    });
    const errors = spyOn(console, "error").mockImplementation(() => undefined);
    const service = await start(await serviceSettings(directory, store.url), {
      ...(await serviceEntry()),
      path: entryPath,
    });
    const get = (route: ServiceRoute) => fetch(new URL(route, service.server.url), { headers });
    try {
      const preview = await get(apiRoutes.preview);
      expect(preview.status).toBe(200);
      const { started } = await preview.json();
      expect(started).toMatch(/^[0-9a-f-]{36}$/);
      const health = await until("the health check to report the failing start", async () => {
        const answer = await get(apiRoutes.health);
        const body = await answer.json();
        return body.state === "unavailable" && { status: answer.status, body };
      });
      expect(health).toEqual({
        status: 503,
        body: {
          state: "unavailable",
          started,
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
    env: serviceEnvironment({
      ACTIVITY_WEB_DIST: web,
      ACTIVITY_DB_PATH: join(directory, "data", "model.sqlite"),
      ACTIVITY_PORT: "0",
      ACTIVITY_TRANSCRIPT_STORE_URL: store.url.href,
      ACTIVITY_REFRESH_SECONDS: "3600",
    }),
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
