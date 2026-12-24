import { expect, spyOn, test } from "bun:test";
import { join } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { start } from "./index";
import { processRow } from "./process-row";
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

processRow(
  "the service warms its read model file before it serves data or starts a read worker",
  async () => {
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
  }
);

processRow("a stop during warm-up ends the read and is not a failure to load", async () => {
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
});

processRow("a stop during warm-up waits for the warm-up to end", async () => {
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
});

processRow("a stop while read workers start waits for their start to end", async () => {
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
});

processRow(
  "when most of the read model leaves the page cache, the service reads it again in the background and keeps serving",
  async () => {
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
    const quiet = [spyOn(console, "warn"), spyOn(console, "log")].map((spy) =>
      spy.mockImplementation(() => undefined)
    );
    const running = await startWithStore({ ACTIVITY_RESIDENCY_CHECK_SECONDS: "1" });
    try {
      await running.service.ready;
      await until("the second read of the file", () => warms === 2);
      const served = await running.get("/api/eager");
      expect([served.status, await served.json()]).toEqual([200, 1]);
      const health = await running.get("/healthz");
      expect([health.status, await health.json()]).toEqual([
        200,
        {
          state: "degraded",
          rereading: 0.3,
          detail:
            "Reading the read model into memory again (30%); reads that need the rest of it wait.",
        },
      ]);
      gate.resolve();
      await until(
        "the health check to say ready",
        async () => (await (await running.get("/healthz")).json()).state === "ready"
      );
      expect(warms).toBe(2);
    } finally {
      gate.resolve();
      resident.mockRestore();
      warmUp.mockRestore();
      for (const spy of quiet) spy.mockRestore();
      await running.stop();
    }
  }
);

processRow(
  "when a second read cannot make the file resident, the service reports degraded and does not read it again at once",
  async () => {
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
        async () => (await (await running.get("/healthz")).json()).resident !== undefined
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
  }
);

processRow(
  "a read of the read model past its deadline while the file is partly evicted answers 503 warming, a cached read answers at once, and the slow read answers after the re-read",
  async () => {
    const store = Bun.serve({ hostname: "127.0.0.1", port: 0, fetch: () => new Response("") });
    const directory = await temp();
    const warmMarker = join(directory, "warm");
    const entryPath = join(await entries(), "entry.ts");
    // `/api/cold` holds its worker past the request deadline until the file is read back, as a
    // cold read does; `/api/cold-store` waits on the store past the deadline.
    await Bun.write(
      entryPath,
      `import { existsSync } from "node:fs";
import { z } from ${JSON.stringify(Bun.resolveSync("zod", import.meta.dir))};
import { defineRoute } from ${JSON.stringify(join(import.meta.dir, "http.ts"))};
import { runService } from ${JSON.stringify(join(import.meta.dir, "index.ts"))};
import { serviceEntry } from ${JSON.stringify(join(import.meta.dir, "service.fixture.ts"))};
function hold(always: boolean) {
  if (!always && existsSync(${JSON.stringify(warmMarker)})) return 1;
  const end = performance.now() + 6_000;
  while (performance.now() < end);
  return 1;
}
const cold = {
  routes: () => [
    defineRoute({ path: "/api/cold", schema: z.int(), handle: () => hold(false) }),
    defineRoute({
      path: "/api/cold-store",
      readsStore: true,
      schema: z.int(),
      handle: () => hold(true),
    }),
  ],
};
const entry = await serviceEntry();
await runService({ path: import.meta.path, surfaces: [...entry.surfaces, cold] });
`
    );
    const gate = Promise.withResolvers<void>();
    let warms = 0;
    const warmUp = spyOn(warm, "warmFile").mockImplementation(async (_path, onProgress) => {
      warms++;
      if (warms === 1) return;
      onProgress(0.4);
      await gate.promise;
      await Bun.write(warmMarker, "");
    });
    // Half the file is resident until the second read ends: the timer alone does not read it again.
    let gateOpen = false;
    const resident = spyOn(residency, "fileResidency").mockImplementation(() =>
      gateOpen ? 1 : 0.5
    );
    const quiet = [spyOn(console, "warn"), spyOn(console, "error"), spyOn(console, "log")].map(
      (spy) => spy.mockImplementation(() => undefined)
    );
    const settings = {
      ...(await serviceSettings(directory, store.url)),
      ACTIVITY_RESIDENCY_CHECK_SECONDS: "1",
    };
    const entry = await serviceEntry();
    const service = await start(settings, { ...entry, path: entryPath });
    const get = (path: string) => fetch(new URL(path, service.server.url), { headers });
    try {
      await service.ready;
      await until("two timer checks", () => resident.mock.calls.length >= 2);
      expect(warms).toBe(1);
      // A store read's 504 says nothing about the file.
      expect((await get("/api/cold-store")).status).toBe(504);
      expect(warms).toBe(1);
      const slow = await get("/api/cold");
      expect([
        slow.status,
        slow.headers.get("Retry-After"),
        (await slow.json()).error.code,
      ]).toEqual([503, "5", "warming"]);
      expect(warms).toBe(2);
      // While the file is read back, a read the page cache can serve answers at once.
      const cached = await get("/api/eager");
      expect([cached.status, await cached.json()]).toEqual([200, 1]);
      // The read past its deadline cost its worker; once it is back, health names the re-read.
      const health = await until("the health check to name the re-read", async () => {
        const answer = await get("/healthz");
        const body = await answer.json();
        return body.rereading !== undefined && [answer.status, body.rereading];
      });
      expect(health).toEqual([200, 0.4]);
      gateOpen = true;
      gate.resolve();
      await until(
        "the health check to say ready",
        async () => (await (await get("/healthz")).json()).state === "ready"
      );
      const after = await get("/api/cold");
      expect([after.status, await after.json()]).toEqual([200, 1]);
    } finally {
      gate.resolve();
      resident.mockRestore();
      warmUp.mockRestore();
      for (const spy of quiet) spy.mockRestore();
      await service.stop();
      await store.stop(true);
    }
  }
);

