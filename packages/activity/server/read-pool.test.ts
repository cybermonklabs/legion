import { afterAll, expect, spyOn, test } from "bun:test";
import { mkdirSync, mkdtempSync, readdirSync, rmSync, writeFileSync } from "node:fs";
import { basename, join } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { apiRoutes } from "../shared/routes";
import { createHandler, routeRunner } from "./http";
import { start } from "./index";
import { openModel } from "./model";
import { holdIssueTimelineVisibility } from "./model/issue-timeline";
import { processRow, processRowWithSetup } from "./process-row";
import { type ReadPool, startReadPool } from "./read-pool";
import {
  type FixtureConfig,
  fixtureMainRoutes,
  fixtureReader,
  fixtureRoutes,
  holdRestartTimers,
  recordedPool,
} from "./read-pool.fixture";
import {
  childProcesses,
  probeServiceEntry,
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

// Each row works in directories of its own inside two that are removed after the last row: a
// removal after each row started a process each time.
const tempRoot = temporaryDirectory("activity-read-pool", {
  root: memoryRoot({ need: 8 * 1024 * 1024 }),
});
const temp = () => mkdtempSync(join(tempRoot, "row-"));
const entryRoot = temporaryDirectory("activity-read-pool-entry", { root: bunModuleRoot() });
const entries = () => mkdtempSync(join(entryRoot, "row-"));
// A service entry whose writer is the service's own, beside read workers of the probe surfaces.
const ownWriterEntry = `import { runService } from ${JSON.stringify(join(import.meta.dir, "index.ts"))};
import { probeSurfaces } from ${JSON.stringify(join(import.meta.dir, "service.fixture.ts"))};
await runService(() => ({ path: import.meta.path, surfaces: probeSurfaces }));
`;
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

// The routing rows (main-process state, a worker's request and response, a published generation)
// read through one pool of fixture workers. The first of them to run starts it and it closes after
// the last row: each row started a pool of its own, and the state row a fixture server besides,
// three to five processes a row that its assertions did not need. Its workers open the pool's
// database, so the generation row reads what the pool's writer publishes; the other rows' routes
// read no database.
type RoutingPool = {
  config: FixtureConfig;
  pool: ReadPool;
  writer: ReturnType<typeof openModel>;
  /** The generation the workers loaded last, and the next refresh window's start. */
  saved: string;
  window: number;
};
let routingPool: Promise<RoutingPool> | undefined;
async function startRoutingPool(): Promise<RoutingPool> {
  const directory = temp();
  const database = join(directory, "model.sqlite");
  const writer = openModel(database);
  try {
    const signal = new AbortController().signal;
    const first = await writer.refresh(empty, { from: 1, to: 2, observedAt: 3 }, signal);
    const config = { directory, database };
    const pool = await startReadPool({ size: 2, spawn: fixtureReader(config) });
    try {
      await until("every worker to load", () => pool.health().state === "ready");
    } catch (cause) {
      await pool.close();
      throw cause;
    }
    return { config, pool, writer, saved: first.id, window: 2 };
  } catch (cause) {
    writer.close();
    throw cause;
  }
}
function sharedRoutingPool() {
  routingPool ??= startRoutingPool().catch((cause: unknown) => {
    routingPool = undefined;
    throw cause;
  });
  return routingPool;
}
afterAll(async () => {
  const shared = await routingPool?.catch(() => undefined);
  await shared?.pool.close();
  shared?.writer.close();
});

async function answerJson(handle: (request: Request) => Promise<Response>, path: string) {
  const response = await handle(new Request(new URL(path, "http://localhost"), { headers }));
  return { status: response.status, body: await response.json() };
}

// The slow read blocks its worker's event loop until the probe writes `release`. The probe records
// the order in which the fast read, the preview, the release and the slow read finish. In pool mode it
// writes the release only after the fast read and the preview answer, so they answer while the slow
// read still holds its worker or the row ends at its guard. In inline mode they cannot answer before
// the release, so the probe writes it once both are sent.
async function probeStall(mode: "pool" | "inline") {
  const directory = temp();
  const release = join(directory, "release");
  const server = await serveFixture(mode, { directory, holdSlow: release, deadlineMs: 60_000 });
  const order: string[] = [];
  const answer = (name: string, path: string) =>
    fetch(new URL(path, server.url), { headers }).then(async (response) => {
      order.push(name);
      return { status: response.status, body: await response.json() };
    });
  try {
    const slow = answer("slow", "/api/fixture/slow");
    await until("the slow read to start", () =>
      readdirSync(directory).some((name) => name.startsWith("slow-"))
    );
    const fast = answer("fast", "/api/fixture/fast");
    const preview = answer("preview", apiRoutes.preview);
    if (mode === "pool")
      await settled(
        "the fast read and the preview to answer while the slow read holds its worker",
        Promise.all([fast, preview])
      );
    order.push("release");
    writeFileSync(release, "");
    const answers = await settled("every read to answer", Promise.all([fast, preview, slow]));
    return { order, fast: answers[0], preview: answers[1], slow: answers[2] };
  } finally {
    await server.stop();
  }
}

processRow(
  "a read that blocks its worker leaves data reads and the preview answering",
  async () => {
    const { order, fast, preview, slow } = await probeStall("pool");
    expect(order.slice(0, 2).sort()).toEqual(["fast", "preview"]);
    expect(order.slice(2)).toEqual(["release", "slow"]);
    expect([fast.status, preview.status, slow.status]).toEqual([200, 200, 200]);
    expect(fast.body.pid).not.toBe(slow.body.pid);
  }
);

processRow(
  "the stall probe sees the wait when the slow read runs on the server's event loop",
  async () => {
    const { order, fast, slow } = await probeStall("inline");
    expect(order.indexOf("release")).toBeLessThan(order.indexOf("slow"));
    expect(order.indexOf("slow")).toBeLessThan(order.indexOf("fast"));
    expect([fast.status, slow.status]).toEqual([200, 200]);
    expect(fast.body.pid).toBe(slow.body.pid);
  }
);

processRow(
  "a route that keeps state runs in the service's main process, so every request reaches that state",
  async () => {
    const { pool } = await sharedRoutingPool();
    // The handler a service's main process serves, as the fixture server's pool mode builds it.
    const handle = createHandler([routeRunner(fixtureMainRoutes()), pool]);
    const calls = [];
    for (let call = 0; call < 4; call++)
      calls.push((await answerJson(handle, "/api/fixture/main")).body);
    expect(calls).toEqual([1, 2, 3, 4].map((count) => ({ pid: process.pid, calls: count })));
    const worker = await answerJson(handle, "/api/fixture/fast");
    expect(worker.body.pid).not.toBe(process.pid);
    const openApi = await answerJson(handle, apiRoutes.openapi);
    expect(Object.keys(openApi.body.paths)).toContain("/api/fixture/main");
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
    // The row reads only main routes and the probe child's answer.
    return startService(
      directory,
      await probeServiceEntry(entries()),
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
      // The main route starts a child process for the question and answers at once; the child's
      // answer comes to another route, so no request deadline counts the child's start.
      expect(
        await request("/api/probe/start", new URLSearchParams({ question }).toString())
      ).toEqual({ status: 200, body: null });
      const answers = await until("the probe child to answer", async () => {
        const listed = await request("/api/probe/answers", "");
        expect(listed.status).toBe(200);
        return listed.body.length > 0 && listed.body;
      });
      expect(answers).toHaveLength(1);
      expect(answers[0]).toMatchObject({
        type: "answer",
        question,
        database: service.settings.ACTIVITY_DB_PATH,
        store: "function",
      });
      expect(answers[0].pid).not.toBe(process.pid);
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
  (service) => service.stop()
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
  ({ stop }) => stop()
);

processRow(
  "a worker receives the request body and headers and returns the response the in-process route gives",
  async () => {
    const { config, pool } = await sharedRoutingPool();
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
  }
);

processRow(
  "every worker reads a generation the writer publishes after the worker loaded the saved one",
  async () => {
    const shared = await sharedRoutingPool();
    const { pool, writer } = shared;
    const handle = createHandler(pool);
    const round = async (name: string) => {
      // A folder of the round's own, so the row reads two workers again when it runs again, and
      // the round removes it: the pool's folder stays until the last row of the file.
      const path = mkdtempSync(join(shared.config.directory, `${name}-`));
      try {
        const responses = await Promise.all(
          [0, 1].map(() =>
            handle(
              new Request(`http://localhost/api/fixture/generation?round=${basename(path)}`, {
                headers,
              })
            )
          )
        );
        return await Promise.all(responses.map((response) => response.json()));
      } finally {
        rmSync(path, { recursive: true, force: true });
      }
    };
    const before = await round("before");
    expect(new Set(before.map(({ pid }) => pid)).size).toBe(2);
    expect(before.map(({ generation }) => generation)).toEqual([shared.saved, shared.saved]);
    const { window } = shared;
    const second = await writer.refresh(
      empty,
      { from: window, to: window + 1, observedAt: window + 2 },
      new AbortController().signal
    );
    shared.saved = second.id;
    shared.window = window + 1;
    const after = await round("after");
    expect(new Set(after.map(({ pid }) => pid))).toEqual(new Set(before.map(({ pid }) => pid)));
    expect(after.map(({ generation }) => generation)).toEqual([second.id, second.id]);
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
    // serviceSettings starts one read of the read model at once: two model-lane workers and one
    // store-lane worker. The first model-lane worker to start stops as one that cannot open the
    // read model does; its restart waits for `release`, so the health check reads the warming
    // state however long the starts take on a busy machine. The store lane loads at once.
    const entry = await probeServiceEntry(
      entries(),
      `import { closeSync, existsSync, openSync } from "node:fs";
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
}`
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
    const restarts = holdRestartTimers();
    const starting = startService(directory, entry, {
      ACTIVITY_REFRESH_HOURS: String(refreshHours),
    });
    starting.catch(() => undefined);
    try {
      // The failed start's restart runs at once, not after its delay of 1 s, so it loads beside
      // the other workers.
      (await until("the failed start's restart timer", () => restarts.held[0])).release();
      const service = await starting;
      let closing: Promise<void> | undefined;
      function close() {
        restarts.restore();
        return service.stop();
      }
      return {
        directory,
        service,
        release,
        stop: () => (closing ??= close()),
      };
    } catch (cause) {
      restarts.restore();
      await starting.then(
        (service) => service.stop(),
        () => undefined
      );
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
  ({ stop }) => stop()
);

processRow(
  "when no read worker can load the read model, health and data requests say unavailable, not warming",
  async () => {
    const directory = temp();
    // Every read worker stops as one that cannot open the read model does.
    const entry = await probeServiceEntry(
      entries(),
      `if (process.argv[2] === "--read") process.exit(3);`
    );
    const store = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch: withReplicaFixture(() => storeAnswer("")),
    });
    const errors = spyOn(console, "error").mockImplementation(() => undefined);
    const service = await start(await serviceSettings(directory, store.url), entry);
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

// The surface row and the SIGTERM row, the last two rows, use one service process of
// `ownWriterEntry`: the first of them to run starts it and the SIGTERM row stops it. The surface
// row started a service of its own in the test process besides, with three read workers and a
// writer.
type OwnWriterService = { service: Bun.Subprocess; ready: Promise<URL>; stop(): Promise<void> };
let ownWriterService: OwnWriterService | undefined;
function startOwnWriterService(): OwnWriterService {
  const directory = temp();
  const web = join(directory, "web");
  mkdirSync(web);
  writeFileSync(join(web, "index.html"), "<!doctype html>");
  // A failing store leaves the writer alive, waiting for its next refresh.
  const store = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: () => new Response("", { status: 500 }),
  });
  // Its read workers serve the probe surfaces and load no Activity surface module, which took most
  // of each one's start, and it starts the fewest of them; its writer is the service's own.
  const entryPath = join(entries(), "entry.ts");
  writeFileSync(entryPath, ownWriterEntry);
  const env = serviceEnvironment({
    ACTIVITY_WEB_DIST: web,
    ACTIVITY_DB_PATH: join(directory, "data", "model.sqlite"),
    ACTIVITY_PORT: "0",
    ACTIVITY_TRANSCRIPT_STORE_URL: store.url.href,
    ACTIVITY_REFRESH_SECONDS: "3600",
    ACTIVITY_READ_WORKERS: "1",
  });
  // The surface row reads that the service has no Dispatch origin.
  delete env.ACTIVITY_DISPATCH_URL;
  const service = Bun.spawn({
    cmd: [process.execPath, entryPath],
    env,
    stdout: "pipe",
    stderr: "ignore",
  });
  let stopping: Promise<void> | undefined;
  async function close() {
    service.kill("SIGKILL");
    await service.exited;
    await store.stop(true);
  }
  const ready = (async () => {
    const lines = service.stdout.getReader();
    const decoder = new TextDecoder();
    let printed = "";
    while (!/^Activity ready$/mu.test(printed)) {
      const chunk = await lines.read();
      if (chunk.done) throw new Error("The service stopped before it was ready.");
      printed += decoder.decode(chunk.value, { stream: true });
    }
    const listening = /^Activity listening at (\S+)$/mu.exec(printed)?.[1];
    if (listening === undefined) throw new Error("The service did not say where it listens.");
    // Its read workers and writer print to the same pipe: reading it to its end keeps each of them
    // from waiting on a full pipe.
    lines.releaseLock();
    service.stdout.pipeTo(new WritableStream()).catch(() => undefined);
    return new URL(listening);
  })();
  // The rows that wait for the start report its failure; a stop before it is ready ends it.
  ready.catch(() => undefined);
  return { service, ready, stop: () => (stopping ??= close()) };
}
afterAll(() => ownWriterService?.stop());

processRow(
  "a surface that reads its read model while it builds routes leaves the service starting and serving",
  async () => {
    ownWriterService ??= startOwnWriterService();
    const url = await settled("the service to start serving", ownWriterService.ready);
    const eager = await fetch(new URL("/api/eager", url), { headers });
    expect(eager.status).toBe(200);
    expect(await eager.json()).toBe(1);
    const main = await fetch(new URL("/api/probe/main?project=DEMO", url), { headers });
    expect(main.status).toBe(200);
    const body = await main.json();
    expect(body.hasDispatchOrigin).toBe(true);
    expect(body.dispatchOrigin).toBeUndefined();
  }
);

processRow("the service process exits on SIGTERM with its writer and read workers", async () => {
  // The row stops the service that the surface row read, or starts one when that row did not run.
  const { service, ready, stop } = ownWriterService ?? startOwnWriterService();
  ownWriterService = undefined;
  try {
    await settled("the service to start serving", ready);
    const children = () => childProcesses(service.pid);
    await until("the writer to start", () => children().includes("--refresh"));
    expect(children()).toContain("--read");
    service.kill("SIGTERM");
    expect(await settled("the service to exit", service.exited)).toBe(0);
    expect(children()).toBe("");
  } finally {
    await stop();
  }
});
