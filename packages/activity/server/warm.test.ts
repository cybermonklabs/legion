import { expect, spyOn, test } from "bun:test";
import { join } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { start } from "./index";
import * as readPool from "./read-pool";
import * as residency from "./residency";
import { childProcesses, serviceEntry, serviceSettings } from "./service.fixture";
import * as warm from "./warm";

const temp = temporaryDirectories("activity-warm");
const entries = temporaryDirectories("activity-warm-entry", { root: bunModuleRoot() });
const headers = { "Tailscale-User-Login": "operator@example.com" };
const chunk = 8 * 1024 * 1024;

test("reads the whole file in order and reports progress up to one", async () => {
  const path = join(await temp(), "model.sqlite");
  // Larger than one read chunk, and not a multiple of it.
  await Bun.write(path, new Uint8Array(chunk * 2 + 12_345).fill(7));
  const progress: number[] = [];
  await warm.warmFile(path, (fraction) => progress.push(fraction), new AbortController().signal);
  expect(progress[0]).toBe(0);
  expect(progress.at(-1)).toBe(1);
  expect(progress).toHaveLength(4);
  expect(progress).toEqual([...progress].sort((a, b) => a - b));
});

test("an empty file is ready at once", async () => {
  const path = join(await temp(), "empty.sqlite");
  await Bun.write(path, "");
  const progress: number[] = [];
  await warm.warmFile(path, (fraction) => progress.push(fraction), new AbortController().signal);
  expect(progress).toEqual([1]);
});

test("a stop during warm-up ends the read before the next chunk", async () => {
  const path = join(await temp(), "model.sqlite");
  await Bun.write(path, new Uint8Array(chunk * 3).fill(7));
  const controller = new AbortController();
  const progress: number[] = [];
  const warming = warm.warmFile(
    path,
    (fraction) => {
      progress.push(fraction);
      if (fraction > 0) controller.abort(new Error("The service is stopping."));
    },
    controller.signal
  );
  await expect(warming).rejects.toThrow("The service is stopping.");
  expect(progress).toEqual([0, 1 / 3]);
});

/** Starts the service with a store that returns no rows. The caller stops both. */
async function startWithStore(extra: Record<string, string> = {}) {
  const store = Bun.serve({ hostname: "127.0.0.1", port: 0, fetch: () => new Response("") });
  const settings = { ...(await serviceSettings(await temp(), store.url)), ...extra };
  const service = await start(settings, await serviceEntry());
  return {
    settings,
    service,
    get: (path: string) => fetch(new URL(path, service.server.url), { headers }),
    async stop() {
      await service.stop();
      await store.stop(true);
    },
  };
}

// The first step of `stop` is to stop the HTTP server. Once that has ended and one more event-loop
// turn has passed, a stop that does not wait for the warm-up or the worker start has ended too.
async function afterServerStop(server: { stop(closeActiveConnections: boolean): Promise<void> }) {
  await server.stop(true);
  await new Promise((resolve) => setImmediate(resolve));
}

test("the service warms its read model file before it serves data or starts a read worker", async () => {
  const realWarm = warm.warmFile;
  const gate = Promise.withResolvers<void>();
  const warmed: string[] = [];
  const warmUp = spyOn(warm, "warmFile").mockImplementation(async (path, onProgress, signal) => {
    warmed.push(path);
    onProgress(0.4);
    await gate.promise;
    await realWarm(path, onProgress, signal);
  });
  const running = await startWithStore();
  try {
    const waiting = await running.get("/api/eager");
    expect([waiting.status, (await waiting.json()).error.code]).toEqual([503, "warming"]);
    expect(warmed).toEqual([running.settings.ACTIVITY_DB_PATH]);
    expect(childProcesses(process.pid)).not.toContain("--read");
    gate.resolve();
    await running.service.ready;
    const served = await running.get("/api/eager");
    expect([served.status, await served.json()]).toEqual([200, 1]);
  } finally {
    gate.resolve();
    warmUp.mockRestore();
    await running.stop();
  }
}, 20_000);