processRow(
  "a read past its deadline while the memory limit cannot hold the file answers 503 unavailable, not 504",
  async () => {
    const store = Bun.serve({ hostname: "127.0.0.1", port: 0, fetch: () => new Response("") });
    const directory = await temp();
    const entryPath = join(await entries(), "entry.ts");
    // `/api/cold` holds its worker past the request deadline, as a cold read does.
    await Bun.write(
      entryPath,
      `import { z } from ${JSON.stringify(Bun.resolveSync("zod", import.meta.dir))};
import { defineRoute } from ${JSON.stringify(join(import.meta.dir, "http.ts"))};
import { runService } from ${JSON.stringify(join(import.meta.dir, "index.ts"))};
import { serviceEntry } from ${JSON.stringify(join(import.meta.dir, "service.fixture.ts"))};
function hold() {
  const end = performance.now() + 6_000;
  while (performance.now() < end);
  return 1;
}
const cold = { routes: () => [defineRoute({ path: "/api/cold", schema: z.int(), handle: hold })] };
const entry = await serviceEntry();
await runService({ path: import.meta.path, surfaces: [...entry.surfaces, cold] });
`
    );
    let warms = 0;
    const warmUp = spyOn(warm, "warmFile").mockImplementation(async () => {
      warms++;
    });
    // The pod's memory holds a tenth of the file, however often it is read.
    const resident = spyOn(residency, "fileResidency").mockImplementation(() => 0.1);
    const quiet = [spyOn(console, "warn"), spyOn(console, "error"), spyOn(console, "log")].map(
      (spy) => spy.mockImplementation(() => undefined)
    );
    const settings = {
      ...(await serviceSettings(directory, store.url)),
      // The timer never fires, so only reads past their deadline start a re-read.
      ACTIVITY_RESIDENCY_CHECK_SECONDS: "3600",
    };
    const service = await start(settings, { ...(await serviceEntry()), path: entryPath });
    const get = (path: string) => fetch(new URL(path, service.server.url), { headers });
    try {
      await service.ready;
      const first = await get("/api/cold");
      expect([first.status, (await first.json()).error.code]).toEqual([503, "warming"]);
      await until(
        "the health check to report the memory limit",
        async () => (await (await get("/healthz")).json()).resident !== undefined
      );
      const second = await get("/api/cold");
      expect([second.status, second.headers.get("Retry-After"), await second.json()]).toEqual([
        503,
        "5",
        {
          error: {
            code: "unavailable",
            message:
              "Activity cannot keep all of its data in memory, so this read took too long. Try again in a few seconds.",
          },
        },
      ]);
      // The back-off holds: no third read of the file.
      expect(warms).toBe(2);
    } finally {
      resident.mockRestore();
      warmUp.mockRestore();
      for (const spy of quiet) spy.mockRestore();
      await service.stop();
      await store.stop(true);
    }
  }
);

processRow("a stop waits for a running re-read to end", async () => {
  const realWatch = residency.residencyWatch;
  const reread = Promise.withResolvers<void>();
  let asked = false;
  // The watch reports a running re-read; the stop must wait for it before it closes the pool.
  const watch = spyOn(residency, "residencyWatch").mockImplementation((options) => {
    const real = realWatch(options);
    return {
      ...real,
      settled: () => {
        asked = true;
        return reread.promise;
      },
    };
  });
  const running = await startWithStore();
  try {
    await running.service.ready;
    let stopped = false;
    const stopping = running.stop().then(() => {
      stopped = true;
    });
    await until("the stop to ask for the re-read", () => asked);
    expect(stopped).toBe(false);
    reread.resolve();
    await settled("the stop to end", stopping);
    expect(stopped).toBe(true);
  } finally {
    reread.resolve();
    watch.mockRestore();
    await running.stop();
  }
});