test("a stop during warm-up ends the read and is not a failure to load", async () => {
  // A warm-up that ends only when its signal aborts, as a long read of a cold file does. The test
  // ends it itself when it cleans up, so a failure does not leave the stop waiting.
  const cleanup = new AbortController();
  const warmUp = spyOn(warm, "warmFile").mockImplementation((_path, _onProgress, signal) => {
    const ended = Promise.withResolvers<void>();
    for (const stop of [signal, cleanup.signal])
      stop?.addEventListener("abort", () => ended.reject(stop.reason), { once: true });
    return ended.promise;
  });
  const running = await startWithStore();
  try {
    expect(warmUp).toHaveBeenCalledTimes(1);
    await settled("the stop to end the warm-up", running.stop());
    await running.service.ready;
    expect(childProcesses(process.pid)).not.toContain("--read");
  } finally {
    cleanup.abort();
    warmUp.mockRestore();
    await running.stop();
  }
}, 20_000);

test("a stop during warm-up waits for the warm-up to end", async () => {
  // A warm-up that ends only when the test lets it, as a chunk read already in progress does.
  const gate = Promise.withResolvers<void>();
  const warmUp = spyOn(warm, "warmFile").mockImplementation(() => gate.promise);
  const running = await startWithStore();
  let stopped = false;
  try {
    const stopping = running.stop().then(() => {
      stopped = true;
    });
    await afterServerStop(running.service.server);
    expect(stopped).toBe(false);
    gate.resolve();
    await settled("the stop to end", stopping);
    await running.service.ready;
    expect(childProcesses(process.pid)).not.toContain("--read");
  } finally {
    gate.resolve();
    warmUp.mockRestore();
    await running.stop();
  }
}, 20_000);

test("a stop while read workers start waits for their start to end", async () => {
  const gate = Promise.withResolvers<void>();
  const warmUp = spyOn(warm, "warmFile").mockResolvedValue(undefined);
  // A read pool that is still starting, and that stops starting only when the test lets it.
  const pool = spyOn(readPool, "startReadPool").mockImplementation(async () => {
    await gate.promise;
    throw new Error("The read pool stopped before it started.");
  });
  const running = await startWithStore();
  let stopped = false;
  try {
    await until("the read workers to start", () => pool.mock.calls.length > 0);
    const stopping = running.stop().then(() => {
      stopped = true;
    });
    await afterServerStop(running.service.server);
    expect(stopped).toBe(false);
    gate.resolve();
    await settled("the stop to end", stopping);
    await running.service.ready;
  } finally {
    gate.resolve();
    pool.mockRestore();
    warmUp.mockRestore();
    await running.stop();
  }
}, 20_000);

test("when the read model leaves the page cache, data requests answer 503 warming while the service reads it again", async () => {
  const realWarm = warm.warmFile;
  const gate = Promise.withResolvers<void>();
  let warms = 0;
  const warmUp = spyOn(warm, "warmFile").mockImplementation(async (path, onProgress, signal) => {
    warms++;
    if (warms === 2) {
      onProgress(0.3);
      await gate.promise;
    }
    await realWarm(path, onProgress, signal);
  });
  // Most of the file left the page cache after the start, and it is back after the second read.
  const resident = spyOn(residency, "fileResidency").mockImplementation(() =>
    warms === 1 ? 0.1 : 1
  );
  const warnings = spyOn(console, "warn").mockImplementation(() => undefined);
  const running = await startWithStore({ ACTIVITY_RESIDENCY_CHECK_SECONDS: "1" });
  try {
    await running.service.ready;
    await until("the second read of the file", () => warms === 2);
    const waiting = await running.get("/api/eager");
    expect([
      waiting.status,
      waiting.headers.get("Retry-After"),
      (await waiting.json()).error.code,
    ]).toEqual([503, "5", "warming"]);
    // The service stays in rotation: its data requests already tell the browser to wait.
    const health = await running.get("/healthz");
    expect([health.status, await health.json()]).toEqual([
      200,
      { state: "warming", progress: 0.3 },
    ]);
    gate.resolve();
    await until(
      "data requests to answer again",
      async () => (await running.get("/api/eager")).status === 200
    );
    expect(warms).toBe(2);
  } finally {
    gate.resolve();
    resident.mockRestore();
    warmUp.mockRestore();
    warnings.mockRestore();
    await running.stop();
  }
}, 20_000);

test("when a second read cannot make the file resident, the service reports degraded and does not read it again at once", async () => {
  let warms = 0;
  const warmUp = spyOn(warm, "warmFile").mockImplementation(async () => {
    warms++;
  });
  // The pod's memory holds a tenth of the file, however often it is read.
  const resident = spyOn(residency, "fileResidency").mockImplementation(() => 0.1);
  const quiet = [spyOn(console, "warn"), spyOn(console, "log")].map((spy) =>
    spy.mockImplementation(() => undefined)
  );
  const running = await startWithStore({ ACTIVITY_RESIDENCY_CHECK_SECONDS: "1" });
  try {
    await running.service.ready;
    await until("the second read of the file", () => warms === 2);
    await until(
      "the health check to report the memory limit",
      async () => (await (await running.get("/healthz")).json()).state === "degraded"
    );
    const health = await running.get("/healthz");
    expect([health.status, await health.json()]).toEqual([
      200,
      {
        state: "degraded",
        resident: 0.1,
        detail:
          "10% of the read model is in memory; the memory limit is too small to hold it, so some reads can pass their deadline.",
      },
    ]);
    // Three more checks pass without a third read, and data requests are served.
    const checks = resident.mock.calls.length;
    await until("three more residency checks", () => resident.mock.calls.length >= checks + 3);
    expect(warms).toBe(2);
    expect((await running.get("/api/eager")).status).toBe(200);
  } finally {
    resident.mockRestore();
    warmUp.mockRestore();
    for (const spy of quiet) spy.mockRestore();
    await running.stop();
  }
}, 20_000);

test("a read past its deadline checks the page cache at once", async () => {
  const store = Bun.serve({ hostname: "127.0.0.1", port: 0, fetch: () => new Response("") });
  const entryPath = join(await entries(), "entry.ts");
  // A surface whose route holds its worker past the request deadline, as a cold read does.
  await Bun.write(
    entryPath,
    `import { z } from ${JSON.stringify(Bun.resolveSync("zod", import.meta.dir))};
import { defineRoute } from ${JSON.stringify(join(import.meta.dir, "http.ts"))};
import { runService } from ${JSON.stringify(join(import.meta.dir, "index.ts"))};
import { serviceEntry } from ${JSON.stringify(join(import.meta.dir, "service.fixture.ts"))};
const cold = {
  routes: () => [
    defineRoute({
      path: "/api/cold",
      schema: z.int(),
      handle() {
        const end = performance.now() + 6_000;
        while (performance.now() < end);
        return 1;
      },
    }),
  ],
};
const entry = await serviceEntry();
await runService({ path: import.meta.path, surfaces: [...entry.surfaces, cold] });
`
  );
  let warms = 0;
  const warmUp = spyOn(warm, "warmFile").mockImplementation(async () => {
    warms++;
  });
  // Half the file is resident: the timer alone does not read it again, a timed-out read does.
  const resident = spyOn(residency, "fileResidency").mockImplementation(() =>
    warms === 1 ? 0.5 : 1
  );
  const quiet = [spyOn(console, "warn"), spyOn(console, "error")].map((spy) =>
    spy.mockImplementation(() => undefined)
  );
  const settings = {
    ...(await serviceSettings(await temp(), store.url)),
    ACTIVITY_RESIDENCY_CHECK_SECONDS: "1",
  };
  const entry = await serviceEntry();
  const service = await start(settings, { ...entry, path: entryPath });
  try {
    await service.ready;
    // The kernel keeps hot pages, so half the file is no reason to read it again.
    await until("two timer checks", () => resident.mock.calls.length >= 2);
    expect(warms).toBe(1);
    const late = await fetch(new URL("/api/cold", service.server.url), { headers });
    expect(late.status).toBe(504);
    await until("the file to be read again", () => warms === 2);
  } finally {
    resident.mockRestore();
    warmUp.mockRestore();
    for (const spy of quiet) spy.mockRestore();
    await service.stop();
    await store.stop(true);
  }
}, 20_000);
